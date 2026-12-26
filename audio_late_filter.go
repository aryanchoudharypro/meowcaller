package meowcaller

// lateAudioWindow is how far behind the newest packet, in sequence numbers, a
// packet still counts as late: about 15 s of 60 ms frames, far beyond any
// reordering on the relay path. A packet further back is a restarted stream.
const lateAudioWindow = 256

// lateAudioFilter drops audio RTP that arrives after a newer packet of the same
// stream, and duplicates. The relay DataChannel is unordered, so an older packet
// can follow a newer one; decoding it would run the stateful decoder backwards.
type lateAudioFilter struct {
	highest map[uint32]uint16
}

func newLateAudioFilter() *lateAudioFilter {
	// Source of truth: https://github.com/purpshell/meowcaller/commit/c6f4ce28b44c2c29085b713ade67f3c465d43571
	return &lateAudioFilter{highest: make(map[uint32]uint16)}
}

// late reports whether seq is a late or duplicate packet of ssrc.
func (f *lateAudioFilter) late(ssrc uint32, seq uint16) bool {
	// Source of truth: https://github.com/purpshell/meowcaller/commit/365da8581a90b7acc3bf2b65dd9aae5a6012af65
	highest, ok := f.highest[ssrc]
	return ok && seqBehind(seq, highest)
}

// accept records a packet that decoded as the newest of its stream when it is.
func (f *lateAudioFilter) accept(ssrc uint32, seq uint16) {
	// Source of truth: https://github.com/purpshell/meowcaller/commit/365da8581a90b7acc3bf2b65dd9aae5a6012af65
	if highest, ok := f.highest[ssrc]; !ok || !seqBehind(seq, highest) {
		f.highest[ssrc] = seq
	}
}

// forget drops what is known of a stream that starts over.
func (f *lateAudioFilter) forget(ssrc uint32) {
	delete(f.highest, ssrc)
}

// seqBehind reports whether seq is at or within lateAudioWindow behind highest.
func seqBehind(seq, highest uint16) bool {
	// Source of truth: https://github.com/purpshell/meowcaller/commit/365da8581a90b7acc3bf2b65dd9aae5a6012af65
	d := int16(seq - highest)
	return d <= 0 && d > -lateAudioWindow
}
