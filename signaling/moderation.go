package signaling

import (
	"strconv"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

// BuildMuteRequest asks one group-call participant to mute: a <mute_v2> that
// carries request-state instead of mute-state, sent to that participant.
func BuildMuteRequest(callID string, to, creator types.JID, requestID string) waBinary.Node {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/wasm.lock.json#L1-L4
	return callWrap(to, &requestID, waBinary.Node{
		Tag:   "mute_v2",
		Attrs: waBinary.Attrs{"call-id": callID, "call-creator": creator, "request-state": "1"},
	})
}

// BuildRemoveUser asks the call server to remove one participant from a group
// call this account administers.
func BuildRemoveUser(callID string, creator, user types.JID, requestID string) waBinary.Node {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/wasm.lock.json#L1-L4
	return callWrap(types.NewJID(callID, "call"), &requestID, waBinary.Node{
		Tag:   "remove_user",
		Attrs: waBinary.Attrs{"call-id": callID, "call-creator": creator, "jid": user},
	})
}

// BuildPeerState tells the call server the new roster state of one person in a
// group call, such as "cancel_offer" to stop ringing them. at is when it changed.
func BuildPeerState(callID string, creator, user types.JID, state string, at time.Time, requestID string) waBinary.Node {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk serialize_peer_state (func 12363, group_call.cc): t is Unix milliseconds.
	return callWrap(types.NewJID(callID, "call"), &requestID, waBinary.Node{
		Tag: "peer_state",
		Attrs: waBinary.Attrs{
			"call-id": callID, "call-creator": creator,
			"t": strconv.FormatInt(at.UnixMilli(), 10),
		},
		Content: []waBinary.Node{{Tag: "user", Attrs: waBinary.Attrs{"state": state, "jid": user}}},
	})
}

// BuildCancelOffer stops ringing the given bots in a group call. The server
// drops the connection when it names a person; they take BuildPeerState.
func BuildCancelOffer(callID string, creator types.JID, users []types.JID, requestID string) waBinary.Node {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk serialize_cancel_offer (func 12356 via 16075, group_call.cc): populate_common_call_attr, then one <participant jid> per user, the same shape as serialize_remove.
	kids := make([]waBinary.Node, 0, len(users))
	for _, u := range users {
		kids = append(kids, waBinary.Node{Tag: "participant", Attrs: waBinary.Attrs{"jid": u}})
	}
	return callWrap(types.NewJID(callID, "call"), &requestID, waBinary.Node{
		Tag:     "cancel_offer",
		Attrs:   waBinary.Attrs{"call-id": callID, "call-creator": creator},
		Content: kids,
	})
}
