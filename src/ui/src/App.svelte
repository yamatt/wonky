<script lang="ts">
  import { tick } from "svelte";
  import AddBookmark from "./lib/components/AddBookmark.svelte";
  import BookmarkCard from "./lib/components/BookmarkCard.svelte";
  import FollowFooter from "./lib/components/FollowFooter.svelte";
  import SiteDescription from "./lib/components/SiteDescription.svelte";
  import {
    getSession,
    listBookmarks,
    listTags,
    loginURL,
    logout,
    RequestFailed,
    type Bookmark,
    type Session,
    type TagCount,
  } from "./lib/api/client";

  const PAGE_SIZE = 24;

  let session = $state<Session>({ authenticated: false });
  let bookmarks = $state<Bookmark[]>([]);
  let total = $state(0);
  let offset = $state(0);
  let loading = $state(true);
  let loadingMore = $state(false);
  let error = $state<string | null>(null);
  let tags = $state<TagCount[]>([]);
  // The API lists the most used first; a long list is easier to scan by name.
  const sortedTags = $derived([...tags].sort((a, b) => a.tag.localeCompare(b.tag)));
  // The active tag filter and search query live in the URL, so a filtered or
  // searched view can be shared and the back button behaves.
  let activeTag = $state(new URLSearchParams(window.location.search).get("tag") ?? "");
  let query = $state(new URLSearchParams(window.location.search).get("q") ?? "");

  // Results are ordered by relevance while searching, by date otherwise.
  const searching = $derived(query.trim() !== "");

  // Read out by screen readers as the list changes. The element holding it is
  // always on the page: one added along with its text often goes unannounced.
  const status = $derived.by(() => {
    if (loading) return "Loading bookmarks…";
    // Errors are alerts, and announce themselves.
    if (error) return "";
    const count = `${total} ${total === 1 ? "bookmark" : "bookmarks"}`;
    const tagged = activeTag ? ` tagged ${activeTag}` : "";
    const matching = searching ? ` matching “${query.trim()}”` : "";
    return count + tagged + matching;
  });

  // Tells tabs, history entries and bookmarks of filtered views apart.
  const pageTitle = $derived(
    [searching ? `“${query.trim()}”` : "", activeTag ? `Tagged ${activeTag}` : "", "Wonky"]
      .filter(Boolean)
      .join(" · "),
  );

  let main = $state<HTMLElement>();
  let searchInput = $state<HTMLInputElement>();
  let moreButton = $state<HTMLButtonElement>();
  let addButton = $state<HTMLButtonElement>();
  let addForm = $state<AddBookmark>();
  let signInLink = $state<HTMLAnchorElement>();

  /** Focus a bookmark's title by position, or the page if there is none. */
  async function focusBookmark(index: number) {
    await tick();
    const titles = main?.querySelectorAll<HTMLElement>("article h2 a") ?? [];
    (titles[Math.min(index, titles.length - 1)] ?? main)?.focus();
  }

  /** The current filter state, as the API wants it. */
  function listArgs(offset: number) {
    return { limit: PAGE_SIZE, offset, tag: activeTag, q: query.trim() };
  }

  /** Reflect the filter state in the address bar. */
  function syncURL(push: boolean) {
    const url = new URL(window.location.href);
    for (const [key, value] of [
      ["tag", activeTag],
      ["q", query.trim()],
    ] as const) {
      if (value) {
        url.searchParams.set(key, value);
      } else {
        url.searchParams.delete(key);
      }
    }
    if (url.href === window.location.href) return;
    // Typing replaces rather than pushes, so the back button does not have to
    // walk back through every keystroke.
    if (push) {
      history.pushState({ tag: activeTag, q: query }, "", url);
    } else {
      history.replaceState({ tag: activeTag, q: query }, "", url);
    }
  }

  // /auth/callback sends failures back here as a query parameter.
  const authError = new URLSearchParams(window.location.search).get("auth_error");

  const canEdit = $derived(session.authenticated);
  const hasMore = $derived(bookmarks.length < total);

  async function load() {
    loading = true;
    error = null;
    try {
      const [me, page, tagList] = await Promise.all([
        getSession(),
        listBookmarks(listArgs(0)),
        listTags(),
      ]);
      session = me;
      bookmarks = page.items;
      total = page.total;
      offset = page.items.length;
      tags = tagList.items;
    } catch (err) {
      error = describe(err);
    } finally {
      loading = false;
    }
  }

  /** Switch the tag filter, keeping it in the URL. */
  async function filterBy(tag: string) {
    activeTag = activeTag === tag ? "" : tag;
    syncURL(true);
    // The tag list sits below the bookmarks, so go up to what it just filtered.
    window.scrollTo({ top: 0 });
    await reloadList();
    // "Show everything" goes away once pressed, as can the card a tag was on.
    await tick();
    if (document.activeElement === document.body) main?.focus({ preventScroll: true });
  }

  // Searching happens as you type, so the request is held back briefly rather
  // than fired on every keystroke. The server prefix-matches the last word,
  // which is what makes a partial query useful.
  let searchTimer: ReturnType<typeof setTimeout> | undefined;

  function onSearchInput() {
    clearTimeout(searchTimer);
    searchTimer = setTimeout(() => {
      syncURL(false);
      reloadList();
    }, 250);
  }

  /** Run the query immediately, for Enter and for the clear button. */
  async function runSearch() {
    clearTimeout(searchTimer);
    syncURL(true);
    await reloadList();
  }

  async function clearSearch() {
    query = "";
    // The button goes away with the query.
    searchInput?.focus();
    await runSearch();
  }

  async function reloadList() {
    loading = true;
    error = null;
    try {
      const page = await listBookmarks(listArgs(0));
      bookmarks = page.items;
      total = page.total;
      offset = page.items.length;
    } catch (err) {
      error = describe(err);
    } finally {
      loading = false;
    }
  }

  async function refreshTags() {
    try {
      tags = (await listTags()).items;
    } catch {
      // The filter bar going stale is not worth an error message.
    }
  }

  async function loadMore() {
    if (loadingMore || !hasMore) return;
    loadingMore = true;
    const firstNew = bookmarks.length;
    try {
      const page = await listBookmarks(listArgs(offset));
      bookmarks = [...bookmarks, ...page.items];
      total = page.total;
      offset += page.items.length;
    } catch (err) {
      error = describe(err);
    } finally {
      loadingMore = false;
    }
    // The button was disabled while it worked, and may now be gone. Carry on
    // from the first bookmark it added, unless the reader has moved elsewhere.
    if (document.activeElement === document.body || document.activeElement === moreButton) {
      await focusBookmark(firstNew);
    }
  }

  // The form is hidden rather than removed when closed, so closing it by
  // mistake does not lose what was typed.
  let adding = $state(false);

  async function toggleAdding() {
    adding = !adding;
    if (!adding) return;
    await tick();
    // The header is always in reach, but the form is at the top of the page.
    window.scrollTo({ top: 0 });
    addForm?.focus();
  }

  async function onSaved(saved: Bookmark) {
    adding = false;
    const existing = bookmarks.findIndex((b) => b.id === saved.id);
    if (existing >= 0) {
      bookmarks[existing] = saved;
    } else {
      bookmarks = [saved, ...bookmarks];
      total += 1;
      offset += 1;
    }
    refreshTags();
    // Metadata is filled in by a background fetch, so look again shortly.
    setTimeout(() => refresh(saved.id), 2500);
    // The form had the focus, and has just been hidden.
    await tick();
    addButton?.focus();
  }

  async function refresh(id: string) {
    try {
      const page = await listBookmarks(listArgs(0));
      const fresh = page.items.find((b) => b.id === id);
      if (!fresh) return;
      const index = bookmarks.findIndex((b) => b.id === id);
      if (index >= 0) bookmarks[index] = fresh;
    } catch {
      // A failed refresh is not worth bothering anyone about.
    }
  }

  function onChanged(updated: Bookmark) {
    const index = bookmarks.findIndex((b) => b.id === updated.id);
    if (index >= 0) bookmarks[index] = updated;
    refreshTags();
  }

  function onRemoved(id: string) {
    const index = bookmarks.findIndex((b) => b.id === id);
    bookmarks = bookmarks.filter((b) => b.id !== id);
    total = Math.max(0, total - 1);
    offset = Math.max(0, offset - 1);
    refreshTags();
    // The card took the focus with it, so move on to the one in its place.
    focusBookmark(index);
  }

  async function signOut() {
    await logout();
    session = { authenticated: false };
    // Sign in takes the place of the button that was pressed.
    adding = false;
    await tick();
    signInLink?.focus();
  }

  function describe(err: unknown): string {
    if (err instanceof RequestFailed) return err.detail ?? err.message;
    return "Could not reach the server.";
  }

  // Keep the view in step with the back and forward buttons.
  window.addEventListener("popstate", () => {
    const params = new URLSearchParams(window.location.search);
    activeTag = params.get("tag") ?? "";
    query = params.get("q") ?? "";
    reloadList();
  });

  load();
</script>

<svelte:head>
  <title>{pageTitle}</title>
</svelte:head>

<header>
  <div class="bar">
    <h1>Wonky</h1>
    <nav aria-label="Site">
      <a class="feed" href="/feed.xml" title="RSS feed of these bookmarks">Feed</a>
      {#if session.authenticated}
        <button
          class="primary add"
          bind:this={addButton}
          onclick={toggleAdding}
          aria-expanded={adding}
          aria-controls="add-bookmark">Add</button
        >
        <span class="who">{session.name ?? "Signed in"}</span>
        <button class="quiet" onclick={signOut}>Sign out</button>
      {:else}
        <a class="signin" bind:this={signInLink} href={loginURL()}>Sign in</a>
      {/if}
    </nav>
  </div>
</header>

<main bind:this={main} tabindex="-1">
  <p class="visually-hidden" role="status">{status}</p>
  <!-- Links that open a new tab, here and in notes, are described by this. -->
  <span id="new-tab" hidden>Opens in a new tab</span>

  <!-- Not in the header, which stays on screen: a long description would take
       the page over. -->
  <SiteDescription />

  {#if authError}
    <p class="banner error" role="alert">Sign-in failed: {authError}</p>
  {/if}

  {#if canEdit}
    <div id="add-bookmark" hidden={!adding}>
      <AddBookmark bind:this={addForm} onsaved={onSaved} />
    </div>
  {/if}

  <search>
    <form class="searchbar" onsubmit={(e) => { e.preventDefault(); runSearch(); }}>
      <label class="visually-hidden" for="q">Search bookmarks</label>
      <input
        id="q"
        bind:this={searchInput}
        type="search"
        name="q"
        placeholder="Search titles, notes and article text…"
        autocomplete="off"
        bind:value={query}
        oninput={onSearchInput}
      />
      {#if searching}
        <button type="button" class="quiet" onclick={clearSearch}>Clear</button>
      {/if}
    </form>
    {#if searching && !loading}
      <p class="resultcount">
        {total}
        {total === 1 ? "result" : "results"} for “{query.trim()}”, best match first
      </p>
    {/if}
  </search>

  <!-- The full tag list is at the foot of the page, so say up here when a
       filter is on. An empty result has its own message saying the same. -->
  {#if activeTag && bookmarks.length > 0}
    <p class="filtered">
      Tagged <strong>{activeTag}</strong>
      <button class="quiet" onclick={() => filterBy("")}>Show everything</button>
    </p>
  {/if}

  <!-- A list already on screen stays there while the next one loads, so the
       tag that was just pressed keeps the focus. -->
  {#if loading && bookmarks.length === 0}
    <p class="banner">Loading bookmarks…</p>
  {:else if error}
    <p class="banner error" role="alert">{error}</p>
  {:else if bookmarks.length === 0}
    <p class="banner">
      {#if activeTag}
        Nothing tagged <strong>{activeTag}</strong>{#if searching}{" "}matches “{query.trim()}”{/if}.
        <button class="quiet" onclick={() => filterBy("")}>Show everything</button>
      {:else if searching}
        Nothing matches “{query.trim()}”.
      {:else}
        Nothing saved yet.
        {#if !canEdit}Sign in to add the first bookmark.{/if}
      {/if}
    </p>
  {:else}
    <!-- The role looks redundant, but Safari stops treating a list as one once
         its bullets are styled away. -->
    <ul class="grid" role="list" aria-busy={loading}>
      {#each bookmarks as bookmark (bookmark.id)}
        <li>
          <BookmarkCard
            {bookmark}
            editable={canEdit}
            onchanged={onChanged}
            onremoved={onRemoved}
            onfilter={filterBy}
          />
        </li>
      {/each}
    </ul>

    {#if hasMore}
      <div class="more">
        <button bind:this={moreButton} onclick={loadMore} disabled={loadingMore}>
          {loadingMore ? "Loading…" : `Show more (${total - bookmarks.length} left)`}
        </button>
      </div>
    {/if}
  {/if}

  {#if tags.length > 0}
    <nav class="filters" aria-label="Filter by tag">
      <button
        class={{ active: activeTag === "" }}
        onclick={() => filterBy("")}
        aria-pressed={activeTag === ""}
      >
        All
      </button>
      {#each sortedTags as tag (tag.tag)}
        <button
          class={{ active: activeTag === tag.tag }}
          onclick={() => filterBy(tag.tag)}
          aria-pressed={activeTag === tag.tag}
        >
          {tag.tag}<span class="count">{tag.count}</span>
        </button>
      {/each}
    </nav>
  {/if}
</main>

<FollowFooter />

<style>
  header {
    border-bottom: 1px solid var(--border);
    background: var(--surface);
    position: sticky;
    top: 0;
    z-index: 10;
  }

  .bar {
    max-width: 72rem;
    margin: 0 auto;
    padding: 0.8rem 1.25rem;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 1rem;
  }

  h1 {
    margin: 0;
    font-size: 1.1rem;
    letter-spacing: 0.01em;
  }

  nav {
    display: flex;
    align-items: center;
    gap: 0.75rem;
    font-size: 0.9rem;
  }

  nav a {
    text-decoration: none;
    color: var(--text-muted);
  }

  nav a:hover {
    color: var(--text);
    text-decoration: underline;
  }

  nav .add {
    padding: 0.3rem 0.75rem;
  }

  .who {
    color: var(--text-muted);
  }

  main {
    max-width: 72rem;
    margin: 0 auto;
    padding: 1.25rem 1.25rem 4rem;
    display: grid;
    gap: 1.25rem;
  }

  /* Focused only from script, when what had the focus has gone. */
  main:focus {
    outline: none;
  }

  search {
    display: block;
  }

  .searchbar {
    display: flex;
    gap: 0.5rem;
    align-items: center;
  }

  .searchbar input {
    flex: 1;
    min-width: 0;
    font: inherit;
    padding: 0.5rem 0.75rem;
    border: 1px solid var(--border-input);
    border-radius: 0.5rem;
    background: var(--surface);
    color: var(--text);
  }

  .searchbar input::placeholder {
    color: var(--text-muted);
  }

  .resultcount {
    margin: 0.5rem 0 0;
    font-size: 0.84rem;
    color: var(--text-muted);
  }

  .filtered {
    margin: 0;
    font-size: 0.9rem;
    color: var(--text-muted);
  }

  .filters {
    display: flex;
    flex-wrap: wrap;
    gap: 0.4rem;
    align-items: center;
  }

  .filters button {
    font-size: 0.84rem;
    padding: 0.25rem 0.65rem;
    border-radius: 999px;
    display: inline-flex;
    align-items: baseline;
    gap: 0.35rem;
  }

  .filters button.active {
    background: var(--accent);
    border-color: var(--accent);
    color: var(--accent-text);
    font-weight: 600;
  }

  .count {
    font-size: 0.74rem;
    opacity: 0.65;
    font-variant-numeric: tabular-nums;
  }

  .filters button.active .count {
    opacity: 1;
  }

  .grid {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 1rem;
    grid-template-columns: repeat(auto-fill, minmax(17rem, 1fr));
  }

  /* Stretches each card to the height of its row. */
  .grid > li {
    display: grid;
    min-width: 0;
  }

  .banner {
    margin: 0;
    padding: 1.5rem;
    text-align: center;
    color: var(--text-muted);
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: var(--radius);
  }

  .banner.error {
    color: var(--danger);
  }

  .more {
    display: flex;
    justify-content: center;
  }
</style>
