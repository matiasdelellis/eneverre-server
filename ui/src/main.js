import { mount } from "svelte";
import Login from "./Login.svelte";
import ForcePassword from "./ForcePassword.svelte";
import Shell from "./Shell.svelte";
import StatusBody from "./StatusBody.svelte";
import UsersView from "./UsersView.svelte";
import CamerasView from "./CamerasView.svelte";
import DeviceAuthView from "./DeviceAuthView.svelte";
import SchedulesModal from "./SchedulesModal.svelte";
import CameraWizard from "./CameraWizard.svelte";
import HelpOverlay from "./HelpOverlay.svelte";
import UpgradePrompt from "./UpgradePrompt.svelte";
import Toaster from "./Toaster.svelte";
import SettingsModal from "./SettingsModal.svelte";
import DialogHost from "./DialogHost.svelte";
import PtzOverlay from "./PtzOverlay.svelte";

// Svelte owns the login, force-password screen and the app-shell skeleton.
// main.js mounts them before importing app.js: the vanilla boot calls
// showLogin()/showApp(), looks up #login-form, and wires the shell's IDs as
// before.
const loginTarget = document.getElementById("login-svelte");
if (loginTarget) mount(Login, { target: loginTarget });

const forcePasswordTarget = document.getElementById("force-pw-svelte");
if (forcePasswordTarget) mount(ForcePassword, { target: forcePasswordTarget });

const shellTarget = document.getElementById("app-svelte");
if (shellTarget) mount(Shell, { target: shellTarget });

const statusTarget = document.getElementById("status-body");
if (statusTarget) mount(StatusBody, { target: statusTarget });

const usersTarget = document.getElementById("users-view-svelte");
if (usersTarget) mount(UsersView, { target: usersTarget });

const camerasTarget = document.getElementById("cameras-view-svelte");
if (camerasTarget) mount(CamerasView, { target: camerasTarget });

const deviceAuthTarget = document.getElementById("device-auth-view-svelte");
if (deviceAuthTarget) mount(DeviceAuthView, { target: deviceAuthTarget });

const schedulesTarget = document.getElementById("schedules-modal-svelte");
if (schedulesTarget) mount(SchedulesModal, { target: schedulesTarget });

const wizardTarget = document.getElementById("cam-wizard-svelte");
if (wizardTarget) mount(CameraWizard, { target: wizardTarget });

const helpTarget = document.getElementById("help-root");
if (helpTarget) mount(HelpOverlay, { target: helpTarget });

const upgradeTarget = document.getElementById("upgrade-root");
if (upgradeTarget) mount(UpgradePrompt, { target: upgradeTarget });

const toastTarget = document.getElementById("toast-root");
if (toastTarget) mount(Toaster, { target: toastTarget });

const settingsTarget = document.getElementById("settings-modal-svelte");
if (settingsTarget) mount(SettingsModal, { target: settingsTarget });

const dialogTarget = document.getElementById("dialog-root");
if (dialogTarget) mount(DialogHost, { target: dialogTarget });

const ptzTarget = document.getElementById("ptz-root");
if (ptzTarget) mount(PtzOverlay, { target: ptzTarget });

// Boot the existing vanilla shell after the Svelte login is in the DOM.
import("../app.js").catch((err) => {
  console.error("Eneverre app boot failed:", err);
  // Don't leave the boot overlay spinning forever if the shell chunk fails to
  // load; the login component itself is already in the DOM and remains usable
  // for the API calls it shares with the rest of the app.
  document.documentElement.classList.remove("booting");
  const boot = document.getElementById("boot");
  if (boot) boot.hidden = true;
});
