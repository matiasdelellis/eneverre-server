# Embedded media engine

Eneverre runs an in-process media engine for recording, RTSP relay and
browser live. It is the **only** streaming mode — the historical
external-[MediaMTX] integration was removed (see
[Why the embedded engine](#why-the-embedded-engine) below). The engine is
always started for every camera with a `source` URL: the live MSE feed, the
RTSP relay and disk recording are all **on by default**, with no `[media]`
section required. A `[media]` section tunes paths, timing and retention, or
turns recording off (`record = false`). Each feature is an independent switch,
global (`[media]`) with a per-camera opt-out (see
[Independent switches](#independent-switches)).

[MediaMTX]: https://github.com/bluenviron/mediamtx

## Why the embedded engine

Eneverre was originally a thin configuration broker in front of an
external [MediaMTX] process. That meant a second long-running service
per host (with its own supervision, log file, reverse-proxy rules,
config-as-code), an HTTP auth probe (`POST /api/auth`) the proxy had to
serve, and a control API the API had to forward recording-list / clip
requests to. The rotating-credential store, the per-camera recorder,
the gap fill and the HLS VOD muxer all lived in MediaMTX.

Reimplementing the recorder (gortsplib + mediacommon + pion) and the
RTSP relay in-process in the same Go binary produced a system that, for
H264 (+AAC/G711) cameras, does the same job without the sidecar: one
binary, one systemd unit, one auth surface, one set of recording
endpoints, one log stream. The on-disk segment format is still
MediaMTX-compatible (`mtxi` box, same fMP4 layout), so the recorder's
output can still be inspected with the MediaMTX tooling if needed.

The removal of the external integration dropped `[mediamtx]` and the
`POST /api/auth` endpoint, the MediaMTX control-API proxy, the
`mediamtx_credentials` SQLite table, and the `WithMediaMTXURLs` camera
helper. The old rotating relay pair is gone too: RTSP readers now use
short-lived, per-camera signed path tokens (see
[RTSP credentials](#rtsp-credentials)).

### Independent switches

The engine exposes three independent on/off switches — **live MSE**, **RTSP
relay**, and **recording** — each with a global default in `[media]` and a
per-camera opt-out in the camera INI. A camera is served if at least one of
the three is on for it (so a record-only camera, with MSE and relay off, still
connects and writes to disk).

| switch   | global (`[media]`) | per-camera (`cameras.d/<id>.ini`) | effect when on |
|----------|--------------------|-----------------------------------|----------------|
| `mse`    | `true`             | `true`                            | live fMP4 feed at `/api/camera/{id}/live/stream` |
| `relay`  | `true`             | `true`                            | RTSP relay at `[media].rtsp_address` (default `:8554`) |
| `record` | `true`             | `true`                            | segments on disk, indexed for `/recordings/*` |

The per-camera flag can only **turn a feature off** for that camera: the global
switch is the master, and the effective state is `global AND per-camera`. So a
per-camera `record = true` does nothing unless `[media] record` is on (the
default); use the per-camera flag to opt individual cameras out while the rest
keep recording.

### Privacy (runtime pause)

Separately from the static switches above, each camera offers a **privacy**
toggle at runtime (`POST /api/camera/{id}/privacy?enable=true|false`). Enabling
privacy **stops recording and transmission**: the engine disconnects the
camera's recorder and parks its retry loop, so it neither writes segments nor
feeds the live MSE broadcast / RTSP relay until privacy is turned off (which
reconnects with a fresh session). While paused, `/api/cameras` withholds the
camera's `live_mse` and `rtsp` URLs. On thingino cameras privacy additionally
drives the firmware lens blackout and moves a PTZ to/from its privacy position.
The operator's manual pause is **authoritative and persisted**; a firmware-side
privacy report (the camera's button or app) can add a pause but never resumes a
camera the operator paused. Enabling is fail-closed: if the firmware blackout
or PTZ call fails, the local pipeline is still paused and the endpoint answers
`502` with privacy already active.

Privacy is offered for every camera by default; set `privacy = false` in the
camera INI to mark an **always-on** camera that must never be paused (no privacy
toggle, `capabilities.privacy = false`, the endpoint returns 404).

Because MSE, relay and recording all default to on, the engine is fully useful
with **no `[media]` section at all**: the live feed and relay come up, recording
starts, the SQLite index is opened and the `/recordings/*` endpoints serve
footage. With no `record_dir` configured the engine prefers
`/var/lib/eneverre/recordings` when that directory exists (the systemd/FHS
install), and otherwise records under `<data_dir>/recordings` (the `--data-dir`
bundle, or `./data/recordings` by default). Set `[media] record = false` to go
live-only (no index, `/recordings/*` answer 404); the retention cleaner
(`[media].retain`) runs whenever recording is on.

## What it does

For every camera that has a `source` RTSP URL, the engine:

1. **Records** the stream to fragmented-MP4 segments on disk (H264 or H265 video
   + optional AAC/G711/G722 audio), cataloging each segment in a shared SQLite index —
   the same layout MediaMTX wrote (including the `mtxi` box for gapless
   concatenation on playback).
2. **Relays** the live stream over RTSP (`rtsp://…:8554/<id>/<exp>.<sig>`) as a
   raw RTP passthrough, so many clients (e.g. the Android apps) read from
   Eneverre instead of hammering the camera. Sub-second latency, no re-encode.
3. **Broadcasts** the live stream to browsers as chunked-HTTP fMP4 for a
   MediaSource player (`GET /api/camera/<id>/live/stream`, ~1-2s latency). The
   web UI uses this instead of HLS.
4. **Serves playback** (VOD) straight from the index over the existing
   `GET /api/camera/<id>/recordings/{list,get}` endpoints — no proxy hop.
5. **Retains** recordings for a configurable age, deleting expired files, index
   rows and empty directories.
6. **Watches the recording volume** and force-purges the oldest segments when
   free space crosses below `[media] min_free_bytes` (default 1 GiB), so a
   runaway retention window or a sudden surge in throughput can't fill the disk
   and silently kill recording. See [Low-disk safety](#low-disk-safety) below.

It is a single binary and a single systemd unit — no separate streamer to
install, configure or supervise.

### Camera stalls

A camera can stop sending frames, and sometimes keeps sending audio while its
video is down. The audio is still a recording (it can be the only evidence of
what happened), so it is kept, and the outage never becomes a stretched sample:

- A segment lasts as long as its longest track. The index also records where
  the video lies in it (`video_start_ns` / `video_duration_ns`; `-1` for rows
  from older versions until a background pass at startup measures them from
  the files), exposed as `video_start` / `video_duration` by
  `recordings/list`. The extent, and the segment's end, are in presentation
  time: a frame can be shown after it is decoded (B-frames, or the offset the
  H264 DTS extractor builds up when frames are lost).
- The last frame before a stall keeps its usual duration instead of absorbing
  the outage; a video jump over 5s ends the segment.
- While only audio flows, the audio rotates segments at the usual length, and
  the video's return starts a new segment on its keyframe. Audio is recorded
  even when a session starts without video, as long as the stream's parameter
  sets are known.
- The media watchdog reconnects after 8s with neither video nor audio. With
  audio still flowing it keeps the session (reconnecting would drop a second or
  two of it) and retries the video after 1 minute, doubling up to 16 minutes
  while the video stays down. Meanwhile `/api/status` reports the camera as
  `audio_only` (and `connected: false`, `recording: true`); the admin status
  view shows an amber link dot.
- **Keyframe requests.** To recover from packet loss or an empty live GOP, the
  recorder sends RTCP PLI + FIR to the camera over the active video session
  (`Recorder.RequestKeyframe`). It triggers on reported RTP loss, when a new
  MSE viewer joins without a buffered GOP, when an RTSP relay reader sends
  `PLAY` (Android clients), when the live GOP buffer overflows waiting for a
  keyframe, and when no keyframe arrives ~1s after PLAY. Requests are rate-limited
  to one per second. Cameras that ignore RTCP (such as current prudynt firmware)
  simply keep their normal GOP.
- A stream clock that drifts more than 5s from wall-clock ends the segment and
  resyncs on the next keyframe.
- **Network stalls.** When the connection to the camera freezes for a few
  seconds, TCP delivers the held-back samples in a burst: late, but complete.
  Samples arriving more than 1s later than usual keep the time the stream clock
  gives them, so the backlog is recorded whole and at the time it was captured,
  without triggering the resync above. A saturated link takes a while to catch
  up, so the delay is only taken as permanent (the camera's clock paused), and
  wall-clock applies again, after a minute, or at once if it exceeds 30s.
- **Decode timestamps.** The H264/H265 DTS extractor (mediacommon, shared with
  MediaMTX) reads a lost frame's jump in picture order as B-frame reordering:
  each loss leaves a 1 ms frame and a PTS-DTS offset that only grows (0.6 s
  after a few losses on a field recording), and past 10 such frames it errors
  and resets, dropping up to a GOP. Most cameras send no B-frames, and then
  DTS = PTS is exact: with `[media] dts_from_pts = true` (default) the recorder
  does that, and a lost frame simply makes the one before it last longer. The
  first frame shown before an earlier-decoded one proves B-frames: the
  extractor takes over from the next keyframe (video is dropped until then,
  once per session; the segment and its audio go on). A PTS going back more
  than 1s is a camera clock reset, not reordering: the segment ends and video
  resyncs on the next keyframe. **Limitation:** cameras that do send B-frames
  still run the extractor and still suffer from lost frames.

On playback, the spans of a segment without video are filled with a black frame
captioned **"NO VIDEO"** (`[media] no_video_message`), one keyframe per second,
so players keep playing the audio instead of waiting for frames that never come.
In HLS those segments get their own avc3 init (`init.mp4?…&fill=1`, the
placeholder carries its own SPS) bracketed by discontinuities; `/get` fills them
along with the coverage gaps. Like the gap fill, this is H264-only.

### Camera health

`GET /api/status` (and the web status screen) reports, per camera, what an
instantaneous "connected" hides:

- `health`: how many times the video dropped in the last 24 hours, for how long
  in total, and when and why it last did. All the retries of one outage count
  once, and a privacy or schedule pause is not an outage. The history is kept in
  memory: `since` tells how far back it goes after a restart or after the camera
  is edited.
- `stream`: the codec, resolution and bitrate actually received.
- `warnings`: `unstable` (10 or more drops), `resolution_mismatch` (the video is
  not the configured `width`x`height`, typically a `source` pointing at the
  substream) and `high_bitrate` (over 2.5 bit/s per pixel and 2 Mbit/s; only
  reported on an unstable camera, as a likely cause).

### Low-disk safety

A naive recorder happily writes until the disk is full, at which point every
`os.Write` returns `ENOSPC`. The retry loop reconnects and the next segment
fails the same way — silently, in a 1-Hz `WARN` storm — until the operator
notices. With a `retain = 0` install (e.g. an old config) that also turns the
low-disk watcher off (`min_free_bytes = 0`), nothing else cleans up.

`[media] min_free_bytes` (default `1G`) is the safety net:

- A goroutine in the engine polls the recording volume every 30 s and compares
  the free-bytes figure against the threshold.
- On cross-below, a `level=WARN` line is logged with the free bytes, the
  threshold and the record dir; the same state is exposed on `GET /api/status`
  under `storage.low_space` and `storage.low_space_since`.
- An **emergency purge** goroutine (`retention.Cleaner.PurgeToFree`, the same
  batch machinery as the age-based sweep) force-removes the oldest segments
  first — `index.Oldest(500)` + parallel `os.Remove` + batched `DeleteBatch` +
  empty-dir prune — regardless of `[media] retain`. Recording is **never
  paused**: the oldest footage is sacrificed to make room for the newest, so
  the disk never fills. The loop stops when free space is back above the
  high-water mark (`2x min_free_bytes`) or the index is empty (the operator
  needs to free space by hand; the log line is loud).
- Hysteresis (`2x` for recovery) keeps the purge from re-triggering on every
  poll; a `level=INFO` line confirms recovery.

Set `min_free_bytes = 0` to disable the watcher entirely (the operator takes
responsibility for disk headroom). When the watcher is disabled, `LowDiskState`
on the engine is the zero value and `/api/status` omits the `low_space` fields.

### Crash recovery

A segment is added to the SQLite index when it closes. Graceful stops (source
disconnect, `SIGTERM`) finalize and index the in-progress segment too, so its
footage is never lost. A **hard** crash — power loss, OOM-kill (`SIGKILL`),
panic — skips that path: the fMP4 parts are already on disk, but no index row
exists, so playback can't see them.

At startup, before each recording camera's recorder connects, the engine
re-indexes any such orphaned segment. Every segment file carries its start time,
stream id and segment number in its `mtxi` box, and its real duration is summed
from its fragments, so a single file yields everything the index needs (the
unwritten `mvhd` duration is ignored). Recovery of the in-progress segment is
therefore bounded to at most `part_duration` of un-flushed data lost to the
crash — the recovery-point objective. If the crash cut the last fragment short
(or left a zero-filled tail), only that fragment is lost: recovery and playback
ignore it and keep everything before it.

The scan is cheap and independent of how much footage exists: orphans from a
crash are always the newest segment(s), so it walks only **forward** from the
last indexed segment (stopping after a few empty directories), never the whole
tree. A ten-day tree of one-minute files costs a handful of `readdir`s.

### Rebuilding a lost or corrupt index

The crash recovery above assumes the index still knows where recording left off.
If the index file itself is lost or corrupted, that anchor is gone and every
segment on disk becomes invisible. Two paths rebuild it from the segments
themselves (each carries its own start/stream/segment/duration, so the disk is
the source of truth):

- **Automatic** — when a recording camera starts with **no** index rows (a
  recreated index, or footage copied in), the engine walks that camera's whole
  subtree and re-indexes it. This runs in the **background** so recording starts
  immediately, and is idempotent, so it is safe alongside the live recorder. A
  fresh install with no footage is an instant no-op.
- **`--reindex`** — start the binary once with this flag to force a full rebuild
  of every recording camera before serving. Unlike the automatic path it does
  **not** skip cameras that still have some rows, so it also repairs *partial*
  corruption. It rebuilds only what is missing (existing rows are kept), then the
  binary continues starting normally.

Both walk the full tree, so they are reserved for the index-loss case — normal
startup uses only the cheap forward crash scan.

## Codec support

**Video: H264 or H265/HEVC. Audio: AAC, G722 or G711.** AAC is passed through;
G.711 (A-law/µ-law) and G.722 are transcoded to AAC-LC (8 kHz / 16 kHz mono) by
the recorder so fMP4 recordings, HLS playback, the live MSE feed and browser
audio work for those cameras too. (Unusual stereo/unsupported-rate G.711 still
falls back to LPCM; legacy LPCM recordings remain non-MSE-playable.) The RTSP
relay is a raw passthrough and carries whatever the camera sends; recording and
playback handle both H264 and H265.

A camera that offers some *other* video codec (AV1, MJPEG, …) is detected and
logged once (`no supported video codec … stream offers: …`), then retried
slowly; it is neither recorded nor relayed.

### H265/HEVC — browser live is client-gated

H265 cameras are **fully recorded, relayed over RTSP and served for
download/playback**, exactly like H264. Browser **live** (MSE) and streaming
**playback** (HLS via hls.js) are *offered* for H265 too, but whether they play
depends on the browser, because HEVC-in-MediaSource is not universal:

| Browser | HEVC in MediaSource (live + hls.js playback) |
|---|---|
| Safari | yes |
| Firefox / Chrome / Edge | only with a system/hardware HEVC decoder present |

Eneverre does not decide this server-side. The live feed is advertised with its
real `hvc1.*` codec string (built from the H265 SPS) and the **client** decides
via `MediaSource.isTypeSupported` — the exact same mechanism `hls.js` uses for
the recordings timeline. So a browser that plays the H265 recordings will also
play H265 **live**; a browser without an HEVC decoder shows a clear message and
falls back to RTSP. This is why there is no separate "HLS live" mode: in every
browser except Safari, HLS is played by `hls.js`, which itself feeds MSE — the
same decode path as the live broadcaster, adding no HEVC capability MSE lacks.

Details for an H265 camera:

- **Recording, retention, RTSP relay, HLS-VOD and clip download: always work.**
  Any client that decodes HEVC plays them — VLC, ffmpeg-based tools, the mobile
  apps (`RtspMediaSource` decodes HEVC natively), Safari.
- **Web wall live tile / timeline: play iff the browser has an HEVC decoder.**
  When it doesn't, `live/info`'s `mime` fails `isTypeSupported` and the tile
  shows *"This camera is H265/HEVC and this browser can't decode it… use the RTSP
  stream…"*. (`live/info` also returns
  `{"available":false,"reason":"unsupported_codec","codec":"H265"}` in the rare
  case the SPS can't be parsed to form a codec string.)
- **Clip download gap-fill is H264-only** (see [Gap fill](#gap-fill-in-downloads-get)):
  an H265 clip spanning a coverage gap is **truncated at the gap** rather than
  filled with a black "NO RECORDING" frame (the black filler is generated as
  H264). The recorded footage itself is unaffected.

Making H265 live/playback work on browsers that *lack* an HEVC decoder would
require transcoding H265→H264 (CPU-heavy, breaks the engine's zero-re-encode
design) and is deliberately out of scope — those browsers use RTSP instead.

## Configuration

```ini
[media]
record_dir       = /var/lib/eneverre/recordings
;index_path      = /var/lib/eneverre/recordings/index.db
;record_path     = /var/lib/eneverre/recordings/%path/%Y-%m-%d/%H/%Y-%m-%d_%H-%M-%S-%f%z
segment_duration = 60s
part_duration    = 1s          ; recovery-point objective (crash loses ≤ this)
;max_part_size   = 50M         ; force a part out past this size (K/M/G, base 1024)
retain           = 7d          ; default 7d; 0 = keep forever
;min_free_bytes  = 1G          ; force-purge oldest recordings below this; 0 disables (K/M/G)
rtsp_address     = :8554       ; RTSP relay listen address
;rtsp_host       = nvr.example.com  ; pin the public host in the `rtsp` URL (else the request host)
transport        = auto        ; source transport: auto (default) | tcp | udp
;udp_read_buffer_size  = 0     ; RTSP UDP input socket buffer (0 = OS default)
;udp_write_buffer_size = 0     ; RTSP UDP relay output socket buffer (0 = OS default)
;gop_cache        = true       ; replay cached current GOP to new RTSP readers (fast join)
;gop_cache_max_bytes = 8M      ; raw-RTP GOP cache bound per camera (K/M/G, base 1024)
```

The built-in `record_path` keeps the historical form without `%z` for existing
installs. New setups should append `%z` (UTC offset) as shown above: without
it, a daylight-saving fall-back repeats an hour and two segments can reuse a
wall-clock name or land in the wrong hour/day subtree. The server logs a
warning at startup when recording is on and `%z` is missing.

The three on/off switches (`mse`, `relay`, `record` — all `true` by default)
are covered above; [`doc/example/README.md`](example/README.md#media) documents
every key in prose and [`doc/example/eneverre.ini`](example/eneverre.ini) is the
annotated template. `record_dir` is optional: unset, the engine uses
`/var/lib/eneverre/recordings` when that directory exists (the systemd
`StateDirectory`) and otherwise falls back to `<data_dir>/recordings`. If you
set it explicitly, keep it under `/var/lib/eneverre` or add it to the unit's
`ReadWritePaths`.

### Camera source

The engine records/relays from each camera's **direct** RTSP URL. Set it with
the `source` key in the camera INI. It must
point at the camera itself and carries credentials — it is **never** exposed to
clients.

```ini
[camera]
name   = Calle
source = rtsp://user:pass@192.168.1.91:554/ch0
; recording is on by default; the playback switch appears automatically once
; segments exist. Add `record = false` (or `playback = false` to keep
; recording but hide playback) to opt out.
```

## What `GET /api/cameras` returns

In embedded mode each camera's stream fields are rebuilt as:

| Field      | Value                                                            |
|------------|------------------------------------------------------------------|
| `live_mse` | `/api/camera/<id>/live/stream` (same-origin browser MSE)         |
| `rtsp`     | `rtsp://<host>:<port>/<id>/<exp>.<sig>` — `host` is `rtsp_host` when set, else the host the client used to reach the API |

The path after the camera id is a short-lived signed token (see below); the raw
camera `source` is never returned. Set `rtsp_host` to pin the host in public /
reverse-proxied deployments (where the API host and the RTSP relay host
differ); on a LAN the request-host fallback fills `rtsp` automatically.

## RTSP credentials

There is **no global RTSP username/password**. Each `GET /api/cameras` call
mints a token for each camera:

```
rtsp://<host>:<port>/<camera-id>/<exp>.<sig>
```

`sig` is HMAC-SHA256 over `camera-id + "\nrtsp\n" + exp`, using the same
server-only key as the HTTP media grants (`media_auth_key`). The token:

- is valid for **6 hours** and scoped to one camera;
- is not valid for another camera, HTTP media, HLS or the clips API;
- is validated on DESCRIBE/SETUP only (not per RTP packet);
- never appears in the relay's security log (only the camera id is logged).

**Fast RTSP joins ("GOP cache").** With `[media] gop_cache = true` (default),
the relay keeps the raw RTP packets of each camera's current GOP (from the last
video keyframe, across all tracks) up to `gop_cache_max_bytes` (default 8 MiB)
and 2048 packets. On an authorized `PLAY`, it queues that cached GOP to the new
reader's session before live forwarding, so a player that would otherwise wait
up to one camera GOP for the next IDR (for example a camera that ignores RTCP
PLI/FIR) starts decoding from the cached keyframe immediately. Packets that
arrive before gortsplib marks the new reader active are delivered to that
session directly, so the replay-to-live boundary has no gap or duplicate. The
cache is reset at every keyframe; if a GOP exceeds a bound it is discarded
until the next keyframe (live continues unaffected). The cache is part of the
same relay feature: `relay = false` or per-camera `relay = false` disables it,
and `gop_cache = false` keeps the relay without the extra memory.

The RTSP relay is plain RTSP over TCP (interleaved RTP), not RTSPS: VLC
3.0.24 cannot open `rtsps://`, and GStreamer's RTSPS path requires SRTP/MIKEY
that gortsplib's server does not negotiate with it. The signed path works with
VLC, GStreamer, ffmpeg and Media3/ExoPlayer without any client-side auth or
certificate configuration.

For clients outside the LAN, do not publish `:8554` directly. Put the relay
behind a **VPN (WireGuard/Tailscale)** or a local **TLS tunnel** (stunnel): the
player still uses a plain `rtsp://` URL to its local tunnel endpoint, so no
certificate is installed in VLC/GStreamer/ExoPlayer. The token expiry and the
camera scope limit what a leaked URL can reach.

### Remote RTSP: stunnel example

Server (same host as Eneverre; certificate/key are the only certificate
material involved — there are no client certificates):

```ini
; /etc/stunnel/eneverre-server.conf
pid = /run/stunnel-eneverre.pid
[eneverre-rtsp]
accept = 0.0.0.0:8555
connect = 127.0.0.1:8554
cert = /etc/stunnel/eneverre.pem
key = /etc/stunnel/eneverre.key
```

Client (laptop/phone/tablet; listens locally and forwards to the NVR):

```ini
; /etc/stunnel/eneverre-client.conf
foreground = yes
[eneverre-rtsp]
client = yes
accept = 127.0.0.1:8554
connect = nvr.example.com:8555
verifyChain = yes
CAfile = /etc/ssl/certs/ca-certificates.crt
checkHost = nvr.example.com
```

Use the camera path/token from `GET /api/cameras`, but point the host/port at
the local tunnel:

```bash
vlc 'rtsp://127.0.0.1:8554/calle/1730000000.<sig>'

gst-launch-1.0 -v rtspsrc \
  location='rtsp://127.0.0.1:8554/calle/1730000000.<sig>' \
  protocols=tcp ! rtph264depay ! avdec_h264 ! autovideosink
```

WireGuard is simpler when it is available: set `[media] rtsp_host` to the NVR's
VPN address and use the `camera.rtsp` URL verbatim; the tunnel encrypts the TCP
interleaved stream and there are no certificates at all.

## Live HTTP endpoints

| Method + path | Purpose |
|---|---|
| `GET /api/camera/{id}/live/info`   | `{available, mime}` — MSE availability + codec string |
| `GET /api/camera/{id}/live/stream` | live fMP4 (init + parts) as chunked HTTP for MediaSource |

Plus the RTSP surface: `rtsp://host:8554/<id>/<exp>.<sig>`.

## Recordings (playback) HTTP endpoints

Backed by the in-process segment index; require user auth + the camera's
`playback` capability. That capability is advertised (in `GET /api/cameras`)
only when the camera actually has recordings on disk; a per-camera
`playback = false` hides it even then.

| Method + path | Purpose |
|---|---|
| `GET /api/recordings/paths` | camera ids that have recordings: `["calle", …]` (for recordings-only clients; = NVR's `/api/paths`) |
| `GET /api/camera/{id}/recordings/list?start=&end=` | segments overlapping the range: `[{start, duration, video_start, video_duration}]` (video fields absent until measured; see [Camera stalls](#camera-stalls)) |
| `GET /api/camera/{id}/recordings/get?start=&duration=[&fill_gaps=]` | fMP4 clip (`video/mp4`) spanning the full window, gaps filled with black (see below); `404` + `X-Next-Available` header on a miss |
| `GET /api/camera/{id}/recordings/timeline` | recorded extent: `{start, end, count}` (start/end null if empty) |
| `GET /api/camera/{id}/recordings/gaps?start=&end=` | coverage gaps >1s: `[{start, end, duration}]` |
| `GET /api/camera/{id}/recordings/hls/playlist.m3u8?start=&end=` | HLS VOD playlist (CMAF); gaps collapsed, `EXT-X-PROGRAM-DATE-TIME` per segment |
| `GET /api/camera/{id}/recordings/hls/init.mp4` | CMAF init (referenced by the playlist) |
| `GET /api/camera/{id}/recordings/hls/segment.m4s` | CMAF media segment (referenced by the playlist) |

Timestamps are RFC3339 (UTC); `duration` is in seconds. The web timeline
plays the HLS VOD playlist via hls.js (auth via the bearer token on every
request); the playlist's init and segment URIs are relative, so they
resolve under the same `/recordings/hls/` prefix. `get` is the single-file
download.

### Gap fill in downloads (`/get`)

A downloaded clip that spans a coverage gap is **not** truncated at the gap:
the gap is filled with a black frame captioned **"NO RECORDING"** (configurable
via `[media] gap_message`, UTF-8 ok) occupying the real gap time, so the clip
always spans the full requested window and it is obvious there was no recording
(vs. looking trimmed).

`gap_message` may include time placeholders substituted **once per gap**:
`{start}` and `{end}` use `[media] gap_time_format` (Go reference-time layout,
default `2006-01-02 15:04:05`) and `[media] gap_timezone` (`utc` default, or
`local`), while `{date}` is the gap start's calendar date (`2006-01-02`). For
example `gap_message = NO RECORDING\n{start} -> {end}` makes each gap's filler
frame carry its actual missing range. A message with no placeholder keeps the
single static cached frame; expanded per-gap messages are cached under their own
message hash.

- The spliced black frame has a different SPS than the recording, so the clip
  is emitted as **avc3** (H264 parameter sets in-band) — the decoder reads the
  SPS from the bitstream and switches at the gap boundary. Recordings already
  carry in-band SPS in every keyframe. **Players must support avc3**; mainstream
  ones (VLC, browsers, QuickTime, anything ffmpeg-based) do.
- Each distinct expanded caption is generated once per resolution+message (via
  ffmpeg) and **persisted** to `<cache_dir>/gapfill/<WxH>-<msghash>.h264` (a few
  KB each), so it is reused across restarts instead of regenerating; changing
  `gap_message` or the gap's times produces a new hash/key. `cache_dir` is
  configurable (default `<record_dir>/../cache`). FFmpeg generation is
  **serialized globally** (one encoder at a time) so concurrent downloads on a
  low-RAM host cannot stack libx264 processes; the in-memory payload cache is
  bounded (the disk cache still serves evicted entries). If ffmpeg is
  unavailable and nothing is cached, the engine falls back to the legacy
  behavior (truncate at the gap).
- `fill_gaps=false` forces the legacy gapless output (avc1, truncated at the
  first gap).
- **H265 recordings are always truncated at gaps** (the black filler is H264-only,
  so it can't be spliced into an HEVC clip); the footage is otherwise unaffected.
- The per-gap date/time placeholders above are implemented; an advancing
  running clock (`{clock}`) remains scoped in
  [`doc/PLANS/GAPFILL-DYNAMIC.md`](PLANS/GAPFILL-DYNAMIC.md).
- Audio: there are no audio samples during the gap; the last pre-gap audio
  frame's presentation is stretched over it (a brief blip then silence). Video
  is black throughout.

## Client integration notes

What a client (web UI, mobile/TV app) consumes. All `/api/*` calls take a
Bearer credential — a human access token, or a service token linked to a user
(role + camera ACL) for machine integrations. The HTTP media surfaces also
accept a short-lived signed grant (described below) for clients that cannot
set an Authorization header. HTTP Basic is not accepted.

Roles are `admin`, `user` (live, playback, PTZ, privacy, talk), `viewer`
(live and events, never playback) and `monitor` (status/metrics only). Every
role is narrowed by the camera ACL; a camera outside it answers `404` (not
`403`) on single-camera endpoints. Service tokens inherit the linked user's
role and ACL.

**Live view**
- **Web / MSE**: use `camera.live_mse` (`/api/camera/{id}/live/stream`). It is a
  chunked-HTTP fMP4 stream (init + parts) for a `MediaSource` `SourceBuffer`;
  fetch it with the Bearer token and query `live/info` first for the codec
  `mime`. ~1-2s latency.
- **Apps / RTSP**: use `camera.rtsp` (the relay
  `rtsp://…:8554/{id}/{exp}.{sig}`), present whenever the relay feature is on
  and a host is resolvable — `rtsp_host` when set, otherwise the host the
  client used to reach the API. Standard RTSP over TCP; the token expires
  after 6 h, so re-read `/api/cameras` for a fresh URL.
- Live view does **not** require a `[media]` section: the MSE feed and RTSP
  relay are on by default (that is what `[media]` makes optional — recording).
  A camera drops off the live surface only when it has no `source`, or its
  codec is unsupported, or you opt it out with `mse = false` / `relay = false`.

**Recordings / timeline**
- `recordings/timeline` → draw the recorded extent; `recordings/gaps` → mark gaps.
- `recordings/list` → segment blocks for the range.
- **Streaming playback (scrubbable timeline)**: `recordings/hls/playlist.m3u8`
  via hls.js (add the Bearer header in `xhrSetup`; native HLS can't). Continuous
  timeline with `EXT-X-PROGRAM-DATE-TIME` for wall-clock cursor mapping.
- **Download / export**: `recordings/get` → one fMP4 spanning the full window,
  gaps shown as black "NO RECORDING". **Emitted as avc3** — ensure the target
  player decodes avc3 (all mainstream players do). `fill_gaps=false` reverts to
  legacy avc1/truncate.

**Auth reminder for HLS**: every playlist/init/segment request needs a Bearer
session, or a signed grant for players that cannot set headers (VLC,
ExoPlayer): `…/playlist.m3u8?exp=<unix>&sig=<hex>`. The playlist forwards
`exp`/`sig` to its init and segment URIs. The web UI keeps using the Bearer
token through hls.js `xhrSetup`.

A grant is minted server-side with the media-auth key and scoped to one camera
and one surface (`live`, `thumb`, `hls`). No API endpoint issues one; the
server does it internally. The relay `user`/`pass` pair is **not** accepted on
HTTP media, and grants do not authorize the clip/list/timeline/gaps API —
those remain session-only.

**Client migration:** the RTSP `user`/`pass` pair is no longer an HTTP media
credential. Use the normal Bearer session (web, Android phone); a client that
cannot set headers may present a signed `exp`/`sig` grant (see above). The
clip/list/timeline/gaps endpoints remain session-only. The web UI, MSE player,
hls.js and the Android talk client are unchanged; the additive API change is
the device-login refresh token and the
`403 {"code":"password_change_required"}` response.

## Metrics

Two endpoints expose service instrumentation:

| Method + path | Purpose |
|---|---|
| `GET /api/metrics`      | Prometheus text format (scrape target) |
| `GET /api/metrics/json` | the same metrics as a JSON object, keyed by metric name |

**Access.** Both are open **without credentials only to a genuinely local
client** — a Prometheus scraping the service directly over loopback. Every other
caller must authenticate (a Bearer session or service token whose role is
`admin` or `monitor`), the same as the rest of the API, so the endpoints are
not exposed publicly through the reverse proxy. The local
bypass keys off the real socket peer being loopback **and** the absence of any
`X-Forwarded-For` / `X-Real-IP` header: those headers are client-supplied and
spoofable, so a forwarded request is always treated as remote — even when the
proxy runs on the same host. In practice: point the scraper at the service port
directly (not through Caddy), or give it credentials.

**What is exposed — aggregate only, no per-camera identity.** The camera metrics
are counts across all cameras; there is deliberately no `id` label, so the
endpoint answers "how many cameras are recording / in privacy", not "what is
camera X doing". It is not a per-camera surveillance map.

Because the counters are global, a camera ACL narrows `/api/status` and the
camera list but does not change these aggregate totals. Use `/api/status` when
the consumer must see only its allowed cameras.

| Metric | Meaning |
|---|---|
| `eneverre_build_info{version}`     | build version (value always 1) |
| `eneverre_cameras_total`           | configured cameras |
| `eneverre_cameras_connected`       | cameras with an active RTSP connection |
| `eneverre_cameras_mse_active`      | cameras with an active live MSE broadcaster |
| `eneverre_cameras_recording`       | cameras currently recording to disk |
| `eneverre_cameras_privacy`         | cameras with privacy enabled |
| `eneverre_db_connections_*`        | SQLite pool stats (open / in-use / idle / waits) |
| `go_*`                             | standard Go runtime collector (memory, GC, goroutines) |

The JSON variant serializes gauges/counters by value; summary/histogram families
(e.g. `go_gc_duration_seconds`) are reduced to their sample sum — use the
Prometheus endpoint if you need quantiles or buckets.

**Turning it off.** Metrics are on by default. Set `[server] metrics = false` to
drop both endpoints entirely — no collectors are wired and the routes answer
404. Useful when you don't scrape and prefer to minimize exposed surface.

## Reverse proxy

Live (MSE) and playback are plain HTTP under `/api/*`, so a single
`reverse_proxy` to Eneverre covers them — no HLS/WebRTC rules needed.
The RTSP relay (`:8554`) does **not** go through the proxy; expose it directly
(firewalled) for RTSP clients. See [`doc/example/Caddyfile`](example/Caddyfile).

`/api/metrics` and `/api/metrics/json` require auth when reached through the
proxy (see [Metrics](#metrics)); a local Prometheus should scrape the service
port directly rather than via Caddy.

## Recording is optional; live view isn't

For any camera with a `source` URL, the engine is always on — live MSE and
the RTSP relay run whether or not `[media]` is configured. Recording to disk
is also on by default; set `[media] record = false` (globally) or a per-camera
`record = false` to drop a camera into live-only mode — still fully watchable,
just not written to disk, so `/recordings/*` answers 404 for it. Either way,
clients never see the raw camera `source` URL; they
always get the relay `rtsp://…:8554/{id}/{exp}.{sig}` with a short-lived
per-camera token instead.

If you want browser live for an H265 camera whose viewers lack an HEVC
decoder, a different codec, or WebRTC, front the camera with an external
streamer (go2rtc, lightNVR, a reverse proxy) and turn Eneverre's own feeds
off for it — `mse = false` and `relay = false`, per camera or globally in
`[media]` (see [Codec support](#codec-support)).
