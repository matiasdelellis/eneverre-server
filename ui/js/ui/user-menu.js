// Compatibility bridge for the vanilla modules. The menu UI itself is
// src/UserMenu.svelte; these exports keep app-shell, users, cameras, status and
// help working without knowing that.
export { closeUserMenu, refreshUserMenu } from "./user-menu.svelte.js";
