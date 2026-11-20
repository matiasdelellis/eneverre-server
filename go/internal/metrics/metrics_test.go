package metrics

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	dto "github.com/prometheus/client_model/go"
	_ "modernc.org/sqlite"

	"eneverre/internal/camera"
	"eneverre/internal/media"
)

func testStore() *Store {
	return New(nil, "test-version",
		func() []media.CameraStatus {
			return []media.CameraStatus{
				{ID: "a", Connected: true, MSEActive: true, Recording: true},
				{ID: "b"},
			}
		},
		func(id string) bool { return id == "a" },
		func() []camera.Camera { return []camera.Camera{{ID: "a"}, {ID: "b"}} },
	)
}

func gather(t *testing.T, s *Store) []*dto.MetricFamily {
	t.Helper()
	families, err := s.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	return families
}

func findFamily(t *testing.T, families []*dto.MetricFamily, name string) *dto.MetricFamily {
	t.Helper()
	for _, f := range families {
		if f.GetName() == name {
			return f
		}
	}
	t.Fatalf("metric family %q not found", name)
	return nil
}

func unlabeledValue(t *testing.T, f *dto.MetricFamily) float64 {
	t.Helper()
	for _, m := range f.GetMetric() {
		if len(m.GetLabel()) != 0 {
			continue
		}
		switch f.GetType() {
		case dto.MetricType_COUNTER:
			return m.GetCounter().GetValue()
		case dto.MetricType_GAUGE:
			return m.GetGauge().GetValue()
		default:
			t.Fatalf("%s: unexpected type %s", f.GetName(), f.GetType())
		}
	}
	t.Fatalf("%s: no unlabeled sample", f.GetName())
	return 0
}

func labeledValue(t *testing.T, f *dto.MetricFamily, label, value string) float64 {
	t.Helper()
	for _, m := range f.GetMetric() {
		for _, l := range m.GetLabel() {
			if l.GetName() == label && l.GetValue() == value {
				return m.GetGauge().GetValue()
			}
		}
	}
	t.Fatalf("%s: no sample with %s=%q", f.GetName(), label, value)
	return 0
}

func TestCameraCollectorAggregates(t *testing.T) {
	families := gather(t, testStore())

	total := unlabeledValue(t, findFamily(t, families, "eneverre_cameras_total"))
	if total != 2 {
		t.Errorf("cameras_total = %v, want 2", total)
	}
	if got := unlabeledValue(t, findFamily(t, families, "eneverre_cameras_connected")); got != 1 {
		t.Errorf("cameras_connected = %v, want 1", got)
	}
	if got := unlabeledValue(t, findFamily(t, families, "eneverre_cameras_mse_active")); got != 1 {
		t.Errorf("cameras_mse_active = %v, want 1", got)
	}
	if got := unlabeledValue(t, findFamily(t, families, "eneverre_cameras_recording")); got != 1 {
		t.Errorf("cameras_recording = %v, want 1", got)
	}
	if got := unlabeledValue(t, findFamily(t, families, "eneverre_cameras_privacy")); got != 1 {
		t.Errorf("cameras_privacy = %v, want 1", got)
	}
	build := findFamily(t, families, "eneverre_build_info")
	if got := labeledValue(t, build, "version", "test-version"); got != 1 {
		t.Errorf("build_info = %v, want 1", got)
	}
}

func TestCameraCollectorToleratesMissingState(t *testing.T) {
	s := New(nil, "v",
		func() []media.CameraStatus { return nil },
		nil, // no privacy function
		func() []camera.Camera { return []camera.Camera{{ID: "x"}} },
	)
	families := gather(t, s)
	if got := unlabeledValue(t, findFamily(t, families, "eneverre_cameras_total")); got != 1 {
		t.Errorf("cameras_total = %v, want 1", got)
	}
	if got := unlabeledValue(t, findFamily(t, families, "eneverre_cameras_connected")); got != 0 {
		t.Errorf("cameras_connected = %v, want 0", got)
	}
}

func TestDBStatsCollector(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "metrics.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Ping(); err != nil {
		t.Fatalf("ping db: %v", err)
	}

	s := New(db, "v",
		func() []media.CameraStatus { return nil }, nil,
		func() []camera.Camera { return nil },
	)
	families := gather(t, s)
	if got := unlabeledValue(t, findFamily(t, families, "eneverre_db_connections_open")); got < 1 {
		t.Errorf("db_connections_open = %v, want >= 1", got)
	}
	if got := unlabeledValue(t, findFamily(t, families, "eneverre_db_connection_wait_count_total")); got != 0 {
		t.Errorf("db_connection_wait_count_total = %v, want 0", got)
	}
}

func TestPrometheusHandler(t *testing.T) {
	rr := httptest.NewRecorder()
	testStore().PrometheusHandler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/metrics", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	body := rr.Body.String()
	for _, want := range []string{"eneverre_cameras_total 2", "eneverre_build_info", "eneverre_cameras_privacy 1"} {
		if !strings.Contains(body, want) {
			t.Errorf("Prometheus output missing %q", want)
		}
	}
}

func TestJSONHandler(t *testing.T) {
	rr := httptest.NewRecorder()
	testStore().JSONHandler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/metrics/json", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q", ct)
	}

	var out map[string]jsonMetric
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	total, ok := out["eneverre_cameras_total"]
	if !ok {
		t.Fatal("eneverre_cameras_total missing from JSON output")
	}
	if v, ok := total.Value.(float64); !ok || v != 2 {
		t.Errorf("cameras_total = %#v, want 2", total.Value)
	}
	if build, ok := out["eneverre_build_info"]; !ok {
		t.Error("eneverre_build_info missing from JSON output")
	} else if build.Type != "GAUGE" || build.Help == "" {
		t.Errorf("build_info = %+v", build)
	}
	// Per-family label ordering is exercised by TestLabelKeyIsOrderIndependent;
	// a second scrape cannot be compared byte-for-byte because the Go runtime
	// collector reports changing goroutine/memory values.
}

func TestLabelKeyIsOrderIndependent(t *testing.T) {
	a := labelKey(map[string]string{"z": "1", "a": "2"})
	b := labelKey(map[string]string{"a": "2", "z": "1"})
	if a != b || a != "a=2,z=1," {
		t.Errorf("labelKey = %q / %q", a, b)
	}
}

func TestExtractValueByType(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	cases := []struct {
		name string
		m    *dto.Metric
		typ  dto.MetricType
		want float64
	}{
		{"counter", &dto.Metric{Counter: &dto.Counter{Value: f(1.5)}}, dto.MetricType_COUNTER, 1.5},
		{"gauge", &dto.Metric{Gauge: &dto.Gauge{Value: f(2.5)}}, dto.MetricType_GAUGE, 2.5},
		{"summary", &dto.Metric{Summary: &dto.Summary{SampleSum: f(3.5)}}, dto.MetricType_SUMMARY, 3.5},
		{"histogram", &dto.Metric{Histogram: &dto.Histogram{SampleSum: f(4.5)}}, dto.MetricType_HISTOGRAM, 4.5},
		{"unknown", &dto.Metric{}, dto.MetricType_UNTYPED, 0},
	}
	for _, tc := range cases {
		if got := extractValue(tc.m, tc.typ); got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, got, tc.want)
		}
	}
}
