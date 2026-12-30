import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Bookmark } from "../api/client";
import { RequestFailed } from "../api/client";
import BookmarkCard from "./BookmarkCard.svelte";

const { updateBookmark, deleteBookmark } = vi.hoisted(() => ({
  updateBookmark: vi.fn(),
  deleteBookmark: vi.fn(),
}));
vi.mock("../api/client", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api/client")>()),
  updateBookmark,
  deleteBookmark,
}));

function bookmark(overrides: Partial<Bookmark> = {}): Bookmark {
  return {
    id: "abc123def456",
    url: "https://example.com/article",
    notes: "",
    tags: ["go", "svelte"],
    metadata: {},
    created_at: "2026-01-01T00:00:00Z",
    ...overrides,
  };
}

let target: HTMLDivElement;
let instance: ReturnType<typeof mount> | undefined;

function render(props: {
  bookmark: Bookmark;
  editable?: boolean;
  onchanged?: (b: Bookmark) => void;
  onremoved?: (id: string) => void;
  onfilter?: (tag: string) => void;
}) {
  target = document.createElement("div");
  document.body.appendChild(target);
  instance = mount(BookmarkCard, {
    target,
    props: {
      editable: true,
      onchanged: () => {},
      onremoved: () => {},
      onfilter: () => {},
      ...props,
    },
  });
  flushSync();
  return target;
}

function click(el: Element | null) {
  if (!el) throw new Error("nothing to click");
  el.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  flushSync();
}

function buttonWithText(root: HTMLElement, text: string): HTMLButtonElement | null {
  return [...root.querySelectorAll("button")].find((b) => b.textContent?.trim() === text) ?? null;
}

afterEach(() => {
  if (instance) unmount(instance);
  target?.remove();
  updateBookmark.mockReset();
  deleteBookmark.mockReset();
});

describe("BookmarkCard", () => {
  it("shows the title, domain and tags", () => {
    const root = render({
      bookmark: bookmark({ metadata: { title: "A Great Article" } }),
    });
    expect(root.textContent).toContain("A Great Article");
    expect(root.textContent).toContain("example.com");
    expect(root.textContent).toContain("go");
    expect(root.textContent).toContain("svelte");
  });

  it("falls back to the domain when there is no title", () => {
    const root = render({ bookmark: bookmark({ metadata: {} }) });
    expect(buttonWithText(root, "")).toBeNull();
    expect(root.querySelector("h2")?.textContent?.trim()).toBe("example.com");
  });

  it("links to the site's feed when it has one", () => {
    const root = render({
      bookmark: bookmark({ metadata: { feed_url: "https://example.com/feed.atom" } }),
    });
    const link = root.querySelector(".feed a");
    expect(link?.getAttribute("href")).toBe("https://example.com/feed.atom");
    expect(link?.textContent).toBe("RSS");
  });

  it("shows no feed link when the page declares none", () => {
    const root = render({ bookmark: bookmark() });
    expect(root.querySelector(".feed")).toBeNull();
  });

  it("hides edit and delete controls when not editable", () => {
    const root = render({ bookmark: bookmark(), editable: false });
    expect(buttonWithText(root, "Edit")).toBeNull();
    expect(buttonWithText(root, "Delete")).toBeNull();
  });

  describe("editing", () => {
    it("saves the edited title, notes and tags, and calls onchanged", async () => {
      const saved = bookmark({ metadata: { title: "Updated" } });
      updateBookmark.mockResolvedValue(saved);
      const onchanged = vi.fn();
      const root = render({ bookmark: bookmark({ metadata: { title: "Original" } }), onchanged });

      click(buttonWithText(root, "Edit"));
      const titleInput = root.querySelector<HTMLInputElement>("input[id^='title-']");
      expect(titleInput?.value).toBe("Original");

      titleInput!.value = "Updated";
      titleInput!.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();

      click(buttonWithText(root, "Save"));
      await vi.waitFor(() => expect(updateBookmark).toHaveBeenCalled());

      expect(updateBookmark).toHaveBeenCalledWith(
        "abc123def456",
        expect.objectContaining({ title: "Updated" }),
      );
      await vi.waitFor(() => expect(onchanged).toHaveBeenCalledWith(saved));
      // A successful save closes the editor.
      await vi.waitFor(() => expect(root.querySelector(".editor")).toBeNull());
    });

    it("shows the server's detail message on a failed save, and keeps the editor open", async () => {
      updateBookmark.mockRejectedValue(
        new RequestFailed(422, { error: "invalid", detail: "title is too long" }),
      );
      const root = render({ bookmark: bookmark() });

      click(buttonWithText(root, "Edit"));
      click(buttonWithText(root, "Save"));

      await vi.waitFor(() => expect(root.querySelector('[role="alert"]')).not.toBeNull());
      expect(root.querySelector('[role="alert"]')?.textContent).toBe("title is too long");
      expect(root.querySelector(".editor")).not.toBeNull();
    });

    it("falls back to a generic message when the failure is not a RequestFailed", async () => {
      updateBookmark.mockRejectedValue(new TypeError("network down"));
      const root = render({ bookmark: bookmark() });

      click(buttonWithText(root, "Edit"));
      click(buttonWithText(root, "Save"));

      await vi.waitFor(() => expect(root.querySelector('[role="alert"]')).not.toBeNull());
      expect(root.querySelector('[role="alert"]')?.textContent).toBe("Could not reach the server.");
    });

    it("cancels without saving", () => {
      const root = render({ bookmark: bookmark() });
      click(buttonWithText(root, "Edit"));
      click(buttonWithText(root, "Cancel"));
      expect(root.querySelector(".editor")).toBeNull();
      expect(updateBookmark).not.toHaveBeenCalled();
    });
  });

  describe("deleting", () => {
    it("asks for confirmation before deleting", () => {
      const root = render({ bookmark: bookmark() });
      click(buttonWithText(root, "Delete"));
      expect(root.textContent).toContain("Delete this bookmark?");
      expect(deleteBookmark).not.toHaveBeenCalled();
    });

    it("deletes and calls onremoved once confirmed", async () => {
      deleteBookmark.mockResolvedValue(undefined);
      const onremoved = vi.fn();
      const root = render({ bookmark: bookmark(), onremoved });

      click(buttonWithText(root, "Delete"));
      click(buttonWithText(root, "Delete"));

      await vi.waitFor(() => expect(onremoved).toHaveBeenCalledWith("abc123def456"));
    });

    it("keeping cancels the confirmation", () => {
      const root = render({ bookmark: bookmark() });
      click(buttonWithText(root, "Delete"));
      click(buttonWithText(root, "Keep"));
      expect(root.textContent).not.toContain("Delete this bookmark?");
      expect(deleteBookmark).not.toHaveBeenCalled();
    });

    it("shows an error and drops back out of the confirmation on failure", async () => {
      deleteBookmark.mockRejectedValue(
        new RequestFailed(500, { error: "could not delete the bookmark" }),
      );
      const root = render({ bookmark: bookmark() });

      click(buttonWithText(root, "Delete"));
      click(buttonWithText(root, "Delete"));

      await vi.waitFor(() => expect(root.querySelector('[role="alert"]')).not.toBeNull());
      expect(root.querySelector('[role="alert"]')?.textContent).toBe("could not delete the bookmark");
      expect(root.textContent).not.toContain("Delete this bookmark?");
    });
  });

  describe("managing tags in place", () => {
    function typeTag(root: HTMLElement, value: string) {
      const input = root.querySelector<HTMLInputElement>(".new-tag input")!;
      input.value = value;
      input.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();
      return input;
    }

    function submit(root: HTMLElement) {
      root
        .querySelector(".new-tag")!
        .dispatchEvent(new SubmitEvent("submit", { bubbles: true, cancelable: true }));
    }

    it("removes one tag with its × button, sending only the tags", async () => {
      const saved = bookmark({ tags: ["svelte"] });
      updateBookmark.mockResolvedValue(saved);
      const onchanged = vi.fn();
      const onfilter = vi.fn();
      const root = render({ bookmark: bookmark(), onchanged, onfilter });

      click(root.querySelector('[aria-label^="Remove tag go from"]'));
      await vi.waitFor(() => expect(onchanged).toHaveBeenCalledWith(saved));
      expect(updateBookmark).toHaveBeenCalledWith("abc123def456", { tags: ["svelte"] });
      expect(onfilter).not.toHaveBeenCalled();
    });

    it("adds a tag to the existing ones, then waits for another", async () => {
      updateBookmark.mockResolvedValue(bookmark({ tags: ["go", "rss", "svelte"] }));
      const root = render({ bookmark: bookmark() });

      click(root.querySelector('[aria-label^="Add a tag to"]'));
      const input = typeTag(root, " rss ");
      submit(root);
      await vi.waitFor(() =>
        expect(updateBookmark).toHaveBeenCalledWith("abc123def456", {
          tags: ["go", "svelte", "rss"],
        }),
      );
      await vi.waitFor(() => {
        flushSync();
        expect(input.value).toBe("");
      });
      expect(root.querySelector(".new-tag")).not.toBeNull();
    });

    it("keeps what was typed when saving fails", async () => {
      updateBookmark.mockRejectedValue(
        new RequestFailed(400, { error: "invalid tags", detail: "too many tags" }),
      );
      const root = render({ bookmark: bookmark() });

      click(root.querySelector('[aria-label^="Add a tag to"]'));
      const input = typeTag(root, "rss");
      submit(root);
      await vi.waitFor(() =>
        expect(root.querySelector('[role="alert"]')?.textContent).toBe("too many tags"),
      );
      expect(input.value).toBe("rss");
    });

    it("closes on Escape without saving", () => {
      const root = render({ bookmark: bookmark() });
      click(root.querySelector('[aria-label^="Add a tag to"]'));
      const input = typeTag(root, "rss");
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      flushSync();
      expect(root.querySelector(".new-tag")).toBeNull();
      expect(updateBookmark).not.toHaveBeenCalled();
    });

    it("offers + on a bookmark with no tags, and nothing to a visitor", () => {
      let root = render({ bookmark: bookmark({ tags: [] }) });
      expect(root.querySelector('[aria-label^="Add a tag to"]')).not.toBeNull();
      unmount(instance!);
      target.remove();

      root = render({ bookmark: bookmark(), editable: false });
      expect(root.querySelector('[aria-label^="Add a tag to"]')).toBeNull();
      expect(root.querySelector(".remove-tag")).toBeNull();
    });
  });

  describe("keyboard focus", () => {
    const focused = () => document.activeElement?.textContent?.trim();

    it("moves into the editor, and back to Edit on cancel or save", async () => {
      updateBookmark.mockResolvedValue(bookmark());
      const root = render({ bookmark: bookmark() });
      for (const leave of ["Cancel", "Save"]) {
        click(buttonWithText(root, "Edit"));
        await vi.waitFor(() => expect(document.activeElement?.id).toBe("title-abc123def456"));
        click(buttonWithText(root, leave));
        await vi.waitFor(() => expect(focused()).toBe("Edit"));
      }
    });

    it("moves to Keep when asked to confirm, and back to Delete after", async () => {
      const root = render({ bookmark: bookmark() });
      click(buttonWithText(root, "Delete"));
      await vi.waitFor(() => expect(focused()).toBe("Keep"));
      click(buttonWithText(root, "Keep"));
      await vi.waitFor(() => expect(focused()).toBe("Delete"));
    });
  });

  it("says which bookmark each button is for", () => {
    const root = render({ bookmark: bookmark({ tags: ["go"], metadata: { title: "Thing" } }) });
    const names = [...root.querySelectorAll("button[aria-label]")].map((b) => b.getAttribute("aria-label"));
    expect(names).toEqual(["Remove tag go from Thing", "Add a tag to Thing", "Edit Thing", "Delete Thing"]);
  });

  it("keeps the screenshot's duplicate link from the keyboard and screen readers", () => {
    const root = render({ bookmark: bookmark({ metadata: { screenshot_path: "/media/a.png" } }) });
    const shot = root.querySelector("a.shot")!;
    expect(shot.getAttribute("tabindex")).toBe("-1");
    expect(shot.getAttribute("aria-hidden")).toBe("true");
  });

  it("calls onfilter when a tag chip is clicked", () => {
    const onfilter = vi.fn();
    const root = render({ bookmark: bookmark({ tags: ["read-later"] }), onfilter });
    click(buttonWithText(root, "read-later"));
    expect(onfilter).toHaveBeenCalledWith("read-later");
  });
});
