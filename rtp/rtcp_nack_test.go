package rtp

import (
	"slices"
	"testing"
)

func TestBuildGenericNACKRoundTrips(t *testing.T) {
	seqs := []uint16{100, 101, 103, 116, 117, 140, 65535, 2}
	for _, profile := range []bool{false, true} {
		packet := BuildGenericNACK(0x11111111, 0x22222222, seqs, profile)
		if len(packet)%4 != 0 || int(packet[2])<<8|int(packet[3]) != len(packet)/4-1 {
			t.Fatalf("bad length word for %d bytes", len(packet))
		}
		got := ParseRtcpFeedback(packet).Nacked[0x22222222]
		if !slices.Equal(got, seqs) {
			t.Fatalf("profile %v: parsed %v, want %v", profile, got, seqs)
		}
	}
}
