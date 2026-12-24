package recorder

import (
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/pion/rtp"
)

// Some cameras never set the RTP marker: a frame is known to be complete only
// when the next one's first packet arrives. It must keep its own timestamp, not
// take that packet's. Frame intervals vary so a shift shows in the durations.
func TestFrameTimestampWithoutMarker(t *testing.T) {
	h265Fmt := &format.H265{
		PayloadTyp: 96,
		VPS:        []byte{0x40, 0x01, 0x0c},
		SPS:        []byte{0x42, 0x01, 0x01},
		PPS:        []byte{0x44, 0x01, 0xc1},
	}
	for _, tc := range []struct {
		name       string
		video      format.Format
		key, inter []byte
	}{
		{"H264", testH264Format(), []byte{0x65, 0x88, 0x84}, []byte{0x41, 0x9a, 0x01}},
		{"H265", h265Fmt, []byte{0x26, 0x01, 0xaf}, []byte{0x02, 0x01, 0xd0}},
	} {
		for _, marker := range []bool{true, false} {
			name := tc.name + " without marker"
			if marker {
				name = tc.name + " with marker"
			}
			t.Run(name, func(t *testing.T) {
				cam := newTestStreamCamera(t, tc.video, nil)
				rec := &Recorder{
					URL: cam.url(), PathName: "cam", PathFormat: t.TempDir() + "/%path/%s.mp4",
					Transport: "tcp", SegmentDuration: time.Hour, PartDuration: time.Second,
					DTSFromPTS: true,
					Logf:       t.Logf,
					Warnf:      t.Logf,
				}
				rec.OnLiveTracks = func([]*fmp4.InitTrack) error { return nil }
				dtsCh := make(chan int64, 16)
				rec.OnLiveSample = func(_ int, _ *fmp4.Sample, dts int64) { dtsCh <- dts }

				done := make(chan error, 1)
				go func() { done <- rec.Start() }()
				defer func() {
					rec.Close()
					<-done
				}()
				select {
				case <-cam.played:
				case <-time.After(5 * time.Second):
					t.Fatal("camera received no PLAY")
				}
				time.Sleep(50 * time.Millisecond) // let the client finish PLAY

				stamps := []uint32{0, 3600, 9000, 10800, 18000, 21600}
				for i, ts := range stamps {
					payload := tc.inter
					if i == 0 {
						payload = tc.key
					}
					if err := cam.writeVideo(&rtp.Packet{
						Header: rtp.Header{
							Version: 2, PayloadType: 96, SequenceNumber: uint16(i + 1),
							Timestamp: ts, Marker: marker, SSRC: 0x11223344,
						},
						Payload: payload,
					}); err != nil {
						t.Fatal(err)
					}
				}

				// One frame waits in the depacketizer (no marker) and one in
				// the track's lookahead: the first four come out either way.
				var base int64
				for i, want := range stamps[:4] {
					select {
					case got := <-dtsCh:
						if i == 0 {
							base = got
						}
						if got-base != int64(want) {
							t.Errorf("frame %d: timestamp %d, want %d", i, got-base, want)
						}
					case <-time.After(5 * time.Second):
						t.Fatalf("frame %d never arrived", i)
					}
				}
			})
		}
	}
}
