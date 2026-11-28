// Detects whether the browser is on an Android device and, if so, fetches the
// latest build for the matching track from the API. When the server has a
// build available, UpgradePrompt.svelte shows a small dismissible banner at
// the bottom of the viewport that links to the APK.
//
// The two endpoints (GET /api/app/{tv,phone}/update) are anonymous; the banner
// is shown regardless of whether the user is logged in. The feature is silent:
// any non-200 is treated as "no banner".

import { sessionGet } from "../util/storage.js";
import { upgradeState, DISMISS_KEY } from "./upgrade-prompt.svelte.js";

const TV_SIGNAL = /(?:Android\s*TV|;\s*TV\s|AFT(?:M|ST|B|MR)|Fire\s*TV|GoogleTV|Chromecast|SmartTV|BRAVIA|ADT-?\d|;\s*CrKey\b)/i;
const ANDROID = /Android/i;

export function detectAndroidKind(ua = (typeof navigator !== "undefined" && navigator.userAgent) || "") {
  if (!ANDROID.test(ua)) return null;
  if (TV_SIGNAL.test(ua)) return "tv";
  return "phone";
}

async function fetchManifest(kind) {
  try {
    const r = await fetch(`/api/app/${kind}/update`, {
      cache: "no-store",
      headers: { Accept: "application/json" },
    });
    if (r.status !== 200) return null;
    const m = await r.json();
    if (!m || !m.versionName || typeof m.versionCode !== "number" || !Array.isArray(m.builds) || !m.builds.length) {
      return null;
    }
    return m;
  } catch {
    return null;
  }
}

function pickBuild(builds) {
  return builds.find((b) => b.variant === "universal") || builds[0];
}

// Accepts an http(s) URL or a site-relative path; anything else (javascript:,
// data:, …) returns null so the caller skips the download link entirely.
function safeBuildUrl(raw) {
  if (!raw || typeof raw !== "string") return null;
  try {
    const u = new URL(raw, location.origin);
    if (u.protocol !== "http:" && u.protocol !== "https:") return null;
    return u.href;
  } catch {
    return null;
  }
}

export async function initUpgradePrompt() {
  const kind = detectAndroidKind();
  if (!kind) return;
  const manifest = await fetchManifest(kind);
  if (!manifest) return;
  // Per-session dismiss keyed by versionCode; a new release re-prompts.
  if (sessionGet(DISMISS_KEY) === String(manifest.versionCode)) return;
  const build = pickBuild(manifest.builds);
  const buildUrl = safeBuildUrl(build && build.url);
  if (!buildUrl) return;
  upgradeState.kind = kind;
  upgradeState.versionName = manifest.versionName;
  upgradeState.versionCode = manifest.versionCode;
  upgradeState.buildUrl = buildUrl;
  upgradeState.filename = build.filename || "";
  upgradeState.visible = true;
}
