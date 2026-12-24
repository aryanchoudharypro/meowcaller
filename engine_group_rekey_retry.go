package meowcaller

import (
	"context"
	"fmt"

	"github.com/purpshell/meowcaller/signaling"
	"github.com/rs/zerolog"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// encRekeyRetryMax is WA Web's retry cap for a retry request
// (WAWebPostMessageHighRetryCountMetric.MAX_RETRY).
const encRekeyRetryMax = 5

var errGroupRekeyDecrypt = fmt.Errorf("meowcaller: decrypt group rekey")

// requestGroupEpochRetry asks the device whose enc_rekey we couldn't decrypt
// to send it again, as WA Web does when a group call key fails to decrypt. It
// reports whether the retry receipt went out.
func (e *engine) requestGroupEpochRetry(node *waBinary.Node, envelope *signaling.CallControlEnvelope) bool {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/stanza/index.json#L4345-L4409
	count := 1
	if enc, ok := envelope.Action.GetOptionalChildByTag("enc"); ok {
		count = enc.AttrGetter().OptionalInt("count") + 1
	}
	log := e.c.log.With().Str("call_id", envelope.CallID).Stringer("device_jid", envelope.From).Int("count", count).Logger()
	if count > encRekeyRetryMax {
		log.Warn().Msg("group rekey still undecryptable after the retry cap; not asking again")
		return false
	}
	receipt, err := signaling.BuildEncRekeyRetryReceipt(signaling.EncRekeyRetry{
		From:           envelope.From,
		ID:             node.AttrGetter().OptionalString("id"),
		CallID:         envelope.CallID,
		CallCreator:    envelope.CallCreator,
		Count:          count,
		RegistrationID: e.c.wa.Store.RegistrationID,
	})
	if err != nil {
		log.Warn().Err(err).Msg("build group rekey retry receipt failed")
		return false
	}
	if err = e.transmitCallNode(context.Background(), receipt); err != nil {
		log.Warn().Err(err).Msg("send group rekey retry receipt failed")
		return false
	}
	log.Info().Msg("asked for the group rekey again")
	return true
}

// onEncRekeyRetry answers a device that couldn't decrypt our enc_rekey: like
// WA Web's handleMessageRetryRequest, it drops our Signal session with that
// device if its registration id changed (so the epoch goes out as a fresh
// pkmsg), then resends the call's current epoch to that device alone.
func (e *engine) onEncRekeyRetry(node *waBinary.Node) {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/stanza/index.json#L4345-L4409
	retry, err := signaling.ParseEncRekeyRetryReceipt(node)
	if err != nil {
		e.c.log.Warn().Err(err).Msg("parse group rekey retry receipt failed")
		return
	}
	log := e.c.log.With().Str("call_id", retry.CallID).Stringer("device_jid", retry.From).Int("count", retry.Count).Logger()
	if retry.Count >= encRekeyRetryMax {
		log.Warn().Msg("refusing group rekey retry past the retry cap")
		return
	}
	ctx := context.Background()
	target := retry.From
	if target.Server == types.DefaultUserServer {
		if lid, lidErr := e.c.wa.Store.LIDs.GetLIDForPN(ctx, target); lidErr == nil && !lid.IsEmpty() {
			target = lid
		}
	}
	e.dropStaleSession(ctx, target, retry.RegistrationID, log)
	e.sendGroupEpochTo(ctx, retry.CallID, retry.CallCreator, target, retry.Count, log)
}

// sendGroupEpochTo sends the call's current shared epoch to one device. count
// is the requester's retry count, 0 when nobody asked.
func (e *engine) sendGroupEpochTo(ctx context.Context, callID string, fallbackCreator, target types.JID, count int, log zerolog.Logger) {
	// Source of truth: WA VoIP wasm make_and_send_rekey_msg (func 13620, call_signaling_sender.cc) sends one participant the current keys.
	e.mu.Lock()
	m := e.calls[callID]
	if m == nil || !m.group || !m.hasGroupEpoch || len(m.groupRawEpoch) != 32 {
		e.mu.Unlock()
		log.Debug().Msg("no group key epoch to send; ignoring")
		return
	}
	if m.groupUpdate == nil || !isActiveGroupDevice(*m.groupUpdate, target) {
		e.mu.Unlock()
		log.Warn().Msg("not sending the group key to a device that is not in the call")
		return
	}
	rawKey := append([]byte(nil), m.groupRawEpoch...)
	transactionID := m.groupEpochTxID
	creator := m.creator
	e.mu.Unlock()
	defer clear(rawKey)
	if creator.IsEmpty() {
		creator = fallbackCreator
	}

	ciphertext, encType, needIdentity, err := encryptCallKeyForDevice(ctx, e.c.wa, target, rawKey)
	if err != nil {
		log.Warn().Err(err).Msg("encrypt group epoch failed")
		return
	}
	var deviceIdentity []byte
	if needIdentity {
		if deviceIdentity, err = proto.Marshal(e.c.wa.Store.Account); err != nil {
			log.Warn().Err(err).Msg("marshal device identity failed")
			return
		}
	}
	// ASSUMPTION: the resent enc carries the requester's count, as a resent
	// message's enc does; WA's make_and_send_rekey_msg logs a retry count but
	// its wire form isn't confirmed.
	rekey, err := signaling.BuildGroupEncRekey(signaling.GroupEncRekeyParams{
		CallID: callID, To: target, CallCreator: creator,
		TransactionID: transactionID, RequestID: e.nextCallNodeID(),
		DeviceKey:      signaling.OfferDeviceKey{DeviceJid: target, Ciphertext: ciphertext, EncType: encType},
		DeviceIdentity: deviceIdentity,
		RetryCount:     count,
	})
	if err != nil {
		log.Warn().Err(err).Msg("build group epoch failed")
		return
	}
	if err = e.transmitCallNode(ctx, rekey); err != nil {
		log.Warn().Err(err).Msg("send group epoch failed")
		return
	}
	log.Info().Uint32("transaction_id", transactionID).Str("enc_type", encType).Msg("resent group epoch")
}

// isActiveGroupDevice reports whether device is the one a connected
// participant is in the call on.
func isActiveGroupDevice(update groupCallUpdate, device types.JID) bool {
	// Source of truth: WA Web VoIP wasm xITnYFuHrtk wa_call_send_rekey_request (func 12702, call_participant_crypto.cc: "is not in the group call any more", "is not the active device in the group call any more") and make_and_send_rekey_msg (func 13620), which needs a connected participant.
	for _, active := range groupRekeyRecipients(update, types.EmptyJID) {
		if active == device {
			return true
		}
		for _, participant := range update.Participants {
			if alias, ok := mappedGroupDevice(participant.JID, participant.PN, active); ok && alias == device {
				return true
			}
		}
	}
	return false
}

// onStaleSenderKeys answers a participant whose audio still carries the keys
// from before the current epoch, seconds after we installed it: it never took
// the epoch in (WA ignores an enc_rekey that reaches it while the call is
// still 1:1 for it, or from someone not yet connected for it), so it is sent
// the epoch again, as WA's engine unicasts the keys to a participant that
// missed them (handle_group_call_tos_accepted).
func (e *engine) onStaleSenderKeys(callID string, device types.JID) {
	// Source of truth: WA VoIP wasm handle_enc_rekey (func 13635, group_call.cc) drops such enc_rekeys; handle_group_call_tos_accepted (func 13717) resends with make_and_send_rekey_msg.
	log := e.c.log.With().Str("call_id", callID).Stringer("device_jid", device).Logger()
	log.Info().Msg("participant still sends on the keys from before the group epoch; sending it the epoch")
	e.sendGroupEpochTo(context.Background(), callID, types.EmptyJID, device, 0, log)
}

// dropStaleSession deletes our Signal session with dev when it was set up
// with a different registration id than dev now reports, as WA Web's
// updateLocalSignalSession does, so the next encryption starts a new one.
func (e *engine) dropStaleSession(ctx context.Context, dev types.JID, registrationID uint32, log zerolog.Logger) {
	// Source of truth: https://github.com/oxidezap/whatspec/blob/46f630441389e703e04ff3fc012192cf80fdd4ba/generated/bundles.lock.json#L1-L4
	address := dev.SignalAddress()
	has, err := e.c.wa.Store.ContainsSession(ctx, address)
	if err != nil || !has {
		return
	}
	session, err := e.c.wa.Store.LoadSession(ctx, address)
	if err != nil {
		log.Debug().Err(err).Msg("load signal session for retry failed")
		return
	}
	if session.SessionState().RemoteRegistrationID() == registrationID {
		return
	}
	if err = e.c.wa.Store.Sessions.DeleteSession(ctx, address.String()); err != nil {
		log.Warn().Err(err).Msg("delete stale signal session failed")
		return
	}
	log.Debug().Msg("dropped signal session after a registration id change")
}
