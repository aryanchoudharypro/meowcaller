package relay

import (
	"errors"
	"net"
	"testing"

	"github.com/rs/zerolog"
)

type scriptedConn struct {
	net.PacketConn
	results []error
}

func (c *scriptedConn) ReadFrom(buf []byte) (int, net.Addr, error) {
	err := c.results[0]
	c.results = c.results[1:]
	if err != nil {
		return 0, nil, err
	}
	return copy(buf, "ok"), &net.UDPAddr{}, nil
}

func TestSteadyUDPReadsOnAfterAResetAndStopsWhenClosed(t *testing.T) {
	reset := &net.OpError{Op: "read", Net: "udp", Err: errors.New("connection reset by peer")}
	closed := &net.OpError{Op: "read", Net: "udp", Err: net.ErrClosed}
	conn := &steadyUDP{PacketConn: &scriptedConn{results: []error{reset, reset, nil, closed}}, log: zerolog.Nop()}
	buf := make([]byte, 16)
	if n, _, err := conn.ReadFrom(buf); err != nil || string(buf[:n]) != "ok" {
		t.Fatalf("read %q, %v; want the packet after the resets", buf[:n], err)
	}
	if _, _, err := conn.ReadFrom(buf); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("err = %v, want the socket's close", err)
	}
}
