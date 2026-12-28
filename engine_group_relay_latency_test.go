package meowcaller

import (
	"context"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// After someone left a two-person group call, the server handed out a new
// relay block and the remaining phone stayed on its old relay: it had no
// latencies from us to elect one of the new relays with.
func TestNewGroupRelayBlockIsReportedToEachParticipantOnce(t *testing.T) {
	eng, _, _ := activeGroupCall(t)
	type sent struct{ to, relay, latency, txn string }
	var got []sent
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		kid := node.GetChildren()[0]
		if kid.Tag != "relaylatency" {
			return nil
		}
		to, _ := node.Attrs["to"].(types.JID)
		te := kid.GetChildren()[0]
		got = append(got, sent{
			to: to.User, relay: te.AttrGetter().String("relay_name"),
			latency: te.AttrGetter().String("latency"), txn: kid.AttrGetter().String("transaction-id"),
		})
		return nil
	}
	m := eng.calls["GCALL"]
	m.selfLID = "111@lid"
	m.groupUpdate.Participants = []groupCallParticipant{
		{JID: types.NewJID("111", types.HiddenUserServer), State: "connected"},
		{JID: peerJID(), State: "connected"},
		{JID: creatorJID(), State: "invited"},
	}
	v4 := []byte{57, 144, 41, 50, 0x0d, 0x96}
	m.groupUpdate.Relay = &groupCallRelay{TransactionID: 3, Endpoints: []groupCallRelayEndpoint{
		{RelayName: "del3c01", RTT: 8, Address: v4, HasProtocol: true},
		{RelayName: "del3c01", RTT: 8, Address: v4},
		{RelayName: "del3c01", RTT: 8, Address: make([]byte, 18)},
		{RelayName: "bom2c03", RTT: 36, Address: []byte{57, 144, 125, 50, 0x0d, 0x96}},
		{RelayName: "ccu1c01", Address: []byte{57, 144, 87, 50, 0x0d, 0x96}},
	}}
	eng.sendGroupRelayLatencies("GCALL")
	want := []sent{
		{peerJID().User, "del3c01", "33554440", "3"},
		{peerJID().User, "bom2c03", "33554468", "3"},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("sent %+v, want %+v", got, want)
	}
	eng.sendGroupRelayLatencies("GCALL")
	if len(got) != 2 {
		t.Fatalf("reported the same block twice: %+v", got)
	}
	m.groupUpdate.Relay.TransactionID = 4
	eng.sendGroupRelayLatencies("GCALL")
	if len(got) != 4 || got[2].txn != "4" {
		t.Fatalf("a new relay transaction wasn't reported: %+v", got)
	}
}

// The relays of the group call of 2026-12-28 in which nobody heard the phone:
// it went to del2c03, the best relay everyone had reported, because we said
// nothing about the cross-POP del2c01 we were on.
func TestCrossPOPRelayIsReportedAsZero(t *testing.T) {
	v4 := []byte{57, 144, 41, 50, 0x0d, 0x96}
	reports := groupRelayLatencyReports(&groupCallRelay{TransactionID: 3, Endpoints: []groupCallRelayEndpoint{
		{RelayName: "del2c01", IsXPop: true, Address: v4},
		{RelayName: "del2c01", IsXPop: true, Address: make([]byte, 18)},
		{RelayName: "del2c03", RTT: 8, Address: v4},
		{RelayName: "bom5c02", RTT: 35, Address: v4},
	}})
	if len(reports) != 3 || reports[0].relayName != "del2c01" || reports[0].latencyMs != 0 || reports[1].relayName != "del2c03" {
		t.Fatalf("reports = %+v", reports)
	}
}

func TestGroupRelayProbesAreNotAnsweredForever(t *testing.T) {
	for _, link := range []bool{false, true} {
		eng, _, _ := activeGroupCall(t)
		sent := map[string]int{}
		eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
			if kid := node.GetChildren()[0]; kid.Tag == "relaylatency" {
				sent[kid.GetChildren()[0].AttrGetter().String("relay_name")]++
			}
			return nil
		}
		m := eng.calls["GCALL"]
		m.link = link
		m.selfLID = "111@lid"
		m.groupUpdate.Participants = []groupCallParticipant{
			{JID: types.NewJID("111", types.HiddenUserServer), State: "connected"},
			{JID: peerJID(), State: "connected"},
		}
		v4 := []byte{57, 144, 41, 50, 0x0d, 0x96}
		m.groupUpdate.Relay = &groupCallRelay{TransactionID: 3, Endpoints: []groupCallRelayEndpoint{
			{RelayName: "del2c01", IsXPop: true, Address: v4},
			{RelayName: "del2c03", RTT: 8, Address: v4},
			{RelayName: "ccu1c01", Address: v4}, // no round trip, so not in our report
		}}
		eng.sendGroupRelayLatencies("GCALL")
		probe := func(transactionID string) {
			for _, relay := range []string{"del2c01", "del2c03", "ccu1c01"} {
				eng.onRelayLatency(&events.CallRelayLatency{
					BasicCallMeta: types.BasicCallMeta{CallID: "GCALL", From: peerJID(), CallCreator: creatorJID()},
					Data: &waBinary.Node{Tag: "call", Content: []waBinary.Node{{
						Tag: "relaylatency", Attrs: waBinary.Attrs{"call-id": "GCALL", "transaction-id": transactionID},
						Content: []waBinary.Node{{Tag: "te", Attrs: waBinary.Attrs{"latency": "33554440", "relay_name": relay}, Content: v4}},
					}}},
				})
			}
		}
		for range 5 {
			probe("3")
		}
		if sent["del2c01"] != 1 || sent["del2c03"] != 1 || sent["ccu1c01"] != 1 {
			t.Fatalf("link=%v: sent %v, want one per relay", link, sent)
		}
		// A probe for relays we haven't reported on yet is still answered, once.
		for range 5 {
			probe("4")
		}
		if sent["del2c01"] != 2 || sent["del2c03"] != 2 || sent["ccu1c01"] != 2 {
			t.Fatalf("link=%v: sent %v, want one more per relay", link, sent)
		}
	}
}
