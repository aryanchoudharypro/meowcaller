package relay

import (
	"net"
	"testing"

	"github.com/pion/stun/v4"
)

// TestClassifyFirstByte pins every branch of the first-byte relay packet demux
// against the reference's inline assertions.
func TestClassifyFirstByte(t *testing.T) {
	cases := []struct {
		data []byte
		want RelayPacketKind
	}{
		{[]byte{0x00, 0x01}, RelayPacketStun},
		{[]byte{0x00, 0x03}, RelayPacketStun},
		{[]byte{0x80, 0xc8}, RelayPacketRtcp},
		{[]byte{0x81, 0xc8}, RelayPacketRtcp},
		{[]byte{0x91, 0xce}, RelayPacketRtcp},
		{[]byte{0x90, 0x78}, RelayPacketRtp},
		{[]byte{0x90, 0xe1}, RelayPacketRtp},
		{[]byte{0xff, 0xff}, RelayPacketOther},
		{[]byte{0x00}, RelayPacketOther},
	}
	for _, c := range cases {
		if got := ClassifyRelayPacket(c.data); got != c.want {
			t.Errorf("ClassifyRelayPacket(%x) = %d, want %d", c.data, got, c.want)
		}
	}
}

func TestBuildICEBindingIsSignedCheck(t *testing.T) {
	key := []byte("relay-key-for-test")
	raw, err := buildICEBinding("authtok", key, "localufrag", 42)
	if err != nil {
		t.Fatal(err)
	}
	var msg stun.Message
	msg.Raw = raw
	if err := msg.Decode(); err != nil {
		t.Fatal(err)
	}
	if msg.Type != stun.BindingRequest {
		t.Fatalf("type = %v, want binding request", msg.Type)
	}
	var user stun.Username
	if err := user.GetFrom(&msg); err != nil || user.String() != "authtok:localufrag" {
		t.Fatalf("username = %q (%v)", user.String(), err)
	}
	if err := stun.NewShortTermIntegrity(string(key)).Check(&msg); err != nil {
		t.Fatalf("integrity: %v", err)
	}
	if err := stun.Fingerprint.Check(&msg); err != nil {
		t.Fatalf("fingerprint: %v", err)
	}
	for _, at := range []stun.AttrType{stunAttrPriority, stunAttrICEControlling, stunAttrUseCandidate} {
		if _, err := msg.Get(at); err != nil {
			t.Fatalf("missing attribute %v", at)
		}
	}
}

func TestListenRelayUDPMatchesFamily(t *testing.T) {
	c, err := listenRelayUDP(&net.UDPAddr{IP: net.ParseIP("192.0.2.1"), Port: 3480})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.LocalAddr().(*net.UDPAddr).IP.To4() == nil {
		t.Fatalf("ipv4 relay bound %v", c.LocalAddr())
	}
}
