package server

import (
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// failN records n failed attempts for ip+user through the public API.
func failN(t *testing.T, th *authThrottle, n int, ip, user func(i int) string) {
	t.Helper()
	for i := 0; i < n; i++ {
		release, _, ok := th.begin(ip(i), user(i))
		if !ok {
			t.Fatalf("attempt %d refused before reaching the cap", i)
		}
		release(true)
	}
}

func fixed(s string) func(int) string { return func(int) string { return s } }

func blockedFor(th *authThrottle, ip, user string) bool {
	release, _, ok := th.begin(ip, user)
	if ok {
		release(false)
	}
	return !ok
}

func TestAuthThrottleBlocksAfterUserCap(t *testing.T) {
	th := newAuthThrottle()
	failN(t, th, maxFailsPerUser, fixed("10.0.0.1"), fixed("alice"))
	release, wait, ok := th.begin("10.0.0.1", "alice")
	if ok || wait <= 0 {
		if ok {
			release(false)
		}
		t.Fatalf("expected block with positive wait, got ok=%v wait=%v", ok, wait)
	}
	// Another failing source is blocked for the same username too...
	failN(t, th, 1, fixed("10.0.0.2"), fixed("bob"))
	if !blockedFor(th, "10.0.0.2", "alice") {
		t.Fatal("per-user cap should block a source that is itself failing")
	}
	// ...but another username from that source is fine.
	if blockedFor(th, "10.0.0.2", "carol") {
		t.Fatal("unrelated ip+user should not be blocked")
	}
}

// The per-username cap is unconditional: rotating source addresses must not
// grant an attacker one free guess per address. A success can no longer clear
// the slate while the cap is active (it cannot be attempted), which is the
// price of enforcing the cap; the window self-expires after five minutes.
func TestAuthThrottleUserCapAppliesAcrossSources(t *testing.T) {
	th := newAuthThrottle()
	failN(t, th, maxFailsPerUser, func(i int) string { return "203.0.113." + strconv.Itoa(i) }, fixed("admin"))
	if !blockedFor(th, "198.51.100.20", "admin") {
		t.Fatal("a fresh source bypassed the per-user cap")
	}
	// The clean source is still free to try a different username.
	if blockedFor(th, "198.51.100.20", "bob") {
		t.Fatal("unrelated username should not be blocked by admin's strikes")
	}
	// Expire the window and verify the account is usable again.
	th.mu.Lock()
	for _, e := range th.strikes {
		e.resetAt = time.Now().Add(-time.Second)
	}
	th.mu.Unlock()
	release, _, ok := th.begin("198.51.100.20", "admin")
	if !ok {
		t.Fatal("admin should be usable after the strike window expires")
	}
	release(false)
}

// One IPv6 host normally controls a whole /64; rotating the low bits must not
// produce a fresh throttle key (nor a fresh device/crash-report bucket).
func TestThrottleIPNormalizesIPv6To64(t *testing.T) {
	a := throttleIP("2001:db8:1:2:aaaa:bbbb:cccc:dddd")
	b := throttleIP("2001:db8:1:2:1111:2222:3333:4444")
	if a != b {
		t.Fatalf("same /64 produced different keys: %q vs %q", a, b)
	}
	if a == throttleIP("2001:db8:1:3::1") {
		t.Fatal("different /64s must produce different keys")
	}
	if got := throttleIP("192.0.2.5"); got != "192.0.2.5" {
		t.Fatalf("IPv4 key = %q, want 192.0.2.5", got)
	}
	if got := throttleIP("::ffff:192.0.2.5"); got != "192.0.2.5" {
		t.Fatalf("IPv4-mapped key = %q, want 192.0.2.5", got)
	}
}

func TestAuthThrottleBlocksAfterIPCap(t *testing.T) {
	th := newAuthThrottle()
	failN(t, th, maxFailsPerIP, fixed("10.0.0.9"), func(i int) string { return "user" + strconv.Itoa(i) })
	if !blockedFor(th, "10.0.0.9", "someone-new") {
		t.Fatal("per-IP cap should block even for fresh usernames")
	}
	if blockedFor(th, "10.0.0.10", "someone-new") {
		t.Fatal("other IPs must not be affected")
	}
}

// Attempts in flight count against the cap: a burst of concurrent requests
// must not all pass the check before the first failure is recorded.
func TestAuthThrottleCountsInflight(t *testing.T) {
	th := newAuthThrottle()
	var releases []func(bool)
	for i := 0; i < maxFailsPerIP; i++ {
		release, _, ok := th.begin("10.0.0.5", "u"+strconv.Itoa(i))
		if !ok {
			t.Fatalf("attempt %d refused under the cap", i)
		}
		releases = append(releases, release)
	}
	if !blockedFor(th, "10.0.0.5", "another") {
		t.Fatal("concurrent attempts beyond the cap were admitted")
	}
	for _, rel := range releases {
		rel(false)
	}
	if blockedFor(th, "10.0.0.5", "another") {
		t.Fatal("released attempts must free their slots")
	}
}

func TestNilAuthThrottleIsNoop(t *testing.T) {
	var th *authThrottle
	release, _, ok := th.begin("1.2.3.4", "x")
	if !ok {
		t.Fatal("nil throttle must never block")
	}
	release(true)
}

func TestLoginThrottled(t *testing.T) {
	a := withUsersApp(t)
	a.authThrottle = newAuthThrottle()
	insertUser(t, a.db, "alice", "correct-horse", "admin")

	body := `{"username":"alice","password":"wrong"}`
	var lastCode int
	// Each bad login burns one PBKDF2 pass, so this test costs ~1s of CPU —
	// acceptable for the coverage (the cap must kick in at exactly the limit).
	for i := 0; i < maxFailsPerUser; i++ {
		w := httptest.NewRecorder()
		a.handleLogin(w, httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(body)))
		lastCode = w.Code
	}
	if lastCode != 401 {
		t.Fatalf("failed logins under the cap should be 401, got %d", lastCode)
	}
	w := httptest.NewRecorder()
	a.handleLogin(w, httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(body)))
	if w.Code != 429 {
		t.Fatalf("expected 429 once throttled, got %d", w.Code)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("429 must carry Retry-After")
	}
	// The correct password is throttled too (that's the point: no oracle), and
	// no PBKDF2 pass is spent on it.
	w = httptest.NewRecorder()
	a.handleLogin(w, httptest.NewRequest("POST", "/api/auth/login",
		strings.NewReader(`{"username":"alice","password":"correct-horse"}`)))
	if w.Code != 429 {
		t.Fatalf("expected 429 for correct password while throttled, got %d", w.Code)
	}
}

func TestBasicAuthRejected(t *testing.T) {
	a := withUsersApp(t)
	insertUser(t, a.db, "bob", "hunter2", "admin")

	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/users", nil)
	r.SetBasicAuth("bob", "hunter2")
	if a.requireUser(w, r) != nil {
		t.Fatal("HTTP Basic must not authenticate anymore")
	}
	if w.Code != 401 {
		t.Fatalf("Basic request status = %d, want 401", w.Code)
	}
}

// Behind the same-host proxy every request arrives from 127.0.0.1, so the
// per-IP cap must key on the forwarded client — otherwise one attacker's
// failures lock every user out.
func TestLoginThrottleKeysOnForwardedClient(t *testing.T) {
	a := withUsersApp(t)
	a.authThrottle = newAuthThrottle()
	insertUser(t, a.db, "alice", "correct-horse", "admin")

	login := func(client, user, pass string) int {
		r := httptest.NewRequest("POST", "/api/auth/login",
			strings.NewReader(`{"username":"`+user+`","password":"`+pass+`"}`))
		r.RemoteAddr = "127.0.0.1:40000" // the proxy
		r.Header.Set("X-Forwarded-For", client)
		w := httptest.NewRecorder()
		a.handleLogin(w, r)
		return w.Code
	}
	// Rotate usernames so only the per-IP cap is in play.
	for i := 0; i < maxFailsPerIP; i++ {
		login("203.0.113.66", "nobody"+strconv.Itoa(i), "x")
	}
	if code := login("203.0.113.66", "someone", "x"); code != 429 {
		t.Fatalf("attacker after %d failures = %d, want 429", maxFailsPerIP, code)
	}
	if code := login("198.51.100.20", "alice", "correct-horse"); code != 200 {
		t.Fatalf("another client behind the same proxy = %d, want 200 (not throttled)", code)
	}
}
