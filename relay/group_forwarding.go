package relay

import "encoding/binary"

const groupForwardingMarker byte = 0x09

// UnwrapGroupForwardingPacket removes a captured multi-participant relay
// forwarding header. Non-forwarded packets are returned unchanged.
func UnwrapGroupForwardingPacket(data []byte) (payload []byte, wrapped, valid bool) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/4db38f0ea0645ac8449a105ffd9aa30c6e269689/diag/analysis/group-call-84987F9DE404B79ED999E6F254B0150A.md#L93-L100
	if len(data) == 0 || data[0] != groupForwardingMarker {
		return data, false, true
	}
	if len(data) < 2 {
		return nil, true, false
	}
	// Source of truth: WA VoIP wasm 42d4208f wa_serialize_warp_message_s (func 11008): the low 7 bits of
	// byte 1 count the attributes in 2-byte words, after a 4-byte fixed part.
	words := int(data[1] & 0x7f)
	if words == 0 {
		return nil, true, false
	}
	headerBytes := 4 + 2*words
	if len(data) < headerBytes+12 || data[headerBytes]>>6 != 2 {
		return nil, true, false
	}
	return data[headerBytes:], true, true
}

// warpAttrROC is the WARP attribute flag for a 4-byte SRTP rollover counter.
const warpAttrROC byte = 0x40

// WrapWithROC puts a WARP header in front of an RTP packet that tells whoever
// has just joined the call the rollover counter it is encrypted with, which a
// receiver can't tell from the packet. elapsedMs is any running clock.
//
// NOT VALIDATED: live-relay only.
func WrapWithROC(packet []byte, roc uint32, elapsedMs uint16) []byte {
	// Source of truth: WA VoIP wasm 42d4208f wa_serialize_warp_message_s (func 11008, attribute bit 6 "Rollover Counter"; an odd attribute length is padded to 2 bytes)
	out := make([]byte, 0, 10+len(packet))
	out = append(out, groupForwardingMarker, 3)
	out = binary.BigEndian.AppendUint16(out, elapsedMs)
	out = append(out, warpAttrROC)
	out = binary.BigEndian.AppendUint32(out, roc)
	out = append(out, 0)
	return append(out, packet...)
}
