# Eneverre web UI

Source for the UI embedded in the Go binary. Vite builds this directory into
`../go/static/`, which is generated and gitignored; only
`../go/static/.gitkeep` is tracked so `//go:embed` always matches.

The login (`src/Login.svelte`) and forced-password screen
(`src/ForcePassword.svelte`) hosted by `src/AuthHost.svelte`, the password
field with reveal toggle (`src/PasswordInput.svelte`), the app-shell
skeleton (`src/Shell.svelte`), the
sidebar (`src/Sidebar.svelte`), the user menu (`src/UserMenu.svelte`), the
Live/Playback tabs (`src/ViewTabs.svelte`), the theme button
(`src/ThemeToggle.svelte`), the shared topbar controls
(`src/GlobalTopbarControls.svelte`), the server-status panel
(`src/StatusView.svelte`/`src/StatusBody.svelte`/`src/StatusDot.svelte`, with
the low-disk banner in `src/DiskAlert.svelte`), the Users/account
(`src/UsersView.svelte`) and Cameras (`src/CamerasView.svelte`) panels, the
device-authorization screen (`src/DeviceAuthView.svelte`), the full-screen
overlay host (`src/OverlayHost.svelte`), the schedules manager
(`src/SchedulesModal.svelte`), the camera create/edit wizard
(`src/CameraWizard.svelte`), the help overlay (`src/HelpOverlay.svelte`), the Android upgrade banner
(`src/UpgradePrompt.svelte`), the camera live-settings dialog
(`src/SettingsModal.svelte`), the PTZ dialog
(`src/PtzOverlay.svelte`/`src/PtzPanel.svelte`), the wall
(`src/WallView.svelte`/`src/WallTile.svelte`), the playback transport
(`src/PlaybackBar.svelte`), the toast host
(`src/Toaster.svelte`) and the promise dialog host (`src/DialogHost.svelte`)
are Svelte; the
behavior and the remaining views are still the vanilla ES-module app in
`app.js` plus `js/`. `src/main.js` mounts the components first, then boots the
vanilla app so the shell can call `showLogin()` and wire the hoisted IDs.

```bash
npm ci
npm run dev     # HMR on :5173, proxies /api (incl. talk WebSocket) to :8080
npm test        # static checks: i18n parity/keys + icon table references
npm run build   # production build into ../go/static (runs checks first)
```

`make ui` in the repository root runs `npm run build`; `make build` builds the
UI and then the Go binary. A bare `go build` embeds the "UI not built"
placeholder unless `make ui` has run at least once.
