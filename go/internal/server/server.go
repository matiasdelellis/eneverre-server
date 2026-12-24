// Package server wires the HTTP routes and holds the application state on
// net/http.
package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"eneverre/internal/auth"
	"eneverre/internal/backchannel"
	"eneverre/internal/camera"
	"eneverre/internal/config"
	"eneverre/internal/discovery"
	"eneverre/internal/events"
	"eneverre/internal/media"
	"eneverre/internal/mediaauth"
	"eneverre/internal/metrics"
	"eneverre/internal/schedule"
	"eneverre/internal/servicetoken"
	"eneverre/internal/thingino"
	"eneverre/internal/updates"
)

// App carries the shared state for every request handler.
type App struct {
	cfg *config.Config
	db  *sql.DB
	// mediaAuth signs the short-lived HTTP media grants and the RTSP path
	// tokens. Set by main via SetMediaAuth; nil only in isolated tests.
	mediaAuth *mediaauth.Store
	// serviceTokens authenticates scoped machine tokens. Always set by New;
	// nil in tests that build App by hand without store.Init.
	serviceTokens *servicetoken.Store
	// camStore is the DB-backed source of truth for cameras. Reads for request
	// handling go through the in-memory `cameras` snapshot (rebuilt on every
	// create/delete); camStore is written on create/delete and read at startup.
	camStore *camera.Store
	// camerasMu guards the cameras slice, which is now mutable: the create/delete
	// endpoints add and remove entries at runtime. Every handler reads it through
	// getCamera/listCameras under this lock.
	camerasMu sync.RWMutex
	cameras   []camera.Camera
	// camMutateMu serializes whole camera mutations (create/update/delete): each
	// spans a DB write, an engine reconfigure (RemoveCamera+AddCamera has no
	// atomic form), and the in-memory update. Holding it across the sequence stops
	// two concurrent admin mutations of the same camera from interleaving (e.g. an
	// update racing a delete). camerasMu (above) only guards the slice itself and
	// is taken inside the small helpers; this is the coarser, handler-level lock.
	camMutateMu sync.Mutex
	// engine is the embedded media engine (recording, RTSP relay, live MSE,
	// playback). Always attached in normal operation (main builds and starts
	// it unconditionally); the [media] section only tunes it. May be nil in
	// tests that construct App directly without SetMediaEngine.
	engine *media.Engine
	// engineMu guards the engine assignment against the heartbeat goroutines
	// New starts before SetMediaEngine (see heartbeatEngine).
	engineMu  sync.RWMutex
	staticDir string
	assets    map[string]staticAsset // precomputed embedded UI (etag + gzip), nil if none
	// staticCacheControl is the Cache-Control header value sent for embedded
	// or on-disk static assets. Default "no-cache" (browser may store but
	// must revalidate via ETag). Use "no-store" from --no-cache to force
	// the browser to re-download on every page load (useful right after
	// a deploy, or as a permanent toggle for very low-traffic installs).
	staticCacheControl string
	// accessTTL / refreshTTL are the token lifetimes in seconds, resolved once
	// at startup from the [auth] section. accessTTL is the Bearer (access)
	// token life (login + device); refreshTTL is the refresh-token life that a
	// password-login session slides forward on each refresh.
	accessTTL  int64
	refreshTTL int64
	// secLog records authentication failures for fail2ban / CrowdSec. Never
	// nil (newSecLogger falls back to main-log-only when no file is set).
	secLog *secLogger

	// authThrottle caps failed password attempts per peer IP and username so
	// brute-forcing is bounded and bogus logins can't starve the CPU with
	// PBKDF2 passes (see ratelimit.go). Never nil.
	authThrottle *authThrottle

	// proxyTrust resolves the client IP for the access and security logs,
	// honoring X-Forwarded-For only from [server] trusted_proxies peers
	// (default: loopback). Nil-safe for tests that build App directly.
	proxyTrust *proxyTrust

	// cleanupGrace is the number of seconds a token stays visible in the
	// sessions list after it expires. The background cleaner deletes tokens
	// only when they have been expired for longer than this window. This lets
	// the frontend display expired sessions (in a separate "expired" list)
	// instead of having them disappear the moment they lapse.
	cleanupGrace int64

	// privacy tracks the live privacy (lens blackout) state per camera id. It is
	// seeded before serving from the persisted cameras.privacy_on rows
	// (SetInitialPrivacy), refreshed by the slow heartbeat and updated whenever
	// the privacy endpoint toggles it. Guarded by privacyMu since handlers run
	// concurrently and /api/cameras reads it.
	privacyMu sync.RWMutex
	// privacy is the EFFECTIVE state shown to clients and applied to the
	// engine: manualPrivacy OR the firmware's own privacy report. A firmware
	// report can add a pause but never clears an operator's manual one.
	privacy map[string]bool
	// privacyManual is the operator's intent, the only privacy state persisted
	// (cameras.privacy_on). The heartbeat refreshes the firmware half but
	// leaves this alone. Guarded by privacyMu; nil-safe for tests.
	privacyManual map[string]bool
	// privacyGen counts manual privacy writes per camera (handlePrivacy, and
	// the carry-over on camera update). A heartbeat snapshots it before its
	// ~1s firmware fetch and drops its reading if it moved meanwhile, so a
	// state read before a toggle can't overwrite the toggle. Guarded by
	// privacyMu; nil-safe (tests build App without New).
	privacyGen map[string]uint64

	// cfgGen counts, per camera, how many times its runtime caches were
	// dropped (dropCameraState: every update and delete). The background
	// seeds (heartbeat, talk-codec probe) snapshot it before their slow
	// network call and discard the result if it moved, so a probe of the old
	// config can't land after an edit — or resurrect a deleted camera's
	// entries. Guarded by cfgGenMu; nil-safe.
	cfgGenMu sync.Mutex
	cfgGen   map[string]uint64

	// schedOff tracks, per camera id, whether the recording scheduler has paused
	// it because the current time falls outside its schedule's armed windows.
	// The effective engine pause for a camera is privacy[id] || schedOff[id] (a
	// camera is stopped if the operator toggled privacy OR it is off-hours).
	// Guarded by privacyMu (the same lock as privacy): /api/cameras and
	// /api/status read both together, and reconcilePause reads both to compute
	// the combined pause. Only cameras currently off-hours have an entry.
	schedOff map[string]bool

	// schedStore is the DB-backed source of truth for recording schedules
	// (named programs). Read by the scheduler each evaluation and by the
	// schedule CRUD endpoints. May be nil in tests that build App directly.
	schedStore *schedule.Store

	// privacyOps serializes privacy toggles per camera: the toggle spans slow
	// firmware calls (PTZ move + lens blackout) plus the engine pause plus the
	// privacy map write, and two concurrent toggles interleaving could leave
	// the lens blacked out while recording (or vice versa). Per-camera (not
	// camMutateMu) because each thingino call can take up to 10s and must not
	// block admin mutations or other cameras' toggles. Guarded by privacyOpsMu;
	// entries live for the camera's lifetime (bounded by the camera count).
	// deviceCreateLimit caps unauthenticated pairing-code creation per
	// client IP (GET /api/auth/device).
	deviceCreateLimit *windowLimiter
	// deviceVerifyLimit caps pairing-code guesses per authenticated user and
	// client IP (POST /api/auth/device/verify).
	deviceVerifyLimit *windowLimiter
	// crashReportLimit caps unauthenticated diagnostic uploads per client IP.
	crashReportLimit *windowLimiter

	privacyOpsMu sync.Mutex
	privacyOps   map[string]*sync.Mutex

	// updatesRoot is the configured auto-update storage root, empty when
	// the [updates] section is not configured (in which case the
	// /api/app/* endpoints answer 503). Read-only handlers construct a
	// transient *updates.Store from it directly; updatesRegistry is used
	// by the publish handler, which needs a *Store shared across requests
	// to the same track so its internal mutex serializes concurrent
	// publishes.
	updatesRoot     string
	updatesRegistry *updates.Registry
	// apkSlots bounds concurrent public APK downloads (a slow reader holds a
	// socket and a file descriptor). apkPerIP bounds one source so a single
	// client cannot occupy every global slot. Nil in hand-built test Apps,
	// which means "no limit"; New always allocates them.
	apkSlots chan struct{}
	apkMu    sync.Mutex
	apkPerIP map[string]int

	// talk tracks the live two-way-audio backchannel session per camera id.
	// A camera is present in the map (possibly with a nil placeholder during
	// RTSP setup) while a client is talking, so a second client is rejected.
	// talkToken lets CloseTalk invalidate an in-flight reservation without
	// deleting a newer one that reserved the slot afterwards. Guarded by
	// talkMu since talk handlers run concurrently.
	talkMu    sync.Mutex
	talk      map[string]*backchannel.Session
	talkToken map[string]uint64

	// talkCodecs holds the push-to-talk codecs each camera accepts, discovered by
	// probing its backchannel SDP once at startup (see seedTalkCodecs). Guarded
	// by talkCodecsMu since the background probe writes it while /api/cameras reads.
	talkCodecsMu sync.RWMutex
	talkCodecs   map[string][]string

	// heartbeats holds each thingino camera's last slow-heartbeat snapshot and
	// when it was fetched, for the /api/status operator view (day/night mode,
	// illuminators, motion, audio). Seeded at startup by seedHeartbeats and
	// refreshed on a slow background loop (heartbeatLoop) — the heartbeat call
	// costs ~1s on the camera, so it is never fetched on a request path.
	heartbeatsMu sync.RWMutex
	heartbeats   map[string]heartbeatInfo

	// discoverFn runs the local-network camera scan for GET /api/discover.
	// Nil means discovery.Discover; tests inject a deterministic result.
	discoverFn func(context.Context) discovery.Result

	// metrics exposes Prometheus and JSON instrumentation for the entire service.
	// Nil when not configured (tests).
	metrics *metrics.Store

	// version is the build version, surfaced by the admin /api/status endpoint.
	// Set once from main via SetVersion; empty in tests.
	version string
	// startedAt is when the App was constructed, used for the status uptime.
	startedAt time.Time
}

// heartbeatInfo is the cached slow-heartbeat state of one thingino camera.
type heartbeatInfo struct {
	HB *thingino.Heartbeat
	At time.Time
}

// Token-lifetime defaults, used when nothing (flag/env/[auth]) sets them.
// Access in hours, refresh in days, each in its natural human scale.
const (
	DefaultAccessTTLHours = 24 // 1 day
	DefaultRefreshTTLDays = 90
)

// New builds an App and resolves the static UI directory. staticFS is the
// embedded web UI used as a fallback when no on-disk dir is present; pass nil
// to disable the fallback. staticCacheControl is the Cache-Control value
// served for static assets; pass "" to use the default ("no-cache").
// accessTTL/refreshTTL are the token lifetimes in seconds (already resolved by
// the caller with flag/env/config precedence); pass <= 0 to fall back to the
// built-in defaults. updatesRegistry is the auto-update track registry; pass
// nil when the feature is not configured (its Root() is then read as "").
func New(cfg *config.Config, db *sql.DB, camStore *camera.Store, schedStore *schedule.Store, cameras []camera.Camera, staticFS fs.FS, staticCacheControl string, accessTTL, refreshTTL int64, updatesRegistry *updates.Registry) *App {
	if staticCacheControl == "" {
		staticCacheControl = "no-cache"
	}
	if accessTTL <= 0 {
		accessTTL = int64(DefaultAccessTTLHours) * 3600
	}
	if refreshTTL <= 0 {
		refreshTTL = int64(DefaultRefreshTTLDays) * 86400
	}
	updatesRoot := ""
	if updatesRegistry != nil {
		updatesRoot = updatesRegistry.Root()
	} else {
		updatesRegistry = updates.NewRegistry("")
	}
	a := &App{
		cfg:                cfg,
		db:                 db,
		camStore:           camStore,
		schedStore:         schedStore,
		cameras:            cameras,
		staticDir:          resolveStaticDir(),
		staticCacheControl: staticCacheControl,
		accessTTL:          accessTTL,
		refreshTTL:         refreshTTL,
		cleanupGrace:       int64(cfg.AuthCleanupGraceHours()) * 3600,
		secLog:             newSecLogger(cfg.AuthSecurityLog()),
		authThrottle:       newAuthThrottle(),
		deviceCreateLimit:  newWindowLimiter(deviceCreatesPerWindow, 5*time.Minute),
		deviceVerifyLimit:  newWindowLimiter(deviceVerifiesPerWindow, 5*time.Minute),
		crashReportLimit:   newWindowLimiter(crashReportsPerWin, crashReportWindow),
		proxyTrust:         newProxyTrust(cfg.TrustedProxies()),
		privacy:            make(map[string]bool),
		privacyManual:      make(map[string]bool),
		heartbeats:         make(map[string]heartbeatInfo),
		schedOff:           make(map[string]bool),
		privacyOps:         make(map[string]*sync.Mutex),
		updatesRoot:        updatesRoot,
		updatesRegistry:    updatesRegistry,
		talk:               make(map[string]*backchannel.Session),
		talkToken:          make(map[string]uint64),
		apkSlots:           make(chan struct{}, 8),
		apkPerIP:           make(map[string]int),
		talkCodecs:         make(map[string][]string),
		startedAt:          time.Now(),
	}
	if db != nil {
		a.serviceTokens = servicetoken.NewStore(db)
	}
	// Precompute the embedded UI (ETag + gzip) so repeat loads revalidate
	// cheaply instead of re-downloading. Only used when no on-disk dir wins.
	if staticFS != nil {
		a.assets = buildStaticAssets(staticFS)
	}
	// Seed live privacy state and the heartbeat cache in the background — the
	// slow heartbeat must not delay serving, and any camera that's unreachable
	// just stays at false / uncached.
	go a.seedHeartbeats()
	// Refresh the heartbeat cache on a slow cadence so the status view stays
	// current without hammering the cameras.
	go a.heartbeatLoop()
	// Discover per-camera talk codecs in the background, for the same reason: the
	// RTSP probe must not delay serving, and unreachable cameras just report no
	// codecs (clients then assume G.711).
	go a.seedTalkCodecs()
	// Start the periodic token-cleanup ticker (0 or negative interval means
	// the background loop is disabled; cleanup still runs on login).
	if min := cfg.AuthCleanupIntervalMinutes(); min > 0 {
		go a.startTokenCleaner(time.Duration(min) * time.Minute)
	}
	// The event-retention sweep is started from SetMediaEngine, once the media
	// engine (and its [media] retain window) is known.
	return a
}

// SetVersion records the build version for the admin /api/status endpoint.
// Called from main after New (mirrors SetMetrics / SetMediaEngine).
func (a *App) SetVersion(v string) { a.version = v }

// SetMediaAuth wires the shared media/RTSP token signer. main calls it once
// before serving; tests that build App by hand call it too.
func (a *App) SetMediaAuth(s *mediaauth.Store) { a.mediaAuth = s }

// getCamera returns a copy of the camera with the given id (and true), or a
// zero Camera and false. Taken under the read lock so it is safe against a
// concurrent create/delete. Callers get a value copy, so mutating it never
// races with another reader.
func (a *App) getCamera(id string) (camera.Camera, bool) {
	a.camerasMu.RLock()
	defer a.camerasMu.RUnlock()
	for i := range a.cameras {
		if a.cameras[i].ID == id {
			return a.cameras[i], true
		}
	}
	return camera.Camera{}, false
}

// listCameras returns a snapshot copy of the current camera set under the read
// lock, so iterating it never races with a create/delete.
func (a *App) listCameras() []camera.Camera {
	a.camerasMu.RLock()
	defer a.camerasMu.RUnlock()
	out := make([]camera.Camera, len(a.cameras))
	copy(out, a.cameras)
	return out
}

// addCamera appends a camera to the in-memory set under the write lock. Called
// by the create endpoint after the DB row and engine pipeline are in place.
func (a *App) addCamera(cam camera.Camera) {
	a.camerasMu.Lock()
	defer a.camerasMu.Unlock()
	a.cameras = append(a.cameras, cam)
}

// updateCamera replaces the in-memory entry for cam.ID in place (preserving its
// position) under the write lock. Returns true when the camera was present.
func (a *App) updateCamera(cam camera.Camera) bool {
	a.camerasMu.Lock()
	defer a.camerasMu.Unlock()
	for i := range a.cameras {
		if a.cameras[i].ID == cam.ID {
			a.cameras[i] = cam
			return true
		}
	}
	return false
}

// removeCamera drops the camera with the given id from the in-memory set under
// the write lock. Returns true when it was present.
func (a *App) removeCamera(id string) bool {
	a.camerasMu.Lock()
	defer a.camerasMu.Unlock()
	for i := range a.cameras {
		if a.cameras[i].ID == id {
			a.cameras = append(a.cameras[:i], a.cameras[i+1:]...)
			return true
		}
	}
	return false
}

// SetMetrics attaches the metrics store. Called from main so the /api/metrics
// and /api/metrics/json endpoints serve instrumentation data.
func (a *App) SetMetrics(m *metrics.Store) {
	a.metrics = m
}

// Cameras returns a snapshot copy of the current camera set. Safe for
// concurrent access; used by the metrics collector on each scrape so counts
// track runtime create/delete instead of a stale startup snapshot.
func (a *App) Cameras() []camera.Camera {
	return a.listCameras()
}

// PrivacyState returns the current privacy state for a camera. Safe for
// concurrent access; used by the metrics collector on each scrape.
func (a *App) PrivacyState(id string) bool {
	a.privacyMu.RLock()
	defer a.privacyMu.RUnlock()
	return a.privacy[id]
}

// SetInitialPrivacy seeds the manual and effective privacy maps from the
// persisted camera state. Called once at startup, before SetMediaEngine, so
// /api/cameras withholds the live URLs from the first request instead of
// waiting for the heartbeat seed, and SetMediaEngine re-applies the pause.
func (a *App) SetInitialPrivacy(states map[string]bool) {
	a.privacyMu.Lock()
	defer a.privacyMu.Unlock()
	if a.privacy == nil {
		a.privacy = make(map[string]bool)
	}
	if a.privacyManual == nil {
		a.privacyManual = make(map[string]bool)
	}
	for id, on := range states {
		if on {
			a.privacy[id] = true
			a.privacyManual[id] = true
		}
	}
}

// SetMediaEngine attaches the embedded media engine. Called from main after the
// engine is started, so the playback/live handlers serve from it. A nil
// engine means the [media] section is not configured; the playback endpoints
// answer 404 in that case.
func (a *App) SetMediaEngine(e *media.Engine) {
	a.engineMu.Lock()
	a.engine = e
	a.engineMu.Unlock()
	// Re-apply any privacy state already seeded (the persisted rows loaded before
	// Start, or a heartbeat that landed before the engine attached) so it pauses
	// recording + transmission even if the heartbeat seed runs later. SetPrivacy
	// is idempotent, so overlapping with the heartbeat is harmless.
	a.privacyMu.RLock()
	on := make([]string, 0, len(a.privacy))
	for id, p := range a.privacy {
		if p {
			on = append(on, id)
		}
	}
	a.privacyMu.RUnlock()
	for _, id := range on {
		e.SetPrivacy(id, true)
	}
	// Mirror recording retention onto motion events: when [media] retain is set,
	// prune events on the same window so the events table never outlives the
	// footage its rows reference. Enabled here because the retain window lives on
	// the engine, which only becomes available now.
	if e != nil && e.Retain() > 0 {
		go a.startEventCleaner(eventRetentionInterval)
	}
	// Drive per-camera recording schedules now that the engine (the thing that
	// pauses/resumes a camera's pipeline) is attached: reconcile once so any
	// camera currently off-hours starts paused, then re-evaluate every minute.
	if e != nil {
		go a.startScheduler()
	}
}

// startTokenCleaner runs cleanupExpiredTokens on a ticker. The ticker is
// stopped when the App's lifecycle ends (the goroutine exits when the program
// does). This keeps the tokens table lean between logins, so a rarely-used
// installation doesn't accumulate dead rows for days.
func (a *App) startTokenCleaner(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for range ticker.C {
		a.cleanupExpiredTokens()
	}
}

// eventRetentionInterval is how often the event-retention sweep runs. Motion
// events accrue slowly, so an hourly pass is ample and cheap.
const eventRetentionInterval = time.Hour

// pruneOldEvents deletes motion events older than the recording-retention window
// ([media] retain), so the events table is aged out on the exact same schedule
// as the footage its rows reference. No-op when there is no engine or retention
// is disabled (retain = 0, keep forever).
func (a *App) pruneOldEvents() {
	if a.engine == nil {
		return
	}
	retain := a.engine.Retain()
	if retain <= 0 {
		return
	}
	cutoff := time.Now().Add(-retain).Unix()
	n, err := events.Prune(a.db, cutoff)
	if err != nil {
		slog.Warn("event retention prune failed", "err", err)
		return
	}
	if n > 0 {
		slog.Info("event retention pruned", "deleted", n, "retain", retain)
	}
}

// startEventCleaner prunes old events once at startup and then on a ticker, so
// the events table doesn't grow unbounded while the recordings it references are
// aged out by the media retention loop. Started from SetMediaEngine only when
// [media] retain is set (that is where the retention window becomes known).
func (a *App) startEventCleaner(interval time.Duration) {
	a.pruneOldEvents()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for range ticker.C {
		a.pruneOldEvents()
	}
}

// seedTalkCodecs probes each camera once to discover which push-to-talk
// codecs it accepts, so /api/cameras can tell clients whether AAC is available
// instead of leaving them to guess. Cameras are probed concurrently; failures
// (unreachable / auth) are logged and leave the list empty, which clients treat
// as G.711-only.
func (a *App) seedTalkCodecs() {
	for _, c := range a.listCameras() {
		a.seedTalkCodecsFor(c)
	}
}

// backchannelURL resolves the RTSP URL used for two-way audio: the explicit
// `backchannel` config when set, otherwise the camera's `source` URL when the
// startup/create-time probe found a send-capable audio track on it. An empty
// string means talk is unavailable for the camera.
func (a *App) backchannelURL(c camera.Camera) string {
	if c.Backchannel != "" {
		return c.Backchannel
	}
	if c.Source == "" {
		return ""
	}
	a.talkCodecsMu.RLock()
	_, ok := a.talkCodecs[c.ID]
	a.talkCodecsMu.RUnlock()
	if !ok {
		return ""
	}
	return c.Source
}

// seedTalkCodecsFor probes one camera's backchannel codecs in the background
// (no-op for cameras with neither a backchannel nor a source URL). Called at
// startup by seedTalkCodecs and again when a camera is created or updated, so a
// newly added talk-capable camera advertises its codecs without a restart.
// When the camera defines no explicit backchannel URL, the source URL itself is
// probed — on thingino the ONVIF backchannel lives on the same RTSP endpoint —
// and a successful probe turns talk on for the camera (backchannelURL above).
func (a *App) seedTalkCodecsFor(c camera.Camera) {
	if !c.Enabled {
		return
	}
	url := c.Backchannel
	if url == "" {
		url = c.Source
	}
	if url == "" {
		return
	}
	gen := a.camConfigGen(c.ID)
	go func() {
		codecs, err := backchannel.ProbeCodecs(context.Background(), url)
		if err != nil || len(codecs) == 0 {
			if err != nil {
				slog.Warn("talk codec probe failed", "camera", c.ID, "err", err)
			}
			return
		}
		a.talkCodecsMu.Lock()
		if a.camConfigGen(c.ID) != gen { // camera edited/deleted meanwhile
			a.talkCodecsMu.Unlock()
			return
		}
		a.talkCodecs[c.ID] = codecs
		a.talkCodecsMu.Unlock()
		slog.Info("talk codecs discovered", "camera", c.ID, "codecs", codecs)
	}()
}

// seedHeartbeats queries each thingino camera's slow heartbeat once to seed
// the privacy state and the operator-facing heartbeat cache. Cameras are
// polled concurrently; failures (unreachable / bad token) are logged and
// leave both the privacy state and the cache untouched.
func (a *App) seedHeartbeats() {
	for _, c := range a.listCameras() {
		a.seedHeartbeatFor(c)
	}
}

// seedHeartbeatFor queries one thingino camera's slow heartbeat in the
// background (no-op for cameras without thingino credentials). Called at
// startup by seedHeartbeats, again when a camera is created or updated, and
// on every heartbeatLoop tick. One fetch feeds both consumers: the privacy
// state map (the firmware report can ADD a pause, but never clears the
// operator's manual intent) and the heartbeat cache served by /api/status.
func (a *App) seedHeartbeatFor(c camera.Camera) {
	if !c.Enabled || c.ThinginoURL == "" || c.ThinginoAPIKey == "" {
		return
	}
	cfgGen := a.camConfigGen(c.ID)
	go func() {
		a.privacyMu.RLock()
		gen := a.privacyGen[c.ID]
		a.privacyMu.RUnlock()
		hb, err := thingino.State(c.ThinginoURL, c.ThinginoAPIKey)
		if err != nil {
			slog.Warn("heartbeat seed failed", "camera", c.ID, "err", err)
			return
		}
		a.heartbeatsMu.Lock()
		if a.camConfigGen(c.ID) != cfgGen { // camera edited/deleted meanwhile
			a.heartbeatsMu.Unlock()
			return
		}
		a.heartbeats[c.ID] = heartbeatInfo{HB: hb, At: time.Now()}
		a.heartbeatsMu.Unlock()

		if !c.Capabilities.Privacy {
			return
		}
		// Under the privacy op lock so this can't interleave with a manual
		// toggle, and only if no toggle landed while the fetch was in flight
		// (the reading would predate it).
		//
		// The firmware can ADD a pause (someone pressed the camera's button or
		// used its app), but its "off" report must never clear the operator's
		// manual pause: a stale/partial 200 or an old firmware would otherwise
		// silently resume recording a camera the operator believes private.
		mu := a.privacyOp(c.ID)
		mu.Lock()
		defer mu.Unlock()
		a.privacyMu.Lock()
		if a.privacyGen[c.ID] != gen || a.camConfigGen(c.ID) != cfgGen {
			a.privacyMu.Unlock()
			return
		}
		firmwareOn := bool(hb.PrivacyEnabled)
		effective := a.privacyManual[c.ID] || firmwareOn
		a.privacy[c.ID] = effective
		off := a.schedOff[c.ID]
		a.privacyMu.Unlock()
		if effective {
			// Privacy (manual or firmware) stops transmission: an open talk
			// session must not keep sending audio to the camera speaker.
			a.CloseTalk(c.ID)
		}
		if e := a.heartbeatEngine(); e != nil {
			e.SetPrivacy(c.ID, effective || off)
		}
		// Only the manual intent is persisted (cameras.privacy_on). Firmware
		// privacy is re-read on the next heartbeat; persisting it would turn a
		// temporary camera-side toggle into a sticky operator decision.
	}()
}

// camConfigGen returns the camera's config generation (see cfgGen).
func (a *App) camConfigGen(id string) uint64 {
	a.cfgGenMu.Lock()
	defer a.cfgGenMu.Unlock()
	return a.cfgGen[id]
}

// bumpCamConfigGen invalidates in-flight seeds for the camera.
func (a *App) bumpCamConfigGen(id string) {
	a.cfgGenMu.Lock()
	defer a.cfgGenMu.Unlock()
	if a.cfgGen == nil {
		a.cfgGen = make(map[string]uint64)
	}
	a.cfgGen[id]++
}

// heartbeatEngine reads a.engine for the heartbeat goroutines. New starts
// them before main calls SetMediaEngine, so they are the one reader that can
// race the assignment; every handler runs after it (the server starts
// serving later) and reads a.engine directly.
func (a *App) heartbeatEngine() *media.Engine {
	a.engineMu.RLock()
	defer a.engineMu.RUnlock()
	return a.engine
}

// heartbeatLoop refreshes the cached thingino heartbeats on a slow cadence so
// /api/status shows day/night, illuminator, motion and audio state that is
// minutes old at worst, without ever fetching on a request path (the call
// costs ~1s per camera on the firmware). The ticker sleeps between rounds;
// the first refresh happens one interval after startup, once the startup seed
// has already populated the cache.
func (a *App) heartbeatLoop() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		for _, c := range a.listCameras() {
			a.seedHeartbeatFor(c)
		}
	}
}

// resolveStaticDir returns the on-disk directory to serve the web UI from, or
// "" to use the copy embedded at build time. ENEVERRE_STATIC_DIR is the only
// way to select one: point it at go/static after `make ui` (or use `npm run
// dev` in ui/ for HMR). There is deliberately no cwd-relative autodetection — a released
// binary must serve exactly the assets embedded in it, no matter which
// directory it happens to be started from.
func resolveStaticDir() string {
	return strings.TrimSpace(os.Getenv("ENEVERRE_STATIC_DIR"))
}

// Handler returns the fully wired HTTP handler (routes + CORS).
func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()

	// health
	mux.HandleFunc("GET /api/health", a.handleHealth)

	// admin operational status (per-camera state + disk headroom)
	mux.HandleFunc("GET /api/status", a.handleStatus)

	// metrics (Prometheus + JSON). Open to a local scraper (Prometheus on the
	// same host, hitting us directly) but authenticated from anywhere else, so
	// the endpoint is not exposed publicly through the reverse proxy. Registered
	// only when a metrics store has been wired (never in tests).
	if a.metrics != nil {
		mux.Handle("GET /api/metrics", a.gateMetrics(a.metrics.PrometheusHandler()))
		mux.Handle("GET /api/metrics/json", a.gateMetrics(a.metrics.JSONHandler()))
	}

	// browser sessions
	mux.HandleFunc("POST /api/auth/login", a.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", a.handleLogout)
	mux.HandleFunc("POST /api/auth/refresh", a.handleRefresh)

	// cameras and camera operations
	mux.HandleFunc("GET /api/cameras", a.handleCameras)
	// Camera CRUD (admin only). Create/probe live under the plural collection;
	// delete uses the singular per-camera prefix, consistent with the other
	// per-camera operations below.
	mux.HandleFunc("POST /api/cameras", a.handleCreateCamera)
	mux.HandleFunc("GET /api/schedules", a.handleListSchedules)
	mux.HandleFunc("POST /api/schedules", a.handleCreateSchedule)
	mux.HandleFunc("GET /api/schedule/{id}", a.handleGetSchedule)
	mux.HandleFunc("PUT /api/schedule/{id}", a.handleUpdateSchedule)
	mux.HandleFunc("DELETE /api/schedule/{id}", a.handleDeleteSchedule)
	mux.HandleFunc("POST /api/cameras/probe", a.handleProbeCamera)
	mux.HandleFunc("POST /api/cameras/probe-thingino", a.handleProbeThingino)
	mux.HandleFunc("GET /api/discover", a.handleDiscover)
	mux.HandleFunc("GET /api/camera/{cam_id}/config", a.handleGetCameraConfig)
	mux.HandleFunc("PUT /api/camera/{cam_id}", a.handleUpdateCamera)
	mux.HandleFunc("DELETE /api/camera/{cam_id}", a.handleDeleteCamera)
	mux.HandleFunc("POST /api/camera/{cam_id}/ptz/move", a.handlePTZMove)
	mux.HandleFunc("POST /api/camera/{cam_id}/ptz/home", a.handlePTZHome)
	mux.HandleFunc("PUT /api/camera/{cam_id}/ptz/home/current", a.handlePTZSaveHome)
	mux.HandleFunc("PUT /api/camera/{cam_id}/ptz/privacy/current", a.handlePTZSavePrivacy)
	mux.HandleFunc("POST /api/camera/{cam_id}/ptz/recalibrate", a.handlePTZRecalibrate)
	mux.HandleFunc("POST /api/camera/{cam_id}/privacy", a.handlePrivacy)
	mux.HandleFunc("GET /api/camera/{cam_id}/settings", a.handleGetCameraSettings)
	mux.HandleFunc("PUT /api/camera/{cam_id}/settings", a.handleSetCameraSettings)
	mux.HandleFunc("GET /api/camera/{cam_id}/thumbnail", a.handleThumbnail)
	mux.HandleFunc("GET /api/camera/{cam_id}/talk", a.handleTalk)
	// recordings (embedded engine). All under the /recordings/ prefix,
	// consistent with the /api/recordings/paths collection.
	mux.HandleFunc("GET /api/camera/{cam_id}/recordings/list", a.handlePlaybackList)
	mux.HandleFunc("GET /api/camera/{cam_id}/recordings/get", a.handlePlaybackGet)
	mux.HandleFunc("GET /api/camera/{cam_id}/recordings/timeline", a.handlePlaybackTimeline)
	mux.HandleFunc("GET /api/camera/{cam_id}/recordings/gaps", a.handlePlaybackGaps)
	// collection: camera ids that have recordings (for recordings-only clients)
	mux.HandleFunc("GET /api/recordings/paths", a.handleRecordingPaths)
	// HLS VOD. Playlist init/segment URIs are relative, so they resolve under
	// this same /recordings/hls/ prefix. Gaps between segments are emitted as
	// EXT-X-DISCONTINUITY in the playlist; the player (hls.js, VLC, ExoPlayer,
	// AVPlayer) handles them per the HLS spec.
	mux.HandleFunc("GET /api/camera/{cam_id}/recordings/hls/playlist.m3u8", a.handlePlaybackHLSPlaylist)
	mux.HandleFunc("GET /api/camera/{cam_id}/recordings/hls/init.mp4", a.handlePlaybackHLSInit)
	mux.HandleFunc("GET /api/camera/{cam_id}/recordings/hls/segment.m4s", a.handlePlaybackHLSSegment)

	// embedded live (MSE fMP4). The engine is always running, so these are
	// always routed; for a camera whose `mse` feature is off there is no
	// broadcaster, so `info` reports {"available": false} and `stream` returns
	// 503, and the client falls back to its hls/webrtc URL from /api/cameras.
	mux.HandleFunc("GET /api/camera/{cam_id}/live/info", a.handleLiveInfo)
	mux.HandleFunc("GET /api/camera/{cam_id}/live/stream", a.handleLiveStream)

	// device login flow
	mux.HandleFunc("GET /api/auth/device", a.handleCreateDevice)
	mux.HandleFunc("GET /api/auth/device/{device_code}", a.handleCheckDevice)
	mux.HandleFunc("POST /api/auth/device/verify", a.handleVerifyDevice)

	// unauthenticated, unlisted crash reports (see handlers_crash.go)
	mux.HandleFunc("POST /api/crash", a.handleCrashReport)
	mux.HandleFunc("GET /api/crash/{id}", a.handleCrashReportView)

	// events (all under the singular /api/camera/{cam_id}/ prefix, consistent
	// with the other per-camera endpoints)
	mux.HandleFunc("POST /api/camera/{cam_id}/events", a.handleWebhookEvent)
	mux.HandleFunc("GET /api/camera/{cam_id}/events", a.handleListEvents)
	mux.HandleFunc("DELETE /api/camera/{cam_id}/events/{event_id}", a.handleDeleteEvent)

	// auto-update. Track is an arbitrary operator/CI-chosen identifier — the
	// server has no fixed track list, so publishing to a new track name is
	// enough to start serving it. Each track is independent: a publish on
	// one does not touch another. Endpoints answer 503 when the [updates]
	// section is not configured, and 400 when the track name fails
	// validTrack (see handlers_updates.go).
	mux.HandleFunc("GET /api/app/{track}/update", a.handleAppUpdate)
	mux.HandleFunc("POST /api/admin/app/updates/{track}", a.handleAppUpdatesPublish)
	mux.HandleFunc("GET /api/app/updates/{track}/{filename}", a.handleAppUpdateFile)

	// users
	mux.HandleFunc("GET /api/users", a.handleListUsers)
	mux.HandleFunc("POST /api/users", a.handleCreateUser)
	mux.HandleFunc("GET /api/users/{username}/cameras", a.handleGetUserCameras)
	mux.HandleFunc("PUT /api/users/{username}/cameras", a.handlePutUserCameras)
	mux.HandleFunc("GET /api/service-tokens", a.handleListServiceTokens)
	mux.HandleFunc("POST /api/service-tokens", a.handleCreateServiceToken)
	mux.HandleFunc("DELETE /api/service-token/{id}", a.handleRevokeServiceToken)
	mux.HandleFunc("PUT /api/users/me/password", a.handleChangeMyPassword)
	mux.HandleFunc("PUT /api/users/me/name", a.handleChangeMyName)
	mux.HandleFunc("GET /api/users/me/sessions", a.handleListMySessions)
	mux.HandleFunc("DELETE /api/users/me/sessions/{session_id}", a.handleRevokeMySession)
	mux.HandleFunc("PUT /api/users/{username}/role", a.handleUpdateRole)
	mux.HandleFunc("PUT /api/users/{username}/password", a.handleChangePassword)
	mux.HandleFunc("PUT /api/users/{username}/name", a.handleChangeName)
	mux.HandleFunc("DELETE /api/users/{username}", a.handleDeleteUser)

	// static UI (catch-all, lowest precedence). Prefer an on-disk dir — so UI
	// edits show up without a rebuild — and fall back to the embedded copy.
	switch {
	case a.staticDir != "":
		// On-disk dir wins for live UI edits (dev); no caching so changes show
		// up on refresh.
		slog.Info("serving UI from disk", "dir", a.staticDir)
		mux.Handle("/", http.FileServer(http.Dir(a.staticDir)))
	case a.assets != nil:
		if len(a.assets) == 0 {
			slog.Warn("embedded UI is empty; run `make ui` before `go build` (serving a placeholder page)")
		}
		slog.Info("serving UI from embedded assets", "files", len(a.assets))
		mux.HandleFunc("/", a.serveStatic)
	default:
		slog.Warn("static dir not found; UI not served")
	}

	// accessLog is outermost so every request (including CORS preflight) is
	// logged; cors handles OPTIONS before the mux. [server] cors_origins picks
	// which Origins get credentials (none by default) — see cors.
	// securityHeaders sets CSP/frame/HSTS on every response; noStoreAPI keeps
	// API responses (tokens, camera credentials, media grants) out of caches.
	return securityHeaders(accessLog(cors(noStoreAPI(limitRequestURI(mux)), a.cfg.CORSOrigins()), a.proxyTrust))
}

// --- response helpers ----------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// httpError writes the API's standard error body shape: {"detail": "..."}.
func httpError(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]string{"detail": detail})
}

// httpErrorCode is httpError with a stable machine-readable code. Clients can
// key off it while the human-readable detail stays free to change.
func httpErrorCode(w http.ResponseWriter, status int, code, detail string) {
	writeJSON(w, status, map[string]string{"detail": detail, "code": code})
}

// thinginoError turns a Thingino client error into a 502 with an unambiguous
// message. A 401/403 means the camera was reached but rejected our stored API
// token (commonly because it changed), which is distinct from a network
// failure — and must not surface as a 401 to the browser, which would treat it
// as the user's own session expiring.
func thinginoError(w http.ResponseWriter, err error) {
	var se *thingino.StatusError
	if errors.As(err, &se) {
		if se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden {
			httpError(w, http.StatusBadGateway, "Camera rejected the API token — it may have changed; update the camera's token")
			return
		}
		httpError(w, http.StatusBadGateway, fmt.Sprintf("Camera returned HTTP %d", se.Code))
		return
	}
	httpError(w, http.StatusBadGateway, "Camera unreachable: "+err.Error())
}

// --- auth gates ----------------------------------------------------------

func (a *App) unauthorized(w http.ResponseWriter) {
	httpError(w, http.StatusUnauthorized, "Unauthorized")
}

// requireUser enforces a Bearer credential (human session or machine token)
// and the must-change-password gate, writing 401/403 and returning nil on
// failure. Role and camera-ACL checks happen in requireCapability and the
// per-camera helpers.
func (a *App) requireUser(w http.ResponseWriter, r *http.Request) *auth.CurrentUser {
	u := a.currentUser(r)
	if u == nil {
		a.unauthorized(w)
		return nil
	}
	if u.MustChangePassword && !passwordChangeAllowed(r) {
		httpErrorCode(w, http.StatusForbidden, "password_change_required",
			"Password change required")
		return nil
	}
	return u
}

// requireHuman is requireUser plus "not a machine token". It guards personal
// account actions (password, name, sessions, logout) and human-only flows such
// as approving a TV pairing code.
func (a *App) requireHuman(w http.ResponseWriter, r *http.Request) *auth.CurrentUser {
	u := a.requireUser(w, r)
	if u == nil {
		return nil
	}
	if u.IsService() {
		httpError(w, http.StatusForbidden, "Machine tokens cannot perform this action")
		return nil
	}
	return u
}

// requireCapability accepts any principal whose role grants cap. The camera
// ACL is checked separately by the camera handlers (a role may allow playback
// but only for the cameras the principal is allowed to see).
func (a *App) requireCapability(w http.ResponseWriter, r *http.Request, cap auth.Capability) *auth.CurrentUser {
	u := a.requireUser(w, r)
	if u == nil {
		return nil
	}
	if !u.Can(cap) {
		httpError(w, http.StatusForbidden, "Missing capability: "+string(cap))
		return nil
	}
	return u
}

// requireAdmin enforces the admin role. A service token linked to an admin
// inherits it (treat such a token with the same care as an admin password).
func (a *App) requireAdmin(w http.ResponseWriter, r *http.Request) *auth.CurrentUser {
	u := a.requireUser(w, r)
	if u == nil {
		return nil
	}
	if !u.IsAdmin() {
		httpError(w, http.StatusForbidden, "Admin required")
		return nil
	}
	return u
}

// requireHumanAdmin is requireAdmin plus "not a machine token". Account,
// service-token and camera-ACL management stay human-only even for an
// admin-linked token.
func (a *App) requireHumanAdmin(w http.ResponseWriter, r *http.Request) *auth.CurrentUser {
	u := a.requireHuman(w, r)
	if u == nil {
		return nil
	}
	if !u.IsAdmin() {
		httpError(w, http.StatusForbidden, "Admin required")
		return nil
	}
	return u
}

// passwordChangeAllowed lists the endpoints a flagged user may still reach:
// the change itself, logout, and the session list/revoke controls (so a
// borrowed or lost device can be cut off before the password is changed).
func passwordChangeAllowed(r *http.Request) bool {
	switch {
	case r.Method == http.MethodPut && r.URL.Path == "/api/users/me/password":
		return true
	case r.Method == http.MethodPost && r.URL.Path == "/api/auth/logout":
		return true
	case r.Method == http.MethodGet && r.URL.Path == "/api/users/me/sessions":
		return true
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/users/me/sessions/"):
		return true
	default:
		return false
	}
}

// requireMediaAccess authorizes one camera media surface. First-party clients
// present a normal Bearer session. Clients that cannot set headers (HLS
// players, browser <img>) may present a signed grant minted with the media-auth
// key — exp=<unix>&sig=<hex>, scoped to the camera and the media surface (live,
// thumb, hls). No endpoint issues those grants (the stock build mints none);
// they exist for integrations. There is no reusable password form.
func (a *App) requireMediaAccess(w http.ResponseWriter, r *http.Request, camID, scope string) bool {
	q := r.URL.Query()
	expRaw, sig := q.Get("exp"), q.Get("sig")
	if expRaw != "" || sig != "" {
		if expRaw == "" || sig == "" || a.mediaAuth == nil {
			a.logMediaAuthFailure(r, camID, scope, "media_grant_malformed")
			httpError(w, http.StatusUnauthorized, "Unauthorized")
			return false
		}
		exp, err := strconv.ParseInt(expRaw, 10, 64)
		if err != nil {
			a.logMediaAuthFailure(r, camID, scope, "media_grant_malformed")
			httpError(w, http.StatusUnauthorized, "Unauthorized")
			return false
		}
		if !a.mediaAuth.Validate(camID, scope, exp, sig) {
			reason := "media_grant_invalid"
			if exp <= time.Now().Unix() {
				reason = "media_grant_expired"
			}
			a.logMediaAuthFailure(r, camID, scope, reason)
			httpError(w, http.StatusUnauthorized, "Unauthorized")
			return false
		}
		return true
	}

	return a.requireMediaSession(w, r, camID, scope)
}

// requireMediaSession is the session/service-token leg of requireMediaAccess.
// Signed grants are already camera-scoped and bypass it. A live/thumbnail
// surface needs the live capability; HLS is playback and needs playback.
func (a *App) requireMediaSession(w http.ResponseWriter, r *http.Request, camID, scope string) bool {
	u := a.requireUser(w, r)
	if u == nil {
		return false
	}
	cap := auth.CapLive
	if scope == mediaauth.ScopeHLS {
		cap = auth.CapRecordingsRead
	}
	if !u.Can(cap) {
		httpError(w, http.StatusForbidden, "Missing capability: "+string(cap))
		return false
	}
	if !a.canAccessCamera(u, camID) {
		httpError(w, http.StatusNotFound, "Camera not found")
		return false
	}
	return true
}

// logMediaAuthFailure records a rejected media grant in the security log. It
// deliberately logs only the camera, scope and a reason: the grant signature
// and any legacy password must never reach a log line.
func (a *App) logMediaAuthFailure(r *http.Request, camID, scope, reason string) {
	a.secLog.event(secLogIP(a.proxyTrust.clientIP(r), r), "authentication_failure", "",
		"media:"+scope+":"+camID, reason)
}

// currentUser authenticates a Bearer access token or a user-linked service token.
// There is no HTTP Basic path: browsers, the Android clients and scripts all
// use Bearer. A service token resolves to its linked user, inheriting that
// user's role and camera ACL.
func (a *App) currentUser(r *http.Request) *auth.CurrentUser {
	raw := auth.BearerToken(r)
	if raw == "" {
		return nil
	}
	if strings.HasPrefix(raw, servicetoken.Prefix) {
		if a.serviceTokens == nil {
			return nil
		}
		st, err := a.serviceTokens.Verify(raw)
		if err != nil {
			a.logAuthFailure(r, "", "service_token_invalid")
			return nil
		}
		return &auth.CurrentUser{
			Username:           st.Username,
			Role:               st.Role,
			Service:            true,
			MustChangePassword: st.MustChangePassword,
		}
	}
	return auth.VerifyBearer(a.db, r)
}

// gateMetrics wraps a metrics handler so it is reachable without credentials
// only from a genuinely local client, and requires normal auth otherwise. A
// local Prometheus scrapes us directly over loopback; anything arriving through
// the reverse proxy is treated as remote and must authenticate.
func (a *App) gateMetrics(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLocalRequest(r) && a.requireCapability(w, r, auth.CapMetricsRead) == nil {
			return
		}
		h.ServeHTTP(w, r)
	})
}

// isLocalRequest reports whether the request came directly from a loopback
// peer with no reverse-proxy in front. It deliberately ignores
// X-Forwarded-For / X-Real-IP: those are client-supplied and trivially spoofed
// (a remote caller could send "X-Forwarded-For: 127.0.0.1"), so they must not
// influence an auth-bypass decision. The presence of either header means the
// request was forwarded — i.e. not a direct local scrape — so it is treated as
// remote regardless of the socket peer, even when the proxy runs on localhost.
func isLocalRequest(r *http.Request) bool {
	if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Real-IP") != "" {
		return false
	}
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		host = h
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// --- simple handlers -----------------------------------------------------

func (a *App) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "eneverre-api"})
}

type statusCamera struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Connected   bool   `json:"connected"`
	AudioOnly   bool   `json:"audio_only"`
	Recording   bool   `json:"recording"`
	MSEActive   bool   `json:"mse_active"`
	Privacy     bool   `json:"privacy"`
	ScheduleOff bool   `json:"schedule_off"`
	Enabled     bool   `json:"enabled"`
	// Stream and Health are omitted for a camera the engine doesn't supervise.
	Stream   *statusStream `json:"stream,omitempty"`
	Health   *statusHealth `json:"health,omitempty"`
	Warnings []string      `json:"warnings"`
}

// statusStream is the video the camera actually sends.
type statusStream struct {
	Codec      string `json:"codec"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	BitrateBPS int64  `json:"bitrate_bps"` // 0 until measured
}

// statusHealth summarizes the outages of the last 24h (or since Since).
type statusHealth struct {
	Since           time.Time  `json:"since"`
	Drops           int        `json:"drops"`
	DowntimeSeconds int64      `json:"downtime_seconds"`
	Down            bool       `json:"down"`
	LastDropAt      *time.Time `json:"last_drop_at,omitempty"`
	LastCause       string     `json:"last_cause,omitempty"`
}

// Camera warnings reported by /api/status.
const (
	warnUnstable    = "unstable"
	warnResolution  = "resolution_mismatch"
	warnHighBitrate = "high_bitrate"

	// unstableDrops is how many outages in the window make a camera unstable.
	unstableDrops = 10
)

// cameraWarnings lists what an operator should look into. configW/configH are
// the dimensions the camera is listed with.
func cameraWarnings(st media.CameraStatus, configW, configH int) []string {
	out := []string{}
	unstable := st.Health.Drops >= unstableDrops
	if unstable {
		out = append(out, warnUnstable)
	}
	s := st.Stream
	if s == nil || s.Width <= 0 || s.Height <= 0 {
		return out
	}
	// Small values are an aspect ratio (the default is 16x9), not a resolution.
	if configW >= 128 && configH >= 128 && (configW != s.Width || configH != s.Height) {
		out = append(out, warnResolution)
	}
	// A high bitrate is a legitimate choice, so it is only pointed out as a
	// likely cause when the camera is dropping: above 2.5 bit/s per pixel
	// (about 5 Mbit/s at 1080p), and never below 2 Mbit/s.
	if unstable && s.Bitrate > max(int64(s.Width)*int64(s.Height)*5/2, 2_000_000) {
		out = append(out, warnHighBitrate)
	}
	return out
}

// cameraSettings is the per-camera live-settings snapshot served by
// GET /api/camera/{id}/settings: read-only camera state (day/night,
// illuminators, motion, audio) plus the fetch time, so a stale entry is
// visibly stale. Backend-agnostic shape — today the only backend populating
// it is thingino's slow heartbeat.
type cameraSettings struct {
	DaynightMode    string `json:"daynight_mode"`
	DaynightEnabled bool   `json:"daynight_enabled"`
	Brightness      int    `json:"daynight_brightness"`
	MotionEnabled   bool   `json:"motion_enabled"`
	MicEnabled      bool   `json:"mic_enabled"`
	SpkEnabled      bool   `json:"spk_enabled"`
	RecCh0          bool   `json:"rec_ch0"`
	RecCh1          bool   `json:"rec_ch1"`
	IRCut           bool   `json:"ircut"`
	IR850           bool   `json:"ir850"`
	IR940           bool   `json:"ir940"`
	White           bool   `json:"white"`
	UpdatedAt       int64  `json:"updated_at"` // unix seconds
}

// settingsSnapshot builds the public cameraSettings view from a cached
// heartbeat.
func settingsSnapshot(hi heartbeatInfo) *cameraSettings {
	hb := hi.HB
	return &cameraSettings{
		DaynightMode:    hb.DaynightMode,
		DaynightEnabled: bool(hb.DaynightEnabled),
		Brightness:      int(hb.DaynightBrightness),
		MotionEnabled:   bool(hb.MotionEnabled),
		MicEnabled:      bool(hb.MicEnabled),
		SpkEnabled:      bool(hb.SpkEnabled),
		RecCh0:          bool(hb.RecCh0),
		RecCh1:          bool(hb.RecCh1),
		IRCut:           bool(hb.IRCutState),
		IR850:           bool(hb.IR850State),
		IR940:           bool(hb.IR940State),
		White:           bool(hb.WhiteState),
		UpdatedAt:       hi.At.Unix(),
	}
}

type statusStorage struct {
	RecordDir  string `json:"record_dir"`
	TotalBytes uint64 `json:"total_bytes"`
	FreeBytes  uint64 `json:"free_bytes"`
	UsedBytes  uint64 `json:"used_bytes"`
	// Low-space alert from the engine's disk monitor. MinFreeBytes is 0
	// when the monitor is disabled (recording off or [media] min_free_bytes=0),
	// in which case Low stays false and LowSince is omitted.
	MinFreeBytes uint64     `json:"min_free_bytes"`
	Low          bool       `json:"low_space"`
	LowSince     *time.Time `json:"low_space_since,omitempty"`
}

// handleStatus serves an admin-only operational snapshot: per-camera
// connectivity/recording/privacy, aggregate counts, and (when recording)
// storage headroom. It answers the NVR operator's "is everything up and is
// there disk left?" without needing the Prometheus endpoint. Admin-gated
// because it exposes each camera's live state by id.
func (a *App) handleStatus(w http.ResponseWriter, r *http.Request) {
	u := a.requireCapability(w, r, auth.CapStatusRead)
	if u == nil {
		return
	}

	cams := a.filterCameras(u, a.listCameras())
	nameByID := make(map[string]string, len(cams))
	for _, c := range cams {
		nameByID[c.ID] = c.Name
	}

	var engineStatuses []media.CameraStatus
	recordingEnabled := false
	recordDir := ""
	if a.engine != nil {
		engineStatuses = a.engine.Status()
		_, _, recordingEnabled = a.engine.GlobalToggles()
		recordDir = a.engine.RecordDir()
	}
	byID := make(map[string]media.CameraStatus, len(engineStatuses))
	for _, s := range engineStatuses {
		byID[s.ID] = s
	}

	a.privacyMu.RLock()
	out := make([]statusCamera, 0, len(cams))
	var connected, recording, privacyOn, disabled int
	for _, c := range cams {
		sc := statusCamera{ID: c.ID, Name: c.Name, Privacy: a.privacy[c.ID], ScheduleOff: a.schedOff[c.ID], Enabled: c.Enabled, Warnings: []string{}}
		if st, ok := byID[c.ID]; ok {
			sc.Connected = st.Connected
			sc.AudioOnly = st.AudioOnly
			sc.Recording = st.Recording
			sc.MSEActive = st.MSEActive
			sc.Warnings = cameraWarnings(st, c.Width, c.Height)
			if s := st.Stream; s != nil {
				sc.Stream = &statusStream{Codec: s.Codec, Width: s.Width, Height: s.Height, BitrateBPS: s.Bitrate}
			}
			h := st.Health
			sc.Health = &statusHealth{
				Since: h.Since, Drops: h.Drops, DowntimeSeconds: int64(h.Downtime.Seconds()),
				Down: h.Down, LastCause: h.LastCause,
			}
			if !h.LastDrop.IsZero() {
				sc.Health.LastDropAt = &h.LastDrop
			}
		}
		if sc.Connected {
			connected++
		}
		if sc.Recording {
			recording++
		}
		if sc.Privacy {
			privacyOn++
		}
		if !sc.Enabled {
			disabled++
		}
		out = append(out, sc)
	}
	a.privacyMu.RUnlock()

	resp := map[string]any{
		"service":           "eneverre-api",
		"version":           a.version,
		"uptime_seconds":    int64(time.Since(a.startedAt).Seconds()),
		"recording_enabled": recordingEnabled,
		"cameras":           out,
		"totals": map[string]int{
			"cameras":   len(out),
			"connected": connected,
			"recording": recording,
			"privacy":   privacyOn,
			"disabled":  disabled,
		},
	}

	// Disk headroom for the recording volume (best-effort: a statfs failure just
	// omits the block rather than failing the whole status). The low-space
	// alert is sourced from the engine's disk monitor when recording is on —
	// the same watcher that force-purges the oldest segments when the volume
	// crosses below [media] min_free_bytes.
	if recordDir != "" {
		if total, free, err := diskUsage(recordDir); err == nil {
			st := statusStorage{
				RecordDir:  recordDir,
				TotalBytes: total,
				FreeBytes:  free,
				UsedBytes:  total - free,
			}
			if a.engine != nil {
				ds := a.engine.LowDiskState()
				if ds.Enabled {
					st.MinFreeBytes = ds.MinFree
					st.Low = ds.Low
					if ds.Low && !ds.LowSince.IsZero() {
						t := ds.LowSince
						st.LowSince = &t
					}
				}
			}
			resp["storage"] = st
		} else {
			slog.Debug("status: disk usage unavailable", "dir", recordDir, "err", err)
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

func (a *App) handleCameras(w http.ResponseWriter, r *http.Request) {
	u := a.requireCapability(w, r, auth.CapCamerasRead)
	if u == nil {
		return
	}
	// Project each camera through publicCamera — the single source of truth for
	// the public view (engine stream URLs rebuilt from the current rotating
	// credentials, live privacy applied, talk codecs attached). Keeping the
	// per-camera POST/PUT responses and this list on the same projection means
	// they can't drift.
	cams := a.filterCameras(u, a.listCameras())
	out := make([]camera.Camera, len(cams))
	for i, c := range cams {
		out[i] = a.publicCamera(c, r.Host)
	}
	writeJSON(w, http.StatusOK, out)
}

// ptzGate enforces user auth plus the PTZ capability (the camera advertises PTZ
// and carries thingino credentials), returning the camera or nil after writing
// the error. Single source of truth for the preamble the PTZ proxy handlers
// share, so they can't drift apart (mirrors playbackGate).
func (a *App) ptzGate(w http.ResponseWriter, r *http.Request) *camera.Camera {
	u := a.requireCapability(w, r, auth.CapPTZ)
	if u == nil {
		return nil
	}
	camID := r.PathValue("cam_id")
	if !a.requireCameraAccess(w, u, camID) {
		return nil
	}
	cam, ok := a.getCamera(camID)
	if !ok || !cam.Capabilities.PTZ || cam.ThinginoURL == "" || cam.ThinginoAPIKey == "" {
		httpError(w, http.StatusNotFound, "PTZ not available")
		return nil
	}
	if !cam.Enabled {
		httpError(w, http.StatusConflict, "camera is disabled")
		return nil
	}
	return &cam
}

// proxyPTZMove gates the request, runs a firmware move, and answers with the
// position only when the camera echoed one for free — never the vendor's raw
// JSON, which carries firmware-native fields (xpos/ypos in steps, speed,
// invert, code/result) that don't belong on the public API. The position is
// not cached: a move whose response omits it answers {} rather than making a
// second camera call.
func (a *App) proxyPTZMove(w http.ResponseWriter, r *http.Request, call func(cam camera.Camera) ([]byte, error)) {
	cam := a.ptzGate(w, r)
	if cam == nil {
		return
	}
	body, err := call(*cam)
	if err != nil {
		thinginoError(w, err)
		return
	}
	writePTZPositionFromBody(w, *cam, body)
}

// handlePTZMove issues a relative move given pan/tilt in degrees — the
// public contract — converted to firmware steps via the camera's
// calibration and clamped to the full range, so a runaway request can't
// command an unbounded rotation.
func (a *App) handlePTZMove(w http.ResponseWriter, r *http.Request) {
	pan := queryFloat(r, "pan", 0)
	tilt := queryFloat(r, "tilt", 0)
	a.proxyPTZMove(w, r, func(cam camera.Camera) ([]byte, error) {
		x, y := cam.PTZDeltaToSteps(pan, tilt)
		return thingino.Move(cam.ThinginoURL, cam.ThinginoAPIKey, x, y)
	})
}

// writePTZPosition converts a motor position already in firmware steps to the
// public {"pan","tilt"} degrees shape.
func writePTZPosition(w http.ResponseWriter, cam camera.Camera, x, y float64) {
	pan, tilt := cam.PTZStepsToDegrees(x, y)
	writeJSON(w, http.StatusOK, map[string]float64{"pan": pan, "tilt": tilt})
}

// writePTZPositionFromBody parses a json-motor.cgi response and writes the
// position when the camera echoed one. It writes {} otherwise: the move itself
// succeeded, so a missing echo is missing data, not an error, and Eneverre
// deliberately does not pay for a second d=j query on the move path.
func writePTZPositionFromBody(w http.ResponseWriter, cam camera.Camera, body []byte) {
	x, y, ok := thingino.ParseMotorPos(body)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]float64{})
		return
	}
	writePTZPosition(w, cam, x, y)
}

// handlePTZSaveHome stores the camera's current motor position as the
// configured home position. The camera read and the camera-config write both
// happen server-side — the client no longer needs to fetch a position and PUT
// the whole camera config just to save a preset.
func (a *App) handlePTZSaveHome(w http.ResponseWriter, r *http.Request) {
	a.savePTZPosition(w, r, false)
}

// handlePTZSavePrivacy is handlePTZSaveHome for the configured privacy
// position (where the camera parks itself when privacy is enabled).
func (a *App) handlePTZSavePrivacy(w http.ResponseWriter, r *http.Request) {
	a.savePTZPosition(w, r, true)
}

// savePTZPosition reads the current motor position, converts it to degrees
// with the camera's calibration, rounds to one decimal (the same precision the
// wizard and the Android app used), and persists it as home_x/home_y or
// privacy_x/privacy_y. It is admin-only and serialized with camera mutations,
// since it rewrites both the DB row and the in-memory camera entry.
func (a *App) savePTZPosition(w http.ResponseWriter, r *http.Request, privacy bool) {
	if a.requireAdmin(w, r) == nil {
		return
	}
	id := r.PathValue("cam_id")
	a.camMutateMu.Lock()
	defer a.camMutateMu.Unlock()

	cam, ok := a.getCamera(id)
	if !ok || !cam.Capabilities.PTZ || cam.ThinginoURL == "" || cam.ThinginoAPIKey == "" {
		httpError(w, http.StatusNotFound, "PTZ not available")
		return
	}
	if !cam.Enabled {
		httpError(w, http.StatusConflict, "camera is disabled")
		return
	}

	x, y, err := thingino.Position(cam.ThinginoURL, cam.ThinginoAPIKey)
	if err != nil {
		thinginoError(w, err)
		return
	}
	pan, tilt := cam.PTZStepsToDegrees(x, y)
	pan = roundTenth(pan)
	tilt = roundTenth(tilt)

	spec, ok, err := a.camStore.GetSpec(id)
	if err != nil {
		slog.Error("save ptz position: read camera failed", "id", id, "err", err)
		httpError(w, http.StatusInternalServerError, "could not read camera")
		return
	}
	if !ok {
		httpError(w, http.StatusNotFound, "camera not found")
		return
	}
	if privacy {
		spec.PrivacyX, spec.PrivacyY = pan, tilt
	} else {
		spec.HomeX, spec.HomeY = pan, tilt
	}
	if err := a.camStore.Update(spec); err != nil {
		slog.Error("save ptz position: update camera failed", "id", id, "err", err)
		httpError(w, http.StatusInternalServerError, "could not update camera")
		return
	}
	a.updateCamera(spec.Camera())
	slog.Info("ptz position saved", "camera", id, "privacy", privacy, "pan", pan, "tilt", tilt)

	if privacy {
		writeJSON(w, http.StatusOK, map[string]float64{"privacy_x": pan, "privacy_y": tilt})
		return
	}
	writeJSON(w, http.StatusOK, map[string]float64{"home_x": pan, "home_y": tilt})
}

// moveAbsDegrees issues an absolute move to (pan, tilt) in degrees —
// converted to firmware x/y at call time using the camera's calibration, so
// a misconfigured or stale-calibration camera never receives an unmapped
// absolute move. It returns the firmware's raw response so the home handler
// can report the position when the camera echoed one; the privacy moves
// ignore it. The single copy of the convert + MoveAbs recipe, shared by the
// home handler and the privacy enable/disable moves.
func (a *App) moveAbsDegrees(cam camera.Camera, pan, tilt float64) ([]byte, error) {
	x, y := cam.PTZDegreesToSteps(pan, tilt)
	return thingino.MoveAbs(cam.ThinginoURL, cam.ThinginoAPIKey, x, y)
}

// handlePTZHome moves the camera to its configured home position
// (home_x/home_y, in degrees) and answers with the position when the camera
// echoed one, same public shape as /ptz/move — not moveAbsDegrees's raw
// vendor body.
func (a *App) handlePTZHome(w http.ResponseWriter, r *http.Request) {
	cam := a.ptzGate(w, r)
	if cam == nil {
		return
	}
	if cam.HomeX < 0 || cam.HomeY < 0 {
		httpError(w, http.StatusConflict, "Home position not configured for this camera")
		return
	}
	body, err := a.moveAbsDegrees(*cam, cam.HomeX, cam.HomeY)
	if err != nil {
		thinginoError(w, err)
		return
	}
	writePTZPositionFromBody(w, *cam, body)
}

// handlePTZRecalibrate runs the motor recalibration routine, which parks the
// gimbal at a settled reference position (typically home) once it finishes —
// but does not echo that position on d=r itself, so it's read back with a
// separate d=j query and reported in the same public pan/tilt shape as
// /ptz/move. A failed read-back doesn't fail the request (the recalibration
// itself already succeeded); it just responds with {}.
func (a *App) handlePTZRecalibrate(w http.ResponseWriter, r *http.Request) {
	cam := a.ptzGate(w, r)
	if cam == nil {
		return
	}
	if _, err := thingino.Recalibrate(cam.ThinginoURL, cam.ThinginoAPIKey); err != nil {
		thinginoError(w, err)
		return
	}
	x, y, err := thingino.Position(cam.ThinginoURL, cam.ThinginoAPIKey)
	if err != nil {
		slog.Debug("ptz position read-back after recalibrate failed", "camera", cam.ID, "err", err)
		writeJSON(w, http.StatusOK, map[string]float64{})
		return
	}
	writePTZPosition(w, *cam, x, y)
}

// setManualPrivacyLocked records an operator-driven privacy state and bumps the
// camera's privacy generation so an in-flight heartbeat drops its older
// reading. Caller holds privacyMu (write).
func (a *App) setManualPrivacyLocked(id string, on bool) {
	if a.privacy == nil {
		a.privacy = make(map[string]bool)
	}
	if a.privacyManual == nil {
		a.privacyManual = make(map[string]bool)
	}
	a.privacy[id] = on
	if on {
		a.privacyManual[id] = true
	} else {
		delete(a.privacyManual, id)
	}
	if a.privacyGen == nil {
		a.privacyGen = make(map[string]uint64)
	}
	a.privacyGen[id]++
}

// privacyOp returns (creating if needed) the per-camera privacy-toggle mutex.
func (a *App) privacyOp(camID string) *sync.Mutex {
	a.privacyOpsMu.Lock()
	defer a.privacyOpsMu.Unlock()
	if a.privacyOps == nil { // tests build App without New
		a.privacyOps = make(map[string]*sync.Mutex)
	}
	mu := a.privacyOps[camID]
	if mu == nil {
		mu = &sync.Mutex{}
		a.privacyOps[camID] = mu
	}
	return mu
}

// handlePrivacy toggles a camera's privacy. Privacy stops recording and
// transmission (live MSE + RTSP relay) for any camera by pausing the media
// engine's pipeline for it; on thingino cameras it additionally drives the
// firmware lens blackout (prudynt) and moves a PTZ camera to/from its configured
// privacy position. Available for every camera whose `privacy` capability is on
// (INI `privacy != false`).
func (a *App) handlePrivacy(w http.ResponseWriter, r *http.Request) {
	u := a.requireCapability(w, r, auth.CapPrivacy)
	if u == nil {
		return
	}
	camID := r.PathValue("cam_id")
	if !a.requireCameraAccess(w, u, camID) {
		return
	}
	cam, ok := a.getCamera(camID)
	if !ok || !cam.Capabilities.Privacy {
		httpError(w, http.StatusNotFound, "Privacy not available")
		return
	}
	if !cam.Enabled {
		httpError(w, http.StatusConflict, "camera is disabled")
		return
	}
	enable, err := strconv.ParseBool(r.URL.Query().Get("enable"))
	if err != nil {
		httpError(w, http.StatusUnprocessableEntity, "Missing or invalid 'enable' query param")
		return
	}

	// One toggle at a time per camera; see the privacyOps field comment.
	mu := a.privacyOp(cam.ID)
	mu.Lock()
	defer mu.Unlock()

	// Firmware privacy (lens blackout + PTZ privacy position) is only possible
	// on thingino cameras. Non-thingino cameras rely solely on the engine pause
	// below to stop recording and transmission.
	hasThingino := cam.ThinginoURL != "" && cam.ThinginoAPIKey != ""
	var body []byte
	var firmwareErr error
	if hasThingino {
		if enable {
			// Point the camera at its configured privacy position first (both
			// coords default to -1 when unset). The blackout is attempted even
			// if the move fails: the lens is the part that must close.
			if cam.PrivacyX >= 0 && cam.PrivacyY >= 0 {
				if _, moveErr := a.moveAbsDegrees(cam, cam.PrivacyX, cam.PrivacyY); moveErr != nil {
					firmwareErr = moveErr
				}
			}
			body, err = thingino.SetPrivacy(cam.ThinginoURL, cam.ThinginoAPIKey, true)
			if err != nil && firmwareErr == nil {
				firmwareErr = err
			}
		} else {
			body, err = thingino.SetPrivacy(cam.ThinginoURL, cam.ThinginoAPIKey, false)
			if err != nil {
				// Fail closed: without confirmation that the lens is open,
				// keep the camera paused (manual privacy stays on).
				thinginoError(w, err)
				return
			}
			// When disabling privacy, return the camera to its home position.
			if cam.HomeX >= 0 && cam.HomeY >= 0 {
				if _, moveErr := a.moveAbsDegrees(cam, cam.HomeX, cam.HomeY); moveErr != nil {
					// The lens is already open but the move failed. Re-assert
					// the blackout so the API's "privacy on" state and the
					// physical camera agree, then report the failure.
					if _, rerr := thingino.SetPrivacy(cam.ThinginoURL, cam.ThinginoAPIKey, true); rerr != nil {
						slog.Warn("privacy: could not restore the lens blackout after a failed home move",
							"camera", cam.ID, "err", rerr)
					}
					thinginoError(w, moveErr)
					return
				}
			}
		}
	}

	// Privacy stops transmission, so an open talk session must not keep sending
	// audio to the camera speaker after the operator pressed the button.
	if enable {
		a.CloseTalk(cam.ID)
	}
	// Apply the LOCAL state even when the firmware call failed while enabling:
	// the NVR must stop recording/transmitting regardless of the camera's
	// control channel. The manual intent is persisted so a restart stays
	// parked. Disabling only reaches this point after the firmware confirmed
	// the lens is open.
	a.privacyMu.Lock()
	a.setManualPrivacyLocked(cam.ID, enable)
	off := a.schedOff[cam.ID]
	a.privacyMu.Unlock()
	if a.engine != nil {
		a.engine.SetPrivacy(cam.ID, enable || off)
	}
	if a.camStore != nil {
		if err := a.camStore.SetPrivacyState(cam.ID, enable); err != nil {
			slog.Error("privacy state persist failed", "camera", cam.ID, "privacy", enable, "err", err)
		}
	}

	if enable && firmwareErr != nil {
		// Local privacy is applied, but the camera-side blackout/move failed.
		// Report the partial failure instead of pretending it fully worked.
		thinginoError(w, firmwareErr)
		return
	}
	if body != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"privacy": enable})
}

// maxSnapshotBytes caps a proxied camera snapshot so a misbehaving endpoint
// can't stream an unbounded body into memory. A still JPEG is far smaller.
const maxSnapshotBytes = 8 << 20 // 8 MiB

// snapshotClient fetches camera snapshot URLs with a bounded timeout so a slow
// or hung camera can't tie up the handler goroutine. Redirects are not
// followed: a configured snapshot URL may carry camera credentials, and a
// redirecting camera (or anything answering on its address) must not turn the
// proxy into an SSRF hop or collect the credentials.
var snapshotClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// cameraPaused reports whether the camera is manually in privacy or outside
// its schedule (the same effective pause the engine applies).
func (a *App) cameraPaused(id string) bool {
	a.privacyMu.RLock()
	defer a.privacyMu.RUnlock()
	return a.privacy[id] || a.schedOff[id]
}

func (a *App) handleThumbnail(w http.ResponseWriter, r *http.Request) {
	if !a.requireMediaAccess(w, r, r.PathValue("cam_id"), mediaauth.ScopeThumb) {
		return
	}
	cam, ok := a.getCamera(r.PathValue("cam_id"))
	if !ok {
		httpError(w, http.StatusNotFound, "Camera not found")
		return
	}
	if !cam.Enabled {
		httpError(w, http.StatusConflict, "camera is disabled")
		return
	}
	// A still is live transmission: do not let a stale grant or an already-open
	// session paint a camera that the operator paused. (For a non-Thingino
	// camera the configured snapshot_url is fetched directly from the camera,
	// so nothing else in the pipeline would stop it.)
	if a.cameraPaused(cam.ID) {
		httpError(w, http.StatusConflict, "camera is paused")
		return
	}
	content, ct, err := a.cameraSnapshot(r.Context(), cam)
	if err != nil {
		if errors.Is(err, errNoSnapshot) {
			// Camera exists but offers no snapshot (no Thingino key, no
			// snapshot_url).
			httpError(w, http.StatusNotFound, "Camera not found")
			return
		}
		if cam.ThinginoURL != "" && cam.ThinginoAPIKey != "" {
			thinginoError(w, err)
			return
		}
		slog.Warn("camera snapshot fetch failed", "camera", cam.ID, "err", err)
		httpError(w, http.StatusBadGateway, "Snapshot unavailable")
		return
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(content)
}

// errNoSnapshot means the camera has no still-JPEG endpoint to proxy.
var errNoSnapshot = errors.New("camera has no snapshot endpoint")

// cameraSnapshot fetches one camera's current still. Thingino cameras use
// their firmware API; any other camera with a snapshot_url is proxied
// verbatim. No decode/transcode — the camera already produced the image.
// Callers decide how to map a failure to an HTTP status; the thumbnail
// endpoint uses this path.
func (a *App) cameraSnapshot(ctx context.Context, cam camera.Camera) ([]byte, string, error) {
	switch {
	case cam.ThinginoURL != "" && cam.ThinginoAPIKey != "":
		content, err := thingino.Thumb(cam.ThinginoURL, cam.ThinginoAPIKey)
		if err != nil {
			return nil, "", err
		}
		return content, "image/jpeg", nil
	case cam.SnapshotURL != "":
		return fetchSnapshot(ctx, cam.SnapshotURL)
	default:
		return nil, "", errNoSnapshot
	}
}

// fetchSnapshot GETs a camera's own snapshot URL and returns the body and an
// image content-type. Bounded by snapshotClient's timeout and maxSnapshotBytes.
// The URL is admin-configured (same trust as the RTSP source / Thingino URL).
func fetchSnapshot(ctx context.Context, url string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", redactURLError(err)
	}
	resp, err := snapshotClient.Do(req)
	if err != nil {
		return nil, "", redactURLError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("upstream status %d", resp.StatusCode)
	}
	// Read one byte past the limit so an oversized body is an explicit error
	// instead of a silently truncated JPEG with a 200.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSnapshotBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(body) > maxSnapshotBytes {
		return nil, "", fmt.Errorf("snapshot exceeds %d bytes", maxSnapshotBytes)
	}
	// Only raster image types are proxied. A camera (or a compromised one)
	// answering image/svg+xml would otherwise serve active content with the
	// NVR's origin if the URL is opened directly; browsers do not execute
	// scripts in an <img>, but a top-level navigation would.
	ct := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	switch ct {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
	case "":
		ct = "image/jpeg"
	default:
		if strings.HasPrefix(ct, "image/") {
			return nil, "", fmt.Errorf("unsupported image content type %q", ct)
		}
		ct = "image/jpeg"
	}
	return body, ct, nil
}

// redactURLError strips the query (and userinfo) from a *url.Error before it
// reaches a log line: camera snapshot URLs may carry credentials, and
// net/http embeds the full URL in its error messages.
func redactURLError(err error) error {
	var ue *neturl.Error
	if errors.As(err, &ue) {
		sanitized := *ue
		sanitized.URL = redactURL(ue.URL)
		return &sanitized
	}
	return err
}

// redactURL returns raw without userinfo, query or fragment.
func redactURL(raw string) string {
	u, err := neturl.Parse(raw)
	if err != nil || (u.Scheme == "" && u.Host == "") {
		return "camera endpoint"
	}
	u.RawQuery = ""
	u.User = nil
	u.Fragment = ""
	return u.String()
}
