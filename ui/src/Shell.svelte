<script>
  import UserMenu from "./UserMenu.svelte";
  import ViewTabs from "./ViewTabs.svelte";
  import ThemeToggle from "./ThemeToggle.svelte";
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

  let talkTitle = $derived(talkState.armed ? t("talk.disable") : t("talk.enable"));
  let privacyTitle = $derived(ptzState.privacyOn ? t("privacy.on") : t("privacy.enable"));
</script>

    <aside class="viewer-side" id="viewer-side">
      <header class="viewer-side-header">
        <div class="brand brand-side">
          <img class="brand-icon" src="/eneverre.svg" alt="" />
          <span class="brand-text"><strong>Eneverre</strong></span>
        </div>
        <button class="viewer-toggle" id="viewer-toggle" data-i18n-title="sidebar.collapse" title="Collapse sidebar" aria-label="Toggle sidebar" data-icon="chevron-left"></button>
        <button class="sidebar-close" id="sidebar-close" data-i18n-title="sidebar.close" title="Close camera list" aria-label="Close camera list" data-icon="x"></button>
      </header>
      <div class="viewer-side-scroll" id="viewer-side-scroll"><Sidebar /></div>
    </aside>
    <div class="sidebar-scrim" id="sidebar-scrim" hidden></div>
    <div class="app-main">
      <header class="topbar">
        <button id="sidebar-open" class="ghost icon-btn sidebar-open" data-i18n-title="sidebar.open" title="Open camera list" aria-label="Open camera list" data-icon="menu"></button>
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
        <div class="global-topbar-controls" id="global-topbar-controls">
          <ThemeToggle />
          <UserMenu />
        </div>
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
