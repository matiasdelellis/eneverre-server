package server

import (
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"eneverre/internal/auth"
)

const (
	crashReportMaxBytes = 128 * 1024
	crashReportTTL      = 24 * time.Hour
	crashReportsPerWin  = 5
	crashReportWindow   = 15 * time.Minute
)

var crashIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)

type crashReportRequest struct {
	Report  string `json:"report"`
	Version string `json:"version"`
	Device  string `json:"device"`
	Android string `json:"android"`
}

// handleCrashReport stores a short, unlisted diagnostic report and returns its
// random id. It is deliberately unauthenticated (a crash can happen before
// login), so it is size-capped and rate-limited per client IP. Reports live in
// <data-dir>/crash-reports for 24h; the id is the only way to read one.
func (a *App) handleCrashReport(w http.ResponseWriter, r *http.Request) {
	if ok, wait := a.crashReportLimit.allow("ip:" + throttleIP(a.proxyTrust.clientIP(r))); !ok {
		w.Header().Set("Retry-After", fmt.Sprintf("%d", int(wait.Seconds())+1))
		httpError(w, http.StatusTooManyRequests, "Too many crash reports; try again later")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, crashReportMaxBytes)
	var req crashReportRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	report := strings.TrimSpace(req.Report)
	if report == "" {
		httpError(w, http.StatusUnprocessableEntity, "report is required")
		return
	}

	dir := filepath.Join(a.cfg.DataDir, "crash-reports")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		httpError(w, http.StatusInternalServerError, "Could not store the report")
		return
	}
	a.cleanupCrashReports(dir)

	id := auth.TokenURLSafe(16)
	content := fmt.Sprintf(
		"Version: %s\nDevice: %s\nAndroid: %s\nReceived: %s\n\n%s\n",
		strings.TrimSpace(req.Version), strings.TrimSpace(req.Device),
		strings.TrimSpace(req.Android), time.Now().UTC().Format(time.RFC3339), report,
	)

	tmp := filepath.Join(dir, id+".tmp")
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		httpError(w, http.StatusInternalServerError, "Could not store the report")
		return
	}
	if err := os.Rename(tmp, filepath.Join(dir, id+".txt")); err != nil {
		_ = os.Remove(tmp)
		httpError(w, http.StatusInternalServerError, "Could not store the report")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"id": id})
}

func (a *App) handleCrashReportView(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !crashIDRe.MatchString(id) {
		httpError(w, http.StatusNotFound, "Report not found")
		return
	}
	path := filepath.Join(a.cfg.DataDir, "crash-reports", id+".txt")
	content, err := os.ReadFile(path)
	if err != nil {
		httpError(w, http.StatusNotFound, "Report not found")
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Referrer-Policy", "no-referrer")
	fmt.Fprintf(w, `<!doctype html>
<html lang="es"><head><meta charset="utf-8">
<meta name="robots" content="noindex,nofollow">
<title>Reporte de error</title>
<style>
body{background:#0a0e13;color:#f2f6fa;font:15px/1.45 monospace;margin:24px}
pre{white-space:pre-wrap;word-break:break-word;background:#121a23;padding:18px;border-radius:12px}
</style></head><body><h1>Reporte de error</h1><pre>%s</pre></body></html>`,
		html.EscapeString(string(content)))
}

func (a *App) cleanupCrashReports(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-crashReportTTL)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".txt") {
			continue
		}
		info, err := entry.Info()
		if err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}
