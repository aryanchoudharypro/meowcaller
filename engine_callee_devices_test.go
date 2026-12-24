package meowcaller

import (
	"context"
	"sync"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// calleeDevice is one of the callee's devices; 0 is the phone.
func calleeDevice(n uint16) types.JID {
	jid := peerJID()
	jid.Device = n
	return jid
}

// ringingCall is an outgoing 1:1 call ringing on the callee's phone and two
// linked devices, with everything we send but transports recorded.
func ringingCall(t *testing.T) (*engine, *Call, func() []waBinary.Node) {
	t.Helper()
	eng, call := testEngineWithOutgoingCallToDevices([]types.JID{calleeDevice(0), calleeDevice(14), calleeDevice(15)})
	var mu sync.Mutex
	var sent []waBinary.Node
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		mu.Lock()
		defer mu.Unlock()
		if !isCallAction(node, "transport") {
			sent = append(sent, node)
		}
		return nil
	}
	return eng, call, func() []waBinary.Node {
		mu.Lock()
		defer mu.Unlock()
		return append([]waBinary.Node(nil), sent...)
	}
}

func answerFrom(eng *engine, device uint16) {
	eng.onAccept(&events.CallAccept{
		BasicCallMeta: types.BasicCallMeta{CallID: "CID", From: calleeDevice(device)},
		Data:          &waBinary.Node{Tag: "accept"},
	})
}

// deliver runs a raw <call> from one of the callee's devices through the hook
// and, when the hook leaves it to whatsmeow, through the event it becomes.
func deliver(eng *engine, device uint16, action waBinary.Node) {
	from := calleeDevice(device)
	if action.Attrs == nil {
		action.Attrs = waBinary.Attrs{}
	}
	action.Attrs["call-id"] = "CID"
	action.Attrs["call-creator"] = creatorJID()
	node := waBinary.Node{Tag: "call", Attrs: waBinary.Attrs{"from": from, "id": "STANZA"}, Content: []waBinary.Node{action}}
	if eng.onCallRaw(&node) {
		return
	}
	meta := types.BasicCallMeta{CallID: "CID", From: from, CallCreator: creatorJID()}
	switch action.Tag {
	case "terminate":
		eng.handleCallEvent(&events.CallTerminate{BasicCallMeta: meta, Reason: action.AttrGetter().OptionalString("reason"), Data: &action})
	case "reject":
		eng.handleCallEvent(&events.CallReject{BasicCallMeta: meta, Data: &action})
	}
}

// dismissals are the terminates sent to the callee, as reason -> devices named.
func dismissals(t *testing.T, sent []waBinary.Node) map[string][]types.JID {
	t.Helper()
	got := map[string][]types.JID{}
	for _, node := range sent {
		if !isCallAction(node, "terminate") {
			continue
		}
		if to := node.AttrGetter().JID("to"); to != peerJID() {
			t.Fatalf("terminate sent to %s, want the callee's user address", to)
		}
		if node.AttrGetter().OptionalString("id") == "" {
			t.Fatal("terminate without a stanza id")
		}
		term := node.GetChildren()[0]
		reason := term.AttrGetter().OptionalString("reason")
		dest := findChild(&term, "destination")
		if dest == nil {
			t.Fatalf("terminate without <destination>: %v", term)
		}
		for _, to := range dest.GetChildren() {
			got[reason] = append(got[reason], to.AttrGetter().JID("jid"))
		}
	}
	return got
}

func TestOtherCalleeDeviceCannotEndAnsweredCall(t *testing.T) {
	for _, tc := range []struct {
		name            string
		answered, other uint16
		phase           CallPhase
		action          waBinary.Node
	}{
		{"phone times out while connecting", 14, 0, CallPhaseConnecting, waBinary.Node{Tag: "terminate", Attrs: waBinary.Attrs{"reason": "timeout"}}},
		{"phone times out in the call", 14, 0, CallPhaseActive, waBinary.Node{Tag: "terminate", Attrs: waBinary.Attrs{"reason": "timeout"}}},
		{"linked device times out, phone answered", 0, 14, CallPhaseActive, waBinary.Node{Tag: "terminate", Attrs: waBinary.Attrs{"reason": "timeout"}}},
		{"decline on the phone", 14, 0, CallPhaseActive, waBinary.Node{Tag: "reject"}},
		{"decline on a linked device, phone answered", 0, 14, CallPhaseConnecting, waBinary.Node{Tag: "reject"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng, call, _ := ringingCall(t)
			answerFrom(eng, tc.answered)
			call.setPhase(tc.phase)
			deliver(eng, tc.other, tc.action)
			if call.State() == CallPhaseEnded {
				t.Fatal("another of the callee's devices ended the answered call")
			}
		})
	}
}

func TestAnsweringDeviceStillEndsCall(t *testing.T) {
	for _, tag := range []string{"terminate", "reject"} {
		for _, device := range []uint16{0, 14} {
			eng, call, _ := ringingCall(t)
			answerFrom(eng, device)
			call.setPhase(CallPhaseActive)
			deliver(eng, device, waBinary.Node{Tag: tag})
			if call.State() != CallPhaseEnded {
				t.Fatalf("%s from answering device %d did not end the call", tag, device)
			}
		}
	}
}

func TestOtherCalleeDeviceDoesNotSetPeerMute(t *testing.T) {
	eng, call, _ := ringingCall(t)
	answerFrom(eng, 14)
	deliver(eng, 0, waBinary.Node{Tag: "mute_v2", Attrs: waBinary.Attrs{"mute-state": "1"}})
	if call.peerMuted.Load() {
		t.Fatal("a device that did not answer set the peer's mute state")
	}
	deliver(eng, 14, waBinary.Node{Tag: "mute_v2", Attrs: waBinary.Attrs{"mute-state": "1"}})
	if !call.peerMuted.Load() {
		t.Fatal("the answering device's mute state was dropped")
	}
}

func TestDeclineStopsTheOtherCalleeDevices(t *testing.T) {
	eng, call, sent := ringingCall(t)
	deliver(eng, 14, waBinary.Node{Tag: "reject"})
	if call.State() != CallPhaseEnded {
		t.Fatal("a decline did not end the call")
	}
	got := dismissals(t, sent())
	if len(got) != 1 || len(got["rejected_elsewhere"]) != 2 ||
		got["rejected_elsewhere"][0] != calleeDevice(0) || got["rejected_elsewhere"][1] != calleeDevice(15) {
		t.Fatalf("dismissed %v, want rejected_elsewhere to the phone and device 15", got)
	}
}

func TestRejectForOneDeviceDismissesNobody(t *testing.T) {
	eng, call, sent := ringingCall(t)
	deliver(eng, 14, waBinary.Node{Tag: "reject", Attrs: waBinary.Attrs{"reason": "busy"}})
	if call.State() == CallPhaseEnded || len(dismissals(t, sent())) != 0 {
		t.Fatal("a linked device being busy stopped the others from ringing")
	}
	answerFrom(eng, 0)
	if got := dismissals(t, sent())["accepted_elsewhere"]; len(got) != 2 {
		t.Fatalf("accept after a busy device dismissed %v, want both linked devices", got)
	}
}

func TestTerminateWhileRinging(t *testing.T) {
	eng, call, sent := ringingCall(t)
	deliver(eng, 14, waBinary.Node{Tag: "terminate", Attrs: waBinary.Attrs{"reason": "timeout"}})
	if call.State() == CallPhaseEnded || len(dismissals(t, sent())) != 0 {
		t.Fatal("a linked device that stopped ringing ended the call for the others")
	}
	deliver(eng, 0, waBinary.Node{Tag: "terminate", Attrs: waBinary.Attrs{"reason": "timeout"}})
	if call.State() != CallPhaseEnded {
		t.Fatal("the phone's terminate did not end the call")
	}
	got := dismissals(t, sent())
	if len(got) != 1 || len(got[""]) != 2 {
		t.Fatalf("dismissed %v, want both linked devices without a reason", got)
	}
}

func TestMuteNotBroadcastOnceAnswered(t *testing.T) {
	eng, _, _ := ringingCall(t)
	if !eng.muteBroadcast("CID") {
		t.Fatal("no broadcast while several callee devices ring")
	}
	answerFrom(eng, 14)
	if eng.muteBroadcast("CID") {
		t.Fatal("mute still broadcast to the callee's other devices after one answered")
	}
}
