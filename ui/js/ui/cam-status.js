// Reflects a camera's live-stream connection state as a colored dot on every
// element carrying `.cam-status-dot[data-cam="<id>"]` — currently the wall
// tile and the sidebar thumbnail. Reads fresh translations at each call so
// the labels update on language switch.
//
// The sidebar is a Svelte component: it reads camStatuses directly, so the
// store is the source of truth there. The DOM pass below remains for the
// vanilla wall tiles (and is harmless for the Svelte-rendered dots).
import { t } from "../i18n.js";
import { setCamStatusState } from "./cam-status.svelte.js";

export function setCamStatus(camId, status) {
  setCamStatusState(camId, status);
  const labels = {
    online: t("online"),
    offline: t("offline"),
    connecting: t("connecting"),
    // "disabled" is not a connection state at all: the camera is out of
    // service, so the dot must read as a settled fact (steady grey), never as
    // a retry in progress (pulsing amber) or a fault (red).
    disabled: t("disabled"),
  };
  const dots = document.querySelectorAll(`.cam-status-dot[data-cam="${CSS.escape(camId)}"]`);
  for (const d of dots) {
    d.classList.remove("online", "offline", "connecting", "disabled");
    d.classList.add(status);
    d.title = labels[status] || "";
    d.setAttribute("aria-label", d.title);
  }
}
