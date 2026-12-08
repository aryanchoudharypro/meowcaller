package meowcaller

import (
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func voiceChatNotice(callID, reason string) *events.CallOffer {
	group := types.NewJID("120363000000000001", types.GroupServer)
	offer := &waBinary.Node{
		Tag: "offer",
		Attrs: waBinary.Attrs{
			"call-id": callID, "call-creator": creatorJID(), "group-jid": group, "lightweight": "1",
		},
		Content: []waBinary.Node{
			{Tag: "audio", Attrs: waBinary.Attrs{"enc": "opus", "rate": "16000"}},
			{Tag: "silence", Attrs: waBinary.Attrs{"reason": reason}},
			{Tag: "group_info", Attrs: waBinary.Attrs{
				"call-id": callID, "call-creator": creatorJID(), "group-jid": group,
				"connected-limit": "32", "media": "audio", "phash": "1:M4bdjXHb", "transaction-id": "250",
			}, Content: []waBinary.Node{
				{Tag: "user", Attrs: waBinary.Attrs{"jid": creatorJID(), "state": "connected"}, Content: []waBinary.Node{
					{Tag: "device", Attrs: waBinary.Attrs{"jid": creatorJID()}},
				}},
			}},
		},
	}
	return &events.CallOffer{
		BasicCallMeta: types.BasicCallMeta{From: creatorJID(), CallID: callID, CallCreator: creatorJID(), GroupJID: group, Timestamp: time.Now()},
		Data:          offer,
	}
}

func TestVoiceChatNoticeIsJoinableAndWaveIsReported(t *testing.T) {
	eng, _ := testEngineWithIncomingCall("OTHER")
	delete(eng.calls, "OTHER")
	var rang bool
	eng.c.OnIncomingCall(func(*Call) { rang = true })
	var waves []VoiceChatWave
	eng.c.OnVoiceChatWave(func(w VoiceChatWave) { waves = append(waves, w) })

	eng.onOffer(voiceChatNotice("VC1", "vc_init"))
	got := eng.c.JoinableCalls()
	if rang || len(got) != 1 || !got[0].VoiceChat || got[0].Phash != "1:M4bdjXHb" || got[0].Connected != 1 {
		t.Fatalf("joinable after vc_init = %+v (rang %t)", got, rang)
	}
	if len(waves) != 0 {
		t.Fatalf("vc_init reported as a wave: %+v", waves)
	}

	eng.onOffer(voiceChatNotice("VC1", "vc_wave_all"))
	if rang || len(waves) != 1 || waves[0].Reason != "vc_wave_all" || !waves[0].VoiceChat || waves[0].GroupJID.IsEmpty() {
		t.Fatalf("waves = %+v (rang %t)", waves, rang)
	}
}

func TestVoiceChatLonelyTimerEndsTheChat(t *testing.T) {
	old := VoiceChatLonelyTimeout
	VoiceChatLonelyTimeout = 20 * time.Millisecond
	defer func() { VoiceChatLonelyTimeout = old }()
	eng, call, sent := testEngineWithGroupInvite("VC2")
	m := eng.calls["VC2"]
	m.voiceChat = true
	m.selfLID = peerJID().String()
	m.groupUpdate.Participants = []groupCallParticipant{{JID: peerJID(), State: "connected"}}
	var reason string
	call.OnEnd(func(r string) { reason = r })

	eng.checkVoiceChatLonely("VC2")
	time.Sleep(100 * time.Millisecond)
	if reason != CallEndLonelyTimeout {
		t.Fatalf("lonely voice chat ended with %q", reason)
	}
	if len(*sent) == 0 || (*sent)[len(*sent)-1].GetChildren()[0].Tag != "terminate" {
		t.Fatal("no terminate sent for the lonely voice chat")
	}
}

func TestVoiceChatLonelyTimerStopsWhenSomeoneJoins(t *testing.T) {
	old := VoiceChatLonelyTimeout
	VoiceChatLonelyTimeout = 30 * time.Millisecond
	defer func() { VoiceChatLonelyTimeout = old }()
	eng, call, _ := testEngineWithGroupInvite("VC3")
	m := eng.calls["VC3"]
	m.voiceChat = true
	m.selfLID = peerJID().String()
	m.groupUpdate.Participants = []groupCallParticipant{{JID: peerJID(), State: "connected"}}
	ended := false
	call.OnEnd(func(string) { ended = true })
	eng.checkVoiceChatLonely("VC3")
	eng.mu.Lock()
	m.groupUpdate.Participants = append(m.groupUpdate.Participants, groupCallParticipant{JID: creatorJID(), State: "connected"})
	eng.mu.Unlock()
	eng.checkVoiceChatLonely("VC3")
	time.Sleep(80 * time.Millisecond)
	if ended {
		t.Fatal("voice chat ended although someone joined")
	}
}
