package recorder

import (
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
)

// lateFeed records total of 25 fps video (a keyframe every second) and audio.
// arrival maps the time a sample was captured to the time it reaches us, and
// stamp to the camera's own clock.
func lateFeed(t *testing.T, segDur, total time.Duration, arrival, stamp func(time.Duration) time.Duration) (time.Time, []SegmentInfo) {
	t.Helper()
	r, video, audio, segs := stallRecorder(t, segDur)
	r.videoStarted = true
	t0 := time.Unix(1_700_000_000, 0)
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := 0; time.Duration(i)*20*time.Millisecond < total; i++ {
		at := time.Duration(i) * 20 * time.Millisecond
		ntp, clock := t0.Add(arrival(at)), stamp(at)
		if i%2 == 0 {
			video.write(&sample{
				Sample: &fmp4.Sample{Payload: []byte{5}, IsNonSyncSample: i%50 != 0},
				dts:    int64(clock / time.Millisecond * 90), ntp: ntp,
			})
		}
		audio.write(&sample{
			Sample: &fmp4.Sample{Payload: []byte{0, 0}},
			dts:    int64(clock / time.Millisecond * 8), ntp: ntp,
		})
	}
	if r.currentSegment != nil {
		r.currentSegment.close() //nolint:errcheck
	}
	return t0, *segs
}

func same(d time.Duration) time.Duration { return d }

// The network stalls and the held-back samples then arrive in a burst (TCP
// loses nothing). The footage must stay whole and keep the time it was
// captured at, also when a segment rotates during the burst.
func TestNetworkStallKeepsFootageAndTime(t *testing.T) {
	const from = 15 * time.Second
	for name, tc := range map[string]struct {
		stall time.Duration
		speed float64 // how much faster than real time the backlog arrives
	}{
		"3s stall":               {3 * time.Second, 50},
		"8s stall":               {8 * time.Second, 50},
		"8s stall, slow backlog": {8 * time.Second, 3},
		// A saturated link barely outpaces the camera: 40s to catch up.
		"8s stall, congested link": {8 * time.Second, 1.25},
	} {
		t.Run(name, func(t *testing.T) {
			arrival := func(at time.Duration) time.Duration {
				if at < from {
					return at
				}
				return max(at, from+tc.stall+time.Duration(float64(at-from)/tc.speed))
			}
			t0, segs := lateFeed(t, 10*time.Second, 60*time.Second, arrival, same)

			var total time.Duration
			for i, s := range segs {
				if want := t0.Add(total); !approx(s.Start.Sub(want), 0) {
					t.Errorf("segment %d starts at +%v, want +%v", i, s.Start.Sub(t0), total)
				}
				total += s.Duration
			}
			if !approx(total, 60*time.Second) {
				t.Errorf("recorded %v of 60s in %d segments", total, len(segs))
			}
		})
	}
}

// A camera whose clock really stopped for a while never catches up: the
// recording must resync to wall-clock instead of staying behind for good.
func TestCameraClockPauseResyncs(t *testing.T) {
	stamp := func(at time.Duration) time.Duration {
		if at < 15*time.Second {
			return at
		}
		return max(15*time.Second, at-8*time.Second)
	}
	t0, segs := lateFeed(t, 10*time.Second, 90*time.Second, same, stamp)
	last := segs[len(segs)-1]
	if end := last.Start.Add(last.Duration).Sub(t0); !approx(end, 90*time.Second) {
		t.Errorf("recording ends at +%v, want +90s", end)
	}
}

// A delay too long to be a network backlog is a clock change: resync at once
// instead of stamping the footage 40s behind for the whole maxLatePeriod.
func TestLongDelayResyncsImmediately(t *testing.T) {
	arrival := func(at time.Duration) time.Duration {
		if at < 15*time.Second {
			return at
		}
		return at + 40*time.Second
	}
	const total = 35 * time.Second
	t0, segs := lateFeed(t, 10*time.Second, total, arrival, same)
	last := segs[len(segs)-1]
	if end := last.Start.Add(last.Duration).Sub(t0); !approx(end, arrival(total)) {
		t.Errorf("recording ends at +%v, want +%v", end, arrival(total))
	}
}
