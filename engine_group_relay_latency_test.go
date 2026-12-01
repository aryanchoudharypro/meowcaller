package meowcaller

import (
	"context"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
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
