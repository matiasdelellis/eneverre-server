<script>
  import { tick } from "svelte";
  import { upgradeState, DISMISS_KEY } from "../js/views/upgrade-prompt.svelte.js";
  import { sessionSet } from "../js/util/storage.js";
  import { icon } from "../js/ui/icons.js";
  import { t } from "../js/i18n.js";

  let shown = $state(false);

  $effect(() => {
    if (!upgradeState.visible) {
      shown = false;
      return;
    }
    tick().then(() => { shown = true; });
  });

  function dismiss() {
    sessionSet(DISMISS_KEY, String(upgradeState.versionCode));
    upgradeState.visible = false;
  }
</script>

{#if upgradeState.visible}
  <div class="upgrade-prompt" class:upgrade-prompt-shown={shown} role="status" aria-live="polite">
    <div class="upgrade-prompt-text">
      <span class="upgrade-prompt-icon" aria-hidden="true">
        {@html icon(upgradeState.kind === "tv" ? "tv" : "smartphone")}
      </span>
      <span class="upgrade-prompt-main">
        <strong>{t("upgrade.for", { label: upgradeState.kind === "tv" ? t("upgrade.android_tv") : t("upgrade.phone") })}</strong>
        <span class="upgrade-prompt-version">{t("upgrade.version", { version: upgradeState.versionName })}</span>
      </span>
    </div>
    <div class="upgrade-prompt-actions">
      <a
        class="upgrade-prompt-dl primary"
        href={upgradeState.buildUrl}
        download={upgradeState.filename || ""}
      >{t("upgrade.download")}</a>
      <button type="button" class="upgrade-prompt-dismiss ghost" aria-label={t("upgrade.dismiss")} onclick={dismiss}>
        {@html icon("x")}
      </button>
    </div>
  </div>
{/if}
