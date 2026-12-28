package meowcaller

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/purpshell/meowcaller/p2p"
	"github.com/purpshell/meowcaller/signaling"
	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// engine is the internal media + signaling engine behind Client/Call. It owns the
// whatsmeow event wiring (offer / preaccept / accept / relaylatency / mute_v2 / ack /
// terminate), the low-level <ack>/<call> node interception, the relay election and the
// per-frame media loop (encode a Player's frames out, decode the peer's frames into a
// sink). This is where the orchestration formerly hand-rolled in examples/cli has been
// lifted to; Client and Call are the public face over it.
type engine struct {
	c *Client

	mu              sync.Mutex
	calls           map[string]*engineCall // keyed by call-id
	sendCallNode    func(context.Context, waBinary.Node) error
	requestCallNode func(context.Context, waBinary.Node, string) (*waBinary.Node, error)
	// waitConnected waits until the client is connected, false if it wasn't in
	// time; nil when there is no client to wait for.
	waitConnected  func(time.Duration) bool
	rawCallHookErr error
	// dualStream turns on dual-stream (version 3) screen sharing for calls whose
	// media starts after it is set: see Client.SetDualStreamScreenShare.
	dualStream atomic.Bool
	// protectIP is "Protect IP address in calls": on keeps every call on the
	// relays. callerIsContact answers whether an incoming caller is a saved
	// contact (WA skips P2P for one who is not); nil means not.
	protectIP       atomic.Bool
	callerIsContact atomic.Pointer[func(types.JID) bool]
	// ignoreOffer is asked about each incoming offer before anything is sent
	// for it; see Client.SetIgnoreOffer.
	ignoreOffer atomic.Pointer[func(*events.CallOffer) bool]
	// joinable holds the group calls we're invited to but not in, keyed by
	// call-id; onJoinable is told whenever it changes.
	joinable   map[string]JoinableCall
	onJoinable func([]JoinableCall)
	onReminder func(CallReminder)
	onWave     func(VoiceChatWave)
	// ringingOffline holds joinable calls that come from an offline offer
	// and haven't had the terminate that ends their ringing yet.
	ringingOffline map[string]bool
	// lobbyQueries maps the id of each <lobby query="1"> CheckOngoingCalls
	// sent to its call.
	lobbyQueries map[string]string
	// terminateJoinable records, per call-id, a raw terminate's joinable flag
	// until whatsmeow's CallTerminate event for it arrives.
	terminateJoinable map[string]bool
	// ended remembers calls that are over, so a repeated offer doesn't ring.
	ended endedCalls
	// lastMaxAudioRate is the audio rate the server's latest <voip_settings>
	// allowed (16000 unless it turned super-wideband on). An outgoing offer
	// goes out before its own call's settings arrive, so it advertises this.
	lastMaxAudioRate int
	// invites holds the invitations into running calls the server hasn't
	// answered yet, by stanza id.
	invites map[string]pendingInvite
	// stopRings holds the requests to stop ringing someone that the server
	// hasn't answered yet, by stanza id.
	stopRings map[string]pendingStopRing
	// muteAnnounces holds the mute states sent to people who just joined that
	// the server hasn't answered yet, by stanza id.
	muteAnnounces map[string]muteAnnounce
}

// engineCall is the engine's per-call state: the public Call handle plus the inputs
// needed to bring media up (the decrypted callKey and the relay endpoint, both of
// which can arrive separately), the media goroutine cancel handle, and the deferred
// accept bookkeeping.
type engineCall struct {
	// joinable: the server said latecomers may join. It says so once, on the
	// offer or on the <relay> of the answer to ours, also for a 1:1 call, which
	// can grow into a group call later.
	joinable bool
	call     *Call
	callKey  []byte
	relay    *relayData
	selfLID  string
	peerLID  string

	creator types.JID // call-creator JID (for accept/relaylatency)
	from    types.JID // the <call> "from" — where stanzas are addressed

	// offeredDevices are the callee's devices the offer was fanned out to, and peerBareJID
	// is their address without a device suffix (outgoing calls only). Once one device
	// accepts, onAccept terminates the rest with reason="accepted_elsewhere" so their local
	// ring UI doesn't linger — mirroring what a real WhatsApp client's caller side does; a
	// caller that skips this leaves every other device the callee owns ringing until it
	// separately times out or is dismissed by hand.
	offeredDevices []types.JID
	peerBareJID    types.JID
	// offerRates are the audio rates our offer listed, and offerRetries the
	// last enc retry count each callee device asked for, so an offer it
	// could not decrypt is rebuilt for it alone.
	offerRates   []string
	offerRetries map[types.JID]int
	// retryOfferIDs are the stanza ids of offers sent again to one device;
	// the server refusing one says nothing about the call.
	retryOfferIDs map[string]bool
	// lobbyID is the id of the <lobby> a join sent, and lobbyAcked is closed
	// when the server answers it.
	lobbyID              string
	lobbyAcked           chan struct{}
	notifiedOtherDevices bool
	// ringTimer ends the call if nobody answers in time: the caller timeout for
	// a call we placed (offerSentAt is when it started), the callee ringing
	// timeout for one we received.
	ringTimer *time.Timer
	// lonelyTimer ends a group call we have been alone in for groupLonelyTimeout.
	lonelyTimer         *time.Timer
	offerSentAt         time.Time
	sentCallerTransport bool // our <transport> answering the callee's accept went out

	// offerMetadata says the offer carried <metadata>, which our accept then
	// answers with abtestBuckets, the voip_settings test.bucket_id_list.
	offerMetadata bool
	abtestBuckets string
	// videoTxnSend and videoTxnEnforce are the voip_settings that number
	// <video state> stanzas; videoTxnOut is the last number we sent and
	// videoTxnIn the last one seen from each participant.
	videoTxnSend    bool
	videoTxnEnforce bool
	videoTxnOut     uint32
	videoTxnIn      map[string]uint32

	direction  CallDirection
	codec      AudioCodec // audio codec for this call: voip_settings, gated by the peer's capability
	localCodec AudioCodec // what voip_settings alone asked for, before the peer gate
	// peerMlowCapability is what the peer's <capability> last said about index 31.
	// Held on the call because a later <voip_settings> (the server's call ack) would
	// otherwise recompute codec from the local preference alone and silently undo a
	// downgrade the peer already forced.
	peerMlowCapability signaling.CapabilityBit
	// maxAudioRate is the highest audio rate this call's <voip_settings> allow;
	// ownAudioBits and peerAudioBits are the <audio rate> sets each side
	// advertised (WA's bits: 8000=1, 16000=2, 24000=4, 48000=8).
	maxAudioRate     int
	ownAudioBits     uint8
	peerAudioBits    uint8
	localVideo       bool // this client is sending, or has requested to send, video
	videoOnAt        time.Time
	videoTotal       time.Duration
	remoteVideo      bool // the peer is sending video to this client
	videoGate        bool // outbound upgrade is waiting for peer acceptance
	peerVideoUpgrade bool // the peer's inbound upgrade is waiting for local acceptance
	// peerVideoUpgradeAt is when that request arrived. Camera preparation waits
	// for the first decodable IDR, outside the signaling path, so it can outlast
	// the peer's own five-second timeout: by the time the accept is ready the
	// peer has given up, and its cancel may never arrive or may arrive late.
	// Completing such an accept turns the camera on for a call nobody is waiting
	// on and holds the device against the next attempt.
	peerVideoUpgradeAt time.Time
	videoTx            *videoSender // video send pipeline, live while media runs
	// screenTx is the dual-stream screen layer's send pipeline, live while media
	// runs on a call that started with dual stream on. screenVersion is the
	// <screen_share> version of our share in progress, 0 when not sharing.
	screenTx      *videoSender
	screenVersion int
	appDataTx     *appDataSender
	rekeyPeer     func(string) error
	group         bool
	// link marks a call joined through a call link. Its key epoch can arrive
	// after the relay, so media connects first and stays gated until it does.
	link                 bool
	linkEpochFallbackSet bool
	// voiceChat marks a group voice chat: started by a member hash and
	// announced without ringing.
	voiceChat      bool
	phash          string
	groupUpdate    *groupCallUpdate
	groupReceivers *participantReceiveRegistry
	groupRawEpoch  []byte
	groupEpochTxID uint32
	hasGroupEpoch  bool
	// earlyEpoch holds an enc_rekey that came while the call was still 1:1
	// for us, until the group update that makes it a group call.
	earlyEpoch     []byte
	earlyEpochTxID uint32
	earlyEpochFrom types.JID // who sent it; empty skips the roster check
	started        bool
	// p2pSettings are this call's server P2P gates and p2pConn its direct
	// path attempt, if one runs.
	p2pSettings p2p.VoipSettings
	// edgerayDTLSActive is the latest voip_settings
	// options.enable_edgeray_dtls_active_mode, copied onto each relay block.
	edgerayDTLSActive bool
	p2pConn           *p2p.Conn
	cancel            context.CancelFunc // tears down this call's media goroutine
	waitingRoomCancel context.CancelFunc
	// heartbeatCancel stops the in-call heartbeat. The server ends a group
	// call whose members stop sending it, about a minute in.
	heartbeatCancel  context.CancelFunc
	inviteSelfDevice groupCallDevice
	invitePeerDevice groupCallDevice
	// peerDevices holds what each ringing callee device said it can do, since
	// the accept that follows carries no capability.
	peerDevices map[types.JID]groupCallDevice
	// participantMuted is each group participant's last mute_v2 state, by user;
	// muteAskedAt is when we last asked that user to mute, cleared by their
	// next mute_v2 (WA's participant is_muted and mute_requested).
	participantMuted map[string]bool
	muteAskedAt      map[string]time.Time
	// muteAnnounced is the connected participants (by user) we have told our
	// mute state since they connected.
	muteAnnounced map[string]bool
	// relayLatencyTransaction is the group relay transaction we last reported
	// our relay latencies for, and relayLatencySent the participants (by user)
	// that got that report.
	relayLatencyTransaction uint32
	relayLatencySent        map[string]bool
	// relayProbesAnswered holds the participants' relay latencies we answered
	// in this group call, by user, transaction and relay.
	relayProbesAnswered map[string]bool
	// relayReports is what the participants measured, by relay transaction,
	// user and relay name.
	relayReports map[uint32]map[string]map[string]uint32

	// answered is set by the first Answer. WA Web takes only the first press
	// of Accept or Decline (one in-flight ref guards both buttons); an
	// <accept> sent again is answered by the server with a 500 error ack,
	// which ended the call.
	answered bool
	// acceptRetries counts the <accept>s sent again because a group roster
	// still did not list us as connected after we answered.
	acceptRetries int
	// acceptPending guards sendAccept against sending <accept> twice for the same call.
	acceptPending bool
	// acceptSent flips once the <accept> is actually on the wire. Video-state
	// stanzas sent before it are a sequence no real client produces, and phones
	// react badly (observed: the caller's microphone goes silent while their
	// camera keeps streaming). pendingVideoEnable and pendingVideoOrientation
	// hold toggles that arrived early; they are applied right after the accept
	// goes out.
	acceptSent              bool
	pendingVideoEnable      *bool
	pendingVideoOrientation *int
}

// newEngine creates the engine for a Client.
func newEngine(c *Client) *engine {
	e := &engine{c: c, calls: map[string]*engineCall{}}
	if c != nil && c.wa != nil {
		e.waitConnected = c.wa.WaitForConnection
		e.sendCallNode = func(ctx context.Context, node waBinary.Node) error {
			return c.wa.DangerousInternals().SendNode(ctx, node)
		}
		e.requestCallNode = func(ctx context.Context, node waBinary.Node, requestID string) (*waBinary.Node, error) {
			di := c.wa.DangerousInternals()
			waiter := di.WaitResponse(requestID)
			defer di.CancelResponse(requestID, waiter)
			if err := di.SendNode(ctx, node); err != nil {
				return nil, err
			}
			select {
			case response := <-waiter:
				if response == nil {
					return nil, errors.New("meowcaller: call request returned no response")
				}
				return response, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	return e
}

func (e *engine) requireRawCallAdapter() error {
	// Source of truth: https://github.com/tulir/whatsmeow/blob/e9a033b24933cc8d90fa5ff8991b1268ba80a140/client.go#L110-L120
	if e == nil {
		return errors.New("meowcaller: raw call adapter is unavailable")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.rawCallHookErr != nil {
		return fmt.Errorf("meowcaller: raw call adapter is unavailable: %w", e.rawCallHookErr)
	}
	return nil
}

// playerAndSink returns the Call's current Player and sink under its lock (the engine's
// media loop reads them every frame so a later Subscribe/Receive takes effect live).
func (c *Call) playerAndSink() (*Player, AudioSink) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.player, c.sink
}

// install wires the whatsmeow call event handlers and the <ack>/<call> interception.
// Call before the whatsmeow client connects.
func (e *engine) install() {
	if err := e.installCallAckHook(); err != nil {
		e.mu.Lock()
		e.rawCallHookErr = err
		e.mu.Unlock()
		e.c.log.Error().Err(err).Msg("raw call adapter is unavailable")
	}
	e.c.wa.AddEventHandler(e.handleCallEvent)
}

// handleCallEvent routes the call events whatsmeow dispatches.
func (e *engine) handleCallEvent(evt any) {
	switch ev := evt.(type) {
	case *events.CallOffer:
		e.onOffer(ev)
	case *events.CallPreAccept:
		e.onPreAccept(ev)
	case *events.CallAccept:
		e.onAccept(ev)
	case *events.CallRelayLatency:
		if e.fromOtherCalleeDevice(ev.CallID, ev.From) {
			return
		}
		e.onRelay(ev.CallID, ev.Data)
		e.onRelayLatency(ev)
	case *events.CallTransport:
		if e.fromOtherCalleeDevice(ev.CallID, ev.From) || e.onWebP2PTransport(ev) {
			return
		}
		e.onRelay(ev.CallID, ev.Data)
	case *events.CallTerminate:
		e.noteRemovedBy(ev)
		e.dismissOtherCalleeDevices(ev.CallID, ev.From, "")
		e.onTerminate(ev.CallID, ev.Reason)
	case *events.CallReject:
		e.onReject(ev)
	case *events.UnknownCallEvent:
		e.onUnknownCallEvent(ev.Node)
	}
}

func (e *engine) sendReaction(callID, emoji string) error {
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil || m.call == nil || m.call.State() == CallPhaseEnded {
		e.mu.Unlock()
		return errors.New("meowcaller: call is not active")
	}
	sender := m.appDataTx
	e.mu.Unlock()
	if sender == nil {
		return errAppDataUnavailable
	}
	return sender.sendReaction(emoji)
}

// entry returns (creating if needed) the per-call state for callID.
func (e *engine) entry(callID string) *engineCall {
	if e.calls[callID] == nil {
		e.calls[callID] = &engineCall{}
	}
	return e.calls[callID]
}

// lookup returns the per-call state for callID, or nil.
func (e *engine) lookup(callID string) *engineCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls[callID]
}

// peerVideoUpgradeTimeout is how long the peer waits for us to accept its
// audio-to-video upgrade before giving up on it. Mirrors the native client,
// which guards acceptance on the peer still being in its requesting state.
const peerVideoUpgradeTimeout = 5 * time.Second

func (e *engine) callIsVideo(callID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.calls[callID]
	return m != nil && (m.localVideo || m.remoteVideo)
}

func (e *engine) callIsSendingVideo(callID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls[callID] != nil && e.calls[callID].localVideo
}

func (e *engine) callIsReceivingVideo(callID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls[callID] != nil && e.calls[callID].remoteVideo
}

func (e *engine) transmitCallNode(ctx context.Context, node waBinary.Node) error {
	if e.sendCallNode == nil {
		return errors.New("meowcaller: call signaling is unavailable")
	}
	return e.sendCallNode(ctx, node)
}

func (e *engine) nextCallNodeID() string {
	if e.c != nil && e.c.wa != nil {
		return e.c.wa.GenerateMessageID()
	}
	var id [8]byte
	_, _ = rand.Read(id[:])
	return strings.ToUpper(hex.EncodeToString(id[:]))
}

// sendScreenFrame packetizes one encoded H.264 access unit onto our dual-stream
// screen layer, if a dual-stream share is in progress.
func (e *engine) sendScreenFrame(callID string, au []byte, duration time.Duration) error {
	e.mu.Lock()
	var vs *videoSender
	if m := e.calls[callID]; m != nil && m.screenVersion >= 3 {
		vs = m.screenTx
	}
	e.mu.Unlock()
	if vs == nil {
		return ErrNoDualStreamScreenShare
	}
	vs.send(au, duration)
	return nil
}

// sendVideoFrame packetizes one encoded H.264 access unit and sends it to the relay, if a
// video send pipeline is live for the call.
func (e *engine) sendVideoFrame(callID string, au []byte, duration time.Duration) error {
	e.mu.Lock()
	var vs *videoSender
	if m := e.calls[callID]; m != nil {
		vs = m.videoTx
	}
	e.mu.Unlock()
	if vs == nil {
		return errors.New("meowcaller: call has no active video media")
	}
	vs.send(au, duration)
	return nil
}

func (e *engine) transitionVideo(callID string, transition int) error {
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil || m.call == nil || m.call.State() == CallPhaseEnded {
		e.mu.Unlock()
		return errors.New("meowcaller: call is not active")
	}
	to, creator, sender := m.from, m.creator, m.videoTx
	localVideoActive := m.localVideo
	group := m.group
	switch transition {
	case signaling.VideoStateUpgradeRequestV2:
		m.setLocalVideo(true)
		// A group call has no peer to accept the upgrade: WA's engine turns
		// its own video on as soon as the request is out.
		m.videoGate = !group
	case signaling.VideoStateUpgradeAccept:
		if !m.peerVideoUpgrade {
			e.mu.Unlock()
			return errors.New("meowcaller: no pending peer video upgrade")
		}
		if age := time.Since(m.peerVideoUpgradeAt); age > peerVideoUpgradeTimeout {
			m.peerVideoUpgrade = false
			e.mu.Unlock()
			e.c.log.Info().Str("call_id", callID).Dur("age", age).
				Msg("peer video upgrade expired before it was accepted")
			return errors.New("meowcaller: peer video upgrade expired")
		}
		m.peerVideoUpgrade = false
	case signaling.VideoStateStopped:
		m.setLocalVideo(false)
		m.videoGate = false
	default:
		e.mu.Unlock()
		return fmt.Errorf("meowcaller: unsupported local video transition %d", transition)
	}
	e.mu.Unlock()
	if sender != nil {
		if transition == signaling.VideoStateStopped {
			sender.disable()
		} else if transition == signaling.VideoStateUpgradeRequestV2 {
			sender.enable(!group)
		}
	}

	build := func(state int, dec string, orientation *int) waBinary.Node {
		return e.videoStateNode(signaling.VideoStateParams{
			CallID: callID, To: to, CallCreator: creator,
			State: state, Dec: dec, DeviceOrientation: orientation,
		})
	}
	send := func(state int, dec string, orientation *int) error {
		return e.transmitCallNode(context.Background(), build(state, dec, orientation))
	}

	var err error
	switch {
	case group && transition == signaling.VideoStateUpgradeAccept:
		// Source of truth: WA Web VoIP wasm 42d4208f func 12550 (video_state.cc): "%s failed, group call does not support audio video switch"; only a 1:1 peer waits for an accept.
		e.c.log.Debug().Str("call_id", callID).Msg("a group call's camera needs no accept")
	case group:
		err = e.sendGroupVideoState(callID, to, creator, transition)
	case transition == signaling.VideoStateUpgradeRequestV2:
		orientation := 0
		err = send(transition, signaling.VideoDecRequest, &orientation)
	case transition == signaling.VideoStateUpgradeAccept:
		if !localVideoActive {
			orientation := 0
			err = send(signaling.VideoStateStopped, "", &orientation)
		}
		if err == nil {
			err = send(transition, signaling.VideoDecAccept, nil)
		}
	case transition == signaling.VideoStateStopped:
		orientation := 0
		err = send(transition, "", &orientation)
	}
	if err == nil || transition == signaling.VideoStateStopped {
		return err
	}

	e.mu.Lock()
	var currentSender *videoSender
	if current := e.calls[callID]; current == m {
		if transition == signaling.VideoStateUpgradeAccept {
			current.peerVideoUpgrade = true
			current.peerVideoUpgradeAt = time.Now()
		} else {
			current.setLocalVideo(false)
			current.videoGate = false
			currentSender = current.videoTx
		}
	}
	e.mu.Unlock()
	if currentSender != nil {
		currentSender.disable()
	}
	return err
}

// sendGroupVideoState signals a camera change in a group call. The first camera
// turns the call into a video call with the plain upgrade request (state 3,
// never the 1:1 state 11). Once it is one, the server refuses that request, and
// a camera goes on and off with states 1 and 6. State 0 is never sent here: the
// server refuses it too.
func (e *engine) sendGroupVideoState(callID string, to, creator types.JID, transition int) error {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk make_and_send_video_state_msg (func 13610, call_signaling_sender.cc), which allows only states 1, 2, 6 and 12 (mask 0x1046), and fill_message_common_header (func 13592), which addresses it to the group call JID; call_video_request_upgrade (func 13555) sends state 3.
	e.mu.Lock()
	m := e.calls[callID]
	videoCall := m != nil && m.groupUpdate != nil && m.groupUpdate.Media == "video"
	e.mu.Unlock()
	state, dec := signaling.VideoStateStopped, ""
	if transition == signaling.VideoStateUpgradeRequestV2 {
		state = signaling.VideoStateEnabled
		if !videoCall {
			state, dec = signaling.VideoStateUpgradeRequest, signaling.VideoDecRequest
		}
	} else if !videoCall {
		// Nobody shows a camera in a voice call. If our own upgrade is still on
		// its way, the roster that makes this a video call sends the state.
		e.c.log.Debug().Str("call_id", callID).Msg("camera off in a group voice call needs no signal")
		return nil
	}
	orientation := 0
	node := e.videoStateNode(signaling.VideoStateParams{
		CallID: callID, To: to, CallCreator: creator,
		State: state, Dec: dec, DeviceOrientation: &orientation,
	})
	if err := e.transmitCallNode(context.Background(), node); err != nil {
		return err
	}
	e.c.log.Info().Str("call_id", callID).Int("state", state).Msg("told the group call about our camera")
	return nil
}

// announceCameraOffToGroup says our camera is off after a roster change in a
// group video call. The others take everyone in one to have a camera on until
// told otherwise, and show an empty blurred tile instead of the profile picture.
func (e *engine) announceCameraOffToGroup(callID string) {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk broadcast_call_status (func 12173, call_group_info.cc), run on roster changes: states 2 and 6 always go out, 1 only for a rotated camera. make_and_send_video_state_msg skips it while alone in the call.
	if len(e.connectedGroupPeers(callID)) == 0 {
		return
	}
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil || m.localVideo || m.groupUpdate == nil || m.groupUpdate.Media != "video" {
		e.mu.Unlock()
		return
	}
	to, creator := m.from, m.creator
	e.mu.Unlock()
	if err := e.sendGroupVideoState(callID, to, creator, signaling.VideoStateStopped); err != nil {
		e.c.log.Warn().Err(err).Str("call_id", callID).Msg("telling the group call our camera is off failed")
	}
}

func (e *engine) setVideoEnabled(callID string, enabled bool) error {
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil || m.call == nil || m.call.State() == CallPhaseEnded {
		e.mu.Unlock()
		return errors.New("meowcaller: call is not active")
	}
	// On an incoming 1:1 call the <accept> is deferred until the caller's
	// mute_v2; a video-state stanza racing ahead of it is out-of-sequence for
	// the peer. Park the request and let sendAccept apply it.
	if !m.group && m.direction == CallDirectionIncoming && !m.acceptSent {
		v := enabled
		m.pendingVideoEnable = &v
		e.mu.Unlock()
		e.c.log.Info().Str("call_id", callID).Bool("enabled", enabled).Msg("video enable deferred until accept is sent")
		return nil
	}
	m.setLocalVideo(enabled)
	m.videoGate = false
	to, creator, sender := m.from, m.creator, m.videoTx
	group := m.group
	e.mu.Unlock()

	if sender != nil {
		if enabled {
			sender.enable(false)
		} else {
			sender.disable()
		}
	}
	var err error
	if group {
		transition := signaling.VideoStateStopped
		if enabled {
			transition = signaling.VideoStateUpgradeRequestV2
		}
		err = e.sendGroupVideoState(callID, to, creator, transition)
	} else {
		state, dec := signaling.VideoStateDisabled, ""
		if enabled {
			state, dec = signaling.VideoStateEnabled, signaling.VideoStateDecH264
		}
		err = e.transmitCallNode(context.Background(), e.videoStateNode(signaling.VideoStateParams{
			CallID: callID, To: to, CallCreator: creator,
			State: state, Dec: dec,
		}))
	}
	if err == nil || !enabled {
		return err
	}

	e.mu.Lock()
	if current := e.calls[callID]; current == m {
		current.setLocalVideo(false)
	}
	e.mu.Unlock()
	if sender != nil {
		sender.disable()
	}
	return err
}

func (e *engine) setVideoOrientation(callID string, orientation int) error {
	if orientation < 0 || orientation > 3 {
		return fmt.Errorf("meowcaller: video orientation %d is outside 0..3", orientation)
	}
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil || m.call == nil || m.call.State() == CallPhaseEnded {
		e.mu.Unlock()
		return errors.New("meowcaller: call has no active video media")
	}
	// Same deferral as the camera toggle: while the accept (and any parked
	// enable) hasn't gone out, hold the orientation and let sendAccept apply
	// it in order.
	if !m.group && m.direction == CallDirectionIncoming && !m.acceptSent {
		v := orientation
		m.pendingVideoOrientation = &v
		e.mu.Unlock()
		e.c.log.Info().Str("call_id", callID).Int("orientation", orientation).Msg("video orientation deferred until accept is sent")
		return nil
	}
	if !m.localVideo {
		e.mu.Unlock()
		return errors.New("meowcaller: call has no active video media")
	}
	to, creator, sender := m.from, m.creator, m.videoTx
	e.mu.Unlock()
	// The stanza announces the rotation, but receivers render by the in-band
	// CVO bits on each packet — both must carry the same value.
	if sender != nil {
		sender.setOrientation(orientation)
	}
	node := e.videoStateNode(signaling.VideoStateParams{
		CallID: callID, To: to, CallCreator: creator,
		State: signaling.VideoStateEnabled, DeviceOrientation: &orientation,
	})
	return e.transmitCallNode(context.Background(), node)
}

// placeCall resolves target to a LID, builds and sends the <offer>, registers the Call,
// and returns it; media starts when the peer answers and the relay endpoint arrives.
func (e *engine) placeCall(ctx context.Context, target string, opts CallOptions) (*Call, error) {
	cli := e.c.wa
	self := cli.Store.GetLID()
	if self.IsEmpty() {
		return nil, errors.New("meowcaller: no own LID on this session")
	}
	peerLID, err := resolvePeerLID(ctx, cli, target)
	if err != nil {
		return nil, err
	}
	e.c.log.Info().Str("peer_lid", peerLID.String()).Str("self_lid", self.String()).Msg("resolved peer LID")

	devices, err := cli.GetUserDevices(ctx, []types.JID{peerLID})
	if err != nil {
		return nil, fmt.Errorf("device discovery: %w", err)
	}
	devices = capCallDevices(devices, e.c.log)
	if len(devices) == 0 {
		return nil, fmt.Errorf("peer %s has no devices (unreachable / not on WhatsApp)", peerLID)
	}

	var callKey [32]byte
	if _, err := rand.Read(callKey[:]); err != nil {
		return nil, err
	}
	deviceKeys, needIdentity := e.sealOfferCallKey(ctx, devices, callKey[:])

	// pkmsg offers must carry our signed device identity so the peer can verify the new
	// session; the server drops the offer (no ack) otherwise.
	var deviceIdentity []byte
	if needIdentity {
		deviceIdentity, err = proto.Marshal(cli.Store.Account)
		if err != nil {
			return nil, fmt.Errorf("marshal device identity: %w", err)
		}
	}

	// Include the peer's privacy token when we have one (the server requires it to
	// place a call to a contact with privacy enabled).
	var privacyToken []byte
	if pt, err := cli.Store.PrivacyTokens.GetPrivacyToken(ctx, peerLID); err == nil && pt != nil {
		privacyToken = pt.Token
	}

	callID := newCallID()
	e.mu.Lock()
	offerRates := append([]string{"8000"}, signaling.AudioRates(e.lastMaxAudioRate)...)
	e.mu.Unlock()
	offer := signaling.BuildOffer(&signaling.OfferParams{
		AudioRates:     offerRates,
		CallID:         callID,
		To:             peerLID,
		CallCreator:    self,
		DeviceKeys:     deviceKeys,
		PrivacyToken:   privacyToken,
		Capability:     signaling.CapabilityOffer,
		DeviceIdentity: deviceIdentity,
		Video:          opts.Video,
	})
	// The builder leaves the <call> stanza id to the I/O layer; without it the server
	// can't route/ack the offer, so it never reaches the callee.
	offer.Attrs["id"] = cli.GenerateMessageID()

	call := &Call{eng: e, id: callID, peer: peerLID, phase: CallPhaseCalling}

	e.mu.Lock()
	m := e.entry(callID)
	m.call = call
	m.callKey = callKey[:]
	m.selfLID = self.String()
	m.peerLID = peerLID.String()
	m.creator = self
	m.from = peerLID
	m.direction = CallDirectionOutgoing
	m.offeredDevices = append([]types.JID(nil), devices...)
	m.offerRates = offerRates
	m.peerBareJID = peerLID
	m.ownAudioBits = signaling.AudioRateBits(offerRates)
	m.setLocalVideo(opts.Video)
	m.remoteVideo = opts.Video
	m.inviteSelfDevice = groupCallDevice{
		JID: self, CapabilityVersion: 1,
		Capability: append([]byte(nil), signaling.CapabilityOffer...),
	}
	e.mu.Unlock()

	e.c.diag.Emit("keying", map[string]any{
		"call_id": callID, "direction": "out", "self_lid": self.String(),
		"peer_lid": peerLID.String(), "device_count": len(deviceKeys),
		"call_key_hex": hex.EncodeToString(callKey[:]),
	})

	if err := cli.DangerousInternals().SendNode(ctx, offer); err != nil {
		e.finishCall(callID, "offer_failed")
		return nil, fmt.Errorf("send offer: %w", err)
	}
	e.c.log.Info().Str("call_id", callID).Bool("video", opts.Video).Msg("offer sent; media starts when the relay endpoint arrives")
	e.c.diag.Emit("meta", map[string]any{"event": "offer_sent", "call_id": callID, "peer_lid": peerLID.String(), "direction": "out", "video": opts.Video})
	if CallerRingTimeout > 0 {
		e.mu.Lock()
		m.offerSentAt = time.Now()
		m.ringTimer = time.AfterFunc(CallerRingTimeout, func() { e.endUnanswered(call) })
		e.mu.Unlock()
	}
	return call, nil
}

// CallerRingTimeout is how long a call we placed rings before we give up on it
// when nobody has answered. The server's voip_settings caller_timeout replaces
// it once the offer ack arrives; 90 s is WA Web's default for that setting.
// Zero turns the timer off.
var CallerRingTimeout = 90 * time.Second

// CalleeRingTimeout is how long an incoming call rings here before it is
// dropped as missed when the caller's terminate never reaches this device
// (WA Web's callee ringing timeout). Zero turns the timer off.
var CalleeRingTimeout = 60 * time.Second

// applyCallerTimeout moves the caller timeout of a ringing 1:1 call we placed
// to the server's caller_timeout, counted from when the offer went out.
// e.mu must be held.
func (e *engine) applyCallerTimeout(m *engineCall, seconds int, callID string) {
	// Source of truth: WA Web WAWebVoipHandleNativeCallEvent ("voip: setting caller timeout for outgoing call", options.caller_timeout, default 90 s).
	if seconds <= 0 || m.ringTimer == nil || m.group || m.direction != CallDirectionOutgoing {
		return
	}
	timeout := time.Duration(seconds) * time.Second
	remaining := max(time.Until(m.offerSentAt.Add(timeout)), 0)
	m.ringTimer.Reset(remaining)
	e.c.log.Debug().Str("call_id", callID).Int("caller_timeout_s", seconds).Msg("caller timeout set from voip_settings")
}

// unansweredTerminate builds the <terminate> for a 1:1 call we placed that
// nobody answered, fanned out to every device the offer rang.
func unansweredTerminate(m *engineCall, callID string, reason *string) waBinary.Node {
	// Source of truth: wasm fanout_terminate_if_peer_is_md (func 13855, offer.cc).
	to := m.from
	var devices []types.JID
	if !m.peerBareJID.IsEmpty() && len(m.offeredDevices) > 0 {
		to, devices = m.peerBareJID, m.offeredDevices
	}
	return signaling.BuildTerminate(&signaling.TerminateParams{
		CallID: callID, To: to, CallCreator: m.creator, Reason: reason, TargetDevices: devices,
	})
}

// armCalleeRingTimeout starts the callee ringing timeout for an incoming call.
func (e *engine) armCalleeRingTimeout(m *engineCall, call *Call) {
	// Source of truth: WA Web WAWebVoipHandleNativeCallEvent ("voip: callee ringing timeout set").
	if CalleeRingTimeout <= 0 {
		return
	}
	e.mu.Lock()
	m.ringTimer = time.AfterFunc(CalleeRingTimeout, func() { e.endRingingIncoming(call) })
	e.mu.Unlock()
}

// endRingingIncoming drops an incoming call that is still ringing once the
// callee ringing timeout passes, telling a 1:1 caller it timed out.
func (e *engine) endRingingIncoming(call *Call) {
	// Source of truth: WA Web WAWebVoipHandleNativeCallEvent ("voip: callee ringing timeout fired", 60 s in CallState.ReceivedCall).
	if call == nil || call.State() != CallPhaseRinging {
		return
	}
	m := e.lookup(call.id)
	if m == nil {
		return
	}
	e.mu.Lock()
	answered, group := m.answered, m.group
	to, creator := m.from, m.creator
	e.mu.Unlock()
	if answered {
		return
	}
	e.c.log.Info().Str("call_id", call.id).Msg("incoming call rang out; ending it as missed")
	e.finishCall(call.id, "timeout")
	if group {
		return
	}
	reason := "timeout"
	term := signaling.BuildTerminate(&signaling.TerminateParams{CallID: call.id, To: to, CallCreator: creator, Reason: &reason})
	term.Attrs["id"] = e.nextCallNodeID()
	if err := e.transmitCallNode(context.Background(), term); err != nil {
		e.c.log.Warn().Err(err).Str("call_id", call.id).Msg("send ring timeout terminate failed")
	}
}

// endUnanswered hangs up a call we placed that nobody picked up, telling the
// callee's devices it timed out so they stop ringing.
func (e *engine) endUnanswered(call *Call) {
	if call == nil || call.State() == CallPhaseEnded || call.isPeerAccepted() {
		return
	}
	m := e.lookup(call.id)
	if m == nil || m.group {
		return
	}
	reason := "timeout"
	e.mu.Lock()
	term := unansweredTerminate(m, call.id, &reason)
	e.mu.Unlock()
	term.Attrs["id"] = e.nextCallNodeID()
	e.c.log.Info().Str("call_id", call.id).Msg("nobody answered; ending the call as timed out")
	e.finishCall(call.id, "timeout")
	if err := e.transmitCallNode(context.Background(), term); err != nil {
		e.c.log.Warn().Err(err).Str("call_id", call.id).Msg("send timeout terminate failed")
	}
}

// onOffer handles an inbound <offer> event: it decrypts the callKey, captures any relay
// data, registers the Call in the Ringing phase, sends the <preaccept> eagerly (a
// preparation step, independent of the later Answer/Reject), and fires the
// OnIncomingCall listener. Only the <accept> is deferred to Answer.
func (e *engine) onOffer(ev *events.CallOffer) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/33854919e64bdd4b053054ac9764d8fc63027b57/datasheets/voip-group-invite-accept.md#L28-L40
	groupSnapshot, isGroup, groupErr := signaling.ParseGroupInviteSnapshot(ev.Data)
	if groupErr != nil {
		e.c.log.Warn().Err(groupErr).Str("call_id", ev.CallID).Msg("parse inbound group offer failed")
		return
	}
	// An ended group call's offer with a <terminate_hint> only updates the
	// call log: WA's engine ends the call's joinable entry from it.
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj preprocess_offer_for_ended_call (func 13712) -> send_update_joinable_call_log_event_from_offer_terminate_hint
	if ev.Ended {
		e.c.log.Info().Str("call_id", ev.CallID).Msg("offer for an ended group call; no longer joinable")
		e.forgetJoinable(ev.CallID, "ended_offer")
		return
	}
	var group *groupCallUpdate
	if isGroup {
		update := groupCallUpdateFromSignaling(*groupSnapshot)
		group = &update
	}
	if ignore := e.ignoreOffer.Load(); ignore != nil && (*ignore)(ev) {
		e.c.log.Info().Str("call_id", ev.CallID).Msg("offer ignored by the app")
		return
	}
	// Someone can wave from the voice chat we are in, so a silent offer for the
	// current call still goes through.
	if why := e.repeatedOffer(ev.CallID, group); why != "" && !(why == "current_call" && isSilentOffer(ev.Data)) {
		e.c.log.Info().Str("call_id", ev.CallID).Str("why", why).Msg("ignoring repeated offer")
		return
	}
	// An offer the server held past WA's expiry (90 s, 45 s for a group call)
	// is only logged as missed, whether it came live or from the offline queue
	// on reconnect. whatsmeow sends no preaccept for it either, so there is
	// nothing here to answer. A group call may still be going on, though, so
	// it can be joined.
	// Source of truth: WA Web WAWebVoipCallOfferRingWindow canCallOfferStillRing
	// Source of truth: WA Web VoIP wasm 42d4208f wa_call_is_offer_expired (func 12724, message_utils.cc)
	if ev.OfferExpired(isGroup) {
		e.c.log.Info().Str("call_id", ev.CallID).Bool("offline", ev.Offline).Dur("queued", ev.Queued).
			Msg("ignoring offer held past its expiry")
		if isGroup {
			e.noteOfflineJoinable(ev, *group, offerIsVoiceChat(ev.Data))
		}
		return
	}
	// A silent offer (<silence reason=...>) never rings: vc_init says a voice
	// chat started, vc_wave/vc_wave_all and wave say someone wants us to join,
	// privacy that the caller is silenced.
	// WA's engine turns it into a missed-call or wave event and never
	// preaccepts it; the server answers a preaccept with error 403 and a
	// terminate. The call can still be joined.
	if isSilentOffer(ev.Data) {
		if !isGroup {
			reason, _ := signaling.OfferSilence(ev.Data)
			e.c.log.Info().Str("call_id", ev.CallID).Str("reason", reason).Msg("silent offer; not ringing")
			return
		}
		voiceChat := offerIsVoiceChat(ev.Data)
		e.c.log.Info().Str("call_id", ev.CallID).Bool("voice_chat", voiceChat).
			Msg("silent group offer; recording it as joinable")
		e.noteOfflineJoinable(ev, *group, voiceChat)
		e.notifyWave(ev)
		return
	}
	if isGroup {
		e.onGroupOffer(ev, *group)
		return
	}

	// A "call ended" notification arrives offer-shaped, carrying is_call_ended/
	// terminate_reason (e.g. accepted_elsewhere). It is not a live call — engaging it
	// (preaccept/accept) just earns an "accept error 500". Ignore it.
	oag := ev.Data.AttrGetter()
	if _, hinted := ev.Data.GetOptionalChildByTag("terminate_hint"); hinted ||
		oag.OptionalString("is_call_ended") == "1" || oag.OptionalString("terminate_reason") != "" {
		e.c.log.Warn().Str("call_id", ev.CallID).Msg("ignoring already-ended offer; not a live call")
		return
	}

	// whatsmeow's own call.go already decrypted this offer's callKey before
	// dispatching CallOffer (it needs it to send the eager preaccept). Reuse
	// that instead of decrypting the same Signal-encrypted ciphertext again:
	// session decryption advances the ratchet and isn't repeatable, so a
	// second decrypt of identical ciphertext fails with "old counter" and
	// silently drops every incoming call.
	callKey := ev.CallKey
	if ev.NoKey || len(callKey) == 0 {
		e.c.log.Warn().Str("call_id", ev.CallID).Msg("offer carried no callKey")
		return
	}
	e.c.log.Info().Int("key_bytes", len(callKey)).Str("call_id", ev.CallID).Msg("decrypted inbound callKey")
	e.c.diag.Emit("keying", map[string]any{
		"call_id": ev.CallID, "direction": "in", "from": ev.From.String(),
		"call_key_hex": hex.EncodeToString(callKey),
	})

	peer := ev.CallCreator
	if peer.IsEmpty() {
		peer = ev.From
	}
	e.c.diag.Emit("meta", map[string]any{
		"event": "offer_received", "call_id": ev.CallID,
		"from": ev.From.String(), "peer": peer.String(),
	})
	call := &Call{eng: e, id: ev.CallID, peer: peer, phase: CallPhaseRinging}
	call.setPeerPlatform(ev.RemotePlatform)

	e.mu.Lock()
	m := e.entry(ev.CallID)
	m.call = call
	m.callKey = callKey
	m.selfLID = e.c.wa.Store.GetLID().String()
	m.peerLID = peer.String()
	m.creator = ev.CallCreator
	m.from = ev.From
	m.direction = CallDirectionIncoming
	m.offerMetadata = findChild(ev.Data, "metadata") != nil
	m.joinable = m.joinable || ev.Data.AttrGetter().OptionalString("joinable") == "1"
	// A <video> child marks a call that starts with both video directions enabled.
	isVideo := signaling.OfferHasVideo(ev.Data)
	m.setLocalVideo(isVideo)
	m.remoteVideo = isVideo
	m.inviteSelfDevice = groupCallDevice{
		JID: e.c.wa.Store.GetLID(), CapabilityVersion: 1,
		Capability: append([]byte(nil), signaling.CapabilityOffer...),
	}
	if device, ok := inviteDeviceCapability(ev.From, ev.Data); ok {
		m.invitePeerDevice = device
	}
	if r := findRelay(ev.Data); r != nil {
		m.relay = parseRelayData(r)
		if !m.relay.peerJID.IsEmpty() {
			m.peerLID = m.relay.peerJID.String()
		}
	}
	e.applyVoipSettingsCodec(m, ev.Data, ev.CallID)
	e.mu.Unlock()
	if isVideo {
		e.c.log.Info().Str("call_id", ev.CallID).Msg("inbound call advertises video")
	}

	// Preaccept eagerly: it is a preparation step, done independently of the later
	// Answer/Reject decision. It keeps the offer alive and joins the relay election while
	// the integrator decides — even a call the user goes on to decline has usually already
	// been preaccepted.
	if err := e.sendPreaccept(ev.CallID, ev.From, ev.CallCreator, isVideo); err != nil {
		e.c.log.Warn().Err(err).Str("call_id", ev.CallID).Msg("preaccept failed")
	}

	e.armCalleeRingTimeout(m, call)
	if fn := e.c.incomingCallHandler(); fn != nil {
		fn(call)
	}
}

// IsSilentOffer reports whether WhatsApp shows an offer without ringing: its
// <silence> reason is one that never rings, or it is lightweight="1" with a
// <silence> child.
func IsSilentOffer(offer *waBinary.Node) bool { return isSilentOffer(offer) }

func isSilentOffer(offer *waBinary.Node) bool {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/wasm.lock.json#L1-L4
	// Source of truth: WA Web WAWebVoipCallOfferRingWindow canCallOfferStillRing
	if offer == nil {
		return false
	}
	reason, _ := signaling.OfferSilence(offer)
	if signaling.SilenceNeverRings(reason) {
		return true
	}
	if offer.AttrGetter().OptionalString("lightweight") != "1" {
		return false
	}
	_, ok := offer.GetOptionalChildByTag("silence")
	return ok
}

func (e *engine) onGroupOffer(ev *events.CallOffer, update groupCallUpdate) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/33854919e64bdd4b053054ac9764d8fc63027b57/datasheets/voip-group-invite-accept.md#L28-L40
	peer := ev.CallCreator
	if peer.IsEmpty() {
		peer = ev.From
	}
	call := &Call{eng: e, id: ev.CallID, peer: peer, phase: CallPhaseRinging}
	isVideo := signaling.OfferHasVideo(ev.Data)
	e.mu.Lock()
	m := e.entry(ev.CallID)
	m.call = call
	m.selfLID = e.c.wa.Store.GetLID().String()
	m.peerLID = peer.String()
	m.creator = ev.CallCreator
	if m.creator.IsEmpty() {
		m.creator = peer
	}
	m.from = types.NewJID(ev.CallID, "call")
	m.direction = CallDirectionIncoming
	m.group = true
	m.setLocalVideo(isVideo)
	m.remoteVideo = isVideo
	creator := m.creator
	// The group offer's voip_settings say whether the call uses MLow
	// (use_mlow_codec_v1); without this a group call always sent MLow.
	e.applyVoipSettingsCodec(m, ev.Data, ev.CallID)
	e.mu.Unlock()
	e.applyGroupUpdate(update)

	preaccept, err := signaling.BuildActiveGroupPreaccept(
		ev.CallID,
		creator,
		e.nextCallNodeID(),
		isVideo,
	)
	if err != nil {
		e.c.log.Warn().Err(err).Str("call_id", ev.CallID).Msg("build group preaccept failed")
		return
	}
	if err = e.transmitCallNode(context.Background(), preaccept); err != nil {
		// The preaccept only prepares the call; it rings without it, as a 1:1 call does.
		e.c.log.Warn().Err(err).Str("call_id", ev.CallID).Msg("send group preaccept failed")
	} else {
		e.c.log.Info().Str("call_id", ev.CallID).Bool("video", isVideo).Msg("active group invite preaccepted")
	}
	e.armCalleeRingTimeout(m, call)
	if fn := e.c.incomingCallHandler(); fn != nil {
		fn(call)
	}
}

// sendPreaccept sends the <preaccept> for an inbound call — a preparation step done
// eagerly when the offer arrives (see onOffer), independent of the later Answer/Reject
// decision. Video calls also advertise the H.264 decoder before the final accept.
func (e *engine) sendPreaccept(callID string, to, creator types.JID, video bool) error {
	rates := e.ownAnswerRates(callID)
	pre := signaling.BuildPreaccept(
		callID,
		to,
		creator,
		e.c.wa.DangerousInternals().GenerateRequestID(),
		rates,
		video,
	)
	if err := e.c.wa.DangerousInternals().SendNode(context.Background(), pre); err != nil {
		return fmt.Errorf("send preaccept: %w", err)
	}
	e.c.log.Info().Str("call_id", callID).Msg("preaccepted (preparation; awaiting Answer/Reject)")
	return nil
}

// ownAnswerRates is the <audio rate> list our preaccept and accept carry:
// 16000, plus the super-wideband rates when this call's <voip_settings> turned
// them on. It records them as our side of the rate negotiation.
func (e *engine) ownAnswerRates(callID string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.calls[callID]
	if m == nil {
		return signaling.AudioRates(SampleRate)
	}
	rates := signaling.AudioRates(m.maxAudioRate)
	m.ownAudioBits = signaling.AudioRateBits(rates)
	e.resolveAudioRate(m, callID)
	return rates
}

// answer accepts an inbound call. The <preaccept> was already sent eagerly when the offer
// arrived, so Answer commits to the call, brings media up, and sends the callee's own
// <mute_v2> (announcing its initial unmuted state) immediately followed by <accept> —
// mirroring what a real WhatsApp Web client does on answer. mute_v2 is not a signal the
// callee waits to receive from the caller: reference capture of a genuine WA Web session
// answering a call shows it sending mute_v2 and accept back-to-back, unprompted, with no
// mute_v2 from the peer beforehand (see diag/captures). An earlier version of this code
// waited for the caller's mute_v2 to trigger accept, which WhatsApp Web callers never
// send, permanently stranding the call; a 3s fallback timer patched the symptom without
// fixing the wrong premise.
func (e *engine) answer(c *Call) error {
	m := e.lookup(c.id)
	if m == nil {
		return fmt.Errorf("meowcaller: unknown call %s", c.id)
	}
	e.mu.Lock()
	again := m.answered
	m.answered = true
	e.mu.Unlock()
	if again {
		e.c.log.Debug().Str("call_id", c.id).Msg("call already answered; ignoring Answer")
		return nil
	}
	if m.group {
		e.mu.Lock()
		creator, video := m.creator, m.localVideo || m.remoteVideo
		e.mu.Unlock()
		if err := e.sendGroupAccept(c.id, creator, video); err != nil && !e.onceConnected(c.id, "accept", func() error {
			return e.sendGroupAccept(c.id, creator, video)
		}, e.stillAnswered(m, c)) {
			e.mu.Lock()
			m.answered = false
			e.mu.Unlock()
			return err
		}
		c.setPhase(CallPhaseConnecting)
		e.maybeStartMedia(c.id)
		return nil
	}
	e.mu.Lock()
	m.acceptPending = true
	to, creator := m.from, m.creator
	e.mu.Unlock()

	c.setPhase(CallPhaseConnecting)
	e.maybeStartMedia(c.id)

	if err := e.sendMuteAndAccept(c, to, creator); err != nil {
		e.onceConnected(c.id, "accept", func() error {
			e.mu.Lock()
			m.acceptPending = true
			e.mu.Unlock()
			return e.sendMuteAndAccept(c, to, creator)
		}, e.stillAnswered(m, c))
	}
	return nil
}

func (e *engine) sendMuteAndAccept(c *Call, to, creator types.JID) error {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/src/voip/facade.rs#L3870-L3875
	mute := signaling.BuildMuteV2(c.id, to, creator, muteStateAttr(c.IsMuted()))
	if e.muteBroadcast(c.id) {
		signaling.MarkMuteV2Broadcast(&mute)
	}
	mute.Attrs["id"] = e.c.wa.DangerousInternals().GenerateRequestID()
	if err := e.transmitCallNode(context.Background(), mute); err != nil {
		e.c.log.Warn().Err(err).Str("call_id", c.id).Msg("send own mute_v2 failed")
	}
	return e.sendAccept(c.id, to, creator)
}

// stillAnswered reports whether c is still the call that m was when answered.
func (e *engine) stillAnswered(m *engineCall, c *Call) func() bool {
	return func() bool { return e.lookup(c.id) == m && c.State() != CallPhaseEnded }
}

// sendGroupAccept sends the immediate acceptance of an active-call invite to the call.
func (e *engine) sendGroupAccept(callID string, creator types.JID, video bool) error {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/676ebee3eca513b5348fab36cae5c560cc791238/datasheets/voip-group-invite-accept.md#L26-L45
	accept, err := signaling.BuildActiveGroupAccept(callID, creator, e.nextCallNodeID(), video)
	if err != nil {
		return err
	}
	if err = e.transmitCallNode(context.Background(), accept); err != nil {
		return fmt.Errorf("meowcaller: send group accept: %w", err)
	}
	return nil
}

// sendAccept sends the callee <accept> (once), in the WA-Web format (metadata +
// single rate — the peer keeps the call alive with this; capability+both-rates fails).
func (e *engine) sendAccept(callID string, to, creator types.JID) error {
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil || !m.acceptPending {
		e.mu.Unlock()
		return nil
	}
	isVideo := m.localVideo || m.remoteVideo
	m.acceptPending = false
	var metadata waBinary.Attrs
	if m.offerMetadata {
		metadata = waBinary.Attrs{"peer_abtest_bucket_id_list": m.abtestBuckets}
	}
	e.mu.Unlock()

	// The answer looks like an official client's whatever codec the call is on:
	// no <capability> (the preaccept carried it) and no <voip_settings>. An
	// accept that carried <voip_settings> (whatsapp-rust #1050's standard-Opus
	// answer) was dropped by the server on 2026-11-14: never acked, never
	// relayed to our other devices, so the caller kept ringing until our phone
	// rejected it. The codec is the call's voip_settings, which both ends get
	// from the server.
	accept := signaling.BuildAccept(&signaling.AcceptParams{
		CallID: callID, To: to, CallCreator: creator,
		AudioRates: e.ownAnswerRates(callID),
		Metadata:   metadata,
		Video:      isVideo,
	})
	accept.Attrs["id"] = e.c.wa.DangerousInternals().GenerateRequestID()
	if err := e.transmitCallNode(context.Background(), accept); err != nil {
		e.c.log.Error().Err(err).Str("call_id", callID).Msg("send accept failed")
		return fmt.Errorf("meowcaller: send accept: %w", err)
	}
	e.c.log.Info().Str("call_id", callID).Bool("video", isVideo).Msg("accepted")

	// The accept is on the wire; release any camera toggle that arrived early.
	e.mu.Lock()
	var pending *bool
	var pendingOrientation *int
	if current := e.calls[callID]; current == m {
		current.acceptSent = true
		pending = current.pendingVideoEnable
		current.pendingVideoEnable = nil
		pendingOrientation = current.pendingVideoOrientation
		current.pendingVideoOrientation = nil
	}
	e.mu.Unlock()
	if pending != nil {
		if err := e.setVideoEnabled(callID, *pending); err != nil {
			e.c.log.Warn().Err(err).Str("call_id", callID).Msg("deferred video enable failed")
		}
	}
	if pendingOrientation != nil {
		if err := e.setVideoOrientation(callID, *pendingOrientation); err != nil {
			e.c.log.Warn().Err(err).Str("call_id", callID).Msg("deferred video orientation failed")
		}
	}
	return nil
}

// reject declines an inbound call. Once it was answered there is nothing to
// decline: the call is ended with a <terminate>, as WA Web's end-call button
// does for a call that is connecting.
func (e *engine) reject(c *Call, reason string) error {
	m := e.lookup(c.id)
	to, creator := c.peer, c.peer
	if m != nil {
		e.mu.Lock()
		answered := m.answered
		e.mu.Unlock()
		if answered {
			return e.hangup(c)
		}
		to, creator = m.from, m.creator
	}
	rej := signaling.BuildRejectWithReason(c.id, to, creator, reason)
	rej.Attrs["id"] = e.nextCallNodeID()
	e.finishCall(c.id, "rejected")
	send := func() error { return e.transmitCallNode(context.Background(), rej) }
	if err := send(); err != nil && !e.onceConnected(c.id, "reject", send, nil) {
		return fmt.Errorf("send reject: %w", err)
	}
	return nil
}

// hangup ends a call (either direction) and tears down its media.
func (e *engine) hangup(c *Call) error {
	return e.hangupWithReason(c, "hangup")
}

// hangupWithReason leaves the call like hangup, reporting reason to OnEnd.
func (e *engine) hangupWithReason(c *Call, reason string) error {
	m := e.lookup(c.id)
	to, creator := c.peer, c.peer
	if m != nil {
		to, creator = m.from, m.creator
	}
	term := signaling.BuildTerminate(&signaling.TerminateParams{CallID: c.id, To: to, CallCreator: creator, Durations: e.callDurations(m, c)})
	if m != nil && !m.group && m.direction == CallDirectionOutgoing && !c.isPeerAccepted() {
		// Nobody answered yet, so every device the offer rang is still ringing.
		e.mu.Lock()
		term = unansweredTerminate(m, c.id, nil)
		e.mu.Unlock()
	}
	term.Attrs["id"] = e.nextCallNodeID()
	if c.State() == CallPhaseWaitingRoom && m != nil && !m.creator.IsEmpty() {
		// A waiting user is not a member yet; WA's engine leaves with waiting_room_leave.
		term = signaling.BuildWaitingRoomLeave(c.id, m.creator, e.nextCallNodeID())
	}
	e.finishCall(c.id, reason)
	send := func() error { return e.transmitCallNode(context.Background(), term) }
	if err := send(); err != nil && !e.onceConnected(c.id, "terminate", send, nil) {
		return fmt.Errorf("send terminate: %w", err)
	}
	return nil
}

// onRelay records relay data from a relaylatency/transport/ack stanza and starts media
// once both the callKey and the relay endpoint are known.
func (e *engine) onRelay(callID string, data *waBinary.Node) {
	r := findRelay(data)
	if r == nil {
		return
	}
	rd := parseRelayData(r)
	var rekeyPeer func(string) error
	var peerLID string
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil {
		e.mu.Unlock()
		return
	}
	m.joinable = m.joinable || r.AttrGetter().OptionalString("joinable") == "1"
	rd.edgerayDTLSActive = m.edgerayDTLSActive
	m.relay = rd
	if !rd.peerJID.IsEmpty() {
		peerLID = rd.peerJID.String()
		if peerLID != m.peerLID {
			m.peerLID = peerLID
			rekeyPeer = m.rekeyPeer
		}
	}
	e.mu.Unlock()
	if rekeyPeer != nil {
		if err := rekeyPeer(peerLID); err != nil {
			e.c.log.Warn().Err(err).Str("call_id", callID).Str("peer_lid", peerLID).
				Msg("failed to rekey media to relay-elected peer")
		} else {
			e.c.log.Info().Str("call_id", callID).Str("peer_lid", peerLID).
				Msg("rekeyed media to relay-elected peer")
		}
	}
	e.maybeStartMedia(callID)
}

// notePeerDownlink keeps the downlink bandwidth the peer reports in a
// <te dl_bw> of its relaylatency (WhatsApp sends one when the call's video
// starts), for our video sender to start from.
func (e *engine) notePeerDownlink(m *engineCall, ev *events.CallRelayLatency, rl *waBinary.Node) {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj func 6111 ("wa_one_side_bwe_set_peer_initial_bandwidth ... dl_bw_bps") and func 12281 (parses te dl_bw)
	e.mu.Lock()
	call, self := m.call, m.selfLID
	e.mu.Unlock()
	if call == nil || ev.From.User == "" || strings.HasPrefix(self, ev.From.User+":") || strings.HasPrefix(self, ev.From.User+"@") {
		return
	}
	for _, te := range rl.GetChildren() {
		if te.Tag != "te" {
			continue
		}
		if bps := attrUint(&te, "dl_bw"); bps > 0 {
			call.stats.peerDownlinkBps.Store(uint64(bps))
			e.c.log.Info().Str("call_id", ev.CallID).Uint32("dl_bw_bps", bps).Msg("peer reported its downlink bandwidth")
			return
		}
	}
}

// onRelayLatency answers the caller's relaylatency probes (the callee's half of the
// relay election). It does NOT send the accept — that is deferred until <mute_v2>.
func (e *engine) onRelayLatency(ev *events.CallRelayLatency) {
	m := e.lookup(ev.CallID)
	if m == nil {
		return
	}
	rl := findChild(ev.Data, "relaylatency")
	if rl == nil {
		return
	}
	e.notePeerDownlink(m, ev, rl)
	var measured []rlProbe
	for _, te := range rl.GetChildren() {
		if ag := te.AttrGetter(); te.Tag == "te" && ag.OptionalString("latency") != "" {
			measured = append(measured, rlProbe{latency: decodeLatency(ag.String("latency")), relayName: ag.OptionalString("relay_name")})
		}
	}
	e.noteGroupRelayReport(ev.CallID, ev.From, rl.AttrGetter().OptionalString("transaction-id"), measured)
	e.mu.Lock()
	linkProbe := m.group && m.link
	e.mu.Unlock()
	if linkProbe {
		e.answerLinkRelayLatency(ev, rl)
		return
	}
	if m.direction != CallDirectionIncoming {
		return
	}
	// Only endorse relays we can actually receive on. The caller's probes
	// routinely include its own nearest edge, which is absent from the offer
	// and holds no tokens for us; echoing that entry back tells the caller both
	// sides reach it, the election picks it, and the caller's media moves to a
	// relay we were never connected to.
	e.mu.Lock()
	offered := map[string]bool{}
	if m.relay != nil {
		for i := range m.relay.endpoints {
			if name := m.relay.endpoints[i].relayName; name != "" {
				offered[name] = true
			}
		}
	}
	// A 1:1 call that grew into a group call has the group's relay list too.
	if m.groupUpdate != nil && m.groupUpdate.Relay != nil {
		for _, ep := range m.groupUpdate.Relay.Endpoints {
			if ep.RelayName != "" {
				offered[ep.RelayName] = true
			}
		}
	}
	e.mu.Unlock()

	// Group probes name the relay transaction they measured, and WA's
	// serialize_relay_latency writes it back on the answer.
	transactionID := rl.AttrGetter().OptionalString("transaction-id")
	var probes []rlProbe
	for i := range rl.GetChildren() {
		te := &rl.GetChildren()[i]
		if te.Tag != "te" {
			continue
		}
		ag := te.AttrGetter()
		name := ag.String("relay_name")
		if len(offered) > 0 && !offered[name] {
			e.c.log.Debug().Str("call_id", ev.CallID).Str("relay_name", name).Msg("skipping latency response for relay outside the offer")
			continue
		}
		if !e.shouldAnswerRelayProbe(ev.CallID, ev.From, transactionID, name) {
			continue
		}
		probes = append(probes, rlProbe{
			latency:   decodeLatency(ag.String("latency")),
			relayName: name,
			addr:      nodeBytes(te),
		})
	}
	for _, p := range probes {
		resp := signaling.BuildRelayLatency(&signaling.RelayLatencyParams{
			CallID:        ev.CallID,
			To:            ev.From,
			CallCreator:   ev.CallCreator,
			LatencyMs:     p.latency,
			RelayName:     p.relayName,
			AddressBytes:  p.addr,
			TransactionID: transactionID,
		})
		resp.Attrs["id"] = e.nextCallNodeID()
		if err := e.transmitCallNode(context.Background(), resp); err != nil {
			e.c.log.Error().Err(err).Str("call_id", ev.CallID).Msg("send relaylatency failed")
			return
		}
	}
}

// onPreAccept records that the peer's device received and started preparing an outgoing call.
func (e *engine) onPreAccept(ev *events.CallPreAccept) {
	m := e.lookup(ev.CallID)
	if m == nil || m.direction != CallDirectionOutgoing {
		return
	}
	if m.call != nil && m.call.State() == CallPhaseCalling {
		m.call.setPhase(CallPhaseRinging)
	}
	// A preaccept from another of the peer's devices can arrive after one of
	// them answered (all of them ring). It must not replace the answering
	// device: that device is what we list for the peer when we add someone,
	// and the server builds the group roster from it.
	e.mu.Lock()
	if current := e.calls[ev.CallID]; current != nil {
		if device, ok := inviteDeviceCapability(ev.From, ev.Data); ok {
			if current.peerDevices == nil {
				current.peerDevices = make(map[types.JID]groupCallDevice)
			}
			current.peerDevices[ev.From] = device
			if !current.sentCallerTransport || ev.From == current.from {
				current.invitePeerDevice = device
			}
		}
		if current.call != nil && !current.sentCallerTransport {
			current.call.setPeerPlatform(ev.RemotePlatform)
		}
	}
	e.mu.Unlock()
	e.c.log.Info().
		Str("call_id", ev.CallID).
		Str("from", ev.From.String()).
		Str("platform", ev.RemotePlatform).
		Msg("peer preaccepted outgoing call")
	e.c.diag.Emit("meta", map[string]any{
		"event": "peer_preaccept", "call_id": ev.CallID,
		"from": ev.From.String(), "platform": ev.RemotePlatform,
	})
}

// onAccept records that the peer answered an outgoing call. Media may already be running
// from relay allocation, but inbound RTP is still what marks the call ready/active.
func (e *engine) onAccept(ev *events.CallAccept) {
	m := e.lookup(ev.CallID)
	if m == nil || m.direction != CallDirectionOutgoing {
		return
	}
	if m.call != nil && m.call.State() == CallPhaseEnded {
		return
	}
	if m.group {
		// Source of truth: https://github.com/purpshell/meowcaller/blob/676ebee3eca513b5348fab36cae5c560cc791238/datasheets/voip-group-invite-accept.md#L26-L45
		if m.call != nil && m.call.State() < CallPhaseConnecting {
			m.call.setPhase(CallPhaseConnecting)
		}
		if m.call != nil {
			m.call.markPeerAccepted()
		}
		e.c.log.Info().Str("call_id", ev.CallID).Str("from", ev.From.String()).Msg("participant accepted group call")
		e.maybeStartMedia(ev.CallID)
		return
	}
	e.mu.Lock()
	if current := e.calls[ev.CallID]; current != nil && current.sentCallerTransport &&
		!current.from.IsEmpty() && !ev.From.IsEmpty() && ev.From != current.from {
		// Source of truth: wasm handle_accept (func 13859, basic.cc): "handle_accept: ignore later accept".
		answeredBy := current.from
		e.mu.Unlock()
		e.c.log.Debug().Str("call_id", ev.CallID).Str("from", ev.From.String()).
			Str("answered_by", answeredBy.String()).Msg("ignoring later accept from another device")
		return
	}
	var rekeyPeer func(string) error
	answeringPeer := ev.From.String()
	var sendTransport bool
	var transportCreator types.JID
	if current := e.calls[ev.CallID]; current != nil {
		if !current.sentCallerTransport && !ev.From.IsEmpty() {
			current.sentCallerTransport, sendTransport = true, true
			transportCreator = ev.CallCreator
			if transportCreator.IsEmpty() {
				transportCreator = current.creator
			}
		}
		if device, ok := inviteDeviceCapability(ev.From, ev.Data); ok {
			current.invitePeerDevice = device
		} else if !ev.From.IsEmpty() {
			// Unknown stays empty: an invite naming a device that isn't in the
			// call makes the server put the wrong one in the group roster.
			current.invitePeerDevice = current.peerDevices[ev.From]
		}
		e.applyVoipSettingsCodec(current, ev.Data, ev.CallID)
		if !ev.From.IsEmpty() {
			current.from = ev.From
			answeringPeer = preferQualifiedPeer(current.peerLID, ev.From)
		}
		if answeringPeer != "" && answeringPeer != current.peerLID {
			current.peerLID = answeringPeer
			rekeyPeer = current.rekeyPeer
		}
	}
	e.mu.Unlock()
	if rekeyPeer != nil {
		if err := rekeyPeer(answeringPeer); err != nil {
			e.c.log.Warn().Err(err).Str("call_id", ev.CallID).Str("peer_lid", answeringPeer).Msg("failed to rekey media to answering device")
		} else {
			e.c.log.Info().Str("call_id", ev.CallID).Str("peer_lid", answeringPeer).Msg("rekeyed media to answering device")
		}
	}
	e.dismissOtherCalleeDevices(ev.CallID, ev.From, "accepted_elsewhere")
	if sendTransport {
		e.sendCallerTransport(ev.CallID, ev.From, transportCreator)
	}
	if m.call != nil && m.call.State() < CallPhaseConnecting {
		m.call.setPhase(CallPhaseConnecting)
	}
	if m.call != nil {
		m.call.setPeerPlatform(ev.RemotePlatform)
		m.call.markPeerAccepted()
		e.announceMuteOnAccept(m.call)
	}
	e.c.log.Info().
		Str("call_id", ev.CallID).
		Str("from", ev.From.String()).
		Str("platform", ev.RemotePlatform).
		Bool("video", m.localVideo || m.remoteVideo).
		Msg("peer accepted outgoing call")
	e.c.diag.Emit("meta", map[string]any{
		"event": "peer_accept", "call_id": ev.CallID,
		"from": ev.From.String(), "platform": ev.RemotePlatform, "video": m.localVideo || m.remoteVideo,
	})
	e.maybeStartMedia(ev.CallID)
}

func inviteDeviceCapability(device types.JID, node *waBinary.Node) (groupCallDevice, bool) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/1ebd064663ac336ff3d1fc65d9baa974148fe73e/datasheets/voip-group-participant-invite.md#L36-L72
	if device.IsEmpty() {
		return groupCallDevice{}, false
	}
	capability := findChild(node, "capability")
	if capability == nil {
		return groupCallDevice{}, false
	}
	value, ok := capability.Content.([]byte)
	if !ok || len(value) == 0 {
		return groupCallDevice{}, false
	}
	version, err := strconv.ParseUint(capability.AttrGetter().String("ver"), 10, 32)
	if err != nil {
		return groupCallDevice{}, false
	}
	return groupCallDevice{
		JID: device, CapabilityVersion: uint32(version),
		Capability: append([]byte(nil), value...),
	}, true
}

func preferQualifiedPeer(current string, signaled types.JID) string {
	if signaled.IsEmpty() {
		return current
	}
	parsed, err := types.ParseJID(current)
	if err == nil &&
		parsed.User == signaled.User &&
		parsed.Server == signaled.Server &&
		parsed.Device != 0 &&
		signaled.Device == 0 {
		return current
	}
	return signaled.String()
}

// onReject tears down a call when it is declined: an outgoing call the callee
// declined, or an incoming one we declined on another of our devices.
//
// Not every reject is a decline. On an outgoing 1:1 call, a device that can't
// decrypt the offer ("enc"), or a linked device refusing for any reason of its
// own (typically "busy", already on a call), speaks only for itself; the
// callee's other devices go on ringing. WhatsApp Web's call stack logs the
// latter as "ignoring non user reject from companion device". A "busy" from the
// callee's phone ends the call as "busy", which WhatsApp Web shows as busy.
func (e *engine) onReject(ev *events.CallReject) {
	m := e.lookup(ev.CallID)
	if m == nil {
		return
	}
	reason := rejectReason(ev.Data)
	if e.fromOtherCalleeDevice(ev.CallID, ev.From) {
		e.c.log.Info().Str("call_id", ev.CallID).Str("from", ev.From.String()).Str("reason", reason).
			Msg("ignoring reject from a device of the callee that did not answer")
		return
	}
	if m.direction == CallDirectionIncoming && e.isOwnUser(ev.From) && rejectSpeaksForOneDevice(ev.From, reason) {
		// Source of truth: WA Web VoIP wasm 42d4208f handle_accept_reject_for_callee (func 12718): a linked device that gives a reason only speaks for itself; our phone, or a plain decline, ends the call.
		e.c.log.Info().Str("call_id", ev.CallID).Str("from", ev.From.String()).Str("reason", reason).
			Msg("another linked device of ours can't take the call; still ringing")
		return
	}
	e.c.log.Info().
		Str("call_id", ev.CallID).
		Str("from", ev.From.String()).
		Str("reason", reason).
		Msg("peer rejected call")
	e.c.diag.Emit("meta", map[string]any{
		"event": "peer_reject", "call_id": ev.CallID, "from": ev.From.String(), "reason": reason,
	})
	// In an outgoing group call one invitee declining or being busy only
	// speaks for that person; WhatsApp Web logs "handleCallRejectReceived:
	// skip endCall (group)" and the call goes on for everyone else.
	if m.direction == CallDirectionOutgoing && m.group {
		e.c.log.Info().
			Str("call_id", ev.CallID).
			Str("from", ev.From.String()).
			Msg("a group invitee rejected; the group call goes on")
		return
	}
	if m.direction == CallDirectionOutgoing && !m.group && reason == signaling.RejectReasonEnc {
		go e.resendOfferOnDecryptionFailure(ev)
		return
	}
	if m.direction == CallDirectionOutgoing && !m.group && rejectSpeaksForOneDevice(ev.From, reason) {
		e.c.log.Info().
			Str("call_id", ev.CallID).
			Str("from", ev.From.String()).
			Msg("reject is from one device only; the callee's other devices keep ringing")
		return
	}
	e.dismissOtherCalleeDevices(ev.CallID, ev.From, "rejected_elsewhere")
	if reason == signaling.RejectReasonBusy {
		e.finishCall(ev.CallID, "busy")
		return
	}
	e.finishCall(ev.CallID, "rejected")
}

// rejectReason is the reason attribute of a <reject>, or "" for a plain decline.
func rejectReason(node *waBinary.Node) string {
	if node == nil {
		return ""
	}
	reason, _ := node.Attrs["reason"].(string)
	return reason
}

// rejectSpeaksForOneDevice reports whether a reject from device only says that
// device can't take the call, rather than the callee declining it.
func rejectSpeaksForOneDevice(device types.JID, reason string) bool {
	if reason == signaling.RejectReasonEnc {
		return true
	}
	return reason != "" && device.Device != 0
}

// sharesUserWithAny reports whether jid has the user and server of any device.
func sharesUserWithAny(devices []types.JID, jid types.JID) bool {
	for _, dev := range devices {
		if dev.User == jid.User && dev.Server == jid.Server {
			return true
		}
	}
	return false
}

// rlProbe is one relay candidate from a relaylatency probe.
type rlProbe struct {
	latency   uint32
	relayName string
	addr      []byte
}

// applyVoipSettingsCodec finds the <voip_settings> blob under node (an inbound
// <offer> or an outbound call <ack>), parses it, and records the selected audio
// codec on the call. Absent or unparseable settings leave the call on MLow. The
// caller holds e.mu.
func (e *engine) applyVoipSettingsCodec(m *engineCall, node *waBinary.Node, callID string) {
	// The peer's capability rides the same node on every peer-sent stanza, and it
	// gates the codec regardless of whether this one carried <voip_settings>.
	if bit, ok := peerCapabilityBit(node, signaling.CapabilityMlowCodecV1); ok {
		m.peerMlowCapability = bit
	}
	if vsNode := findChild(node, "voip_settings"); vsNode != nil {
		content, _ := vsNode.Content.([]byte)
		vs, err := signaling.ParseVoipSettings(content, e.c.log)
		if err != nil {
			e.c.log.Debug().Err(err).Str("call_id", callID).Msg("voip_settings parse failed; keeping mlow")
		} else {
			m.localCodec = selectAudioCodec(vs)
			m.maxAudioRate = vs.MaxAudioRate()
			m.p2pSettings = p2p.VoipSettings{DisableP2P: vs.DisableP2P, EnableWebP2P: vs.EnableWebP2P}
			m.abtestBuckets = vs.ABTestBuckets
			m.videoTxnSend, m.videoTxnEnforce = vs.VideoTxnSend, vs.VideoTxnEnforce
			m.edgerayDTLSActive = vs.EdgerayDTLSActive
			if m.relay != nil {
				m.relay.edgerayDTLSActive = vs.EdgerayDTLSActive
			}
			e.applyCallerTimeout(m, vs.CallerTimeout, callID)
			e.lastMaxAudioRate = m.maxAudioRate
			if m.call != nil {
				m.call.dtx.Store(vs.DTX)
				m.call.dtxStartMs.Store(int32(vs.DTXStartMs))
				m.call.audioResends.Store(int32(vs.MaxAudioResends))
				m.call.netHealthOff.Store(vs.NetHealthOff)
				m.call.netHealthSamples.Store(int32(vs.NetHealthSamples))
				m.call.netHealthMaxBanners.Store(int32(vs.NetHealthMaxBanners))
				m.call.netHealthMaxSounds.Store(int32(vs.NetHealthMaxSounds))
				if l := vs.NetHealthLimits; len(l) == 5 {
					limits := unpackNetHealthLimits(l[0], l[1], l[2], l[3], l[4])
					m.call.netHealthLimits.Store(&limits)
				}
				m.call.relayUnresponsiveMs.Store(int32(vs.RelayUnresponsiveMs))
				m.call.relayResetMs.Store(int32(vs.RelayUnresponsiveResetMs))
				m.call.pliFreezeMs.Store(int32(vs.PLIFreezeMs))
				m.call.audioNackOff.Store(vs.AudioNackOff)
				m.call.videoNackOff.Store(vs.VideoNackOff)
				m.call.audioNackMaxSeqs.Store(int32(vs.AudioNackMaxSeqs))
				m.call.audioNackMaxAgeMs.Store(int32(vs.AudioNackMaxAgeMs))
			}
			if vs.HBHWarpMIBitmap&1 != 0 {
				// We put no WARP messages on our packets, so there is still
				// nothing to sign; it's the time to start doing both.
				e.c.log.Warn().Str("call_id", callID).Int("bitmap", vs.HBHWarpMIBitmap).
					Msg("server asks for relay signatures on media that carries WARP messages")
			}
			if vs.Enable48kHzRTPClock && m.call != nil {
				m.call.peerClock48k.Store(true)
				e.c.log.Info().Str("call_id", callID).
					Msg("server asks for the 48 kHz audio RTP clock; incoming timestamps are rescaled, ours stay 16 kHz")
			}
		}
		if hq := signaling.HighQualityAudioSettings(content); len(hq) > 0 {
			e.c.log.Info().Str("call_id", callID).Strs("settings", hq).Int("max_audio_rate", m.maxAudioRate).
				Msg("HIGH-QUALITY AUDIO: the server sent settings for audio above 16 kHz wideband")
		}
	}
	if rates := peerAudioRates(node); len(rates) > 0 {
		m.peerAudioBits = signaling.AudioRateBits(rates)
		if rates := unusualAudioRates(node); len(rates) > 0 {
			e.c.log.Info().Str("call_id", callID).Strs("rates", rates).
				Msg("HIGH-QUALITY AUDIO: the peer offered an audio rate above 16 kHz")
		}
	}
	e.resolveAudioCodec(m, callID)
	e.resolveAudioRate(m, callID)
}

// resolveAudioRate settles the call's audio sampling rate: the highest rate
// both sides advertised, as WA's handle_peer_audio_caps does, and 16000 on an
// MLow call. The caller holds e.mu.
func (e *engine) resolveAudioRate(m *engineCall, callID string) {
	rate := signaling.HighestCommonAudioRate(m.ownAudioBits, m.peerAudioBits)
	if m.codec != AudioCodecOpus || m.group {
		rate = SampleRate
	}
	if m.call == nil || int(m.call.audioRate.Load()) == rate {
		return
	}
	if rate != SampleRate || m.call.audioRate.Load() != 0 {
		e.c.log.Info().Str("call_id", callID).Int("audio_rate", rate).
			Uint8("own_rates", m.ownAudioBits).Uint8("peer_rates", m.peerAudioBits).
			Msg("audio sampling rate negotiated")
	}
	m.call.audioRate.Store(int32(rate))
}

// peerAudioRates returns the rate of each <audio enc=opus> child of a
// peer-sent offer, preaccept or accept (the stanza itself or the <call>
// wrapping it).
func peerAudioRates(node *waBinary.Node) []string {
	if node == nil {
		return nil
	}
	var rates []string
	collect := func(n waBinary.Node) {
		for _, child := range n.GetChildren() {
			if child.Tag != "audio" {
				continue
			}
			ag := child.AttrGetter()
			if enc := ag.OptionalString("enc"); enc != "" && enc != "opus" {
				continue
			}
			if rate := ag.OptionalString("rate"); rate != "" {
				rates = append(rates, rate)
			}
		}
	}
	collect(*node)
	if len(rates) == 0 {
		for _, child := range node.GetChildren() {
			switch child.Tag {
			case "offer", "accept", "preaccept":
				collect(child)
			}
		}
	}
	return rates
}

// unusualAudioRates returns the <audio enc rate> entries anywhere in a call
// stanza whose rate isn't the 16000 or 8000 every WhatsApp client offers today:
// how a peer would offer audio above wideband (WA's engine negotiates the
// sampling rate, negotiated_audio_sampling_rates in the voip wasm).
func unusualAudioRates(node *waBinary.Node) []string {
	if node == nil {
		return nil
	}
	var found []string
	var walk func(n waBinary.Node, depth int)
	walk = func(n waBinary.Node, depth int) {
		if n.Tag == "audio" {
			ag := n.AttrGetter()
			if rate := ag.OptionalString("rate"); rate != "" && rate != "16000" && rate != "8000" {
				found = append(found, ag.OptionalString("enc")+"/"+rate)
			}
		}
		if depth < 4 {
			for _, child := range n.GetChildren() {
				walk(child, depth+1)
			}
		}
	}
	walk(*node, 0)
	return found
}

// peerCapabilityBit reads one capability index out of a peer-sent stanza. The
// second return is false when the node carries no <capability> at all, which is
// not evidence either way and must not overwrite what an earlier stanza said.
func peerCapabilityBit(node *waBinary.Node, index uint32) (signaling.CapabilityBit, bool) {
	if node == nil {
		return signaling.CapabilityUnknown, false
	}
	capability := findChild(node, "capability")
	if capability == nil {
		return signaling.CapabilityUnknown, false
	}
	blob, _ := capability.Content.([]byte)
	version, err := strconv.ParseUint(capability.AttrGetter().String("ver"), 10, 32)
	return signaling.CapabilityBitAt(uint32(version), err == nil, blob, index), true
}

// resolveAudioCodec folds the peer's capability into the locally-requested codec.
// The gate is a mutual AND: a peer that announces a readable capability without
// index 31 drops MLow for BOTH directions, because RTP payload type 120 carries
// either codec and the negotiation is the only thing that says which. Feeding a
// standard-Opus peer's packets to the MLow decoder silences the call both ways.
// Source of truth: https://github.com/oxidezap/whatsapp-rust/pull/1111
func (e *engine) resolveAudioCodec(m *engineCall, callID string) {
	want := m.localCodec
	if want == AudioCodecMlow && !signaling.MlowAfterPeerCapability(true, m.peerMlowCapability) {
		want = AudioCodecOpus
	}
	if want == m.codec {
		return
	}
	e.c.log.Info().
		Str("call_id", callID).
		Str("codec", want.String()).
		Str("local_codec", m.localCodec.String()).
		Int("peer_mlow_capability", int(m.peerMlowCapability)).
		Msg("selected audio codec")
	m.codec = want
	if m.call != nil {
		m.call.negotiatedOpus.Store(want == AudioCodecOpus)
	}
}

// applyGroupAckVoipSettings takes the codec from the <voip_settings> of the
// server's ack to a group call we placed or joined, so the call starts on the
// right codec instead of learning it from the first participant's packets.
// Only that child is read: the ack's <capability> nodes are the roster's,
// ours among them, not the peer's.
func (e *engine) applyGroupAckVoipSettings(callID string, ack *waBinary.Node) {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/wasm.lock.json#L1-L4
	vs := findChild(ack, "voip_settings")
	if callID == "" || vs == nil {
		return
	}
	only := &waBinary.Node{Tag: ack.Tag, Content: []waBinary.Node{*vs}}
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.calls[callID]
	if m == nil {
		e.c.log.Debug().Str("call_id", callID).Msg("group call ack voip_settings for an unknown call")
		return
	}
	e.applyVoipSettingsCodec(m, only, callID)
}

// onCallAck handles an <ack class="call"> node. For an outbound offer the relay
// allocation arrives here (whatsmeow otherwise drops the ack), which is what lets the
// caller bring up media. An error ack to the offer or accept tears the call down;
// one to anything else (a video state, a mute) only fails that stanza.
func (e *engine) onCallAck(ack *waBinary.Node) {
	ackKind := ack.AttrGetter().OptionalString("type")
	if id := ack.AttrGetter().OptionalString("id"); id != "" && (ackKind == "lobby" || ackKind == "") && e.onLobbyQueryAck(ack, id) {
		return
	}
	lobbyAnswered := (ackKind == "lobby" || ackKind == "") && e.onLobbyAck(ack)
	if lobbyAnswered && ack.AttrGetter().OptionalString("error") != "" {
		return
	}
	if ackKind == "mute_v2" {
		e.onMuteAnnounceAck(ack.AttrGetter().OptionalString("id"), ack.AttrGetter().OptionalString("error"))
	}
	if ackKind == "peer_state" || ackKind == "" {
		e.onStopRingAck(ack.AttrGetter().OptionalString("id"), ack.AttrGetter().OptionalString("error"))
	}
	var invite pendingInvite
	wasInvite := false
	if ackKind == "offer" {
		invite, wasInvite = e.settleInvite(ack.AttrGetter().OptionalString("id"))
	}
	if errCode := ack.AttrGetter().String("error"); errCode != "" {
		callID := invite.callID
		if en := findChild(ack, "error"); en != nil {
			if id := en.AttrGetter().OptionalString("call-id"); id != "" {
				callID = id
			}
		}
		ackType := ack.AttrGetter().OptionalString("type")
		if ackType == "offer" && e.onInviteOfferRefused(callID, ack, errCode) {
			return
		}
		if ackType == "offer" && e.isRetryOffer(callID, ack.AttrGetter().OptionalString("id")) {
			e.c.log.Warn().Str("call_id", callID).Str("error_code", errCode).
				Msg("server refused an offer sent again to one device; the call goes on")
			return
		}
		if wasInvite || !callAckErrorEndsCall(ackType) {
			e.c.log.Warn().Str("call_id", callID).Str("ack_type", ackType).Str("error_code", errCode).
				Msg("server refused a call stanza; call goes on")
			return
		}
		e.c.log.Warn().Str("call_id", callID).Str("ack_type", ackType).Str("error_code", errCode).Msg("call rejected by server")
		e.finishCall(callID, "server:"+errCode)
		return
	}
	groupUpdate, isGroup, groupErr := signaling.ParseInitialGroupCallAck(ack)
	if groupErr != nil {
		e.c.log.Warn().Err(groupErr).Msg("parse initial group call ack failed")
		return
	}
	if isGroup {
		// Source of truth: https://github.com/purpshell/meowcaller/blob/7cb6045001dafd2514f53e85cd8c3e419c13adbe/datasheets/voip-initial-group-call.md#L27-L33
		e.applyGroupAckVoipSettings(groupUpdate.CallID, ack)
		e.applyGroupUpdate(groupCallUpdateFromSignaling(*groupUpdate))
		return
	}
	r := findRelay(ack)
	if r == nil {
		return
	}
	callID := r.AttrGetter().String("call-id")
	if callID == "" {
		return
	}
	e.c.log.Info().Str("call_id", callID).Msg("relay allocation arrived in call ack")
	e.mu.Lock()
	if m := e.calls[callID]; m != nil {
		e.applyVoipSettingsCodec(m, ack, callID)
	}
	e.mu.Unlock()
	e.onRelay(callID, ack)
	if ack.AttrGetter().OptionalString("type") == "offer" {
		e.sendCallerRelayLatency(callID, ack)
	}
}

// onInviteOfferRefused handles an error ack to an offer sent while the call
// is already up: that offer invited someone new, and refusing it says nothing
// about the call itself. It reports whether the ack was such an invite.
func (e *engine) onInviteOfferRefused(callID string, ack *waBinary.Node, errCode string) bool {
	// Source of truth: wasm handle_offer_nack (func 13860, offer.cc): "reset group call invite state for adding %.*s".
	m := e.lookup(callID)
	if m == nil || m.call == nil || m.call.State() != CallPhaseActive {
		return false
	}
	invitee := ack.AttrGetter().OptionalJIDOrEmpty("from")
	e.c.log.Warn().Str("call_id", callID).Str("invitee", invitee.String()).Str("error_code", errCode).
		Msg("server refused the invite; call goes on")
	if fn := m.call.onInviteRefusedFn(); fn != nil {
		fn(invitee.ToNonAD(), errCode)
	}
	return true
}

// callAckErrorEndsCall reports whether an error ack of this type means the
// call itself was refused. WA's engine handles each ack type on its own
// (handle_offer_ack, handle_transfer_ack, ...) and a refused video state or
// mute leaves the call up; seen live 2026-11-27, a 403 to <video state="0">
// in a group call ended it for us while everyone else stayed.
func callAckErrorEndsCall(ackType string) bool {
	switch ackType {
	case "", "offer", "accept", "preaccept":
		return true
	}
	return false
}

// sendCallerRelayLatency announces, as the caller, the relay we dial to the callee
// devices the offer ack lists. Without it some relays never route the callee's RTP
// to us.
func (e *engine) sendCallerRelayLatency(callID string, ack *waBinary.Node) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/069bac38c0e9639ff4c4a7bac2473a3688764bc5/src/voip/facade.rs#L2379-L2412
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil || m.group || m.direction != CallDirectionOutgoing || m.relay == nil {
		e.mu.Unlock()
		return
	}
	ep := getMediaRelayEndpoint(m.relay, false)
	to, creator := m.peerBareJID, m.creator
	e.mu.Unlock()
	if ep == nil || len(ep.te2) != 6 || to.IsEmpty() {
		e.c.log.Warn().Str("call_id", callID).Msg("caller relaylatency skipped: no IPv4 relay or callee")
		return
	}
	latency := ep.c2rRTTMs
	if latency == 0 {
		latency = 40
	}
	devices := offerAckDevices(ack)
	node := signaling.BuildRelayLatency(&signaling.RelayLatencyParams{
		CallID: callID, To: to, CallCreator: creator,
		LatencyMs: latency, RelayName: ep.relayName, AddressBytes: ep.te2, Devices: devices,
	})
	e.sendCallerSignal(callID, "relaylatency", node)
}

// sendCallerTransport answers the callee's <accept> with our <transport>, as the
// phone does when it is the caller.
func (e *engine) sendCallerTransport(callID string, to, creator types.JID) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/069bac38c0e9639ff4c4a7bac2473a3688764bc5/src/handlers/call.rs#L627-L646
	round, msgType := "1", "1"
	node := signaling.BuildTransport(&signaling.TransportParams{
		CallID: callID, To: to, CallCreator: creator,
		P2PCandRound: &round, TransportMessageType: &msgType,
	})
	e.sendCallerSignal(callID, "transport", node)
}

// sendCallerSignal sends a caller-side call stanza with an id on the <call> wrapper;
// the server ignores these without one.
func (e *engine) sendCallerSignal(callID, what string, node waBinary.Node) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/069bac38c0e9639ff4c4a7bac2473a3688764bc5/src/voip/facade.rs#L2338-L2376
	node.Attrs["id"] = e.nextCallNodeID()
	if err := e.transmitCallNode(context.Background(), node); err != nil {
		e.c.log.Warn().Err(err).Str("call_id", callID).Msg("send caller " + what + " failed")
		return
	}
	e.c.log.Info().Str("call_id", callID).Msg("sent caller " + what)
}

// offerAckDevices lists the callee devices the server names in its <ack type=offer>
// (<user><device jid>), skipping the relay block.
func offerAckDevices(ack *waBinary.Node) []types.JID {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/069bac38c0e9639ff4c4a7bac2473a3688764bc5/src/voip/facade.rs#L2304-L2328
	var out []types.JID
	var walk func(n *waBinary.Node)
	walk = func(n *waBinary.Node) {
		kids := n.GetChildren()
		for i := range kids {
			child := &kids[i]
			switch child.Tag {
			case "relay":
			case "device":
				if jid := child.AttrGetter().OptionalJID("jid"); jid != nil && !slices.Contains(out, *jid) {
					out = append(out, *jid)
				}
			default:
				walk(child)
			}
		}
	}
	walk(ack)
	return out
}

// onCallRaw sees every raw <call> node before whatsmeow processes it. It surfaces the
// peer's mute-state changes (whatsmeow raises no event for mute_v2, so this is the only
// place we see it).
// onCallRaw inspects a raw <call> node before whatsmeow processes it. It returns true when
// it has fully handled the node (including sending the appropriate ack), so the caller skips
// whatsmeow's generic typeless ack.
func (e *engine) onCallRaw(callNode *waBinary.Node) bool {
	kids := callNode.GetChildren()
	if len(kids) == 0 {
		return false
	}
	otherDevice := e.fromOtherCalleeDevice(kids[0].AttrGetter().OptionalString("call-id"), callNode.AttrGetter().OptionalJIDOrEmpty("from"))
	switch kids[0].Tag {
	case "reminder":
		e.onGroupCallReminder(callNode, &kids[0])
		return false
	case "enc_rekey":
		// WA Web never acks an enc_rekey; onUnknownCallEvent answers it with a receipt.
		e.onUnknownCallEvent(callNode)
		return true
	case "group_update", "waiting_room_update", "user_action", "screen_share":
		// Source of truth: https://github.com/purpshell/meowcaller/blob/36d54857c74e45ccb08f6444a32d2afa13f20be9/datasheets/group-video-reactions.md#L31-L56
		ack, ok := signaling.BuildCallControlAck(callNode, kids[0].Tag)
		if !ok {
			e.c.log.Warn().
				Str("action", kids[0].Tag).
				Msg("call control ack: missing id/from")
		} else if err := e.transmitCallNode(context.Background(), ack); err != nil {
			e.c.log.Warn().
				Err(err).
				Str("action", kids[0].Tag).
				Str("id", ack.AttrGetter().String("id")).
				Msg("send typed call control ack failed")
		}
		e.onUnknownCallEvent(callNode)
		return true
	case "terminate":
		// whatsmeow's CallTerminate drops the joinable flag; keep it for onTerminate.
		if callID := kids[0].AttrGetter().OptionalString("call-id"); callID != "" {
			e.mu.Lock()
			if e.terminateJoinable == nil || len(e.terminateJoinable) > 64 {
				e.terminateJoinable = map[string]bool{}
			}
			e.terminateJoinable[callID] = terminateIsJoinable(&kids[0])
			e.mu.Unlock()
			why := e.groupTerminateIgnored(callNode, &kids[0])
			if why == "" {
				why = e.oneToOneTerminateIgnored(callNode, &kids[0])
			}
			if why != "" {
				e.c.log.Info().Str("call_id", callID).Str("from", callNode.AttrGetter().OptionalString("from")).
					Str("why", why).Msg("ignoring terminate that does not end our call")
				if ack, ok := signaling.BuildCallControlAck(callNode, "terminate"); ok {
					if err := e.transmitCallNode(context.Background(), ack); err != nil {
						e.c.log.Warn().Err(err).Str("call_id", callID).Msg("send terminate ack failed")
					}
				}
				return true
			}
			e.noteTerminated(callNode, &kids[0])
		}
		return false
	case "mute_v2":
		mv := kids[0].AttrGetter()
		callID := mv.String("call-id")
		if callID == "" || otherDevice {
			return false
		}
		if mv.OptionalString("request-state") != "" {
			e.onMuteRequest(callID, callNode.AttrGetter().OptionalJIDOrEmpty("from"), mv.OptionalString("request-state"))
			return false
		}
		muteState := mv.String("mute-state")
		muted := muteState == "1"
		if e.onParticipantMuteV2(callID, callNode.AttrGetter().OptionalJIDOrEmpty("from"), muted) {
			return false
		}
		e.mu.Lock()
		m := e.calls[callID]
		e.mu.Unlock()
		if m != nil && m.call != nil {
			m.call.peerMuted.Store(muted)
			if fn := m.call.onMuteStateFn(); fn != nil {
				fn(muted)
			}
		}
		e.c.log.Debug().
			Str("call_id", callID).
			Str("mute_state", muteState).
			Bool("muted", muted).
			Msg("mute_v2 observed")
		return false
	case "interruption", "flowcontrol", "peer_state":
		// Source of truth: WhatsApp's VoIP wasm serialize_interruption / serialize_flowcontrol /
		// serialize_peer_state, acknowledged the way WA Web acks its offer_notice:
		// <ack class="call" type="<child tag>">.
		if ack, ok := signaling.BuildCallControlAck(callNode, kids[0].Tag); ok {
			if err := e.transmitCallNode(context.Background(), ack); err != nil {
				e.c.log.Warn().Err(err).Str("action", kids[0].Tag).Msg("send call control ack failed")
			}
		}
		if kids[0].Tag == "interruption" && !otherDevice {
			ig := kids[0].AttrGetter()
			e.onPeerInterruption(ig.OptionalString("call-id"), videoStateSender(callNode), ig.OptionalString("state") != "end")
		}
		return true
	case "notify":
		if kids[0].AttrGetter().OptionalString("batterystate") == "1" && !otherDevice {
			e.onPeerBatteryLow(callNode.GetChildren()[0].AttrGetter().OptionalString("call-id"), callNode)
		}
		return false
	case "video":
		// Acknowledge the <video> stanza with type="video" — the mid-call video-upgrade
		// (state=11) acceptance signal. whatsmeow's generic typeless ack does not satisfy the
		// sender, which then cancels the upgrade after ~5s before streaming any video.
		e.ackVideoStanza(callNode)
		if !otherDevice {
			if why := e.videoStateIgnored(callNode, &kids[0]); why != "" {
				e.c.log.Debug().Str("call_id", kids[0].AttrGetter().OptionalString("call-id")).Str("why", why).Msg("ignoring video state")
			} else {
				e.onVideoStanza(&kids[0], videoStateSender(callNode))
			}
		}
		return true
	}
	return false
}

// ackVideoStanza sends the typed <ack class="call" type="video"> for an inbound <video>
// <call> node (replicating the real WhatsApp client; whatsmeow would otherwise send a bare
// typeless ack that the peer treats as non-acceptance of a video upgrade).
func (e *engine) ackVideoStanza(callNode *waBinary.Node) {
	ack, ok := signaling.BuildVideoAck(callNode)
	if !ok {
		e.c.log.Warn().Msg("video ack: missing id/from, not acking")
		return
	}
	if err := e.c.wa.DangerousInternals().SendNode(context.Background(), ack); err != nil {
		e.c.log.Warn().Err(err).Str("id", ack.AttrGetter().String("id")).Msg("send video ack failed")
		return
	}
	e.c.log.Debug().Str("id", ack.AttrGetter().String("id")).Msg("sent type=video ack")
}

// onVideoStanza handles an inbound standalone <video> state stanza — the peer's video
// on/off and device orientation — and fires the Call's OnVideoState listener. whatsmeow
// surfaces no event for it (same as mute_v2), so it is intercepted here.
func (e *engine) onVideoStanza(v *waBinary.Node, from types.JID) {
	ag := v.AttrGetter()
	callID := ag.String("call-id")
	if callID == "" {
		return
	}
	state, _ := strconv.Atoi(ag.OptionalString("state"))
	orientation, _ := strconv.Atoi(ag.OptionalString("device_orientation"))
	e.c.log.Debug().Str("call_id", callID).Int("state", state).Int("orientation", orientation).Msg("inbound video state")
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil {
		e.mu.Unlock()
		return
	}
	sender := m.videoTx
	call := m.call
	to, creator := m.from, m.creator
	requestKeyframe := false
	disableSender := false
	enableSender := false
	announceEnabled := false
	switch state {
	case signaling.VideoStateUpgradeRequest, signaling.VideoStateUpgradeRequestV2:
		m.peerVideoUpgrade = true
		// A repeat request restarts the clock, so the window always tracks the
		// request the peer is actually waiting on.
		m.peerVideoUpgradeAt = time.Now()
	case signaling.VideoStateEnabled:
		m.remoteVideo = true
		if m.localVideo && m.videoGate {
			m.videoGate = false
			enableSender = true
			requestKeyframe = true
		}
	case signaling.VideoStateDisabled, signaling.VideoStateStopped:
		m.remoteVideo = false
	case signaling.VideoStateUpgradeAccept:
		if !m.localVideo {
			// Source of truth: WA Web VoIP wasm 42d4208f handle_video_state (func 12712) -> handle_peer_video_auto_accept_upgrade: "ignore kVideoStateUpgradeRequest, not in requesting state."
			e.mu.Unlock()
			e.c.log.Info().Str("call_id", callID).Msg("ignoring an accept for a camera that is off again")
			return
		}
		m.setLocalVideo(true)
		m.videoGate = false
		announceEnabled = true
	case signaling.VideoStateUpgradeReject, signaling.VideoStateUpgradeCancel:
		m.peerVideoUpgrade = false
		if m.videoGate {
			m.setLocalVideo(false)
			m.videoGate = false
			disableSender = true
		}
	}
	e.mu.Unlock()
	if announceEnabled {
		orientation := 0
		node := e.videoStateNode(signaling.VideoStateParams{
			CallID: callID, To: to, CallCreator: creator,
			State: signaling.VideoStateEnabled, DeviceOrientation: &orientation,
		})
		if err := e.transmitCallNode(context.Background(), node); err != nil {
			e.mu.Lock()
			if current := e.calls[callID]; current == m {
				current.setLocalVideo(false)
				current.videoGate = false
			}
			e.mu.Unlock()
			disableSender = true
			announceEnabled = false
			if e.c != nil {
				e.c.log.Warn().Err(err).Str("call_id", callID).Msg("video enabled announcement failed")
			}
		} else {
			enableSender = true
			requestKeyframe = true
		}
	}
	if sender != nil {
		if enableSender {
			sender.enable(false)
		} else if disableSender {
			sender.disable()
		}
	}
	if requestKeyframe && call != nil {
		call.requestVideoKeyframe()
	}
	if call != nil {
		if fn := call.onVideoStateFn(); fn != nil {
			fn(VideoState{
				Active:      state == signaling.VideoStateEnabled,
				Upgrade:     state == signaling.VideoStateUpgradeRequest || state == signaling.VideoStateUpgradeRequestV2,
				Orientation: orientation,
				Raw:         state,
				From:        from.ToNonAD(),
			})
		}
	}
}

// onTerminate tears down a call's media and fires the Call's OnEnd listener.
// noteRemovedBy records who removed us when a terminate says user_removed.
func (e *engine) noteRemovedBy(ev *events.CallTerminate) {
	if ev.Reason != "user_removed" || ev.From.IsEmpty() {
		return
	}
	m := e.lookup(ev.CallID)
	if m == nil || m.call == nil {
		return
	}
	m.call.mu.Lock()
	m.call.removedBy = ev.From.ToNonAD()
	m.call.mu.Unlock()
}

func (e *engine) onTerminate(callID, reason string) {
	e.c.log.Info().Str("call_id", callID).Str("reason", reason).Msg("call terminated")
	e.mu.Lock()
	joinable := e.terminateJoinable[callID]
	delete(e.terminateJoinable, callID)
	inCall := e.calls[callID] != nil
	e.mu.Unlock()
	if !inCall {
		e.onJoinableTerminate(callID, reason, joinable)
		return
	}
	e.finishCall(callID, reason)
}

func (e *engine) finishCall(callID, reason string) {
	if callID == "" {
		return
	}
	e.mu.Lock()
	m := e.calls[callID]
	if m != nil {
		delete(e.calls, callID)
		if !m.group && !m.link {
			e.ended.add(callID, -1)
		}
	}
	var cancel, waitingRoomCancel, heartbeatCancel context.CancelFunc
	var call *Call
	var receivers *participantReceiveRegistry
	if m != nil {
		cancel = m.cancel
		m.cancel = nil
		waitingRoomCancel = m.waitingRoomCancel
		m.waitingRoomCancel = nil
		heartbeatCancel = m.heartbeatCancel
		m.heartbeatCancel = nil
		if m.ringTimer != nil {
			m.ringTimer.Stop()
		}
		if m.lonelyTimer != nil {
			m.lonelyTimer.Stop()
			m.lonelyTimer = nil
		}
		clear(m.groupRawEpoch)
		m.groupRawEpoch = nil
		clear(m.earlyEpoch)
		m.earlyEpoch = nil
		receivers = m.groupReceivers
		m.groupReceivers = nil
		call = m.call
	}
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if receivers != nil {
		receivers.clear()
	}
	if waitingRoomCancel != nil {
		waitingRoomCancel()
	}
	if heartbeatCancel != nil {
		heartbeatCancel()
	}
	if call == nil || call.State() == CallPhaseEnded {
		return
	}
	if m != nil && !m.group {
		e.sendDuration(callID, m, call)
	}
	e.mu.Lock()
	becameJoinable := e.noteJoinableLocked(callID, m, call.State(), reason, time.Now())
	var notifyJoinable func([]JoinableCall)
	var joinableList []JoinableCall
	if becameJoinable {
		notifyJoinable, joinableList = e.onJoinable, e.joinableListLocked(time.Now())
	}
	e.mu.Unlock()
	if notifyJoinable != nil {
		notifyJoinable(joinableList)
	}
	call.mu.Lock()
	player := call.player
	call.player = nil
	sink := call.sink
	call.sink = nil
	call.mu.Unlock()
	if player != nil {
		player.Stop()
	}
	if sink != nil {
		if err := sink.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			e.c.log.Warn().Err(err).Str("call_id", callID).Msg("close call audio sink failed")
		}
	}
	call.setPhase(CallPhaseEnded)
	call.notifyEnd(reason)
}

// installCallAckHook injects an "ack" entry into whatsmeow's unexported nodeHandlers map
// and wraps the "call" handler so the engine also sees the raw <call> node (with its
// stanza id, which the CallOffer event drops). whatsmeow has no <ack> handler — it
// silently drops <ack> nodes — but an outbound call's relay allocation arrives only
// inside <ack class="call" type="offer">, so without intercepting it the caller never
// learns the relay endpoint and media never starts. Called before Connect so the map
// write never races the receive loop.
//
// NOT VALIDATED: reaches into the client's unexported nodeHandlers via reflection +
// unsafe; covered only by a live call against the real relay.
func (e *engine) installCallAckHook() error {
	// Source of truth: https://github.com/tulir/whatsmeow/blob/e9a033b24933cc8d90fa5ff8991b1268ba80a140/client.go#L110-L120
	cli := e.c.wa
	if cli == nil {
		return errors.New("meowcaller: raw call adapter has no whatsmeow client")
	}
	if cli.IsConnected() {
		return errors.New("meowcaller: construct the client before connecting whatsmeow")
	}
	clientValue := reflect.ValueOf(cli)
	if clientValue.Kind() != reflect.Pointer || clientValue.IsNil() {
		return errors.New("meowcaller: raw call adapter received an invalid whatsmeow client")
	}
	clientValue = clientValue.Elem()
	if !clientValue.IsValid() || clientValue.Kind() != reflect.Struct {
		return errors.New("meowcaller: raw call adapter cannot inspect whatsmeow client")
	}
	field := clientValue.FieldByName("nodeHandlers")
	contextType := reflect.TypeOf((*context.Context)(nil)).Elem()
	nodeType := reflect.TypeOf((*waBinary.Node)(nil))
	if !field.IsValid() ||
		!field.CanAddr() ||
		field.Kind() != reflect.Map ||
		field.Type().Key().Kind() != reflect.String ||
		field.Type().Elem().Kind() != reflect.Func ||
		field.Type().Elem().NumIn() != 2 ||
		field.Type().Elem().In(0) != contextType ||
		field.Type().Elem().In(1) != nodeType ||
		field.Type().Elem().NumOut() != 0 {
		return errors.New("meowcaller: upstream whatsmeow node handler layout changed")
	}
	handlers := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
	if handlers.IsNil() {
		return errors.New("meowcaller: upstream whatsmeow node handlers are unavailable")
	}
	origAck := handlers.MapIndex(reflect.ValueOf("ack"))
	ackHandler := reflect.MakeFunc(field.Type().Elem(), func(args []reflect.Value) []reflect.Value {
		node := args[1].Interface().(*waBinary.Node)
		if node.AttrGetter().String("class") != "call" {
			if origAck.IsValid() && !origAck.IsNil() {
				origAck.Call(args)
			}
			return nil
		}
		e.onCallAck(node)
		return nil
	})
	handlers.SetMapIndex(reflect.ValueOf("ack"), ackHandler)
	origCall := handlers.MapIndex(reflect.ValueOf("call"))
	callHandler := reflect.MakeFunc(field.Type().Elem(), func(args []reflect.Value) []reflect.Value {
		node := args[1].Interface().(*waBinary.Node)
		// onCallRaw returns true when it fully handled the node (incl. its own ack), so
		// whatsmeow's generic typeless ack is skipped — the <video> upgrade needs a typed
		// type="video" ack, which a bare ack does not satisfy (the peer reverts otherwise).
		if e.onCallRaw(node) {
			return nil
		}
		if origCall.IsValid() && !origCall.IsNil() {
			origCall.Call(args)
		}
		return nil
	})
	handlers.SetMapIndex(reflect.ValueOf("call"), callHandler)
	// whatsmeow surfaces an enc_rekey_retry receipt only as a bare Receipt
	// event, without the call id and registration it carries.
	origReceipt := handlers.MapIndex(reflect.ValueOf("receipt"))
	receiptHandler := reflect.MakeFunc(field.Type().Elem(), func(args []reflect.Value) []reflect.Value {
		node := args[1].Interface().(*waBinary.Node)
		if node.AttrGetter().OptionalString("type") == signaling.EncRekeyRetryReceiptType {
			go e.onEncRekeyRetry(node)
		}
		if origReceipt.IsValid() && !origReceipt.IsNil() {
			origReceipt.Call(args)
		}
		return nil
	})
	handlers.SetMapIndex(reflect.ValueOf("receipt"), receiptHandler)
	return nil
}

// ---- whatsmeow glue (ported from examples/cli/call.go) ----

// parseCallTarget turns a CLI-style target into a JID. A string with '@' is a real JID
// (a LID to call directly, or a phone JID to resolve); a bare string is a phone number.
func parseCallTarget(target string) (types.JID, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return types.EmptyJID, errors.New("empty call target")
	}
	if strings.ContainsRune(target, '@') {
		jid, err := types.ParseJID(target)
		if err != nil {
			return types.EmptyJID, fmt.Errorf("parse target JID %q: %w", target, err)
		}
		// c.us is the legacy phone-number spelling still commonly used by
		// integrations. Call signaling resolves phone peers through the modern
		// s.whatsapp.net namespace, so normalize the alias before resolving the
		// target and building the call offer.
		if jid.Server == types.LegacyUserServer {
			jid.Server = types.DefaultUserServer
		}
		return jid, nil
	}
	return types.NewJID(strings.TrimPrefix(target, "+"), types.DefaultUserServer), nil
}

// resolvePeerLID turns a target (phone number, phone JID, or @lid JID) into the peer's
// LID — the address the call's E2E keys and SSRCs derive from. A LID is used directly;
// a phone JID is mapped via the LID store, seeded by a usync query if not cached.
func resolvePeerLID(ctx context.Context, cli *whatsmeow.Client, target string) (types.JID, error) {
	jid, err := parseCallTarget(target)
	if err != nil {
		return types.EmptyJID, err
	}
	if jid.Server == types.HiddenUserServer {
		return jid, nil // already a LID — call it directly
	}
	if lid, err := cli.Store.LIDs.GetLIDForPN(ctx, jid); err == nil && !lid.IsEmpty() {
		return lid, nil
	}
	info, err := cli.GetUserInfo(ctx, []types.JID{jid})
	if err != nil {
		return types.EmptyJID, fmt.Errorf("usync %s: %w", jid.User, err)
	}
	for _, ui := range info {
		if !ui.LID.IsEmpty() {
			return ui.LID, nil
		}
	}
	if lid, err := cli.Store.LIDs.GetLIDForPN(ctx, jid); err == nil && !lid.IsEmpty() {
		return lid, nil
	}
	return types.EmptyJID, fmt.Errorf("usync returned no LID for %s (peer unreachable or not on WhatsApp)", jid.User)
}

// callKeyPlaintext wraps the raw callKey as the Signal message body
// Message{Call{CallKey}} (whatsmeow adds Signal padding during encryption).
func callKeyPlaintext(callKey []byte) ([]byte, error) {
	return proto.Marshal(&waE2E.Message{Call: &waE2E.Call{CallKey: callKey}})
}

// encryptCallKeyForDevice encrypts the callKey to one peer device's Signal session,
// fetching a pre-key bundle if no session exists yet. Returns the ciphertext, the enc
// type ("pkmsg" for a fresh session, "msg" for an existing one), and whether the offer
// must carry our <device-identity> (true for pkmsg).
func encryptCallKeyForDevice(ctx context.Context, cli *whatsmeow.Client, dev types.JID, callKey []byte) ([]byte, string, bool, error) {
	pt, err := callKeyPlaintext(callKey)
	if err != nil {
		return nil, "", false, err
	}
	di := cli.DangerousInternals()
	enc, needIdentity, err := di.EncryptMessageForDevice(ctx, pt, dev, nil, nil, nil)
	if err != nil {
		bundles := di.FetchPreKeysNoError(ctx, []types.JID{dev})
		enc, needIdentity, err = di.EncryptMessageForDevice(ctx, pt, dev, bundles[dev], nil, nil)
		if err != nil {
			return nil, "", false, err
		}
	}
	ct, ok := enc.Content.([]byte)
	if !ok {
		return nil, "", false, errors.New("enc node has no ciphertext")
	}
	return ct, enc.AttrGetter().String("type"), needIdentity, nil
}

// newCallID returns a call id in WhatsApp's shape: 16 random bytes as uppercase hex.
func newCallID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return strings.ToUpper(hex.EncodeToString(b[:]))
}

// ---- relay signaling parse (ported from examples/cli/media.go) ----

type relayAddress struct {
	ipv4 string
	port uint16
}

type relayEndpoint struct {
	relayID     uint32
	relayName   string
	tokenID     uint32
	authTokenID uint32
	isFNA       bool
	addresses   []relayAddress
	// ipv6 holds the relay's IPv6 addresses (18-byte <te2> entries with the
	// same relay_id), dialed after the IPv4 ones as WA Web adds both.
	ipv6     []netip.AddrPort
	te2      []byte // the raw 6-byte <te2> address
	c2rRTTMs uint32 // server-measured client-to-relay RTT; 0 = absent
	// plainUDP: the relay block was set up for the native transport (it has
	// te2 entries with a protocol attribute), so dial over plain UDP.
	plainUDP bool
	// xpop: a cross-POP relay (xtoken_id in place of token_id).
	xpop bool
}

type relayData struct {
	relayKeyASCII []byte   // raw <key> content — the STUN MESSAGE-INTEGRITY key
	relayTokens   [][]byte // indexed <token id=…>
	authTokens    [][]byte // indexed <auth_token id=…>
	endpoints     []relayEndpoint
	// edgerayDTLSActive is the call's voip_settings
	// options.enable_edgeray_dtls_active_mode: the relays start DTLS.
	edgerayDTLSActive bool
	peerJID           types.JID
	// hbhKey is the raw <hbh_key>: the key the relay's own RTCP to us is
	// protected under (see srtp.HbhSrtcpReceiveCandidates).
	hbhKey []byte
}

func nodeBytes(n *waBinary.Node) []byte {
	switch c := n.Content.(type) {
	case []byte:
		return c
	case string:
		return []byte(c)
	}
	return nil
}

func childByTag(n *waBinary.Node, tag string) *waBinary.Node {
	kids := n.GetChildren()
	for i := range kids {
		if kids[i].Tag == tag {
			return &kids[i]
		}
	}
	return nil
}

// findRelay recursively locates the <relay> node anywhere under n (it can sit under
// <offer> or a sibling <relaylatency>/<transport>).
func findRelay(n *waBinary.Node) *waBinary.Node {
	if n == nil {
		return nil
	}
	if n.Tag == "relay" {
		return n
	}
	kids := n.GetChildren()
	for i := range kids {
		if r := findRelay(&kids[i]); r != nil {
			return r
		}
	}
	return nil
}

// findChild recursively locates the first node with the given tag under n.
func findChild(n *waBinary.Node, tag string) *waBinary.Node {
	if n == nil {
		return nil
	}
	if n.Tag == tag {
		return n
	}
	kids := n.GetChildren()
	for i := range kids {
		if r := findChild(&kids[i], tag); r != nil {
			return r
		}
	}
	return nil
}

// decodeLatency reverses the relay-latency wire encoding (0x2000000 + rttMs).
func decodeLatency(enc string) uint32 {
	v, err := strconv.ParseUint(enc, 10, 32)
	if err != nil || v < 0x0200_0000 {
		return 0
	}
	return uint32(v) - 0x0200_0000
}

func attrUint(n *waBinary.Node, key string) uint32 {
	v, _ := strconv.ParseUint(n.AttrGetter().String(key), 10, 32)
	return uint32(v)
}

const maxRelayTokens = 64

func parseIndexedTokens(node *waBinary.Node, tag string) [][]byte {
	var tokens [][]byte
	kids := node.GetChildren()
	for i := range kids {
		c := &kids[i]
		if c.Tag != tag {
			continue
		}
		b := nodeBytes(c)
		if b == nil {
			continue
		}
		id := len(tokens)
		if s := c.AttrGetter().String("id"); s != "" {
			if n, err := strconv.Atoi(s); err == nil {
				id = n
			}
		}
		if id < 0 || id >= maxRelayTokens {
			continue
		}
		for len(tokens) <= id {
			tokens = append(tokens, nil)
		}
		tokens[id] = b
	}
	return tokens
}

// parseRelayData ports parse_relay_data: <key>, indexed <token>, and te2 endpoints.
func parseRelayData(node *waBinary.Node) *relayData {
	rd := &relayData{}
	if key := childByTag(node, "key"); key != nil {
		rd.relayKeyASCII = nodeBytes(key)
	}
	rd.relayTokens = parseIndexedTokens(node, "token")
	if hbh := childByTag(node, "hbh_key"); hbh != nil {
		rd.hbhKey = bytes.Clone(nodeBytes(hbh))
	}

	rd.authTokens = parseIndexedTokens(node, "auth_token")
	kids := node.GetChildren()
	peerPID := node.AttrGetter().String("peer_pid")
	var v6 []*waBinary.Node
	for i := range kids {
		child := &kids[i]
		if child.Tag == "participant" && peerPID != "" && child.AttrGetter().String("pid") == peerPID {
			rd.peerJID = child.AttrGetter().JID("jid")
			continue
		}
		if child.Tag != "te2" {
			continue
		}
		ab := nodeBytes(child)
		if len(ab) == 18 {
			v6 = append(v6, child)
			continue
		}
		if len(ab) != 6 {
			continue
		}
		ep := relayEndpoint{
			relayID:     attrUint(child, "relay_id"),
			relayName:   child.AttrGetter().String("relay_name"),
			tokenID:     relayTokenID(child),
			authTokenID: attrUint(child, "auth_token_id"),
			isFNA:       child.AttrGetter().String("is_fna") == "1",
			te2:         ab,
			c2rRTTMs:    attrUint(child, "c2r_rtt"),
			addresses: []relayAddress{{
				ipv4: fmt.Sprintf("%d.%d.%d.%d", ab[0], ab[1], ab[2], ab[3]),
				port: binary.BigEndian.Uint16(ab[4:6]),
			}},
		}
		rd.endpoints = append(rd.endpoints, ep)
	}
	attachIPv6Relays(rd, v6)
	// Native-transport relay blocks list each relay twice, once with
	// protocol="1"; WA Web style blocks carry domain_name instead. Seen live:
	// on every native-style block DTLS completed and SCTP never did, while a
	// plain-UDP STUN allocate got Allocate Success.
	if relayBlockIsNative(node) {
		for i := range rd.endpoints {
			rd.endpoints[i].plainUDP = true
		}
	}
	return rd
}

// attachIPv6Relays adds each 18-byte (IPv6:port) <te2> to the IPv4 endpoint
// of the same relay. An IPv6-only relay is left out: the allocate names the
// relay by its IPv4 endpoint.
func attachIPv6Relays(rd *relayData, entries []*waBinary.Node) {
	// Source of truth: WA Web WAWebVoipRelayConnectionUtils extractRelayConnectionMap adds an isIPv6 connection for every relay address with ipv6 and port_v6, next to its ipv4 one, with the same token, auth token and key.
	for _, child := range entries {
		ab := nodeBytes(child)
		ip, ok := netip.AddrFromSlice(ab[:16])
		if !ok {
			continue
		}
		addr := netip.AddrPortFrom(ip, binary.BigEndian.Uint16(ab[16:18]))
		relayID := attrUint(child, "relay_id")
		name := child.AttrGetter().String("relay_name")
		for i := range rd.endpoints {
			ep := &rd.endpoints[i]
			if ep.relayID != relayID || (name != "" && ep.relayName != name) || slices.Contains(ep.ipv6, addr) {
				continue
			}
			ep.ipv6 = append(ep.ipv6, addr)
		}
	}
}

func relayBlockIsNative(node *waBinary.Node) bool {
	for _, child := range node.GetChildren() {
		if child.Tag != "te2" {
			continue
		}
		if _, ok := child.Attrs["protocol"]; ok {
			return true
		}
	}
	return false
}

// getMediaRelayEndpoint prefers an outbound (non-FNA, auth_token_id≠0) endpoint, else
// any non-FNA, else the first. For an inbound call the caller's uplink RTP lands on their
// FNA-marked relay, so we must allocate on that same relay or the relay never bridges the
// peer's media (the callee connects but hears nothing).
func getMediaRelayEndpoint(rd *relayData, inbound bool) *relayEndpoint {
	if inbound {
		for i := range rd.endpoints {
			if e := &rd.endpoints[i]; e.isFNA {
				return e
			}
		}
	}
	for i := range rd.endpoints {
		if e := &rd.endpoints[i]; !e.isFNA && e.authTokenID != 0 {
			return e
		}
	}
	for i := range rd.endpoints {
		if e := &rd.endpoints[i]; !e.isFNA {
			return e
		}
	}
	if len(rd.endpoints) > 0 {
		return &rd.endpoints[0]
	}
	return nil
}

// onPeerInterruption tells the call's listener that the peer's audio was taken
// (interrupted) or given back, from an <interruption state="begin|end"> stanza.
func (e *engine) onPeerInterruption(callID string, from types.JID, interrupted bool) {
	// Source of truth: WA Web VoIP wasm 42d4208f wa_call_peer_call_interrupted (in func 12712, in_call_actions.cc)
	e.mu.Lock()
	m := e.calls[callID]
	group := m != nil && m.group
	e.mu.Unlock()
	e.c.log.Info().Str("call_id", callID).Bool("interrupted", interrupted).Msg("peer interruption")
	if m == nil || m.call == nil {
		return
	}
	if !group {
		m.call.peerInterrupted.Store(interrupted)
	}
	if fn, _ := m.call.interruptFns(); fn != nil {
		fn(from.ToNonAD(), interrupted)
	}
}

// onPeerBatteryLow tells the call's listener that the peer's battery is low,
// from a <notify batterystate="1"> stanza; the call id comes from the stanza's
// own call-id or, when it has none, the only call in progress.
func (e *engine) onPeerBatteryLow(callID string, callNode *waBinary.Node) {
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil && len(e.calls) == 1 {
		for _, only := range e.calls {
			m = only
		}
	}
	e.mu.Unlock()
	if m == nil || m.call == nil {
		return
	}
	if _, fn := m.call.interruptFns(); fn != nil {
		fn()
	}
}

// setLocalVideo records our outbound video state and how long it has been on,
// for the <duration> stanza.
func (m *engineCall) setLocalVideo(on bool) {
	now := time.Now()
	if m.localVideo && !m.videoOnAt.IsZero() {
		m.videoTotal += now.Sub(m.videoOnAt)
		m.videoOnAt = time.Time{}
	}
	m.localVideo = on
	if on {
		m.videoOnAt = now
	}
}

// videoDuration is how long our video has been on so far.
func (m *engineCall) videoDuration(now time.Time) time.Duration {
	d := m.videoTotal
	if m.localVideo && !m.videoOnAt.IsZero() {
		d += now.Sub(m.videoOnAt)
	}
	return d
}

// callDurations is a connected call's time so far, split the way WA's engine
// splits it: the part with our video on (never more than the whole) and the
// rest. Nil when the call never connected.
func (e *engine) callDurations(m *engineCall, call *Call) *signaling.CallDurations {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj wa_call_get_call_info_internal (func 12196): video_duration = min(video time, call_active_duration), audio_duration = call_active_duration - video_duration, all in milliseconds.
	if m == nil || call == nil {
		return nil
	}
	call.mu.Lock()
	activeAt := call.activeAt
	call.mu.Unlock()
	if activeAt.IsZero() {
		return nil
	}
	now := time.Now()
	e.mu.Lock()
	video := m.videoDuration(now)
	e.mu.Unlock()
	active := now.Sub(activeAt)
	video = min(video, active)
	return &signaling.CallDurations{
		ActiveMs: uint32(active / time.Millisecond),
		AudioMs:  uint32((active - video) / time.Millisecond),
		VideoMs:  uint32(video / time.Millisecond),
	}
}

// sendDuration reports a connected 1:1 call's audio and video time to the
// call server, as WA's engine does at teardown (send_duration_msg_if_connected).
func (e *engine) sendDuration(callID string, m *engineCall, call *Call) {
	// Source of truth: wasm make_and_send_duration_msg (func 12623, call_signaling_sender.cc): only when a duration is above zero; type "1x1" ("genai" for AI calls, which we don't make).
	d := e.callDurations(m, call)
	if d == nil || (d.AudioMs == 0 && d.VideoMs == 0) {
		return
	}
	e.mu.Lock()
	creator := m.creator
	e.mu.Unlock()
	node := signaling.BuildDuration(&signaling.DurationParams{
		CallID: callID, CallCreator: creator, Peer: call.peer, Type: "1x1",
		AudioMs: d.AudioMs, VideoMs: d.VideoMs,
	}, e.nextCallNodeID())
	go func() {
		if err := e.transmitCallNode(context.Background(), node); err != nil {
			e.c.log.Debug().Err(err).Str("call_id", callID).Msg("send duration failed")
			return
		}
		e.c.log.Debug().Str("call_id", callID).Msg("sent duration")
	}()
}

// relayTokenID is a te2's token index: token_id, or xtoken_id on an "xpop"
// relay (wasm fill_relay_info, func 14017).
func relayTokenID(child *waBinary.Node) uint32 {
	if _, ok := child.Attrs["token_id"]; !ok {
		if _, ok := child.Attrs["xtoken_id"]; ok {
			return attrUint(child, "xtoken_id")
		}
	}
	return attrUint(child, "token_id")
}
