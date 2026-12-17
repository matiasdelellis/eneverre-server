<script>
  import { tick } from "svelte";
  import { usersState } from "../js/views/users.svelte.js";
  import { api } from "../js/api.js";
  import { t } from "../js/i18n.js";
  import { blankToNull, displayName } from "../js/util/format.js";
  import { trapFocus } from "../js/util/focus-trap.js";
  import { icon } from "../js/ui/icons.js";
  import { setOverlay } from "../js/state.js";
  import { backLabel } from "../js/views/app-shell.js";
  import GlobalTopbarControls from "./GlobalTopbarControls.svelte";
  import PasswordInput from "./PasswordInput.svelte";
  import {
    changeUserRole,
    runUserAction,
    openMyNameModal,
    reloadUsers,
    revokeSession,
  } from "../js/views/users.js";

  let mode = $derived(usersState.mode);
  let me = $derived(usersState.me);
  let manage = $derived(mode === "manage");
  let users = $derived(usersState.users || []);
  let sessions = $derived(usersState.sessions || { active: [], expired: [] });
  let adminCount = $derived(users.filter((u) => u.role === "admin").length);
  let activeSessions = $derived(
    [...sessions.active].sort((a, b) => {
      if (a.is_current && !b.is_current) return -1;
      if (b.is_current && !a.is_current) return 1;
      return (b.created_at || 0) - (a.created_at || 0);
    }),
  );
  let expiredSessions = $derived(
    [...sessions.expired].sort((a, b) => (b.created_at || 0) - (a.created_at || 0)),
  );

  function isMe(u) {
    return !!me && me.username === u.username;
  }

  function isLastAdmin(u) {
    return u.role === "admin" && adminCount === 1;
  }

  function sessionDate(ts) {
    return ts ? new Date(ts * 1000).toLocaleString() : t("users.session_unknown");
  }

  let newError = $state("");
  let newBusy = $state(false);
  let pwError = $state("");
  let pwBusy = $state(false);

  function trap(node) {
    const release = trapFocus(node);
    return { destroy: release };
  }

  function closeModal() {
    usersState.modal = null;
  }

  function openNewUser() {
    newError = "";
    newBusy = false;
    usersState.modal = "new-user";
    tick().then(() => document.querySelector('#user-edit-form input[name="username"]')?.focus());
  }

  function openPassword() {
    pwError = "";
    pwBusy = false;
    usersState.modal = "password";
    tick().then(() => document.querySelector("#my-pass-form input[name=current_password]")?.focus());
  }

  async function submitNewUser(e) {
    e.preventDefault();
    if (newBusy) return;
    const form = e.currentTarget;
    const fd = new FormData(form);
    newError = "";
    newBusy = true;
    try {
      await api("/api/users", {
        method: "POST",
        body: JSON.stringify({
          username: fd.get("username"),
          password: fd.get("password"),
          first_name: blankToNull(fd.get("first_name")),
          last_name: blankToNull(fd.get("last_name")),
          role: fd.get("role"),
          must_change_password: fd.get("must_change_password") === "on",
        }),
      });
      usersState.modal = null;
      usersState.status = t("users.created");
      usersState.statusKind = "ok";
      await reloadUsers();
    } catch (err) {
      newError = err.message || String(err);
    } finally {
      newBusy = false;
    }
  }

  async function submitPassword(e) {
    e.preventDefault();
    if (pwBusy) return;
    const form = e.currentTarget;
    const fd = new FormData(form);
    const newPw = String(fd.get("new_password") || "");
    if (newPw !== fd.get("confirm_password")) {
      pwError = t("users.password_mismatch");
      return;
    }
    pwError = "";
    pwBusy = true;
    try {
      await api("/api/users/me/password", {
        method: "PUT",
        body: JSON.stringify({
          current_password: fd.get("current_password"),
          new_password: newPw,
        }),
      });
      usersState.modal = null;
      usersState.status = t("users.password_updated");
      usersState.statusKind = "ok";
    } catch (err) {
      pwError = err.message || String(err);
    } finally {
      pwBusy = false;
    }
  }

  function onWindowKeydown(e) {
    if (e.key === "Escape" && usersState.modal) {
      e.preventDefault();
      closeModal();
    }
  }
</script>

<svelte:window onkeydown={onWindowKeydown} />

<header class="topbar">
  <button id="users-back" class="ghost" onclick={() => setOverlay(null)}>
    {@html icon("arrow-left")}<span class="back-label">{backLabel()}</span>
  </button>
  <strong id="users-view-title">{manage ? t("users.title") : t("users.my_account")}</strong>
  <span class="grow"></span>
  {#if manage}
    <button id="users-new" class="primary" onclick={openNewUser}>{t("users.new")}</button>
  {/if}
  <GlobalTopbarControls />
</header>

<div class="users-body">
  {#if usersState.status}
    <p id="users-status" class={usersState.statusKind === "ok" ? "ok" : "error"} role="alert">
      {usersState.status}
    </p>
  {/if}

  {#if manage}
    <section id="users-list-section" class="users-card">
      <h2>{t("users.all")}</h2>
      <div class="users-table">
        <div class="users-row users-header">
          <div>{t("users.col_name")}</div>
          <div>{t("users.col_username")}</div>
          <div>{t("users.col_role")}</div>
          <div class="users-actions-col">{t("users.col_actions")}</div>
        </div>
        <div id="users-rows">
          {#each users as u (u.username)}
            <div class="users-row" data-username={u.username}>
              <div class="users-fullname" class:muted={!displayName(u)} title={displayName(u) || "—"}>{displayName(u) || "—"}</div>
              <div class="users-name" title={u.username}>
                {u.username}{#if isMe(u)}{" "}<span class="muted">{t("users.you")}</span>{/if}
              </div>
              <div>
                <select
                  class="role-select"
                  data-role-select
                  value={u.role}
                  disabled={isLastAdmin(u)}
                  title={t("users.col_role")}
                  onchange={(e) => changeUserRole(u, e.currentTarget.value, e.currentTarget)}
                >
                  <option value="admin">{t("user-edit.role_admin")}</option>
                  <option value="user">{t("user-edit.role_user")}</option>
                  <option value="viewer">{t("user-edit.role_viewer")}</option>
                  <option value="monitor">{t("user-edit.role_monitor")}</option>
                </select>
              </div>
              <div class="users-actions">
                <button type="button" data-act="name" title={t("users.edit_name_title", { username: u.username })} onclick={() => runUserAction(u, "name", isLastAdmin(u))}>{t("users.edit_name")}</button>
                <button type="button" data-act="cameras" title={t("users.acl_btn_title", { username: u.username })} onclick={() => runUserAction(u, "cameras", isLastAdmin(u))}>{t("users.acl_btn")}</button>
                <button type="button" data-act="password" onclick={() => runUserAction(u, "password", isLastAdmin(u))}>{t("users.password_btn")}</button>
                <button
                  type="button"
                  data-act="delete"
                  class="danger"
                  disabled={isMe(u) || isLastAdmin(u)}
                  title={isMe(u) || isLastAdmin(u) ? t("users.delete_disabled") : undefined}
                  onclick={() => runUserAction(u, "delete", isLastAdmin(u))}
                >{t("users.delete_btn")}</button>
              </div>
            </div>
          {:else}
            <div class="users-row users-empty muted">{t("users.no_users")}</div>
          {/each}
        </div>
      </div>
    </section>
  {:else}
    <section id="account-section" class="users-card">
      <h2>{t("users.my_account")}</h2>
      <p class="muted" id="me-signed-in-as">
        {t("users.signed_in_as", { username: me?.username || "", role: me?.role || "" })}
      </p>

      <h3>{t("users.my_name")}</h3>
      <p class="users-field-row">
        <span id="my-name-display" class="muted">{displayName(me) || "—"}</span>
        <button type="button" id="my-name-btn" class="ghost" onclick={openMyNameModal}>{t("users.update_name")}</button>
      </p>

      <h3>{t("users.change_password")}</h3>
      <p class="users-field-row">
        <button type="button" id="my-pass-btn" class="ghost" onclick={openPassword}>{t("users.update_password")}</button>
      </p>

      <h3>{t("users.active_sessions")}</h3>
      <p class="muted">{t("users.sessions_hint")}</p>

      <h4 class="sessions-group-title">{t("users.valid")}</h4>
      <div id="sessions-list-active" class="sessions-list">
        {#if activeSessions.length}
          {#each activeSessions as s (s.id)}
            <div class="session-row">
              <div>
                <div class="session-device">{s.device_name || t("users.browser_session")}</div>
                {#if s.is_current}<span class="role-badge role-admin">{t("users.this_device")}</span>{/if}
                <div class="muted session-meta">
                  {t("users.session_meta", { created: sessionDate(s.created_at), expires: sessionDate(s.expires_at) })}
                </div>
              </div>
              <button
                type="button"
                data-id={s.id}
                disabled={s.is_current}
                title={s.is_current ? t("users.revoke_title") : undefined}
                onclick={() => revokeSession(s.id)}
              >{t("users.revoke")}</button>
            </div>
          {/each}
        {:else if expiredSessions.length}
          <p class="muted">{t("users.no_valid")}</p>
        {:else}
          <p class="muted">{t("users.no_active")}</p>
        {/if}
      </div>

      <h4 class="sessions-group-title">{t("users.expired")}</h4>
      <p class="muted sessions-group-hint">{t("users.expired_hint")}</p>
      <div id="sessions-list-expired" class="sessions-list">
        {#if expiredSessions.length}
          {#each expiredSessions as s (s.id)}
            <div class="session-row session-row-expired">
              <div>
                <div class="session-device">{s.device_name || t("users.browser_session")}</div>
                <span class="role-badge role-user">{t("users.expired")}</span>
                <div class="muted session-meta">
                  {t("users.session_meta", { created: sessionDate(s.created_at), expires: sessionDate(s.expires_at) })}
                </div>
              </div>
              <button type="button" data-id={s.id} onclick={() => revokeSession(s.id)}>{t("users.revoke")}</button>
            </div>
          {/each}
        {:else if activeSessions.length}
          <p class="muted">{t("users.no_expired")}</p>
        {/if}
      </div>
    </section>
  {/if}
</div>


{#if usersState.modal === "new-user"}
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div
    id="user-edit-modal"
    tabindex="-1"
    class="user-edit-modal"
    role="dialog"
    aria-modal="true"
    aria-labelledby="user-edit-title"
    use:trap
    onclick={(e) => { if (e.target === e.currentTarget) closeModal(); }}
  >
    <div class="user-edit-card">
      <h2 id="user-edit-title">{t("user-edit.title")}</h2>
      <form id="user-edit-form" class="users-form" autocomplete="off" onsubmit={submitNewUser}>
        <label><span>{t("user-edit.username")}</span>
          <input name="username" autocomplete="username" required />
        </label>
        <label><span>{t("user-edit.password")}</span>
          <PasswordInput name="password" autocomplete="new-password" required />
        </label>
        <label><span>{t("user-edit.first_name")}</span>
          <input name="first_name" autocomplete="given-name" />
        </label>
        <label><span>{t("user-edit.last_name")}</span>
          <input name="last_name" autocomplete="family-name" />
        </label>
        <label><span>{t("user-edit.role")}</span>
          <select name="role">
            <option value="user">{t("user-edit.role_user")}</option>
            <option value="viewer">{t("user-edit.role_viewer")}</option>
            <option value="monitor">{t("user-edit.role_monitor")}</option>
            <option value="admin">{t("user-edit.role_admin")}</option>
          </select>
        </label>
        <label class="switch">
          <input name="must_change_password" type="checkbox" />
          <span class="switch-track" aria-hidden="true"></span>
          <span class="switch-text">{t("user-edit.force_change")}</span>
        </label>
        {#if newError}<p id="user-edit-status" class="error" role="alert">{newError}</p>{/if}
        <div class="user-edit-actions">
          <button type="button" id="user-edit-cancel" class="ghost" onclick={closeModal}>{t("user-edit.cancel")}</button>
          <button type="submit" class="primary" disabled={newBusy}>{t("user-edit.save")}</button>
        </div>
      </form>
    </div>
  </div>
{/if}

{#if usersState.modal === "password"}
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div
    id="my-password-modal"
    tabindex="-1"
    class="user-edit-modal"
    role="dialog"
    aria-modal="true"
    aria-labelledby="my-password-title"
    use:trap
    onclick={(e) => { if (e.target === e.currentTarget) closeModal(); }}
  >
    <div class="user-edit-card">
      <h2 id="my-password-title">{t("users.change_password")}</h2>
      <form id="my-pass-form" class="users-form" onsubmit={submitPassword}>
        <label><span>{t("users.current_password")}</span>
          <PasswordInput name="current_password" autocomplete="current-password" required />
        </label>
        <label><span>{t("users.new_password")}</span>
          <PasswordInput name="new_password" autocomplete="new-password" required />
        </label>
        <label><span>{t("users.confirm_password")}</span>
          <PasswordInput name="confirm_password" autocomplete="new-password" required />
        </label>
        {#if pwError}<p id="my-pass-status" class="error" role="alert">{pwError}</p>{/if}
        <div class="user-edit-actions">
          <button type="button" id="my-pass-cancel" class="ghost" onclick={closeModal}>{t("user-edit.cancel")}</button>
          <button type="submit" class="primary" disabled={pwBusy}>{t("users.save")}</button>
        </div>
      </form>
    </div>
  </div>
{/if}
