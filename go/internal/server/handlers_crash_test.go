package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCrashReportRoundTrip(t *testing.T) {
	a := withUsersApp(t)
	a.cfg.DataDir = t.TempDir()
	a.crashReportLimit = newWindowLimiter(crashReportsPerWin, crashReportWindow)

	body := `{"report":"panic: boom\nstack line","version":"1.2.0","device":"TV","android":"14"}`
	req := httptest.NewRequest("POST", "/api/crash", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/crash = %d: %s", w.Code, w.Body.String())
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.ID == "" {
		t.Fatalf("decode id: %v (%s)", err, w.Body.String())
	}

	req = httptest.NewRequest("GET", "/api/crash/"+out.ID, nil)
	w = httptest.NewRecorder()
	a.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "panic: boom") {
		t.Fatalf("GET /api/crash/%s = %d: %s", out.ID, w.Code, w.Body.String())
	}
}

func TestCrashReportRateLimited(t *testing.T) {
	a := withUsersApp(t)
	a.cfg.DataDir = t.TempDir()
	a.crashReportLimit = newWindowLimiter(crashReportsPerWin, 15*time.Minute)

	post := func() int {
		req := httptest.NewRequest("POST", "/api/crash",
			strings.NewReader(`{"report":"boom"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "198.51.100.7:1000"
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, req)
		return w.Code
	}
	for i := 0; i < crashReportsPerWin; i++ {
		if c := post(); c != http.StatusOK {
			t.Fatalf("report %d = %d, want 200", i, c)
		}
	}
	if c := post(); c != http.StatusTooManyRequests {
		t.Fatalf("over the cap = %d, want 429", c)
	}
}
