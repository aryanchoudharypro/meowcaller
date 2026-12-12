package meowcaller

import (
	"testing"
	"time"
)

func TestCallDurationsSplitVideoFromAudio(t *testing.T) {
	eng, call := testEngineWithIncomingCall("DUR")
	m := eng.calls["DUR"]
	if d := eng.callDurations(m, call); d != nil {
		t.Fatalf("durations for a call that never connected: %+v", d)
	}
	now := time.Now()
	call.activeAt = now.Add(-90 * time.Second)
	m.videoTotal = 30 * time.Second
	d := eng.callDurations(m, call)
	if d == nil {
		t.Fatal("no durations for a connected call")
	}
	if d.ActiveMs < 90000 || d.ActiveMs > 91000 || d.VideoMs != 30000 || d.AudioMs != d.ActiveMs-30000 {
		t.Fatalf("durations = %+v, want ~90000 active, 30000 video, the rest audio", d)
	}
	m.videoTotal = 5 * time.Minute
	if d := eng.callDurations(m, call); d.VideoMs != d.ActiveMs || d.AudioMs != 0 {
		t.Fatalf("video longer than the call not capped: %+v", d)
	}
}
