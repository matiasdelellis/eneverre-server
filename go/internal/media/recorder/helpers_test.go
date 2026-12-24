package recorder

import (
	"testing"
	"time"
)

func TestTimestampToDuration(t *testing.T) {
	cases := []struct {
		name      string
		ts        int64
		clockRate int
		want      time.Duration
	}{
		{"one second at 90kHz", 90000, 90000, time.Second},
		{"half second at 90kHz", 45000, 90000, 500 * time.Millisecond},
		{"one second at 8kHz", 8000, 8000, time.Second},
		{"one 90kHz tick", 1, 90000, time.Duration(1_000_000_000 / 90000)},
		{"zero", 0, 90000, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := timestampToDuration(c.ts, c.clockRate); got != c.want {
				t.Fatalf("timestampToDuration(%d, %d) = %v, want %v", c.ts, c.clockRate, got, c.want)
			}
		})
	}
}

// TestMultiplyAndDivideNoOverflow checks the split secs/remainder form avoids
// the int64 overflow a naive v*m/d would hit for large dts values.
func TestMultiplyAndDivideNoOverflow(t *testing.T) {
	// 1e5 seconds of 90kHz ticks: naive 9e9 * 1e9 overflows int64 (~9.2e18).
	const ticks = int64(9_000_000_000) // 1e5 s at 90kHz
	got := timestampToDuration(ticks, 90000)
	want := 100_000 * time.Second
	if got != want {
		t.Fatalf("timestampToDuration(%d, 90000) = %v, want %v", ticks, got, want)
	}
}

func TestFrameTimestamp(t *testing.T) {
	for _, tc := range []struct {
		pts        int64
		frame, pkt uint32
		want       int64
	}{
		{9000, 5000, 5000, 9000},             // completed by its own last packet
		{9000, 5000, 8600, 5400},             // completed by the next frame
		{9000, 0xFFFFFF00, 3600 - 256, 5400}, // across the RTP wraparound
	} {
		if got := frameTimestamp(tc.pts, tc.frame, tc.pkt); got != tc.want {
			t.Errorf("frameTimestamp(%d, %d, %d) = %d, want %d", tc.pts, tc.frame, tc.pkt, got, tc.want)
		}
	}
}
