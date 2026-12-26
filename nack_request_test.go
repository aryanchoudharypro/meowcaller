package meowcaller

import (
	"slices"
	"testing"
	"time"
)

func TestNackRequesterAsksForGapsAfterTheReorderWait(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	r := newNackRequester(defaultAudioNackPolicy)
	r.received(7, 10, at(0))
	r.received(7, 14, at(0))
	if due := r.due(at(10)); len(due) != 0 {
		t.Fatalf("asked before the reorder wait: %v", due)
	}
	// 12 turns up reordered: not asked for, and it counts as a filled gap.
	if !r.received(7, 12, at(15)) {
		t.Fatal("reordered packet not seen as filling a gap")
	}
	if due := r.due(at(20)); !slices.Equal(due[7], []uint16{11, 13}) {
		t.Fatalf("due %v, want [11 13]", due)
	}
	if due := r.due(at(60)); len(due) != 0 {
		t.Fatalf("asked again before the retry wait: %v", due)
	}
	if !r.wasMissing(7, 11) || r.received(7, 10, at(70)) {
		t.Fatal("a duplicate counted as filling a gap")
	}
	if due := r.due(at(120)); !slices.Equal(due[7], []uint16{11, 13}) {
		t.Fatalf("retry %v", due)
	}
	r.due(at(220))
	if due := r.due(at(330)); len(due) != 0 || r.wasMissing(7, 11) {
		t.Fatalf("still asking after %d asks: %v", defaultAudioNackPolicy.maxAsks, due)
	}
}

func TestNackRequesterCapsAndAges(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	r := newNackRequester(defaultAudioNackPolicy)
	r.setLimits(3, 50*time.Millisecond)
	r.received(1, 65530, start)
	r.received(1, 5, start) // wraps: 65531..4 missing
	due := r.due(start.Add(30 * time.Millisecond))
	if !slices.Equal(due[1], []uint16{2, 3, 4}) {
		t.Fatalf("due %v, want the newest three", due)
	}
	if due := r.due(start.Add(200 * time.Millisecond)); len(due) != 0 || r.wasMissing(1, 65531) {
		t.Fatalf("asked past max age: %v", due)
	}
	// A huge jump is a restarted stream, not loss.
	r.received(1, 5000, start.Add(300*time.Millisecond))
	if due := r.due(start.Add(400 * time.Millisecond)); len(due) != 0 {
		t.Fatalf("asked for a restart's gap: %v", due)
	}
}

func TestVideoFrozenOnlyWhileTheCameraSends(t *testing.T) {
	ms := func(n int64) int64 { return n * int64(time.Millisecond) }
	timeout := 2500 * time.Millisecond
	// Packets keep coming, no frame for 2.5 s since the stream started.
	if !videoFrozen(ms(3000), ms(2990), 0, ms(400), 0, timeout) {
		t.Fatal("2.6 s without a frame not seen as frozen")
	}
	if videoFrozen(ms(2800), ms(2790), 0, ms(400), 0, timeout) {
		t.Fatal("frozen before the timeout")
	}
	// The camera stopped sending: not a freeze.
	if videoFrozen(ms(5000), ms(3000), 0, ms(400), 0, timeout) {
		t.Fatal("a paused camera counted as frozen")
	}
	// Asked once: the next request waits another timeout.
	if videoFrozen(ms(4000), ms(3990), 0, ms(400), ms(3000), timeout) {
		t.Fatal("asked again within the timeout")
	}
	if !videoFrozen(ms(5600), ms(5590), ms(1000), ms(400), ms(3000), timeout) {
		t.Fatal("no second request after another timeout")
	}
}

func TestNackRequesterFollowsAStreamRestart(t *testing.T) {
	r := newNackRequester(defaultAudioNackPolicy)
	now := time.Now()
	r.received(7, 30000, now)
	r.received(7, 1, now)
	r.received(7, 3, now)
	if got := r.due(now.Add(50 * time.Millisecond))[7]; len(got) != 1 || got[0] != 2 {
		t.Fatalf("asked for %v after the restart, want [2]", got)
	}
}
