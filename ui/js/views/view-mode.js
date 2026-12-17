import { $ } from "../util/dom.js";
import { sessionSet, VIEW_KEY } from "../util/storage.js";
import { getState, setViewMode as setViewModeState, emit } from "../state.js";
import { can } from "../util/role.js";
import { t } from "../i18n.js";

// Label for the overlay "back" buttons (Users / Cameras). They reveal the
// main app in whatever mode it was left in, so the label names that mode —
// "Back to Live" or "Back to Playback". Set on each entry into an overlay.
export function backLabel() {
  const mode = getState().viewMode === "playback" ? "view.playback" : "view.live";
  return t("nav.back", { view: t(mode) });
}

export function setViewMode(mode) {
  // Roles without playback never enter that mode, even from a restored URL
  // or the old persisted session value.
  if (mode === "playback" && !can("playback")) mode = "live";
  setViewModeState(mode);
  sessionSet(VIEW_KEY, mode);
  $("#wall").hidden = mode !== "live" && mode !== "playback";
  $("#playback-bar").hidden = mode !== "playback";
  // The Live/Playback tabs are ViewTabs.svelte: it subscribes to the
  // "viewMode" event emitted by setViewModeState() and paints its own active
  // class / aria-selected / role visibility.
  if (mode === "live" || mode === "playback") {
    // wall.js / ptz.js subscribe to "showView" and reload their view state;
    // this keeps view-mode.js free of a static cycle with the wall/playback
    // modules while still firing on every call (even when mode is unchanged).
    emit("showView", mode);
  }
}
