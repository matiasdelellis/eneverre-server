import { finishBoot } from "./login.js";
import { appState } from "../state.svelte.js";

// The force-password gate itself is ForcePassword.svelte (rendered by
// AuthHost). This module keeps the shell-level hook that login, api.js and
// app-shell call: switch to the screen and hand over the optional current
// password so the user only has to enter the new one.

export function showForcePasswordChange(currentPassword = "") {
  appState.forceCurrentPassword = currentPassword || "";
  appState.screen = "force-pw";
  finishBoot();
}
