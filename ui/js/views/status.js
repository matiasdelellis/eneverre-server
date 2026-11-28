// Server-status overlay (admin-only) plus the low-disk banner poller. Both
// read GET /api/status: StatusBody.svelte renders the snapshot, DiskAlert.svelte
// renders the banner, and this controller owns the fetch/poll lifecycle.

import { loadJson, USER_KEY } from "../util/storage.js";
import { fetchStatus } from "../api.js";
import { moveGlobalControlsTo, closeOverlayViews, backLabel } from "./app-shell.js";
import { closeUserMenu } from "../ui/user-menu.js";
import { setOverlay } from "../state.js";
import { t } from "../i18n.js";
import { statusState, diskAlertState } from "./status.svelte.js";

const REFRESH_MS = 10_000; // status view auto-refresh cadence while open
const POLL_MS = 30_000;    // banner poll cadence (matches the server monitor)

let viewTimer = null; // auto-refresh interval while the overlay is open
let pollTimer = null; // background banner poll interval

function isAdmin() {
  return !!loadJson(USER_KEY)?.is_admin;
}

// applyDiskAlert updates the persistent banner's store from a /api/status
// storage block. Shown only when the monitor flagged the volume low; hidden
// otherwise (recording off, monitor disabled, or recovered).
function applyDiskAlert(storage) {
  const low = !!(storage && storage.low_space);
  diskAlertState.low = low;
  diskAlertState.freeBytes = low ? (storage.free_bytes || 0) : 0;
}

async function pollDiskOnce() {
  if (!isAdmin()) return;
  try {
    const data = await fetchStatus();
    applyDiskAlert(data.storage);
  } catch {
    // Transient failure (or a 403 after a role change): leave the banner as
    // is and try again on the next tick. Never surface an error for a
    // background poll.
  }
}

export function startDiskAlertPolling() {
  if (!isAdmin()) return;
  if (pollTimer) return; // already running
  pollDiskOnce();
  pollTimer = setInterval(pollDiskOnce, POLL_MS);
}

export function stopDiskAlertPolling() {
  if (pollTimer) {
    clearInterval(pollTimer);
    pollTimer = null;
  }
  diskAlertState.low = false;
  diskAlertState.freeBytes = 0;
}

// ---- Status overlay ------------------------------------------------------

async function load() {
  statusState.error = "";
  try {
    const data = await fetchStatus();
    statusState.data = data;
    applyDiskAlert(data.storage); // keep the banner consistent with what's shown
  } catch (e) {
    statusState.error = e.message || t("status.load_failed");
  }
}

export function enterStatusView() {
  if (!isAdmin()) {
    // A non-admin followed a ?view=status link (shared, or bookmarked before
    // the role changed). There is no panel to open, so clear the overlay
    // rather than leaving the app parked on a view that never appears — that
    // also normalizes the URL and reveals the main view.
    setOverlay(null);
    return;
  }
  closeOverlayViews(); // never stack on top of Users/Cameras
  document.getElementById("app").hidden = true;
  const v = document.getElementById("status-view");
  v.hidden = false;
  const backEl = v.querySelector("#status-back .back-label");
  if (backEl) backEl.textContent = backLabel();
  moveGlobalControlsTo(v.querySelector("header.topbar"));
  load();
  // Auto-refresh while the panel is open so an operator watching a purge sees
  // free space climb without clicking Refresh.
  if (viewTimer) clearInterval(viewTimer);
  viewTimer = setInterval(load, REFRESH_MS);
}

export function exitStatusView() {
  const v = document.getElementById("status-view");
  if (v) v.hidden = true;
  moveGlobalControlsTo(document.querySelector("#app .app-main header.topbar"));
  document.getElementById("app").hidden = false;
  if (viewTimer) {
    clearInterval(viewTimer);
    viewTimer = null;
  }
}

export function initStatus() {
  document.getElementById("status-btn")?.addEventListener("click", () => {
    closeUserMenu();
    setOverlay("status");
  });
  document.getElementById("status-back")?.addEventListener("click", () => setOverlay(null));
  document.getElementById("status-refresh")?.addEventListener("click", () => load());
  // The disk-alert button is now rendered by DiskAlert.svelte.
  // Language switches repaint the Svelte labels/data without a refetch.
}
