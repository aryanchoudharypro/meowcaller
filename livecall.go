package meowcaller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/purpshell/meowcaller/signaling"
	"go.mau.fi/whatsmeow/types"
)

// Call is one live direct or group call. A direct call may become an ad-hoc group
// call through AddParticipant. All methods are safe for concurrent use.
type Call struct {
	eng  *engine
	id   string
	peer types.JID

	mu       sync.Mutex
	phase    CallPhase
	activeAt time.Time
	player   *Player
	sink     AudioSink
	onReady  func()
	onEnd    func(reason string)
	// ready and endPending say that the call connected, or ended with
	// endReason, for a listener that registers after it happened.
	ready, readyNotified bool
	endPending           bool
	endReason            string
	onState              func(CallPhase)
	onPeerAccept         func()
	peerAccepted         bool
	acceptNotified       bool
	onMuteState          func(muted bool)
	onInterrupt          func(user types.JID, interrupted bool)
	onBatteryLow         func()
	onMuteRequest        func(by types.JID)
	onParticipantMute    func(user types.JID, muted bool)
	onInviteRefused      func(user types.JID, code string)
	// removedBy is who sent the user_removed terminate that ended the call.
	removedBy types.JID
	muted     bool
	muteMu    sync.Mutex
	stats     mediaStatsCounters
	health    audioHealthWatch
	// negotiatedOpus mirrors the signaling's codec choice; peerSendsOpus is
	// set once the peer's own packets settle as standard Opus. Either means
	// the peer decodes the shared payload type as Opus.
	negotiatedOpus atomic.Bool
	// audioRate is the negotiated audio sampling rate (0 until settled = 16 kHz).
	audioRate atomic.Int32
	// peerClock48k is set when the server turned on the 48 kHz audio RTP clock.
	peerClock48k atomic.Bool
	// dtx and dtxStartMs are the server's rc.dtx and the time silent frames
	// are still sent after media starts.
	dtx        atomic.Bool
	dtxStartMs atomic.Int32
	// audioResends is options.max_rtp_audio_packet_resends (0 = default).
	audioResends atomic.Int32
	// relayUnresponsiveMs and relayResetMs are the server's relay silence
	// timeouts (options.relay_unresponsive_timeout and
	// relay_unresponsive_reset_timeout); 0 keeps the default.
	relayUnresponsiveMs atomic.Int32
	relayResetMs        atomic.Int32
	// pliFreezeMs is vid_rc.pli_freeze_timeout: a keyframe is asked for when
	// the peer's video has not shown a picture for this long; 0 = default.
	pliFreezeMs atomic.Int32
	// tellROCUntil is when (Unix ms) our audio stops carrying its rollover
	// counter for whoever joined last.
	tellROCUntil atomic.Int64
	// audioNackOff and videoNackOff are options.enable_hbh_nack_audio and
	// enable_hbh_nack_video turned off by the server.
	audioNackOff atomic.Bool
	videoNackOff atomic.Bool
	// audioNackMaxSeqs is options.audio_nack_max_seq_req and audioNackMaxAgeMs
	// rc.audio_nack_max_jb_delay; 0 = default.
	audioNackMaxSeqs  atomic.Int32
	audioNackMaxAgeMs atomic.Int32
	peerSendsOpus     atomic.Bool
	onAudioHealth     func(AudioHealth)
	onNetworkHealth   func(NetworkHealth)
	peerPlatform      atomic.Value
	// netHealth* are the server's options.net_health_* settings.
	netHealthOff             atomic.Bool
	netHealthSamples         atomic.Int32
	netHealthMaxBanners      atomic.Int32
	netHealthMaxSounds       atomic.Int32
	netHealthLimits          atomic.Pointer[netHealthLimits]
	videoSink                VideoSink
	onVideoState             func(VideoState)
	onVideoKeyframeRequest   func()
	onScreenKeyframeRequest  func()
	onParticipantVideoFrame  func(ParticipantVideoFrame)
	onParticipantScreenFrame func(ParticipantVideoFrame)
	// peerKeyframeWanted is a keyframe request from the application's decoder:
	// 1<<32 | the stream's SSRC (0 for any stream), or 0 for none.
	peerKeyframeWanted        atomic.Uint64
	onReaction                func(CallReaction)
	groupState                *GroupCallState
	onGroupState              func(GroupCallState)
	groupCallbackGeneration   uint64
	waitingRoomState          *WaitingRoomState
	onWaitingRoomState        func(WaitingRoomState)
	waitingRoomGeneration     uint64
	waitingCallbackGeneration uint64
	notifyMu                  sync.Mutex
	notifyRunning             bool
	notifyQueue               []func()
	onHandRaise               func(HandRaiseState)
	handRaises                map[types.JID]bool
	onScreenShare             func(ScreenShareState)
	screenShares              map[types.JID]ScreenShareState
	onReconnecting            func(reconnecting bool)
	reconnecting              atomic.Bool
	// peerMuted is the remote party's last mute_v2 state; a muted peer may
	// stop sending, so its silence isn't a lost connection.
	peerMuted atomic.Bool
	// peerInterrupted is whether the remote party of a 1:1 call is on a phone
	// call; WhatsApp sends no audio meanwhile.
	peerInterrupted atomic.Bool
}

// GroupCallState is a sanitized group-call roster. Transaction zero may contain
// selected outgoing targets before the first authoritative server transaction.
type GroupCallState struct {
	TransactionID  uint32
	RekeyRequested bool
	Participants   []GroupCallParticipant
}

// GroupCallParticipant is one participant in an authoritative group-call roster.
type GroupCallParticipant struct {
	JID        types.JID
	PN         types.JID
	State      string
	PushName   string
	Guest      bool
	HandRaised bool
	Devices    []GroupCallDevice
}

// GroupCallDevice is one participant device selected or considered by WhatsApp.
type GroupCallDevice struct {
	JID      types.JID
	Platform string
	PID      uint32
	HasPID   bool
}

// CallReaction is a transient emoji reaction received over the call's RTC app-data stream.
// An empty Emoji with Removed set means the sender cleared their reaction.
type CallReaction struct {
	Emoji         string
	ParticipantID string
	Sender        types.JID
	Device        types.JID
	PID           uint32
	HasPID        bool
	Removed       bool
}

// WaitingRoomState is sanitized call-link admission state. It never exposes the link token.
type WaitingRoomState struct {
	Enabled       bool
	IsAdmin       bool
	InWaitingRoom bool
	TransactionID uint32
	Users         []WaitingRoomUser
}

// WaitingRoomUser is one user in the authoritative pending roster.
type WaitingRoomUser struct {
	JID      types.JID
	PN       types.JID
	State    string
	PushName string
	Guest    bool
}

// HandRaiseState is one participant's persistent raised/lowered state.
type HandRaiseState struct {
	Participant types.JID
	Raised      bool
}

// ScreenShareState is one participant's independent screen-share state.
type ScreenShareState struct {
	Participant      types.JID
	Active           bool
	Version          uint32
	ScreenShareID    uint32
	HasScreenShareID bool
	Synthetic        bool
}

// DualStream reports a version-3 share: the screen arrives on its own auxiliary
// video stream (see Call.OnParticipantScreenFrame) while the camera keeps going.
func (s ScreenShareState) DualStream() bool { return s.Version >= 3 }

// ID returns the call-id (32 uppercase hex chars).
func (c *Call) ID() string { return c.id }

// Peer returns the remote party's LID.
func (c *Call) Peer() types.JID {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peer
}

// RemovedBy is who removed us from the call, when it ended with reason
// "user_removed": the sender of that terminate. Empty otherwise.
func (c *Call) RemovedBy() types.JID {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj handle_terminate (func 13707) logs "%s has been removed by %s" with the terminate's sender (message offset 72, the sender JID handle_mute_v2 also reads) and passes it to send_call_user_removed_event (func 12986) as remover_jid, which WAWebVoipHandleNativeCallEventCallLinkHandlers shows by name.
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.removedBy
}

// GroupState returns the latest group-call roster, if this is a group call.
func (c *Call) GroupState() (GroupCallState, bool) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/a95ab63017f996313ca7e4cfbbfb96fead1717a7/datasheets/api-group-call-state.md#L28-L72
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.groupState == nil {
		return GroupCallState{}, false
	}
	return cloneGroupCallState(*c.groupState), true
}

// OnGroupState registers a callback for group-call roster state. The latest
// cached state, including a selected-target seed, is replayed immediately.
func (c *Call) OnGroupState(fn func(GroupCallState)) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/a95ab63017f996313ca7e4cfbbfb96fead1717a7/datasheets/api-group-call-state.md#L28-L72
	c.mu.Lock()
	c.onGroupState = fn
	c.groupCallbackGeneration++
	callbackGeneration := c.groupCallbackGeneration
	var replay *GroupCallState
	if fn != nil && c.groupState != nil {
		state := cloneGroupCallState(*c.groupState)
		replay = &state
	}
	c.mu.Unlock()
	if replay == nil {
		return
	}
	c.enqueueNotification(func() {
		c.mu.Lock()
		if c.groupCallbackGeneration != callbackGeneration ||
			c.onGroupState == nil {
			c.mu.Unlock()
			return
		}
		currentFn := c.onGroupState
		c.mu.Unlock()
		currentFn(*replay)
	})
}

func (c *Call) setGroupState(state GroupCallState) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/a95ab63017f996313ca7e4cfbbfb96fead1717a7/datasheets/api-group-call-state.md#L58-L72
	stored := cloneGroupCallState(state)
	c.mu.Lock()
	if c.groupState != nil &&
		c.groupState.TransactionID != 0 &&
		state.TransactionID <= c.groupState.TransactionID {
		c.mu.Unlock()
		return
	}
	for i := range stored.Participants {
		stored.Participants[i].HandRaised = c.handRaises[stored.Participants[i].JID.ToNonAD()]
	}
	c.groupState = &stored
	callbackGeneration := c.groupCallbackGeneration
	hasCallback := c.onGroupState != nil
	c.mu.Unlock()
	if !hasCallback {
		return
	}
	c.enqueueNotification(func() {
		c.mu.Lock()
		if c.groupCallbackGeneration != callbackGeneration ||
			c.onGroupState == nil {
			c.mu.Unlock()
			return
		}
		fn := c.onGroupState
		c.mu.Unlock()
		fn(cloneGroupCallState(stored))
	})
}

func groupCallStateFromUpdate(update groupCallUpdate) GroupCallState {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/a95ab63017f996313ca7e4cfbbfb96fead1717a7/datasheets/api-group-call-state.md#L58-L68
	state := GroupCallState{
		TransactionID:  update.TransactionID,
		RekeyRequested: update.RekeyRequested,
		Participants:   make([]GroupCallParticipant, len(update.Participants)),
	}
	for participantIndex, participant := range update.Participants {
		devices := make([]GroupCallDevice, len(participant.Devices))
		for deviceIndex, device := range participant.Devices {
			devices[deviceIndex] = GroupCallDevice{
				JID:      device.JID,
				Platform: device.Platform,
				PID:      device.PID,
				HasPID:   device.HasPID,
			}
		}
		state.Participants[participantIndex] = GroupCallParticipant{
			JID: participant.JID, PN: participant.PN, State: participant.State,
			PushName: participant.PushName, Guest: participant.Guest,
			Devices: devices,
		}
	}
	return state
}

func cloneGroupCallState(state GroupCallState) GroupCallState {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/a95ab63017f996313ca7e4cfbbfb96fead1717a7/datasheets/api-group-call-state.md#L58-L72
	clone := state
	clone.Participants = make([]GroupCallParticipant, len(state.Participants))
	for participantIndex, participant := range state.Participants {
		clone.Participants[participantIndex] = participant
		clone.Participants[participantIndex].Devices = append(
			[]GroupCallDevice(nil),
			participant.Devices...,
		)
	}
	return clone
}

func (c *Call) setPeer(peer types.JID) {
	if peer.IsEmpty() {
		return
	}
	c.mu.Lock()
	c.peer = peer
	c.mu.Unlock()
}

// State returns the call's current phase.
func (c *Call) State() CallPhase {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.phase
}

// IsVideo reports whether either direction of the call currently has video.
func (c *Call) IsVideo() bool {
	return c.eng.callIsVideo(c.id)
}

// IsSendingVideo reports whether this client currently owns an active or pending
// outbound video flow.
func (c *Call) IsSendingVideo() bool {
	return c.eng.callIsSendingVideo(c.id)
}

// IsReceivingVideo reports whether the peer currently owns an active inbound video flow.
func (c *Call) IsReceivingVideo() bool {
	return c.eng.callIsReceivingVideo(c.id)
}

// Answer accepts an inbound call (preaccept + accept) and brings media up. No-op error
// if the call is not in a ringing state.
func (c *Call) Answer() error { return c.eng.answer(c) }

// Reject declines an inbound call.
func (c *Call) Reject() error { return c.eng.reject(c, "") }

// RejectBusy declines an inbound call because this device is already on
// another one. Unlike Reject it doesn't decline for the user: the caller keeps
// ringing the user's other devices, and hears busy only if the phone says so.
func (c *Call) RejectBusy() error { return c.eng.reject(c, signaling.RejectReasonBusy) }

// Hangup ends the call (either direction) and tears down media.
func (c *Call) Hangup() error { return c.eng.hangup(c) }

// StartVideo requests an audio-to-video upgrade. Outbound video remains gated until
// the peer acknowledges the transition with state 4 or state 1.
func (c *Call) StartVideo() error {
	return c.eng.transitionVideo(c.id, signaling.VideoStateUpgradeRequestV2)
}

// AcceptVideo accepts a pending peer video upgrade without changing this client's
// independent outbound video state.
func (c *Call) AcceptVideo() error {
	return c.eng.transitionVideo(c.id, signaling.VideoStateUpgradeAccept)
}

// StopVideo stops this client's outbound video while preserving peer video and audio.
func (c *Call) StopVideo() error {
	return c.eng.transitionVideo(c.id, signaling.VideoStateStopped)
}

// SetVideoEnabled mutes or unmutes this client's outbound camera flow with state 0/1.
// It does not change whether the peer's video is received.
func (c *Call) SetVideoEnabled(enabled bool) error {
	return c.eng.setVideoEnabled(c.id, enabled)
}

// SetVideoOrientation announces the local camera rotation as quarter turns clockwise.
func (c *Call) SetVideoOrientation(orientation int) error {
	return c.eng.setVideoOrientation(c.id, orientation)
}

// AddParticipant invites one person to this established call.
func (c *Call) AddParticipant(ctx context.Context, target string) error {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/160912971e6bc2a4aa79ac3aafcf08360075e3fc/datasheets/api-group-participant-invite.md#L23-L100
	return c.eng.inviteParticipant(ctx, c.id, target)
}

// AddParticipants invites each person independently and returns index-aligned results.
func (c *Call) AddParticipants(ctx context.Context, targets ...string) []error {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/160912971e6bc2a4aa79ac3aafcf08360075e3fc/datasheets/api-group-participant-invite.md#L23-L100
	results := make([]error, len(targets))
	for i, target := range targets {
		results[i] = c.AddParticipant(ctx, target)
	}
	return results
}

// RingParticipant rings one non-connected participant already present in this call's roster.
func (c *Call) RingParticipant(ctx context.Context, target string) error {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/160912971e6bc2a4aa79ac3aafcf08360075e3fc/datasheets/api-group-participant-invite.md#L23-L100
	return c.eng.ringParticipant(ctx, c.id, target)
}

// PeerPlatform is the platform the other side's device reported in its
// offer, preaccept or accept ("android", "iphone", "web", ...), or "".
func (c *Call) PeerPlatform() string {
	p, _ := c.peerPlatform.Load().(string)
	return p
}

func (c *Call) setPeerPlatform(platform string) {
	if platform == "" {
		return
	}
	c.peerPlatform.Store(platform)
}

// BusinessAPICall reports whether the other side is a business on the
// WhatsApp Cloud API, the only kind of call WhatsApp shows a keypad for
// (WA Web: isCapiCall, a participant whose device platform is CAPI).
func (c *Call) BusinessAPICall() bool {
	// ASSUMPTION: the stanza spells the CAPI platform "capi" (the wasm's ClientPlatform enum value is 12); unconfirmed.
	p := strings.ToLower(c.PeerPlatform())
	return p == "capi" || p == "12"
}

// ErrDTMFNotSupported is returned when a keypad tone is sent on a call that
// isn't with a business on the Cloud API.
var ErrDTMFNotSupported = errors.New("meowcaller: keypad tones only work in calls with a business")

// SendDTMF sends one keypad press (0-9, * or #) to a business caller's menu.
func (c *Call) SendDTMF(tone rune) error {
	if !strings.ContainsRune("0123456789*#", tone) {
		return fmt.Errorf("meowcaller: %q is not a keypad tone", tone)
	}
	if !c.BusinessAPICall() {
		return ErrDTMFNotSupported
	}
	return c.eng.sendDTMF(c, string(tone))
}

// SendReaction sends an emoji over this call's RTC app-data stream. Pass an empty
// string to clear the reaction previously sent by this client.
func (c *Call) SendReaction(emoji string) error {
	return c.eng.sendReaction(c.id, emoji)
}

// SetHandRaised announces this client's persistent hand state.
func (c *Call) SetHandRaised(raised bool) error {
	return c.eng.setHandRaised(c.id, raised)
}

// ErrScreenShareNeedsGroupCall is returned when a screen share is announced
// before there is anyone to tell: a 1:1 call nobody has answered yet, or a
// group call with no roster. Despite the name, answered 1:1 calls announce
// screen shares too.
var ErrScreenShareNeedsGroupCall = errors.New("meowcaller: screen sharing needs an answered call")

// ErrScreenShareNeedsVideo is returned when a screen share is started on a
// group call that is audio-only or whose local video is not flowing yet.
var ErrScreenShareNeedsVideo = errors.New("meowcaller: screen sharing requires an active local video plane")

// StartScreenShare announces a version-2 screen share. The display frames ride
// the call's video plane, so this client's video must already be on (and a
// group call must be a video call).
func (c *Call) StartScreenShare(screenShareID *uint32) error {
	return c.eng.setScreenShare(c.id, true, screenShareID)
}

// ErrNoDualStreamScreenShare is returned when a dual-stream screen share is
// started on a call whose media began without Client.SetDualStreamScreenShare,
// or screen frames are sent with no dual-stream share in progress.
var ErrNoDualStreamScreenShare = errors.New("meowcaller: call has no dual-stream screen layer")

// StartDualStreamScreenShare announces a version-3 screen share: the screen
// goes out on its own layer with SendScreenVideo while the camera keeps
// streaming with SendVideo. The call's media must have started with
// Client.SetDualStreamScreenShare on, and this client's video must be on.
// A peer whose own dual-stream switch is off fails to receive it.
//
// NOT VALIDATED: live-relay only.
func (c *Call) StartDualStreamScreenShare(screenShareID *uint32) error {
	return c.eng.setDualStreamScreenShare(c.id, screenShareID)
}

// StopScreenShare stops screen sharing without stopping camera video or ending
// the call, whichever version started it.
func (c *Call) StopScreenShare() error {
	return c.eng.setScreenShare(c.id, false, nil)
}

// SendScreenVideo sends one encoded H.264 access unit (Annex-B) of the shared
// screen during a dual-stream share, advancing the screen layer's RTP timestamp
// by duration (zero uses the sender's fallback frame step). The first frame
// after the share starts, and after OnScreenKeyframeRequest fires, must be an
// IDR; frames before it are dropped.
func (c *Call) SendScreenVideo(accessUnit []byte, duration time.Duration) error {
	return c.eng.sendScreenFrame(c.id, accessUnit, duration)
}

// OnScreenKeyframeRequest registers a callback for peer PLI/FIR feedback on our
// dual-stream screen layer. The screen encoder should make its next access unit
// an IDR.
func (c *Call) OnScreenKeyframeRequest(fn func()) {
	c.mu.Lock()
	c.onScreenKeyframeRequest = fn
	c.mu.Unlock()
}

func (c *Call) requestScreenKeyframe() {
	c.mu.Lock()
	fn := c.onScreenKeyframeRequest
	c.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// OnHandRaise registers a participant hand-state listener.
func (c *Call) OnHandRaise(fn func(HandRaiseState)) {
	c.mu.Lock()
	c.onHandRaise = fn
	c.mu.Unlock()
}

// OnScreenShare registers an independent screen-share state listener.
func (c *Call) OnScreenShare(fn func(ScreenShareState)) {
	c.mu.Lock()
	c.onScreenShare = fn
	c.mu.Unlock()
}

// ScreenShares returns the currently active participant screen shares.
func (c *Call) ScreenShares() []ScreenShareState {
	c.mu.Lock()
	defer c.mu.Unlock()
	shares := make([]ScreenShareState, 0, len(c.screenShares))
	for _, share := range c.screenShares {
		shares = append(shares, share)
	}
	return shares
}

// WaitingRoomState returns the latest sanitized call-link admission state.
func (c *Call) WaitingRoomState() (WaitingRoomState, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.waitingRoomState == nil {
		return WaitingRoomState{}, false
	}
	return cloneWaitingRoomState(*c.waitingRoomState), true
}

// OnWaitingRoomState registers a waiting-room listener and replays current state.
func (c *Call) OnWaitingRoomState(fn func(WaitingRoomState)) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/36d54857c74e45ccb08f6444a32d2afa13f20be9/datasheets/call-links-waiting-room.md#L62-L94
	c.mu.Lock()
	c.onWaitingRoomState = fn
	c.waitingCallbackGeneration++
	callbackGeneration := c.waitingCallbackGeneration
	var replay *WaitingRoomState
	if fn != nil && c.waitingRoomState != nil {
		state := cloneWaitingRoomState(*c.waitingRoomState)
		replay = &state
	}
	c.mu.Unlock()
	if replay == nil {
		return
	}
	c.enqueueNotification(func() {
		c.mu.Lock()
		if c.waitingCallbackGeneration != callbackGeneration ||
			c.onWaitingRoomState == nil {
			c.mu.Unlock()
			return
		}
		currentFn := c.onWaitingRoomState
		c.mu.Unlock()
		currentFn(*replay)
	})
}

// SetApprovalRequired changes call-link approval requirements for an admin call.
func (c *Call) SetApprovalRequired(ctx context.Context, enabled bool) error {
	return c.eng.setApprovalRequired(ctx, c.id, enabled)
}

// AdmitParticipant admits one waiting-room user.
func (c *Call) AdmitParticipant(ctx context.Context, user string) error {
	return c.eng.controlWaitingParticipant(ctx, c.id, user, true)
}

// DenyParticipant denies one waiting-room user.
func (c *Call) DenyParticipant(ctx context.Context, user string) error {
	return c.eng.controlWaitingParticipant(ctx, c.id, user, false)
}

func (c *Call) setWaitingRoomState(state WaitingRoomState) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/36d54857c74e45ccb08f6444a32d2afa13f20be9/datasheets/call-links-waiting-room.md#L62-L94
	stored := cloneWaitingRoomState(state)
	c.mu.Lock()
	if c.waitingRoomState != nil &&
		c.waitingRoomState.TransactionID != 0 &&
		state.TransactionID <= c.waitingRoomState.TransactionID {
		c.mu.Unlock()
		return
	}
	c.waitingRoomState = &stored
	c.waitingRoomGeneration++
	callbackGeneration := c.waitingCallbackGeneration
	c.mu.Unlock()
	c.enqueueNotification(func() {
		c.mu.Lock()
		if c.waitingCallbackGeneration != callbackGeneration ||
			c.onWaitingRoomState == nil {
			c.mu.Unlock()
			return
		}
		fn := c.onWaitingRoomState
		c.mu.Unlock()
		fn(cloneWaitingRoomState(stored))
	})
}

func (c *Call) setWaitingRoomAdmission() {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/36d54857c74e45ccb08f6444a32d2afa13f20be9/datasheets/call-links-waiting-room.md#L62-L94
	c.mu.Lock()
	if c.waitingRoomState == nil || !c.waitingRoomState.InWaitingRoom {
		c.mu.Unlock()
		return
	}
	c.waitingRoomState.InWaitingRoom = false
	c.waitingRoomGeneration++
	callbackGeneration := c.waitingCallbackGeneration
	state := cloneWaitingRoomState(*c.waitingRoomState)
	c.mu.Unlock()
	c.enqueueNotification(func() {
		c.mu.Lock()
		if c.waitingCallbackGeneration != callbackGeneration ||
			c.onWaitingRoomState == nil {
			c.mu.Unlock()
			return
		}
		fn := c.onWaitingRoomState
		c.mu.Unlock()
		fn(state)
	})
}

func (c *Call) enqueueNotification(notification func()) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/36d54857c74e45ccb08f6444a32d2afa13f20be9/datasheets/call-links-waiting-room.md#L62-L94
	if notification == nil {
		return
	}
	c.notifyMu.Lock()
	c.notifyQueue = append(c.notifyQueue, notification)
	if c.notifyRunning {
		c.notifyMu.Unlock()
		return
	}
	c.notifyRunning = true
	for len(c.notifyQueue) > 0 {
		next := c.notifyQueue[0]
		c.notifyQueue[0] = nil
		c.notifyQueue = c.notifyQueue[1:]
		c.notifyMu.Unlock()
		next()
		c.notifyMu.Lock()
	}
	c.notifyRunning = false
	c.notifyQueue = nil
	c.notifyMu.Unlock()
}

func (c *Call) dispatchHandRaise(state HandRaiseState) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/36d54857c74e45ccb08f6444a32d2afa13f20be9/datasheets/group-video-reactions.md#L31-L43
	c.mu.Lock()
	if c.handRaises == nil {
		c.handRaises = make(map[types.JID]bool)
	}
	key := state.Participant.ToNonAD()
	if state.Raised {
		c.handRaises[key] = true
	} else {
		delete(c.handRaises, key)
	}
	if c.groupState != nil {
		for i := range c.groupState.Participants {
			if c.groupState.Participants[i].JID.ToNonAD() == key {
				c.groupState.Participants[i].HandRaised = state.Raised
			}
		}
	}
	fn := c.onHandRaise
	c.mu.Unlock()
	if fn != nil {
		fn(state)
	}
}

func (c *Call) dispatchScreenShare(state ScreenShareState) {
	c.mu.Lock()
	if c.screenShares == nil {
		c.screenShares = make(map[types.JID]ScreenShareState)
	}
	key := state.Participant.ToNonAD()
	if state.Active {
		c.screenShares[key] = state
	} else {
		delete(c.screenShares, key)
	}
	fn := c.onScreenShare
	c.mu.Unlock()
	if fn != nil {
		fn(state)
	}
}

// pruneScreenShares drops the shares of participants a committed roster no
// longer lists as connected, and every share once the call is audio-only. Each
// dropped share is reported to the listener as stopped.
func (c *Call) pruneScreenShares(update groupCallUpdate) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/94c53e833805c58c9f5966b08d08c990650a651e/wacore/src/voip_control/group.rs#L161-L189
	connected := make(map[types.JID]struct{}, len(update.Participants))
	if update.Media != "audio" {
		for _, participant := range update.Participants {
			if participant.State == "connected" {
				connected[participant.JID.ToNonAD()] = struct{}{}
			}
		}
	}
	c.mu.Lock()
	var dropped []ScreenShareState
	for key, share := range c.screenShares {
		if _, ok := connected[key]; !ok {
			delete(c.screenShares, key)
			share.Active = false
			dropped = append(dropped, share)
		}
	}
	fn := c.onScreenShare
	c.mu.Unlock()
	if fn != nil {
		for _, share := range dropped {
			fn(share)
		}
	}
}

func cloneWaitingRoomState(state WaitingRoomState) WaitingRoomState {
	state.Users = append([]WaitingRoomUser(nil), state.Users...)
	return state
}

// Subscribe attaches p as the call's outbound audio player, replacing any previous one.
// While the player is Playing, its source frames are encoded and sent to the peer;
// otherwise silence is sent (the call must keep sending to hold the relay bridge).
func (c *Call) Subscribe(p *Player) {
	c.mu.Lock()
	c.player = p
	c.mu.Unlock()
}

// Play is a shortcut: it creates a Player, subscribes it, starts src, and returns the
// Player (use it for Pause/Stop/OnFinish).
func (c *Call) Play(src AudioSource) *Player {
	p := NewPlayer()
	c.Subscribe(p)
	p.Play(src)
	return p
}

// Receive attaches a sink for the peer's decoded audio (16 kHz mono frames), replacing
// any previous one. Without a sink the inbound audio is decoded and discarded.
func (c *Call) Receive(sink AudioSink) {
	c.mu.Lock()
	c.sink = sink
	c.mu.Unlock()
}

// ReceiveVideo attaches a sink for the peer's H.264 video, delivered as Annex-B access units
// (one per frame, reassembled on the RTP marker), replacing any previous one. Without a sink
// the inbound video is discarded. The video analog of Receive; AnnexBRecorder records to a
// .h264 file, or use VideoSinkFunc to forward to a callback.
//
// NOT VALIDATED: the inbound-video media path is unproven (no captured video-RTP vector).
func (c *Call) ReceiveVideo(sink VideoSink) {
	c.mu.Lock()
	c.videoSink = sink
	c.mu.Unlock()
}

// videoSinkRef returns the Call's current video sink under its lock.
func (c *Call) videoSinkRef() VideoSink {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.videoSink
}

// OnVideoState registers a callback fired for each inbound <video> state stanza — the peer's
// video on/off, the audio→video upgrade, and device orientation (rotate by Orientation × 90°).
func (c *Call) OnVideoState(fn func(VideoState)) {
	c.mu.Lock()
	c.onVideoState = fn
	c.mu.Unlock()
}

// OnVideoKeyframeRequest registers a callback for authenticated WhatsApp PLI/FIR
// feedback. Encoded video sources should make their next access unit an IDR.
func (c *Call) OnVideoKeyframeRequest(fn func()) {
	c.mu.Lock()
	c.onVideoKeyframeRequest = fn
	c.mu.Unlock()
}

// OnParticipantVideoFrame registers a callback for authenticated H.264 access
// units with their group participant identity. It is additive to ReceiveVideo.
func (c *Call) OnParticipantVideoFrame(fn func(ParticipantVideoFrame)) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/36d54857c74e45ccb08f6444a32d2afa13f20be9/datasheets/group-video-reactions.md#L32-L54
	c.mu.Lock()
	c.onParticipantVideoFrame = fn
	c.mu.Unlock()
}

func (c *Call) dispatchParticipantVideoFrame(frame ParticipantVideoFrame) bool {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/36d54857c74e45ccb08f6444a32d2afa13f20be9/datasheets/group-video-reactions.md#L32-L54
	c.mu.Lock()
	fn := c.onParticipantVideoFrame
	c.mu.Unlock()
	if fn == nil {
		return false
	}
	fn(cloneParticipantVideoFrame(frame))
	return true
}

// OnParticipantScreenFrame registers a callback for the H.264 access units of a
// participant's dual-stream (version 3) screen share, which WhatsApp sends as an
// auxiliary video stream next to the camera. Frames have ScreenShare set and carry
// the sharer's identity; they never reach ReceiveVideo or OnParticipantVideoFrame,
// which stay camera-only. A version-2 share replaces the camera on the camera
// stream and is not reported here. ScreenShareState.Version tells which a peer uses.
func (c *Call) OnParticipantScreenFrame(fn func(ParticipantVideoFrame)) {
	// Source of truth: WA Web VoIP wasm 5Cl8WJerEpu start_peer_screen_share_and_notify (func 12546) and call_create_auxiliary_screen_share_stream (func 12723): a V3 sharer's screen is decoded from an auxiliary stream, separate from the camera port
	c.mu.Lock()
	c.onParticipantScreenFrame = fn
	c.mu.Unlock()
}

func (c *Call) dispatchParticipantScreenFrame(frame ParticipantVideoFrame) bool {
	c.mu.Lock()
	fn := c.onParticipantScreenFrame
	c.mu.Unlock()
	if fn == nil {
		return false
	}
	fn(cloneParticipantVideoFrame(frame))
	return true
}

// OnReaction registers a callback for emoji reactions targeting this call.
func (c *Call) OnReaction(fn func(CallReaction)) {
	c.mu.Lock()
	c.onReaction = fn
	c.mu.Unlock()
}

func (c *Call) onReactionFn() func(CallReaction) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.onReaction
}

// RequestPeerVideoKeyframe asks the sender of video stream ssrc (0: whichever
// stream is received next) for a keyframe, the way a receiver whose decoder
// lost its reference does: an RTCP PLI goes out with that stream's next packet,
// rate-limited like the PLIs sent on packet loss. Use it when a frame was
// dropped or failed to decode after the depacketizer delivered it.
func (c *Call) RequestPeerVideoKeyframe(ssrc uint32) {
	c.peerKeyframeWanted.Store(1<<32 | uint64(ssrc))
}

// takePeerKeyframeRequest reports, once, whether the application asked for a
// keyframe on stream ssrc.
func (c *Call) takePeerKeyframeRequest(ssrc uint32) bool {
	if c == nil {
		return false
	}
	wanted := c.peerKeyframeWanted.Load()
	if wanted == 0 {
		return false
	}
	if target := uint32(wanted); target != 0 && target != ssrc {
		return false
	}
	return c.peerKeyframeWanted.CompareAndSwap(wanted, 0)
}

func (c *Call) requestVideoKeyframe() {
	c.mu.Lock()
	fn := c.onVideoKeyframeRequest
	c.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// onVideoStateFn returns the Call's video-state callback under its lock.
func (c *Call) onVideoStateFn() func(VideoState) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.onVideoState
}

// SendVideo sends one already-encoded H.264 access unit (Annex-B) to the peer — fed from an
// external encoder (browser WebCodecs, ffmpeg, hardware). Returns an error if the call has no
// active video media yet. meowcaller does not encode pixels (no pure-Go H.264 encoder); this
// is the video analog of writing a sample to a track.
//
// NOT VALIDATED: the video send media path is unproven.
func (c *Call) SendVideo(accessUnit []byte) error {
	return c.SendVideoWithDuration(accessUnit, 0)
}

// SendVideoWithDuration sends one already-encoded H.264 access unit and advances the
// outgoing RTP timestamp by duration for the next frame. A zero duration uses the sender
// fallback frame step.
func (c *Call) SendVideoWithDuration(accessUnit []byte, duration time.Duration) error {
	return c.eng.sendVideoFrame(c.id, accessUnit, duration)
}

// OnReady registers a callback fired once media is flowing (relay bound, first frames
// exchanged), at once if that happened before anyone was listening.
func (c *Call) OnReady(fn func()) {
	c.mu.Lock()
	c.onReady = fn
	late := fn != nil && c.ready && !c.readyNotified && c.phase != CallPhaseEnded
	if late {
		c.readyNotified = true
	}
	c.mu.Unlock()
	if late {
		fn()
	}
}

// OnEnd registers a callback fired when the call ends, with a short reason
// string. A call that ended before anyone was listening (the server refusing it
// at once) fires it right away.
func (c *Call) OnEnd(fn func(reason string)) {
	c.mu.Lock()
	c.onEnd = fn
	late := fn != nil && c.endPending
	reason := c.endReason
	if late {
		c.endPending = false
	}
	c.mu.Unlock()
	if late {
		fn(reason)
	}
}

func (c *Call) notifyReady() {
	c.mu.Lock()
	if c.phase == CallPhaseEnded {
		c.mu.Unlock()
		return
	}
	c.ready = true
	fn := c.onReady
	c.readyNotified = fn != nil
	c.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (c *Call) notifyEnd(reason string) {
	c.mu.Lock()
	fn := c.onEnd
	c.endPending, c.endReason = fn == nil, reason
	c.mu.Unlock()
	if fn != nil {
		fn(reason)
	}
}

// OnStateChange registers a callback fired on each phase transition.
func (c *Call) OnStateChange(fn func(CallPhase)) {
	c.mu.Lock()
	c.onState = fn
	c.mu.Unlock()
}

// OnPeerAccept registers a one-shot callback for the remote peer accepting an outgoing
// call. If acceptance arrived before registration, the callback is invoked immediately.
func (c *Call) OnPeerAccept(fn func()) {
	c.mu.Lock()
	c.onPeerAccept = fn
	shouldNotify := c.peerAccepted && !c.acceptNotified && fn != nil
	if shouldNotify {
		c.acceptNotified = true
	}
	c.mu.Unlock()
	if shouldNotify {
		fn()
	}
}

func (c *Call) markPeerAccepted() {
	c.mu.Lock()
	c.peerAccepted = true
	fn := c.onPeerAccept
	shouldNotify := !c.acceptNotified && fn != nil
	if shouldNotify {
		c.acceptNotified = true
	}
	c.mu.Unlock()
	if shouldNotify {
		fn()
	}
}

// SetMuted mutes or unmutes this client's microphone and tells the other side,
// whose call screen then shows it. While muted the call sends silence. On an
// outgoing call nobody has answered yet the state is kept and announced once
// someone answers.
func (c *Call) SetMuted(muted bool) error {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/src/voip/facade.rs#L3876-L3913
	return c.eng.setMuted(c, muted)
}

// AudioRate is the call's negotiated audio sampling rate: 16000, or 24000 or
// 48000 once both sides advertised super-wideband Opus (the server turns it on
// in <voip_settings>). A source implementing AudioRateListener is told when
// it changes, so it can encode its Opus frames at that rate.
// DTX reports whether the server asked for discontinuous transmission: the
// source's Opus encoder should run with DTX on (see AudioDTXListener), and the
// call leaves out the frames it marks as silence, as the shipped clients do.
func (c *Call) DTX() bool {
	return c != nil && c.dtx.Load()
}

// maxAudioResends is how often one of our audio packets is sent again at most.
// pliFreezeTimeout is how long the peer's video may show no picture before a
// keyframe is asked for.
func (c *Call) pliFreezeTimeout() time.Duration {
	if c == nil || c.pliFreezeMs.Load() <= 0 {
		return defaultPLIFreeze
	}
	return time.Duration(c.pliFreezeMs.Load()) * time.Millisecond
}

func (c *Call) maxAudioResends() int32 {
	if c == nil {
		return 0
	}
	return c.audioResends.Load()
}

func (c *Call) AudioRate() int {
	if c == nil {
		return SampleRate
	}
	if rate := int(c.audioRate.Load()); rate > 0 {
		return rate
	}
	return SampleRate
}

// IsMuted reports whether this client's microphone is muted.
func (c *Call) IsMuted() bool {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/src/voip/facade.rs#L3934-L3936
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.muted
}

func (c *Call) setMutedLocal(muted bool) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/src/voip/facade.rs#L3900-L3912
	c.mu.Lock()
	c.muted = muted
	c.mu.Unlock()
}

func (c *Call) isPeerAccepted() bool {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/src/voip/facade.rs#L3916-L3931
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peerAccepted
}

// MediaStats returns this call's media counters. All zero until media starts;
// still readable after the call ends.
func (c *Call) MediaStats() MediaStats {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181/src/voip/facade.rs#L3605-L3610
	return c.stats.snapshot()
}

// OnAudioHealth registers a callback fired when the call's audio stalls (no
// packets arriving) or goes silent (packets arriving, none becoming sound),
// and again every 10s while that lasts.
func (c *Call) OnAudioHealth(fn func(AudioHealth)) {
	c.mu.Lock()
	c.onAudioHealth = fn
	c.mu.Unlock()
}

func (c *Call) onAudioHealthFn() func(AudioHealth) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.onAudioHealth
}

// OnReconnecting registers a callback fired when the call starts reconnecting
// (true) after its media stopped, and when the media is back (false). A call
// that can't reconnect ends with reason CallEndConnectionLost.
func (c *Call) OnReconnecting(fn func(reconnecting bool)) {
	c.mu.Lock()
	c.onReconnecting = fn
	c.mu.Unlock()
}

// Reconnecting reports whether the call is reconnecting.
func (c *Call) Reconnecting() bool { return c.reconnecting.Load() }

func (c *Call) setReconnecting(reconnecting bool) {
	if c.reconnecting.Swap(reconnecting) == reconnecting {
		return
	}
	c.mu.Lock()
	fn := c.onReconnecting
	c.mu.Unlock()
	if fn != nil {
		fn(reconnecting)
	}
}

// OnMuteState registers a callback fired for each inbound WhatsApp mute_v2 state.
// The callback describes the remote party's microphone state: true means muted.
func (c *Call) OnMuteState(fn func(muted bool)) {
	c.mu.Lock()
	c.onMuteState = fn
	c.mu.Unlock()
}

// OnInviteRefused registers a callback fired when the server refuses the
// offer that invited someone into this call (for example they can't be
// called), or never answers it (code InviteUnanswered). The call itself goes on.
func (c *Call) OnInviteRefused(fn func(user types.JID, code string)) {
	c.mu.Lock()
	c.onInviteRefused = fn
	c.mu.Unlock()
}

func (c *Call) onInviteRefusedFn() func(types.JID, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.onInviteRefused
}

// OnPeerInterruption registers a callback fired when the other side's audio is
// taken over by something else (a phone call) and when it is given back. WhatsApp
// mutes the call and pauses video meanwhile; the media here simply goes quiet.
// user is whose audio it is, for group calls.
func (c *Call) OnPeerInterruption(fn func(user types.JID, interrupted bool)) {
	c.mu.Lock()
	c.onInterrupt = fn
	c.mu.Unlock()
}

// OnPeerBatteryLow registers a callback fired when the peer says its battery is low.
func (c *Call) OnPeerBatteryLow(fn func()) {
	c.mu.Lock()
	c.onBatteryLow = fn
	c.mu.Unlock()
}

func (c *Call) interruptFns() (func(types.JID, bool), func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.onInterrupt, c.onBatteryLow
}

// onMuteStateFn returns the Call's remote mute-state callback under its lock.
func (c *Call) onMuteStateFn() func(bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.onMuteState
}

// setPhase advances the call's phase and fires OnStateChange (used by the engine).
func (c *Call) setPhase(next CallPhase) {
	c.mu.Lock()
	// An ended call stays ended, whatever a relay that connects late says.
	if c.phase == next || c.phase == CallPhaseEnded {
		c.mu.Unlock()
		return
	}
	c.phase = next
	if next == CallPhaseActive && c.activeAt.IsZero() {
		c.activeAt = time.Now()
	}
	fn := c.onState
	c.mu.Unlock()
	if fn != nil {
		fn(next)
	}
}
