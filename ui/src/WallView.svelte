<script>
  import { wallState } from "../js/views/wall.svelte.js";
  import { setOverlay, setWallFilter, getState } from "../js/state.js";
  import { icon } from "../js/ui/icons.js";
  import { t } from "../js/i18n.js";
  import WallTile from "./WallTile.svelte";

  async function retry() {
    const { loadWall } = await import("../js/views/wall.js");
    loadWall(getState().viewMode === "playback" ? "playback" : "live");
  }
</script>

{#if wallState.kind === "loading"}
  <p class="muted wall-status">{wallState.loadingText}</p>
{:else if wallState.kind === "error"}
  <div class="wall-empty wall-error wall-status" role="alert">
    <div class="wall-empty-icon wall-error-icon" aria-hidden="true">{@html icon("alert-triangle")}</div>
    <p class="error wall-error-text">{wallState.message}</p>
    <button class="ghost wall-empty-cta" id="wall-retry" onclick={retry}>
      {@html icon("refresh-cw")}<span>{t("retry")}</span>
    </button>
  </div>
{:else if wallState.kind === "empty"}
  <div class="wall-empty wall-status">
    <div class="wall-empty-icon" aria-hidden="true">{@html icon("camera")}</div>
    <h2 class="wall-empty-title">{t("wall.no_cameras")}</h2>
    <p class="wall-empty-text">{wallState.isAdmin ? t("wall.admin_empty") : t("wall.user_empty")}</p>
    {#if wallState.isAdmin}
      <button class="primary wall-empty-cta" id="wall-add-camera" onclick={() => setOverlay("cameras")}>
        {t("wall.add_camera")}
      </button>
    {/if}
  </div>
{:else if wallState.kind === "no-match"}
  <div class="wall-empty wall-no-match wall-status">
    <div class="wall-empty-icon" aria-hidden="true">{@html icon("camera-off")}</div>
    <p class="muted wall-empty-text">{wallState.message}</p>
    <button class="ghost wall-empty-cta" id="wall-clear" onclick={() => setWallFilter({ type: "all" })}>
      {@html icon("layout-grid")}<span>{t("show_all")}</span>
    </button>
  </div>
{:else if wallState.kind === "playback-loading"}
  <p class="wall-status wall-loading-status" role="status" aria-live="polite">
    <span class="spin-icon spinner-icon" aria-hidden="true">{@html icon("loader")}</span>
    <span>{wallState.loadingText}</span>
  </p>
{:else if wallState.kind === "tiles"}
  {#each wallState.tiles as cam (cam.id)}
    <WallTile {cam} />
  {/each}
{/if}
