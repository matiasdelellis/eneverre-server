// Per-camera connection state lives in the reactive camStatuses store; the
// sidebar thumbnails and wall tiles are both Svelte and render it directly.
import { setCamStatusState } from "./cam-status.svelte.js";

export function setCamStatus(camId, status) {
  setCamStatusState(camId, status);
}
