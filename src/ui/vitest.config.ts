import { defineConfig } from "vitest/config";
import { svelte } from "@sveltejs/vite-plugin-svelte";

export default defineConfig({
  plugins: [svelte()],
  test: {
    // DOMPurify needs a DOM, and so does the renderer's entity decoder, which
    // resolves `&#115;` by putting it in a textarea. Both are the browser's
    // work, so the tests run somewhere that has one.
    environment: "jsdom",
    include: ["src/**/*.test.ts"],
  },
  // Svelte 5 ships separate client and server builds of its own runtime;
  // without this, components run under their server (SSR-string) build
  // instead of the one that mounts into a real DOM, and mount() from
  // "svelte" has nothing to attach to.
  resolve: {
    conditions: ["browser"],
  },
});
