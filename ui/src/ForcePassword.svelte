<script>
  import { onMount } from "svelte";
  import { api } from "../js/api.js";
  import { t } from "../js/i18n.js";
  import { loadJson, saveJson, USER_KEY } from "../js/util/storage.js";

  let error = $state("");
  let busy = $state(false);
  let formEl = $state(null);

  // Called by the shell's showForcePasswordChange() bridge. Coming straight
  // from a successful login we already know the current password, so prefill
  // it and jump to the new-password field; on a reload we ask for it.
  function show(e) {
    const current = e?.detail?.currentPassword ?? "";
    error = "";
    busy = false;
    if (!formEl) return;
    formEl.reset();
    formEl.elements.current_password.value = current;
    if (!document.getElementById("force-pw")?.hidden) {
      (current ? formEl.elements.new_password : formEl.elements.current_password)?.focus();
    }
  }

  onMount(() => {
    document.addEventListener("eneverre:showforcepw", show);
    show();
    return () => document.removeEventListener("eneverre:showforcepw", show);
  });

  async function submit(e) {
    e.preventDefault();
    if (busy) return;
    const form = e.currentTarget;
    const fd = new FormData(form);
    const current = String(fd.get("current_password") || "");
    const newPw = String(fd.get("new_password") || "");
    if (newPw !== fd.get("confirm_password")) {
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
      form.reset();
      document.getElementById("force-pw").hidden = true;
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

<form id="force-pw-form" class="card" bind:this={formEl} onsubmit={submit}>
  <div class="brand brand-login">
    <img class="brand-icon" src="/eneverre.svg" alt="" />
    <h1>Eneverre</h1>
  </div>
  <p class="muted">{t("force-pw.instruction")}</p>
  <label>
    <span>{t("force-pw.current_password")}</span>
    <input name="current_password" type="password" autocomplete="current-password" required />
  </label>
  <label>
    <span>{t("force-pw.new_password")}</span>
    <input name="new_password" type="password" autocomplete="new-password" required />
  </label>
  <label>
    <span>{t("force-pw.confirm_password")}</span>
    <input name="confirm_password" type="password" autocomplete="new-password" required />
  </label>
  <button type="submit" disabled={busy} aria-busy={busy}>{t("force-pw.update")}</button>
  <p id="force-pw-error" class="error" role="alert" hidden={!error}>{error}</p>
</form>
