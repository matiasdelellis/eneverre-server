// Per-camera live-settings dialog, opened from the topbar "sliders" button
// for the camera selected in live view. The dialog UI is
// SettingsModal.svelte; this module keeps the capability gating, API calls and
// modal lifecycle.

import { getState, on } from "../state.js";
import { fetchCameraSettings, setCameraSettings } from "../api.js";
import { loadJson, USER_KEY } from "../util/storage.js";
import { registerModalEsc } from "../util/modal-esc.js";
import { t } from "../i18n.js";
import { settingsState } from "./camera-settings.svelte.js";

function isAdmin() {
  return !!loadJson(USER_KEY)?.is_admin;
}

// The topbar button is rendered by Shell.svelte from settingsState.cam.
function syncSettingsButton() {
  const { viewMode, wallFilter, camerasCache } = getState();
  let cam = null;
  if (viewMode === "live" && wallFilter.type === "cam" && isAdmin()) {
    cam = (camerasCache || []).find((c) => c.id === wallFilter.value) || null;
    if (cam?.capabilities?.settings !== true) cam = null;
  }
  settingsState.cam = cam;
  if (settingsState.open && !cam) closeSettings();
}

async function refresh() {
  if (!settingsState.cam) return;
  settingsState.error = "";
  settingsState.loading = true;
  try {
    settingsState.data = await fetchCameraSettings(settingsState.cam.id);
  } catch (e) {
    settingsState.data = null;
    settingsState.error = t("settings.failed", { msg: e.message || e });
  } finally {
    settingsState.loading = false;
  }
}

export async function toggleSetting(field, on) {
  if (!settingsState.cam) return false;
  try {
    await setCameraSettings(settingsState.cam.id, { [field]: !on });
    await refresh();
    return true;
  } catch (err) {
    settingsState.error = t("settings.failed", { msg: err.message || err });
    return false;
  }
}

export async function changeMode(mode) {
  if (!settingsState.cam) return false;
  try {
    await setCameraSettings(
      settingsState.cam.id,
      mode === "auto" ? { daynight_auto: true } : { daynight_mode: mode },
    );
    // Stick to the operator's choice: the snapshot reports manual as a fixed
    // mode (enabled=false + current mode), so only uiMode remembers.
    settingsState.uiMode = mode;
    await refresh();
    return true;
  } catch (err) {
    settingsState.error = t("settings.failed", { msg: err.message || err });
    return false;
  }
}

export function openSettings() {
  if (!settingsState.cam) return;
  // Re-derive the mode from the camera's snapshot on every open; uiMode only
  // survives inside a session while the dialog stays open.
  settingsState.uiMode = null;
  settingsState.error = "";
  settingsState.open = true;
  refresh();
}

export function closeSettings() {
  settingsState.open = false;
}

export function initSettings() {
  registerModalEsc("#settings-modal", closeSettings);
  on("wallFilter", syncSettingsButton);
  on("viewMode", syncSettingsButton);
  on("wallRendered", syncSettingsButton);
  syncSettingsButton();
}
