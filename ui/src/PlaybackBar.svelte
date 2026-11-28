<script>
  import { icon } from "../js/ui/icons.js";
  import { t } from "../js/i18n.js";
  import { playbackBarState } from "../js/views/playback.svelte.js";

  const SPEEDS = [0.5, 1, 1.5, 2];
</script>

<!-- The canvas comes FIRST in the DOM so the mobile layout can give it its own
     full-width row with `flex-wrap` alone; CSS `order` restores the desktop
     reading order (transport | timeline | tools). The bar itself is hidden /
     shown by setViewMode (the DOM attribute, not a Svelte binding). -->
<div id="playback-bar" class="playback-bar" hidden>
  <!-- A canvas is a non-interactive timeline image; role=img is the right
       semantics even though Svelte's heuristic dislikes it. -->
  <!-- svelte-ignore a11y_no_interactive_element_to_noninteractive_role -->
  <canvas id="pb-canvas" class="pb-canvas" role="img" aria-label={t("playback.timeline_label")}></canvas>
  <div class="pb-transport">
    <button id="pb-prev-rec" class="pb-btn" title={t("pb.prev_recording")} aria-label={t("pb.prev_recording")} data-icon="skip-back"></button>
    <button
      id="pb-play"
      class="pb-btn"
      title={t("pb.play_pause")}
      aria-label={playbackBarState.paused ? t("pb.play") : t("pb.pause")}
    >{@html icon(playbackBarState.paused ? "play" : "pause")}</button>
    <button id="pb-next-rec" class="pb-btn" title={t("pb.next_recording")} aria-label={t("pb.next_recording")} data-icon="skip-forward"></button>
  </div>
  <div class="pb-tools">
    <!-- Zoom is mouse-wheel + `-`/`+` on desktop; neither exists on a phone,
         so these two only show up at the mobile breakpoint (pinch works too,
         but a visible control is discoverable). -->
    <button id="pb-zoom-out" class="pb-btn pb-zoom-btn" title={t("pb.zoom_out")} aria-label={t("pb.zoom_out")} data-icon="zoom-out"></button>
    <button id="pb-zoom-in" class="pb-btn pb-zoom-btn" title={t("pb.zoom_in")} aria-label={t("pb.zoom_in")} data-icon="zoom-in"></button>
    <button id="pb-goto" class="pb-btn" title={t("pb.jump")} aria-label={t("pb.jump")} data-icon="clock"></button>
    <input id="pb-goto-input" class="pb-goto-input" type="datetime-local" step="1" aria-label={t("pb.jump")} />
    <div class="pb-speed" id="pb-speed" role="group" aria-label={t("pb.speed")}>
      {#each SPEEDS as s (s)}
        <button
          data-speed={s}
          class="pb-btn pb-speed-btn"
          class:active={playbackBarState.speed === s}
          aria-pressed={playbackBarState.speed === s ? "true" : "false"}
        >{s}×</button>
      {/each}
    </div>
    <!-- Same four speeds collapsed into one 60px control: the button group
         alone is ~160px, which is half a 360px phone. Kept in sync with the
         group by setPbSpeed(); only one is ever visible. -->
    <select id="pb-speed-select" class="pb-speed-select" aria-label={t("pb.speed")} value={String(playbackBarState.speed)}>
      {#each SPEEDS as s (s)}
        <option value={String(s)}>{s}×</option>
      {/each}
    </select>
    <button id="pb-share" class="pb-btn" title={t("pb.share")} aria-label={t("pb.share")} data-icon="share"></button>
    <button id="pb-live" class="pb-btn pb-live-btn">{t("pb.live")}</button>
  </div>
</div>
