// Static UI integrity checks (no browser required):
//   1. en/es translation catalogs have identical key sets
//   2. literal t("...")/data-i18n keys exist in both catalogs
//   3. icon("...") and data-icon="..." names exist in the icon table
import { readFileSync, readdirSync, statSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const root = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const en = (await import(pathToFileURL(join(root, "js/i18n/en.js")).href)).default;
const es = (await import(pathToFileURL(join(root, "js/i18n/es.js")).href)).default;
const errors = [];

// 1. Catalog parity.
const enKeys = new Set(Object.keys(en));
const esKeys = new Set(Object.keys(es));
for (const k of enKeys) if (!esKeys.has(k)) errors.push(`i18n: "${k}" missing from es`);
for (const k of esKeys) if (!enKeys.has(k)) errors.push(`i18n: "${k}" missing from en`);

// 2. Collect source files (exclude generated/build dirs).
const exts = new Set([".js", ".mjs", ".svelte", ".html"]);
function walk(dir, out = []) {
  for (const name of readdirSync(dir)) {
    if (name === "node_modules" || name === "static" || name === "scripts" || name === "public") continue;
    const p = join(dir, name);
    if (statSync(p).isDirectory()) walk(p, out);
    else if (exts.has(name.slice(name.lastIndexOf(".")))) out.push(p);
  }
  return out;
}
const sourceFiles = walk(root).filter((p) =>
  !["js/i18n/en.js", "js/i18n/es.js", "js/i18n.svelte.js"].some((skip) => p === join(root, skip)),
);
const sources = new Map(sourceFiles.map((p) => [p, readFileSync(p, "utf8")]));

// Literal t("key") calls (template/dynamic keys are skipped).
const usedKeys = new Map(); // key -> first file
for (const [file, text] of sources) {
  for (const m of text.matchAll(/\bt\(\s*(["'])([^"'\n]+)\1/g)) {
    const key = m[2];
    // Skip dynamically concatenated keys (t("day." + k), t("settings.mode_" + m)).
    if (key.endsWith(".") || key.endsWith("_")) continue;
    if (!usedKeys.has(key)) usedKeys.set(key, relative(root, file));
  }
  if (file.endsWith(".html")) {
    for (const m of text.matchAll(/data-i18n(?:-html|-placeholder|-title|-aria-label)?="([^"]+)"/g)) {
      if (!usedKeys.has(m[1])) usedKeys.set(m[1], relative(root, file));
    }
  }
}
for (const [key, file] of usedKeys) {
  if (!enKeys.has(key)) errors.push(`i18n: key "${key}" used in ${file} is missing from en.js`);
  if (!esKeys.has(key)) errors.push(`i18n: key "${key}" used in ${file} is missing from es.js`);
}

// 3. Icon table.
const iconsText = readFileSync(join(root, "js/ui/icons.js"), "utf8");
const iconTable = iconsText.slice(iconsText.indexOf("const PATHS = {"), iconsText.indexOf("};", iconsText.indexOf("const PATHS = {")));
const icons = new Set();
for (const m of iconTable.matchAll(/^\s*(?:"([^"]+)"|([A-Za-z][\w-]*))\s*:/gm)) {
  icons.add(m[1] || m[2]);
}
for (const [file, text] of sources) {
  for (const m of text.matchAll(/\bicon\(\s*([^)]*)\)/g)) {
    // Drop comparison operands (`theme === "light" ? ...`) so only the
    // icon-name branches (`? "moon" : "sun"`) remain.
    const expr = m[1].replace(/(?:[!=]==?)\s*["'][\w-]+["']/g, "");
    for (const s of expr.matchAll(/["']([\w-]+)["']/g)) {
      if (!icons.has(s[1])) errors.push(`icon: "${s[1]}" used in ${relative(root, file)} is missing from icons.js`);
    }
  }
  if (file.endsWith(".html") || file.endsWith(".svelte")) {
    for (const m of text.matchAll(/data-icon="([\w-]+)"/g)) {
      if (!icons.has(m[1])) errors.push(`icon: "${m[1]}" used in ${relative(root, file)} is missing from icons.js`);
    }
  }
}

if (errors.length) {
  console.error(`UI checks failed (${errors.length}):`);
  for (const e of [...new Set(errors)]) console.error(`  - ${e}`);
  process.exit(1);
}
console.log(`UI checks passed: ${enKeys.size} i18n keys, ${icons.size} icons, ${usedKeys.size} literal keys referenced.`);
