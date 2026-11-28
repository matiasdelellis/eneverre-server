import { loadJson, saveJson, USER_KEY } from "../util/storage.js";
import { api } from "../api.js";
import { blankToNull, displayName } from "../util/format.js";
import { confirmModal, promptModal } from "../ui/dialog.js";
import { setOverlay } from "../state.js";
import { refreshUserMenu, closeUserMenu } from "../ui/user-menu.js";
import { moveGlobalControlsTo, closeOverlayViews } from "./app-shell.js";
import { t } from "../i18n.js";
import { usersState } from "./users.svelte.js";

// The Users panel body and its New-user/change-password modals are
// UsersView.svelte. This module owns the API actions, confirm/prompt dialogs
// and the overlay enter/exit lifecycle.

export function me() {
  const u = loadJson(USER_KEY);
  if (!u) return null;
  return {
    username: u.username,
    first_name: u.first_name || null,
    last_name: u.last_name || null,
    role: u.role,
    is_admin: u.is_admin !== undefined ? u.is_admin : u.role === "admin",
    displayName: displayName(u) || u.username,
  };
}

// enterUsersView opens one of two distinct panels that share the same
// <section id="users-view"> shell (topbar + body) but never show their cards
// at the same time:
//   "account" (default) — the signed-in user's own settings only (name,
//      password, sessions). Reachable by every user via the "My account"
//      menu item. The admin user-management section stays hidden.
//   "manage" — the admin user-management section only (list + "New user").
//      Personal settings are NOT shown here; the admin reaches their own
//      account through the separate "My account" item. Only takes effect for
//      admins; a non-admin who somehow requests it falls back to "account".
export function enterUsersView(mode = "account") {
  closeOverlayViews(); // never stack on top of the Cameras panel
  document.getElementById("app").hidden = true;
  const v = document.getElementById("users-view");
  v.hidden = false;
  moveGlobalControlsTo(v.querySelector("header.topbar"));
  const meData = me();
  const manage = mode === "manage" && !!meData && meData.is_admin;
  usersState.mode = manage ? "manage" : "account";
  usersState.me = meData;
  usersState.status = "";
  usersState.statusKind = "error";
  usersState.users = null;
  usersState.sessions = { active: [], expired: [] };
  usersState.modal = null;
  if (manage) {
    loadUsers();
  } else {
    loadMySessions();
  }
}

export function exitUsersView() {
  const v = document.getElementById("users-view");
  if (v) v.hidden = true;
  // Hand the global topbar controls (theme + user menu) back to the main app's
  // topbar before showing it, so the user can reach them.
  moveGlobalControlsTo(document.querySelector("#app .app-main header.topbar"));
  document.getElementById("app").hidden = false;
  usersState.modal = null;
}

function setUsersStatus(msg, kind) {
  usersState.status = msg || "";
  usersState.statusKind = kind === "ok" ? "ok" : "error";
}

async function loadUsers() {
  try {
    usersState.users = await api("/api/users");
  } catch (e) {
    usersState.users = [];
    setUsersStatus(t("users.failed_load", { msg: e.message }));
  }
}

export async function reloadUsers() {
  await loadUsers();
}

async function loadMySessions() {
  try {
    const data = await api("/api/users/me/sessions");
    usersState.sessions = {
      active: Array.isArray(data.active) ? data.active : [],
      expired: Array.isArray(data.expired) ? data.expired : [],
    };
  } catch (e) {
    usersState.sessions = { active: [], expired: [] };
    setUsersStatus(t("users.failed_sessions", { msg: e.message }));
  }
}

export async function changeUserRole(u, newRole, selectEl) {
  if (!u || newRole === u.role) return;
  try {
    if (newRole === "admin") {
      const ok = await confirmModal(t("users.promote_confirm", { username: u.username }), {
        title: t("users.promote_title"),
        okLabel: t("users.promote_ok"),
      });
      if (!ok) {
        selectEl.value = u.role;
        return;
      }
    } else if (u.role === "admin") {
      const typed = await promptModal(t("users.demote_confirm", { username: u.username }), {
        title: t("users.demote_title"),
        inputLabel: t("users.col_username"),
        inputValue: "",
        mustMatch: u.username,
        okLabel: t("users.demote_ok"),
      });
      if (typed === null || typed !== u.username) {
        selectEl.value = u.role;
        if (typed !== null) setUsersStatus(t("users.demote_mismatch"), "err");
        return;
      }
    }
    await api(`/api/users/${encodeURIComponent(u.username)}/role`, {
      method: "PUT",
      body: JSON.stringify({ role: newRole }),
    });
    setUsersStatus(t("users.role_updated", { username: u.username, role: newRole }), "ok");
    await loadUsers();
  } catch (err) {
    selectEl.value = u.role;
    setUsersStatus(err && err.message ? err.message : String(err), "err");
  }
}

export async function runUserAction(u, act, isLastAdmin) {
  if (!u) return;
  try {
    if (act === "name") {
      const result = await promptModal(t("users.edit_name_title", { username: u.username }), {
        title: t("users.edit_name_modal_title", { username: u.username }),
        inputLabel: t("users.first_name_label"),
        inputValue: u.first_name || "",
        input2Label: t("users.last_name_label"),
        input2Value: u.last_name || "",
        okLabel: t("users.save"),
      });
      if (result === null) return;
      const first = blankToNull(result.first);
      const last = blankToNull(result.second);
      await api(`/api/users/${encodeURIComponent(u.username)}/name`, {
        method: "PUT",
        body: JSON.stringify({ first_name: first, last_name: last }),
      });
      const myData = me();
      if (myData && myData.username === u.username) {
        myData.first_name = first;
        myData.last_name = last;
        saveJson(USER_KEY, myData);
        refreshUserMenu(myData);
        usersState.me = myData;
      }
      setUsersStatus(t("users.name_updated_status", { username: u.username }), "ok");
      await loadUsers();
    } else if (act === "cameras") {
      const [acl, cameras] = await Promise.all([
        api(`/api/users/${encodeURIComponent(u.username)}/cameras`),
        api("/api/cameras"),
      ]);
      const available = (Array.isArray(cameras) ? cameras : []).map((c) => c.id).join(", ");
      const restrict = await confirmModal(
        t("users.acl_restrict_message", { username: u.username }),
        { title: t("users.acl_restrict_title"), okLabel: t("users.acl_restrict_ok") },
      );
      if (restrict === null) return;
      let body;
      if (restrict) {
        const current = acl && acl.restricted ? (acl.camera_ids || []).join(", ") : "";
        const typed = await promptModal(
          t("users.acl_ids_message", { username: u.username, available }),
          {
            title: t("users.acl_ids_title", { username: u.username }),
            inputLabel: t("users.acl_ids_label"),
            inputValue: current,
            okLabel: t("users.save"),
          },
        );
        if (typed === null) return;
        const ids = typed.split(",").map((x) => x.trim()).filter(Boolean);
        body = { restricted: true, camera_ids: ids };
      } else {
        body = { restricted: false, camera_ids: [] };
      }
      await api(`/api/users/${encodeURIComponent(u.username)}/cameras`, {
        method: "PUT",
        body: JSON.stringify(body),
      });
      setUsersStatus(t("users.acl_updated", { username: u.username }), "ok");
    } else if (act === "password") {
      const pw = await promptModal(t("users.new_password_for", { username: u.username }), {
        title: t("users.set_password_title", { username: u.username }),
        inputLabel: t("users.password_input_label"),
      });
      if (pw === null) return;
      if (!pw) {
        setUsersStatus(t("users.password_empty"), "err");
        return;
      }
      const force = await confirmModal(
        t("users.force_change_confirm", { username: u.username }),
        { title: t("users.force_change_title"), okLabel: t("users.require_change"), cancelLabel: t("users.no_keep") },
      );
      await api(`/api/users/${encodeURIComponent(u.username)}/password`, {
        method: "PUT",
        body: JSON.stringify({ password: pw, must_change_password: force === true }),
      });
      setUsersStatus(t("users.password_updated_for", { username: u.username }), "ok");
    } else if (act === "delete") {
      const myData = me();
      if (myData && myData.username === u.username) {
        setUsersStatus(t("users.cannot_delete_self"));
        return;
      }
      if (isLastAdmin) {
        setUsersStatus(t("users.cannot_delete_last_admin"));
        return;
      }
      const ok = await confirmModal(
        t("users.delete_confirm", { username: u.username }),
        { title: t("users.delete_title"), okLabel: t("users.delete_btn") },
      );
      if (!ok) return;
      await api(`/api/users/${encodeURIComponent(u.username)}`, { method: "DELETE" });
      setUsersStatus(t("users.deleted", { username: u.username }), "ok");
      await loadUsers();
    }
  } catch (err) {
    setUsersStatus(err.message || String(err));
  }
}

export async function revokeSession(id) {
  try {
    await api(`/api/users/me/sessions/${encodeURIComponent(id)}`, { method: "DELETE" });
    await loadMySessions();
  } catch (err) {
    setUsersStatus(err.message || String(err));
  }
}

// "Update name" (My account): same 2-field promptModal already used by admins
// to rename other users, but hitting the /me endpoint and refreshing our cached
// user + topbar menu.
export async function openMyNameModal() {
  const meData = me();
  const result = await promptModal(t("users.my_name"), {
    title: t("users.my_name"),
    inputLabel: t("users.first_name"),
    inputValue: meData && meData.first_name ? meData.first_name : "",
    input2Label: t("users.last_name"),
    input2Value: meData && meData.last_name ? meData.last_name : "",
    okLabel: t("users.save"),
  });
  if (result === null) return;
  try {
    const data = await api("/api/users/me/name", {
      method: "PUT",
      body: JSON.stringify({
        first_name: blankToNull(result.first),
        last_name: blankToNull(result.second),
      }),
    });
    const u = loadJson(USER_KEY);
    if (u) {
      u.first_name = data.first_name || null;
      u.last_name = data.last_name || null;
      saveJson(USER_KEY, u);
      refreshUserMenu({ ...u, displayName: displayName(u) || u.username });
    }
    usersState.me = me();
    setUsersStatus(t("users.name_updated"), "ok");
  } catch (err) {
    setUsersStatus(err.message || String(err));
  }
}

// "Update password" (My account) lives in UsersView.svelte.

export function initUsers() {
  document.getElementById("account-btn")?.addEventListener("click", () => { closeUserMenu(); setOverlay("account"); });
  document.getElementById("users-btn")?.addEventListener("click", () => { closeUserMenu(); setOverlay("users"); });
}
