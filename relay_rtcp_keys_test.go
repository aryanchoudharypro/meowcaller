package meowcaller

import (
	"bytes"
	"testing"

	"github.com/purpshell/meowcaller/srtp"
)

func TestRelayRTCPKeysLearnTheKeyingAndAnswerWithItsPair(t *testing.T) {
	key := bytes.Repeat([]byte{0x5a}, 30)
	keys := newRelayRTCPKeys(key)
	nack := []byte{0x81, 205, 0, 3, 0, 0, 0, 1, 0x12, 0x34, 0x56, 0x78, 0, 100, 0, 5}
	if _, ok := keys.protect(9, nack); ok {
		t.Fatal("sent to the relay before knowing its keying")
	}
	candidates := srtp.HbhSrtcpReceiveCandidates(key)
	// The relay keys its RTCP to us with downlink.
	fromRelay, err := srtp.ProtectSrtcp(&candidates[0].Keys, 77, 1, nack)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, name, ok, learnt := keys.unprotect(77, fromRelay); !ok || !learnt || name != "downlink" {
		t.Fatalf("relay RTCP: ok %v learnt %v keying %q", ok, learnt, name)
	}
	// Ours to it goes under uplink, which the relay opens with uplink.
	toRelay, ok := keys.protect(9, nack)
	if !ok {
		t.Fatal("nothing protected after learning the keying")
	}
	if plain, _, ok := srtp.UnprotectSrtcp(&candidates[0].SendKeys, 9, toRelay); !ok || !bytes.Equal(plain, nack) {
		t.Fatal("relay could not open our RTCP under uplink")
	}
	if _, _, ok := srtp.UnprotectSrtcp(&candidates[0].Keys, 9, toRelay); ok {
		t.Fatal("our RTCP opened under the downlink keys")
	}
	// The same key again changes nothing; a new one forgets the keying.
	if keys.update(key) {
		t.Fatal("same key counted as new")
	}
	if !keys.update(bytes.Repeat([]byte{0x11}, 30)) {
		t.Fatal("new key not taken")
	}
	if _, ok := keys.protect(9, nack); ok {
		t.Fatal("kept sending under the old key's keying")
	}
	if _, _, _, ok, _ := keys.unprotect(77, fromRelay); ok {
		t.Fatal("old key's RTCP still opened")
	}
}
