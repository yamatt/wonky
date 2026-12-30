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
  let showDetails = $state(false);
  let saving = $state(false);
  let error = $state<string | null>(null);
  let urlInput = $state<HTMLInputElement>();
  let saveButton = $state<HTMLButtonElement>();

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
      showDetails = false;
    } catch (err) {
      error =
        err instanceof RequestFailed
          ? (err.detail ?? err.message)
          : "Could not reach the server.";
    } finally {
      saving = false;
    }
    // Save is disabled while it works, and stays so once the form is empty,
    // which takes the focus off it. Go back to it to try again, or to the
    // start of the form for another bookmark.
    await tick();
    if (!error) {
      urlInput?.focus();
    } else if (document.activeElement === document.body) {
      saveButton?.focus();
    }
  }
</script>

<form class="add" onsubmit={submit}>
  <div class="row">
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
    <button
      class="primary"
      type="submit"
      bind:this={saveButton}
      disabled={saving || !url.trim()}
    >
      {saving ? "Saving…" : "Save"}
    </button>
  </div>

  <div class="row secondary">
    <button
      class="quiet"
      type="button"
      onclick={() => (showDetails = !showDetails)}
      aria-expanded={showDetails}
    >
      {showDetails ? "Hide note and tags" : "Add a note or tags"}
    </button>
    <span class="hint">The title, description and screenshot are fetched for you.</span>
  </div>

  {#if showDetails}
    <label class="visually-hidden" for="add-notes">Note</label>
    <textarea id="add-notes" bind:value={notes} placeholder="Why this is worth keeping"
    ></textarea>

    <label class="visually-hidden" for="add-tags">Tags</label>
    <input
      id="add-tags"
      type="text"
      bind:value={tags}
      placeholder="Tags, separated by commas"
      autocomplete="off"
    />
  {/if}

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
    gap: 0.6rem;
    align-items: center;
  }

  .row.secondary {
    gap: 0.75rem;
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
