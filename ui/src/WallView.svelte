<script>
  import { wallState } from "../js/views/wall.svelte.js";
  import { setOverlay, setWallFilter } from "../js/state.js";
  import { icon } from "../js/ui/icons.js";
  import { t } from "../js/i18n.js";
  import WallTile from "./WallTile.svelte";
</script>

{#if wallState.kind === "loading"}
  <p class="muted wall-status">{wallState.loadingText}</p>
{:else if wallState.kind === "error"}
  <p class="error wall-status">{wallState.message}</p>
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
  <p class="muted wall-status">
    {wallState.message}
    <button class="ghost" id="wall-clear" onclick={() => setWallFilter({ type: "all" })}>{t("show_all")}</button>
  </p>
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
