package relay

import "github.com/rs/zerolog"

// Option configures optional, non-behavioral aspects of the relay channel —
// currently the diagnostic logger. The zero configuration logs nothing.
type Option func(*config)

type config struct {
	log zerolog.Logger
	// dtlsServer makes us the DTLS server: the relay runs edgeray DTLS
	// active mode and sends the ClientHello itself.
	dtlsServer bool
	// iceUsername and icePassword key the ICE binding request that tells an
	// active relay where to send its ClientHello.
	iceUsername string
	icePassword []byte
}

func resolveConfig(opts []Option) config {
	c := config{log: zerolog.Nop()}
	for _, opt := range opts {
		opt(&c)
	}
	return c
}

// WithLogger sets the zerolog logger for debug/trace diagnostics. The library never
// configures logging itself; without this option the channel is silent at zero cost.
// Pass the logger from a context, e.g. WithLogger(*zerolog.Ctx(ctx)).
func WithLogger(l zerolog.Logger) Option {
	return func(c *config) { c.log = l }
}

// WithDTLSServer makes the connection take the DTLS server role, for a relay
// in edgeray DTLS active mode. iceUsername is the relay's ICE username (its
// auth token, else its token) and icePassword the relay key; they sign the
// ICE binding request sent before the handshake.
func WithDTLSServer(iceUsername string, icePassword []byte) Option {
	return func(c *config) {
		c.dtlsServer = true
		c.iceUsername = iceUsername
		c.icePassword = icePassword
	}
}

func pickLog(log []zerolog.Logger) zerolog.Logger {
	if len(log) > 0 {
		return log[0]
	}
	return zerolog.Nop()
}
