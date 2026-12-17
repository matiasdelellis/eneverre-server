package live

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	mcodecs "github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
)

// primeConnected white-box-initializes a broadcaster into the "connected" state
// without a real H264 SPS: the async marshal path (flushPartLocked) only needs
// the track IDs, timescales and initBytes — the SPS is only required to marshal
// the fMP4 init, which SetTracks does and this test doesn't exercise.
func primeConnected(b *Broadcaster) {
	b.mu.Lock()
	b.tracks = []*fmp4.InitTrack{{ID: 1, TimeScale: 90000}}
	b.timeScale = map[int]uint32{1: 90000}
	b.videoID = 1
	b.initBytes = []byte("fakeinit")
	b.mime = `video/mp4; codecs="avc1.42e01e"`
	b.running = true
	b.mu.Unlock()
}

// addSub registers a subscriber directly (bypassing HandleStream's HTTP loop) so
// the test can observe the fan-out.
func addSub(b *Broadcaster) *subscriber {
	sub := &subscriber{ch: make(chan []byte, 128)}
	b.mu.Lock()
	b.subs[sub] = struct{}{}
	b.mu.Unlock()
	return sub
}

func vsample(keyframe bool, dur uint32) *fmp4.Sample {
	return &fmp4.Sample{
		Payload:         []byte{0x00, 0x00, 0x00, 0x01, 0x65, 0xaa, 0xbb},
		Duration:        dur,
		IsNonSyncSample: !keyframe,
	}
}

// TestBroadcasterAsyncFanout drives the async path exactly as the recorder does:
// Submit from a separate goroutine, drained by run(), marshalled off the caller's
// stack, and fanned out to a subscriber. Run under -race, it covers the channel
// handoff and the b.mu coordination the decoupling introduced.
func TestBroadcasterAsyncFanout(t *testing.T) {
	b := &Broadcaster{}
	b.Initialize()
	defer b.Close()
	primeConnected(b)
	sub := addSub(b)

	// Two keyframes: the second forces a part boundary that flushes the first.
	b.Submit(1, vsample(true, 3000), 0)
	b.Submit(1, vsample(true, 3000), 3000)

	select {
	case data := <-sub.ch:
		if len(data) == 0 {
			t.Fatal("subscriber received an empty part")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("subscriber received no part within 2s (async marshaler stalled?)")
	}
}

// TestBroadcasterCloseIdempotentAndSubmitSafe verifies the teardown contract:
// Close can be called more than once (RemoveCamera then engine Close) without
// panicking, and a Submit racing in after Close never panics (it targets a
// buffered channel that is never closed).
func TestBroadcasterCloseIdempotentAndSubmitSafe(t *testing.T) {
	b := &Broadcaster{}
	b.Initialize()

	b.Close()
	b.Close() // second Close must be a no-op, not a panic

	// Submit after Close must not panic.
	b.Submit(1, vsample(true, 3000), 0)
}

// TestBroadcasterSubmitNeverBlocks ensures a burst far larger than the channel
// buffer never blocks the caller (the recorder calls Submit under its RTP mutex).
func TestBroadcasterSubmitNeverBlocks(t *testing.T) {
	b := &Broadcaster{}
	b.Initialize()
	defer b.Close()
	// Not primed: writeSample early-returns on !running, but Submit must stay
	// non-blocking regardless of whether the marshaler keeps up.

	done := make(chan struct{})
	go func() {
		for i := 0; i < submitBuffer*10; i++ {
			b.Submit(1, vsample(i%5 == 0, 3000), int64(i*3000))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Submit blocked under a burst larger than the buffer")
	}
}

// TestBroadcasterConcurrentSubmitAndReset stresses the lock coordination:
// concurrent Submits (recorder side) against SetTracks/Stop (connect/disconnect
// side). Meaningful under -race; it must simply not deadlock or race.
func TestBroadcasterConcurrentSubmitAndReset(t *testing.T) {
	b := &Broadcaster{}
	b.Initialize()
	defer b.Close()
	primeConnected(b)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			b.Submit(1, vsample(i%10 == 0, 3000), int64(i*3000))
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			b.Stop()
			primeConnected(b)
		}
	}()
	wg.Wait()
}

// A new viewer joining when no keyframe/GOP is buffered must trigger the
// broadcaster's OnNeedKeyframe callback (wired to recorder.RequestKeyframe).
func TestBroadcasterNewViewerWithoutGOPRequestsKeyframe(t *testing.T) {
	b := &Broadcaster{}
	b.Initialize()
	defer b.Close()
	primeConnected(b)

	called := make(chan struct{}, 1)
	b.OnNeedKeyframe = func() {
		select {
		case called <- struct{}{}:
		default:
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
	done := make(chan struct{})
	go func() {
		b.HandleStream(httptest.NewRecorder(), req)
		close(done)
	}()

	select {
	case <-called:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("new viewer without a GOP did not request a keyframe")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("HandleStream did not stop after request cancellation")
	}
}

// Transcribed/re-encoded AAC-LC audio from G.711/G.722 cameras must be kept by
// SetTracks and advertised in the MSE mime type so browsers decode it.
func TestBroadcasterSetTracksIncludesAACAudio(t *testing.T) {
	b := &Broadcaster{}
	b.Initialize()
	defer b.Close()

	err := b.SetTracks([]*fmp4.InitTrack{
		{
			ID:        1,
			TimeScale: 90000,
			Codec: &mcodecs.H264{
				SPS: []byte{
					0x67, 0x42, 0xc0, 0x28, 0xd9, 0x00, 0x78, 0x02,
					0x27, 0xe5, 0x84, 0x00, 0x00, 0x03, 0x00, 0x04,
					0x00, 0x00, 0x03, 0x00, 0xf0, 0x3c, 0x60, 0xc9, 0x20,
				},
				PPS: []byte{0x08, 0x06, 0x07, 0x08},
			},
		},
		{
			ID:        2,
			TimeScale: 16000,
			Codec: &mcodecs.MPEG4Audio{Config: mpeg4audio.AudioSpecificConfig{
				Type:          mpeg4audio.ObjectTypeAACLC,
				SampleRate:    16000,
				ChannelConfig: 1,
				ChannelCount:  1,
			}},
		},
	})
	if err != nil {
		t.Fatalf("SetTracks: %v", err)
	}
	b.mu.Lock()
	mime := b.mime
	tracks := len(b.tracks)
	initLen := len(b.initBytes)
	b.mu.Unlock()
	if tracks != 2 {
		t.Fatalf("got %d live tracks, want video + AAC audio", tracks)
	}
	if !strings.Contains(mime, `mp4a.40.2`) {
		t.Errorf("live mime %q does not advertise AAC audio", mime)
	}
	if initLen == 0 {
		t.Error("live init is empty")
	}
}

// A camera with B-frames starts its DTS below zero. tfdt is unsigned, so the
// stream is shifted to start at 0 instead of wrapping to ~2^64, and later
// samples keep their spacing.
func TestBroadcasterShiftsNegativeDTS(t *testing.T) {
	b := &Broadcaster{}
	b.Initialize()
	defer b.Close()
	primeConnected(b)

	b.writeSample(1, vsample(true, 3000), -6000)
	b.mu.Lock()
	first := b.baseDTS[1]
	b.mu.Unlock()
	if first != 0 {
		t.Fatalf("first part base DTS = %d, want 0 after the shift", first)
	}
	b.writeSample(1, vsample(true, 3000), -3000) // keyframe: flushes, starts a new part
	b.mu.Lock()
	second := b.baseDTS[1]
	b.mu.Unlock()
	if second != 3000 {
		t.Errorf("second part base DTS = %d, want 3000 (spacing preserved)", second)
	}
}

// A stream whose keyframes stop coming (a lossy link drops them whole while the
// P-frames get through) must not buffer its video for as long as that lasts:
// the GOP buffer is dropped past maxGOPBytes and restarts on the next keyframe.
func TestBroadcasterGOPBoundedWithoutKeyframes(t *testing.T) {
	b := &Broadcaster{}
	b.Initialize()
	defer b.Close()
	primeConnected(b)

	b.writeSample(1, vsample(true, 3600), 0)
	dts := int64(0)
	for range 25 * 600 { // 10 min of P-frames at 25 fps, 12 KB each (~2.4 Mbit/s)
		dts += 3600
		s := vsample(false, 3600)
		s.Payload = make([]byte, 12000)
		b.writeSample(1, s, dts)
	}
	b.mu.Lock()
	n := b.gopBytes
	b.mu.Unlock()
	if n > maxGOPBytes {
		t.Fatalf("gop holds %d MB without a keyframe, want <= %d MB", n>>20, maxGOPBytes>>20)
	}

	dts += 3600
	b.writeSample(1, vsample(true, 3600), dts)
	dts += 3600
	b.writeSample(1, vsample(true, 3600), dts) // flushes the keyframe part
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.gopDropped || len(b.gop) != 1 {
		t.Fatalf("after a keyframe: dropped=%v parts=%d, want a fresh GOP", b.gopDropped, len(b.gop))
	}
}
