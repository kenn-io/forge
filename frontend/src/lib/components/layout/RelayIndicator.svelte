<script lang="ts">
  import { dismissable, overlayScrollbars, StatusDot, type StatusDotStatus } from "@kenn-io/kit-ui";
  import type { RelayActivity, RelayEndpointStatus, RelayStatus } from "../../api/generated/models/index.js";
  import { localDateTimeLabel } from "../../utils/time.js";

  let { status }: { status: RelayStatus } = $props();
  let open = $state(false);
  let wrapper: HTMLDivElement | undefined = $state();

  let endpoints = $derived(status.endpoints ?? []);
  let multi = $derived(endpoints.length > 1);
  let hasScopedEndpoints = $derived(endpoints.some((endpoint) => (endpoint.owners?.length ?? 0) > 0));
  let showEndpoints = $derived(multi || hasScopedEndpoints);
  let connectedCount = $derived(endpoints.filter((endpoint) => endpoint.connected).length);
  let partiallyConnected = $derived(
    multi && !status.incompatible && connectedCount > 0 && connectedCount < endpoints.length,
  );

  function dotStatus(target: { connected: boolean; incompatible?: boolean }): StatusDotStatus {
    return target.incompatible ? "unclean" : target.connected ? "working" : "stale";
  }

  let buttonDotStatus: StatusDotStatus = $derived(dotStatus(status));
  let buttonDotLabel = $derived.by(() => {
    if (status.incompatible) return "Relay incompatible";
    if (status.connected) return multi ? `${endpoints.length} relays connected` : "Relay connected";
    if (partiallyConnected) return `${connectedCount} of ${endpoints.length} relays connected`;
    return multi ? "Relays disconnected" : "Relay disconnected";
  });
  let buttonText = $derived.by(() => {
    if (status.incompatible) return "Relay incompatible";
    if (partiallyConnected) return `Relays (${connectedCount}/${endpoints.length})`;
    return multi ? "Relays" : "Relay";
  });

  $effect(() => {
    if (!open) return;
    return dismissable({
      owners: () => [wrapper],
      dismiss: () => {
        open = false;
      },
      escapeFocus: () => wrapper?.querySelector("button"),
    });
  });

  function activityLabel(event: RelayActivity): string {
    switch (event.target) {
      case "pull_request":
        return `PR #${event.number}`;
      case "pull_request_checks":
        return `PR #${event.number} checks`;
      case "workflow_runs":
        return "Workflow runs";
      case "issue":
        return `Issue #${event.number}`;
      case "repository_refs":
        return "Branches and tags";
      case "repository":
        return "Repository";
    }
  }

  function endpointStatusLabel(endpoint: RelayEndpointStatus): string {
    const scope = endpointScopeLabel(endpoint);
    if (endpoint.incompatible) return `${scope} relay incompatible`;
    return endpoint.connected ? `${scope} relay connected` : `${scope} relay disconnected`;
  }

  function endpointScopeLabel(endpoint: RelayEndpointStatus): string {
    if (endpoint.owners && endpoint.owners.length > 0) {
      return endpoint.owners.join(", ");
    }
    return hasScopedEndpoints ? "Other orgs" : "All orgs";
  }

  function endpointHost(rawUrl: string): string {
    return rawUrl.replace(/^https?:\/\//, "");
  }
</script>

<div class="relay-wrapper" bind:this={wrapper}>
  <button
    type="button"
    class="relay-button"
    aria-label="Show relay activity"
    aria-haspopup="dialog"
    aria-expanded={open}
    onclick={() => {
      open = !open;
    }}
  >
    <StatusDot status={buttonDotStatus} label={buttonDotLabel} size={5} />
    {buttonText}
  </button>
  {#if open}
    <div
      class="relay-popover kit-popover-card"
      role="dialog"
      aria-label="Recent relay activity"
      {@attach overlayScrollbars({ axis: "y" })}
    >
      <h2>Recent relay activity</h2>
      {#if status.incompatible}
        <p class="relay-error" role="alert">
          Forge cannot read the relay's message format. Ask the relay administrator to check that Forge and the relay
          run compatible versions. Normal syncing continues.
        </p>
      {:else if status.connected}
        <p>Connected. Changes arrive as GitHub reports them.</p>
      {:else if partiallyConnected}
        <p class="relay-error">
          {connectedCount} of {endpoints.length} relays connected. Reconnecting; normal syncing continues.
        </p>
      {:else if multi}
        <p class="relay-error">Not connected to any relay. Reconnecting; normal syncing continues.</p>
      {:else}
        <p class="relay-error">Not connected to the relay. Reconnecting; normal syncing continues.</p>
      {/if}
      {#if showEndpoints}
        <ul class="relay-endpoints" aria-label="Configured relays">
          {#each endpoints as endpoint (endpoint.url)}
            <li class="relay-endpoint">
              <div class="relay-endpoint-row">
                <StatusDot status={dotStatus(endpoint)} label={endpointStatusLabel(endpoint)} size={5} />
                <span class="repository">{endpointScopeLabel(endpoint)}</span>
                {#if endpoint.incompatible}
                  <span class="relay-error">incompatible</span>
                {:else if !endpoint.connected}
                  <span class="relay-error">disconnected</span>
                {/if}
              </div>
              <span class="relay-endpoint-host" title={endpoint.url}>{endpointHost(endpoint.url)}</span>
            </li>
          {/each}
        </ul>
      {/if}
      {#if status.recent.length === 0}
        <p>No recent activity for your repositories.</p>
      {:else}
        <ul>
          {#each status.recent as event (event.id)}
            <li>
              <span class="repository">{event.repository}</span>
              <span>{activityLabel(event)}</span>
              <time datetime={event.received_at}>{localDateTimeLabel(event.received_at)}</time>
            </li>
          {/each}
        </ul>
      {/if}
      <p>Changes received by this Forge since startup. Refreshes may wait for API quota.</p>
    </div>
  {/if}
</div>

<style>
  .relay-wrapper {
    position: relative;
  }
  .relay-button {
    display: flex;
    align-items: center;
    gap: var(--space-2);
    padding: 1px 4px;
    border: 0;
    border-radius: var(--radius-sm);
    background: transparent;
    color: inherit;
    font: inherit;
    cursor: pointer;
  }
  .relay-button:hover {
    background: var(--bg-hover);
  }
  .relay-popover {
    position: absolute;
    right: 0;
    bottom: calc(100% + 4px);
    width: 300px;
    max-width: calc(100vw - var(--space-4));
    max-height: 360px;
    overflow-y: auto;
    padding: var(--space-5);
    z-index: var(--z-popover);
    font-size: var(--font-size-xs);
    white-space: normal;
    overflow-wrap: anywhere;
  }
  h2 {
    margin: 0;
    font-size: var(--font-size-xs);
    font-weight: 600;
  }
  p,
  time,
  .relay-endpoint-host {
    color: var(--text-muted);
  }
  p {
    margin: var(--space-3) 0 0;
  }
  .relay-error {
    color: var(--accent-red);
  }
  ul {
    list-style: none;
    padding: 0;
    margin: var(--space-4) 0;
  }
  li {
    display: flex;
    flex-direction: column;
    gap: var(--space-1);
    padding: var(--space-3) 0;
    border-top: 1px solid var(--border-muted);
  }
  .relay-endpoint-row {
    display: flex;
    align-items: center;
    gap: var(--space-2);
    flex-wrap: wrap;
  }
  .relay-endpoint-host {
    font-family: var(--font-mono);
  }
  .repository {
    color: var(--text-primary);
    font-weight: 600;
  }
</style>
