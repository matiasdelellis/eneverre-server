<script>
  import { onMount, tick } from "svelte";
  import { api } from "../js/api.js";
  import { t, getSupportedLangs, getLang, setLang, langName } from "../js/i18n.js";
  import {
    set, saveJson, loadJson, USER_KEY, TOKEN_KEY, REFRESH_KEY,
  } from "../js/util/storage.js";

  let username = $state(loadJson(USER_KEY)?.username || "");
  let password = $state("");
  let error = $state("");
  let busy = $state(false);
  let passwordEl = $state(null);

  onMount(() => {
    tick().then(() => passwordEl?.focus());
  });

  async function submit(e) {
    e.preventDefault();
    if (busy) return;
    error = "";
    busy = true;
    try {
      const data = await api("/api/auth/login", {
        method: "POST",
        body: JSON.stringify({ username, password }),
      });
      set(TOKEN_KEY, data.token);
      // The refresh token keeps a wall left on a monitor logged in past the
      // access token's TTL: api() renews the pair on the first 401.
      if (data.refresh_token) set(REFRESH_KEY, data.refresh_token);
      saveJson(USER_KEY, {
        username: data.username,
        first_name: data.first_name || null,
        last_name: data.last_name || null,
        role: data.role,
        is_admin: data.is_admin !== undefined ? data.is_admin : data.role === "admin",
        must_change_password: !!data.must_change_password,
      });
      // A flagged account (seeded admin, or one an admin required to reset)
      // must change its password before reaching the app. Prefill the current
      // password from what was just typed so the user only enters the new one.
      if (data.must_change_password) {
        const { showForcePasswordChange } = await import("../js/views/force-password.js");
        showForcePasswordChange(password);
        return;
      }
      const { showApp } = await import("../js/views/app-shell.js");
      showApp();
    } catch (err) {
      error = err.message || t("login.failed");
    } finally {
      busy = false;
    }
  }
</script>

<form id="login-form" class="card" onsubmit={submit}>
  <div class="brand brand-login">
    <img class="brand-icon" src="/eneverre.svg" alt="" />
    <h1>Eneverre</h1>
  </div>
  <p class="muted">{t("login.tagline")}</p>
  <label>
    <span>{t("login.username")}</span>
    <input name="username" autocomplete="username" bind:value={username} required />
  </label>
  <label>
    <span>{t("login.password")}</span>
    <input name="password" type="password" autocomplete="current-password" bind:value={password} bind:this={passwordEl} required />
  </label>
  <button type="submit" disabled={busy} aria-busy={busy}>{t("login.signin")}</button>
  <p id="login-error" class="error" role="alert" hidden={!error}>{error}</p>
  <div class="login-langs">
    <select
      id="login-lang-select"
      aria-label={t("menu.language")}
      value={getLang()}
      onchange={(e) => setLang(e.currentTarget.value)}
    >
      {#each getSupportedLangs() as code (code)}
        <option value={code}>{langName(code)}</option>
      {/each}
    </select>
  </div>
</form>
