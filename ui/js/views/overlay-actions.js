import { camerasState } from "./cameras.svelte.js";
import { schedulesState } from "./schedules.svelte.js";

// closeOverlayViews closes the camera wizard / schedules manager so a
// full-screen overlay never stacks a modal on top of another panel. The
// overlays themselves are conditionally rendered by OverlayHost from the
// reactive appState.overlay mirror, switched by app-shell's onOverlayChange().
export function closeOverlayViews() {
  camerasState.wizard.open = false;
  schedulesState.open = false;
}
