import { $ } from "../util/dom.js";
import { loadJson, USER_KEY } from "../util/storage.js";

// The login screen itself is a Svelte component (ui/src/Login.svelte). This
// module keeps the two shell-level hooks the vanilla app still needs: clearing
// the boot overlay and showing the login screen after a logout (or on a cold
// start without a token).

export function finishBoot() {
  document.documentElement.classList.remove("booting");
  const boot = document.getElementById("boot");
  if (boot) boot.hidden = true;
}

export function showLogin() {
  $("#login").hidden = false;
  $("#app").hidden = true;
  const username = loadJson(USER_KEY)?.username || "";
  // Fallback for the initial boot order: app.js runs after main.js mounts the
  // component, but keep the form usable even if the event listener is not
  // registered yet. The component's show() handler repeats this idempotently.
  const form = $("#login-form");
  if (form) {
    form.reset();
    if (form.elements.username) form.elements.username.value = username;
  }
  document.dispatchEvent(new CustomEvent("eneverre:showlogin", {
    detail: { username },
  }));
  form?.elements.password?.focus();
  finishBoot();
}
