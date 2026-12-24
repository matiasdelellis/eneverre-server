// Package recorder connects to an RTSP source, extracts its video track (H264
// or H265) — and, if present, its AAC or G711 audio track — and writes them to
// disk as fragmented-MP4 segments compatible with the MediaMTX layout
// (including the "mtxi" box for gapless concatenation on playback).
//
// It is a focused, multi-track port of MediaMTX's fMP4 recorder: video (H264 or
// H265/HEVC) + optional audio (MPEG-4 Audio / AAC passed through, or G711/G722
// transcoded to AAC-LC). Segments always start on a video keyframe.
//
// The implementation is split across recorder.go (orchestration), track.go
// (per-track state), segment.go (on-disk segment + part writing), init.go
// (fMP4 init/duration header writers), and helpers.go (timestamp math).
package recorder

import (
	"bytes"
	"errors"
	"fmt"
	neturl "net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph265"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtpmpeg4audio"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/g711"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	mcodecs "github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
	"github.com/google/uuid"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"

	nativeaac "eneverre/internal/aac"
	"eneverre/internal/media/recstore"
	"eneverre/internal/rtspfmt"
)

// maxBasetime bounds how far apart tracks may start a segment (avoids large basetimes).
const maxBasetime = 1 * time.Second

// noVideoTimeout forces a reconnect when no video packet arrives for this long
// while connected. Well above any camera's keyframe interval, so a healthy
// stream never trips it, but a stalled one recovers instead of hanging forever.
const noVideoTimeout = 8 * time.Second

// noKeyframeTimeout forces a reconnect when video keeps flowing but no keyframe
// arrives for this long. On a lossy link a keyframe (many packets) is the frame
// most likely to lose one and be dropped whole, while the small P-frames still
// get through: the session looks alive, but nothing after a resync can be
// recorded, and the live view has no GOP to start from. A fresh session starts
// on a keyframe. Well above any camera's keyframe interval.
const noKeyframeTimeout = time.Minute

// audioOnlyTimeout is how long a session that still delivers audio may go
// without video before the watchdog reconnects to try to get the video back.
// Reconnecting costs a second or two of audio, so it doubles on every attempt
// that brings no video, up to audioOnlyMaxTimeout.
const (
	audioOnlyTimeout    = time.Minute
	audioOnlyMaxTimeout = 16 * time.Minute
)

// keyframeRequestInterval bounds RTCP PLI/FIR requests sent to the camera.
// A new live viewer or packet loss can request an IDR, but a camera must not be
// flooded with keyframe requests (each IDR is expensive to encode).
const keyframeRequestInterval = time.Second

// ErrNoSupportedVideo is returned by Start when the RTSP stream carries no video
// codec the recorder can handle (H264 or H265; AV1/etc. are not). Callers can
// detect it with errors.Is to report a clear diagnostic and back off (retrying
// fast won't help until the camera's codec changes). The wrapped message lists
// the codecs the stream actually offered.
var ErrNoSupportedVideo = errors.New("no supported video codec (recorder handles H264/H265)")

// errStopped is returned by Start when ShouldStop reported true right before
// PLAY: the supervisor paused (privacy) or cancelled the camera mid-connect.
var errStopped = errors.New("stopped by supervisor before play")

// videoDTS is the DTS-extraction contract shared by H264 and H265: both
// *h264.DTSExtractor and *h265.DTSExtractor satisfy it, so the recorder holds
// one field and the per-codec process function picks the concrete type.
type videoDTS interface {
	Initialize()
	Extract(au [][]byte, pts int64) (int64, error)
}

// SegmentInfo is delivered when a segment is completely written.
type SegmentInfo struct {
	Path          string
	Start         time.Time
	Duration      time.Duration
	SegmentNumber uint64
	StreamID      string
	// VideoStart is the offset of the first video frame's presentation from
	// Start, and VideoDuration the span the video is shown for from there. A camera can stop
	// sending video while its audio keeps flowing: the segment then lasts as
	// long as the audio, and its video covers only part of it. Both are zero
	// for a segment with no video (audio recorded while the video was down).
	VideoStart    time.Duration
	VideoDuration time.Duration
}

// Recorder records a single RTSP stream (H264/H265 video + optional AAC/G711/G722 audio).
type Recorder struct {
	URL             string
	PathName        string
	PathFormat      string
	SegmentDuration time.Duration
	PartDuration    time.Duration
	MaxPartSize     uint64
	Transport       string // "auto" (default: UDP with TCP fallback) | "tcp" | "udp"
	// OS socket buffer sizes for RTSP UDP traffic, in bytes; 0 keeps the OS
	// default. A high-bitrate camera needs a larger receive buffer so a burst
	// between reads does not overflow the kernel queue and drop packets.
	UDPReadBufferSize  int
	UDPWriteBufferSize int
	// DTSFromPTS takes a video frame's decode time from its presentation time
	// while the stream shows no reordering (no B-frames), instead of from the
	// codec's DTS extractor. The extractor mistakes a lost frame for
	// reordering: each loss leaves a 1 ms frame and a growing PTS-DTS offset,
	// and enough of them reset it ("too many reordered frames"), dropping up
	// to a GOP. On the first frame shown before an earlier-decoded one the
	// stream is known to reorder and the extractor takes over.
	DTSFromPTS bool
	// Record controls disk persistence. When false the recorder still
	// connects, demuxes and forwards RTP to the live RTSP relay + browser MSE
	// broadcaster, but does NOT write segments to disk and does NOT call
	// OnSegment (no index rows either). The engine sets this explicitly per
	// camera; the zero value is false (live-only).
	Record    bool
	OnSegment func(SegmentInfo)
	Logf      func(string, ...any)
	// Warnf logs what an operator should see without debug logging (a camera
	// that needs reconnecting to recover). Defaults to Logf.
	Warnf func(string, ...any)

	// Live relay hooks (optional). OnSource is called with the camera description
	// once connected; OnRTP is called for every incoming RTP packet (raw
	// passthrough); OnSourceLost is called when the connection ends.
	OnSource     func(*description.Session) error
	OnRTP        func(*description.Media, *rtp.Packet)
	OnSourceLost func()
	// OnVideo (optional) is called once per session, on its first video frame.
	OnVideo func()

	// Live web (MSE) hooks (optional). OnLiveTracks is called once the fMP4
	// tracks are known; OnLiveSample is called for every finalized sample.
	OnLiveTracks func([]*fmp4.InitTrack) error
	OnLiveSample func(trackID int, s *fmp4.Sample, dts int64)

	// ShouldStop (optional) is consulted by Start right before PLAY. When it
	// returns true the connection is closed and Start returns errStopped
	// instead of going live. It closes the race where the supervisor calls
	// Close() while Start is still connecting — after the retry loop's pause
	// check but before the new RTSP client exists — so Close() finds nothing
	// to close and the session would otherwise record/transmit anyway (e.g.
	// with privacy enabled) until the source dropped on its own.
	ShouldStop func() bool

	// clientMu guards client, which Close() reads from other goroutines while
	// Start() replaces it on every (re)connect.
	clientMu sync.Mutex
	client   *gortsplib.Client

	// Keyframe requests (RTCP PLI/FIR) over the active video session. kfMu
	// guards the client/media snapshot, debounce timestamp and FIR sequence;
	// videoSSRC is updated lock-free from the video RTP callback.
	kfMu      sync.Mutex
	kfClient  *gortsplib.Client
	kfMedia   *description.Media
	kfLast    time.Time
	kfFIRSeq  uint8
	videoSSRC atomic.Uint32

	pathFmt  string
	streamID uuid.UUID

	// video state. Exactly one of videoCodec / videoCodecH265 is set per
	// connection, depending on the codec the camera offered; both point at the
	// same object stored in the video track's InitTrack, so mutating SPS/PPS(/VPS)
	// here updates the fMP4 init too. dtsExtractor holds the matching extractor.
	videoCodec     *mcodecs.H264
	videoCodecH265 *mcodecs.H265
	dtsExtractor   videoDTS
	videoStarted   bool
	// reordering is set once the stream showed a frame presented before one
	// decoded earlier (B-frames): DTS then comes from dtsExtractor. Until then,
	// with DTSFromPTS, DTS = PTS; lastPTS is the previous frame's.
	reordering bool
	lastPTS    int64
	hasLastPTS bool
	// connStart is when the current session started playing (zero until PLAY
	// succeeds). Audio arriving before the
	// first video keyframe waits up to maxSampleGap for it (a session normally
	// starts on video); past that the camera is sending audio only and it is
	// recorded without video.
	connStart time.Time
	// resyncKeyframe is set when a segment write failed and the segment was
	// dropped: the next segment must not open until a video keyframe arrives.
	resyncKeyframe bool

	// lastVideoNano is the UnixNano of the most recent video RTP packet. A media
	// watchdog uses it to force a reconnect when a camera goes silent while
	// keeping the RTSP session half-alive (common on weak/distant links), which
	// the transport-level read timeout doesn't always catch.
	lastVideoNano atomic.Int64
	// lastKeyframeNano is the UnixNano of the most recent coded keyframe
	// (H264 IDR, H265 IRAP), for the watchdog's noKeyframeTimeout.
	lastKeyframeNano atomic.Int64
	// lastAudioNano is the UnixNano of the most recent decoded audio packet.
	// A session whose video stalled but whose audio still flows is alive: the
	// watchdog keeps it (the audio is still being recorded) and only retries
	// the video after audioOnlyTimeout, backing off while it stays down.
	lastAudioNano atomic.Int64
	// lastFrameNano is the UnixNano of the most recent decoded video frame
	// handed to the track (in relay-only mode, where nothing is decoded, of
	// the most recent video packet). Unlike lastVideoNano — which the watchdog
	// also feeds with pictures still waiting for a keyframe — it only moves
	// when video is actually flowing into the recording and live view: it is
	// what IsConnected reports.
	lastFrameNano atomic.Int64
	// stream holds the camera's actual video properties; see Stream.
	stream atomic.Pointer[StreamInfo]
	// audioOnlyRetries counts consecutive reconnects forced while only audio
	// flowed; reset as soon as a connection delivers video.
	audioOnlyRetries atomic.Int32

	// shared multi-track state (guarded by mu, since RTP callbacks for
	// different medias may run on different goroutines)
	mu                sync.Mutex
	tracks            []*recTrack
	hasVideo          bool
	currentSegment    *segment
	nextSegmentNumber uint64
}

// Start connects and records. Blocks until the connection ends or Close.
// redactURL removes the credentials and query from an RTSP URL so it can be
// logged. Camera source URLs carry user:pass@ and sometimes a token in the
// query; neither belongs in the journal.
func redactURL(raw string) string {
	u, err := neturl.Parse(raw)
	if err != nil {
		return "invalid RTSP URL"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// redactURLError strips the raw URL embedded in a *url.Error (net/url quotes
// the full input, credentials included) while preserving the cause.
func redactURLError(err error) error {
	var ue *neturl.Error
	if errors.As(err, &ue) {
		sanitized := *ue
		sanitized.URL = redactURL(ue.URL)
		return &sanitized
	}
	return err
}

func (r *Recorder) Start() error {
	if r.Logf == nil {
		r.Logf = func(string, ...any) {}
	}
	if r.Warnf == nil {
		r.Warnf = r.Logf
	}
	if r.MaxPartSize == 0 {
		r.MaxPartSize = 50 * 1024 * 1024
	}
	if r.PartDuration == 0 {
		r.PartDuration = time.Second
	}
	if r.SegmentDuration == 0 {
		r.SegmentDuration = time.Hour
	}

	r.streamID = uuid.New()
	r.pathFmt = recstore.PathAddExtension(strings.ReplaceAll(r.PathFormat, "%path", r.PathName))
	// reset per-connection state — under mu, since a concurrent Close()
	// (privacy toggled right as the retry loop reconnects) reads
	// currentSegment under it.
	r.mu.Lock()
	r.tracks = nil
	r.hasVideo = false
	r.currentSegment = nil
	r.videoCodec = nil
	r.videoCodecH265 = nil
	r.dtsExtractor = nil
	r.videoStarted = false
	r.reordering = !r.DTSFromPTS
	r.hasLastPTS = false
	r.resyncKeyframe = false
	r.connStart = time.Time{} // set once PLAY succeeds
	r.mu.Unlock()
	r.kfMu.Lock()
	r.kfClient = nil
	r.kfMedia = nil
	r.kfLast = time.Time{}
	r.kfFIRSeq = 0
	r.kfMu.Unlock()
	r.videoSSRC.Store(0)

	u, err := base.ParseURL(r.URL)
	if err != nil {
		// url.Parse errors quote the raw input, credentials included; this
		// error is logged by the engine's retry loop.
		return redactURLError(err)
	}

	c := &gortsplib.Client{
		Scheme:             u.Scheme,
		Host:               u.Host,
		UDPReadBufferSize:  r.UDPReadBufferSize,
		UDPWriteBufferSize: r.UDPWriteBufferSize,
	}
	// Route gortsplib's transport diagnostics through our Logf (which the
	// engine prefixes with media/recorder[<id>]:) so each line carries the
	// camera id. gortsplib's defaults log to the standard log package,
	// which loses that context.
	c.OnPacketsLost = func(lost uint64) {
		word := "packets"
		if lost == 1 {
			word = "packet"
		}
		r.Logf("%d RTP %s lost", lost, word)
		// Loss can include a keyframe: ask the camera for a fresh IDR
		// (debounced in RequestKeyframe). No-op until the video SSRC is known
		// and PLAY has completed.
		r.RequestKeyframe()
	}
	c.OnDecodeError = func(err error) {
		r.Logf("decode error: %v", err)
	}
	// Transport selection. "auto" (default) is gortsplib's behaviour: try UDP and
	// fall back to TCP. "tcp" forces reliable delivery — recommended for recording
	// since UDP packet loss corrupts the H264 access-unit sequence and trips the
	// DTS extractor (frames are dropped, though recording continues).
	switch strings.ToLower(r.Transport) {
	case "", "auto":
		// leave Protocol nil
	case "tcp":
		p := gortsplib.ProtocolTCP
		c.Protocol = &p
	case "udp":
		p := gortsplib.ProtocolUDP
		c.Protocol = &p
	default:
		return fmt.Errorf("invalid transport %q (want auto|tcp|udp)", r.Transport)
	}
	// Publish the client before dialing so a concurrent Close() from here on
	// closes THIS session (unblocking whatever RTSP step is in flight below).
	r.clientMu.Lock()
	r.client = c
	r.clientMu.Unlock()
	if err = c.Start(); err != nil {
		r.clientMu.Lock()
		r.client = nil // never started: Close() on it would panic
		r.clientMu.Unlock()
		return err
	}
	// Every return from here on must release the session: gortsplib's run()
	// only exits on Close or a transport fault, so a failed DESCRIBE/SETUP/PLAY
	// (401, 404, no H264) would otherwise leak its goroutine and TCP socket on
	// every retry. Close is idempotent, so the paths that already close are fine.
	defer c.Close()

	desc, _, err := c.Describe(u)
	if err != nil {
		return err
	}

	var offered []string
	for _, m := range desc.Medias {
		for _, f := range m.Formats {
			offered = append(offered, rtspfmt.Name(f))
		}
	}
	r.Logf("stream codecs: %s", strings.Join(offered, ", "))

	// Relay-only cameras (no live web broadcaster wired, recording off) don't
	// need the H264/AAC/G711/G722 -> fMP4 sample pipeline: the RTSP relay is fed by
	// the raw-RTP OnRTP path. When neither sink is active we still connect,
	// Setup every media (so OnRTP forwards them) and run the watchdog, but skip
	// the per-packet decode + sample assembly.
	demux := r.OnLiveSample != nil || r.Record

	// --- video (required: H264 or H265) ---
	var h264Forma *format.H264
	var h265Forma *format.H265
	videoMedia := desc.FindFormat(&h264Forma)
	if videoMedia == nil {
		videoMedia = desc.FindFormat(&h265Forma)
	}
	if videoMedia == nil {
		// Return before publishing to the relay: without a decodable video track
		// there is nothing useful to record or relay. Wrap the sentinel so the
		// engine can report it clearly and slow its retries.
		return fmt.Errorf("%w; stream offers: %s", ErrNoSupportedVideo, strings.Join(offered, ", "))
	}

	// publish the source to the live relay (if wired). A relay failure must not
	// take the camera down: recording and the live MSE feed are independent
	// sinks fed from the same RTP, so log the relay off for this session and
	// keep going. (OnRTP below then no-ops harmlessly — the relay drops packets
	// for a path with no source.)
	// From here on the relay (and, below, the live broadcaster) may hold this
	// session's state, so any exit — a later SETUP/PLAY failure or a stop
	// request included, not just the source dropping — must tear it down.
	// Otherwise the relay keeps answering DESCRIBE for a stream with no data
	// and /live/info reports available.
	if r.OnSourceLost != nil {
		defer r.OnSourceLost()
	}
	if r.OnSource != nil {
		if err = r.OnSource(desc); err != nil {
			r.Logf("live relay disabled for this session: %v", err)
		}
	}

	// Build the video track, its RTP decoder and the per-packet assembly step
	// for whichever codec the camera sent. `videoForma` is the codec format used
	// to register the RTP callback; `assemble` decodes one packet into an access
	// unit and feeds the appropriate processX. The two branches mirror each
	// other; only the codec object, decoder type and process function differ.
	var videoForma format.Format
	var assemble func(pkt *rtp.Packet)
	switch {
	case h264Forma != nil:
		r.videoCodec = &mcodecs.H264{}
		if h264Forma.SPS != nil {
			r.videoCodec.SPS = h264Forma.SPS
		}
		if h264Forma.PPS != nil {
			r.videoCodec.PPS = h264Forma.PPS
		}
		videoTrack := r.addTrack(uint32(h264Forma.ClockRate()), r.videoCodec)
		videoForma = h264Forma
		dec, derr := h264Forma.CreateDecoder()
		if derr != nil {
			return derr
		}
		assemble = func(pkt *rtp.Packet) {
			pts, ok := c.PacketPTS(videoMedia, pkt)
			if !ok {
				return
			}
			au, ts, err2 := dec.Decode2(pkt)
			if err2 != nil {
				if !errors.Is(err2, rtph264.ErrNonStartingPacketAndNoPrevious) &&
					!errors.Is(err2, rtph264.ErrMorePacketsNeeded) {
					r.Logf("h264 rtp decode: %v", err2)
				}
				return
			}
			r.mu.Lock()
			r.processH264(videoTrack, au, frameTimestamp(pts, ts, pkt.Timestamp), time.Now())
			r.mu.Unlock()
		}
	case h265Forma != nil:
		r.videoCodecH265 = &mcodecs.H265{}
		if h265Forma.VPS != nil {
			r.videoCodecH265.VPS = h265Forma.VPS
		}
		if h265Forma.SPS != nil {
			r.videoCodecH265.SPS = h265Forma.SPS
		}
		if h265Forma.PPS != nil {
			r.videoCodecH265.PPS = h265Forma.PPS
		}
		videoTrack := r.addTrack(uint32(h265Forma.ClockRate()), r.videoCodecH265)
		videoForma = h265Forma
		dec, derr := h265Forma.CreateDecoder()
		if derr != nil {
			return derr
		}
		assemble = func(pkt *rtp.Packet) {
			pts, ok := c.PacketPTS(videoMedia, pkt)
			if !ok {
				return
			}
			au, ts, err2 := dec.Decode2(pkt)
			if err2 != nil {
				if !errors.Is(err2, rtph265.ErrNonStartingPacketAndNoPrevious) &&
					!errors.Is(err2, rtph265.ErrMorePacketsNeeded) {
					r.Logf("h265 rtp decode: %v", err2)
				}
				return
			}
			r.mu.Lock()
			r.processH265(videoTrack, au, frameTimestamp(pts, ts, pkt.Timestamp), time.Now())
			r.mu.Unlock()
		}
	}

	if _, err = c.Setup(desc.BaseURL, videoMedia, 0, 0); err != nil {
		return err
	}

	// --- audio (optional: AAC passthrough, G722/G711 transcoded to AAC-LC) ---
	if err := r.setupAudio(desc, demux); err != nil {
		return err
	}

	// --- video callback ---
	frameBefore := r.lastFrameNano.Load() // of a previous session
	gotVideo := false
	var meter streamMeter
	onPacket := func(pkt *rtp.Packet) {
		if pkt.SSRC != 0 {
			r.videoSSRC.Store(pkt.SSRC)
		}
		if r.OnRTP != nil { // forward raw to live relay (lowest latency)
			r.OnRTP(videoMedia, pkt)
		}
		if !demux {
			// relay-only: skip video decode + fMP4 assembly. No frames are
			// decoded, so packets are the only liveness signal there is.
			now := time.Now().UnixNano()
			r.lastVideoNano.Store(now)
			r.lastFrameNano.Store(now)
			return
		}
		assemble(pkt)
	}
	c.OnPacketRTP(videoMedia, videoForma, func(pkt *rtp.Packet) {
		onPacket(pkt)
		bitrate := meter.add(len(pkt.Payload), time.Now())
		first := !gotVideo && r.lastFrameNano.Load() != frameBefore
		if first || (gotVideo && bitrate > 0) {
			r.publishStream(bitrate)
		}
		if first {
			gotVideo = true
			if r.OnVideo != nil {
				r.OnVideo()
			}
		}
	})

	// publish fMP4 track config to the live web broadcaster (if wired)
	if r.OnLiveTracks != nil {
		its := make([]*fmp4.InitTrack, len(r.tracks))
		for i, t := range r.tracks {
			its[i] = t.initTrack
		}
		if err = r.OnLiveTracks(its); err != nil {
			return err
		}
	}

	r.Logf("recording %s -> %s", redactURL(r.URL), r.pathFmt)

	// Last pause/cancel check before going live. Close() may have run while we
	// were connecting, before the client above existed — in that case it had
	// nothing to close and this session would record/transmit anyway (worst
	// case: with privacy just enabled). Any Close() from here on does reach
	// this client, so after this check the race is closed.
	if r.ShouldStop != nil && r.ShouldStop() {
		c.Close()
		return errStopped
	}

	if _, err = c.Play(nil); err != nil {
		return err
	}
	r.kfMu.Lock()
	r.kfClient = c
	r.kfMedia = videoMedia
	r.kfMu.Unlock()
	defer func() {
		r.kfMu.Lock()
		if r.kfClient == c {
			r.kfClient = nil
			r.kfMedia = nil
		}
		r.kfMu.Unlock()
	}()
	r.mu.Lock()
	r.connStart = time.Now()
	r.mu.Unlock()

	// Media watchdog: some cameras (weak/distant links) stop sending video but
	// keep the RTSP session alive, so client.Wait blocks forever and the
	// transport read timeout never fires. If no video packet arrives for
	// noVideoTimeout, close the client to unblock Wait; the engine then
	// reconnects with a fresh session, which usually recovers the stream.
	//
	// A camera can also stop sending video while its audio keeps flowing. That
	// session is alive and its audio is still recorded, so it is kept for
	// audioOnlyTimeout (doubling on each reconnect that brings no video) before
	// retrying the video with a fresh session.
	connStart := time.Now()
	connStartUnix := connStart.UnixNano()
	r.lastVideoNano.Store(connStartUnix)
	r.lastKeyframeNano.Store(connStartUnix)
	r.lastAudioNano.Store(0)
	// If no keyframe has arrived shortly after PLAY (cameras that do not send
	// one automatically on PLAY), ask with RTCP once the video SSRC is known.
	keyframeWaitDone := make(chan struct{})
	defer close(keyframeWaitDone)
	go func() {
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		select {
		case <-keyframeWaitDone:
			return
		case <-timer.C:
			if r.videoSSRC.Load() != 0 && r.lastKeyframeNano.Load() <= connStartUnix {
				r.RequestKeyframe()
			}
		}
	}()
	watchdogDone := make(chan struct{})
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		audioOnly := false
		for {
			select {
			case <-watchdogDone:
				return
			case <-t.C:
				lastVideo := time.Unix(0, r.lastVideoNano.Load())
				if lastVideo.After(connStart) {
					r.audioOnlyRetries.Store(0) // this session delivered video
				}
				since := time.Since(lastVideo)
				if since <= noVideoTimeout {
					audioOnly = false
					// Pictures flowing without a keyframe (relay-only mode
					// decodes nothing, so it cannot tell).
					if noKey := time.Since(time.Unix(0, r.lastKeyframeNano.Load())); demux && noKey > noKeyframeTimeout {
						r.Warnf("no keyframe for %s while video flows, forcing reconnect", noKey.Round(time.Second))
						c.Close()
						return
					}
					continue
				}
				if time.Since(time.Unix(0, r.lastAudioNano.Load())) > noVideoTimeout {
					r.Logf("no video for %s, forcing reconnect", since.Round(time.Second))
					c.Close() // unblocks Wait below
					return
				}
				limit := audioOnlyMaxTimeout
				if n := r.audioOnlyRetries.Load(); n < 5 {
					limit = min(audioOnlyTimeout<<n, audioOnlyMaxTimeout)
				}
				if !audioOnly {
					audioOnly = true
					r.Logf("no video for %s, audio still flowing: recording audio only (retrying video in %s)",
						since.Round(time.Second), limit)
				}
				if since > limit {
					r.audioOnlyRetries.Add(1)
					r.Logf("no video for %s (audio only), forcing reconnect", since.Round(time.Second))
					c.Close()
					return
				}
			}
		}
	}()

	werr := c.Wait()
	close(watchdogDone)

	// The source ended (disconnect / silent stall caught by the read timeout).
	// Finalize the in-progress segment so its already-written fMP4 parts are
	// given a valid moov duration and indexed via OnSegment, instead of being
	// abandoned — capitalizing on the fragmented layout so a mid-segment drop
	// keeps everything recorded up to the cut. Guarded by mu, and safe because
	// the client has stopped delivering packets by the time Wait returns. The
	// retry loop then reconnects and starts a fresh segment.
	r.mu.Lock()
	if r.currentSegment != nil {
		hadFile := r.currentSegment.fi != nil
		cerr := r.currentSegment.close()
		r.Logf("finalized in-progress segment on disconnect (hadFile=%v, err=%v)", hadFile, cerr)
		r.currentSegment = nil
	} else {
		r.Logf("disconnect with no in-progress segment to finalize")
	}
	r.mu.Unlock()

	return werr
}

// IsConnected reports whether the recorder is currently receiving video, i.e.
// a decoded video frame (in relay-only mode, a video packet) arrived within the
// last noVideoTimeout window (plus a small margin). Pictures still waiting for
// a keyframe keep the watchdog quiet but don't count here: they are neither
// recorded nor shown.
func (r *Recorder) IsConnected() bool {
	// Lock-free on purpose: this is called from the metrics scrape and must not
	// contend with r.mu, which the RTP callback holds per access-unit around the
	// fMP4 assembly + disk write. lastFrameNano is atomic and is the real
	// "receiving video" signal (decoded frames, not pictures stuck waiting for
	// a keyframe); before the first frame it is 0, so the elapsed check already
	// reports disconnected without needing to inspect r.client.
	last := r.lastFrameNano.Load()
	if last == 0 {
		return false
	}
	return time.Since(time.Unix(0, last)) <= noVideoTimeout+2*time.Second
}

// LastVideo returns when the last video frame arrived (zero if none ever did).
func (r *Recorder) LastVideo() time.Time {
	last := r.lastFrameNano.Load()
	if last == 0 {
		return time.Time{}
	}
	return time.Unix(0, last)
}

// IsAudioOnly reports whether the camera is delivering audio but no video: its
// video is down while the session (and its audio, which is still recorded) is
// alive. IsConnected is false meanwhile.
func (r *Recorder) IsAudioOnly() bool {
	last := r.lastAudioNano.Load()
	return !r.IsConnected() && last != 0 &&
		time.Since(time.Unix(0, last)) <= noVideoTimeout+2*time.Second
}

// RequestKeyframe asks the camera for a fresh IDR over the active video
// session by sending RTCP Picture Loss Indication and Full Intra Request
// (RFC 4585 / RFC 5104). Both are sent because cameras differ in which one they
// honor. Requests are rate-limited to one per keyframeRequestInterval and are
// a no-op until the video SSRC is known and the session is playing.
func (r *Recorder) RequestKeyframe() {
	ssrc := r.videoSSRC.Load()
	if ssrc == 0 {
		return
	}
	r.kfMu.Lock()
	now := time.Now()
	if !r.kfLast.IsZero() && now.Sub(r.kfLast) < keyframeRequestInterval {
		r.kfMu.Unlock()
		return
	}
	c, media := r.kfClient, r.kfMedia
	if c == nil || media == nil {
		r.kfMu.Unlock()
		return
	}
	r.kfLast = now
	r.kfFIRSeq++
	seq := r.kfFIRSeq
	r.kfMu.Unlock()

	if err := c.WritePacketRTCP(media, &rtcp.PictureLossIndication{MediaSSRC: ssrc}); err != nil {
		if r.Logf != nil {
			r.Logf("keyframe request PLI failed: %v", err)
		}
	}
	if err := c.WritePacketRTCP(media, &rtcp.FullIntraRequest{
		FIR: []rtcp.FIREntry{{SSRC: ssrc, SequenceNumber: seq}},
	}); err != nil {
		if r.Logf != nil {
			r.Logf("keyframe request FIR failed: %v", err)
		}
	}
}

// Close stops recording and flushes the current segment. Safe to call from
// any goroutine, concurrently with a Start that is still connecting.
func (r *Recorder) Close() {
	r.clientMu.Lock()
	c := r.client
	r.clientMu.Unlock()
	if c != nil {
		c.Close()
	}
	r.mu.Lock()
	if r.currentSegment != nil {
		r.currentSegment.close() //nolint:errcheck
		r.currentSegment = nil
	}
	r.mu.Unlock()
}

func (r *Recorder) addTrack(clockRate uint32, codec mcodecs.Codec) *recTrack {
	t := &recTrack{
		r:         r,
		clockRate: clockRate,
		initTrack: &fmp4.InitTrack{ID: len(r.tracks) + 1, TimeScale: clockRate, Codec: codec},
	}
	r.tracks = append(r.tracks, t)
	return t
}

// setupAudio discovers the audio track (AAC, G722 or G711), wires its RTP
// callback, and returns an error when the decoder or RTSP SETUP fails. G711
// and G722 are transcoded to AAC-LC so fMP4 recordings and the browser live
// stream carry audio every MSE client can decode. A missing audio track is not
// an error — the recorder continues video-only.
func (r *Recorder) setupAudio(desc *description.Session, demux bool) error {
	audioOK := false

	// AAC (MPEG-4 Audio) — passthrough.
	var aacForma *format.MPEG4Audio
	if aacMedia := desc.FindFormat(&aacForma); aacMedia != nil && aacForma.Config != nil {
		if err := r.setupAAC(desc, aacMedia, aacForma, demux); err != nil {
			return err
		}
		audioOK = true
	}

	// G722 (16 kHz wideband) -> AAC-LC.
	if !audioOK {
		var g722Forma *format.G722
		if g722Media := desc.FindFormat(&g722Forma); g722Media != nil {
			if err := r.setupG722(desc, g722Media, g722Forma, demux); err != nil {
				return err
			}
			audioOK = true
		}
	}

	// G711 (A-law / mu-law, 8 kHz) -> AAC-LC. Unusual stereo/unsupported-rate
	// G711 falls back to the legacy LPCM representation.
	if !audioOK {
		var g711Forma *format.G711
		if g711Media := desc.FindFormat(&g711Forma); g711Media != nil {
			if err := r.setupG711(desc, g711Media, g711Forma, demux); err != nil {
				return err
			}
			audioOK = true
		}
	}

	if !audioOK {
		r.Logf("no supported audio track found; recording video only")
	}
	return nil
}

func (r *Recorder) setupAAC(desc *description.Session, aacMedia *description.Media, aacForma *format.MPEG4Audio, demux bool) error {
	audioTrack := r.addTrack(uint32(aacForma.ClockRate()),
		&mcodecs.MPEG4Audio{Config: *aacForma.Config})
	aacDec, err := aacForma.CreateDecoder()
	if err != nil {
		return fmt.Errorf("aac decoder: %w", err)
	}
	if _, err = r.client.Setup(desc.BaseURL, aacMedia, 0, 0); err != nil {
		return fmt.Errorf("aac setup: %w", err)
	}
	r.Logf("audio track: AAC %d Hz", aacForma.ClockRate())

	r.wireAudio(audioTrack, aacMedia, aacForma, demux, func(pkt *rtp.Packet, pts int64) []*sample {
		aus, err := aacDec.Decode(pkt)
		if err != nil {
			if !errors.Is(err, rtpmpeg4audio.ErrMorePacketsNeeded) {
				r.Logf("aac rtp decode: %v", err)
			}
			return nil
		}
		// One RTP packet may carry several access units; each is a sample with
		// its own PTS/NTP (SamplesPerAccessUnit apart at the track clock rate).
		ntp := time.Now()
		samples := make([]*sample, len(aus))
		for i, a := range aus {
			p := pts + int64(i)*mpeg4audio.SamplesPerAccessUnit
			samples[i] = &sample{
				Sample: &fmp4.Sample{Payload: a},
				dts:    p,
				ntp:    ntp.Add(timestampToDuration(p-pts, int(audioTrack.clockRate))),
			}
		}
		return samples
	})
	return nil
}

func (r *Recorder) setupG711(desc *description.Session, g711Media *description.Media, g711Forma *format.G711, demux bool) error {
	if g711Forma.ChannelCount != 1 || !nativeaac.SupportsRate(uint32(g711Forma.SampleRate)) {
		return r.setupG711LPCM(desc, g711Media, g711Forma, demux)
	}

	enc, err := newPCMAACEncoder(g711Forma.SampleRate)
	if err != nil {
		return fmt.Errorf("aac encoder for g711: %w", err)
	}
	audioTrack := r.addTrack(uint32(g711Forma.SampleRate), mpeg4AudioTrackCodec(g711Forma.SampleRate))
	g711Dec, err := g711Forma.CreateDecoder()
	if err != nil {
		return fmt.Errorf("g711 decoder: %w", err)
	}
	if _, err = r.client.Setup(desc.BaseURL, g711Media, 0, 0); err != nil {
		return fmt.Errorf("g711 setup: %w", err)
	}
	law := "A-law"
	if g711Forma.MULaw {
		law = "mu-law"
	}
	r.Logf("audio track: G711 %s %d Hz -> AAC-LC", law, g711Forma.ClockRate())

	mulaw := g711Forma.MULaw
	r.wireAudio(audioTrack, g711Media, g711Forma, demux, func(pkt *rtp.Packet, pts int64) []*sample {
		payload, err := g711Dec.Decode(pkt)
		if err != nil {
			r.Logf("g711 rtp decode: %v", err)
			return nil
		}
		samples, err := enc.feed(decodeG711Samples(payload, mulaw), pts, time.Now())
		if err != nil {
			r.Logf("g711->aac encode: %v", err)
			return nil
		}
		return samples
	})
	return nil
}

// setupG711LPCM is the legacy representation for unusual G711 tracks (stereo
// or a sample rate the native AAC-LC encoder does not support). Such audio is
// still recorded, but not MSE-playable.
func (r *Recorder) setupG711LPCM(desc *description.Session, g711Media *description.Media, g711Forma *format.G711, demux bool) error {
	audioTrack := r.addTrack(uint32(g711Forma.ClockRate()), &mcodecs.LPCM{
		LittleEndian: false,
		BitDepth:     16,
		SampleRate:   g711Forma.SampleRate,
		ChannelCount: g711Forma.ChannelCount,
	})
	g711Dec, err := g711Forma.CreateDecoder()
	if err != nil {
		return fmt.Errorf("g711 decoder: %w", err)
	}
	if _, err = r.client.Setup(desc.BaseURL, g711Media, 0, 0); err != nil {
		return fmt.Errorf("g711 setup: %w", err)
	}
	law := "A-law"
	if g711Forma.MULaw {
		law = "mu-law"
	}
	r.Logf("audio track: G711 %s %d Hz -> LPCM", law, g711Forma.ClockRate())

	mulaw := g711Forma.MULaw
	r.wireAudio(audioTrack, g711Media, g711Forma, demux, func(pkt *rtp.Packet, pts int64) []*sample {
		enc, err := g711Dec.Decode(pkt)
		if err != nil {
			r.Logf("g711 rtp decode: %v", err)
			return nil
		}
		var lpcm []byte
		if mulaw {
			var m g711.Mulaw
			m.Unmarshal(enc)
			lpcm = m
		} else {
			var a g711.Alaw
			a.Unmarshal(enc)
			lpcm = a
		}
		return []*sample{{
			Sample: &fmp4.Sample{Payload: lpcm},
			dts:    pts,
			ntp:    time.Now(),
		}}
	})
	return nil
}

// wireAudio registers the RTP-callback envelope shared by every audio codec:
// raw OnRTP passthrough, the relay-only short-circuit (!demux), PTS extraction,
// and the mu-guarded write. decode turns one packet into zero or more samples
// (nil on a decode error it already logged); they are written to the track
// under r.mu. Until the first video keyframe audio is dropped, so a session
// starts on video; but if none comes within maxSampleGap the camera is sending
// audio only, and that audio is recorded — a camera whose video is down can
// still be heard — as long as the init can describe the video track (its
// parameter sets are known).
func (r *Recorder) wireAudio(t *recTrack, media *description.Media, forma format.Format, demux bool, decode func(pkt *rtp.Packet, pts int64) []*sample) {
	r.client.OnPacketRTP(media, forma, func(pkt *rtp.Packet) {
		if r.OnRTP != nil {
			r.OnRTP(media, pkt)
		}
		if !demux {
			return
		}
		pts, ok := r.client.PacketPTS(media, pkt)
		if !ok {
			return
		}
		samples := decode(pkt, pts)
		if len(samples) == 0 {
			return
		}
		r.lastAudioNano.Store(time.Now().UnixNano()) // the watchdog keeps an audio-only session
		r.mu.Lock()
		if r.videoStarted || r.audioOnly() {
			for _, s := range samples {
				t.write(s)
			}
		}
		r.mu.Unlock()
	})
}

// audioOnly reports whether audio may be recorded without video: the session
// has been playing for longer than a stall without a video picture, and the
// init can describe the video track. Caller must hold r.mu.
func (r *Recorder) audioOnly() bool {
	if r.connStart.IsZero() || !r.videoParamsKnown() {
		return false
	}
	since := time.Since(r.connStart)
	if r.videoStarted {
		since = time.Since(time.Unix(0, r.lastVideoNano.Load()))
	}
	return since > maxSampleGap
}

// videoParamsKnown reports whether the video track's parameter sets are known
// (from the SDP or a keyframe seen earlier), i.e. whether a segment's init can
// be written before the first video sample. Caller must hold r.mu.
func (r *Recorder) videoParamsKnown() bool {
	switch {
	case r.videoCodec != nil:
		return r.videoCodec.SPS != nil && r.videoCodec.PPS != nil
	case r.videoCodecH265 != nil:
		return r.videoCodecH265.VPS != nil && r.videoCodecH265.SPS != nil && r.videoCodecH265.PPS != nil
	}
	return false
}

// maxReorderBack is how far back a frame's PTS may fall behind the previous
// frame's for that to be B-frame reordering (a handful of frames). Further back
// is a time-base discontinuity (camera clock reset), not reordering.
const maxReorderBack = time.Second

// videoDecodeTime returns the decode time of a video access unit with
// presentation time pts (track clock), or false when the AU must be dropped.
// Video starts on a random-access AU. With DTSFromPTS, DTS = PTS until the
// stream shows reordering (see Recorder.DTSFromPTS); then, or without it, the
// codec's DTS extractor (built by newExtractor) decides. Caller must hold r.mu.
func (r *Recorder) videoDecodeTime(t *recTrack, au [][]byte, pts int64, randomAccess bool, newExtractor func() videoDTS) (int64, bool) {
	if !r.reordering {
		if !r.videoStarted {
			if !randomAccess {
				return 0, false // wait for the first keyframe
			}
			r.videoStarted = true
		}
		if r.hasLastPTS && pts < r.lastPTS {
			back := timestampToDuration(r.lastPTS-pts, int(t.clockRate))
			if back > maxReorderBack {
				// The camera's clock went back: not reordering. End the
				// segment and start over on the next keyframe in the new time
				// base, dropping the frame held for lookahead (it belongs to
				// the old one) and the stream-clock anchor.
				r.Logf("video clock went back %s, resyncing", back.Round(time.Millisecond))
				if r.currentSegment != nil {
					if err := r.currentSegment.close(); err != nil {
						r.Logf("segment close on clock jump: %v", err)
					}
					r.currentSegment = nil
				}
				r.resyncKeyframe = true
				t.nextSample = nil
				t.startInitialized = false
				r.hasLastPTS = false
				if !randomAccess {
					r.videoStarted = false
					return 0, false
				}
			} else {
				// A frame shown before one decoded earlier: B-frames. Hand
				// over to the extractor on the next keyframe. Only video is
				// dropped meanwhile (at most a GOP, once per session); the
				// segment and its audio go on.
				r.Logf("video reorders frames (B-frames): taking DTS from the extractor")
				r.reordering = true
				r.dtsExtractor = nil
				return 0, false
			}
		}
		r.lastPTS = pts
		r.hasLastPTS = true
		return pts, true
	}

	if r.dtsExtractor == nil {
		if !randomAccess {
			return 0, false // wait for the first keyframe
		}
		r.dtsExtractor = newExtractor()
		r.videoStarted = true
	}
	dts, err := r.dtsExtractor.Extract(au, pts)
	if err != nil {
		// reset so the extractor recovers on the next keyframe instead of
		// staying in a bad state (e.g. after packet loss / reordering).
		r.Logf("dts extract: %v (resetting)", err)
		r.dtsExtractor = nil
		return 0, false
	}
	return dts, true
}

// h264RandomAccess reports whether an access unit is a random access point.
// It guards h264.IsRandomAccess against empty NALUs (the depacketizer can
// leave one when a packet carried no payload), which would index an empty
// slice; an AU with an empty NALU is treated as non-random-access, the safe
// side (it waits for the next keyframe rather than starting a segment on a
// frame it cannot validate).
func h264RandomAccess(au [][]byte) bool {
	for _, nalu := range au {
		if len(nalu) == 0 {
			return false
		}
	}
	return h264.IsRandomAccess(au)
}

// processH264 turns an access unit into a sample and feeds it to the video track.
// Caller must hold r.mu.
func (r *Recorder) processH264(t *recTrack, au [][]byte, pts int64, ntp time.Time) {
	hasSPS, hasPPS, hasVCL := false, false, false
	for _, nalu := range au {
		if len(nalu) == 0 {
			continue
		}
		typ := h264.NALUType(nalu[0] & 0x1F)
		switch typ {
		case h264.NALUTypeSPS:
			hasSPS = true
			if !bytes.Equal(r.videoCodec.SPS, nalu) {
				r.videoCodec.SPS = nalu
			}
		case h264.NALUTypePPS:
			hasPPS = true
			if !bytes.Equal(r.videoCodec.PPS, nalu) {
				r.videoCodec.PPS = nalu
			}
		}
		if typ >= 1 && typ <= 5 {
			hasVCL = true
		}
	}

	// An IDR is a random access point, and so is an I-slice preceded by a
	// recovery-point SEI: some cameras never emit IDR, and treating those
	// streams as non-random-access would wait forever for a keyframe (and
	// never inject SPS/PPS). h264.IsRandomAccess handles both; the fMP4
	// sample's IsNonSyncSample must use the same classification.
	randomAccess := h264RandomAccess(au)

	// RTSP delivers SPS/PPS out-of-band (SDP); inject them into keyframe AUs.
	if randomAccess {
		var prefix [][]byte
		if !hasSPS && r.videoCodec.SPS != nil {
			prefix = append(prefix, r.videoCodec.SPS)
		}
		if !hasPPS && r.videoCodec.PPS != nil {
			prefix = append(prefix, r.videoCodec.PPS)
		}
		if prefix != nil {
			au = append(prefix, au...)
		}
	}

	// AUs without a coded slice (params/SEI/AUD only) carry no picture.
	if !hasVCL {
		return
	}
	// Feed the media watchdog with coded pictures, not RTP packets: a camera
	// that keeps the session alive with keep-alives but stops sending video
	// would otherwise never trip it. Fed before the keyframe/DTS gates below,
	// so waiting for an IDR (long GOP, extractor reset) is not a stall.
	r.lastVideoNano.Store(time.Now().UnixNano())
	if randomAccess {
		r.lastKeyframeNano.Store(time.Now().UnixNano())
	}

	dts, ok := r.videoDecodeTime(t, au, pts, randomAccess, func() videoDTS {
		ex := &h264.DTSExtractor{}
		ex.Initialize()
		return ex
	})
	if !ok {
		return
	}

	avcc, err := h264.AVCC(au).Marshal()
	if err != nil {
		r.Logf("marshal h264: %v", err)
		return
	}
	s := fmp4.Sample{
		PTSOffset:       int32(pts - dts),
		IsNonSyncSample: !randomAccess,
		Payload:         avcc,
	}
	r.lastFrameNano.Store(time.Now().UnixNano())
	t.write(&sample{Sample: &s, dts: dts, ntp: ntp})
}

// processH265 turns an H265 access unit into a sample and feeds it to the video
// track. Parallel to processH264: the differences are the NALU type encoding
// (6-bit type in bits 1..6 of the first byte), the extra VPS parameter set, the
// VCL type range (0..31), and the h265 DTS extractor / IsRandomAccess helpers.
// Caller must hold r.mu.
func (r *Recorder) processH265(t *recTrack, au [][]byte, pts int64, ntp time.Time) {
	hasVPS, hasSPS, hasPPS, hasVCL := false, false, false, false
	for _, nalu := range au {
		if len(nalu) == 0 {
			continue
		}
		typ := h265.NALUType((nalu[0] >> 1) & 0b111111)
		switch typ {
		case h265.NALUType_VPS_NUT:
			hasVPS = true
			if !bytes.Equal(r.videoCodecH265.VPS, nalu) {
				r.videoCodecH265.VPS = nalu
			}
		case h265.NALUType_SPS_NUT:
			hasSPS = true
			if !bytes.Equal(r.videoCodecH265.SPS, nalu) {
				r.videoCodecH265.SPS = nalu
			}
		case h265.NALUType_PPS_NUT:
			hasPPS = true
			if !bytes.Equal(r.videoCodecH265.PPS, nalu) {
				r.videoCodecH265.PPS = nalu
			}
		}
		if typ <= 31 { // VCL NAL unit types are 0..31
			hasVCL = true
		}
	}

	// IDR_W_RADL / IDR_N_LP / CRA_NUT — the AUs a decoder can seek to.
	randomAccess := h265.IsRandomAccess(au)

	// RTSP delivers VPS/SPS/PPS out-of-band (SDP); inject them into random-access
	// AUs, same rationale as the H264 SPS/PPS injection.
	if randomAccess {
		var prefix [][]byte
		if !hasVPS && r.videoCodecH265.VPS != nil {
			prefix = append(prefix, r.videoCodecH265.VPS)
		}
		if !hasSPS && r.videoCodecH265.SPS != nil {
			prefix = append(prefix, r.videoCodecH265.SPS)
		}
		if !hasPPS && r.videoCodecH265.PPS != nil {
			prefix = append(prefix, r.videoCodecH265.PPS)
		}
		if prefix != nil {
			au = append(prefix, au...)
		}
	}

	// AUs without a coded slice (params/SEI/AUD only) carry no picture.
	if !hasVCL {
		return
	}
	r.lastVideoNano.Store(time.Now().UnixNano()) // see processH264
	if randomAccess {
		r.lastKeyframeNano.Store(time.Now().UnixNano())
	}

	dts, ok := r.videoDecodeTime(t, au, pts, randomAccess, func() videoDTS {
		ex := &h265.DTSExtractor{}
		ex.Initialize()
		return ex
	})
	if !ok {
		return
	}

	avcc, err := h264.AVCC(au).Marshal()
	if err != nil {
		r.Logf("marshal h265: %v", err)
		return
	}
	s := fmp4.Sample{
		PTSOffset:       int32(pts - dts),
		IsNonSyncSample: !randomAccess,
		Payload:         avcc,
	}
	r.lastFrameNano.Store(time.Now().UnixNano())
	t.write(&sample{Sample: &s, dts: dts, ntp: ntp})
}
