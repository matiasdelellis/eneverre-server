import { getState, setSidebarCollapsed } from "../state.js";
import { sidebarState } from "./sidebar.svelte.js";

export function isMobileViewport() {
  return window.matchMedia && window.matchMedia("(max-width: 900px)").matches;
}

// Sidebar chrome (collapsed icon rail / mobile drawer) lives in the reactive
// sidebarState and Shell.svelte renders the classes and scrim. The helpers keep
// the root CSS variable used by positioning (e.g. the PTZ FAB) in sync.
export function syncSidebarWidthVar() {
  const mobile = isMobileViewport();
  const collapsed = mobile ? false : sidebarState.collapsed;
  document.documentElement.style.setProperty(
    "--sidebar-w",
    mobile ? "0px" : (collapsed ? "52px" : "280px"),
  );
}

export function openSidebarDrawer() {
  if (isMobileViewport()) {
    // "collapsed" is the desktop icon-rail layout; on mobile the drawer is
    // the full list, so open the drawer instead.
    sidebarState.collapsed = false;
    sidebarState.drawerOpen = true;
  } else {
    sidebarState.drawerOpen = false;
    sidebarState.collapsed = true;
  }
  syncSidebarWidthVar();
}

export function closeSidebarDrawer() {
  sidebarState.drawerOpen = false;
  sidebarState.collapsed = false;
  syncSidebarWidthVar();
}

export function toggleSidebarCollapsed() {
  const next = !getState().sidebarCollapsed;
  setSidebarCollapsed(next); // persists to localStorage + emits state event
  sidebarState.drawerOpen = false;
  sidebarState.collapsed = next;
  syncSidebarWidthVar();
}

export function toggleSidebarDrawer(force) {
  if (force === true) { openSidebarDrawer(); return; }
  if (force === false) { closeSidebarDrawer(); return; }
  const open = isMobileViewport() ? sidebarState.drawerOpen : sidebarState.collapsed;
  if (open) closeSidebarDrawer();
  else openSidebarDrawer();
}
