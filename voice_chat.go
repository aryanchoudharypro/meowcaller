package meowcaller

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/purpshell/meowcaller/signaling"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// VoiceChatLonelyTimeout is how long a voice chat stays open with only us in
// it before it ends itself.
// ASSUMPTION: WA's engine reads this from voip_settings (caller and connected
// lonely-state timers) and none of the settings we've logged carry it; 60
// minutes is WhatsApp's published "ends if nobody joins within an hour".
var VoiceChatLonelyTimeout = 60 * time.Minute

// CallEndLonelyTimeout is the OnEnd reason for a voice chat that ended because
// nobody else was in it for VoiceChatLonelyTimeout.
const CallEndLonelyTimeout = "lonely_timeout"

// VoiceChatWave is a silent nudge to join a call: in a voice chat
// ("vc_wave" to one person, "vc_wave_all" to everyone) or in a group call
// ("wave"). WhatsApp shows it as "X wants to talk now".
type VoiceChatWave struct {
	CallID    string
	GroupJID  types.JID
	Sender    types.JID
	Reason    string
	FirstWave bool
	// VoiceChat is false for a wave in a group call.
	VoiceChat bool
}

// OnVoiceChatWave registers the listener for waves that reach this account.
func (c *Client) OnVoiceChatWave(fn func(VoiceChatWave)) {
	if c == nil || c.eng == nil {
		return
	}
	c.eng.mu.Lock()
	c.eng.onWave = fn
	c.eng.mu.Unlock()
}

// StartVoiceChat starts a voice chat in a group: nobody's phone rings, every
// member gets a silent notice and can join while it runs.
func (c *Client) StartVoiceChat(ctx context.Context, groupJID string) (*Call, error) {
	if c == nil || c.eng == nil {
		return nil, errors.New("meowcaller: call signaling is unavailable")
	}
	return c.eng.startVoiceChat(ctx, groupJID)
}

// WaveVoiceChat asks every member of the group to join the voice chat this
// call is, without ringing them.
func (c *Client) WaveVoiceChat(ctx context.Context, callID string) error {
	if c == nil || c.eng == nil {
		return errors.New("meowcaller: call signaling is unavailable")
	}
	return c.eng.waveVoiceChat(ctx, callID)
}

// IsVoiceChat reports whether the call is a group voice chat.
func (c *Call) IsVoiceChat() bool {
	if c == nil || c.eng == nil {
		return false
	}
	c.eng.mu.Lock()
	defer c.eng.mu.Unlock()
	m := c.eng.calls[c.id]
	return m != nil && m.call == c && m.voiceChat
}

func (e *engine) startVoiceChat(ctx context.Context, rawGroupJID string) (*Call, error) {
	// Source of truth: WA Web WAWebVoipVoiceChatActions.startWAWebVoipVoiceChat -> wasm startVoipVoiceChat (func 1275, WaCallWebVoiceChatBridge.cpp).
	if err := e.requireRawCallAdapter(); err != nil {
		return nil, err
	}
	self := e.c.wa.Store.GetLID()
	if self.IsEmpty() {
		return nil, errors.New("meowcaller: no own LID on this session")
	}
	groupJID, err := parseOptionalGroupJID(rawGroupJID)
	if err != nil {
		return nil, err
	}
	if groupJID.IsEmpty() {
		return nil, errors.New("meowcaller: a voice chat needs a group")
	}
	phash, err := e.groupVoiceChatPhash(ctx, groupJID, self)
	if err != nil {
		return nil, err
	}
	callID := newCallID()
	selfDevice := signaling.GroupCallDevice{
		JID: self, CapabilityVersion: 1, Capability: append([]byte(nil), signaling.CapabilityOffer...),
	}
	node, err := signaling.BuildVoiceChatOffer(signaling.VoiceChatOfferParams{
		CallID: callID, CallCreator: self, GroupJID: groupJID, Phash: phash,
		Self: signaling.GroupCallParticipant{JID: self.ToNonAD(), Devices: []signaling.GroupCallDevice{selfDevice}},
	})
	if err != nil {
		return nil, err
	}
	node.Attrs["id"] = e.nextCallNodeID()
	call := &Call{eng: e, id: callID, peer: groupJID, phase: CallPhaseConnecting}
	e.mu.Lock()
	m := e.entry(callID)
	m.call = call
	m.selfLID = self.String()
	m.peerLID = self.String()
	m.creator = self
	m.from = types.NewJID(callID, "call")
	m.direction = CallDirectionOutgoing
	m.group = true
	m.voiceChat = true
	m.phash = phash
	m.inviteSelfDevice = groupCallDevice{
		JID: self, CapabilityVersion: 1,
		Capability: append([]byte(nil), signaling.CapabilityOffer...),
	}
	e.mu.Unlock()
	if err = e.transmitCallNode(ctx, node); err != nil {
		e.finishCall(callID, "offer_failed")
		return nil, fmt.Errorf("meowcaller: send voice chat offer: %w", err)
	}
	e.c.log.Info().Str("call_id", callID).Stringer("group_jid", groupJID).Msg("voice chat started")
	return call, nil
}

// groupVoiceChatPhash hashes the group's members by LID, as WA Web's
// getVoiceChatGroupPhash does; a member without a known LID fails it.
func (e *engine) groupVoiceChatPhash(ctx context.Context, groupJID, self types.JID) (string, error) {
	// Source of truth: WA Web WAWebVoipVoiceChatUtils.loadVoiceChatMemberWids + getVoiceChatGroupPhash.
	info, err := e.c.wa.GetGroupInfo(ctx, groupJID)
	if err != nil {
		return "", fmt.Errorf("meowcaller: voice chat group info: %w", err)
	}
	members := []types.JID{self.ToNonAD()}
	for _, participant := range info.Participants {
		lid := participant.LID
		if lid.IsEmpty() && participant.JID.Server == types.HiddenUserServer {
			lid = participant.JID
		}
		if lid.IsEmpty() {
			pn := participant.PhoneNumber
			if pn.IsEmpty() {
				pn = participant.JID
			}
			if e.c.wa.Store.LIDs != nil {
				lid, _ = e.c.wa.Store.LIDs.GetLIDForPN(ctx, pn.ToNonAD())
			}
		}
		if lid.IsEmpty() {
			return "", fmt.Errorf("meowcaller: voice chat: group member %s has no LID", participant.JID)
		}
		members = append(members, lid.ToNonAD())
	}
	return signaling.VoiceChatPhash(members)
}

func (e *engine) waveVoiceChat(ctx context.Context, callID string) error {
	// Source of truth: WA Web WAWebVoipVoiceChatActions.waveAllToVoiceChat -> wasm sendWaveAll (func 1277) -> wa_call_wave (func 13057).
	if err := e.requireRawCallAdapter(); err != nil {
		return err
	}
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil || m.call == nil || !m.voiceChat || m.groupUpdate == nil || m.call.State() == CallPhaseEnded {
		e.mu.Unlock()
		return errors.New("meowcaller: not in a voice chat")
	}
	update := cloneGroupCallUpdate(*m.groupUpdate)
	creator, phash := m.creator, m.phash
	e.mu.Unlock()
	if phash == "" {
		return errors.New("meowcaller: voice chat member hash is unknown")
	}
	var connected []signaling.GroupCallParticipant
	for _, participant := range signalingParticipantsFromUpdate(update) {
		if participant.State == "connected" && len(participant.Devices) > 0 {
			connected = append(connected, participant)
		}
	}
	node, err := signaling.BuildVoiceChatWave(signaling.VoiceChatWaveParams{
		CallID: callID, CallCreator: creator, GroupJID: update.GroupJID, Phash: phash,
		Reason: signaling.SilenceVoiceChatWaveAll, Connected: connected,
	})
	if err != nil {
		return err
	}
	node.Attrs["id"] = e.nextCallNodeID()
	if err = e.transmitCallNode(ctx, node); err != nil {
		return fmt.Errorf("meowcaller: send voice chat wave: %w", err)
	}
	e.c.log.Info().Str("call_id", callID).Int("connected", len(connected)).Msg("waved to the voice chat's group")
	return nil
}

// offerIsVoiceChat reports whether an inbound offer belongs to a voice chat:
// it carries a voice chat silence reason or a member hash.
func offerIsVoiceChat(offer *waBinary.Node) bool {
	// Source of truth: wasm is_group_phash_based_call (features/voice_chat.cc).
	reason, _ := signaling.OfferSilence(offer)
	return signaling.IsVoiceChatSilence(reason) || signaling.OfferPhash(offer) != ""
}

// notifyWave tells the app about a wave in a silent offer.
func (e *engine) notifyWave(ev *events.CallOffer) {
	// Source of truth: wasm send_wave_received_event (func 13649, handlers/offer.cc); WA Web WAWebVoipHandleNativeCallEvent VoiceChatWaveReceived.
	reason, firstWave := signaling.OfferSilence(ev.Data)
	if reason != signaling.SilenceVoiceChatWave && reason != signaling.SilenceVoiceChatWaveAll && reason != signaling.SilenceWave {
		return
	}
	sender := ev.From.ToNonAD()
	if sender.IsEmpty() || sender.Server == "call" {
		sender = ev.CallCreator.ToNonAD()
	}
	groupJID := ev.GroupJID
	if groupJID.IsEmpty() && ev.Data != nil {
		groupJID = ev.Data.AttrGetter().OptionalJIDOrEmpty("group-jid")
	}
	e.mu.Lock()
	fn := e.onWave
	e.mu.Unlock()
	e.c.log.Info().Str("call_id", ev.CallID).Str("reason", reason).Bool("first_wave", firstWave).Msg("wave received")
	if fn != nil {
		fn(VoiceChatWave{
			CallID: ev.CallID, GroupJID: groupJID, Sender: sender, Reason: reason,
			FirstWave: firstWave, VoiceChat: reason != signaling.SilenceWave,
		})
	}
}

// checkVoiceChatLonely arms the lonely-state timer of a voice chat nobody else
// is connected to, and disarms it once someone is.
func (e *engine) checkVoiceChatLonely(callID string) {
	// Source of truth: wasm call_update_participants_in_group_call "enter lonely state" / connected_lonely_state_timer_callback (voice_chat.cc).
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.calls[callID]
	if m == nil || !m.voiceChat || m.groupUpdate == nil || m.call == nil {
		return
	}
	if connectedOthers(*m.groupUpdate, m.selfLID) > 0 {
		if m.lonelyTimer != nil {
			m.lonelyTimer.Stop()
			m.lonelyTimer = nil
			e.c.log.Debug().Str("call_id", callID).Msg("voice chat left lonely state")
		}
		return
	}
	if m.lonelyTimer != nil {
		return
	}
	call := m.call
	m.lonelyTimer = time.AfterFunc(VoiceChatLonelyTimeout, func() { e.endLonelyVoiceChat(callID, call) })
	e.c.log.Debug().Str("call_id", callID).Dur("timeout", VoiceChatLonelyTimeout).Msg("voice chat entered lonely state")
}

// endLonelyVoiceChat ends a voice chat that stayed with only us in it.
func (e *engine) endLonelyVoiceChat(callID string, call *Call) {
	// Source of truth: WA Web WAWebVoipHandleNativeCallEventVoiceChatHandlers.handleLonelyStateTimeout: endCall(EndCallReason.Timeout).
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil || m.call != call {
		e.mu.Unlock()
		return
	}
	m.lonelyTimer = nil
	if m.groupUpdate != nil && connectedOthers(*m.groupUpdate, m.selfLID) > 0 {
		e.mu.Unlock()
		return
	}
	reason := "timeout"
	term := signaling.BuildTerminate(&signaling.TerminateParams{CallID: callID, To: m.from, CallCreator: m.creator, Reason: &reason})
	e.mu.Unlock()
	term.Attrs["id"] = e.nextCallNodeID()
	e.c.log.Info().Str("call_id", callID).Msg("voice chat ended: nobody else joined")
	e.finishCall(callID, CallEndLonelyTimeout)
	if err := e.transmitCallNode(context.Background(), term); err != nil {
		e.c.log.Warn().Err(err).Str("call_id", callID).Msg("send voice chat timeout terminate failed")
	}
}
