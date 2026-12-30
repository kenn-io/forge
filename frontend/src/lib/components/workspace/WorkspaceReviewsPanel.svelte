<script lang="ts">
  import { Button, EmptyState, Spinner } from "@kenn-io/kit-ui";
  import { Effect } from "effect";
  import { onDestroy, untrack } from "svelte";
  import { getStores } from "../../context.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { createRoborevClient } from "../../api/roborev/client.js";
  import { createDaemonStore } from "../../stores/roborev/daemon.svelte.js";
  import { createJobsStore } from "../../stores/roborev/jobs.svelte.js";
  import { createReviewStore } from "../../stores/roborev/review.svelte.js";
  import { followRoborevReviews } from "../../stores/roborev/follow-reviews.svelte.js";
  import { createLogStore } from "../../stores/roborev/log.svelte.js";
  import { isActiveStatus } from "../../utils/roborev-panel.js";
  import { showFlash } from "../../stores/flash.svelte.js";
  import { loadReviewWorkspace, resolveRoborevRepoRoot } from "../../stores/roborev/resolve-repo.js";
  import { makeRoborevOwner, RoborevWorkflow } from "../../stores/roborev/roborev-workflow.js";
  import SidebarStoreScope from "./SidebarStoreScope.svelte";
  import FilterBar from "../roborev/FilterBar.svelte";
  import DaemonStatus from "../roborev/DaemonStatus.svelte";
  import JobTable from "../roborev/JobTable.svelte";
  import ReviewDrawer from "../roborev/ReviewDrawer.svelte";

  let {
    workspaceID,
    worktreePath,
    workspaceRefreshToken,
    roborevBaseUrl,
    disabled = false,
  }: {
    workspaceID: string;
    worktreePath: string;
    workspaceRefreshToken: number;
    roborevBaseUrl: string;
    disabled?: boolean;
  } = $props();

  const runtime = getAppRuntime();
  // The parent keys this panel by workspace and repository.
  const client = createRoborevClient(untrack(() => roborevBaseUrl));
  const owner = makeRoborevOwner(untrack(() => `workspace-reviews:${workspaceID}`));
  const onError = (message: string) => {
    showFlash(message, { tone: "danger" });
  };
  const jobs = createJobsStore({ client, runtime, owner, onError });
  const review = createReviewStore({ client, runtime, owner, onError, onClosedChanged: () => jobs.loadJobs() });
  const log = createLogStore({ runtime, baseUrl: untrack(() => roborevBaseUrl), onError });
  const daemon = createDaemonStore({ client, runtime });
  const stores = { ...getStores(), roborevJobs: jobs, roborevReview: review, roborevLog: log, roborevDaemon: daemon };

  let manualFilter = false;
  let repositorySelected = $state(false);
  let resolutionError = $state<string | null>(null);
  let loading = $state(true);
  let refreshToken = $state(0);
  let drawerTab = $state<"review" | "log" | "prompt">("review");

  function refresh(): void {
    refreshToken += 1;
  }

  // Recheck the checkout on workspace changes, without polling the daemon.
  $effect(() => {
    void refreshToken;
    const requestedPath = worktreePath;
    void workspaceRefreshToken;
    const id = workspaceID;
    const execution = untrack(() =>
      runtime.runCommand(
        Effect.gen(function* () {
          yield* Effect.sync(() => {
            loading = true;
            resolutionError = null;
          });
          yield* daemon.refreshEffect;
          if (!daemon.isAvailable()) return;
          const workspace = manualFilter ? undefined : yield* loadReviewWorkspace(id);
          const branch = workspace?.changes?.branch ?? workspace?.git_head_ref;
          if (!repositorySelected) {
            if (!requestedPath) return;
            const rootPath = yield* resolveRoborevRepoRoot(client, requestedPath);
            if (!rootPath) return;
            yield* Effect.sync(() => {
              repositorySelected = true;
              jobs.setRepoBranchFilter(rootPath, branch);
            });
          } else if (!manualFilter) {
            jobs.setRepoBranchFilter(jobs.getFilterRepo(), branch);
          }
          yield* jobs.loadJobsEffect();
          // Refresh reads the selected review again once loading ends, whatever its status.
          yield* Effect.sync(rereadSelectedReview);
        }).pipe(
          Effect.catch(() =>
            Effect.sync(() => {
              // Keep reviews already on screen when a later refresh fails.
              if (repositorySelected) onError("Failed to load local reviews");
              else resolutionError = "Failed to load local reviews";
            }),
          ),
          Effect.ensuring(
            Effect.sync(() => {
              loading = false;
            }),
          ),
        ),
        { operation: "refresh workspace local reviews", safeContext: { owner }, onFailure: () => {} },
      ),
    );
    return execution.interrupt;
  });

  $effect(() => {
    const id = jobs.getSelectedJobId();
    review.setSelectedJobId(id);
    drawerTab = "review";
  });

  const rereadSelectedReview = followRoborevReviews({
    runtime,
    jobs,
    review,
    owner,
    baseUrl: untrack(() => roborevBaseUrl),
    listedJobs: () => jobs.getVisibleJobs(),
    isRefreshing: () => loading,
  });

  const activeJobs = $derived(
    jobs
      .getVisibleJobs()
      .filter((job) => isActiveStatus(job.status))
      .map((job) => `${job.id}:${job.status}`)
      .join(),
  );
  // The header's worker count comes from the daemon's status, not the job list.
  $effect(() => {
    void activeJobs;
    untrack(() => {
      if (daemon.isAvailable()) daemon.loadStatus();
    });
  });

  onDestroy(() => {
    jobs.dispose();
    runtime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* RoborevWorkflow;
        yield* workflow.stop(owner);
      }),
      { operation: "stop workspace local reviews", safeContext: { owner }, onFailure: () => {} },
    );
  });
</script>

<SidebarStoreScope {stores}>
  <div class="sidebar-reviews" inert={disabled}>
    <div class="sidebar-reviews-header">
      <Button size="sm" onclick={refresh} disabled={disabled || loading} ariaLabel="Refresh local reviews">
        Refresh
      </Button>
      <DaemonStatus onRetry={refresh} />
      {#if daemon.isAvailable()}
        <FilterBar
          disabled={disabled || (loading && !repositorySelected)}
          onRepositoryChange={() => {
            manualFilter = true;
            repositorySelected = true;
            resolutionError = null;
          }}
        />
      {/if}
    </div>
    {#if loading && !repositorySelected}
      <div class="loading-placeholder">
        <Spinner size={14} label="Loading local reviews" /> Loading local reviews...
      </div>
    {:else if !daemon.isAvailable()}
      <EmptyState title="Roborev daemon not reachable" description={daemon.getEndpoint()} />
    {:else if resolutionError}
      <EmptyState title={resolutionError} />
    {:else if !repositorySelected}
      <EmptyState title="No reviews for this worktree" description="Choose a repository to view its local reviews." />
    {:else}
      <div class="sidebar-reviews-body">
        <div class="sidebar-reviews-table"><JobTable /></div>
        <ReviewDrawer activeTab={drawerTab} />
      </div>
    {/if}
  </div>
</SidebarStoreScope>

<style>
  .sidebar-reviews,
  .sidebar-reviews-body,
  .sidebar-reviews-table {
    display: flex;
    flex-direction: column;
    flex: 1;
    min-height: 0;
    overflow: hidden;
  }
  .sidebar-reviews-header {
    flex-shrink: 0;
  }
  .loading-placeholder {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: var(--space-3);
    padding: var(--space-8) var(--space-6);
    color: var(--text-muted);
    font-size: var(--font-size-md);
  }
</style>
