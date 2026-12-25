package meowcaller

import (
	"context"
	"errors"
	"time"

	"github.com/purpshell/meowcaller/signaling"
	"go.mau.fi/whatsmeow/types"
)

// groupCallMaxParticipants is the roster ceiling, this client included.
const groupCallMaxParticipants = 32

// hostedDeviceID is the device slot WhatsApp reserves for Cloud API companions.
const hostedDeviceID = 99

// dropHostedDevices removes Cloud API (hosted) companions, which cannot take
// part in a call and must not be offered one.
func dropHostedDevices(devices []types.JID) []types.JID {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/d9f78b806f1f4ca80c8008caa5846e5d542c2c55/src/voip/facade.rs#L1227-L1230
	kept := make([]types.JID, 0, len(devices))
	for _, device := range devices {
		if device.Device == hostedDeviceID ||
			device.Server == types.HostedServer || device.Server == types.HostedLIDServer {
			continue
		}
		kept = append(kept, device)
	}
	return kept
}

// groupInviteTargetMatches reports whether participant is the user behind
// either identity of an invite target: the LID it resolved to or the JID the
// caller asked for.
func groupInviteTargetMatches(participant groupCallParticipant, target, requested types.JID) bool {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/d9f78b806f1f4ca80c8008caa5846e5d542c2c55/src/voip/facade.rs#L3500-L3516
	matches := func(candidate types.JID) bool {
		if candidate.IsEmpty() {
			return false
		}
		for _, identity := range [2]types.JID{target, requested} {
			if !identity.IsEmpty() && candidate.User == identity.User && candidate.Server == identity.Server {
				return true
			}
		}
		return false
	}
	if matches(participant.JID) || matches(participant.PN) {
		return true
	}
	for _, device := range participant.Devices {
		if matches(device.JID) {
			return true
		}
	}
	return false
}

// hasLeftGroupCall reports whether a roster state means the person is neither
// in the call nor being rung, so they take up no place in it.
func hasLeftGroupCall(state string) bool {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk participant state mask 5233 (invalid, rejected, terminated, timedout, cancel_offer), which call_update_participants_in_group_call (func 12823) removes from the call.
	switch state {
	case "invalid", "rejected", "terminated", "timedout", "cancel_offer":
		return true
	}
	return false
}

// groupInviteOfferRoster builds the roster an active-call invitation carries:
// the participants currently connected, never the ones still ringing or gone.
// existingOnly rings a roster member who is not connected; otherwise the
// target must be new to the call.
func groupInviteOfferRoster(
	snapshot groupCallUpdate,
	target, requested types.JID,
	existingOnly bool,
) ([]signaling.GroupCallParticipant, error) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/d9f78b806f1f4ca80c8008caa5846e5d542c2c55/src/voip/facade.rs#L3480-L3563
	var member *groupCallParticipant
	connected, present := 0, 0
	for i := range snapshot.Participants {
		participant := &snapshot.Participants[i]
		if member == nil && groupInviteTargetMatches(*participant, target, requested) {
			member = participant
		}
		if participant.State == "connected" {
			connected++
		}
		if !hasLeftGroupCall(participant.State) {
			present++
		}
	}
	if !existingOnly && present >= groupCallMaxParticipants {
		return nil, errors.New("meowcaller: group participant limit reached")
	}
	if snapshot.ConnectedLimit != 0 && connected >= int(snapshot.ConnectedLimit) {
		return nil, errors.New("meowcaller: group connected-participant limit reached")
	}
	if existingOnly {
		if member == nil {
			return nil, errors.New("meowcaller: participant is not in the call roster")
		}
		if member.State == "connected" {
			return nil, errors.New("meowcaller: participant is already connected")
		}
	} else if member != nil {
		return nil, errors.New("meowcaller: participant is already in the call roster")
	}
	filtered := groupCallUpdate{Participants: make([]groupCallParticipant, 0, connected)}
	for _, participant := range snapshot.Participants {
		if participant.State != "connected" || groupInviteTargetMatches(participant, target, requested) {
			continue
		}
		filtered.Participants = append(filtered.Participants, participant)
	}
	if len(filtered.Participants) == 0 {
		return nil, errors.New("meowcaller: group call has no connected participant roster")
	}
	return signalingParticipantsFromUpdate(filtered), nil
}

// groupInviteTerms is what an invitation has to carry about the call.
type groupInviteTerms struct {
	creator      types.JID
	participants []signaling.GroupCallParticipant
	video        bool
	// upgrade means the call is still 1:1, and the invitation promotes it.
	upgrade  bool
	groupJID types.JID
}

// groupInviteContext resolves what an invitation for target has to carry: the
// connected roster of an established group call, or the two active devices of
// a 1:1 call that the invitation is about to promote.
func (e *engine) groupInviteContext(
	callID string,
	target, requested types.JID,
	existingOnly bool,
) (groupInviteTerms, error) {
	creator, participants, video, err := e.groupInviteRoster(callID)
	if err != nil {
		return groupInviteTerms{}, err
	}
	e.mu.Lock()
	var snapshot *groupCallUpdate
	if m := e.calls[callID]; m != nil && m.groupUpdate != nil {
		cloned := cloneGroupCallUpdate(*m.groupUpdate)
		snapshot = &cloned
	}
	e.mu.Unlock()
	if snapshot == nil {
		if existingOnly {
			return groupInviteTerms{}, errors.New("meowcaller: participant is not in the call roster")
		}
		for _, participant := range participants {
			if participant.JID.ToNonAD() == target.ToNonAD() {
				return groupInviteTerms{}, errors.New("meowcaller: participant is already in the call roster")
			}
		}
		return groupInviteTerms{creator: creator, participants: participants, video: video, upgrade: true}, nil
	}
	participants, err = groupInviteOfferRoster(*snapshot, target, requested, existingOnly)
	if err != nil {
		return groupInviteTerms{}, err
	}
	if snapshot.Media != "" {
		// The server's roster says what the call is; local flags can lag it.
		video = snapshot.Media == "video"
	}
	return groupInviteTerms{creator: creator, participants: participants, video: video, groupJID: snapshot.GroupJID}, nil
}

// inviteAnswerTimeout is how long the server has to answer an invitation. It
// answers within half a second; one it can't make sense of it never answers.
const inviteAnswerTimeout = 10 * time.Second

// InviteUnanswered is the code OnInviteRefused gets when the server never
// answered the invitation.
const InviteUnanswered = "unanswered"

// sendInvite sends the offer that invites target into a call that is up, and
// watches for the server's answer. what says it in the log: "invite" or "ring".
func (e *engine) sendInvite(ctx context.Context, callID string, target types.JID, terms groupInviteTerms, what string) error {
	targetDevices, err := e.discoverTargetDevices(ctx, target)
	if err != nil {
		return err
	}
	var privacyToken []byte
	if pt, ptErr := e.c.wa.Store.PrivacyTokens.GetPrivacyToken(ctx, target); ptErr == nil && pt != nil {
		privacyToken = pt.Token
	}
	node, err := signaling.BuildGroupInviteOffer(signaling.GroupInviteOfferParams{
		CallID: callID, To: target, CallCreator: terms.creator,
		TargetDevices: targetDevices, Participants: terms.participants, Video: terms.video,
		Upgrade: terms.upgrade, GroupJID: terms.groupJID, PrivacyToken: privacyToken,
	})
	if err != nil {
		return err
	}
	id := e.nextCallNodeID()
	node.Attrs["id"] = id
	e.watchInvite(callID, id, target)
	if err = e.transmitCallNode(ctx, node); err != nil {
		e.settleInvite(id)
		return err
	}
	e.c.log.Info().
		Str("call_id", callID).
		Str("kind", what).
		Stringer("target", target).
		Int("target_devices", len(targetDevices)).
		Int("roster_size", len(terms.participants)).
		Bool("upgrade", terms.upgrade).
		Msg("group invite offer sent")
	return nil
}

// pendingInvite is an invitation the server hasn't answered yet.
type pendingInvite struct {
	callID string
	target types.JID
	timer  *time.Timer
}

// watchInvite reports the invitation with this stanza id as refused if the
// server doesn't answer it.
func (e *engine) watchInvite(callID, id string, target types.JID) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.invites == nil {
		e.invites = make(map[string]pendingInvite)
	}
	e.invites[id] = pendingInvite{
		callID: callID, target: target,
		timer: time.AfterFunc(inviteAnswerTimeout, func() { e.inviteUnanswered(id) }),
	}
}

// settleInvite forgets the invitation with this stanza id, now answered, and
// returns it.
func (e *engine) settleInvite(id string) (pendingInvite, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	invite, ok := e.invites[id]
	if ok {
		invite.timer.Stop()
		delete(e.invites, id)
	}
	return invite, ok
}

func (e *engine) inviteUnanswered(id string) {
	invite, ok := e.settleInvite(id)
	if !ok {
		return
	}
	m := e.lookup(invite.callID)
	if m == nil || m.call == nil || m.call.State() != CallPhaseActive {
		return
	}
	e.mu.Lock()
	onRoster := false
	if m.groupUpdate != nil {
		for _, participant := range m.groupUpdate.Participants {
			if groupInviteTargetMatches(participant, invite.target, invite.target) && !hasLeftGroupCall(participant.State) {
				onRoster = true
			}
		}
	}
	e.mu.Unlock()
	if onRoster {
		// Only the answer got lost: the server has them in the call.
		return
	}
	e.c.log.Warn().Str("call_id", invite.callID).Stringer("invitee", invite.target).
		Msg("server never answered the invite; call goes on")
	if fn := m.call.onInviteRefusedFn(); fn != nil {
		fn(invite.target.ToNonAD(), InviteUnanswered)
	}
}
