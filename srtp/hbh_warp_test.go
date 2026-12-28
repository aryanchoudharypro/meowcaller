package srtp

import (
	"encoding/base64"
	"encoding/hex"
	"testing"
)

func hbhWarpTestKey() []byte {
	key := make([]byte, 30)
	for i := range key {
		key[i] = byte(i)
	}
	return key
}

// The expected values were computed apart from this package, with Python's hmac.
func TestHbhWarpSignature(t *testing.T) {
	for name, hbhKey := range map[string][]byte{
		"raw": hbhWarpTestKey(), "base64": []byte(base64.StdEncoding.EncodeToString(hbhWarpTestKey())),
	} {
		signer := NewHbhWarpSigner(hbhKey, 4, 2)
		if signer == nil {
			t.Fatalf("%s: no signer", name)
		}
		if got := hex.EncodeToString(signer.key); got != "8c4269fc3d039022997b08a29d9c9e9201cc32ed79ee8ad7012f4d8093183dba" {
			t.Errorf("%s: key %s", name, got)
		}
		packet, _ := hex.DecodeString("90780001000003c0deadbeef72656c617920636f6e74726f6c")
		signed := signer.Append(packet)
		if got := hex.EncodeToString(signed[len(packet):]); got != "beb1bc65" {
			t.Errorf("%s: tag %s, want beb1bc65", name, got)
		}
		if opened, ok := signer.Open(signed); !ok || string(opened) != string(packet) {
			t.Errorf("%s: a signed packet didn't open", name)
		}
		signed[3] ^= 1
		if _, ok := signer.Open(signed); ok {
			t.Errorf("%s: a changed packet opened", name)
		}
		if _, ok := signer.Open([]byte{1, 2}); ok {
			t.Errorf("%s: a packet shorter than the tag opened", name)
		}
	}
}

func TestHbhWarpSignsWhatWASigns(t *testing.T) {
	voice := HbhWarpPacket{}
	voiceWithWarp := HbhWarpPacket{CarriesWarp: true}
	resent := HbhWarpPacket{CarriesWarp: true, Resent: true}
	fec := HbhWarpPacket{HbhFEC: true}
	fecWithWarp := HbhWarpPacket{CarriesWarp: true, HbhFEC: true}
	for _, tc := range []struct {
		bitmap uint32
		packet HbhWarpPacket
		want   bool
	}{
		{0, voiceWithWarp, false}, {0, fecWithWarp, false},
		{1, voice, false}, {1, voiceWithWarp, true}, {1, resent, true}, {1, fecWithWarp, true},
		{2, voice, false}, {2, voiceWithWarp, false}, {2, resent, false}, {2, fec, false}, {2, fecWithWarp, true},
		{3, voice, false}, {3, voiceWithWarp, true}, {3, resent, true}, {3, fecWithWarp, true},
	} {
		if got := NewHbhWarpSigner(hbhWarpTestKey(), 4, tc.bitmap).Signs(tc.packet); got != tc.want {
			t.Errorf("bitmap %d, %+v: signs = %v, want %v", tc.bitmap, tc.packet, got, tc.want)
		}
	}
	for _, signer := range []*HbhWarpSigner{
		nil, NewHbhWarpSigner(hbhWarpTestKey(), 0, 3), NewHbhWarpSigner(hbhWarpTestKey(), 33, 3), NewHbhWarpSigner([]byte("short"), 4, 3),
	} {
		if signer != nil || signer.Signs(fecWithWarp) {
			t.Errorf("a relay block without a usable key or tag length signs")
		}
	}
}
