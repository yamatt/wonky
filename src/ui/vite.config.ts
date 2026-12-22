import { defineConfig } from "vite";
import { svelte } from "@sveltejs/vite-plugin-svelte";

// The build lands in the server's web package, which the Go binary embeds.
const backend = process.env.WONKY_BACKEND ?? "http://localhost:8080";
const proxied = ["/api", "/auth", "/media", "/feed.xml", "/bookmarks.gmi", "/health"];

export default defineConfig({
  plugins: [svelte()],
  build: {
    outDir: "../server/internal/web/dist",
    emptyOutDir: true,
  },
  server: {
    port: 5173,
    // In development the SPA is served by Vite and everything else is proxied
    // to the Go server, so cookies stay same-origin exactly as in production.
    proxy: Object.fromEntries(
      proxied.map((path) => [path, { target: backend, changeOrigin: false }]),
    ),
  },
});
