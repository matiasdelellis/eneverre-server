package server

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"

	"eneverre/internal/auth"
)

func validRole(role string) bool { return auth.ValidRole(role) }

// maxUsernameLen bounds a username. Usernames are looked up verbatim and shown
// in the session/user lists, so we keep them short, non-empty and free of
// surrounding or embedded whitespace (which would make lookups ambiguous).
const maxUsernameLen = 64

// cleanUsername trims a username and reports whether it is acceptable. It
// rejects empty, over-long, and whitespace-containing values. The returned
// string is the trimmed form to store.
func cleanUsername(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > maxUsernameLen {
		return "", false
	}
	if strings.ContainsAny(s, " \t\r\n") {
		return "", false
	}
	return s, true
}

// --- admin: list / create -------------------------------------------------

func (a *App) handleListUsers(w http.ResponseWriter, r *http.Request) {
	if a.requireHumanAdmin(w, r) == nil {
		return
	}
	rows, err := a.db.Query("SELECT username, role, first_name, last_name, must_change_password FROM users")
	if err != nil {
		httpError(w, http.StatusInternalServerError, "Query failed")
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var username, role string
		var firstName, lastName sql.NullString
		var mustChange bool
		if err := rows.Scan(&username, &role, &firstName, &lastName, &mustChange); err != nil {
			httpError(w, http.StatusInternalServerError, "Scan failed")
			return
		}
		out = append(out, map[string]any{
			"username":             username,
			"role":                 role,
			"first_name":           nullStrPtr(firstName),
			"last_name":            nullStrPtr(lastName),
			"must_change_password": mustChange,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

type createUserRequest struct {
	Username  string  `json:"username"`
	Password  string  `json:"password"`
	Role      string  `json:"role"`
	FirstName *string `json:"first_name"`
	LastName  *string `json:"last_name"`
	// MustChangePassword, when true, forces the new user through the
	// change-password flow on their first login. Optional (defaults to false).
	MustChangePassword bool `json:"must_change_password"`
}

func (a *App) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	if a.requireHumanAdmin(w, r) == nil {
		return
	}
	var req createUserRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	username, ok := cleanUsername(req.Username)
	if !ok {
		httpError(w, http.StatusUnprocessableEntity, "username is required (max 64 chars, no whitespace)")
		return
	}
	// A password is mandatory (an empty one would be a usable blank-password
	// account) and bounded — the same limit the login/change paths enforce, so a
	// create can never store a password that login would then refuse to hash.
	if req.Password == "" {
		httpError(w, http.StatusUnprocessableEntity, "password is required")
		return
	}
	if passwordTooLong(w, req.Password) {
		return
	}
	if req.Role == "" {
		req.Role = "user"
	}
	if !validRole(req.Role) {
		httpError(w, http.StatusUnprocessableEntity, "role must be admin, user, viewer or monitor")
		return
	}
	_, err := a.db.Exec(
		"INSERT INTO users (username, password, role, first_name, last_name, must_change_password) VALUES (?, ?, ?, ?, ?, ?)",
		username, auth.GeneratePasswordHash(req.Password), req.Role, req.FirstName, req.LastName, req.MustChangePassword,
	)
	if err != nil {
		// UNIQUE/PRIMARY KEY violation on username.
		httpError(w, http.StatusBadRequest, "User exists")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"message":              "User created",
		"username":             username,
		"role":                 req.Role,
		"first_name":           req.FirstName,
		"last_name":            req.LastName,
		"must_change_password": req.MustChangePassword,
	})
}

// --- self: password / name / sessions ------------------------------------

type selfUpdatePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

func (a *App) handleChangeMyPassword(w http.ResponseWriter, r *http.Request) {
	me := a.requireHuman(w, r)
	if me == nil {
		return
	}
	var req selfUpdatePasswordRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.NewPassword == "" {
		httpError(w, http.StatusUnprocessableEntity, "new_password is required")
		return
	}
	if passwordTooLong(w, req.NewPassword) || passwordTooLong(w, req.CurrentPassword) {
		return
	}
	// The current-password check is a password oracle for whoever holds the
	// token (a stolen one included), so it goes through the same failed-auth
	// throttle as login.
	release, wait, ok := a.authThrottle.begin(a.proxyTrust.clientIP(r), me.Username)
	if !ok {
		throttleExceeded(w, wait)
		return
	}
	var stored string
	err := a.db.QueryRow("SELECT password FROM users WHERE username = ?", me.Username).Scan(&stored)
	if err != nil || !auth.CheckPasswordHash(stored, req.CurrentPassword) {
		release(true)
		a.logAuthFailure(r, me.Username, "invalid_current_password")
		httpError(w, http.StatusBadRequest, "Current password is incorrect")
		return
	}
	release(false)
	// Changing your own password satisfies any pending force-change flag. Do
	// the update and the session revocation in one transaction: a failure to
	// revoke must not leave stolen tokens alive behind a 200.
	current := auth.BearerToken(r)
	// Hash before opening the write transaction: PBKDF2 takes ~100ms and
	// holding SQLite's single writer that long blocks every recorder index
	// insert and API write.
	newHash := auth.GeneratePasswordHash(req.NewPassword)
	tx, err := a.db.Begin()
	if err != nil {
		httpError(w, http.StatusInternalServerError, "Could not update password")
		return
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE users SET password = ?, must_change_password = 0 WHERE username = ?",
		newHash, me.Username)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "Could not update password")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpError(w, http.StatusNotFound, "User not found")
		return
	}
	// Revoke every other session for this user but keep the caller's current
	// token so they aren't logged out mid-change.
	if _, err := tx.Exec("DELETE FROM tokens WHERE username = ? AND token != ?", me.Username, current); err != nil {
		httpError(w, http.StatusInternalServerError, "Could not update password")
		return
	}
	if _, err := tx.Exec("DELETE FROM refresh_used WHERE session_id NOT IN (SELECT id FROM tokens)"); err != nil {
		httpError(w, http.StatusInternalServerError, "Could not update password")
		return
	}
	// A forced change (bootstrap/admin reset) is a reset-like event: machine
	// tokens linked to the account must not outlive it. A routine self change
	// leaves service tokens alone.
	if me.MustChangePassword {
		if _, err := tx.Exec("DELETE FROM service_tokens WHERE username = ?", me.Username); err != nil {
			httpError(w, http.StatusInternalServerError, "Could not update password")
			return
		}
	}
	if err := tx.Commit(); err != nil {
		httpError(w, http.StatusInternalServerError, "Could not update password")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "Password updated"})
}

type updateNameRequest struct {
	FirstName *string `json:"first_name"`
	LastName  *string `json:"last_name"`
}

func (a *App) handleChangeMyName(w http.ResponseWriter, r *http.Request) {
	me := a.requireHuman(w, r)
	if me == nil {
		return
	}
	var req updateNameRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if _, err := a.db.Exec("UPDATE users SET first_name = ?, last_name = ? WHERE username = ?",
		req.FirstName, req.LastName, me.Username); err != nil {
		httpError(w, http.StatusInternalServerError, "Could not update name")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"message":    "Name updated",
		"first_name": req.FirstName,
		"last_name":  req.LastName,
	})
}

func (a *App) handleListMySessions(w http.ResponseWriter, r *http.Request) {
	me := a.requireHuman(w, r)
	if me == nil {
		return
	}
	current := auth.BearerToken(r)
	rows, err := a.db.Query(
		"SELECT id, token, created_at, expires_at, device_name, refresh_token, refresh_expires_at FROM tokens "+
			"WHERE username = ? ORDER BY id DESC", me.Username)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "Query failed")
		return
	}
	defer rows.Close()

	now := time.Now().Unix()
	active := []map[string]any{}
	expired := []map[string]any{}
	for rows.Next() {
		var id int64
		var token string
		var createdAt, expiresAt, refreshExpiresAt sql.NullInt64
		var deviceName, refreshToken sql.NullString
		if err := rows.Scan(&id, &token, &createdAt, &expiresAt, &deviceName, &refreshToken, &refreshExpiresAt); err != nil {
			httpError(w, http.StatusInternalServerError, "Scan failed")
			return
		}
		sum := sha256.Sum256([]byte(token))
		fingerprint := hex.EncodeToString(sum[:])[:10]
		// A renewable session (password login) lives as long as its refresh
		// token is valid; the short-lived access token expiry would otherwise
		// make an active phone look expired between refreshes.
		exp := expiresAt.Int64
		renewable := refreshToken.Valid
		if renewable {
			exp = refreshExpiresAt.Int64
		}
		isExpired := exp > 0 && exp < now
		entry := map[string]any{
			"id":          id,
			"fingerprint": fingerprint,
			"created_at":  createdAt.Int64,
			"expires_at":  exp,
			"renewable":   renewable,
			"is_current":  current != "" && token == current,
			"device_name": nullStrPtr(deviceName),
		}
		if isExpired {
			expired = append(expired, entry)
		} else {
			active = append(active, entry)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"active": active, "expired": expired})
}

func (a *App) handleRevokeMySession(w http.ResponseWriter, r *http.Request) {
	me := a.requireHuman(w, r)
	if me == nil {
		return
	}
	sessionID, err := strconv.ParseInt(r.PathValue("session_id"), 10, 64)
	if err != nil {
		httpError(w, http.StatusNotFound, "Session not found")
		return
	}
	res, err := a.db.Exec("DELETE FROM tokens WHERE id = ? AND username = ?", sessionID, me.Username)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "Could not revoke session")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpError(w, http.StatusNotFound, "Session not found")
		return
	}
	_, _ = a.db.Exec("DELETE FROM refresh_used WHERE session_id = ?", sessionID)
	writeJSON(w, http.StatusOK, map[string]string{"message": "Session revoked"})
}

// --- admin: role / password / name / delete ------------------------------

// isLastAdmin reports whether username is an admin and the only one left, so
// demoting or deleting it would strand the system with no administrator
// (recoverable only by re-seeding an empty users table).
func (a *App) isLastAdmin(username string) bool {
	var role string
	if err := a.db.QueryRow("SELECT role FROM users WHERE username = ?", username).Scan(&role); err != nil {
		return false // not found / error: let the caller's normal path report it
	}
	if role != "admin" {
		return false
	}
	var admins int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM users WHERE role = 'admin'").Scan(&admins); err != nil {
		return false
	}
	return admins <= 1
}

// notLastAdminSQL is true while more than one admin exists; it guards the
// demote/delete statements so the last-admin rule holds under concurrency.
const notLastAdminSQL = "(SELECT COUNT(*) FROM users WHERE role = 'admin') > 1"

// userExists reports whether username has a row (errors count as absent).
func (a *App) userExists(username string) bool {
	var one int
	return a.db.QueryRow("SELECT 1 FROM users WHERE username = ?", username).Scan(&one) == nil
}

type updateRoleRequest struct {
	Role string `json:"role"`
}

func (a *App) handleUpdateRole(w http.ResponseWriter, r *http.Request) {
	if a.requireHumanAdmin(w, r) == nil {
		return
	}
	var req updateRoleRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !validRole(req.Role) {
		httpError(w, http.StatusUnprocessableEntity, "role must be admin, user, viewer or monitor")
		return
	}
	if req.Role != "admin" && a.isLastAdmin(r.PathValue("username")) {
		httpError(w, http.StatusBadRequest, "Cannot demote the last admin")
		return
	}
	// The guard repeats inside the statement: two concurrent demotions of the
	// last two admins would each pass isLastAdmin above, then leave none. A
	// single SQLite statement is atomic, so this check can't be raced.
	username := r.PathValue("username")
	// Device-login sessions carry a role override so a TV is never admin.
	// Keep that override in step with the new role (clamped to user when the
	// account becomes admin); password sessions have a NULL role and follow
	// the users row automatically.
	sessionRole := req.Role
	if sessionRole == auth.RoleAdmin {
		sessionRole = auth.RoleUser
	}
	tx, err := a.db.Begin()
	if err != nil {
		httpError(w, http.StatusInternalServerError, "Could not update role")
		return
	}
	defer tx.Rollback()
	res, err := tx.Exec(
		"UPDATE users SET role = ? WHERE username = ? AND (? = 'admin' OR role != 'admin' OR "+notLastAdminSQL+")",
		req.Role, username, req.Role,
	)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "Could not update role")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_ = tx.Rollback()
		if a.userExists(username) {
			httpError(w, http.StatusBadRequest, "Cannot demote the last admin")
			return
		}
		httpError(w, http.StatusNotFound, "User not found")
		return
	}
	// A failure here used to leave a demoted device session with its old,
	// broader role until the next restart.
	if _, err := tx.Exec("UPDATE tokens SET role = ? WHERE username = ? AND role IS NOT NULL",
		sessionRole, username); err != nil {
		httpError(w, http.StatusInternalServerError, "Could not update role")
		return
	}
	if err := tx.Commit(); err != nil {
		httpError(w, http.StatusInternalServerError, "Could not update role")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "Role updated"})
}

type updatePasswordRequest struct {
	Password string `json:"password"`
	// MustChangePassword forces the target user to change this password on
	// their next login. Optional; omitted/false clears any pending flag.
	MustChangePassword bool `json:"must_change_password"`
}

func (a *App) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	if a.requireHumanAdmin(w, r) == nil {
		return
	}
	var req updatePasswordRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Password == "" {
		httpError(w, http.StatusUnprocessableEntity, "password is required")
		return
	}
	if passwordTooLong(w, req.Password) {
		return
	}
	username := r.PathValue("username")
	// See handleChangeMyPassword: hash outside the write transaction.
	newHash := auth.GeneratePasswordHash(req.Password)
	tx, err := a.db.Begin()
	if err != nil {
		httpError(w, http.StatusInternalServerError, "Could not update password")
		return
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE users SET password = ?, must_change_password = ? WHERE username = ?",
		newHash, req.MustChangePassword, username)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "Could not update password")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpError(w, http.StatusNotFound, "User not found")
		return
	}
	// An admin-forced reset revokes every credential of the target user:
	// sessions, machine tokens linked to the account, and approved device
	// pairings. Camera ACL grants are configuration, not credentials,
	// and are kept. A compromised token (or a TV pairing approved just before
	// the reset) must not outlive it.
	for _, stmt := range []string{
		"DELETE FROM tokens WHERE username = ?",
		"DELETE FROM service_tokens WHERE username = ?",
		"DELETE FROM device_login WHERE username = ?",
		"DELETE FROM refresh_used WHERE session_id NOT IN (SELECT id FROM tokens)",
	} {
		if _, err := tx.Exec(stmt, username); err != nil {
			httpError(w, http.StatusInternalServerError, "Could not update password")
			return
		}
	}
	if err := tx.Commit(); err != nil {
		httpError(w, http.StatusInternalServerError, "Could not update password")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "Password updated"})
}

func (a *App) handleChangeName(w http.ResponseWriter, r *http.Request) {
	if a.requireHumanAdmin(w, r) == nil {
		return
	}
	username := r.PathValue("username")
	var req updateNameRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	res, err := a.db.Exec("UPDATE users SET first_name = ?, last_name = ? WHERE username = ?",
		req.FirstName, req.LastName, username)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "Could not update name")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var one int
		if a.db.QueryRow("SELECT 1 FROM users WHERE username = ?", username).Scan(&one) == sql.ErrNoRows {
			httpError(w, http.StatusNotFound, "User not found")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"message":    "Name updated",
		"first_name": req.FirstName,
		"last_name":  req.LastName,
	})
}

func (a *App) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	if a.requireHumanAdmin(w, r) == nil {
		return
	}
	username := r.PathValue("username")
	if a.isLastAdmin(username) {
		httpError(w, http.StatusBadRequest, "Cannot delete the last admin")
		return
	}
	// Guarded in-statement too (see handleUpdateRole). The dependent rows are
	// deleted in the same transaction: a partial delete used to leave tokens
	// and ACL grants that a later user with the same username would inherit.
	tx, err := a.db.Begin()
	if err != nil {
		httpError(w, http.StatusInternalServerError, "Could not delete user")
		return
	}
	defer tx.Rollback()
	res, err := tx.Exec("DELETE FROM users WHERE username = ? AND (role != 'admin' OR "+notLastAdminSQL+")", username)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "Could not delete user")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_ = tx.Rollback()
		if a.userExists(username) {
			httpError(w, http.StatusBadRequest, "Cannot delete the last admin")
			return
		}
		httpError(w, http.StatusNotFound, "User not found")
		return
	}
	for _, stmt := range []string{
		"DELETE FROM tokens WHERE username = ?",
		"DELETE FROM service_tokens WHERE username = ?",
		"DELETE FROM camera_acl WHERE username = ?",
		"DELETE FROM device_login WHERE username = ?",
		"DELETE FROM refresh_used WHERE session_id NOT IN (SELECT id FROM tokens)",
	} {
		if _, err := tx.Exec(stmt, username); err != nil {
			httpError(w, http.StatusInternalServerError, "Could not delete user")
			return
		}
	}
	if err := tx.Commit(); err != nil {
		httpError(w, http.StatusInternalServerError, "Could not delete user")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "User deleted"})
}
