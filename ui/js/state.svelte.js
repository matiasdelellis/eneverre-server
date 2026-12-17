// Reactive mirror of navigation state for Svelte components. The plain
// controller state in state.js remains the source of truth; setOverlay() keeps
// this rune in sync so OverlayHost and the topbar controls can render
// reactively without querying/hiding DOM sections.
export const appState = $state({
  overlay: null, // null | "account" | "users" | "cameras" | "status"
  // Active top-level screen: boot (hidden), login, force-pw, or app.
  screen: "boot",
  forceCurrentPassword: "",
});
