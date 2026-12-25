package meowcaller

import (
	"encoding/binary"
	"errors"
	"io"
)

// Audio in meowcaller is 16 kHz mono float32 PCM carried in 60 ms frames — the rate
// and framing the MLow codec encodes. Every AudioSource and AudioSink speaks this
// format; the built-in decoders convert foreign formats (WAV/MP3/Opus) into it.
const (
	// SampleRate is the codec's fixed sample rate (16 kHz mono).
	SampleRate = 16000
	// FrameSamples is the per-frame sample count (60 ms at 16 kHz).
	FrameSamples = 960
)

var errSourceClosed = errors.New("meowcaller: audio source closed")

// AudioSource yields successive 16 kHz mono PCM frames of FrameSamples to play into a
// call. ReadFrame returns io.EOF when the source is exhausted (a Player then fires
// OnFinish). Built-in sources decode WAV/MP3/Opus/raw PCM; attach one to a call via a
// Player (Call.Subscribe / Call.Play).
type AudioSource interface {
	// ReadFrame returns the next FrameSamples-long mono frame, or io.EOF at the end.
	ReadFrame() ([]float32, error)
	// Close releases any decoder/file resources. Safe to call more than once.
	Close() error
}

// OpusFrameSource is an AudioSource that can also hand over the frame it last
// returned already encoded as standard Opus. MLow is the only codec this
// library encodes itself, so a call with a peer outside the MLow rollout - which
// decodes the shared payload type as standard Opus - can only be heard by that
// peer if the source supplies the encoding.
type OpusFrameSource interface {
	AudioSource
	// OpusFrame returns the frame the last ReadFrame returned as ONE standard
	// Opus packet (RFC 6716): 16 kHz mono, 60 ms. The shipped clients use SILK
	// wideband at about 24 kbit/s. It returns nil when that frame has no
	// encoding; the call then sends OpusSilencePacket in its place.
	OpusFrame() []byte
}

// AudioRateListener is an OpusFrameSource that can encode its Opus frames
// above 16 kHz. Once a call settles on super-wideband audio (24000 or 48000,
// see Call.AudioRate) the call tells its source the rate before the next
// frame, and 16000 again if it falls back. ReadFrame stays 16 kHz PCM; only
// OpusFrame changes, and its packets still last 60 ms.
type AudioRateListener interface {
	SetAudioRate(rate int)
}

// AudioDTXListener is an OpusFrameSource whose encoder can run with
// discontinuous transmission. The call tells it before the next frame once the
// server's settings ask for DTX (Call.DTX). An encoder with DTX on returns a
// packet of at most two bytes for a silent frame, which the call does not send.
type AudioDTXListener interface {
	SetAudioDTX(on bool)
}

// AudioSink consumes the 16 kHz mono PCM frames decoded from the peer's audio. Attach
// one with Call.Receive; built-ins record to a WAV file or forward to a callback. A
// CGO Speaker() sink lives in the meowcaller/audio/malgo subpackage.
type AudioSink interface {
	// WriteFrame consumes one decoded mono frame from the peer.
	WriteFrame(frame []float32) error
	// Close flushes and releases the sink. Safe to call more than once.
	Close() error
}

// OpusPacketSink is an AudioSink that takes the peer's standard Opus packets
// undecoded, to decode them itself at playout time, the way WhatsApp's own
// engine (NetEQ) does: only the playout knows when a packet is too late, can
// conceal at exactly that moment and later decode the packet that was waited
// for, or rebuild a lost one from the next packet's in-band FEC. A 1:1 call
// whose peer sends standard Opus hands each packet here, with its RTP
// timestamp and sequence number, instead of decoded PCM to WriteFrame; MLow,
// and a group call's mix (but see ParticipantOpusPacketSink), still arrive
// through WriteFrame.
type OpusPacketSink interface {
	AudioSink
	WriteOpusPacket(ssrc uint32, sequence uint16, timestamp uint32, packet []byte) error
}

// ParticipantOpusPacketSink is an OpusPacketSink that also mixes a group call
// itself: each participant's standard Opus packets go here undecoded, told
// apart by ssrc, for a jitter buffer per participant, as WhatsApp's engine has.
// Participants sending MLow still arrive mixed through WriteFrame, and both are
// played together. A sink without it gets everyone mixed through WriteFrame.
type ParticipantOpusPacketSink interface {
	OpusPacketSink
	WriteParticipantOpusPacket(ssrc uint32, sequence uint16, timestamp uint32, packet []byte) error
}

// SinkFunc adapts a plain function to an AudioSink (Close is a no-op).
type SinkFunc func(frame []float32)

// WriteFrame calls f.
func (f SinkFunc) WriteFrame(frame []float32) error { f(frame); return nil }

// Close is a no-op for SinkFunc.
func (f SinkFunc) Close() error { return nil }

// pcmS16Source plays raw signed-16-bit little-endian mono PCM at 16 kHz from r,
// chunked into FrameSamples frames (zero-padding the final partial frame). It is the
// substrate the WAV/MP3/Opus decoders feed once they have produced 16 kHz mono PCM.
type pcmS16Source struct {
	r   io.ReadCloser
	buf []byte
}

// PCMStream plays raw s16le mono 16 kHz PCM read from r. r is closed when the source
// is exhausted or Close is called.
func PCMStream(r io.ReadCloser) AudioSource {
	return &pcmS16Source{r: r, buf: make([]byte, FrameSamples*2)}
}

// ReadFrame reads one frame of s16le PCM and converts it to float32 in [-1, 1).
func (s *pcmS16Source) ReadFrame() ([]float32, error) {
	if s.r == nil {
		return nil, errSourceClosed
	}
	n, err := io.ReadFull(s.r, s.buf)
	if n == 0 {
		if err == io.EOF {
			return nil, io.EOF
		}
		return nil, err
	}
	for i := n; i < len(s.buf); i++ { // zero-pad a trailing partial frame
		s.buf[i] = 0
	}
	frame := make([]float32, FrameSamples)
	for i := range frame {
		frame[i] = float32(int16(binary.LittleEndian.Uint16(s.buf[2*i:]))) / 32768.0
	}
	if err == io.ErrUnexpectedEOF {
		err = nil // emit this last (padded) frame; next call returns EOF
	}
	return frame, err
}

// Close closes the underlying reader.
func (s *pcmS16Source) Close() error {
	if s.r == nil {
		return nil
	}
	err := s.r.Close()
	s.r = nil
	return err
}
