package signaling

import (
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

// DurationParams are the inputs to BuildDuration.
type DurationParams struct {
	CallID      string
	CallCreator types.JID
	Peer        types.JID
	Type        string // "1x1", "genai" or "group"
	// AudioMs and VideoMs are the call's time without and with video, in
	// milliseconds, as WA's engine reads them from its call info.
	AudioMs uint32
	VideoMs uint32
}

// BuildDuration builds the <duration> stats stanza sent to the call server
// when a connected call ends.
func BuildDuration(p *DurationParams, requestID string) waBinary.Node {
	// Source of truth: wasm serialize_duration (func 14127, stats.cc) and make_and_send_duration_msg (func 12623, call_signaling_sender.cc): target "call", type 1x1/genai, peer, audio_duration, video_duration.
	// serialize_duration (func 12416 in build rEjXwUYzMaj) writes each duration through the helper that skips a value of 0 (func 12333).
	attrs := waBinary.Attrs{"call-id": p.CallID, "call-creator": p.CallCreator, "type": p.Type}
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj end_call_no_msg_internal (func 12467) passes call info audio_duration and video_duration (milliseconds: wa_call_get_call_info_internal, func 12196, splits call_active_duration, which WAWebCallTimer divides by 1000) to the duration message unchanged.
	putPositive(attrs, "audio_duration", p.AudioMs)
	putPositive(attrs, "video_duration", p.VideoMs)
	if !p.Peer.IsEmpty() {
		attrs["peer"] = p.Peer
	}
	return waBinary.Node{
		Tag: "call", Attrs: waBinary.Attrs{"to": types.NewJID("", "call"), "id": requestID},
		Content: []waBinary.Node{{Tag: "duration", Attrs: attrs}},
	}
}
