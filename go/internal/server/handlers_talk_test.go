package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"eneverre/internal/backchannel"
	"eneverre/internal/camera"
)

// TestCloseAllTalkClearsPlaceholders checks that shutdown teardown skips the
// nil placeholders a reservation leaves during Dial and clears the map without
// panicking. (Sessions with a live backchannel need a real RTSP peer, covered
// by the idempotency test in the backchannel package.)
func TestCloseAllTalkClearsPlaceholders(t *testing.T) {
	a := &App{talk: map[string]*backchannel.Session{"cam1": nil, "cam2": nil}}
	a.CloseAllTalk()
	if len(a.talk) != 0 {
		t.Fatalf("talk map not cleared: %d entries left", len(a.talk))
	}
}

func TestCloseTalkInvalidatesReservation(t *testing.T) {
	a := &App{
		talk:      map[string]*backchannel.Session{"cam1": nil},
		talkToken: map[string]uint64{"cam1": 7},
	}
	a.CloseTalk("cam1")
	if _, ok := a.talk["cam1"]; ok {
		t.Fatal("talk slot survived CloseTalk")
	}
	if got := a.talkToken["cam1"]; got != 8 {
		t.Fatalf("reservation token = %d, want 8 (in-flight Dial must be invalidated)", got)
	}
	// A handler that started before the close must not delete a newer slot.
	a.talk["cam1"] = nil
	a.talkToken["cam1"] = 9
	a.CloseTalk("missing") // no-op for another camera
	if got := a.talkToken["cam1"]; got != 9 {
		t.Fatalf("unrelated CloseTalk bumped cam1 token to %d", got)
	}
}

func TestPrivacyClosesTalk(t *testing.T) {
	a := withUsersApp(t)
	insertUser(t, a.db, "admin", "pw", "admin")
	a.camStore = camera.NewStore(a.db)
	cam, err := a.camStore.Create(camera.Spec{
		ID: "cam1", Name: "Cam", Source: "rtsp://example.invalid/x",
		Record: true, MSE: true, Relay: true, Privacy: true,
		Width: 16, Height: 9, Enabled: true,
		HomeX: -1, HomeY: -1, PrivacyX: -1, PrivacyY: -1,
	}, time.Now().Unix())
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	a.cameras = []camera.Camera{cam}
	a.privacy = map[string]bool{}
	a.talk = map[string]*backchannel.Session{"cam1": nil}
	a.talkToken = map[string]uint64{"cam1": 3}

	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, adminRequest(t, a, http.MethodPost,
		"/api/camera/cam1/privacy?enable=true", "admin", "pw", ""))
	if w.Code != http.StatusOK {
		t.Fatalf("privacy enable = %d: %s", w.Code, w.Body.String())
	}
	if _, ok := a.talk["cam1"]; ok {
		t.Fatal("talk slot survived privacy enable")
	}
	if got := a.talkToken["cam1"]; got != 4 {
		t.Fatalf("talk token = %d, want 4 (in-flight reservation invalidated)", got)
	}
}

// A session token in the query string must not authenticate the talk socket:
// only the subprotocol carrier or the Bearer header do.
func TestTalkRejectsQueryToken(t *testing.T) {
	a := withUsersApp(t)
	insertUser(t, a.db, "alice", "pw", "user")
	token := "talk-query-token"
	if _, err := a.db.Exec(
		"INSERT INTO tokens (token, username, expires_at, created_at) VALUES (?, 'alice', ?, 0)",
		token, time.Now().Add(time.Hour).Unix(),
	); err != nil {
		t.Fatalf("insert token: %v", err)
	}
	r := httptest.NewRequest("GET", "/api/camera/c/talk?token="+token, nil)
	w := httptest.NewRecorder()
	a.handleTalk(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("query token authenticated talk: status %d", w.Code)
	}
}

func TestTalkCheckOrigin(t *testing.T) {
	req := func(origin, proto string) *http.Request {
		r := httptest.NewRequest("GET", "http://nvr.example:8080/api/camera/c/talk", nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if proto != "" {
			r.Header.Set("Sec-WebSocket-Protocol", proto)
		}
		return r
	}
	for _, tc := range []struct {
		name         string
		origin, prot string
		want         bool
	}{
		{"same origin, no token", "http://nvr.example:8080", "", true},
		{"foreign origin, no token", "https://evil.example", "", false},
		{"foreign origin with token", "https://evil.example", "eneverre-talk, tok123", true},
		{"no origin (native client)", "", "", true},
	} {
		if got := talkCheckOrigin(req(tc.origin, tc.prot)); got != tc.want {
			t.Errorf("%s: talkCheckOrigin = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestTalkCloseReasonStripsCredentials(t *testing.T) {
	got := talkCloseReason(errors.New(`dial rtsp://admin:hunter2@10.0.0.5:554/ch0: connection refused`))
	if strings.Contains(got, "hunter2") || strings.Contains(got, "admin") {
		t.Errorf("close reason leaks credentials: %q", got)
	}
	if !strings.Contains(got, "rtsp://10.0.0.5:554/ch0") {
		t.Errorf("close reason lost the useful part: %q", got)
	}

	// A camera URL may carry its API token in the query (Thingino); the
	// close reason is shown to any user with talk capability.
	got = talkCloseReason(errors.New(`dial rtsp://admin:hunter2@10.0.0.5:554/ch0?token=s3cret#frag: refused`))
	for _, secret := range []string{"hunter2", "admin", "s3cret", "frag"} {
		if strings.Contains(got, secret) {
			t.Errorf("close reason leaks %q: %q", secret, got)
		}
	}
	if !strings.Contains(got, "?<redacted>") {
		t.Errorf("close reason lost the query marker: %q", got)
	}
	long := talkCloseReason(errors.New(strings.Repeat("x", 500)))
	if len(long) > 123 {
		t.Errorf("close reason is %d bytes, over the 123-byte frame limit", len(long))
	}
}
