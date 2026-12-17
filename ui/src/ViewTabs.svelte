<script>
  import { onMount } from "svelte";
  import { can } from "../js/util/role.js";
  import { getState, on } from "../js/state.js";
  import { t } from "../js/i18n.js";
  import { setViewMode } from "../js/views/view-mode.js";

  let mode = $state(getState().viewMode);
  let canPlayback = $state(can("playback"));

  function sync() {
    mode = getState().viewMode;
    // The role is loaded with the user, so re-evaluate it whenever the app is
    // shown (login or session restore), even if the view mode did not change.
    canPlayback = can("playback");
  }

  onMount(() => {
    const off = on("viewMode", sync);
    document.addEventListener("eneverre:appshown", sync);
    return () => {
      off?.();
      document.removeEventListener("eneverre:appshown", sync);
    };
  });
</script>

<div class="view-toggle" role="tablist">
  <button
    id="view-live"
    class="toggle"
    class:active={mode === "live"}
    role="tab"
    aria-selected={mode === "live"}
    title={t("view.live_title")}
    onclick={() => setViewMode("live")}
  >{t("view.live")}</button>
  {#if canPlayback}
    <button
      id="view-playback"
      class="toggle"
      class:active={mode === "playback"}
      role="tab"
      aria-selected={mode === "playback"}
      title={t("view.playback_title")}
      onclick={() => setViewMode("playback")}
    >{t("view.playback")}</button>
  {/if}
</div>
