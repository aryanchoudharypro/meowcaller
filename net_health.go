package meowcaller

import (
	"sync"
	"time"
)

// NetworkQuality is how well a call's network is carrying it.
type NetworkQuality int

const (
	NetworkGood NetworkQuality = iota
	// NetworkPoor is WhatsApp's "Poor connection" banner.
	NetworkPoor
	// NetworkVeryPoor is a connection barely carrying the call.
	NetworkVeryPoor
)

func (q NetworkQuality) String() string {
	switch q {
	case NetworkPoor:
		return "poor"
	case NetworkVeryPoor:
		return "very_poor"
	default:
		return "good"
	}
}

// NetworkHealth is a change in how well the call's network carries it, judged
// like WhatsApp's network health monitor: from the relay's answers to our
// once-a-second pings (lost pings and their round trip) and from the audio
// lost on the way in. The loss others report in our audio is carried along
// but never decides: it can just as well be their own downlink.
type NetworkHealth struct {
	Quality NetworkQuality
	// PeerSide is set when our own link is fine but the other person's audio
	// arrives with gaps: their connection is the poor one. 1:1 calls only.
	PeerSide bool
	// SoundAlert is set on the one change per call that WhatsApp plays its
	// alert for (net_health_max_sound_alert_audio).
	SoundAlert bool
	// What the verdict was drawn from.
	PingLossPercent         int
	RoundTrip               time.Duration
	InboundLossPercent      int
	PeerReportedLossPercent int
}

// OnNetworkHealth registers a callback fired when the call's network turns
// poor and when it recovers. At most a few poor turns per call are reported
// (net_health_max_sent_banner).
func (c *Call) OnNetworkHealth(fn func(NetworkHealth)) {
	c.mu.Lock()
	c.onNetworkHealth = fn
	c.mu.Unlock()
}

func (c *Call) onNetworkHealthFn() func(NetworkHealth) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.onNetworkHealth
}

const (
	netHealthPings = 16
	// A ping not answered this long after it was sent counts as lost.
	netHealthPongWait = 1500 * time.Millisecond
	// Ticks inbound loss has to last before the peer's connection is called
	// poor; one bad report is no verdict.
	netHealthPeerTicks = 3
	defaultPingSamples = 12
	defaultMaxBanners  = 4
	defaultMaxSounds   = 1
)

// netHealthLimits are what the relay pings may show at most for a connection
// that isn't poor, and how long a verdict stands at least.
type netHealthLimits struct {
	// A connection is not poor when either pair holds.
	loss1, loss2     float64 // share of pings lost
	rtt1, rtt2       time.Duration
	stayPoor, stayOK time.Duration
}

// The values WhatsApp's servers send (2026-12-28), for a call without them.
const (
	defaultHealthLatency1 = 13112
	defaultHealthLatency2 = 156
	defaultHealthLoss1    = 0
	defaultHealthLoss2    = 65
	defaultHealthStay     = 68223041
)

// unpackNetHealthLimits reads options.net_health_max_ping_latency_1/2_packed,
// net_health_max_ping_loss_1/2_packed and net_health_stay_time_ms_packed. Each
// of the first four holds the limit for an average connection in its low byte
// and the one for a good connection above it. We only tell poor from not poor,
// so average is the one that counts.
func unpackNetHealthLimits(latency1, latency2, loss1, loss2, stay uint32) netHealthLimits {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk func 14087 (latency byte * 8 ms, loss byte / 256, stay 6 bits * 512 ms per status: measuring, no network, poor, average, good)
	latency := func(packed uint32) time.Duration { return time.Duration(packed&0xff) * 8 * time.Millisecond }
	loss := func(packed uint32) float64 { return float64(packed&0xff) / 256 }
	stayFor := func(status int) time.Duration {
		return time.Duration(stay>>(6*status)&0x3f) * 512 * time.Millisecond
	}
	return netHealthLimits{
		loss1: loss(loss1), loss2: loss(loss2), rtt1: latency(latency1), rtt2: latency(latency2),
		stayPoor: stayFor(2), stayOK: stayFor(4),
	}
}

func defaultNetHealthLimits() netHealthLimits {
	return unpackNetHealthLimits(defaultHealthLatency1, defaultHealthLatency2, defaultHealthLoss1, defaultHealthLoss2, defaultHealthStay)
}

// netHealthMonitor follows one call's network health. The keepalive loop
// feeds it pings and evaluates once a second; the receive loop feeds pongs.
type netHealthMonitor struct {
	mu      sync.Mutex
	pings   [netHealthPings]netHealthPing
	next    int
	inbound int // smoothed inbound audio loss, percent

	limits     netHealthLimits
	reported   NetworkQuality
	since      time.Time // when reported last changed
	peerTicks  int
	banners    int
	sounds     int
	maxBanners int
	maxSounds  int
	samples    int
	// everAnswered: a relay has answered a ping in this call. Until one has,
	// unanswered pings say nothing (a relay that doesn't answer them at all
	// would otherwise read as a dead connection).
	everAnswered bool
}

type netHealthPing struct {
	tx       [12]byte
	sent     time.Time
	rtt      time.Duration
	answered bool
}

func newNetHealthMonitor(samples, maxBanners, maxSounds int) *netHealthMonitor {
	if samples <= 0 || samples > netHealthPings {
		samples = defaultPingSamples
	}
	if maxBanners <= 0 {
		maxBanners = defaultMaxBanners
	}
	if maxSounds <= 0 {
		maxSounds = defaultMaxSounds
	}
	return &netHealthMonitor{samples: samples, maxBanners: maxBanners, maxSounds: maxSounds, limits: defaultNetHealthLimits()}
}

func (m *netHealthMonitor) pingSent(tx [12]byte, now time.Time) {
	m.mu.Lock()
	m.pings[m.next] = netHealthPing{tx: tx, sent: now}
	m.next = (m.next + 1) % netHealthPings
	m.mu.Unlock()
}

// pong records the relay's answer to one of our pings: the transaction ID of
// a 0x0802 packet (bytes 8 to 20).
func (m *netHealthMonitor) pong(packet []byte, now time.Time) {
	if len(packet) < 20 {
		return
	}
	var tx [12]byte
	copy(tx[:], packet[8:20])
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.pings {
		p := &m.pings[i]
		if !p.answered && !p.sent.IsZero() && p.tx == tx {
			p.answered, p.rtt = true, now.Sub(p.sent)
			m.everAnswered = true
			return
		}
	}
}

// observeInbound folds one reception report's fraction lost (1/256ths of the
// peer's audio packets) into the inbound loss.
func (m *netHealthMonitor) observeInbound(fraction uint8) {
	now := (int(fraction)*100 + 255) / 256
	m.mu.Lock()
	m.inbound = (m.inbound + now + 1) / 2
	m.mu.Unlock()
}

// evaluate judges the last pings and losses and returns a change to report.
func (m *netHealthMonitor) evaluate(now time.Time, peerReportedLoss int, oneToOne bool) (NetworkHealth, bool) {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj func 11678 ("network health status changed from %s to %s [PLR %.2f%%, RTT %dms%s]", ", Sound Alert") and options.net_health_* settings
	m.mu.Lock()
	defer m.mu.Unlock()
	var lost, answered int
	var rttSum time.Duration
	taken := 0
	for back := 1; back <= netHealthPings && taken < m.samples; back++ {
		p := m.pings[(m.next-back+netHealthPings)%netHealthPings]
		if p.sent.IsZero() || now.Sub(p.sent) < netHealthPongWait {
			continue
		}
		taken++
		if p.answered {
			answered++
			rttSum += p.rtt
		} else {
			lost++
		}
	}
	health := NetworkHealth{InboundLossPercent: m.inbound, PeerReportedLossPercent: peerReportedLoss}
	if taken < m.samples/2 {
		return health, false
	}
	if !m.everAnswered {
		taken, lost = 1, 0
	}
	health.PingLossPercent = lost * 100 / taken
	if answered > 0 {
		health.RoundTrip = rttSum / time.Duration(answered)
	}
	quality, peerSide := judgeNetwork(health, m.limits, oneToOne)
	if peerSide {
		if m.peerTicks++; m.peerTicks < netHealthPeerTicks {
			return health, false
		}
	} else {
		m.peerTicks = 0
	}
	if m.since.IsZero() {
		m.since = now
	}
	stay := m.limits.stayOK
	if m.reported != NetworkGood {
		stay = m.limits.stayPoor
	}
	if quality == m.reported || now.Sub(m.since) < stay {
		return health, false
	}
	if quality != NetworkGood && m.reported == NetworkGood {
		if m.banners >= m.maxBanners {
			return health, false
		}
		m.banners++
		if m.sounds < m.maxSounds {
			m.sounds++
			health.SoundAlert = true
		}
	}
	m.reported, m.since = quality, now
	health.Quality, health.PeerSide = quality, peerSide
	return health, true
}

// judgeNetwork turns one second's measurements into a verdict. Our pings to
// the relay measure our own link; audio lost on the way in while they are
// fine points at the other person's.
func judgeNetwork(h NetworkHealth, limits netHealthLimits, oneToOne bool) (NetworkQuality, bool) {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk func 11468 (wa_tp_network_health.cc): only the elected relay's ping loss and round trip decide, and either pair of limits is enough.
	loss := float64(h.PingLossPercent) / 100
	if !(loss <= limits.loss1 && h.RoundTrip <= limits.rtt1) && !(loss <= limits.loss2 && h.RoundTrip <= limits.rtt2) {
		// ASSUMPTION: WA has no "very poor"; it is ours for a poor connection that loses half its pings.
		if h.PingLossPercent >= 50 {
			return NetworkVeryPoor, false
		}
		return NetworkPoor, false
	}
	if !oneToOne {
		return NetworkGood, false
	}
	// ASSUMPTION: WA learns this from the peer, who sends its own verdict; these thresholds are ours.
	switch {
	case h.InboundLossPercent >= 35:
		return NetworkVeryPoor, true
	case h.InboundLossPercent >= 15:
		return NetworkPoor, true
	}
	return NetworkGood, false
}
