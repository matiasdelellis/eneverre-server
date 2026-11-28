// Shared state for the Svelte Cameras list. cameras.js owns fetching, the
// create/edit wizard, dialogs and the refresh of the wall/sidebar.
export const camerasState = $state({
  list: null,
  status: "",
  statusKind: "error",
  wizard: {
    open: false,
    editingId: null,
    config: null,
    key: 0,
  },
});
