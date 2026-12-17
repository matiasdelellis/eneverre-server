package playback

import (
	"bytes"
	"os/exec"
	"testing"
	"time"
)

func TestExpandGapMessage(t *testing.T) {
	start := time.Date(2026, 5, 4, 10, 0, 0, 0, time.UTC)
	end := time.Date(2026, 5, 4, 10, 5, 30, 0, time.UTC)

	cases := []struct {
		name     string
		message  string
		layout   string
		timezone string
		want     string
	}{
		{
			name:    "static message unchanged",
			message: "NO RECORDING",
			want:    "NO RECORDING",
		},
		{
			name:    "default UTC placeholders",
			message: "NO RECORDING\n{start} -> {end}\n{date}",
			want:    "NO RECORDING\n2026-05-04 10:00:00 -> 2026-05-04 10:05:30\n2026-05-04",
		},
		{
			name:     "custom layout and unknown placeholder preserved",
			message:  "{foo}: {start}-{end}",
			layout:   "15:04",
			timezone: "utc",
			want:     "{foo}: 10:00-10:05",
		},
		{
			name:     "empty timezone defaults to UTC",
			message:  "{start}",
			layout:   "2006-01-02T15:04:05Z07:00",
			timezone: "",
			want:     "2026-05-04T10:00:00Z",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := expandGapMessage(c.message, start, end, c.layout, c.timezone); got != c.want {
				t.Fatalf("expandGapMessage = %q, want %q", got, c.want)
			}
		})
	}

	t.Run("local timezone", func(t *testing.T) {
		old := time.Local
		time.Local = time.FixedZone("UTC+2", 2*3600)
		defer func() { time.Local = old }()
		got := expandGapMessage("{start} / {date}", start, end, "15:04", "local")
		if want := "12:00 / 2026-05-04"; got != want {
			t.Fatalf("local expand = %q, want %q", got, want)
		}
	})
}

// Dynamic placeholders put newlines and UTF-8 into the drawtext textfile; make
// sure ffmpeg accepts them (skipped when ffmpeg is not installed).
func TestFFmpegBlackFrameDynamicCaption(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	msg := expandGapMessage("NO RECORDING\n{start} -> {end}",
		time.Date(2026, 5, 4, 10, 0, 0, 0, time.UTC),
		time.Date(2026, 5, 4, 10, 5, 30, 0, time.UTC), "", "utc")
	out, err := ffmpegBlackFrame(msg, 320, 180)
	if err != nil {
		t.Fatalf("ffmpegBlackFrame: %v", err)
	}
	if len(out) == 0 || !bytes.Contains(out, []byte{0, 0, 0, 1}) && !bytes.Contains(out, []byte{0, 0, 1}) {
		t.Fatalf("ffmpegBlackFrame produced %d bytes without Annex-B start codes", len(out))
	}
}
