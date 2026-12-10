package relay

import (
	"testing"

	"github.com/pion/datachannel"
	"github.com/pion/sctp"
)

type recordingStream struct {
	unordered bool
	relType   byte
	relVal    uint32
	calls     int
}

func (r *recordingStream) SetReliabilityParams(unordered bool, relType byte, relVal uint32) {
	r.unordered, r.relType, r.relVal = unordered, relType, relVal
	r.calls++
}

func TestMediaDataChannelIsUnorderedWithoutRetransmits(t *testing.T) {
	cfg := mediaDataChannelConfig()
	if !cfg.Negotiated || cfg.Label != DataChannelLabel {
		t.Fatalf("channel must stay pre-negotiated %q, got negotiated=%v label=%q", DataChannelLabel, cfg.Negotiated, cfg.Label)
	}
	if cfg.ChannelType != datachannel.ChannelTypePartialReliableRexmitUnordered || cfg.ReliabilityParameter != 0 {
		t.Fatalf("channel type = %#x/%d, want unordered rexmit 0", cfg.ChannelType, cfg.ReliabilityParameter)
	}
	var s recordingStream
	applyMediaReliability(&s)
	if s.calls != 1 || !s.unordered || s.relType != sctp.ReliabilityTypeRexmit || s.relVal != 0 {
		t.Fatalf("stream reliability = %+v, want unordered rexmit 0", s)
	}
}

func TestBufferedAmountOfRawChannelIsZero(t *testing.T) {
	if got := (&RelayMediaChannel{raw: true}).BufferedAmount(); got != 0 {
		t.Fatalf("raw BufferedAmount = %d", got)
	}
	var nilCh *RelayMediaChannel
	if got := nilCh.BufferedAmount(); got != 0 {
		t.Fatalf("nil BufferedAmount = %d", got)
	}
}
