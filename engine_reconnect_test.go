package meowcaller

import (
	"testing"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/whatsmeow/types"
)

func TestConnectionWatchStaysQuietWhileTheRelayAnswers(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	w := newConnectionWatch(start)
	w.onPeerMedia(start)
	for s := 1; s <= 30; s++ {
		now := start.Add(time.Duration(s) * time.Second)
		w.onRelayPacket(now)
		w.onPeerMedia(now)
		if step := w.poll(now, true, true); step != (reconnectStep{}) {
			t.Fatalf("at %ds: %+v, want nothing", s, step)
		}
	}
}

func TestConnectionWatchKeepsRedialingForAMinute(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	w := newConnectionWatch(start)
	at := func(d time.Duration) time.Time { return start.Add(d) }

	if step := w.poll(at(4*time.Second), true, true); step.changed || step.redial {
		t.Fatalf("4s of quiet already acted: %+v", step)
	}
	step := w.poll(at(5*time.Second), true, true)
	if !step.changed || !step.reconnecting || step.redial || step.giveUp {
		t.Fatalf("at 5s: %+v, want reconnecting shown and the first redial a second later", step)
	}
	// Each round starts its pause (1s, 2s, 3s, then 5s) after the previous one ends.
	done := 5 * time.Second
	for round, pause := range []time.Duration{1, 2, 3, 5, 5, 5} {
		pause *= time.Second
		if step := w.poll(at(done+pause-time.Millisecond), true, true); step.redial || step.giveUp {
			t.Fatalf("round %d before its %s pause: %+v", round+1, pause, step)
		}
		if step := w.poll(at(done+pause), true, true); !step.redial || step.giveUp {
			t.Fatalf("round %d: %+v, want a redial", round+1, step)
		}
		if step := w.poll(at(done+pause+time.Second), true, true); step.redial || step.giveUp {
			t.Fatalf("round %d redialed again or gave up mid-redial: %+v", round+1, step)
		}
		done += pause + 2*time.Second
		w.redialDone(at(done))
	}
	if step := w.poll(at(65*time.Second-time.Millisecond), true, true); step.giveUp {
		t.Fatal("gave up before a minute of reconnecting")
	}
	if step := w.poll(at(65*time.Second), true, true); !step.giveUp {
		t.Fatalf("after a minute: %+v, want giving up", step)
	}
}

func TestConnectionWatchGivesUpSoonerWhenTheCallNeverConnected(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	w := newConnectionWatch(start)
	w.setRelayTimeouts(4*time.Second, 7500*time.Millisecond)
	at := func(d time.Duration) time.Time { return start.Add(d) }
	w.poll(at(4*time.Second), false, true)
	done := 4 * time.Second
	for _, pause := range relayRedialBackoff {
		done += pause
		if step := w.poll(at(done), false, true); !step.redial {
			t.Fatalf("no redial at %s", done)
		}
		w.redialDone(at(done))
	}
	if step := w.poll(at(done+7499*time.Millisecond), false, true); step.giveUp || step.redial {
		t.Fatalf("before the 7.5 s reset timeout: %+v", step)
	}
	if step := w.poll(at(done+7500*time.Millisecond), false, true); !step.giveUp {
		t.Fatalf("still on after the reset timeout: %+v", step)
	}
}

// A peer who was muted or on a phone call was not expected to send; the time
// they were quiet must not count once they are back.
func TestConnectionWatchStartsOverWhenThePeerIsExpectedAgain(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	w := newConnectionWatch(start)
	w.onPeerMedia(start)
	for s := 1; s <= 180; s++ {
		now := start.Add(time.Duration(s) * time.Second)
		w.onRelayPacket(now)
		if step := w.poll(now, true, false); step != (reconnectStep{}) {
			t.Fatalf("at %ds: %+v, want nothing while the peer isn't expected to send", s, step)
		}
	}
	back := start.Add(181 * time.Second)
	w.onRelayPacket(back)
	if step := w.poll(back, true, true); step.changed {
		t.Fatal("reconnecting the moment the peer was back")
	}
	later := start.Add(185 * time.Second)
	w.onRelayPacket(later)
	if step := w.poll(later, true, true); !step.changed || !step.reconnecting {
		t.Fatalf("%+v, want reconnecting after 5 s without their sound", step)
	}
}

func TestPeerOnAPhoneCallIsRemembered(t *testing.T) {
	peer := types.NewJID("100", types.HiddenUserServer)
	peer.Device = 3
	call := &Call{id: "c1"}
	e := &engine{c: &Client{log: zerolog.Nop()}, calls: map[string]*engineCall{"c1": {call: call}}}
	var who types.JID
	call.OnPeerInterruption(func(user types.JID, _ bool) { who = user })
	e.onPeerInterruption("c1", peer, true)
	if !call.peerInterrupted.Load() || who != peer.ToNonAD() {
		t.Fatalf("interrupted=%v by %s, want true by %s", call.peerInterrupted.Load(), who, peer.ToNonAD())
	}
	e.onPeerInterruption("c1", peer, false)
	if call.peerInterrupted.Load() {
		t.Fatal("still interrupted after the phone call ended")
	}
}

func TestConnectionWatchClearsWhenTheRelayIsBack(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	w := newConnectionWatch(start)
	w.poll(start.Add(5*time.Second), true, false)
	w.poll(start.Add(6*time.Second), true, false)
	w.redialDone(start.Add(7 * time.Second))
	w.onRelayPacket(start.Add(7 * time.Second))
	step := w.poll(start.Add(7500*time.Millisecond), true, false)
	if !step.changed || step.reconnecting {
		t.Fatalf("%+v, want reconnecting cleared", step)
	}
	// A later drop starts over with all three redials.
	if step := w.poll(start.Add(13*time.Second), true, false); !step.changed || !step.reconnecting {
		t.Fatalf("second drop: %+v", step)
	}
	if step := w.poll(start.Add(14*time.Second), true, false); !step.redial {
		t.Fatalf("second drop did not redial: %+v", step)
	}
}

func TestConnectionWatchPeerSilenceShowsReconnectingAndTimesOut(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	w := newConnectionWatch(start)
	w.onPeerMedia(start)
	relayAlive := func(d time.Duration) time.Time {
		now := start.Add(d)
		w.onRelayPacket(now)
		return now
	}
	if step := w.poll(relayAlive(5*time.Second), true, false); step.changed {
		t.Fatal("peer silence counted although the peer isn't watched (muted or a group call)")
	}
	w = newConnectionWatch(start)
	w.onPeerMedia(start)
	step := w.poll(relayAlive(5*time.Second), true, true)
	if !step.changed || !step.reconnecting || step.redial {
		t.Fatalf("%+v, want reconnecting without redialing a relay that answers", step)
	}
	if step := w.poll(relayAlive(64*time.Second), true, true); step.giveUp {
		t.Fatal("gave up before a minute of reconnecting")
	}
	if step := w.poll(relayAlive(65*time.Second), true, true); !step.giveUp {
		t.Fatal("still reconnecting after a minute without the peer's media")
	}
}

func TestConnectionWatchDoesNotShowReconnectingBeforeTheCallConnects(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	w := newConnectionWatch(start)
	if step := w.poll(start.Add(6*time.Second), false, true); step.changed || step.reconnecting || step.redial {
		t.Fatalf("%+v, want nothing on the first quiet poll", step)
	}
	step := w.poll(start.Add(7*time.Second), false, true)
	if step.changed || step.reconnecting || !step.redial {
		t.Fatalf("%+v, want a silent redial while connecting", step)
	}
}

func TestConnectionWatchUsesTheServersRelayTimeouts(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	w := newConnectionWatch(start)
	w.setRelayTimeouts(4*time.Second, 7500*time.Millisecond)
	at := func(d time.Duration) time.Time { return start.Add(d) }
	if step := w.poll(at(3999*time.Millisecond), true, true); step.changed {
		t.Fatalf("reconnecting before 4 s: %+v", step)
	}
	if step := w.poll(at(4*time.Second), true, true); !step.changed || !step.reconnecting {
		t.Fatalf("at 4 s: %+v, want reconnecting", step)
	}
}
