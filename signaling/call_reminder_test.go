package signaling

import (
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

func TestParseGroupCallReminderType(t *testing.T) {
	creator := types.NewJID("1", types.HiddenUserServer)
	node := waBinary.Node{Tag: "group_call_reminder", Attrs: waBinary.Attrs{
		"call-id": "C1", "call-creator": creator, "ts": "1700000000", "type": "link_creator_waiting_room_joined",
	}}
	r, err := ParseGroupCallReminder(&node, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.Type != ReminderWaitingRoomJoined || r.Timestamp != 1700000000 || r.CallID != "C1" {
		t.Fatalf("unexpected %+v", r)
	}
}

func TestBuildDuration(t *testing.T) {
	creator := types.NewJID("1", types.HiddenUserServer)
	n := BuildDuration(&DurationParams{CallID: "C1", CallCreator: creator, Peer: creator, Type: "1x1", AudioMs: 65000, VideoMs: 0}, "r1")
	d := n.GetChildren()[0]
	if n.Attrs["to"] != types.NewJID("", "call") || d.Tag != "duration" || d.Attrs["audio_duration"] != "65000" || d.Attrs["type"] != "1x1" {
		t.Fatalf("unexpected %v", n)
	}
	if _, ok := d.Attrs["video_duration"]; ok {
		t.Fatalf("video_duration written for 0 s: %v", d.Attrs)
	}
}

func TestBuildDurationLeavesOutZeroDurations(t *testing.T) {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj serialize_duration (func 12416) writes audio_duration and video_duration only when above 0.
	creator := types.NewJID("1", types.HiddenUserServer)
	n := BuildDuration(&DurationParams{CallID: "C1", CallCreator: creator, Peer: creator, Type: "1x1"}, "r1")
	d := n.GetChildren()[0]
	for _, k := range []string{"audio_duration", "video_duration"} {
		if _, ok := d.Attrs[k]; ok {
			t.Fatalf("%s written for 0 s: %v", k, d.Attrs)
		}
	}
	n = BuildDuration(&DurationParams{CallID: "C1", CallCreator: creator, Type: "1x1", AudioMs: 40000, VideoMs: 12000}, "r1")
	d = n.GetChildren()[0]
	if d.Attrs["audio_duration"] != "40000" || d.Attrs["video_duration"] != "12000" {
		t.Fatalf("durations = %v, want 40000 and 12000", d.Attrs)
	}
}

func TestBuildPeerState(t *testing.T) {
	creator := types.NewJID("1", types.HiddenUserServer)
	user := types.NewJID("2", types.HiddenUserServer)
	n := BuildPeerState("C1", creator, user, "cancel_offer", time.UnixMilli(1798469148997), "r1")
	if n.Attrs["to"] != types.NewJID("C1", "call") || n.Attrs["id"] != "r1" {
		t.Fatalf("envelope = %v", n.Attrs)
	}
	c := n.GetChildren()[0]
	if c.Tag != "peer_state" || c.Attrs["call-id"] != "C1" || c.Attrs["call-creator"] != creator || c.Attrs["t"] != "1798469148997" {
		t.Fatalf("unexpected %v", c)
	}
	users := c.GetChildren()
	if len(users) != 1 || users[0].Tag != "user" || users[0].Attrs["state"] != "cancel_offer" || users[0].Attrs["jid"] != user {
		t.Fatalf("users = %v", users)
	}
}

func TestBuildCancelOffer(t *testing.T) {
	creator := types.NewJID("1", types.HiddenUserServer)
	user := types.NewJID("2", types.HiddenUserServer)
	n := BuildCancelOffer("C1", creator, []types.JID{user}, "r1")
	c := n.GetChildren()[0]
	if c.Tag != "cancel_offer" || len(c.GetChildren()) != 1 || c.GetChildren()[0].Attrs["jid"] != user {
		t.Fatalf("unexpected %v", n)
	}
}

func TestBuildCallLinkApprovalToggle(t *testing.T) {
	n, err := BuildCallLinkApprovalToggle("TOK", CallLinkMediaVideo, true, "r1")
	if err != nil {
		t.Fatal(err)
	}
	c := n.GetChildren()[0]
	if n.Attrs["to"] != types.NewJID("", "call") || c.Tag != "waiting_room_toggle" || c.Attrs["enabled"] != "1" || c.Attrs["link-token"] != "TOK" || c.Attrs["media"] != "video" {
		t.Fatalf("unexpected %v", n)
	}
	ok := waBinary.Node{Tag: "ack", Content: []waBinary.Node{{Tag: "waiting_room_toggle"}}}
	if err := ParseCallLinkApprovalToggleAck(&ok); err != nil {
		t.Fatal(err)
	}
}

func TestGroupRelayEndpointXTokenID(t *testing.T) {
	node := waBinary.Node{Tag: "te2", Attrs: waBinary.Attrs{"relay_id": "0", "relay_name": "del3c02", "xtoken_id": "2", "c2r_rtt": "8"},
		Content: []byte{57, 144, 49, 50, 0x0d, 0x96}}
	ep, err := parseGroupRelayEndpoint(&node)
	if err != nil {
		t.Fatal(err)
	}
	if ep.TokenID != 2 || !ep.IsXPop {
		t.Fatalf("want token 2 from xtoken_id, got %+v", ep)
	}
}
