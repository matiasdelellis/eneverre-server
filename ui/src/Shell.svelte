<script>
  import ViewTabs from "./ViewTabs.svelte";
  import GlobalTopbarControls from "./GlobalTopbarControls.svelte";
  import Sidebar from "./Sidebar.svelte";
  import DiskAlert from "./DiskAlert.svelte";
  import { icon } from "../js/ui/icons.js";
  import { t } from "../js/i18n.js";
  import { talkState } from "../js/views/talk.svelte.js";
  import { toggleArm } from "../js/views/talk.js";
  import { ptzState } from "../js/views/ptz.svelte.js";
  import { onPrivacyClick } from "../js/views/ptz.js";
  import { settingsState } from "../js/views/camera-settings.svelte.js";
  import { openSettings } from "../js/views/camera-settings.js";
  import PlaybackBar from "./PlaybackBar.svelte";
  import WallView from "./WallView.svelte";
  import { sidebarState } from "../js/views/sidebar.svelte.js";
  import { appState } from "../js/state.svelte.js";
  import { deviceAuthState } from "../js/views/device-auth.svelte.js";
  import {
    closeSidebarDrawer,
    openSidebarDrawer,
    toggleSidebarCollapsed,
  } from "../js/views/sidebar-chrome.js";

  let talkTitle = $derived(talkState.armed ? t("talk.disable") : t("talk.enable"));
  let privacyTitle = $derived(ptzState.privacyOn ? t("privacy.on") : t("privacy.enable"));
  let collapseTitle = $derived(sidebarState.collapsed ? t("sidebar.expand") : t("sidebar.collapse"));
</script>

    <aside
      class="viewer-side"
      class:collapsed={sidebarState.collapsed}
      class:drawer-open={sidebarState.drawerOpen}
      id="viewer-side"
    >
      <header class="viewer-side-header">
        <div class="brand brand-side">
          <img class="brand-icon" src="/eneverre.svg" alt="" />
          <span class="brand-text"><strong>Eneverre</strong></span>
        </div>
        <button
          class="viewer-toggle"
          id="viewer-toggle"
          title={collapseTitle}
          aria-label={collapseTitle}
          data-icon="chevron-left"
          onclick={toggleSidebarCollapsed}
        ></button>
        <button
          class="sidebar-close"
          id="sidebar-close"
          title={t("sidebar.close")}
          aria-label={t("sidebar.close")}
          data-icon="x"
          onclick={closeSidebarDrawer}
        ></button>
      </header>
      <div class="viewer-side-scroll" id="viewer-side-scroll"><Sidebar /></div>
    </aside>
    <!-- Clicking the mobile backdrop closes the drawer; the backdrop is not
         in the tab order (the header close button handles keyboard users). -->
    <!-- svelte-ignore a11y_click_events_have_key_events a11y_no_static_element_interactions -->
    <div
      class="sidebar-scrim"
      class:shown={sidebarState.drawerOpen}
      id="sidebar-scrim"
      aria-hidden="true"
      hidden={!sidebarState.drawerOpen}
      onclick={closeSidebarDrawer}
    ></div>
    <div class="app-main">
      <header class="topbar">
        <button
          id="sidebar-open"
          class="ghost icon-btn sidebar-open"
          title={t("sidebar.open")}
          aria-label={t("sidebar.open")}
          data-icon="menu"
          onclick={openSidebarDrawer}
        ></button>
        <div id="view-tabs-shell"><ViewTabs /></div>
        <span class="grow"></span>
        <button
          id="talk-toggle"
          class="ghost icon-btn talk-toggle"
          class:active={talkState.armed}
          hidden={!talkState.visible}
          title={talkTitle}
          aria-label={talkTitle}
          aria-pressed={talkState.armed ? "true" : "false"}
          onclick={toggleArm}
        >{@html icon("mic")}</button>
        <button
          id="settings-toggle"
          class="ghost icon-btn settings-toggle"
          hidden={!settingsState.cam}
          title={t("settings.enable")}
          aria-label={t("settings.enable")}
          onclick={openSettings}
        >{@html icon("sliders")}</button>
        <button
          id="privacy-toggle"
          class="ghost icon-btn privacy-toggle"
          class:active={ptzState.privacyOn}
          hidden={!ptzState.privacyVisible}
          title={privacyTitle}
          aria-label={privacyTitle}
          aria-pressed={ptzState.privacyOn ? "true" : "false"}
          onclick={onPrivacyClick}
        >{@html icon(ptzState.privacyOn ? "camera" : "camera-off")}</button>
        {#if !appState.overlay && !deviceAuthState.visible}
          <GlobalTopbarControls />
        {/if}
      </header>
      <DiskAlert />
      <main>
        <div class="main-body">
          <div class="content-area" id="content-area">
            <div id="wall" class="wall" hidden><WallView /></div>
          </div>
          <PlaybackBar />
        </div>
      </main>
    </div>
