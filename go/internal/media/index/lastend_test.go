package index

import (
	"path/filepath"
	"testing"
	"time"
)

func TestLastEnd(t *testing.T) {
	idx, err := Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	if _, ok, err := idx.LastEnd("cam"); ok || err != nil {
		t.Fatalf("empty path: ok=%v err=%v", ok, err)
	}
	t0 := time.Unix(1_700_000_000, 0)
	add := func(path, name string, start time.Time, dur float64) {
		t.Helper()
		if err := idx.Insert(Segment{Fpath: name, Path: path, Start: start, Duration: dur}); err != nil {
			t.Fatal(err)
		}
	}
	add("cam", "a", t0, 60)
	add("cam", "b", t0.Add(time.Minute), 63)               // ends last
	add("cam", "c", t0.Add(time.Minute+58*time.Second), 1) // starts last
	add("other", "d", t0.Add(time.Hour), 60)
	end, ok, err := idx.LastEnd("cam")
	if err != nil || !ok || !end.Equal(t0.Add(time.Minute+63*time.Second)) {
		t.Fatalf("LastEnd = %v, %v, %v", end, ok, err)
	}
}
