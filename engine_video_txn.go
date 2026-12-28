package meowcaller

import (
	"strconv"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/purpshell/meowcaller/signaling"
)

// videoStateNode builds our <video state> stanza, numbered when the call's
// voip_settings ask for it, so the peer can drop one that arrives late.
func (e *engine) videoStateNode(params signaling.VideoStateParams) waBinary.Node {
	// Source of truth: WA Web VoIP wasm 42d4208f fill_common_video_state_msg (func 12759, video_state.cc)
	params.WrapperID = e.nextCallNodeID()
	e.mu.Lock()
	if m := e.calls[params.CallID]; m != nil && m.videoTxnSend {
		m.videoTxnOut++
		params.TransactionID = m.videoTxnOut
	}
	e.mu.Unlock()
	return signaling.BuildVideoStateWithParams(params)
}

// videoStateSender is who sent the <video state> in this <call>.
func videoStateSender(callNode *waBinary.Node) types.JID {
	// Source of truth: WA Web VoIP wasm 42d4208f handle_video_state (func 12712, basic.cc), which looks its peer up by the sender.
	ag := callNode.AttrGetter()
	if participant := ag.OptionalJIDOrEmpty("participant"); !participant.IsEmpty() {
		return participant
	}
	return ag.OptionalJIDOrEmpty("from")
}

// videoStateIgnored reports why a received <video state> must not change the
// call, or "": it came from another device of ours, or a newer one from the same
// participant was already handled.
func (e *engine) videoStateIgnored(callNode, video *waBinary.Node) string {
	// Source of truth: WA Web VoIP wasm 42d4208f handle_video_state (func 12712, basic.cc): "ignoring VideoState from self-other-device", "stale stanza from peer"
	from := videoStateSender(callNode)
	if e.isOwnUser(from) {
		return "own_other_device"
	}
	ag := video.AttrGetter()
	txn, err := strconv.ParseUint(ag.OptionalString("transaction-id"), 10, 32)
	if err != nil || txn == 0 {
		return ""
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.calls[ag.OptionalString("call-id")]
	if m == nil {
		return ""
	}
	if last := m.videoTxnIn[from.User]; uint32(txn) <= last {
		if m.videoTxnEnforce {
			return "stale_transaction"
		}
		return ""
	}
	if m.videoTxnIn == nil {
		m.videoTxnIn = map[string]uint32{}
	}
	m.videoTxnIn[from.User] = uint32(txn)
	return ""
}

// forgetAbsentVideoTxnsLocked drops the last <video state> number of everyone
// who isn't connected: someone who leaves and comes back counts from 1 again,
// and every camera change of theirs would be taken for an old one.
func (m *engineCall) forgetAbsentVideoTxnsLocked(update groupCallUpdate) {
	// Seen live 2026-12-28: a phone rejoined and its transaction-ids 1 and 2 were dropped as stale.
	for user := range m.videoTxnIn {
		connected := false
		for _, p := range update.Participants {
			connected = connected || p.State == "connected" && p.JID.User == user
		}
		if !connected {
			delete(m.videoTxnIn, user)
		}
	}
}
