package meowcaller

import (
	"context"
	"strconv"

	"go.mau.fi/whatsmeow/types"

	"github.com/purpshell/meowcaller/signaling"
)

// groupRelayLatency is one relay of a group relay block as we report it.
type groupRelayLatency struct {
	relayName string
	latencyMs uint32
	address   []byte
}

// groupRelayLatencyReports lists each relay of the block once, with the
// server's measured round trip for us and its IPv4 te2 address. A cross-POP
// relay has no round trip and counts as 0 ms, as in WA's engine. Any other
// relay the server gave no round trip for is left out rather than guessed.
func groupRelayLatencyReports(relay *groupCallRelay) []groupRelayLatency {
	// Source of truth: WA VoIP wasm fill_relay_latency_msg (func 11757, wa_transport_batched_rl.cc) reports one latency per relay index.
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk get_relay_bind_latency (func 11722: "relay latency set to be zero for xpop relay"). find_best_relay (func 11718) takes the relay the most participants reported and only then the lowest latency, so one we leave out loses: on 2026-12-28 a phone went to del2c03 while we sat on the cross-POP del2c01, and nobody heard it.
	if relay == nil {
		return nil
	}
	seen := map[string]bool{}
	var reports []groupRelayLatency
	for _, ep := range relay.Endpoints {
		if ep.RelayName == "" || (ep.RTT == 0 && !ep.IsXPop) || len(ep.Address) != 6 || seen[ep.RelayName] {
			continue
		}
		seen[ep.RelayName] = true
		reports = append(reports, groupRelayLatency{relayName: ep.RelayName, latencyMs: ep.RTT, address: ep.Address})
	}
	return reports
}

// sendGroupRelayLatencies tells each connected participant our latency to
// every relay of the current group relay block, once per relay transaction and
// participant. Each client elects the relay from everyone's reports; a phone
// left with no report from us keeps the relay it was on, and when that relay
// is not in the new block nothing reaches us or it.
func (e *engine) sendGroupRelayLatencies(callID string) {
	// Source of truth: WA VoIP wasm send_or_enqueue_relay_latency (func 11757) and serialize_relay_latency (func 12343, transport.cc); peers apply them in wa_transport_p2p_set_remote_relay_latencies (func 11721) before find_best_relay (func 11718).
	peers := e.connectedGroupPeers(callID)
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil || m.groupUpdate == nil || m.groupUpdate.Relay == nil {
		e.mu.Unlock()
		return
	}
	relay := m.groupUpdate.Relay
	reports := groupRelayLatencyReports(relay)
	if m.relayLatencySent == nil || m.relayLatencyTransaction != relay.TransactionID {
		m.relayLatencySent = map[string]bool{}
		m.relayLatencyTransaction = relay.TransactionID
	}
	// Someone who left and came back within the transaction starts over.
	connected := make(map[string]bool, len(peers))
	for _, p := range peers {
		connected[p.User] = true
	}
	for user := range m.relayLatencySent {
		if !connected[user] {
			delete(m.relayLatencySent, user)
			delete(m.relayReports[relay.TransactionID], user)
		}
	}
	var fresh []types.JID
	if len(reports) > 0 {
		for _, p := range peers {
			if !m.relayLatencySent[p.User] {
				m.relayLatencySent[p.User] = true
				fresh = append(fresh, p)
			}
		}
	}
	txn := relay.TransactionID
	transactionID := strconv.FormatUint(uint64(txn), 10)
	creator := m.creator
	e.mu.Unlock()
	for _, peer := range fresh {
		sent := true
		for _, r := range reports {
			node := signaling.BuildRelayLatency(&signaling.RelayLatencyParams{
				CallID: callID, To: peer, CallCreator: creator,
				LatencyMs: r.latencyMs, RelayName: r.relayName, AddressBytes: r.address,
				TransactionID: transactionID,
			})
			node.Attrs["id"] = e.nextCallNodeID()
			if err := e.transmitCallNode(context.Background(), node); err != nil {
				e.c.log.Warn().Err(err).Str("call_id", callID).Str("to", peer.String()).Msg("send group relay latency failed")
				e.mu.Lock()
				if m := e.calls[callID]; m != nil && m.relayLatencyTransaction == txn {
					delete(m.relayLatencySent, peer.User)
				}
				e.mu.Unlock()
				sent = false
				break
			}
		}
		if !sent {
			continue
		}
		e.c.log.Info().Str("call_id", callID).Str("to", peer.String()).Str("transaction_id", transactionID).
			Int("relays", len(reports)).Msg("sent our group relay latencies")
	}
}

// shouldAnswerRelayProbe reports whether a participant's latency for one relay
// of a group call still needs an answer from us, and remembers it if so. Our own
// report answers it already, and two clients that answer each other's answers
// never stop: about 40 stanzas a second each way, seen live on 2026-12-28.
func (e *engine) shouldAnswerRelayProbe(callID string, from types.JID, transactionID, relayName string) bool {
	// Source of truth: none; WA's engine reports its latencies once per relay transaction and doesn't echo others'.
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.calls[callID]
	if m == nil || !m.group {
		return true
	}
	if m.groupUpdate != nil && m.groupUpdate.Relay != nil && m.relayLatencySent[from.User] &&
		transactionID == strconv.FormatUint(uint64(m.relayLatencyTransaction), 10) {
		for _, report := range groupRelayLatencyReports(m.groupUpdate.Relay) {
			if report.relayName == relayName {
				return false
			}
		}
	}
	key := from.User + "|" + transactionID + "|" + relayName
	if m.relayProbesAnswered[key] {
		return false
	}
	if m.relayProbesAnswered == nil {
		m.relayProbesAnswered = map[string]bool{}
	}
	m.relayProbesAnswered[key] = true
	return true
}
