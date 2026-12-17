package recorder

import (
	"encoding/binary"
	"fmt"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/g711"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	mcodecs "github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
	"github.com/pion/rtp"

	nativeaac "eneverre/internal/aac"
	nativeg722 "eneverre/internal/g722"
)

// pcmAACEncoder turns mono PCM from a camera's G.711 or G.722 audio into
// AAC-LC access units so recordings and the live MSE stream carry audio every
// browser can decode. It keeps a partial 1024-sample frame between RTP
// packets and assigns each encoded AU the PTS/NTP of its first input sample.
type pcmAACEncoder struct {
	enc        *nativeaac.Encoder
	sampleRate int
	pcm        []int16
	pts        []int64
	ntp        []int64
}

func newPCMAACEncoder(sampleRate int) (*pcmAACEncoder, error) {
	if !nativeaac.SupportsRate(uint32(sampleRate)) {
		return nil, fmt.Errorf("AAC-LC does not support %d Hz", sampleRate)
	}
	// Two bits per sample per channel (16 kbit/s at 8 kHz, 32 kbit/s at 16 kHz)
	// is the upstream speech-oriented default.
	enc, err := nativeaac.NewEncoder(uint32(sampleRate), 1, sampleRate*2)
	if err != nil {
		return nil, err
	}
	frame := nativeaac.AUTime
	return &pcmAACEncoder{
		enc:        enc,
		sampleRate: sampleRate,
		pcm:        make([]int16, 0, frame*2),
		pts:        make([]int64, 0, frame*2),
		ntp:        make([]int64, 0, frame*2),
	}, nil
}

// feed appends mono samples at sampleRate, with pts being the timestamp of the
// first sample in the track's clock units and at the wall-clock of that sample.
// It returns zero or more finalized AAC samples.
func (e *pcmAACEncoder) feed(samples []int16, pts int64, at time.Time) ([]*sample, error) {
	for i, v := range samples {
		e.pcm = append(e.pcm, v)
		e.pts = append(e.pts, pts+int64(i))
		e.ntp = append(e.ntp, at.Add(timestampToDuration(int64(i), e.sampleRate)).UnixNano())
	}

	var out []*sample
	frame := nativeaac.AUTime
	for len(e.pcm) >= frame {
		au, err := e.enc.Encode(nil, e.pcm[:frame])
		if err != nil {
			return out, err
		}
		out = append(out, &sample{
			Sample: &fmp4.Sample{Payload: au},
			dts:    e.pts[0],
			ntp:    time.Unix(0, e.ntp[0]),
		})
		n := copy(e.pcm, e.pcm[frame:])
		e.pcm = e.pcm[:n]
		m := copy(e.pts, e.pts[frame:])
		e.pts = e.pts[:m]
		k := copy(e.ntp, e.ntp[frame:])
		e.ntp = e.ntp[:k]
	}
	return out, nil
}

// mpeg4AudioTrackCodec returns the fMP4 track codec for our mono AAC-LC
// encoder at sampleRate.
func mpeg4AudioTrackCodec(sampleRate int) mcodecs.Codec {
	return &mcodecs.MPEG4Audio{Config: mpeg4audio.AudioSpecificConfig{
		Type:          mpeg4audio.ObjectTypeAACLC,
		SampleRate:    sampleRate,
		ChannelConfig: 1,
		ChannelCount:  1,
	}}
}

func decodeG711Samples(encoded []byte, mulaw bool) []int16 {
	var lpcm []byte
	if mulaw {
		var m g711.Mulaw
		m.Unmarshal(encoded) //nolint:errcheck
		lpcm = m
	} else {
		var a g711.Alaw
		a.Unmarshal(encoded) //nolint:errcheck
		lpcm = a
	}
	out := make([]int16, len(lpcm)/2)
	for i := range out {
		out[i] = int16(binary.BigEndian.Uint16(lpcm[2*i:]))
	}
	return out
}

// setupG722 records a camera G.722 track as AAC-LC at 16 kHz. G.722's RTP
// clock is 8 kHz while its audio is 16 kHz, so packet PTS is scaled up to the
// AAC track's 16 kHz timescale.
func (r *Recorder) setupG722(desc *description.Session, g722Media *description.Media, g722Forma *format.G722, demux bool) error {
	const sampleRate = 16000
	enc, err := newPCMAACEncoder(sampleRate)
	if err != nil {
		return fmt.Errorf("aac encoder for g722: %w", err)
	}
	audioTrack := r.addTrack(uint32(sampleRate), mpeg4AudioTrackCodec(sampleRate))
	rtpDec, err := g722Forma.CreateDecoder()
	if err != nil {
		return fmt.Errorf("g722 decoder: %w", err)
	}
	if _, err = r.client.Setup(desc.BaseURL, g722Media, 0, 0); err != nil {
		return fmt.Errorf("g722 setup: %w", err)
	}
	r.Logf("audio track: G722 16 kHz -> AAC-LC")

	var dec nativeg722.Decoder
	r.wireAudio(audioTrack, g722Media, g722Forma, demux, func(pkt *rtp.Packet, pts int64) []*sample {
		payload, err := rtpDec.Decode(pkt)
		if err != nil {
			r.Logf("g722 rtp decode: %v", err)
			return nil
		}
		pcm := make([]int16, len(payload)*2)
		n := dec.Decode(pcm, payload)
		if n == 0 {
			return nil
		}
		ptsSample := pts * int64(sampleRate) / int64(g722Forma.ClockRate())
		samples, err := enc.feed(pcm[:n], ptsSample, time.Now())
		if err != nil {
			r.Logf("g722->aac encode: %v", err)
			return nil
		}
		return samples
	})
	return nil
}
