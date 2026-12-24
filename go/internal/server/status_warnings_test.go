package server

import (
	"slices"
	"testing"

	"eneverre/internal/media"
	"eneverre/internal/media/recorder"
)

func TestCameraWarnings(t *testing.T) {
	stream := func(w, h int, bps int64) *recorder.StreamInfo {
		return &recorder.StreamInfo{Codec: "H264", Width: w, Height: h, Bitrate: bps}
	}
	for _, tc := range []struct {
		name   string
		stream *recorder.StreamInfo
		drops  int
		w, h   int
		want   []string
	}{
		{"healthy", stream(1920, 1080, 1_500_000), 0, 1920, 1080, nil},
		{"never connected", nil, 1, 1920, 1080, nil},
		{"substream", stream(640, 360, 500_000), 0, 1920, 1080, []string{warnResolution}},
		{"aspect ratio is not a resolution", stream(640, 360, 500_000), 0, 16, 9, nil},
		{"high bitrate on a stable camera", stream(1920, 1080, 6_500_000), 1, 1920, 1080, nil},
		{"high bitrate while dropping", stream(1920, 1080, 6_500_000), 500, 1920, 1080, []string{warnUnstable, warnHighBitrate}},
		{"dropping at a normal bitrate", stream(1920, 1080, 600_000), 700, 1920, 1080, []string{warnUnstable}},
	} {
		st := media.CameraStatus{Stream: tc.stream, Health: media.CameraHealth{Drops: tc.drops}}
		if got := cameraWarnings(st, tc.w, tc.h); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
