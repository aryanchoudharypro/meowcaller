package meowcaller

import (
	"context"
	"encoding/binary"
	"slices"

	"github.com/rs/zerolog"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/purpshell/meowcaller/signaling"
)

// maxOfferRetries is the last enc retry count a callee device is answered
// for; WA Web stops asking after 5 ("rejectCallWithReasonEnc max retry").
const maxOfferRetries = 5

// resendOfferOnDecryptionFailure answers a callee device that could not
// decrypt our offer (<reject reason="enc" count><registration/>): its Signal
// session is dropped when its registration id changed, and the offer is
// rebuilt and sent to that device alone with the call key sealed afresh.
func (e *engine) resendOfferOnDecryptionFailure(ev *events.CallReject) {
	// Source of truth: WA Web WAWebHandleVoipCallEvents (handleRetryRequest type voip_1x1_retry, then resendOfferOnDecryptionFailure) and VoIP wasm rEjXwUYzMaj handle_reject (func 13716: "Invalid retry count", "Ignore retry request if callee is determined", "Ignoring resend attempt: retry count in reject message %d <= last retry count %d") and rebuild_and_send_retry_offer (func 13744).
	retry, ok := e.claimOfferRetry(ev)
	if !ok {
		return
	}
	device, count, registrationID, callKey, log := retry.device, retry.count, retry.registrationID, retry.callKey, retry.log
	defer clear(callKey)

	ctx := context.Background()
	cli := e.c.wa
	e.dropStaleSession(ctx, device, registrationID, log)
	ciphertext, encType, needIdentity, err := encryptCallKeyForDevice(ctx, cli, device, callKey)
	if err != nil {
		log.Warn().Err(err).Msg("sealing the call key again failed")
		return
	}
	var deviceIdentity []byte
	if needIdentity {
		if deviceIdentity, err = proto.Marshal(cli.Store.Account); err != nil {
			log.Warn().Err(err).Msg("marshal device identity failed")
			return
		}
	}
	var privacyToken []byte
	if pt, ptErr := cli.Store.PrivacyTokens.GetPrivacyToken(ctx, retry.peer); ptErr == nil && pt != nil {
		privacyToken = pt.Token
	}
	offer := signaling.BuildOffer(&signaling.OfferParams{
		AudioRates:     retry.rates,
		CallID:         ev.CallID,
		To:             device,
		CallCreator:    retry.creator,
		DeviceKeys:     []signaling.OfferDeviceKey{{DeviceJid: device, Ciphertext: ciphertext, EncType: encType, RetryCount: count}},
		PrivacyToken:   privacyToken,
		Capability:     signaling.CapabilityOffer,
		DeviceIdentity: deviceIdentity,
		Video:          retry.video,
	})
	offerID := cli.GenerateMessageID()
	offer.Attrs["id"] = offerID
	e.mu.Lock()
	if m := e.calls[ev.CallID]; m != nil {
		if m.retryOfferIDs == nil {
			m.retryOfferIDs = make(map[string]bool)
		}
		m.retryOfferIDs[offerID] = true
	}
	e.mu.Unlock()
	if err = e.transmitCallNode(ctx, offer); err != nil {
		log.Warn().Err(err).Msg("sending the offer again failed")
		return
	}
	log.Info().Str("enc_type", encType).Msg("offer sent again to a device that could not decrypt it")
}

// encRejectRetry reads count and the 4-byte <registration> of an enc reject.
func encRejectRetry(reject *waBinary.Node) (count int, registrationID uint32, ok bool) {
	if reject == nil {
		return 0, 0, false
	}
	ag := reject.AttrGetter()
	count = ag.OptionalInt("count")
	reg, found := reject.GetOptionalChildByTag("registration")
	raw, _ := reg.Content.([]byte)
	if !found || len(raw) != 4 {
		return count, 0, false
	}
	return count, binary.BigEndian.Uint32(raw), true
}

type offerRetry struct {
	device, creator, peer types.JID
	count                 int
	registrationID        uint32
	callKey               []byte
	rates                 []string
	video                 bool
	log                   zerolog.Logger
}

// claimOfferRetry checks an enc reject against WA's rules and records its
// count: a usable count from a device the offer went to, newer than the last
// one, while nobody has answered yet.
func (e *engine) claimOfferRetry(ev *events.CallReject) (offerRetry, bool) {
	device := ev.From
	count, registrationID, ok := encRejectRetry(ev.Data)
	log := e.c.log.With().Str("call_id", ev.CallID).Stringer("device_jid", device).Int("count", count).Logger()
	if !ok || count < 0 || count > maxOfferRetries {
		log.Info().Msg("enc reject without a usable retry count; that device keeps silent, the others ring on")
		return offerRetry{}, false
	}
	e.mu.Lock()
	m := e.calls[ev.CallID]
	if m == nil || m.call == nil || m.group || m.direction != CallDirectionOutgoing {
		e.mu.Unlock()
		return offerRetry{}, false
	}
	// Media starts as soon as the offer's ack brings a relay, so the phase is
	// Connecting long before anyone answers: only an accept or the end of the
	// call settles it.
	if m.call.State() == CallPhaseEnded || m.call.isPeerAccepted() {
		e.mu.Unlock()
		log.Debug().Msg("callee already answered; not sending the offer again")
		return offerRetry{}, false
	}
	if !slices.Contains(m.offeredDevices, device) {
		e.mu.Unlock()
		log.Info().Msg("enc reject from a device the offer did not go to; ignoring")
		return offerRetry{}, false
	}
	if last, seen := m.offerRetries[device]; seen && count <= last {
		e.mu.Unlock()
		log.Debug().Int("last_count", last).Msg("enc reject retry count not newer; ignoring")
		return offerRetry{}, false
	}
	if m.offerRetries == nil {
		m.offerRetries = make(map[types.JID]int)
	}
	m.offerRetries[device] = count
	retry := offerRetry{
		device: device, count: count, registrationID: registrationID,
		callKey: append([]byte(nil), m.callKey...), rates: slices.Clone(m.offerRates),
		video: m.localVideo, creator: m.creator, peer: m.peerBareJID, log: log,
	}
	e.mu.Unlock()
	return retry, true

}

// isRetryOffer reports whether id is an offer sent again to one device.
func (e *engine) isRetryOffer(callID, id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.calls[callID]
	return m != nil && id != "" && m.retryOfferIDs[id]
}
