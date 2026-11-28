package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestBuildStaticAssetsSkipsEmbedPlaceholder(t *testing.T) {
	assets := buildStaticAssets(fstest.MapFS{
		".gitkeep":   {Data: nil},
		"index.html": {Data: []byte("<!doctype html><title>ui</title>")},
		"app.js":     {Data: []byte("console.log('ui')")},
	})

	if _, ok := assets["/.gitkeep"]; ok {
		t.Fatal(".gitkeep should not be served")
	}
	if _, ok := assets["/index.html"]; !ok {
		t.Fatal("index.html missing from the asset map")
	}
	if _, ok := assets["/app.js"]; !ok {
		t.Fatal("app.js missing from the asset map")
	}
}

func TestServeStaticWithoutUIServesPlaceholder(t *testing.T) {
	a := &App{assets: map[string]staticAsset{}, staticCacheControl: "no-cache"}

	w := httptest.NewRecorder()
	a.serveStatic(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET / = %d, want %d", w.Code, http.StatusServiceUnavailable)
	}
	if !strings.Contains(w.Body.String(), "UI not built") {
		t.Fatalf("GET / body does not explain the missing UI: %q", w.Body.String())
	}

	w = httptest.NewRecorder()
	a.serveStatic(w, httptest.NewRequest(http.MethodGet, "/assets/app.js", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("GET /assets/app.js = %d, want %d", w.Code, http.StatusNotFound)
	}
}
