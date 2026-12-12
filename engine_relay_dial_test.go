package meowcaller

import (
	"net/netip"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
)

func TestParseRelayDataAttachesIPv6ToSameRelay(t *testing.T) {
	v6 := netip.MustParseAddr("2001:db8::7").As16()
	v6Entry := append(v6[:], 0x0d, 0x96)
	node := &waBinary.Node{Tag: "relay", Content: []waBinary.Node{
		{Tag: "auth_token", Attrs: waBinary.Attrs{"id": "1"}, Content: []byte("authtok")},
		{Tag: "te2", Attrs: waBinary.Attrs{"relay_id": "3", "relay_name": "abc1", "token_id": "0"}, Content: []byte{192, 0, 2, 9, 0x0d, 0x96}},
		{Tag: "te2", Attrs: waBinary.Attrs{"relay_id": "3", "relay_name": "abc1", "token_id": "0"}, Content: v6Entry},
		{Tag: "te2", Attrs: waBinary.Attrs{"relay_id": "4", "relay_name": "only6", "token_id": "0"}, Content: v6Entry},
	}}
	rd := parseRelayData(node)
	if len(rd.endpoints) != 1 {
		t.Fatalf("endpoints = %d, want 1 (the IPv6-only relay is left out)", len(rd.endpoints))
	}
	want := netip.MustParseAddrPort("[2001:db8::7]:3478")
	if got := rd.endpoints[0].ipv6; len(got) != 1 || got[0] != want {
		t.Fatalf("ipv6 = %v, want [%v]", got, want)
	}
	if string(rd.authTokens[1]) != "authtok" {
		t.Fatalf("auth token not parsed: %q", rd.authTokens)
	}
}

func dialTargetStrings(ts []relayDialTarget) []string {
	var out []string
	for _, t := range ts {
		role := "client"
		if t.dtlsServer {
			role = "server"
		}
		out = append(out, role+" "+t.addr.String())
	}
	return out
}

func TestRelayDialTargetsOrder(t *testing.T) {
	ep := &relayEndpoint{
		addresses: []relayAddress{{ipv4: "192.0.2.9", port: 3478}},
		ipv6:      []netip.AddrPort{netip.MustParseAddrPort("[2001:db8::7]:3478")},
	}
	got := dialTargetStrings(relayDialTargets(&relayData{}, ep))
	want := []string{"client 192.0.2.9:3480", "client 192.0.2.9:3478", "client [2001:db8::7]:3480", "client [2001:db8::7]:3478"}
	if len(got) != len(want) {
		t.Fatalf("targets = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("targets = %v, want %v", got, want)
		}
	}

	got = dialTargetStrings(relayDialTargets(&relayData{edgerayDTLSActive: true}, &relayEndpoint{addresses: []relayAddress{{ipv4: "192.0.2.9", port: 3480}}}))
	want = []string{"server 192.0.2.9:3480", "client 192.0.2.9:3480"}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("edgeray targets = %v, want %v", got, want)
	}

	got = dialTargetStrings(relayDialTargets(&relayData{edgerayDTLSActive: true}, &relayEndpoint{plainUDP: true, addresses: []relayAddress{{ipv4: "192.0.2.9", port: 3478}}}))
	if len(got) != 1 || got[0] != "client 192.0.2.9:3478" {
		t.Fatalf("plain udp targets = %v", got)
	}
}

func TestRelayICEUsernamePrefersAuthToken(t *testing.T) {
	rd := &relayData{relayTokens: [][]byte{[]byte("tok")}, authTokens: [][]byte{nil, []byte("auth")}}
	if got := relayICEUsername(rd, &relayEndpoint{tokenID: 0, authTokenID: 1}); got != "auth" {
		t.Fatalf("username = %q, want auth", got)
	}
	if got := relayICEUsername(rd, &relayEndpoint{tokenID: 0}); got != "tok" {
		t.Fatalf("username = %q, want tok", got)
	}
	rd.relayTokens[0] = []byte{0xff, 0x00}
	if got := relayICEUsername(rd, &relayEndpoint{tokenID: 0}); got != "/wA=" {
		t.Fatalf("binary token username = %q", got)
	}
}
