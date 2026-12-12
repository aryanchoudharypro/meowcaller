package srtp

import (
	"encoding/base64"

	"github.com/purpshell/meowcaller/util"
)

// The relay speaks RTCP of its own to each client (keyframe requests, NACKs and
// bandwidth feedback for the client's uplink), protected hop by hop under keys
// derived from the relay block's <hbh_key>, not under the call's e2e keys.
//
// WA Web's derive_hbh_srtp_key (voip wasm, via wa_sfu_kdf) runs two
// HKDF-SHA256 steps over the two halves of the 30-byte hop-by-hop key, which
// copy_relay_info keeps as a 14-byte master salt (bytes 0..14) followed by a
// 16-byte master key (bytes 14..30): HKDF(salt 32 zero bytes, ikm master
// salt, info "<x> salt") to 32 bytes, then HKDF(that, ikm master key, info
// "<x> key") to 30, a libsrtp AES_CM_128_HMAC_SHA1_80 master key and salt.
// recreate_and_setup_hbh_srtcp keys the relay's RTCP to us with "downlink hbh
// srtcp" and ours to it with "uplink hbh srtcp" when a media setting is on,
// and both ways with plain "hbh srtcp" when it is off. Which one the setting
// picked is learnt from the relay's first RTCP: the keying it authenticates
// under says how to key what we send back.

// HbhSrtcpVariant is one keying for the relay's RTCP to us, with the keying
// for ours to the relay that goes with it.
type HbhSrtcpVariant struct {
	// Name is "downlink" or "plain", for the log.
	Name string
	// Keys open the relay's RTCP; SendKeys protect ours to it.
	Keys     E2eSrtpKeys
	SendKeys E2eSrtpKeys
}

// hbhSrtcpPairs is each receive label with the send label WA pairs it with,
// best first.
var hbhSrtcpPairs = []struct{ name, recv, send string }{
	{"downlink", "downlink hbh srtcp", "uplink hbh srtcp"},
	{"plain", "hbh srtcp", "hbh srtcp"},
}

// deriveHbhSrtcpKeys runs WA's two-step KDF for one label over hbhKey (30
// bytes) and expands the result into SRTCP session keys.
func deriveHbhSrtcpKeys(hbhKey []byte, label string) (E2eSrtpKeys, error) {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj copy_relay_info (func 13657: salt = bytes 0..14, key = 14..30), derive_hbh_srtp_key (func 11216) and wa_sfu_kdf (func 11245)
	salt, err := util.HKDFSHA256(make([]byte, 32), hbhKey[0:14], []byte(label+" salt"), 32)
	if err != nil {
		return E2eSrtpKeys{}, err
	}
	master, err := util.HKDFSHA256(salt, hbhKey[14:30], []byte(label+" key"), 30)
	if err != nil {
		return E2eSrtpKeys{}, err
	}
	return deriveSessionKeysFromMasterLabels(master, 0x03, 0x04, 0x05)
}

// HbhKeyBytes returns the 30-byte hop-by-hop key from an <hbh_key> node's
// content: the relay sends it as 40 characters of base64 (seen live
// 2026-11-14), which is exactly 30 bytes; raw 30-byte content is taken as is.
// It returns nil for anything else.
func HbhKeyBytes(content []byte) []byte {
	if len(content) == 30 {
		return content
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding} {
		if raw, err := enc.DecodeString(string(content)); err == nil && len(raw) == 30 {
			return raw
		}
	}
	return nil
}

// HbhSrtcpReceiveCandidates derives the keyings WA may use for the relay's
// hop-by-hop RTCP from an <hbh_key> (raw 30 bytes or its base64): downlink
// (sending with uplink), then plain. It returns nil for anything else.
func HbhSrtcpReceiveCandidates(hbhKey []byte) []HbhSrtcpVariant {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj recreate_and_setup_hbh_srtcp (receive downlink + send uplink when the media setting is on, plain "hbh srtcp" both ways when off)
	hbhKey = HbhKeyBytes(hbhKey)
	if hbhKey == nil {
		return nil
	}
	var out []HbhSrtcpVariant
	for _, pair := range hbhSrtcpPairs {
		recv, err := deriveHbhSrtcpKeys(hbhKey, pair.recv)
		if err != nil {
			continue
		}
		send, err := deriveHbhSrtcpKeys(hbhKey, pair.send)
		if err != nil {
			continue
		}
		out = append(out, HbhSrtcpVariant{Name: pair.name, Keys: recv, SendKeys: send})
	}
	return out
}
