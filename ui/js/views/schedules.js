// Recording-schedules manager: create/edit/delete named programs (per-weekday
// recording windows) and populate the camera wizard's schedule dropdown. A
// camera references a program by id; the server pauses the camera's pipeline
// outside the program's armed hours (see internal/schedule).
import { fetchSchedules, createSchedule, updateSchedule, deleteSchedule } from "../api.js";
import { confirmModal } from "../ui/dialog.js";
import { t } from "../i18n.js";
import { registerModalEsc } from "../util/modal-esc.js";
import { schedulesState } from "./schedules.svelte.js";

// Display order Monday-first; matches the weekday keys the API uses.
export const DAY_KEYS = ["mon", "tue", "wed", "thu", "fri", "sat", "sun"];

let onClosed = null; // called after close when something changed (refresh dropdown)
let dirty = false;

const el = (id) => document.getElementById(id);

function setListStatus(msg, kind) {
  schedulesState.listStatus = msg || "";
  schedulesState.listKind = kind === "ok" ? "ok" : "error";
}

function setFormStatus(msg, kind) {
  schedulesState.formStatus = msg || "";
  schedulesState.formKind = kind === "ok" ? "ok" : "error";
}

// --- public API -----------------------------------------------------------

export function initSchedules() {
  registerModalEsc("#schedules-modal", closeSchedules);
}

// openSchedules shows the manager modal. opts.onClosed runs after the modal
// closes if any change was made (the wizard uses it to refresh its dropdown).
export async function openSchedules(opts = {}) {
  onClosed = opts.onClosed || null;
  dirty = false;
  schedulesState.editingId = null;
  schedulesState.listStatus = "";
  schedulesState.formStatus = "";
  schedulesState.open = true;
  await loadSchedules();
}

export function closeSchedules() {
  schedulesState.open = false;
  schedulesState.editingId = null;
  const cb = onClosed;
  const changed = dirty;
  onClosed = null;
  if (changed && cb) cb();
}

// populateScheduleSelect fills a <select> with the "Always" option plus one
// option per schedule, and selects selectedId (falling back to "Always" when it
// no longer exists). Used by the camera wizard.
export async function populateScheduleSelect(selectEl, selectedId) {
  if (!selectEl) return;
  let list = [];
  try { list = await fetchSchedules(); } catch { list = []; }
  selectEl.innerHTML = "";
  const always = document.createElement("option");
  always.value = "";
  always.textContent = t("wizard.schedule_always");
  selectEl.appendChild(always);
  for (const s of list) {
    const o = document.createElement("option");
    o.value = s.id;
    o.textContent = s.name || s.id;
    selectEl.appendChild(o);
  }
  selectEl.value = selectedId || "";
}

export function showList() {
  schedulesState.editingId = null;
  setFormStatus("");
}

export function openEditor(s) {
  schedulesState.editingId = s ? s.id : "";
  setFormStatus("");
  setListStatus("");
}

export async function saveSchedule(body) {
  const editingId = schedulesState.editingId;
  setFormStatus("");
  try {
    if (editingId) await updateSchedule(editingId, { name: body.name, days: body.days });
    else await createSchedule(body);
    dirty = true;
    await loadSchedules();
    showList();
    setListStatus(t("schedules.saved"), "ok");
    return true;
  } catch (err) {
    setFormStatus(err.message || String(err));
    return false;
  }
}

export async function deleteEditingSchedule() {
  const editingId = schedulesState.editingId;
  if (!editingId) return false;
  const s = schedulesState.list.find((x) => x.id === editingId);
  const label = s ? (s.name || s.id) : editingId;
  const ok = await confirmModal(
    t("schedules.delete_confirm", { label }),
    { title: t("schedules.delete_title"), okLabel: t("schedules.delete") },
  );
  if (!ok) return false;
  try {
    await deleteSchedule(editingId);
    dirty = true;
    await loadSchedules();
    showList();
    setListStatus(t("schedules.deleted"), "ok");
    return true;
  } catch (err) {
    setFormStatus(err.message || String(err));
    return false;
  }
}

async function loadSchedules() {
  try {
    const list = await fetchSchedules();
    schedulesState.list = Array.isArray(list) ? list : [];
  } catch (e) {
    schedulesState.list = [];
    setListStatus(t("schedules.failed_load", { msg: e.message || e }));
  }
}
