package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type refreshTestPair struct {
	Token        string `json:"token"`
	RefreshToken string `json:"refresh_token"`
}

func loginForRefreshTest(t *testing.T, a *App) refreshTestPair {
	t.Helper()
	body := `{"username":"alice","password":"pw"}`
	r := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("login = %d: %s", w.Code, w.Body.String())
	}
	var out refreshTestPair
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode login: %v", err)
	}
	return out
}

func refreshForTest(t *testing.T, a *App, refresh string) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"refresh_token":"` + refresh + `"}`
	r := httptest.NewRequest(http.MethodPost, "/api/auth/refresh", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	return w
}

// TestLogoutWithoutBody keeps the historical contract: a POST with just the
// Bearer header still logs out (the refresh token body is optional).
func TestLogoutWithoutBody(t *testing.T) {
	a := withUsersApp(t)
	a.accessTTL = 3600
	a.refreshTTL = 86400
	insertUser(t, a.db, "alice", "pw", "user")

	pair := loginForRefreshTest(t, a)
	r := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	r.Header.Set("Authorization", "Bearer "+pair.Token)
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("logout = %d: %s", w.Code, w.Body.String())
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM tokens WHERE username = 'alice'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("tokens left after logout = %d, want 0", n)
	}
}

// TestLogoutAfterRefreshRevokesRotatedSession covers the logout/refresh race:
// a client that captured its tokens before an in-flight rotation sends the
// (already consumed) access token plus its refresh token. The access token no
// longer names the row, but the refresh token is in refresh_prev, so logout
// must still revoke the session instead of silently leaving it alive.
func TestLogoutAfterRefreshRevokesRotatedSession(t *testing.T) {
	a := withUsersApp(t)
	a.accessTTL = 3600
	a.refreshTTL = 86400
	insertUser(t, a.db, "alice", "pw", "user")

	first := loginForRefreshTest(t, a)

	w := refreshForTest(t, a, first.RefreshToken)
	if w.Code != http.StatusOK {
		t.Fatalf("refresh = %d: %s", w.Code, w.Body.String())
	}
	var second refreshTestPair
	if err := json.Unmarshal(w.Body.Bytes(), &second); err != nil {
		t.Fatalf("decode refresh: %v", err)
	}

	body := `{"refresh_token":"` + first.RefreshToken + `"}`
	r := httptest.NewRequest(http.MethodPost, "/api/auth/logout", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+first.Token)
	w = httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("logout = %d: %s", w.Code, w.Body.String())
	}

	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM tokens WHERE username = 'alice'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("tokens left after racing logout = %d, want 0", n)
	}
	if err := a.db.QueryRow("SELECT COUNT(*) FROM refresh_used").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("refresh history left after logout = %d, want 0", n)
	}
	if w := refreshForTest(t, a, second.RefreshToken); w.Code != http.StatusUnauthorized {
		t.Fatalf("rotated refresh token survived logout: %d", w.Code)
	}
}

func TestRefreshReuseAfterMultipleRotationsRevokesFamily(t *testing.T) {
	a := withUsersApp(t)
	a.accessTTL = 3600
	a.refreshTTL = 86400
	insertUser(t, a.db, "alice", "pw", "user")

	first := loginForRefreshTest(t, a)

	// R1 -> R2 -> R3. R1 is no longer refresh_prev (R2 is), but it is still in
	// refresh_used; replaying it is theft, not an unknown token.
	w := refreshForTest(t, a, first.RefreshToken)
	if w.Code != http.StatusOK {
		t.Fatalf("first refresh = %d: %s", w.Code, w.Body.String())
	}
	var second refreshTestPair
	if err := json.Unmarshal(w.Body.Bytes(), &second); err != nil {
		t.Fatal(err)
	}
	w = refreshForTest(t, a, second.RefreshToken)
	if w.Code != http.StatusOK {
		t.Fatalf("second refresh = %d: %s", w.Code, w.Body.String())
	}
	var third refreshTestPair
	if err := json.Unmarshal(w.Body.Bytes(), &third); err != nil {
		t.Fatal(err)
	}

	if w := refreshForTest(t, a, first.RefreshToken); w.Code != http.StatusUnauthorized {
		t.Fatalf("replay of an older consumed token = %d, want 401", w.Code)
	}
	// The whole family must be gone, including the token the attacker rotated to.
	if w := refreshForTest(t, a, third.RefreshToken); w.Code != http.StatusUnauthorized {
		t.Fatalf("family survived reuse detection: %d", w.Code)
	}
	var tokens, history int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM tokens WHERE username = 'alice'").Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow("SELECT COUNT(*) FROM refresh_used").Scan(&history); err != nil {
		t.Fatal(err)
	}
	if tokens != 0 || history != 0 {
		t.Fatalf("after family revocation: tokens=%d history=%d, want 0/0", tokens, history)
	}
}

func TestRefreshReuseDetection(t *testing.T) {
	a := withUsersApp(t)
	a.accessTTL = 3600
	a.refreshTTL = 86400
	insertUser(t, a.db, "alice", "pw", "user")

	first := loginForRefreshTest(t, a)

	// First rotation: R1 -> R2.
	w := refreshForTest(t, a, first.RefreshToken)
	if w.Code != http.StatusOK {
		t.Fatalf("first refresh = %d: %s", w.Code, w.Body.String())
	}
	var second refreshTestPair
	if err := json.Unmarshal(w.Body.Bytes(), &second); err != nil {
		t.Fatalf("decode first refresh: %v", err)
	}

	// An immediate replay of R1 is the retry path (lost response): it gets
	// back the pair the first rotation minted, without rotating again, and
	// that R2 stays usable.
	w = refreshForTest(t, a, first.RefreshToken)
	if w.Code != http.StatusOK {
		t.Fatalf("immediate replay = %d, want 200: %s", w.Code, w.Body.String())
	}
	var replayed refreshTestPair
	if err := json.Unmarshal(w.Body.Bytes(), &replayed); err != nil {
		t.Fatalf("decode replay: %v", err)
	}
	if replayed != second {
		t.Fatalf("immediate replay returned %+v, want the already-minted %+v", replayed, second)
	}
	w = refreshForTest(t, a, second.RefreshToken)
	if w.Code != http.StatusOK {
		t.Fatalf("R2 after immediate replay = %d: %s", w.Code, w.Body.String())
	}
	var third refreshTestPair
	if err := json.Unmarshal(w.Body.Bytes(), &third); err != nil {
		t.Fatalf("decode second refresh: %v", err)
	}

	// A replay after the grace window is theft: revoke the session, so the
	// attacker's rotated token dies too.
	if _, err := a.db.Exec(
		"UPDATE tokens SET refresh_prev_used_at = ? WHERE refresh_prev = ?",
		1, second.RefreshToken,
	); err != nil {
		t.Fatalf("age the rotated token: %v", err)
	}
	if w := refreshForTest(t, a, second.RefreshToken); w.Code != http.StatusUnauthorized {
		t.Fatalf("late replay = %d, want 401", w.Code)
	}
	if w := refreshForTest(t, a, third.RefreshToken); w.Code != http.StatusUnauthorized {
		t.Fatalf("session survived a late replay: %d", w.Code)
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM tokens WHERE username = 'alice'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("tokens left after reuse revocation = %d", n)
	}
}
