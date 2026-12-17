import { loadJson, saveJson, LOCATION_ORDER_KEY } from "../util/storage.js";

// Shared state for the Svelte sidebar. The controller in sidebar.js owns the
// fetch/thumbnail/timer logic and mutates this store; Sidebar.svelte renders it
// reactively. Each camera is a view model: the API object plus the per-tile
// thumbnail/loading/privacy/disabled fields the renderer needs.
export const sidebarState = $state({
  loaded: false,
  loading: true,
  error: "",
  cams: [],
  order: loadLocationOrder(),
  activeFilter: { type: "none" },
  query: "",
  // Shell chrome state (owned by app-shell.js, rendered by Shell.svelte):
  // desktop icon-rail collapse + mobile slide-in drawer.
  collapsed: false,
  drawerOpen: false,
});

function loadLocationOrder() {
  const raw = loadJson(LOCATION_ORDER_KEY);
  return Array.isArray(raw) ? raw.filter((x) => typeof x === "string") : [];
}

// Persist the user's custom location ordering. Locations not present fall back
// to alphabetical, so new locations have a stable place at the end.
export function setLocationOrder(order) {
  sidebarState.order = Array.isArray(order) ? order.filter((x) => typeof x === "string") : [];
  saveJson(LOCATION_ORDER_KEY, sidebarState.order);
}

// Build the ordered location groups the component renders. Pure apart from
// reading the order passed in, so a change to cams/order recomputes cleanly.
export function groupCameras(cams, order) {
  const byLoc = new Map();
  for (const cam of cams) {
    // Unassigned cameras use "" as the stable group key/filter value; the
    // display label ("Other" / "Sin ubicación") is applied only for rendering.
    const loc = cam.location || "";
    if (!byLoc.has(loc)) byLoc.set(loc, []);
    byLoc.get(loc).push(cam);
  }
  for (const list of byLoc.values()) {
    list.sort((a, b) => (a.name || a.id).localeCompare(b.name || b.id, undefined, { sensitivity: "base" }));
  }
  const rank = new Map(order.map((name, i) => [name, i]));
  const keys = [...byLoc.keys()].sort((a, b) => {
    const ra = rank.has(a) ? rank.get(a) : Infinity;
    const rb = rank.has(b) ? rank.get(b) : Infinity;
    if (ra !== rb) return ra - rb;
    return a.localeCompare(b, undefined, { sensitivity: "base" });
  });
  return keys.map((loc) => ({ loc, cams: byLoc.get(loc) }));
}
