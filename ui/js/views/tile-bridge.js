// Decouples playback.js from wall.js without a static import cycle: wall.js
// registers the live-tile operations it owns, and playback.js calls them
// through this bridge.
let ops = null;

export function registerTileOps(next) {
  ops = next;
}

export function setTileMode(tile, cam, mode, opts) {
  return ops?.setTileMode(tile, cam, mode, opts);
}

export function tileMuted(tile) {
  return ops ? ops.tileMuted(tile) : true;
}

export function stopTileLive(camId) {
  return ops?.stopTileLive(camId);
}
