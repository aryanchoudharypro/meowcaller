package meowcaller

import (
	"bytes"
	"context"
	"strconv"
	"testing"

	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
)

func rosterMember(user, state string, device uint16, pid uint32) groupCallParticipant {
	jid := types.JID{User: user, Server: types.HiddenUserServer, Device: device}
	return groupCallParticipant{
		JID: jid.ToNonAD(), State: state,
		Devices: []groupCallDevice{{JID: jid, PID: pid, HasPID: pid != 0}},
	}
}

func groupCallWithRoster(t *testing.T, transactionID uint32, members ...groupCallParticipant) (*engine, *engineCall) {
	t.Helper()
	eng, _, creator := testGroupEngine("G")
	if _, outcome := eng.applyGroupUpdate(groupCallUpdate{
		CallID: "G", CallCreator: creator, TransactionID: transactionID, Media: "audio", Participants: members,
	}); outcome != groupUpdateApplied {
		t.Fatalf("setup outcome = %v", outcome)
	}
	return eng, eng.calls["G"]
}

func lid(user string, device uint16) types.JID {
	return types.JID{User: user, Server: types.HiddenUserServer, Device: device}
}

// Adding someone to a running call: the ack lists them without a PID, then an
// update with the same number adds it. Without that update their audio has no
// receiver.
func TestMediaRosterTakesPIDsFromTheSameTransaction(t *testing.T) {
	self, peer, added := mediaTestJID("1", 2), mediaTestJID("2", 0), mediaTestJID("3", 0)
	registry, err := newParticipantReceiveRegistry("G", iota32(), self.String(), peer.String(), func() participantAudioDecoder {
		return &recordingParticipantDecoder{}
	})
	if err != nil {
		t.Fatal(err)
	}
	eng, m := groupCallWithRoster(t, 6, rosterMember("1", "connected", 2, 1), rosterMember("2", "connected", 0, 2))
	m.groupReceivers = registry
	apply := func(addedPID uint32) groupUpdateApply {
		_, outcome := eng.applyGroupUpdate(groupCallUpdate{
			CallID: "G", CallCreator: m.creator, TransactionID: 7, Media: "audio",
			Participants: []groupCallParticipant{
				rosterMember("1", "connected", 2, 1), rosterMember("2", "connected", 0, 2),
				rosterMember("3", "connected", 0, addedPID),
			},
		})
		return outcome
	}
	if apply(0) != groupUpdateApplied || len(registry.byPID) != 1 {
		t.Fatalf("setup: %d receivers", len(registry.byPID))
	}
	if outcome := apply(3); outcome != groupUpdateApplied {
		t.Fatalf("outcome = %v", outcome)
	}
	if registry.byPID[3] == nil {
		t.Fatalf("no receiver for %s: the added person would never be heard", added)
	}
}

func TestGroupKeyIsOnlySentToActiveDevicesInTheCall(t *testing.T) {
	inCall := rosterMember("2", "connected", 5, 2)
	inCall.PN = types.NewJID("15550002", types.DefaultUserServer)
	inCall.Devices = append(inCall.Devices, groupCallDevice{JID: lid("2", 0)})
	roster := groupCallUpdate{Participants: []groupCallParticipant{
		inCall, rosterMember("3", "terminated", 0, 3), rosterMember("4", "invited", 0, 0),
	}}
	for _, tc := range []struct {
		device types.JID
		want   bool
	}{
		{lid("2", 5), true},
		{types.JID{User: "15550002", Server: types.DefaultUserServer, Device: 5}, true},
		{lid("2", 0), false}, // their other device
		{lid("3", 0), false}, // left the call
		{lid("4", 0), false}, // still ringing
		{lid("9", 0), false}, // never in it
	} {
		if got := isActiveGroupDevice(roster, tc.device); got != tc.want {
			t.Errorf("isActiveGroupDevice(%s) = %t, want %t", tc.device, got, tc.want)
		}
	}
}

func TestGroupKeyOnlyFromAConnectedParticipant(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 32)
	for _, from := range []types.JID{lid("3", 0), lid("9", 0)} {
		eng, m := groupCallWithRoster(t, 7, rosterMember("2", "connected", 0, 2), rosterMember("3", "terminated", 0, 3))
		if err := eng.receiveGroupEpoch("G", 7, from, key); err != nil {
			t.Fatal(err)
		}
		if m.hasGroupEpoch {
			t.Fatalf("a key from %s, not connected, was installed", from)
		}
		if err := eng.receiveGroupEpoch("G", 7, lid("2", 0), key); err != nil || !m.hasGroupEpoch {
			t.Fatalf("a connected participant's key was not installed (err %v)", err)
		}
	}
}

// A key can overtake its roster. It waits for it, and must not block the keys
// that follow if its sender turns out not to be in the call.
func TestGroupKeyWaitsForItsRoster(t *testing.T) {
	early, later := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	next := func(eng *engine, m *engineCall, transactionID uint32) {
		eng.applyGroupUpdate(groupCallUpdate{
			CallID: "G", CallCreator: m.creator, TransactionID: transactionID, Media: "audio",
			Participants: []groupCallParticipant{rosterMember("2", "connected", 0, 2), rosterMember("3", "connected", 0, transactionID+10)},
		})
	}
	eng, m := groupCallWithRoster(t, 7, rosterMember("2", "connected", 0, 2))
	if err := eng.receiveGroupEpoch("G", 9, lid("3", 0), early); err != nil || m.hasGroupEpoch {
		t.Fatalf("early key installed before its roster (err %v)", err)
	}
	next(eng, m, 8)
	if m.hasGroupEpoch {
		t.Fatal("early key installed on an older roster than its own")
	}
	next(eng, m, 9)
	if !m.hasGroupEpoch || m.groupEpochTxID != 9 || !bytes.Equal(m.groupRawEpoch, early) {
		t.Fatal("early key was not installed with its roster")
	}

	eng, m = groupCallWithRoster(t, 7, rosterMember("2", "connected", 0, 2))
	if err := eng.receiveGroupEpoch("G", 4000000000, lid("9", 0), early); err != nil {
		t.Fatal(err)
	}
	if err := eng.receiveGroupEpoch("G", 7, lid("2", 0), later); err != nil || m.groupEpochTxID != 7 {
		t.Fatalf("a stranger's key for a far-off transaction blocked the real one (err %v)", err)
	}
}

func TestRepeatedAndOutdatedRekeyRequests(t *testing.T) {
	eng, _ := groupCallWithRoster(t, 7, rosterMember("2", "connected", 0, 2))
	held := bytes.Repeat([]byte{7}, 32)
	if err := eng.installGroupEpoch("G", 7, held); err != nil {
		t.Fatal(err)
	}
	if key, err := eng.groupEpochToDistribute("G", 7); err != nil || !bytes.Equal(key, held) {
		t.Fatal("a repeated request must send the key already in use")
	}
	if key, err := eng.groupEpochToDistribute("G", 6); err != nil || key != nil {
		t.Fatal("a request older than the current key must be skipped")
	}
	if key, err := eng.groupEpochToDistribute("G", 8); err != nil || len(key) != 32 || bytes.Equal(key, held) {
		t.Fatal("a new request must make a new key")
	}
}

func TestPeopleWhoLeftDoNotFillTheCall(t *testing.T) {
	snapshot := inviteSnapshot()
	for i := 0; len(snapshot.Participants) < groupCallMaxParticipants+3; i++ {
		snapshot.Participants = append(snapshot.Participants, groupCallParticipant{
			JID: types.NewJID("9"+strconv.Itoa(i), types.HiddenUserServer), State: "terminated",
		})
	}
	target := types.NewJID("400", types.HiddenUserServer)
	if _, err := groupInviteOfferRoster(snapshot, target, target, false); err != nil {
		t.Fatalf("people who left kept the call full: %v", err)
	}
}

// The server can ask us for a key on an update that a newer roster overtook.
// Nobody else makes that key, so skipping it leaves the call silent.
func TestLateRekeyRequestIsStillAnswered(t *testing.T) {
	eng, m := groupCallWithRoster(t, 15, rosterMember("1", "connected", 2, 1))
	eng.c.wa = whatsmeow.NewClient(&store.Device{LID: lid("1", 2)}, waLog.Noop)
	eng.sendCallNode = func(context.Context, waBinary.Node) error { return nil }
	update := func(transactionID, relayTransactionID string) {
		attrs := waBinary.Attrs{"call-id": "G", "call-creator": m.creator}
		eng.onUnknownCallEvent(&waBinary.Node{
			Tag: "call", Attrs: waBinary.Attrs{"from": types.NewJID("G", "call"), "id": "S", "t": "1"},
			Content: []waBinary.Node{{Tag: "group_update", Attrs: attrs, Content: []waBinary.Node{
				{Tag: "group_info", Attrs: waBinary.Attrs{
					"media": "audio", "transaction-id": transactionID, "connected-limit": "32", "rekey": "1",
				}, Content: []waBinary.Node{{Tag: "user", Attrs: waBinary.Attrs{"jid": lid("1", 0), "state": "connected"}}}},
				{Tag: "relay", Attrs: waBinary.Attrs{"uuid": "u", "participant_uuid": "p", "transaction-id": relayTransactionID}},
			}}},
		})
	}
	update("13", "5")
	if !m.hasGroupEpoch || m.groupEpochTxID != 13 {
		t.Fatalf("late rekey request: installed %t, transaction %d, want 13", m.hasGroupEpoch, m.groupEpochTxID)
	}
	if m.groupUpdate.TransactionID != 15 {
		t.Fatalf("the late update rolled the roster back to %d", m.groupUpdate.TransactionID)
	}
	key := bytes.Clone(m.groupRawEpoch)
	update("12", "6")
	if m.groupEpochTxID != 13 || !bytes.Equal(m.groupRawEpoch, key) {
		t.Fatal("a request older than the key replaced it")
	}
}
