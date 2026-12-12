package srtp

import (
	"bytes"
	"encoding/base64"
	"testing"

	"github.com/purpshell/meowcaller/util"
)

func TestHbhSrtcpCandidatesFollowWAsSplitAndPairing(t *testing.T) {
	hbhKey := make([]byte, 30)
	for i := range hbhKey {
		hbhKey[i] = byte(i*7 + 3)
	}
	candidates := HbhSrtcpReceiveCandidates(hbhKey)
	if len(candidates) != 2 || candidates[0].Name != "downlink" || candidates[1].Name != "plain" {
		t.Fatalf("candidates %+v, want downlink then plain", candidates)
	}
	// WA's split: 14-byte salt first, then the 16-byte key.
	wa := func(label string) E2eSrtpKeys {
		salt, err := util.HKDFSHA256(make([]byte, 32), hbhKey[0:14], []byte(label+" salt"), 32)
		if err != nil {
			t.Fatal(err)
		}
		master, err := util.HKDFSHA256(salt, hbhKey[14:30], []byte(label+" key"), 30)
		if err != nil {
			t.Fatal(err)
		}
		keys, err := deriveSessionKeysFromMasterLabels(master, 0x03, 0x04, 0x05)
		if err != nil {
			t.Fatal(err)
		}
		return keys
	}
	if candidates[0].Keys != wa("downlink hbh srtcp") || candidates[0].SendKeys != wa("uplink hbh srtcp") {
		t.Fatal("downlink candidate is not downlink receive + uplink send")
	}
	if candidates[1].Keys != wa("hbh srtcp") || candidates[1].SendKeys != candidates[1].Keys {
		t.Fatal("plain candidate is not plain both ways")
	}
	// A NACK protected under one keying opens under that keying only, with a
	// 10-byte HMAC-SHA1 tag.
	nack := []byte{0x81, 205, 0, 3, 0, 0, 0, 1, 0x12, 0x34, 0x56, 0x78, 0, 100, 0, 5}
	packet, err := ProtectSrtcp(&candidates[1].Keys, 1, 7, nack)
	if err != nil {
		t.Fatal(err)
	}
	if len(packet) != len(nack)+4+10 {
		t.Fatalf("protected NACK is %d bytes", len(packet))
	}
	for i, c := range candidates {
		plain, _, ok := UnprotectSrtcp(&c.Keys, 1, packet)
		if ok != (i == 1) {
			t.Fatalf("candidate %s authenticated=%v", c.Name, ok)
		}
		if ok && !bytes.Equal(plain, nack) {
			t.Fatal("round trip changed the packet")
		}
	}
	fromBase64 := HbhSrtcpReceiveCandidates([]byte(base64.StdEncoding.EncodeToString(hbhKey)))
	if len(fromBase64) != 2 || fromBase64[0].Keys != candidates[0].Keys {
		t.Fatal("the 40-character base64 <hbh_key> the relay sends did not give the same keys")
	}
	if HbhSrtcpReceiveCandidates(make([]byte, 16)) != nil {
		t.Fatal("a key of the wrong length produced candidates")
	}
}
