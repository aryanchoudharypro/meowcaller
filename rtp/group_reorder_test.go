package rtp

import (
	"encoding/binary"
	"os"
	"strconv"
	"strings"
	"testing"
)

// The order one camera's packets arrived in during a live group call
// (2026-12-28): 9,641 packets, none missing in the end, 282 a little late.
// Handed straight to the assembler they gave 176 pictures out of 1,113.
func TestHoldKeepsPicturesWhenPacketsSwapPlaces(t *testing.T) {
	data, err := os.ReadFile("testdata/group_video_arrival_order.txt")
	if err != nil {
		t.Fatal(err)
	}
	type arrival struct {
		sequence uint16
		marker   bool
	}
	var arrivals []arrival
	frames := 0
	for _, field := range strings.Fields(string(data)) {
		number, marker := strings.CutSuffix(field, "m")
		sequence, err := strconv.Atoi(number)
		if err != nil {
			t.Fatal(err)
		}
		if marker {
			frames++
		}
		arrivals = append(arrivals, arrival{uint16(sequence), marker})
	}
	// A plain slice, so nothing but the first picture is a keyframe: what is lost stays lost.
	payload := func(sequence uint16) []byte {
		if sequence <= 1 {
			return []byte{0x65, 1}
		}
		return []byte{0x41, 1}
	}
	var direct, held H264AccessUnitAssembler
	var hold InboundFec
	hold.HoldMs = 250
	without, with := 0, 0
	push := func(packets []ReleasedPacket) {
		for _, p := range packets {
			sequence := binary.BigEndian.Uint16(p.Packet)
			if _, complete, _ := held.Push(sequence, p.Packet[2] == 1, payload(sequence)); complete {
				with++
			}
		}
	}
	for i, a := range arrivals {
		if _, complete, _ := direct.Push(a.sequence, a.marker, payload(a.sequence)); complete {
			without++
		}
		packet := binary.BigEndian.AppendUint16(nil, a.sequence)
		if a.marker {
			packet = append(packet, 1)
		} else {
			packet = append(packet, 0)
		}
		// About 90 packets a second arrived.
		push(hold.Arrive(uint64(i)*11, a.sequence, packet))
	}
	if without > frames/10 {
		t.Fatalf("%d of %d pictures without the hold; the recording no longer shows the fault", without, frames)
	}
	if with != frames {
		t.Fatalf("%d of %d pictures with the hold", with, frames)
	}
}
