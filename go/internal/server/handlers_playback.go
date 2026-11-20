package server

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"eneverre/internal/auth"
	"eneverre/internal/camera"
	"eneverre/internal/mediaauth"
	"eneverre/internal/timeutil"
)

func parseISOTime(ts string) (time.Time, error) {
	if t, ok := timeutil.ParseISO(ts); ok {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("invalid iso %q", ts)
}

// maxRecordingListSpan caps the window a recordings list/gaps/HLS-playlist
// request may cover. Without it an unbounded (or multi-year) range would
// materialize the camera's whole segment index into memory — with 60s
// segments a single year is already ~525k rows, repeatable by any logged-in
// user. The UI pages in 24h chunks and the HLS scrubber loads 1h windows,
// so 7 days is generous headroom for legitimate clients.
const maxRecordingListSpan = 7 * 24 * time.Hour

// boundRange parses and validates the start/end window shared by the
// recordings list, gaps and HLS playlist endpoints. Both bounds are
// required, end must be after start, and the span is capped. The returned
// status is 0 on success; otherwise it carries the HTTP status and detail
// the caller must answer with (missing/span violations are 422, unparseable
// timestamps keep the historical 400).
func boundRange(q url.Values) (from, to time.Time, status int, detail string) {
	start, end := q.Get("start"), q.Get("end")
	if start == "" || end == "" {
		return from, to, http.StatusUnprocessableEntity, "start and end are required"
	}
	var err1, err2 error
	from, err1 = parseISOTime(start)
	to, err2 = parseISOTime(end)
	if err1 != nil || err2 != nil {
		return from, to, http.StatusBadRequest, "invalid start/end timestamp"
	}
	if !to.After(from) {
		return from, to, http.StatusUnprocessableEntity, "end must be after start"
	}
	if to.Sub(from) > maxRecordingListSpan {
		return from, to, http.StatusUnprocessableEntity,
			fmt.Sprintf("time range exceeds the %s limit", maxRecordingListSpan)
	}
	return from, to, 0, ""
}

func (a *App) handlePlaybackList(w http.ResponseWriter, r *http.Request) {
	cam := a.playbackGate(w, r)
	if cam == nil {
		return
	}
	from, to, status, detail := boundRange(r.URL.Query())
	if status != 0 {
		httpError(w, status, detail)
		return
	}
	segs, err := a.engine.Index().Range(cam.ID, &from, &to)
	if err != nil {
		slog.Error("playback list failed", "camera", cam.ID, "err", err)
		httpError(w, http.StatusInternalServerError, "Could not read recordings")
		return
	}
	out := make([]map[string]any, 0, len(segs))
	for _, s := range segs {
		item := map[string]any{
			"start":    s.Start.UTC().Format(time.RFC3339Nano),
			"duration": s.Duration,
		}
		// Where the video lies in the segment: a camera can keep sending
		// audio while its video is down. Omitted while not yet measured
		// (segments recorded by an older version, until the backfill).
		if s.Video != nil {
			item["video_start"] = s.Video.Start
			item["video_duration"] = s.Video.Duration
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, out)
}

// handleRecordingPaths lists the camera ids that have at least one recorded
// segment in the index. Useful for a client that only browses recordings.
// Returns a plain JSON array of strings ([] when empty). Requires the embedded
// engine in recording mode.
func (a *App) handleRecordingPaths(w http.ResponseWriter, r *http.Request) {
	if a.engine == nil || !a.engine.RecordingEnabled() {
		httpError(w, http.StatusNotFound, "Not Found")
		return
	}
	u := a.requireCapability(w, r, auth.CapRecordingsRead)
	if u == nil {
		return
	}
	paths, err := a.engine.Index().Paths()
	if err != nil {
		slog.Error("recording paths query failed", "err", err)
		httpError(w, http.StatusInternalServerError, "Could not read recordings")
		return
	}
	visible := make([]string, 0, len(paths))
	for _, path := range paths {
		if a.canAccessCamera(u, path) {
			visible = append(visible, path)
		}
	}
	writeJSON(w, http.StatusOK, visible)
}

// handlePlaybackTimeline reports the recorded extent of a camera: first start,
// last end, and segment count. Requires the embedded engine; start/end are null
// when there are no recordings.
func (a *App) handlePlaybackTimeline(w http.ResponseWriter, r *http.Request) {
	cam := a.playbackGate(w, r)
	if cam == nil {
		return
	}
	tl, err := a.engine.Index().Timeline(cam.ID)
	if err != nil {
		slog.Error("playback timeline failed", "camera", cam.ID, "err", err)
		httpError(w, http.StatusInternalServerError, "Could not read recordings")
		return
	}
	resp := map[string]any{"count": tl.Count, "start": nil, "end": nil}
	if tl.Count > 0 {
		resp["start"] = tl.Start.UTC().Format(time.RFC3339Nano)
		resp["end"] = tl.End.UTC().Format(time.RFC3339Nano)
	}
	writeJSON(w, http.StatusOK, resp)
}

// handlePlaybackGaps reports coverage gaps (interruptions longer than 1s
// between consecutive segments) for a camera, bounded by start/end (both
// required — an unbounded scan would walk the whole segment history).
// Requires the embedded engine.
func (a *App) handlePlaybackGaps(w http.ResponseWriter, r *http.Request) {
	cam := a.playbackGate(w, r)
	if cam == nil {
		return
	}
	from, to, status, detail := boundRange(r.URL.Query())
	if status != 0 {
		httpError(w, status, detail)
		return
	}
	gaps, err := a.engine.Index().Gaps(cam.ID, &from, &to, time.Second)
	if err != nil {
		slog.Error("playback gaps failed", "camera", cam.ID, "err", err)
		httpError(w, http.StatusInternalServerError, "Could not read recordings")
		return
	}
	out := make([]map[string]any, 0, len(gaps))
	for _, g := range gaps {
		out = append(out, map[string]any{
			"start":    g.Start.UTC().Format(time.RFC3339Nano),
			"end":      g.End.UTC().Format(time.RFC3339Nano),
			"duration": g.Duration,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// playbackEnabled enforces the engine-active (recording mode) precondition
// shared by the recordings gates.
func (a *App) playbackEnabled(w http.ResponseWriter) bool {
	if a.engine == nil || !a.engine.RecordingEnabled() {
		httpError(w, http.StatusNotFound, "Not Found")
		return false
	}
	return true
}

// playbackCamera resolves the per-camera playback capability. Callers
// authenticate first so an anonymous request cannot probe camera existence by
// comparing 401 with 404.
func (a *App) playbackCamera(w http.ResponseWriter, r *http.Request) *camera.Camera {
	cam, ok := a.getCamera(r.PathValue("cam_id"))
	if !ok || !cam.Capabilities.Playback {
		httpError(w, http.StatusNotFound, "Not found")
		return nil
	}
	return &cam
}

// playbackGate is the session-authenticated recordings surface: list, get,
// timeline and gaps. It stays user-only so a media grant handed to a hub or a
// player cannot export arbitrary clips.
func (a *App) playbackGate(w http.ResponseWriter, r *http.Request) *camera.Camera {
	if !a.playbackEnabled(w) {
		return nil
	}
	u := a.requireCapability(w, r, auth.CapRecordingsRead)
	if u == nil {
		return nil
	}
	if !a.requireCameraAccess(w, u, r.PathValue("cam_id")) {
		return nil
	}
	return a.playbackCamera(w, r)
}

// hlsGate authenticates the HLS VOD surface. It accepts a normal session or a
// camera-scoped signed grant (native HLS players); the grant is
// forwarded to the playlist's init/segment URIs by hlsAuthQuery.
func (a *App) hlsGate(w http.ResponseWriter, r *http.Request) *camera.Camera {
	if !a.playbackEnabled(w) {
		return nil
	}
	if !a.requireMediaAccess(w, r, r.PathValue("cam_id"), mediaauth.ScopeHLS) {
		return nil
	}
	return a.playbackCamera(w, r)
}

// delegateHLS rewrites the request to carry path=<camID> and hands it to fn.
// The playlist's init/segment URIs are relative, so they resolve under this
// same /recordings/hls/ prefix and reach handlePlaybackHLSInit/Segment.
func (a *App) delegateHLS(w http.ResponseWriter, r *http.Request, camID string, extra map[string]string, fn http.HandlerFunc) {
	q := r.URL.Query()
	q.Set("path", camID)
	for k, v := range extra {
		if v != "" {
			q.Set(k, v)
		}
	}
	rq := r.Clone(r.Context())
	rq.URL.RawQuery = q.Encode()
	fn(w, rq)
}

// handlePlaybackHLSPlaylist serves an HLS VOD playlist (CMAF fMP4) for a camera
// over [start,end]. Requires the embedded engine. Gaps are collapsed into a
// continuous timeline; EXT-X-PROGRAM-DATE-TIME carries wall-clock for cursor
// mapping. Both bounds are required and capped — the same boundRange gate as
// list/gaps — so a parameterless request can't build a playlist line for every
// segment ever recorded.
func (a *App) handlePlaybackHLSPlaylist(w http.ResponseWriter, r *http.Request) {
	cam := a.hlsGate(w, r)
	if cam == nil {
		return
	}
	q := r.URL.Query()
	if _, _, status, detail := boundRange(q); status != 0 {
		httpError(w, status, detail)
		return
	}
	a.delegateHLS(w, r, cam.ID, map[string]string{"from": q.Get("start"), "to": q.Get("end")}, a.engine.Playback().HandleHLSPlaylist)
}

// handlePlaybackHLSInit serves the CMAF init segment referenced by the playlist.
func (a *App) handlePlaybackHLSInit(w http.ResponseWriter, r *http.Request) {
	cam := a.hlsGate(w, r)
	if cam == nil {
		return
	}
	a.delegateHLS(w, r, cam.ID, nil, a.engine.Playback().HandleHLSInit)
}

// handlePlaybackHLSSegment serves a CMAF media segment referenced by the playlist.
func (a *App) handlePlaybackHLSSegment(w http.ResponseWriter, r *http.Request) {
	cam := a.hlsGate(w, r)
	if cam == nil {
		return
	}
	a.delegateHLS(w, r, cam.ID, nil, a.engine.Playback().HandleHLSSegment)
}

func (a *App) handlePlaybackGet(w http.ResponseWriter, r *http.Request) {
	cam := a.playbackGate(w, r)
	if cam == nil {
		return
	}
	q := r.URL.Query()
	start, duration := q.Get("start"), q.Get("duration")
	if start == "" || duration == "" {
		httpError(w, http.StatusUnprocessableEntity, "start and duration are required")
		return
	}
	a.playbackGetEngine(w, r, cam, start, duration)
}

// playbackGetEngine serves a clip from the embedded engine's segment index.
// It pre-checks coverage so it can set X-Next-Available on a miss, then
// delegates the actual fMP4 muxing to the playback handler.
func (a *App) playbackGetEngine(w http.ResponseWriter, r *http.Request, cam *camera.Camera, start, duration string) {
	t, err := parseISOTime(start)
	if err != nil {
		httpError(w, http.StatusBadRequest, "Invalid start timestamp: '"+start+"'")
		return
	}
	dur, ok := parseClipSeconds(duration)
	if !ok {
		httpError(w, http.StatusUnprocessableEntity, "duration must be a positive number of seconds")
		return
	}
	if dur > maxClipDuration {
		httpError(w, http.StatusUnprocessableEntity,
			fmt.Sprintf("duration exceeds the %s export limit", maxClipDuration))
		return
	}
	end := t.Add(dur)

	segs, err := a.engine.Index().Range(cam.ID, &t, &end)
	if err != nil {
		slog.Error("playback clip range failed", "camera", cam.ID, "err", err)
		httpError(w, http.StatusInternalServerError, "Could not read recordings")
		return
	}
	if len(segs) == 0 {
		if next := a.nextAvailableIndex(cam.ID, t); next != "" {
			w.Header().Set("X-Next-Available", next)
		}
		httpError(w, http.StatusNotFound, "no recording segments found")
		return
	}

	// Delegate to the playback handler with the query shape it expects. It writes
	// the fMP4 clip (Content-Type video/mp4) straight to w.
	rq := r.Clone(r.Context())
	vals := url.Values{
		"path":  {cam.ID},
		"start": {t.UTC().Format(time.RFC3339Nano)},
		// Forward the value that was checked against the cap, never the raw
		// string: the playback handler also accepts Go durations ("1000h"),
		// which would otherwise slip past the limit above.
		"duration": {strconv.FormatFloat(dur.Seconds(), 'f', -1, 64)},
		"format":   {"fmp4"},
	}
	// Forward the gap-fill toggle (default on) so clients can opt out.
	if fg := r.URL.Query().Get("fill_gaps"); fg != "" {
		vals.Set("fill_gaps", fg)
	}
	rq.URL.RawQuery = vals.Encode()
	// A long clip on a slow link takes well over the global WriteTimeout (30s);
	// duration is already capped above, so lifting the deadline is bounded.
	clearWriteDeadline(w, "clip export")
	a.engine.Playback().HandleGet(w, rq)
}

// nextAvailableIndex returns the ISO start of the first segment at or after
// start within a 1h window, or "" if none. Used to hint clients where to seek.
func (a *App) nextAvailableIndex(camID string, start time.Time) string {
	end := start.Add(time.Hour)
	segs, err := a.engine.Index().Range(camID, &start, &end)
	if err != nil {
		return ""
	}
	for _, s := range segs {
		if !s.Start.Before(start) { // s.Start >= start
			return s.Start.UTC().Format(time.RFC3339Nano)
		}
	}
	return ""
}

// maxClipDuration caps a single /recordings/get export. Without it a huge
// duration with fill_gaps (default on) would generate black filler
// indefinitely — and this handler lifts the global WriteTimeout, so nothing
// else would stop it.
const maxClipDuration = 4 * time.Hour

// parseClipSeconds parses the client's duration param (seconds, e.g. "5" or
// "5.0"); anything unparseable falls back to 5s, matching PB_CLIP_SECONDS.
func parseClipSeconds(s string) (time.Duration, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || !(f > 0) { // !(f > 0) also rejects NaN
		return 0, false
	}
	// Clamp before converting: a huge or infinite float overflows Duration
	// (int64 ns) and wraps negative, which would slip past the caller's cap.
	if f > maxClipDuration.Seconds() {
		return maxClipDuration + time.Second, true
	}
	return time.Duration(f * float64(time.Second)), true
}
