<script lang="ts">
  import { dismissable, overlayScrollbars } from "@kenn-io/kit-ui";
  import { Effect } from "effect";
  import { untrack } from "svelte";
  import { executeGeneratedApiRequest } from "../../api/generated-api.js";
  import type { OverdueDetail } from "../../api/generated/models/index.js";
  import { retryIdempotentRead } from "../../api/retry-policy.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { localDateTimeLabel } from "../../utils/time.js";

  let { count, lastRunAt }: { count: number; lastRunAt: string | undefined } = $props();
  const runtime = getAppRuntime();
  const reasons = {
    queued: "Awaiting refresh",
    budget: "Waiting for sync budget",
    throttled: "Provider rate limit",
    failed: "Last refresh failed",
  };
  let open = $state(false);
  let wrapper: HTMLDivElement;
  let items = $state.raw<OverdueDetail[] | "error" | undefined>();

  $effect(() => {
    if (!open) return;
    return dismissable({
      owners: () => [wrapper],
      dismiss: () => {
        open = false;
      },
      escapeFocus: () => wrapper.querySelector("button"),
    });
  });

  $effect(() => {
    if (!open) return;
    // A completed pass can replace items without changing the count.
    void lastRunAt;
    void count;
    items = undefined;
    const load = executeGeneratedApiRequest("GET /sync/status", (client, signal) =>
      client.SyncService.getSyncStatus({ include_overdue: true }, { signal }),
    ).pipe(
      retryIdempotentRead,
      Effect.tap((status) =>
        Effect.sync(() => {
          items = status.overdue_items ?? [];
        }),
      ),
    );
    return untrack(() =>
      runtime.runCommand(load, {
        operation: "load overdue checks",
        safeContext: {},
        onFailure: () => {
          items = "error";
        },
      }),
    ).interrupt;
  });
</script>

<div class="overdue" bind:this={wrapper}>
  <button
    type="button"
    title="Show open PRs and issues not checked in 24 hours or never checked"
    aria-haspopup="dialog"
    aria-expanded={open}
    onclick={() => {
      open = !open;
    }}
  >
    {count} overdue {count === 1 ? "check" : "checks"}
  </button>
  {#if open}
    <div
      class="details kit-popover-card"
      role="dialog"
      aria-label="Overdue checks"
      {@attach overlayScrollbars({ axis: "y" })}
    >
      <h2>Overdue checks</h2>
      <p>Open PRs and issues last checked at least 24 hours ago or never checked.</p>
      {#if items === undefined}
        <p role="status">Loading checks…</p>
      {:else if items === "error"}
        <p role="alert">Couldn’t load overdue checks. Reopen to try again.</p>
      {:else if items.length === 0}
        <p>No checks are overdue.</p>
      {:else}
        <ul>
          {#each items as item (item)}
            <li>
              <strong>{item.repository} · {item.kind === "pr" ? "PR" : "Issue"} #{item.number}</strong>
              <span>
                {item.host} ·
                {item.last_checked_at ? `Last checked ${localDateTimeLabel(item.last_checked_at)}` : "Never checked"}
              </span>
              <span class:failed={item.reason === "failed"}>
                {reasons[item.reason]}{item.reset_at ? ` · Resets ${localDateTimeLabel(item.reset_at)}` : ""}
              </span>
            </li>
          {/each}
        </ul>
      {/if}
    </div>
  {/if}
</div>

<style>
  .overdue {
    position: relative;
  }
  button {
    padding: 0;
    border: 0;
    background: transparent;
    color: var(--accent-amber);
    font: inherit;
    cursor: pointer;
  }
  button:hover,
  button[aria-expanded="true"] {
    text-decoration: underline;
  }
  .details {
    position: absolute;
    right: 0;
    bottom: calc(100% + 4px);
    width: 340px;
    max-height: min(400px, 70vh);
    overflow-y: auto;
    padding: var(--space-5);
    z-index: var(--z-popover);
    font-size: var(--font-size-xs);
    white-space: normal;
    overflow-wrap: anywhere;
  }
  @media (max-width: 640px) {
    .details {
      position: fixed;
      inset: auto var(--space-3) 32px;
      width: auto;
    }
  }
  h2,
  strong {
    margin: 0;
    color: var(--text-primary);
    font-size: inherit;
    font-weight: 600;
  }
  p {
    margin: var(--space-2) 0 0;
  }
  ul {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  li {
    display: grid;
    gap: var(--space-1);
    margin-top: var(--space-3);
    padding-top: var(--space-3);
    border-top: 1px solid var(--border-muted);
  }
  p,
  li span:first-of-type {
    color: var(--text-muted);
  }
  .failed,
  [role="alert"] {
    color: var(--accent-red);
  }
</style>
