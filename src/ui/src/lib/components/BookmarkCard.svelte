<script lang="ts">
  import { tick } from "svelte";
  import {
    deleteBookmark,
    updateBookmark,
    RequestFailed,
    type Bookmark,
  } from "../api/client";
  import { domainOf, formatDate, formatDateTime, readingTime } from "../format";
  import { renderNotes } from "../markdown";
  import { formatTags, parseTags } from "../tags";

  interface Props {
    bookmark: Bookmark;
    /** Whether the viewer may edit and delete. */
    editable: boolean;
    onchanged: (bookmark: Bookmark) => void;
    onremoved: (id: string) => void;
    /** Called when a tag chip is clicked, to filter by it. */
    onfilter: (tag: string) => void;
  }

  let { bookmark, editable, onchanged, onremoved, onfilter }: Props = $props();

  let editing = $state(false);
  let busy = $state(false);
  let error = $state<string | null>(null);
  let confirmingDelete = $state(false);

  // Drafts start from the current values each time the editor opens.
  let draftTitle = $state("");
  let draftNotes = $state("");
  let draftTags = $state("");

  const title = $derived(bookmark.metadata.title?.trim() || domainOf(bookmark.url));
  const description = $derived(bookmark.metadata.description?.trim() ?? "");
  // Pages that publish no description of their own fall back to the opening of
  // the article, so a card is never blank. Clamped to a few lines, because it
  // is the article's first words rather than a summary anyone wrote.
  const excerpt = $derived(bookmark.metadata.excerpt?.trim() ?? "");
  const notes = $derived(bookmark.notes?.trim() ?? "");
  // Notes are stored and sent as Markdown; this is where they become HTML.
  // Safe to inject: renderNotes drops raw HTML, allows only the elements it
  // produces itself, and refuses a link a browser should not be handed.
  const notesHTML = $derived(renderNotes(notes));
  const tags = $derived(bookmark.tags ?? []);
  const screenshot = $derived(bookmark.metadata.screenshot_path ?? "");
  const favicon = $derived(bookmark.metadata.favicon_path ?? "");
  const feed = $derived(bookmark.metadata.feed_url ?? "");
  const readTime = $derived(readingTime(bookmark.metadata.word_count));
  const wordCountTitle = $derived(
    bookmark.metadata.word_count
      ? `About ${bookmark.metadata.word_count.toLocaleString()} words`
      : "",
  );

  // Opening or closing the editor and the delete confirmation replaces the
  // button that was pressed. Each of these says where the focus goes instead,
  // so a keyboard user is not dropped back at the top of the page.
  let titleInput = $state<HTMLInputElement>();
  let saveButton = $state<HTMLButtonElement>();
  let editButton = $state<HTMLButtonElement>();
  let deleteButton = $state<HTMLButtonElement>();
  let keepButton = $state<HTMLButtonElement>();

  async function startEditing() {
    draftTitle = bookmark.metadata.title ?? "";
    draftNotes = bookmark.notes ?? "";
    draftTags = formatTags(bookmark.tags ?? []);
    error = null;
    editing = true;
    await tick();
    titleInput?.focus();
  }

  async function stopEditing() {
    editing = false;
    await tick();
    editButton?.focus();
  }

  async function startDeleting() {
    confirmingDelete = true;
    await tick();
    keepButton?.focus();
  }

  async function stopDeleting() {
    confirmingDelete = false;
    await tick();
    deleteButton?.focus();
  }

  async function save() {
    busy = true;
    error = null;
    try {
      onchanged(
        await updateBookmark(bookmark.id, {
          title: draftTitle.trim(),
          notes: draftNotes.trim(),
          tags: parseTags(draftTags),
        }),
      );
      busy = false;
      await stopEditing();
    } catch (err) {
      error = describe(err);
      busy = false;
      // Disabling the button while it worked took the focus off it.
      await tick();
      saveButton?.focus();
    }
  }

  // Tags are also managed in place, one at a time, without opening the editor.
  let addingTag = $state(false);
  let newTag = $state("");
  let newTagInput = $state<HTMLInputElement>();
  let addTagButton = $state<HTMLButtonElement>();

  /** Replace the bookmark's tags, reporting whether that worked. */
  async function saveTags(next: string[]): Promise<boolean> {
    if (busy) return false;
    busy = true;
    error = null;
    try {
      onchanged(await updateBookmark(bookmark.id, { tags: next }));
      return true;
    } catch (err) {
      error = describe(err);
      return false;
    } finally {
      busy = false;
    }
  }

  async function removeTag(tag: string) {
    if (await saveTags(tags.filter((t) => t !== tag))) {
      // The button that had the focus is gone, so hand it to a neighbour
      // rather than dropping a keyboard user back at the top of the page.
      await tick();
      addTagButton?.focus();
    }
  }

  async function startAddingTag() {
    newTag = "";
    error = null;
    addingTag = true;
    await tick();
    newTagInput?.focus();
  }

  async function stopAddingTag() {
    addingTag = false;
    await tick();
    addTagButton?.focus();
  }

  async function addTag() {
    const added = parseTags(newTag);
    if (added.length === 0) return stopAddingTag();
    // The input stays open and focused, ready for another. A tag that could
    // not be saved stays in it.
    if (await saveTags([...tags, ...added])) newTag = "";
  }

  async function remove() {
    busy = true;
    error = null;
    try {
      await deleteBookmark(bookmark.id);
      onremoved(bookmark.id);
    } catch (err) {
      error = describe(err);
      busy = false;
      await stopDeleting();
    }
  }

  function describe(err: unknown): string {
    if (err instanceof RequestFailed) {
      return err.detail ?? err.message;
    }
    return "Could not reach the server.";
  }
</script>

<article class="card">
  {#if screenshot}
    <!-- A larger target for a pointer. The title just below is the same link,
         so this one is kept from the keyboard and from screen readers. -->
    <a
      class="shot"
      href={bookmark.url}
      rel="noreferrer noopener"
      target="_blank"
      tabindex="-1"
      aria-hidden="true"
    >
      <img src={screenshot} alt="" loading="lazy" />
    </a>
  {/if}

  <div class="body">
    <h2>
      <a
        href={bookmark.url}
        rel="noreferrer noopener"
        target="_blank"
        aria-describedby="new-tab">{title}</a
      >
    </h2>

    <p class="meta">
      {#if favicon}
        <!-- Decorative: the domain is right beside it in text. A site whose
             icon has gone away should leave the line tidy, not a broken image. -->
        <img
          class="favicon"
          src={favicon}
          alt=""
          width="16"
          height="16"
          loading="lazy"
          onerror={(e) => ((e.currentTarget as HTMLImageElement).style.display = "none")}
        />
      {/if}
      <span class="domain">{domainOf(bookmark.url)}</span>
      <span aria-hidden="true">·</span>
      <time datetime={bookmark.created_at} title={formatDateTime(bookmark.created_at)}>
        {formatDate(bookmark.created_at)}
      </time>
      {#if readTime}
        <!-- The separator travels with the reading time, so a narrow card
             wraps the pair onto the next line rather than leaving a dot at
             the end of this one. -->
        <span class="read-time" title={wordCountTitle}
          ><span aria-hidden="true">·</span> {readTime}</span
        >
      {/if}
      {#if feed}
        <span class="feed"
          ><span aria-hidden="true">·</span>
          <a
            href={feed}
            rel="noreferrer noopener"
            target="_blank"
            title={feed}
            aria-describedby="new-tab"
            aria-label="RSS feed for {domainOf(bookmark.url)}">RSS</a
          ></span
        >
      {/if}
    </p>

    {#if bookmark.snippet?.length}
      <!--
        The server sends plain-text runs rather than markup, so the <mark>
        elements are built here and every run is escaped by ordinary
        templating. Nothing from a bookmarked page is ever interpreted as HTML.
      -->
      <p class="snippet">
        {#each bookmark.snippet as run}{#if run.match}<mark>{run.text}</mark
          >{:else}{run.text}{/if}{/each}
      </p>
    {:else if description}
      <p class="description">{description}</p>
    {:else if excerpt}
      <p class="description excerpt">{excerpt}</p>
    {/if}

    {#if (tags.length > 0 || editable) && !editing}
      <ul class="tags">
        {#each tags as tag (tag)}
          <li class="chip">
            <button class="tag" onclick={() => onfilter(tag)} title="Show everything tagged {tag}">
              {tag}
            </button>
            {#if editable}
              <button
                class="remove-tag"
                onclick={() => removeTag(tag)}
                disabled={busy}
                aria-label="Remove tag {tag} from {title}"
                title="Remove tag {tag}">×</button
              >
            {/if}
          </li>
        {/each}
        {#if editable}
          <li>
            {#if addingTag}
              <form class="new-tag" onsubmit={(e) => { e.preventDefault(); addTag(); }}>
                <input
                  type="text"
                  bind:this={newTagInput}
                  bind:value={newTag}
                  aria-label="New tag"
                  placeholder="New tag"
                  autocomplete="off"
                  autocapitalize="none"
                  enterkeyhint="done"
                  onkeydown={(e) => { if (e.key === "Escape") stopAddingTag(); }}
                  onblur={() => { if (!newTag.trim()) addingTag = false; }}
                />
              </form>
            {:else}
              <button
                class="add-tag"
                bind:this={addTagButton}
                onclick={startAddingTag}
                aria-label="Add a tag to {title}"
                title="Add a tag">+</button
              >
            {/if}
          </li>
        {/if}
      </ul>
    {/if}

    {#if editing}
      <div class="editor">
        <label for="title-{bookmark.id}">Title</label>
        <input id="title-{bookmark.id}" type="text" bind:this={titleInput} bind:value={draftTitle} />

        <label for="notes-{bookmark.id}">
          Note <span class="hint">Markdown</span>
        </label>
        <textarea id="notes-{bookmark.id}" bind:value={draftNotes}></textarea>

        <label for="tags-{bookmark.id}">Tags, separated by commas</label>
        <input id="tags-{bookmark.id}" type="text" bind:value={draftTags} autocomplete="off" />

        <div class="actions">
          <button class="primary" bind:this={saveButton} onclick={save} disabled={busy}>
            {busy ? "Saving…" : "Save"}
          </button>
          <button class="quiet" onclick={stopEditing} disabled={busy}>
            Cancel
          </button>
        </div>
      </div>
    {:else if notesHTML}
      <div class="notes">{@html notesHTML}</div>
    {/if}

    {#if error}
      <p class="error" role="alert">{error}</p>
    {/if}

    {#if editable && !editing}
      <div
        class="actions"
        role={confirmingDelete ? "group" : undefined}
        aria-labelledby={confirmingDelete ? `confirm-${bookmark.id}` : undefined}
      >
        {#if confirmingDelete}
          <span class="confirm" id="confirm-{bookmark.id}">Delete this bookmark?</span>
          <button class="danger" onclick={remove} disabled={busy}>
            {busy ? "Deleting…" : "Delete"}
          </button>
          <button
            class="quiet"
            bind:this={keepButton}
            onclick={stopDeleting}
            disabled={busy}
          >
            Keep
          </button>
        {:else}
          <!-- Every card has these two, so each says which bookmark is meant. -->
          <button
            class="quiet"
            bind:this={editButton}
            onclick={startEditing}
            aria-label="Edit {title}">Edit</button
          >
          <button
            class="quiet danger"
            bind:this={deleteButton}
            onclick={startDeleting}
            aria-label="Delete {title}"
          >
            Delete
          </button>
        {/if}
      </div>
    {/if}
  </div>
</article>

<style>
  .card {
    display: flex;
    flex-direction: column;
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    box-shadow: var(--shadow);
    overflow: hidden;
  }

  .shot {
    display: block;
    aspect-ratio: 16 / 9;
    background: var(--surface-sunken);
    border-bottom: 1px solid var(--border);
  }

  .shot img {
    width: 100%;
    height: 100%;
    object-fit: cover;
    object-position: top center;
    display: block;
  }

  .body {
    padding: 0.9rem 1rem 1rem;
    display: grid;
    gap: 0.4rem;
    align-content: start;
  }

  h2 {
    margin: 0;
    font-size: 1.02rem;
    line-height: 1.35;
  }

  h2 a {
    text-decoration: none;
  }

  h2 a:hover {
    text-decoration: underline;
  }

  .meta {
    margin: 0;
    font-size: 0.82rem;
    color: var(--text-muted);
    display: flex;
    gap: 0.4rem;
    flex-wrap: wrap;
  }

  .domain {
    font-variant-numeric: tabular-nums;
  }

  .read-time,
  .feed {
    display: inline-flex;
    gap: 0.4rem;
    white-space: nowrap;
  }

  .feed a {
    color: inherit;
  }

  .feed a:hover {
    color: var(--text);
  }

  .favicon {
    width: 16px;
    height: 16px;
    border-radius: 3px;
    object-fit: contain;
    /* .meta is a flex row, where vertical-align does nothing. */
    align-self: center;
    flex: none;
    /* Many favicons are designed for a white page; this keeps a dark one from
       disappearing into a dark background without washing the icon out. */
    background: var(--surface-sunken);
  }

  .description {
    margin: 0.1rem 0 0;
    font-size: 0.9rem;
    color: var(--text-muted);
  }

  /* An excerpt is the article's opening, not a summary: clamped, so it reads as a preview rather than as the author's words. */
  .excerpt {
    display: -webkit-box;
    -webkit-line-clamp: 3;
    line-clamp: 3;
    -webkit-box-orient: vertical;
    overflow: hidden;
  }

  .snippet {
    margin: 0.1rem 0 0;
    font-size: 0.9rem;
    color: var(--text-muted);
  }

  .snippet mark {
    background: var(--mark-bg);
    color: var(--mark-text);
    padding: 0 0.1em;
    border-radius: 0.15em;
    font-weight: 600;
  }

  .tags {
    list-style: none;
    display: flex;
    flex-wrap: wrap;
    gap: 0.3rem;
    margin: 0.15rem 0 0;
    padding: 0;
  }

  /* The pill is the list item, so a tag and its remove button share one. */
  .chip {
    display: inline-flex;
    max-width: 100%;
    border-radius: 999px;
    background: var(--surface-sunken);
  }

  .tag,
  .remove-tag,
  .add-tag,
  .new-tag input {
    font-size: 0.76rem;
    padding: 0.1rem 0.5rem;
    border-radius: 999px;
    background: var(--surface-sunken);
    border-color: transparent;
    color: var(--text-muted);
    line-height: 1.5;
  }

  .tag {
    min-width: 0;
    overflow-wrap: anywhere;
  }

  .tag:hover,
  .add-tag:hover {
    color: var(--text);
    border-color: var(--text-muted);
  }

  .remove-tag {
    padding: 0.1rem 0.45rem;
  }

  .remove-tag:hover:not(:disabled) {
    color: var(--danger);
    border-color: var(--danger);
  }

  .new-tag input {
    width: 8rem;
    border-color: var(--border-input);
    color: var(--text);
  }

  .notes {
    margin: 0.3rem 0 0;
    padding: 0.55rem 0.7rem;
    background: var(--surface-sunken);
    border-radius: var(--radius);
    font-size: 0.88rem;
    /* A card is a flex column, where an item refuses to shrink below the
       widest thing in it. A note can hold a code block or a table that is
       wider than the card, and without this it pushes the note out past the
       card's padding and gets clipped instead of scrolling. */
    min-width: 0;
  }

  /* Rendered Markdown, so these elements arrive through {@html} and carry no
     scoping attribute of their own: styling them means reaching past Svelte's
     scoping with :global, inside .notes so the reach stops at a note.

     A note is commentary on somebody else's page, a paragraph or two in a
     card, so the styling keeps it that size: tight margins, nothing that competes with the bookmark's own
     title. */
  .notes :global(:first-child) {
    margin-top: 0;
  }

  .notes :global(:last-child) {
    margin-bottom: 0;
  }

  .notes :global(p),
  .notes :global(ul),
  .notes :global(ol),
  .notes :global(blockquote),
  .notes :global(pre),
  .notes :global(table) {
    margin: 0.5rem 0;
  }

  .notes :global(ul),
  .notes :global(ol) {
    padding-left: 1.2rem;
  }

  /* The card is itself in a list, which would otherwise make these hollow. */
  .notes > :global(ul) {
    list-style-type: disc;
  }

  .notes :global(li) {
    margin: 0.15rem 0;
  }

  .notes :global(li input[type="checkbox"]) {
    margin-right: 0.3rem;
  }

  .notes :global(blockquote) {
    padding-left: 0.6rem;
    border-left: 2px solid var(--border);
    color: var(--text-muted);
  }

  .notes :global(code) {
    padding: 0.05rem 0.25rem;
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: 4px;
    font-size: 0.85em;
  }

  .notes :global(pre) {
    padding: 0.5rem 0.6rem;
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    overflow-x: auto;
  }

  /* One border around the block is enough; the code inside it drops its own. */
  .notes :global(pre code) {
    padding: 0;
    background: none;
    border: none;
  }

  .notes :global(hr) {
    margin: 0.6rem 0;
    border: 0;
    border-top: 1px solid var(--border);
  }

  .notes :global(table) {
    border-collapse: collapse;
    display: block;
    overflow-x: auto;
  }

  .notes :global(th),
  .notes :global(td) {
    padding: 0.2rem 0.45rem;
    border: 1px solid var(--border);
    text-align: left;
  }

  /* A link in a note is the person's own, so unlike a tag chip it reads as a
     link. Long URLs in a narrow card break rather than widen it. */
  .notes :global(a) {
    color: var(--accent);
    overflow-wrap: anywhere;
  }

  /* Markdown is written, not demanded: the hint names the format for anyone
     who wants it and stays out of the way of anyone who does not. */
  .hint {
    padding: 0.05rem 0.3rem;
    background: var(--surface-sunken);
    border: 1px solid var(--border);
    border-radius: 4px;
    font-size: 0.7rem;
  }

  .editor {
    display: grid;
    gap: 0.35rem;
    margin-top: 0.4rem;
  }

  .editor label {
    font-size: 0.78rem;
    color: var(--text-muted);
  }

  .actions {
    display: flex;
    gap: 0.4rem;
    align-items: center;
    flex-wrap: wrap;
    margin-top: 0.4rem;
  }

  .confirm {
    font-size: 0.85rem;
    color: var(--text-muted);
  }

  .error {
    margin: 0.2rem 0 0;
    color: var(--danger);
    font-size: 0.85rem;
  }
</style>
