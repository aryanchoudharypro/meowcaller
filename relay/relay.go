package relay

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	"github.com/pion/datachannel"
	"github.com/pion/dtls/v3"
	"github.com/pion/dtls/v3/pkg/crypto/selfsign"
	"github.com/pion/logging"
	"github.com/pion/sctp"
	"github.com/pion/stun/v4"
	"github.com/rs/zerolog"
)

// Relay media transport: a pre-negotiated WebRTC DataChannel over
// SCTP-over-DTLS-over-UDP to a single WhatsApp relay endpoint. Only
// ClassifyRelayPacket is unit-testable; the connection path talks to a live relay.

// RelayPacketKind classifies a packet seen on the relay channel by its first byte.
type RelayPacketKind int

const (
	RelayPacketStun RelayPacketKind = iota
	RelayPacketRtcp
	RelayPacketRtp
	RelayPacketOther
)

const (
	// DataChannelLabel is the pre-negotiated (id=0) DataChannel label WA Web uses.
	DataChannelLabel = "pre-negotiated"
	// SctpPort is the SCTP-over-DTLS WebRTC port (a WebRTC convention; pion's
	// sctp.Client negotiates over the DTLS conn and does not take it as config).
	SctpPort = 5000
)

// ClassifyRelayPacket demuxes STUN from RTP/RTCP using the RTP version and payload
// type ranges. WhatsApp video RTCP sets a profile bit, so its first byte can be 0x91.
func ClassifyRelayPacket(data []byte, log ...zerolog.Logger) RelayPacketKind {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/41095d4e6ba4610e054e9ede3af1d5e88a83faee/src/voip/transport.rs#L57-L70
	lg := pickLog(log)
	if len(data) < 2 {
		lg.Trace().Int("packet_bytes", len(data)).Msg("relay packet too short to classify")
		return RelayPacketOther
	}
	first := data[0]
	if first&0xc0 != 0 {
		if data[1] >= 192 && data[1] <= 223 {
			lg.Trace().Int("packet_bytes", len(data)).Str("kind", "rtcp").Msg("classified relay packet")
			return RelayPacketRtcp
		}
		if first>>6 == 2 {
			lg.Trace().Int("packet_bytes", len(data)).Str("kind", "rtp").Msg("classified relay packet")
			return RelayPacketRtp
		}
		lg.Trace().Int("packet_bytes", len(data)).Str("kind", "other").Msg("classified relay packet")
		return RelayPacketOther
	}
	lg.Trace().Int("packet_bytes", len(data)).Str("kind", "stun").Msg("classified relay packet")
	return RelayPacketStun
}

// CallTransportError categorizes a relay-transport failure so a consumer can branch:
// Connect is fatal (the call can't reach the relay); Send/Recv are recoverable on an
// established channel.
type CallTransportError struct {
	Op  string // "connect", "send", or "recv"
	Err error
}

func (e *CallTransportError) Error() string { return "relay " + e.Op + ": " + e.Err.Error() }
func (e *CallTransportError) Unwrap() error { return e.Err }

// RelayMediaChannel is an open relay media channel; STUN/RTP/RTCP travel as binary
// DataChannel messages. It owns the whole stack so Close tears it down cleanly
// (the reference relies on Rust Drop; Go needs explicit cleanup).
type RelayMediaChannel struct {
	udp      net.PacketConn
	dtlsConn net.Conn
	assoc    *sctp.Association
	dc       *datachannel.DataChannel
	log      zerolog.Logger

	// raw is set for a plain-UDP channel (see ConnectRelayUDP): packets go
	// straight to relayAddr with no DTLS, SCTP or DataChannel around them.
	raw       bool
	relayAddr *net.UDPAddr
}

// IsRaw reports whether this channel sends packets straight over UDP.
func (c *RelayMediaChannel) IsRaw() bool { return c.raw }

// Close tears down the media stack in reverse order of construction.
func (c *RelayMediaChannel) Close() error {
	c.log.Debug().Msg("tearing down relay media channel")
	var firstErr error
	closers := []func() error{c.udp.Close}
	if !c.raw {
		closers = []func() error{c.dc.Close, c.assoc.Close, c.dtlsConn.Close, c.udp.Close}
	}
	for _, closer := range closers {
		if err := closer(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		c.log.Debug().Err(firstErr).Msg("relay media channel teardown error")
	}
	return firstErr
}

// Send writes one media/STUN packet as a binary DataChannel message.
func (c *RelayMediaChannel) Send(data []byte) (int, error) {
	// NOT VALIDATED: no vector exists for the live transport; exercised only against a real relay.
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/41095d4e6ba4610e054e9ede3af1d5e88a83faee/src/voip/transport.rs#L118-L124
	var n int
	var err error
	if c.raw {
		n, err = c.udp.WriteTo(data, c.relayAddr)
	} else {
		n, err = c.dc.Write(data)
	}
	if err != nil {
		c.log.Debug().Err(err).Int("packet_bytes", len(data)).Msg("relay send failed")
		return n, &CallTransportError{Op: "send", Err: err}
	}
	c.log.Trace().Int("packet_bytes", n).Msg("sent relay packet")
	return n, nil
}

// BufferedAmount is how many bytes wait in the DataChannel's send buffer; a
// plain UDP channel has none.
func (c *RelayMediaChannel) BufferedAmount() uint64 {
	// Source of truth: https://github.com/purpshell/meowcaller/commit/84b78b67c882b06f0898121694950a8e104533c0
	if c == nil || c.raw || c.dc == nil {
		return 0
	}
	return c.dc.BufferedAmount()
}

// Recv reads one DataChannel message into buf, returning its length.
func (c *RelayMediaChannel) Recv(buf []byte) (int, error) {
	// NOT VALIDATED: no vector exists for the live transport; exercised only against a real relay.
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/41095d4e6ba4610e054e9ede3af1d5e88a83faee/src/voip/transport.rs#L126-L132
	var n int
	var err error
	if c.raw {
		n, err = c.recvRaw(buf)
	} else {
		n, err = c.dc.Read(buf)
	}
	if err != nil {
		c.log.Debug().Err(err).Msg("relay recv failed")
		return n, &CallTransportError{Op: "recv", Err: err}
	}
	c.log.Trace().Int("packet_bytes", n).Msg("received relay packet")
	return n, nil
}

// ConnectRelayMedia connects the full media stack (UDP→DTLS→SCTP→DataChannel) to one
// relay endpoint. Self-signed cert; server-cert verification skipped (media auth is
// HBH SRTP, not DTLS). No vector — validated only against a live relay.
func ConnectRelayMedia(relayAddr *net.UDPAddr, opts ...Option) (*RelayMediaChannel, error) {
	// NOT VALIDATED: no vector exists for the live transport; exercised only against a real relay.
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/41095d4e6ba4610e054e9ede3af1d5e88a83faee/src/voip/transport.rs#L136-L195
	return ConnectRelayMediaContext(context.Background(), relayAddr, opts...)
}

// ConnectRelayMediaContext is ConnectRelayMedia that gives up, and frees its
// socket, when ctx ends before the DataChannel is open.
func ConnectRelayMediaContext(ctx context.Context, relayAddr *net.UDPAddr, opts ...Option) (*RelayMediaChannel, error) {
	// NOT VALIDATED: no vector exists for the live transport; exercised only against a real relay.
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/41095d4e6ba4610e054e9ede3af1d5e88a83faee/src/voip/transport.rs#L136-L195
	cfg := resolveConfig(opts)
	lg := cfg.log
	lg.Debug().Str("relay_addr", relayAddr.String()).Bool("dtls_server", cfg.dtlsServer).Msg("connecting relay media stack")
	// Roll back already-allocated resources if a later step fails.
	var cleanup []func() error
	fail := func(err error) (*RelayMediaChannel, error) {
		for i := len(cleanup) - 1; i >= 0; i-- {
			_ = cleanup[i]()
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = fmt.Errorf("%w (%w)", err, ctxErr)
		}
		lg.Debug().Err(err).Msg("relay media connect failed")
		return nil, &CallTransportError{Op: "connect", Err: err}
	}

	// 1. UDP socket, of the relay address's family.
	conn, err := listenRelayUDP(relayAddr)
	if err != nil {
		lg.Debug().Err(err).Msg("relay media connect failed")
		return nil, &CallTransportError{Op: "connect", Err: fmt.Errorf("bind udp: %w", err)}
	}
	udp := &steadyUDP{PacketConn: conn, log: lg}
	cleanup = append(cleanup, udp.Close)
	stop := context.AfterFunc(ctx, func() { _ = udp.Close() })
	defer stop()
	lg.Debug().Str("local_addr", udp.LocalAddr().String()).Msg("relay udp socket bound")

	// 2. DTLS (self-signed cert; skip peer-cert verification). WA Web
	// answers the relay's SDP with a=setup:passive, so we are the client,
	// unless the relay runs edgeray DTLS active mode.
	cert, err := selfsign.GenerateSelfSignedWithDNS("wa-voip")
	if err != nil {
		return fail(fmt.Errorf("dtls self-signed cert: %w", err))
	}
	var dtlsConn *dtls.Conn
	if cfg.dtlsServer {
		// Source of truth: WA Web WAWebVoipRelayConnectionUtils sets the relay's SDP to a=setup:active when enableEdgerayDtlsActiveMode, so the browser is the DTLS server.
		stopICE := sendICEBindings(conn, relayAddr, cfg, lg)
		defer stopICE()
		dtlsConn, err = dtls.ServerWithOptions(udp, relayAddr,
			dtls.WithCertificates(cert),
			dtls.WithClientAuth(dtls.RequireAnyClientCert),
			dtls.WithInsecureSkipVerify(true),
		)
	} else {
		dtlsConn, err = dtls.ClientWithOptions(udp, relayAddr,
			dtls.WithCertificates(cert),
			dtls.WithInsecureSkipVerify(true),
		)
	}
	if err != nil {
		return fail(fmt.Errorf("dtls setup: %w", err))
	}
	cleanup = append(cleanup, dtlsConn.Close)
	if err := dtlsConn.HandshakeContext(ctx); err != nil {
		return fail(fmt.Errorf("dtls handshake: %w", err))
	}
	lg.Debug().Bool("dtls_server", cfg.dtlsServer).Msg("relay dtls handshake complete")

	// 3. SCTP association over the DTLS conn.
	assoc, err := sctp.ClientWithOptions(sctp.WithNetConn(dtlsConn), sctp.WithName("wa-voip"))
	if err != nil {
		return fail(fmt.Errorf("sctp client: %w", err))
	}
	cleanup = append(cleanup, assoc.Close)
	lg.Debug().Msg("relay sctp association established")

	// 4. Pre-negotiated DataChannel id=0. LoggerFactory is required: datachannel
	// does not default it and dereferences it on construction.
	// datachannel.Dial applies the channel type only after a DCEP ACK, which a
	// pre-negotiated channel never gets, so the stream's reliability is set here.
	stream, err := assoc.OpenStream(0, sctp.PayloadTypeWebRTCBinary)
	if err != nil {
		return fail(fmt.Errorf("datachannel open stream: %w", err))
	}
	applyMediaReliability(stream)
	dc, err := datachannel.Client(stream, mediaDataChannelConfig())
	if err != nil {
		return fail(fmt.Errorf("datachannel dial: %w", err))
	}
	if !stop() {
		return fail(fmt.Errorf("datachannel open: %w", ctx.Err()))
	}
	lg.Debug().Str("label", DataChannelLabel).Msg("relay datachannel open")

	return &RelayMediaChannel{udp: udp, dtlsConn: dtlsConn, assoc: assoc, dc: dc, log: lg, relayAddr: relayAddr}, nil
}

// listenRelayUDP binds an ephemeral UDP socket of relayAddr's family.
func listenRelayUDP(relayAddr *net.UDPAddr) (*net.UDPConn, error) {
	if relayAddr.IP.To4() == nil {
		return net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6unspecified, Port: 0})
	}
	return net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
}

// steadyUDP keeps reading past an error that doesn't close the socket. On
// Windows a relay or router answering one of our packets with "unreachable"
// fails the next read, and so does the network going away for a moment; the
// socket works on after both, but the read loop above it would have ended.
type steadyUDP struct {
	net.PacketConn
	log zerolog.Logger
}

// readRetryPause keeps a socket that fails every read from spinning.
const readRetryPause = 20 * time.Millisecond

func (c *steadyUDP) ReadFrom(buf []byte) (int, net.Addr, error) {
	// Source of truth: none; a browser's UDP sockets hide these errors from WA Web.
	for {
		n, from, err := c.PacketConn.ReadFrom(buf)
		if err == nil || errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrDeadlineExceeded) {
			return n, from, err
		}
		c.log.Debug().Err(err).Msg("relay socket read failed; reading on")
		time.Sleep(readRetryPause)
	}
}

// ICE attribute types (RFC 8445) for the binding request an active relay needs.
const (
	stunAttrPriority       stun.AttrType = 0x0024
	stunAttrUseCandidate   stun.AttrType = 0x0025
	stunAttrICEControlling stun.AttrType = 0x802A
	iceHostPriority                      = 2122262783
)

// buildICEBinding builds the ICE connectivity check a browser sends the relay
// before DTLS: USERNAME relay-ufrag:local-ufrag, controlling, nominating,
// signed with the relay key and fingerprinted.
func buildICEBinding(username string, password []byte, localUfrag string, tieBreaker uint64) ([]byte, error) {
	// Source of truth: WA Web WAWebVoipRelayConnectionUtils munges the relay SDP with ice-ufrag = authToken ?? token, ice-pwd = relay key and candidate priority 2122262783; RFC 8445 section 7.1.1 fills the check from those.
	var prio [4]byte
	binary.BigEndian.PutUint32(prio[:], iceHostPriority)
	var tb [8]byte
	binary.BigEndian.PutUint64(tb[:], tieBreaker)
	msg, err := stun.Build(
		stun.TransactionID,
		stun.BindingRequest,
		stun.NewUsername(username+":"+localUfrag),
		stun.RawAttribute{Type: stunAttrPriority, Value: prio[:]},
		stun.RawAttribute{Type: stunAttrICEControlling, Value: tb[:]},
		stun.RawAttribute{Type: stunAttrUseCandidate},
		stun.NewShortTermIntegrity(string(password)),
		stun.Fingerprint,
	)
	if err != nil {
		return nil, err
	}
	return msg.Raw, nil
}

// sendICEBindings sends an ICE binding request to the relay now and every
// 500 ms until the returned stop is called, so a relay in DTLS active mode
// learns where to send its ClientHello.
func sendICEBindings(udp *net.UDPConn, relayAddr *net.UDPAddr, cfg config, lg zerolog.Logger) func() {
	var ufrag [8]byte
	_, _ = rand.Read(ufrag[:])
	var tb [8]byte
	_, _ = rand.Read(tb[:])
	localUfrag := hex.EncodeToString(ufrag[:])
	tieBreaker := binary.BigEndian.Uint64(tb[:])
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			msg, err := buildICEBinding(cfg.iceUsername, cfg.icePassword, localUfrag, tieBreaker)
			if err != nil {
				lg.Debug().Err(err).Msg("ice binding build failed")
				return
			}
			if _, err := udp.WriteTo(msg, relayAddr); err != nil {
				return
			}
			lg.Trace().Int("packet_bytes", len(msg)).Msg("sent ice binding to active relay")
			select {
			case <-done:
				return
			case <-ticker.C:
			}
		}
	}()
	var once sync.Once
	return func() { once.Do(func() { close(done) }) }
}

// recvRaw reads the next datagram that came from the relay, dropping anything
// else that reaches the socket.
func (c *RelayMediaChannel) recvRaw(buf []byte) (int, error) {
	for {
		n, from, err := c.udp.ReadFrom(buf)
		if err != nil {
			return n, err
		}
		if ua, ok := from.(*net.UDPAddr); ok && ua.IP.Equal(c.relayAddr.IP) && ua.Port == c.relayAddr.Port {
			return n, nil
		}
		c.log.Trace().Str("from", from.String()).Int("packet_bytes", n).Msg("dropped datagram from outside the relay")
	}
}

// ConnectRelayUDP opens a plain-UDP channel to one relay: STUN, RTP and RTCP
// go straight over UDP, the way the native apps talk to relays. The server
// hands out relays like this (te2 entries carrying protocol="1") when it set
// the call up for the native transport, for example when we log in as the
// Windows app; on those relays the DTLS handshake completes but SCTP never
// does. There is no handshake here, so it cannot fail past binding the socket;
// the relay answering the allocate is the real check.
func ConnectRelayUDP(relayAddr *net.UDPAddr, opts ...Option) (*RelayMediaChannel, error) {
	cfg := resolveConfig(opts)
	lg := cfg.log
	udp, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return nil, &CallTransportError{Op: "connect", Err: fmt.Errorf("bind udp: %w", err)}
	}
	lg.Debug().Str("relay_addr", relayAddr.String()).Str("local_addr", udp.LocalAddr().String()).Msg("relay plain udp channel bound")
	return &RelayMediaChannel{udp: &steadyUDP{PacketConn: udp, log: lg}, log: lg, raw: true, relayAddr: relayAddr}, nil
}

// mediaDataChannelConfig is the relay media DataChannel: pre-negotiated id 0,
// unordered, with no retransmissions, so a lost or late packet never holds up
// the ones behind it.
func mediaDataChannelConfig() *datachannel.Config {
	// Source of truth: WA Web WAWebVoipRelayConnectionUtils {negotiated: true, id: 0, ordered: false, maxRetransmits: 0}
	return &datachannel.Config{
		ChannelType:          datachannel.ChannelTypePartialReliableRexmitUnordered,
		ReliabilityParameter: 0,
		Negotiated:           true,
		Label:                DataChannelLabel,
		LoggerFactory:        logging.NewDefaultLoggerFactory(),
	}
}

// reliabilitySetter is the part of *sctp.Stream that sets its delivery mode.
type reliabilitySetter interface {
	SetReliabilityParams(unordered bool, relType byte, relVal uint32)
}

// applyMediaReliability makes a media stream unordered with zero
// retransmissions, matching mediaDataChannelConfig.
func applyMediaReliability(s reliabilitySetter) {
	// Source of truth: WA Web WAWebVoipRelayConnectionUtils {negotiated: true, id: 0, ordered: false, maxRetransmits: 0}
	s.SetReliabilityParams(true, sctp.ReliabilityTypeRexmit, 0)
}
