package signaling

import (
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

func TestVoiceChatPhashMatchesWAWebPhashV1(t *testing.T) {
	// Expected value computed with WA Web's phashV1 recipe (SHA-1 of the sorted,
	// joined LID user JIDs, first 6 bytes, base64). The same code reproduced the
	// phash of a real vc_wave_all offer from its group's member list.
	members := []types.JID{
		types.NewJID("333", types.HiddenUserServer),
		types.NewADJID("1001", 0, 12).ToNonAD(),
		types.NewJID("22", types.HiddenUserServer),
		types.NewJID("333", types.HiddenUserServer),
	}
	members[1].Server = types.HiddenUserServer
	got, err := VoiceChatPhash(members)
	if err != nil {
		t.Fatal(err)
	}
	if got != "1:M4bdjXHb" {
		t.Fatalf("phash = %s, want 1:M4bdjXHb", got)
	}
	if _, err = VoiceChatPhash([]types.JID{types.NewJID("1", types.DefaultUserServer)}); err == nil {
		t.Fatal("phash accepted a phone-number JID")
	}
}

func TestBuildVoiceChatOfferShape(t *testing.T) {
	self := types.NewJID("1001", types.HiddenUserServer)
	group := types.NewJID("120363000000000001", types.GroupServer)
	node, err := BuildVoiceChatOffer(VoiceChatOfferParams{
		CallID: "VC1", CallCreator: self, GroupJID: group, Phash: "1:M4bdjXHb",
		Self: GroupCallParticipant{JID: self, Devices: []GroupCallDevice{{JID: self, CapabilityVersion: 1, Capability: CapabilityOffer}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if node.Attrs["to"] != types.NewJID("VC1", "call") {
		t.Fatalf("offer to %v", node.Attrs["to"])
	}
	offer := node.GetChildren()[0]
	if offer.Attrs["group-jid"] != group || offer.Attrs["lightweight"] != nil {
		t.Fatalf("offer attrs %v", offer.Attrs)
	}
	if _, ok := offer.GetOptionalChildByTag("silence"); ok {
		t.Fatal("start offer carries a silence reason; the server assigns vc_init")
	}
	info, ok := offer.GetOptionalChildByTag("group_info")
	if !ok || info.Attrs["phash"] != "1:M4bdjXHb" || len(info.GetChildren()) != 1 {
		t.Fatalf("group_info = %v", info)
	}
	if OfferPhash(&offer) != "1:M4bdjXHb" {
		t.Fatal("OfferPhash did not read the phash back")
	}
}

func TestBuildVoiceChatWaveIsSilentAndLightweight(t *testing.T) {
	self := types.NewJID("1001", types.HiddenUserServer)
	group := types.NewJID("120363000000000001", types.GroupServer)
	node, err := BuildVoiceChatWave(VoiceChatWaveParams{
		CallID: "VC1", CallCreator: self, GroupJID: group, Phash: "1:M4bdjXHb", Reason: SilenceVoiceChatWaveAll,
		Connected: []GroupCallParticipant{{JID: self, State: "connected", Devices: []GroupCallDevice{{JID: self}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	offer := node.GetChildren()[0]
	reason, _ := OfferSilence(&offer)
	if reason != SilenceVoiceChatWaveAll || offer.Attrs["lightweight"] != "1" {
		t.Fatalf("wave offer = %v", offer)
	}
	if _, err = BuildVoiceChatWave(VoiceChatWaveParams{CallID: "VC1", CallCreator: self, GroupJID: group, Phash: "1:x", Reason: "privacy"}); err == nil {
		t.Fatal("wave accepted a non-wave reason")
	}
}

func TestOfferSilenceReadsFirstWave(t *testing.T) {
	offer := waBinary.Node{Tag: "offer", Content: []waBinary.Node{{Tag: "silence", Attrs: waBinary.Attrs{"reason": "vc_wave", "is_first_wave": "1"}}}}
	reason, first := OfferSilence(&offer)
	if reason != SilenceVoiceChatWave || !first || !IsVoiceChatSilence(reason) || IsVoiceChatSilence(SilenceWave) {
		t.Fatalf("silence = %q first %t", reason, first)
	}
}
