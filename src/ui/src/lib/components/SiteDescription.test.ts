import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import SiteDescription from "./SiteDescription.svelte";

const { getSite } = vi.hoisted(() => ({ getSite: vi.fn() }));
vi.mock("../api/client", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api/client")>()),
  getSite,
}));

let target: HTMLDivElement;
let instance: ReturnType<typeof mount> | undefined;

async function render() {
  target = document.createElement("div");
  document.body.appendChild(target);
  instance = mount(SiteDescription, { target });
  await vi.waitFor(() => flushSync());
  return target;
}

afterEach(() => {
  if (instance) unmount(instance);
  target?.remove();
  getSite.mockReset();
});

describe("SiteDescription", () => {
  it("renders nothing when the admin hasn't set a description", async () => {
    getSite.mockResolvedValue({ description: "" });
    const root = await render();
    await vi.waitFor(() => expect(root.querySelector(".description")).toBeNull());
  });

  it("renders nothing when the call fails", async () => {
    getSite.mockRejectedValue(new Error("offline"));
    const root = await render();
    await vi.waitFor(() => expect(root.querySelector(".description")).toBeNull());
  });

  it("shows the configured description", async () => {
    getSite.mockResolvedValue({ description: "Links worth keeping." });
    const root = await render();
    await vi.waitFor(() => expect(root.textContent).toContain("Links worth keeping."));
  });

  it("renders it as Markdown, the same as a bookmark's notes", async () => {
    getSite.mockResolvedValue({ description: "Links worth **keeping**, shared with the team." });
    const root = await render();
    await vi.waitFor(() =>
      expect(root.querySelector(".description strong")?.textContent).toBe("keeping"),
    );
  });

  it("does not run raw HTML in the configured text", async () => {
    getSite.mockResolvedValue({ description: "<script>window.pwned = true</script>" });
    const root = await render();
    await vi.waitFor(() => expect(root.querySelector(".description")).not.toBeNull());
    expect(root.querySelector("script")).toBeNull();
  });
});
