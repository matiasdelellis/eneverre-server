// Shared state for the Svelte wall renderer. wall.js owns the media lifecycle
// (MSE/HLS attachment, thumbnails, audio, clip arming); this store only says
// which full-area state or tile list the wall should paint.
export const wallState = $state({
  kind: "idle", // idle | loading | error | empty | no-match | playback-loading | tiles
  tiles: [],     // filtered camera objects, one WallTile each
  message: "",   // error / no-match text (already translated)
  loadingText: "",
  isAdmin: false,
});
