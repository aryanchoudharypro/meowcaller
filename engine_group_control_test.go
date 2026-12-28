package meowcaller

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/purpshell/meowcaller/signaling"
	"github.com/rs/zerolog"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

func testGroupEngine(callID string) (*engine, *Call, types.JID) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/676ebee3eca513b5348fab36cae5c560cc791238/datasheets/voip-group-invite-accept.md#L26-L45
	creator := types.NewJID("100", types.HiddenUserServer)
	client := &Client{log: zerolog.Nop()}
	eng := &engine{c: client, calls: make(map[string]*engineCall)}
	client.eng = eng
	call := &Call{
		eng: eng, id: callID, peer: creator, phase: CallPhaseRinging,
		groupState: &GroupCallState{},
	}
	eng.calls[callID] = &engineCall{
		call: call, group: true, creator: creator,
		from: types.NewJID(callID, "call"), direction: CallDirectionIncoming,
	}
	return eng, call, creator
}

func TestGroupAnswerSendsImmediateCallScopedAccept(t *testing.T) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/676ebee3eca513b5348fab36cae5c560cc791238/datasheets/voip-group-invite-accept.md#L26-L45
	eng, call, creator := testGroupEngine("GROUP")
	var sent waBinary.Node
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		sent = node
		return nil
	}

	if err := call.Answer(); err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if call.State() != CallPhaseConnecting {
		t.Fatalf("phase = %d, want connecting", call.State())
	}
	if sent.AttrGetter().JID("to") != types.NewJID("GROUP", "call") {
		t.Fatalf("accept target = %s, want GROUP@call", sent.AttrGetter().JID("to"))
	}
	children := sent.GetChildren()
	if len(children) != 1 || children[0].Tag != "accept" {
		t.Fatalf("accept envelope = %#v", sent)
	}
	attrs := children[0].AttrGetter()
	if attrs.String("call-id") != "GROUP" || attrs.JID("call-creator") != creator {
		t.Fatalf("accept identity = %#v", children[0].Attrs)
	}
	if eng.calls["GROUP"].acceptPending {
		t.Fatal("group accept was incorrectly deferred to mute_v2")
	}
}

func TestInitialGroupAckPublishesAuthoritativeRoster(t *testing.T) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/7cb6045001dafd2514f53e85cd8c3e419c13adbe/datasheets/voip-initial-group-call.md#L27-L33
	eng, call, creator := testGroupEngine("GROUP")
	eng.calls["GROUP"].direction = CallDirectionOutgoing
	participant := types.NewJID("200", types.HiddenUserServer)
	device := types.NewADJID("200", 0, 3)
	ack := &waBinary.Node{
		Tag: "ack",
		Attrs: waBinary.Attrs{
			"class": "call", "type": "offer", "id": "REQUEST",
		},
		Content: []waBinary.Node{{
			Tag: "group_info",
			Attrs: waBinary.Attrs{
				"call-id": "GROUP", "call-creator": creator,
				"transaction-id": "7", "connected-limit": "32",
				"media": "audio", "joinable": "1",
			},
			Content: []waBinary.Node{{
				Tag: "user",
				Attrs: waBinary.Attrs{
					"jid": participant, "state": "connected",
				},
				Content: []waBinary.Node{{
					Tag: "device",
					Attrs: waBinary.Attrs{
						"jid": device, "pid": "4",
					},
				}},
			}},
		}},
	}

	eng.onCallAck(ack)

	state, ok := call.GroupState()
	if !ok || state.TransactionID != 7 || len(state.Participants) != 1 {
		t.Fatalf("group state = %#v, present=%v", state, ok)
	}
	got := state.Participants[0]
	if got.JID != participant || got.State != "connected" ||
		len(got.Devices) != 1 || got.Devices[0].PID != 4 || !got.Devices[0].HasPID {
		t.Fatalf("participant state = %#v", got)
	}
}

func TestUnknownCallControlsUpdateHandScreenAndWaitingRoom(t *testing.T) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/36d54857c74e45ccb08f6444a32d2afa13f20be9/datasheets/group-video-reactions.md#L31-L56
	eng, call, creator := testGroupEngine("GROUP")
	participant := types.NewJID("200", types.HiddenUserServer)
	call.setGroupState(GroupCallState{
		TransactionID: 1,
		Participants:  []GroupCallParticipant{{JID: participant}},
	})

	handNode := signaling.BuildRaiseHand(
		"GROUP", types.NewJID("GROUP", "call"), creator, "HAND", true,
	)
	handNode.Attrs["from"] = types.NewJID("GROUP", "call")
	handNode.Attrs["participant"] = participant
	handNode.Attrs["t"] = "1"
	eng.onUnknownCallEvent(&handNode)

	state, _ := call.GroupState()
	if !state.Participants[0].HandRaised {
		t.Fatal("remote hand state was not reflected in the group roster")
	}

	eng.calls["GROUP"].groupUpdate = &groupCallUpdate{
		CallID: "GROUP", CallCreator: creator, Media: "video",
		Participants: []groupCallParticipant{{JID: participant, State: "connected"}},
	}
	screenID := uint32(9)
	screenNode := signaling.BuildScreenShare(
		"GROUP", types.NewJID("GROUP", "call"), creator, "SCREEN",
		signaling.ScreenShareStarted, &screenID,
	)
	screenNode.Attrs["from"] = types.NewJID("GROUP", "call")
	screenNode.Attrs["participant"] = participant
	screenNode.Attrs["t"] = "2"
	eng.onUnknownCallEvent(&screenNode)
	shares := call.ScreenShares()
	if len(shares) != 1 || shares[0].Participant != participant ||
		!shares[0].Active || shares[0].ScreenShareID != screenID {
		t.Fatalf("screen shares = %#v", shares)
	}

	waitingUser := types.NewJID("300", types.HiddenUserServer)
	waitingNode := &waBinary.Node{
		Tag: "call",
		Attrs: waBinary.Attrs{
			"from": types.NewJID("GROUP", "call"), "id": "WAIT", "t": "3",
		},
		Content: []waBinary.Node{{
			Tag: "waiting_room_update",
			Attrs: waBinary.Attrs{
				"call-id": "GROUP", "call-creator": creator,
			},
			Content: []waBinary.Node{{
				Tag: "waiting_room",
				Attrs: waBinary.Attrs{
					"call-id": "GROUP", "call-creator": creator,
					"link-token": "TOKEN", "media": "audio",
					"enabled": "1", "is_admin": "1", "transaction-id": "8",
				},
				Content: []waBinary.Node{{
					Tag: "user",
					Attrs: waBinary.Attrs{
						"jid": waitingUser, "state": "waiting_room_joined",
					},
				}},
			}},
		}},
	}
	eng.onUnknownCallEvent(waitingNode)
	waiting, ok := call.WaitingRoomState()
	if !ok || !waiting.Enabled || !waiting.IsAdmin || waiting.TransactionID != 8 ||
		len(waiting.Users) != 1 || waiting.Users[0].JID != waitingUser {
		t.Fatalf("waiting room = %#v, present=%v", waiting, ok)
	}
}

func TestRawGroupControlSendsTypedAckWithoutUpstreamDoubleHandling(t *testing.T) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/36d54857c74e45ccb08f6444a32d2afa13f20be9/datasheets/group-video-reactions.md#L31-L56
	eng, call, creator := testGroupEngine("GROUP")
	participant := types.NewJID("200", types.HiddenUserServer)
	var sent waBinary.Node
	var order []string
	call.OnHandRaise(func(HandRaiseState) {
		order = append(order, "callback")
	})
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		order = append(order, "ack")
		sent = node
		return nil
	}
	node := signaling.BuildRaiseHand(
		"GROUP", types.NewJID("GROUP", "call"), creator, "HAND", true,
	)
	node.Attrs["from"] = types.NewJID("GROUP", "call")
	node.Attrs["participant"] = participant
	node.Attrs["t"] = "1"

	if !eng.onCallRaw(&node) {
		t.Fatal("known raw group control was passed to upstream for a second handling")
	}
	attrs := sent.AttrGetter()
	if sent.Tag != "ack" || attrs.String("class") != "call" ||
		attrs.String("type") != "user_action" || attrs.String("id") != "HAND" ||
		attrs.JID("participant") != participant {
		t.Fatalf("typed ack = %#v", sent)
	}
	if len(order) != 2 || order[0] != "ack" || order[1] != "callback" {
		t.Fatalf("group control order = %v, want [ack callback]", order)
	}
}

func TestLateGroupUpdateDoesNotRecreateEndedCall(t *testing.T) {
	eng, _, creator := testGroupEngine("GROUP")
	eng.finishCall("GROUP", "test")
	_, outcome := eng.applyGroupUpdate(groupCallUpdate{
		CallID:        "GROUP",
		CallCreator:   creator,
		TransactionID: 1,
	})
	if outcome != groupUpdateStale {
		t.Fatal("late group update was applied")
	}
	eng.mu.Lock()
	_, exists := eng.calls["GROUP"]
	eng.mu.Unlock()
	if exists {
		t.Fatal("late group update recreated a ghost call")
	}
}

func TestDirectCallInviteRosterUsesNegotiatedActiveDevices(t *testing.T) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/1ebd064663ac336ff3d1fc65d9baa974148fe73e/datasheets/voip-group-participant-invite.md#L36-L72
	eng, call, creator := testGroupEngine("DIRECT")
	self := types.NewADJID("100", 0, 14)
	peer := types.NewADJID("200", 0, 3)
	call.setPhase(CallPhaseActive)
	m := eng.calls["DIRECT"]
	m.group = false
	m.groupUpdate = nil
	m.selfLID = self.String()
	m.peerLID = peer.String()
	m.creator = creator
	m.localVideo = true
	m.inviteSelfDevice = groupCallDevice{
		JID: self, CapabilityVersion: 1, Capability: []byte{1, 2, 3},
	}
	m.invitePeerDevice = groupCallDevice{
		JID: peer, CapabilityVersion: 1, Capability: []byte{4, 5, 6},
	}

	gotCreator, participants, video, err := eng.groupInviteRoster("DIRECT")
	if err != nil {
		t.Fatalf("groupInviteRoster: %v", err)
	}
	if gotCreator != creator || !video || len(participants) != 2 {
		t.Fatalf("roster header = (%s, %v, %d)", gotCreator, video, len(participants))
	}
	if participants[0].JID != self.ToNonAD() ||
		participants[0].Devices[0].JID != self ||
		participants[1].JID != peer.ToNonAD() ||
		participants[1].Devices[0].JID != peer {
		t.Fatalf("direct invite roster = %#v", participants)
	}
	m.invitePeerDevice.Capability[0] = 0xff
	if participants[1].Devices[0].Capability[0] != 4 {
		t.Fatal("public signaling roster aliases retained capability bytes")
	}
}

func TestInviteDeviceCapabilityCopiesNegotiatedValue(t *testing.T) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/1ebd064663ac336ff3d1fc65d9baa974148fe73e/datasheets/voip-group-participant-invite.md#L36-L72
	device := types.NewADJID("200", 0, 3)
	raw := []byte{1, 5, 0xf7, 9}
	node := &waBinary.Node{
		Tag: "preaccept",
		Content: []waBinary.Node{{
			Tag: "capability", Attrs: waBinary.Attrs{"ver": "1"}, Content: raw,
		}},
	}
	got, ok := inviteDeviceCapability(device, node)
	if !ok || got.JID != device || got.CapabilityVersion != 1 {
		t.Fatalf("negotiated capability = %#v, present=%v", got, ok)
	}
	raw[0] = 0xff
	if got.Capability[0] != 1 {
		t.Fatal("negotiated capability aliases stanza bytes")
	}
}

func screenShareTestNode(creator, participant types.JID, state signaling.ScreenShareState) *waBinary.Node {
	node := signaling.BuildScreenShare("GROUP", types.NewJID("GROUP", "call"), creator, "SCREEN", state, nil)
	node.Attrs["from"] = types.NewJID("GROUP", "call")
	node.Attrs["participant"] = participant
	return &node
}

func TestRemoteScreenShareNeedsARosterSenderAndAVideoCall(t *testing.T) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/94c53e833805c58c9f5966b08d08c990650a651e/src/handlers/call.rs#L705-L762
	eng, call, creator := testGroupEngine("GROUP")
	lid := types.NewJID("200", types.HiddenUserServer)
	pn := types.NewJID("15550200", types.DefaultUserServer)
	left := types.NewJID("300", types.HiddenUserServer)
	roster := func(media string) *groupCallUpdate {
		return &groupCallUpdate{
			CallID: "GROUP", CallCreator: creator, Media: media,
			Participants: []groupCallParticipant{
				{JID: lid, PN: pn, State: "connected"},
				{JID: left, State: "left"},
			},
		}
	}

	eng.onUnknownCallEvent(screenShareTestNode(creator, lid, signaling.ScreenShareStarted))
	if shares := call.ScreenShares(); len(shares) != 0 {
		t.Fatalf("share accepted before any roster: %#v", shares)
	}

	eng.calls["GROUP"].groupUpdate = roster("audio")
	eng.onUnknownCallEvent(screenShareTestNode(creator, lid, signaling.ScreenShareStarted))
	if shares := call.ScreenShares(); len(shares) != 0 {
		t.Fatalf("share accepted on an audio-only group: %#v", shares)
	}

	eng.calls["GROUP"].groupUpdate = roster("video")
	for _, outsider := range []types.JID{left, types.NewJID("999", types.HiddenUserServer)} {
		eng.onUnknownCallEvent(screenShareTestNode(creator, outsider, signaling.ScreenShareStarted))
		if shares := call.ScreenShares(); len(shares) != 0 {
			t.Fatalf("share accepted from %s: %#v", outsider, shares)
		}
	}

	// A sender known by phone number is recorded under its roster address.
	eng.onUnknownCallEvent(screenShareTestNode(creator, pn, signaling.ScreenShareStarted))
	shares := call.ScreenShares()
	if len(shares) != 1 || shares[0].Participant != lid || !shares[0].Active {
		t.Fatalf("screen shares = %#v", shares)
	}

	// A stop is not held to the video requirement.
	eng.calls["GROUP"].groupUpdate = roster("audio")
	eng.onUnknownCallEvent(screenShareTestNode(creator, lid, signaling.ScreenShareStopped))
	if shares = call.ScreenShares(); len(shares) != 0 {
		t.Fatalf("stop was not applied: %#v", shares)
	}
}

func TestRosterPrunesScreenShares(t *testing.T) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/94c53e833805c58c9f5966b08d08c990650a651e/wacore/src/voip_control/group.rs#L161-L189
	_, call, creator := testGroupEngine("GROUP")
	stays := types.NewJID("200", types.HiddenUserServer)
	leaves := types.NewJID("300", types.HiddenUserServer)
	var stopped []types.JID
	call.OnScreenShare(func(state ScreenShareState) {
		if !state.Active {
			stopped = append(stopped, state.Participant)
		}
	})
	call.dispatchScreenShare(ScreenShareState{Participant: stays, Active: true, Version: 2})
	call.dispatchScreenShare(ScreenShareState{Participant: leaves, Active: true, Version: 2})

	update := groupCallUpdate{
		CallID: "GROUP", CallCreator: creator, Media: "video",
		Participants: []groupCallParticipant{
			{JID: stays, State: "connected"}, {JID: leaves, State: "left"},
		},
	}
	call.pruneScreenShares(update)
	shares := call.ScreenShares()
	if len(shares) != 1 || shares[0].Participant != stays {
		t.Fatalf("screen shares after a participant left = %#v", shares)
	}
	if len(stopped) != 1 || stopped[0] != leaves {
		t.Fatalf("stopped = %v, want only %s", stopped, leaves)
	}

	update.Media = "audio"
	call.pruneScreenShares(update)
	if shares = call.ScreenShares(); len(shares) != 0 {
		t.Fatalf("screen shares after an audio downgrade = %#v", shares)
	}
}

func TestStartScreenShareNeedsAVideoGroupWithLocalVideo(t *testing.T) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/94c53e833805c58c9f5966b08d08c990650a651e/src/client/voip.rs#L1885-L1900
	eng, call, creator := testGroupEngine("GROUP")
	sent := 0
	eng.sendCallNode = func(context.Context, waBinary.Node) error {
		sent++
		return nil
	}
	m := eng.calls["GROUP"]

	if err := call.StartScreenShare(nil); !errors.Is(err, ErrScreenShareNeedsGroupCall) {
		t.Fatalf("without a roster: err = %v", err)
	}
	m.groupUpdate = &groupCallUpdate{CallID: "GROUP", CallCreator: creator, Media: "audio"}
	m.localVideo = true
	if err := call.StartScreenShare(nil); !errors.Is(err, ErrScreenShareNeedsVideo) {
		t.Fatalf("audio-only group: err = %v", err)
	}
	m.groupUpdate.Media = "video"
	m.localVideo = false
	if err := call.StartScreenShare(nil); !errors.Is(err, ErrScreenShareNeedsVideo) {
		t.Fatalf("local video off: err = %v", err)
	}
	m.localVideo, m.videoGate = true, true
	if err := call.StartScreenShare(nil); !errors.Is(err, ErrScreenShareNeedsVideo) {
		t.Fatalf("local video still waiting on the upgrade: err = %v", err)
	}
	if sent != 0 {
		t.Fatalf("sent %d screen-share stanzas for refused starts", sent)
	}
}

func TestConnectedGroupMemberSendsCallHeartbeatUntilTheCallEnds(t *testing.T) {
	eng, _, creator := testGroupEngine("GROUP")
	self := types.NewADJID("300", 0, 48)
	eng.calls["GROUP"].selfLID = self.String()
	heartbeats := make(chan waBinary.Node, 8)
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		if children := node.GetChildren(); len(children) == 1 && children[0].Tag == "heartbeat" {
			heartbeats <- node
		}
		return nil
	}
	update := func(txID uint32, state string) groupCallUpdate {
		return groupCallUpdate{
			CallID: "GROUP", CallCreator: creator, TransactionID: txID, Media: "audio",
			Participants: []groupCallParticipant{{
				JID: self.ToNonAD(), State: state,
				Devices: []groupCallDevice{{JID: self, PID: 0, HasPID: true}},
			}},
		}
	}

	eng.applyGroupUpdate(update(1, "ringing"))
	select {
	case node := <-heartbeats:
		t.Fatalf("heartbeat before joining: %#v", node)
	case <-time.After(50 * time.Millisecond):
	}

	eng.applyGroupUpdate(update(2, "connected"))
	eng.applyGroupUpdate(update(3, "connected"))
	select {
	case node := <-heartbeats:
		action := node.GetChildren()[0]
		if node.Attrs["to"] != types.NewJID("GROUP", "call") || action.Attrs["call-id"] != "GROUP" ||
			action.Attrs["call-creator"] != creator {
			t.Fatalf("heartbeat = %#v", node)
		}
	case <-time.After(time.Second):
		t.Fatal("no heartbeat after joining")
	}
	select {
	case node := <-heartbeats:
		t.Fatalf("second roster started another heartbeat: %#v", node)
	case <-time.After(50 * time.Millisecond):
	}

	eng.mu.Lock()
	running := eng.calls["GROUP"].heartbeatCancel != nil
	eng.mu.Unlock()
	if !running {
		t.Fatal("heartbeat is not tracked on the call")
	}
	eng.finishCall("GROUP", "hangup")
}

func TestOneToOneScreenShareIsAnnouncedToThePeer(t *testing.T) {
	eng, call := testEngineWithIncomingCall("CID")
	var sent []waBinary.Node
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		sent = append(sent, node)
		return nil
	}
	m := eng.calls["CID"]
	m.localVideo = true
	if err := call.StartScreenShare(nil); !errors.Is(err, ErrScreenShareNeedsGroupCall) {
		t.Fatalf("unanswered call: err = %v", err)
	}
	m.acceptSent = true
	m.localVideo = false
	if err := call.StartScreenShare(nil); !errors.Is(err, ErrScreenShareNeedsVideo) {
		t.Fatalf("camera off: err = %v", err)
	}
	if len(sent) != 0 {
		t.Fatalf("sent %d stanzas for refused starts", len(sent))
	}
	m.localVideo = true
	if err := call.StartScreenShare(nil); err != nil {
		t.Fatalf("StartScreenShare: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("sent %d stanzas, want 1", len(sent))
	}
	if to, _ := sent[0].Attrs["to"].(types.JID); to != peerJID() {
		t.Fatalf("to = %v, want the peer %v", sent[0].Attrs["to"], peerJID())
	}
	share := sent[0].GetChildren()[0]
	if share.Tag != "screen_share" || share.Attrs["screenshare_state"] != "1" || share.Attrs["version"] != "2" {
		t.Fatalf("screen_share = %+v", share)
	}
}

func TestEncRekeyIsAnsweredWithAReceiptNotAnAck(t *testing.T) {
	eng, _, creator := testGroupEngine("GROUP")
	from := types.NewADJID("200", 0, 3)
	from.Server = types.HiddenUserServer
	var sent []waBinary.Node
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		sent = append(sent, node)
		return nil
	}
	node := waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"from": from, "id": "REKEY", "t": "1"},
		Content: []waBinary.Node{{
			Tag: "enc_rekey",
			Attrs: waBinary.Attrs{
				"call-id": "GROUP", "call-creator": creator, "transaction-id": "4",
			},
			Content: []waBinary.Node{
				{Tag: "encopt", Attrs: waBinary.Attrs{"keygen": "1"}},
				{Tag: "enc", Attrs: waBinary.Attrs{"type": "msg", "v": "2"}, Content: []byte{1}},
			},
		}},
	}
	if !eng.onCallRaw(&node) {
		t.Fatal("enc_rekey was passed to upstream, which would ack it")
	}
	if len(sent) != 1 {
		t.Fatalf("sent %d stanzas, want one receipt: %#v", len(sent), sent)
	}
	receipt := sent[0]
	attrs := receipt.AttrGetter()
	if receipt.Tag != "receipt" || attrs.JID("to") != from || attrs.String("id") != "REKEY" ||
		attrs.OptionalString("type") != "" {
		t.Fatalf("receipt = %#v", receipt)
	}
	children := receipt.GetChildren()
	if len(children) != 1 || children[0].Tag != "enc_rekey" {
		t.Fatalf("receipt children = %#v", children)
	}
	childAttrs := children[0].AttrGetter()
	if childAttrs.String("call-id") != "GROUP" || childAttrs.JID("call-creator") != creator {
		t.Fatalf("receipt enc_rekey = %#v", children[0])
	}
}

func TestPendingOneToOneVideoGoesToTheGroupOnPromotion(t *testing.T) {
	eng, _ := testEngineWithOutgoingCallToDevices(nil)
	m := eng.calls["CID"]
	m.localVideo, m.videoGate = true, true
	var sent []waBinary.Node
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		sent = append(sent, node)
		return nil
	}
	_, outcome := eng.applyGroupUpdate(groupCallUpdate{
		CallID: "CID", CallCreator: creatorJID(), TransactionID: 1, Media: "video",
	})
	if outcome != groupUpdateApplied {
		t.Fatalf("outcome = %v", outcome)
	}
	if m.videoGate {
		t.Fatal("video still waits for a 1:1 accept after the call became a group call")
	}
	var video *waBinary.Node
	for i := range sent {
		if children := sent[i].GetChildren(); len(children) == 1 && children[0].Tag == "video" {
			video = &sent[i]
		}
	}
	if video == nil {
		t.Fatalf("no group video request sent: %#v", sent)
	}
	if to := video.AttrGetter().JID("to"); to != types.NewJID("CID", "call") {
		t.Fatalf("video request went to %s, want the call", to)
	}
	if state := video.GetChildren()[0].AttrGetter().String("state"); state != strconv.Itoa(signaling.VideoStateEnabled) {
		// The roster is a video one already; the server refuses an upgrade request then.
		t.Fatalf("video state = %s, want our camera on", state)
	}
}

func TestGroupRekeyKeysConnectedParticipantsBeforeTheirPID(t *testing.T) {
	self := types.NewADJID("1", 0, 2)
	inCall := types.NewADJID("2", 0, 5)
	otherDevice := types.NewADJID("2", 0, 0)
	noPIDYet := types.NewADJID("3", 0, 0)
	update := groupCallUpdate{Participants: []groupCallParticipant{
		{JID: self.ToNonAD(), State: "connected", Devices: []groupCallDevice{{JID: self, HasPID: true}}},
		{JID: inCall.ToNonAD(), State: "connected", Devices: []groupCallDevice{
			{JID: inCall, PID: 2, HasPID: true}, {JID: otherDevice},
		}},
		{JID: noPIDYet.ToNonAD(), State: "connected", Devices: []groupCallDevice{{JID: noPIDYet}}},
		{JID: types.NewJID("4", types.HiddenUserServer), State: "invited", Devices: []groupCallDevice{
			{JID: types.NewADJID("4", 0, 0)},
		}},
	}}
	got := groupRekeyRecipients(update, self)
	if len(got) != 2 || got[0] != inCall || got[1] != noPIDYet {
		t.Fatalf("recipients = %v, want [%s %s]", got, inCall, noPIDYet)
	}
}

func TestLonelyTimerRunsOnlyWhileWeAreAloneInTheGroupCall(t *testing.T) {
	eng, _, creator := testGroupEngine("GROUP")
	self := types.NewADJID("300", 0, 48)
	other := types.NewADJID("400", 0, 3)
	m := eng.calls["GROUP"]
	m.selfLID = self.String()
	roster := func(otherState string) *groupCallUpdate {
		return &groupCallUpdate{CallID: "GROUP", CallCreator: creator, Participants: []groupCallParticipant{
			{JID: self.ToNonAD(), State: "connected", Devices: []groupCallDevice{{JID: self, HasPID: true}}},
			{JID: other.ToNonAD(), State: otherState, Devices: []groupCallDevice{{JID: other, HasPID: true}}},
		}}
	}
	m.groupUpdate = roster("connected")
	eng.updateGroupLonelyTimer("GROUP")
	if m.lonelyTimer != nil {
		t.Fatal("lonely timer started with someone else connected")
	}
	m.groupUpdate = roster("left")
	eng.updateGroupLonelyTimer("GROUP")
	if m.lonelyTimer == nil {
		t.Fatal("lonely timer not started once we were alone")
	}
	m.groupUpdate = roster("connected")
	eng.updateGroupLonelyTimer("GROUP")
	if m.lonelyTimer != nil {
		t.Fatal("lonely timer kept running after someone came back")
	}
}

// Someone added to our 1:1 can send its group key before the group update
// that upgrades the call reaches us. The key is kept and installed on the
// upgrade instead of being lost.
func TestGroupKeyBeforeTheUpgradeIsInstalledOnIt(t *testing.T) {
	eng, _ := testEngineWithOutgoingCallToDevices(nil)
	eng.sendCallNode = func(context.Context, waBinary.Node) error { return nil }
	m := eng.calls["CID"]
	key := bytes.Repeat([]byte{0x42}, 32)
	if err := eng.installGroupEpoch("CID", 7, key); err != nil {
		t.Fatalf("early key: %v", err)
	}
	if m.hasGroupEpoch || m.earlyEpochTxID != 7 {
		t.Fatalf("early key installed %t, kept for transaction %d", m.hasGroupEpoch, m.earlyEpochTxID)
	}
	if err := eng.installGroupEpoch("CID", 6, bytes.Repeat([]byte{0x41}, 32)); err != nil || m.earlyEpochTxID != 7 {
		t.Fatalf("an older early key replaced the newer one (err %v, kept %d)", err, m.earlyEpochTxID)
	}
	if _, outcome := eng.applyGroupUpdate(groupCallUpdate{
		CallID: "CID", CallCreator: creatorJID(), TransactionID: 7, Media: "audio",
	}); outcome != groupUpdateApplied {
		t.Fatalf("outcome = %v", outcome)
	}
	if !m.hasGroupEpoch || m.groupEpochTxID != 7 || !bytes.Equal(m.groupRawEpoch, key) {
		t.Fatalf("group key after the upgrade: installed %t transaction %d", m.hasGroupEpoch, m.groupEpochTxID)
	}
	if m.earlyEpoch != nil {
		t.Fatal("the early key was kept after it was installed")
	}
}
