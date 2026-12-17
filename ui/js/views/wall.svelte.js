// Shared state for the Svelte wall renderer. wall.js owns the media lifecycle
// (MSE/HLS attachment, thumbnails, audio, clip arming); this store says which
// full-area state or tile list the wall should paint, plus the per-camera UI
// state the Svelte tile controls and overlays render from.
export const wallState = $state({
  kind: "idle", // idle | loading | error | empty | no-match | playback-loading | tiles
  tiles: [],     // filtered camera objects, one WallTile each
  message: "",   // error / no-match text (already translated)
  loadingText: "",
  isAdmin: false,
});

// Per-camera tile UI state, keyed by camera id. Lives outside WallTile so the
// audio choice survives a wall re-render (filter/mode change recreates the
// keyed components); clip state is reset by setTileMode/destroyWall.
export const tileUi = $state({});

const DEFAULT_TILE_UI = {
  muted: true,
  clipState: "idle", // idle | recording | saving | error
  clipElapsed: 0,
  fullscreen: false,
  // Active message/loading layer above the media slot (null when playing):
  // { kind, text?, icon?, retry? }. Kinds: buffering | connection-lost |
  // loading-playback | no-recording | gap | error | placeholder.
  overlay: null,
};

// Retry callbacks live outside reactive state (functions aren't data). Keyed
// by camera id; retryTile() is what the overlay button calls.
const tileRetries = new Map();

export function ensureTileUi(camId) {
  if (!camId) return { ...DEFAULT_TILE_UI };
  if (!tileUi[camId]) {
    tileUi[camId] = { ...DEFAULT_TILE_UI };
  }
  return tileUi[camId];
}

export function resetTileUi(camId) {
  const ui = ensureTileUi(camId);
  ui.clipState = "idle";
  ui.clipElapsed = 0;
  ui.fullscreen = false;
  ui.overlay = null;
  tileRetries.delete(camId);
}

export function setTileOverlay(camId, overlay) {
  if (!camId) return;
  ensureTileUi(camId).overlay = overlay || null;
  if (!overlay) tileRetries.delete(camId);
}

export function clearTileOverlay(camId, kinds = null) {
  if (!camId) return;
  const ui = ensureTileUi(camId);
  if (!ui.overlay) return;
  if (kinds && !kinds.includes(ui.overlay.kind)) return;
  ui.overlay = null;
  tileRetries.delete(camId);
}

export function getTileOverlay(camId) {
  return camId ? tileUi[camId]?.overlay || null : null;
}

export function setTileRetry(camId, fn) {
  if (!camId) return;
  if (fn) tileRetries.set(camId, fn);
  else tileRetries.delete(camId);
}

export function retryTile(camId) {
  const fn = tileRetries.get(camId);
  if (fn) fn();
}

export function clearAllTileRetries() {
  tileRetries.clear();
}
