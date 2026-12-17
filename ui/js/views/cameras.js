import {
  createCamera, updateCamera, getCameraConfig, deleteCamera, invalidateCameras, fetchCameras,
} from "../api.js";
import { getState } from "../state.js";
import { confirmModal } from "../ui/dialog.js";
import { closeOverlayViews } from "./app-shell.js";
import { t } from "../i18n.js";
import { registerModalEsc } from "../util/modal-esc.js";
import { deleteCachedThumb } from "../util/thumb-cache.js";
import { camerasState } from "./cameras.svelte.js";

export function enterCamerasView() {
  closeOverlayViews(); // never stack on top of the Users panel
  camerasState.status = "";
  camerasState.statusKind = "error";
  camerasState.list = null;
  loadCameras();
}

export function exitCamerasView() {
  closeCameraWizard();
}

function setStatus(msg, kind) {
  camerasState.status = msg || "";
  camerasState.statusKind = kind === "ok" ? "ok" : "error";
}

async function loadCameras() {
  try {
    // force: the admin list is a management surface — always show the
    // server's current state, never a 30s-stale shared cache entry.
    camerasState.list = await fetchCameras({ force: true });
  } catch (e) {
    setStatus(t("cameras.failed_load", { msg: e.message }));
    camerasState.list = [];
  }
}

export function openNewCameraWizard() {
  openCameraWizard(null);
}

export function openCameraWizard(config) {
  camerasState.wizard = {
    open: true,
    editingId: config ? config.id : null,
    config: config || null,
    key: camerasState.wizard.key + 1,
  };
}

export function closeCameraWizard() {
  camerasState.wizard.open = false;
  camerasState.wizard.editingId = null;
}

export async function saveCamera(body) {
  const editingId = camerasState.wizard.editingId;
  const cam = editingId ? await updateCamera(editingId, body) : await createCamera(body);
  invalidateCameras();
  closeCameraWizard();
  const action = editingId ? t("cameras.updated") : t("cameras.created_action");
  setStatus(t("cameras.created", { action, id: cam.id }), "ok");
  await loadCameras();
  refreshUnderlyingViews();
  return cam;
}

export function openCamerasSchedules() {
  // Imported lazily to keep the camera list's initial graph small; the
  // schedules manager is another modal.
  import("./schedules.js").then(({ openSchedules }) => openSchedules());
}

export async function cameraAction(c, act) {
  if (act === "edit") {
    try {
      const config = await getCameraConfig(c.id);
      openCameraWizard(config);
    } catch (err) {
      setStatus(err.message || String(err));
    }
    return;
  }
  if (act !== "delete") return;
  const label = c.name ? `${c.name} (${c.id})` : c.id;
  const ok = await confirmModal(
    t("cameras.delete_confirm", { label }),
    { title: t("cameras.delete_title"), okLabel: t("cameras.delete_ok") },
  );
  if (!ok) return;
  try {
    await deleteCamera(c.id);
    invalidateCameras();
    deleteCachedThumb(c.id);
    setStatus(t("cameras.deleted", { id: c.id }), "ok");
    await loadCameras();
    refreshUnderlyingViews();
  } catch (err) {
    setStatus(err.message || String(err));
  }
}

// refreshUnderlyingViews rebuilds the sidebar and wall (behind the cameras
// view) so a created/deleted camera shows up when the user goes back.
async function refreshUnderlyingViews() {
  const [{ loadSidebar, invalidateSidebar }, wall] = await Promise.all([
    import("./sidebar.js"),
    import("./wall.js"),
  ]);
  invalidateSidebar();
  await loadSidebar();
  const mode = getState().viewMode;
  if (mode === "live" || mode === "playback") wall.loadWall(mode);
}

export function initCameras() {
  registerModalEsc("#cam-wizard-modal", closeCameraWizard);
}
