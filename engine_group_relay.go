package meowcaller

import (
	"bytes"
	"fmt"
	"slices"
	"sync"

	"github.com/purpshell/meowcaller/rtp"
	"github.com/purpshell/meowcaller/stun"
)

type groupRelayAllocateState struct {
	mu            sync.RWMutex
	packet        []byte
	key           []byte
	transactionID uint32
	hasGroup      bool
	// pids is the receiver subscription the current allocation carries.
	pids        []uint32
	hbhFECSSRCs [2]uint32
	// screen is our dual-stream screen layer, zero when dual stream is off.
	// screenSent is the Sharing value the current allocation carries.
	screen     stun.WasmScreenShareStream
	screenSent bool
	// resend makes the next Pending true: the allocation has to go to a
	// relay that has not had it yet.
	resend bool
}

func newGroupRelayAllocateStateWithHBHFEC(
	initial, initialKey []byte,
	hbhFECSSRCs [2]uint32,
) *groupRelayAllocateState {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/89ebce510859a415ef19e9b5d74b0006b60ba634/datasheets/group-video-reactions.md#L47-L53
	return &groupRelayAllocateState{
		packet:      bytes.Clone(initial),
		key:         bytes.Clone(initialKey),
		hbhFECSSRCs: hbhFECSSRCs,
	}
}

// SetScreenShare sets our dual-stream screen layer; a change in Sharing makes
// the next Pending true, since the relay forwards the layer only to the PIDs
// the allocation attached to it.
func (s *groupRelayAllocateState) SetScreenShare(screen stun.WasmScreenShareStream) {
	s.mu.Lock()
	s.screen = screen
	s.mu.Unlock()
}

func (s *groupRelayAllocateState) Current() []byte {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/a9e4195fb846a730f30ce98c26a7d1c03993fdb2/datasheets/group-media-relay-refresh.md#L60
	s.mu.RLock()
	defer s.mu.RUnlock()
	return bytes.Clone(s.packet)
}

// HasGroup reports whether a group allocation has replaced the 1:1 one.
func (s *groupRelayAllocateState) HasGroup() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.hasGroup
}

// Pending reports whether an allocation has to be sent: relayUpdate carries one
// not yet sent, or the receiver subscription changed under the current one. The
// relay forwards only the participants the allocation subscribed to, so someone
// who joins on a roster-only update stays unheard until it is sent again.
func (s *groupRelayAllocateState) Pending(relayUpdate *groupCallRelay, participantPIDs []uint32) bool {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/e0225b3a/wacore/src/voip/engine.rs#L1582-L1597
	if relayUpdate == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.hasGroup || s.resend || relayUpdate.TransactionID > s.transactionID ||
		!slices.Equal(s.pids, sortedUniquePIDs(participantPIDs)) || s.screen.Sharing != s.screenSent
}

func (s *groupRelayAllocateState) SendCurrent(send func([]byte) error) error {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/bcfb7f0c076b131422c22f024dfff080448e70f4/datasheets/group-media-relay-refresh.md#L59-L67
	if send == nil {
		return fmt.Errorf("meowcaller: relay keepalive send is nil")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return send(s.packet)
}

func (s *groupRelayAllocateState) ApplyWithSubscriptions(
	endpoint *relayEndpoint,
	relayUpdate *groupCallRelay,
	streamSSRCs [9]uint32,
	appDataSSRC uint32,
	participantPIDs []uint32,
	transactionID [12]byte,
	send func([]byte) error,
) (bool, error) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/99134bb900df3ee83a69d9a38112e623817597ae/datasheets/group-video-reactions.md#L36-L50
	if relayUpdate == nil {
		return false, nil
	}
	participantPIDs = sortedUniquePIDs(participantPIDs)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hasGroup && !s.resend && relayUpdate.TransactionID <= s.transactionID && slices.Equal(s.pids, participantPIDs) &&
		s.screen.Sharing == s.screenSent {
		return false, nil
	}
	if endpoint == nil || endpoint.relayName == "" || len(endpoint.addresses) == 0 ||
		endpoint.addresses[0].ipv4 == "" || endpoint.addresses[0].port == 0 {
		return false, fmt.Errorf("meowcaller: active relay endpoint is incomplete")
	}
	if len(relayUpdate.Key) == 0 {
		return false, fmt.Errorf("meowcaller: group relay has no key")
	}
	if send == nil {
		return false, fmt.Errorf("meowcaller: group relay send is nil")
	}

	var matched *groupCallRelayEndpoint
	for i := range relayUpdate.Endpoints {
		candidate := &relayUpdate.Endpoints[i]
		if candidate.RelayName == endpoint.relayName && candidate.IsFNA == endpoint.isFNA {
			matched = candidate
			break
		}
	}
	if matched == nil {
		return false, fmt.Errorf("meowcaller: active relay %s missing from group allocation", endpoint.relayName)
	}
	if int(matched.TokenID) >= len(relayUpdate.Tokens) || len(relayUpdate.Tokens[matched.TokenID]) == 0 {
		return false, fmt.Errorf("meowcaller: group relay token %d is missing", matched.TokenID)
	}
	endpointXOR, ok := stun.EncodeXorRelayEndpoint(endpoint.addresses[0].ipv4, endpoint.addresses[0].port)
	if !ok {
		return false, fmt.Errorf("meowcaller: active relay IPv4 is malformed")
	}
	packet := stun.BuildWasmStunAllocateRequestWithGroupSubscriptionsAndScreenShare(
		transactionID,
		relayUpdate.Tokens[matched.TokenID],
		endpointXOR,
		streamSSRCs,
		appDataSSRC,
		s.hbhFECSSRCs,
		s.screen,
		participantPIDs,
		relayUpdate.Key,
	)
	if err := send(packet); err != nil {
		return false, err
	}
	s.packet = append(s.packet[:0], packet...)
	s.key = append(s.key[:0], relayUpdate.Key...)
	// A subscription refresh re-sends the held allocation, which may be older
	// than one already recorded only if the caller passed a stale relay.
	s.transactionID = max(s.transactionID, relayUpdate.TransactionID)
	s.pids = participantPIDs
	s.screenSent = s.screen.Sharing
	s.hasGroup = true
	s.resend = false
	return true, nil
}

// Resend makes the allocation go out again on the next refresh, to whichever
// relay the call is bound to by then.
func (s *groupRelayAllocateState) Resend() {
	s.mu.Lock()
	s.resend = true
	s.mu.Unlock()
}

func buildRelayBindingSuccess(request, integrityKey []byte) ([]byte, bool) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/a9e4195fb846a730f30ce98c26a7d1c03993fdb2/datasheets/group-media-relay-refresh.md#L72-L92
	messageType, ok := stun.StunMessageType(request)
	if !ok || messageType != stun.MsgBindingRequest || len(integrityKey) == 0 {
		return nil, false
	}
	transactionID, ok := stun.StunTransactionID(request)
	if !ok || len(transactionID) != 12 {
		return nil, false
	}
	var transaction [12]byte
	copy(transaction[:], transactionID)
	return stun.EncodeStunRequest(stun.MsgBindingSuccess, transaction, nil, integrityKey, true), true
}

func (s *groupRelayAllocateState) SendBindingSuccess(
	request []byte,
	send func([]byte) error,
) ([]byte, bool, error) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/bcfb7f0c076b131422c22f024dfff080448e70f4/datasheets/group-media-relay-refresh.md#L77-L111
	if send == nil {
		return nil, false, fmt.Errorf("meowcaller: relay binding-success send is nil")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	response, ok := buildRelayBindingSuccess(request, s.key)
	if !ok {
		return nil, false, nil
	}
	if err := send(response); err != nil {
		return response, true, err
	}
	return response, true, nil
}

func groupRelayData(update groupCallUpdate, inbound bool) (*relayData, error) {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/a9e4195fb846a730f30ce98c26a7d1c03993fdb2/datasheets/group-media-relay-refresh.md#L64-L92
	if update.Relay == nil {
		return nil, fmt.Errorf("meowcaller: group call has no authoritative relay")
	}
	groupRelay := update.Relay
	rd := &relayData{
		relayKeyASCII: bytes.Clone(groupRelay.Key),
		relayTokens:   cloneByteSlices(groupRelay.Tokens),
		// The relay's own RTCP to us is keyed from the group block's
		// <hbh_key>, as a 1:1 relay block's is.
		hbhKey: bytes.Clone(groupRelay.HBHKey),
	}
	// A native-transport group block (records with a protocol attribute) is
	// dialed over plain UDP, like the 1:1 one in parseRelayData. Seen live
	// 2026-11-26: on these blocks DTLS finished and SCTP INIT was never
	// answered, so every group call sat on "connecting" and then gave up.
	native := slices.ContainsFunc(groupRelay.Endpoints, func(endpoint groupCallRelayEndpoint) bool {
		return endpoint.HasProtocol
	})
	for _, endpoint := range groupRelay.Endpoints {
		if endpoint.IPv4 == "" || endpoint.Port == 0 {
			continue
		}
		rd.endpoints = append(rd.endpoints, relayEndpoint{
			relayID: endpoint.RelayID, relayName: endpoint.RelayName,
			tokenID: endpoint.TokenID, authTokenID: endpoint.AuthTokenID,
			isFNA:     endpoint.IsFNA,
			addresses: []relayAddress{{ipv4: endpoint.IPv4, port: endpoint.Port}},
			plainUDP:  native,
			xpop:      endpoint.IsXPop,
		})
	}
	if getMediaRelayEndpoint(rd, inbound) == nil {
		return nil, fmt.Errorf("meowcaller: group relay has no usable endpoint")
	}
	return rd, nil
}

// webClientRelayPort is the relay port a web client's DataChannel transport uses.
const webClientRelayPort = 3478

// selectGroupRelayEndpoint picks the relay a group allocation goes to: the
// allocation's first usable endpoint, as the other participants do. A relay
// the call happens to be bound to already is NOT kept just because the
// allocation still lists it: the phones move to the first endpoint and a
// client left on a later one hears nobody (live capture, 2026-10-03, bom5c02
// kept while both phones went to del2c03). An FNA relay counts too: once a
// group call is down to two people the server lists one first and the phone
// moves there (live capture, 2026-11-27, phone on fdel1c03 while we sat on
// del2c01 and heard nothing). alreadyBound reports whether the chosen
// endpoint is one the call is connected to, so no redial is needed. Relays
// named in skip never answered an allocation in this call and are passed
// over, as long as another usable relay is left. elected is the relay the
// participants' latencies elect (electGroupRelay), empty while unknown; it goes
// before the first one.
func selectGroupRelayEndpoint(bound []relayEndpoint, groupRelay *relayData, elected string, skip map[string]bool) (target relayEndpoint, alreadyBound bool, ok bool) {
	// Source of truth: https://github.com/oxidezap/whatsapp-rust/blob/d9f78b806f1f4ca80c8008caa5846e5d542c2c55/wacore/src/voip/engine.rs#L3743-L3760
	if groupRelay == nil {
		return relayEndpoint{}, false, false
	}
	usable := func(endpoint *relayEndpoint) bool {
		return len(endpoint.addresses) != 0 &&
			endpoint.addresses[0].ipv4 != "" && endpoint.addresses[0].port != 0 &&
			int(endpoint.tokenID) < len(groupRelay.relayTokens) &&
			len(groupRelay.relayTokens[endpoint.tokenID]) != 0
	}
	if len(skip) > 0 {
		// Source of truth: WA VoIP wasm rEjXwUYzMaj: the call engine falls back from an
		// unanswering relay (xpop_to_1pop_fallback_count, func 13309; relay bind retries,
		// tp->max_bind_retries) instead of staying on it.
		left := slices.ContainsFunc(groupRelay.endpoints, func(endpoint relayEndpoint) bool {
			return usable(&endpoint) && !skip[endpoint.relayName]
		})
		if left {
			plain := usable
			usable = func(endpoint *relayEndpoint) bool {
				return plain(endpoint) && !skip[endpoint.relayName]
			}
		}
	}
	if slices.ContainsFunc(groupRelay.endpoints, func(endpoint relayEndpoint) bool {
		return endpoint.relayName == elected && usable(&endpoint)
	}) {
		anyRelay := usable
		usable = func(endpoint *relayEndpoint) bool {
			return anyRelay(endpoint) && endpoint.relayName == elected
		}
	}
	var preferred *relayEndpoint
	for i := range groupRelay.endpoints {
		endpoint := &groupRelay.endpoints[i]
		if !usable(endpoint) {
			continue
		}
		if endpoint.addresses[0].port == webClientRelayPort {
			preferred = endpoint
			break
		}
		if preferred == nil {
			preferred = endpoint
		}
	}
	if preferred == nil {
		return relayEndpoint{}, false, false
	}
	for _, have := range bound {
		if len(have.addresses) != 0 && have.relayName == preferred.relayName &&
			have.addresses[0] == preferred.addresses[0] {
			return *preferred, true, true
		}
	}
	return *preferred, false, true
}

// boundRelayEndpoints lists the offered endpoints behind the fanout's connected
// relays, primary first.
func boundRelayEndpoints(rd *relayData, names []string, inbound bool) []relayEndpoint {
	var bound []relayEndpoint
	if primary := getMediaRelayEndpoint(rd, inbound); primary != nil && len(names) > 0 && primary.relayName == names[0] {
		bound = append(bound, *primary)
		names = names[1:]
	}
	for _, name := range names {
		for _, endpoint := range rd.endpoints {
			if endpoint.relayName == name && len(endpoint.addresses) != 0 {
				bound = append(bound, endpoint)
				break
			}
		}
	}
	return bound
}

func connectedRemoteParticipantPIDs(update groupCallUpdate, selfID string) []uint32 {
	// Source of truth: https://github.com/purpshell/meowcaller/blob/99134bb900df3ee83a69d9a38112e623817597ae/datasheets/group-video-reactions.md#L40-L50
	var pids []uint32
	for _, participant := range update.Participants {
		if participant.State != "connected" {
			continue
		}
		for _, device := range participant.Devices {
			if !device.HasPID || rtp.FormatE2ESrtpParticipantID(device.JID.String()) == selfID {
				continue
			}
			pids = append(pids, device.PID)
		}
	}
	return pids
}
