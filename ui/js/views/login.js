import { appState } from "../state.svelte.js";

// The login screen itself is AuthHost + Login.svelte. This module keeps the
// two shell-level hooks the vanilla app still needs: clearing the boot overlay
// and switching back to the login screen after a logout (or on a cold start
// without a token).

export function finishBoot() {
  document.documentElement.classList.remove("booting");
  const boot = document.getElementById("boot");
  if (boot) boot.hidden = true;
}

export function showLogin() {
  appState.forceCurrentPassword = "";
  appState.screen = "login";
  finishBoot();
}
