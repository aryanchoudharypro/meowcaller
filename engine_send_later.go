package meowcaller

import "time"

// reconnectWait is how long a call stanza that failed to send waits for the
// client to be connected again.
const reconnectWait = 30 * time.Second

// onceConnected sends a call stanza that just failed again when the client is
// back, unless wanted says by then that it is no longer needed. It reports
// false when there is no connection to wait for.
func (e *engine) onceConnected(callID, what string, send func() error, wanted func() bool) bool {
	// Source of truth: WA Web WAWebVoipSendSignalingXmpp sends every call stanza through deprecatedSendStanzaAndReturnAck, which holds it until the socket is open.
	if e.waitConnected == nil {
		return false
	}
	e.c.log.Info().Str("call_id", callID).Str("stanza", what).Msg("not connected; the call stanza goes out once we are")
	go func() {
		if !e.waitConnected(reconnectWait) {
			e.c.log.Warn().Str("call_id", callID).Str("stanza", what).Msg("still not connected; the call stanza is dropped")
			return
		}
		if wanted != nil && !wanted() {
			return
		}
		if err := send(); err != nil {
			e.c.log.Warn().Err(err).Str("call_id", callID).Str("stanza", what).Msg("sending the call stanza again failed")
			return
		}
		e.c.log.Info().Str("call_id", callID).Str("stanza", what).Msg("sent the call stanza after reconnecting")
	}()
	return true
}
