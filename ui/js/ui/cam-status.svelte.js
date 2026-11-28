// Per-camera connection state for Svelte consumers (the sidebar dot). The
// vanilla setCamStatus() bridge updates this and the existing wall DOM dots.
export const camStatuses = $state({});

export function setCamStatusState(camId, status) {
  if (!camId || !status) return;
  camStatuses[camId] = status;
}
