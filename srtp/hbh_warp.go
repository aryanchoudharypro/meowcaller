package srtp

import (
	"crypto/hmac"
	"crypto/sha256"

	"github.com/purpshell/meowcaller/util"
)

// The relay can ask its clients to sign packets hop by hop: the last bytes are
// an HMAC-SHA256 over everything before them, keyed from the relay block's
// <hbh_key>. It is separate from the WARP MI tag of warp.go, which goes end to
// end under the call's own keys and is on every packet.

// HbhWarpPacket is what decides whether a packet is signed.
type HbhWarpPacket struct {
	// CarriesWarp is whether a WARP control message for the relay rides on the
	// packet. Without one a packet is never signed.
	CarriesWarp bool
	// HbhFEC is whether it is on the hop-by-hop FEC stream (rtp.HBHFECTXSlotWord).
	HbhFEC bool
	// Resent is whether it answers a NACK.
	Resent bool
}

const (
	hbhWarpSignMedia  = 1 << 0
	hbhWarpSignHbhFEC = 1 << 1
)

// HbhWarpSigner signs packets to one relay.
type HbhWarpSigner struct {
	key    []byte
	tagLen int
	bitmap uint32
}

// NewHbhWarpSigner derives the signing key from an <hbh_key> (raw 30 bytes or
// its base64). tagLen is the relay block's warp_mi_tag_len and bitmap the
// setting options.enable_hbh_warp_mi_req_bitmap. It returns nil when the relay
// asked for no signatures or the key can't be used.
func NewHbhWarpSigner(hbhKey []byte, tagLen int, bitmap uint32) *HbhWarpSigner {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk derive_and_update_warp_mi_keys (in func 13868) over wa_sfu_kdf (func 11245, types 0 "warp auth salt" and 1 "warp auth key"); the salt is bytes 0..14 of the key and the rest its key (copy_relay_info, func 13657).
	hbhKey = HbhKeyBytes(hbhKey)
	if hbhKey == nil || tagLen <= 0 || tagLen > sha256.Size {
		return nil
	}
	salt, err := util.HKDFSHA256(make([]byte, 32), hbhKey[:14], []byte("warp auth salt"), 32)
	if err != nil {
		return nil
	}
	key, err := util.HKDFSHA256(salt, hbhKey[14:], []byte("warp auth key"), 32)
	if err != nil {
		return nil
	}
	return &HbhWarpSigner{key: key, tagLen: tagLen, bitmap: bitmap}
}

// Signs reports whether WA signs such a packet. With the bitmap at 2, as in
// every group call seen on 2026-12-28, that is only hop-by-hop FEC: voice and
// video go out without a signature, and one on them would hide the end-to-end
// tag the other clients check.
func (s *HbhWarpSigner) Signs(packet HbhWarpPacket) bool {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk transport_build_rtp_warp (func 11707) and its twin for resent packets (func 11710), which only looks at the media bit.
	if s == nil || !packet.CarriesWarp {
		return false
	}
	return s.bitmap&hbhWarpSignMedia != 0 ||
		s.bitmap&hbhWarpSignHbhFEC != 0 && packet.HbhFEC && !packet.Resent
}

// Append returns data with its signature after it.
func (s *HbhWarpSigner) Append(data []byte) []byte {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk add_hbh_warp_mi_tag (func 11703).
	return append(append(make([]byte, 0, len(data)+s.tagLen), data...), s.tag(data)...)
}

// Open checks the signature at the end of data and returns what it covers.
func (s *HbhWarpSigner) Open(data []byte) ([]byte, bool) {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk verify_hbh_warp_mi_tag (in func 11706).
	if len(data) < s.tagLen {
		return nil, false
	}
	signed := data[:len(data)-s.tagLen]
	return signed, hmac.Equal(s.tag(signed), data[len(signed):])
}

func (s *HbhWarpSigner) tag(data []byte) []byte {
	mac := hmac.New(sha256.New, s.key)
	mac.Write(data)
	return mac.Sum(nil)[:s.tagLen]
}
