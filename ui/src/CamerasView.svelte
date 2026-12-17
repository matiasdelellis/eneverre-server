<script>
  import { camerasState } from "../js/views/cameras.svelte.js";
  import { t } from "../js/i18n.js";
  import { icon } from "../js/ui/icons.js";
  import { setOverlay } from "../js/state.js";
  import { backLabel } from "../js/views/app-shell.js";
  import GlobalTopbarControls from "./GlobalTopbarControls.svelte";
  import {
    cameraAction,
    openCamerasSchedules,
    openNewCameraWizard,
  } from "../js/views/cameras.js";

  let list = $derived(camerasState.list || []);

  function capsSummary(c) {
    const caps = c.capabilities || {};
    const on = [];
    if (caps.playback) on.push("playback");
    if (caps.ptz) on.push("PTZ");
    if (caps.talk) on.push("talk");
    if (caps.thumbnail) on.push("thumbnail");
    if (caps.privacy) on.push("privacy");
    return on.join(" · ");
  }
</script>

<header class="topbar">
  <button id="cameras-back" class="ghost" onclick={() => setOverlay(null)}>
    {@html icon("arrow-left")}<span class="back-label">{backLabel()}</span>
  </button>
  <strong>{t("cameras.title")}</strong>
  <span class="grow"></span>
  <button id="cameras-schedules" class="ghost" onclick={openCamerasSchedules}>{t("cameras.schedules")}</button>
  <button id="cameras-new" class="primary" onclick={openNewCameraWizard}>{t("cameras.add")}</button>
  <GlobalTopbarControls />
</header>

<div class="users-body">
  {#if camerasState.status}
    <p id="cameras-status" class={camerasState.statusKind === "ok" ? "ok" : "error"} role="alert">
      {camerasState.status}
    </p>
  {/if}

  <section id="cameras-list-section" class="users-card">
    <h2>{t("cameras.all")}</h2>
    <div class="users-table cameras-table">
      <div class="users-row cameras-row users-header">
        <div>{t("cameras.col_name")}</div>
        <div>{t("cameras.col_location")}</div>
        <div class="users-actions-col">{t("cameras.col_actions")}</div>
      </div>
      <div id="cameras-rows">
        {#each list as c (c.id)}
          <div class="users-row cameras-row" class:camera-disabled={c.enabled === false} data-id={c.id}>
            <div class="users-fullname" title={c.name || "—"}>
              {c.name || "—"}
              {#if c.enabled === false}<span class="cam-disabled-badge">{t("cameras.disabled_badge")}</span>{/if}
              {#if capsSummary(c)}<small class="muted cam-caps">{capsSummary(c)}</small>{/if}
            </div>
            <div title={c.location || "—"}>{c.location || "—"}</div>
            <div class="users-actions">
              <button type="button" data-act="edit" onclick={() => cameraAction(c, "edit")}>{t("cameras.edit")}</button>
              <button type="button" data-act="delete" class="danger" onclick={() => cameraAction(c, "delete")}>{t("cameras.delete")}</button>
            </div>
          </div>
        {:else}
          <div class="users-row users-empty muted">{t("cameras.empty")}</div>
        {/each}
      </div>
    </div>
  </section>
</div>
