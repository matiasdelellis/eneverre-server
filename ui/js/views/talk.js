import { getState, on } from "../state.js";
import { alertModal } from "../ui/dialog.js";
import { createTalkClient } from "../util/talk-client.js";
import { t } from "../i18n.js";
import { can } from "../util/role.js";
import { talkState } from "./talk.svelte.js";

// Push-to-talk, split into two controls and kept separate from PTZ:
//   1. A topbar button that ARMS the mic — it requests the microphone
//      permission (or reuses an existing grant) and holds the live stream.
//   2. Once armed, a talk button appears at the bottom-centre of the selected
//      camera; clicking it (or pressing Space) opens/closes the connection to
//      the camera's ONVIF backchannel, showing a spinner while connecting.
// Splitting them moves the slow mic-permission step out of the connection path,
// so pressing talk only pays the WebSocket + RTSP dial (the spinner window).
//
// Talk is per-camera: it applies only to the single talk-capable camera
// selected in live view. syncTalk() — subscribed to the wallFilter/viewMode
// selection signals and to wallRendered (tiles recreated) — keeps the topbar
// button and the tile overlay in step and disarms when the selection moves
// away. It reads the selected cam straight from the synchronous camerasCache,
// so it depends on neither PTZ nor a network fetch.
//
// Both controls are Svelte-rendered from talkState: the topbar arm button in
// Shell.svelte and the per-tile trigger in WallTile.svelte. This module owns
// the microphone stream and the WebSocket session lifecycle.

let armGen = 0;             // bumped by disarm; an arm() that awaited across it is stale
let stream = null;          // the armed mic MediaStream (this module owns it)
let client = null;          // active talk client during a session

// --- topbar button (arm / disarm) ----------------------------------------

export function toggleArm() {
  if (talkState.armed) disarm();
  else arm();
}

async function arm() {
  // A second click while the permission prompt is up must not request a
  // second stream: the first would be overwritten without stop(), leaving
  // the browser's mic indicator on until reload.
  if (talkState.armed || talkState.arming) return;
  talkState.arming = true;
  const gen = armGen;
  let s;
  try {
    // Resolves without a prompt when the mic is already granted ("o ya lo
    // tenía"); rejects on insecure origins or when the user denies access.
    s = await navigator.mediaDevices.getUserMedia({
      audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true },
    });
  } catch (err) {
    talkState.arming = false;
    if (gen === armGen) alertModal(t("talk.mic_failed", { msg: err.message || err }), { title: t("talk.title") });
    return;
  }
  talkState.arming = false;
  // The selection may have moved, or the user disarmed, while the permission
  // prompt was up.
  if (!talkState.cam || gen !== armGen) { try { s.getTracks().forEach((t) => t.stop()); } catch {} return; }
  stream = s;
  talkState.armed = true;
  talkState.sessionState = "idle";
}

export function disarm() {
  armGen++;
  if (client) { client.userStopped = true; try { client.stop(); } catch {} client = null; }
  if (stream) { try { stream.getTracks().forEach((t) => t.stop()); } catch {} stream = null; }
  talkState.armed = false;
  talkState.sessionState = "idle";
}

// --- talk session (connect / disconnect) ---------------------------------

export function toggleTalkSession() {
  if (!talkState.armed || !talkState.cam || !stream) return;
  if (client) { client.userStopped = true; client.stop(); return; } // stop → onEnd resets to idle
  talkState.sessionState = "connecting";
  let becameReady = false;
  const c = createTalkClient(talkState.cam.id, {
    stream,
    onReady: () => { becameReady = true; if (client === c) talkState.sessionState = "talking"; },
    onEnd: () => {
      // A close before "ready" that we didn't ask for means the camera
      // backchannel dial failed — surface it instead of silently reverting.
      const failed = !becameReady && !c.userStopped;
      if (client === c) { client = null; talkState.sessionState = "idle"; }
      if (failed) alertModal(t("talk.connect_failed"), { title: t("talk.title") });
    },
  });
  c.userStopped = false;
  client = c;
  try {
    c.start();
  } catch (err) {
    // Synchronous failure (e.g. AudioContext blocked): onEnd never fires here.
    if (client === c) { client = null; talkState.sessionState = "idle"; }
    alertModal(t("talk.start_failed", { msg: err.message || err }), { title: t("talk.title") });
  }
}

// --- selection sync (subscribed to state signals) ------------------------

function syncTalk() {
  const { viewMode, wallFilter, camerasCache } = getState();
  let cam = null;
  if (viewMode === "live" && wallFilter.type === "cam") {
    cam = (camerasCache || []).find((c) => c.id === wallFilter.value) || null;
    if (cam?.capabilities?.talk !== true) cam = null;
  }

  const changed = (cam?.id || null) !== (talkState.cam?.id || null);
  talkState.cam = cam;
  talkState.visible = !!cam && can("talk");
  // Leaving the armed camera (switched cams, or left single-cam/live) releases
  // the mic and any in-flight session — or voids a pending permission prompt,
  // so the grant doesn't arm the camera the user just left.
  if ((talkState.armed || talkState.arming) && changed) disarm();
}

export function initTalk() {
  // Resync on selection/view changes. No PTZ, no fetch.
  on("wallFilter", syncTalk);
  on("viewMode", syncTalk);
  on("wallRendered", syncTalk);
  on("lang", syncTalk);

  // Space toggles the session while armed (walkie-talkie feel), unless the user
  // is typing. preventDefault stops the page scroll and any focused-button
  // double-activation.
  document.addEventListener("keydown", (e) => {
    if (e.code !== "Space" && e.key !== " ") return;
    // Already handled (a focused wall tile / sidebar entry activating on
    // Space): toggling talk too would make one press do two things.
    if (e.defaultPrevented) return;
    if (!talkState.armed || !talkState.cam) return;
    const tgt = e.target;
    if (tgt && (tgt.tagName === "INPUT" || tgt.tagName === "TEXTAREA" || tgt.isContentEditable)) return;
    e.preventDefault();
    toggleTalkSession();
  });
}
