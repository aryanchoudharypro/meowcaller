package meowcaller

import (
	"context"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
)

func TestMediaErrorEndsTheCallAndTerminatesThePeer(t *testing.T) {
	eng, call := testEngineWithOutgoingCall()
	var sent []waBinary.Node
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		sent = append(sent, node)
		return nil
	}
	var ended []string
	call.OnEnd(func(reason string) { ended = append(ended, reason) })

	eng.endCallAfterMediaError(context.Background(), "CID", eng.calls["CID"])

	if len(ended) != 1 || ended[0] != CallEndConnectionLost {
		t.Fatalf("OnEnd = %v, want [%s]", ended, CallEndConnectionLost)
	}
	if len(sent) != 1 || len(sent[0].GetChildren()) == 0 || sent[0].GetChildren()[0].Tag != "terminate" {
		t.Fatalf("sent %v, want one terminate", sent)
	}
}

func TestMediaErrorAfterHangupOrReplacementSendsNothing(t *testing.T) {
	eng, call := testEngineWithOutgoingCall()
	var sent []waBinary.Node
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		sent = append(sent, node)
		return nil
	}
	ended := 0
	call.OnEnd(func(string) { ended++ })
	original := eng.calls["CID"]

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	eng.endCallAfterMediaError(cancelled, "CID", original)
	eng.endCallAfterMediaError(context.Background(), "CID", &engineCall{})

	if len(sent) != 0 || ended != 0 {
		t.Fatalf("sent %d nodes and ended %d times, want none", len(sent), ended)
	}
}
