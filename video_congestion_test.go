package meowcaller

import (
	"testing"
	"time"

	"github.com/purpshell/meowcaller/rtp"
	"github.com/rs/zerolog"
)

type backlogChannel struct {
	backlog uint64
	sent    int
}

func (c *backlogChannel) Send(data []byte) (int, error) { c.sent++; return len(data), nil }
func (c *backlogChannel) BufferedAmount() uint64        { return c.backlog }

func newTestVideoSender(t *testing.T, ch relayMediaSender) (*videoSender, *int) {
	t.Helper()
	pipe, err := NewMediaPipeline(iota32(), "111111111111111:0@lid", "222222222222222:0@lid", 0x55667788, FrameSamples)
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	asked := 0
	return &videoSender{
		pipe: pipe, stream: rtp.NewVideoRtpStream(0x55667788, 4500), ch: ch,
		active: true, log: zerolog.Nop(), requestIDR: func() { asked++ },
	}, &asked
}

var (
	testIDR   = []byte{0, 0, 0, 1, 0x65, 1, 2, 3}
	testDelta = []byte{0, 0, 0, 1, 0x41, 1, 2, 3}
)

func TestPeerKeyframeRequestAsksForIDRWithoutGatingDeltas(t *testing.T) {
	ch := &backlogChannel{}
	sender, asked := newTestVideoSender(t, ch)
	sender.send(testIDR, 50*time.Millisecond)
	sender.peerRequestedKeyframe()
	if *asked != 1 {
		t.Fatalf("source asked for %d IDRs, want 1", *asked)
	}
	before := ch.sent
	sender.send(testDelta, 50*time.Millisecond)
	if ch.sent == before {
		t.Fatal("a delta after a peer PLI was held back")
	}
}

func TestVideoSenderDropsWholeAccessUnitsWhileTheRelayIsCongested(t *testing.T) {
	ch := &backlogChannel{}
	sender, asked := newTestVideoSender(t, ch)
	sender.send(testIDR, 50*time.Millisecond)
	ch.backlog = videoCongestionBufferedBytes + 1
	sent := ch.sent
	sender.send(testDelta, 50*time.Millisecond)
	sender.send(testDelta, 50*time.Millisecond)
	if ch.sent != sent {
		t.Fatal("video reached a congested relay channel")
	}
	if *asked != 1 {
		t.Fatalf("asked for %d IDRs during one congestion, want 1", *asked)
	}
	ch.backlog = 0
	sender.send(testDelta, 50*time.Millisecond)
	if ch.sent != sent {
		t.Fatal("a delta went out before the IDR that follows congestion")
	}
	sender.send(testIDR, 50*time.Millisecond)
	sender.send(testDelta, 50*time.Millisecond)
	if ch.sent != sent+2 {
		t.Fatalf("sent %d packets after the IDR, want 2", ch.sent-sent)
	}
}

func TestVideoSenderIgnoresBacklogOfAChannelWithoutOne(t *testing.T) {
	ch := &plainSender{}
	sender, _ := newTestVideoSender(t, ch)
	sender.send(testIDR, 50*time.Millisecond)
	sender.send(testDelta, 50*time.Millisecond)
	if ch.sent != 2 {
		t.Fatalf("sent %d packets, want 2", ch.sent)
	}
}

type plainSender struct{ sent int }

func (c *plainSender) Send(data []byte) (int, error) { c.sent++; return len(data), nil }

func TestCameraEnabledAfterItsKeyframeAsksForAnother(t *testing.T) {
	sender, asked := newTestVideoSender(t, &backlogChannel{})
	sender.active = false
	sender.send(testIDR, 0)
	if *asked != 0 {
		t.Fatalf("asked %d times with the camera off", *asked)
	}
	sender.enable(false)
	sender.send(testDelta, 0)
	if *asked != 1 {
		t.Fatalf("asked %d times for a keyframe, want 1", *asked)
	}
}
