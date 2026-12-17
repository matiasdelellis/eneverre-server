import { getState, setLastPtzCam, on } from "../state.js";
import { api, fetchCameras, invalidateCameras } from "../api.js";
import { alertModal } from "../ui/dialog.js";
import { registerModalEsc } from "../util/modal-esc.js";
import { t } from "../i18n.js";
import { can } from "../util/role.js";
import { ptzState } from "./ptz.svelte.js";

// Per-click pan/tilt step, in degrees. The old STEP=50 was firmware-native
// steps (which translated to ~8° pan / ~5° tilt on the default gimbal); the
// new value is the same physical move expressed in the public unit. 10° is
// big enough to feel responsive, small enough to land on a target without
// over-shooting. The server clamps the resulting relative move to the
// camera's full range, so a single tap can never command more than a half
// revolution in either axis.
const STEP_DEG = 10;

// videoClickToPanTilt maps a point in viewport coordinates (a double-click on
// a live video tile) to the relative pan/tilt in degrees that would bring
// that point to the center of the frame. Uses the camera's lens FOV
// (cam.ptz.fov_h/fov_v — the same public metadata the server exposes so a
// client never needs the firmware's steps/calibration) and accounts for the
// video element's `object-fit: contain` letterboxing so the mapping is exact
// regardless of the tile's aspect ratio. Returns null when the camera has no
// PTZ FOV metadata, the video has no known dimensions yet, or the point
// landed in a letterbox bar rather than the actual frame.
export function videoClickToPanTilt(video, cam, clientX, clientY) {
  const fov = cam?.ptz;
  if (!fov || !(fov.fov_h > 0) || !(fov.fov_v > 0)) return null;
  const vw = video.videoWidth, vh = video.videoHeight;
  const rect = video.getBoundingClientRect();
  if (!vw || !vh || !rect.width || !rect.height) return null;
  const scale = Math.min(rect.width / vw, rect.height / vh);
  const dispW = vw * scale, dispH = vh * scale;
  const offX = (rect.width - dispW) / 2, offY = (rect.height - dispH) / 2;
  const px = clientX - rect.left - offX;
  const py = clientY - rect.top - offY;
  if (px < 0 || py < 0 || px > dispW || py > dispH) return null;
  const round2 = (n) => Math.round(n * 100) / 100;
  return {
    pan: round2(((px - dispW / 2) / (dispW / 2)) * (fov.fov_h / 2)),
    tilt: round2(((py - dispH / 2) / (dispH / 2)) * (fov.fov_v / 2)),
  };
}

// centerOnVideoPoint issues the relative move computed by
// videoClickToPanTilt (a no-op when that returns null). The server clamps
// the result to the camera's mechanical range, same as every other PTZ move.
export async function centerOnVideoPoint(cam, video, clientX, clientY) {
  const delta = videoClickToPanTilt(video, cam, clientX, clientY);
  if (!delta) return;
  await api(`/api/camera/${encodeURIComponent(cam.id)}/ptz/move?pan=${delta.pan}&tilt=${delta.tilt}`, { method: "POST" });
}

// The modal, its pad and the header drag/position persistence are
// PtzOverlay.svelte / PtzPanel.svelte; this module owns the open state and the
// topbar actions.
export function showPtzModal(cam) {
  ptzState.cam = cam;
  ptzState.open = true;
  setPtzFab(false);
}

export function hidePtzModal() {
  ptzState.open = false;
  setPtzFab(ptzFabVisible());
}

export function openPtzFromFab() {
  const { lastPtzCam } = getState();
  if (lastPtzCam?.capabilities?.ptz === true) showPtzModal(lastPtzCam);
}

function ptzFabVisible() {
  const { viewMode, wallFilter, lastPtzCam } = getState();
  if (viewMode !== "live" || wallFilter.type !== "cam") return false;
  if (ptzState.open) return false;
  // Privacy and push-to-talk now live in the topbar (syncPrivacyButton /
  // syncTalk), so the PTZ modal — and thus this FAB — is driven by the
  // PTZ capability alone.
  return lastPtzCam?.capabilities?.ptz === true;
}

function setPtzFab(visible) {
  ptzState.fabVisible = !!(visible && can("ptz"));
}

function syncPtzFab() {
  setPtzFab(ptzFabVisible());
}

export async function updatePtzModal() {
  const { viewMode, wallFilter } = getState();
  if (viewMode !== "live" || wallFilter.type !== "cam") {
    setLastPtzCam(null);
    hidePtzModal();
    syncPtzFab();
    syncPrivacyButton();
    return;
  }
  let cams;
  try {
    cams = await fetchCameras();
  } catch {
    setLastPtzCam(null);
    hidePtzModal();
    syncPtzFab();
    syncPrivacyButton();
    return;
  }
  const cam = cams.find((c) => c.id === wallFilter.value) || null;
  setLastPtzCam(cam);
  syncPrivacyButton();
  if (!cam || !cam.capabilities || !cam.capabilities.ptz) {
    hidePtzModal();
    syncPtzFab();
    return;
  }
  // Selecting a PTZ camera no longer pops the modal open; it only refreshes an
  // already-open one (so it doesn't show a stale camera). Opening is an
  // explicit FAB click.
  if (ptzState.open) showPtzModal(cam);
  syncPtzFab();
}

// --- Privacy control (topbar) ---
// Privacy is per-camera but lives in the topbar: it shows only for the
// single selected camera in live view when that camera advertises the
// capability, and reflects/toggles its current state.
// The topbar button lives in Shell.svelte and renders from ptzState; the
// icon it shows is the ACTION (crossed camera to enable, camera to restore).
function syncPrivacyButton() {
  const { viewMode, wallFilter, lastPtzCam } = getState();
  const cam = lastPtzCam;
  const show = can("privacy")
    && viewMode === "live"
    && wallFilter.type === "cam"
    && cam?.capabilities?.privacy === true;
  ptzState.privacyVisible = show;
  ptzState.privacyOn = show ? cam.privacy === true : false;
}

export function onPrivacyClick() {
  const { lastPtzCam } = getState();
  if (lastPtzCam?.capabilities?.privacy === true) togglePrivacy(lastPtzCam);
}

async function togglePrivacy(cam) {
  const next = !(cam.privacy === true);
  try {
    await api(`/api/camera/${encodeURIComponent(cam.id)}/privacy?enable=${next}`, { method: "POST" });
  } catch (e) {
    alertModal(t("privacy.failed", { msg: e.message }), { title: t("privacy.title") });
    return;
  }
  // Privacy pauses/resumes the media pipeline: invalidate the cached camera
  // list (its live URLs change), flip the topbar button and the sidebar
  // thumbnail, and re-render the live wall so the tile flips to/from the
  // privacy placeholder immediately.
  cam.privacy = next;
  invalidateCameras();
  syncPrivacyButton();
  import("./sidebar.js")
    .then(({ setSidebarPrivacy }) => setSidebarPrivacy(cam.id, next))
    .catch(() => {});
  const { viewMode } = getState();
  if (viewMode === "live") {
    import("./wall.js").then(({ loadWall }) => loadWall("live")).catch(() => {});
  }
}

function initPtzKeyboard() {
  // Key-repeat coalescing: holding an arrow fires the OS key-repeat rate
  // (~15-30/s), which used to mean one POST per repeat — a storm of requests
  // to the camera firmware and the access log. Deltas accumulate here and a
  // trailing flush sends ONE move with the total every PTZ_FLUSH_MS, so
  // scrubbing by holding still works but at a sane request rate.
  const PTZ_FLUSH_MS = 150;
  let pendingPan = 0;
  let pendingTilt = 0;
  let pendingCamId = null;
  let flushTimer = null;

  const flushMove = async () => {
    flushTimer = null;
    const camId = pendingCamId;
    const pan = pendingPan;
    const tilt = pendingTilt;
    pendingPan = 0;
    pendingTilt = 0;
    pendingCamId = null;
    if (!camId || (!pan && !tilt)) return;
    try {
      await api(`/api/camera/${encodeURIComponent(camId)}/ptz/move?pan=${pan}&tilt=${tilt}`, { method: "POST" });
    } catch (err) {
      alertModal(t("ptz.error", { msg: err.message }), { title: t("ptz.error_title") });
    }
  };

  document.addEventListener("keydown", async (e) => {
    const { viewMode, wallFilter, lastPtzCam } = getState();
    const tgt = e.target;
    if (tgt && (tgt.tagName === "INPUT" || tgt.tagName === "TEXTAREA" || tgt.tagName === "SELECT" || tgt.isContentEditable)) return;

    // Playback mode: + / - zoom timeline. preventDefault synchronously (before
    // the dynamic import resolves) so the key never triggers a browser default.
    if (viewMode === "playback") {
      if (e.key !== "+" && e.key !== "-") return;
      e.preventDefault();
      const { getTimeline } = await import("./playback.js");
      const tl = getTimeline();
      if (!tl) return;
      if (e.key === "+") tl.increaseInterval();
      else tl.decreaseInterval();
      return;
    }

    // Live mode + single cam + PTZ capable: arrow keys move PTZ. Same public
    // unit (degrees) as the dpad, same per-press step. Holding the key fires
    // native key repeat on the browser side, coalesced into one POST per
    // PTZ_FLUSH_MS above — the server's range clamp still bounds the
    // cumulative travel to a half revolution per direction.
    if (viewMode === "live" && wallFilter.type === "cam" && lastPtzCam?.capabilities?.ptz) {
      const map = {
        ArrowUp:    { pan: 0,  tilt: -STEP_DEG },
        ArrowDown:  { pan: 0,  tilt: STEP_DEG },
        ArrowLeft:  { pan: -STEP_DEG, tilt: 0 },
        ArrowRight: { pan: STEP_DEG,  tilt: 0 },
      };
      const dir = map[e.key];
      if (dir) {
        e.preventDefault();
        // A different camera selection between repeats: flush the old
        // camera's delta first so it isn't applied to the new one.
        if (pendingCamId && pendingCamId !== lastPtzCam.id) await flushMove();
        pendingCamId = lastPtzCam.id;
        pendingPan += dir.pan;
        pendingTilt += dir.tilt;
        if (!flushTimer) flushTimer = setTimeout(flushMove, PTZ_FLUSH_MS);
      }
    }
  });
}

export function initPtz() {
  registerModalEsc("#ptz-modal", hidePtzModal);
  initPtzKeyboard();
  // Re-render the PTZ panel when the wall filter changes (e.g. clicking
  // a different cam in the sidebar) or after the wall re-renders its tiles.
  on("wallFilter", () => updatePtzModal());
  on("wallRendered", () => updatePtzModal());
}
