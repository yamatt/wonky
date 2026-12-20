<script lang="ts">
  import {
    deleteBookmark,
    updateBookmark,
    RequestFailed,
    type Bookmark,
  } from "../api/client";
  import { domainOf, formatDate, formatDateTime } from "../format";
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
  // the article, so a card is never blank. Shown in a dimmer style, because it
  // is the article's first words rather than a summary anyone wrote.
  const excerpt = $derived(bookmark.metadata.excerpt?.trim() ?? "");
  const notes = $derived(bookmark.notes?.trim() ?? "");
  const tags = $derived(bookmark.tags ?? []);
  const screenshot = $derived(bookmark.metadata.screenshot_path ?? "");
  const favicon = $derived(bookmark.metadata.favicon_path ?? "");

  function startEditing() {
    draftTitle = bookmark.metadata.title ?? "";
    draftNotes = bookmark.notes ?? "";
    draftTags = formatTags(bookmark.tags ?? []);
    error = null;
    editing = true;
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
      editing = false;
    } catch (err) {
      error = describe(err);
    } finally {
      busy = false;
    }
  }

  async function remove() {
    busy = true;
    error = null;
    try {
      await deleteBookmark(bookmark.id);
      onremoved(bookmark.id);
    } catch (err) {
      error = describe(err);
      confirmingDelete = false;
    } finally {
      busy = false;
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
    <a class="shot" href={bookmark.url} rel="noreferrer noopener" target="_blank">
      <img src={screenshot} alt="" loading="lazy" />
    </a>
  {/if}

  <div class="body">
    <h2>
      <a href={bookmark.url} rel="noreferrer noopener" target="_blank">{title}</a>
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

    {#if tags.length > 0 && !editing}
      <ul class="tags">
        {#each tags as tag (tag)}
          <li>
            <button class="tag" onclick={() => onfilter(tag)} title="Show everything tagged {tag}">
              {tag}
            </button>
          </li>
        {/each}
      </ul>
    {/if}

    {#if editing}
      <div class="editor">
        <label for="title-{bookmark.id}">Title</label>
        <input id="title-{bookmark.id}" type="text" bind:value={draftTitle} />

        <label for="notes-{bookmark.id}">Note</label>
        <textarea id="notes-{bookmark.id}" bind:value={draftNotes}></textarea>

        <label for="tags-{bookmark.id}">Tags, separated by commas</label>
        <input id="tags-{bookmark.id}" type="text" bind:value={draftTags} autocomplete="off" />

        <div class="actions">
          <button class="primary" onclick={save} disabled={busy}>
            {busy ? "Saving…" : "Save"}
          </button>
          <button class="quiet" onclick={() => (editing = false)} disabled={busy}>
            Cancel
          </button>
        </div>
      </div>
    {:else if notes}
      <p class="notes">{notes}</p>
    {/if}

    {#if error}
      <p class="error" role="alert">{error}</p>
    {/if}

    {#if editable && !editing}
      <div class="actions">
        {#if confirmingDelete}
          <span class="confirm">Delete this bookmark?</span>
          <button class="danger" onclick={remove} disabled={busy}>
            {busy ? "Deleting…" : "Delete"}
          </button>
          <button class="quiet" onclick={() => (confirmingDelete = false)} disabled={busy}>
            Keep
          </button>
        {:else}
          <button class="quiet" onclick={startEditing}>Edit</button>
          <button class="quiet danger" onclick={() => (confirmingDelete = true)}>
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

  /* An excerpt is the article's opening, not a summary: shown a shade lighter
     and clamped, so it reads as a preview rather than as the author's words. */
  .excerpt {
    display: -webkit-box;
    -webkit-line-clamp: 3;
    line-clamp: 3;
    -webkit-box-orient: vertical;
    overflow: hidden;
    opacity: 0.85;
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

  .tag {
    font-size: 0.76rem;
    padding: 0.1rem 0.5rem;
    border-radius: 999px;
    background: var(--surface-sunken);
    border-color: transparent;
    color: var(--text-muted);
    line-height: 1.5;
  }

  .tag:hover {
    color: var(--text);
    border-color: var(--text-muted);
  }

  .notes {
    margin: 0.3rem 0 0;
    padding: 0.55rem 0.7rem;
    background: var(--surface-sunken);
    border-radius: var(--radius);
    font-size: 0.88rem;
    white-space: pre-wrap;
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
