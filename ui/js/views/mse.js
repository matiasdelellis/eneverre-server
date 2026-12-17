// Live playback via MediaSource Extensions, fed by the embedded engine's
// chunked-HTTP fMP4 stream (/api/camera/{id}/live/stream). Used instead of
// hls.js when a camera exposes `live_mse` (embedded-engine mode). Latency is
// ~1-2s. Returns a handle with .destroy() so wall teardown treats it like an
// Hls instance.
//
// Reconnects automatically: a flaky/far camera drops the source periodically,
// which resets the broadcaster and ends this HTTP stream. Instead of going
// black, we rebuild the pipeline and retry until .destroy() is called.
import { makeMsg } from "../util/dom.js";
import { apiFetch } from "../api.js";
import { setCamStatus } from "../ui/cam-status.js";
import { ensureTileBuffering } from "../ui/buffering.js";
import { t } from "../i18n.js";

const TARGET = 1.2;          // seconds of latency to hold at the live edge
const RECONNECT_MS = 1500;   // base wait before retrying after the source drops
const RECONNECT_MAX_MS = 30000; // cap for the exponential reconnect backoff

// attachMse wires `video` to the camera's live MSE stream, reconnecting on
// drops. Returns a handle { destroy() } (or null if MSE is unsupported).
export function attachMse(cam, video) {
  const MSE = window.ManagedMediaSource || window.MediaSource;
  if (!MSE) {
    video.replaceWith(makeMsg(t("mse.unsupported")));
    return null;
  }
  const managedMse = typeof window.ManagedMediaSource !== "undefined";
  // WebKit (Safari) stutters when playbackRate changes; prefer a seek there.
  const ua = window.navigator.userAgent || "";
  const webkit = /AppleWebKit/.test(ua) && !/(Chrome|Chromium|Edg|OPR)\//.test(ua);

  const infoUrl = `/api/camera/${encodeURIComponent(cam.id)}/live/info`;
  const streamUrl = `/api/camera/${encodeURIComponent(cam.id)}/live/stream`;

  let destroyed = false;
  let paused = false;    // hidden tab / off-screen: connection torn down until resume()
  let abort = null;
  let timer = null;      // latency-control interval for the current connection
  let retry = null;      // pending reconnect timeout
  let waitingTimer = null; // delayed buffering overlay for the current connection
  let objectUrl = null;
  let reconnectCount = 0;
  const tile = video.closest(".wall-tile");
  let bufferingEl = null;

  const ensureOverlay = () => {
    bufferingEl = ensureTileBuffering(tile);
    return bufferingEl;
  };
  // Removes the loading/connection-lost overlay. It deliberately does NOT
  // reset reconnectCount: connect() calls this at the start of every attempt,
  // so resetting here made the exponential backoff dead (always 1.5s) and made
  // the "offline + Retry" state unreachable. The counter resets on a successful
  // `playing` event, or explicitly from retryNow/resume.
  const removeOverlay = () => {
    if (bufferingEl) { bufferingEl.remove(); bufferingEl = null; }
  };

  const clearConn = () => {
    if (abort) { try { abort.abort(); } catch {} abort = null; }
    if (timer) { clearInterval(timer); timer = null; }
    if (waitingTimer) { clearTimeout(waitingTimer); waitingTimer = null; }
    if (objectUrl) { try { URL.revokeObjectURL(objectUrl); } catch {} objectUrl = null; }
  };

  const destroy = () => {
    destroyed = true;
    if (retry) { clearTimeout(retry); retry = null; }
    clearConn();
    removeOverlay();
    try {
      video.pause();
      video.playbackRate = 1.0;
      video.removeAttribute("src");
      video.srcObject = null;
      video.load();
    } catch {}
  };

  // Reset the backoff and reconnect immediately (from the Retry button).
  const retryNow = () => {
    if (destroyed) return;
    if (retry) { clearTimeout(retry); retry = null; }
    reconnectCount = 0;
    connect();
  };

  // pause tears the live connection down (aborts the HTTP stream + latency loop)
  // without permanently destroying the handle, so a hidden tab / off-screen tile
  // stops decoding AND stops pulling bytes over the network. resume() rebuilds
  // it. Idempotent.
  const pause = () => {
    if (destroyed || paused) return;
    paused = true;
    if (retry) { clearTimeout(retry); retry = null; }
    clearConn();
    try { video.pause(); } catch {}
  };
  const resume = () => {
    if (destroyed || !paused) return;
    paused = false;
    reconnectCount = 0;
    connect();
  };

  const scheduleReconnect = () => {
    if (destroyed || paused) return;
    clearConn();
    // An error and the stream-end path can both fire for one drop; keep a
    // single pending retry so the backoff schedule stays deterministic.
    if (retry) { clearTimeout(retry); retry = null; }
    reconnectCount++;
    const el = ensureOverlay();
    if (reconnectCount > 3) {
      setCamStatus(cam.id, "offline");
      if (el) {
        el.classList.add("wall-connection-lost");
        el.querySelector(".wall-buffering-text").textContent = t("connection_lost");
        ensureRetryButton(el);
      }
    } else {
      setCamStatus(cam.id, "connecting");
      if (el) {
        el.classList.remove("wall-connection-lost");
        el.querySelector(".wall-buffering-text").textContent = t("loading");
      }
    }
    // Exponential backoff capped at RECONNECT_MAX_MS: transient drops still
    // recover in ~1.5s, but a permanently-dead camera settles to one retry
    // every 30s instead of hammering /live/info + /live/stream forever.
    const delay = Math.min(RECONNECT_MS * 2 ** Math.max(0, reconnectCount - 1), RECONNECT_MAX_MS);
    retry = setTimeout(() => { retry = null; connect(); }, delay);
  };

  // Adds a Retry button to the connection-lost overlay (once).
  const ensureRetryButton = (el) => {
    if (el.querySelector(".wall-retry-btn")) return;
    const btn = document.createElement("button");
    btn.className = "wall-retry-btn";
    btn.type = "button";
    btn.textContent = t("retry");
    btn.addEventListener("click", (e) => { e.stopPropagation(); retryNow(); });
    el.appendChild(btn);
  };

  async function connect() {
    if (destroyed || paused) return;
    removeOverlay();
    setCamStatus(cam.id, "connecting");
    abort = new AbortController();
    const signal = abort.signal;

    let info;
    try {
      const r = await apiFetch(infoUrl, { signal });
      if (r.status === 401) return; // session expired: apiFetch fired the global logout
      if (!r.ok) {
        scheduleReconnect(); // transient (camera reconnecting, engine busy) — retry
        return;
      }
      info = await r.json();
    } catch {
      scheduleReconnect(); // engine/API momentarily unreachable — keep trying
      return;
    }
    if (destroyed) return;
    if (!info.available) {
      // The camera's video codec can't be played in a browser (e.g. H265/HEVC):
      // recording and the RTSP relay still work, but MSE can't. This is
      // permanent for this camera — show a clear message and stop retrying
      // instead of spinning on "connecting" forever.
      if (info.reason === "unsupported_codec") {
        setCamStatus(cam.id, "offline");
        const codec = info.codec || "This codec";
        const msg = t("mse.unsupported_codec", { codec });
        video.replaceWith(makeMsg(msg));
        return;
      }
      scheduleReconnect(); // camera reconnecting
      return;
    }
    if (!MSE.isTypeSupported(info.mime)) {
      // The stream is advertised with its real codec string, but THIS browser
      // can't decode it in MediaSource. For H265/HEVC that is browser/hardware
      // dependent (Safari yes; Firefox/Chrome only with a system HEVC decoder),
      // so give a clear message pointing at the RTSP relay rather than a generic
      // "unsupported". Permanent for this browser — don't retry.
      setCamStatus(cam.id, "offline");
      const isHevc = /hvc1|hev1/i.test(info.mime || "");
      const msg = isHevc
        ? t("mse.hevc_not_supported")
        : t("mse.codec_unsupported");
      video.replaceWith(makeMsg(msg));
      return;
    }

    let ms;
    if (managedMse) {
      ms = new window.ManagedMediaSource();
      video.disableRemotePlayback = true;
      video.srcObject = ms;
      video.removeAttribute("src");
    } else {
      ms = new window.MediaSource();
      objectUrl = URL.createObjectURL(ms);
      video.src = objectUrl;
      video.srcObject = null;
    }
    try {
      await new Promise((res, rej) => {
        ms.addEventListener("sourceopen", res, { once: true });
        signal.addEventListener("abort", rej, { once: true });
      });
    } catch { return; } // aborted (destroy/reconnect)
    if (destroyed) return;

    let sb;
    try {
      sb = ms.addSourceBuffer(info.mime);
      // In segments mode, MSE uses timestamps from the fMP4 fragments.
      sb.mode = "segments";
    } catch { scheduleReconnect(); return; }
    // Safari's native controls show a live label for an unbounded stream.
    if (webkit) { try { ms.duration = Infinity; } catch {} }

    // Keep incoming fragments in arrival order while an append or removal is
    // pending, but bound the queue so a slow/stalled SourceBuffer can't grow
    // memory without limit: drop the connection and reconnect instead.
    const MAX_PENDING_BYTES = 8 * 1024 * 1024;
    const queue = [];
    let queueBytes = 0;
    let started = false;
    const active = () => !signal.aborted && !destroyed;
    const pump = () => {
      if (!active() || ms.readyState !== "open" || !sb || sb.updating || !queue.length) return;
      try {
        sb.appendBuffer(queue[0]);
        queueBytes -= queue[0].byteLength;
        queue.shift();
      } catch (err) {
        // A full SourceBuffer: evict played history down to a short tail and
        // retry this chunk on updateend. Dropping it instead would cut an fMP4
        // fragment out of the stream and corrupt decoding until reconnect.
        if (err && err.name === "QuotaExceededError" && video.buffered.length) {
          const s = video.buffered.start(0);
          const keep = Math.max(s, video.currentTime - 1);
          if (keep > s) {
            try { sb.remove(s, keep); return; } catch { /* fall through */ }
          }
        }
        // Anything else (InvalidStateError after a decode error, or a quota
        // we can't free) means this MediaSource is dead: every later append
        // would throw too while the reader kept pulling bytes into the void
        // and the tile sat frozen. Rebuild the pipeline instead.
        scheduleReconnect();
      }
    };
    // Asynchronous parser errors also require a fresh MSE session.
    sb.addEventListener("error", () => {
      if (active()) scheduleReconnect();
    });
    sb.addEventListener("updateend", () => {
      // A pending updateend can fire after the MediaSource was detached
      // (reconnect/pause/destroy); touching its SourceBuffer then throws
      // InvalidStateError on Safari. Also ignore stale errors from a dead
      // connection so they can't schedule a second reconnect.
      if (!active() || ms.readyState !== "open" || !ms.sourceBuffers.length) return;
      if (!sb.updating && video.buffered.length) {
        try {
          if (typeof ms.setLiveSeekableRange === "function") {
            ms.setLiveSeekableRange(video.buffered.start(0), video.buffered.end(video.buffered.length - 1));
          }
        } catch {}
        // Trim already-played history in small slices kept behind the play head.
        // The old approach let the buffer grow to 30s then removed ~15s at once:
        // a large remove (and nearing the SourceBuffer's size cap) briefly
        // disturbs the buffered range and stalls the <video> once per cycle — the
        // visible ~30s hiccup. This does NOT affect live latency: the play head
        // still rides ~TARGET (1.2s) behind the live edge; KEEP_BEHIND is only
        // retained past frames (memory), not delay. Kept small but above a
        // typical camera GOP so a remove never deletes the current GOP's
        // keyframe (which would stall decoding).
        const KEEP_BEHIND = 6; // seconds of history kept behind the play head
        const SLICE = 4;       // only trim after this much extra history accrues
        const s = video.buffered.start(0);
        if (video.currentTime - s > KEEP_BEHIND + SLICE) {
          try { sb.remove(s, video.currentTime - KEEP_BEHIND); return; } catch {}
        }
      }
      if (!started && video.buffered.length) {
        const e = video.buffered.end(video.buffered.length - 1);
        if (e - video.buffered.start(0) >= 0.6) {
          started = true;
          video.currentTime = Math.max(video.buffered.start(0), e - TARGET);
          video.play().catch(() => {});
        }
      }
      pump();
    });

    // Scope these to the per-connection AbortSignal so they are removed when the
    // connection is torn down (reconnect / pause / destroy). Without { signal }
    // they stack up on the persistent <video> element on every reconnect — a
    // flaky camera retrying for hours would accumulate hundreds of live handlers.
    // waitingTimer lives in the attachMse scope (cleared by clearConn) so a
    // destroy during the 2s delay can't fire ensureOverlay on a dead tile.
    video.addEventListener("waiting", () => {
      if (!tile || tile.querySelector(".wall-buffering")) return;
      if (!video.buffered.length) {
        if (!waitingTimer) waitingTimer = setTimeout(() => {
          if (!video.paused) { const el = ensureOverlay(); if (el) el.classList.remove("wall-connection-lost"); }
        }, 2000);
        return;
      }
      for (let i = 0; i < video.buffered.length; i++) {
        if (video.buffered.start(i) > video.currentTime && video.buffered.start(i) - video.currentTime < 1) {
          video.currentTime = video.buffered.start(i) + 0.01;
          break;
        }
      }
    }, { signal });
    video.addEventListener("playing", () => {
      if (waitingTimer) { clearTimeout(waitingTimer); waitingTimer = null; }
      reconnectCount = 0; // healthy stream: the next drop starts a fresh backoff
      removeOverlay();
      setCamStatus(cam.id, "online");
    }, { signal });
    // A decode error puts the element (and its MediaSource) into a terminal
    // state that no further append recovers from.
    video.addEventListener("error", () => scheduleReconnect(), { signal });

    timer = setInterval(() => {
      if (!started || !video.buffered.length) return;
      const end = video.buffered.end(video.buffered.length - 1);
      const behind = end - video.currentTime;
      if (webkit) {
        // WebKit may stutter if playbackRate changes. Seek only when far behind.
        if (behind > 5) {
          video.currentTime = Math.max(video.buffered.start(video.buffered.length - 1), end - TARGET);
        }
        return;
      }
      if (behind > 5) { video.currentTime = end - TARGET; video.playbackRate = 1.0; }
      else if (behind > TARGET + 0.8) video.playbackRate = 1.08;
      else video.playbackRate = 1.0;
    }, 1000);

    try {
      // timeoutMs 0: this is the long-lived chunked live stream — an
      // inactivity timeout would tear it down every 15s; reconnect logic
      // below owns recovery instead.
      const resp = await apiFetch(streamUrl, { signal, timeoutMs: 0 });
      if (!resp.ok || !resp.body) throw new Error(`HTTP ${resp.status}`);
      const reader = resp.body.getReader();
      while (true) {
        const { done, value } = await reader.read();
        if (done || destroyed) break;
        if (!value || !value.byteLength) continue;
        // Always accept one oversized fragment when nothing is queued so a
        // single large chunk can't trigger a reconnect loop; bound only the
        // backlog waiting behind an in-flight append/remove.
        if (queue.length && queueBytes + value.byteLength > MAX_PENDING_BYTES) {
          scheduleReconnect();
          return;
        }
        queue.push(value);
        queueBytes += value.byteLength;
        pump();
      }
    } catch {
      // fall through to reconnect
    }
    // stream ended (source dropped / broadcaster reset) — reconnect unless torn down
    if (!destroyed && !signal.aborted) scheduleReconnect();
  }

  connect();
  return { destroy, pause, resume };
}

// captureVideoFrame grabs the currently-displayed frame from an already-playing
// <video> element and returns it as a JPEG data URL, or null if the element has
// no decoded frame yet (not enough data, zero dimensions, or a tainted canvas).
// The wall calls this on its live tiles to refresh sidebar thumbnails without
// opening a second stream — the browser is already decoding the frame.
// `maxWidth` (0 = native) downscales the frame so thumbnails stay small.
export function captureVideoFrame(video, { maxWidth = 0, quality = 0.7 } = {}) {
  if (!video || video.readyState < 2 || !video.videoWidth || !video.videoHeight) {
    return null;
  }
  try {
    let w = video.videoWidth;
    let h = video.videoHeight;
    if (maxWidth > 0 && w > maxWidth) {
      h = Math.round((h * maxWidth) / w);
      w = maxWidth;
    }
    const canvas = document.createElement("canvas");
    canvas.width = w;
    canvas.height = h;
    canvas.getContext("2d").drawImage(video, 0, 0, w, h);
    return canvas.toDataURL("image/jpeg", quality);
  } catch {
    return null;
  }
}
