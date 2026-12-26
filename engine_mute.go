package meowcaller

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/purpshell/meowcaller/signaling"
	"go.mau.fi/whatsmeow/types"
)

func muteStateAttr(muted bool) string {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/wacore/src/stanza/call.rs#L1165-L1180
	if muted {
		return "1"
	}
	return "0"
}

// muteTarget is where this call's mute state is addressed, or ok=false while
// there is no answered call to carry it.
func (e *engine) muteTarget(callID string) (to, creator types.JID, ok bool) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/src/voip/facade.rs#L3916-L3931
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil {
		e.mu.Unlock()
		return types.EmptyJID, types.EmptyJID, false
	}
	to, creator = m.from, m.creator
	group, direction, answered, call := m.group, m.direction, m.acceptPending || m.acceptSent, m.call
	e.mu.Unlock()
	if to.IsEmpty() {
		return to, creator, false
	}
	switch {
	case group:
		return to, creator, true
	case direction == CallDirectionIncoming:
		return to, creator, answered
	default:
		return to, creator, call != nil && call.isPeerAccepted()
	}
}

// setMuted applies this client's microphone state and announces it. Muting
// counts at once. Unmuting goes live once it is announced, or once the
// announcement is sure to follow because it only waits for the connection: the
// call's sound doesn't pass through that one.
func (e *engine) setMuted(c *Call, muted bool) error {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/src/voip/facade.rs#L3876-L3913
	if c.State() == CallPhaseEnded {
		return errors.New("meowcaller: call is not active")
	}
	c.muteMu.Lock()
	defer c.muteMu.Unlock()
	if muted {
		c.setMutedLocal(true)
	}
	err := e.announceMute(c, muted)
	if err != nil {
		later := e.onceConnected(c.id, "mute_v2", func() error {
			c.muteMu.Lock()
			defer c.muteMu.Unlock()
			return e.announceMute(c, c.IsMuted())
		}, func() bool { return c.State() != CallPhaseEnded })
		if !later {
			return err
		}
	}
	c.setMutedLocal(muted)
	return nil
}

// announceMute tells the others our microphone state.
func (e *engine) announceMute(c *Call, muted bool) error {
	to, creator, ok := e.muteTarget(c.id)
	if !ok {
		e.c.log.Debug().Str("call_id", c.id).Bool("muted", muted).Msg("mute recorded locally, call not answered yet")
		return nil
	}
	if peers := e.connectedGroupPeers(c.id); len(peers) > 0 {
		// Source of truth: WA VoIP wasm wa_system_make_and_send_mute_v2_msg; phones in group calls send mute_v2 to each participant, not to <call-id>@call.
		var firstErr error
		for _, peer := range peers {
			node := signaling.BuildMuteV2(c.id, peer, creator, muteStateAttr(muted))
			node.Attrs["id"] = e.nextCallNodeID()
			if err := e.transmitCallNode(context.Background(), node); err != nil {
				e.c.log.Warn().Err(err).Str("call_id", c.id).Str("to", peer.String()).Msg("send own mute_v2 failed")
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		if firstErr != nil {
			return fmt.Errorf("meowcaller: send mute_v2: %w", firstErr)
		}
		e.c.log.Info().Str("call_id", c.id).Bool("muted", muted).Int("participants", len(peers)).Msg("announced own mute state")
		return nil
	}
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/src/client/voip.rs#L1746-L1770
	node := signaling.BuildMuteV2(c.id, to, creator, muteStateAttr(muted))
	if e.muteBroadcast(c.id) {
		signaling.MarkMuteV2Broadcast(&node)
	}
	node.Attrs["id"] = e.nextCallNodeID()
	if err := e.transmitCallNode(context.Background(), node); err != nil {
		e.c.log.Warn().Err(err).Str("call_id", c.id).Bool("muted", muted).Msg("send own mute_v2 failed")
		return fmt.Errorf("meowcaller: send mute_v2: %w", err)
	}
	e.c.log.Info().Str("call_id", c.id).Bool("muted", muted).Msg("announced own mute state")
	return nil
}

// sendDTMF sends one keypad tone to the peer of an answered call.
func (e *engine) sendDTMF(c *Call, tone string) error {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj wa_call_send_capi_dtmf_tone (func 1159: "Call not active" unless connected)
	to, creator, ok := e.muteTarget(c.id)
	if !ok || c.State() == CallPhaseEnded {
		return errors.New("meowcaller: call is not active")
	}
	node := signaling.BuildDTMF(c.id, to, creator, tone)
	node.Attrs["id"] = e.nextCallNodeID()
	if err := e.transmitCallNode(context.Background(), node); err != nil {
		e.c.log.Warn().Err(err).Str("call_id", c.id).Msg("send dtmf failed")
		return fmt.Errorf("meowcaller: send dtmf: %w", err)
	}
	e.c.log.Debug().Str("call_id", c.id).Msg("sent keypad tone")
	return nil
}

// announceMuteOnAccept tells the device that just answered an outgoing call
// about a mute chosen while it rang.
func (e *engine) announceMuteOnAccept(c *Call) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/src/voip/facade.rs#L3870-L3875
	if c == nil || !c.IsMuted() {
		return
	}
	go func() {
		if err := e.setMuted(c, true); err != nil {
			e.c.log.Warn().Err(err).Str("call_id", c.id).Msg("announce mute chosen while ringing failed")
		}
	}()
}

// connectedGroupPeers lists the other connected participants of a group call
// we are connected in, each as the device it is in the call on; nil for a
// 1:1 call.
func (e *engine) connectedGroupPeers(callID string) []types.JID {
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.calls[callID]
	if m == nil || !m.group || m.groupUpdate == nil || !selfConnected(*m.groupUpdate, m.selfLID) {
		return nil
	}
	self, _ := types.ParseJID(m.selfLID)
	var peers []types.JID
	for _, p := range m.groupUpdate.Participants {
		if p.State == "connected" && p.JID.User != self.User {
			peers = append(peers, inCallDevice(p))
		}
	}
	return peers
}

// inCallDevice is the device a participant is in the call on: the roster
// device the server gave a pid, else their only device. A stanza for one
// participant goes there, because a bare user JID reaches only their phone
// and misses a linked device that answered.
func inCallDevice(p groupCallParticipant) types.JID {
	// Source of truth: wasm wa_call_request_peer_mute_in_group_call (func 13208, in_call_actions.cc) sends to the participant's active device.
	var only types.JID
	for _, d := range p.Devices {
		if d.HasPID && !d.JID.IsEmpty() {
			return d.JID
		}
		if len(p.Devices) == 1 {
			only = d.JID
		}
	}
	if !only.IsEmpty() {
		return only
	}
	return p.JID.ToNonAD()
}

// tellROCFor is how long our audio packets carry their rollover counter after
// someone joined.
const tellROCFor = 4 * time.Second

// announceMuteToNewPeers sends our mute state to each participant that has
// connected since we last told them, as WA's engine does when it sets up a
// participant's audio stream (create_and_connect_audio_stream_for_participant
// -> wa_system_make_and_send_mute_v2_msg). The phones in a tester's call did
// this on every join; whoever joined after us without it never heard us.
func (e *engine) announceMuteToNewPeers(callID string) {
	// Source of truth: WA VoIP wasm create_and_connect_audio_stream_for_participant (wa_system_make_and_send_mute_v2_msg).
	peers := e.connectedGroupPeers(callID)
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil || m.call == nil {
		e.mu.Unlock()
		return
	}
	connected := make(map[string]bool, len(peers))
	var fresh []types.JID
	for _, p := range peers {
		connected[p.User] = true
		if !m.muteAnnounced[p.User] {
			fresh = append(fresh, p)
		}
	}
	for user := range m.muteAnnounced {
		if !connected[user] {
			delete(m.muteAnnounced, user)
			// They say so again if they come back.
			delete(m.participantMuted, user)
		}
	}
	if m.muteAnnounced == nil {
		m.muteAnnounced = map[string]bool{}
	}
	for _, p := range fresh {
		m.muteAnnounced[p.User] = true
	}
	call, creator := m.call, m.creator
	e.mu.Unlock()
	if len(fresh) == 0 {
		return
	}
	call.tellROCUntil.Store(time.Now().Add(tellROCFor).UnixMilli())
	state := muteStateAttr(call.IsMuted())
	for _, peer := range fresh {
		node := signaling.BuildMuteV2(callID, peer, creator, state)
		id := e.nextCallNodeID()
		node.Attrs["id"] = id
		e.mu.Lock()
		if e.muteAnnounces == nil {
			e.muteAnnounces = make(map[string]muteAnnounce)
		}
		e.muteAnnounces[id] = muteAnnounce{callID: callID, peer: peer}
		e.mu.Unlock()
		if err := e.transmitCallNode(context.Background(), node); err != nil {
			e.mu.Lock()
			delete(e.muteAnnounces, id)
			e.mu.Unlock()
			e.c.log.Warn().Err(err).Str("call_id", callID).Str("to", peer.String()).Msg("send mute state to new participant failed")
			e.mu.Lock()
			if m := e.calls[callID]; m != nil {
				delete(m.muteAnnounced, peer.User)
			}
			e.mu.Unlock()
			continue
		}
		e.c.log.Info().Str("call_id", callID).Str("to", peer.String()).Str("mute_state", state).Msg("told new participant our mute state")
		// Phones also send each participant they connect to a type-4
		// transport naming their network, which the peer's bandwidth
		// estimate reads (wa_transport_p2p_set_peer_net_medium).
		msgType := "4"
		transport := signaling.BuildTransport(&signaling.TransportParams{
			CallID: callID, To: peer, CallCreator: creator, TransportMessageType: &msgType,
		})
		transport.Attrs["id"] = e.nextCallNodeID()
		if err := e.transmitCallNode(context.Background(), transport); err != nil {
			e.c.log.Debug().Err(err).Str("call_id", callID).Str("to", peer.String()).Msg("send network medium to new participant failed")
		}
	}
}

// muteBroadcast reports whether our <mute_v2> in a 1:1 call goes out with
// broadcast="1": the peer has more than one device in the call (the devices
// the offer rang) and none of them has answered yet.
func (e *engine) muteBroadcast(callID string) bool {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj set_should_broadcast_for_1to1 (func 13615, call_signaling_sender.cc): not in a group call, and the peer participant's multi_device_info count (wa_call_participant_get_multi_device_info_count) above 1. Byte 3519 of the call turns it off; caller_determine_callee_device_jid (func 12624) sets that byte when a callee device answers.
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.calls[callID]
	return m != nil && !m.group && m.direction == CallDirectionOutgoing && !m.sentCallerTransport && len(m.offeredDevices) > 1
}

// muteAnnounce is a mute state sent to someone who just joined.
type muteAnnounce struct {
	callID string
	peer   types.JID
}

// muteAnnounceRetryDelay is how long to wait before a refused mute state goes
// to the new participant again.
const muteAnnounceRetryDelay = time.Second

// onMuteAnnounceAck sends our mute state to a new participant once more when
// the server refused it. Seen live 2026-12-25: a 403 to one sent within 2 ms of
// the roster that said they had connected, while later ones went through.
func (e *engine) onMuteAnnounceAck(id, errCode string) {
	// ASSUMPTION: the refusal is about timing. If the retry is refused too, it
	// is about the person, and nothing more is sent.
	e.mu.Lock()
	announce, ok := e.muteAnnounces[id]
	delete(e.muteAnnounces, id)
	e.mu.Unlock()
	if !ok || errCode == "" {
		return
	}
	time.AfterFunc(muteAnnounceRetryDelay, func() { e.resendMuteAnnounce(announce) })
}

func (e *engine) resendMuteAnnounce(announce muteAnnounce) {
	stillThere := false
	for _, p := range e.connectedGroupPeers(announce.callID) {
		stillThere = stillThere || p == announce.peer
	}
	m := e.lookup(announce.callID)
	if !stillThere || m == nil || m.call == nil {
		return
	}
	e.mu.Lock()
	creator := m.creator
	e.mu.Unlock()
	node := signaling.BuildMuteV2(announce.callID, announce.peer, creator, muteStateAttr(m.call.IsMuted()))
	node.Attrs["id"] = e.nextCallNodeID()
	if err := e.transmitCallNode(context.Background(), node); err != nil {
		e.c.log.Warn().Err(err).Str("call_id", announce.callID).Str("to", announce.peer.String()).Msg("send mute state to new participant again failed")
		return
	}
	e.c.log.Info().Str("call_id", announce.callID).Str("to", announce.peer.String()).Msg("told new participant our mute state again after a refusal")
}
