// Shared state for the Svelte user menu. The vanilla modules keep calling the
// small bridge in user-menu.js; the component reads this rune state directly.
export const menuState = $state({
  user: null,
  open: false,
});

export function refreshUserMenu(user) {
  menuState.user = user || null;
}

export function closeUserMenu() {
  menuState.open = false;
}
