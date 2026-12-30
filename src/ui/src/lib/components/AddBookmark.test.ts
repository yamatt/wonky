import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Bookmark } from "../api/client";
import { RequestFailed } from "../api/client";
import AddBookmark from "./AddBookmark.svelte";

const { createBookmark } = vi.hoisted(() => ({ createBookmark: vi.fn() }));
vi.mock("../api/client", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api/client")>()),
  createBookmark,
}));

function savedBookmark(): Bookmark {
  return {
    id: "abc123def456",
    url: "https://example.com",
    notes: "",
    tags: [],
    metadata: {},
    created_at: "2026-01-01T00:00:00Z",
  };
}

let target: HTMLDivElement;
let instance: ReturnType<typeof mount> | undefined;

function render(onsaved: (b: Bookmark) => void = () => {}) {
  target = document.createElement("div");
  document.body.appendChild(target);
  instance = mount(AddBookmark, { target, props: { onsaved } });
  flushSync();
  return target;
}

function setValue(el: HTMLInputElement | HTMLTextAreaElement, value: string) {
  el.value = value;
  el.dispatchEvent(new Event("input", { bubbles: true }));
  flushSync();
}

function submit(root: HTMLElement) {
  root.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
  flushSync();
}

afterEach(() => {
  if (instance) unmount(instance);
  target?.remove();
  createBookmark.mockReset();
});

describe("AddBookmark", () => {
  it("does not submit an empty url", () => {
    const root = render();
    submit(root);
    expect(createBookmark).not.toHaveBeenCalled();
  });

  it("saves the url, and only includes notes and tags when they were given", async () => {
    createBookmark.mockResolvedValue(savedBookmark());
    const root = render();

    setValue(root.querySelector("#add-url")!, "https://example.com/thing");
    submit(root);

    await vi.waitFor(() => expect(createBookmark).toHaveBeenCalled());
    expect(createBookmark).toHaveBeenCalledWith({ url: "https://example.com/thing" });
  });

  it("includes trimmed notes and parsed tags when the details are open", async () => {
    createBookmark.mockResolvedValue(savedBookmark());
    const root = render();

    setValue(root.querySelector("#add-url")!, "https://example.com/thing");
    root.querySelector("button[aria-expanded]")!.dispatchEvent(
      new MouseEvent("click", { bubbles: true }),
    );
    flushSync();
    setValue(root.querySelector("#add-notes")!, "  worth reading  ");
    setValue(root.querySelector("#add-tags")!, "go, svelte");
    submit(root);

    await vi.waitFor(() => expect(createBookmark).toHaveBeenCalled());
    expect(createBookmark).toHaveBeenCalledWith({
      url: "https://example.com/thing",
      notes: "worth reading",
      tags: ["go", "svelte"],
    });
  });

  it("clears the form and calls onsaved after a successful save", async () => {
    const saved = savedBookmark();
    createBookmark.mockResolvedValue(saved);
    const onsaved = vi.fn();
    const root = render(onsaved);

    const urlInput = root.querySelector<HTMLInputElement>("#add-url")!;
    setValue(urlInput, "https://example.com/thing");
    submit(root);

    await vi.waitFor(() => expect(onsaved).toHaveBeenCalledWith(saved));
    expect(urlInput.value).toBe("");
    await vi.waitFor(() => expect(document.activeElement).toBe(urlInput));
  });

  it("goes back to Save after a failure, unless the focus is elsewhere", async () => {
    createBookmark.mockRejectedValue(new TypeError("network down"));
    const root = render();
    const urlInput = root.querySelector<HTMLInputElement>("#add-url")!;
    setValue(urlInput, "https://example.com/thing");
    submit(root);
    await vi.waitFor(() =>
      expect(document.activeElement).toBe(root.querySelector("button.primary")),
    );

    urlInput.focus();
    submit(root);
    await vi.waitFor(() => expect(createBookmark).toHaveBeenCalledTimes(2));
    await vi.waitFor(() => expect(root.querySelector('[role="alert"]')).not.toBeNull());
    expect(document.activeElement).toBe(urlInput);
  });

  it("shows the server's detail message on failure, and keeps what was typed", async () => {
    createBookmark.mockRejectedValue(
      new RequestFailed(422, { error: "invalid", detail: "url is required" }),
    );
    const root = render();
    const urlInput = root.querySelector<HTMLInputElement>("#add-url")!;
    setValue(urlInput, "https://example.com/thing");
    submit(root);

    await vi.waitFor(() => expect(root.querySelector('[role="alert"]')).not.toBeNull());
    expect(root.querySelector('[role="alert"]')?.textContent).toBe("url is required");
    // A failed save is not a successful one: nothing is cleared out from
    // under someone who might just retry.
    expect(urlInput.value).toBe("https://example.com/thing");
  });

  it("falls back to a generic message when the failure is not a RequestFailed", async () => {
    createBookmark.mockRejectedValue(new TypeError("network down"));
    const root = render();
    setValue(root.querySelector<HTMLInputElement>("#add-url")!, "https://example.com/thing");
    submit(root);

    await vi.waitFor(() => expect(root.querySelector('[role="alert"]')).not.toBeNull());
    expect(root.querySelector('[role="alert"]')?.textContent).toBe("Could not reach the server.");
  });
});
