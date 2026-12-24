package media

import (
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"

	"eneverre/internal/media/recorder"
)

// healthWindow is how far back a camera's outages are remembered.
const healthWindow = 24 * time.Hour

// maxOutages bounds the memory a constantly flapping camera can use. Past it
// the oldest outages are forgotten and the figures cover a shorter span, which
// CameraHealth.Since reflects.
const maxOutages = 10000

// Drop causes, as reported by the API. Codes instead of the raw error because
// that carries addresses, and /api/status is readable by monitor accounts.
const (
	CauseClosed      = "closed"      // the camera (or its network) cut the connection
	CauseStalled     = "stalled"     // connected but no usable video; the watchdog reconnected
	CauseTimeout     = "timeout"     // no answer in time
	CauseUnreachable = "unreachable" // could not connect at all
	CauseAuth        = "auth"        // credentials rejected
	CauseNotFound    = "not_found"   // the stream path does not exist
	CauseCodec       = "codec"       // no supported video codec
	CauseProtocol    = "protocol"    // anything else: corrupt or unexpected RTSP data
)

// dropCause classifies the error that ended (or prevented) a session.
func dropCause(err error) string {
	var status liberrors.ErrClientBadStatusCode
	var opErr *net.OpError
	var netErr net.Error
	switch {
	case err == nil, errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return CauseClosed
	case errors.Is(err, recorder.ErrNoSupportedVideo):
		return CauseCodec
	case errors.As(err, new(liberrors.ErrClientTerminated)):
		// Only the watchdog closes a session here: a pause or a shutdown is
		// filtered out before the cause is looked at.
		return CauseStalled
	case errors.As(err, &status):
		switch status.Code {
		case base.StatusUnauthorized, base.StatusForbidden:
			return CauseAuth
		case base.StatusNotFound:
			return CauseNotFound
		}
		return CauseProtocol
	case errors.As(err, new(liberrors.ErrClientTCPTimeout)),
		errors.As(err, new(liberrors.ErrClientUDPTimeout)),
		errors.As(err, new(liberrors.ErrClientRequestTimedOut)),
		errors.As(err, &netErr) && netErr.Timeout():
		return CauseTimeout
	case errors.As(err, &opErr):
		// By operation rather than errno, which differs across platforms.
		if opErr.Op == "dial" {
			return CauseUnreachable
		}
		return CauseClosed
	}
	return CauseProtocol
}

// CameraHealth summarizes a camera's outages over the last 24 hours, or since
// Since when that is more recent (the history is kept in memory only).
type CameraHealth struct {
	Since     time.Time
	Drops     int           // outages, including one in progress
	Downtime  time.Duration // total time without video in them
	Down      bool          // an outage is in progress
	LastDrop  time.Time     // start of the latest outage; zero when none
	LastCause string        // its cause
}

type outage struct {
	start, end time.Time // end is zero while in progress
	cause      string
}

// healthLog records when a camera stopped and resumed delivering video. A
// deliberate pause (privacy, schedule) is not an outage.
type healthLog struct {
	mu      sync.Mutex
	since   time.Time
	outages []outage // oldest first
}

func newHealthLog(now time.Time) *healthLog { return &healthLog{since: now} }

// down records that the camera is without video since start. While an outage is
// in progress, further failures belong to it and only update its cause.
func (h *healthLog) down(start time.Time, cause string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := len(h.outages); n > 0 && h.outages[n-1].end.IsZero() {
		h.outages[n-1].cause = cause
		return
	}
	if len(h.outages) >= maxOutages {
		h.since = h.outages[0].end
		h.outages = h.outages[1:]
	}
	h.outages = append(h.outages, outage{start: start, cause: cause})
}

// up ends the outage in progress, if any: video is back, or the camera was
// paused on purpose.
func (h *healthLog) up(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := len(h.outages); n > 0 && h.outages[n-1].end.IsZero() {
		h.outages[n-1].end = now
	}
}

func (h *healthLog) snapshot(now time.Time) CameraHealth {
	h.mu.Lock()
	defer h.mu.Unlock()
	from := now.Add(-healthWindow)
	old := 0
	for old < len(h.outages) && !h.outages[old].end.IsZero() && !h.outages[old].end.After(from) {
		old++
	}
	h.outages = h.outages[old:]
	if h.since.Before(from) {
		h.since = from
	}
	out := CameraHealth{Since: h.since, Drops: len(h.outages)}
	for _, o := range h.outages {
		start, end := o.start, o.end
		if end.IsZero() {
			end = now
			out.Down = true
		}
		if start.Before(from) {
			start = from
		}
		out.Downtime += max(end.Sub(start), 0)
		out.LastDrop, out.LastCause = o.start, o.cause
	}
	return out
}
