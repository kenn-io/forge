<script lang="ts">
  import { LoadError, overlayScrollbars } from "@kenn-io/kit-ui";
  import { getStores } from "../../context.js";
  const stores = getStores();
</script>

<div class="prompt-viewer" {@attach overlayScrollbars({ axis: "y" })}>
  {#if stores.roborevReview?.getPrompt()}
    <pre class="prompt-text">{stores.roborevReview.getPrompt()}</pre>
  {:else if stores.roborevReview?.getError()}
    <LoadError
      title={stores.roborevReview.getError()!}
      onretry={() => stores.roborevReview?.loadReview(stores.roborevReview.getSelectedJobId()!)}
    />
  {:else}
    <div class="prompt-empty">
      No prompt available.
    </div>
  {/if}
</div>

<style>
  .prompt-viewer {
    height: 100%;
    overflow-y: auto;
    background: var(--bg-inset);
    padding: 12px 16px;
  }

  .prompt-text {
    font-family: var(--font-mono);
    font-size: var(--font-size-sm);
    line-height: 1.5;
    color: var(--text-primary);
    white-space: pre-wrap;
    word-break: break-word;
    margin: 0;
  }

  .prompt-empty {
    padding: 24px;
    text-align: center;
    font-size: var(--font-size-md);
    color: var(--text-muted);
  }
</style>
