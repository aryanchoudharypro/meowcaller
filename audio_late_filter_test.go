package meowcaller

import "testing"

func TestLateAudioFilterDropsLateAndDuplicatePackets(t *testing.T) {
	f := newLateAudioFilter()
	if f.late(1, 10) {
		t.Fatal("first packet of a stream is never late")
	}
	f.accept(1, 10)
	if !f.late(1, 10) || !f.late(1, 9) {
		t.Fatal("a duplicate or older packet must be late")
	}
	if f.late(1, 11) || f.late(2, 3) {
		t.Fatal("a newer packet or another stream is not late")
	}
	f.accept(1, 12)
	if !f.late(1, 11) {
		t.Fatal("a packet overtaken by a newer one is late")
	}
	f.accept(3, 0xffff)
	f.accept(3, 2)
	if f.late(3, 3) || !f.late(3, 1) || !f.late(3, 0xfffe) {
		t.Fatal("serial order must hold across the 16-bit wrap")
	}
}

func TestLateAudioFilterFollowsAStreamRestart(t *testing.T) {
	f := newLateAudioFilter()
	f.accept(7, 30000)
	restart := uint16(30000 - lateAudioWindow - 5)
	if f.late(7, restart) {
		t.Fatal("a packet far behind the newest is a restarted stream, not late")
	}
	f.accept(7, restart)
	if f.late(7, restart+1) || !f.late(7, restart) {
		t.Fatal("the filter must follow the restarted stream")
	}
}
