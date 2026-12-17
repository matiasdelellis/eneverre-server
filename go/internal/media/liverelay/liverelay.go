// Package liverelay re-serves live camera streams over RTSP to many clients,
// so viewers connect to this server instead of the cameras. It is a pure RTP
// passthrough (no decode, no remux): the recorder forwards each incoming RTP
// packet to a gortsplib ServerStream, which fans it out to readers.
//
// The relay is multi-path: one listen address serves N cameras, each published
// under its own path (the camera id). Readers connect to
// rtsp://host:port/<id>/<exp>.<sig>; Authorize validates the signed token and
// returns the camera id used to find the stream.
package liverelay

import (
	"net"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
	"github.com/pion/rtp"
)

// relayWriteQueueSize is a power-of-two gortsplib Server write-queue size.
// The default (256 packets) is smaller than a full 2 s GOP, so an uncached
// replay or the first burst to a new reader would overflow the queue. 4096
// fits maxGOPCachePackets (2048) plus live packets while the writer starts.
const relayWriteQueueSize = 4096

type pendingReader struct {
	allowed map[*description.Media]struct{}
}

type relaySource struct {
	// mu serializes this camera's cache update, live fan-out and cached-GOP
	// replay. It is per source (not global) so one camera replaying a large GOP
	// to a joining reader cannot stall the RTP forwarding of every other
	// camera.
	mu      sync.Mutex
	closed  bool
	stream  *gortsplib.ServerStream
	gop     *gopCache
	pending map[*gortsplib.ServerSession]pendingReader
}

// Relay is an RTSP server that republishes many live sources to many readers,
// one path per source.
type Relay struct {
	Address string // e.g. ":8554"
	// OS socket buffer sizes for RTSP UDP readers/writers, in bytes; 0 keeps
	// the OS default. The write side matters when many readers share a
	// high-bitrate stream.
	UDPReadBufferSize  int
	UDPWriteBufferSize int
	// GOPCache enables replaying the camera's current GOP to a new RTSP reader
	// (see WritePacketRTP / OnPlay). Default false in a zero Relay; the engine
	// sets it from [media]. GOPCacheMaxBytes bounds the cache per camera
	// (0 = 8 MiB).
	GOPCache         bool
	GOPCacheMaxBytes int
	// Authorize, when set, validates the request path and returns the stream
	// path (camera id). The expected public form is <id>/<exp>.<sig>. A nil
	// callback leaves the relay open (tests/integrated trusted setups).
	Authorize func(path string) (streamPath string, ok bool)
	// OnAuthFailure, when set, receives a rejected path: the peer IP, an empty
	// username (the relay uses path tokens, not RTSP credentials) and the
	// camera id only — never the token.
	OnAuthFailure func(ip, user, path string)
	// OnReaderPlay, when set, is called with the camera id whenever an
	// authorized reader sends PLAY. The engine uses it to ask the camera for a
	// fresh keyframe (RTCP PLI/FIR) so the new reader starts decoding without
	// waiting for the camera's next scheduled GOP boundary.
	OnReaderPlay func(path string)
	Logf         func(string, ...any)

	srv     *gortsplib.Server
	mu      sync.RWMutex // guards sources map only
	sources map[string]*relaySource
}

// Initialize starts the RTSP server.
func (r *Relay) Initialize() error {
	if r.Logf == nil {
		r.Logf = func(string, ...any) {}
	}
	r.sources = map[string]*relaySource{}
	r.srv = &gortsplib.Server{
		Handler:            r,
		RTSPAddress:        r.Address,
		UDPReadBufferSize:  r.UDPReadBufferSize,
		UDPWriteBufferSize: r.UDPWriteBufferSize,
		WriteQueueSize:     relayWriteQueueSize,
	}
	if err := r.srv.Start(); err != nil {
		return err
	}
	auth := "no auth"
	if r.Authorize != nil {
		auth = "signed path token"
	}
	r.Logf("RTSP relay listening on %s (%s, gop_cache=%v)", r.Address, auth, r.GOPCache)
	return nil
}

// Close stops the server and drops all streams.
func (r *Relay) Close() {
	r.mu.Lock()
	old := make([]*relaySource, 0, len(r.sources))
	for p, src := range r.sources {
		old = append(old, src)
		delete(r.sources, p)
	}
	r.mu.Unlock()
	closeSources(old)
	if r.srv != nil {
		r.srv.Close()
	}
}

func closeSources(sources []*relaySource) {
	for _, src := range sources {
		src.mu.Lock()
		src.closed = true
		src.mu.Unlock()
		src.stream.Close()
	}
}

// SetSource creates (or replaces) the served stream for a path from a source
// description. Called by a recorder whenever it (re)connects to its camera.
func (r *Relay) SetSource(path string, desc *description.Session) error {
	path = normalize(path)
	promoteH264PacketizationMode(desc)
	st := &gortsplib.ServerStream{Server: r.srv, Desc: desc}
	if err := st.Initialize(); err != nil {
		return err
	}
	src := &relaySource{stream: st}
	if r.GOPCache {
		src.gop = newGOPCache(desc, r.GOPCacheMaxBytes)
		if src.gop != nil {
			src.pending = make(map[*gortsplib.ServerSession]pendingReader)
		}
	}
	r.mu.Lock()
	old := r.sources[path]
	r.sources[path] = src
	r.mu.Unlock()
	if old != nil {
		closeSources([]*relaySource{old})
	}
	r.Logf("live source ready: %s (%d media(s), gop_cache=%v)", path, len(desc.Medias), src.gop != nil)
	return nil
}

// promoteH264PacketizationMode rewrites any H264 format advertising
// packetization-mode=0 to mode 1, in place, before the description reaches the
// ServerStream. gortsplib's server refuses to serve mode 0
// (ErrServerH264PacketizationMode0), which would fail SetSource and take the
// whole camera down. Many cameras (notably Hikvision/Dahua) advertise mode 0 in
// their SDP yet actually send fragmented FU-A packets — i.e. mode 1 behaviour.
// Mode 1 is a strict superset of mode 0 (it also allows single NAL units and
// STAP-A), so promoting it is always safe: the RTP is passed through untouched
// and readers just see a more permissive SDP.
//
// The format is mutated in place rather than cloned on purpose: the ServerStream
// routes writes by *description.Media pointer identity (st.medias is keyed by
// the pointer), and the recorder forwards packets with the same Media pointer it
// passed here via WritePacketRTP. Cloning the media would break that routing and
// silently drop every packet. Changing only PacketizationMode is harmless to the
// recorder, whose H264 decoder accepts FU-A/STAP-A/single-NAL regardless of mode.
func promoteH264PacketizationMode(desc *description.Session) {
	for _, medi := range desc.Medias {
		for _, forma := range medi.Formats {
			if h264, ok := forma.(*format.H264); ok && h264.PacketizationMode == 0 {
				h264.PacketizationMode = 1
			}
		}
	}
}

// ClearSource drops the stream for a path (camera disconnected). Readers get
// closed.
func (r *Relay) ClearSource(path string) {
	path = normalize(path)
	r.mu.Lock()
	src := r.sources[path]
	delete(r.sources, path)
	r.mu.Unlock()
	if src != nil {
		closeSources([]*relaySource{src})
	}
}

// WritePacketRTP forwards one packet to readers of a path. When the GOP cache
// is enabled it also updates the cached GOP. A reader that was just replayed
// the cached GOP may not be marked active by gortsplib yet (OnPlay runs before
// the reader activation); such pending readers receive the packet directly so
// no packet falls into the replay-to-live gap. The caller must hold no Relay
// locks.
func (r *Relay) WritePacketRTP(path string, media *description.Media, pkt *rtp.Packet) {
	path = normalize(path)
	src := r.source(path)
	if src == nil {
		return
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	if src.closed {
		return
	}
	if src.gop != nil {
		src.gop.observe(media, pkt, r.Logf)
	}
	if len(src.pending) == 0 {
		_ = src.stream.WritePacketRTP(media, pkt)
		return
	}

	type pendingCheck struct {
		sess    *gortsplib.ServerSession
		before  uint64
		allowed bool
	}
	checks := make([]pendingCheck, 0, len(src.pending))
	for sess, pr := range src.pending {
		_, ok := pr.allowed[media]
		var before uint64
		if ok {
			before = sessionOutboundRTP(sess)
		}
		checks = append(checks, pendingCheck{sess: sess, before: before, allowed: ok})
	}
	_ = src.stream.WritePacketRTP(media, pkt)
	ntp := time.Now()
	for _, c := range checks {
		if !c.allowed {
			continue
		}
		if sessionOutboundRTP(c.sess) > c.before {
			delete(src.pending, c.sess)
			continue
		}
		cp := *pkt
		_ = c.sess.WritePacketRTPWithNTP(media, &cp, ntp)
	}
}

func sessionOutboundRTP(s *gortsplib.ServerSession) uint64 {
	st := s.Stats()
	if st == nil {
		return 0
	}
	return st.OutboundRTPPackets
}

func (r *Relay) source(path string) *relaySource {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.sources[normalize(path)]
}

// replayCachedGOP queues the current GOP to sess before live delivery starts.
// It returns true when a cached GOP was queued; the caller then registers sess
// as pending so live packets that arrive before gortsplib marks the reader
// active are queued directly after the cached GOP.
func (r *Relay) replayCachedGOP(path string, sess *gortsplib.ServerSession) bool {
	if sess == nil || sess.State() == gortsplib.ServerSessionStatePlay {
		return false
	}
	allowed := make(map[*description.Media]struct{})
	for _, m := range sess.Medias() {
		allowed[m] = struct{}{}
	}
	if len(allowed) == 0 {
		return false
	}

	src := r.source(path)
	if src == nil {
		return false
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	if src.closed || sess.Stream() != src.stream {
		return false
	}
	if src.gop == nil || !src.gop.valid || len(src.gop.entries) == 0 {
		return false
	}
	start := time.Now()
	ntp := start
	sent := 0
	var firstErr error
	for _, e := range src.gop.entries {
		if _, ok := allowed[e.media]; !ok {
			continue
		}
		pkt := e.pkt
		if err := sess.WritePacketRTPWithNTP(e.media, &pkt, ntp); err != nil {
			firstErr = err
			break
		}
		sent++
	}
	if sent == 0 {
		return false
	}
	if firstErr != nil {
		r.Logf("live relay %s: GOP replay stopped after %d packets: %v", path, sent, firstErr)
		return false
	}
	src.pending[sess] = pendingReader{allowed: allowed}
	r.Logf("live relay %s: replayed %d cached RTP packets in %s",
		path, sent, time.Since(start).Round(time.Millisecond))
	return true
}

// authorize validates the request path and returns the camera stream path.
// The public path is <camera-id>/<exp>.<sig>; only the camera id is used for
// stream lookup and logging.
func (r *Relay) authorize(conn *gortsplib.ServerConn, path string) (string, bool) {
	p := normalize(path)
	if r.Authorize == nil {
		return p, true
	}
	cam, ok := r.Authorize(p)
	if !ok {
		r.reportAuthFailure(conn, p)
		return "", false
	}
	return normalize(cam), true
}

// reportAuthFailure forwards a rejected path to OnAuthFailure. The token is
// stripped: only the camera id (the first segment) reaches the security log.
func (r *Relay) reportAuthFailure(conn *gortsplib.ServerConn, path string) {
	if r.OnAuthFailure == nil {
		return
	}
	ip := ""
	if nc := conn.NetConn(); nc != nil {
		if host, _, err := net.SplitHostPort(nc.RemoteAddr().String()); err == nil {
			ip = host
		}
	}
	r.OnAuthFailure(ip, "", relayLogPath(path))
}

// relayLogPath returns the camera id part of a public path (<id>/<token>),
// never the token. A path with no second segment is malformed and logs no
// path at all, so a request that accidentally puts a token alone in the path
// cannot leak it into the security log.
func relayLogPath(path string) string {
	p := normalize(path)
	i := strings.IndexByte(p, '/')
	if i <= 0 {
		return ""
	}
	return p[:i]
}

// normalize strips the leading slash gortsplib includes in ctx.Path so callers
// can pass either "cam" or "/cam" and match what readers request.
func normalize(path string) string { return strings.TrimPrefix(path, "/") }

// --- ServerHandler (read-only) ---

// OnConnOpen implements the handler.
func (r *Relay) OnConnOpen(_ *gortsplib.ServerHandlerOnConnOpenCtx) {}

// OnConnClose implements the handler.
func (r *Relay) OnConnClose(_ *gortsplib.ServerHandlerOnConnCloseCtx) {}

// OnSessionOpen implements the handler.
func (r *Relay) OnSessionOpen(_ *gortsplib.ServerHandlerOnSessionOpenCtx) {}

// OnSessionClose implements the handler. Drop a pending replay so a closed
// session cannot be written to by the live fallback.
func (r *Relay) OnSessionClose(ctx *gortsplib.ServerHandlerOnSessionCloseCtx) {
	r.mu.RLock()
	sources := make([]*relaySource, 0, len(r.sources))
	for _, src := range r.sources {
		sources = append(sources, src)
	}
	r.mu.RUnlock()
	for _, src := range sources {
		src.mu.Lock()
		delete(src.pending, ctx.Session)
		src.mu.Unlock()
	}
}

// OnDescribe implements the handler.
func (r *Relay) OnDescribe(ctx *gortsplib.ServerHandlerOnDescribeCtx) (
	*base.Response, *gortsplib.ServerStream, error,
) {
	streamPath, ok := r.authorize(ctx.Conn, ctx.Path)
	if !ok {
		return &base.Response{StatusCode: base.StatusUnauthorized}, nil, liberrors.ErrServerAuth{}
	}
	src := r.source(streamPath)
	if src == nil {
		return &base.Response{StatusCode: base.StatusNotFound}, nil, nil
	}
	return &base.Response{StatusCode: base.StatusOK}, src.stream, nil
}

// OnSetup implements the handler.
func (r *Relay) OnSetup(ctx *gortsplib.ServerHandlerOnSetupCtx) (
	*base.Response, *gortsplib.ServerStream, error,
) {
	streamPath, ok := r.authorize(ctx.Conn, ctx.Path)
	if !ok {
		return &base.Response{StatusCode: base.StatusUnauthorized}, nil, liberrors.ErrServerAuth{}
	}
	src := r.source(streamPath)
	if src == nil {
		return &base.Response{StatusCode: base.StatusNotFound}, nil, nil
	}
	return &base.Response{StatusCode: base.StatusOK}, src.stream, nil
}

// OnPlay implements the handler.
func (r *Relay) OnPlay(ctx *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	streamPath, ok := r.authorize(ctx.Conn, ctx.Path)
	if !ok {
		return &base.Response{StatusCode: base.StatusUnauthorized}, liberrors.ErrServerAuth{}
	}
	if r.source(streamPath) == nil {
		return &base.Response{StatusCode: base.StatusNotFound}, nil
	}
	// Queue the current GOP first: the new reader then starts decoding from
	// its IDR instead of waiting for the camera's next scheduled keyframe.
	r.replayCachedGOP(streamPath, ctx.Session)
	if r.OnReaderPlay != nil {
		r.OnReaderPlay(streamPath)
	}
	return &base.Response{StatusCode: base.StatusOK}, nil
}
