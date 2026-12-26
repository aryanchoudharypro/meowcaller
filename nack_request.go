package meowcaller

import (
	"sort"
	"sync"
	"time"
)

// nackGapLimit is the widest forward jump in sequence numbers still asked for
// again; a wider one is a restarted stream or a long outage, not loss worth a
// NACK.
const nackGapLimit = 64

// nackPolicy is how one kind of media asks for lost packets again.
type nackPolicy struct {
	// firstAfter is how long a gap waits before the first request, so a
	// packet merely reordered on the unordered relay channel is not asked for.
	firstAfter time.Duration
	// retryAfter is the wait between requests for the same packet.
	retryAfter time.Duration
	// maxAsks is how often one packet is asked for at most.
	maxAsks int
	// maxAge is how long a missing packet is still wanted: past it, the
	// playout or the video hold has moved on.
	maxAge time.Duration
	// maxSeqs is the most sequence numbers one request names.
	maxSeqs int
}

// Audio: WA's audio_nack_max_seq_req (10) and audio_nack_max_jb_delay
// (700 ms) from live voip_settings, which the server can change.
var defaultAudioNackPolicy = nackPolicy{
	firstAfter: 20 * time.Millisecond,
	retryAfter: 100 * time.Millisecond,
	maxAsks:    3,
	maxAge:     700 * time.Millisecond,
	maxSeqs:    10,
}

// Video: a missing packet is wanted only while the camera stream holds the
// packets behind it (videoNackHold).
var defaultVideoNackPolicy = nackPolicy{
	firstAfter: 10 * time.Millisecond,
	retryAfter: 100 * time.Millisecond,
	maxAsks:    2,
	maxAge:     videoNackHold,
	maxSeqs:    32,
}

type missingPacket struct {
	since     time.Time
	lastAsked time.Time
	asks      int
}

type nackStream struct {
	highest uint16
	missing map[uint16]*missingPacket
}

// nackRequester tracks the gaps in the streams we receive and says which
// sequence numbers to ask the sender for again. Safe for concurrent use.
type nackRequester struct {
	mu      sync.Mutex
	policy  nackPolicy
	streams map[uint32]*nackStream
}

func newNackRequester(policy nackPolicy) *nackRequester {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj audio/video NACK (settings enable_hbh_nack_audio, enable_hbh_nack_video, audio_nack_max_seq_req, audio_nack_max_jb_delay; stats audio_nack_rtp_retransmit_req_count, video_nack_rtp_retransmit_req_count)
	return &nackRequester{policy: policy, streams: make(map[uint32]*nackStream)}
}

// setLimits takes the server's audio NACK settings; zero keeps the default.
func (r *nackRequester) setLimits(maxSeqs int, maxAge time.Duration) {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj settings audio_nack_max_seq_req, audio_nack_max_jb_delay (func 14073, 14043)
	r.mu.Lock()
	if maxSeqs > 0 {
		r.policy.maxSeqs = maxSeqs
	}
	if maxAge > 0 {
		r.policy.maxAge = maxAge
	}
	r.mu.Unlock()
}

// received notes a packet of ssrc. It reports whether the packet filled a
// gap: one we were missing (late, or sent again on our request).
func (r *nackRequester) received(ssrc uint32, seq uint16, now time.Time) bool {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj audio/video NACK gap tracking (reset_video_nack_on_gap_recovery_latest, func 10442)
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.streams[ssrc]
	if s == nil {
		r.streams[ssrc] = &nackStream{highest: seq, missing: make(map[uint16]*missingPacket)}
		return false
	}
	d := int16(seq - s.highest)
	if d <= -lateAudioWindow {
		// The sender started its numbers over.
		clear(s.missing)
		s.highest = seq
		return false
	}
	if d <= 0 {
		if _, ok := s.missing[seq]; ok {
			delete(s.missing, seq)
			return true
		}
		return false
	}
	if d > nackGapLimit {
		clear(s.missing)
	} else {
		for missing := s.highest + 1; missing != seq; missing++ {
			s.missing[missing] = &missingPacket{since: now}
		}
	}
	s.highest = seq
	return false
}

// wasMissing reports whether seq of ssrc is a gap we are still waiting on.
func (r *nackRequester) wasMissing(ssrc uint32, seq uint16) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.streams[ssrc]
	if s == nil {
		return false
	}
	_, ok := s.missing[seq]
	return ok
}

// due returns, per SSRC, the sequence numbers to ask for now, oldest first,
// and forgets the ones no longer wanted.
func (r *nackRequester) due(now time.Time) map[uint32][]uint16 {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj pjmedia_rtcp_build_rtcp_nack (func 10974), nack_retry_count / nack_sent_count (func 10297)
	r.mu.Lock()
	defer r.mu.Unlock()
	var out map[uint32][]uint16
	for ssrc, s := range r.streams {
		var seqs []uint16
		for seq, m := range s.missing {
			if now.Sub(m.since) > r.policy.maxAge || m.asks >= r.policy.maxAsks && now.Sub(m.lastAsked) >= r.policy.retryAfter {
				delete(s.missing, seq)
				continue
			}
			if m.asks >= r.policy.maxAsks {
				continue
			}
			wait := r.policy.firstAfter
			from := m.since
			if m.asks > 0 {
				wait, from = r.policy.retryAfter, m.lastAsked
			}
			if now.Sub(from) >= wait {
				seqs = append(seqs, seq)
			}
		}
		if len(seqs) == 0 {
			continue
		}
		high := s.highest
		sort.Slice(seqs, func(i, j int) bool { return int16(seqs[i]-high) < int16(seqs[j]-high) })
		if len(seqs) > r.policy.maxSeqs {
			seqs = seqs[len(seqs)-r.policy.maxSeqs:]
		}
		for _, seq := range seqs {
			m := s.missing[seq]
			m.asks++
			m.lastAsked = now
		}
		if out == nil {
			out = make(map[uint32][]uint16)
		}
		out[ssrc] = seqs
	}
	return out
}

// forget drops a stream that is gone.
func (r *nackRequester) forget(ssrc uint32) {
	r.mu.Lock()
	delete(r.streams, ssrc)
	r.mu.Unlock()
}
