package meowcaller

import (
	"bytes"
	"sync"

	"github.com/purpshell/meowcaller/srtp"
)

// relayRTCPKeys holds the hop-by-hop SRTCP keys for the relay's own RTCP:
// the keyings derived from the current <hbh_key>, which one the relay's RTCP
// authenticated under, and the indexes of what we send it. Safe for
// concurrent use.
type relayRTCPKeys struct {
	mu         sync.Mutex
	key        []byte
	candidates []srtp.HbhSrtcpVariant
	chosen     int
	sendIndex  map[uint32]uint32
}

func newRelayRTCPKeys(hbhKey []byte) *relayRTCPKeys {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj recreate_and_setup_hbh_srtcp
	k := &relayRTCPKeys{chosen: -1}
	k.update(hbhKey)
	return k
}

// update takes the call's current <hbh_key>. A different valid key replaces
// the keyings and forgets which one the relay used, as WA rebuilds its
// hop-by-hop SRTCP on a new key (enable_hbh_srtcp_reset_on_hbh_key_change).
// It reports whether the keys changed.
func (k *relayRTCPKeys) update(hbhKey []byte) bool {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj setting enable_hbh_srtcp_reset_on_hbh_key_change -> recreate_and_setup_hbh_srtcp
	raw := srtp.HbhKeyBytes(hbhKey)
	if raw == nil {
		return false
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if bytes.Equal(raw, k.key) {
		return false
	}
	k.key = bytes.Clone(raw)
	k.candidates = srtp.HbhSrtcpReceiveCandidates(raw)
	k.chosen = -1
	k.sendIndex = make(map[uint32]uint32)
	return true
}

// keyings is how many keyings the current key gave.
func (k *relayRTCPKeys) keyings() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.candidates)
}

// unprotect opens one of the relay's RTCP packets, trying the keying that
// worked last first. It returns the keying's name.
func (k *relayRTCPKeys) unprotect(senderSSRC uint32, packet []byte) ([]byte, uint32, string, bool, bool) {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj recreate_and_setup_hbh_srtcp (receive downlink or plain)
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.chosen >= 0 {
		if plain, index, ok := srtp.UnprotectSrtcp(&k.candidates[k.chosen].Keys, senderSSRC, packet); ok {
			return plain, index, k.candidates[k.chosen].Name, true, false
		}
	}
	for i := range k.candidates {
		if i == k.chosen {
			continue
		}
		if plain, index, ok := srtp.UnprotectSrtcp(&k.candidates[i].Keys, senderSSRC, packet); ok {
			k.chosen = i
			return plain, index, k.candidates[i].Name, true, true
		}
	}
	return nil, 0, "", false, false
}

// protect seals RTCP of ours for the relay under the send keying that goes
// with the one the relay's RTCP authenticated under (uplink for downlink,
// plain for plain). It reports false until the relay's RTCP has told which.
func (k *relayRTCPKeys) protect(senderSSRC uint32, plain []byte) ([]byte, bool) {
	// Source of truth: WA Web VoIP wasm rEjXwUYzMaj recreate_and_setup_hbh_srtcp (send uplink or plain), AES_CM_128_HMAC_SHA1_80 (10-byte tag)
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.chosen < 0 {
		return nil, false
	}
	index := k.sendIndex[senderSSRC] + 1
	packet, err := srtp.ProtectSrtcp(&k.candidates[k.chosen].SendKeys, senderSSRC, index, plain)
	if err != nil {
		return nil, false
	}
	k.sendIndex[senderSSRC] = index
	return packet, true
}
