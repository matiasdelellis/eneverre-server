<script>
  import { ptzState } from "../js/views/ptz.svelte.js";
  import { hidePtzModal, openPtzFromFab } from "../js/views/ptz.js";
  import { icon } from "../js/ui/icons.js";
  import { t } from "../js/i18n.js";
  import PtzPanel from "./PtzPanel.svelte";

  let title = $derived(
    ptzState.cam
      ? `${ptzState.cam.capabilities?.ptz ? t("ptz.title") : t("ptz.control")} — ${ptzState.cam.name || ptzState.cam.id}`
      : t("ptz.title"),
  );
</script>

<div id="ptz-modal" class="ptz-modal" role="dialog" aria-modal="false" aria-labelledby="ptz-modal-title" tabindex="-1" hidden={!ptzState.open}>
  <header class="ptz-modal-header" id="ptz-modal-handle">
    <h2 id="ptz-modal-title">{title}</h2>
    <button id="ptz-modal-close" class="ghost" aria-label={t("ptz.close")} onclick={hidePtzModal}>{@html icon("x")}</button>
  </header>
  <div class="ptz-modal-body" id="ptz-modal-body">
    {#if ptzState.cam}<PtzPanel cam={ptzState.cam} />{/if}
  </div>
</div>

<button
  id="ptz-fab"
  class="ptz-fab"
  hidden={!ptzState.fabVisible}
  type="button"
  aria-label={t("ptz.open")}
  title={t("ptz.open")}
  onclick={openPtzFromFab}
>{@html icon("move")} PTZ</button>
