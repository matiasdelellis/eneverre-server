// Lightweight i18n engine. No dependencies: a flat key -> string dictionary
// per language, a t() lookup, and an attribute-driven pass that fills static
// markup in index.html.
//
// The `lang` value is a Svelte rune so components re-render when the language
// changes. The vanilla modules import the same functions through i18n.js,
// which re-exports this file; reading t() outside a component still returns
// the current string, and applyI18n() keeps the static markup in sync.
//
// The dictionaries live one-per-language under ./i18n/ and are imported
// statically below, so everything is resolved at load and stays synchronous.
//
// Adding a language = create ./i18n/<code>.js (copy en.js, translate the
// values), import it here, and add it to `dict` + `LANG_NAMES`.
// Adding a string = add the key to EVERY ./i18n/*.js and reference it via
// t("key") in JS, or a data-i18n* attribute in the HTML (see applyI18n).
import { get, set, LANG_KEY } from "./util/storage.js";
import { emit } from "./state.js";
import en from "./i18n/en.js";
import es from "./i18n/es.js";

const dict = { en, es };

// Endonyms — each language named in itself, so the same in every UI language.
const LANG_NAMES = {
  en: "English",
  es: "Español",
};

const supported = Object.keys(dict);

export function langName(code) {
  return LANG_NAMES[code] || code;
}

function detect() {
  const saved = get(LANG_KEY);
  if (saved && supported.includes(saved)) return saved;
  const nav = (navigator.language || "en").slice(0, 2).toLowerCase();
  return supported.includes(nav) ? nav : "en";
}

let lang = $state(detect());

// Mirror the active catalog onto <html lang>. index.html can only ship a
// static default ("en"), so without this a browser that auto-detects Spanish
// (or a user whose choice is restored from localStorage) renders Spanish text
// declared as English — which is what screen readers announce with and what
// the browser's "translate this page?" prompt keys off. Applied once at boot
// and again on every setLang().
function applyDocumentLang() {
  document.documentElement.lang = lang;
}
applyDocumentLang();

export function getLang() {
  return lang;
}

export function getSupportedLangs() {
  return supported.slice();
}

// Switch language, persist it, and re-run the static pass so already-rendered
// vanilla markup updates in place. Svelte components that read t()/getLang()
// re-render from the `lang` state; emit("lang") lets the remaining dynamic
// vanilla views repaint now instead of waiting for their next render.
export function setLang(next) {
  if (!supported.includes(next) || next === lang) return;
  lang = next;
  set(LANG_KEY, next);
  applyDocumentLang();
  applyI18n();
  emit("lang", lang);
}

// Translate a key. Falls back to English, then to the key itself so a missing
// translation is visible rather than blank. `vars` fills {name}-style holes.
export function t(key, vars) {
  let s = (dict[lang] && dict[lang][key]) ?? dict.en[key] ?? key;
  if (vars) {
    for (const k in vars) s = s.replaceAll("{" + k + "}", vars[k]);
  }
  return s;
}

// Maps each data-i18n* attribute to how its value is applied. `data-i18n`
// replaces textContent, so use it only on elements whose whole content is
// text (wrap a label's text in a <span> when it also holds an <input>).
const ATTR_MAP = {
  "data-i18n": (el, v) => { el.textContent = v; },
  "data-i18n-html": (el, v) => { el.innerHTML = v; },
  "data-i18n-placeholder": (el, v) => { el.setAttribute("placeholder", v); },
  "data-i18n-title": (el, v) => { el.setAttribute("title", v); },
  "data-i18n-aria-label": (el, v) => { el.setAttribute("aria-label", v); },
};

// Fill every element carrying a data-i18n* attribute under `root`. Safe to
// re-run (idempotent) — called at boot and again on each language switch.
export function applyI18n(root = document) {
  for (const attr in ATTR_MAP) {
    root.querySelectorAll("[" + attr + "]").forEach((el) => {
      ATTR_MAP[attr](el, t(el.getAttribute(attr)));
    });
  }
}
