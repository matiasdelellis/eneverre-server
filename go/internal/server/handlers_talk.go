package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"eneverre/internal/auth"
	"eneverre/internal/backchannel"
)

// talkSubprotocol is the WebSocket subprotocol the browser client offers. The
// access token is offered as a second subprotocol value alongside it, keeping
// the token out of the URL (and therefore out of reverse-proxy access logs).
const talkSubprotocol = "eneverre-talk"

// Keepalive tuning for the talk WebSocket: ping the client every talkPingPeriod
// and drop the session if no pong (or audio) arrives within talkPongWait. This
// reclaims the per-camera slot when a client dies silently (half-open TCP)
// instead of leaking the RTSP session forever.
const (
	talkPongWait   = 60 * time.Second
	talkPingPeriod = 25 * time.Second
)

// talkDialTimeout bounds the whole RTSP backchannel setup (DESCRIBE through
// PLAY, including retries). It caps how long the per-camera talk slot can be
// held by a connect attempt before other clients stop seeing 409s.
const talkDialTimeout = 15 * time.Second

// urlUserinfo matches the user:pass@ part of a URL inside an error message.
var urlUserinfo = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/@\s]*@`)

// urlQuery and urlFragment match the query/fragment of a URL inside an error
// message. Camera URLs may carry a token there (Thingino's ?token=), and the
// close reason is delivered to any user with talk capability.
var (
	urlQuery    = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^\s?#]+)\?[^\s#]*`)
	urlFragment = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^\s#]+)#[^\s]*`)
)

// talkCloseReason is the WebSocket close reason for a failed backchannel
// dial: the RTSP error helps diagnose (no AAC track, 401, …), but any camera
// credentials an error echoes from the URL are stripped — any logged-in user
// can open a talk socket — and the text is cut to the 123 bytes a close frame
// can carry.
func talkCloseReason(err error) string {
	msg := "RTSP error: " + urlUserinfo.ReplaceAllString(err.Error(), "$1")
	msg = urlQuery.ReplaceAllString(msg, "$1?<redacted>")
	msg = urlFragment.ReplaceAllString(msg, "$1#<redacted>")
	if len(msg) > 123 {
		msg = strings.ToValidUTF8(msg[:123], "")
	}
	return msg
}

// talkMaxMessageBytes caps one push-to-talk WebSocket message.
const talkMaxMessageBytes = 1 << 20

// talkUpgrader upgrades the push-to-talk WebSocket. Advertising
// talkSubprotocol makes gorilla echo it back (and only it, never the token) in
// the handshake. Origin is checked by talkCheckOrigin.
var talkUpgrader = websocket.Upgrader{
	Subprotocols: []string{talkSubprotocol},
	CheckOrigin:  talkCheckOrigin,
}

// talkCheckOrigin admits any origin when the request carries an access token
// (the token can't be forged, and a page that holds one could use it
// anyway), but requires same-origin when it doesn't — without a token a
// foreign page could otherwise open a talk session to the camera speaker.
// Requests without an Origin header are not from a browser and pass.
func talkCheckOrigin(r *http.Request) bool {
	if talkToken(r) != "" || auth.BearerToken(r) != "" {
		return true
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

// talkToken extracts the access token from the Sec-WebSocket-Protocol carrier
// (the entry that is not talkSubprotocol). Browser clients use this because
// they cannot set an Authorization header on the upgrade; native clients can
// instead use the Bearer header handled by handleTalk. Our access tokens are
// base64url, so they are always valid subprotocol tokens.
func talkToken(r *http.Request) string {
	for _, p := range strings.Split(r.Header.Get("Sec-WebSocket-Protocol"), ",") {
		p = strings.TrimSpace(p)
		if p != "" && p != talkSubprotocol {
			return p
		}
	}
	return ""
}

// CloseAllTalk tears down every active push-to-talk session so a clean shutdown
// sends each camera an RTSP TEARDOWN instead of dropping the backchannel on a
// half-open socket. Called from the shutdown cleanup (after the HTTP server has
// drained). WebSocket connections are hijacked, so srv.Shutdown does not wait
// for the talk handlers — their goroutines are still live here; closing the
// session unblocks each one's read loop, and its deferred Close is a no-op
// thanks to Session.Close's sync.Once. The nil placeholder a reservation leaves
// during Dial is skipped.
func (a *App) CloseAllTalk() {
	a.talkMu.Lock()
	if a.talkToken == nil {
		a.talkToken = make(map[string]uint64)
	}
	sessions := make([]*backchannel.Session, 0, len(a.talk))
	for id, s := range a.talk {
		if s != nil {
			sessions = append(sessions, s)
		}
		// Invalidate any in-flight reservation (nil placeholder) too: its
		// handler will close the session it is dialing instead of installing it.
		a.talkToken[id]++
		delete(a.talk, id)
	}
	a.talkMu.Unlock()
	// Close outside the lock: Session.Close blocks (drains the send loop, sleeps
	// ~200ms for TEARDOWN) and the handler's release() also takes talkMu.
	for _, s := range sessions {
		s.Close()
	}
}

// CloseTalk tears down the push-to-talk session for one camera and invalidates
// an in-flight reservation. Called when the camera is paused (privacy or
// schedule), disabled, updated or deleted, so an already-open session cannot
// keep sending audio to a camera that should not be receiving it.
func (a *App) CloseTalk(camID string) {
	a.talkMu.Lock()
	if a.talkToken == nil {
		a.talkToken = make(map[string]uint64)
	}
	sess, ok := a.talk[camID]
	if ok {
		delete(a.talk, camID)
		a.talkToken[camID]++ // an in-flight Dial must not install itself
	}
	a.talkMu.Unlock()
	if sess != nil {
		sess.Close()
	}
}

// handleTalk streams push-to-talk audio from a client to a camera's ONVIF
// Profile T backchannel. The client connects a WebSocket, sends a JSON handshake
// {"sampleRate": N, "codec": "aac"|"opus"|"g722"|"g711"?}, then a stream of
// binary audio frames. With no codec the client sends S16LE PCM and the server
// auto-selects the best PCM-encodable track and transcodes: G.722, then
// AAC-LC, then G.711 (see internal/backchannel). The explicit "g722"/"g711"
// values pin one of those PCM-encoded paths; "aac" is AAC-LC passthrough (the
// client sends raw AUs) and "opus" is Opus passthrough (raw 20 ms packets). At
// most one session per camera.
//
// Auth: the access token comes via the Sec-WebSocket-Protocol carrier or a
// Bearer header for non-browser clients, validated before the upgrade. The
// camera must define a `backchannel` URL in its INI
// (Capabilities.Talk). Once the RTSP session is live the server sends a single
// text message {"status":"ready"} so the client's UI can switch from
// "connecting" to "talking"; thereafter the socket is receive-only apart from
// keepalive pings.
func (a *App) handleTalk(w http.ResponseWriter, r *http.Request) {
	u := auth.VerifyToken(a.db, talkToken(r))
	if u == nil {
		u = a.currentUser(r) // Bearer header for non-browser clients
	}
	if u == nil {
		a.unauthorized(w)
		return
	}
	if u.MustChangePassword {
		httpErrorCode(w, http.StatusForbidden, "password_change_required", "Password change required")
		return
	}
	if !u.Can(auth.CapTalk) {
		httpError(w, http.StatusForbidden, "Missing capability: "+string(auth.CapTalk))
		return
	}
	camID := r.PathValue("cam_id")
	if !a.requireCameraAccess(w, u, camID) {
		return
	}
	cam, ok := a.getCamera(camID)
	talkURL := ""
	if ok {
		talkURL = a.backchannelURL(cam)
	}
	if !ok || talkURL == "" {
		httpError(w, http.StatusNotFound, "Two-way audio not available")
		return
	}
	if !cam.Enabled {
		httpError(w, http.StatusConflict, "camera is disabled")
		return
	}
	if a.cameraPaused(cam.ID) {
		httpError(w, http.StatusConflict, "camera is paused")
		return
	}
	// Any update/delete bumps the config generation; a Dial that started
	// before it must not install a session against the old URL.
	cfgGen := a.camConfigGen(cam.ID)

	// Reserve the single talk slot for this camera before the (relatively slow)
	// RTSP setup, so two concurrent clients can never both open a backchannel to
	// it. A nil placeholder marks the reservation until Dial replaces it; the
	// per-camera token lets CloseTalk invalidate this reservation without
	// deleting a newer client's.
	a.talkMu.Lock()
	if a.talk == nil {
		a.talk = make(map[string]*backchannel.Session)
	}
	if a.talkToken == nil {
		a.talkToken = make(map[string]uint64)
	}
	if _, busy := a.talk[cam.ID]; busy {
		a.talkMu.Unlock()
		httpError(w, http.StatusConflict, "An active talk session already exists for this camera")
		return
	}
	a.talkToken[cam.ID]++
	token := a.talkToken[cam.ID]
	a.talk[cam.ID] = nil
	a.talkMu.Unlock()

	release := func() {
		a.talkMu.Lock()
		if a.talkToken[cam.ID] == token {
			delete(a.talk, cam.ID)
			delete(a.talkToken, cam.ID)
		}
		a.talkMu.Unlock()
	}

	conn, err := talkUpgrader.Upgrade(w, r, nil)
	if err != nil {
		slog.Warn("talk websocket upgrade failed", "camera", cam.ID, "err", err)
		release()
		return
	}
	defer conn.Close()
	// gorilla reads each message fully into memory with no default cap, so an
	// authenticated client could send one multi-GB frame and OOM the NVR. A
	// second of 48 kHz S16LE PCM is 96 KiB; 1 MiB leaves ample room for any
	// client's chunking while bounding the damage. Oversized frames close the
	// socket (1009).
	conn.SetReadLimit(talkMaxMessageBytes)

	// Handshake first: the client's initial JSON message selects the backchannel
	// codec, so it must be read before dialing the camera. Fields:
	//   {"sampleRate": N, "codec": "aac" | "opus" | "g722" | "g711"}
	// No codec (or "pcm") is the PCM uplink: the server auto-selects G.722,
	// encodable AAC-LC or G.711 and encodes in-process. "g722"/"g711" pin one
	// of those PCM-encoded paths; "aac" (or "mpeg4-generic") pins the camera's
	// MPEG4-GENERIC track and forwards raw AAC-LC access units the client
	// encodes itself; "opus" pins the Opus track and forwards raw 20 ms Opus
	// packets (RFC 7587).
	conn.SetReadDeadline(time.Now().Add(talkPongWait))
	_, msg, err := conn.ReadMessage()
	if err != nil {
		release()
		return
	}
	var init struct {
		SampleRate int    `json:"sampleRate"`
		Codec      string `json:"codec"`
	}
	if err := json.Unmarshal(msg, &init); err != nil {
		release()
		return
	}

	forceCodec := ""
	aac := strings.EqualFold(init.Codec, "aac") || strings.EqualFold(init.Codec, "mpeg4-generic")
	opus := strings.EqualFold(init.Codec, "opus")
	g722 := strings.EqualFold(init.Codec, "g722")
	g711 := strings.EqualFold(init.Codec, "g711")
	switch {
	case aac:
		forceCodec = "AAC"
	case opus:
		forceCodec = "OPUS"
	case g722:
		if init.SampleRate < backchannel.TargetRate {
			release()
			return
		}
		forceCodec = "G722"
	case g711:
		if init.SampleRate < backchannel.TargetRate {
			release()
			return
		}
		forceCodec = "G711"
	case init.SampleRate < backchannel.TargetRate:
		// The PCM path needs at least an 8 kHz source rate.
		release()
		return
	}

	// Bound the RTSP setup: with per-step timeouts and retries an unreachable
	// camera can take >30s, and the whole time the single talk slot reserved
	// above stays taken, answering 409 to everyone — including the same client
	// retrying after it gave up (the WS is hijacked, so a client disconnect
	// does not cancel anything by itself).
	dialCtx, cancelDial := context.WithTimeout(r.Context(), talkDialTimeout)
	defer cancelDial()
	sess, err := backchannel.Dial(dialCtx, talkURL, forceCodec)
	if err != nil {
		slog.Warn("talk backchannel dial failed", "camera", cam.ID, "err", err)
		conn.WriteMessage(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseInternalServerErr, talkCloseReason(err)))
		release()
		return
	}

	// The camera may have been paused, updated or deleted while Dial was in
	// flight. CloseTalk bumps the token in that case; never install the
	// session (and never delete a newer reservation in release).
	stillCurrent := false
	a.talkMu.Lock()
	if a.talkToken[cam.ID] == token {
		a.talk[cam.ID] = sess
		stillCurrent = true
	}
	a.talkMu.Unlock()
	if !stillCurrent || a.camConfigGen(cam.ID) != cfgGen || a.cameraPaused(cam.ID) {
		sess.Close()
		release()
		conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
		_ = conn.WriteMessage(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseTryAgainLater, "camera unavailable"))
		return
	}

	defer func() {
		sess.Close()
		release()
		slog.Debug("talk session closed", "camera", cam.ID)
	}()

	slog.Info("talk session started", "camera", cam.ID, "user", u.Username, "codec", sess.Codec())

	// The camera backchannel is live: signal readiness so the client switches
	// from "connecting" to "talking". Sent before the ping goroutine starts, so
	// this is the only writer at this point (gorilla forbids concurrent writes).
	conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"status":"ready"}`)); err != nil {
		return
	}

	// Keepalive: pings from a dedicated goroutine (the only writer from here on),
	// pongs and audio both refresh the read deadline.
	conn.SetReadDeadline(time.Now().Add(talkPongWait))
	conn.SetPongHandler(func(string) error {
		conn.SetReadDeadline(time.Now().Add(talkPongWait))
		return nil
	})
	pingDone := make(chan struct{})
	go func() {
		t := time.NewTicker(talkPingPeriod)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
					// The client is gone or not reading. Close the socket so
					// the read loop below returns and the per-camera talk slot
					// is released now, instead of after the 60s read deadline.
					conn.Close()
					return
				}
			case <-sess.Done():
				// The backchannel died on its own (the camera dropped the RTSP
				// session): tell the client instead of letting it keep talking
				// into a session that discards everything, and close the socket
				// so the read loop below ends and the slot is released.
				slog.Warn("talk backchannel ended", "camera", cam.ID)
				conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
				_ = conn.WriteMessage(websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.CloseInternalServerErr, "backchannel closed by camera"))
				conn.Close()
				return
			case <-pingDone:
				return
			}
		}
	}()
	defer close(pingDone)

	// Audio: a stream of binary messages — S16LE PCM for the PCM paths
	// (G.711/G.722/server-encoded AAC), raw AAC-LC access units for AAC
	// passthrough, or raw 20 ms Opus packets for Opus passthrough. Any
	// non-binary message (a stray text frame) is ignored; pongs and audio both
	// refresh the read deadline.
	for {
		mt, msg, err := conn.ReadMessage()
		if err != nil {
			return
		}
		conn.SetReadDeadline(time.Now().Add(talkPongWait))
		if mt != websocket.BinaryMessage {
			continue
		}
		switch {
		case aac:
			sess.FeedAU(msg)
		case opus:
			sess.FeedOpus(msg)
		default:
			sess.FeedPCM(msg, init.SampleRate)
		}
	}
}
