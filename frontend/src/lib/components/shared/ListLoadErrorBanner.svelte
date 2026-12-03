<script lang="ts">
  interface Props {
    error: string;
  }

  const { error }: Props = $props();
</script>

<div class="list-load-error-banner" role="alert">
  <p class="list-load-error-banner__message">Couldn't update the list: {error}</p>
  <p class="list-load-error-banner__note">The items below may be out of date or not match your search.</p>
</div>

<style>
  .list-load-error-banner {
    padding: 6px 10px;
    background: color-mix(in srgb, var(--accent-red) 10%, transparent);
    border-bottom: 1px solid var(--border-muted);
    color: var(--accent-red);
    font-size: var(--font-size-xs);
    line-height: 1.35;
    flex-shrink: 0;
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
