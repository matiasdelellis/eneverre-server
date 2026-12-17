import { setWallFilter, getState, on } from "../state.js";
import { fetchCameras, apiFetch } from "../api.js";
import { isMobileViewport, closeSidebarDrawer } from "./sidebar-chrome.js";
import { getCachedThumb, setCachedThumb, deleteCachedThumb } from "../util/thumb-cache.js";
import { setCamStatus } from "../ui/cam-status.js";
import { camStatuses } from "../ui/cam-status.svelte.js";
import { sidebarState, groupCameras } from "./sidebar.svelte.js";

// The sidebar itself is Sidebar.svelte. This module owns the data/thumbnail
// controller and the tiny click API the component calls; all rendering is
// reactive from sidebarState.

const SIDEBAR_THUMB_REFRESH_MS = 10 * 60 * 1000;
const THUMB_PERSIST_MS = 2 * 60 * 1000; // throttle localStorage writes for live frames
let sidebarThumbTimer = null;
let sidebarThumbCams = [];
const lastPersist = new Map(); // camId -> last localStorage write (live thumbs)

function maybeCloseDrawer() {
  // Only auto-close the camera list on mobile, where it overlays the wall. On
  // desktop the user controls the collapse state explicitly via the sidebar
  // toggle button and clicking a thumb shouldn't override that.
  if (isMobileViewport()) closeSidebarDrawer();
}

function isWallLike() {
  const v = getState().viewMode;
  return v === "live" || v === "playback";
}

// publishLiveThumb is called by the wall while a camera plays live: it stores
// the freshly grabbed frame as that camera's thumbnail (in-memory always,
// localStorage throttled) and updates the reactive sidebar view model. This is
// how non-Thingino cameras get a current thumbnail — from the video the wall is
// already decoding, with no extra stream or server round-trip.
export function publishLiveThumb(camId, dataUrl) {
  if (!dataUrl) return;
  const now = Date.now();
  const persist = now - (lastPersist.get(camId) || 0) > THUMB_PERSIST_MS;
  if (persist) lastPersist.set(camId, now);
  setCachedThumb(camId, dataUrl, { persist, at: now });

  const cam = sidebarState.cams.find((c) => c.id === camId);
  // A camera in privacy or disabled publishes no live frames (the wall shows
  // the placeholder, not video), but guard anyway so a late frame can't
  // repaint over the lock/badge.
  if (!cam || cam.privacy || cam.disabled) return;
  cam.thumb = dataUrl;
  cam.loading = false;
}

// Called by the PTZ panel when privacy is toggled, so the sidebar tile flips
// to/from the lock in step with the wall. Keeps the cached view model's privacy
// flag in sync so the refresh timer keeps honouring it.
export function setSidebarPrivacy(camId, on) {
  const cam = sidebarState.cams.find((c) => c.id === camId);
  if (!cam) return;
  cam.privacy = on;
  if (on) {
    cam.loading = false;
  } else {
    // Privacy lifted: the last frame is stale, so re-pull a current thumbnail.
    loadViewerThumb(camId, { force: true });
  }
}

export function updateSidebarActive() {
  const { viewMode, wallFilter } = getState();
  sidebarState.activeFilter = (viewMode === "live" || viewMode === "playback")
    ? { ...wallFilter }
    : { type: "none" };
}

export async function loadSidebar() {
  if (sidebarState.loaded) return;
  sidebarState.loading = true;
  sidebarState.error = "";

  let cams;
  try {
    cams = await fetchCameras();
  } catch (e) {
    sidebarState.loading = false;
    sidebarState.error = e.message || String(e);
    stopSidebarThumbRefresh();
    return;
  }

  sidebarState.cams = cams.map((cam) => ({
    ...cam,
    privacy: cam.privacy === true,
    disabled: cam.enabled === false,
    loading: !(cam.privacy === true || cam.enabled === false),
    thumb: "",
  }));
  // The old DOM tile started with a "connecting" (or "disabled") dot and was
  // updated by setCamStatus later. Seed the reactive store the same way.
  for (const cam of sidebarState.cams) {
    camStatuses[cam.id] = cam.disabled ? "disabled" : "connecting";
  }
  sidebarState.loaded = true;
  sidebarState.loading = false;
  updateSidebarActive();

  if (!sidebarState.cams.length) {
    stopSidebarThumbRefresh();
    return;
  }
  startSidebarThumbRefresh(sidebarState.cams);
}

// Invalidate the "already populated" flag so the next loadSidebar() refetches.
// Used after camera create/delete and on language switch.
export function invalidateSidebar() {
  sidebarState.loaded = false;
}

export function resetSidebar() {
  stopSidebarThumbRefresh();
  sidebarState.loaded = false;
  sidebarState.loading = false;
  sidebarState.error = "";
  sidebarState.cams = [];
  sidebarState.activeFilter = { type: "none" };
  sidebarState.query = "";
  for (const id of Object.keys(camStatuses)) delete camStatuses[id];
}

export function stopSidebarThumbRefresh() {
  if (sidebarThumbTimer !== null) {
    clearInterval(sidebarThumbTimer);
    sidebarThumbTimer = null;
  }
  sidebarThumbCams = [];
  lastPersist.clear();
  // The shared thumb cache is deliberately NOT cleared here: this runs on
  // every sidebar rebuild (loadSidebar → start → stop), and the wall reads the
  // same cache. Full wipe is logout's job (app-shell → clearThumbCache).
}

export function initSidebar() {
  // Keep the active highlight in sync with the wall filter. The component
  // reads sidebarState.activeFilter.
  on("wallFilter", updateSidebarActive);
  // Language switch: captions/titles are reactive now, but the existing
  // behavior also rebuilds the thumbnail list (the wall's "lang" listener
  // calls loadWall → loadSidebar). Drop the loaded flag to preserve that.
  on("lang", () => {
    sidebarState.loaded = false;
  });
}

// Click API used by Sidebar.svelte. One-way camera zoom matches the wall tiles:
// re-clicking the selected camera does nothing; Escape walks back out.
export function activateSidebarCamera(camId) {
  if (!isWallLike()) return;
  const { wallFilter } = getState();
  if (!(wallFilter.type === "cam" && wallFilter.value === camId)) {
    setWallFilter({ type: "cam", value: camId });
  }
  maybeCloseDrawer();
}

export function activateSidebarLocation(locName) {
  if (!isWallLike()) return;
  const { wallFilter } = getState();
  if (wallFilter.type === "loc" && wallFilter.value === locName) {
    setWallFilter({ type: "all" });
  } else {
    setWallFilter({ type: "loc", value: locName });
  }
  maybeCloseDrawer();
}

// Compatibility helper for callers that still want the old shape; the Svelte
// component uses groupCameras() directly.
export function groupByLocation(cams) {
  const groups = groupCameras(cams, sidebarState.order);
  return {
    keys: groups.map((g) => g.loc),
    byLoc: new Map(groups.map((g) => [g.loc, g.cams])),
  };
}

async function loadViewerThumb(camId, { force = false } = {}) {
  const cam = sidebarState.cams.find((c) => c.id === camId);
  if (!cam) return;

  // In privacy there is nothing current to show — the engine has stopped
  // recording and streaming. Show the lock and skip pulling any thumbnail.
  if (cam.privacy === true) {
    cam.loading = false;
    return;
  }

  // A disabled camera is never reached by the server: no thumbnail to pull,
  // no live frame to publish. Show the disabled badge over the stored poster.
  if (cam.disabled === true) {
    setCamStatus(cam.id, "disabled");
    cam.loading = false;
    return;
  }

  let dataUrl = null;
  if (!force) {
    dataUrl = getCachedThumb(cam.id);
  } else {
    deleteCachedThumb(cam.id);
  }

  if (!dataUrl && cam.capabilities && cam.capabilities.thumbnail) {
    try {
      dataUrl = await fetchThumbnailDataUrl(cam.id);
    } catch (e) {
      console.warn(`Thumbnail endpoint failed for ${cam.id}:`, e);
    }
  }

  // Privacy/disabled may have changed while the request was in flight.
  if (cam.privacy === true || cam.disabled === true) {
    cam.loading = false;
    return;
  }
  if (dataUrl) {
    cam.thumb = dataUrl;
    // Cache what we fetched (the cache hit above needs no write).
    if (force || !getCachedThumb(cam.id)) {
      setCachedThumb(cam.id, dataUrl, { at: Date.now() });
    }
  }
  // No server-side thumbnail: leave the camera-banner poster in place. If the
  // camera is on the wall, publishLiveThumb() will replace it with a live frame.
  cam.loading = false;
}

// fetchThumbnailDataUrl pulls a fresh JPEG from the Thingino-backed thumbnail
// endpoint and returns it as a data URL (so the result is storable in
// localStorage the same way HLS captures are). Cache-busts the request and
// disables HTTP cache so refreshes always get a current frame.
async function fetchThumbnailDataUrl(camId) {
  const r = await apiFetch(`/api/camera/${encodeURIComponent(camId)}/thumbnail?_=${Date.now()}`, {
    cache: "no-store",
  });
  if (!r.ok) return null;
  const blob = await r.blob();
  return new Promise((resolve, reject) => {
    const fr = new FileReader();
    fr.onload = () => resolve(fr.result);
    fr.onerror = () => reject(fr.error);
    fr.readAsDataURL(blob);
  });
}

function startSidebarThumbRefresh(cams) {
  stopSidebarThumbRefresh();
  sidebarThumbCams = cams.slice();
  // Initial pass loads cached/posters for every camera (and fetches server
  // thumbnails where available); the timer only re-pulls server thumbnails.
  refreshSidebarThumbs(false);
  sidebarThumbTimer = setInterval(() => refreshSidebarThumbs(true), SIDEBAR_THUMB_REFRESH_MS);
}

function refreshSidebarThumbs(force) {
  for (const cam of sidebarThumbCams) {
    // Live cameras refresh themselves via publishLiveThumb from the wall while
    // playing; force-reloading them here would wipe the live frame back to the
    // poster. Only re-pull server-side (Thingino) thumbnails on the timer.
    if (force && !(cam.capabilities && cam.capabilities.thumbnail)) continue;
    // Parallel, like the old per-tile render. loadViewerThumb() catches its
    // own fetch errors, so no unhandled rejections here.
    loadViewerThumb(cam.id, { force });
  }
}
