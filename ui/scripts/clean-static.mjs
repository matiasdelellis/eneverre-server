// Removes the previous build from go/static before Vite writes a new one.
// go/static/.gitkeep is tracked and must survive: //go:embed all:static needs
// at least one file at compile time, even when the UI has not been built.
import { mkdir, readdir, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const dir = fileURLToPath(new URL("../../go/static/", import.meta.url));
await mkdir(dir, { recursive: true });

for (const entry of await readdir(dir)) {
  if (entry === ".gitkeep") continue;
  await rm(join(dir, entry), { recursive: true, force: true });
}

await writeFile(join(dir, ".gitkeep"), "");
