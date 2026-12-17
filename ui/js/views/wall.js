import { $, $$ } from "../util/dom.js";
import { tick } from "svelte";
import { getState, setWallFilter, on, emit } from "../state.js";
import { fetchCameras, token, apiFetch } from "../api.js";
import { getCachedThumb } from "../util/thumb-cache.js";
import { loadSidebar, updateSidebarActive, publishLiveThumb } from "./sidebar.js";
import { attachMse, captureVideoFrame } from "./mse.js";
import { hidePtzModal, centerOnVideoPoint } from "./ptz.js";
import { toast } from "../ui/toast.js";
import { t } from "../i18n.js";
import { setCamStatus } from "../ui/cam-status.js";
import { loadJson, USER_KEY } from "../util/storage.js";
import {
  wallState,
  tileUi,
  ensureTileUi,
  clearTileOverlay,
  clearAllTileRetries,
  setTileOverlay,
  setTileRetry,
} from "./wall.svelte.js";

// Longest clip the save button will request. Guards against a forgotten
// "recording" marker producing a multi-hour download.
const MAX_CLIP_SECONDS = 5 * 60;

// Mute every wall tile except `keepId`, so the wall never has more than one
// camera playing audio at once. WallTile.svelte renders the button glyph from
// the reactive tileUi store; this only updates state and the live <video>.
function muteAllTiles(keepId) {
  for (const t of $$("#wall .wall-tile")) {
    const id = t.dataset.id;
    if (!id || id === keepId) continue;
    const ui = ensureTileUi(id);
    ui.muted = true;
    const video = t.querySelector("video");
    if (video && !video.muted) video.muted = true;
  }
}

// The tile's audio choice lives in the reactive tileUi store (keyed by camera
// id), not on its <video>: switching to playback, seeking, a gap or a retry
// replace the element, and every new one reads tileMuted() so the camera the
// user is listening to keeps its sound.
export function tileMuted(tile) {
  return ensureTileUi(tile?.dataset?.id).muted;
}

// restoreTileAudio re-applies the remembered audio camera to a freshly
// rendered tile (the wall is rebuilt on every filter/mode change).
function restoreTileAudio(tile, cam) {
  const muted = ensureTileUi(cam.id).muted;
  const v = tile.querySelector("video");
  if (v) v.muted = muted;
}

// mm:ss for the live clip counter.
function fmtElapsed(sec) {
  const m = Math.floor(sec / 60);
  const s = Math.floor(sec % 60);
  return `${m}:${String(s).padStart(2, "0")}`;
}

// camId -> wall live instance (the MSE handle from attachMse, wrapped so its
// .destroy() also stops the thumbnail grabber). destroyWall() calls .destroy()
// on every entry.
const wallInstances = new Map();

// Generation counter for loadWall. Every call bumps it and captures its own
// value; after each await the call bails if a newer loadWall has started. The
// playback path already had its own guard (pbLoadGen via claimPlaybackLoad),
// but the live path did not: two overlapping calls (fast sidebar clicks, or a
// Live/Playback toggle firing while a previous load is mid-await) both reset
// the render state and appended tiles, duplicating the grid and leaving MSE
// instances streaming for cameras no longer shown.
let wallLoadGen = 0;

// While a tile plays live, grab a frame every THUMB_GRAB_MS and push it to the
// sidebar thumbnail — reusing the video the browser is already decoding rather
// than opening a second stream.
const THUMB_GRAB_MS = 15000;

// withThumbGrab wraps a live handle so the periodic thumbnail grabber shares its
// lifecycle: the interval is cleared when the tile is torn down or replaced.
function withThumbGrab(cam, video, handle) {
  const grab = () => {
    if (video.paused) return; // paused/off-screen: keep the last pushed frame
    publishLiveThumb(cam.id, captureVideoFrame(video, { maxWidth: 480 }));
  };
  // Stagger both the first grab and the steady 15s cadence with a per-tile
  // random phase, so a wall of N tiles doesn't run N synchronous canvas
  // toDataURL encodes in the same tick (visible jank). Each tile grabs on its
  // own offset instead.
  const jitter = 2000 + Math.random() * THUMB_GRAB_MS;
  let iv = null;
  const kick = setTimeout(() => { grab(); iv = setInterval(grab, THUMB_GRAB_MS); }, jitter);
  return {
    destroy() {
      clearTimeout(kick);
      if (iv) clearInterval(iv);
      try { handle.destroy(); } catch {}
    },
    stopLoad() { try { handle.stopLoad?.(); } catch {} },
    pause() { try { handle.pause?.(); } catch {} },
    resume() { try { handle.resume?.(); } catch {} },
  };
}

function isWallLike() {
  const v = getState().viewMode;
  return v === "live" || v === "playback";
}

function filterWallCams(cams, filter) {
  if (filter.type === "cam") return cams.filter((c) => c.id === filter.value);
  if (filter.type === "loc") return cams.filter((c) => (c.location || "") === filter.value);
  return cams;
}

export function gridLayout(count) {
  const wall = document.getElementById("wall");
  const W = wall ? wall.clientWidth : window.innerWidth;
  const H = wall ? wall.clientHeight : window.innerHeight;
  if (W <= 0 || H <= 0) return { cols: 1, tilePct: 100 };
  let best = { cols: 1, rows: count, tileW: 0 };
  for (let rows = 1; rows <= count; rows++) {
    const cols = Math.ceil(count / rows);
    const maxByCols = W / cols;
    const maxByRows = (H / rows) * 16 / 9;
    const tileW = Math.min(maxByCols, maxByRows);
    if (tileW > best.tileW) best = { cols, rows, tileW };
  }
  return { cols: best.cols, tilePct: (best.tileW / W) * 100 };
}

function snapshotTile(video, cam) {
  if (!video || !video.videoWidth || !video.videoHeight) {
    toast(t("mse.snapshot_unavailable"), { type: "error" });
    return;
  }
  const canvas = document.createElement("canvas");
  canvas.width = video.videoWidth;
  canvas.height = video.videoHeight;
  const ctx = canvas.getContext("2d");
  ctx.drawImage(video, 0, 0, canvas.width, canvas.height);
  const url = canvas.toDataURL("image/jpeg", 0.92);
  const a = document.createElement("a");
  const d = new Date();
  const pad = (n) => String(n).padStart(2, "0");
  const stamp = `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}_${pad(d.getHours())}${pad(d.getMinutes())}${pad(d.getSeconds())}`;
  a.href = url;
  a.download = `eneverre_${cam.id}_${stamp}.jpg`;
  document.body.appendChild(a);
  a.click();
  a.remove();
  toast(t("mse.snapshot_saved"), { type: "success" });
}

async function tryLoadThumbnail(tile, camId) {
  if (!camId) return;
  try {
    if (!token()) return;
    // Reuse the sidebar's shared cache when fresh (<10 min): a wall re-render
    // (filter click, mode switch) used to re-fetch a JPEG per thumbnail-capable
    // camera even though the sidebar already had it. Data URLs go straight on
    // the poster — nothing to revoke (only network blobs use _posterBlob).
    const THUMB_MAX_AGE_MS = 10 * 60 * 1000;
    const cached = getCachedThumb(camId, THUMB_MAX_AGE_MS);
    if (cached) {
      tile.dataset.poster = cached;
      const cachedVideo = tile.querySelector("video");
      if (cachedVideo) cachedVideo.poster = cached;
      return;
    }
    const resp = await apiFetch(`/api/camera/${encodeURIComponent(camId)}/thumbnail`);
    if (!resp.ok) return;
    const blob = await resp.blob();
    const url = URL.createObjectURL(blob);
    if (tile._posterBlob) URL.revokeObjectURL(tile._posterBlob);
    tile._posterBlob = url;
    tile.dataset.poster = url;
    const video = tile.querySelector("video");
    if (video) video.poster = url;
  } catch {}
}

// selectCamFromTile zooms the wall to a single camera. One-way by design:
// clicking the already-selected tile does nothing. A click used to step back
// out, but its destination was whatever filter happened to precede the zoom (all
// cameras, or some location) — the same gesture landing somewhere different
// depending on history, which read as arbitrary. Escape is the only way out, and
// it always goes to the camera's own location (see the keydown handler below).
function tileOf(camId) {
  return $(`#wall .wall-tile[data-id="${CSS.escape(camId)}"]`);
}

function selectCamFromTile(camId) {
  const { wallFilter } = getState();
  if (wallFilter.type === "cam" && wallFilter.value === camId) return;
  setWallFilter({ type: "cam", value: camId });
}

// tileAction handles one of the tile's overlay buttons. WallTile.svelte calls
// it directly from the button's click handler, so the buttons' glyphs, titles
// and disabled state render from reactive state instead of innerHTML writes.
export async function tileAction(cam, tile, act) {
  if (!tile) return;
  if (act === "mute") {
    const ui = ensureTileUi(cam.id);
    const unmuting = ui.muted;
    // Only one camera plays audio at a time: mute every other tile before
    // unmuting this one.
    if (unmuting) muteAllTiles(cam.id);
    ui.muted = !unmuting;
    // The tile's current <video>, not the one it was built with: playback
    // replaces it.
    const cur = tile.querySelector("video");
    if (cur) cur.muted = !unmuting;
  } else if (act === "fs") {
    if (document.fullscreenElement === tile) document.exitFullscreen();
    else tile.requestFullscreen?.();
  } else if (act === "pip") {
    const video = tile.querySelector("video");
    if (!video || !document.pictureInPictureEnabled) return;
    try {
      if (document.pictureInPictureElement === video) await document.exitPictureInPicture();
      else await video.requestPictureInPicture();
    } catch (err) {
      toast(t("wall.pip_failed", { err: err.message || String(err) }), { type: "error" });
    }
  } else if (act === "snap") {
    snapshotTile(tile.querySelector("video"), cam);
  } else if (act === "clip") {
    const ui = ensureTileUi(cam.id);
    if (ui.clipState === "saving" || ui.clipState === "error") return;
    if (tile._clipStart) {
      // Second click: mark the end using the same clock as the start
      // (wall-clock in live, timeline position in playback) so the
      // duration is measured on a single time base.
      let endMsec;
      if (tile.dataset.mode === "live") {
        endMsec = Date.now();
      } else {
        const { getTimeline } = await import("./playback.js");
        const tl = getTimeline();
        endMsec = tl ? tl.getCurrent() : Date.now();
      }
      const startedAt = tile._clipStartAt;
      resetClipState(tile);
      let durationSec = (endMsec - startedAt) / 1000;
      if (!(durationSec > 0)) {
        // End is at or before the start (double-click, scrub back):
        // nothing to download, just reset the button.
        return;
      }
      if (durationSec > MAX_CLIP_SECONDS) {
        durationSec = MAX_CLIP_SECONDS;
        toast(t("wall.clip_capped", { minutes: MAX_CLIP_SECONDS / 60 }), { type: "info" });
      }
      ui.clipState = "saving";
      try {
        const { downloadClip } = await import("./playback.js");
        await downloadClip(cam.id, startedAt, durationSec);
      } catch (err) {
        console.warn("clip download failed", err);
        toast(t("wall.clip_failed", { err: err.message }), { type: "error" });
        ui.clipState = "error";
        clearTimeout(tile._clipResetTimer);
        tile._clipResetTimer = setTimeout(() => {
          if (ui.clipState === "error") ui.clipState = "idle";
        }, 2000);
        return;
      }
      ui.clipState = "idle";
      toast(t("wall.clip_saved", { elapsed: fmtElapsed(durationSec) }), { type: "success" });
    } else {
      // First click: mark start time
      const mode = tile.dataset.mode;
      let startMsec;
      if (mode === "live") {
        startMsec = Date.now();
      } else {
        const { getTimeline } = await import("./playback.js");
        const tl = getTimeline();
        startMsec = tl ? tl.getCurrent() : Date.now();
      }
      tile._clipStart = true;
      tile._clipStartAt = startMsec;
      clearTimeout(tile._clipResetTimer);
      ui.clipState = "recording";
      ui.clipElapsed = 0;
      // Live clips are wall-clock bound, so tick a visible counter.
      // Playback clips advance with the timeline, so leave the marker
      // static (the elapsed time isn't real seconds).
      if (mode === "live") {
        if (tile._clipTimer) clearInterval(tile._clipTimer);
        tile._clipTimer = setInterval(() => {
          const sec = (Date.now() - startMsec) / 1000;
          ui.clipElapsed = Math.min(sec, MAX_CLIP_SECONDS);
        }, 500);
      }
    }
  }
}

// WallTile.svelte renders the frame, dot and action buttons and calls
// tileAction() for button clicks; this attaches the remaining pointer/keyboard
// behavior to the tile body. Media elements live in the .wall-media slot and
// are managed by setTileMode/playback.js.
function attachTileBehavior(tile, cam) {
  const ac = new AbortController();
  const on = (type, handler, opts = {}) => tile.addEventListener(type, handler, { ...opts, signal: ac.signal });

  on("click", async (e) => {
    if (e.target.closest("button")) return;
    if (document.fullscreenElement === tile) {
      document.exitFullscreen();
      return;
    }
    if (!cam.capabilities?.ptz) {
      selectCamFromTile(cam.id);
      return;
    }
    // PTZ-capable tiles also handle dblclick (center-on-point, below).
    // Delay the zoom briefly so a following second click — the first half of a
    // double-click — can cancel it, letting the center move fire on its own.
    clearTimeout(tile._clickTimer);
    tile._clickTimer = setTimeout(() => selectCamFromTile(cam.id), 250);
  });

  on("dblclick", async (e) => {
    clearTimeout(tile._clickTimer);
    if (e.target.closest("button")) return;
    if (!cam.capabilities?.ptz || tile.dataset.mode !== "live") return;
    const video = tile.querySelector("video");
    if (!video) return;
    try {
      await centerOnVideoPoint(cam, video, e.clientX, e.clientY);
    } catch (err) {
      toast(t("ptz.error", { msg: err.message }), { type: "error" });
    }
  });

  on("keydown", (e) => {
    // Buttons inside the tile handle their own keys; a key on the tile body
    // zooms, mirroring a click outside the buttons. No 250ms delay needed:
    // keyboard has no double-click ambiguity. (PTZ centering stays a pointer
    // gesture; the PTZ panel and arrow keys cover keyboard users.)
    if (e.target !== tile) return;
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      selectCamFromTile(cam.id);
    }
  });

  return () => {
    ac.abort();
    clearTimeout(tile._clickTimer);
    if (tile._clipTimer) { clearInterval(tile._clipTimer); tile._clipTimer = null; }
    clearTimeout(tile._clipResetTimer);
  };
}

export function tileBehavior(tile, cam) {
  let cleanup = attachTileBehavior(tile, cam);
  return {
    // A reused keyed tile gets a fresh camera object after a wall reload;
    // reattach so capabilities/ids can't go stale.
    update(nextCam) {
      cleanup();
      cleanup = attachTileBehavior(tile, nextCam);
    },
    destroy() {
      cleanup();
    },
  };
}

function revokeTileBlob(tile) {
  if (tile && tile._blobUrl) {
    try { URL.revokeObjectURL(tile._blobUrl); } catch {}
    tile._blobUrl = null;
  }
  if (tile && tile._playbackReq) {
    tile._playbackReq.cancelled = true;
    tile._playbackReq = null;
  }
}

export function setTileMode(tile, cam, mode, _opts = {}) {
  const media = tile.querySelector(".wall-media") || tile;
  tile.dataset.mode = mode;
  const h = wallInstances.get(cam.id);
  if (h) { try { h.destroy(); } catch {} wallInstances.delete(cam.id); }
  revokeTileBlob(tile);
  revokeTilePoster(tile);
  resetClipState(tile);
  clearTileOverlay(cam.id);
  setTileRetry(cam.id, null);
  let video = media.querySelector("video");
  if (video) {
    video.removeAttribute("src");
    video.load();
  } else {
    video = document.createElement("video");
    video.autoplay = true; video.playsInline = true; video.muted = tileMuted(tile);
    video.poster = tile.dataset.poster || "/img/camera-banner.png";
    media.replaceChildren(video);
  }
  if (mode === "live") {
    if (cam.enabled === false) {
      // Camera is disabled: the engine never connects to it, so there is no
      // live feed (and no point hammering a dead endpoint). Show a placeholder.
      setCamStatus(cam.id, "disabled");
      setTileOverlay(cam.id, { kind: "placeholder", icon: "power", text: t("wall.disabled") });
    } else if (cam.privacy === true) {
      // Camera is in privacy: the engine has stopped recording and streaming,
      // so there is no live feed to attach. Show a placeholder instead of
      // hammering a dead MSE endpoint.
      setCamStatus(cam.id, "offline");
      setTileOverlay(cam.id, { kind: "placeholder", icon: "camera-off", text: t("wall.privacy") });
    } else if (cam.live_mse) {
      const m = attachMse(cam, video);
      if (m) wallInstances.set(cam.id, withThumbGrab(cam, video, m));
      else setCamStatus(cam.id, "offline");
    } else {
      setCamStatus(cam.id, "offline");
      setTileOverlay(cam.id, { kind: "placeholder", icon: "signal-off", text: t("no_live_stream") });
    }
  }
}

// Stops any running live clip counter and resets the reactive clip button to
// its idle look. An in-flight "saving" state is left for tileAction to clear
// when the download resolves (its loader keeps showing through a re-render).
function resetClipState(tile) {
  if (tile._clipTimer) { clearInterval(tile._clipTimer); tile._clipTimer = null; }
  clearTimeout(tile._clipResetTimer);
  tile._clipStart = null;
  const id = tile.dataset.id;
  if (id) {
    const ui = ensureTileUi(id);
    if (ui.clipState !== "saving") {
      ui.clipState = "idle";
      ui.clipElapsed = 0;
    }
  }
}

function revokeTilePoster(tile) {
  if (tile._posterBlob) { URL.revokeObjectURL(tile._posterBlob); tile._posterBlob = null; }
}

// stopTileLive closes a camera's live connection, if any. Playback calls it
// when it takes a tile over: the timeline puts the tiles live while its cursor
// sits at "now", and picking a time from there used to leave that connection
// running underneath the recording (reconnecting, and re-showing its
// "Loading…" overlay every ~1.5s on a camera that is down).
export function stopTileLive(camId) {
  const h = wallInstances.get(camId);
  if (!h) return;
  try { h.destroy(); } catch {}
  wallInstances.delete(camId);
}

export function destroyWall() {
  for (const [id, h] of wallInstances) {
    try { h.destroy(); } catch {}
    const tile = $(`#wall .wall-tile[data-id="${CSS.escape(id)}"]`);
    const v = tile && tile.querySelector("video");
    if (v) { v.pause(); v.removeAttribute("src"); v.srcObject = null; v.load(); }
    if (tile) { revokeTileBlob(tile); revokeTilePoster(tile); }
  }
  for (const tile of $$("#wall .wall-tile")) {
    revokeTileBlob(tile);
    revokeTilePoster(tile);
    resetClipState(tile);
    clearTimeout(tile._clickTimer);
      clearTileOverlay(tile.dataset.id);
    setTileRetry(tile.dataset.id, null);
  }
  wallInstances.clear();
}

// pauseLiveHandles / resumeLiveHandles act on the live stream handles only
// (MSE tiles, including the ones playback shows at the live edge), leaving
// any VOD <video> alone — playback's own suspend/resume owns those, and
// blindly play()ing them would undo a pause the user made.
function pauseLiveHandles() {
  for (const h of wallInstances.values()) {
    // pause() tears down the live connection (no more decoding AND no more
    // network); stopLoad() is the softer fallback for handles without it.
    if (h.pause) { try { h.pause(); } catch {} }
    else { try { h.stopLoad(); } catch {} }
  }
}

function resumeLiveHandles() {
  for (const h of wallInstances.values()) {
    if (h.resume) { try { h.resume(); } catch {} }
  }
}

export function pauseWall() {
  pauseLiveHandles();
  $$("#wall video").forEach((v) => v.pause());
}

export function resumeWall() {
  resumeLiveHandles();
  $$("#wall video").forEach((v) => v.play().catch(() => {}));
}

async function applyPlayback(filtered) {
  // claimPlaybackLoad bumps pbLoadGen first so the gen check below is
  // meaningful: a teardown-only bump (the previous design) invalidated
  // the caller itself because teardown ran between the capture and the
  // comparison, so applyPlayback always returned early after the first
  // call and the wall was never populated.
  const { claimPlaybackLoad, teardownPlaybackTimeline, buildPlaybackTimeline, setTilePlaybackLoading, showVodNoRecording, startVodPlayback, getLoadGen } = await import("./playback.js");
  const myLoadGen = claimPlaybackLoad();
  teardownPlaybackTimeline();
  const tl = await buildPlaybackTimeline(filtered);
  if (tl === null) return;
  if (myLoadGen !== getLoadGen()) return; // a newer loadWall superseded us
  const { initMsec, hasRecording } = tl;
  // The timeline canvas now has its real height, so the playback-bar
  // has settled and the content-area has shrunk to its final size.
  // Recompute the grid here so tiles fill the available space.
  const { cols, tilePct } = gridLayout(filtered.length);
  const wall = document.getElementById("wall");
  wall.style.setProperty("--cols", cols);
  wall.style.setProperty("--tile-w", `${tilePct}%`);
  for (const cam of filtered) ensureTileUi(cam.id);
  wallState.kind = "tiles";
  wallState.tiles = filtered;
  await tick();
  if (myLoadGen !== getLoadGen()) return;
  const camsWithData = [];
  for (const cam of filtered) {
    const tile = tileOf(cam.id);
    if (!tile) continue;
    restoreTileAudio(tile, cam);
    // Only cameras that actually expose a snapshot (Thingino key or snapshot_url)
    // have a working /thumbnail endpoint; others get their poster from the live
    // frame grabber, so skip the guaranteed-failing round-trip.
    if (cam.capabilities?.thumbnail) tryLoadThumbnail(tile, cam.id);
    // Playback owns every tile, even the ones with no recording at the initial
    // cursor: leaving those on live attached an MSE handle that later fought
    // the VOD <video> (its latency loop and error handler hijacked the HLS
    // element). A no-data tile gets the empty-archive overlay and is upgraded
    // to VOD by setTileGapState() if the cursor later reaches a recording.
    setTilePlaybackLoading(tile);
    if (hasRecording(cam)) {
      camsWithData.push(cam);
    } else {
      showVodNoRecording(tile);
    }
  }
  if (camsWithData.length) {
    if (myLoadGen !== getLoadGen()) return;
    startVodPlayback(camsWithData, initMsec);
  }
}

export async function loadWall(mode = "live") {
  const myGen = ++wallLoadGen;
  const wall = $("#wall");
  destroyWall();
  await loadSidebar();
  if (myGen !== wallLoadGen) return; // superseded by a newer loadWall
  wallState.kind = "loading";
  wallState.loadingText = t("loading");
  wallState.tiles = [];
  wallState.message = "";
  let cams;
  try {
    cams = await fetchCameras();
  } catch (e) {
    if (myGen !== wallLoadGen) return;
    wallState.kind = "error";
    wallState.message = t("wall.failed_load", { msg: e.message });
    updateSidebarActive();
    return;
  }
  if (myGen !== wallLoadGen) return;
  // Playback only makes sense when some camera advertises it. The server sets
  // capabilities.playback only when a camera actually has recordings on disk
  // (a per-camera `playback = false` can still hide it). Hide the whole
  // Live/Playback switch otherwise — a lone "Live" button toggles nothing —
  // and fall back to live if we were asked for playback with nothing to play.
  const anyPlayback = cams.some((c) => c.capabilities?.playback);
  $("#view-tabs-shell").hidden = !anyPlayback;
  if (mode === "playback" && !anyPlayback) {
    const { setViewMode } = await import("./app-shell.js");
    setViewMode("live"); // re-enters loadWall("live"); this invocation stops here
    return;
  }
  const filtered = filterWallCams(cams, getState().wallFilter);
  // With no cameras at all the camera list is dead weight, so collapse the
  // whole sidebar (and its mobile opener) and let the empty state own the
  // full width. Cleared again as soon as a camera exists.
  $("#app").classList.toggle("no-cameras", !cams.length);
  if (!cams.length) {
    wallState.kind = "empty";
    wallState.isAdmin = !!loadJson(USER_KEY)?.is_admin;
    wallState.tiles = [];
    updateSidebarActive();
    return;
  }
  if (!filtered.length) {
    const filter = getState().wallFilter;
    let msg;
    if (filter.type === "cam") msg = t("wall.camera_not_found");
    else if (filter.type === "loc") msg = t("wall.no_cameras_in", { loc: filter.value });
    else msg = t("wall.no_match");
    wallState.kind = "no-match";
    wallState.message = msg;
    wallState.tiles = [];
    updateSidebarActive();
    return;
  }
  const { cols, tilePct } = gridLayout(filtered.length);
  wall.style.setProperty("--cols", cols);
  wall.style.setProperty("--tile-w", `${tilePct}%`);
  if (mode === "playback") {
    wallState.kind = "playback-loading";
    wallState.loadingText = t("wall.loading_recordings");
    updateSidebarActive();
    await applyPlayback(filtered);
    updateSidebarActive();
  } else {
    const { teardownPlaybackTimeline } = await import("./playback.js");
    if (myGen !== wallLoadGen) return; // a newer loadWall superseded us
    teardownPlaybackTimeline();
    // WallView.svelte paints the tiles; media is attached after the render.
    for (const cam of filtered) ensureTileUi(cam.id);
    wallState.kind = "tiles";
    wallState.tiles = filtered;
    await tick();
    if (myGen !== wallLoadGen) return;
    for (const cam of filtered) {
      const tile = tileOf(cam.id);
      if (!tile) continue;
      setTileMode(tile, cam, "live");
      // Keep audio on the camera that was playing before this re-render.
      restoreTileAudio(tile, cam);
      if (cam.capabilities?.thumbnail) tryLoadThumbnail(tile, cam.id);
    }
    updateSidebarActive();
  }
  if (myGen !== wallLoadGen) return; // don't announce a render a newer load replaced
  // Tiles were (re)created: let the topbar controls that inject per-tile
  // overlays or track the selected cam resync. PTZ and talk both subscribe.
  emit("wallRendered");
}

// Clears the rendered wall on logout without touching the mount node (the
// tiles are Svelte-owned; wiping innerHTML would tear the component tree).
export function resetWall() {
  wallState.kind = "idle";
  wallState.tiles = [];
  wallState.message = "";
  wallState.loadingText = "";
  // Drop per-camera tile UI state so the next user starts muted and with no
  // stale clip/fullscreen state.
  for (const id of Object.keys(tileUi)) delete tileUi[id];
  clearAllTileRetries();
}

export function initWall() {
  // Stop decoding + streaming every live tile while the tab/app is hidden. A
  // backgrounded wall would otherwise keep N H.264 decoders and N HTTP streams
  // running indefinitely, burning CPU, battery and bandwidth for frames nobody
  // sees. Only acts in the wall-like views (live/playback); resuming snaps each
  // MSE tile back to the live edge via its latency-control loop.
  //
  // Playback needs more than pausing the <video>s: its wall-clock cursor and
  // background pollers keep running off Date.now(), so the cursor would drift
  // minutes ahead of the (paused) frames while hidden. playback.js's
  // suspend/resume freeze those and re-anchor on show.
  document.addEventListener("visibilitychange", async () => {
    if (!isWallLike()) return;
    const { viewMode } = getState();
    const pb = viewMode === "playback" ? await import("./playback.js") : null;
    // Act on the state as it is now, not as it was when the event fired: the
    // import can resolve after the tab flipped again or the view changed, and
    // every step below is idempotent, so re-reading document.hidden is enough
    // to keep a hide/show/hide burst from leaving streams running hidden.
    if (!isWallLike() || getState().viewMode !== viewMode) return;
    if (document.hidden) {
      if (pb) {
        pb.suspendPlayback();
        pauseLiveHandles(); // live-edge tiles in playback stream too
      } else {
        pauseWall();
      }
      return;
    }
    if (pb) {
      pb.resumePlayback();
      resumeLiveHandles();
    } else {
      resumeWall();
    }
    // Warm the shared camera cache in the background (privacy/schedule_off/
    // connection may have changed while hidden) so the next render is fresh;
    // resuming doesn't wait on it.
    import("../api.js").then(({ fetchCameras }) => fetchCameras()).catch(() => {});
  });

  // Reload the wall (or just refresh the sidebar highlight) when the
  // wall filter changes. In playback we need to preserve the cursor
  // state across the rebuild, so capture it before reloading.
  on("wallFilter", async () => {
    const { viewMode } = getState();
    if (viewMode === "live" || viewMode === "playback") {
      const { captureTimelineState } = await import("./playback.js");
      captureTimelineState();
      await loadWall(viewMode);
    } else {
      updateSidebarActive();
    }
  });

  // Language switch: tiles and overlays cache rendered t() strings, so a
  // full re-render is the only way to pick the new catalog up everywhere.
  // captureTimelineState keeps the playback cursor across the rebuild.
  on("lang", async () => {
    // The login screen has no wall to re-render. Without this guard a language
    // switch before sign-in calls loadWall → GET /api/cameras, gets a 401 and
    // triggers the unauthorized logout path (which resets the login form).
    if (!token()) return;
    const { viewMode } = getState();
    if (viewMode === "live" || viewMode === "playback") {
      const { captureTimelineState } = await import("./playback.js");
      captureTimelineState();
      await loadWall(viewMode);
    }
  });

  // Escape walks the filter up one level: single camera → its location,
  // location → all cameras. Ignored while typing or when a blocking
  // overlay/dialog is open (help and dialogs own Escape themselves).
  document.addEventListener("keydown", (e) => {
    if (e.key !== "Escape" || e.defaultPrevented) return; // a dialog/help already consumed it
    const tgt = e.target;
    if (tgt && (tgt.tagName === "INPUT" || tgt.tagName === "TEXTAREA" || tgt.isContentEditable)) return;
    if (document.querySelector(
      "#help-overlay:not([hidden]), #dlg-modal:not([hidden]), #user-edit-modal:not([hidden]), #users-view:not([hidden]), #cameras-view:not([hidden]), #cam-wizard-modal:not([hidden]), #device-auth-view:not([hidden])",
    )) return;
    const { wallFilter, camerasCache } = getState();
    if (wallFilter.type === "cam") {
      // In camera view an open PTZ panel takes priority: close it first,
      // and only step out to the location on a subsequent Escape.
      if (document.querySelector("#ptz-modal:not([hidden])")) {
        hidePtzModal();
        e.preventDefault();
        return;
      }
      const cam = (camerasCache || []).find((c) => c.id === wallFilter.value);
      const loc = cam && cam.location;
      setWallFilter(loc ? { type: "loc", value: loc } : { type: "all" });
      e.preventDefault();
    } else if (wallFilter.type === "loc") {
      setWallFilter({ type: "all" });
      e.preventDefault();
    }
  });
}
