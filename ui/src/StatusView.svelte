<script>
  import { statusState } from "../js/views/status.svelte.js";
  import { refreshStatusView } from "../js/views/status.js";
  import { setOverlay } from "../js/state.js";
  import { icon } from "../js/ui/icons.js";
  import { t } from "../js/i18n.js";
  import GlobalTopbarControls from "./GlobalTopbarControls.svelte";
  import StatusBody from "./StatusBody.svelte";

  let backText = $derived(
    t("nav.back", {
      view: t(statusState.backMode === "playback" ? "view.playback" : "view.live"),
    }),
  );
</script>

<header class="topbar">
  <button id="status-back" class="ghost" onclick={() => setOverlay(null)}>
    {@html icon("arrow-left")}<span class="back-label">{backText}</span>
  </button>
  <strong id="status-view-title">{t("status.title")}</strong>
  <span class="grow"></span>
  <button id="status-refresh" class="ghost" onclick={refreshStatusView}>{t("status.refresh")}</button>
  <GlobalTopbarControls />
</header>
<div class="users-body">
  <StatusBody />
</div>
