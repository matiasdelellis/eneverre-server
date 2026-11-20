package events

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// newTestDB opens a throwaway SQLite file with the events table. A file (not
// ":memory:") keeps every pooled connection on the same database; max one
// connection makes the transaction behaviour deterministic anyway.
func newTestDB(t *testing.T) *sql.DB {
	t.Helper()

	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })

	if _, err := db.Exec(`
		CREATE TABLE events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			camera_id TEXT NOT NULL,
			start_ts INTEGER NOT NULL,
			end_ts INTEGER NOT NULL,
			type TEXT NOT NULL DEFAULT 'motion',
			source TEXT,
			created_at INTEGER NOT NULL
		);
		CREATE INDEX idx_events_camera_start ON events(camera_id, start_ts);
	`); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	return db
}

func listEvents(t *testing.T, db *sql.DB, cameraID string) []Event {
	t.Helper()
	evs, total, err := List(db, cameraID, nil, nil, 100, 0)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if total != len(evs) {
		t.Fatalf("list total = %d, rows = %d", total, len(evs))
	}
	return evs
}

func mustRecord(t *testing.T, db *sql.DB, cameraID string, ts int64, pre, post int, duration *int64) Event {
	t.Helper()
	ev, err := RecordMotion(db, cameraID, ts, pre, post, duration, "motion", "webhook")
	if err != nil {
		t.Fatalf("RecordMotion(%d): %v", ts, err)
	}
	return ev
}

func duration(seconds int64) *int64 { return &seconds }

func TestRecordMotionInsertsAndExtends(t *testing.T) {
	db := newTestDB(t)

	first := mustRecord(t, db, "cam", 1000, 5, 5, nil)
	if first.StartTS != 995 || first.EndTS != 1005 {
		t.Fatalf("first event = [%d,%d], want [995,1005]", first.StartTS, first.EndTS)
	}
	if first.Type != "motion" || !first.Source.Valid || first.Source.String != "webhook" {
		t.Fatalf("first event metadata = %q/%v, want motion/webhook", first.Type, first.Source)
	}

	// Overlaps the first event: extends its range instead of inserting.
	second := mustRecord(t, db, "cam", 1003, 5, 5, nil)
	if second.ID != first.ID {
		t.Fatalf("second event id = %d, want the extended row %d", second.ID, first.ID)
	}
	if second.StartTS != 995 || second.EndTS != 1008 {
		t.Fatalf("extended event = [%d,%d], want [995,1008]", second.StartTS, second.EndTS)
	}
	if got := listEvents(t, db, "cam"); len(got) != 1 {
		t.Fatalf("rows after extension = %d, want 1", len(got))
	}
}

func TestRecordMotionMergesTransitiveOverlap(t *testing.T) {
	db := newTestDB(t)

	// Two disjoint events, then a third that bridges both. The old
	// "most recent overlapping row only" implementation left A and B behind as
	// two partially overlapping rows.
	mustRecord(t, db, "cam", 100, 0, 10, nil) // [100,110]
	mustRecord(t, db, "cam", 200, 0, 10, nil) // [200,210]
	mustRecord(t, db, "cam", 105, 0, 0, duration(100))

	evs := listEvents(t, db, "cam")
	if len(evs) != 1 {
		t.Fatalf("rows after bridging event = %d, want 1: %+v", len(evs), evs)
	}
	if evs[0].StartTS != 100 || evs[0].EndTS != 210 {
		t.Fatalf("merged event = [%d,%d], want [100,210]", evs[0].StartTS, evs[0].EndTS)
	}
}

func TestRecordMotionFoldsLegacyOverlappingRows(t *testing.T) {
	db := newTestDB(t)

	// Simulate rows written by the old implementation: A and B overlap each
	// other. A new range overlaps only B, but the expanded union reaches A.
	if _, err := db.Exec(
		"INSERT INTO events (camera_id, start_ts, end_ts, type, source, created_at) VALUES " +
			"('cam', 0, 10, 'motion', 'a', 1), ('cam', 9, 20, 'motion', 'b', 1)",
	); err != nil {
		t.Fatalf("seed legacy rows: %v", err)
	}

	mustRecord(t, db, "cam", 19, 0, 0, duration(11)) // [19,30]

	evs := listEvents(t, db, "cam")
	if len(evs) != 1 {
		t.Fatalf("rows after folding legacy data = %d, want 1: %+v", len(evs), evs)
	}
	if evs[0].StartTS != 0 || evs[0].EndTS != 30 {
		t.Fatalf("merged legacy event = [%d,%d], want [0,30]", evs[0].StartTS, evs[0].EndTS)
	}
}

func TestRecordMotionKeepsDisjointEvents(t *testing.T) {
	db := newTestDB(t)

	mustRecord(t, db, "cam", 100, 0, 10, nil) // [100,110]
	mustRecord(t, db, "cam", 200, 0, 10, nil) // [200,210]

	evs := listEvents(t, db, "cam")
	if len(evs) != 2 {
		t.Fatalf("disjoint rows = %d, want 2", len(evs))
	}
	// List is newest first.
	if evs[0].StartTS != 200 || evs[1].StartTS != 100 {
		t.Fatalf("disjoint events = [%d,%d], want [200,100]", evs[0].StartTS, evs[1].StartTS)
	}
}

func TestRecordMotionDurationSemantics(t *testing.T) {
	db := newTestDB(t)

	// A duration (even zero) wins over pre/post.
	zero := mustRecord(t, db, "cam", 500, 5, 5, duration(0))
	if zero.StartTS != 500 || zero.EndTS != 500 {
		t.Fatalf("duration 0 = [%d,%d], want [500,500]", zero.StartTS, zero.EndTS)
	}

	sixty := mustRecord(t, db, "cam", 600, 5, 5, duration(60))
	if sixty.StartTS != 600 || sixty.EndTS != 660 {
		t.Fatalf("duration 60 = [%d,%d], want [600,660]", sixty.StartTS, sixty.EndTS)
	}

	// Negative pre/post still produce a well-ordered range.
	backwards := mustRecord(t, db, "cam", 700, 10, -20, nil)
	if backwards.EndTS < backwards.StartTS {
		t.Fatalf("backwards range = [%d,%d], end before start", backwards.StartTS, backwards.EndTS)
	}
}

func TestListGetPruneDelete(t *testing.T) {
	db := newTestDB(t)

	a := mustRecord(t, db, "cam1", 100, 0, 10, nil) // [100,110]
	b := mustRecord(t, db, "cam1", 200, 0, 10, nil) // [200,210]
	mustRecord(t, db, "cam2", 150, 0, 10, nil)

	since, until := int64(105), int64(205)
	evs, total, err := List(db, "cam1", &since, &until, 10, 0)
	if err != nil {
		t.Fatalf("List window: %v", err)
	}
	if total != 2 || len(evs) != 2 {
		t.Fatalf("List window = %d/%d, want 2/2", len(evs), total)
	}

	evs, total, err = List(db, "cam1", nil, nil, 1, 1)
	if err != nil {
		t.Fatalf("List page: %v", err)
	}
	if total != 2 || len(evs) != 1 || evs[0].ID != a.ID {
		t.Fatalf("List page = %d rows, total %d, id %d; want 1/2/%d", len(evs), total, evs[0].ID, a.ID)
	}

	if got, found, err := Get(db, "cam1", b.ID); err != nil || !found || got.ID != b.ID {
		t.Fatalf("Get cam1/%d = %+v, %v, %v", b.ID, got, found, err)
	}
	if _, found, err := Get(db, "cam2", b.ID); err != nil || found {
		t.Fatalf("Get cam2/%d found=%v err=%v, want scoped miss", b.ID, found, err)
	}

	if ok, err := Delete(db, "cam2", a.ID); err != nil || ok {
		t.Fatalf("Delete wrong camera = %v, %v; want false, nil", ok, err)
	}
	if ok, err := Delete(db, "cam1", a.ID); err != nil || !ok {
		t.Fatalf("Delete cam1/%d = %v, %v; want true, nil", a.ID, ok, err)
	}

	// cam2's event [150,160] ends before cutoff 155? No: end 160 >= 155.
	if n, err := Prune(db, 155); err != nil || n != 0 {
		t.Fatalf("Prune(155) = %d, %v; want 0, nil", n, err)
	}
	if n, err := Prune(db, 161); err != nil || n != 1 {
		t.Fatalf("Prune(161) = %d, %v; want 1, nil", n, err)
	}

	if n, err := DeleteCamera(db, "cam1"); err != nil || n != 1 {
		t.Fatalf("DeleteCamera(cam1) = %d, %v; want 1, nil", n, err)
	}
	if evs := listEvents(t, db, "cam1"); len(evs) != 0 {
		t.Fatalf("cam1 rows after DeleteCamera = %d, want 0", len(evs))
	}
}
