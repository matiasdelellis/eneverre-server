import { $, $$ } from "../util/dom.js";
import { token, apiFetch } from "../api.js";
import { getState } from "../state.js";
import { toast } from "../ui/toast.js";
import { Timeline } from "../../timeline.js";
import { t, getLang } from "../i18n.js";
import { setTileMode, tileMuted, stopTileLive } from "./tile-bridge.js";
import { playbackBarState } from "./playback.svelte.js";
import {
  clearTileOverlay,
  getTileOverlay,
  setTileOverlay,
  setTileRetry,
} from "./wall.svelte.js";

export const PB_DEFAULT_INTERVAL = 6 * 60 * 60 * 1000; // timeline window: 6 hours
const PB_START_OFFSET_MS = 5 * 60 * 1000;    // cursor lands 5 min in the past
let pbSpeed = 1;                             // current VOD playback speed
const PB_FRAME_STEP_SEC = 1 / 15;            // ,/. step size (recordings are ~15fps substreams)

let pbTimeline = null;
let pbCams = [];
let preservedPbState = null;

let pbBuildGen = 0;
let pbLoadGen = 0;     // initial-playback render; bumped when leaving playback
let pbSelectGen = 0;   // timeline clicks; bumped when leaving playback or on a newer click
let pbLive = false;    // latch so the live callback acts once per not-live -> live edge

const PB_REFRESH_INTERVAL_MS = 15 * 1000;   // present-edge poll cadence
const PB_PAGE_MS = 24 * 3600 * 1000;        // older chunk loaded per back-scroll step
// How long a tile that HLS reported as empty stays parked before the cursor
// tick may retry it. Guards against a timeline/playlist disagreement turning
// into a 250ms restart loop; a user scrub resets the timer explicitly.
const VOD_NO_DATA_RETRY_MS = 5 * 1000;

let pbRefreshTimer = null;   // present-edge poll (setInterval id)
let pbRefreshing = false;    // reentrancy guard for a slow poll
let pbSeekTimer = null;      // debounce for keyboard seeking (avoids one HLS restart per keydown)

// Hidden-tab suspension state (see suspendPlayback/resumePlayback below).
// suspendedByVisibility: the tab-hide handler has frozen this session.
// suspendedAutoUnpause: WE paused the session on hide (it was playing), so
// we unpause on show — a pause the user initiated themselves is left alone.
let suspendedByVisibility = false;
let suspendedAutoUnpause = false;

// Per-timeline backward-pagination state, indexed by timeline index and reset
// on every buildPlaybackTimeline. pbRecFloor[i] is the oldest wall-clock we've
// loaded recordings down to; pbRecEarliest[i] is the camera's first-ever
// segment (the terminator); the *Loading/*Done flags serialize the async fetch
// and stop it at the start of history.
let pbRecFloor = [];
let pbRecEarliest = [];
let pbRecPageLoading = [];
let pbRecPageDone = [];
export function getTimeline() { return pbTimeline; }
export function getPbCams() { return pbCams; }
export function getLoadGen() { return pbLoadGen; }
export function setPreservedPbState(s) { preservedPbState = s; }

// syncPlaybackEvents rebuilds the events popover list from the loaded lanes
// (newest first, capped so a very busy day doesn't render hundreds of rows).
function syncPlaybackEvents() {
  if (!pbTimeline) {
    playbackBarState.events = [];
    return;
  }
  const all = [];
  for (let i = 0; i < pbCams.length; i++) {
    const cam = pbCams[i];
    const evs = pbTimeline.getMajor1Records(i) || [];
    for (const ev of evs) {
      all.push({
        key: `${cam.id}:${ev.timestampMsec}`,
        camId: cam.id,
        camName: cam.name || cam.id,
        msec: ev.timestampMsec,
        durationMsec: ev.durationMsec,
      });
    }
  }
  all.sort((a, b) => b.msec - a.msec);
  playbackBarState.events = all.slice(0, 80);
}

function findRecordAt(records, msec) {
  for (const r of records) {
    if (r.timestampMsec <= msec && msec < r.timestampMsec + r.durationMsec) return r;
  }
  return null;
}

// Read the timeline colors from the document's CSS custom properties.
// Called both on initial build and on theme change (the canvas paints
// colors directly via the canvas 2D context, so it can't pick up a
// stylesheet-only theme switch). The hardcoded fallbacks (no-data bar,
// time-pill text) are kept verbatim from the original builder.
function readTimelineColors() {
  const css = (name) => getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  return {
    colorBackground: css("--panel-2") || "#222c38",
    colorDigits: css("--muted") || "#8b98a5",
    colorRectBackground: css("--accent") || "#3b82f6",
    colorRectNoData: "#2c3846",
    // Recorded audio without video (the camera's video was down): same lane,
    // amber like the "audio only" status dot.
    colorRectAudioOnly: css("--warn") || "#f59e0b",
    colorRectMajor1: css("--danger") || "#ef4444",
    colorRectMajor2: css("--accent") || "#3b82f6",
    colorTimeBackground: css("--accent") || "#3b82f6",
    colorTimeText: "#ffffff",
    colorTimelineSelected: css("--accent") || "#3b82f6",
    colorMajor1Selected: css("--danger") || "#ef4444",
    colorMajor2Selected: css("--accent") || "#3b82f6",
  };
}

// timelineLabels builds the localized strings the timeline canvas paints
// (LIVE/Now/Today, the ruler-scale caption) plus the locale it should use for
// its date formatting. Passed into the Timeline via options so the widget
// itself stays free of the i18n module. Read once at build time; the timeline
// is rebuilt on any navigation, so a language switch is picked up on re-entry.
function timelineLabels() {
  return {
    locale: getLang(),
    labels: {
      live: t("pb.tl_live"),
      now: t("pb.tl_now"),
      today: t("pb.tl_today"),
      scales: {
        "30d": t("pb.tl_scale_30d"),
        "7d": t("pb.tl_scale_7d"),
        "1d": t("pb.tl_scale_1d"),
        "12h": t("pb.tl_scale_12h"),
        "6h": t("pb.tl_scale_6h"),
        "1h": t("pb.tl_scale_1h"),
        "30m": t("pb.tl_scale_30m"),
        "15m": t("pb.tl_scale_15m"),
        "5m": t("pb.tl_scale_5m"),
        "1m": t("pb.tl_scale_1m"),
      },
    },
  };
}

// Theme change listener: re-read the CSS custom properties and ask the
// timeline to redraw itself. The canvas is the only non-CSS surface in
// the app that hardcodes theme-dependent colors, so it owns its own
// refresh. Other consumers (CSS-driven controls) don't need this.
document.addEventListener("eneverre:themechange", () => {
  if (!pbTimeline) return;
  Object.assign(pbTimeline.options, readTimelineColors());
  pbTimeline.draw();
});

// httpFailure separates "no data" from "failed" for the timeline fetches
// below. apiFetch already drove the 401 path (one session refresh, then the
// global logout), so 401 is fatal-but-handled; 404 is a legitimate empty
// (recording off, no history yet). Anything else (403/5xx) is a real failure
// the caller must surface — never a silently empty timeline. Returns an Error
// carrying the HTTP status, or null when the result counts as empty.
function httpFailure(r) {
  if (r.status === 401 || r.status === 404) return null;
  return Object.assign(new Error(`HTTP ${r.status}`), { status: r.status });
}

// fetchRecordingsRange fetches recording segments over an explicit
// [startMs,endMs] wall-clock window and shapes them into timeline records
// (ascending by start, as the server returns them). The window is explicit so
// the same fetch serves the initial 24h build, the present-edge refresh, and
// the older-data pagination.
async function fetchRecordingsRange(camId, startMs, endMs) {
  const params = new URLSearchParams({
    start: new Date(startMs).toISOString(),
    end: new Date(endMs).toISOString(),
  });
  try {
    const r = await apiFetch(
      `/api/camera/${encodeURIComponent(camId)}/recordings/list?${params}`,
    );
    const failure = !r.ok && httpFailure(r);
    if (failure) throw failure;
    if (!r.ok) return [];
    const segs = await r.json();
    return segs.flatMap(segmentRecords);
  } catch {
    return [];
  }
}

// A segment's span with no video is only worth its own color past this: the
// server fills (and flags) spans longer than its 5s stall cut, and shorter
// slivers would just be noise on the timeline.
const AUDIO_ONLY_MIN_MSEC = 5000;

// segmentRecords turns one recordings/list entry into timeline records. A
// segment whose video covers only part of it (the camera kept sending audio
// while its video was down) becomes up to three contiguous records — leading
// audio-only, video, trailing audio-only — the audio-only ones painted with
// colorRectAudioOnly. video_duration absent means unknown (an older server, or
// a row not measured yet), never "no video": the segment is drawn as before.
function segmentRecords(s) {
  const start = new Date(s.start).getTime();
  const dur = Math.round(s.duration * 1000);
  const whole = { timestampMsec: start, durationMsec: dur, object: s };
  if (typeof s.video_duration !== "number") return [whole];

  const vStart = Math.min(Math.max(Math.round((s.video_start || 0) * 1000), 0), dur);
  const vEnd = Math.min(vStart + Math.round(s.video_duration * 1000), dur);
  const out = [];
  const audio = (from, to) => {
    if (to - from <= 0) return;
    out.push({ timestampMsec: start + from, durationMsec: to - from, object: s, color: "colorRectAudioOnly" });
  };
  if (s.video_duration === 0) {
    audio(0, dur);
    return out;
  }
  const lead = vStart >= AUDIO_ONLY_MIN_MSEC ? vStart : 0;
  const tail = dur - vEnd >= AUDIO_ONLY_MIN_MSEC ? vEnd : dur;
  if (lead === 0 && tail === dur) return [whole];
  audio(0, lead);
  out.push({ timestampMsec: start + lead, durationMsec: tail - lead, object: s });
  audio(tail, dur);
  return out;
}

// segmentStartMsec is the start of the recorded segment a timeline record
// belongs to (its own start when the segment wasn't split).
function segmentStartMsec(r) {
  return r.object?.start ? new Date(r.object.start).getTime() : r.timestampMsec;
}

function fetchRecordings(camId, rangeMs = 24 * 3600 * 1000) {
  const end = Date.now();
  return fetchRecordingsRange(camId, end - rangeMs, end);
}

// fetchRecordingStart returns the wall-clock (ms) of the camera's first-ever
// recorded segment, or null if it has none / the request fails. Used as the
// terminator for backward pagination so we stop asking for older data once the
// start of history is loaded.
async function fetchRecordingStart(camId) {
  try {
    const r = await apiFetch(
      `/api/camera/${encodeURIComponent(camId)}/recordings/timeline`,
    );
    const failure = !r.ok && httpFailure(r);
    if (failure) throw failure;
    if (!r.ok) return null;
    const data = await r.json();
    return data && data.start ? new Date(data.start).getTime() : null;
  } catch {
    return null;
  }
}

// fetchEventsRange fetches motion events over an explicit [startMs,endMs]
// window. Returned newest-first; getNextRecord/getPrevRecord are sort-order
// agnostic, so they walk events and (ascending) recordings identically.
async function fetchEventsRange(camId, startMs, endMs) {
  const params = new URLSearchParams({
    since: new Date(startMs).toISOString(),
    until: new Date(endMs).toISOString(),
    limit: "1000",
  });
  try {
    const r = await apiFetch(
      `/api/camera/${encodeURIComponent(camId)}/events?${params}`,
    );
    const failure = !r.ok && httpFailure(r);
    if (failure) throw failure;
    if (!r.ok) return [];
    const data = await r.json();
    return (data.events || [])
      .map((ev) => {
        const s = new Date(ev.start_ts).getTime();
        const e = new Date(ev.end_ts).getTime();
        return {
          timestampMsec: s,
          durationMsec: Math.max(1000, e - s),
          object: ev,
        };
      })
      .sort((a, b) => b.timestampMsec - a.timestampMsec);
  } catch {
    return [];
  }
}

function fetchEvents(camId, rangeMs = 24 * 3600 * 1000) {
  const end = Date.now();
  return fetchEventsRange(camId, end - rangeMs, end);
}

// refreshTimelineEdge re-fetches the newest slice of each camera's recordings
// and events and splices it onto the loaded lists, so segments recorded after
// the timeline was built appear without a full rebuild (and without the gap
// state machine wrongly flagging "no recording" over freshly recorded time).
// For recordings it re-reads from the start of the last loaded segment — that
// segment may have grown, and newer ones may have finalized — and replaces the
// tail directly. Anchored per camera to what is currently loaded, so it is a
// small, bounded query regardless of how long the timeline has been open. The
// pbBuildGen guard drops any response that arrives after a teardown/rebuild.
async function refreshTimelineEdge() {
  const tl = pbTimeline;
  if (!tl || !pbCams.length || pbRefreshing) return;
  pbRefreshing = true;
  const gen = pbBuildGen;
  const now = Date.now();
  try {
    await Promise.all(pbCams.map(async (cam, i) => {
      // Recordings (ascending): anchor at the last loaded segment's start
      // (not its last record's: a segment can be split into several, see
      // segmentRecords).
      const recs = tl.getBackgroundRecords(i) || [];
      const recFrom = recs.length
        ? segmentStartMsec(recs[recs.length - 1])
        : now - PB_DEFAULT_INTERVAL;
      const freshRecs = await fetchRecordingsRange(cam.id, recFrom, now);
      if (gen !== pbBuildGen) return;
      // Re-read the live array after the await: loadOlderRecordings may have
      // prepended older segments while the fetch was in flight, and we must
      // keep those. We only replace the tail (>= recFrom).
      const recHead = (tl.getBackgroundRecords(i) || []).filter((r) => segmentStartMsec(r) < recFrom);
      tl.setBackgroundRecords(i, recHead.concat(freshRecs));

      // Events (descending): anchor at the newest loaded event's start.
      const evs = tl.getMajor1Records(i) || [];
      const evFrom = evs.length ? evs[0].timestampMsec : now - PB_DEFAULT_INTERVAL;
      const freshEvs = await fetchEventsRange(cam.id, evFrom, now);
      if (gen !== pbBuildGen) return;
      const evTail = (tl.getMajor1Records(i) || []).filter((e) => e.timestampMsec < evFrom);
      tl.setMajor1Records(i, freshEvs.concat(evTail));
    }));
    if (gen === pbBuildGen) {
      syncPlaybackEvents();
      tl.scheduleDraw();
    }
  } catch {
    // Background poll stays silent: the initial build already toasted real
    // failures, and the next poll retries.
  } finally {
    pbRefreshing = false;
  }
}

// loadOlderRecordings extends the recordings list further into the past when
// the timeline is scrolled left past the oldest loaded segment. The timeline's
// requestMore callback fires it (repeatedly, per frame while the condition
// holds); the *Loading/*Done flags keep at most one fetch per camera in flight
// and stop it once the camera's first-ever segment is loaded. Each step walks
// the floor back by PB_PAGE_MS whether or not that chunk had data, so a long
// coverage gap doesn't wedge the loop or re-fetch the same empty window.
async function loadOlderRecordings(i) {
  const tl = pbTimeline;
  if (!tl || pbRecPageLoading[i] || pbRecPageDone[i]) return;
  const cam = pbCams[i];
  if (!cam) return;
  const earliest = pbRecEarliest[i];
  if (earliest != null && pbRecFloor[i] <= earliest) {
    pbRecPageDone[i] = true;
    return;
  }

  pbRecPageLoading[i] = true;
  const gen = pbBuildGen;
  const to = pbRecFloor[i];
  const from = earliest != null ? Math.max(earliest, to - PB_PAGE_MS) : to - PB_PAGE_MS;
  try {
    const older = await fetchRecordingsRange(cam.id, from, to);
    if (gen !== pbBuildGen) return; // superseded; state arrays already reset
    const fresh = older.filter((r) => r.timestampMsec < to);
    if (fresh.length) {
      const recs = tl.getBackgroundRecords(i) || [];
      tl.setBackgroundRecords(i, fresh.concat(recs));
      tl.scheduleDraw();
    }
    pbRecFloor[i] = from;
    // Terminate at the start of history, or after one extra chunk when the extent
    // is unknown (endpoint failed) so a runaway loop can't form.
    if (earliest == null || from <= earliest) pbRecPageDone[i] = true;
  } catch {
    // A failed page stops pagination for this camera so a persistently
    // failing endpoint can't spin the requestMore loop forever. Stale
    // generations leave the (already reset) state alone.
    if (gen === pbBuildGen) pbRecPageDone[i] = true;
  } finally {
    if (gen === pbBuildGen) pbRecPageLoading[i] = false;
  }
}

export async function loadPlaybackBlob(camId, start, duration, opts = {}) {
  const startDate = start instanceof Date ? start : new Date(start);
  const params = new URLSearchParams({
    start: startDate.toISOString(),
    duration: String(duration),
  });
  // fill_gaps defaults to true on the server; opt out with opts.fillGaps=false
  // to get the legacy gapless (truncate-at-gap) avc1 output.
  if (opts.fillGaps === false) params.set("fill_gaps", "false");
  const r = await apiFetch(
    `/api/camera/${encodeURIComponent(camId)}/recordings/get?${params}`,
    { signal: opts.signal, timeoutMs: opts.timeoutMs ?? 120_000 },
  );
  if (!r.ok) {
    let detail = `HTTP ${r.status}`;
    try { detail = (await r.json()).detail || detail; } catch {}
    throw new Error(detail);
  }
  return URL.createObjectURL(await r.blob());
}

export function setTilePlaybackLoading(tile) {
  const camId = tile.dataset.id;
  const media = tile.querySelector(".wall-media") || tile;
  stopTileLive(camId);
  tile._vodNoDataAt = 0; // a new scrub may retry immediately
  clearTileOverlay(camId);
  setTileRetry(camId, null);
  let video = media.querySelector("video");
  if (video) {
    video.removeAttribute("src");
    video.load();
  } else {
    video = document.createElement("video");
    video.autoplay = true; video.playsInline = true; video.muted = tileMuted(tile);
    video.poster = tile.dataset.poster || "/img/camera-banner.png";
    media.replaceChildren(video);
  }
  tile.dataset.poster = video.poster || "/img/camera-banner.png";
  setTileOverlay(camId, { kind: "loading-playback", text: t("wall.loading_playback") });
  tile.dataset.mode = "playback-loading";
}

export function captureTimelineState() {
  if (!pbTimeline) return;
  preservedPbState = {
    selectedMsec: pbTimeline.getCurrent(),
    intervalMsec: pbTimeline.getInterval(),
  };
}

export async function buildPlaybackTimeline(filtered) {
  const canvas = $("#pb-canvas");
  const myGen = ++pbBuildGen;
  pbTimeline = null;
  pbCams = filtered;
  pbLive = false;

  const rowH = 24;
  const desiredH = Math.max(80, filtered.length * rowH + 50);
  canvas.style.height = desiredH + "px";

  const tl = new Timeline({
    timelines: filtered.length,
    timelineNames: filtered.map((c) => c.name || c.id),
    ...readTimelineColors(),
    ...timelineLabels(),
  });
  tl.intervalMsec = PB_DEFAULT_INTERVAL;
  tl.setCanvas(canvas);

  const buildStart = Date.now();
  // A camera whose fetch fails (403/5xx — see httpFailure) still yields its
  // empty slot so one bad camera can't blank the whole wall; loadFailed
  // toasts once below instead of per camera.
  let loadFailed = false;
  const quiet = (p, empty) => p.catch(() => { loadFailed = true; return empty; });
  const [results, events, earliests] = await Promise.all([
    Promise.all(filtered.map((c) => quiet(fetchRecordings(c.id), []))),
    Promise.all(filtered.map((c) => quiet(fetchEvents(c.id), []))),
    Promise.all(filtered.map((c) => quiet(fetchRecordingStart(c.id), null))),
  ]);
  if (myGen !== pbBuildGen) return null;
  if (loadFailed) toast(t("pb.load_error"), { type: "error" });

  for (let i = 0; i < filtered.length; i++) {
    tl.setBackgroundRecords(i, results[i]);
    tl.setMajor1Records(i, events[i]);
  }

  // Reset backward-pagination state: the initial fetch loaded [buildStart-24h,
  // buildStart], so that is the current floor for each camera.
  pbRecFloor = filtered.map(() => buildStart - 24 * 3600 * 1000);
  pbRecEarliest = earliests.slice();
  pbRecPageLoading = filtered.map(() => false);
  pbRecPageDone = filtered.map(() => false);
  tl.setRequestMoreBackgroundDataCallback((idx) => { loadOlderRecordings(idx); });

  tl.setTimeSelectedCallback((_tlIdx, msec, _record) => {
    updatePlaybackClock(msec);
    for (const cam of pbCams) {
      const tile = $(`#wall .wall-tile[data-id="${CSS.escape(cam.id)}"]`);
      if (tile) setTilePlaybackLoading(tile);
    }
    startVodPlayback(pbCams, msec);
  });

  tl.setLiveCallback((_tlIdx, isLive) => {
    // The timeline fires this on EVERY draw while the cursor sits within 1s
    // of "now" (the snap animation, hover redraws, the present-edge refresh).
    // Latch on the not-live -> live edge so we tear down VOD and rebuild the
    // live tiles exactly once; setTileMode destroys+recreates the MSE
    // connection, so re-running it per draw caused several reconnects per
    // camera on a single click.
    if (!isLive) { pbLive = false; return; }
    if (pbLive) return;
    pbLive = true;
    // A tap near the live edge also armed the 500ms time-selection timer,
    // which would restart VOD over the tiles we're about to put live. Cancel
    // it so "go live" wins.
    if (pbTimeline) { clearTimeout(pbTimeline.timerSelectedId); pbTimeline.timerSelectedId = 0; }
    killVods();
    // Same reset goLiveEdge() does: with no VOD left, the control is idle,
    // so it must not keep showing the "pause" glyph from the scrub that was
    // just torn down.
    setPlayButtonState(true);
    updatePlaybackClock(Date.now());
    for (const cam of pbCams) {
      const tile = $(`#wall .wall-tile[data-id="${CSS.escape(cam.id)}"]`);
      if (tile) setTileMode(tile, cam, "live");
    }
  });

  let initMsec;
  if (preservedPbState) {
    tl.intervalMsec = preservedPbState.intervalMsec;
    initMsec = preservedPbState.selectedMsec;
    preservedPbState = null;
  } else {
    const defaultMsec = Date.now() - PB_START_OFFSET_MS;
    const halfInterval = PB_DEFAULT_INTERVAL / 2;
    let latestMsec = 0;
    for (const evs of events) {
      for (const e of evs) {
        if (e.timestampMsec > latestMsec) latestMsec = e.timestampMsec;
      }
    }
    for (const recs of results) {
      for (const r of recs) {
        const end = r.timestampMsec + r.durationMsec;
        if (end > latestMsec) latestMsec = end;
      }
    }
    if (latestMsec > 0 && Math.abs(latestMsec - defaultMsec) > halfInterval) {
      initMsec = latestMsec;
    } else {
      initMsec = defaultMsec;
    }
  }
  tl.setCurrent(initMsec);
  updatePlaybackClock(initMsec);

  if (myGen !== pbBuildGen) return null;
  pbTimeline = tl;

  // Poll the present edge so recordings finalized after this build appear on
  // the timeline while playing. Cleared in teardownPlaybackTimeline.
  if (pbRefreshTimer) clearInterval(pbRefreshTimer);
  pbRefreshTimer = setInterval(refreshTimelineEdge, PB_REFRESH_INTERVAL_MS);

  resizePbCanvas();
  tl.draw();
  syncPlaybackEvents();

  const hasRecording = (cam) => {
    const idx = filtered.indexOf(cam);
    if (idx < 0) return false;
    return findRecordAt(tl.getBackgroundRecords(idx), initMsec) !== null;
  };

  return { initMsec, hasRecording };
}

// claimPlaybackLoad bumps pbLoadGen and returns the new value. Called by the
// caller of buildPlaybackTimeline as the first step of a new playback load,
// so the bump can be used to detect a superseded in-flight load. teardown
// resets state but does NOT bump pbLoadGen anymore — the bump is the caller's
// signal that it owns the new generation, and self-bumping via teardown
// would always invalidate the caller itself.
export function claimPlaybackLoad() {
  return ++pbLoadGen;
}

export function teardownPlaybackTimeline() {
  if (pbTimeline) {
    preservedPbState = {
      intervalMsec: pbTimeline.getInterval(),
      selectedMsec: pbTimeline.getCurrent(),
    };
  }
  pbBuildGen++;
  pbSelectGen++;
  pbLive = false;
  if (pbRefreshTimer) { clearInterval(pbRefreshTimer); pbRefreshTimer = null; }
  pbRefreshing = false;
  suspendedByVisibility = false;
  suspendedAutoUnpause = false;
  killVods();
  pbTimeline = null;
  pbCams = [];
  playbackBarState.events = [];
  clearPlaybackClock();
  const canvas = $("#pb-canvas");
  if (canvas) canvas.style.height = "";
}

// suspendPlayback freezes the playback session while the tab is hidden: the
// wall-clock cursor (Date.now()-based) would otherwise keep advancing while
// the videos are paused by the wall's visibility handler, so returning to
// the tab would land the cursor minutes ahead of the frame on screen —
// firing bogus "No recording" overlays and mis-stamping clips/share links.
// Stops both background tickers and, when the session was playing, pauses
// it through setVodPaused so the resume adjustment re-anchors the cursor.
// A pause the user initiated themselves is remembered but not auto-resumed.
export function suspendPlayback() {
  if (suspendedByVisibility) return;
  suspendedByVisibility = true;
  suspendedAutoUnpause = !vodPaused && vodPlaybackStartTime > 0;
  if (pbRefreshTimer) { clearInterval(pbRefreshTimer); pbRefreshTimer = null; }
  if (vodCursorTimer) { clearInterval(vodCursorTimer); vodCursorTimer = null; }
  if (suspendedAutoUnpause) setVodPaused(true);
}

// resumePlayback reverses suspendPlayback: unpauses only what we paused
// (setVodPaused's resume path shifts vodPlaybackStartTime by the hidden
// duration, so the cursor continues from where it left off), then restarts
// the tickers if the timeline is still alive. No-op when not suspended.
export function resumePlayback() {
  if (!suspendedByVisibility) return;
  suspendedByVisibility = false;
  if (suspendedAutoUnpause) {
    suspendedAutoUnpause = false;
    setVodPaused(false);
  }
  if (!pbTimeline) return;
  if (pbRefreshTimer) clearInterval(pbRefreshTimer);
  pbRefreshTimer = setInterval(refreshTimelineEdge, PB_REFRESH_INTERVAL_MS);
  if (vodPlaybackStartTime > 0 && !vodPaused) startVodCursor();
}

function resizePbCanvas() {
  const canvas = $("#pb-canvas");
  if (!canvas || !pbTimeline) return;
  void canvas.clientHeight;
  const dpr = window.devicePixelRatio || 1;
  canvas.width = canvas.clientWidth * dpr;
  canvas.height = canvas.clientHeight * dpr;
  const ctx = canvas.getContext("2d");
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  pbTimeline.draw();
}

// setPlayButtonState updates the playback-bar store; PlaybackBar.svelte renders
// the play/pause glyph and aria-label from it. The glyph names the action a click performs, so a paused
// timeline shows "play". Single writer, so the three call sites (toggle,
// playback start, go-live) can't drift.
function setPlayButtonState(paused) {
  playbackBarState.paused = paused;
}

// Format the cursor's wall-clock for the transport readout. Same-day times
// stay compact (HH:MM:SS); earlier dates get a short date prefix so a jump
// into yesterday is visible at a glance.
export function formatPlaybackClock(msec) {
  const d = new Date(msec);
  const now = new Date();
  const locale = getLang();
  const time = d.toLocaleTimeString(locale, { hour: "2-digit", minute: "2-digit", second: "2-digit" });
  if (d.toDateString() === now.toDateString()) return time;
  const date = d.toLocaleDateString(locale, { month: "short", day: "numeric" });
  return `${date} ${time}`;
}

let lastClockText = "";
function updatePlaybackClock(msec) {
  if (!Number.isFinite(msec)) { clearPlaybackClock(); return; }
  const text = formatPlaybackClock(msec);
  if (text === lastClockText) return;
  lastClockText = text;
  playbackBarState.timeText = text;
}

function clearPlaybackClock() {
  lastClockText = "";
  playbackBarState.timeText = "";
}

// --- Transport actions (called by PlaybackBar.svelte and the key handler) ---

export function togglePlayback() {
  // vodPaused is the source of truth, not the DOM. Reading videos[0].paused
  // asked whichever tile happens to be first: one paused because the cursor
  // sits in its coverage gap reported "everything is paused" while playback
  // was in fact running, so the click flipped the glyph to "pause" and left
  // setVodPaused a no-op. setVodPaused drives the videos and the cursor.
  if (!vodInstances.size) return;
  setVodPaused(!vodPaused);
  setPlayButtonState(vodPaused);
  updatePlaybackClock(vodPaused ? vodCursorMsec(vodPausedAt || Date.now()) : vodCursorMsec());
}

export function goLiveEdge() {
  if (!pbTimeline) return;
  const now = Date.now();
  pbTimeline.setCurrent(now);
  pbTimeline.draw();
  setPlayButtonState(true);
  updatePlaybackClock(now);
}

// seekToRecord parks the cursor at `rec`'s start and restarts playback there.
function seekToRecord(rec) {
  if (!rec || !pbTimeline) return;
  pbTimeline.setCurrent(rec.timestampMsec);
  pbTimeline.draw();
  updatePlaybackClock(rec.timestampMsec);
  startVodPlayback(pbCams, rec.timestampMsec);
}

// seekToEvent jumps the playback cursor to a motion event's start and restarts
// the VOD players there (used by the playback-bar events popover).
export function seekToEvent(ev) {
  if (!pbTimeline || !ev) return;
  const msec = Math.min(Math.max(ev.msec || 0, 0), Date.now());
  pbTimeline.setCurrent(msec);
  pbTimeline.draw();
  updatePlaybackClock(msec);
  startVodPlayback(pbCams, msec);
}

// stepRecording jumps to the previous (dir < 0) or next (dir > 0) marker on the
// selected lane: coverage segments by default, event markers when `events` is
// set. Shared by the j/l/p/n keys and the on-screen prev/next buttons, which is
// the whole point — the buttons are the only way to reach this on a phone.
export function stepRecording(dir, events = false) {
  if (!pbTimeline) return;
  const lane = pbTimeline.timelineSelected;
  const recs = (events ? pbTimeline.getMajor1Records(lane) : pbTimeline.getBackgroundRecords(lane)) || [];
  const cur = pbTimeline.getCurrent();
  seekToRecord(dir < 0 ? pbTimeline.getPrevRecord(cur, recs) : pbTimeline.getNextRecord(cur, recs));
}

// setPlaybackSpeed is the single writer for the playback rate. Both speed
// controls — the button group (desktop) and the <select> (mobile, where the
// group's ~160px is half the screen) — render from playbackBarState, so
// whichever one the user touched, the other agrees.
export function setPlaybackSpeed(next) {
  if (!Number.isFinite(next) || next <= 0) return;
  // Re-anchor first, while pbSpeed is still the OLD value: the cursor mapping
  // is a single rate applied to the whole elapsed span, so changing the rate
  // without re-basing would retroactively re-time everything already played.
  reanchorVodCursor();
  pbSpeed = next;
  playbackBarState.speed = next;
  for (const h of vodInstances.values()) {
    const m = h && h.media;
    if (m) m.playbackRate = next;
  }
}

// increaseInterval widens the visible window (zoom out); negative direction
// steps toward zoom in. The buttons and +/- keys share these.
export function zoomTimeline(direction) {
  if (!pbTimeline) return;
  if (direction < 0) pbTimeline.increaseInterval();
  else pbTimeline.decreaseInterval();
}

export function openGotoPicker(input) {
  if (!pbTimeline || !input) return;
  input.value = toLocalDatetimeValue(pbTimeline.getCurrent());
  // showPicker() where supported; otherwise focusing opens the native UI.
  if (typeof input.showPicker === "function") {
    try { input.showPicker(); return; } catch {}
  }
  input.focus();
}

export function jumpToDatetimeValue(value) {
  if (!pbTimeline || !value) return;
  const msec = new Date(value).getTime();
  if (Number.isNaN(msec)) return;
  const clamped = Math.min(msec, Date.now());
  pbTimeline.setCurrent(clamped);
  pbTimeline.draw();
  updatePlaybackClock(clamped);
  startVodPlayback(pbCams, clamped);
}

// seekPlaybackBy nudges the cursor relative to where it is now (arrow keys).
// The timeline and clock move immediately; the HLS players restart after a
// short debounce so holding a key coalesces into one restart at the end.
export function seekPlaybackBy(deltaMs) {
  if (!pbTimeline || !Number.isFinite(deltaMs)) return;
  const current = pbTimeline.getCurrent();
  const next = Math.min(Math.max(current + deltaMs, 0), Date.now());
  if (next === current) return;
  pbTimeline.setCurrent(next);
  pbTimeline.draw();
  updatePlaybackClock(next);
  if (pbSeekTimer) clearTimeout(pbSeekTimer);
  pbSeekTimer = setTimeout(() => {
    pbSeekTimer = null;
    if (pbTimeline) startVodPlayback(pbCams, next);
  }, 180);
}

// Unlike the rest of playback, the timeline cursor is intentionally NOT
// mirrored into the URL as it moves; this button is the one place a precise
// moment (current filter + cursor) is turned into a shareable link.
export function shareCurrentMoment() {
  if (!pbTimeline) return;
  shareMoment(Math.floor(pbTimeline.getCurrent() / 1000));
}

export function setupPlaybackCanvas(canvas) {
  if (!canvas) return () => {};
  const ac = new AbortController();
  const { signal } = ac;
  let resizeObserver = null;

  // ----- Timeline pointer interaction (mouse + touch) -----
  //
  // One pointer: drag to pan the window, release without moving to seek.
  // Two pointers: pinch to zoom. Touch has no wheel and no +/- keys, so
  // before this a phone was stuck in whatever window the view loaded with
  // and could only tap inside it. Pointer events cover mouse and touch in
  // one path, so the desktop gains drag-to-pan for free while click-to-seek
  // survives via the slop test below.
  //
  // `touch-action: none` on .pb-canvas (style.css) is what stops the browser
  // from claiming these same gestures for page scroll / pinch-zoom. The old
  // `click` listener is gone on purpose: a tap already seeks from pointerup,
  // and keeping both would seek twice per tap.
  const TAP_SLOP_PX = 8;        // total travel still counted as a tap, not a drag
  const pointers = new Map();   // live pointerId -> last clientX
  let dragStartX = 0;
  let dragMoved = false;        // set once travel passes the slop, or on any pinch
  let pinchStartSpan = 0;
  let pinchStartInterval = 0;

  // Horizontal separation of the two fingers. The timeline only maps time to
  // x, so the vertical component of a pinch is noise.
  const pinchSpan = () => {
    const [a, b] = [...pointers.values()];
    return Math.max(Math.abs(a - b), 1);
  };
  const canvasOffset = (e) => {
    const r = canvas.getBoundingClientRect();
    return { offsetX: e.clientX - r.left, offsetY: e.clientY - r.top };
  };

  canvas.addEventListener("pointerdown", (e) => {
    if (!pbTimeline) return;
    canvas.setPointerCapture(e.pointerId);
    pointers.set(e.pointerId, e.clientX);
    if (pointers.size === 1) {
      dragStartX = e.clientX;
      dragMoved = false;
    } else if (pointers.size === 2) {
      pinchStartSpan = pinchSpan();
      pinchStartInterval = pbTimeline.getInterval();
      dragMoved = true;  // a pinch must never also register as a tap-to-seek
    }
  }, { signal });

  canvas.addEventListener("pointermove", (e) => {
    if (!pbTimeline || !pointers.has(e.pointerId)) return;
    const prevX = pointers.get(e.pointerId);
    pointers.set(e.pointerId, e.clientX);
    if (pointers.size >= 2) {
      // The visible window scales inversely with finger separation: spreading
      // the fingers shows less time (zooms in), pinching them shows more.
      pbTimeline.setInterval(pinchStartInterval * (pinchStartSpan / pinchSpan()));
      return;
    }
    if (Math.abs(e.clientX - dragStartX) > TAP_SLOP_PX) dragMoved = true;
    // onScroll(deltaX) moves the cursor back in time for a positive delta, so
    // passing the raw pointer delta makes the footage follow the finger.
    if (dragMoved && e.clientX !== prevX) pbTimeline.onScroll(e.clientX - prevX);
  }, { signal });

  // A tap only seeks once the LAST pointer lifts: releasing one finger of a
  // pinch leaves dragMoved set, so it can't be mistaken for a tap.
  const endPointer = (e) => {
    if (!pointers.delete(e.pointerId)) return;
    if (canvas.hasPointerCapture(e.pointerId)) canvas.releasePointerCapture(e.pointerId);
    if (pointers.size) return;
    if (!dragMoved) pbTimeline?.onSingleTapUp(canvasOffset(e));
    dragMoved = false;
  };
  canvas.addEventListener("pointerup", endPointer, { signal });
  canvas.addEventListener("pointercancel", endPointer, { signal });

  canvas.addEventListener("wheel", (e) => {
    if (!pbTimeline) return;
    e.preventDefault();
    if (e.ctrlKey) {
      if (e.deltaY < 0) pbTimeline.increaseInterval();
      else pbTimeline.decreaseInterval();
    } else {
      pbTimeline.onScroll(e.deltaX || e.deltaY);
    }
  }, { passive: false, signal });
  if (typeof ResizeObserver !== "undefined") {
    resizeObserver = new ResizeObserver(() => {
      if (pbTimeline) resizePbCanvas();
    });
    resizeObserver.observe(canvas);
  }

  // ----- Hover tooltip on canvas (only on recorded segments) -----
  canvas.addEventListener("mousemove", (e) => {
    if (!pbTimeline || !pbCams.length) { pbTimeline?.clearHover(); return; }
    const msec = pbTimeline.msecFromPixel(e.offsetX);
    const OFFSET = 25;
    const numTL = pbTimeline.options.timelines;
    const rowH = (canvas.clientHeight - OFFSET * 2) / numTL;
    const idx = Math.floor((e.offsetY - OFFSET) / rowH);
    if (idx < 0 || idx >= numTL) { pbTimeline.clearHover(); pbTimeline.scheduleDraw(); return; }
    const records = pbTimeline.getBackgroundRecords(idx);
    if (!records || !findRecordAt(records, msec)) { pbTimeline.clearHover(); pbTimeline.scheduleDraw(); return; }
    pbTimeline.setHover(e.offsetX, msec);
    pbTimeline.scheduleDraw();
  }, { signal });
  canvas.addEventListener("mouseleave", () => { pbTimeline?.clearHover(); pbTimeline?.scheduleDraw(); }, { signal });

  // Transport buttons, speed controls, zoom, jump-to-time and share are wired
  // directly in PlaybackBar.svelte to the exported actions above; only the
  // canvas pointer/wheel/hover interaction lives here.
  return () => {
    ac.abort();
    resizeObserver?.disconnect();
  };
}

// buildShareLink builds an absolute URL that reopens the current playback view
// (camera or location filter, or all cameras) positioned at wall-clock `tSec`.
// Consumed by app-shell's parseUrlState/applyUrlState on load.
function buildShareLink(tSec) {
  const { wallFilter } = getState();
  const u = new URL(window.location.href);
  u.search = "";
  u.searchParams.set("view", "playback");
  if (wallFilter.type === "cam") u.searchParams.set("cam", wallFilter.value);
  else if (wallFilter.type === "loc") u.searchParams.set("loc", wallFilter.value);
  u.searchParams.set("t", String(tSec));
  return u.toString();
}

async function shareMoment(tSec) {
  const link = buildShareLink(tSec);
  // The async Clipboard API needs a secure context (https / localhost). Fall
  // back to a hidden-textarea copy, then to a prompt the user can copy from.
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(link);
      toast(t("pb.share_copied"), { type: "success" });
      return;
    }
  } catch {}
  if (legacyCopy(link)) {
    toast(t("pb.share_copied"), { type: "success" });
    return;
  }
  window.prompt(t("pb.share_prompt"), link);
}

function legacyCopy(text) {
  try {
    const ta = document.createElement("textarea");
    ta.value = text;
    ta.setAttribute("readonly", "");
    ta.style.position = "fixed";
    ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.select();
    const ok = document.execCommand("copy");
    ta.remove();
    return ok;
  } catch {
    return false;
  }
}

// Formats an epoch-ms value as the local "YYYY-MM-DDTHH:MM:SS" string a
// datetime-local input expects (its value is always local, no timezone).
function toLocalDatetimeValue(msec) {
  const d = new Date(msec);
  const p = (n) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}

// ---------- HLS VOD playback (embedded engine) ----------
//
// Plays the recordings timeline via one hls.js VOD instance per camera
// tile, fed by /api/camera/{id}/recordings/hls/playlist.m3u8. hls.js
// handles seeking and buffering natively (best responsiveness). Coverage
// gaps between segments are signaled with EXT-X-DISCONTINUITY in the
// playlist; the player (hls.js, VLC, ExoPlayer, AVPlayer) resets
// decoder state and seeks to the next keyframe at the gap per the HLS
// spec.
//
// The timeline cursor is driven by wall-clock, NOT by the player's
// currentTime. This matters at gaps: the player seeks over the gap
// (its currentTime jumps), but the cursor keeps advancing smoothly so
// the wall-clock of the playback remains monotonic. The cursor equals
//
//     playbackStartMsec + (Date.now() - playbackStartTime) * pbSpeed
//
// where playbackStartMsec is the wall-clock of the scrub position and
// playbackStartTime is when this playback session started. The pbSpeed
// factor is what keeps the cursor on the frame actually being shown when
// the user picks 0.5x/1.5x/2x — the videos consume footage at that rate,
// so the cursor must too (see vodCursorMsec / reanchorVodCursor).
//
// Per-tile "No recording" overlays are shown whenever the cursor's
// wall-clock falls inside a coverage gap. The tile's video is paused
// (the player has seek-past on the discontinuity, so the video is
// already at the next keyframe) and the overlay hides it; when the
// cursor exits the gap the tile's HLS instance is reinitialized at the
// cursor's current position so playback resumes in sync.
//
// Note: each hls.js runs its own clock, so the videos drift apart
// over time. We don't try to re-sync (any snap implies destroy + reload
// + re-buffer, which is visible as a glitch); the cursor is the source
// of truth and the videos are best-effort aligned. Scrubbing resets
// everything.

const PB_VOD_WINDOW_MS = 60 * 60 * 1000; // forward window loaded per scrub (1h)
let vodInstances = new Map();            // camId -> Hls
let vodCursorTimer = null;
let vodPlaybackStartTime = 0;           // Date.now() at the start of the current scrub
let vodPlaybackStartMsec = 0;           // wall-clock of the scrub position
let vodPaused = false;                  // wall-clock cursor respects user pause
let vodPausedAt = 0;                    // Date.now() when paused (for elapsed adjustment on resume)
let vodStartGen = 0;                    // bumped by killVods; a startVodPlayback that awaited across a bump is stale

// vodCursorMsec maps a real-time instant to the wall-clock the playback is
// showing. The videos run at pbSpeed, so a second of real time advances the
// footage by pbSpeed seconds — without that factor the cursor (and everything
// keyed off it: the gap state machine, "share this moment", the clip in/out
// marks) drifts away from the frame on screen as soon as the speed leaves 1x.
// `at` defaults to now; pass vodPausedAt to read the frozen cursor of a paused
// timeline.
function vodCursorMsec(at = Date.now()) {
  return vodPlaybackStartMsec + (at - vodPlaybackStartTime) * pbSpeed;
}

// reanchorVodCursor re-bases the anchor onto the current cursor position, so a
// pbSpeed change only applies from here on instead of retroactively rescaling
// the time already played. Call it BEFORE assigning the new pbSpeed (it reads
// the old one). While paused the cursor is frozen at vodPausedAt, so anchor
// there — setVodPaused's resume adjustment then still lands on the same point.
function reanchorVodCursor() {
  if (!vodPlaybackStartTime) return; // nothing playing
  const ref = vodPaused ? vodPausedAt : Date.now();
  vodPlaybackStartMsec = vodCursorMsec(ref);
  vodPlaybackStartTime = ref;
}

function tileOf(camId) {
  return $(`#wall .wall-tile[data-id="${CSS.escape(camId)}"]`);
}

function vodPlaylistUrl(camId, startMsec) {
  const start = new Date(startMsec).toISOString();
  const end = new Date(Math.min(startMsec + PB_VOD_WINDOW_MS, Date.now())).toISOString();
  const p = new URLSearchParams({ start, end });
  return `/api/camera/${encodeURIComponent(camId)}/recordings/hls/playlist.m3u8?${p}`;
}

function showTileBuffering(tile) {
  const camId = tile?.dataset?.id;
  if (!camId) return;
  const ov = getTileOverlay(camId);
  if (ov && ov.kind !== "buffering") return;
  setTileOverlay(camId, { kind: "buffering", text: t("loading") });
}

function hideTileBuffering(camId) {
  clearTileOverlay(camId, ["buffering"]);
}

// wireTileBuffering shows/hides the tile's buffering overlay on the video's
// waiting/playing events. The <video> element is reused across gap exits
// (reinitTileVideo), so wire once per element — otherwise every gap crossing
// stacks another pair of handlers on the same video.
function wireTileBuffering(video, tile) {
  if (video._bufferingWired) return;
  video._bufferingWired = true;
  video.addEventListener("waiting", () => showTileBuffering(tile));
  video.addEventListener("playing", () => hideTileBuffering(tile?.dataset?.id));
}

export function killVods() {
  vodStartGen++;
  if (pbSeekTimer) { clearTimeout(pbSeekTimer); pbSeekTimer = null; }
  if (vodCursorTimer) { clearInterval(vodCursorTimer); vodCursorTimer = null; }
  for (const h of vodInstances.values()) { try { h.destroy(); } catch {} }
  vodInstances.clear();
  vodPlaybackStartTime = 0;
  vodPlaybackStartMsec = 0;
  vodPaused = false;
  vodPausedAt = 0;
  suspendedByVisibility = false;
  suspendedAutoUnpause = false;
  // Clear transient playback overlays (buffering, gap, error, connection
  // lost) across the wall. Persistent callers (setTilePlaybackLoading /
  // showVodNoRecording) set their own state before/after this teardown; the
  // keyboard jumps (j/l/p/n) and the date input call startVodPlayback ->
  // killVods without going through setTilePlaybackLoading, so without this
  // an old "No recording" gap overlay stayed on top of the fresh video.
  const transient = ["buffering", "connection-lost", "gap", "error"];
  for (const tile of $$("#wall .wall-tile")) {
    const camId = tile.dataset.id;
    clearTileOverlay(camId, transient);
    setTileRetry(camId, null);
  }
}

// setVodPaused toggles the wall-clock cursor and every vod video
// together. Used by the playback bar's play/pause button so the cursor
// freezes at the current wall-clock and the videos stop, then resume
// together from the same point. The cursor's elapsed time at the moment
// of pause is preserved across the pause by shifting vodPlaybackStartTime
// forward on resume, so a long pause doesn't "skip" the wall-clock
// forward when playback continues.
export function setVodPaused(paused) {
  if (vodPaused === paused) return;
  vodPaused = paused;
  if (paused) {
    vodPausedAt = Date.now();
    for (const h of vodInstances.values()) {
      const m = h && h.media;
      if (m) { try { m.pause(); } catch {} }
    }
  } else {
    const dt = Date.now() - vodPausedAt;
    if (dt > 0) vodPlaybackStartTime += dt;
    for (const h of vodInstances.values()) {
      const m = h && h.media;
      if (m) { try { m.play().catch(() => {}); } catch {} }
    }
  }
  updatePlaybackClock(paused ? vodCursorMsec(vodPausedAt || Date.now()) : vodCursorMsec());
}

// frameStep nudges every VOD video by deltaSec while paused and shifts the
// wall-clock cursor mapping by the same amount so the timeline (and the
// resume point) tracks the step. No-op when not paused or no videos exist.
export function frameStep(deltaSec) {
  if (!vodPaused || !vodInstances.size) return;
  for (const h of vodInstances.values()) {
    const m = h && h.media;
    if (m) { try { m.currentTime = Math.max(0, m.currentTime + deltaSec); } catch {} }
  }
  vodPlaybackStartMsec += deltaSec * 1000;
  if (pbTimeline) {
    const next = pbTimeline.getCurrent() + deltaSec * 1000;
    pbTimeline.setCurrent(next);
    pbTimeline.draw();
    updatePlaybackClock(next);
  }
}

// showVodNoRecording paints the terminal "no recording" layer (the playlist
// itself had no segments for the requested range, so hls.js never gets a
// source). The <video> element stays in place under the opaque layer so a
// later retry can reuse it without swapping DOM nodes.
export function showVodNoRecording(tile) {
  const camId = tile.dataset.id;
  const v = tile.querySelector("video");
  if (v) { try { v.pause(); } catch {} }
  setTileRetry(camId, null);
  setTileOverlay(camId, { kind: "no-recording", icon: "signal-off", text: t("no_recording") });
  tile.dataset.mode = "playback-no-data";
}

// showVodError paints a retryable failure overlay — a network drop, an
// expired token, a 5xx — which is NOT the same as an empty archive. Painting
// "No recording" here used to hide real outages behind a plausible lie and
// offered no way back without a full scrub.
function showVodError(tile, retry) {
  const camId = tile.dataset.id;
  const v = tile.querySelector("video");
  if (v) { try { v.pause(); } catch {} }
  setTileRetry(camId, () => {
    clearTileOverlay(camId, ["error"]);
    retry();
  });
  setTileOverlay(camId, {
    kind: "error",
    icon: "alert-triangle",
    text: t("playback.load_failed"),
    retry: true,
  });
  tile.dataset.mode = "playback-no-data";
}

// attachVodHls wires one tile's HLS controller: lazy hls.js must already be
// loaded. Fatal errors are split by cause — a 404/204 from the playlist or
// segment endpoint genuinely means "nothing recorded in this window"; every
// other fatal (network, 5xx, auth, decoder) gets a retryable error overlay
// instead of masquerading as an empty archive.
function attachVodHls(tile, cam, video, startMsec) {
  hideTileBuffering(cam.id);
  clearTileOverlay(cam.id, ["loading-playback", "no-recording", "gap", "error"]);
  wireTileBuffering(video, tile);
  const existing = vodInstances.get(cam.id);
  if (existing) { try { existing.destroy(); } catch {} }
  vodInstances.delete(cam.id);

  const hls = new Hls({
    maxBufferLength: vodMaxBufferLength(),
    xhrSetup: (xhr) => { const tk = token(); if (tk) xhr.setRequestHeader("Authorization", `Bearer ${tk}`); },
  });
  // Respect a pause made while the playlist loaded (or before a Retry).
  hls.on(Hls.Events.MANIFEST_PARSED, () => { if (!vodPaused) video.play().catch(() => {}); });
  hls.on(Hls.Events.ERROR, (_e, data) => {
    hideTileBuffering(cam.id);
    if (!data || !data.fatal) return;
    try { hls.destroy(); } catch {}
    vodInstances.delete(cam.id);
    const code = data.response?.code;
    if (code === 404 || code === 204) {
      // Throttle the timeline-says-recorded / playlist-says-empty mismatch so
      // a cursor sitting on that record doesn't retry HLS every 250ms.
      tile._vodNoDataAt = Date.now();
      showVodNoRecording(tile);
      return;
    }
    // Retry at the cursor's position at click time, not where this instance
    // started: the other tiles kept playing, so the old start is stale.
    showVodError(tile, () => restartTileVod(tile, cam, vodPaused ? vodCursorMsec(vodPausedAt) : vodCursorMsec()));
  });
  hls.loadSource(vodPlaylistUrl(cam.id, startMsec));
  hls.attachMedia(video);
  video.playbackRate = pbSpeed;
  vodInstances.set(cam.id, hls);
}

// restartTileVod clears the error/no-recording layer, reuses or creates the
// <video>, and reattaches HLS at startMsec — the Retry path for showVodError
// and the playback → playback-no-data recovery.
function restartTileVod(tile, cam, startMsec) {
  clearTileOverlay(cam.id);
  setTileRetry(cam.id, null);
  const media = tile.querySelector(".wall-media") || tile;
  let video = media.querySelector("video");
  if (!video) {
    video = document.createElement("video");
    video.autoplay = true; video.playsInline = true; video.muted = tileMuted(tile);
    video.poster = tile.dataset.poster || "/img/camera-banner.png";
    media.appendChild(video);
  }
  tile.dataset.mode = "playback";
  attachVodHls(tile, cam, video, startMsec);
}

// setTileGapState drives the per-tile gap state machine. Each tile is
// independent so a camera with recording continues playing while a
// camera without recording (cursor in a gap) is paused + overlaid.
//
//   playback → playback-gap  : cursor entered a gap → pause the video
//                               (the player has seeked past the gap and
//                               is showing the next segment; pause +
//                               overlay hides that and signals "no
//                               recording here").
//   playback-gap → playback    : cursor exited a gap → reinit the HLS
//                               instance at the cursor's current wall-
//                               clock so the tile resumes in sync,
//                               hide overlay.
function setTileGapState(tile, cam, inGap, cursorMsec) {
  const mode = tile.dataset.mode;
  if (inGap) {
    if (mode !== "playback-gap" && mode !== "playback-no-data") {
      tile.dataset.mode = "playback-gap";
      // Belt and suspenders: a tile that still held a live MSE handle would
      // otherwise keep reading/writing the <video> under the overlay.
      stopTileLive(cam.id);
      const v = tile.querySelector("video");
      if (v) { try { v.pause(); } catch {} }
      showTileGapOverlay(tile);
    }
  } else {
    if (mode === "playback-gap") {
      tile.dataset.mode = "playback";
      hideTileGapOverlay(tile);
      reinitTileVideo(tile, cam, cursorMsec);
    } else if (mode === "playback-no-data") {
      // The cursor reached a span the timeline says is recorded. If the tile
      // was parked by an HLS 404, retry at most once per throttle window; a
      // tile that simply started the session with no recording retries at once.
      if (tile._vodNoDataAt && Date.now() - tile._vodNoDataAt < VOD_NO_DATA_RETRY_MS) return;
      tile._vodNoDataAt = 0;
      restartTileVod(tile, cam, cursorMsec);
    }
  }
}

function showTileGapOverlay(tile) {
  const camId = tile?.dataset?.id;
  if (!camId) return;
  if (getTileOverlay(camId)?.kind === "gap") return;
  setTileOverlay(camId, { kind: "gap", icon: "signal-off", text: t("no_recording") });
}

function hideTileGapOverlay(tile) {
  clearTileOverlay(tile?.dataset?.id, ["gap"]);
}

// vodMaxBufferLength caps how many seconds each tile's HLS controller buffers
// ahead. With many cameras playing at once, N decoders each holding 30s of
// buffered frames is heavy on memory and the decoder pool, so shrink the buffer
// as the grid grows; a few cameras keep the generous buffer for smoother review.
function vodMaxBufferLength() {
  const n = pbCams.length || 1;
  if (n >= 9) return 8;
  if (n >= 4) return 15;
  return 30;
}

// ensureHls lazy-loads the vendored hls.js on first VOD use, so live-only
// sessions never download it (~610KB, ~185KB gzipped). The <script> tag used
// to be unconditional in index.html. Resolves true when window.Hls is usable;
// never rejects (load failure counts as unusable, like an old browser).
let hlsLoad = null;
function ensureHls() {
  if (window.Hls) return Promise.resolve(true);
  if (!hlsLoad) {
    hlsLoad = new Promise((resolve) => {
      const s = document.createElement("script");
      s.src = "hls.min.js";
      s.onload = () => resolve(true);
      s.onerror = () => resolve(false);
      document.head.appendChild(s);
    });
  }
  return hlsLoad;
}

// reinitTileVideo rebuilds the HLS instance for one tile so playback
// resumes at cursorMsec (the cursor's current wall-clock). The existing
// video element is reused; only the HLS controller is torn down and a
// fresh one is attached loading the playlist from cursorMsec.
function reinitTileVideo(tile, cam, cursorMsec) {
  const video = tile.querySelector("video");
  if (!video) return;
  if (!window.Hls || !Hls.isSupported()) return; // defensive: same guard startVodPlayback uses
  attachVodHls(tile, cam, video, cursorMsec);
}

// startVodPlayback (re)starts VOD playback for every camera tile at
// startMsec. Anchor the cursor to wall-clock first so the per-tile gap
// check (which keys off vodPlaybackStartTime) sees the correct value
// before the first HLS instance is created. Async only for the lazy hls.js
// load — the synchronous teardown (killVods) still runs immediately, so
// callers stay fire-and-forget.
export async function startVodPlayback(cams, startMsec) {
  killVods();
  const gen = vodStartGen;
  const usable = await ensureHls();
  // The first hls.js load can take a while; if the timeline was torn down
  // (back to live) or another scrub started meanwhile, this call is stale —
  // carrying on would swap the <video> of whatever tiles now carry these
  // camera ids (the live wall's) and leave a cursor timer with no timeline.
  if (gen !== vodStartGen || !pbTimeline) return;
  if (!usable || !Hls.isSupported()) {
    for (const cam of cams) {
      setTileOverlay(cam.id, { kind: "loading-playback", text: t("wall.hls_unsupported") });
    }
    return;
  }

  vodPlaybackStartTime = Date.now();
  vodPlaybackStartMsec = startMsec;

  for (const cam of cams) {
    const tile = tileOf(cam.id);
    if (!tile) continue;
    stopTileLive(cam.id); // a tile the timeline had put live
    const media = tile.querySelector(".wall-media") || tile;

    clearTileOverlay(cam.id);
    setTileRetry(cam.id, null);
    const video = document.createElement("video");
    video.autoplay = true; video.playsInline = true; video.muted = tileMuted(tile);
    video.playbackRate = pbSpeed;
    video.poster = tile.dataset.poster || "/img/camera-banner.png";
    const existing = media.querySelector("video");
    if (existing) existing.replaceWith(video); else media.appendChild(video);
      tile.dataset.mode = "playback";
    attachVodHls(tile, cam, video, startMsec);
  }
  vodPaused = false;
  setPlayButtonState(false);
  startVodCursor();
}

// startVodCursor drives the timeline cursor from wall-clock (1x, monotonic)
// and drives the per-tile gap state machine: each tile whose wall-clock
// position falls inside a coverage gap is paused + overlaid, and is
// reinitialized at the cursor's current position when the cursor exits
// the gap. No re-sync: the videos drift slowly because each hls.js runs
// its own clock, and any snap would imply destroy+reload+re-buffer
// (visible glitch). The cursor is the source of truth; the videos
// are best-effort. Scrubbing resets everything.
function startVodCursor() {
  if (vodCursorTimer) clearInterval(vodCursorTimer);
  vodCursorTimer = setInterval(() => {
    if (!pbTimeline || pbTimeline.timerSelectedId) return;
    if (!vodPlaybackStartTime || vodPaused) return;

    const cursorMsec = vodCursorMsec();
    pbTimeline.setCurrent(cursorMsec);
    updatePlaybackClock(cursorMsec);
    pbTimeline.scheduleDraw();

    for (let i = 0; i < pbCams.length; i++) {
      const cam = pbCams[i];
      const tile = tileOf(cam.id);
      if (!tile) continue;
      const records = pbTimeline.getBackgroundRecords(i);
      if (!records) continue;
      const inGap = findRecordAt(records, cursorMsec) === null;
      setTileGapState(tile, cam, inGap, cursorMsec);
    }
  }, 250);
}

// ---------- Keyboard shortcuts (j / k / l / Space) for recordings ----------

export function initPlaybackKeys() {
  // Synchronous handler: e.preventDefault() must run in the same tick as the
  // event, so getState is a static import (not a dynamic import().then(),
  // which resolves a microtask late — by then the page has already scrolled
  // on Space and any focused button has fired).
  const onKeydown = (e) => {
    if (getState().viewMode !== "playback") return;
    const tgt = e.target;
    if (tgt && (tgt.tagName === "INPUT" || tgt.tagName === "TEXTAREA" || tgt.tagName === "SELECT" || tgt.isContentEditable)) return;
    if (!pbTimeline) return;
    if (e.key === "j" || e.key === "l") {
      e.preventDefault();
      stepRecording(e.key === "j" ? -1 : 1);
    } else if (e.key === "k" || e.key === " ") {
      e.preventDefault();
      togglePlayback();
    } else if (e.key === "p" || e.key === "n") {
      // Jump between events (drawn as major markers on the timeline).
      e.preventDefault();
      stepRecording(e.key === "p" ? -1 : 1, true);
    } else if (e.key === "ArrowLeft" || e.key === "ArrowRight") {
      e.preventDefault();
      const stepMs = e.shiftKey ? 60_000 : 10_000;
      seekPlaybackBy(e.key === "ArrowLeft" ? -stepMs : stepMs);
    } else if (e.key === "+" || e.key === "-") {
      e.preventDefault();
      zoomTimeline(e.key === "+" ? -1 : 1);
    } else if (e.key === "," || e.key === ".") {
      // Frame-step backward / forward. Only meaningful while paused.
      e.preventDefault();
      frameStep(e.key === "," ? -PB_FRAME_STEP_SEC : PB_FRAME_STEP_SEC);
    }
  };
  document.addEventListener("keydown", onKeydown);
  return () => document.removeEventListener("keydown", onKeydown);
}

// ---------- Download clip ----------
//
// Downloads a clip from the camera's recordings using the /recordings/get
// endpoint. Triggers a browser download with a descriptive filename.
// `startMsec` is epoch-milliseconds; `durationSec` defaults to 10.

export async function downloadClip(camId, startMsec, durationSec = 10) {
  const blobUrl = await loadPlaybackBlob(camId, startMsec, durationSec);
  const a = document.createElement("a");
  const d = new Date(startMsec);
  const pad = (n) => String(n).padStart(2, "0");
  const stamp = `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}_${pad(d.getHours())}${pad(d.getMinutes())}${pad(d.getSeconds())}`;
  a.href = blobUrl;
  a.download = `eneverre_${camId}_${stamp}.mp4`;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(blobUrl), 60000);
}
