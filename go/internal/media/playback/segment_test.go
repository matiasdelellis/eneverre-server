package playback

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4/seekablebuffer"
	mcodecs "github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
)

func box(typ string, size uint32, payload []byte) []byte {
	b := make([]byte, 8, 8+len(payload))
	binary.BigEndian.PutUint32(b, size)
	copy(b[4:], typ)
	return append(b, payload...)
}

// Corrupt segment headers must come back as errors, not panics or huge
// allocations: a truncated file from a crash shouldn't take down playback.
func TestReadHeaderRejectsCorruptSizes(t *testing.T) {
	ftyp := box("ftyp", 16, make([]byte, 8))
	for name, data := range map[string][]byte{
		"ftyp size below header": box("ftyp", 4, nil),
		"moov size below header": append(append([]byte{}, ftyp...), box("moov", 4, nil)...),
		"moov size huge":         append(append([]byte{}, ftyp...), box("moov", 0xFFFFFFF0, nil)...),
	} {
		if _, _, err := readHeader(bytes.NewReader(data)); err == nil {
			t.Errorf("%s: readHeader succeeded, want an error", name)
		}
	}
}

// A last fragment cut short by a crash must not fail the segment: the complete
// fragments before it still play.
func TestMuxPartsIgnoresTornLastFragment(t *testing.T) {
	tracks := []*fmp4.InitTrack{{
		ID: 1, TimeScale: 90000,
		Codec: &mcodecs.H264{SPS: []byte{0x67, 0x42, 0xc0, 0x0a, 0xf8, 0x41, 0xa2}, PPS: []byte{0x68, 0xce, 0x38, 0x80}},
	}}
	var data []byte
	var ib seekablebuffer.Buffer
	if err := (&fmp4.Init{Tracks: tracks}).Marshal(&ib); err != nil {
		t.Fatal(err)
	}
	data = append(data, ib.Bytes()...)
	var ends []int
	for i := range 3 {
		var pb seekablebuffer.Buffer
		part := fmp4.Part{SequenceNumber: uint32(i), Tracks: []*fmp4.PartTrack{{
			ID: 1, BaseTime: uint64(i) * 90000,
			Samples: []*fmp4.Sample{{Duration: 90000, Payload: make([]byte, 1000)}},
		}}}
		if err := part.Marshal(&pb); err != nil {
			t.Fatal(err)
		}
		data = append(data, pb.Bytes()...)
		ends = append(ends, len(data))
	}

	for name, tc := range map[string]struct {
		size int
		want time.Duration
	}{
		"whole":     {ends[2], 3 * time.Second},
		"torn moof": {ends[1] + 40, 2 * time.Second},
		"no mdat":   {ends[2] - 1008, 2 * time.Second},
		"torn mdat": {ends[2] - 500, 2 * time.Second},
	} {
		got, err := muxParts(bytes.NewReader(data[:tc.size]), 0, 10*time.Second, tracks, &recMuxer{}, nil)
		if err != nil || got != tc.want {
			t.Errorf("%s: muxed %v (err %v), want %v", name, got, err, tc.want)
		}
	}
}
