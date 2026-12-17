<script>
  import { sidebarState, groupCameras, setLocationOrder } from "../js/views/sidebar.svelte.js";
  import { activateSidebarCamera, activateSidebarLocation } from "../js/views/sidebar.js";
  import { camStatuses } from "../js/ui/cam-status.svelte.js";
  import { icon } from "../js/ui/icons.js";
  import { t } from "../js/i18n.js";

  function locationLabel(loc) {
    return loc || t("sidebar.other");
  }

  let query = $derived((sidebarState.query || "").trim().toLowerCase());
  let allGroups = $derived(groupCameras(sidebarState.cams, sidebarState.order));
  let groups = $derived(
    query
      ? allGroups
          .map((g) => ({
            ...g,
            cams: g.cams.filter((c) =>
              `${c.name || ""} ${c.id || ""} ${locationLabel(c.location)}`.toLowerCase().includes(query),
            ),
          }))
          .filter((g) => g.cams.length)
      : allGroups,
  );
  let dragging = $state(null);
  let groupsEl = $state(null);

  function clearQuery() {
    sidebarState.query = "";
  }

  function isCamActive(cam) {
    const f = sidebarState.activeFilter;
    if (f.type === "cam") return f.value === cam.id;
    if (f.type === "loc") return (cam.location || "") === f.value;
    return false;
  }

  function isLocActive(group) {
    const f = sidebarState.activeFilter;
    if (f.type === "loc") return f.value === group.loc;
    if (f.type === "cam") return group.cams.some((c) => c.id === f.value);
    return false;
  }

  function dotStatus(cam) {
    return camStatuses[cam.id] || (cam.disabled ? "disabled" : "connecting");
  }

  function dotLabel(cam) {
    return t(dotStatus(cam));
  }

  function onLocKeydown(e, loc) {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      activateSidebarLocation(loc);
    }
  }

  function onCamKeydown(e, camId) {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      activateSidebarCamera(camId);
    }
  }

  // Drag-and-drop reorders whole location groups. The header is the handle;
  // the DOM nodes move live (as before) and the order is persisted from the DOM
  // on dragend, then mirrored into the reactive order so Svelte re-renders the
  // same sequence.
  function onDragStart(e, loc) {
    if (query) { e.preventDefault(); return; }
    dragging = loc;
    if (e.dataTransfer) {
      e.dataTransfer.effectAllowed = "move";
      try { e.dataTransfer.setData("text/plain", loc); } catch {}
    }
  }

  function groupAfterPointer(container, y) {
    const groups = [...container.querySelectorAll(".viewer-location-group:not(.dragging)")];
    let closest = null;
    let closestOffset = -Infinity;
    for (const g of groups) {
      const box = g.getBoundingClientRect();
      const offset = y - (box.top + box.height / 2);
      if (offset < 0 && offset > closestOffset) {
        closestOffset = offset;
        closest = g;
      }
    }
    return closest;
  }

  function onDragOver(e) {
    if (dragging === null) return;
    e.preventDefault();
    if (e.dataTransfer) e.dataTransfer.dropEffect = "move";
    const container = groupsEl;
    if (!container) return;
    const dragged = container.querySelector(
      `.viewer-location-group[data-location="${CSS.escape(dragging)}"]`,
    );
    if (!dragged) return;
    const after = groupAfterPointer(container, e.clientY);
    if (after == null) {
      if (container.lastElementChild !== dragged) container.appendChild(dragged);
    } else if (after !== dragged && after.previousElementSibling !== dragged) {
      container.insertBefore(dragged, after);
    }
  }

  function onDragEnd() {
    if (query) { dragging = null; return; }
    if (groupsEl) {
      const order = [...groupsEl.querySelectorAll(".viewer-location-group")]
        .map((g) => g.dataset.location)
        .filter((loc) => loc != null);
      setLocationOrder(order);
    }
    dragging = null;
  }

  function onDrop(e) {
    e.preventDefault();
  }
</script>

{#if sidebarState.loading}
  <p class="muted viewer-status">{t("sidebar.loading")}</p>
{:else if sidebarState.error}
  <p class="error viewer-status">{t("sidebar.failed", { msg: sidebarState.error })}</p>
{:else if !sidebarState.cams.length}
  <p class="muted viewer-status">{t("sidebar.empty")}</p>
{:else}
  {#if !sidebarState.collapsed}
    <div class="sidebar-search">
      <span class="sidebar-search-icon" aria-hidden="true">{@html icon("search")}</span>
      <input
        type="search"
        bind:value={sidebarState.query}
        placeholder={t("sidebar.search")}
        aria-label={t("sidebar.search")}
        onkeydown={(e) => {
          if (e.key === "Escape" && sidebarState.query) {
            e.preventDefault();
            e.stopPropagation();
            clearQuery();
          }
        }}
      />
      {#if sidebarState.query}
        <button
          type="button"
          class="sidebar-search-clear"
          title={t("sidebar.clear_filter")}
          aria-label={t("sidebar.clear_filter")}
          onclick={clearQuery}
        >{@html icon("x")}</button>
      {/if}
    </div>
  {/if}
  {#if !groups.length}
    <p class="muted viewer-status">{t("sidebar.no_match")}</p>
  {:else}
  <div class="sidebar-groups" class:filtering={!!query} role="group" bind:this={groupsEl} ondragover={onDragOver} ondrop={onDrop}>
    {#each groups as group (group.loc)}
      <div
        class="viewer-location-group"
        class:dragging={dragging === group.loc}
        data-location={group.loc}
      >
        <div
          class="viewer-location-header"
          class:active={isLocActive(group)}
          data-location={group.loc}
          title={t("sidebar.filter_title", { loc: locationLabel(group.loc) })}
          draggable={!query}
          role="button"
          tabindex="0"
          aria-pressed={isLocActive(group) ? "true" : "false"}
          onclick={() => activateSidebarLocation(group.loc)}
          onkeydown={(e) => onLocKeydown(e, group.loc)}
          ondragstart={(e) => onDragStart(e, group.loc)}
          ondragend={onDragEnd}
        >
          <span class="loc-grip" aria-hidden="true">{@html icon("grip-vertical")}</span>
          <span class="loc-icon" aria-hidden="true">{@html icon("layout-grid")}</span>
          <span class="loc-text">{locationLabel(group.loc)}</span>
        </div>
        {#each group.cams as cam (cam.id)}
          <div
            class="viewer-thumb"
            class:active={isCamActive(cam)}
            data-id={cam.id}
            data-location={cam.location || ""}
            tabindex="0"
            role="button"
            aria-label={cam.name || cam.id}
            aria-pressed={isCamActive(cam) ? "true" : "false"}
            onclick={() => activateSidebarCamera(cam.id)}
            onkeydown={(e) => onCamKeydown(e, cam.id)}
          >
            <div class="thumb-preview" class:privacy={cam.privacy} class:disabled={cam.disabled}>
              <img alt="" src={cam.thumb || "/img/camera-banner.png"} />
              {#if cam.loading}
                <span class="thumb-loading">{t("sidebar.loading")}</span>
              {/if}
              <span
                class="cam-status-dot {dotStatus(cam)}"
                data-cam={cam.id}
                role="img"
                title={dotLabel(cam)}
                aria-label={dotLabel(cam)}
              ></span>
              {#if cam.privacy}
                <span
                  class="thumb-privacy"
                  title={t("sidebar.privacy")}
                  aria-label={t("sidebar.privacy")}
                >{@html icon("camera-off")}</span>
              {:else if cam.disabled}
                <span
                  class="thumb-disabled"
                  title={t("sidebar.disabled")}
                  aria-label={t("sidebar.disabled")}
                >{@html icon("power")}</span>
              {/if}
              <div class="thumb-caption">{cam.name || cam.id}</div>
            </div>
          </div>
        {/each}
      </div>
    {/each}
  </div>
  {/if}
{/if}
