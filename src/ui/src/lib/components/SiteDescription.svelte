<script lang="ts">
  // What this instance is for, in the admin's own words, set with
  // SITE_DESCRIPTION. Most instances won't set one, so this renders nothing
  // rather than leaving an empty banner near the top of the page.
  //
  // Sent as Markdown source, same as a bookmark's notes, and rendered the
  // same way here: renderNotes drops raw HTML, allows only the elements it
  // produces itself, and refuses a link a browser should not be handed.
  import { getSite } from "../api/client";
  import { renderNotes } from "../markdown";

  let description = $state("");
  const descriptionHTML = $derived(renderNotes(description));

  async function load() {
    try {
      description = (await getSite()).description;
    } catch {
      // Not worth bothering anyone about; the rest of the page still works.
      description = "";
    }
  }

  load();
</script>

{#if descriptionHTML}
  <div class="description">{@html descriptionHTML}</div>
{/if}

<style>
  .description {
    /* Lets a wide code block scroll rather than widen the page. */
    min-width: 0;
    color: var(--text-muted);
    font-size: 0.92rem;
  }

  .description :global(p) {
    margin: 0;
  }

  .description :global(p + p) {
    margin-top: 0.5rem;
  }
</style>
