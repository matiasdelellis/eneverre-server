package media

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"eneverre/internal/camera"
	"eneverre/internal/config"
)

// Duration-valued [media] keys accept anything time.ParseDuration takes plus a
// trailing "d" for days (e.g. "10d" = 240h). Invalid or empty values fall back
// to the option's default; an empty days component ("d") is also invalid.
// "retain" defaults to 7d; the literal "0" keeps footage forever.
func TestOptionsDurationKeys(t *testing.T) {
	cases := []struct {
		name string
		key  string
		raw  string
		def  time.Duration
		want time.Duration
	}{
		{"absent retain defaults to 7d", "retain", "", 0, 7 * 24 * time.Hour},
		{"retain zero keeps forever", "retain", "0", 0, 0},
		{"days retain", "retain", "10d", 0, 10 * 24 * time.Hour},
		{"hours retain", "retain", "240h", 0, 240 * time.Hour},
		{"invalid retain falls back to 7d", "retain", "ten days", 0, 7 * 24 * time.Hour},
		{"empty days retain", "retain", "d", 0, 7 * 24 * time.Hour},
		{"default segment", "segment_duration", "", 60 * time.Second, 60 * time.Second},
		{"minutes segment", "segment_duration", "5m", 60 * time.Second, 5 * time.Minute},
		{"invalid segment", "segment_duration", "30", 60 * time.Second, 60 * time.Second},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sec := config.Section{}
			if c.raw != "" {
				sec[c.key] = c.raw
			}
			var got time.Duration
			switch c.key {
			case "retain":
				got = OptionsFromSection(sec, "").Retain
			case "segment_duration":
				got = OptionsFromSection(sec, "").SegmentDuration
			}
			if got != c.want {
				t.Fatalf("%s = %s, want %s", c.key, got, c.want)
			}
		})
	}
	if got := DefaultOptions().Retain; got != 7*24*time.Hour {
		t.Fatalf("DefaultOptions Retain = %s, want 7d", got)
	}
}

// max_part_size is parsed from [media] with a K/M/G suffix, falling back to the
// 50 MiB default when absent or invalid.
func TestOptionsMaxPartSize(t *testing.T) {
	const def = uint64(50 * 1024 * 1024)
	cases := []struct {
		name string
		sec  config.Section
		want uint64
	}{
		{"absent", config.Section{}, def},
		{"megabytes", config.Section{"max_part_size": "10M"}, 10 * 1024 * 1024},
		{"gigabytes", config.Section{"max_part_size": "1G"}, 1024 * 1024 * 1024},
		{"plain bytes", config.Section{"max_part_size": "1048576"}, 1024 * 1024},
		{"invalid falls back", config.Section{"max_part_size": "notasize"}, def},
		{"zero falls back", config.Section{"max_part_size": "0"}, def},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := OptionsFromSection(c.sec, "").MaxPartSize; got != c.want {
				t.Fatalf("MaxPartSize = %d, want %d", got, c.want)
			}
		})
	}

	if got := DefaultOptions().MaxPartSize; got != def {
		t.Fatalf("DefaultOptions MaxPartSize = %d, want %d", got, def)
	}
}

// TestCamCtrlPauseResume exercises the retry-loop pause control the privacy
// endpoint drives: waitWhilePaused blocks while paused and unblocks on resume,
// and setPaused reports whether the state actually changed.
func TestCamCtrlPauseResume(t *testing.T) {
	c := &camCtrl{resumeCh: make(chan struct{})}

	if c.isPaused() {
		t.Fatal("new ctrl should not be paused")
	}
	// waitWhilePaused returns immediately when not paused.
	done := make(chan struct{})
	go func() { c.waitWhilePaused(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("waitWhilePaused blocked while not paused")
	}

	if !c.setPaused(true) {
		t.Fatal("setPaused(true) should report a change")
	}
	if c.setPaused(true) {
		t.Fatal("setPaused(true) again should report no change")
	}
	if !c.isPaused() {
		t.Fatal("ctrl should be paused")
	}

	// waitWhilePaused now blocks until resumed.
	blocked := make(chan struct{})
	go func() { c.waitWhilePaused(context.Background()); close(blocked) }()
	select {
	case <-blocked:
		t.Fatal("waitWhilePaused returned while still paused")
	case <-time.After(50 * time.Millisecond):
	}

	if !c.setPaused(false) {
		t.Fatal("setPaused(false) should report a change")
	}
	select {
	case <-blocked:
	case <-time.After(time.Second):
		t.Fatal("waitWhilePaused did not wake on resume")
	}
}

// TestCamCtrlWaitCancels ensures a paused waiter unblocks on context cancel so
// engine shutdown never hangs on a camera parked in privacy.
func TestCamCtrlWaitCancels(t *testing.T) {
	c := &camCtrl{resumeCh: make(chan struct{})}
	c.setPaused(true)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.waitWhilePaused(ctx); close(done) }()

	select {
	case <-done:
		t.Fatal("waitWhilePaused returned before cancel")
	case <-time.After(50 * time.Millisecond):
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("waitWhilePaused did not return on context cancel")
	}
}

// TestAddCameraGating checks AddCamera's engage decision without spawning a
// recorder goroutine: a camera with no Source, or with every sink resolving
// off, is not engaged. (The happy path connects to real RTSP and is covered by
// integration use, not this unit test.)
func TestAddCameraGating(t *testing.T) {
	// MSE on, relay+record off: New binds no listener and opens no index.
	e, err := New(Options{MSEEnabled: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Close()

	// No Source -> never engaged, even with sinks on.
	noSource := camera.Camera{ID: "a", Source: "", MSE: true, Relay: true, Record: true, Enabled: true}
	if _, ok := e.AddCamera(noSource); ok {
		t.Error("AddCamera with empty Source engaged; want false")
	}
	// Source present but all per-camera sinks off -> not engaged.
	allOff := camera.Camera{ID: "b", Source: "rtsp://x/b", MSE: false, Relay: false, Record: false, Enabled: true}
	if _, ok := e.AddCamera(allOff); ok {
		t.Error("AddCamera with all sinks off engaged; want false")
	}
	// Removing a camera that was never added is a no-op.
	if e.RemoveCamera("ghost") {
		t.Error("RemoveCamera(ghost) = true; want false")
	}
}

// TestLowDiskStateZeroWhenDisabled covers the no-monitor path: with recording
// off the engine skips creating a disk monitor entirely, so LowDiskState
// returns the zero DiskState. Status() callers (e.g. /api/status) should
// treat the zero value as "no alert" and skip the storage.low_space fields.
func TestLowDiskStateZeroWhenDisabled(t *testing.T) {
	e, err := New(Options{MSEEnabled: true, RelayEnabled: false, RecordEnabled: false})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Close()

	got := e.LowDiskState()
	if got.Enabled {
		t.Errorf("LowDiskState.Enabled = true, want false (recording off)")
	}
	if got.Low || got.MinFree != 0 || got.FreeBytes != 0 {
		t.Errorf("LowDiskState = %+v, want zero value", got)
	}
}

// TestLowDiskStateWithMonitor covers the monitor-enabled path. We construct
// an engine with recording on, then read LowDiskState right after New — the
// monitor has not polled yet, so FreeBytes is 0 and Low is false, but Enabled
// and MinFree reflect the configured threshold. This is the steady-state
// shape that /api/status serializes to the web UI.
func TestLowDiskStateWithMonitor(t *testing.T) {
	dir := t.TempDir()
	e, err := New(Options{
		RecordEnabled: true,
		RelayEnabled:  false,
		RecordDir:     dir,
		CacheDir:      filepath.Join(dir, "cache"),
		IndexPath:     filepath.Join(dir, "index.db"),
		MinFreeBytes:  512 * 1024 * 1024, // 512 MiB low-water
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Close()

	got := e.LowDiskState()
	if !got.Enabled {
		t.Errorf("LowDiskState.Enabled = false, want true (recording on + min_free_bytes>0)")
	}
	if got.MinFree != 512*1024*1024 {
		t.Errorf("MinFree = %d, want %d", got.MinFree, 512*1024*1024)
	}
	if got.RecordDir != dir {
		t.Errorf("RecordDir = %q, want %q", got.RecordDir, dir)
	}
	if got.Low {
		t.Errorf("Low = true, want false (no sample taken yet)")
	}
}

// The emergency free-space purge itself lives in the retention package
// (Cleaner.PurgeToFree) and is covered by retention's own tests. The engine
// only wires the disk monitor's OnLow callback to it; that wiring is exercised
// by the LowDiskState tests above and by integration use.

// TestSetInitialPaused pins the startup privacy hand-off: only true entries
// are remembered, and Start consumes the set so a camera added later (create
// or update) is not stuck paused by a stale startup flag.
func TestSetInitialPaused(t *testing.T) {
	e := &Engine{}
	e.SetInitialPaused(map[string]bool{"a": true, "b": false, "c": true})
	if !e.initialPaused["a"] || e.initialPaused["b"] || !e.initialPaused["c"] {
		t.Fatalf("initialPaused = %v, want only a and c", e.initialPaused)
	}

	e.Start(nil)
	if e.initialPaused != nil {
		t.Fatalf("Start left initialPaused = %v, want nil", e.initialPaused)
	}
}

// TestStartHonorsInitialPaused is the regression test for the startup privacy
// window: a camera whose persisted state was "paused" must be wired with its
// retry loop already parked, so it never connects while the heartbeat seed is
// still in flight.
func TestStartHonorsInitialPaused(t *testing.T) {
	opts := DefaultOptions()
	opts.RecordEnabled = false
	opts.RelayEnabled = false
	opts.MSEEnabled = true
	e, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Close()

	e.SetInitialPaused(map[string]bool{"cam": true, "other": false})
	e.Start([]camera.Camera{{
		ID: "cam", Name: "Cam", Enabled: true,
		Source: "rtsp://127.0.0.1:1/unreachable",
		MSE:    true, Relay: false, Record: false,
		Width: 16, Height: 9,
	}})

	e.mu.RLock()
	ctrl := e.ctrls["cam"]
	e.mu.RUnlock()
	if ctrl == nil {
		t.Fatal("camera was not supervised by the engine")
	}
	if !ctrl.isPaused() {
		t.Fatal("camera started unpaused despite a persisted privacy state")
	}
}

func TestOptionsGapTime(t *testing.T) {
	o := OptionsFromSection(config.Section{}, "")
	if o.GapTimeFormat != "2006-01-02 15:04:05" || o.GapTimeZone != "utc" {
		t.Fatalf("gap time defaults = %q/%q", o.GapTimeFormat, o.GapTimeZone)
	}
	o = OptionsFromSection(config.Section{
		"gap_message":     "NO RECORDING\\n{start} -> {end}",
		"gap_time_format": "15:04:05",
		"gap_timezone":    "local",
	}, "")
	if o.GapMessage != "NO RECORDING\\n{start} -> {end}" ||
		o.GapTimeFormat != "15:04:05" || o.GapTimeZone != "local" {
		t.Fatalf("gap options = %q / %q / %q", o.GapMessage, o.GapTimeFormat, o.GapTimeZone)
	}
}

func TestOptionsUDPBufferSizes(t *testing.T) {
	o := OptionsFromSection(config.Section{
		"udp_read_buffer_size":  "8M",
		"udp_write_buffer_size": "512K",
	}, "")
	if o.UDPReadBufferSize != 8<<20 || o.UDPWriteBufferSize != 512<<10 {
		t.Fatalf("UDP buffers = %d/%d, want 8MiB/512KiB", o.UDPReadBufferSize, o.UDPWriteBufferSize)
	}
	if got := OptionsFromSection(config.Section{}, "").UDPReadBufferSize; got != 0 {
		t.Errorf("absent udp_read_buffer_size = %d, want 0 (OS default)", got)
	}
	if got := OptionsFromSection(config.Section{"udp_read_buffer_size": "0"}, "").UDPReadBufferSize; got != 0 {
		t.Errorf("explicit 0 = %d, want 0 (OS default)", got)
	}
	if got := OptionsFromSection(config.Section{"udp_read_buffer_size": "bogus"}, "").UDPReadBufferSize; got != 0 {
		t.Errorf("invalid value = %d, want 0", got)
	}
}

func TestOptionsDisablesGOPCacheAndBoundsIt(t *testing.T) {
	const def = 8 << 20
	o := OptionsFromSection(config.Section{}, "")
	if !o.GOPCache || o.GOPCacheMaxBytes != def {
		t.Fatalf("GOP cache defaults = %v/%d, want true/%d", o.GOPCache, o.GOPCacheMaxBytes, def)
	}
	o = OptionsFromSection(config.Section{
		"gop_cache":           "false",
		"gop_cache_max_bytes": "4M",
	}, "")
	if o.GOPCache || o.GOPCacheMaxBytes != 4<<20 {
		t.Fatalf("GOP cache options = %v/%d, want false/4MiB", o.GOPCache, o.GOPCacheMaxBytes)
	}
	// Invalid size falls back to the default; explicit 0 also falls back.
	for _, raw := range []string{"bogus", "0"} {
		o = OptionsFromSection(config.Section{"gop_cache_max_bytes": raw}, "")
		if o.GOPCacheMaxBytes != def {
			t.Errorf("gop_cache_max_bytes=%q -> %d, want default %d", raw, o.GOPCacheMaxBytes, def)
		}
	}
}
