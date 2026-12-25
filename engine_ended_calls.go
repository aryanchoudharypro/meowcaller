package meowcaller

import (
	"math"
	"strconv"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// endedCallsKept is how many ended calls the engine remembers, as many as WA's.
const endedCallsKept = 30

// endedCalls remembers the latest calls that ended, by call-id, with the group
// transaction they ended at (-1 for a 1:1 call). The server can deliver the same
// offer again after a call was declined or hung up, and that must not ring.
// The zero value is ready to use.
type endedCalls struct {
	ids  [endedCallsKept]string
	txns [endedCallsKept]int64
	next int
}

// add remembers a call that ended at transaction txn.
func (c *endedCalls) add(callID string, txn int64) {
	// Source of truth: WA Web VoIP wasm 42d4208f add_call_id_to_cache (func 12690, message_buffer.cc)
	if callID == "" {
		return
	}
	for i, id := range c.ids {
		if id == callID {
			c.txns[i] = max(c.txns[i], txn)
			return
		}
	}
	c.ids[c.next], c.txns[c.next] = callID, txn
	c.next = (c.next + 1) % endedCallsKept
}

// covers reports whether an offer for callID belongs to a call that already
// ended. A group offer with a newer transaction is a new invite to it and rings;
// txn is -1 for a 1:1 offer.
func (c *endedCalls) covers(callID string, txn int64) bool {
	// Source of truth: WA Web VoIP wasm 42d4208f message_buffer_pre_process_signaling_message (func 12709): "Ignoring expired offer because call has been terminated"
	for i, id := range c.ids {
		if id == callID && id != "" {
			return txn <= c.txns[i]
		}
	}
	return false
}

// SetIgnoreOffer sets which incoming offers are dropped without ringing or
// answering anything, as WhatsApp does for a call in a restricted chat; nil drops
// none.
func (c *Client) SetIgnoreOffer(fn func(*events.CallOffer) bool) {
	if fn == nil {
		c.eng.ignoreOffer.Store(nil)
		return
	}
	c.eng.ignoreOffer.Store(&fn)
}

// noteTerminated remembers a call whose terminate says it is over. A joinable
// terminate only ends our ringing, so it is not remembered.
func (e *engine) noteTerminated(callNode, action *waBinary.Node) {
	// Source of truth: WA Web VoIP wasm 42d4208f func 12702 (message_buffer.cc): "Recording 1-1 terminate", "Recording non-joinable group terminate transaction-id"
	if terminateIsJoinable(action) {
		return
	}
	ag := action.AttrGetter()
	txn := int64(-1)
	if callNode.AttrGetter().OptionalJIDOrEmpty("from").Server == "call" {
		if n, err := strconv.ParseUint(ag.OptionalString("transaction-id"), 10, 32); err == nil {
			txn = int64(n)
		}
	}
	e.mu.Lock()
	e.ended.add(ag.OptionalString("call-id"), txn)
	e.mu.Unlock()
}

// repeatedOffer reports why an offer must not ring again: we already have the
// call, or it ended before.
func (e *engine) repeatedOffer(callID string, group *groupCallUpdate) string {
	txn := int64(-1)
	if group != nil {
		txn = min(int64(group.TransactionID), math.MaxInt32)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if m := e.calls[callID]; m != nil && m.call != nil {
		return "current_call"
	}
	if e.ended.covers(callID, txn) {
		return "call_ended"
	}
	return ""
}

// isOwnUser reports whether jid is one of our own account's devices.
func (e *engine) isOwnUser(jid types.JID) bool {
	if e.c == nil || e.c.wa == nil || e.c.wa.Store == nil || jid.User == "" {
		return false
	}
	switch jid.Server {
	case types.HiddenUserServer, types.HostedLIDServer:
		return jid.User == e.c.wa.Store.GetLID().User
	case types.DefaultUserServer, types.HostedServer:
		return jid.User == e.c.wa.Store.GetJID().User
	}
	return false
}
