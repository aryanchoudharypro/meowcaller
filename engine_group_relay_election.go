package meowcaller

import (
	"strconv"

	"go.mau.fi/whatsmeow/types"
)

// relayElectionThresholdMs is how much lower a later relay's summed latency has
// to be to beat an earlier one that as many participants reported.
//
// ASSUMPTION: the server's client_relay_election_strategy is 1 and
// client_relay_election_latency_threshold_ms is 200, as in every group call
// block seen on 2026-12-28.
const relayElectionThresholdMs = 200

// noteGroupRelayReport remembers what a participant measured to the relays of
// one group relay transaction. As in WA's engine a higher latency than one
// already known is ignored.
func (e *engine) noteGroupRelayReport(callID string, from types.JID, transactionID string, probes []rlProbe) {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk wa_transport_p2p_set_remote_relay_latencies (func 11721: older transactions are rejected, future ones stashed) and apply_relay_latencies (func 11716: "Ignored higher latency").
	txn, err := strconv.ParseUint(transactionID, 10, 32)
	if err != nil || from.User == "" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.calls[callID]
	if m == nil || !m.group {
		return
	}
	if m.groupUpdate != nil && m.groupUpdate.Relay != nil {
		current := m.groupUpdate.Relay.TransactionID
		for known := range m.relayReports {
			if known < current {
				delete(m.relayReports, known)
			}
		}
		if uint32(txn) < current {
			return
		}
	}
	if m.relayReports == nil {
		m.relayReports = map[uint32]map[string]map[string]uint32{}
	}
	users := m.relayReports[uint32(txn)]
	if users == nil {
		users = map[string]map[string]uint32{}
		m.relayReports[uint32(txn)] = users
	}
	if users[from.User] == nil {
		users[from.User] = map[string]uint32{}
	}
	for _, probe := range probes {
		if known, ok := users[from.User][probe.relayName]; probe.relayName != "" && (!ok || probe.latency < known) {
			users[from.User][probe.relayName] = probe.latency
		}
	}
}

// electedGroupRelay is the relay everyone in the group call elects, or "" while
// that can't be told and the allocation's first relay stands.
func (e *engine) electedGroupRelay(callID string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.calls[callID]
	if m == nil || !m.group || m.groupUpdate == nil || m.groupUpdate.Relay == nil {
		return ""
	}
	self, _ := types.ParseJID(m.selfLID)
	var peers []string
	for _, participant := range m.groupUpdate.Participants {
		if participant.State == "connected" && participant.JID.User != self.User {
			peers = append(peers, participant.JID.User)
		}
	}
	return electGroupRelay(m.groupUpdate.Relay, peers, m.relayReports[m.groupUpdate.Relay.TransactionID])
}

// electGroupRelay runs WA's relay election over our own latencies and those of
// peers: the relay the most participants reported wins, and between equals the
// earlier one unless a later one is relayElectionThresholdMs better in total.
// It elects nothing until every peer has reported, so that reports coming in
// one by one don't move the call back and forth, nor when we have no latency
// of our own for one of the relays.
func electGroupRelay(relay *groupCallRelay, peers []string, reports map[string]map[string]uint32) string {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk find_best_relay (func 11718), called from update_best_relays (func 11720).
	if relay == nil || len(peers) == 0 {
		return ""
	}
	own := groupRelayLatencyReports(relay)
	names, crossPOP := map[string]bool{}, map[string]bool{}
	for _, endpoint := range relay.Endpoints {
		names[endpoint.RelayName] = true
		crossPOP[endpoint.RelayName] = crossPOP[endpoint.RelayName] || endpoint.IsXPop
	}
	if len(own) != len(names) {
		return ""
	}
	for _, peer := range peers {
		if len(reports[peer]) == 0 {
			return ""
		}
	}
	best, bestCount, bestTotal := "", 0, 0
	for _, report := range own {
		count, total := 1, int(report.latencyMs)
		for _, peer := range peers {
			latency, ok := reports[peer][report.relayName]
			if !ok && !crossPOP[report.relayName] {
				continue
			}
			// WA's clients always report a cross-POP relay, as 0. One that
			// doesn't is this library before 2026-12-29, which goes to the
			// allocation's first relay whatever the reports say.
			count, total = count+1, total+int(latency)
		}
		if count < 2 || count < bestCount {
			continue
		}
		if count > bestCount || total < bestTotal-relayElectionThresholdMs {
			best, bestCount, bestTotal = report.relayName, count, total
		}
	}
	return best
}
