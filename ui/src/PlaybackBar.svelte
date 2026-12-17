<script>
  import { onMount } from "svelte";
  import { icon } from "../js/ui/icons.js";
  import { t } from "../js/i18n.js";
  import { playbackBarState } from "../js/views/playback.svelte.js";
  import {
    formatPlaybackClock,
    goLiveEdge,
    initPlaybackKeys,
    jumpToDatetimeValue,
    openGotoPicker,
    seekToEvent,
    setPlaybackSpeed,
    setupPlaybackCanvas,
    shareCurrentMoment,
    stepRecording,
    togglePlayback,
    zoomTimeline,
  } from "../js/views/playback.js";

  const SPEEDS = [0.5, 1, 1.5, 2];
  let gotoInput = $state(null);
  let canvasEl = $state(null);
  let eventsOpen = $state(false);
  let eventsEl = $state(null);

  onMount(() => {
    const cleanupCanvas = setupPlaybackCanvas(canvasEl);
    const cleanupKeys = initPlaybackKeys();
    return () => {
      cleanupCanvas?.();
      cleanupKeys?.();
    };
  });

  function onWindowClick(e) {
    if (!eventsOpen) return;
    if (eventsEl && !eventsEl.contains(e.target)) eventsOpen = false;
  }

  function onWindowKeydown(e) {
    if (e.key !== "Escape" || !eventsOpen) return;
    eventsOpen = false;
    e.preventDefault();
    e.stopPropagation();
  }

  function pickEvent(ev) {
    eventsOpen = false;
    seekToEvent(ev);
  }
</script>

<svelte:window onclick={onWindowClick} onkeydown={onWindowKeydown} />

<!-- The canvas comes FIRST in the DOM so the mobile layout can give it its own
     full-width row with `flex-wrap` alone; CSS `order` restores the desktop
     reading order (transport | timeline | tools). The bar itself is hidden /
     shown by setViewMode (the DOM attribute, not a Svelte binding). -->
<div id="playback-bar" class="playback-bar" hidden>
  <!-- A canvas is a non-interactive timeline image; role=img is the right
       semantics even though Svelte's heuristic dislikes it. -->
  <!-- svelte-ignore a11y_no_interactive_element_to_noninteractive_role -->
  <canvas
    id="pb-canvas"
    class="pb-canvas"
    role="img"
    tabindex="0"
    aria-label={t("playback.timeline_label")}
    bind:this={canvasEl}
  ></canvas>
  <div class="pb-transport">
    <button
      id="pb-prev-rec"
      class="pb-btn"
      title={t("pb.prev_recording")}
      aria-label={t("pb.prev_recording")}
      data-icon="skip-back"
      onclick={() => stepRecording(-1)}
    ></button>
    <button
      id="pb-play"
      class="pb-btn pb-play-btn"
      class:active={!playbackBarState.paused}
      title={t("pb.play_pause")}
      aria-label={playbackBarState.paused ? t("pb.play") : t("pb.pause")}
      onclick={togglePlayback}
    >{@html icon(playbackBarState.paused ? "play" : "pause")}</button>
    <button
      id="pb-next-rec"
      class="pb-btn"
      title={t("pb.next_recording")}
      aria-label={t("pb.next_recording")}
      data-icon="skip-forward"
      onclick={() => stepRecording(1)}
    ></button>
    <output
      id="pb-clock"
      class="pb-clock"
      title={t("pb.position")}
      aria-label={t("pb.position")}
    >{playbackBarState.timeText || "—"}</output>
  </div>
  <div class="pb-tools">
    <!-- Zoom is mouse-wheel + `-`/`+` on desktop; neither exists on a phone,
         so these two only show up at the mobile breakpoint (pinch works too,
         but a visible control is discoverable). -->
    <button
      id="pb-zoom-out"
      class="pb-btn pb-zoom-btn"
      title={t("pb.zoom_out")}
      aria-label={t("pb.zoom_out")}
      data-icon="zoom-out"
      onclick={() => zoomTimeline(-1)}
    ></button>
    <button
      id="pb-zoom-in"
      class="pb-btn pb-zoom-btn"
      title={t("pb.zoom_in")}
      aria-label={t("pb.zoom_in")}
      data-icon="zoom-in"
      onclick={() => zoomTimeline(1)}
    ></button>
    <button
      id="pb-goto"
      class="pb-btn"
      title={t("pb.jump")}
      aria-label={t("pb.jump")}
      data-icon="clock"
      onclick={() => openGotoPicker(gotoInput)}
    ></button>
    <input
      id="pb-goto-input"
      class="pb-goto-input"
      type="datetime-local"
      step="1"
      aria-label={t("pb.jump")}
      bind:this={gotoInput}
      onchange={(e) => jumpToDatetimeValue(e.currentTarget.value)}
    />
    <div class="pb-speed" id="pb-speed" role="group" aria-label={t("pb.speed")}>
      {#each SPEEDS as s (s)}
        <button
          type="button"
          data-speed={s}
          class="pb-btn pb-speed-btn"
          class:active={playbackBarState.speed === s}
          aria-pressed={playbackBarState.speed === s ? "true" : "false"}
          onclick={() => setPlaybackSpeed(s)}
        >{s}×</button>
      {/each}
    </div>
    <!-- Same four speeds collapsed into one 60px control: the button group
         alone is ~160px, which is half a 360px phone. Kept in sync with the
         group by playbackBarState.speed; only one is ever visible. -->
    <select
      id="pb-speed-select"
      class="pb-speed-select"
      aria-label={t("pb.speed")}
      value={String(playbackBarState.speed)}
      onchange={(e) => setPlaybackSpeed(parseFloat(e.currentTarget.value))}
    >
      {#each SPEEDS as s (s)}
        <option value={String(s)}>{s}×</option>
      {/each}
    </select>
    <div class="pb-events" bind:this={eventsEl}>
      <button
        id="pb-events"
        class="pb-btn"
        title={t("pb.events")}
        aria-label={t("pb.events")}
        aria-haspopup="menu"
        aria-expanded={eventsOpen ? "true" : "false"}
        data-icon="list"
        onclick={() => (eventsOpen = !eventsOpen)}
      ></button>
      {#if eventsOpen}
        <div class="pb-events-menu" role="menu" aria-label={t("pb.events")}>
          {#if playbackBarState.events.length}
            {#each playbackBarState.events as ev (ev.key)}
              <button
                type="button"
                class="pb-event-item"
                role="menuitem"
                onclick={() => pickEvent(ev)}
              >
                <span class="pb-event-cam">{ev.camName}</span>
                <span class="pb-event-time">{formatPlaybackClock(ev.msec)}</span>
              </button>
            {/each}
          {:else}
            <p class="pb-events-empty muted">{t("pb.no_events")}</p>
          {/if}
        </div>
      {/if}
    </div>
    <button
      id="pb-share"
      class="pb-btn"
      title={t("pb.share")}
      aria-label={t("pb.share")}
      data-icon="share"
      onclick={shareCurrentMoment}
    ></button>
    <button id="pb-live" class="pb-btn pb-live-btn" onclick={goLiveEdge}>{t("pb.live")}</button>
  </div>
</div>
