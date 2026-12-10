package meowcaller

import (
	"context"

	"github.com/rs/zerolog"
	"go.mau.fi/whatsmeow/types"

	"github.com/purpshell/meowcaller/signaling"
)

type callKeySealer func(ctx context.Context, dev types.JID, callKey []byte) (ciphertext []byte, encType string, needIdentity bool, err error)

// sealOfferCallKey encrypts the call key to every offered device. If any
// device fails, the offer goes out with no enc at all: each device then
// answers with an enc reject and gets the key in a resent offer.
func (e *engine) sealOfferCallKey(ctx context.Context, devices []types.JID, callKey []byte) ([]signaling.OfferDeviceKey, bool) {
	// Source of truth: WA Web WAWebVoipSendSignalingXmpp encryptMsgCallKey (bundle 2026-11-10): "Signal encryption failed for", then "Removing all enc nodes due to encryption failure".
	cli := e.c.wa
	return sealOfferCallKeyWith(ctx, devices, callKey, func(ctx context.Context, dev types.JID, key []byte) ([]byte, string, bool, error) {
		return encryptCallKeyForDevice(ctx, cli, dev, key)
	}, e.c.log)
}

func sealOfferCallKeyWith(ctx context.Context, devices []types.JID, callKey []byte, seal callKeySealer, log zerolog.Logger) ([]signaling.OfferDeviceKey, bool) {
	// Source of truth: WA Web WAWebVoipSendSignalingXmpp encryptMsgCallKey (bundle 2026-11-10).
	deviceKeys := make([]signaling.OfferDeviceKey, 0, len(devices))
	needIdentity := false
	failed := false
	for _, dev := range devices {
		ct, encType, ni, err := seal(ctx, dev, callKey)
		if err != nil {
			log.Warn().Err(err).Str("device", dev.String()).Msg("sealing the call key for a device failed")
			failed = true
			deviceKeys = append(deviceKeys, signaling.OfferDeviceKey{DeviceJid: dev})
			continue
		}
		needIdentity = needIdentity || ni
		deviceKeys = append(deviceKeys, signaling.OfferDeviceKey{DeviceJid: dev, Ciphertext: ct, EncType: encType})
	}
	if !failed {
		return deviceKeys, needIdentity
	}
	log.Warn().Int("devices", len(devices)).Msg("sending the offer without enc after a sealing failure")
	for i := range deviceKeys {
		deviceKeys[i].Ciphertext = nil
		deviceKeys[i].EncType = ""
	}
	// ASSUMPTION: with every enc stripped there is no pkmsg left for the
	// device identity to vouch for, so it is left out as well.
	return deviceKeys, false
}

// maxCallDevicesWithCompanions is how many devices a ringing peer may have
// before its companions are left out of the offer.
const maxCallDevicesWithCompanions = 5

// capCallDevices keeps only primary devices when a peer has more than five,
// as WA Web does before ringing someone.
func capCallDevices(devices []types.JID, log zerolog.Logger) []types.JID {
	// Source of truth: WA Web WAWebVoipStartCall rt (bundle 2026-11-10): pe=5, "too many devices, removing companions", used for callStart and inviteToCall.
	if len(devices) <= maxCallDevicesWithCompanions {
		return devices
	}
	kept := make([]types.JID, 0, len(devices))
	for _, dev := range devices {
		if dev.Device == 0 {
			kept = append(kept, dev)
		}
	}
	log.Info().Int("devices", len(devices)).Int("kept", len(kept)).Msg("too many devices, leaving companions out of the offer")
	return kept
}
