<script lang="ts">
  // What this instance is for, in the admin's own words, set with
  // SITE_DESCRIPTION. Most instances won't set one, so this renders nothing
  // rather than leaving an empty banner near the top of the page.
  import { getSite } from "../api/client";

  let description = $state("");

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

{#if description}
  <p class="description">{description}</p>
{/if}

<style>
  .description {
    max-width: 72rem;
    margin: 0 auto;
    padding: 0 1.25rem 0.8rem;
    color: var(--text-muted);
    font-size: 0.92rem;
  }
</style>
