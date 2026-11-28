// Shared state for the Svelte device-authorization screen. device-auth.js owns
// the countdown, API verification and overlay lifecycle.
export const deviceAuthState = $state({
  code: "",
  name: "",
  remaining: 0,
  result: "",
  resultKind: "ok",
  busy: false,
  done: false,
});
