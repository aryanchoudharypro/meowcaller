package meowcaller

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/purpshell/meowcaller/signaling"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func (e *engine) onUnknownCallEvent(node *waBinary.Node) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/48c2391ce9f7dcc2b3f223f72f1b5f0c627ad943/datasheets/voip-group-update-ingest.md#L105-L148
	envelope, err := signaling.ParseCallControlEnvelope(node)
	if err != nil {
		return
	}
	switch envelope.Action.Tag {
	case "group_update":
		parsed, parseErr := signaling.ParseGroupUpdate(&envelope.Action)
		if parseErr != nil {
			e.c.log.Warn().Err(parseErr).Str("call_id", envelope.CallID).Msg("parse group update failed")
			return
		}
		update := groupCallUpdateFromSignaling(*parsed)
		if e.onJoinableGroupUpdate(update) {
			return
		}
		// Source of truth: WA Web VoIP wasm xITnYFuHrtk handle_group_update (func 13717): an update older than the roster still has its relay and its rekey request handled when it brings a newer relay. The fan-out goes to the committed, PID-stabilized participants.
		committed, outcome := e.applyGroupUpdate(update)
		if outcome == groupUpdateApplied {
			e.announceMuteToNewPeers(update.CallID)
			e.announceCameraOffToGroup(update.CallID)
		}
		if outcome != groupUpdateStale {
			e.sendGroupRelayLatencies(update.CallID)
		}
		if outcome != groupUpdateStale && update.RekeyRequested {
			// The request is for the update's own transaction, which is older than
			// the committed roster's when only its relay was taken.
			committed.TransactionID = update.TransactionID
			if fanoutErr := e.distributeRequestedGroupEpoch(context.Background(), committed); fanoutErr != nil {
				e.c.log.Warn().Err(fanoutErr).Str("call_id", update.CallID).Msg("group rekey fanout failed")
			}
		} else if outcome != groupUpdateStale {
			e.maybeScheduleLinkEpochFallback(update.CallID)
		}
	case "waiting_room_update":
		room, parseErr := signaling.ParseWaitingRoomUpdate(&envelope.Action)
		if parseErr != nil {
			e.c.log.Warn().Err(parseErr).Str("call_id", envelope.CallID).Msg("parse waiting room update failed")
			return
		}
		e.applyWaitingRoomUpdate(*room)
	case "user_action":
		raised, parseErr := signaling.ParseRaiseHand(&envelope.Action)
		if parseErr != nil {
			e.c.log.Warn().Err(parseErr).Str("call_id", envelope.CallID).Msg("parse hand state failed")
			return
		}
		e.dispatchRemoteHandState(envelope, raised)
	case "screen_share":
		screenShare, parseErr := signaling.ParseScreenShare(&envelope.Action)
		if parseErr != nil {
			e.c.log.Warn().Err(parseErr).Str("call_id", envelope.CallID).Msg("parse screen share failed")
			return
		}
		e.dispatchRemoteScreenShare(envelope, *screenShare)
	case "enc_rekey":
		e.c.log.Debug().
			Str("call_id", envelope.CallID).
			Msg("group rekey received")
		// Source of truth: WA Web WAWebHandleVoipCall (bundle 2.3000.1054751086) handles an enc_rekey with NO_ACK: a retry receipt when the decrypt asks for a retry, else a plain enc_rekey receipt.
		err = e.ingestGroupEpoch(context.Background(), envelope)
		if err != nil {
			e.c.log.Warn().Err(err).Str("call_id", envelope.CallID).Msg("group rekey ingest failed")
			if errors.Is(err, errGroupRekeyDecrypt) && e.requestGroupEpochRetry(node, envelope) {
				return
			}
		} else {
			e.c.log.Debug().
				Str("call_id", envelope.CallID).
				Msg("group rekey installed")
		}
		e.sendEncRekeyReceipt(node, envelope)
	}
}

func (e *engine) applyWaitingRoomUpdate(room signaling.WaitingRoom) {
	// Source of truth: https://github.com/tulir/whatsmeow/blob/3775fbadf88fdf44ada62ae5c5db5d7cc6f26259/call_link.go#L388-L441
	state := WaitingRoomState{
		Enabled: room.Enabled, IsAdmin: room.IsAdmin,
		TransactionID: room.TransactionID,
		Users:         make([]WaitingRoomUser, len(room.Users)),
	}
	for i, user := range room.Users {
		state.Users[i] = WaitingRoomUser{
			JID: user.JID, PN: user.PN, State: user.State,
			PushName: user.PushName, Guest: user.Guest,
		}
	}
	e.mu.Lock()
	m := e.calls[room.CallID]
	if m != nil && m.call != nil {
		current, ok := m.call.WaitingRoomState()
		state.InWaitingRoom = ok && current.InWaitingRoom
	}
	var call *Call
	if m != nil {
		call = m.call
	}
	e.mu.Unlock()
	if call != nil {
		call.setWaitingRoomState(state)
	}
}

func (e *engine) dispatchRemoteHandState(envelope *signaling.CallControlEnvelope, raised bool) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/36d54857c74e45ccb08f6444a32d2afa13f20be9/datasheets/group-video-reactions.md#L31-L43
	if envelope == nil {
		return
	}
	participant := callControlParticipant(envelope)
	e.mu.Lock()
	m := e.calls[envelope.CallID]
	var call *Call
	if m != nil {
		call = m.call
	}
	e.mu.Unlock()
	if call != nil {
		call.dispatchHandRaise(HandRaiseState{Participant: participant, Raised: raised})
	}
}

func (e *engine) dispatchRemoteScreenShare(
	envelope *signaling.CallControlEnvelope,
	screenShare signaling.ScreenShare,
) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/94c53e833805c58c9f5966b08d08c990650a651e/src/handlers/call.rs#L705-L762
	if envelope == nil {
		return
	}
	started := screenShare.State == signaling.ScreenShareStarted
	e.mu.Lock()
	m := e.calls[envelope.CallID]
	var call *Call
	var participant types.JID
	authorized, videoCall := false, false
	if m != nil && m.group {
		call = m.call
		participant, authorized = canonicalGroupParticipant(m.groupUpdate, callControlParticipant(envelope))
		videoCall = m.groupUpdate != nil && m.groupUpdate.Media == "video"
	} else if m != nil {
		// A 1:1 peer announces its share to us directly.
		call = m.call
		participant = callControlParticipant(envelope)
		authorized = participant.User != "" &&
			(participant.User == m.from.User || participant.User == m.peerBareJID.User)
		videoCall = true
	}
	e.mu.Unlock()
	if call == nil {
		return
	}
	if !authorized {
		e.c.log.Warn().Str("call_id", envelope.CallID).Msg("rejected screen-share state from a sender outside the roster")
		return
	}
	// A screen share rides the video plane, which an audio-only group does not have.
	if started && !videoCall {
		e.c.log.Warn().Str("call_id", envelope.CallID).Msg("rejected screen-share start for an audio-only group")
		return
	}
	call.dispatchScreenShare(ScreenShareState{
		Participant:      participant,
		Active:           started,
		Version:          screenShare.Version,
		ScreenShareID:    screenShare.ScreenShareID,
		HasScreenShareID: screenShare.HasScreenShareID,
	})
}

// canonicalGroupParticipant resolves a call-control sender to the roster JID of
// a connected participant, matching either of the participant's addresses.
func canonicalGroupParticipant(update *groupCallUpdate, sender types.JID) (types.JID, bool) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/94c53e833805c58c9f5966b08d08c990650a651e/wacore/src/voip_control/registry.rs#L1466-L1479
	if update == nil || sender.IsEmpty() {
		return types.EmptyJID, false
	}
	sender = sender.ToNonAD()
	for _, participant := range update.Participants {
		if participant.State != "connected" {
			continue
		}
		jid := participant.JID.ToNonAD()
		if jid == sender || (!participant.PN.IsEmpty() && participant.PN.ToNonAD() == sender) {
			return jid, true
		}
	}
	return types.EmptyJID, false
}

func callControlParticipant(envelope *signaling.CallControlEnvelope) types.JID {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/36d54857c74e45ccb08f6444a32d2afa13f20be9/datasheets/group-video-reactions.md#L31-L56
	if envelope == nil {
		return types.EmptyJID
	}
	if !envelope.Participant.IsEmpty() {
		return envelope.Participant.ToNonAD()
	}
	return envelope.From.ToNonAD()
}

// applyGroupUpdate commits one group_update against the call's snapshot and
// returns the committed snapshot with what the update did to it. See
// mergeGroupUpdate for how the roster and the relay allocation advance.
func (e *engine) applyGroupUpdate(update groupCallUpdate) (groupCallUpdate, groupUpdateApply) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/65b1dbf33f365db7392e438c3e3bf3651decb6cf/datasheets/group-media-receive.md#L83-L100
	if update.CallID == "" {
		return groupCallUpdate{}, groupUpdateStale
	}
	e.mu.Lock()
	m := e.calls[update.CallID]
	if m == nil {
		e.mu.Unlock()
		e.c.log.Debug().
			Str("call_id", update.CallID).
			Uint32("transaction_id", update.TransactionID).
			Msg("dropping group update for unknown or ended call")
		return groupCallUpdate{}, groupUpdateStale
	}
	stored, outcome := mergeGroupUpdate(m.groupUpdate, update)
	if outcome == groupUpdateStale {
		var heldTransactionID uint32
		if m.groupUpdate != nil {
			heldTransactionID = m.groupUpdate.TransactionID
		}
		e.mu.Unlock()
		e.c.log.Debug().
			Str("call_id", update.CallID).
			Uint32("transaction_id", update.TransactionID).
			Uint32("held_transaction_id", heldTransactionID).
			Strs("participants", groupRosterSummary(update)).
			Msg("group update ignored as stale")
		return groupCallUpdate{}, groupUpdateStale
	}
	if outcome == groupUpdateRelayOnly {
		return e.commitGroupRelayLocked(m, stored, update), groupUpdateRelayOnly
	}
	receivers := m.groupReceivers
	e.mu.Unlock()

	if receivers != nil {
		if err := receivers.ApplyGroupUpdate(stored); err != nil {
			e.c.log.Warn().Err(err).Str("call_id", update.CallID).Msg("apply group media roster failed")
			return groupCallUpdate{}, groupUpdateStale
		}
	}

	e.mu.Lock()
	m = e.calls[update.CallID]
	if m == nil {
		e.mu.Unlock()
		if receivers != nil {
			receivers.clear()
		}
		return groupCallUpdate{}, groupUpdateStale
	}
	// The snapshot may have moved while the media roster was applied unlocked.
	stored, outcome = mergeGroupUpdate(m.groupUpdate, update)
	if outcome == groupUpdateStale {
		e.mu.Unlock()
		return groupCallUpdate{}, groupUpdateStale
	}
	if outcome == groupUpdateRelayOnly {
		return e.commitGroupRelayLocked(m, stored, update), groupUpdateRelayOnly
	}
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/8722ce7f86cbf38dfe0da68adb1a45be55260afd/src/handlers/call.rs#L1131-L1198
	// A 1:1 video upgrade still waiting for the peer when the call becomes a
	// group call can never be accepted; ask the group for our video instead,
	// as a group StartVideo does.
	var promotedVideo *videoSender
	pendingVideo := !m.group && m.localVideo && m.videoGate
	if pendingVideo {
		m.videoGate = false
		promotedVideo = m.videoTx
	}
	m.group = true
	m.groupUpdate = &stored
	m.forgetAbsentVideoTxnsLocked(stored)
	e.settleStopRingsLocked(stored)
	var earlyEpoch []byte
	earlyEpochTxID, earlyEpochFrom := m.earlyEpochTxID, m.earlyEpochFrom
	if earlyEpochTxID <= stored.TransactionID {
		earlyEpoch = m.earlyEpoch
		m.earlyEpoch, m.earlyEpochTxID, m.earlyEpochFrom = nil, 0, types.EmptyJID
	}
	if !update.CallCreator.IsEmpty() {
		m.creator = update.CallCreator
	}
	m.from = types.NewJID(update.CallID, "call")
	promotedTo, promotedCreator := m.from, m.creator
	call := m.call
	waitingRoomCancel := m.waitingRoomCancel
	m.waitingRoomCancel = nil
	startHeartbeat := m.heartbeatCancel == nil && selfConnected(stored, m.selfLID)
	if startHeartbeat {
		var heartbeatCtx context.Context
		heartbeatCtx, m.heartbeatCancel = context.WithCancel(context.Background())
		go e.runCallHeartbeat(heartbeatCtx, update.CallID, m.creator)
	}
	e.mu.Unlock()
	e.c.log.Debug().
		Str("call_id", update.CallID).
		Uint32("transaction_id", update.TransactionID).
		Bool("has_relay", stored.Relay != nil).
		Bool("rekey_requested", update.RekeyRequested).
		Strs("participants", groupRosterSummary(stored)).
		Msg("group update installed")

	if waitingRoomCancel != nil {
		waitingRoomCancel()
	}
	if pendingVideo {
		if promotedVideo != nil {
			promotedVideo.enable(false)
		}
		if err := e.sendGroupVideoState(update.CallID, promotedTo, promotedCreator, signaling.VideoStateUpgradeRequestV2); err != nil {
			e.c.log.Warn().Err(err).Str("call_id", update.CallID).Msg("asking the promoted group call for our video failed")
		}
	}
	if call != nil {
		if call.State() == CallPhaseWaitingRoom {
			call.setPhase(CallPhaseConnecting)
			if state, ok := call.WaitingRoomState(); ok {
				state.InWaitingRoom = false
				call.setWaitingRoomState(state)
			}
		}
		call.setGroupState(groupCallStateFromUpdate(stored))
		call.pruneScreenShares(stored)
	}
	if len(earlyEpoch) == 32 {
		if err := e.receiveGroupEpoch(update.CallID, earlyEpochTxID, earlyEpochFrom, earlyEpoch); err != nil {
			e.c.log.Warn().Err(err).Str("call_id", update.CallID).Msg("installing the group key that came before its roster failed")
		}
		clear(earlyEpoch)
	}
	e.maybeStartMedia(update.CallID)
	e.retryGroupAccept(update.CallID, stored)
	e.updateGroupLonelyTimer(update.CallID)
	return cloneGroupCallUpdate(stored), groupUpdateApplied
}

// commitGroupRelayLocked stores a snapshot whose only change is its relay
// allocation, releasing e.mu. The roster the allocation arrived on is obsolete,
// so nothing a roster drives runs: no membership change, no waiting-room
// admission. Media picks the allocation up on its next keepalive
// tick, or starts now if the relay was all it was waiting for.
func (e *engine) commitGroupRelayLocked(m *engineCall, stored, update groupCallUpdate) groupCallUpdate {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/e0225b3a/wacore/src/voip/engine.rs#L1507-L1511
	m.groupUpdate = &stored
	e.mu.Unlock()
	e.c.log.Debug().
		Str("call_id", update.CallID).
		Uint32("transaction_id", stored.TransactionID).
		Uint32("carrying_transaction_id", update.TransactionID).
		Uint32("relay_transaction_id", stored.Relay.TransactionID).
		Msg("group relay allocation adopted from an older roster")
	e.maybeStartMedia(update.CallID)
	return cloneGroupCallUpdate(stored)
}

func (e *engine) ingestGroupEpoch(ctx context.Context, envelope *signaling.CallControlEnvelope) error {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/747c6a1b8a0370358ef18bbaa5e029b960c2f836/datasheets/voip-group-enc-rekey-ingest.md#L39-L123
	if envelope == nil {
		return errors.New("meowcaller: group rekey envelope is nil")
	}
	rekey, err := signaling.ParseGroupCallEncRekey(&envelope.Action)
	if err != nil {
		return err
	}
	enc, ok := envelope.Action.GetOptionalChildByTag("enc")
	if !ok {
		return errors.New("meowcaller: group rekey has no encrypted payload")
	}
	plaintext, _, err := e.c.wa.DangerousInternals().DecryptDM(
		ctx,
		&enc,
		envelope.From,
		rekey.EncryptionType == "pkmsg",
		envelope.Timestamp,
	)
	if err != nil {
		return fmt.Errorf("%w: %w", errGroupRekeyDecrypt, err)
	}
	defer clear(plaintext)
	var message waE2E.Message
	if err = proto.Unmarshal(plaintext, &message); err != nil {
		return fmt.Errorf("meowcaller: decode group rekey: %w", err)
	}
	rawKey := message.GetCall().GetCallKey()
	if len(rawKey) != 32 {
		return fmt.Errorf("meowcaller: group rekey key is %d bytes, want 32", len(rawKey))
	}
	defer clear(rawKey)
	return e.receiveGroupEpoch(rekey.CallID, rekey.TransactionID, envelope.From, rawKey)
}

// receiveGroupEpoch takes in a group key another device sent. Only a connected
// participant may key the call, so a key for a roster we do not have yet is
// held until that roster says who sent it.
func (e *engine) receiveGroupEpoch(callID string, transactionID uint32, from types.JID, rawKey []byte) error {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk handle_enc_rekey (func 13635, group_call.cc: "received early enc_rekey ... cached", "ignore rekey msg from unconnected participant") and post_process_group_info (func 12843), which runs the cached one after its roster.
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil || from.IsEmpty() || transactionID == 0 || len(rawKey) != 32 {
		e.mu.Unlock()
		return e.installGroupEpoch(callID, transactionID, rawKey)
	}
	if !m.group || m.groupUpdate == nil || transactionID > m.groupUpdate.TransactionID {
		if transactionID > m.earlyEpochTxID {
			clear(m.earlyEpoch)
			m.earlyEpoch = bytes.Clone(rawKey)
			m.earlyEpochTxID, m.earlyEpochFrom = transactionID, from
		}
		e.mu.Unlock()
		e.c.log.Info().Str("call_id", callID).Uint32("transaction_id", transactionID).Stringer("from", from).
			Msg("group key came before its roster; kept until the roster arrives")
		return nil
	}
	connected := isConnectedSender(*m.groupUpdate, from)
	e.mu.Unlock()
	if !connected {
		e.c.log.Warn().Str("call_id", callID).Uint32("transaction_id", transactionID).Stringer("from", from).
			Msg("ignoring a group key from someone not connected to the call")
		return nil
	}
	return e.installGroupEpoch(callID, transactionID, rawKey)
}

// isConnectedSender reports whether from belongs to a connected participant.
// A phone-number address the roster gives no number for can't be checked and
// passes.
func isConnectedSender(update groupCallUpdate, from types.JID) bool {
	for _, participant := range update.Participants {
		for _, identity := range [2]types.JID{participant.JID, participant.PN} {
			if !identity.IsEmpty() && identity.User == from.User && identity.Server == from.Server {
				return participant.State == "connected"
			}
		}
	}
	return from.Server == types.DefaultUserServer
}

func (e *engine) installGroupEpoch(callID string, transactionID uint32, rawKey []byte) error {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/d9df3eb9d96ea5260ffcd4036b6669499a1c1bc2/datasheets/voip-group-key-epoch-fanout.md#L85-L143
	if callID == "" || transactionID == 0 || len(rawKey) != 32 {
		return errors.New("meowcaller: invalid group key epoch")
	}
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil {
		e.mu.Unlock()
		return fmt.Errorf("meowcaller: unknown group call %s", callID)
	}
	if !m.group {
		// Source of truth: WA Web VoIP wasm rEjXwUYzMaj handle_enc_rekey (func 13635) caches an enc_rekey that is ahead of the call ("received early enc_rekey ... cached and will be processed later").
		// The person who added someone to our 1:1 can key the group before
		// its group update reaches us; the key it was sealed for is gone
		// once decrypted, so it is kept for the promotion.
		if transactionID > m.earlyEpochTxID {
			clear(m.earlyEpoch)
			m.earlyEpoch = bytes.Clone(rawKey)
			m.earlyEpochTxID = transactionID
		}
		e.mu.Unlock()
		e.c.log.Info().Str("call_id", callID).Uint32("transaction_id", transactionID).
			Msg("group key came before the call became a group call; kept for the upgrade")
		return nil
	}
	if m.hasGroupEpoch {
		switch {
		case transactionID < m.groupEpochTxID:
			e.mu.Unlock()
			return nil
		case transactionID == m.groupEpochTxID && bytes.Equal(m.groupRawEpoch, rawKey):
			e.mu.Unlock()
			return nil
		case transactionID == m.groupEpochTxID:
			e.mu.Unlock()
			return fmt.Errorf("meowcaller: conflicting group epoch for transaction %d", transactionID)
		}
	}
	receivers := m.groupReceivers
	e.mu.Unlock()
	if receivers != nil {
		if err := receivers.ApplyGroupRawEpoch(transactionID, rawKey); err != nil {
			return err
		}
	}

	e.mu.Lock()
	m = e.calls[callID]
	if m == nil || !m.group {
		e.mu.Unlock()
		return fmt.Errorf("meowcaller: group call %s ended during rekey", callID)
	}
	if m.hasGroupEpoch {
		switch {
		case transactionID < m.groupEpochTxID:
			e.mu.Unlock()
			return nil
		case transactionID == m.groupEpochTxID && bytes.Equal(m.groupRawEpoch, rawKey):
			e.mu.Unlock()
			return nil
		case transactionID == m.groupEpochTxID:
			e.mu.Unlock()
			return fmt.Errorf("meowcaller: conflicting group epoch for transaction %d", transactionID)
		}
	}
	clear(m.groupRawEpoch)
	m.groupRawEpoch = bytes.Clone(rawKey)
	m.groupEpochTxID = transactionID
	m.hasGroupEpoch = true
	e.mu.Unlock()
	e.maybeStartMedia(callID)
	return nil
}

func (e *engine) distributeRequestedGroupEpoch(ctx context.Context, update groupCallUpdate) error {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/d9df3eb9d96ea5260ffcd4036b6669499a1c1bc2/datasheets/voip-group-key-epoch-fanout.md#L99-L162
	self := e.c.wa.Store.GetLID()
	rawKey, err := e.groupEpochToDistribute(update.CallID, update.TransactionID)
	if err != nil || rawKey == nil {
		return err
	}
	recipients := groupRekeyRecipients(update, self)
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/9b9fdb7e5c4211cdc7c837abb6a9ae9c597e35c5/src/voip/facade.rs#L1735-L1802
	// A device we can't encrypt for is skipped, not the whole fan-out: it can
	// still ask for the epoch with an enc_rekey_retry.
	nodes := make([]waBinary.Node, 0, len(recipients))
	sentTo := make([]types.JID, 0, len(recipients))
	for _, recipient := range recipients {
		ciphertext, encType, needIdentity, err := encryptCallKeyForDevice(ctx, e.c.wa, recipient, rawKey)
		if err != nil {
			e.c.log.Warn().Err(err).Str("call_id", update.CallID).Stringer("device_jid", recipient).
				Msg("skipping group epoch for a device we can't encrypt for")
			continue
		}
		// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/05168a7f47bcaa78b6af8994c8c794d943991573/wacore/src/stanza/group_call.rs#L579-L597
		var deviceIdentity []byte
		if needIdentity {
			if deviceIdentity, err = proto.Marshal(e.c.wa.Store.Account); err != nil {
				clear(rawKey)
				return fmt.Errorf("meowcaller: marshal device identity: %w", err)
			}
		}
		node, err := signaling.BuildGroupEncRekey(signaling.GroupEncRekeyParams{
			CallID: update.CallID, To: recipient, CallCreator: update.CallCreator,
			TransactionID: update.TransactionID, RequestID: e.nextCallNodeID(),
			DeviceKey: signaling.OfferDeviceKey{
				DeviceJid: recipient, Ciphertext: ciphertext, EncType: encType,
			},
			DeviceIdentity: deviceIdentity,
		})
		if err != nil {
			clear(rawKey)
			return err
		}
		nodes = append(nodes, node)
		sentTo = append(sentTo, recipient)
	}
	var fanoutErrors []error
	for i, node := range nodes {
		if err := e.transmitCallNode(ctx, node); err != nil {
			fanoutErrors = append(
				fanoutErrors,
				fmt.Errorf("meowcaller: send group epoch to %s: %w", sentTo[i], err),
			)
		}
	}
	if err := e.installGroupEpoch(update.CallID, update.TransactionID, rawKey); err != nil {
		fanoutErrors = append(fanoutErrors, fmt.Errorf("meowcaller: install local group epoch: %w", err))
	}
	clear(rawKey)
	return errors.Join(fanoutErrors...)
}

// groupEpochToDistribute is the key to send when the server asks us to key a
// transaction: a new one, the one we hold when it asks again, or nil when the
// call has moved on to a newer key.
func (e *engine) groupEpochToDistribute(callID string, transactionID uint32) ([]byte, error) {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk func 12837 (group_call_update.cc): a rekey request older than the current key's transaction is skipped.
	e.mu.Lock()
	m := e.calls[callID]
	if m != nil && m.hasGroupEpoch {
		held, current := bytes.Clone(m.groupRawEpoch), m.groupEpochTxID
		e.mu.Unlock()
		if transactionID < current {
			clear(held)
			e.c.log.Debug().Str("call_id", callID).Uint32("transaction_id", transactionID).
				Uint32("current_transaction_id", current).Msg("rekey request is older than the group key; skipping it")
			return nil, nil
		}
		if transactionID == current && len(held) == 32 {
			return held, nil
		}
		clear(held)
	} else {
		e.mu.Unlock()
	}
	rawKey := make([]byte, 32)
	if _, err := rand.Read(rawKey); err != nil {
		return nil, err
	}
	return rawKey, nil
}

func groupRekeyRecipients(update groupCallUpdate, self types.JID) []types.JID {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/d9df3eb9d96ea5260ffcd4036b6669499a1c1bc2/datasheets/voip-group-key-epoch-fanout.md#L145-L162
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj make_and_send_rekey_msgs (func 12837) and make_and_send_rekey_msg (func 13620): every connected participant is keyed at once; nothing waits for its pid.
	seen := make(map[types.JID]struct{})
	var recipients []types.JID
	for _, participant := range update.Participants {
		if participant.State != "connected" {
			continue
		}
		// The device with a pid is the one in the call. A connected participant
		// whose pid has not arrived yet still gets the key, on each listed device.
		anyPID := false
		for _, device := range participant.Devices {
			anyPID = anyPID || device.HasPID
		}
		for _, device := range participant.Devices {
			if (anyPID && !device.HasPID) || device.JID.IsEmpty() || device.JID == self {
				continue
			}
			if _, exists := seen[device.JID]; exists {
				continue
			}
			seen[device.JID] = struct{}{}
			recipients = append(recipients, device.JID)
		}
	}
	return recipients
}

func cloneGroupCallUpdate(update groupCallUpdate) groupCallUpdate {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/a9e4195fb846a730f30ce98c26a7d1c03993fdb2/datasheets/group-media-relay-refresh.md#L59-L69
	out := update
	out.Participants = make([]groupCallParticipant, len(update.Participants))
	for i, participant := range update.Participants {
		out.Participants[i] = participant
		out.Participants[i].Devices = make([]groupCallDevice, len(participant.Devices))
		for j, device := range participant.Devices {
			out.Participants[i].Devices[j] = device
			out.Participants[i].Devices[j].Capability = bytes.Clone(device.Capability)
		}
	}
	if update.Relay != nil {
		relay := *update.Relay
		relay.Key = bytes.Clone(update.Relay.Key)
		relay.HBHKey = bytes.Clone(update.Relay.HBHKey)
		relay.Tokens = cloneByteSlices(update.Relay.Tokens)
		relay.AuthTokens = cloneByteSlices(update.Relay.AuthTokens)
		relay.Endpoints = append([]groupCallRelayEndpoint(nil), update.Relay.Endpoints...)
		out.Relay = &relay
	}
	return out
}

// groupRosterSummary renders a roster for the call log, one entry per
// participant: "<jid> <state> [<device>:<pid>|-, ...]".
func groupRosterSummary(update groupCallUpdate) []string {
	// Source of truth: none; a call-log helper with no reference counterpart.
	out := make([]string, 0, len(update.Participants))
	for _, participant := range update.Participants {
		devices := make([]string, 0, len(participant.Devices))
		for _, device := range participant.Devices {
			pid := "-"
			if device.HasPID {
				pid = strconv.FormatUint(uint64(device.PID), 10)
			}
			devices = append(devices, strconv.Itoa(int(device.JID.Device))+":"+pid)
		}
		out = append(out, participant.JID.String()+" "+participant.State+" ["+strings.Join(devices, ",")+"]")
	}
	return out
}

// sendEncRekeyReceipt answers an enc_rekey with the receipt WA Web sends in
// place of an ack.
func (e *engine) sendEncRekeyReceipt(node *waBinary.Node, envelope *signaling.CallControlEnvelope) {
	// Source of truth: WA Web WAWebHandleVoipCall (bundle 2.3000.1054751086) sendCallReceipt case TYPE.ENC_REKEY
	receipt, err := signaling.BuildEncRekeyReceipt(
		envelope.From, node.AttrGetter().OptionalString("id"), envelope.CallID, envelope.CallCreator)
	if err != nil {
		e.c.log.Warn().Err(err).Str("call_id", envelope.CallID).Msg("build group rekey receipt failed")
		return
	}
	if err = e.transmitCallNode(context.Background(), receipt); err != nil {
		e.c.log.Warn().Err(err).Str("call_id", envelope.CallID).Msg("send group rekey receipt failed")
	}
}
