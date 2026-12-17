<script>
  import { camStatuses } from "../js/ui/cam-status.svelte.js";
  import { t } from "../js/i18n.js";
  import { icon } from "../js/ui/icons.js";
  import { tileBehavior, tileAction } from "../js/views/wall.js";
  import { tileUi, retryTile } from "../js/views/wall.svelte.js";
  import { talkState } from "../js/views/talk.svelte.js";
  import { toggleTalkSession } from "../js/views/talk.js";

  let { cam } = $props();
  let tileEl = $state(null);
  let camId = $derived(cam.id);
  let ui = $derived(tileUi[camId]);
  let overlay = $derived(ui?.overlay || null);
  let pipSupported = typeof document !== "undefined" && !!document.pictureInPictureEnabled;

  let dot = $derived(camStatuses[cam.id] || (cam.enabled === false ? "disabled" : "connecting"));
  let dotLabel = $derived(t(dot));
  let showTalk = $derived(talkState.armed && talkState.cam?.id === cam.id);
  let talkTitle = $derived(
    talkState.sessionState === "connecting"
      ? t("talk.connecting")
      : talkState.sessionState === "talking"
        ? t("talk.talking")
        : t("talk.idle"),
  );
  let clipTitle = $derived(
    ui.clipState === "recording"
      ? t("wall.click_end_clip")
      : ui.clipState === "saving"
        ? t("loading")
        : t("wall.download_clip"),
  );
  let fsTitle = $derived(ui.fullscreen ? t("wall.exit_fullscreen") : t("wall.fullscreen"));
  let muteTitle = $derived(ui.muted ? t("wall.unmute") : t("wall.mute"));

  function fmtElapsed(sec) {
    const m = Math.floor(sec / 60);
    const s = Math.floor(sec % 60);
    return `${m}:${String(s).padStart(2, "0")}`;
  }

  function act(e, name) {
    e.stopPropagation();
    tileAction(cam, tileEl, name);
  }

  $effect(() => {
    const el = tileEl;
    if (!el) return;
    const onChange = () => { ui.fullscreen = document.fullscreenElement === el; };
    onChange();
    document.addEventListener("fullscreenchange", onChange);
    return () => document.removeEventListener("fullscreenchange", onChange);
  });
</script>

<div
  class="wall-tile"
  data-id={cam.id}
  data-mode="live"
  tabindex="0"
  role="button"
  aria-label={cam.name || cam.id}
  bind:this={tileEl}
  use:tileBehavior={cam}
>
  <!-- The media element (live <video>, playback video, and its replaceable
       loading/error messages) is owned by wall.js/playback.js; Svelte keeps
       only the frame and controls so those lifecycles don't fight each other. -->
  <div class="wall-media"></div>
  {#if overlay}
    {#if overlay.kind === "loading-playback"}
      <div class="wall-loading" role="status" aria-live="polite">{overlay.text || t("wall.loading_playback")}</div>
    {:else if overlay.kind === "buffering" || overlay.kind === "connection-lost"}
      <div
        class="wall-buffering"
        class:wall-connection-lost={overlay.kind === "connection-lost"}
        role="status"
        aria-live="polite"
      >
        <span class="spin-icon wall-buffering-icon" aria-hidden="true">{@html icon("loader")}</span>
        <span class="wall-buffering-text">{overlay.text || t("loading")}</span>
        {#if overlay.retry}
          <button
            class="wall-retry-btn"
            type="button"
            onclick={(e) => { e.stopPropagation(); retryTile(camId); }}
          >{t("retry")}</button>
        {/if}
      </div>
    {:else if overlay.kind === "placeholder"}
      <div class="wall-placeholder wall-status">
        <div class="wall-placeholder-icon" aria-hidden="true">{@html icon(overlay.icon || "camera-off")}</div>
        <div class="wall-placeholder-text">{overlay.text}</div>
      </div>
    {:else}
      <div
        class="wall-no-recording wall-status"
        class:wall-vod-error={overlay.kind === "error"}
        class:wall-gap-overlay={overlay.kind === "gap"}
        role={overlay.kind === "error" ? "alert" : undefined}
      >
        <div class="wall-no-recording-icon" aria-hidden="true">{@html icon(overlay.icon || "signal-off")}</div>
        <div>{overlay.text || t("no_recording")}</div>
        {#if overlay.retry}
          <button
            class="wall-retry-btn"
            type="button"
            onclick={(e) => { e.stopPropagation(); retryTile(camId); }}
          >{t("retry")}</button>
        {/if}
      </div>
    {/if}
  {/if}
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
        <button
          type="button"
          data-act="clip"
          class:clipping={ui.clipState === "recording"}
          disabled={ui.clipState === "saving" || ui.clipState === "error"}
          title={clipTitle}
          aria-label={clipTitle}
          onclick={(e) => act(e, "clip")}
        >
          {#if ui.clipState === "saving"}
            {@html icon("loader")}
          {:else if ui.clipState === "error"}
            {@html icon("x-circle")}
          {:else if ui.clipState === "recording"}
            {@html icon("circle-dot")}
            {#if ui.clipElapsed > 0}<span class="wall-clip-elapsed">{fmtElapsed(ui.clipElapsed)}</span>{/if}
          {:else}
            {@html icon("save")}
          {/if}
        </button>
        <button type="button" data-act="snap" title={t("wall.snapshot")} aria-label={t("wall.snapshot")} onclick={(e) => act(e, "snap")}>
          {@html icon("camera")}
        </button>
        {#if pipSupported}
          <button type="button" data-act="pip" title={t("wall.pip")} aria-label={t("wall.pip")} onclick={(e) => act(e, "pip")}>
            {@html icon("picture-in-picture")}
          </button>
        {/if}
        <button
          type="button"
          data-act="mute"
          class:active={!ui.muted}
          title={muteTitle}
          aria-label={muteTitle}
          aria-pressed={ui.muted ? "false" : "true"}
          onclick={(e) => act(e, "mute")}
        >
          {@html icon(ui.muted ? "volume-x" : "volume-2")}
        </button>
        <button type="button" data-act="fs" title={fsTitle} aria-label={fsTitle} onclick={(e) => act(e, "fs")}>
          {@html icon(ui.fullscreen ? "minimize" : "maximize")}
        </button>
      </div>
    </div>
  </div>
  {#if showTalk}
    <button
      type="button"
      class="wall-talk"
      class:connecting={talkState.sessionState === "connecting"}
      class:talking={talkState.sessionState === "talking"}
      title={talkTitle}
      aria-label={talkTitle}
      onclick={(e) => { e.stopPropagation(); toggleTalkSession(); }}
    >
      {#if talkState.sessionState !== "connecting"}
        {@html icon(talkState.sessionState === "talking" ? "mic-off" : "mic")}
      {/if}
    </button>
  {/if}
</div>
