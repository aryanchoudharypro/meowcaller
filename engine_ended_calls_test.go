package meowcaller

import (
	"context"
	"fmt"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/purpshell/meowcaller/signaling"
)

func oneToOneOffer(callID string, children ...waBinary.Node) *events.CallOffer {
	return &events.CallOffer{
		BasicCallMeta: types.BasicCallMeta{From: peerJID(), CallID: callID, CallCreator: peerJID()},
		Data: &waBinary.Node{
			Tag: "offer", Attrs: waBinary.Attrs{"call-id": callID, "call-creator": peerJID()}, Content: children,
		},
		CallKey: make([]byte, 32),
	}
}

func TestEndedCallsKeepsLatestAndLetsNewerInvitesThrough(t *testing.T) {
	var c endedCalls
	c.add("ONE", -1)
	c.add("GROUP", 7)
	c.add("GROUP", 5)
	for _, tc := range []struct {
		id   string
		txn  int64
		want bool
	}{{"ONE", -1, true}, {"ONE", 3, false}, {"GROUP", 7, true}, {"GROUP", 8, false}, {"OTHER", -1, false}, {"", -1, false}} {
		if got := c.covers(tc.id, tc.txn); got != tc.want {
			t.Errorf("covers(%q, %d) = %t, want %t", tc.id, tc.txn, got, tc.want)
		}
	}
	for i := range endedCallsKept {
		c.add(fmt.Sprintf("N%d", i), -1)
	}
	if c.covers("ONE", -1) || !c.covers("N0", -1) {
		t.Fatal("the oldest call was not the one dropped")
	}
}

func TestRepeatedOfferAfterOwnPhoneDeclinedDoesNotRing(t *testing.T) {
	eng, _ := testEngineWithIncomingCall("OTHER")
	delete(eng.calls, "OTHER")
	eng.sendCallNode = func(context.Context, waBinary.Node) error { return nil }
	rang := 0
	eng.c.OnIncomingCall(func(*Call) { rang++ })

	eng.onOffer(oneToOneOffer("CID"))
	eng.onOffer(oneToOneOffer("CID"))
	if rang != 1 {
		t.Fatalf("rang %d times for a call that is ringing, want 1", rang)
	}
	eng.onReject(&events.CallReject{
		BasicCallMeta: types.BasicCallMeta{From: types.JID{User: "333333333333333", Server: types.HiddenUserServer}, CallID: "CID"},
		Data:          &waBinary.Node{Tag: "reject", Attrs: waBinary.Attrs{"reason": "busy"}},
	})
	eng.onOffer(oneToOneOffer("CID"))
	if rang != 1 || eng.calls["CID"] != nil {
		t.Fatalf("repeated offer rang again (%d)", rang)
	}
	eng.onOffer(oneToOneOffer("NEXT"))
	if rang != 2 {
		t.Fatal("a new call did not ring")
	}
}

func TestOfferAfterTerminateDoesNotRing(t *testing.T) {
	eng, _ := testEngineWithIncomingCall("OTHER")
	delete(eng.calls, "OTHER")
	rang := 0
	eng.c.OnIncomingCall(func(*Call) { rang++ })
	action := waBinary.Node{Tag: "terminate", Attrs: waBinary.Attrs{"call-id": "CID"}}
	call := waBinary.Node{Tag: "call", Attrs: waBinary.Attrs{"from": peerJID()}, Content: []waBinary.Node{action}}
	eng.onCallRaw(&call)
	eng.onOffer(oneToOneOffer("CID"))
	if rang != 0 {
		t.Fatal("an offer that came after its terminate rang")
	}
	joinable := waBinary.Node{Tag: "terminate", Attrs: waBinary.Attrs{"call-id": "G", "joinable": "1", "transaction-id": "9"}}
	eng.noteTerminated(&call, &joinable)
	if eng.ended.covers("G", 9) {
		t.Fatal("a joinable terminate was remembered as the end of the call")
	}
}

func TestSilentAndKeylessOneToOneOffersDoNotRing(t *testing.T) {
	eng, _ := testEngineWithIncomingCall("OTHER")
	delete(eng.calls, "OTHER")
	rang := 0
	eng.c.OnIncomingCall(func(*Call) { rang++ })
	eng.onOffer(oneToOneOffer("S", waBinary.Node{Tag: "silence", Attrs: waBinary.Attrs{"reason": "privacy"}}))
	keyless := oneToOneOffer("K")
	keyless.CallKey, keyless.NoKey = nil, true
	eng.onOffer(keyless)
	if rang != 0 || len(eng.calls) != 0 {
		t.Fatalf("rang %d times, calls %d; want none", rang, len(eng.calls))
	}
}

func TestIgnoredOfferSendsNothing(t *testing.T) {
	eng, _ := testEngineWithIncomingCall("OTHER")
	delete(eng.calls, "OTHER")
	eng.sendCallNode = func(context.Context, waBinary.Node) error {
		t.Fatal("an ignored offer was answered")
		return nil
	}
	eng.c.OnIncomingCall(func(*Call) { t.Fatal("an ignored offer rang") })
	eng.c.SetIgnoreOffer(func(ev *events.CallOffer) bool { return ev.CallID == "CID" })
	eng.onOffer(oneToOneOffer("CID"))
	if len(eng.calls) != 0 {
		t.Fatal("an ignored offer registered a call")
	}
}

func TestVideoStatesAreNumberedAndStaleOnesDropped(t *testing.T) {
	eng, _ := testEngineWithIncomingCall("CID")
	params := signaling.VideoStateParams{CallID: "CID", To: peerJID(), CallCreator: creatorJID(), State: signaling.VideoStateEnabled}
	node := eng.videoStateNode(params)
	if _, ok := node.GetChildren()[0].Attrs["transaction-id"]; ok {
		t.Fatal("numbered although the server did not ask for it")
	}
	m := eng.calls["CID"]
	m.videoTxnSend, m.videoTxnEnforce = true, true
	for want := 1; want <= 2; want++ {
		node = eng.videoStateNode(params)
		if got := node.GetChildren()[0].Attrs["transaction-id"]; got != fmt.Sprint(want) {
			t.Fatalf("transaction-id = %v, want %d", got, want)
		}
	}
	from := waBinary.Node{Tag: "call", Attrs: waBinary.Attrs{"from": peerJID()}}
	for _, tc := range []struct{ txn, want string }{{"2", ""}, {"1", "stale_transaction"}, {"2", "stale_transaction"}, {"", ""}, {"3", ""}} {
		video := waBinary.Node{Tag: "video", Attrs: waBinary.Attrs{"call-id": "CID", "state": "1"}}
		if tc.txn != "" {
			video.Attrs["transaction-id"] = tc.txn
		}
		if got := eng.videoStateIgnored(&from, &video); got != tc.want {
			t.Errorf("transaction %q: ignored = %q, want %q", tc.txn, got, tc.want)
		}
	}
}

func TestTransportProbeIsAnswered(t *testing.T) {
	eng, _ := testEngineWithIncomingCall("CID")
	var sent []waBinary.Node
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		sent = append(sent, node)
		return nil
	}
	for typ, want := range map[string]string{"3": "9", "6": "7", "1": "", "9": ""} {
		sent = nil
		eng.onWebP2PTransport(&events.CallTransport{
			BasicCallMeta: types.BasicCallMeta{From: peerJID(), CallID: "CID"},
			Data:          &waBinary.Node{Tag: "transport", Attrs: waBinary.Attrs{"transport-message-type": typ}},
		})
		if want == "" {
			if len(sent) != 0 {
				t.Fatalf("type %s was answered: %v", typ, sent)
			}
			continue
		}
		if len(sent) != 1 {
			t.Fatalf("type %s: sent %d stanzas, want 1", typ, len(sent))
		}
		transport := sent[0].GetChildren()[0]
		net := transport.GetChildren()[0]
		if _, ok := net.Attrs["protocol"]; ok || transport.Attrs["transport-message-type"] != want || net.Attrs["medium"] != "2" {
			t.Fatalf("type %s answered with %v", typ, transport)
		}
	}
}
