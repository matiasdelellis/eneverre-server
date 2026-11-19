package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"eneverre/internal/camera"
)

// ptzTestApp builds a minimal App wired to a real (temp-file) SQLite DB and
// a one-camera in-memory set, just enough to drive the PTZ handlers in
// isolation. The camera's ThinginoURL is patched to point at the supplied
// httptest server (use ptzTestServer for canned motor responses), so a
// successful move reaches the handler and the response is what's served.
func ptzTestApp(t *testing.T, thinginoSrv *httptest.Server, cam camera.Camera) *App {
	t.Helper()
	a := withUsersApp(t)
	insertUser(t, a.db, "alice", "alicepw", "user")
	if cam.ThinginoURL == "" {
		cam.ThinginoURL = thinginoSrv.URL
	}
	a.cameras = []camera.Camera{cam}
	a.privacy = map[string]bool{}
	return a
}

// doPTZ dispatches a request through the App's real handler — the mux sets
// the {cam_id} path value the handlers read. Returning the recorder lets
// each test assert on the response.
func doPTZ(t *testing.T, a *App, method, target, user, pass string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, adminRequest(t, a, method, target, user, pass, ""))
	return w
}

// ptzTestServer returns an httptest server that captures every query string
// it saw and the (x, y) it parsed, and replies with the supplied response
// body. The last-request fields are kept for the single-request tests; the
// full request list lets a test assert that no extra d=j read was made.
func ptzTestServer(t *testing.T, response string) (*httptest.Server, *ptzServerCapture) {
	t.Helper()
	cap := &ptzServerCapture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := ptzRequest{
			path: r.URL.Path,
			d:    r.URL.Query().Get("d"),
			x:    r.URL.Query().Get("x"),
			y:    r.URL.Query().Get("y"),
		}
		cap.requests = append(cap.requests, req)
		cap.path, cap.d, cap.x, cap.y = req.path, req.d, req.x, req.y
		w.WriteHeader(200)
		_, _ = w.Write([]byte(response))
	}))
	t.Cleanup(srv.Close)
	return srv, cap
}

type ptzRequest struct {
	path, d, x, y string
}

type ptzServerCapture struct {
	path, d, x, y string
	requests      []ptzRequest
}

// ptzCamera returns a PTZ-capable camera with the calibration defaults the
// test expects (2130/360 pan, 1600/180 tilt, 113° FOV). The caller can tweak
// the fields before passing the result to ptzTestApp.
func ptzCamera() camera.Camera {
	return camera.Camera{
		ID:             "cam1",
		Name:           "PTZ",
		Enabled:        true,
		Capabilities:   camera.Capabilities{PTZ: true, Privacy: true},
		ThinginoURL:    "", // filled in by ptzTestApp from the test server
		ThinginoAPIKey: "secret",
		PanSteps:       2130, PanDegrees: 360,
		TiltSteps: 1600, TiltDegrees: 180,
		Width: 16, Height: 9,
	}
}

// TestHandlePTZMoveDegrees pins the public pan/tilt contract: the request
// reaches json-motor.cgi?d=g with x/y in firmware steps, derived from the
// camera's calibration and the requested degrees, and the HTTP response is
// the camera's new position in degrees — not the vendor's raw JSON.
func TestHandlePTZMoveDegrees(t *testing.T) {
	// Echo back a body with xpos/ypos the way master's json-motor.cgi does;
	// ciao's fire-and-forget response is covered by TestHandlePTZMoveNoEcho.
	srv, cap := ptzTestServer(t, `{"code":200,"result":"success","message":{"xpos":"200","ypos":"100","speed":"900","invert":"0"}}`)
	a := ptzTestApp(t, srv, ptzCamera())

	w := doPTZ(t, a, http.MethodPost, "/api/camera/cam1/ptz/move?pan=10&tilt=5", "alice", "alicepw")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	if cap.d != "g" {
		t.Errorf("d = %q; want g (relative move)", cap.d)
	}
	// 10° pan on 2130/360 -> 2130*10/360 ≈ 59.17
	// 5° tilt on 1600/180 -> 1600*5/180 ≈ 44.44
	gotX, _ := strconv.ParseFloat(cap.x, 64)
	gotY, _ := strconv.ParseFloat(cap.y, 64)
	if gotX < 59.0 || gotX > 59.3 {
		t.Errorf("x = %q (parsed %v); want ≈59.17", cap.x, gotX)
	}
	if gotY < 44.3 || gotY > 44.6 {
		t.Errorf("y = %q (parsed %v); want ≈44.44", cap.y, gotY)
	}

	// The response must be {"pan","tilt"} in degrees — the same public shape
	// used by the home and recalibrate handlers — not the firmware's raw
	// {code, result, message: {xpos, ypos, speed, invert}}.
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, leaked := range []string{"code", "result", "message", "xpos", "ypos", "speed", "invert"} {
		if _, present := got[leaked]; present {
			t.Errorf("response leaked vendor field %q: %s", leaked, w.Body.String())
		}
	}
	// 200 steps / 2130 = 0.0939 -> 33.80° pan; 100 steps / 1600 = 0.0625 -> 11.25° tilt
	pan, _ := got["pan"].(float64)
	tilt, _ := got["tilt"].(float64)
	if pan < 33.5 || pan > 34.0 {
		t.Errorf("pan = %v; want ≈33.80", pan)
	}
	if tilt < 11.0 || tilt > 11.5 {
		t.Errorf("tilt = %v; want ≈11.25", tilt)
	}
}

// TestHandlePTZMoveNoEcho: when the firmware doesn't echo a position (ciao's
// fire-and-forget move path answers only {"code":200,...}), the move still
// succeeds but the response has no position to report — {} rather than an
// error, since the move itself succeeded and there is no camera failure to
// signal. Crucially, the handler must not pay for a second d=j query just to
// fill it.
func TestHandlePTZMoveNoEcho(t *testing.T) {
	srv, cap := ptzTestServer(t, `{"code":200,"result":"success"}`)
	a := ptzTestApp(t, srv, ptzCamera())

	w := doPTZ(t, a, http.MethodPost, "/api/camera/cam1/ptz/move?pan=10&tilt=5", "alice", "alicepw")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("body = %v; want {} (no position known)", got)
	}
	if len(cap.requests) != 1 || cap.requests[0].d != "g" {
		t.Errorf("requests = %+v; want only the d=g move (no d=j read-back)", cap.requests)
	}
}

// TestHandlePTZMoveClamps pins the server-side range clamp: a pan larger
// than half the mechanical range must land at the end of the axis, not at
// the firmware-native NaN or beyond the gimbal's reach.
func TestHandlePTZMoveClamps(t *testing.T) {
	srv, cap := ptzTestServer(t, `{"code":200,"message":{"xpos":"200","ypos":"100"}}`)
	a := ptzTestApp(t, srv, ptzCamera())

	w := doPTZ(t, a, http.MethodPost, "/api/camera/cam1/ptz/move?pan=10000&tilt=0", "alice", "alicepw")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	gotX, _ := strconv.ParseFloat(cap.x, 64)
	if gotX != 2130.0/2 {
		t.Errorf("x = %q (parsed %v); want %v (clamp at half pan range)", cap.x, gotX, 2130.0/2)
	}
}

// ptzStoreApp extends ptzTestApp with a real camera Store row and an admin
// user, which the admin-only save-home/save-privacy endpoints need.
func ptzStoreApp(t *testing.T, srv *httptest.Server, cam camera.Camera) *App {
	t.Helper()
	a := ptzTestApp(t, srv, cam)
	insertUser(t, a.db, "admin", "adminpw", "admin")
	a.camStore = camera.NewStore(a.db)
	live, ok := a.getCamera(cam.ID)
	if !ok {
		t.Fatalf("camera %q not in memory", cam.ID)
	}
	spec := camera.Spec{
		ID: live.ID, Name: live.Name, Source: "rtsp://example/stream",
		Enabled: live.Enabled,
		Privacy: live.Capabilities.Privacy, PTZ: live.Capabilities.PTZ,
		ThinginoURL: live.ThinginoURL, ThinginoAPIKey: live.ThinginoAPIKey,
		PanSteps: live.PanSteps, PanDegrees: live.PanDegrees,
		TiltSteps: live.TiltSteps, TiltDegrees: live.TiltDegrees,
		Width: live.Width, Height: live.Height,
		HomeX: live.HomeX, HomeY: live.HomeY,
		PrivacyX: live.PrivacyX, PrivacyY: live.PrivacyY,
	}
	if _, err := a.camStore.Create(spec, 1); err != nil {
		t.Fatalf("camStore.Create: %v", err)
	}
	return a
}

// TestHandlePTZSaveHome pins the server-side replacement for the old
// client-side position-read + full camera-config update: the admin PUT reads
// the camera internally, rounds the degrees, and stores them as
// home_x/home_y.
func TestHandlePTZSaveHome(t *testing.T) {
	srv, cap := ptzTestServer(t, `{"code":200,"message":{"xpos":"1065","ypos":"800"}}`)
	a := ptzStoreApp(t, srv, ptzCamera())

	w := doPTZ(t, a, http.MethodPut, "/api/camera/cam1/ptz/home/current", "admin", "adminpw")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var got map[string]float64
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	// 1065/2130*360 = 180° pan; 800/1600*180 = 90° tilt.
	if got["home_x"] != 180 || got["home_y"] != 90 {
		t.Errorf("saved home = %v; want {home_x:180, home_y:90}", got)
	}
	spec, ok, err := a.camStore.GetSpec("cam1")
	if err != nil || !ok {
		t.Fatalf("GetSpec: ok=%v err=%v", ok, err)
	}
	if spec.HomeX != 180 || spec.HomeY != 90 {
		t.Errorf("stored home = %v/%v; want 180/90", spec.HomeX, spec.HomeY)
	}
	live, _ := a.getCamera("cam1")
	if live.HomeX != 180 || live.HomeY != 90 {
		t.Errorf("in-memory home = %v/%v; want 180/90", live.HomeX, live.HomeY)
	}
	if len(cap.requests) != 1 || cap.requests[0].d != "j" {
		t.Errorf("requests = %+v; want a single d=j position read", cap.requests)
	}
}

// TestHandlePTZSavePrivacy covers the privacy-position variant.
func TestHandlePTZSavePrivacy(t *testing.T) {
	srv, _ := ptzTestServer(t, `{"code":200,"message":{"xpos":"1065","ypos":"800"}}`)
	a := ptzStoreApp(t, srv, ptzCamera())

	w := doPTZ(t, a, http.MethodPut, "/api/camera/cam1/ptz/privacy/current", "admin", "adminpw")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var got map[string]float64
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got["privacy_x"] != 180 || got["privacy_y"] != 90 {
		t.Errorf("saved privacy = %v; want {privacy_x:180, privacy_y:90}", got)
	}
	spec, ok, err := a.camStore.GetSpec("cam1")
	if err != nil || !ok {
		t.Fatalf("GetSpec: ok=%v err=%v", ok, err)
	}
	if spec.PrivacyX != 180 || spec.PrivacyY != 90 {
		t.Errorf("stored privacy = %v/%v; want 180/90", spec.PrivacyX, spec.PrivacyY)
	}
}

// TestHandlePTZSavePositionRequiresAdmin: saving a preset rewrites camera
// config, so a normal user must not be able to do it.
func TestHandlePTZSavePositionRequiresAdmin(t *testing.T) {
	srv, _ := ptzTestServer(t, `{"code":200,"message":{"xpos":"1065","ypos":"800"}}`)
	a := ptzStoreApp(t, srv, ptzCamera())

	w := doPTZ(t, a, http.MethodPut, "/api/camera/cam1/ptz/home/current", "alice", "alicepw")
	if w.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403; body=%s", w.Code, w.Body.String())
	}
	spec, _, _ := a.camStore.GetSpec("cam1")
	if spec.HomeX != 0 || spec.HomeY != 0 {
		t.Errorf("home changed by a non-admin: %v/%v", spec.HomeX, spec.HomeY)
	}
}

// TestHandlePTZSavePositionCameraError leaves the stored preset untouched
// when the camera position can't be read.
func TestHandlePTZSavePositionCameraError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	a := ptzStoreApp(t, srv, ptzCamera())

	w := doPTZ(t, a, http.MethodPut, "/api/camera/cam1/ptz/home/current", "admin", "adminpw")
	if w.Code != http.StatusBadGateway {
		t.Errorf("status = %d, want 502; body=%s", w.Code, w.Body.String())
	}
	spec, _, _ := a.camStore.GetSpec("cam1")
	if spec.HomeX != 0 || spec.HomeY != 0 {
		t.Errorf("home changed after a camera failure: %v/%v", spec.HomeX, spec.HomeY)
	}
}

// TestHandlePTZRecalibrateReportsPosition pins the recalibrate handler's
// contract: d=r itself doesn't echo a position (this fake firmware replies
// with none, like the real one), so the handler must read it back with a
// separate d=j query and report that — not an empty body — once recalibration
// succeeds.
func TestHandlePTZRecalibrateReportsPosition(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		switch r.URL.Query().Get("d") {
		case "r":
			_, _ = w.Write([]byte(`{"code":200,"result":"success"}`))
		case "j":
			_, _ = w.Write([]byte(`{"code":200,"message":{"xpos":"1065","ypos":"800"}}`))
		}
	}))
	t.Cleanup(srv.Close)
	a := ptzTestApp(t, srv, ptzCamera())

	w := doPTZ(t, a, http.MethodPost, "/api/camera/cam1/ptz/recalibrate", "alice", "alicepw")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var got map[string]float64
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	// 1065 steps / 2130 * 360 = 180° pan; 800 steps / 1600 * 180 = 90° tilt.
	if got["pan"] != 180 || got["tilt"] != 90 {
		t.Errorf("pan/tilt = %v; want {pan:180, tilt:90}", got)
	}
}

// TestHandlePTZHomeConvertsDegrees pins the home handler's contract: the
// stored HomeX/HomeY are in degrees (the public unit), the server converts
// to firmware x/y at call time using the camera's calibration, and the
// request reaches json-motor.cgi?d=x (absolute) with the converted
// coordinates. Same conversion path that the privacy move uses.
func TestHandlePTZHomeConvertsDegrees(t *testing.T) {
	srv, cap := ptzTestServer(t, `{"code":200,"message":{"xpos":"1065","ypos":"800"}}`)
	cam := ptzCamera()
	cam.HomeX = 180 // degrees — half revolution
	cam.HomeY = 90  // degrees — looking down
	a := ptzTestApp(t, srv, cam)

	w := doPTZ(t, a, http.MethodPost, "/api/camera/cam1/ptz/home", "alice", "alicepw")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	if cap.d != "x" {
		t.Errorf("d = %q; want x (absolute move)", cap.d)
	}
	// 180° pan / 90° tilt on the default calibration land at 1065 / 800
	// firmware steps — the same physical position the old step-based
	// config would have produced with home_x=1065 / home_y=800.
	gotX, _ := strconv.ParseFloat(cap.x, 64)
	gotY, _ := strconv.ParseFloat(cap.y, 64)
	if gotX != 1065 {
		t.Errorf("x = %q (parsed %v); want 1065 (180° on default calibration)", cap.x, gotX)
	}
	if gotY != 800 {
		t.Errorf("y = %q (parsed %v); want 800 (90° on default calibration)", cap.y, gotY)
	}

	// Same public shape as /ptz/move: {"pan","tilt"} in degrees, not the
	// firmware's raw response.
	var got map[string]float64
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got["pan"] != 180 || got["tilt"] != 90 {
		t.Errorf("pan/tilt = %v; want {pan:180, tilt:90}", got)
	}
}

// TestHandlePTZHomeNoEcho: ciao's json-motor.cgi answers an absolute move
// with only a success envelope, so /ptz/home answers {} and must not make a
// second d=j query just to fill in a position nobody displays.
func TestHandlePTZHomeNoEcho(t *testing.T) {
	srv, cap := ptzTestServer(t, `{"code":200,"result":"success"}`)
	cam := ptzCamera()
	cam.HomeX = 180
	cam.HomeY = 90
	a := ptzTestApp(t, srv, cam)

	w := doPTZ(t, a, http.MethodPost, "/api/camera/cam1/ptz/home", "alice", "alicepw")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("body = %v; want {} (no position echo)", got)
	}
	if len(cap.requests) != 1 || cap.requests[0].d != "x" {
		t.Errorf("requests = %+v; want only the d=x move (no d=j read-back)", cap.requests)
	}
}
