package server

import (
	"database/sql"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"eneverre/internal/auth"
)

// maxPasswordLen bounds every password handed to PBKDF2 (login verify and the
// set/change-password endpoints). A multi-MB password would make each hash
// catastrophically CPU-heavy (600k iterations), so we reject it before hashing.
// Enforcing the same limit on the write paths means an oversized password can
// never be stored, so login never has to reconcile one. Real passwords are far
// shorter, so legitimate users are unaffected.
const maxPasswordLen = 1024

// passwordTooLong reports whether pw exceeds maxPasswordLen and, if so, writes a
// 422. Rejecting on length alone leaks nothing about a username, so it is safe
// on the unauthenticated login path.
func passwordTooLong(w http.ResponseWriter, pw string) bool {
	if len(pw) > maxPasswordLen {
		httpError(w, http.StatusUnprocessableEntity, "Password too long")
		return true
	}
	return false
}

// Token lifetimes are configurable via the [auth] section
// (access_token_ttl_hours / refresh_token_ttl_days) and resolved into
// a.accessTTL / a.refreshTTL (seconds) at startup; see server.New.

// --- browser login / logout ----------------------------------------------

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	// DeviceName is an optional human label for the session (e.g. "Chrome on
	// laptop"). When set it is stored on the token so the session manager can
	// distinguish logins, matching the device-login flow. Empty -> NULL.
	DeviceName string `json:"device_name"`
}

type loginResponse struct {
	Token            string  `json:"token"`
	ExpiresAt        int64   `json:"expires_at"`
	RefreshToken     string  `json:"refresh_token"`
	RefreshExpiresAt int64   `json:"refresh_expires_at"`
	Username         string  `json:"username"`
	FirstName        *string `json:"first_name"`
	LastName         *string `json:"last_name"`
	Role             string  `json:"role"`
	IsAdmin          bool    `json:"is_admin"`
	// MustChangePassword tells the client to force the user through the
	// change-password flow before using the app (set for the seeded admin and
	// whenever an admin flags an account). Cleared by a successful self change.
	MustChangePassword bool `json:"must_change_password"`
}

func (a *App) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if passwordTooLong(w, req.Password) {
		return
	}
	// Usernames are created through cleanUsername (max 64, no whitespace), so
	// a longer one cannot exist. Reject it before it becomes a throttle key or
	// a log field; the generic 401 leaks nothing and costs no PBKDF2 pass.
	if len(req.Username) > maxUsernameLen {
		httpError(w, http.StatusUnauthorized, "Invalid credentials")
		return
	}
	// Throttle check before the DB hit and (crucially) before any PBKDF2 pass.
	// The reservation is released with the outcome on every return below.
	release, wait, ok := a.authThrottle.begin(a.proxyTrust.clientIP(r), req.Username)
	if !ok {
		throttleExceeded(w, wait)
		return
	}
	failed := true
	defer func() { release(failed) }()
	var stored, role string
	var firstName, lastName sql.NullString
	var mustChange bool
	err := a.db.QueryRow(
		"SELECT password, role, first_name, last_name, must_change_password FROM users WHERE username = ?",
		req.Username,
	).Scan(&stored, &role, &firstName, &lastName, &mustChange)
	if err != nil {
		// Unknown user: hash a dummy so a missing account costs the same as a
		// present one. Doing this ONLY here (not also after a real hash on the
		// wrong-password path) keeps both branches at exactly one PBKDF2 pass —
		// otherwise "valid user, wrong password" would run two hashes and take
		// ~2x as long, leaking which usernames exist.
		auth.BurnPasswordCheck(req.Password)
		a.logAuthFailure(r, req.Username, "invalid_credentials")
		httpError(w, http.StatusUnauthorized, "Invalid credentials")
		return
	}
	if !auth.CheckPasswordHash(stored, req.Password) {
		a.logAuthFailure(r, req.Username, "invalid_credentials")
		httpError(w, http.StatusUnauthorized, "Invalid credentials")
		return
	}
	failed = false
	token := auth.TokenURLSafe(32)
	refresh := auth.TokenURLSafe(32)
	now := time.Now().Unix()
	expiresAt := now + a.accessTTL
	refreshExpiresAt := now + a.refreshTTL
	deviceName := cleanDeviceName(req.DeviceName)
	// No client-supplied label: derive one from the User-Agent so browser
	// logins ("Chrome · Linux") are distinguishable in the session list
	// instead of showing blank. Best-effort and spoofable — not a security id.
	if !deviceName.Valid {
		deviceName = cleanDeviceName(deviceNameFromUA(r.UserAgent()))
	}
	a.cleanupExpiredTokens()
	if _, err := a.db.Exec(
		"INSERT INTO tokens (token, username, expires_at, created_at, device_name, refresh_token, refresh_expires_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?)",
		token, req.Username, expiresAt, now, deviceName, refresh, refreshExpiresAt,
	); err != nil {
		httpError(w, http.StatusInternalServerError, "Could not create session")
		return
	}
	writeJSON(w, http.StatusOK, loginResponse{
		Token:              token,
		ExpiresAt:          expiresAt,
		RefreshToken:       refresh,
		RefreshExpiresAt:   refreshExpiresAt,
		Username:           req.Username,
		FirstName:          nullStrPtr(firstName),
		LastName:           nullStrPtr(lastName),
		Role:               role,
		IsAdmin:            role == "admin",
		MustChangePassword: mustChange,
	})
}

// cleanupExpiredTokens deletes dead sessions: renewable ones past their
// refresh-window + grace, and non-renewable (device-flow or legacy) ones past
// their access expiry + grace. The grace keeps tokens visible in the sessions
// list for a while after they expire. Called on every login and on a
// background ticker when [auth] cleanup_interval_minutes > 0.
func (a *App) cleanupExpiredTokens() {
	cut := time.Now().Unix() - a.cleanupGrace
	_, _ = a.db.Exec(
		"DELETE FROM tokens WHERE (refresh_token IS NOT NULL AND refresh_expires_at < ?) "+
			"OR (refresh_token IS NULL AND expires_at < ?)",
		cut, cut,
	)
	// Drop history whose session row is gone; keep it for as long as the
	// session lives so replay detection spans the whole refresh chain.
	_, _ = a.db.Exec("DELETE FROM refresh_used WHERE session_id NOT IN (SELECT id FROM tokens)")
}

type refreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

// refreshReuseGrace bounds how long a just-consumed refresh token may be
// presented again without being treated as theft. A client whose refresh
// response was lost (timeout, network switch, OkHttp silently resending the
// POST) still holds the consumed token; a retry within this window is answered
// with the pair that rotation already minted, so the client recovers instead
// of being logged out. (Refusing it would not save the session either: the
// client never saw the new pair.) A replay after the window revokes the whole
// session instead.
const refreshReuseGrace = 30 * time.Second

// handleRefresh exchanges a valid refresh token for a fresh access token,
// rotating both secrets in place on the same row (so the session list grows
// per login, never per refresh) and sliding both expiries forward. Device-flow
// sessions also carry a refresh token and use the same path.
func (a *App) handleRefresh(w http.ResponseWriter, r *http.Request) {
	var req refreshRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.RefreshToken == "" {
		httpError(w, http.StatusUnauthorized, "Invalid refresh token")
		return
	}
	now := time.Now().Unix()
	newToken := auth.TokenURLSafe(32)
	newRefresh := auth.TokenURLSafe(32)
	expiresAt := now + a.accessTTL
	newRefreshExpiresAt := now + a.refreshTTL
	// Rotate in a conditional UPDATE: the old refresh token is consumed
	// atomically, so two concurrent requests with the same token can't both
	// mint a new pair — the first flips refresh_token, the second's WHERE no
	// longer matches (RowsAffected 0). A trigger on refresh_prev records every
	// consumed token in refresh_used in that same statement, so a replay after
	// more than one rotation (when refresh_prev already names a newer token) is
	// still recognized as theft. (NULL/0 refresh_expires_at means "never
	// expires", matching the old semantics.)
	res, err := a.db.Exec(
		"UPDATE tokens SET token = ?, expires_at = ?, refresh_prev = ?, refresh_prev_used_at = ?, "+
			"refresh_token = ?, refresh_expires_at = ? "+
			"WHERE refresh_token = ? AND (refresh_expires_at IS NULL OR refresh_expires_at = 0 OR refresh_expires_at > ?)",
		newToken, expiresAt, req.RefreshToken, now, newRefresh, newRefreshExpiresAt, req.RefreshToken, now,
	)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "Could not refresh session")
		return
	}
	if n, _ := res.RowsAffected(); n == 1 {
		a.writeRefreshResponse(w, newToken, expiresAt, newRefresh, newRefreshExpiresAt)
		return
	}
	// Nothing rotated: the token is unknown, expired, or was already
	// consumed. If it matches a recent refresh_prev it is a replay; inside
	// the retry grace hand back the pair that rotation minted (the row
	// still holds it, since refresh_prev only names the token consumed by
	// the latest rotation), outside revoke the session so a stolen token
	// cannot keep the attacker logged in.
	var id int64
	var username sql.NullString
	var usedAt sql.NullInt64
	var curToken, curRefresh sql.NullString
	var curExpires, curRefreshExpires sql.NullInt64
	err = a.db.QueryRow(
		"SELECT id, username, refresh_prev_used_at, token, expires_at, refresh_token, refresh_expires_at "+
			"FROM tokens WHERE refresh_prev = ?",
		req.RefreshToken,
	).Scan(&id, &username, &usedAt, &curToken, &curExpires, &curRefresh, &curRefreshExpires)
	switch {
	case err == nil:
		replayedLate := !usedAt.Valid || now-usedAt.Int64 > int64(refreshReuseGrace.Seconds())
		if replayedLate {
			if err := a.revokeSession(id); err != nil {
				slog.Error("refresh reuse revocation failed", "session", id, "err", err)
				httpError(w, http.StatusInternalServerError, "Could not refresh session")
				return
			}
			a.secLog.event(secLogIP(a.proxyTrust.clientIP(r), r),
				"authentication_failure", username.String, r.URL.Path, "refresh_token_reuse")
			httpError(w, http.StatusUnauthorized, "Invalid refresh token")
			return
		}
		if !curToken.Valid || !curRefresh.Valid {
			httpError(w, http.StatusUnauthorized, "Invalid refresh token")
			return
		}
		a.writeRefreshResponse(w, curToken.String, curExpires.Int64, curRefresh.String, curRefreshExpires.Int64)
		return
	case err != sql.ErrNoRows:
		httpError(w, http.StatusInternalServerError, "Could not refresh session")
		return
	}
	// A consumed token that is no longer refresh_prev but is in the session's
	// history is a replay after one or more later rotations: theft. Revoke the
	// whole family (the row and every consumed token), so an attacker who kept
	// rotating cannot remain logged in while the victim is locked out.
	var sessionID int64
	err = a.db.QueryRow("SELECT session_id FROM refresh_used WHERE token = ?", req.RefreshToken).Scan(&sessionID)
	switch {
	case err == nil:
		var owner sql.NullString
		_ = a.db.QueryRow("SELECT username FROM tokens WHERE id = ?", sessionID).Scan(&owner)
		if err := a.revokeSession(sessionID); err != nil {
			slog.Error("refresh reuse revocation failed", "session", sessionID, "err", err)
			httpError(w, http.StatusInternalServerError, "Could not refresh session")
			return
		}
		a.secLog.event(secLogIP(a.proxyTrust.clientIP(r), r),
			"authentication_failure", owner.String, r.URL.Path, "refresh_token_reuse")
		httpError(w, http.StatusUnauthorized, "Invalid refresh token")
		return
	case err != sql.ErrNoRows:
		httpError(w, http.StatusInternalServerError, "Could not refresh session")
		return
	}
	// Opportunistically prune a row that was simply expired.
	_, _ = a.db.Exec(
		"DELETE FROM tokens WHERE refresh_token = ? AND refresh_expires_at > 0 AND refresh_expires_at < ?",
		req.RefreshToken, now,
	)
	httpError(w, http.StatusUnauthorized, "Invalid refresh token")
}

// revokeSession deletes a session row and its refresh history atomically. Used
// by refresh-token reuse detection: a partial revoke (history gone, row alive)
// would let a thief keep the rotated token.
func (a *App) revokeSession(id int64) error {
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("DELETE FROM refresh_used WHERE session_id = ?", id); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM tokens WHERE id = ?", id); err != nil {
		return err
	}
	return tx.Commit()
}

// writeRefreshResponse answers a refresh with the session's current pair.
func (a *App) writeRefreshResponse(w http.ResponseWriter, token string, expiresAt int64, refresh string, refreshExpiresAt int64) {
	response := map[string]any{
		"token":              token,
		"expires_at":         expiresAt,
		"refresh_token":      refresh,
		"refresh_expires_at": refreshExpiresAt,
	}
	// Include the effective role so clients that cache it (web/Android) can
	// notice a role change without a fresh login. Best-effort: the session was
	// already rotated successfully.
	var role string
	if err := a.db.QueryRow(
		"SELECT COALESCE(NULLIF(t.role, ''), u.role) FROM tokens t "+
			"JOIN users u ON u.username = t.username WHERE t.refresh_token = ?", refresh,
	).Scan(&role); err == nil && role != "" {
		response["role"] = role
		response["is_admin"] = role == "admin"
	}
	writeJSON(w, http.StatusOK, response)
}

// logoutRequest carries the session's refresh token so a logout can still
// revoke the session when it races a token rotation: by the time this request
// lands, the access token the client captured may no longer be the row's
// current token. The refresh token (or its just-consumed predecessor) still
// names the row.
type logoutRequest struct {
	RefreshToken string `json:"refresh_token"`
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	var req logoutRequest
	if !decodeOptionalJSON(w, r, &req) {
		return
	}
	access := auth.BearerToken(r)
	u := a.currentUser(r)
	if u != nil && u.IsService() {
		httpError(w, http.StatusForbidden, "Machine tokens cannot perform this action")
		return
	}
	refresh := strings.TrimSpace(req.RefreshToken)
	// A valid access token is enough (the normal path). Without one, the
	// refresh token is the credential that lets the client finish a logout
	// that raced a rotation. Neither -> unauthenticated.
	if u == nil && refresh == "" {
		a.unauthorized(w)
		return
	}
	// Delete by any secret that names the session: the current access token,
	// the current refresh token, or the refresh token just consumed by a
	// rotation (refresh_prev). This is intentionally idempotent: a logout of
	// an already-rotated/deleted session succeeds without revealing which
	// credential matched.
	_, err := a.db.Exec(
		"DELETE FROM tokens WHERE token = ? OR refresh_token = ? OR refresh_prev = ?",
		access, refresh, refresh,
	)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "Could not log out")
		return
	}
	// Best-effort: the session is gone either way; history rows without a
	// session are rejected forever and swept by the periodic cleaner.
	_, _ = a.db.Exec("DELETE FROM refresh_used WHERE session_id NOT IN (SELECT id FROM tokens)")
	writeJSON(w, http.StatusOK, map[string]string{"message": "Logged out"})
}

// --- device login flow ----------------------------------------------------

const deviceNameMax = 120

func cleanDeviceName(raw string) sql.NullString {
	s := strings.TrimSpace(raw)
	if s == "" {
		return sql.NullString{}
	}
	if len(s) > deviceNameMax {
		s = s[:deviceNameMax]
	}
	return sql.NullString{String: s, Valid: true}
}

func (a *App) cleanupExpiredDevices() {
	_, _ = a.db.Exec("DELETE FROM device_login WHERE expires_at < ?", time.Now().Unix())
}

func (a *App) handleCreateDevice(w http.ResponseWriter, r *http.Request) {
	// Unauthenticated and one row per call, so cap it per client: without a
	// limit a script could grow device_login without bound (rows live 300s).
	if ok, wait := a.deviceCreateLimit.allow("ip:" + throttleIP(a.proxyTrust.clientIP(r))); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		httpError(w, http.StatusTooManyRequests, "Too many pairing codes requested; try again later")
		return
	}
	a.cleanupExpiredDevices()
	deviceCode := auth.TokenURLSafe(16)
	// 3 bytes = 6 hex chars = 24 bits. Pairing codes expire in 300s and
	// device/verify is rate-limited per user and client IP, so the shorter,
	// easier-to-read code is safe: guessing it within the window is not
	// practical at the allowed attempt rate.
	userCode := strings.ToUpper(auth.TokenHex(3))
	for i := 0; i < 5; i++ {
		var n int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM device_login WHERE user_code = ?", userCode).Scan(&n); err != nil || n == 0 {
			break
		}
		userCode = strings.ToUpper(auth.TokenHex(3))
	}
	expiresAt := time.Now().Unix() + 300
	name := cleanDeviceName(r.URL.Query().Get("device_name"))
	if _, err := a.db.Exec(
		"INSERT INTO device_login (device_code, user_code, status, username, expires_at, device_name) "+
			"VALUES (?, ?, ?, ?, ?, ?)",
		deviceCode, userCode, "pending", nil, expiresAt, name,
	); err != nil {
		httpError(w, http.StatusInternalServerError, "Could not create device code")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"device_code": deviceCode,
		"user_code":   userCode,
		"expires_in":  300,
		"device_name": nullStrPtr(name),
	})
}

func (a *App) handleCheckDevice(w http.ResponseWriter, r *http.Request) {
	deviceCode := r.PathValue("device_code")
	var status string
	var username, deviceName sql.NullString
	var expiresAt int64
	err := a.db.QueryRow(
		"SELECT status, username, expires_at, device_name FROM device_login WHERE device_code = ?",
		deviceCode,
	).Scan(&status, &username, &expiresAt, &deviceName)
	if err == sql.ErrNoRows {
		httpError(w, http.StatusNotFound, "Invalid device")
		return
	}
	if err != nil {
		httpError(w, http.StatusInternalServerError, "Lookup failed")
		return
	}
	name := nullStrPtr(deviceName)
	now := time.Now().Unix()

	if status == "expired" {
		writeJSON(w, http.StatusOK, map[string]any{"status": "expired", "device_name": name})
		return
	}
	if expiresAt < now {
		_, _ = a.db.Exec("UPDATE device_login SET status='expired' WHERE device_code = ?", deviceCode)
		writeJSON(w, http.StatusOK, map[string]any{"status": "expired", "device_name": name})
		return
	}
	if status == "approved" {
		// Claim the approval atomically before minting anything: two polls
		// racing on an approved code used to both INSERT a token (the claim
		// was an unconditional UPDATE after the insert), handing out a second
		// session nobody sees in the pairing flow.
		res, err := a.db.Exec("UPDATE device_login SET status='expired' WHERE device_code = ? AND status='approved'", deviceCode)
		if err != nil {
			httpError(w, http.StatusInternalServerError, "Lookup failed")
			return
		}
		if n, _ := res.RowsAffected(); n != 1 {
			writeJSON(w, http.StatusOK, map[string]any{"status": "expired", "device_name": name})
			return
		}
		// A user flagged to change the password must not be able to hand a
		// device a working session before doing so. Approval normally can't
		// happen (requireHuman blocks it), but a code approved just before the
		// flag was set must not mint a bypass.
		sessionRole := auth.RoleUser
		if username.Valid {
			var mustChange bool
			if err := a.db.QueryRow(
				"SELECT role, must_change_password FROM users WHERE username = ?", username.String,
			).Scan(&sessionRole, &mustChange); err != nil {
				_, _ = a.db.Exec("UPDATE device_login SET status='approved' WHERE device_code = ? AND status='expired'", deviceCode)
				httpError(w, http.StatusInternalServerError, "Could not create session")
				return
			}
			if mustChange {
				httpErrorCode(w, http.StatusForbidden, "password_change_required",
					"Password change required")
				return
			}
		}
		token := auth.TokenURLSafe(16)
		// Device sessions inherit the user's role, but admin is clamped to
		// ordinary user: a TV needs live/playback/PTZ/privacy, never user or
		// camera administration. The token-role override keeps that scope even
		// if the approving account is an admin.
		tokenExpiresAt := now + a.accessTTL
		// A refresh token is issued alongside the access token: clients that
		// understand it can renew without re-pairing (and the session stays
		// visible/revocable in /api/users/me/sessions). Older TV clients ignore
		// the extra fields and keep their previous re-pair behavior.
		refresh := auth.TokenURLSafe(32)
		refreshExpiresAt := now + a.refreshTTL
		// A failed INSERT must not consume the device code: the client would
		// receive a token that doesn't exist and be "logged in" with a dead
		// session, with re-pairing as the only (undiagnosed) way out. Report
		// 500 and put the code back to approved so the next poll can retry.
		if sessionRole != auth.RoleViewer && sessionRole != auth.RoleMonitor {
			sessionRole = auth.RoleUser
		}
		if _, err := a.db.Exec(
			"INSERT INTO tokens (token, username, expires_at, created_at, device_name, role, refresh_token, refresh_expires_at) "+
				"VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
			token, username, tokenExpiresAt, now, deviceName, sessionRole, refresh, refreshExpiresAt,
		); err != nil {
			_, _ = a.db.Exec("UPDATE device_login SET status='approved' WHERE device_code = ? AND status='expired'", deviceCode)
			httpError(w, http.StatusInternalServerError, "Could not create session")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":             "approved",
			"token":              token,
			"expires_at":         tokenExpiresAt,
			"refresh_token":      refresh,
			"refresh_expires_at": refreshExpiresAt,
			"device_name":        name,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "pending", "device_name": name})
}

type verifyDeviceRequest struct {
	UserCode string `json:"user_code"`
}

func deviceVerifyThrottled(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
	httpError(w, http.StatusTooManyRequests, "Too many pairing attempts; try again later")
}

func (a *App) handleVerifyDevice(w http.ResponseWriter, r *http.Request) {
	user := a.requireHuman(w, r)
	if user == nil {
		return
	}
	// A pairing code is short enough to type, so the defence against guessing
	// is the attempt rate, not the code length. Cap both the authenticated
	// account and the client IP; rotating IPs does not bypass the user bucket.
	if ok, wait := a.deviceVerifyLimit.allow("user:" + user.Username); !ok {
		deviceVerifyThrottled(w, wait)
		return
	}
	if ok, wait := a.deviceVerifyLimit.allow("ip:" + throttleIP(a.proxyTrust.clientIP(r))); !ok {
		deviceVerifyThrottled(w, wait)
		return
	}
	var req verifyDeviceRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	var status string
	var username, deviceName sql.NullString
	var expiresAt int64
	err := a.db.QueryRow(
		"SELECT status, username, expires_at, device_name FROM device_login WHERE user_code = ?",
		req.UserCode,
	).Scan(&status, &username, &expiresAt, &deviceName)
	if err == sql.ErrNoRows {
		writeJSON(w, http.StatusOK, map[string]any{"status": "invalid", "device_name": nil})
		return
	}
	if err != nil {
		httpError(w, http.StatusInternalServerError, "Lookup failed")
		return
	}
	name := nullStrPtr(deviceName)

	if status == "approved" || status == "expired" {
		writeJSON(w, http.StatusOK, map[string]any{"status": "expired", "device_name": name})
		return
	}
	if expiresAt < time.Now().Unix() {
		_, _ = a.db.Exec("UPDATE device_login SET status='expired' WHERE user_code = ?", req.UserCode)
		writeJSON(w, http.StatusOK, map[string]any{"status": "expired", "device_name": name})
		return
	}
	// Approve only a live pending row: the unconditional UPDATE this replaced
	// also approved any other row sharing the code (and re-approved one a
	// concurrent verify had already approved or expired).
	res, err := a.db.Exec(
		"UPDATE device_login SET status='approved', username = ? WHERE user_code = ? AND status = 'pending' AND expires_at >= ?",
		user.Username, req.UserCode, time.Now().Unix(),
	)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "Could not approve device")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"status": "expired", "device_name": name})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "approved", "device_name": name})
}

func nullStrPtr(ns sql.NullString) *string {
	if !ns.Valid {
		return nil
	}
	s := ns.String
	return &s
}
