import { helpState } from "./help.svelte.js";

// Shortcut/gesture help overlay plus the global `f` (fullscreen) shortcut.
// Opened with `?` or from the user menu; closed with Esc, the close button, or
// a backdrop click. The overlay itself is HelpOverlay.svelte.

function isTyping(t) {
  return t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.tagName === "SELECT" || t.isContentEditable);
}

export function openHelp() {
  if (helpState.open) return;
  helpState.open = true;
}

export function closeHelp() {
  if (!helpState.open) return;
  helpState.open = false;
}

// The tile the `f` shortcut acts on: keyboard focus first, then whatever the
// pointer is over, or the only tile when a single camera is shown.
function focusedTile() {
  const active = document.activeElement;
  const focused = active && active.closest ? active.closest("#wall .wall-tile") : null;
  if (focused) return focused;
  const hovered = document.querySelector("#wall .wall-tile:hover");
  if (hovered) return hovered;
  const tiles = document.querySelectorAll("#wall .wall-tile");
  return tiles.length === 1 ? tiles[0] : null;
}

export function initHelp() {
  document.addEventListener("keydown", (e) => {
    if (isTyping(e.target)) return;
    if (e.key === "Escape") {
      if (helpState.open) { closeHelp(); e.preventDefault(); }
      return;
    }
    if (e.key === "?") {
      if (helpState.open) closeHelp(); else openHelp();
      e.preventDefault();
      return;
    }
    if (e.key === "f" || e.key === "F") {
      if (document.fullscreenElement) { document.exitFullscreen?.(); e.preventDefault(); return; }
      const tile = focusedTile();
      if (tile) { tile.requestFullscreen?.(); e.preventDefault(); }
      return;
    }
    if (e.key === "m" || e.key === "M") {
      const tile = focusedTile();
      if (!tile) return;
      e.preventDefault();
      const camId = tile.dataset.id;
      import("../views/wall.js").then(({ tileAction }) => tileAction({ id: camId }, tile, "mute"));
    }
  });
}
