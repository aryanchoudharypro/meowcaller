package signaling

import (
	"os"
	"strings"
	"testing"
)

// TestParseVoipSettings is the KAT for the voip_settings parser, wired to the
// captured sample blob (use_mlow_codec_v1="true", frame_ms="60",
// target_bitrate="24000"). Skipped until ParseVoipSettings lands.
func TestParseVoipSettings(t *testing.T) {
	raw, err := os.ReadFile("testdata/voip_settings_sample.json")
	if err != nil {
		t.Fatal(err)
	}
	vs, err := ParseVoipSettings(raw)
	if err != nil {
		t.Fatalf("ParseVoipSettings: %v", err)
	}
	if !vs.Present {
		t.Error("Present = false, want true")
	}
	if !vs.UseMlowCodecV1 {
		t.Error("UseMlowCodecV1 = false, want true (sample sets it true)")
	}
	if vs.FrameMs != 60 {
		t.Errorf("FrameMs = %d, want 60", vs.FrameMs)
	}
	if vs.TargetBitrate != 24000 {
		t.Errorf("TargetBitrate = %d, want 24000", vs.TargetBitrate)
	}
}

// TestParseVoipSettingsOpus pins the codec lever: use_mlow_codec_v1="false" must
// parse to UseMlowCodecV1=false. Skipped until ParseVoipSettings lands.
func TestParseVoipSettingsOpus(t *testing.T) {
	vs, err := ParseVoipSettings([]byte(`{"encode":{"use_mlow_codec_v1":"false","frame_ms":"60"}}`))
	if err != nil {
		t.Fatalf("ParseVoipSettings: %v", err)
	}
	if vs.UseMlowCodecV1 {
		t.Error("UseMlowCodecV1 = true, want false")
	}
}

// Today's settings (keys as the server sends them) ask for nothing above
// wideband; the keys WA's engine reads for more are reported when present.
func TestHighQualityAudioSettingsAreReported(t *testing.T) {
	today := []byte(`{"encode":{"complexity":"5","frame_ms":"60","max_frames_per_packet":"3"},` +
		`"options":{"relay_ping_sample_rate":"3","network_optimizer_random_probe_sample_rate":"0","neteq_enable_codec_plc":"true"},` +
		`"bwe":{"sbwe_max_target_bitrate":"100000"}}`)
	if got := HighQualityAudioSettings(today); len(got) != 0 {
		t.Fatalf("today's settings reported as high quality: %v", got)
	}
	someday := []byte(`{"encode":{"opus_max_bandwidth":"4","force_swb":"1"},"options":{"enable_48khz_rtp_clock":"true"}}`)
	got := HighQualityAudioSettings(someday)
	want := []string{"encode.force_swb=1", "encode.opus_max_bandwidth=4", "options.enable_48khz_rtp_clock=true"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestParseVoipSettingsEdgerayDTLSActive(t *testing.T) {
	vs, err := ParseVoipSettings([]byte(`{"options":{"enable_edgeray_dtls_active_mode":"1"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !vs.EdgerayDTLSActive {
		t.Fatal("enable_edgeray_dtls_active_mode=1 not read")
	}
	vs, _ = ParseVoipSettings([]byte(`{"options":{}}`))
	if vs.EdgerayDTLSActive {
		t.Fatal("absent flag read as on")
	}
}

func TestParseVoipSettingsRelayTimeoutsAndNack(t *testing.T) {
	// Values from a live voip_settings blob (2026-11-03 logs).
	vs, err := ParseVoipSettings([]byte(`{"options":{"relay_unresponsive_timeout":"4000","relay_unresponsive_reset_timeout":"7500","enable_hbh_nack_audio":"true","enable_hbh_nack_video":"false","audio_nack_max_seq_req":"10"},"rc":{"audio_nack_max_jb_delay":"700"},"vid_rc":{"pli_freeze_timeout":"2500"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if vs.RelayUnresponsiveMs != 4000 || vs.RelayUnresponsiveResetMs != 7500 || vs.PLIFreezeMs != 2500 {
		t.Fatalf("timeouts %d/%d/%d", vs.RelayUnresponsiveMs, vs.RelayUnresponsiveResetMs, vs.PLIFreezeMs)
	}
	if vs.AudioNackOff || !vs.VideoNackOff || vs.AudioNackMaxSeqs != 10 || vs.AudioNackMaxAgeMs != 700 {
		t.Fatalf("nack settings %+v", vs)
	}
	vs, _ = ParseVoipSettings([]byte(`{"options":{}}`))
	if vs.AudioNackOff || vs.VideoNackOff || vs.RelayUnresponsiveMs != 0 {
		t.Fatal("absent settings read as set")
	}
}

func TestVoipSettingsReadVideoNumberingAndBuckets(t *testing.T) {
	vs, err := ParseVoipSettings([]byte(`{"options":{"video_state_txn_id_send_enabled":"true","video_state_txn_id_recv_enforce":"1"},"test":{"bucket_id_list":"164285,165581"}}`))
	if err != nil || !vs.VideoTxnSend || !vs.VideoTxnEnforce || vs.ABTestBuckets != "164285,165581" {
		t.Fatalf("settings = %+v (%v)", vs, err)
	}
}

func TestParseVoipSettingsRelaySignatures(t *testing.T) {
	for raw, want := range map[string]int{
		`{"options":{"enable_hbh_warp_mi_req_bitmap":"2"}}`: 2, // as sent on 2026-12-28
		`{"options":{"enable_hbh_warp_mi_req_bitmap":3}}`:   3,
		`{"options":{}}`: 0,
	} {
		vs, err := ParseVoipSettings([]byte(raw))
		if err != nil || vs.HBHWarpMIBitmap != want {
			t.Errorf("%s: bitmap %d (%v), want %d", raw, vs.HBHWarpMIBitmap, err, want)
		}
	}
}
