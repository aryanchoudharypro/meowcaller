package meowcaller

import (
	"context"
	"errors"
	"testing"

	"github.com/rs/zerolog"
	"go.mau.fi/whatsmeow/types"

	"github.com/purpshell/meowcaller/signaling"
)

func TestSealOfferCallKeyStripsEveryEncOnFailure(t *testing.T) {
	a := types.NewADJID("100", 0, 0)
	b := types.NewADJID("100", 0, 2)
	a.Server, b.Server = types.HiddenUserServer, types.HiddenUserServer
	seal := func(_ context.Context, dev types.JID, _ []byte) ([]byte, string, bool, error) {
		if dev == b {
			return nil, "", false, errors.New("no session")
		}
		return []byte{1, 2, 3}, "pkmsg", true, nil
	}
	keys, needIdentity := sealOfferCallKeyWith(context.Background(), []types.JID{a, b}, make([]byte, 32), seal, zerolog.Nop())
	if needIdentity || len(keys) != 2 {
		t.Fatalf("keys=%d needIdentity=%v", len(keys), needIdentity)
	}
	for _, k := range keys {
		if k.Ciphertext != nil || k.EncType != "" {
			t.Fatalf("enc left on %s", k.DeviceJid)
		}
	}
	offer := signaling.BuildOffer(&signaling.OfferParams{CallID: "C", To: a, CallCreator: a, DeviceKeys: keys, Capability: signaling.CapabilityOffer})
	inner := offer.GetChildren()[0]
	dest, ok := inner.GetOptionalChildByTag("destination")
	if !ok || len(dest.GetChildren()) != 2 {
		t.Fatalf("destination = %v", dest)
	}
	for _, to := range dest.GetChildren() {
		if len(to.GetChildren()) != 0 {
			t.Fatalf("to node still has children: %v", to)
		}
	}
}

func TestSealOfferCallKeyKeepsEncWhenAllSeal(t *testing.T) {
	a := types.NewADJID("100", 0, 0)
	seal := func(context.Context, types.JID, []byte) ([]byte, string, bool, error) {
		return []byte{9}, "msg", false, nil
	}
	keys, _ := sealOfferCallKeyWith(context.Background(), []types.JID{a}, make([]byte, 32), seal, zerolog.Nop())
	offer := signaling.BuildOffer(&signaling.OfferParams{CallID: "C", To: a, CallCreator: a, DeviceKeys: keys, Capability: signaling.CapabilityOffer})
	if _, ok := offer.GetChildren()[0].GetOptionalChildByTag("enc"); !ok {
		t.Fatal("single-device offer lost its enc")
	}
}

func TestCapCallDevices(t *testing.T) {
	var devs []types.JID
	for i := uint8(0); i < 6; i++ {
		devs = append(devs, types.NewADJID("100", 0, i))
	}
	if got := capCallDevices(devs[:5], zerolog.Nop()); len(got) != 5 {
		t.Fatalf("5 devices capped to %d", len(got))
	}
	got := capCallDevices(devs, zerolog.Nop())
	if len(got) != 1 || got[0].Device != 0 {
		t.Fatalf("6 devices -> %v", got)
	}
}
