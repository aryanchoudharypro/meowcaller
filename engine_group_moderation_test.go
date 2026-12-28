package meowcaller

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
)

func activeGroupCall(t *testing.T) (*engine, *Call, func() []string) {
	t.Helper()
	eng, call, sent := testEngineWithGroupInvite("GCALL")
	call.setPhase(CallPhaseActive)
	return eng, call, func() []string {
		var tags []string
		for _, n := range *sent {
			for _, c := range n.GetChildren() {
				tags = append(tags, c.Tag)
			}
		}
		return tags
	}
}

func TestRequestPeerMuteSendsToTheParticipant(t *testing.T) {
	eng, call, _ := activeGroupCall(t)
	var to types.JID
	var state string
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		to, _ = node.Attrs["to"].(types.JID)
		state = node.GetChildren()[0].AttrGetter().OptionalString("request-state")
		return nil
	}
	if err := call.RequestPeerMute(context.Background(), peerJID().String()); err != nil {
		t.Fatal(err)
	}
	if to.User != peerJID().User || state != "1" {
		t.Fatalf("mute request to %v with request-state %q", to, state)
	}
	if err := call.RequestPeerMute(context.Background(), "999@lid"); err == nil {
		t.Fatal("asked someone outside the call to mute")
	}
}

func TestOnlyLinkCreatorCanRemove(t *testing.T) {
	eng, call, tags := activeGroupCall(t)
	if call.CanRemoveParticipants() {
		t.Fatal("a plain group call offered remove")
	}
	m := eng.calls["GCALL"]
	m.link = true
	m.creator = types.NewJID("111", types.HiddenUserServer)
	m.selfLID = "111@lid"
	m.groupUpdate.Participants = append(m.groupUpdate.Participants, groupCallParticipant{JID: m.creator, State: "connected"})
	if !call.CanRemoveParticipants() {
		t.Fatal("link creator can't remove")
	}
	if err := call.RemoveParticipant(context.Background(), peerJID().String()); err != nil {
		t.Fatal(err)
	}
	if got := tags(); len(got) == 0 || got[len(got)-1] != "remove_user" {
		t.Fatalf("sent %v, want remove_user", got)
	}
}

func TestMuteRequestMutesUs(t *testing.T) {
	eng, call, _ := activeGroupCall(t)
	got := make(chan types.JID, 1)
	call.OnMuteRequested(func(by types.JID) { got <- by })
	eng.onMuteRequest("GCALL", peerJID(), "1")
	select {
	case by := <-got:
		if by.User != peerJID().User {
			t.Fatalf("muted by %v", by)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("mute request ignored")
	}
	if !call.IsMuted() {
		t.Fatal("still unmuted after a mute request")
	}
}

func TestWaitingRoomAdminCanRemove(t *testing.T) {
	eng, call, _ := activeGroupCall(t)
	eng.calls["GCALL"].link = true
	if call.CanRemoveParticipants() {
		t.Fatal("a link call guest who isn't an admin can remove")
	}
	call.setWaitingRoomState(WaitingRoomState{IsAdmin: true, TransactionID: 1})
	if !call.CanRemoveParticipants() {
		t.Fatal("a waiting-room admin can't remove")
	}
}

func TestMuteRequestRefusedWhenMutedOrPending(t *testing.T) {
	eng, call, _ := activeGroupCall(t)
	sends := 0
	eng.sendCallNode = func(context.Context, waBinary.Node) error { sends++; return nil }
	if err := call.RequestPeerMute(context.Background(), peerJID().String()); err != nil {
		t.Fatal(err)
	}
	if err := call.RequestPeerMute(context.Background(), peerJID().String()); err != ErrMuteRequestPending {
		t.Fatalf("second request: %v, want pending", err)
	}
	changes := make(chan bool, 2)
	call.OnParticipantMuteState(func(user types.JID, muted bool) {
		if user.User == peerJID().User {
			changes <- muted
		}
	})
	if !eng.onParticipantMuteV2("GCALL", peerJID(), true) {
		t.Fatal("group mute_v2 not taken as a participant's")
	}
	if !call.ParticipantMuted(peerJID().String()) || !<-changes {
		t.Fatal("participant not marked muted")
	}
	if err := call.RequestPeerMute(context.Background(), peerJID().String()); err != ErrPeerAlreadyMuted {
		t.Fatalf("request to a muted participant: %v", err)
	}
	eng.onParticipantMuteV2("GCALL", peerJID(), false)
	if call.ParticipantMuted(peerJID().String()) || <-changes {
		t.Fatal("participant still muted")
	}
	if err := call.RequestPeerMute(context.Background(), peerJID().String()); err != nil {
		t.Fatal(err)
	}
	if sends != 2 {
		t.Fatalf("sent %d mute requests, want 2", sends)
	}
}

func TestGroupAckVoipSettingsPickCodec(t *testing.T) {
	eng, call, _ := activeGroupCall(t)
	m := eng.calls["GCALL"]
	m.localCodec, m.codec = AudioCodecMlow, AudioCodecMlow
	call.negotiatedOpus.Store(false)
	ack := &waBinary.Node{Tag: "ack", Content: []waBinary.Node{
		{Tag: "group_info"},
		{Tag: "voip_settings", Attrs: waBinary.Attrs{"uncompressed": "1"}, Content: []byte(`{"options":{"use_mlow_codec_v1":"false"}}`)},
	}}
	eng.applyGroupAckVoipSettings("GCALL", ack)
	if m.codec != AudioCodecOpus || !call.sendsStandardOpus() {
		t.Fatalf("codec %v after the group ack, want opus", m.codec)
	}
}

func TestNewParticipantIsToldOurMuteState(t *testing.T) {
	eng, _, _ := activeGroupCall(t)
	var sent []string
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		to, _ := node.Attrs["to"].(types.JID)
		kid := node.GetChildren()[0]
		if kid.Tag == "transport" {
			sent = append(sent, kid.Tag+">"+to.User+":"+kid.AttrGetter().OptionalString("transport-message-type"))
			return nil
		}
		sent = append(sent, kid.Tag+">"+to.User+":"+kid.AttrGetter().OptionalString("mute-state"))
		return nil
	}
	m := eng.calls["GCALL"]
	m.selfLID = "111@lid"
	m.groupUpdate.Participants = []groupCallParticipant{
		{JID: types.NewJID("111", types.HiddenUserServer), State: "connected"},
		{JID: peerJID(), State: "connected"},
		{JID: creatorJID(), State: "invited"},
	}
	eng.announceMuteToNewPeers("GCALL")
	if len(sent) != 2 || sent[0] != "mute_v2>"+peerJID().User+":0" || sent[1] != "transport>"+peerJID().User+":4" {
		t.Fatalf("sent %v", sent)
	}
	eng.announceMuteToNewPeers("GCALL")
	if len(sent) != 2 {
		t.Fatalf("told the same participant twice: %v", sent)
	}
}

func TestOnlySetupAckErrorsEndTheCall(t *testing.T) {
	for ackType, want := range map[string]bool{
		"": true, "offer": true, "accept": true, "preaccept": true,
		"video": false, "mute_v2": false, "relaylatency": false, "terminate": false,
	} {
		if got := callAckErrorEndsCall(ackType); got != want {
			t.Errorf("callAckErrorEndsCall(%q) = %v, want %v", ackType, got, want)
		}
	}
}

func TestGroupCallStaysJoinableAcrossRosters(t *testing.T) {
	first := groupCallUpdate{CallID: "GROUP", TransactionID: 9, Joinable: true}
	later := groupCallUpdate{CallID: "GROUP", TransactionID: 32}
	merged, outcome := mergeGroupUpdate(&first, later)
	if outcome != groupUpdateApplied || !merged.Joinable {
		t.Fatalf("merged = %+v outcome = %v, want a joinable applied roster", merged, outcome)
	}
}

// groupVideoStates records every <video> we send: address, state and dec.
func groupVideoStates(eng *engine) *[]string {
	sent := &[]string{}
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		if kid := node.GetChildren()[0]; kid.Tag == "video" {
			to, _ := node.Attrs["to"].(types.JID)
			ag := kid.AttrGetter()
			*sent = append(*sent, to.Server+":"+ag.OptionalString("state")+":"+ag.OptionalString("dec")+ag.OptionalString("voip_settings"))
		}
		return nil
	}
	eng.calls["GCALL"].selfLID = "111@lid"
	eng.calls["GCALL"].from = types.NewJID("GCALL", "call")
	eng.calls["GCALL"].groupUpdate.Participants = []groupCallParticipant{
		{JID: types.NewJID("111", types.HiddenUserServer), State: "connected"},
		{JID: peerJID(), State: "connected"},
	}
	return sent
}

func wantStates(t *testing.T, when string, sent *[]string, want ...string) {
	t.Helper()
	if !slices.Equal(*sent, want) {
		t.Fatalf("%s: sent %v, want %v", when, *sent, want)
	}
	*sent = nil
}

// Live call 0A3ABDAC of 2026-12-28: every camera after the first was refused
// with a 403, and nobody heard that one went off.
func TestGroupCallVideoUsesTheGroupSignaling(t *testing.T) {
	eng, call, _ := activeGroupCall(t)
	sent := groupVideoStates(eng)
	m := eng.calls["GCALL"]
	m.groupUpdate.Media = "audio"
	if err := call.StartVideo(); err != nil {
		t.Fatalf("StartVideo: %v", err)
	}
	if !m.localVideo || m.videoGate {
		t.Fatalf("localVideo=%v videoGate=%v, want our video on with no gate", m.localVideo, m.videoGate)
	}
	wantStates(t, "first camera of a voice call", sent, "call:3:H264")
	if err := call.SetVideoEnabled(false); err != nil {
		t.Fatalf("SetVideoEnabled(false): %v", err)
	}
	wantStates(t, "camera off before the call became a video call", sent)

	m.groupUpdate.Media = "video"
	eng.announceCameraOffToGroup("GCALL")
	wantStates(t, "the call became a video call with our camera off", sent, "call:6:")
	if err := call.SetVideoEnabled(true); err != nil {
		t.Fatalf("SetVideoEnabled(true): %v", err)
	}
	eng.announceCameraOffToGroup("GCALL")
	wantStates(t, "camera on in a video call", sent, "call:1:")
	if err := call.StopVideo(); err != nil {
		t.Fatalf("StopVideo: %v", err)
	}
	wantStates(t, "camera off in a video call", sent, "call:6:")
	m.groupUpdate.Participants = m.groupUpdate.Participants[:1]
	eng.announceCameraOffToGroup("GCALL")
	wantStates(t, "alone in the call", sent)
}

func TestRejoinedParticipantsCameraStatesAreNotStale(t *testing.T) {
	eng, _, _ := activeGroupCall(t)
	m := eng.calls["GCALL"]
	m.videoTxnIn = map[string]uint32{"184": 2, "186": 3}
	left := groupCallUpdate{Participants: []groupCallParticipant{
		{JID: types.NewJID("184", types.HiddenUserServer), State: "invited"},
		{JID: types.NewJID("186", types.HiddenUserServer), State: "connected"},
	}}
	m.forgetAbsentVideoTxnsLocked(left)
	if _, kept := m.videoTxnIn["184"]; kept || m.videoTxnIn["186"] != 3 {
		t.Fatalf("videoTxnIn = %v, want only the one still connected", m.videoTxnIn)
	}
}

func TestRefusedMuteStateGoesToTheNewParticipantOnceMore(t *testing.T) {
	eng, _, _ := activeGroupCall(t)
	var ids []string
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		if node.GetChildren()[0].Tag == "mute_v2" {
			ids = append(ids, node.Attrs["id"].(string))
		}
		return nil
	}
	eng.calls["GCALL"].selfLID = "111@lid"
	eng.calls["GCALL"].groupUpdate.Participants = []groupCallParticipant{
		{JID: types.NewJID("111", types.HiddenUserServer), State: "connected"},
		{JID: peerJID(), State: "connected"},
	}
	eng.announceMuteToNewPeers("GCALL")
	if len(ids) != 1 {
		t.Fatalf("sent %v", ids)
	}
	announce, ok := eng.muteAnnounces[ids[0]]
	if !ok {
		t.Fatal("the mute state isn't waiting for its answer")
	}
	eng.resendMuteAnnounce(announce)
	if len(ids) != 2 {
		t.Fatalf("sent %d mute states after a refusal, want 2", len(ids))
	}
	if _, again := eng.muteAnnounces[ids[1]]; again {
		t.Fatal("a second refusal would be answered too")
	}
}

func TestStopRingingSendsPeerStateAndWaitsForTheServer(t *testing.T) {
	target := types.NewJID("333333333333333", types.HiddenUserServer)
	roster := func(state string) groupCallUpdate {
		return groupCallUpdate{CallID: "CID", TransactionID: 5, Participants: []groupCallParticipant{{JID: target, State: state}}}
	}
	ack := func(id any, errCode string) *waBinary.Node {
		attrs := waBinary.Attrs{"class": "call", "type": "peer_state", "id": id}
		if errCode != "" {
			attrs["error"] = errCode
		}
		return &waBinary.Node{Tag: "ack", Attrs: attrs}
	}
	settle := func(eng *engine, state string) {
		eng.mu.Lock()
		eng.settleStopRingsLocked(roster(state))
		eng.mu.Unlock()
	}
	for _, tc := range []struct {
		name   string
		answer func(eng *engine, id any)
		check  func(error) bool
	}{
		{"acknowledged", func(eng *engine, id any) { eng.onCallAck(ack(id, "")) }, func(err error) bool { return err == nil }},
		{"refused", func(eng *engine, id any) { eng.onCallAck(ack(id, "403")) }, func(err error) bool { return err != nil }},
		{"off the roster", func(eng *engine, _ any) { settle(eng, "cancel_offer") }, func(err error) bool { return err == nil }},
		{"answered", func(eng *engine, _ any) { settle(eng, "connected") }, func(err error) bool { return errors.Is(err, ErrParticipantAnswered) }},
		{"still ringing", func(eng *engine, _ any) { settle(eng, "receipt") }, func(err error) bool { return errors.Is(err, context.DeadlineExceeded) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng, call := testEngineWithOutgoingCall()
			eng.c.wa = whatsmeow.NewClient(&store.Device{}, waLog.Noop)
			var sent waBinary.Node
			eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
				sent = node
				tc.answer(eng, node.Attrs["id"])
				return nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			if err := call.StopRinging(ctx, "333333333333333:4@lid"); !tc.check(err) {
				t.Fatalf("StopRinging = %v", err)
			}
			action := sent.GetChildren()[0]
			if user := action.GetChildren()[0]; action.Tag != "peer_state" || user.Attrs["jid"] != target || user.Attrs["state"] != "cancel_offer" {
				t.Fatalf("sent %v", sent)
			}
			if len(eng.stopRings) != 0 {
				t.Fatalf("%d requests left", len(eng.stopRings))
			}
		})
	}
}
