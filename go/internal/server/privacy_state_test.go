package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"eneverre/internal/camera"
)

func TestSetInitialPrivacySeedsMap(t *testing.T) {
	a := &App{privacy: make(map[string]bool)}
	a.SetInitialPrivacy(map[string]bool{"a": true, "b": false})
	if !a.PrivacyState("a") {
		t.Error("SetInitialPrivacy did not seed a")
	}
	if a.PrivacyState("b") {
		t.Error("SetInitialPrivacy seeded a false entry")
	}
	// The setter is additive: a later heartbeat update for another camera must
	// not erase the persisted state already seeded.
	a.SetInitialPrivacy(map[string]bool{"c": true})
	if !a.PrivacyState("a") || !a.PrivacyState("c") {
		t.Errorf("privacy map lost entries: a=%v c=%v", a.PrivacyState("a"), a.PrivacyState("c"))
	}
}

// TestHandlePrivacyPersistsState covers the write side of the startup fix: a
// manual toggle must land in the cameras table, not only in the in-memory map,
// so a restart can start the camera parked before the heartbeat lands.
func TestHandlePrivacyPersistsState(t *testing.T) {
	a := withUsersApp(t)
	insertUser(t, a.db, "admin", "pw", "admin")
	a.camStore = camera.NewStore(a.db)

	spec := camera.Spec{
		ID: "cam1", Name: "Cam", Source: "rtsp://example.invalid/x",
		Record: true, MSE: true, Relay: true, Privacy: true,
		Width: 16, Height: 9, Enabled: true,
		HomeX: -1, HomeY: -1, PrivacyX: -1, PrivacyY: -1,
	}
	cam, err := a.camStore.Create(spec, time.Now().Unix())
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	a.cameras = []camera.Camera{cam}
	a.privacy = map[string]bool{}

	request := func(enable string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, adminRequest(t, a, http.MethodPost,
			"/api/camera/cam1/privacy?enable="+enable, "admin", "pw", ""))
		return w
	}

	if w := request("true"); w.Code != http.StatusOK {
		t.Fatalf("privacy enable = %d: %s", w.Code, w.Body.String())
	}
	states, err := a.camStore.PrivacyStates()
	if err != nil {
		t.Fatalf("PrivacyStates: %v", err)
	}
	if !states["cam1"] {
		t.Fatalf("privacy_on was not persisted after enabling: %v", states)
	}

	if w := request("false"); w.Code != http.StatusOK {
		t.Fatalf("privacy disable = %d: %s", w.Code, w.Body.String())
	}
	states, err = a.camStore.PrivacyStates()
	if err != nil {
		t.Fatalf("PrivacyStates: %v", err)
	}
	if len(states) != 0 {
		t.Fatalf("privacy_on survived disabling: %v", states)
	}
}
