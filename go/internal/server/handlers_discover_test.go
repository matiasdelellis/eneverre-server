package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"eneverre/internal/discovery"
)

func TestHandleDiscoverAdmin(t *testing.T) {
	a := withUsersApp(t)
	insertUser(t, a.db, "admin", "adminpw", "admin")

	called := false
	a.discoverFn = func(ctx context.Context) discovery.Result {
		called = true
		if _, ok := ctx.Deadline(); !ok {
			t.Error("discover context has no deadline")
		}
		return discovery.Result{
			Candidates: []discovery.Candidate{{
				Backends: []discovery.Backend{discovery.BackendThingino},
				Name:     "galeria",
				Host:     "192.168.1.90",
				Port:     80,
				Version:  "ciao+b16d546",
			}},
			Warnings: []string{"mDNS _rtsp._tcp: no multicast"},
		}
	}

	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, adminRequest(t, a, http.MethodGet, "/api/discover", "admin", "adminpw", ""))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	if !called {
		t.Fatal("discoverFn was not called")
	}

	var got discovery.Result
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v; body=%s", err, w.Body.String())
	}
	if len(got.Candidates) != 1 || got.Candidates[0].Name != "galeria" || got.Candidates[0].Host != "192.168.1.90" {
		t.Errorf("candidates = %+v", got.Candidates)
	}
	if len(got.Warnings) != 1 {
		t.Errorf("warnings = %v; want one", got.Warnings)
	}
}

func TestHandleDiscoverRequiresAdmin(t *testing.T) {
	a := withUsersApp(t)
	insertUser(t, a.db, "alice", "alicepw", "user")

	called := false
	a.discoverFn = func(ctx context.Context) discovery.Result {
		called = true
		return discovery.Result{}
	}

	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, adminRequest(t, a, http.MethodGet, "/api/discover", "alice", "alicepw", ""))
	if w.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403; body=%s", w.Code, w.Body.String())
	}
	if called {
		t.Error("discoverFn was called for a non-admin")
	}
}
