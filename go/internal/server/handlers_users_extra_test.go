package server

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eneverre/internal/auth"
	"eneverre/internal/config"
	"eneverre/internal/mediaauth"
	"eneverre/internal/servicetoken"
	"eneverre/internal/store"
)

// withUsersApp builds an App backed by a fresh temp-file SQLite database with
// the real schema applied but no seeded users, so each test controls exactly
// which accounts (and passwords) exist. Requests authenticate with Bearer
// tokens (see adminRequest); HTTP Basic is not accepted.
func withUsersApp(t *testing.T) *App {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := store.Init(db); err != nil {
		t.Fatalf("store.Init: %v", err)
	}
	// Drop the auto-seeded admin (random password) so tests start from a known,
	// empty user set.
	if _, err := db.Exec("DELETE FROM users"); err != nil {
		t.Fatalf("clear users: %v", err)
	}
	if _, err := db.Exec("DELETE FROM tokens"); err != nil {
		t.Fatalf("clear tokens: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	a := &App{db: db, cfg: &config.Config{}}
	ma, err := mediaauth.NewStore(db)
	if err != nil {
		t.Fatalf("mediaauth.NewStore: %v", err)
	}
	a.mediaAuth = ma
	a.serviceTokens = servicetoken.NewStore(db)
	return a
}

func insertUser(t *testing.T, db *sql.DB, username, password, role string) {
	t.Helper()
	if _, err := db.Exec(
		"INSERT INTO users (username, password, role, must_change_password) VALUES (?, ?, ?, 0)",
		username, auth.GeneratePasswordHash(password), role,
	); err != nil {
		t.Fatalf("insert user %q: %v", username, err)
	}
}

func adminRequest(t *testing.T, a *App, method, target, admin, pass, body string) *http.Request {
	t.Helper()
	_ = pass // passwords are only used by the login/change-password tests
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	token := "test-" + admin
	if _, err := a.db.Exec(
		"INSERT INTO tokens (token, username, expires_at, created_at) VALUES (?, ?, ?, 0) "+
			"ON CONFLICT(token) DO UPDATE SET username = excluded.username, expires_at = excluded.expires_at",
		token, admin, time.Now().Add(time.Hour).Unix(),
	); err != nil {
		t.Fatalf("insert test token for %q: %v", admin, err)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}

func TestCleanUsername(t *testing.T) {
	ok := []struct{ in, want string }{
		{"admin", "admin"},
		{"  spaced  ", "spaced"}, // surrounding whitespace trimmed
		{"user.name+tag@example", "user.name+tag@example"},
	}
	for _, tc := range ok {
		got, valid := cleanUsername(tc.in)
		if !valid || got != tc.want {
			t.Errorf("cleanUsername(%q) = (%q, %v); want (%q, true)", tc.in, got, valid, tc.want)
		}
	}
	bad := []string{"", "   ", "has space", "tab\tinside", "line\nbreak", strings.Repeat("x", maxUsernameLen+1)}
	for _, in := range bad {
		if got, valid := cleanUsername(in); valid {
			t.Errorf("cleanUsername(%q) = (%q, true); want rejected", in, got)
		}
	}
}

func TestIsLastAdmin(t *testing.T) {
	a := withUsersApp(t)
	insertUser(t, a.db, "root", "pw", "admin")

	if !a.isLastAdmin("root") {
		t.Error("single admin should be the last admin")
	}
	if a.isLastAdmin("ghost") {
		t.Error("nonexistent user must not be reported as last admin")
	}

	insertUser(t, a.db, "bob", "pw", "user")
	if a.isLastAdmin("bob") {
		t.Error("a non-admin is never the last admin")
	}
	if !a.isLastAdmin("root") {
		t.Error("still the only admin with a plain user present")
	}

	insertUser(t, a.db, "root2", "pw", "admin")
	if a.isLastAdmin("root") {
		t.Error("with two admins, neither is the last admin")
	}
}

func TestCreateUserValidation(t *testing.T) {
	a := withUsersApp(t)
	insertUser(t, a.db, "admin", "adminpw", "admin")

	cases := []struct {
		name string
		body string
		want int
	}{
		{"empty password rejected", `{"username":"newuser","password":""}`, http.StatusUnprocessableEntity},
		{"whitespace username rejected", `{"username":"bad name","password":"x"}`, http.StatusUnprocessableEntity},
		{"empty username rejected", `{"username":"   ","password":"x"}`, http.StatusUnprocessableEntity},
		{"valid create", `{"username":"newuser","password":"secret"}`, http.StatusCreated},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			a.handleCreateUser(w, adminRequest(t, a, http.MethodPost, "/api/users", "admin", "adminpw", tc.body))
			if w.Code != tc.want {
				t.Errorf("status = %d, want %d (body: %s)", w.Code, tc.want, w.Body.String())
			}
		})
	}
}

func TestLastAdminProtection(t *testing.T) {
	t.Run("cannot delete last admin", func(t *testing.T) {
		a := withUsersApp(t)
		insertUser(t, a.db, "admin", "adminpw", "admin")
		w := httptest.NewRecorder()
		r := adminRequest(t, a, http.MethodDelete, "/api/users/admin", "admin", "adminpw", "")
		r.SetPathValue("username", "admin")
		a.handleDeleteUser(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", w.Code)
		}
		var n int
		_ = a.db.QueryRow("SELECT COUNT(*) FROM users WHERE username='admin'").Scan(&n)
		if n != 1 {
			t.Error("last admin was deleted despite the guard")
		}
	})

	t.Run("cannot demote last admin", func(t *testing.T) {
		a := withUsersApp(t)
		insertUser(t, a.db, "admin", "adminpw", "admin")
		w := httptest.NewRecorder()
		r := adminRequest(t, a, http.MethodPut, "/api/users/admin/role", "admin", "adminpw", `{"role":"user"}`)
		r.SetPathValue("username", "admin")
		a.handleUpdateRole(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", w.Code)
		}
		var role string
		_ = a.db.QueryRow("SELECT role FROM users WHERE username='admin'").Scan(&role)
		if role != "admin" {
			t.Errorf("last admin demoted to %q despite the guard", role)
		}
	})

	t.Run("second admin can be deleted", func(t *testing.T) {
		a := withUsersApp(t)
		insertUser(t, a.db, "admin", "adminpw", "admin")
		insertUser(t, a.db, "admin2", "pw", "admin")
		w := httptest.NewRecorder()
		r := adminRequest(t, a, http.MethodDelete, "/api/users/admin2", "admin", "adminpw", "")
		r.SetPathValue("username", "admin2")
		a.handleDeleteUser(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body: %s)", w.Code, w.Body.String())
		}
	})
}

func TestAdminPasswordChangeRevokesSessions(t *testing.T) {
	a := withUsersApp(t)
	insertUser(t, a.db, "admin", "adminpw", "admin")
	insertUser(t, a.db, "bob", "bobpw", "user")
	// Two live sessions for bob that must not survive the reset.
	for _, tok := range []string{"tok1", "tok2"} {
		if _, err := a.db.Exec(
			"INSERT INTO tokens (token, username, expires_at, created_at) VALUES (?, 'bob', 9999999999, 0)", tok,
		); err != nil {
			t.Fatalf("insert token: %v", err)
		}
	}
	// A machine token and an approved-but-unclaimed TV pairing must not
	// outlive an incident-response reset either.
	if _, err := a.db.Exec(
		"INSERT INTO service_tokens (name, username, prefix, token_hash, created_at, expires_at) " +
			"VALUES ('zabbix', 'bob', 'envr_svc_abcd', 'hash', 0, 9999999999)",
	); err != nil {
		t.Fatalf("insert service token: %v", err)
	}
	if _, err := a.db.Exec(
		"INSERT INTO device_login (device_code, user_code, status, username, expires_at) " +
			"VALUES ('dev-code', 'ABC123', 'approved', 'bob', 9999999999)",
	); err != nil {
		t.Fatalf("insert device_login: %v", err)
	}
	w := httptest.NewRecorder()
	r := adminRequest(t, a, http.MethodPut, "/api/users/bob/password", "admin", "adminpw", `{"password":"newpw"}`)
	r.SetPathValue("username", "bob")
	a.handleChangePassword(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", w.Code, w.Body.String())
	}
	var n int
	_ = a.db.QueryRow("SELECT COUNT(*) FROM tokens WHERE username='bob'").Scan(&n)
	if n != 0 {
		t.Errorf("bob still has %d sessions after admin password reset; want 0", n)
	}
	for _, q := range []struct {
		table string
		where string
	}{
		{"service_tokens", "username='bob'"},
		{"device_login", "username='bob'"},
	} {
		if err := a.db.QueryRow("SELECT COUNT(*) FROM " + q.table + " WHERE " + q.where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s still has %d bob rows after admin password reset; want 0", q.table, n)
		}
	}
}

func TestRefreshRotationIsSingleUse(t *testing.T) {
	a := withUsersApp(t)
	a.accessTTL = 3600
	a.refreshTTL = 86400
	insertUser(t, a.db, "bob", "bobpw", "user")
	if _, err := a.db.Exec(
		"INSERT INTO tokens (token, username, expires_at, created_at, refresh_token, refresh_expires_at) " +
			"VALUES ('acc', 'bob', 9999999999, 0, 'refresh-me', 9999999999)",
	); err != nil {
		t.Fatalf("insert token: %v", err)
	}

	do := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/auth/refresh", strings.NewReader(`{"refresh_token":"refresh-me"}`))
		a.handleRefresh(w, r)
		return w
	}

	first := do()
	if first.Code != http.StatusOK {
		t.Fatalf("first refresh = %d, want 200", first.Code)
	}
	// The original refresh token has been consumed; presenting it again (within
	// the retry grace) must not mint a second pair: it gets the same one back.
	second := do()
	if second.Code != http.StatusOK {
		t.Errorf("reused refresh token = %d, want 200 with the same pair", second.Code)
	}
	var p1, p2 struct {
		Token        string `json:"token"`
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.Unmarshal(first.Body.Bytes(), &p1)
	_ = json.Unmarshal(second.Body.Bytes(), &p2)
	if p1.Token == "" || p1 != p2 {
		t.Errorf("reused refresh token minted a different pair: %+v vs %+v", p1, p2)
	}
	var newRefresh sql.NullString
	_ = a.db.QueryRow("SELECT refresh_token FROM tokens WHERE username='bob'").Scan(&newRefresh)
	if !newRefresh.Valid || newRefresh.String == "refresh-me" {
		t.Errorf("refresh token not rotated: %v", newRefresh)
	}
	// Exactly one session row survives (rotation is in place, not append).
	var rows int
	_ = a.db.QueryRow("SELECT COUNT(*) FROM tokens WHERE username='bob'").Scan(&rows)
	if rows != 1 {
		t.Errorf("session rows = %d, want 1", rows)
	}
}
