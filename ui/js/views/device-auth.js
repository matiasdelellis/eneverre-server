import { sessionGet, sessionRemove, VIEW_KEY } from "../util/storage.js";
import { api } from "../api.js";
import { t } from "../i18n.js";
import { deviceAuthState } from "./device-auth.svelte.js";

const EXPIRY_MS = 5 * 60 * 1000;

let deviceAuthTimer = null;
let expiresAt = 0;

function clearDeviceAuthTimer() {
  if (deviceAuthTimer !== null) {
    clearInterval(deviceAuthTimer);
    deviceAuthTimer = null;
  }
}

async function setViewModeAfterDeviceAuth() {
  const { setViewMode } = await import("./app-shell.js");
  const saved = sessionGet(VIEW_KEY);
  setViewMode(saved === "playback" ? "playback" : "live");
}

export function showDeviceAuth(code, deviceName) {
  const wall = document.getElementById("wall");
  const sidebar = document.getElementById("viewer-side");
  const pbBar = document.getElementById("playback-bar");
  const topbar = document.querySelector(".topbar");
  if (wall) wall.hidden = true;
  if (sidebar) sidebar.hidden = true;
  if (pbBar) pbBar.hidden = true;
  if (topbar) topbar.hidden = true;
  const ptz = document.getElementById("ptz-modal");
  if (ptz) ptz.hidden = true;
  const users = document.getElementById("users-view");
  if (users) users.hidden = true;

  deviceAuthState.code = code;
  deviceAuthState.name = deviceName || "";
  deviceAuthState.result = "";
  deviceAuthState.resultKind = "ok";
  deviceAuthState.busy = false;
  deviceAuthState.done = false;
  deviceAuthState.remaining = EXPIRY_MS / 1000;
  const view = document.getElementById("device-auth-view");
  view.hidden = false;

  expiresAt = Date.now() + EXPIRY_MS;
  clearDeviceAuthTimer();
  const tick = () => {
    const left = Math.max(0, expiresAt - Date.now());
    deviceAuthState.remaining = Math.ceil(left / 1000);
    if (left <= 0) {
      clearDeviceAuthTimer();
      finishDeviceAuth(t("dev-auth.expired"), "error");
    }
  };
  tick();
  deviceAuthTimer = setInterval(tick, 1000);
}

export function hideDeviceAuth() {
  clearDeviceAuthTimer();
  const view = document.getElementById("device-auth-view");
  if (view) view.hidden = true;
  const topbar = document.querySelector(".topbar");
  if (topbar) topbar.hidden = false;
  // showDeviceAuth hid the live chrome; setViewMode() below restores the wall
  // and playback bar, but the sidebar is not touched by setViewMode.
  const sidebar = document.getElementById("viewer-side");
  if (sidebar) sidebar.hidden = false;
  sessionRemove("eneverre.pendingUsercode");
  sessionRemove("eneverre.pendingUsercodeName");
  const u = new URL(window.location.href);
  let dirty = false;
  for (const k of ["usercode", "device_name"]) {
    if (u.searchParams.has(k)) { u.searchParams.delete(k); dirty = true; }
  }
  if (dirty) {
    history.replaceState(null, "", u.pathname + (u.search ? u.search : "") + u.hash);
  }
  deviceAuthState.busy = false;
  deviceAuthState.done = false;
  deviceAuthState.result = "";
}

function finishDeviceAuth(message, kind = "ok") {
  clearDeviceAuthTimer();
  deviceAuthState.result = message;
  deviceAuthState.resultKind = kind === "error" ? "error" : "ok";
  deviceAuthState.busy = false;
  deviceAuthState.done = true;
  if (kind === "ok") {
    setTimeout(async () => {
      hideDeviceAuth();
      await setViewModeAfterDeviceAuth();
    }, 1500);
  }
}

async function verifyDevice(code) {
  try {
    const data = await api("/api/auth/device/verify", {
      method: "POST",
      body: JSON.stringify({ user_code: code }),
    });
    if (data.status === "approved") {
      finishDeviceAuth(t("dev-auth.authorized"), "ok");
    } else if (data.status === "expired") {
      finishDeviceAuth(t("dev-auth.expired"), "error");
    } else {
      finishDeviceAuth(t("dev-auth.unexpected", { status: data.status }), "error");
    }
  } catch (e) {
    finishDeviceAuth(e.message || t("dev-auth.failed"), "error");
  }
}

export function approveDeviceAuth() {
  if (deviceAuthState.busy || deviceAuthState.done) return;
  const code = (deviceAuthState.code || "").trim();
  if (!code || code === "—") return;
  deviceAuthState.busy = true;
  verifyDevice(code);
}

export async function denyDeviceAuth() {
  hideDeviceAuth();
  await setViewModeAfterDeviceAuth();
}
