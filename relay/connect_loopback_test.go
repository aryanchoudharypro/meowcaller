package relay

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/pion/dtls/v3"
	"github.com/pion/dtls/v3/pkg/crypto/selfsign"
	"github.com/pion/sctp"
	"github.com/pion/stun/v4"
)

// fakeActiveRelay plays a relay in edgeray DTLS active mode on loopback: it
// waits for a signed ICE binding request, then starts DTLS as the client
// and serves SCTP, echoing the first DataChannel message.
func fakeActiveRelay(t *testing.T, key []byte) (*net.UDPAddr, <-chan error) {
	t.Helper()
	pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	errc := make(chan error, 1)
	go func() {
		buf := make([]byte, 1500)
		var peer net.Addr
		for peer == nil {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				errc <- err
				return
			}
			var msg stun.Message
			msg.Raw = append([]byte(nil), buf[:n]...)
			if msg.Decode() != nil || msg.Type != stun.BindingRequest {
				continue
			}
			if err := stun.NewShortTermIntegrity(string(key)).Check(&msg); err != nil {
				errc <- err
				return
			}
			peer = from
		}
		cert, err := selfsign.GenerateSelfSignedWithDNS("relay")
		if err != nil {
			errc <- err
			return
		}
		conn, err := dtls.ClientWithOptions(pc, peer, dtls.WithCertificates(cert), dtls.WithInsecureSkipVerify(true))
		if err != nil {
			errc <- err
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := conn.HandshakeContext(ctx); err != nil {
			errc <- err
			return
		}
		assoc, err := sctp.ServerWithOptions(sctp.WithNetConn(conn), sctp.WithName("relay"))
		if err != nil {
			errc <- err
			return
		}
		stream, err := assoc.AcceptStream()
		if err != nil {
			errc <- err
			return
		}
		n, err := stream.Read(buf)
		if err != nil {
			errc <- err
			return
		}
		_, err = stream.Write(buf[:n])
		errc <- err
	}()
	return pc.LocalAddr().(*net.UDPAddr), errc
}

func TestConnectRelayMediaAsDTLSServerToActiveRelay(t *testing.T) {
	key := []byte("relay-key")
	addr, relayErr := fakeActiveRelay(t, key)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ch, err := ConnectRelayMediaContext(ctx, addr, WithDTLSServer("authtok", key))
	if err != nil {
		t.Fatal(err)
	}
	defer ch.Close()
	if _, err := ch.Send([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	n, err := ch.Recv(buf)
	if err != nil {
		t.Fatal(err)
	}
	if string(buf[:n]) != "ping" {
		t.Fatalf("echo = %q", buf[:n])
	}
	if err := <-relayErr; err != nil {
		t.Fatal(err)
	}
}

func TestConnectRelayMediaContextGivesUpOnSilentRelay(t *testing.T) {
	pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := ConnectRelayMediaContext(ctx, pc.LocalAddr().(*net.UDPAddr)); err == nil {
		t.Fatal("connected to a relay that never answers")
	}
	if waited := time.Since(start); waited > 3*time.Second {
		t.Fatalf("gave up after %v, want soon after the context ended", waited)
	}
}
