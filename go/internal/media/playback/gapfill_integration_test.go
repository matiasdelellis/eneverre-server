package playback

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	mcodecs "github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"

	"eneverre/internal/media/index"
)

// Leading, middle and trailing gaps must each resolve the message with their
// own wall-clock boundaries (not a single static payload for the whole clip).
func TestSeekAndMuxExpandsPerGapCaption(t *testing.T) {
	orig := ffmpegBlackFrameFunc
	defer func() { ffmpegBlackFrameFunc = orig }()

	var messages []string
	ffmpegBlackFrameFunc = func(message string, _, _ int) ([]byte, error) {
		messages = append(messages, message)
		return []byte{0, 0, 0, 1, 0x65}, nil
	}

	dir := t.TempDir()
	codec := &mcodecs.H264{
		SPS: []byte{
			0x67, 0x42, 0xc0, 0x28, 0xd9, 0x00, 0x78, 0x02,
			0x27, 0xe5, 0x84, 0x00, 0x00, 0x03, 0x00, 0x04,
			0x00, 0x00, 0x03, 0x00, 0xf0, 0x3c, 0x60, 0xc9, 0x20,
		},
		PPS: []byte{0x08, 0x06, 0x07, 0x08},
	}
	segPath0 := filepath.Join(dir, "seg0.mp4")
	segPath1 := filepath.Join(dir, "seg1.mp4")
	writeInitFile(t, segPath0, codec)
	writeInitFile(t, segPath1, codec)

	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	segments := []index.Segment{
		{Fpath: segPath0, Path: "cam", Start: base.Add(10 * time.Second)},
		{Fpath: segPath1, Path: "cam", Start: base.Add(40 * time.Second)},
	}

	m := &recMuxer{}
	if err := seekAndMux(context.Background(), segments, base, 60*time.Second, m, true, "",
		"NO RECORDING {start} -> {end}", "NO VIDEO TEST", "2006-01-02 15:04:05", "utc"); err != nil {
		t.Fatalf("seekAndMux: %v", err)
	}

	want := []string{
		"NO VIDEO TEST",
		"NO RECORDING 2026-06-01 10:00:00 -> 2026-06-01 10:00:10",
		"NO RECORDING 2026-06-01 10:00:10 -> 2026-06-01 10:00:40",
		"NO RECORDING 2026-06-01 10:00:40 -> 2026-06-01 10:01:00",
	}
	if !reflect.DeepEqual(messages, want) {
		t.Fatalf("generated messages =\n%q\nwant\n%q", messages, want)
	}
}
