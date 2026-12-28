package meowcaller

import (
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func TestElectGroupRelay(t *testing.T) {
	v4 := []byte{57, 144, 41, 50, 0x0d, 0x96}
	crossPOP := []groupCallRelayEndpoint{
		{RelayName: "del2c01", IsXPop: true, Address: v4}, {RelayName: "del2c03", RTT: 8, Address: v4}, {RelayName: "bom5c02", RTT: 35, Address: v4},
	}
	plain := []groupCallRelayEndpoint{{RelayName: "del2c03", RTT: 8, Address: v4}, {RelayName: "iad3c01", RTT: 210, Address: v4}}
	type latencies = map[string]uint32
	cases := []struct {
		name      string
		endpoints []groupCallRelayEndpoint
		peers     []string
		reports   map[string]latencies
		want      string
	}{
		{"everyone reports the cross-POP relay", crossPOP, []string{"phone", "web"}, map[string]latencies{
			"phone": {"del2c01": 0, "del2c03": 39, "bom5c02": 45}, "web": {"del2c01": 0, "del2c03": 19, "bom5c02": 41},
		}, "del2c01"},
		{"an old client leaves the cross-POP relay out", crossPOP, []string{"phone", "old"}, map[string]latencies{
			"phone": {"del2c01": 0, "del2c03": 39, "bom5c02": 45}, "old": {"del2c03": 19, "bom5c02": 41},
		}, "del2c01"},
		{"someone hasn't reported yet", crossPOP, []string{"phone", "web"}, map[string]latencies{
			"phone": {"del2c01": 0, "del2c03": 39, "bom5c02": 45},
		}, ""},
		{"nobody reported", crossPOP, []string{"phone"}, nil, ""},
		{"alone", crossPOP, nil, nil, ""},
		{"fewer reports lose even when faster", plain, []string{"a", "b"}, map[string]latencies{
			"a": {"iad3c01": 5}, "b": {"del2c03": 400, "iad3c01": 5},
		}, "iad3c01"},
		{"a later relay that isn't 200 ms better loses", plain, []string{"a"}, map[string]latencies{
			"a": {"del2c03": 300, "iad3c01": 5},
		}, "del2c03"},
		{"far apart, a later relay is much better", plain, []string{"a", "b"}, map[string]latencies{
			"a": {"del2c03": 260, "iad3c01": 10}, "b": {"del2c03": 250, "iad3c01": 12},
		}, "iad3c01"},
		{"a relay we can't rate", append([]groupCallRelayEndpoint{{RelayName: "fdel1c03", IsFNA: true, Address: v4}}, plain...), []string{"a"}, map[string]latencies{
			"a": {"del2c03": 300, "iad3c01": 5},
		}, ""},
	}
	for _, tc := range cases {
		if got := electGroupRelay(&groupCallRelay{TransactionID: 3, Endpoints: tc.endpoints}, tc.peers, tc.reports); got != tc.want {
			t.Errorf("%s: elected %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestElectedGroupRelayFollowsTheReports(t *testing.T) {
	eng, _, _ := activeGroupCall(t)
	m := eng.calls["GCALL"]
	m.selfLID = "111@lid"
	m.groupUpdate.Participants = []groupCallParticipant{
		{JID: types.NewJID("111", types.HiddenUserServer), State: "connected"},
		{JID: peerJID(), State: "connected"},
		{JID: types.NewJID("999", types.HiddenUserServer), State: "outgoing"},
	}
	v4 := []byte{57, 144, 41, 50, 0x0d, 0x96}
	m.groupUpdate.Relay = &groupCallRelay{TransactionID: 3, Endpoints: []groupCallRelayEndpoint{
		{RelayName: "del2c03", RTT: 230, Address: v4}, {RelayName: "iad3c01", RTT: 10, Address: v4},
	}}
	report := func(transactionID, latency, relay string) {
		eng.onRelayLatency(&events.CallRelayLatency{
			BasicCallMeta: types.BasicCallMeta{CallID: "GCALL", From: peerJID(), CallCreator: creatorJID()},
			Data: &waBinary.Node{Tag: "call", Content: []waBinary.Node{{
				Tag: "relaylatency", Attrs: waBinary.Attrs{"call-id": "GCALL", "transaction-id": transactionID},
				Content: []waBinary.Node{{Tag: "te", Attrs: waBinary.Attrs{"latency": latency, "relay_name": relay}, Content: v4}},
			}}},
		})
	}
	eng.sendCallNode = nil
	if got := eng.electedGroupRelay("GCALL"); got != "" {
		t.Fatalf("elected %q before any report", got)
	}
	report("2", "33554442", "del2c03") // an older transaction
	if got := eng.electedGroupRelay("GCALL"); got != "" {
		t.Fatalf("elected %q from an older transaction", got)
	}
	report("3", "33554492", "del2c03") // 60 ms
	report("3", "33554442", "iad3c01") // 10 ms
	report("3", "33554932", "iad3c01") // 500 ms: a higher one is ignored
	if got := eng.electedGroupRelay("GCALL"); got != "iad3c01" {
		t.Fatalf("elected %q, want iad3c01", got)
	}
	// A new relay block starts over.
	m.groupUpdate.Relay.TransactionID = 4
	if got := eng.electedGroupRelay("GCALL"); got != "" {
		t.Fatalf("elected %q for a block nobody reported on", got)
	}
}
