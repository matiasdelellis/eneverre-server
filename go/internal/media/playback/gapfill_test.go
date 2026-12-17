package playback

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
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

func TestBlackFramePayloadSerializesFFmpegAndHonorsContext(t *testing.T) {
	orig := ffmpegBlackFrameFunc
	defer func() { ffmpegBlackFrameFunc = orig }()

	var mu sync.Mutex
	active, peak, calls := 0, 0, 0
	ffmpegBlackFrameFunc = func(string, int, int) ([]byte, error) {
		mu.Lock()
		active++
		calls++
		if active > peak {
			peak = active
		}
		mu.Unlock()
		time.Sleep(25 * time.Millisecond)
		mu.Lock()
		active--
		mu.Unlock()
		return []byte{0, 0, 0, 1, 0x65}, nil
	}

	const n = 4
	errCh := make(chan error, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			_, err := blackFramePayload(context.Background(), "",
				fmt.Sprintf("concurrency-%d-%d", time.Now().UnixNano(), i), 320, 180)
			errCh <- err
		}(i)
	}
	for i := 0; i < n; i++ {
		if err := <-errCh; err != nil {
			t.Fatalf("blackFramePayload: %v", err)
		}
	}
	if peak != 1 {
		t.Fatalf("max concurrent generators = %d, want 1", peak)
	}
	if calls != n {
		t.Fatalf("generator calls = %d, want %d", calls, n)
	}

	// A cancelled request must not start another generation.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := blackFramePayload(canceled, "", "canceled-message", 320, 180); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled blackFramePayload error = %v, want context.Canceled", err)
	}
	mu.Lock()
	after := calls
	mu.Unlock()
	if after != n {
		t.Fatalf("cancelled call invoked generator (calls = %d, want %d)", after, n)
	}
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
