package meowcaller

import (
	"context"

	"github.com/purpshell/meowcaller/signaling"
	"go.mau.fi/whatsmeow/types"
)

// An outgoing 1:1 call rings every device of the callee until one of them
// answers. This file holds what follows from that: which device speaks for the
// callee, and telling the others to stop ringing.

// dismissOtherCalleeDevices tells the callee devices our offer rang, except
// the one that settled the call, to stop ringing: one <terminate> to the
// callee's user address with the devices in a <destination>, once per call.
// reason is "accepted_elsewhere" or "rejected_elsewhere", or empty when the
// callee's phone ended the call with a terminate of its own.
func (e *engine) dismissOtherCalleeDevices(callID string, settledBy types.JID, reason string) {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk caller_determine_callee_device_jid (func 12624, call_membership.cc), called by handle_accept, handle_reject and handle_terminate, -> make_and_send_terminate_impl (func 13633) with every device but the determined one -> serialize_terminate (func 12332).
	e.mu.Lock()
	m := e.calls[callID]
	// A sender in another identity space than the devices we rang (a
	// phone-number JID for a LID offer) can't be told apart from its siblings,
	// so none are dismissed: that would end the answering device.
	if m == nil || m.group || m.direction != CallDirectionOutgoing || m.notifiedOtherDevices ||
		settledBy.IsEmpty() || !sharesUserWithAny(m.offeredDevices, settledBy) {
		e.mu.Unlock()
		return
	}
	var others []types.JID
	for _, dev := range m.offeredDevices {
		if dev != settledBy {
			others = append(others, dev)
		}
	}
	if len(others) == 0 {
		e.mu.Unlock()
		return
	}
	m.notifiedOtherDevices = true
	params := &signaling.TerminateParams{
		CallID: callID, To: m.peerBareJID, CallCreator: m.creator, TargetDevices: others,
	}
	e.mu.Unlock()
	if reason != "" {
		params.Reason = &reason
	}
	term := signaling.BuildTerminate(params)
	term.Attrs["id"] = e.c.wa.DangerousInternals().GenerateRequestID()
	if err := e.transmitCallNode(context.Background(), term); err != nil {
		e.c.log.Warn().Err(err).Str("call_id", callID).Str("reason", reason).Msg("telling the callee's other devices to stop ringing failed")
		return
	}
	names := make([]string, len(others))
	for i, dev := range others {
		names[i] = dev.String()
	}
	e.c.log.Info().Str("call_id", callID).Str("reason", reason).Str("settled_by", settledBy.String()).
		Int("device_count", len(others)).Strs("devices", names).
		Msg("told the callee's other devices to stop ringing")
}

// fromOtherCalleeDevice reports whether from is a device of the callee other
// than the one that answered our 1:1 call. WA's engine ignores every message
// from such a device: a phone that rings out or is declined after a linked
// device answered says nothing about the call. An address in another form
// never counts, so it can't keep a call from ending.
func (e *engine) fromOtherCalleeDevice(callID string, from types.JID) bool {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk func 13712 (message_router.cc: "ignore message from non active device of peer"), once the callee device is determined.
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.calls[callID]
	return m != nil && !m.group && m.direction == CallDirectionOutgoing && m.sentCallerTransport &&
		from.User == m.from.User && from.Server == m.from.Server && from.Device != m.from.Device
}

// fromRingingLinkedDevice reports whether from is a linked device of the
// callee while our 1:1 call still rings. Its terminate speaks for that device
// only; the phone and the other devices keep ringing.
func (e *engine) fromRingingLinkedDevice(callID string, from types.JID) bool {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk handle_terminate (func 13707, basic.cc: "ignoring terminate from companion device").
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.calls[callID]
	return m != nil && !m.group && m.direction == CallDirectionOutgoing && !m.sentCallerTransport &&
		from.Device != 0 && sharesUserWithAny(m.offeredDevices, from)
}
