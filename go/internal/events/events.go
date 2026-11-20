// Package events records and queries motion events. Timestamps are stored as
// unix seconds and serialized as RFC3339 UTC strings on the wire.
package events

import (
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"eneverre/internal/timeutil"
)

// recordMu serializes RecordMotion's read-merge-write sequence; see the
// comment there.
var recordMu sync.Mutex

// Event is a recorded motion (or other) event for a camera.
type Event struct {
	ID        int64
	CameraID  string
	StartTS   int64
	EndTS     int64
	Type      string
	Source    sql.NullString
	CreatedAt int64
}

// MarshalJSON renders timestamps as RFC3339 UTC strings.
func (e Event) MarshalJSON() ([]byte, error) {
	var src *string
	if e.Source.Valid {
		s := e.Source.String
		src = &s
	}
	return json.Marshal(struct {
		ID        int64   `json:"id"`
		CameraID  string  `json:"camera_id"`
		StartTS   string  `json:"start_ts"`
		EndTS     string  `json:"end_ts"`
		Type      string  `json:"type"`
		Source    *string `json:"source"`
		CreatedAt string  `json:"created_at"`
	}{e.ID, e.CameraID, toRFC3339(e.StartTS), toRFC3339(e.EndTS), e.Type, src, toRFC3339(e.CreatedAt)})
}

func toRFC3339(ts int64) string {
	return time.Unix(ts, 0).UTC().Format("2006-01-02T15:04:05Z")
}

// ParseTimestamp accepts unix seconds (possibly as a numeric string) or an
// RFC3339 string, returning unix seconds. Naive timestamps are treated as UTC.
func ParseTimestamp(value string) (int64, bool) {
	s := strings.TrimSpace(value)
	if s == "" {
		return 0, false
	}
	if isIntString(s) {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, false
		}
		return n, true
	}
	if t, ok := timeutil.ParseISO(s); ok {
		return t.Unix(), true
	}
	return 0, false
}

func isIntString(s string) bool {
	s = strings.TrimPrefix(s, "-")
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

const eventCols = "id, camera_id, start_ts, end_ts, type, source, created_at"

func scanEvent(row interface{ Scan(...any) error }) (Event, error) {
	var e Event
	err := row.Scan(&e.ID, &e.CameraID, &e.StartTS, &e.EndTS, &e.Type, &e.Source, &e.CreatedAt)
	return e, err
}

// RecordMotion records a motion event, extending every overlapping row to the
// union of the ranges. If duration is non-nil and >= 0 the range is
// [ts, ts+duration]; otherwise [ts-pre, ts+post]. Overlap is transitive: a new
// range that bridges two existing rows folds both into one, so a camera's rows
// never stay partially overlapping.
func RecordMotion(db *sql.DB, cameraID string, ts int64, pre, post int, duration *int64, eventType, source string) (Event, error) {
	// The SELECT-merge-UPDATE is not atomic across connections: two concurrent
	// webhooks for the same camera could both see "no overlap" and insert
	// duplicate rows, or overwrite each other's merge with a shorter range.
	// This process is the database's only writer, so an in-process mutex is
	// enough to serialize it (and far simpler than SQLite immediate-transaction
	// plumbing). Events are low-rate; the contention cost is negligible.
	recordMu.Lock()
	defer recordMu.Unlock()

	now := time.Now().Unix()

	var newStart, newEnd int64
	if duration != nil && *duration >= 0 {
		newStart = ts
		newEnd = ts + *duration
	} else {
		newStart = ts - int64(pre)
		newEnd = ts + int64(post)
	}
	if newEnd < newStart {
		newEnd = newStart
	}

	tx, err := db.Begin()
	if err != nil {
		return Event{}, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after a successful Commit

	// Gather the transitive closure of rows that overlap the new range. The
	// range grows as rows are folded in, which can in turn reach rows that did
	// not overlap the new range itself (A [0,16], B [15,25], new [20,30]): keep
	// querying until a pass adds nothing.
	type eventRow struct {
		id, start, end int64
	}
	var overlapping []eventRow
	seen := make(map[int64]bool)
	lo, hi := newStart, newEnd
	for {
		rows, err := tx.Query(
			"SELECT id, start_ts, end_ts FROM events "+
				"WHERE camera_id = ? AND end_ts >= ? AND start_ts <= ? "+
				"ORDER BY start_ts, id",
			cameraID, lo, hi,
		)
		if err != nil {
			return Event{}, err
		}
		added := false
		for rows.Next() {
			var r eventRow
			if err := rows.Scan(&r.id, &r.start, &r.end); err != nil {
				rows.Close()
				return Event{}, err
			}
			if seen[r.id] {
				continue
			}
			seen[r.id] = true
			overlapping = append(overlapping, r)
			added = true
			if r.start < lo {
				lo = r.start
			}
			if r.end > hi {
				hi = r.end
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return Event{}, err
		}
		if !added {
			break
		}
	}

	if len(overlapping) == 0 {
		res, err := tx.Exec(
			"INSERT INTO events (camera_id, start_ts, end_ts, type, source, created_at) "+
				"VALUES (?, ?, ?, ?, ?, ?)",
			cameraID, newStart, newEnd, eventType, source, now,
		)
		if err != nil {
			return Event{}, err
		}
		lastID, err := res.LastInsertId()
		if err != nil {
			return Event{}, err
		}
		ev, err := scanEvent(tx.QueryRow(
			"SELECT "+eventCols+" FROM events WHERE id = ?", lastID,
		))
		if err != nil {
			return Event{}, err
		}
		if err := tx.Commit(); err != nil {
			return Event{}, err
		}
		return ev, nil
	}

	// Keep the row the old implementation extended (the one that starts last)
	// and fold the rest into it: one UPDATE plus one DELETE per absorbed row,
	// all in the same transaction. Type/source stay those of the survivor, as
	// before.
	survivor := overlapping[0]
	for _, r := range overlapping[1:] {
		if r.start > survivor.start || (r.start == survivor.start && r.id > survivor.id) {
			survivor = r
		}
	}
	if _, err := tx.Exec(
		"UPDATE events SET start_ts = ?, end_ts = ? WHERE id = ?",
		lo, hi, survivor.id,
	); err != nil {
		return Event{}, err
	}
	for _, r := range overlapping {
		if r.id == survivor.id {
			continue
		}
		if _, err := tx.Exec("DELETE FROM events WHERE id = ?", r.id); err != nil {
			return Event{}, err
		}
	}
	ev, err := scanEvent(tx.QueryRow(
		"SELECT "+eventCols+" FROM events WHERE id = ?", survivor.id,
	))
	if err != nil {
		return Event{}, err
	}
	if err := tx.Commit(); err != nil {
		return Event{}, err
	}
	return ev, nil
}

// List returns events for a camera (newest first) plus the total matching
// count. since/until are optional (nil to omit).
func List(db *sql.DB, cameraID string, since, until *int64, limit, offset int) ([]Event, int, error) {
	where := []string{"camera_id = ?"}
	args := []any{cameraID}
	if since != nil {
		where = append(where, "end_ts >= ?")
		args = append(args, *since)
	}
	if until != nil {
		where = append(where, "start_ts <= ?")
		args = append(args, *until)
	}
	clause := strings.Join(where, " AND ")

	var total int
	if err := db.QueryRow("SELECT COUNT(*) FROM events WHERE "+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := db.Query(
		"SELECT "+eventCols+" FROM events WHERE "+clause+
			" ORDER BY start_ts DESC LIMIT ? OFFSET ?",
		append(args, limit, offset)...,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := []Event{}
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, e)
	}
	return out, total, rows.Err()
}

// Get returns a single event by id scoped to a camera, or false if absent.
func Get(db *sql.DB, cameraID string, id int64) (Event, bool, error) {
	e, err := scanEvent(db.QueryRow(
		"SELECT "+eventCols+" FROM events WHERE id = ? AND camera_id = ?", id, cameraID,
	))
	if err == sql.ErrNoRows {
		return Event{}, false, nil
	}
	if err != nil {
		return Event{}, false, err
	}
	return e, true, nil
}

// Prune deletes every event whose window ended before cutoff (unix seconds),
// returning how many rows were removed. It is the retention sweep's primitive:
// recordings are pruned by age already, so without this the events table grows
// unbounded and accumulates rows pointing at footage that no longer exists.
// Events still within the window (end_ts >= cutoff) are kept.
func Prune(db *sql.DB, cutoff int64) (int64, error) {
	res, err := db.Exec("DELETE FROM events WHERE end_ts < ?", cutoff)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// Delete removes an event by id scoped to a camera, reporting whether a row
// was deleted.
func Delete(db *sql.DB, cameraID string, id int64) (bool, error) {
	res, err := db.Exec("DELETE FROM events WHERE id = ? AND camera_id = ?", id, cameraID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// DeleteCamera removes every event of a camera (used when the camera is
// deleted), returning how many rows went.
func DeleteCamera(db *sql.DB, cameraID string) (int64, error) {
	res, err := db.Exec("DELETE FROM events WHERE camera_id = ?", cameraID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}
