<script>
  import { deviceAuthState } from "../js/views/device-auth.svelte.js";
  import { t } from "../js/i18n.js";
  import { approveDeviceAuth, denyDeviceAuth } from "../js/views/device-auth.js";

  function countdown(sec) {
    const left = Math.max(0, sec | 0);
    const mm = Math.floor(left / 60);
    const ss = left % 60;
    return `${mm}:${String(ss).padStart(2, "0")}`;
  }
</script>

<header class="topbar">
  <strong>{t("dev-auth.title")}</strong>
  <span class="grow"></span>
</header>

<div class="users-body">
  <p class="muted">{t("dev-auth.instruction")}</p>
  <div class="users-card">
    <h2>{t("dev-auth.device_heading")}</h2>
    <p class="device-auth-name" id="device-auth-name">{deviceAuthState.name || t("dev-auth.unknown")}</p>
    <h2>{t("dev-auth.code_heading")}</h2>
    <p class="device-auth-code" id="device-auth-code">{deviceAuthState.code || "—"}</p>
    <p class="muted">
      <span>{t("dev-auth.expires_label")}</span>
      <span id="device-auth-expires">{countdown(deviceAuthState.remaining)}</span>.
    </p>
    <div class="user-edit-actions">
      <button
        type="button"
        id="device-auth-deny"
        class="ghost"
        disabled={deviceAuthState.busy || deviceAuthState.done}
        onclick={denyDeviceAuth}
      >{t("dev-auth.deny")}</button>
      <button
        type="button"
        id="device-auth-allow"
        class="primary"
        disabled={deviceAuthState.busy || deviceAuthState.done}
        onclick={approveDeviceAuth}
      >{t("dev-auth.allow")}</button>
    </div>
    {#if deviceAuthState.result}
      <p id="device-auth-result" class={deviceAuthState.resultKind === "error" ? "error" : "muted"}>
        {deviceAuthState.result}
      </p>
    {/if}
  </div>
</div>
