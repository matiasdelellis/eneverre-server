// Package media is the embedded NVR engine: it records each camera's RTSP
// stream to fMP4 segments, catalogs them in a shared SQLite index, re-serves
// the live streams over RTSP (multi-path passthrough), broadcasts them to
// browsers as MSE fMP4, and serves recorded playback over HTTP. The on-disk
// segment layout is MediaMTX-compatible (the `mtxi` box and fMP4 structure
// are byte-identical to what MediaMTX wrote when it was the supported
// external streamer), so existing tooling that inspects MediaMTX recordings
// can read the recorder's output too.
//
// One Engine supervises N cameras: per camera it runs a recorder.Recorder in a
// retry loop, wired to the shared liverelay.Relay and a per-camera
// live.Broadcaster. All recorders feed one index.Index (keyed by camera id in
// the `path` column), so playback and retention span every camera.
package media

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/pion/rtp"

	"eneverre/internal/camera"
	"eneverre/internal/config"
	"eneverre/internal/diskfree"
	"eneverre/internal/media/diskmonitor"
	"eneverre/internal/media/index"
	"eneverre/internal/media/live"
	"eneverre/internal/media/liverelay"
	"eneverre/internal/media/playback"
	"eneverre/internal/media/recorder"
	"eneverre/internal/media/recovery"
	"eneverre/internal/media/recstore"
	"eneverre/internal/media/retention"
)

// Options configures the embedded engine, resolved from the [media] INI section.
//
// The engine has three independent on/off switches:
//
//   - MSEEnabled: live MSE (fMP4) browser feed. Default true.
//     Each camera's `mse = false` INI key opts that camera out individually.
//     Disable globally with [media] mse = false.
//   - RelayEnabled: RTSP relay passthrough. Default true.
//     Each camera's `relay = false` INI key opts that camera out individually.
//     Disable globally with [media] relay = false.
//   - RecordEnabled: writes segments to disk. Default true — turn it off
//     with [media] record = false. Per-camera `record = false` opts that
//     camera out individually.
//
// When [media] is absent MSE, relay and recording all keep their defaults
// (all on); recordings land under the resolved record_dir (see
// resolveRecordDir).
type Options struct {
	MSEEnabled      bool          // default true; from [media] mse
	RelayEnabled    bool          // default true; from [media] relay
	RecordEnabled   bool          // default true; from [media] record (set false to opt out)
	RecordDir       string        // base directory recordings live under
	IndexPath       string        // SQLite index file (default <RecordDir>/index.db)
	CacheDir        string        // generated-asset cache (gap-fill frames); default <RecordDir>/../cache
	GapMessage      string        // caption burned into gap-fill black frames; {start}/{end}/{date} expand per gap (default "NO RECORDING")
	GapTimeFormat   string        // Go time layout for gap placeholder {start}/{end} (default "2006-01-02 15:04:05")
	GapTimeZone     string        // "utc" (default) or "local" for gap placeholder times
	NoVideoMessage  string        // caption over audio recorded without video (default "NO VIDEO")
	DTSFromPTS      bool          // video DTS = PTS until the stream reorders frames (default true; see recorder.Recorder.DTSFromPTS)
	RecordPath      string        // segment path pattern (default <RecordDir>/%path/%Y-%m-%d/%H/<time>)
	SegmentDuration time.Duration // min segment length (default 60s)
	PartDuration    time.Duration // fMP4 fragment length (default 1s)
	MaxPartSize     uint64        // max fMP4 part size in bytes (default 50 MiB)
	Retain          time.Duration // delete recordings older than this; 0 = keep forever (default 7d)
	MinFreeBytes    uint64        // purge oldest recordings when free space drops below this; 0 disables (default 1 GiB)
	RTSPAddress     string        // relay listen address (default ":8554")
	Transport       string        // RTSP source transport: auto|tcp|udp (default auto)
	// OS socket buffer sizes for RTSP UDP traffic, in bytes; 0 keeps the OS
	// default. High-bitrate cameras over UDP need a larger receive buffer to
	// avoid packet loss between the recorder's reads (MediaMTX's
	// rtspUDPReadBufferSize); the relay uses the write side to fan RTP out.
	UDPReadBufferSize  int
	UDPWriteBufferSize int
	// Per-camera GOP cache for RTSP readers: replay the camera's current GOP
	// to a new reader so it renders immediately even when the camera ignores
	// RTCP PLI/FIR (e.g. Tapo), and bound the cached raw RTP per camera.
	GOPCache         bool // default true; from [media] gop_cache
	GOPCacheMaxBytes int  // default 8 MiB; from [media] gop_cache_max_bytes
	// RelayAuthorize validates a relay path (<camera-id>/<exp>.<sig>) and
	// returns the camera id used to find the stream. Nil leaves the relay open
	// (tests/integrated trusted setups).
	RelayAuthorize func(path string) (streamPath string, ok bool)
	// RelayAuthFailure, when set, receives each relay request whose path token
	// was rejected (peer IP, empty username, camera id), for the security log
	// fail2ban tails.
	RelayAuthFailure func(ip, user, path string)
}

// DefaultOptions returns the in-memory defaults: MSE, relay and recording
// all on, relay on the default port. It does not resolve filesystem-derived
// fields (RecordDir and the paths under it) — those depend on the data dir
// and are filled in by OptionsFromSection, which every real engine build
// goes through. Cameras with a `source` URL get the live MSE feed and/or
// RTSP relay according to their per-camera mse/relay flags.
func DefaultOptions() Options {
	return Options{
		MSEEnabled:       true,
		RelayEnabled:     true,
		RecordEnabled:    true,
		MaxPartSize:      50 * 1024 * 1024,
		Retain:           7 * 24 * time.Hour,
		MinFreeBytes:     1 << 30, // 1 GiB; force-purge oldest recordings below this
		RTSPAddress:      ":8554",
		Transport:        "auto",
		DTSFromPTS:       true,
		GOPCache:         true,
		GOPCacheMaxBytes: liverelay.DefaultGOPCacheMaxBytes,
	}
}

// OptionsFromSection builds Options from a [media] config.Section, applying
// defaults. A nil sec yields the full defaults (recording on, paths resolved
// from dataDir), so callers can pass a missing [media] section straight
// through. dataDir is the resolved config-bundle dir (config.Config.DataDir),
// used only as the recordings fallback root. server/relay credentials are
// supplied separately by the caller.
func OptionsFromSection(sec config.Section, dataDir string) Options {
	recordDir := resolveRecordDir(sec, dataDir)
	o := DefaultOptions()
	o.MSEEnabled = sec.GetBool("mse", true)
	o.RelayEnabled = sec.GetBool("relay", true)
	o.RecordEnabled = sec.GetBool("record", true)
	o.RecordDir = recordDir
	o.IndexPath = sec.Get("index_path", filepath.Join(recordDir, "index.db"))
	o.CacheDir = sec.Get("cache_dir", filepath.Join(filepath.Dir(recordDir), "cache"))
	o.GapMessage = sec.Get("gap_message", "NO RECORDING")
	o.GapTimeFormat = sec.Get("gap_time_format", "2006-01-02 15:04:05")
	o.GapTimeZone = sec.Get("gap_timezone", "utc")
	o.NoVideoMessage = sec.Get("no_video_message", "NO VIDEO")
	o.DTSFromPTS = sec.GetBool("dts_from_pts", true)
	// Default layout groups by camera then date then hour, so each
	// camera's day is one subtree (`<RecordDir>/<cam>/YYYY-MM-DD/HH/...`).
	// The filename embeds the full timestamp so segments stay uniquely
	// named even across day/hour boundaries. Operators can override the
	// whole pattern in [media].
	o.RecordPath = sec.Get("record_path", filepath.Join(recordDir, "%path", "%Y-%m-%d", "%H", "%Y-%m-%d_%H-%M-%S-%f"))
	o.SegmentDuration = durationOr("segment_duration", sec.Get("segment_duration", ""), 60*time.Second)
	o.PartDuration = durationOr("part_duration", sec.Get("part_duration", ""), time.Second)
	o.MaxPartSize = sizeOr("max_part_size", sec.Get("max_part_size", ""), 50*1024*1024)
	o.Retain = durationOr("retain", sec.Get("retain", ""), 7*24*time.Hour)
	o.MinFreeBytes = sizeOr("min_free_bytes", sec.Get("min_free_bytes", ""), 1<<30)
	o.RTSPAddress = sec.Get("rtsp_address", ":8554")
	o.Transport = sec.Get("transport", "auto")
	o.UDPReadBufferSize = intSizeOr("udp_read_buffer_size", sec.Get("udp_read_buffer_size", ""), 0)
	o.UDPWriteBufferSize = intSizeOr("udp_write_buffer_size", sec.Get("udp_write_buffer_size", ""), 0)
	o.GOPCache = sec.GetBool("gop_cache", true)
	o.GOPCacheMaxBytes = intSizeOr("gop_cache_max_bytes", sec.Get("gop_cache_max_bytes", ""), liverelay.DefaultGOPCacheMaxBytes)
	if o.GOPCacheMaxBytes <= 0 {
		o.GOPCacheMaxBytes = liverelay.DefaultGOPCacheMaxBytes
	}
	return o
}

// resolveRecordDir picks the base directory recordings live under, following
// the same "explicit key wins" precedence as every other [media] option:
//
//  1. an explicit [media] record_dir — the operator's choice always wins.
//  2. the platform default (defaultRecordDir, e.g. /var/lib/eneverre/recordings)
//     when that directory already exists, so an FHS/systemd install keeps
//     writing where it always has.
//  3. <dataDir>/recordings — so a self-contained data dir (--data-dir /
//     ENEVERRE_DATA_DIR, or the ./data bundle) keeps its recordings next to
//     its config and DB when the FHS location isn't present.
//
// dataDir is the resolved config-bundle dir (never empty in practice). If it
// is empty the platform default is returned as a last resort.
func resolveRecordDir(sec config.Section, dataDir string) string {
	if v := sec.Get("record_dir", ""); v != "" {
		return v
	}
	if _, err := os.Stat(defaultRecordDir); err == nil {
		return defaultRecordDir
	}
	if dataDir != "" {
		return filepath.Join(dataDir, "recordings")
	}
	return defaultRecordDir
}

func durationOr(key, s string, def time.Duration) time.Duration {
	if s == "" {
		return def
	}
	// time.ParseDuration has no "d" unit; the docs and example INI
	// promise "10d" works, so accept a trailing "d" as days on top of
	// every other stdlib unit.
	if strings.HasSuffix(s, "d") || strings.HasSuffix(s, "D") {
		head := strings.TrimSpace(s[:len(s)-1])
		if head == "" {
			slog.Warn("media: invalid duration, using default", "key", key, "value", s, "default", def)
			return def
		}
		n, err := strconv.Atoi(head)
		if err != nil {
			slog.Warn("media: invalid duration, using default", "key", key, "value", s, "default", def)
			return def
		}
		return time.Duration(n) * 24 * time.Hour
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		slog.Warn("media: invalid duration, using default", "key", key, "value", s, "default", def)
		return def
	}
	return d
}

// sizeOr parses a byte size ("50M", "1G", or a plain byte count; base 1024),
// falling back to def on missing or invalid input. Mirrors durationOr.
func sizeOr(key, s string, def uint64) uint64 {
	if s == "" {
		return def
	}
	n, err := config.ParseSize(s)
	if err != nil || n <= 0 {
		slog.Warn("media: invalid size, using default", "key", key, "value", s, "default", def)
		return def
	}
	return uint64(n)
}

// intSizeOr parses a byte size into an int for gortsplib's socket-buffer
// fields, where 0 means "keep the OS default". Unlike sizeOr, an explicit 0 is
// valid (it is the documented way to disable the override).
func intSizeOr(key, s string, def int) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	n, err := config.ParseSize(s)
	if err != nil || n < 0 || n > int64(^uint(0)>>1) {
		slog.Warn("media: invalid size, using default", "key", key, "value", s, "default", def)
		return def
	}
	return int(n)
}

// Engine supervises recording, live relay/broadcast and playback for all cameras.
type Engine struct {
	opts     Options
	idx      *index.Index
	relay    *liverelay.Relay
	playback *playback.Handler

	// diskMon watches the recording volume; when free space drops below
	// [media] min_free_bytes it triggers an emergency purge of the oldest
	// segments (see onLowDisk). Nil when recording is off or the operator
	// opts out (min_free_bytes=0).
	diskMon *diskmonitor.Watcher

	// cleaner owns segment deletion. The periodic retention sweep (Start)
	// and the low-disk emergency purge (onLowDisk) both drive it. Nil when
	// recording is off (no index to purge).
	cleaner *retention.Cleaner
	// purgeRunning is set while an emergency PurgeToFree goroutine is in
	// flight, so the watcher's repeated still-low polls don't stack purges.
	purgeRunning atomic.Bool

	mu           sync.RWMutex
	broadcasters map[string]*live.Broadcaster // camera id -> live MSE broadcaster
	recorders    []*recorder.Recorder
	ctrls        map[string]*camCtrl // camera id -> retry-loop pause control
	// initialPaused marks cameras that Start must create already paused. It
	// carries the persisted manual privacy state across the startup window
	// and is cleared once Start has wired every camera, so a later AddCamera
	// starts normally. Guarded by mu.
	initialPaused map[string]bool

	// Async segment indexer. A completed segment's index.Insert carries a WAL
	// fsync and — because it runs inside recorder.OnSegment, which fires from
	// segment.close() under the recorder's mutex — it would stall that camera's
	// RTP demux (live MSE + relay) for the duration of the write, up to the
	// index's busy_timeout under writer contention. Instead OnSegment hands the
	// row to idxCh and a single drainer goroutine performs every insert off the
	// hot path (and serialized, which also eases the single SQLite writer). Both
	// are nil when recording is disabled (no index). See runIndexer / Close.
	idxCh   chan idxItem
	idxDone chan struct{}

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// camCtrl lets the privacy endpoint park a camera's retry loop. While paused the
// recorder is disconnected from the source (so it neither records nor transmits)
// and the loop waits instead of reconnecting; resuming wakes it to reconnect
// with a fresh session.
type camCtrl struct {
	rec      *recorder.Recorder
	health   *healthLog
	mu       sync.Mutex
	paused   bool          // privacy pause
	resumeCh chan struct{} // closed to wake waiters; replaced on each resume
	// cancel stops this camera's retry-loop goroutine independently of the
	// engine-wide shutdown, so RemoveCamera can detach a single camera at
	// runtime. It cancels a context derived from the engine's, so an engine
	// Close() still tears every camera down too.
	cancel context.CancelFunc
	// done is closed when the retry-loop goroutine has exited (and with it the
	// last rec.Start, including its OnSourceLost teardown).
	done chan struct{}
}

func (c *camCtrl) isPaused() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.paused
}

// setPaused updates the privacy pause flag and wakes any waiter when resuming.
// Returns true if the state actually changed.
func (c *camCtrl) setPaused(p bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.paused == p {
		return false
	}
	c.paused = p
	if !p {
		close(c.resumeCh)
		c.resumeCh = make(chan struct{})
	}
	return true
}

// waitWhilePaused blocks until the camera is resumed or the engine shuts down.
func (c *camCtrl) waitWhilePaused(ctx context.Context) {
	for {
		c.mu.Lock()
		if !c.paused {
			c.mu.Unlock()
			return
		}
		ch := c.resumeCh
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-ch:
		}
	}
}

// New opens the index (only when recording is enabled) and initializes the
// RTSP relay (only when the relay is enabled), but does not start recording;
// call Start with the camera list. When the relay is globally disabled the
// listener is never bound, so `[media] relay = false` actually frees :8554.
func New(opts Options) (*Engine, error) {
	var idx *index.Index
	var pb *playback.Handler
	if opts.RecordEnabled {
		// Ensure the recording + cache dirs exist so a fresh install records out
		// of the box: the index open, the per-segment writers, and the gap-fill
		// cache all assume their directories are present.
		for _, dir := range []string{opts.RecordDir, opts.CacheDir} {
			if dir == "" {
				continue
			}
			// Recordings are private: create the roots owner-only. Existing
			// directories keep their mode (we don't silently chmod a path an
			// operator may share), so warn when they are group/world-readable;
			// the systemd unit also sets UMask=0077.
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, fmt.Errorf("create media dir %s: %w", dir, err)
			}
			if fi, err := os.Stat(dir); err == nil {
				if perm := fi.Mode().Perm(); perm&0o077 != 0 {
					slog.Warn("media: directory is readable by other local users",
						"path", dir, "mode", fmt.Sprintf("%04o", perm))
				}
			}
		}
		var err error
		idx, err = index.Open(opts.IndexPath)
		if err != nil {
			return nil, fmt.Errorf("open index: %w", err)
		}
		pb = &playback.Handler{
			Index: idx, CacheDir: opts.CacheDir,
			GapMessage: opts.GapMessage, GapTimeFormat: opts.GapTimeFormat,
			GapTimeZone: opts.GapTimeZone, NoVideoMessage: opts.NoVideoMessage,
		}
	}
	var relay *liverelay.Relay
	if opts.RelayEnabled {
		relay = &liverelay.Relay{
			Address:            opts.RTSPAddress,
			UDPReadBufferSize:  opts.UDPReadBufferSize,
			UDPWriteBufferSize: opts.UDPWriteBufferSize,
			GOPCache:           opts.GOPCache,
			GOPCacheMaxBytes:   opts.GOPCacheMaxBytes,
			Authorize:          opts.RelayAuthorize,
			OnAuthFailure:      opts.RelayAuthFailure,
			Logf:               func(f string, a ...any) { slog.Debug("media/relay: " + fmt.Sprintf(f, a...)) },
		}
		if err := relay.Initialize(); err != nil {
			if idx != nil {
				idx.Close()
			}
			return nil, fmt.Errorf("start rtsp relay: %w", err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	e := &Engine{
		opts:         opts,
		idx:          idx,
		relay:        relay,
		playback:     pb,
		broadcasters: map[string]*live.Broadcaster{},
		ctrls:        map[string]*camCtrl{},
		ctx:          ctx,
		cancel:       cancel,
	}
	if idx != nil {
		// One cleaner drives both the periodic retention sweep (Start) and
		// the low-disk emergency purge (onLowDisk).
		e.cleaner = &retention.Cleaner{
			Index:      idx,
			Retain:     opts.Retain,
			RecordPath: opts.RecordPath,
			Logf:       func(f string, a ...any) { slog.Info("media/retention: " + fmt.Sprintf(f, a...)) },
		}
	}
	if idx != nil && opts.MinFreeBytes > 0 {
		// The disk monitor only runs when recording is enabled (idx is the
		// canary for "we have a record dir to watch"). MinFreeBytes=0 is
		// the operator's opt-out and skips the watcher entirely.
		w := diskmonitor.New(opts.RecordDir, opts.MinFreeBytes)
		w.OnLow = e.onLowDisk
		w.OnStillLow = e.onStillLowDisk
		w.OnRecovered = e.onDiskRecovered
		e.diskMon = w
	}
	if idx != nil {
		// Buffered well beyond the real rate (segments rotate ~once/minute per
		// camera), so the non-blocking enqueue in enqueueIndex effectively never
		// spills to its synchronous fallback in normal operation.
		e.idxCh = make(chan idxItem, 256)
		e.idxDone = make(chan struct{})
		go e.runIndexer()
	}
	if relay != nil {
		// A new RTSP reader (Android) joins mid-GOP; ask the camera for an IDR
		// instead of waiting for its next scheduled keyframe.
		relay.OnReaderPlay = e.requestKeyframe
	}
	return e, nil
}

// requestKeyframe finds the living recorder for a camera id and asks its
// camera for a fresh keyframe. Rate-limited inside Recorder.RequestKeyframe.
func (e *Engine) requestKeyframe(id string) {
	e.mu.Lock()
	var rec *recorder.Recorder
	for _, r := range e.recorders {
		if r.PathName == id {
			rec = r
			break
		}
	}
	e.mu.Unlock()
	if rec != nil {
		rec.RequestKeyframe()
	}
}

// backfillVideo measures the video extent of segments indexed before it was
// recorded, newest first, so playback can fill the spans where a camera sent
// audio without video. It reads only the fragment headers of each file and
// paces itself between batches; a file it cannot read keeps its unknown extent
// (playback then treats the segment as before) and is stepped past.
func (e *Engine) backfillVideo() {
	const batch = 200
	var cursor index.Segment
	measured := 0
	for {
		segs, err := e.idx.VideoUnmeasured(cursor, batch)
		if err != nil {
			slog.Warn("media/video backfill query failed", "err", err)
			return
		}
		if len(segs) == 0 {
			break
		}
		done := make([]index.Segment, 0, len(segs))
		for _, s := range segs {
			if e.ctx.Err() != nil {
				return
			}
			cursor = s
			_, video, err := recovery.Measure(s.Fpath)
			if err != nil {
				slog.Debug("media/video backfill: skip", "file", s.Fpath, "err", err)
				continue
			}
			s.Video = video
			done = append(done, s)
		}
		if err := e.idx.SetVideo(done); err != nil {
			slog.Warn("media/video backfill update failed", "err", err)
			return
		}
		measured += len(done)
		select {
		case <-e.ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	if measured > 0 {
		slog.Info("media: measured the video extent of older segments", "count", measured)
	}
}

// runIndexer drains idxCh, performing every segment index.Insert on this single
// goroutine so the write never blocks a recorder's RTP demux. Exits when idxCh
// is closed (during Close, after all recorders have finalized), then signals
// idxDone so Close can safely close the index.
func (e *Engine) runIndexer() {
	defer close(e.idxDone)
	for it := range e.idxCh {
		if it.flushed != nil { // barrier: everything queued before it is inserted
			close(it.flushed)
			continue
		}
		seg := it.seg
		if err := insertWithRetry(e.idx, seg); err != nil {
			slog.Error("media/index insert failed; segment stays on disk unindexed until the next startup recovery",
				"camera", seg.Path, "seg", seg.SegmentNumber, "path", seg.Fpath, "err", err)
			continue
		}
		slog.Debug("media/segment indexed", "camera", seg.Path, "seg", seg.SegmentNumber, "dur_s", seg.Duration, "path", seg.Fpath)
	}
}

// indexRetryDelays spaces the retries of a failed segment insert. A failure is
// almost always SQLITE_BUSY outlasting busy_timeout during a long retention or
// emergency purge; a row that is simply dropped leaves a file retention never
// deletes (it only removes indexed segments) and playback never shows. The
// total wait is bounded so shutdown (which drains this queue) stays prompt.
var indexRetryDelays = []time.Duration{500 * time.Millisecond, 2 * time.Second, 5 * time.Second}

func insertWithRetry(idx *index.Index, seg index.Segment) error {
	err := idx.Insert(seg)
	for _, d := range indexRetryDelays {
		if err == nil {
			return nil
		}
		slog.Warn("media/index insert failed, retrying", "camera", seg.Path, "seg", seg.SegmentNumber, "in", d, "err", err)
		time.Sleep(d)
		err = idx.Insert(seg)
	}
	return err
}

// idxItem is one entry of the async index queue: a segment to insert, or (with
// flushed set) a barrier closed once every earlier entry has been processed.
type idxItem struct {
	seg     index.Segment
	flushed chan struct{}
}

// flushIndex blocks until every segment queued so far has been inserted (or
// ctx ends). Used before purging a camera, so a segment finalized during its
// removal can't be indexed after its files were deleted.
func (e *Engine) flushIndex(ctx context.Context) {
	if e.idxCh == nil {
		return
	}
	done := make(chan struct{})
	select {
	case e.idxCh <- idxItem{flushed: done}:
	case <-ctx.Done():
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// enqueueIndex hands a completed segment to the async indexer. The send is
// non-blocking: if the buffer is full (the DB writer has fallen far behind) it
// falls back to a synchronous insert rather than dropping the row, so a segment
// on disk is never left unqueryable. The fallback reintroduces the old
// under-lock stall only in that pathological case.
func (e *Engine) enqueueIndex(seg index.Segment) {
	select {
	case e.idxCh <- idxItem{seg: seg}:
	default:
		if err := e.idx.Insert(seg); err != nil {
			slog.Error("media/index insert failed (sync fallback)", "camera", seg.Path, "seg", seg.SegmentNumber, "err", err)
		}
	}
}

// SetInitialPaused marks cameras that the next Start must create already
// paused. Call it before Start with the persisted privacy state: a camera that
// was paused when the server stopped then never connects during the startup
// heartbeat window. Start clears the set once every camera has been wired, so
// a camera added later (create/update) starts normally.
func (e *Engine) SetInitialPaused(states map[string]bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.initialPaused = nil
	for id, on := range states {
		if !on {
			continue
		}
		if e.initialPaused == nil {
			e.initialPaused = make(map[string]bool, len(states))
		}
		e.initialPaused[id] = true
	}
}

// Start begins serving every camera that has a Source URL and at least one of
// MSE, relay, or recording enabled. Each camera runs in its own goroutine
// (retry loop); Start returns immediately. MSE, relay, and recording are gated
// independently: a camera can have any subset on (e.g. MSE-only, relay-only, or
// record-only). The recorder always connects to the source when any of the
// three is on — the RTP it demuxes feeds all three sinks.
func (e *Engine) Start(cams []camera.Camera) {
	engaged, mseCount, relayCount, recording := 0, 0, 0, 0
	for _, cam := range cams {
		f, ok := e.AddCamera(cam)
		if !ok {
			continue
		}
		engaged++
		if f.MSE {
			mseCount++
		}
		if f.Relay {
			relayCount++
		}
		if f.Record {
			recording++
		}
	}
	// The initial-pause set only applies to the cameras just wired; a later
	// AddCamera must not inherit a stale privacy flag from startup.
	e.mu.Lock()
	e.initialPaused = nil
	e.mu.Unlock()

	if e.opts.Retain > 0 && e.cleaner != nil {
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			e.cleaner.Run(e.ctx)
		}()
		slog.Info("media: retention enabled", "older_than", e.opts.Retain)
	}
	if e.diskMon != nil {
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			e.diskMon.Run(e.ctx)
		}()
		slog.Info("media: low-disk watcher enabled", "min_free_bytes", e.opts.MinFreeBytes, "record_dir", e.opts.RecordDir)
	}
	if e.idx != nil {
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			e.backfillVideo()
		}()
	}
	mode := "live-only"
	if e.opts.RecordEnabled {
		mode = "recording"
	}
	rtspAddr := "disabled"
	if e.relay != nil {
		rtspAddr = e.opts.RTSPAddress
	}
	slog.Info("media engine started",
		"mode", mode,
		"cameras", engaged,
		"mse", mseCount,
		"relay", relayCount,
		"recording", recording,
		"rtsp", rtspAddr)
	if e.opts.RecordEnabled {
		slog.Info("media recording paths", "record_dir", e.opts.RecordDir, "cache_dir", e.opts.CacheDir)
	}
}

// onLowDisk is the diskmonitor's OnLow callback: the recording volume just
// dropped below [media] min_free_bytes. Rather than pause recording, we force
// a purge of the oldest segments — ignoring the retain window — until free
// space climbs back above the high-water mark (2x min_free_bytes) or there's
// nothing left to delete. Recording keeps running throughout; the oldest
// footage is sacrificed to make room for the newest.
//
// The purge runs in its own goroutine so the watcher's poll loop stays
// responsive. OnLow fires once per low episode; onStillLowDisk re-arms the
// purge on later polls that are still below the low-water mark, and
// purgeRunning keeps at most one purge goroutine in flight.
func (e *Engine) onLowDisk(free uint64) {
	slog.Warn("media: disk space low, purging oldest segments",
		"free_bytes", free,
		"min_free_bytes", e.opts.MinFreeBytes,
		"record_dir", e.opts.RecordDir)
	e.startEmergencyPurge()
}

// onStillLowDisk is the diskmonitor's OnStillLow callback: a poll in the same
// low episode still finds free space below min_free_bytes, so the previous
// purge ended without recovering it (an index error, or recording refilling
// the volume). Try again unless one is still running.
func (e *Engine) onStillLowDisk(free uint64) {
	if e.purgeRunning.Load() {
		return
	}
	slog.Warn("media: disk space still low, purging oldest segments again",
		"free_bytes", free,
		"min_free_bytes", e.opts.MinFreeBytes)
	e.startEmergencyPurge()
}

// startEmergencyPurge launches PurgeToFree unless one is already in flight.
func (e *Engine) startEmergencyPurge() {
	if !e.purgeRunning.CompareAndSwap(false, true) {
		return
	}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer e.purgeRunning.Store(false)
		high := 2 * e.opts.MinFreeBytes
		e.cleaner.PurgeToFree(e.ctx, e.opts.RecordDir, high, diskfree.Available)
	}()
}

// onDiskRecovered is the diskmonitor's OnRecovered callback: free space climbed
// back above the high-water mark. Informational only — recording was never
// paused, so there is nothing to resume.
func (e *Engine) onDiskRecovered(free uint64) {
	slog.Info("media: disk space recovered", "free_bytes", free)
}

// LowDiskState reports the disk monitor's current state. Returns the zero
// DiskState when the monitor is disabled (recording off or min_free_bytes=0).
// Exposed for /api/status so the web UI can flag a low-disk alert.
func (e *Engine) LowDiskState() DiskState {
	if e.diskMon == nil {
		return DiskState{}
	}
	return DiskState{
		Enabled:   true,
		MinFree:   e.diskMon.LowWaterBytes(),
		FreeBytes: e.diskMon.LastFree(),
		Low:       e.diskMon.Paused(),
		LowSince:  e.diskMon.PausedSince(),
		RecordDir: e.opts.RecordDir,
	}
}

// DiskState is the operational snapshot of the low-disk watcher. Zero-value
// when the watcher is disabled (recording off or min_free_bytes=0). Free is
// the most recent sample; Low flips when the sample crossed below MinFree.
type DiskState struct {
	Enabled   bool      // true when the watcher is running
	MinFree   uint64    // configured low-water mark in bytes
	FreeBytes uint64    // most recent free-bytes sample
	Low       bool      // currently below MinFree
	LowSince  time.Time // when Low flipped to true; zero when not Low
	RecordDir string    // watched directory
}

// AddCamera engages a camera in the running engine, exactly as Start does at
// boot: it resolves the camera's sinks against the global toggles, and when at
// least one is on it starts the recorder retry loop wired to the enabled sinks
// (MSE broadcaster, RTSP relay, on-disk recording). It returns the resolved
// features and true when the camera was engaged; false when the camera has no
// Source, all sinks resolve off, or a camera with the same id is already
// supervised. Safe to call at runtime — the camera-create endpoint uses it to
// bring a freshly added camera online without a restart.
func (e *Engine) AddCamera(cam camera.Camera) (camera.Features, bool) {
	f := cam.ResolveFeatures(e.opts.MSEEnabled, e.opts.RelayEnabled, e.opts.RecordEnabled)
	// A disabled (Enabled=false) camera is deliberately never engaged: no
	// recorder retry loop (so no continuous reconnects), no live MSE
	// broadcaster, no RTSP relay source and no recording. Its already-recorded
	// segments stay in the index and remain playable; re-enabling it via an
	// update brings the pipeline back.
	if !cam.Enabled {
		return f, false
	}
	// Engage the camera if any sink is on. Recording counts on its own so a
	// record-only camera (MSE + relay off) still connects and writes to disk.
	if cam.Source == "" || (!f.MSE && !f.Relay && !f.Record) {
		return f, false
	}
	// Reject a duplicate id (already supervised). Creation is admin-gated and
	// effectively serialized, so the check-then-start window is not a concern.
	e.mu.RLock()
	_, exists := e.ctrls[cam.ID]
	e.mu.RUnlock()
	if exists {
		return f, false
	}
	if f.Record && e.idx != nil {
		e.recoverCamera(cam.ID)
	}
	e.startCamera(cam, f.MSE, f.Relay, f.Record)
	return f, true
}

// recoverCamera re-indexes segments left on disk without an index row, before
// the camera's recorder starts writing. It picks the cheap or the thorough path
// by whether the camera already has index rows:
//
//   - rows present → a hard crash may have orphaned the newest segment(s). Run
//     the cheap forward scan synchronously (bounded to a few directories at the
//     tail; see recovery.Recover).
//   - no rows → either a fresh install (footage absent → instant no-op) or a
//     lost/corrupt index (footage on disk, no rows). Rebuild the whole subtree
//     in the background so recording starts immediately; the walk is idempotent
//     and safe alongside the live recorder.
func (e *Engine) recoverCamera(id string) {
	logf := func(fm string, a ...any) { slog.Debug("media/recovery[" + id + "]: " + fmt.Sprintf(fm, a...)) }
	indexed, err := e.idx.HasRecordings(id)
	if err != nil {
		slog.Warn("media/recovery index lookup failed", "camera", id, "err", err)
		return
	}
	if indexed {
		n, dur, rerr := recovery.Recover(e.idx, e.opts.RecordPath, id, e.opts.SegmentDuration, logf)
		switch {
		case rerr != nil:
			slog.Warn("media/recovery failed", "camera", id, "err", rerr)
		case n > 0:
			slog.Info("media/recovery recovered orphaned segments", "camera", id, "count", n, "total_s", dur.Seconds())
		}
		return
	}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		n, dur, rerr := recovery.Reindex(e.ctx, e.idx, e.opts.RecordPath, id, logf)
		switch {
		case rerr != nil:
			slog.Warn("media/reindex failed", "camera", id, "err", rerr)
		case n > 0:
			slog.Info("media/reindex rebuilt index from disk", "camera", id, "count", n, "total_s", dur.Seconds())
		}
	}()
}

// ReindexAll rebuilds the index for every recording camera with a full disk
// walk, synchronously. Unlike the automatic startup recovery, it does not skip
// cameras that already have index rows — so it also repairs PARTIAL index
// corruption. Intended for the --reindex operator flag; run before Start so the
// subsequent per-camera recovery sees a populated index and takes its cheap path.
func (e *Engine) ReindexAll(cams []camera.Camera) {
	if e.idx == nil {
		return
	}
	for _, cam := range cams {
		f := cam.ResolveFeatures(e.opts.MSEEnabled, e.opts.RelayEnabled, e.opts.RecordEnabled)
		if cam.Source == "" || !f.Record {
			continue
		}
		logf := func(fm string, a ...any) { slog.Debug("media/reindex[" + cam.ID + "]: " + fmt.Sprintf(fm, a...)) }
		n, dur, err := recovery.Reindex(e.ctx, e.idx, e.opts.RecordPath, cam.ID, logf)
		switch {
		case err != nil:
			slog.Warn("media/reindex failed", "camera", cam.ID, "err", err)
		default:
			slog.Info("media/reindex complete", "camera", cam.ID, "recovered", n, "total_s", dur.Seconds())
		}
	}
}

// RemoveCamera stops and detaches a camera from the running engine: it cancels
// the retry loop, closes the recorder (finalizing and indexing the in-progress
// segment), tears down the live MSE broadcast and RTSP relay source, and drops
// the camera's engine state. Returns false when the camera is not supervised.
// Recorded segments already on disk are left untouched (retention prunes them).
// removeWaitTimeout bounds how long RemoveCamera waits for a camera's loop.
const removeWaitTimeout = 10 * time.Second

func (e *Engine) RemoveCamera(id string) bool {
	e.mu.Lock()
	ctrl := e.ctrls[id]
	if ctrl == nil {
		e.mu.Unlock()
		return false
	}
	lb := e.broadcasters[id]
	delete(e.ctrls, id)
	delete(e.broadcasters, id)
	for i, r := range e.recorders {
		if r == ctrl.rec {
			e.recorders = append(e.recorders[:i], e.recorders[i+1:]...)
			break
		}
	}
	e.mu.Unlock()

	ctrl.cancel()    // stop the retry loop
	ctrl.rec.Close() // unblock rec.Start and finalize the current segment (no more Submit after this)
	// Wait for the loop to actually exit. Its last rec.Start runs the
	// OnSourceLost hook (relay.ClearSource) on the way out; an update does
	// RemoveCamera+AddCamera back to back, so without this the old session's
	// late ClearSource could land after the new pipeline published its source
	// and leave the relay down until the next reconnect. Close unblocks every
	// RTSP step, so this is quick; the bound only guards against a wedge.
	select {
	case <-ctrl.done:
	case <-time.After(removeWaitTimeout):
		slog.Warn("media: camera pipeline slow to stop; continuing removal", "camera", id)
	}
	if e.relay != nil {
		e.relay.ClearSource(id)
	}
	if lb != nil {
		lb.Stop()  // drop viewers, clear stream state
		lb.Close() // stop the marshaler goroutine (rec is stopped, so no more Submit)
	}
	return true
}

func (e *Engine) startCamera(cam camera.Camera, mseOn, relayOn, record bool) {
	id := cam.ID

	var lb *live.Broadcaster
	if mseOn {
		lb = &live.Broadcaster{Logf: func(f string, a ...any) { slog.Debug("media/live[" + id + "]: " + fmt.Sprintf(f, a...)) }}
		lb.Initialize()
		e.mu.Lock()
		e.broadcasters[id] = lb
		e.mu.Unlock()
	}

	// Per-camera transport override (INI `transport`) falls back to the global
	// [media] transport when unset.
	transport := cam.Transport
	if transport == "" {
		transport = e.opts.Transport
	}
	slog.Info("media/recorder starting", "camera", id, "transport", transport, "per_camera", cam.Transport != "", "mse", mseOn, "relay", relayOn, "record", record)

	rec := &recorder.Recorder{
		URL:                cam.Source,
		Transport:          transport,
		UDPReadBufferSize:  e.opts.UDPReadBufferSize,
		UDPWriteBufferSize: e.opts.UDPWriteBufferSize,
		DTSFromPTS:         e.opts.DTSFromPTS,
		PathName:           id,
		PathFormat:         e.opts.RecordPath,
		SegmentDuration:    e.opts.SegmentDuration,
		Record:             record,
		PartDuration:       e.opts.PartDuration,
		MaxPartSize:        e.opts.MaxPartSize,
		Logf:               func(f string, a ...any) { slog.Debug("media/recorder[" + id + "]: " + fmt.Sprintf(f, a...)) },
		Warnf:              func(f string, a ...any) { slog.Warn("media/recorder[" + id + "]: " + fmt.Sprintf(f, a...)) },
		OnSegment: func(s recorder.SegmentInfo) {
			// Hand off to the async indexer so the WAL fsync never runs under the
			// recorder mutex (this fires from segment.close() while r.mu is held).
			e.enqueueIndex(index.Segment{
				Fpath:         s.Path,
				Path:          id,
				Start:         s.Start,
				Duration:      s.Duration.Seconds(),
				SegmentNumber: s.SegmentNumber,
				StreamID:      s.StreamID,
				Video: &index.VideoExtent{
					Start:    s.VideoStart.Seconds(),
					Duration: s.VideoDuration.Seconds(),
				},
			})
		},
	}

	if relayOn {
		rec.OnSource = func(desc *description.Session) error { return e.relay.SetSource(id, desc) }
		rec.OnRTP = func(m *description.Media, pkt *rtp.Packet) { e.relay.WritePacketRTP(id, m, pkt) }
	}

	if mseOn && lb != nil {
		lb.OnNeedKeyframe = rec.RequestKeyframe
		rec.OnLiveTracks = func(its []*fmp4.InitTrack) error {
			if err := lb.SetTracks(its); err != nil {
				slog.Warn("media/live web disabled", "camera", id, "err", err)
			}
			return nil // a broadcaster issue must never stop recording
		}
		rec.OnLiveSample = func(trackID int, s *fmp4.Sample, dts int64) { lb.Submit(trackID, s, dts) }
	}

	rec.OnSourceLost = func() {
		if relayOn {
			e.relay.ClearSource(id)
		}
		if lb != nil {
			lb.Stop()
		}
	}

	// A per-camera context derived from the engine's lets RemoveCamera stop just
	// this camera's loop; an engine Close() cancels the parent and so tears every
	// camera down too.
	camCtx, camCancel := context.WithCancel(e.ctx)
	health := newHealthLog(time.Now())
	// videoUp is set by the session's first frame and read once Start returned.
	var videoUp atomic.Bool
	rec.OnVideo = func() {
		videoUp.Store(true)
		health.up(time.Now())
	}
	ctrl := &camCtrl{rec: rec, health: health, resumeCh: make(chan struct{}), cancel: camCancel, done: make(chan struct{})}

	// Abort a connect in flight when privacy or removal landed after the
	// loop's pause check: rec.Close() at that point may have had no client to
	// close, so without this the session would go live (and record/transmit
	// with privacy on) until the source dropped on its own.
	rec.ShouldStop = func() bool { return ctrl.isPaused() || camCtx.Err() != nil }

	e.mu.Lock()
	if e.initialPaused[id] {
		// Born paused: the retry loop parks before its first connect, so a
		// camera that was in privacy never records or transmits while the
		// startup heartbeat is still in flight.
		ctrl.setPaused(true)
	}
	e.recorders = append(e.recorders, rec)
	e.ctrls[id] = ctrl
	e.mu.Unlock()

	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer close(ctrl.done)
		for {
			// Park here while the camera is in privacy: the loop must not
			// reconnect until privacy is turned off (SetPrivacy resumes it).
			if ctrl.isPaused() {
				health.up(time.Now()) // a pause is not an outage
			}
			ctrl.waitWhilePaused(camCtx)
			if camCtx.Err() != nil {
				return
			}
			// rec.Start blocks until the stream ends; gortsplib's read timeout
			// (10s) turns a silent stall on a flaky/far camera into an error, so
			// this loop reconnects instead of hanging forever.
			backoff := time.Second
			videoUp.Store(false)
			err := rec.Start()
			// If privacy paused us, rec.Close() unblocked Start; skip the
			// reconnect log/backoff and loop straight back to park.
			if ctrl.isPaused() {
				slog.Info("media/recorder paused (privacy)", "camera", id)
				continue
			}
			if camCtx.Err() == nil {
				start := time.Now()
				if videoUp.Load() {
					start = rec.LastVideo() // a stall is only noticed later
				}
				health.down(start, dropCause(err))
			}
			if err != nil {
				if errors.Is(err, recorder.ErrNoSupportedVideo) {
					// Permanent until the camera's codec changes (e.g. an H265-only
					// camera): report it prominently and retry slowly instead of
					// spamming a reconnect every second.
					slog.Warn("media/recorder: camera codec not supported (recording/live disabled for it)", "camera", id, "err", err)
					backoff = 30 * time.Second
				} else {
					slog.Warn("media/recorder stopped, reconnecting", "camera", id, "err", err)
				}
			} else {
				slog.Info("media/recorder source ended, reconnecting", "camera", id)
			}
			select {
			case <-camCtx.Done():
				return
			case <-time.After(backoff):
			}
		}
	}()
}

// SetPrivacy pauses or resumes a camera's media pipeline at runtime. Pausing
// (on=true) disconnects the recorder from the source: recording stops and the
// OnSourceLost hook tears down the live MSE broadcast and RTSP relay, so the
// camera neither records nor transmits until resumed. Resuming reconnects with a
// fresh session. Returns false when the camera isn't supervised by the engine
// (e.g. `privacy = false`, or no Source / all sinks off). Idempotent.
func (e *Engine) SetPrivacy(camID string, on bool) bool {
	e.mu.RLock()
	ctrl := e.ctrls[camID]
	e.mu.RUnlock()
	if ctrl == nil {
		return false
	}
	if ctrl.setPaused(on) && on {
		// Disconnect now; the loop then parks at waitWhilePaused. Closing
		// finalizes and indexes the in-progress segment (recorder.Close),
		// so nothing recorded so far is lost.
		ctrl.rec.Close()
	}
	return true
}

// Broadcaster returns the live MSE broadcaster for a camera id, or nil.
func (e *Engine) Broadcaster(id string) *live.Broadcaster {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.broadcasters[id]
}

// Playback returns the HTTP playback handler backed by the shared index.
func (e *Engine) Playback() *playback.Handler { return e.playback }

// PurgeCameraRecordings deletes, in the background, every recording of a camera
// that was just removed (RemoveCamera first): indexed segments and the
// unindexed files a crash may have left in its directory. Deleting a camera
// means deleting its footage — disabling it is the way to keep it. Segments
// recorded after this call (a camera re-created with the same id) are spared.
// No-op when recording is off (no index). Tracked by the engine's WaitGroup,
// so Close waits for it.
func (e *Engine) PurgeCameraRecordings(id string) {
	if e.cleaner == nil {
		return
	}
	cutoff := time.Now()
	root := recovery.CameraRoot(e.opts.RecordPath, id)
	belongs := recstore.CameraMatcher(recstore.PathAddExtension(e.opts.RecordPath), id)
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		// The segment finalized during RemoveCamera is still in the async
		// index queue; let it land so this purge sees (and deletes) it.
		e.flushIndex(e.ctx)
		n, err := e.cleaner.PurgeCamera(e.ctx, id, cutoff, root, belongs)
		if err != nil {
			slog.Warn("media: purge of deleted camera's recordings incomplete", "camera", id, "removed", n, "err", err)
			return
		}
		slog.Info("media: deleted camera's recordings purged", "camera", id, "files", n)
	}()
}

// Index returns the shared segment index (for metadata queries).
func (e *Engine) Index() *index.Index { return e.idx }

// HasRecordings reports whether the camera currently has any recorded segment
// in the index. It returns false when recording is disabled (no index) or on a
// query error — callers use it only to decide whether to advertise the playback
// capability, so a transient failure degrades to "no playback" rather than
// failing the request.
func (e *Engine) HasRecordings(camID string) bool {
	if e.idx == nil {
		return false
	}
	ok, err := e.idx.HasRecordings(camID)
	if err != nil {
		slog.Warn("media: has-recordings check failed", "camera", camID, "err", err)
		return false
	}
	return ok
}

// RecordingEnabled reports whether the engine is writing segments to disk
// (i.e. [media] record = true). Playback endpoints use this to short-circuit
// to 404 instead of crashing on a nil index/playback.
func (e *Engine) RecordingEnabled() bool { return e.opts.RecordEnabled }

// GlobalToggles reports the engine's global [media] on/off switches. The API
// combines them with each camera's per-camera flags via camera.ResolveFeatures
// to advertise only the feeds the engine actually serves.
func (e *Engine) GlobalToggles() (mse, relay, record bool) {
	return e.opts.MSEEnabled, e.opts.RelayEnabled, e.opts.RecordEnabled
}

// RecordDir returns the base directory recordings are written under, or "" when
// recording is disabled. Used by the admin status endpoint to report disk usage.
func (e *Engine) RecordDir() string {
	if !e.opts.RecordEnabled {
		return ""
	}
	return e.opts.RecordDir
}

// Retain returns the configured retention window ([media] retain): recordings
// older than this are pruned, and motion events are pruned on the same window so
// the events table never outlives the footage its rows reference. 0 = keep
// forever.
func (e *Engine) Retain() time.Duration { return e.opts.Retain }

// CameraStatus is a snapshot of a single camera's media state, collected by
// Status() from the engine's internal state at a point in time. The engine's
// retry loop means a camera may briefly report disconnected between reconnect
// attempts; check over multiple scrapes for a stable view.
type CameraStatus struct {
	ID        string
	Connected bool // RTSP stream is connected and receiving video packets
	AudioOnly bool // connected and receiving audio, but no video (still recorded)
	Paused    bool // privacy-paused (recording + transmission stopped)
	MSEActive bool // live MSE broadcaster has an active source
	Recording bool // the engine is writing segments to disk for this camera
	Health    CameraHealth
	Stream    *recorder.StreamInfo // what the camera sends; nil until its first frame
}

// Status returns a snapshot of every camera supervised by the engine. The
// caller receives a consistent view taken under the engine's read lock.
func (e *Engine) Status() []CameraStatus {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]CameraStatus, 0, len(e.ctrls))
	for id, ctrl := range e.ctrls {
		s := CameraStatus{
			ID:        id,
			Paused:    ctrl.isPaused(),
			Connected: false,
			MSEActive: false,
		}
		if lb, ok := e.broadcasters[id]; ok {
			s.MSEActive = lb.IsRunning()
		}
		if ctrl.health != nil {
			s.Health = ctrl.health.snapshot(time.Now())
		}
		if ctrl.rec != nil {
			s.Stream = ctrl.rec.Stream()
			s.Connected = ctrl.rec.IsConnected()
			s.AudioOnly = ctrl.rec.IsAudioOnly()
			s.Recording = ctrl.rec.Record && (s.Connected || s.AudioOnly)
		}
		out = append(out, s)
	}
	return out
}

// Close stops all recorders, the relay, the retention loop, and the index.
func (e *Engine) Close() {
	e.cancel()
	e.mu.RLock()
	recs := append([]*recorder.Recorder(nil), e.recorders...)
	bcs := make([]*live.Broadcaster, 0, len(e.broadcasters))
	for _, lb := range e.broadcasters {
		bcs = append(bcs, lb)
	}
	e.mu.RUnlock()
	for _, r := range recs {
		r.Close()
	}
	e.wg.Wait()
	// Recorders are stopped (no more Submit), so stop the live marshaler goroutines.
	for _, lb := range bcs {
		lb.Close()
	}
	// Recorders have finalized (and enqueued) their last segments; drain the
	// async indexer before closing the index so no pending insert is lost.
	if e.idxCh != nil {
		close(e.idxCh)
		<-e.idxDone
	}
	if e.relay != nil {
		e.relay.Close()
	}
	if e.idx != nil {
		e.idx.Close()
	}
}
