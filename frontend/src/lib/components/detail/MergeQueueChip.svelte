<script lang="ts">
  import {
    Button,
    Chip,
    Spinner,
    formatRelativeTime,
    overlayScrollbars,
  } from "@kenn-io/kit-ui";
  import ChevronDownIcon from "@lucide/svelte/icons/chevron-down";
  import ExternalLinkIcon from "@lucide/svelte/icons/external-link";
  import { Effect } from "effect";
  import { untrack } from "svelte";

  import type { ApiProblemError, TransientTransportError } from "../../api/effect-errors.js";
  import { executeGeneratedApiRequest } from "../../api/generated-api.js";
  import { canonicalProvider, resolvedPlatformHost } from "../../api/provider-routes.js";
  import { repositoryKeyFromWire } from "../../api/repository-key.js";
  import { retryIdempotentRead } from "../../api/retry-policy.js";
  import { apiErrorMessage } from "../../api/runtime.js";
  import type { PullRequest } from "../../api/types.js";
  import type { AppServices } from "../../app/runtime.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { getNavigate, getStores } from "../../context.js";
  import { makeLatestSharedRead } from "../../effect/latest-shared-read.js";
  import {
    buildMergeQueuesRoute,
    buildPullRequestRoute,
    type PullRequestRouteRef,
  } from "../../routes.js";
  import { withBasePath } from "../../stores/router.svelte.js";
  import type { StoreInstances } from "../../types.js";
  import { localDateTimeLabel } from "../../utils/time.js";
  import { groupMergeQueues } from "../merge-queues/merge-queues.js";
  import PullStatusIcons from "../shared/PullStatusIcons.svelte";
  import {
    formatMergeQueueEta,
    hasMergeQueuePosition,
    mergeQueueEntryDescription,
    mergeQueueRemovalDescription,
    mergeQueueRemovalReason,
    mergeQueueState,
    type MergeQueueEntry,
    type MergeQueueRemoval,
  } from "./merge-queue.js";

  type ReadError = ApiProblemError | TransientTransportError;

  interface Props {
    entry?: MergeQueueEntry | undefined;
    removal?: MergeQueueRemoval | undefined;
    provider?: string | undefined;
    platformHost?: string | undefined;
    repoPath?: string | undefined;
    number?: number | undefined;
    baseBranch?: string | undefined;
    pullURL?: string | undefined;
    expanded?: boolean;
    ontoggle?: ((expanded: boolean) => void) | undefined;
    onmembernavigate?: ((ref: PullRequestRouteRef) => boolean | void) | undefined;
  }

  let {
    entry,
    removal,
    provider,
    platformHost,
    repoPath,
    number,
    baseBranch,
    pullURL,
    expanded = $bindable(false),
    ontoggle,
    onmembernavigate,
  }: Props = $props();

  const runtime = getAppRuntime();
  const navigate = getNavigate();
  const stores = (getStores() ?? {}) as Partial<StoreInstances>;

  let pulls = $state.raw<PullRequest[]>([]);
  let loadedRepoFilter = $state("");
  let loadError = $state<{ readonly repo: string; readonly message: string } | null>(null);
  let lastFetchedKey = "";
  let readQueue: ((requestedRepo: string) => void) | null = null;

  const canExpand = $derived(Boolean(provider && repoPath));
  const repoFilter = $derived.by(() => {
    if (!provider || !repoPath) return "";
    const host = resolvedPlatformHost(provider, platformHost);
    return `${canonicalProvider(provider)}|${host}/${repoPath}`;
  });
  const loaded = $derived(loadedRepoFilter !== "" && loadedRepoFilter === repoFilter);
  const repoPulls = $derived(loaded ? pulls : []);
  const currentError = $derived(loadError?.repo === repoFilter ? loadError.message : null);
  const queueBranch = $derived(entry?.branch || removal?.branch || baseBranch || "");

  // The state badge already reads Queued, as the provider's header does, so
  // this chip adds only the position. The entry's queue state stays in the
  // tooltip: the provider's header does not show it, and a queue that rejects
  // an entry removes it, which the removal chip below shows.
  const entryTitle = $derived.by(() => {
    if (!entry) return "";
    const description = mergeQueueEntryDescription(entry);
    if (entry.state.trim().toLowerCase() === "queued") return description;
    return `Queue state: ${mergeQueueState(entry.state).label}. ${description}`;
  });
  const removalTitle = $derived(removal ? mergeQueueRemovalDescription(removal) : undefined);

  const group = $derived.by(() => {
    const groups = groupMergeQueues(repoPulls);
    if (queueBranch) {
      return groups.find((candidate) => candidate.branch === queueBranch);
    }
    if (number !== undefined) {
      const byNumber = groups.find(
        (candidate) =>
          candidate.entries.some((pr) => pr.Number === number) ||
          candidate.removals.some((pr) => pr.Number === number),
      );
      if (byNumber) return byNumber;
    }
    return groups.length === 1 ? groups[0] : undefined;
  });

  const displayBranch = $derived(group?.branch || queueBranch);
  const providerURL = $derived.by(() => {
    if (group?.providerURL) return group.providerURL;
    if (!pullURL || !displayBranch) return undefined;
    const match = pullURL.match(/^(https?:\/\/.+)\/pull\/\d+\/?$/);
    return match ? `${match[1]}/queue/${encodeURIComponent(displayBranch)}` : undefined;
  });
  const summary = $derived.by(() => {
    if (!loaded || !group) return "";
    const parts = [`${group.entries.length} queued`];
    if (group.removals.length > 0) parts.push(`${group.removals.length} removed`);
    return parts.join(" · ");
  });
  const panelLabel = $derived(displayBranch ? `${displayBranch} merge queue` : "Merge queue");

  const refreshKey = $derived(
    JSON.stringify([
      repoFilter,
      queueBranch,
      entry?.position ?? null,
      entry?.state ?? null,
      entry?.observed_at ?? null,
      removal?.removed_at ?? null,
      removal?.reason ?? null,
    ]),
  );

  function readErrorMessage(failure: ReadError): string {
    return failure._tag === "ApiProblemError"
      ? apiErrorMessage(failure.problem, "Could not load merge queue.")
      : "Could not reach Forge to load merge queue.";
  }

  function listQueuedPulls(requestedRepo: string) {
    return executeGeneratedApiRequest("GET /pulls merge queue", (client, signal) =>
      client.PullRequestsService.listPulls(
        { state: "open", attributes: "merge_queue", repo: requestedRepo },
        { signal },
      ),
    ).pipe(
      retryIdempotentRead,
      Effect.map((result) => result ?? []),
    );
  }

  $effect(() => {
    const isExpanded = canExpand && expanded;
    if (!isExpanded) return;
    const lifecycle = untrack(() =>
      runtime.runCommand(
        Effect.scoped(
          Effect.gen(function* () {
            const reads = yield* makeLatestSharedRead<PullRequest[], ReadError, AppServices>();
            const triggerRead = (requestedRepo: string): void => {
              if (!requestedRepo) return;
              runtime.runCommand(
                reads.read(requestedRepo, listQueuedPulls(requestedRepo)).pipe(
                  Effect.match({
                    onSuccess: (result) => {
                      if (requestedRepo !== repoFilter) return;
                      pulls = result;
                      loadedRepoFilter = requestedRepo;
                      loadError = null;
                    },
                    onFailure: (failure) => {
                      if (requestedRepo !== repoFilter) return;
                      loadError = { repo: requestedRepo, message: readErrorMessage(failure) };
                    },
                  }),
                ),
                {
                  operation: "merge-queue-chip.read",
                  safeContext: { surface: "merge-queue-chip", repo: requestedRepo },
                  onFailure: () => undefined,
                },
              );
            };
            yield* Effect.acquireRelease(
              Effect.sync(() => {
                readQueue = triggerRead;
                const unsubEvents = stores.events?.subscribeWorkspaceEvents?.((event) => {
                  if (event.type === "data_changed" || event.type === "open") {
                    triggerRead(repoFilter);
                  }
                });
                const unsubSync = stores.sync?.subscribeSyncComplete?.(() => {
                  triggerRead(repoFilter);
                });
                return () => {
                  unsubEvents?.();
                  unsubSync?.();
                  readQueue = null;
                };
              }),
              (cleanup) => Effect.sync(cleanup),
            );
            yield* Effect.never;
          }),
        ),
        {
          operation: "merge-queue-chip.lifecycle",
          safeContext: { surface: "merge-queue-chip" },
          onFailure: () => undefined,
        },
      ),
    );
    return () => {
      lifecycle.interrupt();
    };
  });

  $effect(() => {
    const currentRepo = repoFilter;
    const currentRefreshKey = refreshKey;
    const isExpanded = canExpand && expanded;
    if (!isExpanded) {
      lastFetchedKey = "";
      return;
    }
    untrack(() => {
      if (loadedRepoFilter !== currentRepo || lastFetchedKey !== currentRefreshKey) {
        lastFetchedKey = currentRefreshKey;
        readQueue?.(currentRepo);
      }
    });
  });

  function toggleExpanded(): void {
    const next = !expanded;
    if (ontoggle) {
      ontoggle(next);
      return;
    }
    expanded = next;
  }

  function routeRefFor(pr: PullRequest): PullRequestRouteRef {
    return {
      provider: pr.repo.provider,
      platformHost: pr.repo.platform_host,
      repositoryKey: repositoryKeyFromWire(pr.repo),
      owner: pr.repo.owner,
      name: pr.repo.name,
      repoPath: pr.repo.repo_path,
      number: pr.Number,
    };
  }

  function handleMemberClick(event: MouseEvent, pr: PullRequest): void {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    if (pr.Number === number) return;
    const ref = routeRefFor(pr);
    if (onmembernavigate?.(ref) === true) return;
    navigate(buildPullRequestRoute(ref));
  }

  function handleAllQueuesClick(event: MouseEvent): void {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    navigate(buildMergeQueuesRoute());
  }

  function authorLabel(pr: PullRequest): string {
    return pr.AuthorDisplayName || pr.Author;
  }
</script>

{#snippet chevron()}
  <ChevronDownIcon
    class={["chip-chevron", expanded && "chip-chevron--open"].filter(Boolean).join(" ")}
    size={12}
    strokeWidth={2.4}
    aria-hidden="true"
  />
{/snippet}

{#snippet queuePanel()}
  <div class="merge-queue-collapse">
    <div
      class="merge-queue-panel"
      role="region"
      aria-label={panelLabel}
      {@attach overlayScrollbars({ axis: "both" })}
    >
      <div class="merge-queue-panel__header">
        <span class="merge-queue-panel__heading">
          {#if displayBranch}
            <code class="merge-queue-panel__branch">{displayBranch}</code>
          {/if}
          {#if summary}
            <span class="merge-queue-panel__summary">{summary}</span>
          {/if}
        </span>
        <span class="merge-queue-panel__links">
          <a
            class="merge-queue-panel__all-link"
            href={withBasePath(buildMergeQueuesRoute())}
            onclick={handleAllQueuesClick}
          >
            All queues
          </a>
          {#if providerURL}
            <a
              class="merge-queue-panel__provider-link"
              href={providerURL}
              target="_blank"
              rel="noopener noreferrer"
              title="Open this merge queue on GitHub"
              aria-label="Open this merge queue on GitHub"
            >
              <ExternalLinkIcon size={12} strokeWidth={2} aria-hidden="true" />
            </a>
          {/if}
        </span>
      </div>

      {#if loaded && currentError !== null}
        <p class="merge-queue-panel__error" role="alert">{currentError}</p>
      {/if}

      {#if !loaded && currentError === null}
        <div class="merge-queue-panel__state" role="status">
          <Spinner size={14} />Loading merge queue
        </div>
      {:else if !loaded && currentError !== null}
        <div class="merge-queue-panel__state" role="alert">
          <span>{currentError}</span>
          <Button size="sm" onclick={() => readQueue?.(repoFilter)}>Retry</Button>
        </div>
      {:else if !group || (group.entries.length === 0 && group.removals.length === 0)}
        <div class="merge-queue-panel__state">No pull requests in this merge queue</div>
      {:else}
        {#if group.entries.length > 0}
          <ol class="merge-queue-panel__rows" aria-label="Queued pull requests">
            {#each group.entries as pr (pr.ID)}
              {@const itemEntry = pr.merge_queue!}
              {@const state = mergeQueueState(itemEntry.state)}
              {@const isCurrent = pr.Number === number}
              <li>
                <a
                  class={["merge-queue-panel__row", isCurrent && "merge-queue-panel__row--current"]}
                  aria-current={isCurrent ? "true" : undefined}
                  href={withBasePath(buildPullRequestRoute(routeRefFor(pr)))}
                  title={mergeQueueEntryDescription(itemEntry)}
                  onclick={(event) => handleMemberClick(event, pr)}
                >
                  <span
                    class="merge-queue-panel__position"
                    title={hasMergeQueuePosition(itemEntry)
                      ? undefined
                      : "The queue has not reported a position yet"}
                  >
                    {hasMergeQueuePosition(itemEntry) ? itemEntry.position : "–"}
                  </span>
                  <span class="merge-queue-panel__item">
                    <span class="merge-queue-panel__line">
                      <span class="merge-queue-panel__pr-number">#{pr.Number}</span>
                      <span class="merge-queue-panel__pr-title">{pr.Title}</span>
                    </span>
                    <span class="merge-queue-panel__line merge-queue-panel__line--meta">
                      <Chip size="sm" tone={state.tone}>{state.label}</Chip>
                      <span class="merge-queue-panel__meta">
                        {authorLabel(pr)} ·
                        <time
                          datetime={itemEntry.enqueued_at}
                          title={localDateTimeLabel(itemEntry.enqueued_at)}
                        >{formatRelativeTime(itemEntry.enqueued_at)}</time>
                        {#if itemEntry.estimated_time_to_merge_seconds !== undefined && itemEntry.estimated_time_to_merge_seconds > 0}
                          · merges in {formatMergeQueueEta(itemEntry.estimated_time_to_merge_seconds)}
                        {/if}
                      </span>
                      <span class="merge-queue-panel__status">
                        <PullStatusIcons {pr} showMergeQueue={false} />
                      </span>
                    </span>
                  </span>
                </a>
              </li>
            {/each}
          </ol>
        {/if}

        {#if group.removals.length > 0}
          <h3 class="merge-queue-panel__section-title">Removed without merging</h3>
          <ul class="merge-queue-panel__rows" aria-label="Removed pull requests">
            {#each group.removals as pr (pr.ID)}
              {@const itemRemoval = pr.merge_queue_removal!}
              {@const isCurrent = pr.Number === number}
              <li>
                <a
                  class={["merge-queue-panel__row", isCurrent && "merge-queue-panel__row--current"]}
                  aria-current={isCurrent ? "true" : undefined}
                  href={withBasePath(buildPullRequestRoute(routeRefFor(pr)))}
                  title={mergeQueueRemovalDescription(itemRemoval)}
                  onclick={(event) => handleMemberClick(event, pr)}
                >
                  <span class="merge-queue-panel__position" aria-hidden="true"></span>
                  <span class="merge-queue-panel__item">
                    <span class="merge-queue-panel__line">
                      <span class="merge-queue-panel__pr-number">#{pr.Number}</span>
                      <span class="merge-queue-panel__pr-title">{pr.Title}</span>
                    </span>
                    <span class="merge-queue-panel__line merge-queue-panel__line--meta">
                      <Chip size="sm" tone="danger">{mergeQueueRemovalReason(itemRemoval)}</Chip>
                      <span class="merge-queue-panel__meta">
                        {authorLabel(pr)} ·
                        <time
                          datetime={itemRemoval.removed_at}
                          title={localDateTimeLabel(itemRemoval.removed_at)}
                        >{formatRelativeTime(itemRemoval.removed_at)}</time>
                        {#if itemRemoval.failed_checks && itemRemoval.failed_checks.length > 0}
                          · {itemRemoval.failed_checks.map((check) => check.name).join(", ")}
                        {/if}
                      </span>
                      <span class="merge-queue-panel__status">
                        <PullStatusIcons {pr} showMergeQueue={false} />
                      </span>
                    </span>
                  </span>
                </a>
              </li>
            {/each}
          </ul>
        {/if}
      {/if}
    </div>
  </div>
{/snippet}

{#if entry}
  {#if hasMergeQueuePosition(entry)}
    <div class="merge-queue-status">
      <Chip
        size="sm"
        tone="muted"
        class="merge-queue-chip"
        dataTestid="merge-queue-chip"
        interactive={canExpand}
        expanded={canExpand ? expanded : undefined}
        onclick={canExpand ? toggleExpanded : undefined}
        title={entryTitle}
        trailing={canExpand ? chevron : undefined}
      >
        #{entry.position} in queue
      </Chip>
      {#if canExpand && expanded}
        {@render queuePanel()}
      {/if}
    </div>
  {/if}
{:else if removal}
  <div class="merge-queue-status">
    <Chip
      size="sm"
      tone="danger"
      class="merge-queue-chip"
      dataTestid="merge-queue-chip"
      interactive={canExpand}
      expanded={canExpand ? expanded : undefined}
      onclick={canExpand ? toggleExpanded : undefined}
      title={removalTitle}
      trailing={canExpand ? chevron : undefined}
    >
      Removed from queue
    </Chip>
    {#if canExpand && expanded}
      {@render queuePanel()}
    {/if}
  </div>
{/if}

<style>
  .merge-queue-status {
    display: contents;
  }

  :global(.chip-chevron) {
    flex-shrink: 0;
    vertical-align: middle;
    transition: transform 0.15s;
  }

  :global(.chip-chevron--open) {
    transform: rotate(180deg);
  }

  /* Full-width row in the wrapping chips-row: order pushes the panel
   * below every chip, matching StackStatus and MergeWarningsChip. */
  .merge-queue-collapse {
    order: 999;
    flex-basis: 100%;
    width: 100%;
    min-width: 0;
    margin-top: 4px;
  }

  .merge-queue-panel {
    display: flex;
    flex-direction: column;
    width: 100%;
    background: var(--bg-inset);
    border: 1px solid var(--border-muted);
    border-radius: var(--radius-md);
    overflow: auto;
    flex-shrink: 0;
    max-height: min(430px, 60vh);
  }

  .merge-queue-panel__header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-2);
    padding: 7px 12px 6px;
    border-bottom: 1px solid var(--border-muted);
    font-size: var(--font-size-2xs);
    color: var(--text-muted);
  }

  .merge-queue-panel__heading {
    display: inline-flex;
    align-items: center;
    gap: var(--space-2);
    min-width: 0;
  }

  .merge-queue-panel__branch {
    flex: none;
    padding: 0 5px;
    border-radius: var(--radius-sm);
    background: var(--bg-surface);
    color: var(--text-secondary);
    font-family: var(--font-mono);
    font-size: var(--font-size-xs);
    font-weight: 500;
  }

  .merge-queue-panel__summary {
    font-weight: 600;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  }

  .merge-queue-panel__links {
    display: inline-flex;
    align-items: center;
    gap: var(--space-2);
    flex-shrink: 0;
  }

  .merge-queue-panel__all-link {
    color: var(--text-secondary);
    font-size: var(--font-size-xs);
    font-weight: 500;
    text-decoration: none;
    white-space: nowrap;
  }

  .merge-queue-panel__all-link:hover {
    color: var(--text-primary);
    text-decoration: underline;
  }

  .merge-queue-panel__provider-link {
    display: inline-flex;
    color: var(--text-muted);
  }

  .merge-queue-panel__provider-link:hover {
    color: var(--text-primary);
  }

  .merge-queue-panel__state {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: var(--space-2);
    padding: var(--space-4) var(--space-3);
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }

  .merge-queue-panel__error {
    margin: 0;
    padding: var(--space-2) var(--space-3);
    border-bottom: 1px solid var(--border-muted);
    color: var(--accent-red);
    font-size: var(--font-size-xs);
  }

  .merge-queue-panel__rows {
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .merge-queue-panel__row {
    display: grid;
    grid-template-columns: 18px minmax(0, 1fr);
    gap: var(--space-2);
    align-items: start;
    padding: 6px 12px;
    color: var(--text-primary);
    text-decoration: none;
  }

  .merge-queue-panel__row:hover {
    background: var(--bg-surface-hover);
  }

  .merge-queue-panel__row--current,
  .merge-queue-panel__row--current:hover {
    background: color-mix(in srgb, var(--accent-blue) 13%, transparent);
  }

  .merge-queue-panel__position {
    padding-top: 1px;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
    font-variant-numeric: tabular-nums;
    font-weight: 600;
    text-align: right;
  }

  .merge-queue-panel__item {
    display: flex;
    flex-direction: column;
    gap: var(--space-1);
    min-width: 0;
  }

  .merge-queue-panel__line {
    display: flex;
    align-items: center;
    gap: var(--space-2);
    min-width: 0;
  }

  .merge-queue-panel__line--meta {
    flex-wrap: wrap;
  }

  .merge-queue-panel__pr-number {
    flex: none;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
    font-variant-numeric: tabular-nums;
  }

  .merge-queue-panel__pr-title {
    overflow: hidden;
    font-size: var(--font-size-sm);
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .merge-queue-panel__row:hover .merge-queue-panel__pr-title {
    color: var(--accent-blue);
  }

  .merge-queue-panel__row--current .merge-queue-panel__pr-title {
    font-weight: 600;
  }

  .merge-queue-panel__meta {
    flex: 1 1 0;
    overflow: hidden;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .merge-queue-panel__status {
    display: inline-flex;
    flex: 0 1 auto;
    flex-wrap: wrap;
    align-items: center;
    justify-content: flex-end;
    gap: var(--space-2);
    min-width: 0;
    margin-inline-start: auto;
  }

  .merge-queue-panel__section-title {
    margin: 0;
    padding: var(--space-2) 12px 0;
    border-top: 1px solid var(--border-muted);
    color: var(--text-muted);
    font-size: var(--font-size-xs);
    font-weight: 600;
    letter-spacing: var(--letter-spacing-label, 0.04em);
    text-transform: var(--label-transform, uppercase);
  }
</style>
