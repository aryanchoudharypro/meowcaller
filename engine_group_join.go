package meowcaller

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/purpshell/meowcaller/signaling"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// joinWatchdog is how long a joined call may wait for the server's roster
// before the join is treated as failed.
const joinWatchdog = 20 * time.Second

// joinableMaxAge drops a joinable call nothing has reported on for this long.
// ASSUMPTION: WA clients poll the server for joinable calls (joinable client
// poll); we don't, so a call whose end we never hear about ages out instead.
const joinableMaxAge = 3 * time.Hour

// JoinableCall is a group call still going on that this account was invited to
// but isn't in: one it missed, declined or left.
type JoinableCall struct {
	CallID  string
	Creator types.JID
	// GroupJID is the group the call belongs to; empty for an ad-hoc call.
	GroupJID types.JID
	Video    bool
	// Connected is how many people were in the call when it was last seen.
	Connected int
	// Seen is when the call was last reported as going on.
	Seen time.Time
	// VoiceChat marks a group voice chat rather than a group call.
	VoiceChat bool
	// Phash is the voice chat's member hash; empty for a group call.
	Phash string
	// Others is who else was in the call when it was last seen. A call with no
	// group is known by them.
	Others []types.JID
}

// JoinableCalls lists the group calls this account can join right now.
func (c *Client) JoinableCalls() []JoinableCall {
	if c == nil || c.eng == nil {
		return nil
	}
	return c.eng.joinableSnapshot(time.Now())
}

// OnJoinableCalls registers a callback fired with the full list whenever a
// group call becomes joinable or stops being joinable.
func (c *Client) OnJoinableCalls(fn func([]JoinableCall)) {
	if c == nil || c.eng == nil {
		return
	}
	c.eng.mu.Lock()
	c.eng.onJoinable = fn
	c.eng.mu.Unlock()
}

// RestoreJoinableCalls lists group calls that were joinable when the app last
// ran. Call CheckOngoingCalls once connected to drop the ones that are over.
func (c *Client) RestoreJoinableCalls(calls []JoinableCall) {
	// Source of truth: WA Web WAWebVoipOngoingCallCollection loads its ongoing group calls from the message database at startup; WAWebVoipRevalidateOngoingCallsOnResume then checks them with the server.
	if c == nil || c.eng == nil {
		return
	}
	c.eng.restoreJoinable(calls)
}

func (e *engine) restoreJoinable(calls []JoinableCall) {
	e.mu.Lock()
	if e.joinable == nil {
		e.joinable = map[string]JoinableCall{}
	}
	for _, call := range calls {
		if _, known := e.joinable[call.CallID]; known || call.CallID == "" || call.Creator.IsEmpty() || e.calls[call.CallID] != nil {
			continue
		}
		e.joinable[call.CallID] = call
	}
	notify, list := e.onJoinable, e.joinableListLocked(time.Now())
	e.mu.Unlock()
	if notify != nil {
		notify(list)
	}
}

// JoinOngoingCall joins a group call from JoinableCalls. Like WA's
// joinOngoingCall it accepts the call late: the server then sends the roster
// and relay, and a participant sends the call key.
func (c *Client) JoinOngoingCall(ctx context.Context, callID string, video bool) (*Call, error) {
	if c == nil || c.eng == nil {
		return nil, errors.New("meowcaller: call signaling is unavailable")
	}
	return c.eng.joinOngoingCall(ctx, callID, video)
}

func (e *engine) joinOngoingCall(ctx context.Context, callID string, video bool) (*Call, error) {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/wasm.lock.json#L1-L4
	if err := e.requireRawCallAdapter(); err != nil {
		return nil, err
	}
	e.mu.Lock()
	joinable, ok := e.joinable[callID]
	if !ok {
		e.mu.Unlock()
		return nil, fmt.Errorf("meowcaller: no ongoing call %s to join", callID)
	}
	if e.calls[callID] != nil {
		e.mu.Unlock()
		return nil, fmt.Errorf("meowcaller: already in call %s", callID)
	}
	// Coming back to a call we started: the peer is someone else in it.
	peer := joinable.Creator
	if e.isOwnUser(peer) && len(joinable.Others) > 0 {
		peer = joinable.Others[0]
	}
	call := &Call{eng: e, id: callID, peer: peer, phase: CallPhaseConnecting}
	m := e.entry(callID)
	m.call = call
	m.group = true
	m.selfLID = e.c.wa.Store.GetLID().String()
	m.peerLID = peer.String()
	m.creator = joinable.Creator
	m.joinable = true
	m.from = types.NewJID(callID, "call")
	m.direction = CallDirectionIncoming
	m.setLocalVideo(video)
	m.remoteVideo = joinable.Video
	m.voiceChat = joinable.VoiceChat
	m.phash = joinable.Phash
	delete(e.joinable, callID)
	delete(e.ringingOffline, callID)
	notify, list := e.onJoinable, e.joinableListLocked(time.Now())
	e.mu.Unlock()
	if notify != nil {
		notify(list)
	}

	e.sendJoinLobby(ctx, callID, joinable.Creator)
	accept, err := signaling.BuildActiveGroupAccept(callID, joinable.Creator, e.nextCallNodeID(), video || joinable.Video)
	if err == nil {
		err = e.transmitCallNode(ctx, accept)
	}
	if err != nil {
		e.finishCall(callID, "join_failed")
		e.keepJoinable(joinable)
		return nil, fmt.Errorf("meowcaller: join ongoing call: %w", err)
	}
	e.c.log.Info().Str("call_id", callID).Bool("video", video).Msg("joining ongoing group call")
	go e.watchJoin(callID, call)
	return call, nil
}

// keepJoinable lists a call as joinable again after a join that never got out,
// so it can be tried once more.
func (e *engine) keepJoinable(call JoinableCall) {
	// Source of truth: none; a refused or ended call is dropped by its own path.
	e.mu.Lock()
	if e.joinable == nil {
		e.joinable = map[string]JoinableCall{}
	}
	e.joinable[call.CallID] = call
	notify, list := e.onJoinable, e.joinableListLocked(time.Now())
	e.mu.Unlock()
	if notify != nil {
		notify(list)
	}
}

// joinLobbyWait is how long a join waits for the server to answer its lobby
// before it accepts anyway.
const joinLobbyWait = 3 * time.Second

// sendJoinLobby sends the <lobby> WA's engine opens a join with and waits a
// moment for its ack, whose group_info gives the roster before we accept
// (WA sends the accept before the ack too when the user is quick:
// joinable_accept_before_lobby_ack). A refused or unanswered lobby still
// goes on to the accept, which the server answers for itself.
func (e *engine) sendJoinLobby(ctx context.Context, callID string, creator types.JID) {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj join_ongoing_call_internal (func 12625, voip_signaling_offer_for_join) then handle_offer (func 13718) make_and_send_lobby_msg for is_for_rejoin, and handle_lobby_ack ("Received kMessageTypeLobbyAck with %d participants").
	id := e.nextCallNodeID()
	lobby, err := signaling.BuildGroupLobby(callID, creator, id)
	if err != nil {
		e.c.log.Warn().Err(err).Str("call_id", callID).Msg("build join lobby failed")
		return
	}
	done := make(chan struct{})
	e.mu.Lock()
	if m := e.calls[callID]; m != nil {
		m.lobbyID, m.lobbyAcked = id, done
	}
	e.mu.Unlock()
	if err = e.transmitCallNode(ctx, lobby); err != nil {
		e.c.log.Warn().Err(err).Str("call_id", callID).Msg("send join lobby failed")
		return
	}
	select {
	case <-done:
	case <-time.After(joinLobbyWait):
		e.c.log.Debug().Str("call_id", callID).Msg("join lobby not answered in time; accepting anyway")
	case <-ctx.Done():
	}
}

// CheckOngoingCalls asks the server about every group call listed as
// joinable, as WA Web does when its offline queue has drained and every five
// minutes after: a call the server no longer knows stops being joinable, and
// one it reports with nobody in it too.
func (c *Client) CheckOngoingCalls(ctx context.Context) {
	// Source of truth: WA Web WAWebVoipCheckOngoingCalls (run on offline delivery end and by a periodic task, interval 300) -> checkOngoingCalls -> VoIP wasm rEjXwUYzMaj wa_call_check_ongoing_call (func 12476) -> make_and_send_lobby_query (func 13623) for each call that is not the active one.
	if c == nil || c.eng == nil {
		return
	}
	c.eng.checkOngoingCalls(ctx)
}

func (e *engine) checkOngoingCalls(ctx context.Context) {
	e.mu.Lock()
	var calls []JoinableCall
	for id, j := range e.joinable {
		if e.calls[id] == nil {
			calls = append(calls, j)
		}
	}
	e.mu.Unlock()
	for _, j := range calls {
		id := e.nextCallNodeID()
		query, err := signaling.BuildGroupLobbyQuery(j.CallID, j.Creator, id)
		if err != nil {
			e.c.log.Debug().Err(err).Str("call_id", j.CallID).Msg("build lobby query failed")
			continue
		}
		e.mu.Lock()
		if e.lobbyQueries == nil {
			e.lobbyQueries = map[string]string{}
		}
		e.lobbyQueries[id] = j.CallID
		e.mu.Unlock()
		if err := e.transmitCallNode(ctx, query); err != nil {
			e.mu.Lock()
			delete(e.lobbyQueries, id)
			e.mu.Unlock()
			e.c.log.Debug().Err(err).Str("call_id", j.CallID).Msg("send lobby query failed")
			continue
		}
		e.c.log.Debug().Str("call_id", j.CallID).Msg("asked the server whether a joinable call is still going on")
	}
}

// onLobbyQueryAck applies the server's answer to a lobby query: a refusal
// means the call is over; a roster refreshes how many are in it, and an
// empty one ends it.
func (e *engine) onLobbyQueryAck(ack *waBinary.Node, id string) bool {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj handle_lobby_ack ("Received kMessageTypeLobbyAck with %d participants") and its "lobby nacked event".
	e.mu.Lock()
	callID, ok := e.lobbyQueries[id]
	delete(e.lobbyQueries, id)
	e.mu.Unlock()
	if !ok {
		return false
	}
	if code := ack.AttrGetter().OptionalString("error"); code != "" {
		e.c.log.Info().Str("call_id", callID).Str("error_code", code).Msg("server refused the lobby query; call is over")
		e.forgetJoinable(callID, "lobby_query_nack")
		return true
	}
	update, has, err := signaling.ParseInitialGroupCallAck(ack)
	if err != nil || !has {
		e.c.log.Debug().Err(err).Str("call_id", callID).Bool("has_group_info", has).Msg("lobby query answered without a roster")
		return true
	}
	roster, self := groupCallUpdateFromSignaling(*update), e.c.wa.Store.GetLID().String()
	connected := connectedOthers(roster, self)
	if connected == 0 {
		e.forgetJoinable(callID, "lobby_query_empty")
		return true
	}
	e.mu.Lock()
	joinable, ok := e.joinable[callID]
	if !ok || e.calls[callID] != nil {
		e.mu.Unlock()
		return true
	}
	joinable.Connected = connected
	joinable.Others = connectedOtherJIDs(roster, self)
	joinable.Seen = time.Now()
	e.joinable[callID] = joinable
	notify, list := e.onJoinable, e.joinableListLocked(time.Now())
	e.mu.Unlock()
	if notify != nil {
		notify(list)
	}
	return true
}

// onLobbyAck notes the server's answer to a join lobby. A refusal is logged;
// the join's accept still decides.
func (e *engine) onLobbyAck(ack *waBinary.Node) bool {
	id := ack.AttrGetter().OptionalString("id")
	if id == "" {
		return false
	}
	e.mu.Lock()
	var done chan struct{}
	var callID string
	for cid, m := range e.calls {
		if m.lobbyID == id && m.lobbyAcked != nil {
			done, callID = m.lobbyAcked, cid
			m.lobbyAcked = nil
			break
		}
	}
	e.mu.Unlock()
	if done == nil {
		return false
	}
	if code := ack.AttrGetter().OptionalString("error"); code != "" {
		e.c.log.Warn().Str("call_id", callID).Str("error_code", code).Msg("server refused the join lobby; accepting anyway")
	} else {
		e.c.log.Info().Str("call_id", callID).Msg("join lobby answered")
	}
	close(done)
	return true
}

// watchJoin ends a join the server never answered with a roster, so the call
// doesn't sit connecting forever.
func (e *engine) watchJoin(callID string, call *Call) {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/wasm.lock.json#L1-L4
	time.Sleep(joinWatchdog)
	e.mu.Lock()
	m := e.calls[callID]
	stalled := m != nil && m.call == call && m.groupUpdate == nil
	e.mu.Unlock()
	if !stalled {
		return
	}
	e.c.log.Warn().Str("call_id", callID).Msg("ongoing group call join got no roster; giving up")
	e.finishCall(callID, CallEndJoinFailed)
}

// CallEndJoinFailed is the OnEnd reason for a JoinOngoingCall the server never
// let in, usually because the call had already ended.
const CallEndJoinFailed = "join_failed"

// noteJoinableLocked records the group call m as joinable when it ends for us
// but not for everyone: an invite we missed or declined, or a call we left
// while others stayed. Caller holds e.mu.
func (e *engine) noteJoinableLocked(callID string, m *engineCall, phase CallPhase, reason string, now time.Time) bool {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/wasm.lock.json#L1-L4
	if m == nil || !m.group || m.link || m.groupUpdate == nil || !(m.joinable || m.groupUpdate.Joinable || m.voiceChat) || m.creator.IsEmpty() {
		return false
	}
	switch reason {
	case "group_call_ended", "accepted_elsewhere", "screened_elsewhere", CallEndJoinFailed:
		return false
	}
	connected := connectedOthers(*m.groupUpdate, m.selfLID)
	left := phase == CallPhaseActive || phase == CallPhaseConnecting
	missed := m.direction == CallDirectionIncoming && phase == CallPhaseRinging
	if !missed && !(left && connected > 0) {
		return false
	}
	if e.joinable == nil {
		e.joinable = map[string]JoinableCall{}
	}
	e.joinable[callID] = JoinableCall{
		CallID: callID, Creator: m.creator, GroupJID: m.groupUpdate.GroupJID,
		Video: m.groupUpdate.Media == "video" || m.remoteVideo, Connected: connected, Seen: now,
		VoiceChat: m.voiceChat, Phash: m.phash, Others: connectedOtherJIDs(*m.groupUpdate, m.selfLID),
	}
	return true
}

// noteOfflineJoinable records a group call we were invited to while offline
// as joinable, if its roster says it's open to latecomers and someone is in
// it. A terminate or roster further on in the offline backlog drops it again
// once the call has ended.
func (e *engine) noteOfflineJoinable(ev *events.CallOffer, update groupCallUpdate, voiceChat bool) {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/wasm.lock.json#L1-L4
	creator := ev.CallCreator
	if creator.IsEmpty() {
		creator = update.CallCreator
	}
	connected := connectedOthers(update, e.c.wa.Store.GetLID().String())
	// A voice chat notice carries no joinable flag: anyone in the group may
	// join while someone is in it.
	if !(update.Joinable || voiceChat) || connected == 0 || creator.IsEmpty() {
		e.c.log.Debug().Str("call_id", ev.CallID).Bool("joinable", update.Joinable).Int("connected", connected).
			Msg("offline group offer not joinable")
		return
	}
	seen := ev.Timestamp
	now := time.Now()
	if seen.IsZero() || seen.After(now) {
		seen = now
	}
	e.mu.Lock()
	if e.calls[ev.CallID] != nil {
		e.mu.Unlock()
		return
	}
	if e.joinable == nil {
		e.joinable = map[string]JoinableCall{}
	}
	groupJID := update.GroupJID
	if groupJID.IsEmpty() {
		groupJID = ev.GroupJID
	}
	if e.ringingOffline == nil {
		e.ringingOffline = map[string]bool{}
	}
	e.ringingOffline[ev.CallID] = true
	e.joinable[ev.CallID] = JoinableCall{
		CallID: ev.CallID, Creator: creator, GroupJID: groupJID,
		Video: update.Media == "video" || ev.Video, Connected: connected, Seen: seen,
		VoiceChat: voiceChat, Others: connectedOtherJIDs(update, e.c.wa.Store.GetLID().String()),
	}
	if voiceChat {
		joinableCall := e.joinable[ev.CallID]
		joinableCall.Phash = signaling.OfferPhash(ev.Data)
		e.joinable[ev.CallID] = joinableCall
	}
	notify, list := e.onJoinable, e.joinableListLocked(now)
	e.mu.Unlock()
	e.c.log.Info().Str("call_id", ev.CallID).Int("connected", connected).Msg("group call missed while offline is joinable")
	if notify != nil {
		notify(list)
	}
}

// onJoinableTerminate handles a terminate for a call we're not in: unless it
// says the call stays joinable, the call is over.
func (e *engine) onJoinableTerminate(callID, reason string, joinable bool) {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/wasm.lock.json#L1-L4
	e.mu.Lock()
	ringing := e.ringingOffline[callID]
	delete(e.ringingOffline, callID)
	e.mu.Unlock()
	// The first terminate after an offline offer ends its ringing, as it
	// would for a ringing call we missed live: only these reasons end the
	// call itself.
	if ringing && reason != "group_call_ended" && reason != "accepted_elsewhere" && reason != "screened_elsewhere" {
		return
	}
	if joinable && reason != "group_call_ended" {
		return
	}
	e.forgetJoinable(callID, "terminate")
}

// onJoinableGroupUpdate refreshes a joinable call from a roster that arrived
// after we left it; a roster with nobody connected means the call is over.
func (e *engine) onJoinableGroupUpdate(update groupCallUpdate) bool {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/wasm.lock.json#L1-L4
	self := e.c.wa.Store.GetLID().String()
	e.mu.Lock()
	joinable, ok := e.joinable[update.CallID]
	if !ok || e.calls[update.CallID] != nil {
		e.mu.Unlock()
		return false
	}
	connected := connectedOthers(update, self)
	// These rosters don't say joinable="1" even while the call is: the server
	// sends one right after we leave, and only an empty call is over.
	if connected == 0 {
		e.mu.Unlock()
		e.forgetJoinable(update.CallID, "empty_roster")
		return true
	}
	joinable.Connected = connected
	joinable.Others = connectedOtherJIDs(update, self)
	joinable.Seen = time.Now()
	if update.Media == "video" {
		joinable.Video = true
	}
	e.joinable[update.CallID] = joinable
	notify, list := e.onJoinable, e.joinableListLocked(time.Now())
	e.mu.Unlock()
	if notify != nil {
		notify(list)
	}
	return true
}

func (e *engine) forgetJoinable(callID, why string) {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/wasm.lock.json#L1-L4
	e.mu.Lock()
	if _, ok := e.joinable[callID]; !ok {
		e.mu.Unlock()
		return
	}
	delete(e.joinable, callID)
	delete(e.ringingOffline, callID)
	notify, list := e.onJoinable, e.joinableListLocked(time.Now())
	e.mu.Unlock()
	e.c.log.Debug().Str("call_id", callID).Str("why", why).Msg("group call no longer joinable")
	if notify != nil {
		notify(list)
	}
}

func (e *engine) joinableSnapshot(now time.Time) []JoinableCall {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/wasm.lock.json#L1-L4
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.joinableListLocked(now)
}

// joinableListLocked drops aged-out entries and lists the rest, newest first.
// Caller holds e.mu.
func (e *engine) joinableListLocked(now time.Time) []JoinableCall {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/wasm.lock.json#L1-L4
	list := make([]JoinableCall, 0, len(e.joinable))
	for id, call := range e.joinable {
		if now.Sub(call.Seen) > joinableMaxAge {
			delete(e.joinable, id)
			continue
		}
		list = append(list, call)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Seen.After(list[j].Seen) })
	return list
}

// connectedOthers counts the connected participants in update other than us.
func connectedOthers(update groupCallUpdate, selfLID string) int {
	return len(connectedOtherJIDs(update, selfLID))
}

// connectedOtherJIDs lists the connected participants in update other than us.
func connectedOtherJIDs(update groupCallUpdate, selfLID string) []types.JID {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/wasm.lock.json#L1-L4
	self, _ := types.ParseJID(selfLID)
	var others []types.JID
	for _, p := range update.Participants {
		if p.State == "connected" && p.JID.User != self.User {
			others = append(others, p.JID.ToNonAD())
		}
	}
	return others
}

// terminateIsJoinable reads a raw terminate's joinable flag, which marks a
// terminate that ends our ringing but not the call.
func terminateIsJoinable(action *waBinary.Node) bool {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/wasm.lock.json#L1-L4
	return action.AttrGetter().OptionalString("joinable") == "1"
}

// groupTerminateIgnored reports why a terminate must not end the group call we
// are in, or "" when it ends it. WA's engine drops a terminate whose
// transaction-id is older than the roster, a one-to-one terminate (no
// transaction-id, not from the call) once the call is a group call, and a
// joinable terminate while we are in the call, unless it says another of our
// devices took the call.
func (e *engine) groupTerminateIgnored(callNode, action *waBinary.Node) string {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj preprocess_incoming_message (func 13712: "Ignoring out-of-order terminate for group call", "Ignoring one-to-one terminate in group call") and handle_terminate (func 13707: "ignoring joinable terminate in %s state")
	ag := action.AttrGetter()
	callID := ag.OptionalString("call-id")
	e.mu.Lock()
	m := e.calls[callID]
	var rosterTxID uint32
	inCall := false
	if m != nil && m.group {
		if m.groupUpdate != nil {
			rosterTxID = m.groupUpdate.TransactionID
		}
		if m.call != nil {
			phase := m.call.State()
			inCall = phase == CallPhaseActive || phase == CallPhaseConnecting
		}
	}
	group := m != nil && m.group
	e.mu.Unlock()
	if !group || !inCall {
		return ""
	}
	switch ag.OptionalString("reason") {
	case "accepted_elsewhere", "screened_elsewhere", "rejected_elsewhere", "device_switch":
		return ""
	}
	if txID := ag.OptionalString("transaction-id"); txID != "" {
		if tx, err := strconv.ParseUint(txID, 10, 32); err == nil && uint32(tx) < rosterTxID {
			return "out_of_order"
		}
	} else if from := callNode.AttrGetter().OptionalJIDOrEmpty("from"); from.Server != "call" {
		return "one_to_one_terminate"
	}
	if terminateIsJoinable(action) {
		return "joinable_while_in_call"
	}
	return ""
}

// oneToOneTerminateIgnored reports why a terminate must not end the answered
// 1:1 call we are in: WA's engine ignores any message from a device of the
// peer other than the one in the call. It only says so when both are device
// addresses of the same account, so an address in another form never keeps a
// call from ending.
func (e *engine) oneToOneTerminateIgnored(callNode, action *waBinary.Node) string {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj validate_incoming_message_for_current_call (func 13712: "ignore message from non active device of peer")
	callID := action.AttrGetter().OptionalString("call-id")
	from := callNode.AttrGetter().OptionalJIDOrEmpty("from")
	if e.fromOtherCalleeDevice(callID, from) {
		return "other_peer_device"
	}
	if e.fromRingingLinkedDevice(callID, from) {
		return "linked_device_stopped_ringing"
	}
	switch action.AttrGetter().OptionalString("reason") {
	case "accepted_elsewhere", "screened_elsewhere", "rejected_elsewhere", "device_switch":
		return ""
	}
	e.mu.Lock()
	m := e.calls[callID]
	var active string
	answered := false
	if m != nil && !m.group && m.call != nil && m.call.State() == CallPhaseActive {
		active = m.peerLID
		answered = m.direction == CallDirectionIncoming || m.call.isPeerAccepted()
	}
	e.mu.Unlock()
	if !answered || active == "" || from.IsEmpty() {
		return ""
	}
	if !strings.Contains(active, ":") {
		return ""
	}
	peer, err := types.ParseJID(active)
	if err != nil || peer.User != from.User || peer.Server != from.Server || peer.Device == from.Device {
		return ""
	}
	return "other_peer_device"
}
