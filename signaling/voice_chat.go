package signaling

import (
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"sort"
	"strings"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

// Offer silence reasons that belong to group voice chats and waves, from the
// wasm's wa_call_offer_silence_reason_to_cstr table.
const (
	SilenceVoiceChatInit    = "vc_init"
	SilenceVoiceChatWave    = "vc_wave"
	SilenceVoiceChatWaveAll = "vc_wave_all"
	SilenceWave             = "wave"
)

// IsVoiceChatSilence reports whether an offer silence reason is a voice chat
// notice (started, or a wave to one person or everyone).
func IsVoiceChatSilence(reason string) bool {
	// Source of truth: wasm wa_call_offer_silence_reason_to_cstr (func 13719, table at 1378200): reasons 6-8.
	switch reason {
	case SilenceVoiceChatInit, SilenceVoiceChatWave, SilenceVoiceChatWaveAll:
		return true
	}
	return false
}

// SilenceNeverRings reports whether an offer with this silence reason is never
// rung, in a 1:1 or a group call.
func SilenceNeverRings(reason string) bool {
	// Source of truth: WA Web WAWebVoipCallOfferRingWindow canCallOfferStillRing
	switch reason {
	case "added_as_link_creator", "added_for_device_switching", "group_chat_add", "group_setting",
		"lightweight", "privacy", "scheduled",
		SilenceVoiceChatInit, SilenceVoiceChatWave, SilenceVoiceChatWaveAll, SilenceWave:
		return true
	}
	return false
}

// OfferSilence reads an offer's <silence reason=...> child and its
// is_first_wave flag; reason is empty when the offer rings normally.
func OfferSilence(offer *waBinary.Node) (reason string, firstWave bool) {
	// Source of truth: wasm deserialize_offer (func 12302, stanzas/basic.cc): silence, is_first_wave.
	if offer == nil {
		return "", false
	}
	silence, ok := offer.GetOptionalChildByTag("silence")
	if !ok {
		return "", false
	}
	attrs := silence.AttrGetter()
	return attrs.OptionalString("reason"), attrs.OptionalString("is_first_wave") == "1"
}

// OfferPhash reads the group phash a voice chat offer carries on <group_info>.
func OfferPhash(offer *waBinary.Node) string {
	// Source of truth: wasm fill_group_info (func 12262, shared_elements/group.cc): phash.
	if offer == nil {
		return ""
	}
	info, ok := offer.GetOptionalChildByTag("group_info")
	if !ok {
		return ""
	}
	return info.AttrGetter().OptionalString("phash")
}

// VoiceChatPhash is WA Web's phashV1 of a group's members: SHA-1 over the
// sorted, concatenated LID user JIDs (ours included), first 6 bytes in base64,
// prefixed "1:".
func VoiceChatPhash(members []types.JID) (string, error) {
	// Source of truth: WA Web WAWebPhashUtils.phashV1 and WAWebVoipVoiceChatUtils.getVoiceChatGroupPhash (bundle 2.3000.1052559453).
	seen := make(map[string]struct{}, len(members))
	list := make([]string, 0, len(members))
	for _, member := range members {
		if member.Server != types.HiddenUserServer {
			return "", fmt.Errorf("signaling: voice chat phash: %s is not a LID", member)
		}
		user := member.ToNonAD().String()
		if _, dup := seen[user]; dup {
			continue
		}
		seen[user] = struct{}{}
		list = append(list, user)
	}
	if len(list) == 0 {
		return "", fmt.Errorf("signaling: voice chat phash: no members")
	}
	sort.Strings(list)
	sum := sha1.Sum([]byte(strings.Join(list, "")))
	return "1:" + base64.StdEncoding.EncodeToString(sum[:6]), nil
}

// VoiceChatOfferParams are the wire inputs for starting a group voice chat.
type VoiceChatOfferParams struct {
	CallID      string
	CallCreator types.JID
	GroupJID    types.JID
	Phash       string
	// Self is our own roster entry: our LID user with this device and its capability.
	Self GroupCallParticipant
}

// BuildVoiceChatOffer builds the offer that starts a voice chat: a group-bound
// initial offer whose <group_info> carries the member phash and only us. The
// server tells the other members with silent vc_init offers.
func BuildVoiceChatOffer(params VoiceChatOfferParams) (waBinary.Node, error) {
	// Source of truth: wasm serialize_offer (func 12314, stanzas/basic.cc): group_info phash + user nodes.
	if params.CallID == "" || params.CallCreator.IsEmpty() || params.GroupJID.IsEmpty() || params.Phash == "" {
		return waBinary.Node{}, fmt.Errorf("signaling: build voice chat offer: call, creator, group and phash are required")
	}
	users, err := buildGroupUsers([]GroupCallParticipant{params.Self}, params.CallCreator, false)
	if err != nil {
		return waBinary.Node{}, err
	}
	children := []waBinary.Node{
		audioOpus("8000"), audioOpus("16000"),
		{Tag: "net", Attrs: waBinary.Attrs{"medium": "3"}},
		{Tag: "group_info", Attrs: waBinary.Attrs{"phash": params.Phash}, Content: users},
	}
	offer := offerAction("offer", params.CallID, params.CallCreator, children)
	offer.Attrs["group-jid"] = params.GroupJID
	return callWrap(types.NewJID(params.CallID, "call"), nil, offer), nil
}

// VoiceChatWaveParams are the wire inputs for waving to a voice chat's members.
type VoiceChatWaveParams struct {
	CallID      string
	CallCreator types.JID
	GroupJID    types.JID
	Phash       string
	// Reason is SilenceVoiceChatWaveAll or SilenceVoiceChatWave.
	Reason string
	// Connected is who is in the voice chat now.
	Connected []GroupCallParticipant
}

// BuildVoiceChatWave builds a wave: a lightweight offer for the running voice
// chat with <silence reason="vc_wave_all"/>, which members see as "X wants to
// talk now" instead of ringing.
func BuildVoiceChatWave(params VoiceChatWaveParams) (waBinary.Node, error) {
	// Source of truth: wasm wa_call_wave_internal (func 13058) -> make_and_send_offer; wa_apply_offer_silence_reason (func 13740) sets lightweight for reasons 7, 8, 12.
	if params.CallID == "" || params.CallCreator.IsEmpty() || params.GroupJID.IsEmpty() || params.Phash == "" {
		return waBinary.Node{}, fmt.Errorf("signaling: build voice chat wave: call, creator, group and phash are required")
	}
	if params.Reason != SilenceVoiceChatWave && params.Reason != SilenceVoiceChatWaveAll {
		return waBinary.Node{}, fmt.Errorf("signaling: build voice chat wave: unexpected reason %q", params.Reason)
	}
	users, err := buildGroupUsers(params.Connected, types.EmptyJID, false)
	if err != nil {
		return waBinary.Node{}, err
	}
	// ASSUMPTION: the wave goes to the call like the start offer and the server
	// fans it out by the phash, as the vc_wave_all offers members receive carry
	// the phash and only the connected roster. A refusal ack would disprove it.
	children := []waBinary.Node{
		audioOpus("8000"), audioOpus("16000"),
		{Tag: "silence", Attrs: waBinary.Attrs{"reason": params.Reason}},
		{Tag: "net", Attrs: waBinary.Attrs{"medium": "3"}},
		{Tag: "group_info", Attrs: waBinary.Attrs{"phash": params.Phash}, Content: users},
	}
	offer := offerAction("offer", params.CallID, params.CallCreator, children)
	offer.Attrs["group-jid"] = params.GroupJID
	offer.Attrs["lightweight"] = "1"
	return callWrap(types.NewJID(params.CallID, "call"), nil, offer), nil
}
