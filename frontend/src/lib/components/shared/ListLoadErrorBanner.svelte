<script lang="ts">
  import { Button } from "@kenn-io/kit-ui";

  interface Props {
    error: string;
    onretry?: () => void;
    retrying?: boolean;
  }

  const { error, onretry, retrying = false }: Props = $props();
</script>

<div class="list-load-error-banner" role="alert">
  <div class="list-load-error-banner__text">
    <p class="list-load-error-banner__message">Couldn't update the list: {error}</p>
    <p class="list-load-error-banner__note">The items below may be out of date or not match your search.</p>
  </div>
  {#if onretry}
    <Button size="sm" disabled={retrying} onclick={onretry}>Retry</Button>
  {/if}
</div>

<style>
  .list-load-error-banner {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 6px 10px;
    background: color-mix(in srgb, var(--accent-red) 10%, transparent);
    border-bottom: 1px solid var(--border-muted);
    color: var(--accent-red);
    font-size: var(--font-size-xs);
    line-height: 1.35;
    flex-shrink: 0;
  }

  .list-load-error-banner__text {
    flex: 1;
    min-width: 0;
  }

  .list-load-error-banner__message,
  .list-load-error-banner__note {
    margin: 0;
  }

  .list-load-error-banner__note {
    margin-top: 2px;
    color: var(--text-secondary);
  }
</style>
