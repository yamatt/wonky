import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Bookmark, Session, TagCount } from "./lib/api/client";
import { RequestFailed } from "./lib/api/client";
import App from "./App.svelte";

const {
  getSession,
  listBookmarks,
  listTags,
  logout,
  getFederation,
  getSite,
  createBookmark,
  updateBookmark,
  deleteBookmark,
} = vi.hoisted(() => ({
  getSession: vi.fn(),
  listBookmarks: vi.fn(),
  listTags: vi.fn(),
  logout: vi.fn(),
  getFederation: vi.fn(),
  getSite: vi.fn(),
  createBookmark: vi.fn(),
  updateBookmark: vi.fn(),
  deleteBookmark: vi.fn(),
}));
vi.mock("./lib/api/client", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./lib/api/client")>()),
  getSession,
  listBookmarks,
  listTags,
  logout,
  getFederation,
  getSite,
  createBookmark,
  updateBookmark,
  deleteBookmark,
}));

function session(overrides: Partial<Session> = {}): Session {
  return { authenticated: false, ...overrides };
}

function bookmark(overrides: Partial<Bookmark> = {}): Bookmark {
  return {
    id: "abc123def456",
    url: "https://example.com/article",
    notes: "",
    tags: [],
    metadata: {},
    created_at: "2026-01-01T00:00:00Z",
    ...overrides,
  };
}

function tagCount(tag: string, count: number): TagCount {
  return { tag, count };
}

function page(items: Bookmark[], total = items.length) {
  return { items, total, limit: 24, offset: 0 };
}

let target: HTMLDivElement;
let instance: ReturnType<typeof mount> | undefined;

async function render() {
  target = document.createElement("div");
  document.body.appendChild(target);
  instance = mount(App, { target });
  await vi.waitFor(() => {
    flushSync();
    if (target.querySelector(".banner")?.textContent?.includes("Loading")) {
      throw new Error("still loading");
    }
  });
  return target;
}

function click(el: Element | null) {
  if (!el) throw new Error("nothing to click");
  el.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  flushSync();
}

function buttonWithText(root: HTMLElement, text: string): HTMLButtonElement | null {
  return (
    [...root.querySelectorAll("button")].find((b) =>
      b.textContent?.trim().startsWith(text),
    ) ?? null
  );
}

beforeEach(() => {
  history.pushState({}, "", "/");
  // jsdom has no layout, and so no scrolling.
  window.scrollTo = vi.fn();
  // The footer is not what these tests are about; let it stay empty unless a
  // test stages its own answer.
  getFederation.mockRejectedValue(new Error("not relevant here"));
  // Likewise the site description: most instances don't set one.
  getSite.mockResolvedValue({ description: "" });
});

afterEach(() => {
  if (instance) unmount(instance);
  target?.remove();
  history.pushState({}, "", "/");
  for (const m of [
    getSession,
    listBookmarks,
    listTags,
    logout,
    getFederation,
    getSite,
    createBookmark,
    updateBookmark,
    deleteBookmark,
  ]) {
    m.mockReset();
  }
});

describe("initial load", () => {
  it("shows the bookmark grid once session, bookmarks and tags have loaded", async () => {
    getSession.mockResolvedValue(session());
    listBookmarks.mockResolvedValue(
      page([bookmark({ id: "a", metadata: { title: "First" } }), bookmark({ id: "b", metadata: { title: "Second" } })]),
    );
    listTags.mockResolvedValue({ items: [] });

    const root = await render();

    expect(root.textContent).toContain("First");
    expect(root.textContent).toContain("Second");
    expect(root.querySelector(".banner")).toBeNull();
  });

  it("invites a signed-out visitor to sign in when there is nothing saved yet", async () => {
    getSession.mockResolvedValue(session());
    listBookmarks.mockResolvedValue(page([]));
    listTags.mockResolvedValue({ items: [] });

    const root = await render();

    expect(root.textContent).toContain("Nothing saved yet.");
    expect(root.textContent).toContain("Sign in to add the first bookmark.");
  });

  it("offers to add a bookmark and to sign out when authenticated", async () => {
    getSession.mockResolvedValue(session({ authenticated: true, name: "Ada" }));
    listBookmarks.mockResolvedValue(page([]));
    listTags.mockResolvedValue({ items: [] });

    const root = await render();

    expect(buttonWithText(root, "Add")).not.toBeNull();
    expect(root.textContent).toContain("Ada");
    expect(buttonWithText(root, "Sign out")).not.toBeNull();
    expect(root.querySelector("a.signin")).toBeNull();
  });

  it("shows a sign-in link when not authenticated", async () => {
    getSession.mockResolvedValue(session());
    listBookmarks.mockResolvedValue(page([]));
    listTags.mockResolvedValue({ items: [] });

    const root = await render();

    expect(buttonWithText(root, "Add")).toBeNull();
    expect(root.querySelector("#add-url")).toBeNull();
    expect(root.querySelector("a.signin")).not.toBeNull();
  });

  it("surfaces the identity provider's own error from the auth_error query parameter", async () => {
    history.pushState({}, "", "/?auth_error=access_denied");
    getSession.mockResolvedValue(session());
    listBookmarks.mockResolvedValue(page([]));
    listTags.mockResolvedValue({ items: [] });

    const root = await render();

    expect(root.querySelector('[role="alert"]')?.textContent).toBe("Sign-in failed: access_denied");
  });

  it("shows the server's detail message when the initial load fails", async () => {
    getSession.mockRejectedValue(new RequestFailed(500, { error: "could not read bookmarks" }));
    listBookmarks.mockResolvedValue(page([]));
    listTags.mockResolvedValue({ items: [] });

    const root = await render();

    expect(root.querySelector('[role="alert"]')?.textContent).toBe("could not read bookmarks");
  });

  it("falls back to a generic message when the failure is not a RequestFailed", async () => {
    getSession.mockRejectedValue(new TypeError("network down"));
    listBookmarks.mockResolvedValue(page([]));
    listTags.mockResolvedValue({ items: [] });

    const root = await render();

    expect(root.querySelector('[role="alert"]')?.textContent).toBe("Could not reach the server.");
  });
});

describe("adding a bookmark", () => {
  beforeEach(() => {
    getSession.mockResolvedValue(session({ authenticated: true }));
    listBookmarks.mockResolvedValue(page([]));
    listTags.mockResolvedValue({ items: [] });
  });

  it("shows the form from the Add button, hides it from Close, and keeps the draft", async () => {
    const root = await render();
    const add = buttonWithText(root, "Add")!;
    const card = root.querySelector<HTMLElement>("#add-bookmark")!;
    const url = root.querySelector<HTMLInputElement>("#add-url")!;
    expect(card.hidden).toBe(true);

    click(add);
    expect(card.hidden).toBe(false);
    await vi.waitFor(() => expect(document.activeElement).toBe(url));

    url.value = "https://example.com/draft";
    url.dispatchEvent(new Event("input", { bubbles: true }));
    // Add only ever opens the form; pressing it again leaves it be.
    click(add);
    expect(card.hidden).toBe(false);
    click(buttonWithText(card, "Close"));
    expect(card.hidden).toBe(true);
    await vi.waitFor(() => expect(document.activeElement).toBe(add));
    click(add);
    expect(root.querySelector<HTMLInputElement>("#add-url")!.value).toBe("https://example.com/draft");
  });

  it("hides the form once saved, shows the bookmark and goes back to Add", async () => {
    createBookmark.mockResolvedValue(bookmark({ metadata: { title: "Fresh" } }));
    const root = await render();
    const add = buttonWithText(root, "Add")!;
    click(add);
    const url = root.querySelector<HTMLInputElement>("#add-url")!;
    url.value = "https://example.com/article";
    url.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();
    root.querySelector("form.add")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));

    await vi.waitFor(() => expect(root.querySelector("article")?.textContent).toContain("Fresh"));
    expect(root.querySelector<HTMLElement>("#add-bookmark")!.hidden).toBe(true);
    await vi.waitFor(() => expect(document.activeElement).toBe(add));
  });
});

describe("tag filtering", () => {
  it("re-queries by the clicked tag and reflects it in the URL", async () => {
    getSession.mockResolvedValue(session());
    listBookmarks.mockResolvedValue(page([bookmark()]));
    listTags.mockResolvedValue({ items: [tagCount("go", 3), tagCount("svelte", 1)] });

    const root = await render();
    listBookmarks.mockClear();
    listBookmarks.mockResolvedValue(page([bookmark({ tags: ["go"] })]));

    click(buttonWithText(root, "go"));
    await vi.waitFor(() => expect(listBookmarks).toHaveBeenCalledWith(
      expect.objectContaining({ tag: "go" }),
    ));
    expect(new URLSearchParams(window.location.search).get("tag")).toBe("go");
    expect(window.scrollTo).toHaveBeenCalledWith({ top: 0 });

    // Clicking the active tag again clears the filter.
    listBookmarks.mockClear();
    listBookmarks.mockResolvedValue(page([bookmark()]));
    click(buttonWithText(root, "go"));
    await vi.waitFor(() => expect(listBookmarks).toHaveBeenCalledWith(
      expect.objectContaining({ tag: "" }),
    ));
    expect(new URLSearchParams(window.location.search).has("tag")).toBe(false);
  });

  it("lists the tags alphabetically, whatever order the server gives", async () => {
    getSession.mockResolvedValue(session());
    listBookmarks.mockResolvedValue(page([bookmark()]));
    listTags.mockResolvedValue({ items: [tagCount("web", 9), tagCount("go", 3), tagCount("art", 1)] });

    const root = await render();
    const labels = [...root.querySelectorAll(".filters button")].map(
      (b) => b.firstChild?.textContent?.trim(),
    );
    expect(labels).toEqual(["All", "art", "go", "web"]);
  });

  it("lists the tags below the bookmarks, and says above them when one is active", async () => {
    history.pushState({}, "", "/?tag=go");
    getSession.mockResolvedValue(session());
    listBookmarks.mockResolvedValue(page([bookmark({ tags: ["go"] })]));
    listTags.mockResolvedValue({ items: [tagCount("go", 1)] });

    const root = await render();
    const grid = root.querySelector(".grid")!;
    const follows = (a: Element, b: Element) =>
      Boolean(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);
    expect(follows(grid, root.querySelector(".filters")!)).toBe(true);

    const notice = root.querySelector(".filtered")!;
    expect(notice.textContent).toContain("go");
    expect(follows(notice, grid)).toBe(true);

    listBookmarks.mockClear();
    listBookmarks.mockResolvedValue(page([bookmark()]));
    click(buttonWithText(root, "Show everything"));
    await vi.waitFor(() => expect(listBookmarks).toHaveBeenCalledWith(
      expect.objectContaining({ tag: "" }),
    ));
    expect(root.querySelector(".filtered")).toBeNull();
  });

  it("offers a way back to the full list when a filter has nothing in it", async () => {
    history.pushState({}, "", "/?tag=nothing-here");
    getSession.mockResolvedValue(session());
    listBookmarks.mockResolvedValue(page([]));
    listTags.mockResolvedValue({ items: [] });

    const root = await render();
    expect(root.textContent).toContain("Nothing tagged");
    expect(root.textContent).toContain("nothing-here");

    listBookmarks.mockClear();
    listBookmarks.mockResolvedValue(page([bookmark()]));
    click(buttonWithText(root, "Show everything"));
    await vi.waitFor(() => expect(listBookmarks).toHaveBeenCalledWith(
      expect.objectContaining({ tag: "" }),
    ));
  });
});

describe("search", () => {
  it("debounces search-as-you-type before reloading", async () => {
    getSession.mockResolvedValue(session());
    listBookmarks.mockResolvedValue(page([bookmark()]));
    listTags.mockResolvedValue({ items: [] });

    const root = await render();
    listBookmarks.mockClear();
    listBookmarks.mockResolvedValue(page([bookmark({ metadata: { title: "Svelte" } })]));

    vi.useFakeTimers();
    try {
      const input = root.querySelector<HTMLInputElement>("#q")!;
      input.value = "svelte";
      input.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();
      expect(listBookmarks).not.toHaveBeenCalled();

      await vi.advanceTimersByTimeAsync(250);
      expect(listBookmarks).toHaveBeenCalledWith(expect.objectContaining({ q: "svelte" }));
    } finally {
      vi.useRealTimers();
    }
  });

  it("runs immediately on submit, without waiting for the debounce", async () => {
    getSession.mockResolvedValue(session());
    listBookmarks.mockResolvedValue(page([bookmark()]));
    listTags.mockResolvedValue({ items: [] });

    const root = await render();
    listBookmarks.mockClear();
    listBookmarks.mockResolvedValue(page([bookmark()]));

    const input = root.querySelector<HTMLInputElement>("#q")!;
    input.value = "svelte";
    input.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();
    root.querySelector("form.searchbar")!.dispatchEvent(
      new Event("submit", { bubbles: true, cancelable: true }),
    );

    await vi.waitFor(() => expect(listBookmarks).toHaveBeenCalledWith(
      expect.objectContaining({ q: "svelte" }),
    ));
    expect(new URLSearchParams(window.location.search).get("q")).toBe("svelte");
  });

  it("clears the query and reloads the unfiltered list", async () => {
    history.pushState({}, "", "/?q=svelte");
    getSession.mockResolvedValue(session());
    listBookmarks.mockResolvedValue(page([bookmark()]));
    listTags.mockResolvedValue({ items: [] });

    const root = await render();
    listBookmarks.mockClear();
    listBookmarks.mockResolvedValue(page([bookmark()]));

    click(buttonWithText(root, "Clear"));
    await vi.waitFor(() => expect(listBookmarks).toHaveBeenCalledWith(
      expect.objectContaining({ q: "" }),
    ));
    expect(new URLSearchParams(window.location.search).has("q")).toBe(false);
  });
});

describe("keeping keyboard and screen reader users in place", () => {
  beforeEach(() => {
    getSession.mockResolvedValue(session({ authenticated: true }));
    listTags.mockResolvedValue({ items: [tagCount("go", 1)] });
  });

  it("says nothing matched, rather than nothing saved, for an empty search", async () => {
    history.pushState({}, "", "/?q=zzz");
    listBookmarks.mockResolvedValue(page([]));
    const root = await render();
    expect(root.querySelector(".banner")?.textContent).toContain("Nothing matches “zzz”");
    expect(root.textContent).not.toContain("Nothing saved yet");
  });

  it("announces changes in one status element that stays on the page", async () => {
    listBookmarks.mockResolvedValue(page([bookmark({ tags: ["go"] })]));
    const root = await render();
    const status = root.querySelector('[role="status"]')!;
    expect(status.textContent).toBe("1 bookmark");
    click(root.querySelector("button.tag"));
    expect(status.textContent).toBe("Loading bookmarks…");
    await vi.waitFor(() => expect(status.textContent).toBe("1 bookmark tagged go"));
    expect(root.querySelector('[role="status"]')).toBe(status);
  });

  it("keeps the focus on a card's tag while filtering by it", async () => {
    listBookmarks.mockResolvedValue(page([bookmark({ tags: ["go"] })]));
    const root = await render();
    const chip = root.querySelector<HTMLButtonElement>("button.tag")!;
    chip.focus();
    click(chip);
    await vi.waitFor(() => expect(root.querySelector(".grid")?.getAttribute("aria-busy")).toBe("false"));
    expect(document.activeElement).toBe(chip);
  });

  it("moves to the search box when the search is cleared", async () => {
    history.pushState({}, "", "/?q=svelte");
    listBookmarks.mockResolvedValue(page([bookmark()]));
    const root = await render();
    click(buttonWithText(root, "Clear"));
    expect(document.activeElement?.id).toBe("q");
  });

  it("moves to the next bookmark after a delete, and to main after the last", async () => {
    deleteBookmark.mockResolvedValue(undefined);
    listBookmarks.mockResolvedValue(
      page([bookmark({ id: "a", metadata: { title: "First" } }), bookmark({ id: "b", metadata: { title: "Second" } })]),
    );
    const root = await render();
    const deleteFirst = () => {
      click(root.querySelector("article button.danger"));
      click(root.querySelector("article button.danger"));
    };
    deleteFirst();
    await vi.waitFor(() => expect(document.activeElement?.textContent).toBe("Second"));
    deleteFirst();
    await vi.waitFor(() => expect(document.activeElement?.tagName).toBe("MAIN"));
  });
});

describe("saying what is what", () => {
  beforeEach(() => {
    getSession.mockResolvedValue(session());
    listBookmarks.mockResolvedValue(page([bookmark({ tags: ["go"] })]));
    listTags.mockResolvedValue({ items: [tagCount("go", 1)] });
  });

  it("names the filter and search in the page title", async () => {
    history.pushState({}, "", "/?tag=go&q=svelte");
    const root = await render();
    expect(document.title).toBe("“svelte” · Tagged go · Wonky");
    click(buttonWithText(root, "Show everything"));
    await vi.waitFor(() => expect(document.title).toBe("“svelte” · Wonky"));
  });

  it("marks All as pressed when no tag is", async () => {
    const root = await render();
    const pressed = () =>
      [...root.querySelectorAll(".filters button")].map((b) => b.getAttribute("aria-pressed"));
    expect(pressed()).toEqual(["true", "false"]);
    click(root.querySelectorAll(".filters button")[1]);
    expect(pressed()).toEqual(["false", "true"]);
  });

  it("lists the bookmarks as a list, and describes links that open a new tab", async () => {
    const root = await render();
    expect(root.querySelectorAll("ul.grid > li > article")).toHaveLength(1);
    const id = root.querySelector("h2 a")!.getAttribute("aria-describedby")!;
    expect(document.getElementById(id)?.textContent).toBe("Opens in a new tab");
  });

  it("keeps the site description out of the sticky header", async () => {
    getSite.mockResolvedValue({ description: "Things worth reading" });
    const root = await render();
    await vi.waitFor(() => expect(root.querySelector("main")?.textContent).toContain("Things worth reading"));
    expect(root.querySelector("header")?.textContent).not.toContain("Things worth reading");
  });
});

describe("pagination", () => {
  it("appends more results and hides the button once everything is shown", async () => {
    getSession.mockResolvedValue(session());
    listBookmarks.mockResolvedValue(page([bookmark({ id: "a" })], 2));
    listTags.mockResolvedValue({ items: [] });

    const root = await render();
    expect(buttonWithText(root, "Show more")).not.toBeNull();

    listBookmarks.mockResolvedValue(page([bookmark({ id: "b" })], 2));
    click(buttonWithText(root, "Show more"));

    await vi.waitFor(() => expect(root.querySelectorAll("article").length).toBe(2));
    expect(buttonWithText(root, "Show more")).toBeNull();
    // On to the first of the new ones, now the button has gone.
    await vi.waitFor(() =>
      expect(document.activeElement).toBe(root.querySelectorAll("article h2 a")[1]),
    );
  });
});

describe("signing out", () => {
  it("clears the session and shows the sign-in link again", async () => {
    getSession.mockResolvedValue(session({ authenticated: true, name: "Ada" }));
    listBookmarks.mockResolvedValue(page([]));
    listTags.mockResolvedValue({ items: [] });
    logout.mockResolvedValue(undefined);

    const root = await render();
    click(buttonWithText(root, "Sign out"));

    await vi.waitFor(() => expect(root.querySelector("a.signin")).not.toBeNull());
    expect(logout).toHaveBeenCalled();
    await vi.waitFor(() => expect(document.activeElement).toBe(root.querySelector("a.signin")));
  });
});

describe("browser navigation", () => {
  it("reloads from the URL on popstate, for the back and forward buttons", async () => {
    getSession.mockResolvedValue(session());
    listBookmarks.mockResolvedValue(page([bookmark()]));
    listTags.mockResolvedValue({ items: [] });

    await render();
    listBookmarks.mockClear();
    listBookmarks.mockResolvedValue(page([bookmark({ tags: ["go"] })]));

    history.pushState({}, "", "/?tag=go");
    window.dispatchEvent(new PopStateEvent("popstate"));

    await vi.waitFor(() => expect(listBookmarks).toHaveBeenCalledWith(
      expect.objectContaining({ tag: "go" }),
    ));
  });
});
