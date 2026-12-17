// Shared state for the Svelte status panel and low-disk banner. status.js owns
// the polling/fetch lifecycle; the components render these runes reactively.
export const statusState = $state({
  data: null,
  error: "",
  backMode: "live", // main view underneath: "live" | "playback"
});

export const diskAlertState = $state({
  low: false,
  freeBytes: 0,
});
