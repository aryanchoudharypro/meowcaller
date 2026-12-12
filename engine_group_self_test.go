package meowcaller

import (
	"testing"

	"go.mau.fi/whatsmeow/types"
)

func TestSelfConnectedMatchesOurDeviceNotOurPhone(t *testing.T) {
	self := types.JID{User: "111", Server: types.HiddenUserServer, Device: 7}
	phone := types.JID{User: "111", Server: types.HiddenUserServer}
	roster := func(devices ...types.JID) groupCallUpdate {
		p := groupCallParticipant{JID: self.ToNonAD(), State: "connected"}
		for _, d := range devices {
			p.Devices = append(p.Devices, groupCallDevice{JID: d})
		}
		return groupCallUpdate{Participants: []groupCallParticipant{p}}
	}
	if selfConnected(roster(phone), self.String()) {
		t.Fatal("our phone in the call counted as us")
	}
	if !selfConnected(roster(self), self.String()) {
		t.Fatal("our own device not counted as us")
	}
	if !selfConnected(roster(), self.String()) {
		t.Fatal("a roster entry without devices should still count as us")
	}
}

func TestRingingGroupCallWaitsForAnswerBeforeMedia(t *testing.T) {
	eng, call, _ := testGroupEngine("GROUP")
	m := eng.calls["GROUP"]
	m.hasGroupEpoch = true
	m.groupRawEpoch = make([]byte, 32)
	m.groupUpdate = &groupCallUpdate{CallID: "GROUP", Relay: &groupCallRelay{Endpoints: []groupCallRelayEndpoint{{IPv4: "203.0.113.1", Port: 3478}}}}
	eng.maybeStartMedia("GROUP")
	if m.started || call.State() != CallPhaseRinging {
		t.Fatalf("media started while ringing (started %v, phase %d)", m.started, call.State())
	}
}
