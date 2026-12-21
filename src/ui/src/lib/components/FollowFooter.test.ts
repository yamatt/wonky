import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Federation } from "../api/client";
import FollowFooter from "./FollowFooter.svelte";

const { getFederation } = vi.hoisted(() => ({ getFederation: vi.fn() }));
vi.mock("../api/client", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api/client")>()),
  getFederation,
}));

let target: HTMLDivElement;
let instance: ReturnType<typeof mount> | undefined;

async function render() {
  target = document.createElement("div");
  document.body.appendChild(target);
  instance = mount(FollowFooter, { target });
  // load() runs its fetch as soon as the component is created; let that
  // microtask settle before asserting on what it rendered.
  await vi.waitFor(() => flushSync());
  return target;
}

afterEach(() => {
  if (instance) unmount(instance);
  target?.remove();
  getFederation.mockReset();
  vi.unstubAllGlobals();
});

describe("FollowFooter", () => {
  it("renders nothing while federation data has not loaded, or failed to", async () => {
    getFederation.mockRejectedValue(new Error("offline"));
    const root = await render();
    await vi.waitFor(() => expect(root.querySelector("footer")).toBeNull());
  });

  it("shows the handle and follower count once loaded", async () => {
    getFederation.mockResolvedValue({
      handle: "@bookmarks@example.com",
      actor: "https://example.com/ap/actor",
      followers: 3,
    } satisfies Federation);
    const root = await render();

    await vi.waitFor(() => expect(root.querySelector("footer")).not.toBeNull());
    expect(root.textContent).toContain("@bookmarks@example.com");
    expect(root.textContent).toContain("3 accounts follow this feed.");
  });

  it("uses singular wording for exactly one follower", async () => {
    getFederation.mockResolvedValue({
      handle: "@bookmarks@example.com",
      actor: "https://example.com/ap/actor",
      followers: 1,
    } satisfies Federation);
    const root = await render();

    await vi.waitFor(() => expect(root.textContent).toContain("1 account follows this feed."));
  });

  it("copies the handle to the clipboard and shows confirmation", async () => {
    getFederation.mockResolvedValue({
      handle: "@bookmarks@example.com",
      actor: "https://example.com/ap/actor",
      followers: 0,
    } satisfies Federation);
    const writeText = vi.fn().mockResolvedValue(undefined);
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });

    const root = await render();
    await vi.waitFor(() => expect(root.querySelector(".handle")).not.toBeNull());

    root.querySelector<HTMLButtonElement>(".handle")!.dispatchEvent(
      new MouseEvent("click", { bubbles: true }),
    );
    await vi.waitFor(() => expect(writeText).toHaveBeenCalledWith("@bookmarks@example.com"));
    await vi.waitFor(() => expect(root.textContent).toContain("copied"));
  });

  it("says so when the clipboard is unreachable, rather than claiming success", async () => {
    getFederation.mockResolvedValue({
      handle: "@bookmarks@example.com",
      actor: "https://example.com/ap/actor",
      followers: 0,
    } satisfies Federation);
    const writeText = vi.fn().mockRejectedValue(new Error("denied"));
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });

    const root = await render();
    await vi.waitFor(() => expect(root.querySelector(".handle")).not.toBeNull());

    root.querySelector<HTMLButtonElement>(".handle")!.dispatchEvent(
      new MouseEvent("click", { bubbles: true }),
    );
    await vi.waitFor(() => expect(root.textContent).toContain("copy it"));
  });
});
