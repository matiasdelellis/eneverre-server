<script>
  import { diskAlertState } from "../js/views/status.svelte.js";
  import { formatBytes } from "../js/util/format.js";
  import { icon } from "../js/ui/icons.js";
  import { t } from "../js/i18n.js";
  import { setOverlay } from "../js/state.js";
</script>

<div id="disk-alert" class="disk-alert" role="alert" hidden={!diskAlertState.low}>
  <span class="disk-alert-icon" aria-hidden="true">{@html icon("alert-triangle")}</span>
  <span class="disk-alert-text" id="disk-alert-text">
    {t("status.disk_low_banner", { free: formatBytes(diskAlertState.freeBytes) })}
  </span>
  <button type="button" id="disk-alert-open" class="disk-alert-btn" onclick={() => setOverlay("status")}>
    {t("status.view")}
  </button>
</div>
