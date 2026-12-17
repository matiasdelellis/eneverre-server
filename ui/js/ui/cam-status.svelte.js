// Per-camera connection state for Svelte consumers (sidebar thumbnail dots and
// wall tiles). setCamStatus() in cam-status.js updates this store.
export const camStatuses = $state({});

export function setCamStatusState(camId, status) {
  if (!camId || !status) return;
  camStatuses[camId] = status;
}
