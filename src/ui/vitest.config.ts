import { defineConfig } from "vitest/config";

export default defineConfig({
  test: {
    // DOMPurify needs a DOM, and so does the renderer's entity decoder, which
    // resolves `&#115;` by putting it in a textarea. Both are the browser's
    // work, so the tests run somewhere that has one.
    environment: "jsdom",
    include: ["src/**/*.test.ts"],
  },
});
