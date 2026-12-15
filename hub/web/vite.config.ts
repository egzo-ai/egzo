import { createHash } from "node:crypto";
import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { defineConfig, type Plugin } from "vite";
import { svelte } from "@sveltejs/vite-plugin-svelte";

// The hub embeds the build output (hub/internal/web/dist). In development, `npm run dev` serves the app and sends the API, the
// terminal websocket and the login to a hub on :8080.
const hub = process.env.EGZO_HUB ?? "http://localhost:8080";
const outDir = "../internal/web/dist";

// Stamps the built service worker with a hash of the hashed asset names: each deploy gets a new cache, and the old one is dropped
// on activate. The service worker itself is a public/ file copied by Vite, so it is rewritten after the build output is written.
function stampServiceWorker(): Plugin {
  return {
    name: "egzo-sw-version",
    apply: "build",
    closeBundle() {
      const dist = join(import.meta.dirname, outDir);
      const sw = join(dist, "sw.js");
      if (!existsSync(sw)) return;
      const source = readFileSync(sw, "utf8");
      if (!source.includes("__EGZO_BUILD__")) return;
      const assetsDir = join(dist, "assets");
      const assets = existsSync(assetsDir) ? readdirSync(assetsDir).sort() : [];
      const version = createHash("sha256").update(assets.join("\n")).digest("hex").slice(0, 12);
      writeFileSync(sw, source.replaceAll("__EGZO_BUILD__", version));
    },
  };
}

export default defineConfig({
  plugins: [svelte(), stampServiceWorker()],
  build: {
    outDir,
    emptyOutDir: false, // scripts/clean.mjs does it, and keeps .gitkeep
    assetsInlineLimit: 0, // the hub's CSP allows no data: fonts
    sourcemap: false,
    target: "es2022",
  },
  server: {
    proxy: {
      "/api": { target: hub, ws: true, changeOrigin: false },
      "/login/start": hub,
      "/auth": hub,
    },
  },
  test: { environment: "jsdom", include: ["src/**/*.test.ts"] },
});
