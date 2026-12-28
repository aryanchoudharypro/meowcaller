package meowcaller

import (
	"context"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

func testEngineWithGroupInvite(callID string) (*engine, *Call, *[]waBinary.Node) {
	eng, call := testEngineWithIncomingCall(callID)
	m := eng.calls[callID]
	m.group = true
	m.from = types.NewJID(callID, "call")
	m.groupUpdate = &groupCallUpdate{
		CallID: callID, CallCreator: creatorJID(), Joinable: true, Media: "audio",
		GroupJID:      types.NewJID("120363000000000001", types.GroupServer),
		TransactionID: 3,
		Participants: []groupCallParticipant{
			{JID: creatorJID(), State: "connected"},
			{JID: peerJID(), State: "connected"},
		},
	}
	var mu sync.Mutex
	var sent []waBinary.Node
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		mu.Lock()
		sent = append(sent, node)
		mu.Unlock()
		return nil
	}
	return eng, call, &sent
}

func TestDecliningGroupInviteMakesItJoinable(t *testing.T) {
	eng, call, _ := testEngineWithGroupInvite("GCALL")
	var got []JoinableCall
	eng.c.OnJoinableCalls(func(list []JoinableCall) { got = list })
	if err := call.Reject(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].CallID != "GCALL" || got[0].GroupJID.User != "120363000000000001" || got[0].Connected != 2 {
		t.Fatalf("joinable after decline = %+v", got)
	}

	// A terminate that keeps the call joinable changes nothing; one that doesn't ends it.
	eng.onJoinableTerminate("GCALL", "timeout", true)
	if len(eng.c.JoinableCalls()) != 1 {
		t.Fatal("joinable terminate dropped the call")
	}
	eng.onJoinableTerminate("GCALL", "", false)
	if len(got) != 0 || len(eng.c.JoinableCalls()) != 0 {
		t.Fatalf("call still joinable after it ended: %+v", got)
	}
}

func TestAcceptedElsewhereIsNotJoinable(t *testing.T) {
	eng, _, _ := testEngineWithGroupInvite("GCALL")
	eng.finishCall("GCALL", "accepted_elsewhere")
	if len(eng.c.JoinableCalls()) != 0 {
		t.Fatal("a call answered on another device became joinable")
	}
}

func TestEmptyRosterEndsJoinableCall(t *testing.T) {
	eng, call, _ := testEngineWithGroupInvite("GCALL")
	_ = call.Reject()
	if !eng.onJoinableGroupUpdate(groupCallUpdate{CallID: "GCALL", Joinable: true, TransactionID: 9}) {
		t.Fatal("roster for a joinable call wasn't consumed")
	}
	if len(eng.c.JoinableCalls()) != 0 {
		t.Fatal("call with nobody connected is still joinable")
	}
}

func TestJoinOngoingCallAcceptsLate(t *testing.T) {
	eng, call, sent := testEngineWithGroupInvite("GCALL")
	_ = call.Reject()
	*sent = nil
	capture := eng.sendCallNode
	eng.sendCallNode = func(ctx context.Context, node waBinary.Node) error {
		err := capture(ctx, node)
		if children := node.GetChildren(); len(children) == 1 && children[0].Tag == "lobby" {
			go eng.onCallAck(&waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{
				"id": node.Attrs["id"], "class": "call", "type": "lobby",
			}})
		}
		return err
	}
	started := time.Now()
	joined, err := eng.c.JoinOngoingCall(context.Background(), "GCALL", false)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(started) >= joinLobbyWait {
		t.Fatal("the join waited out the lobby although it was answered")
	}
	if joined.State() != CallPhaseConnecting {
		t.Fatalf("joined call phase %v", joined.State())
	}
	if len(*sent) != 2 {
		t.Fatalf("sent %d nodes, want the lobby then the accept", len(*sent))
	}
	lobby, node := (*sent)[0], (*sent)[1]
	if lobby.Attrs["to"] != types.NewJID("GCALL", "call") || lobby.GetChildren()[0].Tag != "lobby" ||
		lobby.GetChildren()[0].Attrs["call-id"] != "GCALL" {
		t.Fatalf("join opened with %v", lobby)
	}
	if node.Attrs["to"] != types.NewJID("GCALL", "call") || node.GetChildren()[0].Tag != "accept" {
		t.Fatalf("join sent %v", node)
	}
	if len(eng.c.JoinableCalls()) != 0 {
		t.Fatal("a joined call is still listed as joinable")
	}
	if _, err = eng.c.JoinOngoingCall(context.Background(), "GCALL", false); err == nil {
		t.Fatal("joined the same call twice")
	}
}

func TestJoinableCallsAgeOut(t *testing.T) {
	eng, call, _ := testEngineWithGroupInvite("GCALL")
	_ = call.Reject()
	if got := eng.joinableSnapshot(time.Now().Add(joinableMaxAge + time.Minute)); len(got) != 0 {
		t.Fatalf("stale joinable call kept: %+v", got)
	}
}

func TestOfflineGroupOfferIsJoinableUntilTheCallEnds(t *testing.T) {
	eng, _ := testEngineWithIncomingCall("OTHER")
	delete(eng.calls, "OTHER")
	var rang bool
	eng.c.OnIncomingCall(func(*Call) { rang = true })
	ev := &events.CallOffer{BasicCallMeta: types.BasicCallMeta{
		CallID: "GCALL", CallCreator: creatorJID(), Offline: true, Timestamp: time.Now().Add(-time.Minute),
	}}
	eng.noteOfflineJoinable(ev, groupCallUpdate{
		CallID: "GCALL", CallCreator: creatorJID(), Joinable: true, Media: "video",
		GroupJID:     types.NewJID("120363000000000001", types.GroupServer),
		Participants: []groupCallParticipant{{JID: creatorJID(), State: "connected"}},
	}, false)
	got := eng.c.JoinableCalls()
	if rang || len(got) != 1 || !got[0].Video || got[0].Connected != 1 || got[0].GroupJID.IsEmpty() {
		t.Fatalf("joinable after offline offer = %+v (rang %t)", got, rang)
	}

	// The terminate that ended its ringing leaves it joinable; a later one ends it.
	eng.onJoinableTerminate("GCALL", "timeout", false)
	if len(eng.c.JoinableCalls()) != 1 {
		t.Fatal("ring-timeout terminate dropped the offline call")
	}
	eng.onJoinableTerminate("GCALL", "", false)
	if len(eng.c.JoinableCalls()) != 0 {
		t.Fatal("offline call still joinable after it ended")
	}
}

func TestOfflineGroupOfferWithNobodyInItIsNotJoinable(t *testing.T) {
	eng, _ := testEngineWithIncomingCall("OTHER")
	ev := &events.CallOffer{BasicCallMeta: types.BasicCallMeta{CallID: "GCALL", CallCreator: creatorJID(), Offline: true}}
	eng.noteOfflineJoinable(ev, groupCallUpdate{CallID: "GCALL", Joinable: true}, false)
	if len(eng.c.JoinableCalls()) != 0 {
		t.Fatal("empty offline call became joinable")
	}
}

func TestGroupTerminatesThatDoNotEndOurCall(t *testing.T) {
	callJID := types.NewJID("GROUP", "call")
	peer := types.NewADJID("200", 0, 0)
	peer.Server = types.HiddenUserServer
	cases := []struct {
		name  string
		from  types.JID
		attrs waBinary.Attrs
		want  string
	}{
		{"peer's one-to-one terminate", peer, waBinary.Attrs{}, "one_to_one_terminate"},
		{"older transaction", callJID, waBinary.Attrs{"transaction-id": "4", "reason": "group_call_ended"}, "out_of_order"},
		{"call ended", callJID, waBinary.Attrs{"transaction-id": "6", "reason": "group_call_ended"}, ""},
		{"joinable", callJID, waBinary.Attrs{"transaction-id": "6", "joinable": "1"}, "joinable_while_in_call"},
		{"taken by our other device", callJID, waBinary.Attrs{"transaction-id": "6", "joinable": "1", "reason": "accepted_elsewhere"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng, call, creator := testGroupEngine("GROUP")
			eng.calls["GROUP"].groupUpdate = &groupCallUpdate{CallID: "GROUP", CallCreator: creator, TransactionID: 5}
			call.setPhase(CallPhaseActive)
			attrs := waBinary.Attrs{"call-id": "GROUP", "call-creator": creator}
			for k, v := range tc.attrs {
				attrs[k] = v
			}
			action := waBinary.Node{Tag: "terminate", Attrs: attrs}
			node := waBinary.Node{Tag: "call", Attrs: waBinary.Attrs{"from": tc.from, "id": "T"}, Content: []waBinary.Node{action}}
			if got := eng.groupTerminateIgnored(&node, &action); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
	eng, call, creator := testGroupEngine("GROUP")
	call.setPhase(CallPhaseRinging)
	action := waBinary.Node{Tag: "terminate", Attrs: waBinary.Attrs{"call-id": "GROUP", "call-creator": creator, "joinable": "1"}}
	node := waBinary.Node{Tag: "call", Attrs: waBinary.Attrs{"from": peer, "id": "T"}, Content: []waBinary.Node{action}}
	if got := eng.groupTerminateIgnored(&node, &action); got != "" {
		t.Fatalf("a ringing group call ignored a terminate: %q", got)
	}
}

func TestOneToOneTerminateFromThePeersOtherDeviceIsIgnored(t *testing.T) {
	eng, call := testEngineWithOutgoingCallToDevices(nil)
	m := eng.calls["CID"]
	answering := peerJID()
	answering.Device = 21
	m.peerLID = answering.String()
	call.markPeerAccepted()
	call.setPhase(CallPhaseActive)
	terminate := func(from types.JID, reason string) string {
		action := waBinary.Node{Tag: "terminate", Attrs: waBinary.Attrs{"call-id": "CID", "call-creator": creatorJID()}}
		if reason != "" {
			action.Attrs["reason"] = reason
		}
		node := waBinary.Node{Tag: "call", Attrs: waBinary.Attrs{"from": from, "id": "T"}, Content: []waBinary.Node{action}}
		return eng.oneToOneTerminateIgnored(&node, &action)
	}
	phone := peerJID()
	phone.Device = 0
	if got := terminate(phone, ""); got != "other_peer_device" {
		t.Fatalf("terminate from the peer's phone: %q", got)
	}
	if got := terminate(answering, ""); got != "" {
		t.Fatalf("terminate from the answering device ignored: %q", got)
	}
	if got := terminate(phone, "accepted_elsewhere"); got != "" {
		t.Fatalf("accepted_elsewhere ignored: %q", got)
	}
}

func TestEndedGroupOfferEndsJoinableCallWithoutRinging(t *testing.T) {
	eng, _ := testEngineWithIncomingCall("OTHER")
	delete(eng.calls, "OTHER")
	var rang bool
	eng.c.OnIncomingCall(func(*Call) { rang = true })
	eng.noteOfflineJoinable(&events.CallOffer{BasicCallMeta: types.BasicCallMeta{
		CallID: "GCALL", CallCreator: creatorJID(), Offline: true, Timestamp: time.Now(),
	}}, groupCallUpdate{
		CallID: "GCALL", CallCreator: creatorJID(), Joinable: true, Media: "audio",
		Participants: []groupCallParticipant{{JID: creatorJID(), State: "connected"}},
	}, false)
	if len(eng.c.JoinableCalls()) != 1 {
		t.Fatal("setup: offline call not joinable")
	}
	eng.onOffer(&events.CallOffer{
		BasicCallMeta: types.BasicCallMeta{CallID: "GCALL", CallCreator: creatorJID(), Timestamp: time.Now()},
		Data:          &waBinary.Node{Tag: "offer", Attrs: waBinary.Attrs{"call-id": "GCALL", "call-creator": creatorJID(), "is_call_ended": "1"}},
		Ended:         true,
	})
	if rang || eng.calls["GCALL"] != nil {
		t.Fatalf("ended offer rang (%t) or made call state", rang)
	}
	if len(eng.c.JoinableCalls()) != 0 {
		t.Fatal("call still joinable after its ended offer")
	}
}

func TestCheckOngoingCallsQueriesAndDropsEndedCalls(t *testing.T) {
	eng, _, sent := testEngineWithGroupInvite("OTHER")
	delete(eng.calls, "OTHER")
	roster := groupCallUpdate{
		CallID: "GCALL", CallCreator: creatorJID(), Joinable: true, Media: "audio",
		Participants: []groupCallParticipant{{JID: creatorJID(), State: "connected"}},
	}
	eng.noteOfflineJoinable(&events.CallOffer{BasicCallMeta: types.BasicCallMeta{
		CallID: "GCALL", CallCreator: creatorJID(), Offline: true, Timestamp: time.Now(),
	}}, roster, false)
	eng.c.CheckOngoingCalls(context.Background())
	if len(*sent) != 1 {
		t.Fatalf("sent %d stanzas, want one lobby query", len(*sent))
	}
	q := (*sent)[0]
	lobby := q.GetChildren()[0]
	if lobby.Tag != "lobby" || lobby.Attrs["query"] != "1" || lobby.Attrs["call-id"] != "GCALL" {
		t.Fatalf("query = %v", q)
	}
	id, _ := q.Attrs["id"].(string)
	eng.onCallAck(&waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{"class": "call", "type": "lobby", "id": id, "error": "404"}})
	if len(eng.c.JoinableCalls()) != 0 {
		t.Fatal("call still joinable after the server refused the lobby query")
	}
}

func TestRestoredJoinableCallsAreListedAndChecked(t *testing.T) {
	eng, _ := testEngineWithOutgoingCall()
	eng.c.wa = whatsmeow.NewClient(&store.Device{}, waLog.Noop)
	creator := types.NewJID("111111111111111", types.HiddenUserServer)
	now := time.Now()
	var listed [][]JoinableCall
	eng.onJoinable = func(list []JoinableCall) { listed = append(listed, list) }
	eng.restoreJoinable([]JoinableCall{
		{CallID: "GOING", Creator: creator, Connected: 2, Seen: now},
		{CallID: "OLD", Creator: creator, Connected: 2, Seen: now.Add(-joinableMaxAge - time.Minute)},
		{CallID: "CID", Creator: creator, Seen: now}, // the call we are in
		{CallID: "NOCREATOR", Seen: now},
	})
	if len(listed) != 1 || len(listed[0]) != 1 || listed[0][0].CallID != "GOING" {
		t.Fatalf("listed %+v, want only GOING", listed)
	}
	var query waBinary.Node
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error { query = node; return nil }
	eng.checkOngoingCalls(context.Background())
	if query.Tag == "" || query.GetChildren()[0].Tag != "lobby" {
		t.Fatalf("sent %v, want a lobby query for the restored call", query)
	}
	eng.onCallAck(&waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{"class": "call", "type": "lobby", "id": query.Attrs["id"], "error": "404"}})
	if last := listed[len(listed)-1]; len(last) != 0 {
		t.Fatalf("still listed after the server said it's over: %+v", last)
	}
}

func TestOngoingCallReminderReachesTheApp(t *testing.T) {
	eng, _ := testEngineWithOutgoingCall()
	var got []CallReminder
	eng.onReminder = func(r CallReminder) { got = append(got, r) }
	person := func(user string) waBinary.Node {
		return waBinary.Node{Tag: "user", Attrs: waBinary.Attrs{"jid": types.NewJID(user, types.HiddenUserServer), "state": "connected"}}
	}
	creator := types.NewJID("111111111111111", types.HiddenUserServer)
	// The shape of the one received on 2026-12-28.
	node := &waBinary.Node{Tag: "call", Attrs: waBinary.Attrs{"from": types.NewJID("G1", "call"), "id": "1"}, Content: []waBinary.Node{{
		Tag: "reminder", Attrs: waBinary.Attrs{"call-id": "G1", "call-creator": creator, "ts": "1798473151473"},
		Content: []waBinary.Node{{
			Tag:     "group_info",
			Attrs:   waBinary.Attrs{"call-id": "G1", "call-creator": creator, "media": "audio", "transaction-id": "26", "connected-limit": "32"},
			Content: []waBinary.Node{person("111111111111111"), person("222222222222222")},
		}},
	}}}
	eng.onCallRaw(node)
	if len(got) != 1 || got[0].CallID != "G1" || got[0].Type != CallReminderLegacy || got[0].LinkToken != "" || len(got[0].Participants) != 2 {
		t.Fatalf("reminders = %+v", got)
	}
	if want := time.UnixMilli(1798473151473); !got[0].Time.Equal(want) {
		t.Fatalf("time = %v, want %v", got[0].Time, want)
	}
}

// Live call 26A57989 of 2026-12-28: placed 1:1, grown to three people, left by
// us while the other two stayed. It never came up as an ongoing call.
func TestLeavingAGrownCallKeepsItJoinable(t *testing.T) {
	eng, call, _ := testEngineWithGroupInvite("GCALL")
	self := types.NewJID("111", types.HiddenUserServer)
	m := eng.calls["GCALL"]
	m.selfLID, m.creator, m.direction = self.String(), self, CallDirectionOutgoing
	m.groupUpdate.Joinable, m.groupUpdate.GroupJID = false, types.EmptyJID
	m.groupUpdate.Participants = append(m.groupUpdate.Participants, groupCallParticipant{JID: self, State: "connected"})
	call.setPhase(CallPhaseActive)
	// The answer to our 1:1 offer.
	eng.onRelay("GCALL", &waBinary.Node{Tag: "ack", Content: []waBinary.Node{{
		Tag: "relay", Attrs: waBinary.Attrs{"joinable": "1"},
	}}})
	if err := call.Hangup(); err != nil {
		t.Fatal(err)
	}
	if got := eng.c.JoinableCalls(); len(got) != 1 || got[0].Connected != 2 || len(got[0].Others) != 2 {
		t.Fatalf("after leaving: %+v, want the call with the two who stayed", got)
	}
	// What the server sends 0.3 s later: us as invited, and no joinable="1".
	stayed := groupCallUpdate{CallID: "GCALL", TransactionID: 15, Participants: []groupCallParticipant{
		{JID: self, State: "invited"}, {JID: peerJID(), State: "connected"},
	}}
	if !eng.onJoinableGroupUpdate(stayed) {
		t.Fatal("the roster after leaving wasn't consumed")
	}
	if got := eng.c.JoinableCalls(); len(got) != 1 || got[0].Connected != 1 {
		t.Fatalf("after the server's roster: %+v, want the call still listed", got)
	}

	joined, err := eng.c.JoinOngoingCall(context.Background(), "GCALL", false)
	if err != nil {
		t.Fatal(err)
	}
	if joined.Peer().User != peerJID().User && eng.isOwnUser(joined.Peer()) {
		t.Fatalf("back in our own call with %s as the peer", joined.Peer())
	}
	// Leaving once more lists it once more.
	m = eng.calls["GCALL"]
	m.groupUpdate = &stayed
	joined.setPhase(CallPhaseActive)
	if err := joined.Hangup(); err != nil {
		t.Fatal(err)
	}
	if got := eng.c.JoinableCalls(); len(got) != 1 {
		t.Fatalf("after leaving again: %+v", got)
	}
}
