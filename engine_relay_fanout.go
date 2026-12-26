package meowcaller

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/purpshell/meowcaller/p2p"
	"github.com/purpshell/meowcaller/relay"
)

// relayFanout runs one logical media channel across every usable relay in the
// offer, mirroring the reference implementation's bind-to-all model: outbound
// packets broadcast to every relay, inbound merges from all of them.
//
// Phones run client-side relay election shortly after accept and move their
// media to whichever offered relay they measured closest — which is frequently
// not the first one listed. A callee bound to a single relay goes deaf at that
// moment (observed live as 5–8 comfort-noise packets then permanent silence;
// issues #21 and #22). Being connected everywhere makes the election
// outcome irrelevant. WhatsApp Web callers never migrate, which is why
// single-relay binding appeared to work when tested from web.
type relayFanout struct {
	chans  []*relay.RelayMediaChannel
	allocs [][]byte
	names  []string

	packets   chan []byte
	done      chan struct{}
	closeOnce sync.Once

	// rxMu guards lastMediaAt: when each relay last delivered the peer's
	// RTP, which is how the relay the peer elected shows itself.
	rxMu        sync.Mutex
	lastMediaAt map[*relay.RelayMediaChannel]time.Time
	// lastRxAt is when each relay last sent us anything at all.
	lastRxAt map[*relay.RelayMediaChannel]time.Time
	elected  string
	// onElected, when set before media flows, hears each change of elected relay.
	onElected func(name string)

	mu     sync.Mutex
	closed bool
	// direct is the open direct (P2P) path, if any: every packet also goes
	// over it, and what it delivers joins the relays' inbound stream.
	direct *p2p.Conn
	// rebound is set once Rebind collapses the fanout onto one relay; a
	// relay that finishes connecting after that is not wanted.
	rebound bool
	live    int
}

// fanoutBacklog bounds merged inbound packets awaiting Recv. At 60ms audio
// cadence even a multi-relay burst sits far below this; overflow drops rather
// than blocks so one slow consumer can't stall the per-relay readers.
const fanoutBacklog = 256

var errFanoutClosed = errors.New("meowcaller: relay fanout closed")

// newRelayFanout takes ownership of the channels and their matching per-relay
// allocate payloads, and starts one reader per channel.
func newRelayFanout(chans []*relay.RelayMediaChannel, allocs [][]byte, names []string) *relayFanout {
	// Source of truth: https://github.com/JotaDev66/WaCalls/blob/edeb31f0427aba896639db503153b777a405eccf/internal/voip/transport/sctprelay.go#L105-L127
	f := &relayFanout{
		chans:   chans,
		allocs:  allocs,
		names:   names,
		packets: make(chan []byte, fanoutBacklog),
		done:    make(chan struct{}),
		live:    len(chans),
	}
	for _, ch := range chans {
		go f.readLoop(ch)
	}
	return f
}

func (f *relayFanout) readLoop(ch *relay.RelayMediaChannel) {
	buf := make([]byte, 2048)
	for {
		n, err := ch.Recv(buf)
		if err != nil {
			f.readerExited()
			return
		}
		pkt := make([]byte, n)
		copy(pkt, buf[:n])
		now := time.Now()
		f.rxMu.Lock()
		if f.lastRxAt == nil {
			f.lastRxAt = make(map[*relay.RelayMediaChannel]time.Time)
		}
		f.lastRxAt[ch] = now
		if isRelayRTP(pkt) {
			if f.lastMediaAt == nil {
				f.lastMediaAt = make(map[*relay.RelayMediaChannel]time.Time)
			}
			f.lastMediaAt[ch] = now
		}
		f.rxMu.Unlock()
		select {
		case f.packets <- pkt:
		case <-f.done:
			return
		default:
			// Backlog full. Live media prefers a dropped packet over a stalled
			// reader; audio recovers next frame, video on the next keyframe.
		}
	}
}

// readerExited counts a relay connection that died. The fanout stays open with
// none left: the call's connection watch redials them, or ends the call.
func (f *relayFanout) readerExited() {
	f.mu.Lock()
	f.live--
	f.mu.Unlock()
}

// Send broadcasts one packet to every relay, succeeding if at least one relay
// accepted it. The peer reads our stream from whichever relay it elected, and
// the others simply discard.
func (f *relayFanout) Send(data []byte) (int, error) {
	// Source of truth: https://github.com/JotaDev66/WaCalls/blob/edeb31f0427aba896639db503153b777a405eccf/internal/voip/transport/sctprelay.go#L345-L355
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return 0, errFanoutClosed
	}
	chans := f.chans
	f.mu.Unlock()

	f.sendDirect(data)
	sent := false
	var lastErr error
	for _, ch := range chans {
		if _, err := ch.Send(data); err != nil {
			lastErr = err
			continue
		}
		sent = true
	}
	if !sent {
		if lastErr == nil {
			lastErr = errFanoutClosed
		}
		return 0, lastErr
	}
	return len(data), nil
}

// BufferedAmount is the send backlog of the relay SendElected would use now:
// the elected relay's, or the smallest of all relays' when none is elected, so
// one dead backup relay can't hold video back while another carries it.
func (f *relayFanout) BufferedAmount() uint64 {
	// Source of truth: https://github.com/purpshell/meowcaller/commit/84b78b67c882b06f0898121694950a8e104533c0
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return 0
	}
	chans := f.chans
	f.mu.Unlock()
	if len(chans) == 0 {
		return 0
	}
	now := time.Now()
	best, bestAt := -1, time.Time{}
	f.rxMu.Lock()
	for i, ch := range chans {
		if at, ok := f.lastMediaAt[ch]; ok && now.Sub(at) <= electedRelayFreshness && at.After(bestAt) {
			best, bestAt = i, at
		}
	}
	f.rxMu.Unlock()
	if best >= 0 {
		return chans[best].BufferedAmount()
	}
	least := chans[0].BufferedAmount()
	for _, ch := range chans[1:] {
		least = min(least, ch.BufferedAmount())
	}
	return least
}

// electedRelayFreshness is how recently a relay must have delivered the peer's
// media to count as the relay the peer elected.
const electedRelayFreshness = 2 * time.Second

// isRelayRTP is relay.ClassifyRelayPacket's RTP case without its per-packet
// trace logging.
func isRelayRTP(pkt []byte) bool {
	return len(pkt) >= 2 && pkt[0]>>6 == 2 && (pkt[1] < 192 || pkt[1] > 223)
}

// SendElected sends one packet only to the relay the peer's media currently
// arrives from, and to every relay when none has delivered any lately.
//
// WhatsApp's clients elect one relay and carry media over it alone (WA Web's
// engine sends the others only probes: send_standalone_warp_pr_to_non_elected_relay,
// enable_implicit_relay_election_on_rx_pkts). Broadcasting heavy streams like
// video to all three triples the uplink, and a home connection that cannot
// carry that loses audio and video alike.
func (f *relayFanout) SendElected(data []byte) (int, error) {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return 0, errFanoutClosed
	}
	chans, names := f.chans, f.names
	f.mu.Unlock()
	if len(chans) > 1 {
		now := time.Now()
		best, bestAt := -1, time.Time{}
		f.rxMu.Lock()
		for i, ch := range chans {
			if at, ok := f.lastMediaAt[ch]; ok && now.Sub(at) <= electedRelayFreshness && at.After(bestAt) {
				best, bestAt = i, at
			}
		}
		changed := ""
		if best >= 0 && best < len(names) && f.elected != names[best] {
			f.elected = names[best]
			changed = names[best]
		}
		f.rxMu.Unlock()
		if changed != "" && f.onElected != nil {
			f.onElected(changed)
		}
		if best >= 0 {
			f.sendDirect(data)
			return chans[best].Send(data)
		}
	}
	return f.Send(data)
}

// Recv pops the next packet from any relay into buf, blocking like the
// single-channel Recv it replaces.
func (f *relayFanout) Recv(buf []byte) (int, error) {
	select {
	case pkt := <-f.packets:
		n := copy(buf, pkt)
		return n, nil
	case <-f.done:
		// Drain anything already merged before reporting closure.
		select {
		case pkt := <-f.packets:
			n := copy(buf, pkt)
			return n, nil
		default:
			return 0, errFanoutClosed
		}
	}
}

// ResendAllocates re-sends each relay its own allocate payload. Allocates embed
// the relay-specific token and XOR-encoded endpoint, so they must never be
// broadcast: relay A's allocate is meaningless to relay B.
func (f *relayFanout) ResendAllocates() error {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return errFanoutClosed
	}
	chans, allocs := f.chans, f.allocs
	f.mu.Unlock()

	sent := false
	var lastErr error
	for i, ch := range chans {
		if i >= len(allocs) || allocs[i] == nil {
			continue
		}
		if _, err := ch.Send(allocs[i]); err != nil {
			lastErr = err
			continue
		}
		sent = true
	}
	if !sent && lastErr != nil {
		return lastErr
	}
	return nil
}

// PrimarySend writes to the first relay only. The experimental group-call path
// keeps its original single-relay semantics; only 1:1 calls fan out.
func (f *relayFanout) PrimarySend(data []byte) (int, error) {
	f.mu.Lock()
	if f.closed || len(f.chans) == 0 {
		f.mu.Unlock()
		return 0, errFanoutClosed
	}
	primary := f.chans[0]
	f.mu.Unlock()
	return primary.Send(data)
}

// PrimaryHeardSince reports whether the first relay has sent us anything
// (an allocate answer, a pong, a binding request, media) since t.
func (f *relayFanout) PrimaryHeardSince(t time.Time) bool {
	f.mu.Lock()
	if f.closed || len(f.chans) == 0 {
		f.mu.Unlock()
		return false
	}
	primary := f.chans[0]
	f.mu.Unlock()
	f.rxMu.Lock()
	defer f.rxMu.Unlock()
	return !f.lastRxAt[primary].Before(t)
}

// Rebind collapses the fanout onto one relay and retires every other
// connection. With a replacement channel that channel becomes the relay;
// without one the already-connected relay called name is kept. A group
// allocation lives on exactly one relay, and the server may hand out a relay
// set the 1:1 call was never bound to.
func (f *relayFanout) Rebind(name string, replacement *relay.RelayMediaChannel) error {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/d9f78b806f1f4ca80c8008caa5846e5d542c2c55/wacore/src/voip/driver.rs#L838-L861
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		if replacement != nil {
			_ = replacement.Close()
		}
		return errFanoutClosed
	}
	keep := replacement
	var retired []*relay.RelayMediaChannel
	for i, ch := range f.chans {
		if keep == nil && i < len(f.names) && f.names[i] == name {
			keep = ch
			continue
		}
		retired = append(retired, ch)
	}
	if keep == nil {
		f.mu.Unlock()
		return fmt.Errorf("meowcaller: relay %s is not connected", name)
	}
	if replacement != nil {
		f.live++
	}
	f.rebound = true
	// Fresh slices: Send and ResendAllocates iterate snapshots taken under mu.
	f.chans = []*relay.RelayMediaChannel{keep}
	f.allocs = [][]byte{nil}
	f.names = []string{name}
	f.mu.Unlock()

	if replacement != nil {
		go f.readLoop(replacement)
	}
	for _, ch := range retired {
		_ = ch.Close()
	}
	return nil
}

// add binds a relay that finished connecting after media started. It reports
// false when the fanout no longer takes relays (closed, or rebound onto one);
// the caller then closes ch.
func (f *relayFanout) add(name string, ch *relay.RelayMediaChannel, allocate []byte) bool {
	f.mu.Lock()
	if f.closed || f.rebound {
		f.mu.Unlock()
		return false
	}
	// Fresh slices: Send and ResendAllocates iterate snapshots taken under mu.
	f.chans = append(append([]*relay.RelayMediaChannel(nil), f.chans...), ch)
	f.allocs = append(append([][]byte(nil), f.allocs...), allocate)
	f.names = append(append([]string(nil), f.names...), name)
	f.live++
	f.mu.Unlock()
	go f.readLoop(ch)
	return true
}

// snapshot returns the bound relays' names and allocate payloads, index-aligned.
func (f *relayFanout) snapshot() ([]string, [][]byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.names...), append([][]byte(nil), f.allocs...)
}

// replace swaps the connection bound to relay name for a freshly dialed one,
// with its allocate payload (nil keeps none), and retires the old connection.
func (f *relayFanout) replace(name string, ch *relay.RelayMediaChannel, allocate []byte) error {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return errFanoutClosed
	}
	index := -1
	for i, bound := range f.names {
		if bound == name {
			index = i
			break
		}
	}
	if index < 0 {
		f.mu.Unlock()
		return fmt.Errorf("meowcaller: relay %s is not bound", name)
	}
	chans := append([]*relay.RelayMediaChannel(nil), f.chans...)
	allocs := append([][]byte(nil), f.allocs...)
	old := chans[index]
	chans[index] = ch
	if index < len(allocs) {
		allocs[index] = allocate
	}
	// Fresh slices: Send and ResendAllocates iterate snapshots taken under mu.
	f.chans, f.allocs = chans, allocs
	f.live++
	f.mu.Unlock()
	go f.readLoop(ch)
	_ = old.Close()
	return nil
}

func (f *relayFanout) Close() error {
	f.closeOnce.Do(func() {
		f.mu.Lock()
		f.closed = true
		chans := f.chans
		f.mu.Unlock()
		close(f.done)
		for _, ch := range chans {
			_ = ch.Close()
		}
	})
	return nil
}

// rtpReplayFilter drops RTP packets already seen on (ssrc, seq). With every
// relay bridging the same session, one packet can arrive once per relay;
// duplicates reaching the playout buffer read as a zero-timestamp delta, which
// resets it and audibly glitches the stream. A 1024-slot ring per SSRC covers
// ~61s of 60ms audio frames — far beyond any realistic reorder window.
type rtpReplayFilter struct {
	streams map[uint32]*replayRing
}

type replayRing struct {
	seen   [1024 / 64]uint64
	seq    [1024]uint16
	primed bool
}

func newRtpReplayFilter() *rtpReplayFilter {
	return &rtpReplayFilter{streams: make(map[uint32]*replayRing)}
}

// Duplicate records (ssrc, seq) and reports whether it was already seen.
func (r *rtpReplayFilter) Duplicate(ssrc uint32, seq uint16) bool {
	ring, ok := r.streams[ssrc]
	if !ok {
		ring = &replayRing{}
		r.streams[ssrc] = ring
	}
	slot := int(seq) % 1024
	word, bit := slot/64, uint(slot%64)
	if ring.primed && ring.seen[word]&(1<<bit) != 0 && ring.seq[slot] == seq {
		return true
	}
	ring.primed = true
	ring.seen[word] |= 1 << bit
	ring.seq[slot] = seq
	return false
}

// forget drops what is known of a stream that starts over.
func (r *rtpReplayFilter) forget(ssrc uint32) {
	delete(r.streams, ssrc)
}

// attachP2P adds a direct path beside the relays once it opens.
func (f *relayFanout) attachP2P(conn *p2p.Conn) {
	go func() {
		select {
		case <-conn.Opened():
		case <-conn.Done():
			return
		case <-f.done:
			return
		}
		f.mu.Lock()
		if f.closed {
			f.mu.Unlock()
			return
		}
		f.direct = conn
		f.mu.Unlock()
		for {
			pkt, err := conn.Recv(context.Background())
			if err != nil {
				return
			}
			select {
			case f.packets <- pkt:
			case <-f.done:
				return
			default:
			}
		}
	}()
}

// detachP2P drops a direct path that ended.
func (f *relayFanout) detachP2P(conn *p2p.Conn) {
	f.mu.Lock()
	if f.direct == conn {
		f.direct = nil
	}
	f.mu.Unlock()
}

func (f *relayFanout) sendDirect(data []byte) {
	f.mu.Lock()
	d := f.direct
	f.mu.Unlock()
	if d != nil {
		_ = d.Send(data)
	}
}
