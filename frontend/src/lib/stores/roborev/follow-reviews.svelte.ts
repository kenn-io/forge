import { untrack } from "svelte";
import type { AppRuntime } from "../../app/runtime.js";
import type * as RoborevModels from "../../api/roborev/generated/models/index.js";
import { isActiveStatus, selectedJobRow } from "../../utils/roborev-panel.js";
import type { createJobsStore } from "./jobs.svelte.js";
import type { createReviewStore } from "./review.svelte.js";

export interface FollowRoborevReviewsOptions {
  runtime: AppRuntime;
  jobs: ReturnType<typeof createJobsStore>;
  review: ReturnType<typeof createReviewStore>;
  owner: string;
  baseUrl: string;
  /** The jobs on screen; the daemon is watched only while one can still change. */
  listedJobs: () => ReadonlyArray<RoborevModels.ReviewJob>;
  isRefreshing: () => boolean;
  /** Counts refreshes of the job list, each of which reads the selected review again. */
  refreshCount: () => number;
}

/** Keeps listed local reviews and the selected one current. Call while a component initializes. */
export function followRoborevReviews(opts: FollowRoborevReviewsOptions): void {
  const { runtime, jobs, review, owner, baseUrl } = opts;

  // Load a newly selected review, and reload it when its row's status changes so a finished
  // review replaces the pending one. A row leaving the list counts only while its job was active,
  // and a status change during a refresh waits for the refresh's own reload.
  let loaded: { id: number; status: string | undefined; refresh: number } | undefined;
  $effect(() => {
    const id = jobs.getSelectedJobId();
    const status = selectedJobRow(jobs)?.status;
    const refresh = opts.refreshCount();
    const refreshing = opts.isRefreshing();
    if (id === undefined) {
      loaded = undefined;
      return;
    }
    const unchanged = status === loaded?.status || (status === undefined && !isActiveStatus(loaded?.status));
    if (loaded?.id === id && loaded.refresh === refresh && (refreshing || unchanged)) return;
    loaded = { id, status, refresh };
    // No teardown: the workflow replaces an earlier load, and deselecting stops it.
    untrack(() =>
      runtime.runCommand(review.loadReviewEffect(id), {
        operation: "load selected local review",
        safeContext: { owner, jobId: id },
        onFailure: () => {},
      }),
    );
  });

  // Listen to the daemon only while a listed job can still change.
  const hasActiveJob = $derived(opts.listedJobs().some((job) => isActiveStatus(job.status)));
  $effect(() => {
    if (!hasActiveJob) return;
    const lease = untrack(() => jobs.connectEventStream(baseUrl));
    return () => jobs.disconnectEventStream(lease);
  });
}
