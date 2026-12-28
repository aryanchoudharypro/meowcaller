package meowcaller

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/purpshell/meowcaller/diag"
	"github.com/purpshell/meowcaller/mlow"
	"github.com/purpshell/meowcaller/relay"
	"github.com/purpshell/meowcaller/rtp"
	"github.com/purpshell/meowcaller/srtp"
	"github.com/purpshell/meowcaller/stun"
	"github.com/rs/zerolog"
	"go.mau.fi/whatsmeow/types"
)

// The live-relay media loop: connect+allocate to the elected relay, then run the
// per-frame send/recv loop. Outbound pulls frames from the Call's Player (silence when
// idle), encodes via MLow + ProtectAudio, and sends to the relay; inbound classifies
// relay packets, unprotects+decodes RTP, and writes to the Call's sink.

const (
	groupRegistryInstallMaxAttempts = 32
	groupRegistryInstallBackoff     = 5 * time.Millisecond
	videoPLIInterval                = 300 * time.Millisecond
	// videoNackHold is how long the camera stream waits behind a gap while a
	// NACK asks for the missing packet, instead of rtp.FecHoldMs.
	videoNackHold = 250 * time.Millisecond
	// cameraPausedAfter is how long without a camera packet the peer counts as
	// not sending video: no freeze then, and a new start after it.
	cameraPausedAfter = time.Second
	// defaultPLIFreeze is vid_rc.pli_freeze_timeout as live settings carry it.
	defaultPLIFreeze = 2500 * time.Millisecond
	// hbhKeyCheckInterval is how often the media loop looks for a new
	// <hbh_key> from a later relay block.
	hbhKeyCheckInterval = time.Second
	// nackTick is how often lost packets are checked for a NACK.
	nackTick = 10 * time.Millisecond
)

type videoReceiveState struct {
	assembler   rtp.H264AccessUnitAssembler
	orientation int
	// fec holds the camera packets behind a sequence gap, briefly, so a late packet or one
	// rebuilt from the peer's repair stream can fill it. A group call has no repair stream,
	// but needs the hold as much: without it one swapped pair costs every picture up to the
	// next keyframe.
	fec rtp.InboundFec
	// ssrc is the camera stream fec is following; a new one starts it afresh.
	ssrc uint32
	// lastMedia names the participant the held packets belong to, for packets released by the
	// timer when no packet is in hand.
	lastMedia unprotectedParticipantMedia
}

// screenStreamKey identifies one screen-share layer of one participant; the layers
// are separate RTP streams, so each needs its own access-unit assembler.
type screenStreamKey struct {
	receiver *participantAudioReceiver
	ssrc     uint32
}

// maybeStartMedia launches the media loop for callID once both the callKey and the relay
// endpoint are known. It is idempotent — the loop starts exactly once per call.
func (e *engine) maybeStartMedia(callID string) {
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil || m.started {
		e.mu.Unlock()
		return
	}
	if m.group && m.direction == CallDirectionIncoming && m.call != nil && m.call.State() == CallPhaseRinging {
		// An incoming group call still ringing (a 1:1 offer upgraded to a group
		// call, or a group offer whose relay and key came early) waits for Answer, as
		// WA's engine holds it (handle_pending_call_group_update,
		// is_upgraded_group_call_before_connected). Answer starts the media.
		e.mu.Unlock()
		e.c.log.Debug().Str("call_id", callID).Msg("media waits until the ringing call is answered")
		return
	}
	keyPending := m.group && (m.link || m.voiceChat) && !m.hasGroupEpoch
	if m.group && (!keyPending && (!m.hasGroupEpoch || len(m.groupRawEpoch) != 32) ||
		m.groupUpdate == nil || m.groupUpdate.Relay == nil) {
		e.c.log.Debug().
			Str("call_id", callID).
			Bool("has_group_epoch", m.hasGroupEpoch).
			Int("group_epoch_bytes", len(m.groupRawEpoch)).
			Bool("has_group_update", m.groupUpdate != nil).
			Bool("has_group_relay", m.groupUpdate != nil && m.groupUpdate.Relay != nil).
			Msg("group media prerequisites incomplete")
		e.mu.Unlock()
		return
	}
	if !m.group && m.relay == nil {
		e.mu.Unlock()
		return
	}
	if !m.group && len(m.callKey) == 0 {
		e.mu.Unlock()
		return
	}
	rd := m.relay
	if m.group {
		groupRelay, err := groupRelayData(*m.groupUpdate, m.direction == CallDirectionIncoming)
		if err != nil {
			e.mu.Unlock()
			e.c.log.Debug().Err(err).Str("call_id", callID).Msg("group media is waiting for an authoritative relay")
			return
		}
		rd = groupRelay
	}
	if rd == nil {
		e.mu.Unlock()
		return
	}
	m.started = true
	mctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	call := m.call
	if call != nil {
		// The codec may have been resolved before the Call existed.
		call.negotiatedOpus.Store(m.codec == AudioCodecOpus)
	}
	var callKey []byte
	if keyPending {
		// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/05168a7f47bcaa78b6af8994c8c794d943991573/wacore/src/voip_control/spec_build.rs#L43-L44
		// A placeholder until the shared epoch lands; outbound audio stays gated meanwhile.
		callKey = make([]byte, 32)
		_, _ = rand.Read(callKey)
	} else if m.group {
		callKey = append([]byte(nil), m.groupRawEpoch...)
	} else {
		callKey = append([]byte(nil), m.callKey...)
	}
	selfLID, peerLID := m.selfLID, m.peerLID
	inbound := m.direction == CallDirectionIncoming
	e.mu.Unlock()

	if call != nil {
		call.setPhase(CallPhaseConnecting)
	}
	e.c.log.Info().Str("call_id", callID).Bool("key_pending", keyPending).Msg("starting media")
	go func() {
		defer clear(callKey)
		if err := e.runMedia(mctx, callID, call, callKey, selfLID, peerLID, rd, inbound); err != nil {
			if mctx.Err() != nil {
				// A hangup, reject or terminate cancelled the media; the closed
				// relay is how the loop learns it, not a fault.
				e.c.log.Debug().Err(err).Str("call_id", callID).Msg("media ended with the call")
				return
			}
			e.c.log.Warn().Err(err).Str("call_id", callID).Msg("media ended")
			e.endCallAfterMediaError(mctx, callID, m)
		}
	}()
}

// endCallAfterMediaError ends a call whose media loop stopped on its own, not
// through a hangup, reject or terminate (those cancel ctx), and tells the
// peer, which would otherwise show the call as reconnecting until its own
// timeout. A call already ended or replaced under the same ID is left alone.
func (e *engine) endCallAfterMediaError(ctx context.Context, callID string, m *engineCall) {
	// Source of truth: https://github.com/purpshell/meowcaller/commit/f7da354f1d5dcb45a27491a2b44947edac338f6f
	if ctx.Err() != nil || e.lookup(callID) != m {
		return
	}
	e.endLostCall(callID)
}

// primaryGrace is how long media waits for the preferred relay once another
// relay is already connected.
const primaryGrace = time.Second

// connectAndAllocateAll opens a relay DataChannel and sends the STUN allocate
// on every usable relay in the offer, returning them as one fanout. Phones run
// client relay election shortly after accept and migrate their media to the
// offered relay they measured closest; being bound everywhere makes that
// migration a non-event. The preferred endpoint stays first so anything with
// primary-relay semantics (the experimental group path) is unchanged.
//
// multi=false preserves the original single-relay behavior (group calls).
//
// NOT VALIDATED: live-relay only.
func (e *engine) connectAndAllocateAll(ctx context.Context, rd *relayData, streamSsrcs [9]uint32, screen stun.WasmScreenShareStream, inbound bool, multi bool) (*relayFanout, error) {
	primary := getMediaRelayEndpoint(rd, inbound)
	if primary == nil || len(primary.addresses) == 0 {
		return nil, fmt.Errorf("relay has no usable endpoint")
	}
	targets := []*relayEndpoint{primary}
	if multi {
		seen := map[string]bool{fmt.Sprintf("%s:%d", primary.addresses[0].ipv4, primary.addresses[0].port): true}
		for i := range rd.endpoints {
			ep := &rd.endpoints[i]
			if len(ep.addresses) == 0 {
				continue
			}
			key := fmt.Sprintf("%s:%d", ep.addresses[0].ipv4, ep.addresses[0].port)
			if seen[key] {
				continue
			}
			seen[key] = true
			targets = append(targets, ep)
		}
	}

	// Dial every relay at once. One relay that never finishes its handshake
	// (seen live: DTLS up, SCTP never) used to hold the call for its whole
	// 12 s timeout before the next relay was even tried, so the answered call
	// sat on "connecting" and the user pressed Answer again and again.
	type dialed struct {
		index    int
		ep       *relayEndpoint
		ch       *relay.RelayMediaChannel
		allocate []byte
		err      error
	}
	results := make(chan dialed, len(targets))
	for i, ep := range targets {
		go func(i int, ep *relayEndpoint) {
			ch, allocate, err := e.connectOneRelay(ctx, rd, ep, streamSsrcs, screen)
			results <- dialed{index: i, ep: ep, ch: ch, allocate: allocate, err: err}
		}(i, ep)
	}

	// Media starts once the preferred relay is up. When another relay is up
	// first, the preferred one gets primaryGrace to catch up, then media
	// starts without it (seen live: the preferred relay was the one stuck).
	// The rest join the fanout as they connect.
	var chans []*relay.RelayMediaChannel
	var allocs [][]byte
	var names []string
	pending := len(targets)
	primaryDone := false
	var grace <-chan time.Time
collect:
	for pending > 0 && (!primaryDone || len(chans) == 0) {
		var r dialed
		select {
		case r = <-results:
		case <-grace:
			break collect
		}
		pending--
		if r.index == 0 {
			primaryDone = true
		}
		if r.err != nil {
			e.c.log.Warn().Err(r.err).Str("relay_name", r.ep.relayName).Msg("relay connect failed; continuing without it")
			continue
		}
		if r.index == 0 {
			chans = append([]*relay.RelayMediaChannel{r.ch}, chans...)
			allocs = append([][]byte{r.allocate}, allocs...)
			names = append([]string{r.ep.relayName}, names...)
		} else {
			chans = append(chans, r.ch)
			allocs = append(allocs, r.allocate)
			names = append(names, r.ep.relayName)
			if grace == nil {
				grace = time.After(primaryGrace)
			}
		}
	}
	if len(chans) == 0 {
		return nil, fmt.Errorf("no relay reachable (%d offered)", len(targets))
	}
	e.c.log.Info().Int("connected", len(chans)).Int("offered", len(targets)).Strs("relays", names).Msg("relay fanout established")
	f := newRelayFanout(chans, allocs, names)
	f.onElected = func(name string) {
		e.c.log.Info().Str("relay_name", name).Msg("peer media now arrives from this relay; video goes to it alone")
	}
	if pending > 0 {
		go func() {
			for ; pending > 0; pending-- {
				r := <-results
				if r.err != nil {
					e.c.log.Warn().Err(r.err).Str("relay_name", r.ep.relayName).Msg("relay connect failed; continuing without it")
					continue
				}
				if !f.add(r.ep.relayName, r.ch, r.allocate) {
					_ = r.ch.Close()
					continue
				}
				e.c.log.Info().Str("relay_name", r.ep.relayName).Msg("relay joined the fanout")
			}
		}()
	}
	return f, nil
}

// connectWithRetry makes the first relay connection, trying again after
// relayRedialBackoff when no relay is reachable, as WA's engine retries its
// relay binds (tp->max_bind_retries) instead of leaving the call connecting.
// A group call re-reads its newest allocation before each try, since the
// server may have moved it to another relay meanwhile.
func (e *engine) connectWithRetry(ctx context.Context, callID string, rd *relayData, streamSsrcs [9]uint32, screen stun.WasmScreenShareStream, inbound, isGroup bool) (*relayFanout, *relayData, error) {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/wasm.lock.json#L1-L4
	var lastErr error
	for attempt := 0; ; attempt++ {
		if attempt > 0 && isGroup {
			if latest := e.latestGroupRelay(callID, inbound); latest != nil {
				rd = latest
			}
		}
		ch, err := e.connectAndAllocateAll(ctx, rd, streamSsrcs, screen, inbound, !isGroup)
		if err == nil {
			return ch, rd, nil
		}
		lastErr = err
		if attempt >= len(relayRedialBackoff) {
			return nil, rd, lastErr
		}
		e.c.log.Info().Err(err).Str("call_id", callID).Int("attempt", attempt+1).Msg("relay connect failed; retrying")
		select {
		case <-ctx.Done():
			return nil, rd, ctx.Err()
		case <-time.After(relayRedialBackoff[attempt]):
		}
	}
}

// currentHBHKey is the call's newest <hbh_key>: the group allocation's in a
// group call, else the 1:1 relay block's.
func (e *engine) currentHBHKey(callID string) []byte {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj fill_hbh_key / copy_relay_info (func 13657)
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.calls[callID]
	switch {
	case m == nil:
		return nil
	case m.group && m.groupUpdate != nil && m.groupUpdate.Relay != nil && len(m.groupUpdate.Relay.HBHKey) > 0:
		return bytes.Clone(m.groupUpdate.Relay.HBHKey)
	case m.relay != nil:
		return bytes.Clone(m.relay.hbhKey)
	}
	return nil
}

// latestGroupRelay returns the call's newest group allocation as relay data,
// or nil when there is none.
func (e *engine) latestGroupRelay(callID string, inbound bool) *relayData {
	e.mu.Lock()
	m := e.calls[callID]
	var update *groupCallUpdate
	if m != nil && m.groupUpdate != nil {
		u := *m.groupUpdate
		update = &u
	}
	e.mu.Unlock()
	if update == nil {
		return nil
	}
	rd, err := groupRelayData(*update, inbound)
	if err != nil {
		return nil
	}
	return rd
}

// connectOneRelay opens the relay DataChannel and sends the STUN allocate for a
// single endpoint, returning the channel and the allocate bytes (re-sent by the
// keepalive).
//
// NOT VALIDATED: live-relay only.
func (e *engine) connectOneRelay(ctx context.Context, rd *relayData, ep *relayEndpoint, streamSsrcs [9]uint32, screen stun.WasmScreenShareStream) (*relay.RelayMediaChannel, []byte, error) {
	log := e.c.log
	ch, err := e.dialRelay(ctx, rd, ep)
	if err != nil {
		return nil, nil, err
	}

	if int(ep.tokenID) >= len(rd.relayTokens) || rd.relayTokens[ep.tokenID] == nil {
		ch.Close()
		return nil, nil, fmt.Errorf("no relay token #%d", ep.tokenID)
	}
	if len(rd.relayKeyASCII) == 0 {
		ch.Close()
		return nil, nil, fmt.Errorf("relay has no <key>")
	}
	e.c.diag.Emit("relay", map[string]any{
		"event": "keying", "token_id": ep.tokenID, "token_count": len(rd.relayTokens),
		"relay_key_bytes": len(rd.relayKeyASCII),
		"token_bytes":     len(rd.relayTokens[ep.tokenID]),
	})
	endpointXor, ok := stun.EncodeXorRelayEndpoint(ep.addresses[0].ipv4, ep.addresses[0].port, log)
	if !ok {
		ch.Close()
		return nil, nil, fmt.Errorf("bad endpoint XOR")
	}
	var tx [12]byte
	_, _ = rand.Read(tx[:])
	allocate := stun.BuildWasmStunAllocateRequestWithScreenShare(tx, rd.relayTokens[ep.tokenID], endpointXor, streamSsrcs, screen, rd.relayKeyASCII, log)
	if _, err := ch.Send(allocate); err != nil {
		ch.Close()
		return nil, nil, fmt.Errorf("allocate send: %w", err)
	}
	log.Info().Int("bytes", len(allocate)).Msg("sent STUN allocate")
	e.c.diag.Emit("stun", map[string]any{
		"event": "allocate_sent", "bytes": len(allocate),
		"tx_id_hex":    hex.EncodeToString(tx[:]),
		"stream_ssrcs": streamSsrcs, "screen_ssrcs": screen.SSRCs,
	})
	return ch, allocate, nil
}

// dialRelay opens the relay DataChannel for a single endpoint without
// allocating on it. It tries the endpoint's addresses in WA Web's order (see
// relayDialTargets), each started relayDialStagger after the one before
// unless a channel is already open, and keeps the first that opens.
func (e *engine) dialRelay(ctx context.Context, rd *relayData, ep *relayEndpoint) (*relay.RelayMediaChannel, error) {
	log := e.c.log
	if ep == nil || len(ep.addresses) == 0 {
		return nil, fmt.Errorf("relay has no usable endpoint")
	}
	targets := relayDialTargets(rd, ep)
	if len(targets) == 0 {
		return nil, fmt.Errorf("relay %s has no parseable address", ep.relayName)
	}
	log.Info().Str("relay_name", ep.relayName).Str("addr", targets[0].addr.String()).Int("targets", len(targets)).
		Bool("dtls_server", targets[0].dtlsServer).Msg("connecting media transport to relay")
	e.c.diag.Emit("relay", map[string]any{
		"event": "endpoint", "relay_name": ep.relayName,
		"ipv4": ep.addresses[0].ipv4, "port": ep.addresses[0].port, "token_id": ep.tokenID,
		"plain_udp": ep.plainUDP, "targets": len(targets), "ipv6": len(ep.ipv6),
	})

	dialCtx, cancel := context.WithTimeout(ctx, relayDialTimeout)
	defer cancel()
	type result struct {
		target relayDialTarget
		ch     *relay.RelayMediaChannel
		err    error
	}
	results := make(chan result, len(targets))
	started := 0
	start := func() {
		t := targets[started]
		started++
		go func() {
			ch, err := e.dialRelayTarget(dialCtx, rd, ep, t)
			results <- result{t, ch, err}
		}()
	}
	start()
	stagger := time.NewTimer(relayDialStagger)
	defer stagger.Stop()
	var firstErr error
	failed := 0
	for {
		select {
		case r := <-results:
			if r.err == nil {
				cancel()
				go func(left int) {
					for range left {
						if r := <-results; r.ch != nil {
							_ = r.ch.Close()
						}
					}
				}(started - failed - 1)
				if r.ch.IsRaw() {
					log.Info().Str("relay_name", ep.relayName).Str("addr", r.target.addr.String()).Msg("relay plain UDP path open (native relay block)")
				} else {
					log.Info().Str("relay_name", ep.relayName).Str("addr", r.target.addr.String()).
						Bool("dtls_server", r.target.dtlsServer).Msg("relay DataChannel open")
				}
				return r.ch, nil
			}
			failed++
			log.Debug().Err(r.err).Str("relay_name", ep.relayName).Str("addr", r.target.addr.String()).
				Bool("dtls_server", r.target.dtlsServer).Msg("relay dial target failed")
			if firstErr == nil {
				firstErr = r.err
			}
			if started < len(targets) {
				start()
				if !stagger.Stop() {
					select {
					case <-stagger.C:
					default:
					}
				}
				stagger.Reset(relayDialStagger)
			} else if failed == started {
				return nil, fmt.Errorf("relay connect: %w", firstErr)
			}
		case <-stagger.C:
			if started < len(targets) {
				start()
				stagger.Reset(relayDialStagger)
			}
		case <-dialCtx.Done():
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("relay connect timed out (DTLS/SCTP didn't complete)")
		}
	}
}

// groupRelayAnswerTimeout is how long a group relay may leave our allocation
// unanswered before the call moves to the next relay. A relay answers within
// a round trip and is pinged every second.
const groupRelayAnswerTimeout = 3 * time.Second

const (
	// relayDialTimeout bounds one relay's whole dial, every target included.
	relayDialTimeout = 12 * time.Second
	// relayDialStagger is how long a dial target gets on its own before the
	// next one starts alongside it.
	relayDialStagger = time.Second
	// trueWebClientRelayPort is the relay port WA Web's DataChannel transport
	// dials in place of the one the relay block names.
	trueWebClientRelayPort = 3480
)

// relayDialTarget is one way to reach a relay: an address and our DTLS role.
type relayDialTarget struct {
	addr       *net.UDPAddr
	dtlsServer bool
}

// relayDialTargets lists the ways to reach ep, best first. A DTLS relay is
// dialed on WA Web's own relay port 3480 first, then on the port the relay
// block names (the one meowcaller always used, kept as the fallback). When
// the call's settings put the relays in edgeray DTLS active mode, the server
// role comes first and the client role follows as a fallback. IPv4 comes
// before IPv6. A plain-UDP (native) relay is dialed only on its own port.
func relayDialTargets(rd *relayData, ep *relayEndpoint) []relayDialTarget {
	// Source of truth: WA Web WAWebVoipSctpWarmStandby portOverride -> SctpConnectionConfig.TRUE_WEB_CLIENT_RELAY_PORT (3480) unless WAWebVoipGatingUtils.shouldUseOriginalRelayPort (justknob 1929 and not win hybrid plus); WAWebVoipSctpDataChannelThreadManager setRemoveRelayPortOverride(shouldUseOriginalRelayPort()).
	var addrs []netip.AddrPort
	for _, a := range ep.addresses {
		if ip, err := netip.ParseAddr(a.ipv4); err == nil {
			addrs = append(addrs, netip.AddrPortFrom(ip, a.port))
		}
	}
	addrs = append(addrs, ep.ipv6...)
	roles := []bool{false}
	if !ep.plainUDP && rd != nil && rd.edgerayDTLSActive {
		roles = []bool{true, false}
	}
	var out []relayDialTarget
	seen := map[string]bool{}
	for _, server := range roles {
		for _, ap := range addrs {
			try := []uint16{ap.Port()}
			if !ep.plainUDP {
				try = []uint16{trueWebClientRelayPort, ap.Port()}
			}
			for _, port := range try {
				addr := netip.AddrPortFrom(ap.Addr(), port)
				key := fmt.Sprintf("%t/%s", server, addr)
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, relayDialTarget{addr: net.UDPAddrFromAddrPort(addr), dtlsServer: server})
			}
		}
	}
	return out
}

// dialRelayTarget opens one relay channel to one dial target.
func (e *engine) dialRelayTarget(ctx context.Context, rd *relayData, ep *relayEndpoint, t relayDialTarget) (*relay.RelayMediaChannel, error) {
	opts := []relay.Option{relay.WithLogger(e.c.log)}
	if ep.plainUDP {
		return relay.ConnectRelayUDP(t.addr, opts...)
	}
	if t.dtlsServer {
		opts = append(opts, relay.WithDTLSServer(relayICEUsername(rd, ep), rd.relayKeyASCII))
	}
	return relay.ConnectRelayMediaContext(ctx, t.addr, opts...)
}

// relayICEUsername is the relay's ICE username: its auth token when it has
// one, else its token.
func relayICEUsername(rd *relayData, ep *relayEndpoint) string {
	// Source of truth: WA Web WAWebVoipRelayConnectionUtils sets a=ice-ufrag to authToken ?? token.
	var tok []byte
	if ep.authTokenID != 0 && int(ep.authTokenID) < len(rd.authTokens) {
		tok = rd.authTokens[ep.authTokenID]
	}
	if tok == nil && int(ep.tokenID) < len(rd.relayTokens) {
		tok = rd.relayTokens[ep.tokenID]
	}
	// ASSUMPTION: WA Web's token strings are the token bytes as text when they
	// already are ICE characters, else base64; wrong if the wasm hands JS
	// another encoding, in which case the server-role dial fails and the
	// client-role fallback still connects.
	if isICEChars(tok) {
		return string(tok)
	}
	return base64.StdEncoding.EncodeToString(tok)
}

func isICEChars(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	for _, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '/') {
			return false
		}
	}
	return true
}

// rebindGroupRelay moves the call's transport onto the relay a group
// allocation names, dialing it when the call was never bound there, and
// returns that endpoint as the call's only bound relay. A 1:1 call that grows
// into a group call is handed a fresh relay set with its own tokens and key;
// the relays it fanned out to as a 1:1 call may not be in it at all.
//
// NOT VALIDATED: live-relay only.
func (e *engine) rebindGroupRelay(ctx context.Context, ch *relayFanout, bound []relayEndpoint, update groupCallUpdate, inbound bool, skip map[string]bool) ([]relayEndpoint, error) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/d9f78b806f1f4ca80c8008caa5846e5d542c2c55/wacore/src/voip/engine.rs#L1557-L1620
	groupRelay, err := groupRelayData(update, inbound)
	if err != nil {
		return bound, err
	}
	target, alreadyBound, ok := selectGroupRelayEndpoint(bound, groupRelay, e.electedGroupRelay(update.CallID), skip)
	if !ok {
		return bound, fmt.Errorf("meowcaller: group relay has no usable endpoint")
	}
	if alreadyBound {
		if len(bound) > 1 {
			if err := ch.Rebind(target.relayName, nil); err != nil {
				return bound, err
			}
		}
		return []relayEndpoint{target}, nil
	}
	e.c.log.Info().Str("call_id", update.CallID).Str("relay_name", target.relayName).Bool("xpop", target.xpop).
		Msg("group allocation moved to a relay this call is not bound to; redialing")
	replacement, err := e.dialRelay(ctx, nil, &target)
	if err != nil {
		return bound, err
	}
	if err := ch.Rebind(target.relayName, replacement); err != nil {
		return bound, err
	}
	return []relayEndpoint{target}, nil
}

// runMedia runs the per-frame media loop over the relay DataChannel: the Player's frames
// (or silence) → MLow → E2E-SRTP protect → DataChannel, and DataChannel → classify →
// unprotect → MLow decode → the Call's sink. A 1 Hz allocate+ping keepalive holds the
// relay's consent freshness; the relay's binding-requests are answered with
// binding-success. The working recipe is preserved exactly: a consent ping (0x0801) goes
// out with the allocate at t+0, BEFORE any RTP; no STUN binding-requests are ever sent.
//
// NOT VALIDATED: live-relay only.
func (e *engine) runMedia(ctx context.Context, callID string, call *Call, callKey []byte, selfLID, peerLID string, rd *relayData, inbound bool) error {
	log := e.c.log
	selfParticipantID := rtp.FormatE2ESrtpParticipantID(selfLID)
	ssrc, err := rtp.DeriveWasmParticipantSsrc(callID, selfParticipantID, 0, log)
	if err != nil {
		return err
	}
	videoSelfSsrc, err := rtp.DeriveWasmParticipantSsrc(callID, selfParticipantID, rtp.VideoSlotWord, log)
	if err != nil {
		return err
	}
	appDataSelfSsrc, err := rtp.DeriveWasmParticipantSsrc(callID, selfParticipantID, rtp.AppDataSlotWord, log)
	if err != nil {
		return err
	}
	hbhFECTXSSRC, err := rtp.DeriveWasmParticipantSsrc(callID, selfParticipantID, rtp.HBHFECTXSlotWord, log)
	if err != nil {
		return err
	}
	hbhFECRXSSRC, err := rtp.DeriveWasmParticipantSsrc(callID, selfParticipantID, rtp.HBHFECRXSlotWord, log)
	if err != nil {
		return err
	}
	streamSsrcs, err := rtp.DeriveWasmRelayStreamSsrcs(callID, selfParticipantID, log)
	if err != nil {
		return err
	}
	streamSsrcs, err = prepareWasmRelayStreamSSRCs(streamSsrcs, appDataSelfSsrc, rand.Reader)
	if err != nil {
		return err
	}
	// Dual stream adds our screen layer to every allocation for the whole call,
	// as WA Web does while its switch is on, so a share needs no new streams.
	var screenStream stun.WasmScreenShareStream
	if e.dualStream.Load() {
		if screenStream.SSRCs, err = rtp.DeriveWasmScreenShareSsrcs(callID, selfParticipantID, 0, log); err != nil {
			return err
		}
	}
	e.mu.Lock()
	isGroup := false
	if mm := e.calls[callID]; mm != nil {
		isGroup = mm.group
	}
	e.mu.Unlock()
	var readyOnce sync.Once
	markReady := func() {
		readyOnce.Do(func() {
			if call == nil {
				return
			}
			call.setPhase(CallPhaseActive)
			call.notifyReady()
		})
	}

	ch, rd, err := e.connectWithRetry(ctx, callID, rd, streamSsrcs, screenStream, inbound, isGroup)
	if err != nil {
		if ctx.Err() == nil {
			e.c.log.Warn().Err(err).Str("call_id", callID).Msg("no relay connected after retries; ending call")
			e.endLostCall(callID)
		}
		return err
	}
	defer ch.Close()
	// Recv blocks while every relay is down; the call ending must unblock it.
	stopCloseOnEnd := context.AfterFunc(ctx, func() { _ = ch.Close() })
	defer stopCloseOnEnd()
	if !isGroup {
		go e.startWebP2P(ctx, callID, ch, rd, inbound)
	}
	watch := newConnectionWatch(time.Now())
	_, boundAllocs := ch.snapshot()
	allocateState := newGroupRelayAllocateStateWithHBHFEC(
		boundAllocs[0],
		rd.relayKeyASCII,
		[2]uint32{hbhFECTXSSRC, hbhFECRXSSRC},
	)
	allocateState.SetScreenShare(screenStream)

	// Send a consent ping (0x0801) immediately, together with the allocate and BEFORE any
	// RTP. The relay won't forward the peer's media until consent (ping → pong) is
	// established; RTP sent before the first ping is dropped and the relay never bridges.
	{
		var ptx [12]byte
		_, _ = rand.Read(ptx[:])
		initPing := stun.BuildWhatsappPing(ptx, log)
		_, _ = ch.Send(initPing[:])
		e.c.diag.Emit("stun", map[string]any{
			"event": "consent_ping_sent", "tx_id_hex": hex.EncodeToString(ptx[:]),
			"ping_hex": hex.EncodeToString(initPing[:]),
		})
	}

	log.Info().
		Str("self_lid", selfLID).
		Str("peer_lid", peerLID).
		Str("ssrc", fmt.Sprintf("0x%08x", ssrc)).
		Str("video_ssrc", fmt.Sprintf("0x%08x", videoSelfSsrc)).
		Str("app_data_ssrc", fmt.Sprintf("0x%08x", appDataSelfSsrc)).
		Str("screen_ssrc", fmt.Sprintf("0x%08x", screenStream.SSRCs[0])).
		Msg("media session")
	e.c.diag.Emit("ssrc", map[string]any{
		"call_id": callID, "ssrc": ssrc, "video_ssrc": videoSelfSsrc, "app_data_ssrc": appDataSelfSsrc,
		"stream_ssrcs": streamSsrcs, "self_lid": selfLID,
		"participant_id": selfParticipantID,
	})

	enc := mlow.NewMlowEncoder(mlow.WithLogger(log))
	e.mu.Lock()
	m := e.calls[callID]
	audioReceivers := (*participantReceiveRegistry)(nil)
	var groupMode atomic.Bool
	if m != nil {
		audioReceivers = m.groupReceivers
		groupMode.Store(m.group)
	}
	e.mu.Unlock()
	if audioReceivers == nil {
		audioReceivers, err = newParticipantReceiveRegistry(
			callID,
			callKey,
			selfLID,
			peerLID,
			func() participantAudioDecoder {
				return mlow.NewMlowDecoder(mlow.WithLogger(log))
			},
			WithLogger(log),
		)
		if err != nil {
			return err
		}
		audioReceivers.negotiatedOpus = func() bool { return call != nil && call.negotiatedOpus.Load() }
		audioReceivers.fastAudioClock = func() bool {
			return call != nil && (call.AudioRate() > SampleRate || call.peerClock48k.Load())
		}
		audioReceivers.onStaleSender = func(device types.JID) { e.onStaleSenderKeys(callID, device) }
		unpublishedReceivers := audioReceivers
		defer func() {
			if unpublishedReceivers != nil {
				unpublishedReceivers.clear()
			}
		}()
		if groupMode.Load() {
			installed := false
			for attempt := 0; attempt < groupRegistryInstallMaxAttempts; attempt++ {
				if err = ctx.Err(); err != nil {
					return err
				}
				e.mu.Lock()
				current := e.calls[callID]
				if current == nil || !current.group || current.groupUpdate == nil ||
					(current.hasGroupEpoch || !current.link) && len(current.groupRawEpoch) != 32 {
					e.mu.Unlock()
					return fmt.Errorf("meowcaller: group media prerequisites changed during startup")
				}
				update := cloneGroupCallUpdate(*current.groupUpdate)
				hasEpoch := current.hasGroupEpoch
				rawEpoch := append([]byte(nil), current.groupRawEpoch...)
				transactionID := current.groupEpochTxID
				e.mu.Unlock()

				if err = audioReceivers.ApplyGroupUpdate(update); err == nil && hasEpoch {
					err = audioReceivers.ApplyGroupRawEpoch(transactionID, rawEpoch)
				}
				clear(rawEpoch)
				if err != nil {
					return fmt.Errorf("initialize group participant media: %w", err)
				}

				e.mu.Lock()
				current = e.calls[callID]
				if current == nil || !current.group {
					e.mu.Unlock()
					return fmt.Errorf("meowcaller: group call ended during media startup")
				}
				if current.groupReceivers != nil {
					discarded := audioReceivers
					audioReceivers = current.groupReceivers
					e.mu.Unlock()
					discarded.clear()
					unpublishedReceivers = nil
					installed = true
					break
				}
				if current.groupUpdate != nil &&
					current.groupUpdate.TransactionID <= update.TransactionID &&
					current.groupEpochTxID <= transactionID {
					current.groupReceivers = audioReceivers
					e.mu.Unlock()
					unpublishedReceivers = nil
					installed = true
					break
				}
				e.mu.Unlock()
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(groupRegistryInstallBackoff):
				}
			}
			if !installed {
				return fmt.Errorf(
					"meowcaller: group media roster changed during %d startup attempts",
					groupRegistryInstallMaxAttempts,
				)
			}
		} else {
			e.mu.Lock()
			current := e.calls[callID]
			if current == nil {
				e.mu.Unlock()
				return fmt.Errorf("meowcaller: direct call ended during media startup")
			}
			if current.groupReceivers == nil {
				current.groupReceivers = audioReceivers
				e.mu.Unlock()
			} else {
				discarded := audioReceivers
				audioReceivers = current.groupReceivers
				e.mu.Unlock()
				discarded.clear()
			}
			unpublishedReceivers = nil
		}
	}
	audioPlayout := newAudioPlayoutBuffer()
	var audioPlayoutMu sync.Mutex
	var groupMixing atomic.Bool
	defer func() {
		if groupMixing.Load() {
			return
		}
		audioPlayoutMu.Lock()
		defer audioPlayoutMu.Unlock()
		_, sink := callPlayerSink(call)
		_ = audioPlayout.Flush(sink)
	}()
	audioMixer := newParticipantAudioMixer()
	var audioSinkFramer participantAudioSinkFramer
	go func() {
		ticker := time.NewTicker(participantAudioMixChunkDuration)
		defer ticker.Stop()
		clock := newParticipantAudioMixClock(time.Now())
		playoutStarted := false
		var writeFailures uint64
		for {
			var now time.Time
			select {
			case <-ctx.Done():
				return
			case now = <-ticker.C:
			}
			due := clock.Due(now)
			if !groupMixing.Load() {
				continue
			}
			_, sink := callPlayerSink(call)
			if sink == nil {
				continue
			}
			for ; due > 0; due-- {
				chunk, ok := audioMixer.MixChunk()
				if !ok {
					continue
				}
				frame, ok := audioSinkFramer.Push(chunk)
				if !ok {
					continue
				}
				if err := sink.WriteFrame(frame); err != nil {
					if writeFailures++; writeFailures == 1 {
						log.Warn().Err(err).Msg("failed to write mixed WhatsApp audio")
					}
					continue
				}
				if !playoutStarted {
					playoutStarted = true
					log.Info().
						Int("prefill_ms", participantAudioMixerPrefillSamples*1000/SampleRate).
						Int("chunk_ms", participantAudioMixChunkSamples*1000/SampleRate).
						Msg("started participant-mixed inbound audio playout")
				}
			}
		}
	}()
	txPipe, err := NewMediaPipeline(callKey, selfLID, peerLID, ssrc, FrameSamples, WithLogger(log))
	if err != nil {
		return err
	}
	if err = audioReceivers.attachSendPipeline(txPipe); err != nil {
		return fmt.Errorf("attach audio RTP sender: %w", err)
	}
	audioRtcp, err := newMediaSrtcpSender(callKey, selfLID, ssrc, false)
	if err != nil {
		return err
	}
	if err = audioReceivers.attachSRTCPSender(audioRtcp); err != nil {
		return fmt.Errorf("attach audio SRTCP sender: %w", err)
	}
	// The derived E2E-SRTP keys live inside MediaPipeline; record the derivation INPUTS
	// (callKey + participant-ID info strings) so a reference can re-derive and compare.
	e.c.diag.Emit("srtp", map[string]any{
		"event": "media_keys_input", "call_id": callID, "ssrc": ssrc,
		"self_participant_id": selfParticipantID,
		"peer_participant_id": rtp.FormatE2ESrtpParticipantID(peerLID),
		"call_key_bytes":      len(callKey),
	})
	e.c.diag.Emit("meta", map[string]any{
		"event": "media_start", "call_id": callID, "self_lid": selfLID,
		"peer_lid": peerLID, "ssrc": ssrc,
	})

	// relayRx counts packets received from the relay, so the silence watchdog can warn if
	// the relay never answers our allocate.
	var relayRx atomic.Uint64

	// Audio-health watchdog: says when the call carries no audio, and why.
	if call != nil {
		// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/wacore/src/voip_control/media_stats.rs#L158-L167
		call.health.mediaStarted(time.Now())
		go func() {
			ticker := time.NewTicker(audioHealthTick)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case now := <-ticker.C:
					health, alarm := call.health.poll(now, call.stats.snapshot())
					if !alarm {
						continue
					}
					log.Warn().Bool("stalled", health.Stalled).Dur("silent_for", health.SilentFor).
						Uint32("rtp_received", health.RTPReceived).Uint32("frames_produced", health.FramesProduced).
						Str("reason", string(health.Reason)).Msg("call audio health alarm")
					if fn := call.onAudioHealthFn(); fn != nil {
						fn(health)
					}
				}
			}
		}()
	}

	// Inbound calls are torn down by the caller within ~400ms if the relay bind never
	// comes alive; check at 400ms and 900ms and say so explicitly.
	go func() {
		for _, d := range []time.Duration{400 * time.Millisecond, 900 * time.Millisecond} {
			select {
			case <-ctx.Done():
				return
			case <-time.After(d):
			}
			if relayRx.Load() == 0 {
				log.Warn().Dur("after", d).Msg("relay silent after allocate, no bytes back yet (allocate undelivered or rejected)")
			}
		}
	}()

	// Keepalive: re-send the Allocate AND a WhatsApp ping (0x0801) ~1 Hz. This matches the
	// working capture exactly — allocate+ping every second, NO STUN binding-requests at
	// all; the relay answers allocate-success + pong and bridges the peer's media.
	// Binding-requests instead flip the relay into ICE-consent mode and the bridge never
	// forms.
	health := newNetHealthMonitor(0, 0, 0)
	if call != nil {
		health = newNetHealthMonitor(int(call.netHealthSamples.Load()), int(call.netHealthMaxBanners.Load()),
			int(call.netHealthMaxSounds.Load()))
		if limits := call.netHealthLimits.Load(); limits != nil {
			health.limits = *limits
		}
	}
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		var tickCount uint64
		// Relays this call is connected to, primary first.
		boundRelays := boundRelayEndpoints(rd, ch.names, inbound)
		// The group relay our allocation last went to and when; cleared once
		// it answers. Relays that never answered are skipped from then on.
		var watchedRelay string
		var watchedSince time.Time
		unanswered := map[string]bool{}
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			var tx [12]byte
			_, _ = rand.Read(tx[:])
			ping := stun.BuildWhatsappPing(tx, log)
			allocateSent := false
			e.mu.Lock()
			currentCall := e.calls[callID]
			if currentCall != nil && currentCall.group {
				groupMode.Store(true)
			}
			e.mu.Unlock()
			if groupMode.Load() {
				e.mu.Lock()
				current := e.calls[callID]
				var update *groupCallUpdate
				if current != nil && current.groupUpdate != nil {
					cloned := cloneGroupCallUpdate(*current.groupUpdate)
					update = &cloned
				}
				e.mu.Unlock()
				var subscribedPIDs []uint32
				if update != nil {
					subscribedPIDs = connectedRemoteParticipantPIDs(*update, audioReceivers.selfID)
				}
				if screenStream.SSRCs[0] != 0 {
					e.mu.Lock()
					screenStream.Sharing = current != nil && current.screenVersion >= 3
					e.mu.Unlock()
					allocateState.SetScreenShare(screenStream)
				}
				if !watchedSince.IsZero() && time.Since(watchedSince) >= groupRelayAnswerTimeout {
					// Source of truth: WA VoIP wasm rEjXwUYzMaj: a relay that does not answer the
					// bind is left for the next one (xpop_to_1pop_fallback_count, func 13309;
					// tp->max_bind_retries, re.dyn_alloc_timeout_*).
					if ch.PrimaryHeardSince(watchedSince) {
						watchedSince = time.Time{}
					} else {
						log.Warn().Str("call_id", callID).Str("relay_name", watchedRelay).
							Bool("xpop", len(boundRelays) > 0 && boundRelays[0].xpop).
							Dur("waited", time.Since(watchedSince)).
							Msg("group relay never answered our allocation; trying the next relay")
						unanswered[watchedRelay] = true
						watchedSince = time.Time{}
						allocateState.Resend()
					}
				}
				if elected := e.electedGroupRelay(callID); elected != "" && len(boundRelays) > 0 && allocateState.HasGroup() &&
					elected != boundRelays[0].relayName && !unanswered[elected] {
					log.Info().Str("call_id", callID).Str("from_relay", boundRelays[0].relayName).Str("relay_name", elected).
						Msg("the participants' latencies elect another relay; moving to it")
					allocateState.Resend()
				}
				if update != nil && allocateState.Pending(update.Relay, subscribedPIDs) {
					var relayTx [12]byte
					_, err := rand.Read(relayTx[:])
					if err == nil {
						// The allocation may name a relay this call never bound to
						// (a 1:1 call that grew into a group call); move there first.
						boundRelays, err = e.rebindGroupRelay(ctx, ch, boundRelays, *update, inbound, unanswered)
						if err == nil && unanswered[boundRelays[0].relayName] {
							// Every relay has had its turn: start another round.
							clear(unanswered)
						}
					}
					if err == nil {
						allocateSent, err = allocateState.ApplyWithSubscriptions(
							&boundRelays[0],
							update.Relay,
							streamSsrcs,
							appDataSelfSsrc,
							subscribedPIDs,
							relayTx,
							func(packet []byte) error {
								// Group allocations are relay-specific state; they stay
								// on the primary relay, matching the pre-fanout behavior.
								_, sendErr := ch.PrimarySend(packet)
								return sendErr
							},
						)
					}
					if err != nil {
						log.Warn().Err(err).Str("call_id", callID).Msg("failed to refresh group relay allocation")
					} else if allocateSent {
						if boundRelays[0].relayName != watchedRelay || !watchedSince.IsZero() {
							watchedRelay = boundRelays[0].relayName
							watchedSince = time.Now()
						}
						log.Info().Str("call_id", callID).Str("relay_name", boundRelays[0].relayName).
							Uint32("relay_transaction_id", update.Relay.TransactionID).
							Uints32("subscribed_pids", sortedUniquePIDs(subscribedPIDs)).
							Msg("sent group relay allocation")
					}
				}
				activeParticipantIDs := audioReceivers.ActiveParticipantIDs()
				audioMixer.Retain(activeParticipantIDs)
				if shouldStartParticipantMixing(activeParticipantIDs) && !groupMixing.Load() {
					audioPlayoutMu.Lock()
					_, sink := callPlayerSink(call)
					if err := audioPlayout.Drain(sink); err != nil {
						log.Warn().Err(err).Msg("failed to drain direct audio before group playout")
					}
					groupMixing.Store(true)
					audioPlayoutMu.Unlock()
				}
			}
			if !allocateSent {
				// Once a group allocation is in place it is the only valid one,
				// also for a call that started 1:1.
				if isGroup || allocateState.HasGroup() {
					if err := allocateState.SendCurrent(func(packet []byte) error {
						_, sendErr := ch.PrimarySend(packet)
						return sendErr
					}); err != nil {
						// The relay is down; keep ticking for when it's redialed.
						log.Debug().Err(err).Str("call_id", callID).Msg("keepalive allocate failed")
					}
				} else if err := ch.ResendAllocates(); err != nil {
					// Allocates embed per-relay tokens, so each relay must be
					// refreshed with its own payload rather than a broadcast.
					log.Debug().Err(err).Str("call_id", callID).Msg("keepalive allocate failed")
				}
			}
			now := time.Now()
			_, _ = ch.Send(ping[:])
			health.pingSent(tx, now)
			if call != nil && !call.netHealthOff.Load() && !call.Reconnecting() {
				peerLoss := int(call.stats.peerLossPercent.Load())
				if change, ok := health.evaluate(now, peerLoss, !groupMode.Load()); ok {
					log.Info().Str("call_id", callID).Str("quality", change.Quality.String()).
						Bool("peer_side", change.PeerSide).Bool("sound_alert", change.SoundAlert).
						Int("ping_loss_percent", change.PingLossPercent).Dur("round_trip", change.RoundTrip).
						Int("inbound_loss_percent", change.InboundLossPercent).
						Int("peer_reported_loss_percent", change.PeerReportedLossPercent).
						Msg("network health changed")
					if fn := call.onNetworkHealthFn(); fn != nil {
						go fn(change)
					}
				}
			}
			tickCount++
			e.c.diag.Emit("stun", map[string]any{
				"event": "keepalive", "tick": tickCount,
				"tx_id_hex": hex.EncodeToString(tx[:]), "ping_hex": hex.EncodeToString(ping[:]),
			})
		}
	}()

	// Reconnect: redial the relays when they go quiet, end the call if nothing
	// comes back.
	redialScreen := stun.WasmScreenShareStream{SSRCs: screenStream.SSRCs}
	go e.superviseConnection(ctx, callID, call, watch, func(ctx context.Context) int {
		return e.redialRelays(ctx, callID, ch, rd, inbound, streamSsrcs, redialScreen)
	}, groupMode.Load)

	// Send loop: frame-paced from connect, NOT gated on the Player. WhatsApp starts media
	// on relay connection and the relay learns our SSRC from our FIRST RTP — it won't
	// bridge the peer's media until it sees our stream. So we send silence frames until the
	// Player has real audio (nextFrame() == nil means send silence).
	frameInterval := time.Duration(FrameSamples) * time.Second / SampleRate
	var audioHistory audioResendHistory
	go func() {
		silence := make([]float32, FrameSamples)
		ticker := time.NewTicker(frameInterval)
		defer ticker.Stop()
		var txCount, ticks uint64
		sendingOpus := false
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			ticks++
			frame := silence
			var opusFrame []byte
			if player, _ := callPlayerSink(call); player != nil {
				// Drained even while muted, so the source doesn't back up.
				rate, dtx := SampleRate, false
				if !groupMode.Load() {
					rate, dtx = call.AudioRate(), call.DTX()
				}
				if f, encoded := player.nextFrameOpus(rate, dtx); f != nil && !call.IsMuted() {
					frame, opusFrame = f, encoded
				}
			}
			if e.groupKeyPending(callID) {
				continue
			}
			var payload []byte
			if call.sendsStandardOpus() {
				if !groupMode.Load() && skipDTXFrame(call, opusFrame, ticks) {
					txPipe.SkipAudio()
					if call != nil {
						call.stats.dtxSkipped.Add(1)
					}
					continue
				}
				// The peer decodes this payload type as standard Opus (it is
				// outside the MLow rollout): MLow bytes would be noise to it.
				// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/e0225b3a/agent_docs/voip_audio_codecs.md
				payload = standardOpusPayload(opusFrame)
				if !sendingOpus {
					sendingOpus = true
					log.Info().Str("call_id", callID).Bool("source_encodes_opus", opusFrame != nil).
						Msg("peer decodes standard Opus; sending Opus instead of MLow")
				}
			} else {
				var err error
				if payload, err = enc.Encode(frame); err != nil {
					continue
				}
			}
			packet, err := txPipe.ProtectAudio(payload)
			if err != nil {
				continue
			}
			e.c.diag.Emit("media_out", map[string]any{
				"frame": txCount, "frame_samples": len(frame), "pcm_rms": rmsFloat32(frame),
				"payload_len": len(payload), "packet_len": len(packet),
			})
			wire := packet
			if call != nil && groupMode.Load() && time.Now().UnixMilli() < call.tellROCUntil.Load() {
				// Source of truth: WA VoIP wasm 42d4208f set_send_attr_options (func 11000): for 4000 ms after a participant's streams are set up the packets carry the ROC. A zero one says nothing new and is left out (p->disable_zero_warp_roc).
				if roc := txPipe.SendRoc(); roc != 0 {
					wire = relay.WrapWithROC(packet, roc, uint16(time.Now().UnixMilli()))
				}
			}
			if _, err := ch.Send(wire); err != nil {
				// Every relay is down; frames resume once one is redialed.
				continue
			}
			audioHistory.remember(packet)
			if call != nil {
				call.stats.framesSent.Add(1)
			}
			if txCount++; txCount == 1 {
				log.Info().Int("bytes", len(packet)).Msg("first RTP sent to relay, outbound media flowing")
				e.c.diag.Emit("meta", map[string]any{"event": "first_rtp_sent", "call_id": callID, "bytes": len(packet)})
				if isGroup {
					markReady()
				}
			}
		}
	}()

	// Receive: DataChannel → classify. RTP → unprotect → decode → sink. A non-RTP STUN
	// binding request gets a binding-success reply (ICE consent freshness, RFC 7675);
	// without it the relay drops the binding and the peer's call fails.
	// Video receive uses participant-scoped WARP pipelines keyed on each video SSRC.
	//
	// NOT VALIDATED: no live video-RTP vector; assumes video shares the audio E2E keys and
	// WARP framing, and that the relay bridges the video SSRC.
	rekeyPeer := func(answeringPeer string) error {
		return audioReceivers.RekeyFallback(answeringPeer)
	}
	e.mu.Lock()
	currentPeer := peerLID
	if m := e.calls[callID]; m != nil {
		m.rekeyPeer = rekeyPeer
		currentPeer = m.peerLID
	}
	e.mu.Unlock()
	if currentPeer != "" && currentPeer != peerLID {
		if err := rekeyPeer(currentPeer); err != nil {
			return fmt.Errorf("rekey media to answering device: %w", err)
		}
		peerLID = currentPeer
	}
	defer func() {
		e.mu.Lock()
		if m := e.calls[callID]; m != nil {
			m.rekeyPeer = nil
		}
		e.mu.Unlock()
	}()
	videoReceiveStates := make(map[*participantAudioReceiver]*videoReceiveState)
	screenReceiveStates := make(map[screenStreamKey]*videoReceiveState)
	appDataReceivers := make(map[*participantAudioReceiver]*appDataReceiver)
	lastVideoPLI := make(map[uint32]time.Time)
	// Lost audio packets, and the camera's in a 1:1 call, are asked for again
	// with a NACK, as WA's engine does (enable_hbh_nack_audio/video). Only audio an
	// OpusPacketSink plays can use a late packet; the MLow and in-loop Opus
	// decoders here cannot go back.
	// The camera's last packet and last whole frame, for WA's freeze keyframe
	// request (vid_rc.pli_freeze_timeout), in UnixNano.
	var lastCameraPacket, lastCameraFrame, cameraResumed, lastFreezePLI atomic.Int64
	var lastCameraSSRC atomic.Uint32
	audioNacks := newNackRequester(defaultAudioNackPolicy)
	relayKeys := newRelayRTCPKeys(rd.hbhKey)
	videoNacks := newNackRequester(defaultVideoNackPolicy)
	opusPassthrough := func() bool {
		if groupMixing.Load() || call == nil || !call.peerSendsOpus.Load() {
			return false
		}
		_, sink := callPlayerSink(call)
		_, ok := sink.(OpusPacketSink)
		return ok
	}
	// The same once several people are played side by side.
	participantOpusPassthrough := func() bool {
		if !groupMixing.Load() || call == nil {
			return false
		}
		_, sink := callPlayerSink(call)
		_, ok := sink.(ParticipantOpusPacketSink)
		return ok
	}
	var rosterGeneration uint64
	hasRosterGeneration := false
	var videoWirePacket, videoWireFrame, screenFrameIn uint64

	// Video send: a second WARP pipeline on our video SSRC, registered on the call so
	// Call.SendVideoFrame can push encoded H.264 to the relay. Cleared when the loop exits.
	txVideoPipe, err := NewMediaPipeline(callKey, selfLID, peerLID, videoSelfSsrc, FrameSamples, WithLogger(log))
	if err != nil {
		return err
	}
	if err = audioReceivers.attachSendPipeline(txVideoPipe); err != nil {
		return fmt.Errorf("attach video RTP sender: %w", err)
	}
	videoRtcp, err := newMediaSrtcpSender(callKey, selfLID, videoSelfSsrc, true)
	if err != nil {
		return err
	}
	if err = audioReceivers.attachSRTCPSender(videoRtcp); err != nil {
		return fmt.Errorf("attach video SRTCP sender: %w", err)
	}
	vsender := &videoSender{
		pipe: txVideoPipe, stream: rtp.NewVideoRtpStream(videoSelfSsrc, defaultVideoRtpStepSamples),
		ch: ch, ssrc: videoSelfSsrc, callID: callID, keyframeRequired: true,
		log: log, diag: e.c.diag,
	}
	if call != nil {
		vsender.requestIDR = call.requestVideoKeyframe
	}
	// Dual stream: the screen layer gets its own pipeline and SRTCP session on
	// its own SSRC, so the camera keeps streaming on the video one.
	var ssender *videoSender
	var screenRtcp *mediaSrtcpSender
	var txScreenPipe *MediaPipeline
	if screenSsrc := screenStream.SSRCs[0]; screenSsrc != 0 {
		if txScreenPipe, err = NewMediaPipeline(callKey, selfLID, peerLID, screenSsrc, FrameSamples, WithLogger(log)); err != nil {
			return err
		}
		if err = audioReceivers.attachSendPipeline(txScreenPipe); err != nil {
			return fmt.Errorf("attach screen RTP sender: %w", err)
		}
		if screenRtcp, err = newMediaSrtcpSender(callKey, selfLID, screenSsrc, true); err != nil {
			return err
		}
		if err = audioReceivers.attachSRTCPSender(screenRtcp); err != nil {
			return fmt.Errorf("attach screen SRTCP sender: %w", err)
		}
		ssender = &videoSender{
			pipe: txScreenPipe, stream: rtp.NewVideoRtpStream(screenSsrc, defaultVideoRtpStepSamples),
			ch: ch, ssrc: screenSsrc, callID: callID, keyframeRequired: true,
			log: log, diag: e.c.diag,
		}
		if call != nil {
			ssender.requestIDR = call.requestScreenKeyframe
		}
	}
	txAppDataPipe, err := NewMediaPipeline(callKey, selfLID, peerLID, appDataSelfSsrc, FrameSamples, WithLogger(log))
	if err != nil {
		return err
	}
	if err = audioReceivers.attachSendPipeline(txAppDataPipe); err != nil {
		return fmt.Errorf("attach app-data RTP sender: %w", err)
	}
	appSender := newAppDataSender(txAppDataPipe, appDataSelfSsrc, func(packet []byte) (int, error) {
		if header, ok := rtp.ParseRtpHeader(packet); ok {
			e.c.diag.Emit("app_data", map[string]any{
				"event": "out", "ssrc": header.Ssrc, "seq": header.SequenceNumber,
				"ts": header.Timestamp, "pt": header.PayloadType, "bytes": len(packet),
			})
		}
		return ch.Send(packet)
	})
	e.mu.Lock()
	if m := e.calls[callID]; m != nil {
		vsender.active = m.localVideo
		vsender.sendGated = m.videoGate
		m.videoTx = vsender
		m.appDataTx = appSender
		if ssender != nil {
			// A share started before media came up goes out from the first frame.
			if m.screenVersion >= 3 {
				ssender.enable(false)
			}
			m.screenTx = ssender
		}
	}
	e.mu.Unlock()
	defer func() {
		appSender.close()
		vsender.mu.Lock()
		vsender.ch = nil
		vsender.mu.Unlock()
		if ssender != nil {
			ssender.mu.Lock()
			ssender.ch = nil
			ssender.mu.Unlock()
		}
		e.mu.Lock()
		if m := e.calls[callID]; m != nil {
			m.videoTx = nil
			m.appDataTx = nil
			m.screenTx = nil
		}
		e.mu.Unlock()
	}()

	var audioReception rtp.RtcpReceptionStatsSet
	var videoReception rtp.RtcpReceptionStatsSet
	if groupMode.Load() {
		e.mu.Lock()
		current := e.calls[callID]
		var update *groupCallUpdate
		if current != nil && current.groupUpdate != nil {
			cloned := cloneGroupCallUpdate(*current.groupUpdate)
			update = &cloned
		}
		e.mu.Unlock()
		if update == nil || update.Relay == nil {
			return fmt.Errorf("meowcaller: group media started without an authoritative relay snapshot")
		}
		var relayTx [12]byte
		if _, err := rand.Read(relayTx[:]); err != nil {
			return fmt.Errorf("generate group relay transaction ID: %w", err)
		}
		_, err = allocateState.ApplyWithSubscriptions(
			getMediaRelayEndpoint(rd, inbound),
			update.Relay,
			streamSsrcs,
			appDataSelfSsrc,
			connectedRemoteParticipantPIDs(*update, audioReceivers.selfID),
			relayTx,
			func(packet []byte) error {
				_, sendErr := ch.Send(packet)
				return sendErr
			},
		)
		if err != nil {
			return fmt.Errorf("send initial group relay allocation: %w", err)
		}
		audioReception.Retain(audioReceivers.ActiveAudioSSRCs())
		videoReception.Retain(audioReceivers.ActiveVideoSSRCs())
		activeParticipantIDs := audioReceivers.ActiveParticipantIDs()
		audioMixer.Retain(activeParticipantIDs)
		groupMixing.Store(shouldStartParticipantMixing(activeParticipantIDs))
	}

	// WhatsApp associates the RTP streams with an SRTCP session. Periodic compound
	// SR+SDES packets are required for the caller's video to start flowing to the
	// answerer, and give the peer a target for PLI/FIR recovery feedback.
	var nacksSent uint64
	sendNACK := func(sender *mediaSrtcpSender, ssrc uint32, seqs []uint16, video bool) {
		// Hop by hop to the relay, which resends from its own cache, as WA
		// sends its NACKs (enable_hbh_nack_audio/video). A 1:1 peer is asked
		// end to end too: that is what got packets back in live calls, and a
		// second copy is dropped as a duplicate.
		packet, hop := relayKeys.protectNACK(ssrc, seqs)
		var err error
		if hop {
			_, err = ch.Send(packet)
		}
		if err == nil && (!hop || !groupMode.Load()) {
			if packet, err = sender.genericNACK(ssrc, seqs); err == nil {
				_, err = ch.Send(packet)
			}
		}
		if err != nil {
			log.Debug().Err(err).Uint32("ssrc", ssrc).Bool("video", video).Msg("failed to send a NACK")
			return
		}
		if video {
			call.stats.videoNacked.Add(uint32(len(seqs)))
		} else {
			call.stats.audioNacked.Add(uint32(len(seqs)))
		}
		if nacksSent++; nacksSent == 1 || nacksSent%200 == 0 {
			log.Debug().Uint32("ssrc", ssrc).Int("seqs", len(seqs)).Bool("video", video).Bool("to_relay", hop).Uint64("sent", nacksSent).Msg("asked for lost packets again")
		}
	}
	go func() {
		ticker := time.NewTicker(nackTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				if call == nil {
					continue
				}
				audioNacks.setLimits(int(call.audioNackMaxSeqs.Load()), time.Duration(call.audioNackMaxAgeMs.Load())*time.Millisecond)
				// Source of truth: WA VoIP wasm 42d4208f generate_aud_nacks (func 5823): one per participant's audio stream, in group calls too.
				if !call.audioNackOff.Load() && (opusPassthrough() || participantOpusPassthrough()) {
					for ssrc, seqs := range audioNacks.due(now) {
						sendNACK(audioRtcp, ssrc, seqs, false)
					}
				}
				if !call.videoNackOff.Load() {
					for ssrc, seqs := range videoNacks.due(now) {
						sendNACK(videoRtcp, ssrc, seqs, true)
					}
				}
				if groupMode.Load() {
					continue
				}
				if videoFrozen(now.UnixNano(), lastCameraPacket.Load(), lastCameraFrame.Load(), cameraResumed.Load(),
					lastFreezePLI.Load(), call.pliFreezeTimeout()) {
					lastFreezePLI.Store(now.UnixNano())
					ssrc := lastCameraSSRC.Load()
					packet, err := videoRtcp.pictureLossIndication(ssrc)
					if err == nil {
						_, err = ch.Send(packet)
					}
					if err != nil {
						log.Debug().Err(err).Uint32("ssrc", ssrc).Msg("failed to ask for a keyframe after a video freeze")
					} else {
						log.Debug().Uint32("ssrc", ssrc).Msg("peer video froze; asked for a keyframe")
					}
				}
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(1500 * time.Millisecond)
		defer ticker.Stop()
		var sent uint64
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				nowMs := uint64(now.UnixMilli())
				e.mu.Lock()
				current := e.calls[callID]
				if current != nil && current.group {
					groupMode.Store(true)
				}
				e.mu.Unlock()
				if groupMode.Load() {
					audioReception.Retain(audioReceivers.ActiveAudioSSRCs())
					videoReception.Retain(audioReceivers.ActiveVideoSSRCs())
				}
				audioReports := audioReception.Reports(nowMs)
				if len(audioReports) > 0 && !groupMode.Load() {
					health.observeInbound(audioReports[0].FractionLost)
				}
				_, err := sendMediaSrtcpReceptionReports(
					audioRtcp,
					txPipe.SenderStats(),
					nowMs,
					audioReports,
					groupMode.Load() && audioReceivers.HasCommittedGroupUpdate(),
					func(packet []byte) error {
						_, sendErr := ch.Send(packet)
						return sendErr
					},
				)
				if err != nil {
					return
				}
				videoStats := txVideoPipe.SenderStats()
				if videoStats.PacketsSent > 0 {
					videoReports := videoReception.Reports(nowMs)
					_, err = sendMediaSrtcpReceptionReports(
						videoRtcp,
						videoStats,
						nowMs,
						videoReports,
						groupMode.Load() && audioReceivers.HasCommittedGroupUpdate(),
						func(packet []byte) error {
							_, sendErr := ch.Send(packet)
							return sendErr
						},
					)
					if err != nil {
						return
					}
				}
				if txScreenPipe != nil {
					if screenStats := txScreenPipe.SenderStats(); screenStats.PacketsSent > 0 {
						_, err = sendMediaSrtcpReceptionReports(
							screenRtcp,
							screenStats,
							nowMs,
							nil,
							groupMode.Load() && audioReceivers.HasCommittedGroupUpdate(),
							func(packet []byte) error {
								_, sendErr := ch.Send(packet)
								return sendErr
							},
						)
						if err != nil {
							return
						}
					}
				}
				sent++
				if sent == 1 {
					log.Info().Msg("started periodic SRTCP sender reports")
				}
				e.c.diag.Emit("rtcp", map[string]any{
					"event": "sender_reports", "tick": sent,
					"audio_packets": txPipe.SenderStats().PacketsSent,
					"video_packets": videoStats.PacketsSent,
				})
			}
		}
	}()

	buf := make([]byte, 1500)
	rtpDedup := newRtpReplayFilter()
	var rtpIn, rtpSeen, unprotectFail, rtpInspect, vidIn, appDataIn, appDataUnprotectFail, videoUnprotectFail, videoFrameIn, videoSinkMissing, rtcpIn, rtcpAuthFail, groupForwardingInvalid, stunInspect, otherInspect, allocateErrors uint64
	allocateAnswered := false
	// The relay's own RTCP (keyframe requests, NACKs and REMB for our uplink)
	// is protected under keys from <hbh_key>, not the call key; which of WA's
	// two keyings it uses is learnt from its first packet, and a new key
	// mid-call replaces them.
	var relayRTCPIn uint64
	var lastHBHCheck time.Time
	log.Info().Int("hbh_key_bytes", len(rd.hbhKey)).Int("keyings", relayKeys.keyings()).Msg("relay hop-by-hop RTCP keys")
	unprotectRelayRTCP := func(senderSsrc uint32, pkt []byte) ([]byte, uint32, string, bool) {
		plain, index, name, ok, learnt := relayKeys.unprotect(senderSsrc, pkt)
		if learnt {
			log.Info().Str("keying", name).Uint32("ssrc", senderSsrc).Msg("relay hop-by-hop RTCP authenticated")
		}
		return plain, index, name, ok
	}
	mediaStart := time.Now()
	monoMs := func() uint64 { return uint64(time.Since(mediaStart).Milliseconds()) }
	audioLatest := make(map[uint32]uint32)
	lateAudio := newLateAudioFilter()
	// Whose stream each SSRC was when we last looked. Someone who leaves and
	// comes back keeps the SSRC but starts its numbers over, so what we
	// remember of the old stream has to go or their first packets are taken
	// for late ones.
	streamOwners := make(map[uint32]*participantAudioReceiver)
	forgetStream := func(ssrc uint32) {
		rtpDedup.forget(ssrc)
		lateAudio.forget(ssrc)
		audioNacks.forget(ssrc)
		videoNacks.forget(ssrc)
		audioReception.Forget(ssrc)
		videoReception.Forget(ssrc)
		delete(audioLatest, ssrc)
	}
	var lateAudioDropped uint64

	// playDecodedAudio takes one decoded audio packet, from its own RTP packet or carried inside
	// a video one, into the call's counters and its playout.
	playDecodedAudio := func(vh rtp.RtpHeader, audio decodedParticipantAudio) {
		if latest, seen := audioLatest[audio.SSRC]; !seen || int32(vh.Timestamp-latest) > 0 {
			audioLatest[audio.SSRC] = vh.Timestamp
		}
		if call != nil {
			call.stats.rtpReceived.Add(1)
			call.stats.framesConcealed.Add(audio.Report.Concealed)
			call.stats.offPointDropped.Add(audio.Report.OffPoint)
			call.stats.inactiveOrSID.Add(audio.Report.InactiveOrSID)
			if audio.StandardOpus {
				call.stats.standardOpus.Add(1)
			}
			// In a group call too: everyone shares one payload type, so a
			// participant sending standard Opus decodes it as standard Opus.
			if audio.StandardOpusSettled && !call.peerSendsOpus.Load() {
				call.peerSendsOpus.Store(true)
				if groupMode.Load() {
					log.Info().Str("call_id", callID).Msg("a participant sends standard Opus; sending Opus to the group")
				}
			}
			// A SID is the peer TELLING us it is silent, and the decoder
			// handled it: a muted peer is a healthy stream. Counted as
			// production so the silence alarm does not fire through a long
			// mute - the failures the alarm exists for report off-point or
			// concealment, never this.
			// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/e0225b3a/wacore/src/voip/engine.rs#L3087-L3124
			if audio.Report.Decoded > 0 {
				call.stats.framesDecoded.Add(1)
			}
			if audio.Report.Decoded > 0 || audio.Report.InactiveOrSID > 0 {
				call.health.onAudioProduced()
			}
		}
		audioReception.Observe(audio.SSRC, vh.SequenceNumber, audio.Timestamp, uint64(time.Now().UnixMilli()), SampleRate)
		e.c.diag.Emit("rtp", map[string]any{
			"event": "in", "ssrc": audio.SSRC, "seq": vh.SequenceNumber,
			"ts": audio.Timestamp, "pt": vh.PayloadType, "marker": vh.Marker,
			"participant_id": audio.ParticipantID, "pid": audio.PID, "has_pid": audio.HasPID,
		})
		e.c.diag.Emit("srtp", map[string]any{
			"event": "frame_authenticated", "ssrc": audio.SSRC, "seq": vh.SequenceNumber,
			"participant_id": audio.ParticipantID, "pid": audio.PID, "has_pid": audio.HasPID,
		})
		e.c.diag.Emit("media_in", map[string]any{
			"seq": vh.SequenceNumber, "samples": len(audio.PCM),
			"pcm_rms": rmsFloat32(audio.PCM), "participant_id": audio.ParticipantID,
		})
		mixedMode := groupMixing.Load()
		playoutLocked := false
		if !mixedMode {
			audioPlayoutMu.Lock()
			playoutLocked = true
			mixedMode = groupMixing.Load()
		}
		if mixedMode {
			_, sink := callPlayerSink(call)
			if err := playParticipantAudio(sink, audioMixer, audio); err != nil {
				log.Warn().Err(err).Msg("failed to hand a participant's Opus packet to the sink")
			}
		} else {
			_, sink := callPlayerSink(call)
			if opusSink, ok := sink.(OpusPacketSink); ok && audio.Packet != nil {
				// The sink decodes and conceals at playout time itself; the
				// PCM decoded here only kept the call's stats and health.
				if err := opusSink.WriteOpusPacket(audio.SSRC, audio.Sequence, audio.PacketTimestamp, audio.Packet); err != nil {
					log.Warn().Err(err).Msg("failed to hand a WhatsApp Opus packet to the sink")
				}
			} else {
				playoutStarted, playoutErr := audioPlayout.Push(audio.Timestamp, audio.PCM, sink)
				if playoutErr != nil {
					log.Warn().Err(playoutErr).Msg("failed to write timestamp-aligned WhatsApp audio")
				}
				if playoutStarted {
					log.Info().Int("prefill_ms", audioPlayoutPrefillSamples*1000/SampleRate).Msg("started timestamp-aligned inbound audio playout")
				}
			}
		}
		if playoutLocked {
			audioPlayoutMu.Unlock()
		}
		if rtpIn++; rtpIn == 1 {
			log.Info().Msg("first RTP decoded from relay, inbound audio flowing")
			e.c.diag.Emit("meta", map[string]any{"event": "first_rtp_in", "call_id": callID})
			markReady()
		}
	}

	// deliverCarriedAudio plays the audio packet a video or repair packet carried. The packet
	// that carried it authenticated, and a copy that already arrived another way is not played twice.
	deliverCarriedAudio := func(packet []byte) {
		if packet == nil {
			return
		}
		header, ok := rtp.ParseRtpHeader(packet)
		if !ok || rtpDedup.Duplicate(header.Ssrc, header.SequenceNumber) {
			return
		}
		audio, ok := audioReceivers.DecodeCarriedAudio(packet)
		if !ok {
			return
		}
		audioNacks.received(header.Ssrc, header.SequenceNumber, time.Now())
		if call != nil {
			call.health.onRTP(time.Now())
			call.stats.carriedAudio.Add(1)
		}
		playDecodedAudio(header, audio)
	}

	// deliverRecoveredAudio plays audio that rode a video packet only rebuilt now, unless the
	// stream has moved past it: the decoder and playout cannot take a packet older than one
	// already played.
	deliverRecoveredAudio := func(packet []byte) {
		header, ok := rtp.ParseRtpHeader(packet)
		if !ok {
			return
		}
		if latest, seen := audioLatest[header.Ssrc]; seen && int32(header.Timestamp-latest) <= 0 {
			return
		}
		deliverCarriedAudio(packet)
	}

	// playRecoveredAudio plays the audio of rebuilt packets, oldest first, with the audio of the
	// packet that just arrived in its place among them.
	playRecoveredAudio := func(recovered [][]byte, carried []byte) {
		for _, audio := range recovered {
			if carried != nil {
				current, currentOK := rtp.ParseRtpHeader(carried)
				rebuilt, rebuiltOK := rtp.ParseRtpHeader(audio)
				if currentOK && rebuiltOK && current.Ssrc == rebuilt.Ssrc && int32(current.Timestamp-rebuilt.Timestamp) <= 0 {
					deliverCarriedAudio(carried)
					carried = nil
				}
			}
			deliverRecoveredAudio(audio)
		}
		deliverCarriedAudio(carried)
	}

	// pushVideoPayload feeds one in-order video payload to its stream's assembler and delivers
	// the access unit it completes.
	pushVideoPayload := func(media unprotectedParticipantMedia, vh rtp.RtpHeader, videoState *videoReceiveState, payload []byte) {
		frame, complete, recoveryNeeded := videoState.assembler.Push(
			vh.SequenceNumber,
			vh.Marker,
			payload,
		)
		if call.takePeerKeyframeRequest(vh.Ssrc) {
			recoveryNeeded = true
		}
		if recoveryNeeded && shouldSendVideoPLI(lastVideoPLI, vh.Ssrc, time.Now()) {
			packet, feedbackErr := videoRtcp.pictureLossIndication(vh.Ssrc)
			if feedbackErr == nil {
				_, feedbackErr = ch.Send(packet)
			}
			if feedbackErr != nil {
				log.Warn().Err(feedbackErr).Uint32("ssrc", vh.Ssrc).Msg("failed to request video keyframe after RTP loss")
			}
		}
		if complete {
			if videoWireFrame < videoWireFrameLimit {
				e.c.diag.Emit("video_wire", map[string]any{
					"event": "access_unit", "direction": "in", "call_id": callID,
					"frame": videoWireFrame, "ssrc": vh.Ssrc, "rtp_ts": vh.Timestamp,
					"idr": rtp.AUHasIDR(frame), "bytes": len(frame),
				})
			}
			videoWireFrame++
			e.c.diag.Emit("video", map[string]any{"event": "frame", "ssrc": vh.Ssrc, "bytes": len(frame), "screen_share": media.ScreenShare})
			if media.ScreenShare {
				// A dual-stream screen share is not the camera: it goes only to the
				// screen-share callback, never to the camera video sink.
				delivered := call != nil && call.dispatchParticipantScreenFrame(ParticipantVideoFrame{
					ParticipantID: media.ParticipantID,
					Sender:        media.UserJID,
					Device:        media.DeviceJID,
					PID:           media.PID,
					HasPID:        media.HasPID,
					SSRC:          vh.Ssrc,
					Orientation:   videoState.orientation,
					AccessUnit:    frame,
					RTPTimestamp:  vh.Timestamp,
					ScreenShare:   true,
				})
				if screenFrameIn++; screenFrameIn == 1 {
					log.Info().Uint32("ssrc", vh.Ssrc).Bool("delivered", delivered).Msg("first dual-stream screen-share frame received (NOT VALIDATED)")
					e.c.diag.Emit("meta", map[string]any{"event": "first_screen_share_frame_in", "call_id": callID, "ssrc": vh.Ssrc})
				}
				return
			}
			lastCameraFrame.Store(time.Now().UnixNano())
			deliveredParticipantFrame := false
			if call != nil {
				deliveredParticipantFrame = call.dispatchParticipantVideoFrame(ParticipantVideoFrame{
					ParticipantID: media.ParticipantID,
					Sender:        media.UserJID,
					Device:        media.DeviceJID,
					PID:           media.PID,
					HasPID:        media.HasPID,
					SSRC:          vh.Ssrc,
					Orientation:   videoState.orientation,
					AccessUnit:    frame,
					RTPTimestamp:  vh.Timestamp,
				})
			}
			if sink := callVideoSink(call); sink != nil {
				if err := sink.WriteVideo(frame); err != nil {
					log.Warn().Err(err).Uint32("ssrc", vh.Ssrc).Int("bytes", len(frame)).Msg("failed to write WhatsApp video frame to sink")
				} else {
					if videoFrameIn == 0 {
						log.Info().Uint32("ssrc", vh.Ssrc).Int("bytes", len(frame)).Msg("first WhatsApp video frame written to sink")
					}
					videoFrameIn++
				}
			} else if !deliveredParticipantFrame {
				if videoSinkMissing == 0 {
					log.Warn().Uint32("ssrc", vh.Ssrc).Int("bytes", len(frame)).Msg("WhatsApp video frame arrived with no sink attached")
				}
				videoSinkMissing++
			}
		}
		if vidIn++; vidIn == 1 {
			log.Info().Uint32("ssrc", vh.Ssrc).Msg("first video RTP demuxed from relay (NOT VALIDATED)")
			e.c.diag.Emit("meta", map[string]any{"event": "first_video_rtp_in", "call_id": callID, "ssrc": vh.Ssrc})
		}
	}

	// releaseVideo takes the camera packets the hold let go, in order, and the audio carried by
	// the packet that caused it. A rebuilt packet's own audio was never played; it is played here.
	releaseVideo := func(state *videoReceiveState, released []rtp.ReleasedPacket, carried []byte) {
		var recovered [][]byte
		for _, packet := range released {
			header, headerOK := rtp.ParseRtpHeader(packet.Packet)
			headerLen, lenOK := rtp.RtpHeaderByteLength(packet.Packet)
			if !headerOK || !lenOK || state == nil {
				continue
			}
			mediaPayload, audio := rtp.SplitAudioPiggyback(packet.Packet, packet.Packet[headerLen:])
			if packet.Rebuilt && audio != nil {
				recovered = append(recovered, audio)
			}
			pushVideoPayload(state.lastMedia, header, state, mediaPayload)
		}
		if state != nil && call != nil {
			call.stats.foldVideoFec(state.fec.TakeStats())
		}
		playRecoveredAudio(recovered, carried)
	}

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, err := ch.Recv(buf)
		if err != nil {
			return fmt.Errorf("relay recv: %w", err)
		}
		// Held camera packets whose gap nobody filled in time go on without waiting for the
		// next camera packet, which a paused peer may not send.
		for _, state := range videoReceiveStates {
			if deadline, held := state.fec.Deadline(); held && monoMs() >= deadline {
				releaseVideo(state, state.fec.Poll(monoMs()), nil)
			}
		}
		currentRosterGeneration, activeReceivers := audioReceivers.ActiveReceiverSnapshot()
		if !hasRosterGeneration || currentRosterGeneration != rosterGeneration {
			for receiver, state := range videoReceiveStates {
				if _, active := activeReceivers[receiver]; active {
					continue
				}
				state.assembler = rtp.H264AccessUnitAssembler{}
				delete(lastVideoPLI, receiver.videoSSRC)
				delete(videoReceiveStates, receiver)
			}
			for key, state := range screenReceiveStates {
				if _, active := activeReceivers[key.receiver]; active {
					continue
				}
				state.assembler = rtp.H264AccessUnitAssembler{}
				delete(lastVideoPLI, key.ssrc)
				delete(screenReceiveStates, key)
			}
			for receiver := range appDataReceivers {
				if _, active := activeReceivers[receiver]; !active {
					delete(appDataReceivers, receiver)
				}
			}
			for receiver := range activeReceivers {
				for _, ssrc := range receiver.allSSRCs() {
					if owner := streamOwners[ssrc]; owner != nil && owner != receiver {
						forgetStream(ssrc)
						log.Info().Str("call_id", callID).Uint32("ssrc", ssrc).Msg("participant is back; starting its stream over")
					}
					streamOwners[ssrc] = receiver
				}
			}
			rosterGeneration = currentRosterGeneration
			hasRosterGeneration = true
		}
		relayRx.Add(1)
		watch.onRelayPacket(time.Now())
		if now := time.Now(); now.Sub(lastHBHCheck) >= hbhKeyCheckInterval {
			lastHBHCheck = now
			if relayKeys.update(e.currentHBHKey(callID)) {
				log.Info().Int("keyings", relayKeys.keyings()).Msg("relay sent a new hop-by-hop key; relay RTCP keys rebuilt")
			}
		}
		rawPkt := buf[:n]
		pkt, groupWrapped, groupValid := relay.UnwrapGroupForwardingPacket(rawPkt)
		if !groupValid {
			if groupForwardingInvalid++; groupForwardingInvalid == 1 {
				log.Warn().Int("packet_bytes", n).Msg("invalid group-forwarding relay packet")
			}
			continue
		}
		packetKind := relay.ClassifyRelayPacket(pkt)
		isRTP := packetKind == relay.RelayPacketRtp
		if isRTP {
			watch.onPeerMedia(time.Now())
		}
		e.c.diag.Emit("relay", map[string]any{
			"event": "packet_in", "bytes": n, "is_rtp": isRTP,
			"group_wrapped": groupWrapped, "group_header_bytes": n - len(pkt),
		})
		switch packetKind {
		case relay.RelayPacketRtcp:
			senderSsrc, ok := rtp.ParseRtcpSenderSsrc(pkt)
			if !ok {
				continue
			}
			plain, index, ok := audioReceivers.UnprotectSRTCP(senderSsrc, pkt)
			relayKeying := ""
			if !ok {
				plain, index, relayKeying, ok = unprotectRelayRTCP(senderSsrc, pkt)
			}
			if !ok {
				if call != nil {
					call.stats.relayRTCPRejected.Add(1)
				}
				if rtcpAuthFail++; rtcpAuthFail == 1 {
					log.Warn().Uint32("ssrc", senderSsrc).Msg("peer SRTCP failed authentication")
				}
				e.c.diag.Emit("rtcp", map[string]any{
					"event": "auth_failed", "ssrc": senderSsrc, "bytes": n,
				})
				continue
			}
			feedback := rtp.ParseRtcpFeedback(plain)
			if relayKeying != "" {
				if call != nil {
					call.stats.relayRTCPReceived.Add(1)
				}
				if relayRTCPIn++; relayRTCPIn <= 20 || relayRTCPIn%200 == 0 {
					log.Info().Uint64("count", relayRTCPIn).Uint32("ssrc", senderSsrc).Str("keying", relayKeying).
						Strs("types", feedback.Types).Int("plain_bytes", len(plain)).Str("plain_hex", hex.EncodeToString(plain)).
						Msg("relay RTCP")
				}
			} else if rtcpIn++; rtcpIn == 1 {
				log.Info().Uint32("ssrc", senderSsrc).Uint32("index", index).Msg("first authenticated peer SRTCP received")
			}
			keyframe := rtp.RtcpRequestsKeyframe(plain, videoSelfSsrc)
			if keyframe {
				vsender.peerRequestedKeyframe()
				log.Debug().Uint32("video_ssrc", videoSelfSsrc).Bool("from_relay", relayKeying != "").Msg("peer requested a video keyframe")
			}
			if ssender != nil && rtp.RtcpRequestsKeyframe(plain, ssender.ssrc) {
				ssender.peerRequestedKeyframe()
				log.Debug().Uint32("screen_ssrc", ssender.ssrc).Bool("from_relay", relayKeying != "").Msg("peer requested a screen keyframe")
			}
			if seqs := feedback.Nacked[ssrc]; len(seqs) > 0 {
				n := audioHistory.resend(seqs, int(call.maxAudioResends()), ch.Send)
				if call != nil {
					call.stats.audioResent.Add(uint32(n))
				}
				log.Trace().Int("nacked", len(seqs)).Int("resent", n).Bool("from_relay", relayKeying != "").Msg("audio NACK answered")
			}
			resent := 0
			if seqs := feedback.Nacked[videoSelfSsrc]; len(seqs) > 0 {
				resent += vsender.resend(seqs)
			}
			if ssender != nil {
				if seqs := feedback.Nacked[ssender.ssrc]; len(seqs) > 0 {
					resent += ssender.resend(seqs)
				}
			}
			if call != nil {
				call.stats.videoResent.Add(uint32(resent))
				if feedback.RembBps > 0 {
					call.stats.relayBitrateBps.Store(feedback.RembBps)
				}
				reported, now := false, time.Now()
				if fraction, ok := rtp.ParseReceptionFractionLost(plain, ssrc); ok {
					call.stats.observePeerLoss(fraction)
					reported = true
				}
				if fraction, ok := rtp.ParseReceptionFractionLost(plain, videoSelfSsrc); ok {
					call.stats.observePeerVideoLoss(fraction)
					reported = true
				}
				if reported {
					roundTrip, ok := rtp.ParseReceptionRoundTrip(plain, ssrc, uint64(now.UnixMilli()))
					if !ok {
						roundTrip, _ = rtp.ParseReceptionRoundTrip(plain, videoSelfSsrc, uint64(now.UnixMilli()))
					}
					call.stats.observePeerReport(now, roundTrip)
				}
			}
			if reportSsrc, ntpSeconds, ntpFraction, ok := rtp.ParseSenderReportTiming(plain); ok {
				nowMs := uint64(time.Now().UnixMilli())
				audioReception.ObserveSenderReport(reportSsrc, ntpSeconds, ntpFraction, nowMs)
				videoReception.ObserveSenderReport(reportSsrc, ntpSeconds, ntpFraction, nowMs)
			}
			e.c.diag.Emit("rtcp", map[string]any{
				"event": "in", "ssrc": senderSsrc, "index": index,
				"plain_bytes": len(plain), "requests_keyframe": keyframe,
			})
			continue
		case relay.RelayPacketStun:
			mt, isStun := stun.StunMessageType(pkt)
			if n != 20 && n != 68 && stunInspect < 20 {
				stunInspect++
				log.Debug().Int("packet_bytes", n).Bool("group_wrapped", groupWrapped).
					Bool("is_stun", isStun).Uint16("stun_type", mt).
					Msg("relay STUN-classified packet")
			}
			if isStun && mt == stun.MsgWhatsappPong {
				health.pong(pkt, time.Now())
			}
			if isStun && mt == stun.MsgAllocateError && allocateErrors < 5 {
				allocateErrors++
				// The relay refused our allocation (452 is a relayed-address
				// mismatch, 456 an invalid attribute, 401/431 bad credentials):
				// say so, some or all participants can't hear us.
				code, _ := stun.ParseStunErrorCode(pkt)
				log.Warn().Str("call_id", callID).Uint16("error_code", code).
					Str("reason", stun.ParseStunErrorReason(pkt)).Int("packet_bytes", n).
					Msg("relay refused our allocation")
				e.c.diag.Emit("stun", map[string]any{"event": "allocate_error", "error_code": code})
			} else if isStun && mt == stun.MsgAllocateSuccess && !allocateAnswered {
				allocateAnswered = true
				log.Info().Str("call_id", callID).Msg("relay accepted our allocation")
				e.c.diag.Emit("stun", map[string]any{"event": "allocate_success"})
			}
			if isStun && mt == stun.MsgBindingRequest {
				resp, answered, err := allocateState.SendBindingSuccess(pkt, func(packet []byte) error {
					_, sendErr := ch.Send(packet)
					return sendErr
				})
				if err != nil {
					log.Debug().Err(err).Msg("relay send binding-success failed")
					continue
				}
				log.Debug().Bool("answered", answered).Int("response_bytes", len(resp)).
					Msg("relay STUN binding request")
				if answered {
					e.c.diag.Emit("stun", map[string]any{
						"event": "binding_request_answered", "response_bytes": len(resp),
					})
				}
			}
			continue
		case relay.RelayPacketOther:
			if otherInspect < 20 && len(pkt) > 0 {
				otherInspect++
				log.Debug().Int("packet_bytes", n).Bool("group_wrapped", groupWrapped).
					Uint8("first_byte", pkt[0]).Msg("relay packet of unknown kind")
			}
			continue
		}
		if rtpSeen++; rtpSeen == 1 {
			log.Info().Int("bytes", n).Msg("first RTP-classified packet from relay, relay is bridging the peer's media")
		}
		vh, vok := rtp.ParseRtpHeader(pkt)
		if vok {
			if rtpInspect < 20 || vh.PayloadType == rtp.RtpPayloadTypeH264 || vh.PayloadType == rtp.RtpPayloadTypeAppData {
				log.Debug().
					Uint8("payload_type", vh.PayloadType).
					Uint32("ssrc", vh.Ssrc).
					Uint16("seq", vh.SequenceNumber).
					Uint32("timestamp", vh.Timestamp).
					Bool("marker", vh.Marker).
					Int("bytes", n).
					Msg("relay RTP packet summary")
			}
			rtpInspect++
		}
		if !vok {
			continue
		}
		// With bind-to-all, the same packet can arrive once per relay. A
		// duplicate reaching the playout buffer reads as a zero timestamp delta
		// and resets it, so drop replays before any processing.
		if rtpDedup.Duplicate(vh.Ssrc, vh.SequenceNumber) {
			continue
		}
		kind := classifyMediaPayload(vh)
		if kind == mediaPayloadAppData {
			media, ok := audioReceivers.UnprotectAppData(pkt)
			if !ok {
				if appDataUnprotectFail++; appDataUnprotectFail == 1 {
					log.Warn().Uint32("ssrc", vh.Ssrc).Uint16("seq", vh.SequenceNumber).Msg("app-data RTP arrived but failed to unprotect")
				}
				e.c.diag.Emit("app_data", map[string]any{"event": "unprotect_failed", "ssrc": vh.Ssrc, "seq": vh.SequenceNumber})
				continue
			}
			receiver := appDataReceivers[media.receiver]
			if receiver == nil {
				receiver = &appDataReceiver{}
				appDataReceivers[media.receiver] = receiver
			}
			handled, err := handleGroupAppDataReaction(call, receiver, media)
			if err != nil {
				log.Warn().Err(err).Uint32("ssrc", media.Header.Ssrc).Uint16("seq", media.Header.SequenceNumber).Msg("invalid RTC app-data payload")
				e.c.diag.Emit("app_data", map[string]any{
					"event": "decode_failed", "ssrc": media.Header.Ssrc, "seq": media.Header.SequenceNumber,
					"error": err.Error(),
				})
				continue
			}
			e.c.diag.Emit("app_data", map[string]any{
				"event": "in", "ssrc": media.Header.Ssrc, "seq": media.Header.SequenceNumber,
				"ts": media.Header.Timestamp, "handled": handled,
				"participant_id": media.ParticipantID,
			})
			if handled {
				if appDataIn++; appDataIn == 1 {
					log.Info().Uint32("ssrc", media.Header.Ssrc).Msg("first RTC call reaction received")
				}
			}
			continue
		}
		// The peer's video repair stream: a lost camera packet is rebuilt from it. Its packets also
		// carry audio, as video packets do.
		if kind == mediaPayloadVideoFEC {
			media, ok := audioReceivers.UnprotectAuxiliary(pkt)
			if !ok {
				continue
			}
			repair, carried := rtp.SplitAudioPiggyback(pkt, media.Payload)
			state := videoReceiveStates[media.receiver]
			var released []rtp.ReleasedPacket
			if state != nil && state.ssrc != 0 && !groupMode.Load() {
				released = state.fec.Repair(monoMs(), state.ssrc, repair)
			}
			releaseVideo(state, released, carried)
			continue
		}
		// Demux H.264 (PT 97) to video and emit Annex-B access units on the marker bit.
		// Source of truth: https://github.com/JotaDev66/WaCalls/blob/2d6a1f666426049a89ef9541414e771acdcf8a16/internal/voip/call/callmanager_video.go#L86-L126
		if kind == mediaPayloadVideo {
			media, vunok := audioReceivers.UnprotectVideo(pkt)
			if !vunok {
				if videoUnprotectFail++; videoUnprotectFail == 1 {
					log.Warn().
						Uint32("ssrc", vh.Ssrc).
						Uint16("seq", vh.SequenceNumber).
						Msg("video RTP arrived but failed to unprotect")
				}
				e.c.diag.Emit("video", map[string]any{"event": "unprotect_failed", "ssrc": vh.Ssrc, "seq": vh.SequenceNumber})
				continue
			}
			vh = media.Header
			var videoState *videoReceiveState
			if media.ScreenShare {
				key := screenStreamKey{receiver: media.receiver, ssrc: vh.Ssrc}
				videoState = screenReceiveStates[key]
				if videoState == nil {
					videoState = &videoReceiveState{orientation: -1}
					screenReceiveStates[key] = videoState
				}
			} else {
				videoState = videoReceiveStates[media.receiver]
				if videoState == nil {
					videoState = &videoReceiveState{orientation: -1}
					videoReceiveStates[media.receiver] = videoState
				}
				videoReception.Observe(vh.Ssrc, vh.SequenceNumber, vh.Timestamp, uint64(time.Now().UnixMilli()), 90000)
			}
			if vh.VideoExtension != nil {
				orientation := vh.VideoExtension.DisplayOrientation()
				if orientation != videoState.orientation {
					videoState.orientation = orientation
					// The screen's orientation travels on its frames only; the call's
					// video sink renders the camera.
					if sink, ok := callVideoSink(call).(VideoOrientationSink); ok && !media.ScreenShare {
						sink.SetOrientation(orientation)
					}
					log.Debug().
						Int("orientation", orientation).
						Uint8("media_frame_info", vh.VideoExtension.MediaFrameInfo).
						Msg("updated peer video orientation from RTP")
					e.c.diag.Emit("video", map[string]any{
						"event": "orientation", "orientation": orientation,
						"media_frame_info": vh.VideoExtension.MediaFrameInfo,
					})
				}
			}
			if videoWirePacket < videoWirePacketLimit {
				headerLen, _ := rtp.RtpHeaderByteLength(pkt)
				_, extension, _ := rtp.RtpExtensionProfileAndData(pkt)
				e.c.diag.Emit("video_wire", map[string]any{
					"event": "packet", "direction": "in", "call_id": callID,
					"packet": videoWirePacket, "frame": videoWireFrame,
					"ssrc": vh.Ssrc, "seq": vh.SequenceNumber, "rtp_ts": vh.Timestamp,
					"marker": vh.Marker, "header_hex": hex.EncodeToString(pkt[:headerLen]),
					"extension_hex": hex.EncodeToString(extension),
					"payload_bytes": len(media.Payload), "protected_bytes": len(pkt),
					"participant_id": media.ParticipantID, "screen_share": media.ScreenShare,
				})
			}
			videoWirePacket++
			videoState.lastMedia = media
			mediaPayload, carried := rtp.SplitAudioPiggyback(pkt, media.Payload)
			if media.ScreenShare {
				deliverCarriedAudio(carried)
				pushVideoPayload(media, vh, videoState, mediaPayload)
				continue
			}
			if vh.Ssrc != videoState.ssrc {
				videoState.fec.Reset()
				videoNacks.forget(videoState.ssrc)
				videoState.ssrc = vh.Ssrc
			}
			if call != nil && !call.videoNackOff.Load() {
				videoState.fec.HoldMs = uint64(videoNackHold.Milliseconds())
			} else {
				videoState.fec.HoldMs = 0
			}
			videoNacks.received(vh.Ssrc, vh.SequenceNumber, time.Now())
			nowNs := time.Now().UnixNano()
			previous := lastCameraPacket.Swap(nowNs)
			previousSSRC := lastCameraSSRC.Swap(vh.Ssrc)
			if nowNs-previous > int64(cameraPausedAfter) || previousSSRC != vh.Ssrc {
				cameraResumed.Store(nowNs)
			}
			headerLen, _ := rtp.RtpHeaderByteLength(pkt)
			plain := make([]byte, 0, headerLen+len(media.Payload))
			plain = append(plain, pkt[:headerLen]...)
			plain = append(plain, media.Payload...)
			releaseVideo(videoState, videoState.fec.Arrive(monoMs(), vh.SequenceNumber, plain), carried)
			continue
		}
		if kind != mediaPayloadAudio {
			if call != nil {
				call.health.onRTP(time.Now())
				call.stats.payloadUnexpected.Add(1)
			}
			log.Debug().Uint8("payload_type", vh.PayloadType).Uint32("ssrc", vh.Ssrc).Msg("dropping unknown RTP payload")
			e.c.diag.Emit("rtp", map[string]any{
				"event": "unknown_payload", "pt": vh.PayloadType, "ssrc": vh.Ssrc,
				"seq": vh.SequenceNumber, "ts": vh.Timestamp,
			})
			continue
		}
		if call != nil {
			call.health.onRTP(time.Now())
		}
		if lateAudio.late(vh.Ssrc, vh.SequenceNumber) {
			// A packet we were missing, reordered or sent again on our NACK,
			// still plays when the app's jitter buffer takes Opus packets.
			if audioNacks.wasMissing(vh.Ssrc, vh.SequenceNumber) && (opusPassthrough() || participantOpusPassthrough()) {
				if audio, ok := audioReceivers.LateOpusPacket(pkt); ok {
					audioNacks.received(vh.Ssrc, vh.SequenceNumber, time.Now())
					audioPlayoutMu.Lock()
					if _, sink := callPlayerSink(call); sink != nil {
						if groupMixing.Load() {
							if err := playParticipantAudio(sink, audioMixer, audio); err != nil {
								log.Warn().Err(err).Msg("failed to hand a participant's late Opus packet to the sink")
							}
						} else if opusSink, ok := sink.(OpusPacketSink); ok {
							if err := opusSink.WriteOpusPacket(audio.SSRC, audio.Sequence, audio.PacketTimestamp, audio.Packet); err != nil {
								log.Warn().Err(err).Msg("failed to hand a late WhatsApp Opus packet to the sink")
							}
						}
					}
					audioPlayoutMu.Unlock()
					call.stats.audioLateRecovered.Add(1)
					continue
				}
			}
			if lateAudioDropped++; lateAudioDropped == 1 || lateAudioDropped%500 == 0 {
				log.Debug().Uint32("ssrc", vh.Ssrc).Uint16("seq", vh.SequenceNumber).Uint64("dropped", lateAudioDropped).
					Msg("dropping late or duplicate audio RTP")
			}
			e.c.diag.Emit("rtp", map[string]any{"event": "late_dropped", "ssrc": vh.Ssrc, "seq": vh.SequenceNumber})
			continue
		}
		audio, ok := audioReceivers.DecodeAudio(pkt)
		if !ok {
			if call != nil {
				call.stats.unprotectFailed.Add(1)
			}
			if unprotectFail++; unprotectFail == 1 {
				log.Warn().Uint32("ssrc", vh.Ssrc).Int("bytes", n).Msg("audio RTP did not match an authenticated active participant")
			}
			e.c.diag.Emit("srtp", map[string]any{"event": "unprotect_failed", "ssrc": vh.Ssrc, "bytes": n})
			continue
		}
		lateAudio.accept(vh.Ssrc, vh.SequenceNumber)
		audioNacks.received(vh.Ssrc, vh.SequenceNumber, time.Now())
		playDecodedAudio(vh, audio)
	}
}

func prepareWasmRelayStreamSSRCs(
	streamSSRCs [9]uint32,
	appDataSSRC uint32,
	random io.Reader,
) ([9]uint32, error) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/0911f20e97b858506a55ee6aa4f6a1ad73f19798/datasheets/group-video-reactions.md#L51-L65
	if random == nil {
		return [9]uint32{}, fmt.Errorf("meowcaller: relay stream SSRC random source is nil")
	}
	used := make(map[uint32]struct{}, len(streamSSRCs)+1)
	for _, ssrc := range streamSSRCs[:6] {
		if ssrc != 0 {
			used[ssrc] = struct{}{}
		}
	}
	if appDataSSRC != 0 {
		used[appDataSSRC] = struct{}{}
	}
	for i := 6; i < len(streamSSRCs); i++ {
		var selected bool
		for range 64 {
			var encoded [4]byte
			if _, err := io.ReadFull(random, encoded[:]); err != nil {
				return [9]uint32{}, fmt.Errorf("meowcaller: generate auxiliary video SSRC: %w", err)
			}
			candidate := binary.LittleEndian.Uint32(encoded[:])
			if candidate == 0 {
				continue
			}
			if _, exists := used[candidate]; exists {
				continue
			}
			streamSSRCs[i] = candidate
			used[candidate] = struct{}{}
			selected = true
			break
		}
		if !selected {
			return [9]uint32{}, fmt.Errorf("meowcaller: generate unique auxiliary video SSRC")
		}
	}
	return streamSSRCs, nil
}

func sendMediaSrtcpReceptionReports(
	sender *mediaSrtcpSender,
	stats rtp.RtcpSenderStats,
	nowMs uint64,
	reports []*rtp.RtcpReceptionReport,
	groupMedia bool,
	send func([]byte) error,
) (int, error) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/bab582d4e799292478ccba2f8a86f2164d4737c3/datasheets/group-media-rtcp-feedback.md#L148-L156
	if sender == nil || send == nil {
		return 0, fmt.Errorf("meowcaller: SRTCP sender or send callback is nil")
	}
	if !groupMedia || len(reports) == 0 {
		var report *rtp.RtcpReceptionReport
		if len(reports) > 0 {
			report = reports[0]
		}
		packet, err := sender.senderReport(stats, nowMs, report)
		if err != nil {
			return 0, err
		}
		return 1, send(packet)
	}
	sent := 0
	for _, report := range reports {
		packet, err := sender.groupSenderReport(stats, nowMs, report)
		if err != nil {
			return sent, err
		}
		if err = send(packet); err != nil {
			return sent, err
		}
		sent++
	}
	return sent, nil
}

func handleGroupAppDataReaction(
	call *Call,
	receiver *appDataReceiver,
	media unprotectedParticipantMedia,
) (bool, error) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/36d54857c74e45ccb08f6444a32d2afa13f20be9/datasheets/group-video-reactions.md#L10-L19
	reaction, ok, err := receiver.receive(media.Payload)
	if err != nil || !ok || call == nil {
		return false, err
	}
	if fn := call.onReactionFn(); fn != nil {
		fn(CallReaction{
			Emoji: reaction.emoji, ParticipantID: media.ParticipantID,
			Sender: media.UserJID, Device: media.DeviceJID,
			PID: media.PID, HasPID: media.HasPID,
			Removed: reaction.emoji == "",
		})
	}
	return true, nil
}

// callPlayerSink returns a Call's current Player and sink, tolerating a nil Call (an
// outbound call may never have had one attached).
func callPlayerSink(call *Call) (*Player, AudioSink) {
	if call == nil {
		return nil, nil
	}
	return call.playerAndSink()
}

// callVideoSink returns a Call's inbound-video sink, tolerating a nil Call.
func callVideoSink(call *Call) VideoSink {
	if call == nil {
		return nil
	}
	return call.videoSinkRef()
}

const defaultVideoRtpStepSamples = 90000 / 30

const (
	videoWirePacketLimit = 120
	videoWireFrameLimit  = 30
)

func videoRtpDurationSamples(duration time.Duration) uint32 {
	if duration <= 0 {
		return defaultVideoRtpStepSamples
	}
	samples := uint32((duration.Nanoseconds()*90000 + int64(time.Second)/2) / int64(time.Second))
	if samples == 0 {
		return defaultVideoRtpStepSamples
	}
	return samples
}

// videoSender packetizes encoded H.264 access units (Annex-B) into PT-97 RTP, E2E-SRTP
// protects them with the video pipeline, and sends them to the relay. The send path is
// fed encoded H.264 (e.g. from the VideoBridge / WebCodecs), not raw frames.
//
// NOT VALIDATED: the video send media path is unproven.
// relayMediaSender is the write half shared by the single relay channel and the
// fanout, so senders don't care whether one relay or all of them are behind it.
type relayMediaSender interface {
	Send(data []byte) (int, error)
}

type videoSender struct {
	// sendMu keeps whole frames in order; mu guards the fields below.
	sendMu           sync.Mutex
	mu               sync.Mutex
	pipe             *MediaPipeline
	stream           *rtp.VideoRtpStream
	ch               relayMediaSender
	orientation      int
	ssrc             uint32
	callID           string
	frame            uint64
	logged           bool
	active           bool
	sendGated        bool
	keyframeRequired bool
	// requestIDR asks the video source for a fresh IDR.
	requestIDR func()
	log        zerolog.Logger
	diag       *diag.Recorder
	// history holds the last packets sent, by sequence number, so a NACK can
	// be answered with the identical protected packet.
	history     [videoHistorySize][]byte
	historySeq  [videoHistorySize]uint16
	resent      uint64
	resendCount uint64
}

// videoHistorySize is how many sent video packets are kept for retransmission:
// about two seconds of a 1.5 Mbit/s stream.
const videoHistorySize = 512

// videoPaceBurst is how many packets of one frame leave back to back before the
// sender yields; a keyframe is otherwise one burst of dozens of packets that a
// home uplink or the relay drops the tail of.
const videoPaceBurst = 4

// sendBacklog is a relay channel that reports how many bytes wait in its send
// buffer.
type sendBacklog interface {
	BufferedAmount() uint64
}

// videoCongestionBufferedBytes is the relay send backlog past which an access
// unit not yet started is dropped whole: the server's
// voip_settings.vid_rc.sctp_buffer_high_threshold_bytes.
const videoCongestionBufferedBytes = 15000

// electedSender is a relay channel that can carry a packet over the relay the
// peer elected only.
type electedSender interface {
	SendElected(data []byte) (int, error)
}

type mediaSrtcpSender struct {
	mu      sync.Mutex
	keys    srtp.E2eSrtpKeys
	ssrc    uint32
	cname   [rtp.WhatsappRtcpCnameLen]byte
	profile bool
	index   uint32
}

type mediaSrtcpReceiver struct {
	mu        sync.Mutex
	keys      srtp.E2eSrtpKeys
	prevKeys  srtp.E2eSrtpKeys
	prevUntil time.Time
}

func newMediaSrtcpReceiver(callKey []byte, peerLID string) (*mediaSrtcpReceiver, error) {
	keys, err := srtp.DeriveE2eSrtcpKeys(callKey, rtp.FormatE2ESrtpParticipantID(peerLID))
	if err != nil {
		return nil, err
	}
	return &mediaSrtcpReceiver{keys: keys}, nil
}

func (r *mediaSrtcpReceiver) rekey(callKey []byte, peerLID string) error {
	keys, err := srtp.DeriveE2eSrtcpKeys(callKey, rtp.FormatE2ESrtpParticipantID(peerLID))
	if err != nil {
		return err
	}
	r.installKeys(keys)
	return nil
}

func (r *mediaSrtcpReceiver) installKeys(keys srtp.E2eSrtpKeys) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/41095d4e6ba4610e054e9ede3af1d5e88a83faee/wacore/src/voip/e2e_srtp.rs#L34-L70
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj srtp_rtcp_cb (func 11196) retries with the replaced context ("failed to get old ctx").
	r.mu.Lock()
	if keys != r.keys {
		r.prevKeys = r.keys
		r.prevUntil = mediaClock().Add(oldKeyValidWindow)
	}
	r.keys = keys
	r.mu.Unlock()
}

func (r *mediaSrtcpReceiver) unprotect(senderSSRC uint32, packet []byte) ([]byte, uint32, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	plain, index, ok := srtp.UnprotectSrtcp(&r.keys, senderSSRC, packet)
	if ok || r.prevKeys == (srtp.E2eSrtpKeys{}) || !mediaClock().Before(r.prevUntil) {
		return plain, index, ok
	}
	return srtp.UnprotectSrtcp(&r.prevKeys, senderSSRC, packet)
}

func newMediaSrtcpSender(callKey []byte, selfLID string, ssrc uint32, profile bool) (*mediaSrtcpSender, error) {
	keys, err := srtp.DeriveE2eSrtcpKeys(callKey, rtp.FormatE2ESrtpParticipantID(selfLID))
	if err != nil {
		return nil, err
	}
	var entropy [12]byte
	_, _ = rand.Read(entropy[:])
	return &mediaSrtcpSender{
		keys: keys, ssrc: ssrc, cname: rtp.BuildWhatsappRtcpCname(entropy),
		profile: profile, index: 1,
	}, nil
}

func (s *mediaSrtcpSender) installKeys(keys srtp.E2eSrtpKeys) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/41095d4e6ba4610e054e9ede3af1d5e88a83faee/wacore/src/voip/e2e_srtp.rs#L34-L70
	s.mu.Lock()
	s.keys = keys
	s.mu.Unlock()
}

func (s *mediaSrtcpSender) senderReport(stats rtp.RtcpSenderStats, nowMs uint64, report *rtp.RtcpReceptionReport) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	plain := rtp.BuildSenderReportWithSdesAndReception(s.ssrc, &stats, nowMs, &s.cname, report, s.profile)
	packet, err := srtp.ProtectSrtcp(&s.keys, s.ssrc, s.index, plain)
	if err == nil {
		s.index++
	}
	return packet, err
}

func (s *mediaSrtcpSender) groupSenderReport(stats rtp.RtcpSenderStats, nowMs uint64, report *rtp.RtcpReceptionReport) ([]byte, error) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/6e202a6d6ec5a9384bae6ccbe621966edeee6592/datasheets/group-media-rtcp-feedback.md#L53-L75
	s.mu.Lock()
	defer s.mu.Unlock()
	plain := rtp.BuildGroupSenderReport(s.ssrc, &stats, nowMs, report, rtp.RTCPGroupReportExtension{})
	packet, err := srtp.ProtectSrtcp(&s.keys, s.ssrc, s.index, plain)
	if err == nil {
		s.index++
	}
	return packet, err
}

// videoFrozen reports whether the peer's camera, still sending, has shown no
// whole frame for the freeze timeout, counted from the last frame, the last
// freeze request or the stream's (re)start, whichever is latest. Times are
// UnixNano.
func videoFrozen(now, lastPacket, lastFrame, resumed, lastRequest int64, timeout time.Duration) bool {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj p->strm_param.pli_freeze_timeout (func 14059; vid_rc.pli_freeze_timeout 2500 in live settings)
	if lastPacket == 0 || now-lastPacket > int64(cameraPausedAfter) {
		return false
	}
	since := max(lastFrame, lastRequest, resumed)
	return now-since >= int64(timeout)
}

func shouldSendVideoPLI(lastSent map[uint32]time.Time, mediaSSRC uint32, now time.Time) bool {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/41095d4e6ba4610e054e9ede3af1d5e88a83faee/wacore/src/voip/e2e_srtp.rs#L34-L70
	if lastSent == nil {
		return false
	}
	if previous, ok := lastSent[mediaSSRC]; ok && now.Sub(previous) < videoPLIInterval {
		return false
	}
	lastSent[mediaSSRC] = now
	return true
}

func (s *mediaSrtcpSender) genericNACK(mediaSSRC uint32, seqs []uint16) ([]byte, error) {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj pjmedia_rtcp_build_rtcp_nack (func 10974)
	s.mu.Lock()
	defer s.mu.Unlock()
	plain := rtp.BuildGenericNACK(s.ssrc, mediaSSRC, seqs, s.profile)
	packet, err := srtp.ProtectSrtcp(&s.keys, s.ssrc, s.index, plain)
	if err == nil {
		s.index++
	}
	return packet, err
}

func (s *mediaSrtcpSender) pictureLossIndication(mediaSSRC uint32) ([]byte, error) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/41095d4e6ba4610e054e9ede3af1d5e88a83faee/wacore/src/voip/e2e_srtp.rs#L34-L70
	s.mu.Lock()
	defer s.mu.Unlock()
	plain := rtp.BuildPictureLossIndication(s.ssrc, mediaSSRC, s.profile)
	packet, err := srtp.ProtectSrtcp(&s.keys, s.ssrc, s.index, plain[:])
	if err == nil {
		s.index++
	}
	return packet, err
}

// setOrientation sets the CVO rotation stamped on every outbound video packet,
// in clockwise quarter turns.
func (vs *videoSender) setOrientation(orientation int) {
	vs.mu.Lock()
	vs.orientation = orientation & 0x03
	vs.mu.Unlock()
}

func (vs *videoSender) protectAccessUnit(au []byte, duration time.Duration) [][]byte {
	vs.mu.Lock()
	defer vs.mu.Unlock()
	return vs.protectAccessUnitLocked(au, duration)
}

func (vs *videoSender) protectAccessUnitLocked(au []byte, duration time.Duration) [][]byte {
	if !vs.active || vs.sendGated {
		return nil
	}
	idr := rtp.AUHasIDR(au)
	if vs.keyframeRequired && !idr {
		return nil
	}
	nalus := rtp.SplitAnnexB(au)
	var packedAccessUnit []byte
	for _, n := range nalus {
		if len(n) == 0 || n[0]&0x1f == 9 {
			continue
		}
		if len(packedAccessUnit) > 0 {
			packedAccessUnit = append(packedAccessUnit, 0, 0, 0, 1)
		}
		packedAccessUnit = append(packedAccessUnit, n...)
	}
	if len(packedAccessUnit) == 0 {
		return nil
	}
	// WhatsApp fragments the complete Annex-B access unit as one RTP NAL unit.
	payloads := rtp.PackageH264NALU(packedAccessUnit)
	captureWire := vs.frame < videoWireFrameLimit
	if captureWire {
		vs.diag.Emit("video_wire", map[string]any{
			"event": "access_unit", "direction": "out", "call_id": vs.callID,
			"frame": vs.frame, "ssrc": vs.ssrc, "idr": idr, "bytes": len(au),
			"duration_ms": duration.Milliseconds(),
		})
	}
	vs.stream.SetTimestampStride(videoRtpDurationSamples(duration))
	mediaFrameInfo := rtp.VideoMediaFrameInfoDelta
	if idr {
		mediaFrameInfo = rtp.VideoMediaFrameInfoIDR
	}
	// The low two bits are the CVO rotation (see VideoRtpExtension
	// DisplayOrientation). Receivers render by these in-band bits, not the
	// stanza-level orientation, so a sender that leaves them zero shows its
	// video sideways on any peer whose frames need rotation.
	mediaFrameInfo |= uint8(vs.orientation & 0x03)
	packets := make([][]byte, 0, len(payloads))
	for i, payload := range payloads {
		header := vs.stream.NextPacket(i == len(payloads)-1, mediaFrameInfo)
		packet, err := vs.pipe.ProtectRTP(&header, payload)
		if err == nil {
			packets = append(packets, packet)
			if captureWire {
				headerBytes := rtp.EncodeRtpHeader(&header)
				_, extension, _ := rtp.RtpExtensionProfileAndData(headerBytes)
				vs.diag.Emit("video_wire", map[string]any{
					"event": "packet", "direction": "out", "call_id": vs.callID,
					"frame": vs.frame, "packet": i, "ssrc": header.Ssrc,
					"seq": header.SequenceNumber, "rtp_ts": header.Timestamp, "marker": header.Marker,
					"header_hex":    hex.EncodeToString(headerBytes),
					"extension_hex": hex.EncodeToString(extension),
					"payload_bytes": len(payload), "protected_bytes": len(packet),
				})
			}
		}
	}
	if len(packets) > 0 && idr {
		vs.keyframeRequired = false
	}
	return packets
}

// shedForCongestionLocked drops a whole access unit while the relay's send
// buffer is past videoCongestionBufferedBytes; video then waits for an IDR,
// which askIDR says to request (once per congestion, again if the dropped unit
// was itself an IDR). An access unit already started is always finished.
func (vs *videoSender) shedForCongestionLocked(au []byte) (askIDR, dropped bool) {
	// Source of truth: https://github.com/purpshell/meowcaller/commit/84b78b67c882b06f0898121694950a8e104533c0
	backlog, ok := vs.ch.(sendBacklog)
	if !ok || !vs.active || vs.sendGated || backlog.BufferedAmount() <= videoCongestionBufferedBytes {
		return false, false
	}
	askIDR = !vs.keyframeRequired || rtp.AUHasIDR(au)
	vs.keyframeRequired = true
	return askIDR, true
}

func (vs *videoSender) enable(sendGated bool) {
	vs.mu.Lock()
	needsRecovery := !vs.active || (vs.sendGated && !sendGated)
	vs.active = true
	vs.sendGated = sendGated
	vs.keyframeRequired = vs.keyframeRequired || needsRecovery
	vs.mu.Unlock()
}

func (vs *videoSender) disable() {
	vs.mu.Lock()
	vs.active = false
	vs.sendGated = false
	vs.keyframeRequired = true
	vs.mu.Unlock()
}

// peerRequestedKeyframe passes a peer's PLI/FIR on to the source without
// gating our own stream on it: phones ask several times a minute on a clean
// path, and dropping every delta until the next IDR froze our video each time.
func (vs *videoSender) peerRequestedKeyframe() {
	// Source of truth: https://github.com/purpshell/meowcaller/commit/1d179bc7bcae33246a74bd25d0ada7646cfd3ed2
	if vs != nil && vs.requestIDR != nil {
		vs.requestIDR()
	}
}

// send fragments one Annex-B access unit into PT-97 RTP packets (marker on the last) and
// sends them to the relay.
func (vs *videoSender) send(au []byte, duration time.Duration) {
	if vs == nil || len(au) == 0 {
		return
	}
	// Frames are sent one at a time, in order; vs.mu is only held while a
	// frame is packetized and between packets, never across the pacing sleep,
	// so keyframe requests and NACKs from the receive loop never wait on it.
	vs.sendMu.Lock()
	defer vs.sendMu.Unlock()
	vs.mu.Lock()
	if vs.ch == nil {
		vs.mu.Unlock()
		return
	}
	if askIDR, dropped := vs.shedForCongestionLocked(au); dropped {
		vs.mu.Unlock()
		if askIDR {
			vs.log.Debug().Uint32("ssrc", vs.ssrc).Int("access_unit_bytes", len(au)).
				Msg("relay send buffer congested; dropped video access unit and asked for an IDR")
			if vs.requestIDR != nil {
				vs.requestIDR()
			}
		}
		return
	}
	packets := vs.protectAccessUnitLocked(au, duration)
	sendOne := vs.ch.Send
	if elected, ok := vs.ch.(electedSender); ok {
		sendOne = elected.SendElected
	}
	frame := vs.frame
	// The camera's first keyframe can come before the call is told the camera
	// is on, and the next may be seconds away.
	waitingForIDR := vs.active && !vs.sendGated && vs.keyframeRequired
	vs.mu.Unlock()
	if len(packets) == 0 {
		if waitingForIDR && vs.requestIDR != nil {
			vs.requestIDR()
		}
		return
	}
	// Spread a large frame over the first half of its own duration so the
	// next frame never queues behind it.
	gap := time.Duration(0)
	if bursts := (len(packets) + videoPaceBurst - 1) / videoPaceBurst; bursts > 1 && duration > 0 {
		gap = duration / 2 / time.Duration(bursts)
	}
	sent := 0
	wireBytes := 0
	for i, pkt := range packets {
		if gap > 0 && i > 0 && i%videoPaceBurst == 0 {
			time.Sleep(gap)
		}
		if _, err := sendOne(pkt); err != nil {
			break
		}
		vs.mu.Lock()
		vs.remember(pkt)
		vs.mu.Unlock()
		sent++
		wireBytes += len(pkt)
	}
	if sent == 0 {
		return
	}
	vs.mu.Lock()
	vs.frame++
	firstLog := !vs.logged
	vs.logged = true
	vs.mu.Unlock()
	if frame < 10 || frame%30 == 0 {
		vs.diag.Emit("video_out", map[string]any{
			"event": "frame", "call_id": vs.callID, "frame": frame,
			"ssrc": vs.ssrc, "rtp_ts": vs.pipe.SenderStats().RtpTimestamp,
			"packets": sent, "access_unit_bytes": len(au),
			"wire_bytes": wireBytes, "duration_ms": duration.Milliseconds(),
			"duration_samples": videoRtpDurationSamples(duration),
		})
	}
	if firstLog {
		vs.log.Info().
			Int("packets", sent).
			Uint32("ssrc", vs.ssrc).
			Msg("first video RTP sent to relay, outbound video flowing")
	}
}

// remember keeps a sent packet for retransmission. The caller holds vs.mu.
func (vs *videoSender) remember(pkt []byte) {
	if len(pkt) < 4 {
		return
	}
	seq := uint16(pkt[2])<<8 | uint16(pkt[3])
	slot := int(seq) % videoHistorySize
	vs.history[slot] = pkt
	vs.historySeq[slot] = seq
}

// resend answers a NACK: each still-held packet is sent again unchanged. It
// returns how many were.
func (vs *videoSender) resend(seqs []uint16) int {
	if vs == nil {
		return 0
	}
	vs.mu.Lock()
	defer vs.mu.Unlock()
	if vs.ch == nil {
		return 0
	}
	sendOne := vs.ch.Send
	if elected, ok := vs.ch.(electedSender); ok {
		sendOne = elected.SendElected
	}
	n := 0
	for _, seq := range seqs {
		slot := int(seq) % videoHistorySize
		if vs.history[slot] == nil || vs.historySeq[slot] != seq {
			continue
		}
		if _, err := sendOne(vs.history[slot]); err == nil {
			n++
		}
	}
	vs.resendCount++
	vs.resent += uint64(n)
	return n
}

// rmsFloat32 returns the root-mean-square level of a PCM frame, a cheap loudness
// metric for the media diagnostic streams (avoids inlining raw float32 PCM).
func rmsFloat32(f []float32) float64 {
	if len(f) == 0 {
		return 0
	}
	var sum float64
	for _, s := range f {
		sum += float64(s) * float64(s)
	}
	return math.Sqrt(sum / float64(len(f)))
}
