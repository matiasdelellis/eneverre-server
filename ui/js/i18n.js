// Compatibility entry point for the vanilla modules. The implementation lives
// in i18n.svelte.js so `lang` is a Svelte rune; re-exporting keeps every
// existing `../i18n.js` import working while allowing components to react to
// language changes.
export * from "./i18n.svelte.js";
