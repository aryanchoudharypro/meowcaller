package meowcaller

import (
	"context"
	"errors"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
)

// offlineEngine is an engine whose stanzas fail until back is closed.
func offlineEngine(t *testing.T) (eng *engine, call *Call, back chan struct{}, sent chan waBinary.Node) {
	t.Helper()
	eng, call = testEngineWithOutgoingCall()
	back, sent = make(chan struct{}), make(chan waBinary.Node, 8)
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		select {
		case <-back:
			sent <- node
			return nil
		default:
			return errors.New("websocket not connected")
		}
	}
	eng.waitConnected = func(time.Duration) bool { <-back; return true }
	return eng, call, back, sent
}

func waitNode(t *testing.T, sent chan waBinary.Node) waBinary.Node {
	t.Helper()
	select {
	case node := <-sent:
		return node.GetChildren()[0]
	case <-time.After(5 * time.Second):
		t.Fatal("nothing was sent after reconnecting")
		return waBinary.Node{}
	}
}

func TestUnmuteWhileDisconnectedGoesLiveAndIsAnnouncedLater(t *testing.T) {
	_, call, back, sent := offlineEngine(t)
	call.markPeerAccepted()
	call.setMutedLocal(true)
	if err := call.SetMuted(false); err != nil {
		t.Fatalf("SetMuted: %v", err)
	}
	if call.IsMuted() {
		t.Fatal("the microphone stayed muted because the announcement could not go out")
	}
	close(back)
	if node := waitNode(t, sent); node.Tag != "mute_v2" || node.Attrs["mute-state"] != "0" {
		t.Fatalf("sent %v, want the unmute", node)
	}
}

func TestHangupWhileDisconnectedReachesThePeerLater(t *testing.T) {
	_, call, back, sent := offlineEngine(t)
	if err := call.Hangup(); err != nil {
		t.Fatalf("Hangup: %v", err)
	}
	if call.State() != CallPhaseEnded {
		t.Fatal("the call did not end here")
	}
	close(back)
	if node := waitNode(t, sent); node.Tag != "terminate" {
		t.Fatalf("sent <%s>, want <terminate>", node.Tag)
	}
}

func TestListenersThatRegisterLateStillHear(t *testing.T) {
	eng, call := testEngineWithOutgoingCall()
	eng.sendCallNode = func(context.Context, waBinary.Node) error { return nil }
	call.notifyReady()
	ready := 0
	call.OnReady(func() { ready++ })
	call.OnReady(func() { ready++ })
	if ready != 1 {
		t.Fatalf("OnReady fired %d times, want once", ready)
	}
	eng.finishCall(call.ID(), "server:403")
	var reasons []string
	call.OnEnd(func(reason string) { reasons = append(reasons, reason) })
	call.OnEnd(func(reason string) { reasons = append(reasons, reason) })
	if len(reasons) != 1 || reasons[0] != "server:403" {
		t.Fatalf("OnEnd got %q, want server:403 once", reasons)
	}
	call.setPhase(CallPhaseActive)
	if call.State() != CallPhaseEnded {
		t.Fatal("an ended call came back to life")
	}
}

func TestAcceptForACameraSwitchedOffAgainIsIgnored(t *testing.T) {
	eng, call := testEngineWithOutgoingCall()
	eng.calls[call.ID()].localVideo = false
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		t.Fatalf("sent <%s>", node.GetChildren()[0].Tag)
		return nil
	}
	eng.onVideoStanza(videoStateNode(4), peerJID())
	if eng.calls[call.ID()].localVideo {
		t.Fatal("a late accept turned our camera on")
	}
}

func TestVideoStateNamesItsSender(t *testing.T) {
	eng, call := testEngineWithOutgoingCall()
	var got VideoState
	call.OnVideoState(func(state VideoState) { got = state })
	device := peerJID()
	device.Device = 5
	eng.onVideoStanza(videoStateNode(1), device)
	if got.From != peerJID().ToNonAD() {
		t.Fatalf("From = %v, want %v", got.From, peerJID().ToNonAD())
	}
}
