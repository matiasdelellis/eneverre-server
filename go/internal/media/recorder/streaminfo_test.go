package recorder

import (
	"testing"
	"time"
)

func TestStreamMeter(t *testing.T) {
	var m streamMeter
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var got []int64
	// 1000 bytes every 10 ms = 800 kbit/s.
	for i := range 2100 {
		if bps := m.add(1000, t0.Add(time.Duration(i)*10*time.Millisecond)); bps > 0 {
			got = append(got, bps)
		}
	}
	if len(got) != 2 {
		t.Fatalf("got %d measurements in 21s, want 2", len(got))
	}
	for _, bps := range got {
		if bps < 790_000 || bps > 810_000 {
			t.Errorf("bitrate = %d, want about 800000", bps)
		}
	}
}
