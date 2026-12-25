package meowcaller

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/purpshell/meowcaller/rtp"
)

// MediaStats counts what happened to a call's media, for telling a silent
// call apart from one where nobody spoke. Counters only grow; sample twice
// and subtract for a rate. Readable after the call ends.
type MediaStats struct {
	// RTPReceived is inbound audio packets that authenticated and decoded.
	RTPReceived uint32
	// RTPPayloadTypeUnexpected is inbound packets of a payload type this call
	// doesn't carry.
	RTPPayloadTypeUnexpected uint32
	// SRTPUnprotectFailed is inbound audio packets that failed to
	// authenticate against any active participant.
	SRTPUnprotectFailed uint32
	// AudioFramesDecoded is inbound audio packets that decoded to coded audio.
	AudioFramesDecoded uint32
	// AudioFramesConcealed is frames replaced by silence because they could not
	// be read: an envelope that would not unwrap, or a body whose decode did
	// not end where the body said it should.
	AudioFramesConcealed uint32
	// MlowOffPointDropped is frames outside the decoder's operating point,
	// including standard Opus on the MLow payload type.
	MlowOffPointDropped uint32
	// MlowInactiveOrSID is frames that carried no coded voice (the peer saying
	// it is silent).
	MlowInactiveOrSID uint32
	// StandardOpusFrames is inbound packets that were standard Opus on the
	// payload type MLow shares (a peer outside the MLow rollout).
	StandardOpusFrames uint32
	// AudioFramesSent is outbound audio frames sent to the relay (silence
	// included).
	AudioFramesSent uint32
	// AudioFramesSkippedDTX is outbound frames left out as DTX silence.
	AudioFramesSkippedDTX uint32
	// AudioPacketsResent counts our audio packets sent again on a NACK.
	AudioPacketsResent uint32
	// AudioPacketsNacked and VideoPacketsNacked count the peer's lost packets
	// we asked for again; AudioPacketsRecoveredLate counts audio packets that
	// filled a gap late (reordered or sent again) and still played.
	AudioPacketsNacked        uint32
	VideoPacketsNacked        uint32
	AudioPacketsRecoveredLate uint32
	// PeerReportedLossPercent is how much of our outbound audio the peer's
	// RTCP reports say never arrived (smoothed, 0-100). It is what a sender
	// feeds its encoder's packet-loss setting, the way WhatsApp's own stack
	// does.
	PeerReportedLossPercent uint32
	// PeerReportedVideoLossPercent is the same for our outbound video
	// (smoothed, 0-100), for a sender to size its video bitrate by.
	PeerReportedVideoLossPercent uint32
	// PeerVideoReports counts the reports PeerReportedVideoLossPercent came
	// from, so a sender can tell another clean report from no report at all.
	PeerVideoReports uint32
	// PeerRoundTripMs is the round trip to the peer by its latest report about
	// our media, and PeerRoundTripSmoothedMs the same smoothed. 0 while unknown.
	PeerRoundTripMs         uint32
	PeerRoundTripSmoothedMs uint32
	// PeerReportsStalled means the peer's reports used to come and stopped, the
	// sign of a congested connection.
	PeerReportsStalled bool
	// RelayEstimatedBitrateBps is the latest bandwidth the relay's REMB says
	// our uplink carries, 0 until the relay has sent one.
	RelayEstimatedBitrateBps uint64
	// PeerDownlinkBitrateBps is the bandwidth the peer last said its own
	// downlink carries (<relaylatency><te dl_bw>, sent when its video starts),
	// 0 until it has. WhatsApp's sender starts its video estimate from it.
	PeerDownlinkBitrateBps uint64
	// RelayRTCPReceived counts the relay's own hop-by-hop RTCP packets that
	// authenticated; RelayRTCPRejected those that matched no key.
	RelayRTCPReceived, RelayRTCPRejected uint32
	// VideoPacketsResent counts video packets sent again on a NACK.
	VideoPacketsResent uint32
	// CarriedAudioFrames is audio packets that arrived inside the peer's video
	// packets, which WhatsApp does in a video call, instead of on their own.
	CarriedAudioFrames uint32
	// VideoRepairsReceived is repair packets the peer's video FEC stream delivered.
	VideoRepairsReceived uint32
	// VideoPacketsRecovered is lost video packets rebuilt from those repair packets.
	VideoPacketsRecovered uint32
	// VideoGapsSkipped is video gaps given up on after the hold ran out; each costs
	// the picture a keyframe request.
	VideoGapsSkipped uint32
	// VideoPacketsSkipped is the video packets in those gaps.
	VideoPacketsSkipped uint32
	// VideoPacketsLate is video packets that arrived after reassembly moved on.
	VideoPacketsLate uint32
	// VideoParityMismatched is repair packets whose parity did not match a group that
	// arrived whole; while these dominate, rebuilding cannot work.
	VideoParityMismatched uint32
	// VideoRecoveredRejected is rebuilt packets dropped for not looking like the
	// video packet they replace.
	VideoRecoveredRejected uint32
}

// AudioSilenceReason is the most specific explanation the counters support
// for a call carrying no audio.
type AudioSilenceReason string

const (
	AudioSilenceAuthenticationFailing AudioSilenceReason = "authentication_failing"
	AudioSilenceUnexpectedPayloadType AudioSilenceReason = "unexpected_payload_type"
	// AudioSilenceCodecRejectingFrames: packets authenticate, and the decoder
	// refuses or conceals them - the peer is sending something this decoder
	// does not read (a codec or operating-point mismatch).
	AudioSilenceCodecRejectingFrames AudioSilenceReason = "codec_rejecting_frames"
	AudioSilenceUnknown              AudioSilenceReason = "unknown"
)

// AudioHealth is one alarm from a call's audio watchdog.
type AudioHealth struct {
	// Stalled means no audio packets are arriving at all - a transport
	// problem. Otherwise packets arrive but none of them become sound.
	Stalled   bool
	SilentFor time.Duration
	// For a silent (not stalled) call: packets that arrived and frames
	// produced in the window that raised the alarm, and why.
	RTPReceived    uint32
	FramesProduced uint32
	Reason         AudioSilenceReason
}

type mediaStatsCounters struct {
	rtpReceived, payloadUnexpected, unprotectFailed, framesDecoded, framesSent atomic.Uint32
	framesConcealed, offPointDropped, inactiveOrSID, standardOpus              atomic.Uint32
	peerLossPercent, peerVideoReports                                          atomic.Uint32
	peerVideoLossPercent, relayRTCPReceived, relayRTCPRejected, videoResent    atomic.Uint32
	relayBitrateBps, peerDownlinkBps                                           atomic.Uint64
	carriedAudio, videoRepairs, videoRecovered, videoGapsSkipped               atomic.Uint32
	videoPacketsSkipped, videoPacketsLate, videoParityMismatched               atomic.Uint32
	videoRecoveredRejected, dtxSkipped, audioResent                            atomic.Uint32
	audioNacked, videoNacked, audioLateRecovered                               atomic.Uint32
	peerRoundTripMs, peerRoundTripSmoothedMs                                   atomic.Uint32
	// When the peer's latest report came (Unix ms) and the usual time between
	// two, for snapshot to tell that they stopped.
	peerReportAtMs, peerReportGapMs atomic.Int64
}

// foldVideoFec adds what inbound video FEC did since the last call.
func (s *mediaStatsCounters) foldVideoFec(stats rtp.InboundFecStats) {
	s.videoRepairs.Add(stats.RepairsReceived)
	s.videoRecovered.Add(stats.PacketsRecovered)
	s.videoGapsSkipped.Add(stats.GapsSkipped)
	s.videoPacketsSkipped.Add(stats.PacketsSkipped)
	s.videoPacketsLate.Add(stats.PacketsLate)
	s.videoParityMismatched.Add(stats.ParityMismatched)
	s.videoRecoveredRejected.Add(stats.RecoveredRejected)
}

// observePeerLoss folds one peer-reported fraction lost (1/256ths of our
// packets) into the smoothed loss percentage the sender adapts to.
func (s *mediaStatsCounters) observePeerLoss(fraction uint8) {
	now := (uint32(fraction)*100 + 255) / 256
	old := s.peerLossPercent.Load()
	s.peerLossPercent.Store((old + now + 1) / 2)
}

func (s *mediaStatsCounters) observePeerVideoLoss(fraction uint8) {
	now := (uint32(fraction)*100 + 255) / 256
	old := s.peerVideoLossPercent.Load()
	s.peerVideoLossPercent.Store((old + now + 1) / 2)
	s.peerVideoReports.Add(1)
}

// peerReportsStalledMin is how long the peer's reports have to be missing
// before they count as stopped.
const peerReportsStalledMin = 2500 * time.Millisecond

// observePeerReport notes that a report about our media came, and the round
// trip it measured (0 when it had none).
func (s *mediaStatsCounters) observePeerReport(now time.Time, roundTripMs uint32) {
	// Source of truth: WA Web VoIP wasm 42d4208f, voip_settings rc_dyn cond_rtt_ema_alpha (0.5)
	at := now.UnixMilli()
	if last := s.peerReportAtMs.Swap(at); last != 0 && at > last {
		gap := at - last
		if old := s.peerReportGapMs.Load(); old != 0 {
			gap = (old*7 + gap) / 8
		}
		s.peerReportGapMs.Store(gap)
	}
	if roundTripMs == 0 {
		return
	}
	s.peerRoundTripMs.Store(roundTripMs)
	if old := s.peerRoundTripSmoothedMs.Load(); old != 0 {
		roundTripMs = (old + roundTripMs + 1) / 2
	}
	s.peerRoundTripSmoothedMs.Store(roundTripMs)
}

// peerReportsStalled reports whether the peer's reports stopped.
func (s *mediaStatsCounters) peerReportsStalled(now time.Time) bool {
	// Source of truth: WA Web VoIP wasm 42d4208f, voip_settings rc_dyn cond_congestion_no_rtcp_thr (2500)
	last, gap := s.peerReportAtMs.Load(), s.peerReportGapMs.Load()
	if last == 0 || gap == 0 {
		return false
	}
	// ASSUMPTION: a peer that reports less often than WA's threshold expects
	// is not congested, so its own rhythm raises the threshold.
	return now.UnixMilli()-last > max(peerReportsStalledMin.Milliseconds(), 3*gap)
}

func (s *mediaStatsCounters) snapshot() MediaStats {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/wacore/src/voip_control/media_stats.rs#L36-L55
	return MediaStats{
		RTPReceived:                  s.rtpReceived.Load(),
		RTPPayloadTypeUnexpected:     s.payloadUnexpected.Load(),
		SRTPUnprotectFailed:          s.unprotectFailed.Load(),
		AudioFramesDecoded:           s.framesDecoded.Load(),
		AudioFramesConcealed:         s.framesConcealed.Load(),
		MlowOffPointDropped:          s.offPointDropped.Load(),
		MlowInactiveOrSID:            s.inactiveOrSID.Load(),
		StandardOpusFrames:           s.standardOpus.Load(),
		AudioFramesSent:              s.framesSent.Load(),
		AudioFramesSkippedDTX:        s.dtxSkipped.Load(),
		AudioPacketsResent:           s.audioResent.Load(),
		AudioPacketsNacked:           s.audioNacked.Load(),
		VideoPacketsNacked:           s.videoNacked.Load(),
		AudioPacketsRecoveredLate:    s.audioLateRecovered.Load(),
		PeerReportedLossPercent:      s.peerLossPercent.Load(),
		PeerReportedVideoLossPercent: s.peerVideoLossPercent.Load(),
		PeerVideoReports:             s.peerVideoReports.Load(),
		PeerRoundTripMs:              s.peerRoundTripMs.Load(),
		PeerRoundTripSmoothedMs:      s.peerRoundTripSmoothedMs.Load(),
		PeerReportsStalled:           s.peerReportsStalled(time.Now()),
		RelayEstimatedBitrateBps:     s.relayBitrateBps.Load(),
		PeerDownlinkBitrateBps:       s.peerDownlinkBps.Load(),
		RelayRTCPReceived:            s.relayRTCPReceived.Load(),
		RelayRTCPRejected:            s.relayRTCPRejected.Load(),
		VideoPacketsResent:           s.videoResent.Load(),
		CarriedAudioFrames:           s.carriedAudio.Load(),
		VideoRepairsReceived:         s.videoRepairs.Load(),
		VideoPacketsRecovered:        s.videoRecovered.Load(),
		VideoGapsSkipped:             s.videoGapsSkipped.Load(),
		VideoPacketsSkipped:          s.videoPacketsSkipped.Load(),
		VideoPacketsLate:             s.videoPacketsLate.Load(),
		VideoParityMismatched:        s.videoParityMismatched.Load(),
		VideoRecoveredRejected:       s.videoRecoveredRejected.Load(),
	}
}

const (
	audioHealthTick         = 500 * time.Millisecond
	audioSilentWindow       = 2 * time.Second
	audioSilentMinPackets   = 12
	audioStallAfter         = 3 * time.Second
	audioHealthRealarmEvery = 10 * time.Second
)

// audioHealthWatch watches one call's audio for "connected but carrying
// nothing". Safe for concurrent use.
type audioHealthWatch struct {
	mu             sync.Mutex
	startedAt      time.Time
	windowStart    time.Time
	windowRTP      uint32
	windowProduced uint32
	totalArrivals  uint32
	lastArrival    time.Time
	windowStats    MediaStats
	silentSince    time.Time
	lastAlarmAt    time.Time
	stallReported  bool
}

func (w *audioHealthWatch) mediaStarted(now time.Time) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/wacore/src/voip_control/media_stats.rs#L158-L167
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.startedAt.IsZero() {
		return
	}
	w.startedAt = now
	w.windowStart = now
}

// onRTP records one inbound audio packet, whether or not it went on to
// authenticate or decode.
func (w *audioHealthWatch) onRTP(now time.Time) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/wacore/src/voip_control/media_stats.rs#L172-L179
	w.mu.Lock()
	w.windowRTP++
	w.totalArrivals++
	w.lastArrival = now
	w.stallReported = false
	w.mu.Unlock()
}

func (w *audioHealthWatch) onAudioProduced() {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/wacore/src/voip_control/media_stats.rs#L180-L182
	w.mu.Lock()
	w.windowProduced++
	w.mu.Unlock()
}

// poll evaluates the stall and silence rules; at most one alarm per call.
func (w *audioHealthWatch) poll(now time.Time, stats MediaStats) (AudioHealth, bool) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/wacore/src/voip_control/media_stats.rs#L187-L267
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.startedAt.IsZero() {
		return AudioHealth{}, false
	}
	quietSince := w.lastArrival
	if quietSince.IsZero() {
		quietSince = w.startedAt
	}
	if elapsed := now.Sub(quietSince); !w.stallReported && elapsed >= audioStallAfter {
		w.stallReported = true
		return AudioHealth{Stalled: true, SilentFor: elapsed}, true
	}
	if w.totalArrivals == 0 || now.Sub(w.windowStart) < audioSilentWindow {
		return AudioHealth{}, false
	}
	rtp, produced := w.windowRTP, w.windowProduced
	windowBegan, openedAt := w.windowStart, w.windowStats
	w.windowStart, w.windowRTP, w.windowProduced, w.windowStats = now, 0, 0, stats
	if rtp < audioSilentMinPackets || produced > 0 {
		w.silentSince, w.lastAlarmAt = time.Time{}, time.Time{}
		return AudioHealth{}, false
	}
	if w.silentSince.IsZero() {
		w.silentSince = windowBegan
	}
	if !w.lastAlarmAt.IsZero() && now.Sub(w.lastAlarmAt) < audioHealthRealarmEvery {
		return AudioHealth{}, false
	}
	w.lastAlarmAt = now
	return AudioHealth{
		SilentFor:      now.Sub(w.silentSince),
		RTPReceived:    rtp,
		FramesProduced: produced,
		Reason:         dominantSilenceReason(statsDelta(stats, openedAt)),
	}, true
}

// statsDelta is what moved between the start of a window and its end.
func statsDelta(now, then MediaStats) MediaStats {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/wacore/src/voip_control/media_stats.rs#L276-L336
	sub := func(a, b uint32) uint32 {
		if a < b {
			return 0
		}
		return a - b
	}
	return MediaStats{
		RTPReceived:              sub(now.RTPReceived, then.RTPReceived),
		RTPPayloadTypeUnexpected: sub(now.RTPPayloadTypeUnexpected, then.RTPPayloadTypeUnexpected),
		SRTPUnprotectFailed:      sub(now.SRTPUnprotectFailed, then.SRTPUnprotectFailed),
		AudioFramesDecoded:       sub(now.AudioFramesDecoded, then.AudioFramesDecoded),
		AudioFramesConcealed:     sub(now.AudioFramesConcealed, then.AudioFramesConcealed),
		MlowOffPointDropped:      sub(now.MlowOffPointDropped, then.MlowOffPointDropped),
		MlowInactiveOrSID:        sub(now.MlowInactiveOrSID, then.MlowInactiveOrSID),
		StandardOpusFrames:       sub(now.StandardOpusFrames, then.StandardOpusFrames),
		AudioFramesSent:          sub(now.AudioFramesSent, then.AudioFramesSent),
	}
}

// dominantSilenceReason picks the most specific explanation a window's
// counters support. Dominance, not unanimity.
func dominantSilenceReason(delta MediaStats) AudioSilenceReason {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/wacore/src/voip_control/media_stats.rs#L342-L378
	switch {
	case delta.SRTPUnprotectFailed > delta.RTPReceived:
		return AudioSilenceAuthenticationFailing
	case delta.RTPPayloadTypeUnexpected > delta.RTPReceived:
		return AudioSilenceUnexpectedPayloadType
	case delta.MlowOffPointDropped > 0 || delta.AudioFramesConcealed > 0:
		return AudioSilenceCodecRejectingFrames
	}
	return AudioSilenceUnknown
}
