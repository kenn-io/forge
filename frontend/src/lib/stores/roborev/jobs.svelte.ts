import * as roborevAPI from "../../api/roborev/generated/client.js";
import { sharedStoredText } from "../../utils/stored-text.js";
import { Effect, Exit, Fiber, Option, Ref } from "effect";
import type { AppRuntime } from "../../app/runtime.js";
import { executeRoborevRequest, type RoborevClient, RoborevStreamError } from "../../api/roborev/client.js";
import type * as RoborevModels from "../../api/roborev/generated/models/index.js";
import { isPanelParent, panelCostUsd, panelElapsedStart } from "../../utils/roborev-panel.js";
import {
  makeRoborevOwner,
  RoborevMutationError,
  roborevMutationFailureMessage,
  RoborevResponseError,
  RoborevWorkflow,
} from "./roborev-workflow.js";

type ReviewJob = RoborevModels.ReviewJob;
type JobStats = RoborevModels.JobStats;
type CancelJobResponse = RoborevModels.CancelJobOutputBody;
type RerunJobResponse = RoborevModels.RerunJobOutputBody;
type ListJobsQuery = NonNullable<RoborevModels.ListJobsParams>;

export interface JobsStoreOptions {
  client: RoborevClient;
  runtime: AppRuntime;
  owner: string;
  onError?: (msg: string) => void;
  /**
   * Fixed list query fields. A store with them lists exactly what its owner
   * asks for and ignores the shared list preferences (hide closed, show
   * auto-design), which would otherwise drop closed reviews from a history.
   */
  listQuery?: Pick<ListJobsQuery, "limit" | "include_findings" | "omit_prompt" | "hide_classify_jobs">;
}

export interface JobStatusCounts {
  queued: number;
  running: number;
  done: number;
  failed: number;
}

interface JobsAuthority {
  readonly jobs: ReadonlyArray<ReviewJob>;
  readonly hasMore: boolean;
  readonly stats: JobStats;
  readonly filteredStatusCounts: Option.Option<JobStatusCounts>;
  readonly countScope: string;
  readonly queryScope: string;
}

type SortColumn = "id" | "repo" | "status" | "verdict" | "agent" | "elapsed" | "cost" | "job_type" | "enqueued_at";
type SortDirection = "asc" | "desc";
type StringFilterKey = "repo" | "branch" | "status" | "search" | "jobType";
type BooleanFilterKey = "hideClosed" | "showAutoDesign";
type FilterKey = StringFilterKey | BooleanFilterKey;

const HIDE_CLOSED_STORAGE_KEY = "kenn-forge:roborev:hideClosed";
const SHOW_AUTO_DESIGN_STORAGE_KEY = "kenn-forge:roborev:showAutoDesign";
const booleanFilterPreferences = $state<Record<BooleanFilterKey, boolean>>({
  hideClosed: false,
  showAutoDesign: false,
});
const booleanFilterSubscribers = new Map<symbol, () => void>();

function readBooleanPreference(key: string): boolean {
  return sharedStoredText(key).read() === "1";
}

function writeBooleanPreference(key: string, value: boolean): void {
  sharedStoredText(key).write(value ? "1" : "0");
}

function notifyBooleanFilterSubscribers(origin?: symbol): void {
  for (const [owner, refresh] of booleanFilterSubscribers) {
    if (owner !== origin) refresh();
  }
}

function hydrateBooleanFilterPreferences(): void {
  const hideClosed = readBooleanPreference(HIDE_CLOSED_STORAGE_KEY);
  const showAutoDesign = readBooleanPreference(SHOW_AUTO_DESIGN_STORAGE_KEY);
  if (
    hideClosed === booleanFilterPreferences.hideClosed &&
    showAutoDesign === booleanFilterPreferences.showAutoDesign
  ) {
    return;
  }
  booleanFilterPreferences.hideClosed = hideClosed;
  booleanFilterPreferences.showAutoDesign = showAutoDesign;
  notifyBooleanFilterSubscribers();
}

function setBooleanFilterPreference(key: BooleanFilterKey, value: boolean, origin: symbol): void {
  booleanFilterPreferences[key] = value;
  writeBooleanPreference(key === "hideClosed" ? HIDE_CLOSED_STORAGE_KEY : SHOW_AUTO_DESIGN_STORAGE_KEY, value);
  notifyBooleanFilterSubscribers(origin);
}

// Loads share one request slot and the newest wins it, so a background load waits its turn
// instead of cancelling one the user asked for.
const builtWhenIdle = <A>(wait: boolean, busy: () => boolean, build: () => A) =>
  Effect.gen(function* () {
    while (wait && busy()) yield* Effect.sleep("50 millis");
    return build();
  });

export function createJobsStore(opts: JobsStoreOptions) {
  const client = opts.client;
  const filterOwner = Symbol(opts.owner);
  let disposed = false;

  if (booleanFilterSubscribers.size === 0) hydrateBooleanFilterPreferences();

  // State
  let jobs = $state<ReviewJob[]>([]);
  let loading = $state(false);
  let hasMore = $state(false);
  let stats = $state<JobStats>({ done: 0, closed: 0, open: 0 });
  let filteredStatusCounts = $state<JobStatusCounts | undefined>(undefined);
  let filteredStatusCountsScope: string | undefined;
  let storeError = $state<string | null>(null);
  let selectedJobId = $state<number | undefined>(undefined);
  let highlightedJobId = $state<number | undefined>(undefined);

  // Filters
  let filterRepo = $state<string | undefined>(undefined);
  let filterBranch = $state<string | undefined>(undefined);
  let filterStatus = $state<string | undefined>(undefined);
  let filterSearch = $state<string | undefined>(undefined);
  let filterJobType = $state<string | undefined>(undefined);

  // Sorting (client-side)
  let sortColumn = $state<SortColumn>("id");
  let sortDirection = $state<SortDirection>("desc");

  // Panel expansion, keyed by panel_run_uuid. Member lists are cached per
  // run and refreshed alongside the listing so SSE-driven reloads keep
  // expanded panels live.
  let expandedPanels = $state<Record<string, boolean>>({});
  let panelMembers = $state<Record<string, ReviewJob[]>>({});
  let panelMemberErrors = $state<Record<string, string>>({});
  let loadingMembers = $state<Record<string, boolean>>({});
  let interestedPanelRun: string | undefined = undefined;

  // Roborev streams newline-delimited JSON, not server-sent events.
  let eventStreamConnected = $state(false);
  let activeEventOwner: string | undefined;

  function buildQuery(): ListJobsQuery {
    const fixed = opts.listQuery;
    const q: ListJobsQuery = fixed ? { ...fixed } : { limit: 50 };
    if (filterRepo) q.repo = [filterRepo];
    if (filterBranch) q.branch = filterBranch;
    if (filterStatus) q.status = filterStatus;
    if (filterSearch) q.git_ref = filterSearch;
    if (!fixed && booleanFilterPreferences.hideClosed) q.closed = "false";
    if (filterJobType) q.job_type = filterJobType;
    if (!fixed && !booleanFilterPreferences.showAutoDesign) q.hide_classify_jobs = "true";
    return q;
  }

  function queryHasActiveFilters(query: ListJobsQuery): boolean {
    return Boolean(
      query.repo ||
      query.branch ||
      query.status ||
      query.git_ref ||
      query.closed ||
      query.job_type ||
      query.hide_classify_jobs,
    );
  }

  function hasActiveFilters(): boolean {
    return queryHasActiveFilters(buildQuery());
  }

  function countJobsByStatus(filteredJobs: ReviewJob[]): JobStatusCounts {
    const counts: JobStatusCounts = { queued: 0, running: 0, done: 0, failed: 0 };
    for (const job of filteredJobs) {
      if (job.status === "queued") counts.queued += 1;
      else if (job.status === "running") counts.running += 1;
      else if (job.status === "done") counts.done += 1;
      else if (job.status === "failed") counts.failed += 1;
    }
    return counts;
  }

  function getElapsedSeconds(job: ReviewJob): number {
    const startedAt = panelElapsedStart(job, getPanelMembersForJob(job));
    if (!startedAt) return -1;
    const start = new Date(startedAt).getTime();
    const end = job.finished_at ? new Date(job.finished_at).getTime() : Date.now();
    return Math.max(0, Math.floor((end - start) / 1000));
  }

  function getPanelMembersForJob(job: ReviewJob): ReviewJob[] | undefined {
    const runUuid = job.panel_run_uuid;
    return runUuid ? panelMembers[runUuid] : undefined;
  }

  function getPanelParentForMemberId(memberId: number): ReviewJob | undefined {
    for (const job of jobs) {
      const runUuid = job.panel_run_uuid;
      if (!runUuid || !isPanelParent(job)) continue;
      if (panelMembers[runUuid]?.some((member) => member.id === memberId)) {
        return job;
      }
    }
    return undefined;
  }

  function wantsPanelMembers(runUuid: string): boolean {
    return expandedPanels[runUuid] === true || interestedPanelRun === runUuid;
  }

  function getSortValue(job: ReviewJob, col: SortColumn): string | number {
    switch (col) {
      case "id":
        return job.id;
      case "repo":
        // The column reads repo, then branch, then ref; NUL keeps each field
        // comparing whole before the next one breaks the tie.
        return [job.repo_name ?? "", job.branch ?? "", job.git_ref].join("\u0000");
      case "status":
        return job.status;
      case "verdict":
        return job.verdict ?? "";
      case "agent":
        return job.agent;
      case "elapsed":
        return getElapsedSeconds(job);
      case "cost":
        return panelCostUsd(job, getPanelMembersForJob(job)) ?? -1;
      case "job_type":
        return job.job_type;
      case "enqueued_at":
        return job.enqueued_at;
      default:
        return job.id;
    }
  }

  function sortJobs(list: ReviewJob[]): ReviewJob[] {
    const dir = sortDirection === "asc" ? 1 : -1;
    return [...list].sort((a, b) => {
      const av = getSortValue(a, sortColumn);
      const bv = getSortValue(b, sortColumn);
      if (av < bv) return -1 * dir;
      if (av > bv) return 1 * dir;
      return 0;
    });
  }

  const fetchJobsAuthority = Effect.fn("RoborevJobs.fetchAuthority")(function* (
    query: ListJobsQuery,
    strictCount: boolean,
  ) {
    // An unlimited listing already holds every matching job; counting would fetch them all again.
    const filtered = queryHasActiveFilters(query) && query.limit !== 0;
    const countQuery: ListJobsQuery = { ...query, limit: 0, omit_prompt: "true" };
    const countScope = JSON.stringify(countQuery);
    const countRequest = executeRoborevRequest("count filtered Roborev jobs", (signal) =>
      roborevAPI.listJobs(countQuery, { signal }, client),
    );
    const result = yield* Effect.all(
      {
        list: executeRoborevRequest("list Roborev jobs", (signal) => roborevAPI.listJobs(query, { signal }, client)),
        count: filtered
          ? strictCount
            ? countRequest.pipe(Effect.map(Option.some))
            : countRequest.pipe(Effect.option)
          : Effect.succeed(Option.none()),
      },
      { concurrency: "unbounded" },
    );
    if (result.list.status !== 200) {
      return yield* Effect.fail(
        RoborevResponseError.make({
          operation: "list Roborev jobs",
          message: "Failed to load jobs",
          cause: result.list.data,
        }),
      );
    }
    if (strictCount && Option.isSome(result.count) && result.count.value.status !== 200) {
      return yield* Effect.fail(
        RoborevResponseError.make({
          operation: "count filtered Roborev jobs",
          message: "Failed to count filtered jobs",
          cause: result.count.value.data,
        }),
      );
    }
    return {
      jobs: result.list.data?.jobs ?? [],
      hasMore: result.list.data?.has_more ?? false,
      stats: result.list.data?.stats ?? { done: 0, closed: 0, open: 0 },
      filteredStatusCounts: Option.filter(result.count, (count) => count.status === 200).pipe(
        Option.map((count) => countJobsByStatus(count.data?.jobs ?? [])),
      ),
      countScope,
      queryScope: listScope(query),
    } satisfies JobsAuthority;
  });

  // The limit only sizes the page; a live reload raises it to cover the loaded rows.
  const listScope = (query: ListJobsQuery) => JSON.stringify({ ...query, limit: undefined });

  const publishJobsAuthority = (authority: JobsAuthority) =>
    Effect.sync(() => {
      if (listScope(buildQuery()) !== authority.queryScope) return [];
      jobs = sortJobs([...authority.jobs]);
      hasMore = authority.hasMore;
      stats = authority.stats;
      if (Option.isSome(authority.filteredStatusCounts)) {
        filteredStatusCounts = authority.filteredStatusCounts.value;
        filteredStatusCountsScope = authority.countScope;
      }
      const runs = new Set<string>();
      for (const job of jobs) {
        const runUuid = job.panel_run_uuid;
        if (runUuid && wantsPanelMembers(runUuid)) runs.add(runUuid);
      }
      if (interestedPanelRun) runs.add(interestedPanelRun);
      adjustHiddenHighlight();
      return Array.from(runs);
    });

  const refreshJobsAuthority = (query: ListJobsQuery, strictCount: boolean) =>
    fetchJobsAuthority(query, strictCount).pipe(
      Effect.tap((authority) =>
        publishJobsAuthority(authority).pipe(
          Effect.flatMap((expandedRuns) => Effect.forEach(expandedRuns, fetchPanelMembersEffect, { discard: true })),
        ),
      ),
    );

  // A live reload publishes the list even if the count fails, and keeps the rows "Load more" added.
  const loadJobsRequestEffect = (live = false) =>
    Effect.gen(function* () {
      const workflow = yield* RoborevWorkflow;
      const query = yield* builtWhenIdle(live, () => loading, buildQuery);
      // A limit of 0 already lists every job.
      if (live && query.limit) query.limit = Math.max(query.limit, jobs.length);
      return yield* workflow.jobs(
        opts.owner,
        Effect.sync(() => {
          loading = true;
          storeError = null;
          const countScope = JSON.stringify({ ...query, limit: 0, omit_prompt: "true" });
          if (hasActiveFilters() && filteredStatusCountsScope !== countScope) filteredStatusCounts = undefined;
        }).pipe(
          Effect.andThen(refreshJobsAuthority(query, false)),
          Effect.asVoid,
          Effect.ensuring(
            Effect.sync(() => {
              loading = false;
            }),
          ),
        ),
      );
    });

  const loadJobsEffect = () =>
    loadJobsRequestEffect().pipe(
      Effect.catch((failure) =>
        Effect.sync(() => {
          storeError = failure instanceof Error ? failure.message : String(failure);
        }),
      ),
    );

  function loadJobs(): void {
    if (disposed) return;
    opts.runtime.runCommand(loadJobsEffect(), {
      operation: "load Roborev jobs",
      safeContext: { owner: opts.owner },
      onFailure: () => {},
    });
  }

  const loadMoreEffect = () =>
    Effect.gen(function* () {
      if (!hasMore || loading || jobs.length === 0) return;
      const workflow = yield* RoborevWorkflow;
      const cursor = Math.min(...jobs.map((job) => job.id));
      const query = buildQuery();
      query.before = cursor;
      yield* workflow.jobs(
        opts.owner,
        Effect.gen(function* () {
          yield* Effect.sync(() => {
            loading = true;
            storeError = null;
          });
          const result = yield* executeRoborevRequest("load more Roborev jobs", (signal) =>
            roborevAPI.listJobs(query, { signal }, client),
          );
          if (result.status !== 200) {
            return yield* Effect.fail(
              RoborevResponseError.make({
                operation: "load more Roborev jobs",
                message: "Failed to load more jobs",
                cause: result.data,
              }),
            );
          }
          yield* Effect.sync(() => {
            const existingIds = new Set(jobs.map((job) => job.id));
            const fresh = (result.data?.jobs ?? []).filter((job) => !existingIds.has(job.id));
            jobs = sortJobs([...jobs, ...fresh]);
            hasMore = result.data?.has_more ?? false;
          });
        }).pipe(
          Effect.catch((failure) =>
            Effect.sync(() => {
              storeError = failure instanceof Error ? failure.message : String(failure);
            }),
          ),
          Effect.ensuring(
            Effect.sync(() => {
              loading = false;
            }),
          ),
        ),
      );
    });

  function loadMore(): void {
    opts.runtime.runCommand(loadMoreEffect(), {
      operation: "load more Roborev jobs",
      safeContext: { owner: opts.owner },
      onFailure: () => {},
    });
  }

  // Filter actions
  function setFilter(key: StringFilterKey, value: string | undefined): void;
  function setFilter(key: BooleanFilterKey, value: boolean): void;
  function setFilter(key: FilterKey, value: string | boolean | undefined): void {
    switch (key) {
      case "repo":
        if (typeof value === "boolean") return;
        filterRepo = value;
        break;
      case "branch":
        if (typeof value === "boolean") return;
        filterBranch = value;
        break;
      case "status":
        if (typeof value === "boolean") return;
        filterStatus = value;
        break;
      case "search":
        if (typeof value === "boolean") return;
        filterSearch = value;
        break;
      case "hideClosed":
        if (typeof value !== "boolean") return;
        setBooleanFilterPreference(key, value, filterOwner);
        break;
      case "jobType":
        if (typeof value === "boolean") return;
        filterJobType = value;
        break;
      case "showAutoDesign":
        if (typeof value !== "boolean") return;
        setBooleanFilterPreference(key, value, filterOwner);
        break;
    }
    loadJobs();
  }

  function setRepoBranchFilter(repo: string | undefined, branch: string | undefined): void {
    if (filterBranch !== branch) [jobs, selectedJobId] = [[], undefined];
    [filterRepo, filterBranch] = [repo, branch];
  }

  function setSortColumn(col: SortColumn): void {
    if (sortColumn === col) {
      sortDirection = sortDirection === "asc" ? "desc" : "asc";
    } else {
      sortColumn = col;
      sortDirection = col === "id" ? "desc" : "asc";
    }
    jobs = sortJobs(jobs);
  }

  // Job actions
  const fetchJobAuthority = Effect.fn("RoborevJobs.fetchJobAuthority")(function* (id: number) {
    const result = yield* executeRoborevRequest("load authoritative Roborev job", (signal) =>
      roborevAPI.listJobs({ id, limit: 1, omit_prompt: "true" } satisfies ListJobsQuery, { signal }, client),
    );
    if (result.status !== 200) {
      return yield* Effect.fail(
        RoborevResponseError.make({
          operation: "load authoritative Roborev job",
          message: "Failed to revalidate job",
          cause: result.data,
        }),
      );
    }
    return result.data?.jobs?.[0];
  });

  const reconcileJobMutation = <A>(
    id: number,
    query: ListJobsQuery,
    acknowledged: Option.Option<A>,
    observedValue: A,
    isApplied: (job: ReviewJob) => boolean,
  ) =>
    Effect.all(
      {
        target: fetchJobAuthority(id),
        page: refreshJobsAuthority(query, true),
      },
      { concurrency: "unbounded" },
    ).pipe(
      Effect.map(({ target }) =>
        target !== undefined && isApplied(target)
          ? Option.some(Option.getOrElse(acknowledged, () => observedValue))
          : Option.none<A>(),
      ),
    );

  const cancelJobEffect = (id: number) =>
    Effect.gen(function* () {
      const workflow = yield* RoborevWorkflow;
      const query = buildQuery();
      const observedValue = { success: true } satisfies CancelJobResponse;
      return yield* workflow.mutate({
        key: `job:${id}`,
        operation: "cancel Roborev job",
        mutation: executeRoborevRequest("cancel Roborev job", (signal) =>
          roborevAPI.cancelJob({ job_id: id }, { signal }, client),
        ).pipe(
          Effect.flatMap((result) =>
            result.status !== 200
              ? Effect.fail(
                  RoborevMutationError.make({
                    operation: "cancel Roborev job",
                    cause: result.data ?? new Error("Roborev cancellation response was empty"),
                  }),
                )
              : Effect.succeed(result.data),
          ),
        ),
        reconcile: (acknowledged) =>
          reconcileJobMutation(id, query, acknowledged, observedValue, (job) => job.status === "canceled"),
        onAcknowledgedRefreshFailure: () =>
          Effect.sync(() => opts.onError?.("Job was canceled, but the refreshed job list is unavailable")),
      });
    });

  function cancelJob(id: number): void {
    opts.runtime.runCommand(cancelJobEffect(id), {
      operation: "cancel Roborev job",
      safeContext: { job_id: id, owner: opts.owner },
      onFailure: (failure) => opts.onError?.(roborevMutationFailureMessage("Failed to cancel job", failure)),
    });
  }

  const rerunJobEffect = (id: number) =>
    Effect.gen(function* () {
      const workflow = yield* RoborevWorkflow;
      const query = buildQuery();
      const baselineRetryCount = yield* Ref.make<Option.Option<number>>(Option.none());
      const observedValue = { success: true } satisfies RerunJobResponse;
      return yield* workflow.mutate({
        key: `job:${id}`,
        operation: "rerun Roborev job",
        mutation: Effect.gen(function* () {
          const baseline = yield* fetchJobAuthority(id).pipe(
            Effect.catchTag("TransientTransportError", (cause) =>
              Effect.fail(
                RoborevResponseError.make({
                  operation: "load authoritative Roborev rerun baseline",
                  message: "Failed to load Roborev rerun baseline before submission",
                  cause,
                }),
              ),
            ),
          );
          if (baseline === undefined) {
            return yield* Effect.fail(
              RoborevResponseError.make({
                operation: "load authoritative Roborev rerun baseline",
                message: "Roborev job was not found before rerun",
                cause: new Error(`missing Roborev job ${id}`),
              }),
            );
          }
          yield* Ref.set(baselineRetryCount, Option.some(baseline.retry_count));
          const result = yield* executeRoborevRequest("rerun Roborev job", (signal) =>
            roborevAPI.rerunJob({ job_id: id }, { signal }, client),
          );
          return yield* result.status !== 200
            ? Effect.fail(
                RoborevMutationError.make({
                  operation: "rerun Roborev job",
                  cause: result.data ?? new Error("Roborev rerun response was empty"),
                }),
              )
            : Effect.succeed(result.data);
        }),
        reconcile: (acknowledged) =>
          Ref.get(baselineRetryCount).pipe(
            Effect.flatMap(
              Option.match({
                onNone: () =>
                  Effect.fail(
                    RoborevResponseError.make({
                      operation: "reconcile Roborev rerun",
                      message: "Rerun baseline was unavailable during reconciliation",
                      cause: new Error(`missing Roborev rerun baseline ${id}`),
                    }),
                  ),
                onSome: (retryCount) =>
                  reconcileJobMutation(id, query, acknowledged, observedValue, (job) => job.retry_count > retryCount),
              }),
            ),
          ),
        onAcknowledgedRefreshFailure: () =>
          Effect.sync(() => opts.onError?.("Job was rerun, but the refreshed job list is unavailable")),
      });
    });

  function rerunJob(id: number): void {
    opts.runtime.runCommand(rerunJobEffect(id), {
      operation: "rerun Roborev job",
      safeContext: { job_id: id, owner: opts.owner },
      onFailure: (failure) => opts.onError?.(roborevMutationFailureMessage("Failed to rerun job", failure)),
    });
  }

  const fetchPanelMembersEffect = (runUuid: string) =>
    Effect.gen(function* () {
      const workflow = yield* RoborevWorkflow;
      yield* workflow.panel(opts.owner, runUuid, {
        onStart: Effect.sync(() => {
          loadingMembers = { ...loadingMembers, [runUuid]: true };
          const { [runUuid]: _startedError, ...startedErrors } = panelMemberErrors;
          panelMemberErrors = startedErrors;
        }),
        read: executeRoborevRequest("load Roborev panel members", (signal) =>
          roborevAPI.listJobs({ panel_run: runUuid, limit: 0, omit_prompt: "true" }, { signal }, client),
        ).pipe(
          Effect.flatMap((result) =>
            result.status !== 200
              ? Effect.fail(
                  RoborevResponseError.make({
                    operation: "load Roborev panel members",
                    message: "Failed to load panel members",
                    cause: result.data,
                  }),
                )
              : Effect.succeed(
                  (result.data?.jobs ?? [])
                    .filter((job) => job.panel_role === "member")
                    .sort((a, b) => (a.panel_member_index ?? 0) - (b.panel_member_index ?? 0)),
                ),
          ),
        ),
        onSuccess: (members) =>
          Effect.sync(() => {
            panelMembers = { ...panelMembers, [runUuid]: members };
            const { [runUuid]: _memberError, ...memberErrors } = panelMemberErrors;
            panelMemberErrors = memberErrors;
            adjustHiddenHighlight(runUuid);
            if (sortColumn === "cost" || sortColumn === "elapsed") jobs = sortJobs(jobs);
          }),
        onFailure: (failure) =>
          Effect.sync(() => {
            const message = failure instanceof Error ? failure.message : String(failure);
            panelMemberErrors = { ...panelMemberErrors, [runUuid]: message };
            opts.onError?.(message);
          }),
        onSettled: Effect.sync(() => {
          loadingMembers = { ...loadingMembers, [runUuid]: false };
        }),
      });
    });

  function fetchPanelMembers(runUuid: string): void {
    opts.runtime.runCommand(fetchPanelMembersEffect(runUuid), {
      operation: "load Roborev panel members",
      safeContext: { owner: opts.owner },
      onFailure: () => {},
    });
  }

  function togglePanel(job: ReviewJob): void {
    if (!isPanelParent(job)) return;
    const runUuid = job.panel_run_uuid;
    if (!runUuid) return;
    const open = expandedPanels[runUuid] === true;
    if (open && highlightedJobId !== undefined) {
      const highlightedMember = panelMembers[runUuid]?.some((member) => member.id === highlightedJobId) ?? false;
      if (highlightedMember) highlightedJobId = job.id;
    }
    expandedPanels = { ...expandedPanels, [runUuid]: !open };
    if (!open && panelMembers[runUuid] === undefined && loadingMembers[runUuid] !== true) {
      fetchPanelMembers(runUuid);
    }
  }

  function ensurePanelMembers(runUuid: string): void {
    if (panelMembers[runUuid] === undefined && loadingMembers[runUuid] !== true) {
      fetchPanelMembers(runUuid);
    }
  }

  function setPanelMemberInterest(runUuid: string | undefined): void {
    interestedPanelRun = runUuid;
    if (runUuid !== undefined) fetchPanelMembers(runUuid);
  }

  function refreshPanelMembers(runUuid: string): void {
    fetchPanelMembers(runUuid);
  }

  function adjustHiddenHighlight(runUuid?: string): void {
    if (highlightedJobId === undefined) return;
    if (getVisibleJobs().some((job) => job.id === highlightedJobId)) return;
    const parent =
      runUuid !== undefined
        ? jobs.find((job) => isPanelParent(job) && job.panel_run_uuid === runUuid)
        : getPanelParentForMemberId(highlightedJobId);
    highlightedJobId = parent?.id;
  }

  function isPanelExpanded(runUuid: string): boolean {
    return expandedPanels[runUuid] === true;
  }

  function getPanelMembers(runUuid: string): ReviewJob[] | undefined {
    return panelMembers[runUuid];
  }

  function getPanelMemberError(runUuid: string): string | undefined {
    return panelMemberErrors[runUuid];
  }

  function isLoadingMembers(runUuid: string): boolean {
    return loadingMembers[runUuid] === true;
  }

  // Selection — setSelectedJobId sets state only (no
  // navigation), used by the route-sync effect to avoid
  // an infinite effect_update_depth_exceeded cycle.
  function setSelectedJobId(id: number | undefined): void {
    selectedJobId = id;
  }

  function selectJob(id: number): void {
    selectedJobId = id;
    highlightedJobId = id;
  }

  function deselectJob(): void {
    selectedJobId = undefined;
  }

  const connectEventStreamEffect = (baseUrl: string, eventOwner: string) =>
    Effect.gen(function* () {
      const workflow = yield* RoborevWorkflow;
      // A newer load interrupts this one; that must not interrupt the stream.
      const reconcile = loadJobsRequestEffect(true).pipe(
        Effect.forkChild,
        Effect.flatMap(Fiber.await),
        Effect.flatMap((exit) => (Exit.hasInterrupts(exit) ? Effect.void : exit)),
        Effect.provideService(RoborevWorkflow, workflow),
        Effect.mapError((cause) =>
          RoborevStreamError.make({
            operation: "reconcile Roborev jobs",
            retryable: true,
            cause,
          }),
        ),
      );
      yield* workflow.connectEvents({
        owner: eventOwner,
        baseUrl,
        // The daemon replays nothing, so each open catches what changed before it.
        onOpen: Effect.suspend(() => {
          if (activeEventOwner !== eventOwner) return Effect.void;
          eventStreamConnected = true;
          return reconcile;
        }),
        onEvent: (event) => (filterRepo && event.repo !== filterRepo ? Effect.void : reconcile),
        onError: () =>
          Effect.sync(() => {
            if (activeEventOwner !== eventOwner) return;
            eventStreamConnected = false;
          }),
      });
    });

  function connectEventStream(baseUrl: string): string {
    const eventOwner = makeRoborevOwner(`${opts.owner}:events`);
    activeEventOwner = eventOwner;
    eventStreamConnected = false;
    opts.runtime.runCommand(connectEventStreamEffect(baseUrl, eventOwner), {
      operation: "connect Roborev event stream",
      safeContext: { owner: eventOwner },
      onFailure: () => {
        if (activeEventOwner !== eventOwner) return;
        eventStreamConnected = false;
      },
    });
    return eventOwner;
  }

  const disconnectEventStreamEffect = (eventOwner: string) =>
    Effect.gen(function* () {
      const workflow = yield* RoborevWorkflow;
      yield* workflow.disconnectEvents(eventOwner);
      yield* Effect.sync(() => {
        if (activeEventOwner !== eventOwner) return;
        activeEventOwner = undefined;
        eventStreamConnected = false;
      });
    });

  function disconnectEventStream(eventOwner: string): void {
    opts.runtime.runCommand(disconnectEventStreamEffect(eventOwner), {
      operation: "disconnect Roborev event stream",
      safeContext: { owner: eventOwner },
      onFailure: () => {},
    });
  }

  // Selection helpers for keyboard nav
  function selectNextJob(): void {
    const visibleJobs = getVisibleJobs();
    if (visibleJobs.length === 0) return;
    if (selectedJobId === undefined) {
      selectJob(visibleJobs[0]!.id);
      return;
    }
    const idx = visibleJobs.findIndex((j) => j.id === selectedJobId);
    if (idx < visibleJobs.length - 1) {
      selectJob(visibleJobs[idx + 1]!.id);
    }
  }

  function selectPrevJob(): void {
    const visibleJobs = getVisibleJobs();
    if (visibleJobs.length === 0) return;
    if (selectedJobId === undefined) {
      selectJob(visibleJobs[visibleJobs.length - 1]!.id);
      return;
    }
    const idx = visibleJobs.findIndex((j) => j.id === selectedJobId);
    if (idx > 0) {
      selectJob(visibleJobs[idx - 1]!.id);
    }
  }

  function getVisibleJobs(): ReviewJob[] {
    const visible: ReviewJob[] = [];
    for (const job of jobs) {
      visible.push(job);
      const runUuid = job.panel_run_uuid;
      if (runUuid && expandedPanels[runUuid] === true && panelMembers[runUuid] !== undefined) {
        visible.push(...(panelMembers[runUuid] ?? []));
      }
    }
    return visible;
  }

  // Highlight navigation (j/k without opening drawer)
  function highlightJob(id: number): void {
    highlightedJobId = id;
  }

  function highlightNextJob(): void {
    const visibleJobs = getVisibleJobs();
    if (visibleJobs.length === 0) return;
    if (highlightedJobId === undefined) {
      highlightedJobId = visibleJobs[0]!.id;
      return;
    }
    const idx = visibleJobs.findIndex((j) => j.id === highlightedJobId);
    if (idx < visibleJobs.length - 1) {
      highlightedJobId = visibleJobs[idx + 1]!.id;
    }
  }

  function highlightPrevJob(): void {
    const visibleJobs = getVisibleJobs();
    if (visibleJobs.length === 0) return;
    if (highlightedJobId === undefined) {
      highlightedJobId = visibleJobs[visibleJobs.length - 1]!.id;
      return;
    }
    const idx = visibleJobs.findIndex((j) => j.id === highlightedJobId);
    if (idx > 0) {
      highlightedJobId = visibleJobs[idx - 1]!.id;
    }
  }

  // Getters
  function getJobs(): ReviewJob[] {
    return jobs;
  }
  function isLoading(): boolean {
    return loading;
  }
  function getHasMore(): boolean {
    return hasMore;
  }
  function getStats(): JobStats {
    return stats;
  }
  function getFilteredStatusCounts(): JobStatusCounts | undefined {
    return filteredStatusCounts;
  }
  function usesFilteredStatusCounts(): boolean {
    return hasActiveFilters();
  }
  function getError(): string | null {
    return storeError;
  }
  function getSelectedJobId(): number | undefined {
    return selectedJobId;
  }
  function getHighlightedJobId(): number | undefined {
    return highlightedJobId;
  }
  function getFilterRepo(): string | undefined {
    return filterRepo;
  }
  function getFilterBranch(): string | undefined {
    return filterBranch;
  }
  function getFilterStatus(): string | undefined {
    return filterStatus;
  }
  function getFilterSearch(): string | undefined {
    return filterSearch;
  }
  function getFilterHideClosed(): boolean {
    return booleanFilterPreferences.hideClosed;
  }
  function getFilterJobType(): string | undefined {
    return filterJobType;
  }
  function getFilterShowAutoDesign(): boolean {
    return booleanFilterPreferences.showAutoDesign;
  }
  function getSortColumn(): SortColumn {
    return sortColumn;
  }
  function getSortDirection(): SortDirection {
    return sortDirection;
  }
  function isEventStreamConnected(): boolean {
    return eventStreamConnected;
  }

  function dispose(): void {
    if (disposed) return;
    disposed = true;
    booleanFilterSubscribers.delete(filterOwner);
  }

  if (!opts.listQuery) {
    booleanFilterSubscribers.set(filterOwner, () => {
      if (!disposed) loadJobs();
    });
  }

  return {
    getJobs,
    getVisibleJobs,
    isLoading,
    getHasMore,
    getStats,
    getFilteredStatusCounts,
    usesFilteredStatusCounts,
    getError,
    getSelectedJobId,
    getHighlightedJobId,
    getFilterRepo,
    getFilterBranch,
    getFilterStatus,
    getFilterSearch,
    getFilterHideClosed,
    getFilterJobType,
    getFilterShowAutoDesign,
    getSortColumn,
    getSortDirection,
    isEventStreamConnected,
    dispose,
    togglePanel,
    ensurePanelMembers,
    setPanelMemberInterest,
    refreshPanelMembers,
    isPanelExpanded,
    getPanelMembers,
    getPanelMemberError,
    isLoadingMembers,
    loadJobs,
    loadJobsEffect,
    loadMore,
    loadMoreEffect,
    setFilter,
    setRepoBranchFilter,
    setSortColumn,
    cancelJob,
    cancelJobEffect,
    rerunJob,
    rerunJobEffect,
    setSelectedJobId,
    selectJob,
    deselectJob,
    selectNextJob,
    selectPrevJob,
    highlightJob,
    highlightNextJob,
    highlightPrevJob,
    connectEventStream,
    connectEventStreamEffect,
    disconnectEventStream,
    disconnectEventStreamEffect,
  };
}

export type JobsStore = ReturnType<typeof createJobsStore>;
