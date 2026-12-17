<script>
  import { settingsState } from "../js/views/camera-settings.svelte.js";
  import { changeMode, closeSettings, toggleSetting } from "../js/views/camera-settings.js";
  import { t } from "../js/i18n.js";
  import { trapFocus } from "../js/util/focus-trap.js";

  let busy = $state(false);

  function trap(node) {
    const release = trapFocus(node);
    return { destroy: release };
  }

  let data = $derived(settingsState.data);

  function modeValue(si) {
    if (si.daynight_enabled) return "auto";
    return si.daynight_mode === "night" ? "night" : "day";
  }

  let mode = $derived(settingsState.uiMode || (data ? modeValue(data) : "auto"));

  let audio = $derived(data ? [
    ["mic_enabled", !!data.mic_enabled, t("status.tg_mic")],
    ["speaker_enabled", !!data.spk_enabled, t("status.tg_spk")],
  ] : []);
  let motion = $derived(data ? [
    ["motion_enabled", !!data.motion_enabled, t("status.tg_motion")],
  ] : []);
  let light = $derived(data ? [
    ["ircut", !!data.ircut, t("status.hb_ircut")],
    ["ir850", !!data.ir850, t("status.hb_ir850")],
    ["ir940", !!data.ir940, t("status.hb_ir940")],
    ["white", !!data.white, t("status.hb_white")],
  ] : []);

  async function toggle(field, on) {
    if (busy) return;
    busy = true;
    await toggleSetting(field, on);
    busy = false;
  }

  async function onModeChange(e) {
    if (busy) return;
    busy = true;
    await changeMode(e.currentTarget.value);
    busy = false;
  }
</script>

{#if settingsState.open}
<!-- svelte-ignore a11y_click_events_have_key_events -->
<div
  id="settings-modal"
  class="user-edit-modal"
  role="dialog"
  aria-modal="true"
  aria-labelledby="settings-modal-title"
  tabindex="-1"
  onclick={(e) => { if (e.target === e.currentTarget) closeSettings(); }}
  onkeydown={(e) => {
    if (e.key !== "Escape") return;
    e.preventDefault();
    e.stopPropagation();
    closeSettings();
  }}
>
<div class="user-edit-card settings-card" use:trap>
  <div class="settings-head">
    <h2 id="settings-modal-title">{t("settings.title")}</h2>
    <p id="settings-modal-sub" class="muted">{settingsState.cam?.name || settingsState.cam?.id || ""}</p>
  </div>

  <div id="settings-modal-body" class="settings-modal-body">
    {#if settingsState.loading}
      <p class="muted">{t("settings.loading")}</p>
    {:else if settingsState.error}
      <p id="settings-modal-error" class="error" role="alert">{settingsState.error}</p>
    {:else if data}
      <label class="settings-mode">
        <span>{t("settings.mode")}</span>
        <select class="settings-mode-select" value={mode} disabled={busy} onchange={onModeChange}>
          {#each ["auto", "day", "night", "manual"] as m (m)}
            <option value={m}>{t("settings.mode_" + m)}</option>
          {/each}
        </select>
      </label>

      {#if mode === "manual"}
        <div class="settings-section">
          <h3>{t("settings.section_light")}</h3>
          <div class="settings-toggle-grid" role="group">
            {#each light as [field, on, label] (field)}
              <button type="button" class="settings-toggle" class:on={on} data-field={field} data-on={on ? "1" : "0"} aria-pressed={on ? "true" : "false"} disabled={busy} onclick={() => toggle(field, on)}>{label}</button>
            {/each}
          </div>
        </div>
      {/if}

      <div class="settings-section">
        <h3>{t("settings.section_audio")}</h3>
        <div class="settings-toggle-grid" role="group">
          {#each audio as [field, on, label] (field)}
            <button type="button" class="settings-toggle" class:on={on} data-field={field} data-on={on ? "1" : "0"} aria-pressed={on ? "true" : "false"} disabled={busy} onclick={() => toggle(field, on)}>{label}</button>
          {/each}
        </div>
      </div>

      <div class="settings-section">
        <h3>{t("settings.section_motion")}</h3>
        <div class="settings-toggle-grid" role="group">
          {#each motion as [field, on, label] (field)}
            <button type="button" class="settings-toggle" class:on={on} data-field={field} data-on={on ? "1" : "0"} aria-pressed={on ? "true" : "false"} disabled={busy} onclick={() => toggle(field, on)}>{label}</button>
          {/each}
        </div>
      </div>
    {:else}
      <p class="muted">{t("settings.unavailable")}</p>
    {/if}
  </div>

  <div class="user-edit-actions">
    <button type="button" id="settings-modal-close" class="ghost" onclick={closeSettings}>{t("dlg.close")}</button>
  </div>
</div>
</div>
{/if}
