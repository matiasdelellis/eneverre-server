# Changelog

All notable changes to Eneverre are documented here. Versions follow
[Semantic Versioning](https://semver.org/), and releases are cut by tagging
(see [`doc/RELEASES.md`](doc/RELEASES.md)).

## Unreleased

### Added

- **RTSP relay readers start immediately from a cached GOP.** The relay now
  caches each camera's current raw-RTP GOP (video + audio, up to 8 MiB / 2048
  packets, configurable with `[media] gop_cache` and `gop_cache_max_bytes`)
  and replays it to a new RTSP reader on `PLAY`. Cameras that ignore RTCP
  PLI/FIR (such as Tapo) no longer make Android clients wait for the next
  scheduled keyframe; packets arriving before the reader is active are bridged
  directly to the session so the cached-to-live boundary has no gap or
  duplicate. Live MSE already had a GOP buffer; this brings the same fast join
  to the RTSP relay.
- **Gap-fill captions can show the missing range's date/time.** `[media]
  gap_message` supports `{start}`, `{end}` and `{date}` placeholders expanded
  once per gap using `gap_time_format` (Go layout) and `gap_timezone` (`utc`
  default or `local`); a static caption keeps the single cached frame, while
  dynamic captions cache one frame per gap under the existing resolution+hash
  cache.
- **Push-to-talk encodes G.722 and AAC-LC on the server.** A PCM client (the
  web UI, or Android without on-device AAC) no longer falls back to 8 kHz G.711
  whenever the camera advertises a wideband backchannel: `Dial` auto-selects
  G.722, then an encodable AAC-LC track, then G.711, using native pure-Go
  codecs (`internal/g722`, `internal/aac` — MIT/CMU-Underwood/public-domain
  JAAD, no cgo). The PCM path now uses a stateful resampler (interval-average
  downsampling, linear upsampling) so phase carries across WebSocket chunks,
  and PCM-encoded paths stream silence from the first frame to keep the camera
  warm. Explicit `codec: "aac"`/`"opus"` handshakes remain passthrough; the
  `g722` and `g711` handshake codec values pin the corresponding server-encoded
  path. `capabilities.talk_codecs` now also reports `"g722"` when advertised.
- **G.711 and G.722 camera audio is audible in the browser.** The recorder now
  decodes G.711/G.722 RTP and transcodes it to native AAC-LC (8 kHz / 16 kHz
  mono) for fMP4 recordings and the live MSE broadcast, instead of storing G.711
  as LPCM (which browsers cannot decode) and dropping audio from live. New
  recordings and live tiles now carry sound for G.711/G.722 cameras; unusual
  stereo/unsupported-rate G.711 still records as legacy LPCM.
- **Push-to-talk captures the microphone with AudioWorklet.** Capture and
  float→S16LE conversion now run on the audio thread in ~20 ms batches instead
  of the deprecated main-thread `ScriptProcessor`, with a transparent fallback
  when AudioWorklet is unavailable.
- **Recorder asks cameras for a fresh keyframe (RTCP PLI/FIR).** When video
  packet loss is reported, when a new MSE viewer joins without a usable GOP,
  when an RTSP relay reader sends PLAY (Android clients), when the live GOP
  buffer overflows waiting for a keyframe, or when no keyframe arrives ~1s after
  PLAY, the recorder sends RTCP Picture Loss Indication and Full Intra Request
  to the camera. Requests are rate-limited to one per second.
  Cameras that ignore RTCP keep their normal GOP (current prudynt firmware),
  while ones that honor PLI/FIR recover immediately.

### Security

- **Privacy is authoritative and fails closed.** The operator's manual pause
  is now stored separately from the firmware's report: the heartbeat can add
  a pause (camera button/app) but never resumes a camera the operator paused.
  Only the manual intent is persisted. Enabling privacy pauses the local
  pipeline and persists the intent even when the camera's PTZ/blackout call
  fails (the API then answers 502 with privacy already active); disabling
  waits for the firmware to confirm the lens is open.
- **Refresh-token reuse detection spans the whole rotation chain.** A
  `refresh_used` history (written atomically by a trigger on rotation) means a
  token replayed after several rotations is still recognized as theft and
  revokes the whole session family, not just the last `refresh_prev`.
- **Password resets and user/camera deletions are transactional.** An admin
  password reset now revokes the target's sessions, machine tokens and
  approved device pairings in the same transaction; a forced self change
  also revokes its machine tokens. Deleting a user removes tokens, service
  tokens, ACL rows and device pairings atomically; deleting a camera removes
  its ACL grants and events atomically (the recordings purge stays a background
  job). A failure mid-way no longer leaves credentials behind.
- **Push-to-talk is closed when the camera stops being available.** Privacy,
  schedule off-hours, disable, update and delete now invalidate and close the
  per-camera talk session, including one whose RTSP Dial is still in flight.
- **Public APK downloads are bounded.** A per-write deadline plus a hard
  total-download deadline replaces the unlimited `clearWriteDeadline`, and at
  most eight downloads run concurrently (503 + Retry-After beyond that).
- **Failed-auth throttling is enforced across IPv6 addresses and accounts.**
  IPv6 sources are keyed by /64 instead of the full address, the per-username
  cap applies even when each attempt comes from a fresh address, and the
  throttle maps are hard-capped against memory exhaustion. The trade-off is
  that an attacker can lock one username out of password login for the
  five-minute window; existing sessions are unaffected.
- **Log flooding and long request targets are bounded.** Access/security log
  fields are truncated (rune-safe), request targets over 4 KiB get an explicit
  414, and `MaxHeaderBytes` drops from Go's 1 MiB default to 64 KiB. Crash
  report ids are masked in access logs like device pairing codes.
- **Camera credentials no longer reach logs through the recorder/backchannel.**
  Source URLs are logged without userinfo/query, and `url.Parse` errors are
  sanitized before the retry/watchdog logs them.

### Fixed

- **Gap-fill ffmpeg generation is serialized and its memory cache is bounded.**
  Concurrent downloads for different gaps/resolutions now wait for one global
  ffmpeg slot instead of stacking libx264 processes (each can use tens to
  hundreds of MB RSS on a small host), and the in-memory frame cache evicts
  when full while the disk cache remains. Cancelled requests stop waiting and
  never start a new encode.
- **Recordings, the segment index and the gap-fill cache are owner-only.**
  New directories are created 0700 and new segment/cache files 0600 instead
  of inheriting a permissive umask; the index DB is chmodded 0600 on open.
- **Windows service stop no longer deadlocks.** `Execute` published its result
  on an unbuffered channel before returning, while `svc.Run` waits for
  `Execute` to return; every `sc stop`/shutdown hung until the SCM killed the
  process. The result channel is buffered.
- **Logout wins a race with token refresh.** The UI now invalidates in-flight
  refreshes before clearing storage and sends the refresh token with the
  logout; the server revokes the session by access token, refresh token, or the
  refresh token just consumed by a rotation. Previously a refresh completing
  during logout could leave the session alive and revive it on reload.
- **Logging out releases the microphone.** A push-to-talk session left the mic
  stream (and the browser indicator) active behind the login screen.
- **Live MSE reconnects back off and reach "offline".** The reconnect counter
  was reset at the start of every attempt, so a dead camera retried every 1.5s
  forever and the "connection lost / Retry" state was unreachable.
- **Playback no longer leaves a live MSE handle under a VOD tile.** Tiles
  without a recording at the initial cursor stayed live; when the cursor
  reached a recording, the MSE latency loop and error handler fought hls.js
  on the same `<video>`.
- **Live MSE is hardened for Safari/iOS and long-running sessions.** The
  player uses `ManagedMediaSource` where available (Safari iOS 17+), caps its
  pending append queue at 8 MiB instead of growing without bound, ignores
  stale `updateend`/`SourceBuffer` errors from a torn-down connection, and
  avoids `playbackRate` changes on WebKit in favour of seeking when far
  behind.

### Build

- The web UI source moved to `ui/`. Vite builds it into `go/static/`, which is
  generated, gitignored and embedded into the Go binary; only
  `go/static/.gitkeep` is tracked. `make build` builds the UI and the binary
  (Node 20.19+ required), `make build-go` compiles Go only, and a bare
  `go build` on a fresh clone serves a "UI not built" placeholder. Release CI
  builds the UI once and reuses it across the platform matrix.
- The login screen is now a Svelte component (`ui/src/Login.svelte`), mounted
  by `ui/src/main.js` before the vanilla app shell boots. The i18n `lang`
  value is a Svelte rune so the login labels and language picker update in
  place.
- The forced-password gate (`ui/src/ForcePassword.svelte`), the app-shell
  skeleton (`ui/src/Shell.svelte`) and the user menu (`ui/src/UserMenu.svelte`)
  are also Svelte now. The shell is static markup that preserves every ID the
  vanilla views still wire up; the user-menu open state, account name, admin
  actions, language choices and outside-click/Escape handling are reactive.
- The Live/Playback tabs (`ui/src/ViewTabs.svelte`) and the theme button
  (`ui/src/ThemeToggle.svelte`) are Svelte too; the tabs follow the view-mode
  event and re-evaluate the role when the app is shown, and the theme button
  listens for the existing theme-change event.
- The sidebar is Svelte (`ui/src/Sidebar.svelte`) with reactive state in
  `ui/js/views/sidebar.svelte.js`. Location groups, thumbnails, privacy and
  disabled badges, status dots, active highlighting and drag-to-reorder are
  reactive; `sidebar.js` still owns fetching, the thumbnail cache/refresh
  timer, the status bridge and the click/filter API.
- The server-status panel is Svelte too (`ui/src/StatusBody.svelte` +
  `StatusDot.svelte`), with the low-disk banner in `src/DiskAlert.svelte` and
  `statusState`/`diskAlertState` in `ui/js/views/status.svelte.js`. `status.js`
  keeps the fetch/poll timers and overlay enter/exit.
- The Users/account panel is Svelte (`ui/src/UsersView.svelte`) with
  `usersState` in `ui/js/views/users.svelte.js`. The admin table, role
  selection, account name, active/expired sessions and session revoke are
  reactive; `users.js` keeps the API actions, confirm/prompt dialogs, the two
  legacy form modals and overlay enter/exit.
- The Cameras list is Svelte (`ui/src/CamerasView.svelte`) with
  `camerasState` in `ui/js/views/cameras.svelte.js`; the topbar, status, rows,
  capability summary, disabled badge and edit/delete actions are reactive.
  The five-step create/edit wizard is also Svelte
  (`ui/src/CameraWizard.svelte`): steps, validation, sink locks, probe
  prefills, review and submit; `cameras.js` keeps the list fetch, API actions
  and `saveCamera()`.
- The device-authorization screen (`ui/src/DeviceAuthView.svelte`) and the
  schedules manager (`ui/src/SchedulesModal.svelte`) are Svelte too, with
  `deviceAuthState`/`schedulesState`; their controllers keep the countdown,
  API verification, schedule CRUD, dialogs and the wizard dropdown helper.
  The web UI now accepts the current six-character pairing codes (and the old
  eight-character form).
- The help overlay (`ui/src/HelpOverlay.svelte`) and the Android upgrade
  banner (`ui/src/UpgradePrompt.svelte`) are Svelte; `help.js` keeps the
  `?`/`f` shortcuts and `upgrade-prompt.js` keeps the UA detection/manifest
  fetch.
- The camera live-settings dialog is Svelte (`ui/src/SettingsModal.svelte`)
  with `settingsState`; `camera-settings.js` keeps capability gating, API
  calls and modal lifecycle.
- Mobile walkthrough fixes: the camera drawer now uses its own
  `drawer-open` class (the desktop 52px rail styles no longer shrink it),
  the PTZ panel/FAB and wall tap targets get late-cascade mobile rules,
  and narrow topbars hide the redundant theme button and user name so all
  camera actions plus the user menu fit.
- The live wall is Svelte: `ui/src/WallView.svelte` renders the full-area
  states and `ui/src/WallTile.svelte` the tile frame/controls, while `wall.js`
  keeps the media lifecycle (MSE/HLS, thumbnails, audio, clips) in a stable
  `.wall-media` slot. The playback path uses the same rendered tiles.
- The playback transport bar is `ui/src/PlaybackBar.svelte`, driven by
  `playbackBarState`; `playback.js` keeps the timeline, HLS/VOD, scrubbing and
  speed logic, and only writes the play/pause and speed state.
- The camera wizard and recording-schedules dialogs now render their own
  modal wrapper, focus trap and backdrop in Svelte; `cameras.js` and
  `schedules.js` keep only the state/API/validation lifecycle.
- The PTZ dialog is Svelte (`ui/src/PtzOverlay.svelte` +
  `ui/src/PtzPanel.svelte`) with `ptzState`; `ptz.js` keeps drag/position
  persistence, the privacy API and keyboard PTZ. The topbar talk, settings
  and privacy buttons now render reactively in `Shell.svelte` from
  `talkState`/`settingsState`/`ptzState`, while `talk.js` keeps the mic and
  session state machine and the per-tile trigger.
- The confirm/prompt/alert dialogs are Svelte (`ui/src/DialogHost.svelte`)
  with `dialogState`; `dialog.js` keeps the promise API used by every caller.
- The Users New-user and Change-password modals moved into
  `ui/src/UsersView.svelte`; `users.js` no longer manipulates their forms. The
  toast host is `ui/src/Toaster.svelte` with `toasts` in
  `ui/js/ui/toast.svelte.js`; `toast.js` is a thin wrapper for call sites. The
  remaining views still use the vanilla modules.

## 1.1.0 — 2026-10-23

This one is mostly about **credentials**. Every reusable password in a URL is
gone, machine access is a revocable token tied to a user, and roles plus a
per-camera ACL decide what each principal can see. Recording, live, playback
and two-way audio got their own hardening along the way. The Android phone and
TV clients have already been updated for the new contract.

### 🚨 Breaking changes

If you wrote a client, a script or a dashboard against 1.0.0, read this first.

- **HTTP Basic is gone.** Every route takes a Bearer credential: a session
  access token or a service token (`envr_svc_…`).
- **The RTSP relay URL changed.** It is now
  `rtsp://host:port/<camera-id>/<exp>.<sig>` — a 6-hour token scoped to one
  camera. There is no global relay username/password anymore; re-read
  `GET /api/cameras` for a fresh URL.
- **No more credentials in query strings.** The talk WebSocket no longer
  accepts `?token=`, the motion webhook no longer accepts `?token=`, and HTTP
  media no longer accepts the relay `user`/`pass` pair.
- **Pairing codes are 8 hex characters.** The 6-character compatibility form
  was removed.
- **Recordings and HLS require a bounded window.** `recordings/list`,
  `recordings/gaps` and the HLS playlist need `start` and `end`, and reject
  spans over 7 days (`422`).
- **TV/headless sessions changed.** The device flow now issues a refresh token
  and pins the session to the approving user's role, clamped to `user` when
  that user is an admin. Clients that ignore the new fields keep working.
- **`must_change_password` is enforced by the server.** Every protected route
  answers `403 {"code":"password_change_required"}` except the password
  change, logout and session revocation; clients should route that to the
  change screen.
- **Zabbix and other integrations use a service token**, not Basic auth.

### 🔐 Security and access control

- **Roles.** `admin` (everything), `user` (live, playback, PTZ, privacy,
  talk), `viewer` (live and events, never playback) and `monitor` (status and
  metrics only). The capability map is the single source of truth.
- **Per-camera ACL.** `acl_restricted` plus the `camera_acl` table narrow every
  role to a camera set; `0` still means all cameras. Out-of-scope camera
  endpoints answer `404` (not `403`), and `/api/cameras` plus `/api/status` are
  filtered. Admin bypasses the ACL.
- **Service tokens.** `POST /api/service-tokens` mints a token linked to a
  user; the raw `envr_svc_…` value is shown once and only its SHA-256 hash is
  stored. The token inherits the user's role and ACL and is invalidated
  immediately on revoke. Account, token and ACL management stays
  human-admin-only, and a token cannot mint more tokens.
- **Short-lived media grants.** Thumbnail, live MSE and HLS accept a camera-
  and surface-scoped `exp`/`sig` grant for clients that cannot set a header, so
  no reusable media password is needed. The same key signs the RTSP path
  token; the old `streamauth` credentials table is dropped on upgrade.
- **Refresh-token rotation with reuse detection.** A replayed refresh token
  within 30 s is treated as a lost response (401, session kept); later replay
  is treated as theft, deletes the session and emits `refresh_token_reuse` in
  the security log. Password and device sessions share the path.
- **Browser hardening.** CSP with the boot shims in `/boot.js`,
  `X-Frame-Options`/`frame-ancestors`, `Referrer-Policy`, a microphone-only
  `Permissions-Policy`, HSTS behind TLS and `no-store` on API responses. With
  no `cors_origins` configured, any origin may read responses but only
  explicitly listed origins get credentialed CORS.
- **Throttling behind a proxy.** Failed logins are keyed on the rightmost
  untrusted `X-Forwarded-For` hop (behind Caddy every request used to look
  like 127.0.0.1, so 20 bad passwords locked everyone out), attempts are
  reserved before the password hash so a burst cannot slip past the cap, and
  the per-user cap only blocks sources that are themselves failing.
- **Device flow.** Approval is claimed atomically (one token per pairing), code
  creation is rate-limited per IP and re-drawn on collision, and an account
  flagged for a password change cannot approve a device.
- **Security log hardening.** Every client-supplied field is quoted and
  escaped and `ip=` must parse as an address, so a crafted username or a
  `%0A` in the path cannot forge a line for fail2ban.
- **Smaller fixes.** Camera URLs are validated without echoing the credential;
  the snapshot proxy refuses active image types and stops following redirects;
  the last admin cannot be deleted or demoted; event deletion is admin-only;
  the database file is chmod 0600 and the example unit sets `UMask=0077`.

### ✨ Added

- **Disable a camera without deleting it.** Setting `enabled: false` stops the
  recorder, live MSE, relay and the interactive endpoints (PTZ, talk,
  settings, privacy, thumbnail, webhook), while the footage already on disk
  stays indexed and playable. Re-enabling re-probes the camera, so a lens left
  blacked out by privacy is picked up again.
- **Live camera settings (Thingino).** `GET/PUT /api/camera/{id}/settings`
  adjusts motion detection, mic, speaker and day/night auto, and the web UI
  gets a settings dialog for it.
- **Two-way audio grew up.** The ONVIF backchannel is discovered from the
  camera source (the probe reports codecs, so the config key is optional),
  Opus is passed through untouched, and the hand-rolled RTSP client was
  replaced by `gortsplib`: auth, TCP interleaved framing, keepalives, RTCP
  sender reports and AAC `a=fmtp` packetization come from the library, while
  the local SDP layer still picks the backchannel track and payload type the
  cameras actually send. The WebSocket read is capped at 1 MiB.
- **Retention removes orphan segments.** A sweep at startup and every 6 hours
  deletes segment-shaped files the index does not know about (failed inserts,
  crash leftovers, a lost `index.db`), which used to fill the recording volume
  silently.
- **Playback UI.** Previous/next recording, zoom controls on mobile, "Share
  this moment", a speed selector, and a correct return to live. The cursor
  re-anchors when the speed changes instead of re-timing what was already
  played.
- **UI and accessibility.** Shared thumbnail cache between the sidebar and the
  wall, a global Escape for custom modals, keyboard/reader activation for
  tiles, focus traps, live language switching for dynamic views, and a
  role-aware UI that hides what the server would refuse.
- **Zabbix and Grafana examples**, driven by a `monitor` user and a linked
  service token.

### 🛠️ Fixed and hardened

- **Media engine.** The recorder closes its RTSP client on every failed
  connect (a bad password used to leak a goroutine and a socket per retry) and
  tears the relay/MSE state down on any exit; retention honours cancellation;
  the low-disk watcher re-arms the emergency purge while space stays low;
  segment-index inserts retry with bounded backoff; `RemoveCamera` waits for
  the camera loop to exit; a slow live viewer is disconnected instead of
  losing parts mid-GOP; every live write has its own deadline; a negative
  initial DTS is shifted instead of wrapping `tfdt`; corrupt segments are
  bounded; the gap-fill ffmpeg run has a 30 s timeout; the recorder waits for
  a keyframe after a write error.
- **Recording ownership.** Recovery and reindex only claim files the
  `record_path` format attributes to the camera, so a rebuild no longer
  re-assigns another camera's footage. Deleting a camera removes its events
  and, in the background, its segments and unindexed leftovers.
- **Privacy and schedules.** Heartbeat state and manual toggles are applied
  under the same lock, both ways, and no longer fight; edits, deletes and the
  scheduler tick are serialized; background seeds drop results for a camera
  edited or deleted meanwhile.
- **Playback API.** `start`/`end` are required and capped at 7 days, so a
  parameterless request can no longer materialize a camera's whole segment
  index. Clip export validates the duration (a `1000h` string used to bypass
  the 4 h cap). PTZ rejects NaN/Inf, and `home` is only advertised and executed
  when `home_x`/`home_y` are configured.
- **Frontend.** MSE recovers from `QuotaExceeded` and append errors; a stale
  playback start can no longer hijack the live tiles; hidden-tab handling acts
  on the current state; the camera-list cache cannot be repopulated by an
  in-flight request after invalidation; the upgrade prompt accepts `http(s)`
  downloads from another origin but still blocks script URLs.
- **Build and startup.** The `linux/arm` build is fixed, and a missing config
  file now logs where the example lives.

### 📚 Docs

- `openapi.yaml`, `MEDIA.md`, `TALK.md`, `UPDATES.md`, `security-logging.md`,
  the INI reference and the example `Caddyfile`/unit describe the new auth
  contract, the roles/ACL and the token model.
- Decision records for browser live over WebRTC, MoQ and UDP hole punching
  (all evaluated and not adopted for now).

## 1.0.0 — 2026-07-27

🎉 **The first release.** Eneverre is a self-hosted NVR that ships as a single
static binary: download it, run it, open <http://localhost:8080/>, and add a
camera. No streaming server to install, no database to provision, no
configuration file required.

Everything below is new — it's the first version — so instead of a flat "Added"
list, here's what you actually get.

### 📦 One binary, zero dependencies

- Recording, live streaming, playback, and the web UI all run in-process.
  There is **no MediaMTX or ffmpeg to install and babysit**.
- Static builds for Linux (amd64, arm64, arm), macOS (amd64, arm64) and
  Windows (amd64, arm64), each with a SHA-256 checksum.
- Install however you like: extract a tarball, run
  [`scripts/install.sh`](scripts/install.sh) (Linux/macOS, optional systemd
  unit), [`scripts/install.ps1`](scripts/install.ps1) (Windows, optional native
  service), or build from source with `make build`.
- `eneverre.ini` is **optional**. With no config at all, sensible defaults
  apply; `--data-dir` keeps config, cameras, and the database under one folder.

### 🎥 Recording and playback

- **Recording is on by default** — that is the whole point of an NVR.
- Continuous recording with a **7-day retention** default, plus **per-camera
  schedules** so a camera can record only when you want it to.
- **Low-disk safety:** free space is checked continuously and the oldest
  recordings are pruned before the disk fills up. `max_part_size` keeps
  segment buffers from eating RAM.
- **Crash recovery:** the recording index is rebuilt automatically on restart,
  and a lost or corrupt index can be regenerated with the reindex option.
- A scrubbable **timeline** that keeps updating while you watch, gap-aware clip
  downloads, and **Share this moment** links that deep-link straight to a
  timestamp.

### 📡 Live view and two-way audio

- Low-latency **live in the browser** over MSE (fMP4) — no plugins, no Flash
  ghosts.
- **RTSP relay** for VLC, ffmpeg, and anything else that speaks RTSP.
- **H264 and H265/HEVC** both recorded, relayed, and served. Browser live for
  H265 depends on the browser having an HEVC decoder, and the UI says so
  clearly instead of showing a black tile.
- Audio in **AAC** and **G711** (transcoded to LPCM for fMP4).
- **Push-to-talk** two-way audio, with a clean shutdown when you release the
  button.

### 🕶️ Privacy, PTZ, and Thingino

- **Strict privacy mode** from the top bar: recording and transmission stop
  instantly. On Thingino cameras it also triggers the firmware lens blackout
  and parks the PTZ in a privacy position.
- **PTZ in degrees** — an absolute, camera-independent API. Double-click the
  image to move the camera there.
- Thingino cameras get their parameters configured automatically where
  possible, plus live thumbnails.

### 📱 Clients and synchronization

- A **built-in web UI** covering the same ground as the apps: camera wall,
  playback, PTZ, privacy, schedules, account, and status.
- **Eneverre Android** (phones) and **Eneverre TV** (Android TV) share the exact
  same state as the web UI — one camera list everywhere.
- **Code pairing** for TVs and headless screens: no keyboard gymnastics.
- **OTA update server** for the Android clients: publish an APK once and
  connected devices update themselves.
- The whole wire protocol is documented in
  [`doc/openapi.yaml`](doc/openapi.yaml) if you'd rather write your own client.

### 🔒 Security and operations

- The first boot generates a random `admin` password, logs it once, and
  **forces a password change** at first login. Prefer your own?
  `ENEVERRE_ADMIN_USER` / `ENEVERRE_ADMIN_PASS`.
- Access/refresh tokens with configurable lifetimes, a visible session list
  (including recently expired ones), and background cleanup of stale tokens.
- **Security log** in a stable one-line format for fail2ban / CrowdSec — see
  [`doc/security-logging.md`](doc/security-logging.md).
- `trusted_proxies` so the logged client IP is the real one behind a reverse
  proxy, and a CORS allowlist for locking down the browser surface.
- **Metrics** at `/api/metrics` (Prometheus) and `/api/metrics/json`, plus a
  status page in the UI.
- **Motion event ingestion** via a generic webhook, so any ONVIF or motion
  source can push into your timeline.

### 🌍 Interface

- Full **internationalization**, currently English and Spanish, selectable
  right from the login screen.
- Light and dark themes, keyboard and URL navigation, a drag-and-drop
  Locations sidebar, and Picture-in-Picture on Android.

### Known limits

- Browser live and streaming playback for **H265** require an HEVC-capable
  browser; the fallback is RTSP. Transcoding is deliberately out of scope.
- Clip **gap-fill** (the black "NO RECORDING" filler) is H264-only — an H265
  clip spanning a gap is truncated at the gap instead. The footage itself is
  untouched.
- Cameras offering codecs other than H264/H265 (AV1, MJPEG, …) are detected and
  logged, but neither recorded nor relayed.

### Getting started

```bash
curl -fsSLO "https://github.com/matiasdelellis/eneverre-server/releases/latest/download/eneverre-linux-amd64.tar.gz"
tar -xzf eneverre-linux-amd64.tar.gz
cd eneverre-*/
./eneverre
```

Then open <http://localhost:8080/> and follow the log for the admin password.
Everything else — configuration reference, the media engine, the API — lives in
[`doc/README.md`](doc/README.md).
