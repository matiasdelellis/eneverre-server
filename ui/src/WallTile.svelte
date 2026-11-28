<script>
  import { camStatuses } from "../js/ui/cam-status.svelte.js";
  import { t } from "../js/i18n.js";
  import { icon } from "../js/ui/icons.js";
  import { tileBehavior } from "../js/views/wall.js";

  let { cam } = $props();

  let dot = $derived(camStatuses[cam.id] || (cam.enabled === false ? "disabled" : "connecting"));
  let dotLabel = $derived(t(dot));
</script>

<div
  class="wall-tile"
  data-id={cam.id}
  data-mode="live"
  tabindex="0"
  role="button"
  aria-label={cam.name || cam.id}
  use:tileBehavior={cam}
>
  <!-- The media element (live <video>, playback video, and its replaceable
       loading/error messages) is owned by wall.js/playback.js; Svelte keeps
       only the frame and controls so those lifecycles don't fight each other. -->
  <div class="wall-media"></div>
  <span
    class="cam-status-dot {dot}"
    data-cam={cam.id}
    role="img"
    title={dotLabel}
    aria-label={dotLabel}
  ></span>
  <div class="wall-overlay">
    <div class="wall-bottom">
      <div class="wall-name">{cam.name || cam.id}</div>
      <div class="wall-actions">
        <button type="button" data-act="clip" title={t("wall.download_clip")} aria-label={t("wall.download_clip")}>{@html icon("save")}</button>
        <button type="button" data-act="snap" title={t("wall.snapshot")} aria-label={t("wall.snapshot")}>{@html icon("camera")}</button>
        <button type="button" data-act="mute" title={t("wall.unmute")} aria-label={t("wall.unmute")}>{@html icon("volume-x")}</button>
        <button type="button" data-act="fs" title={t("wall.fullscreen")} aria-label={t("wall.fullscreen")}>{@html icon("maximize")}</button>
      </div>
    </div>
  </div>
</div>
