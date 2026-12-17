<script>
  import { onMount, tick } from "svelte";
  import { api } from "../js/api.js";
  import { t } from "../js/i18n.js";
  import { loadJson, saveJson, USER_KEY } from "../js/util/storage.js";
  import { appState } from "../js/state.svelte.js";

  let current = $state(appState.forceCurrentPassword || "");
  let newPw = $state("");
  let confirmPw = $state("");
  let error = $state("");
  let busy = $state(false);
  let currentEl = $state(null);
  let newPwEl = $state(null);

  onMount(() => {
    tick().then(() => (current ? newPwEl : currentEl)?.focus());
  });

  async function submit(e) {
    e.preventDefault();
    if (busy) return;
    if (newPw !== confirmPw) {
      error = t("force-pw.mismatch");
      return;
    }
    error = "";
    busy = true;
    try {
      await api("/api/users/me/password", {
        method: "PUT",
        body: JSON.stringify({
          current_password: current,
          new_password: newPw,
        }),
      });
      const u = loadJson(USER_KEY);
      if (u) {
        u.must_change_password = false;
        saveJson(USER_KEY, u);
      }
      appState.forceCurrentPassword = "";
      // Dynamic import avoids a static app-shell <-> force-password cycle.
      const { showApp } = await import("../js/views/app-shell.js");
      showApp();
    } catch (err) {
      error = err.message || t("force-pw.error");
    } finally {
      busy = false;
    }
  }
</script>

<form id="force-pw-form" class="card" onsubmit={submit}>
  <div class="brand brand-login">
    <img class="brand-icon" src="/eneverre.svg" alt="" />
    <h1>Eneverre</h1>
  </div>
  <p class="muted">{t("force-pw.instruction")}</p>
  <label>
    <span>{t("force-pw.current_password")}</span>
    <input name="current_password" type="password" autocomplete="current-password" bind:value={current} bind:this={currentEl} required />
  </label>
  <label>
    <span>{t("force-pw.new_password")}</span>
    <input name="new_password" type="password" autocomplete="new-password" bind:value={newPw} bind:this={newPwEl} required />
  </label>
  <label>
    <span>{t("force-pw.confirm_password")}</span>
    <input name="confirm_password" type="password" autocomplete="new-password" bind:value={confirmPw} required />
  </label>
  <button type="submit" disabled={busy} aria-busy={busy}>{t("force-pw.update")}</button>
  <p id="force-pw-error" class="error" role="alert" hidden={!error}>{error}</p>
</form>
