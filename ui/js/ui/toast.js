// Compatibility wrapper for the many call sites: the toasts themselves are
// rendered by Toaster.svelte from the reactive store.
import { addToast } from "./toast.svelte.js";

export function toast(message, opts = {}) {
  return addToast(message, opts);
}
