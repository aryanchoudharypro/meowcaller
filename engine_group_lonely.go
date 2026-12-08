package meowcaller

import (
	"time"

	"go.mau.fi/whatsmeow/types"
)

// groupLonelyTimeout is how long WA stays in a connected group call with
// nobody else connected before it ends the call (the wasm's connected lonely
// state timer, default intervals 30 s and 270 s; WA Web ends the call when the
// remaining time reaches 0).
const groupLonelyTimeout = 5 * time.Minute

// othersConnected reports whether anyone but us is connected in the roster.
func othersConnected(update groupCallUpdate, selfLID string) bool {
	self, err := types.ParseJID(selfLID)
	if err != nil {
		return true
	}
	for _, participant := range update.Participants {
		if participant.State == "connected" && participant.JID.User != self.User {
			return true
		}
	}
	return false
}

// updateGroupLonelyTimer starts the lonely timer when we are connected and
// alone in the group call, and stops it once someone else is connected.
func (e *engine) updateGroupLonelyTimer(callID string) {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj handle_lonely_state_timer (func 12726, defaults 30000/270000 ms) and connected_lonely_state_timer_callback (func 12752); WA Web WAWebVoipHandleNativeCallEventVoiceChatHandlers.handleLonelyStateTimeout ends the call with EndCallReason.Timeout
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.calls[callID]
	if m == nil || !m.group || m.groupUpdate == nil || m.call == nil {
		return
	}
	lonely := selfConnected(*m.groupUpdate, m.selfLID) && !othersConnected(*m.groupUpdate, m.selfLID)
	switch {
	case lonely && m.lonelyTimer == nil:
		call := m.call
		m.lonelyTimer = time.AfterFunc(groupLonelyTimeout, func() { e.endLonelyGroupCall(call) })
		e.c.log.Info().Str("call_id", callID).Dur("timeout", groupLonelyTimeout).Msg("alone in the group call; it ends if nobody comes back")
	case !lonely && m.lonelyTimer != nil:
		m.lonelyTimer.Stop()
		m.lonelyTimer = nil
		e.c.log.Debug().Str("call_id", callID).Msg("someone is back in the group call")
	}
}

func (e *engine) endLonelyGroupCall(call *Call) {
	e.mu.Lock()
	m := e.calls[call.id]
	still := m != nil && m.call == call && m.groupUpdate != nil &&
		!othersConnected(*m.groupUpdate, m.selfLID)
	if m != nil && m.call == call {
		m.lonelyTimer = nil
	}
	e.mu.Unlock()
	if !still || call.State() == CallPhaseEnded {
		return
	}
	e.c.log.Info().Str("call_id", call.id).Msg("alone in the group call too long; leaving it")
	if err := e.hangupWithReason(call, "lonely_timeout"); err != nil {
		e.c.log.Warn().Err(err).Str("call_id", call.id).Msg("leave lonely group call failed")
	}
}
