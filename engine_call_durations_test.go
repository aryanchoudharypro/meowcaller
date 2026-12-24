package meowcaller

import (
	"testing"
	"time"

	"github.com/purpshell/meowcaller/signaling"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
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

func TestMuteBroadcastWhenPeerHasSeveralDevices(t *testing.T) {
	eng, _ := testEngineWithIncomingCall("MB")
	m := eng.calls["MB"]
	m.direction = CallDirectionOutgoing
	if eng.muteBroadcast("MB") {
		t.Fatal("broadcast with no offered devices")
	}
	m.offeredDevices = []types.JID{peerJID(), peerJID()}
	if !eng.muteBroadcast("MB") {
		t.Fatal("no broadcast though the peer has two devices in the call")
	}
	m.direction = CallDirectionIncoming
	if eng.muteBroadcast("MB") {
		t.Fatal("broadcast on a call we did not place")
	}
	m.direction = CallDirectionOutgoing
	m.group = true
	if eng.muteBroadcast("MB") {
		t.Fatal("broadcast in a group call")
	}
	node := signaling.BuildMuteV2("MB", peerJID(), creatorJID(), "1")
	signaling.MarkMuteV2Broadcast(&node)
	if node.GetChildren()[0].Attrs["broadcast"] != "1" {
		t.Fatalf("mute_v2 = %v", node)
	}
}

func TestUserRemovedTerminateRecordsRemover(t *testing.T) {
	eng, call := testEngineWithIncomingCall("RM")
	eng.noteRemovedBy(&events.CallTerminate{BasicCallMeta: types.BasicCallMeta{CallID: "RM", From: creatorJID()}, Reason: "hangup"})
	if !call.RemovedBy().IsEmpty() {
		t.Fatal("remover set for a plain hangup")
	}
	eng.noteRemovedBy(&events.CallTerminate{BasicCallMeta: types.BasicCallMeta{CallID: "RM", From: creatorJID()}, Reason: "user_removed"})
	if call.RemovedBy() != creatorJID().ToNonAD() {
		t.Fatalf("remover = %v, want %v", call.RemovedBy(), creatorJID().ToNonAD())
	}
}
