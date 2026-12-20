<script lang="ts">
  // The instance's fediverse identity, for anyone who wants these bookmarks in
  // their timeline rather than in a reader.
  //
  // A handle is only useful if it can be copied: it has to be pasted into the
  // search box of whatever server the reader is on, and typing it by hand from
  // a screenshot is how people end up following nobody. So the handle is the
  // button.
  import { getFederation, type Federation } from "../api/client";

  let federation = $state<Federation | null>(null);
  let copied = $state(false);
  let copyFailed = $state(false);
  let timer: ReturnType<typeof setTimeout> | undefined;

  async function load() {
    try {
      federation = await getFederation();
    } catch {
      // Federation is not the point of the page. If the call fails, the footer
      // simply does not appear.
      federation = null;
    }
  }

  async function copy() {
    if (!federation) return;
    clearTimeout(timer);
    try {
      await navigator.clipboard.writeText(federation.handle);
      copied = true;
      copyFailed = false;
    } catch {
      // Denied permission, or an insecure origin. Say so rather than
      // pretending it worked; the handle is on screen to be copied by hand.
      copied = false;
      copyFailed = true;
    }
    timer = setTimeout(() => {
      copied = false;
      copyFailed = false;
    }, 2500);
  }

  load();
</script>

{#if federation}
  <footer class="follow">
    <p>
      <span class="lead">Follow these bookmarks on the fediverse:</span>
      <button
        class="handle"
        onclick={copy}
        title="Copy this handle, then search for it on your own server"
      >
        <code>{federation.handle}</code>
        <span class="action" aria-hidden="true">
          {#if copied}copied{:else if copyFailed}copy it{:else}copy{/if}
        </span>
      </button>
      <span class="visually-hidden" aria-live="polite">
        {#if copied}Handle copied to the clipboard.{:else if copyFailed}
          Could not reach the clipboard; select the handle to copy it.
        {/if}
      </span>
    </p>
    <p class="detail">
      {#if federation.followers === 1}
        1 account follows this feed.
      {:else}
        {federation.followers} accounts follow this feed.
      {/if}
      <a href="/feed.xml">RSS</a>
      <span aria-hidden="true">·</span>
      <a href={federation.actor}>actor</a>
    </p>
  </footer>
{/if}

<style>
  .follow {
    max-width: 72rem;
    margin: 2.5rem auto 0;
    padding: 1.5rem 1.25rem 2.5rem;
    border-top: 1px solid var(--border);
    font-size: 0.9rem;
    color: var(--text-muted);
  }

  .follow p {
    margin: 0 0 0.4rem;
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 0.5rem;
  }

  .lead {
    color: var(--text);
  }

  .handle {
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
    padding: 0.3rem 0.55rem;
    border: 1px solid var(--border);
    border-radius: 0.4rem;
    background: var(--surface);
    cursor: pointer;
    font: inherit;
    color: inherit;
  }

  .handle:hover,
  .handle:focus-visible {
    border-color: var(--text-muted);
    color: var(--text);
  }

  .handle code {
    font-size: 0.9em;
  }

  .action {
    font-size: 0.75em;
    text-transform: uppercase;
    letter-spacing: 0.06em;
    color: var(--text-muted);
  }

  .detail {
    font-size: 0.85rem;
  }

  .detail a {
    color: var(--text-muted);
  }
</style>
