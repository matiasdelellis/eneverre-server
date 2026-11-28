// Shared state for the Svelte Users/account panel. users.js owns the API calls,
// dialogs and the two legacy form modals; UsersView.svelte renders this state.
export const usersState = $state({
  mode: "account", // "account" | "manage"
  me: null,
  users: null,
  sessions: { active: [], expired: [] },
  status: "",
  statusKind: "error",
  modal: null, // null | "new-user" | "password"
});
