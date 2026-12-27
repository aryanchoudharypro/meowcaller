package meowcaller

import (
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func encReject(count string, registration []byte) *waBinary.Node {
	node := &waBinary.Node{Tag: "reject", Attrs: waBinary.Attrs{
		"call-id": "CID", "call-creator": creatorJID(), "count": count, "reason": "enc",
	}}
	if registration != nil {
		node.Content = []waBinary.Node{{Tag: "registration", Content: registration}}
	}
	return node
}

func TestEncRejectRetryReadsCountAndRegistration(t *testing.T) {
	count, reg, ok := encRejectRetry(encReject("2", []byte{0x12, 0x34, 0x56, 0x78}))
	if !ok || count != 2 || reg != 0x12345678 {
		t.Fatalf("count %d registration %#x ok %t", count, reg, ok)
	}
	if _, _, ok = encRejectRetry(encReject("1", nil)); ok {
		t.Fatal("an enc reject without a registration was usable")
	}
}

// A callee device that couldn't decrypt the offer keeps the call ringing on
// the others, and only a newer retry count from it is answered.
func TestEncRejectKeepsTheCallAndTakesOnlyNewerCounts(t *testing.T) {
	device := peerJID()
	device.Device = 7
	eng, call := testEngineWithOutgoingCallToDevices([]types.JID{device})
	reg := []byte{0, 0, 0, 9}
	ev := &events.CallReject{BasicCallMeta: types.BasicCallMeta{From: device, CallID: "CID"}, Data: encReject("2", reg)}
	eng.claimOfferRetry(ev)
	if call.State() != CallPhaseCalling {
		t.Fatalf("phase = %v after an enc reject", call.State())
	}
	if got := eng.calls["CID"].offerRetries[device]; got != 2 {
		t.Fatalf("retry count recorded = %d, want 2", got)
	}
	ev.Data = encReject("1", reg)
	eng.claimOfferRetry(ev)
	if got := eng.calls["CID"].offerRetries[device]; got != 2 {
		t.Fatalf("an older retry count replaced the newer one: %d", got)
	}
	stranger := peerJID()
	stranger.Device = 8
	ev = &events.CallReject{BasicCallMeta: types.BasicCallMeta{From: stranger, CallID: "CID"}, Data: encReject("3", reg)}
	eng.claimOfferRetry(ev)
	if _, seen := eng.calls["CID"].offerRetries[stranger]; seen {
		t.Fatal("a device the offer never went to was answered")
	}
}

// An outgoing call's media starts on the offer's ack, before any reject can
// come, so a device that couldn't decrypt the offer is still answered then;
// once the callee answers it no longer is.
func TestEncRejectIsAnsweredWhileMediaRunsBeforeTheAnswer(t *testing.T) {
	device := peerJID()
	device.Device = 7
	eng, call := testEngineWithOutgoingCallToDevices([]types.JID{device})
	call.setPhase(CallPhaseConnecting)
	reg := []byte{0, 0, 0, 9}
	ev := &events.CallReject{BasicCallMeta: types.BasicCallMeta{From: device, CallID: "CID"}, Data: encReject("1", reg)}
	if _, ok := eng.claimOfferRetry(ev); !ok {
		t.Fatal("an enc reject during early media was not answered")
	}
	call.markPeerAccepted()
	ev.Data = encReject("2", reg)
	if _, ok := eng.claimOfferRetry(ev); ok {
		t.Fatal("an enc reject after the answer was answered")
	}
}
