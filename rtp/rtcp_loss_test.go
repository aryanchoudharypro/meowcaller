package rtp

import "testing"

func TestParseReceptionFractionLost(t *testing.T) {
	var cname [WhatsappRtcpCnameLen]byte
	report := &RtcpReceptionReport{Ssrc: 0xAABBCCDD, FractionLost: 26}
	packet := BuildSenderReportWithSdesAndReception(7, &RtcpSenderStats{}, 1_000, &cname, report, false)
	got, ok := ParseReceptionFractionLost(packet, 0xAABBCCDD)
	if !ok || got != 26 {
		t.Fatalf("got %d ok=%v, want 26 true", got, ok)
	}
	if _, ok := ParseReceptionFractionLost(packet, 1); ok {
		t.Fatal("matched a block for another SSRC")
	}
	if _, ok := ParseReceptionFractionLost([]byte{1, 2, 3}, 1); ok {
		t.Fatal("matched a malformed packet")
	}
}

func TestParseReceptionRoundTrip(t *testing.T) {
	const sentMs = 1_766_000_000_250
	sr := BuildSenderReport(0xAABBCCDD, &RtcpSenderStats{}, sentMs)
	_, seconds, fraction, ok := ParseSenderReportTiming(sr[:])
	if !ok {
		t.Fatal("no timing in our own report")
	}
	report := &RtcpReceptionReport{
		Ssrc:                       0xAABBCCDD,
		LastSenderReport:           seconds<<16 | fraction>>16,
		DelaySinceLastSenderReport: 1 << 16, // held for one second
	}
	var cname [WhatsappRtcpCnameLen]byte
	packet := BuildSenderReportWithSdesAndReception(7, &RtcpSenderStats{}, sentMs, &cname, report, false)
	if got, ok := ParseReceptionRoundTrip(packet, 0xAABBCCDD, sentMs+1_320); !ok || got < 318 || got > 321 {
		t.Fatalf("round trip %d ok=%v, want about 320", got, ok)
	}
	if _, ok := ParseReceptionRoundTrip(packet, 0xAABBCCDD, sentMs+500); ok {
		t.Fatal("accepted a report from before our own")
	}
	report.LastSenderReport = 0
	packet = BuildSenderReportWithSdesAndReception(7, &RtcpSenderStats{}, sentMs, &cname, report, false)
	if _, ok := ParseReceptionRoundTrip(packet, 0xAABBCCDD, sentMs+1_320); ok {
		t.Fatal("measured a round trip without a report of ours")
	}
}
