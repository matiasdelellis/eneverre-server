import { $ } from "../util/dom.js";
import { finishBoot } from "./login.js";

// The force-password gate itself is a Svelte component
// (ui/src/ForcePassword.svelte). This module keeps the shell-level hook that
// login, api.js and app-shell call: reveal the static screen and hand the
// optional current password to the component.

export function showForcePasswordChange(currentPassword = "") {
  $("#login").hidden = true;
  $("#app").hidden = true;
  const screen = $("#force-pw");
  if (!screen) return;
  screen.hidden = false;
  document.dispatchEvent(new CustomEvent("eneverre:showforcepw", {
    detail: { currentPassword },
  }));
  // Fallback focus for the initial boot order; the component repeats it.
  const selector = currentPassword ? "[name=new_password]" : "[name=current_password]";
  screen.querySelector(selector)?.focus();
  finishBoot();
}
