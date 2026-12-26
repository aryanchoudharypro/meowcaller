package meowcaller

import (
	"bytes"
	"slices"
	"sync"

	"github.com/purpshell/meowcaller/rtp"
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
	sendIndex  uint32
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
	k.sendIndex = 0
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

// hopRTCPSSRC is the sender SSRC of hop-by-hop RTCP, ours and the relay's:
// WA's engine rewrites its feedback to it and drops relay RTCP under any other.
const hopRTCPSSRC = 1

// protectNACK seals a NACK of ours for the relay, under the send keying that
// goes with the one the relay's RTCP authenticated under (uplink for downlink,
// plain for plain), or the plain one until the relay has sent any. It reports
// false when the call has no hop-by-hop key.
func (k *relayRTCPKeys) protectNACK(mediaSSRC uint32, seqs []uint16) ([]byte, bool) {
	// Source of truth: WA VoIP wasm 42d4208f redirect_to_hbh_srtcp (func 8865: sender SSRC 1, profile bit cleared), validate_rtcp_fb_and_extract_media_ssrc (func 8863: "dropping RTCP with unexpected ssrc"), recreate_and_setup_hbh_srtcp (func 8973)
	k.mu.Lock()
	defer k.mu.Unlock()
	variant := k.chosen
	if variant < 0 {
		// ASSUMPTION: every relay seen so far used the plain keying; wrong once
		// one uses downlink, and then only until its first RTCP.
		variant = slices.IndexFunc(k.candidates, func(c srtp.HbhSrtcpVariant) bool { return c.Name == "plain" })
	}
	if variant < 0 {
		return nil, false
	}
	packet, err := srtp.ProtectSrtcp(&k.candidates[variant].SendKeys, hopRTCPSSRC, k.sendIndex+1,
		rtp.BuildGenericNACK(hopRTCPSSRC, mediaSSRC, seqs, false))
	if err != nil {
		return nil, false
	}
	k.sendIndex++
	return packet, true
}
