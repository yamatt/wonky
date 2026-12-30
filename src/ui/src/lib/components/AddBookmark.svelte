<script lang="ts">
  import { tick } from "svelte";
  import { createBookmark, RequestFailed, type Bookmark } from "../api/client";
  import { parseTags } from "../tags";

  interface Props {
    /** Called with the saved bookmark so the list can show it at once. */
    onsaved: (bookmark: Bookmark) => void;
  }

  let { onsaved }: Props = $props();

  let url = $state("");
  let notes = $state("");
  let tags = $state("");
  let saving = $state(false);
  let error = $state<string | null>(null);
  let urlInput = $state<HTMLInputElement>();
  let saveButton = $state<HTMLButtonElement>();

  /** Put the cursor in the first field, for when the form is revealed. */
  export function focus() {
    urlInput?.focus({ preventScroll: true });
  }

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    if (!url.trim() || saving) return;

    saving = true;
    error = null;
    try {
      const parsedTags = parseTags(tags);
      const saved = await createBookmark({
        url: url.trim(),
        ...(notes.trim() ? { notes: notes.trim() } : {}),
        ...(parsedTags.length > 0 ? { tags: parsedTags } : {}),
      });
      onsaved(saved);
      url = "";
      notes = "";
      tags = "";
    } catch (err) {
      error =
        err instanceof RequestFailed
          ? (err.detail ?? err.message)
          : "Could not reach the server.";
    } finally {
      saving = false;
    }
    // Save is disabled while it works, which takes the focus off it. Go back
    // to it to try again. After a success, onsaved decides what comes next.
    await tick();
    if (error && document.activeElement === document.body) {
      saveButton?.focus();
    }
  }
</script>

<form class="add" onsubmit={submit}>
  <label class="visually-hidden" for="add-url">URL to save</label>
  <input
    id="add-url"
    bind:this={urlInput}
    type="url"
    bind:value={url}
    placeholder="https://example.com/something-worth-keeping"
    required
    autocomplete="off"
    spellcheck="false"
  />

  <label class="visually-hidden" for="add-notes">Note</label>
  <textarea id="add-notes" bind:value={notes} placeholder="Why this is worth keeping"></textarea>

  <label class="visually-hidden" for="add-tags">Tags</label>
  <input
    id="add-tags"
    type="text"
    bind:value={tags}
    placeholder="Tags, separated by commas"
    autocomplete="off"
  />

  <div class="row">
    <button
      class="primary"
      type="submit"
      bind:this={saveButton}
      disabled={saving || !url.trim()}
    >
      {saving ? "Saving…" : "Save"}
    </button>
    <span class="hint">The title, description and screenshot are fetched for you.</span>
  </div>

  {#if error}
    <p class="error" role="alert">{error}</p>
  {/if}
</form>

<style>
  .add {
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    box-shadow: var(--shadow);
    padding: 1rem;
    display: grid;
    gap: 0.6rem;
  }

  .row {
    display: flex;
    gap: 0.75rem;
    align-items: center;
    flex-wrap: wrap;
  }

  .hint {
    color: var(--text-muted);
    font-size: 0.85rem;
  }

  .error {
    margin: 0;
    color: var(--danger);
    font-size: 0.9rem;
  }
</style>
