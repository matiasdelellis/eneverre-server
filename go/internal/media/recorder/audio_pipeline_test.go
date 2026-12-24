package recorder

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	mcodecs "github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
	"github.com/pion/rtp"

	nativeaac "eneverre/internal/aac"
	nativeg722 "eneverre/internal/g722"
)

var (
	testH264SPS = []byte{
		0x67, 0x42, 0xc0, 0x28, 0xd9, 0x00, 0x78, 0x02,
		0x27, 0xe5, 0x84, 0x00, 0x00, 0x03, 0x00, 0x04,
		0x00, 0x00, 0x03, 0x00, 0xf0, 0x3c, 0x60, 0xc9, 0x20,
	}
	testH264PPS = []byte{0x08, 0x06, 0x07, 0x08}
)

func testH264Format() *format.H264 {
	return &format.H264{PayloadTyp: 96, SPS: testH264SPS, PPS: testH264PPS, PacketizationMode: 1}
}

func g711TestPackets(n int) [][]byte {
	out := make([][]byte, n)
	for i := range out {
		// A-law silence (0xD5) repeated as a 20 ms 8 kHz payload.
		out[i] = make([]byte, 160)
		for j := range out[i] {
			out[i][j] = 0xD5
		}
	}
	return out
}

func g722TestPackets(n int) [][]byte {
	var enc nativeg722.Encoder
	pcm := make([]int16, 320)
	out := make([][]byte, n)
	for i := range out {
		out[i] = make([]byte, 160)
		enc.Encode(out[i], pcm)
	}
	return out
}

// A G.711 or G.722 camera stream must arrive in the recorder's fMP4 pipeline
// as an AAC-LC track with valid decodable access units, so recordings and the
// live MSE broadcaster carry browser-playable audio.
func TestRecorderTranscodesCameraAudioToAAC(t *testing.T) {
	cases := []struct {
		name     string
		audio    format.Format
		payloads [][]byte
		ptsStep  uint32
		wantRate int
		wantChan int
	}{
		{
			name:     "G711 A-law 8 kHz",
			audio:    &format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1},
			payloads: g711TestPackets(30),
			ptsStep:  160,
			wantRate: 8000,
			wantChan: 1,
		},
		{
			name:     "G722 16 kHz",
			audio:    &format.G722{},
			payloads: g722TestPackets(30),
			ptsStep:  160,
			wantRate: 16000,
			wantChan: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cam := newTestStreamCamera(t, testH264Format(), tc.audio)
			dir := t.TempDir()
			rec := &Recorder{
				URL:             cam.url(),
				PathName:        "cam",
				PathFormat:      dir + "/%path/%s.mp4",
				Transport:       "tcp",
				Record:          false,
				SegmentDuration: time.Hour,
				PartDuration:    time.Second,
				DTSFromPTS:      true,
				Logf:            func(string, ...any) {},
				Warnf:           func(string, ...any) {},
			}

			tracksCh := make(chan []*fmp4.InitTrack, 1)
			audioCh := make(chan []byte, 16)
			var audioID atomic.Int32
			rec.OnLiveTracks = func(its []*fmp4.InitTrack) error {
				for _, it := range its {
					if _, ok := it.Codec.(*mcodecs.MPEG4Audio); ok {
						audioID.Store(int32(it.ID))
					}
				}
				tracksCh <- its
				return nil
			}
			rec.OnLiveSample = func(trackID int, s *fmp4.Sample, dts int64) {
				if trackID != int(audioID.Load()) {
					return
				}
				cp := append([]byte(nil), s.Payload...)
				select {
				case audioCh <- cp:
				default:
				}
			}

			done := make(chan error, 1)
			go func() { done <- rec.Start() }()

			select {
			case <-cam.played:
			case <-time.After(5 * time.Second):
				t.Fatal("camera received no PLAY")
			}
			var tracks []*fmp4.InitTrack
			select {
			case tracks = <-tracksCh:
			case <-time.After(5 * time.Second):
				t.Fatal("recorder published no live tracks")
			}

			var audioTrack *fmp4.InitTrack
			for _, it := range tracks {
				if m, ok := it.Codec.(*mcodecs.MPEG4Audio); ok {
					audioTrack = it
					if m.Config.SampleRate != tc.wantRate || int(m.Config.ChannelConfig) != tc.wantChan {
						t.Fatalf("audio codec = %d Hz/%d ch, want %d/%d",
							m.Config.SampleRate, m.Config.ChannelConfig, tc.wantRate, tc.wantChan)
					}
				}
			}
			if audioTrack == nil {
				t.Fatalf("no MPEG4Audio track in live tracks: %+v", tracks)
			}

			// OnPlay closes played just before the response is sent; give the
			// client a moment to finish PLAY before pushing RTP.
			time.Sleep(50 * time.Millisecond)

			seqV, tsV := uint16(1), uint32(0)
			sendVideo := func(payload []byte) {
				err := cam.writeVideo(&rtp.Packet{
					Header: rtp.Header{
						Version: 2, PayloadType: 96, SequenceNumber: seqV,
						Timestamp: tsV, Marker: true, SSRC: 0x11223344,
					},
					Payload: payload,
				})
				if err != nil {
					t.Fatalf("write video: %v", err)
				}
				seqV++
				tsV += 3600
			}
			sendVideo([]byte{0x65, 0x88, 0x84}) // IDR
			seqA, tsA := uint16(1), uint32(0)
			for i, payload := range tc.payloads {
				err := cam.writeAudio(&rtp.Packet{
					Header: rtp.Header{
						Version: 2, PayloadType: tc.audio.PayloadType(), SequenceNumber: seqA,
						Timestamp: tsA, Marker: true, SSRC: 0x55667788,
					},
					Payload: payload,
				})
				if err != nil {
					t.Fatalf("write audio %d: %v", i, err)
				}
				seqA++
				tsA += tc.ptsStep
				if i%2 == 1 {
					sendVideo([]byte{0x41, 0x9a, 0x01}) // P-frame
				}
			}

			var au []byte
			select {
			case au = <-audioCh:
			case <-time.After(3 * time.Second):
				t.Fatal("no AAC audio sample reached the live pipeline")
			}

			m := audioTrack.Codec.(*mcodecs.MPEG4Audio)
			conf, err := m.Config.Marshal()
			if err != nil {
				t.Fatalf("marshal AudioSpecificConfig: %v", err)
			}
			dec, err := nativeaac.NewDecoder(conf)
			if err != nil {
				t.Fatalf("NewDecoder: %v", err)
			}
			pcm, err := dec.Decode(nil, au)
			if err != nil {
				t.Fatalf("decode recorded AAC AU: %v", err)
			}
			if len(pcm) != nativeaac.AUTime {
				t.Fatalf("decoded %d samples, want %d", len(pcm), nativeaac.AUTime)
			}

			rec.Close()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("recorder did not stop after Close")
			}
		})
	}
}
