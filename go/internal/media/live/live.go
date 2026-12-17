// Package live broadcasts the camera's live stream to web browsers as a
// continuous fragmented-MP4 byte stream (init + parts) over chunked HTTP, to be
// fed into a MediaSource SourceBuffer. Latency is ~1-2s.
//
// It muxes in memory from the recorder's samples (no disk, no re-encode). The
// video track (H264 or H265/HEVC) is included with its codec string; AAC audio
// (native or transcoded by the recorder from G.711/G.722) is included too.
// Legacy LPCM recordings/tracks are dropped from the live stream (browsers
// can't decode them) — recording and the RTSP relay still carry them.
//
// H265 is advertised with its hvc1 codec string and the client decides
// playability via MediaSource.isTypeSupported (Safari yes; Firefox/Chrome only
// with a system/hardware HEVC decoder) — the same mechanism the recordings
// timeline (hls.js) uses. This is not "HLS live": in every browser except Safari,
// HLS is played by hls.js, which itself feeds MSE, so it is the same decode path
// as this broadcaster and would add no HEVC capability MSE doesn't already have.
// A client that can't decode H265 shows a clear message and uses the RTSP relay.
package live

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4/seekablebuffer"
	mcodecs "github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
)

const (
	partDuration  = 300 * time.Millisecond // target fMP4 part length (latency knob)
	subChanBuffer = 128                    // parts queued per client before it is cut off as a slow viewer
	submitBuffer  = 256                    // samples queued for the marshaler before dropping
)

// liveSample is one finalized sample handed from the recorder to the async
// marshaler goroutine.
type liveSample struct {
	trackID int
	s       *fmp4.Sample
	dts     int64
}

// Broadcaster muxes live parts and fans them out to HTTP subscribers.
type Broadcaster struct {
	Logf func(string, ...any)
	// OnNeedKeyframe, when set, asks the source camera for a fresh IDR. Called
	// when a new viewer joins without a usable buffered GOP and when the GOP
	// buffer overflows waiting for a keyframe. Must be safe for concurrent use.
	OnNeedKeyframe func()

	// Async marshal path. The recorder hands finalized samples to submitCh (a
	// non-blocking send from under its RTP mutex); a single run() goroutine drains
	// it and does all the fMP4 part marshalling/copying/fan-out OFF that mutex, so
	// serializing video for the browser never stalls RTP ingest or recording. Live
	// is best-effort — a full channel drops rather than blocks. quit stops run();
	// closeOnce makes Close idempotent; warnSubmitOnce logs the first drop.
	submitCh       chan liveSample
	quit           chan struct{}
	closeOnce      sync.Once
	warnSubmitOnce sync.Once

	mu         sync.Mutex
	running    bool
	warnedDrop bool              // logged the "audio dropped from live" notice once
	tracks     []*fmp4.InitTrack // MSE-compatible subset, in stable order
	timeScale  map[int]uint32    // trackID -> timescale (included tracks only)
	videoID    int
	initBytes  []byte
	mime       string
	// unsupportedVideo names the camera's video codec when it was offered but
	// cannot be MSE-broadcast (currently only H265). Empty when live is available
	// or when the camera is simply not connected yet. HandleInfo surfaces it so
	// the web UI shows a clear "can't play this codec in the browser" message
	// rather than an endless reconnect spinner.
	unsupportedVideo string
	gop              [][]byte // parts since (and including) the last keyframe part
	gopBytes         int      // total size of gop
	// gopDropped is set when gop outgrew maxGOPBytes: it stays empty (new
	// viewers get the init and wait) until the next keyframe part.
	gopDropped bool
	subs       map[*subscriber]struct{}

	// current part accumulation
	seq     uint32
	samples map[int][]*fmp4.Sample
	baseDTS map[int]int64
	// dtsShift moves the whole stream (every track, same wall-clock amount)
	// so no part's BaseTime is negative: tfdt is unsigned, and a camera with
	// B-frames starts its DTS below zero, which uint64() wraps to ~2^64 and
	// MSE rejects. Chosen from the first sample after SetTracks.
	dtsShift     int64  // in dtsShiftTS ticks (exact for the track that set it)
	dtsShiftTS   uint32 // timescale dtsShift is expressed in
	haveDTSShift bool
	curVideoDur  time.Duration
	partKeyframe bool
	havePartVid  bool
}

type subscriber struct {
	ch chan []byte
}

// Initialize prepares the broadcaster and starts its marshaler goroutine. Call
// once per broadcaster; Close stops the goroutine when the camera is removed.
func (b *Broadcaster) Initialize() {
	if b.Logf == nil {
		b.Logf = func(string, ...any) {}
	}
	b.subs = map[*subscriber]struct{}{}
	b.submitCh = make(chan liveSample, submitBuffer)
	b.quit = make(chan struct{})
	b.resetPart()
	go b.run()
}

// run is the marshaler goroutine: it drains submitCh and performs the fMP4 part
// assembly/marshal/fan-out (all of WriteSample's work) off the recorder's RTP
// mutex, until Close.
func (b *Broadcaster) run() {
	for {
		select {
		case <-b.quit:
			return
		case m := <-b.submitCh:
			b.writeSample(m.trackID, m.s, m.dts)
		}
	}
}

// Submit hands one finalized sample to the marshaler. It is called from the
// recorder under its RTP mutex, so it must not block: the send is non-blocking
// and drops the sample when the marshaler has fallen behind (live is
// best-effort — the fan-out already drops for slow clients). Dropping is only
// reachable under sustained CPU overload; recording is unaffected (the recorder
// has already written the sample to its segment before calling this).
func (b *Broadcaster) Submit(trackID int, s *fmp4.Sample, dts int64) {
	select {
	case b.submitCh <- liveSample{trackID: trackID, s: s, dts: dts}:
	default:
		b.warnSubmitOnce.Do(func() {
			b.Logf("live: marshaler behind, dropping samples (browser stream may stutter; recording unaffected)")
		})
	}
}

// Close stops the marshaler goroutine. Idempotent. Called when the camera is
// removed from the engine. Submit after Close is safe (it targets a buffered
// channel that is never closed, so it never panics — the samples are just never
// drained).
func (b *Broadcaster) Close() {
	b.closeOnce.Do(func() { close(b.quit) })
}

// SetTracks (re)initializes the live stream from the source tracks. Called by the
// recorder on connect. Any current subscribers are dropped so they reconnect
// with the new init.
func (b *Broadcaster) SetTracks(all []*fmp4.InitTrack) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	var incl []*fmp4.InitTrack
	var dropped []string
	b.timeScale = map[int]uint32{}
	b.dtsShift, b.dtsShiftTS, b.haveDTSShift = 0, 0, false // new session: re-derive from its first sample
	b.videoID = 0
	b.unsupportedVideo = ""
	codecs := ""
	unsupportedVideo := ""

	for _, t := range all {
		switch c := t.Codec.(type) {
		case *mcodecs.H264:
			incl = append(incl, t)
			b.timeScale[t.ID] = t.TimeScale
			if b.videoID == 0 {
				b.videoID = t.ID
			}
			codecs = appendCodec(codecs, avcCodec(c.SPS))
		case *mcodecs.MPEG4Audio:
			incl = append(incl, t)
			b.timeScale[t.ID] = t.TimeScale
			codecs = appendCodec(codecs, "mp4a.40.2")
		case *mcodecs.H265:
			// H265/HEVC: browser MSE support varies (Safari yes; Firefox/Chrome
			// only with a system/hardware HEVC decoder). We advertise it with the
			// proper hvc1 codec string and let each client's
			// MediaSource.isTypeSupported decide — the same mechanism the
			// recordings timeline (hls.js) already relies on. Clients that can't
			// decode it show a clear message and fall back to the RTSP relay.
			cs := hvcCodec(c.SPS)
			if cs == "" {
				// SPS unparseable → no codec string → can't broadcast it. Record
				// the reason so HandleInfo can still explain the codec.
				if unsupportedVideo == "" {
					unsupportedVideo = "H265"
				}
				dropped = append(dropped, fmt.Sprintf("%T", t.Codec))
				break
			}
			incl = append(incl, t)
			b.timeScale[t.ID] = t.TimeScale
			if b.videoID == 0 {
				b.videoID = t.ID
			}
			codecs = appendCodec(codecs, cs)
		default:
			// Legacy LPCM / other non-MSE codecs: skip for live.
			dropped = append(dropped, fmt.Sprintf("%T", t.Codec))
		}
	}

	if b.videoID == 0 {
		// Persist the reason (if any) before returning so HandleInfo can report it.
		b.unsupportedVideo = unsupportedVideo
		if unsupportedVideo != "" {
			return fmt.Errorf("no MSE-compatible video track (camera uses %s; browsers can't play it — use the RTSP relay)", unsupportedVideo)
		}
		return fmt.Errorf("no MSE-compatible video track")
	}

	// Normally G.711/G.722 cameras are transcoded to AAC by the recorder; this
	// only fires for legacy LPCM recordings/tracks or unsupported audio codecs.
	// Warn once so the operator knows the wall has no sound, not a bug.
	if len(dropped) > 0 && !b.warnedDrop {
		b.warnedDrop = true
		b.Logf("live: browser stream is video-only; audio track(s) not MSE-decodable, dropped: %v (recording and RTSP relay keep audio)", dropped)
	}

	var buf seekablebuffer.Buffer
	if err := (&fmp4.Init{Tracks: incl}).Marshal(&buf); err != nil {
		return err
	}

	b.tracks = incl
	b.initBytes = append([]byte(nil), buf.Bytes()...)
	b.mime = `video/mp4; codecs="` + codecs + `"`
	b.gop, b.gopBytes, b.gopDropped = nil, 0, false
	b.seq = 0
	b.running = true
	b.resetPartLocked()

	// reset existing viewers
	for s := range b.subs {
		close(s.ch)
		delete(b.subs, s)
	}
	b.Logf("live source ready (%s)", b.mime)
	return nil
}

// IsRunning reports whether the broadcaster has an active live source (the
// camera is connected and delivering samples).
func (b *Broadcaster) IsRunning() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.running && b.initBytes != nil
}

// Stop ends the current live stream (camera disconnected).
func (b *Broadcaster) Stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.running = false
	b.initBytes = nil
	b.gop, b.gopBytes, b.gopDropped = nil, 0, false
	for s := range b.subs {
		close(s.ch)
		delete(b.subs, s)
	}
}

// writeSample muxes one finalized sample (Duration already set) into the live
// stream. It runs on the marshaler goroutine (see run), never on the recorder's
// RTP path, so its marshalling/copying is off the recorder mutex.
func (b *Broadcaster) writeSample(trackID int, s *fmp4.Sample, dts int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.running {
		return
	}
	ts, ok := b.timeScale[trackID]
	if !ok {
		return // excluded track (e.g. LPCM)
	}

	isVideo := trackID == b.videoID
	isKeyframe := isVideo && !s.IsNonSyncSample

	// Drop near-zero-duration video frames from the live stream. Some cameras
	// occasionally emit two frames <1ms apart (a capture/timestamp glitch); the
	// recorder's lookahead then gives the first of the pair a ~zero duration.
	// Browser MediaSource is strict about a well-spaced, monotonic timeline and
	// stalls on such a sample (black), whereas ffmpeg and file playback tolerate
	// it — so recording keeps the frame and only the live broadcast skips it.
	// Keyframes are never dropped (a GOP must start on one).
	if isVideo && !isKeyframe {
		minDur := 3 * int64(ts) / 1000 // ~3ms in the track's clock ticks
		if minDur < 1 {
			minDur = 1
		}
		if int64(s.Duration) < minDur {
			return
		}
	}

	// force a part boundary at each keyframe so a new part starts a GOP
	if isKeyframe && b.havePartVid {
		b.flushPartLocked()
	}

	if !b.haveDTSShift {
		b.haveDTSShift = true
		if dts < 0 {
			b.dtsShift, b.dtsShiftTS = -dts, ts
		}
	}
	if b.dtsShift > 0 {
		// Same wall-clock amount on every track; rounded up so the track that
		// set it lands exactly on 0 and others never go below.
		dts += (b.dtsShift*int64(ts) + int64(b.dtsShiftTS) - 1) / int64(b.dtsShiftTS)
		if dts < 0 {
			dts = 0 // a later track starting even earlier: clamp rather than wrap
		}
	}
	if _, ok := b.baseDTS[trackID]; !ok {
		b.baseDTS[trackID] = dts
	}
	b.samples[trackID] = append(b.samples[trackID], s)

	if isVideo {
		if isKeyframe && len(b.samples[trackID]) == 1 {
			b.partKeyframe = true
		}
		b.havePartVid = true
		b.curVideoDur += time.Duration(int64(s.Duration) * int64(time.Second) / int64(ts))
		if b.curVideoDur >= partDuration {
			b.flushPartLocked()
		}
	}
}

func (b *Broadcaster) flushPartLocked() {
	part := &fmp4.Part{}
	for _, t := range b.tracks {
		ss := b.samples[t.ID]
		if len(ss) > 0 {
			part.Tracks = append(part.Tracks, &fmp4.PartTrack{
				ID:       t.ID,
				BaseTime: uint64(b.baseDTS[t.ID]),
				Samples:  ss,
			})
		}
	}
	if len(part.Tracks) == 0 {
		b.resetPartLocked()
		return
	}
	part.SequenceNumber = b.seq
	b.seq++

	var buf seekablebuffer.Buffer
	if err := part.Marshal(&buf); err != nil {
		b.Logf("live part marshal: %v", err)
		b.resetPartLocked()
		return
	}
	data := append([]byte(nil), buf.Bytes()...)

	// maintain the current-GOP buffer (reset on a keyframe part). Without
	// keyframes (a lossy link drops them whole while P-frames get through) it
	// would grow at the video bitrate for as long as that lasts, so past
	// maxGOPBytes it is dropped until the next keyframe.
	switch {
	case b.partKeyframe:
		b.gop = [][]byte{data}
		b.gopBytes = len(data)
		b.gopDropped = false
	case b.gopDropped:
	case b.gopBytes+len(data) > maxGOPBytes:
		b.Logf("live: no keyframe for %d MB of video, dropping the GOP buffer", b.gopBytes>>20)
		b.gop = nil
		b.gopBytes = 0
		b.gopDropped = true
		if b.OnNeedKeyframe != nil {
			go b.OnNeedKeyframe()
		}
	default:
		b.gop = append(b.gop, data)
		b.gopBytes += len(data)
	}

	// fan out without ever blocking the recorder. A subscriber whose buffer is
	// full is cut off rather than skipped: dropping a part mid-GOP corrupts
	// the browser's decode until the next keyframe, while a clean disconnect
	// makes the MSE client reconnect and resync at the current GOP.
	for s := range b.subs {
		select {
		case s.ch <- data:
		default:
			delete(b.subs, s)
			close(s.ch)
			b.Logf("live: dropping slow viewer (%d parts behind)", cap(s.ch))
		}
	}
	b.resetPartLocked()
}

func (b *Broadcaster) resetPart() { b.resetPartLocked() }

func (b *Broadcaster) resetPartLocked() {
	b.samples = map[int][]*fmp4.Sample{}
	b.baseDTS = map[int]int64{}
	b.curVideoDur = 0
	b.partKeyframe = false
	b.havePartVid = false
}

// --- HTTP ---

// HandleInfo reports whether live is available and the MSE mime type. When live
// is unavailable because the camera's video codec cannot be played in a browser
// (H265), it adds {"reason":"unsupported_codec","codec":"H265"} so the web UI
// can show a clear, permanent message instead of retrying forever.
func (b *Broadcaster) HandleInfo(w http.ResponseWriter, _ *http.Request) {
	b.mu.Lock()
	avail := b.running && b.initBytes != nil
	mime := b.mime
	unsupported := b.unsupportedVideo
	b.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	if avail {
		fmt.Fprintf(w, `{"available":true,"mime":%q}`, mime)
		return
	}
	if unsupported != "" {
		fmt.Fprintf(w, `{"available":false,"reason":"unsupported_codec","codec":%q}`, unsupported)
		return
	}
	w.Write([]byte(`{"available":false}`)) //nolint:errcheck
}

// HandleStream streams init + live parts as chunked fMP4 for MediaSource.
func (b *Broadcaster) HandleStream(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	if !b.running || b.initBytes == nil {
		b.mu.Unlock()
		http.Error(w, "no live source", http.StatusServiceUnavailable)
		return
	}
	sub := &subscriber{ch: make(chan []byte, subChanBuffer)}
	b.subs[sub] = struct{}{}
	init := b.initBytes
	gop := append([][]byte(nil), b.gop...) // start at the last keyframe
	needKeyframe := len(gop) == 0 || b.gopDropped
	onNeedKeyframe := b.OnNeedKeyframe
	b.mu.Unlock()
	if needKeyframe && onNeedKeyframe != nil {
		go onNeedKeyframe()
	}

	defer func() {
		b.mu.Lock()
		if _, ok := b.subs[sub]; ok {
			delete(b.subs, sub)
			close(sub.ch)
		}
		b.mu.Unlock()
	}()

	fl, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "no-store")

	// The server's WriteTimeout is lifted for this endless response, so give
	// every write its own deadline instead: a half-open connection (client
	// vanished without a FIN) otherwise pins this goroutine and its queued
	// parts until TCP gives up, ~15 minutes later.
	rc := http.NewResponseController(w)
	write := func(p []byte) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(liveWriteTimeout))
		_, err := w.Write(p)
		return err == nil
	}

	if !write(init) {
		return
	}
	for _, p := range gop {
		if !write(p) {
			return
		}
	}
	if fl != nil {
		fl.Flush()
	}

	for {
		select {
		case data, ok := <-sub.ch:
			if !ok {
				return // stream reset/stopped, or cut off as a slow viewer
			}
			if !write(data) {
				return
			}
			if fl != nil {
				fl.Flush()
			}
		case <-r.Context().Done():
			return
		}
	}
}

// --- helpers ---

// maxGOPBytes caps the buffered GOP a new viewer starts from: far above a real
// GOP (10 s at 8 Mbit/s is 10 MB), so it only trips when keyframes stop coming.
const maxGOPBytes = 32 << 20

// liveWriteTimeout bounds one write of the live stream to a viewer.
const liveWriteTimeout = 15 * time.Second

func appendCodec(cur, c string) string {
	if cur == "" {
		return c
	}
	return cur + "," + c
}

// avcCodec builds the "avc1.PPCCLL" codec string from an H264 SPS NALU.
func avcCodec(sps []byte) string {
	if len(sps) < 4 {
		return "avc1.42e01e"
	}
	return fmt.Sprintf("avc1.%02x%02x%02x", sps[1], sps[2], sps[3])
}

// hvcCodec builds the "hvc1.*" MSE codec string from an H265 SPS NALU by parsing
// its profile-tier-level. Format and field mapping mirror bluenviron/gohlslib's
// codecparams marshaller (which builds the same string for HLS CODECS). Returns
// "" if the SPS can't be parsed, so the caller falls back to the unsupported
// path. The client then decides playability via MediaSource.isTypeSupported.
func hvcCodec(spsNALU []byte) string {
	var sps h265.SPS
	if err := sps.Unmarshal(spsNALU); err != nil {
		return ""
	}
	ptl := &sps.ProfileTierLevel

	profileSpace := ""
	if s := ptl.GeneralProfileSpace; s >= 1 && s <= 3 {
		profileSpace = string(rune('A' + (s - 1)))
	}

	// general_profile_compatibility_flag[0..31] as a hex value.
	var compat uint32
	for i, b := range ptl.GeneralProfileCompatibilityFlag {
		if b {
			compat |= 1 << i
		}
	}

	tier := "L"
	if ptl.GeneralTierFlag > 0 {
		tier = "H"
	}

	return fmt.Sprintf("hvc1.%s%d.%x.%s%d.%s",
		profileSpace, ptl.GeneralProfileIdc,
		compat,
		tier, ptl.GeneralLevelIdc,
		hvcConstraintFlags(ptl))
}

// hvcConstraintFlags encodes the 6-byte general_constraint_indicator_flags of an
// H265 SPS as dot-separated hex bytes with trailing zero bytes omitted (only the
// first two bytes carry flags mediacommon parses). Mirrors gohlslib.
func hvcConstraintFlags(v *h265.SPS_ProfileTierLevel) string {
	var o1 uint8
	if v.GeneralProgressiveSourceFlag {
		o1 |= 1 << 7
	}
	if v.GeneralInterlacedSourceFlag {
		o1 |= 1 << 6
	}
	if v.GeneralNonPackedConstraintFlag {
		o1 |= 1 << 5
	}
	if v.GeneralFrameOnlyConstraintFlag {
		o1 |= 1 << 4
	}
	if v.GeneralMax12bitConstraintFlag {
		o1 |= 1 << 3
	}
	if v.GeneralMax10bitConstraintFlag {
		o1 |= 1 << 2
	}
	if v.GeneralMax8bitConstraintFlag {
		o1 |= 1 << 1
	}
	if v.GeneralMax422ChromeConstraintFlag {
		o1 |= 1 << 0
	}
	ret := []string{fmt.Sprintf("%x", o1)}

	var o2 uint8
	if v.GeneralMax420ChromaConstraintFlag {
		o2 |= 1 << 7
	}
	if v.GeneralMaxMonochromeConstraintFlag {
		o2 |= 1 << 6
	}
	if v.GeneralIntraConstraintFlag {
		o2 |= 1 << 5
	}
	if v.GeneralOnePictureOnlyConstraintFlag {
		o2 |= 1 << 4
	}
	if v.GeneralLowerBitRateConstraintFlag {
		o2 |= 1 << 3
	}
	if v.GeneralMax14BitConstraintFlag {
		o2 |= 1 << 2
	}
	if o2 != 0 {
		ret = append(ret, fmt.Sprintf("%x", o2))
	}

	return strings.Join(ret, ".")
}
