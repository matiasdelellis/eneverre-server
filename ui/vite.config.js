import { defineConfig } from "vite";
import { svelte } from "@sveltejs/vite-plugin-svelte";

// The Go server embeds go/static with //go:embed. Vite writes the production
// bundle there; only go/static/.gitkeep is tracked, so a fresh clone can still
// compile the Go side (it serves a "UI not built" placeholder until this runs).
export default defineConfig({
  plugins: [svelte()],
  build: {
    outDir: "../go/static",
    // The prebuild script removes stale files while preserving .gitkeep.
    // Letting Vite empty the directory would delete it and break go:embed.
    emptyOutDir: false,
    target: "chrome103",
    assetsInlineLimit: 0,
    sourcemap: false,
  },
  server: {
    // `npm run dev` serves the UI with HMR and proxies the API (including the
    // talk WebSocket and the MSE/HLS streams) to a locally running server.
    proxy: {
      "/api": {
        target: "http://127.0.0.1:8080",
        ws: true,
      },
    },
  },
});
