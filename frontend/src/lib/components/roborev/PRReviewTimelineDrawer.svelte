<script lang="ts">
  import ExternalLinkIcon from "@lucide/svelte/icons/external-link";
  import { BottomDock, Chip } from "@kenn-io/kit-ui";
  import { untrack } from "svelte";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import type { PRRoborevTimeline } from "../../stores/roborev/pr-timeline.svelte.js";
  import { followRoborevReviews } from "../../stores/roborev/follow-reviews.svelte.js";
  import SidebarStoreScope from "../workspace/SidebarStoreScope.svelte";
  import ReviewContent from "./ReviewContent.svelte";
  import ReviewDrawer from "./ReviewDrawer.svelte";
  import type { PREvent } from "../../api/types.js";
  import {
    findProviderEntry,
    localReviewEntry,
    roborevVerdictLabel,
    roborevVerdictTone,
  } from "./pr-review-timeline.js";

  interface Props {
    timeline: PRRoborevTimeline;
    events: ReadonlyArray<PREvent>;
    headSha: string;
  }

  let { timeline, events, headSha }: Props = $props();
  const runtime = getAppRuntime();
  let drawerTab = $state<"review" | "log" | "prompt">("review");
  const providerEntry = $derived.by(() => {
    const key = timeline.getOpenProviderKey();
    return key === null ? null : findProviderEntry(events, headSha, key);
  });

  $effect(() => {
    timeline.review.setSelectedJobId(timeline.getSelectedJobId());
    drawerTab = "review";
  });
  // This stays mounted while the panel is closed, so an open drawer keeps following its review.
  untrack(() => followRoborevReviews({
    runtime,
    jobs: timeline.jobs,
    review: timeline.review,
    owner: timeline.owner,
    baseUrl: timeline.baseUrl,
    // Fix and task jobs are not on the timeline, so they are not worth watching.
    listedJobs: () => timeline.getWatchedJobs().filter((job) => localReviewEntry(job, "") !== null),
    isRefreshing: () => timeline.isLoading(),
    refreshCount: () => timeline.getRefreshCount(),
  }));
</script>

<SidebarStoreScope stores={timeline.stores}>
  <ReviewDrawer activeTab={drawerTab} />
  <BottomDock
    open={providerEntry !== null}
    onclose={() => timeline.closeProvider()}
    ariaLabel="Review details"
    initialHeight="50vh"
    minHeight="200px"
    maxHeight="80vh"
    closeTitle="Close review details"
    closeAriaLabel="Close review details"
  >
    {#snippet header()}
      {#if providerEntry}
        <div class="provider-review-header">
          {#if !providerEntry.verdictStated}
            <Chip size="sm" tone={roborevVerdictTone(providerEntry)}>{roborevVerdictLabel(providerEntry)}</Chip>
          {/if}
          <span class="provider-review-author">{providerEntry.author}</span>
          {#if providerEntry.url}
            <a class="provider-review-link" href={providerEntry.url} target="_blank" rel="noopener noreferrer">
              Comment
              <ExternalLinkIcon size={12} strokeWidth={2} aria-hidden="true" />
            </a>
          {/if}
        </div>
      {/if}
    {/snippet}
    {#if providerEntry}
      <ReviewContent output={providerEntry.body} />
    {/if}
  </BottomDock>
</SidebarStoreScope>

<style>
  .provider-review-header {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    min-width: 0;
    font-size: var(--font-size-sm);
  }

  .provider-review-author {
    color: var(--text-muted);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .provider-review-link {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    margin-left: auto;
    color: var(--accent-blue);
    text-decoration: none;
  }

  .provider-review-link:hover {
    text-decoration: underline;
  }
</style>
