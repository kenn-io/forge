import { Effect } from "effect";
import { appendBatch, type ListProblem } from "@kenn-io/kit-ui";
import { readErrorMessage } from "./sync.svelte.js";

import type { RepoRefResponse } from "../api/generated/models/repoRefResponse.js";
import type { WorkflowCatalogResponse } from "../api/generated/models/workflowCatalogResponse.js";
import type { WorkflowDefinitionResponse } from "../api/generated/models/workflowDefinitionResponse.js";
import type { WorkflowEnvironmentResponse } from "../api/generated/models/workflowEnvironmentResponse.js";
import type { WorkflowRunJobResponse } from "../api/generated/models/workflowRunJobResponse.js";
import type { WorkflowRunResponse } from "../api/generated/models/workflowRunResponse.js";
import { GeneratedApi, type GeneratedClient, type executeGeneratedRequest } from "../api/generated-api.js";
import { ApiProblemError, type TransientTransportError } from "../api/effect-errors.js";
import {
  canonicalProvider,
  providerUsesHostRoute,
  providerHostRouteParams,
  providerRouteParams,
  resolvedPlatformHost,
  type ProviderRouteRef,
} from "../api/provider-routes.js";
import type { AppExecution, AppRuntime } from "../app/runtime.js";
import type { WorkflowDispatchProgressEvent } from "./provider-events-workflow.js";
import { repositoryKeyFromWire, repositoryKeyString, type RepositoryKey } from "../api/repository-key.js";
import { showFlash } from "./flash.svelte.js";
import { isProviderRefusal, providerMutationFailureMessage } from "./ordered-mutations.js";

export type WorkflowCatalog = WorkflowCatalogResponse;
export type WorkflowDefinition = WorkflowDefinitionResponse;
export type WorkflowEnvironment = WorkflowEnvironmentResponse;
export type WorkflowRun = WorkflowRunResponse;
export type WorkflowRunJob = WorkflowRunJobResponse;
export type WorkflowActionsError = ApiProblemError | TransientTransportError;

export type WorkflowRepositoryRef = ProviderRouteRef & { readonly repositoryKey: RepositoryKey };

export interface WorkflowDispatchInput {
  readonly ref: WorkflowRepositoryRef;
  readonly workflowId: string;
  readonly expectedDefinitionSha: string;
  readonly dispatchRef: string;
  readonly inputs: Readonly<Record<string, unknown>>;
}

/**
 * One dispatch cycle per workflow. The POST moves pending to succeeded, or to
 * unresolved when it names no run; server workflow_dispatch_progress events
 * refresh the run. Only newDispatchCycle clears it.
 */
export type WorkflowDispatchState =
  | { readonly kind: "pending" }
  | { readonly kind: "timed_out"; readonly dispatchId: string; readonly run?: WorkflowRun }
  | { readonly kind: "succeeded"; readonly dispatchId: string; readonly run?: WorkflowRun }
  | { readonly kind: "unresolved"; readonly dispatchId: string }
  | { readonly kind: "failed"; readonly error: WorkflowActionsError }
  | { readonly kind: "uncertain"; readonly error: WorkflowActionsError };

export interface WorkflowActionsLoading {
  readonly catalog: boolean;
  readonly runs: boolean;
  readonly jobs: readonly string[];
}

export interface WorkflowRunsPageState {
  readonly nextCursor: string | null;
  readonly exhausted: boolean;
  readonly loadingMore: boolean;
  readonly problem: ListProblem | null;
}

export interface WorkflowActionsSnapshot {
  readonly ref: WorkflowRepositoryRef;
  readonly catalog: WorkflowCatalog | null;
  readonly selectedWorkflow: WorkflowDefinition | null;
  readonly runs: readonly WorkflowRun[];
  readonly runsPage: WorkflowRunsPageState;
  readonly jobs: Readonly<Record<string, readonly WorkflowRunJob[]>>;
  readonly loading: WorkflowActionsLoading;
  readonly dispatches: Readonly<Record<string, WorkflowDispatchState>>;
  readonly jobErrors: Readonly<Record<string, WorkflowActionsError | undefined>>;
  readonly catalogRefreshErrors: Readonly<Record<string, WorkflowActionsError>>;
  readonly error: WorkflowActionsError | null;
}

export interface WorkflowActionsStoreOptions {
  readonly runtime: AppRuntime;
}

export interface WorkflowActionsStore {
  /** Reads the catalog once per repository; later calls are no-ops until refreshCatalog. */
  readonly loadCatalog: (ref: WorkflowRepositoryRef) => void;
  readonly refreshCatalog: (ref: WorkflowRepositoryRef, workflowId: string) => void;
  readonly selectWorkflow: (ref: WorkflowRepositoryRef, workflowId: string | null) => void;
  readonly refreshRuns: (ref: WorkflowRepositoryRef) => void;
  /** For automatic re-reads: does nothing while runs are loading, so no read is interrupted. */
  readonly refreshRunsIfIdle: (ref: WorkflowRepositoryRef) => void;
  readonly loadMoreRuns: (ref: WorkflowRepositoryRef) => void;
  readonly loadJobs: (ref: WorkflowRepositoryRef, runId: string) => void;
  readonly dispatch: (input: WorkflowDispatchInput) => void;
  readonly newDispatchCycle: (ref: WorkflowRepositoryRef, workflowId: string) => void;
  readonly applyDispatchProgress: (event: WorkflowDispatchProgressEvent) => void;
  readonly setEnabled: (enabled: boolean) => void;
  readonly getSnapshot: (ref: WorkflowRepositoryRef) => WorkflowActionsSnapshot | null;
  readonly getCatalog: (ref: WorkflowRepositoryRef) => WorkflowCatalog | null;
  readonly getEnvironments: (ref: WorkflowRepositoryRef) => readonly WorkflowEnvironment[];
  readonly getSelectedWorkflow: (ref: WorkflowRepositoryRef) => WorkflowDefinition | null;
  readonly getRuns: (ref: WorkflowRepositoryRef) => readonly WorkflowRun[];
  readonly getJobs: (ref: WorkflowRepositoryRef, runId: string) => readonly WorkflowRunJob[];
  readonly getLoading: (ref: WorkflowRepositoryRef) => WorkflowActionsLoading;
  readonly getDispatch: (ref: WorkflowRepositoryRef, workflowId: string) => WorkflowDispatchState | null;
}

type GeneratedApiService = {
  readonly client: GeneratedClient;
  readonly execute: typeof executeGeneratedRequest;
};

const runsPageSize = 50;
const refreshPages = 6;
const notLoading: WorkflowActionsLoading = { catalog: false, runs: false, jobs: [] };

export function workflowRepositoryKey(
  ref: Pick<WorkflowRepositoryRef, "provider" | "platformHost"> & { readonly repositoryKey: RepositoryKey | undefined },
): string {
  const provider = canonicalProvider(ref.provider);
  const key = ref.repositoryKey ? repositoryKeyString(ref.repositoryKey) : "";
  return [provider, resolvedPlatformHost(provider, ref.platformHost).toLowerCase(), key]
    .map(encodeURIComponent)
    .join("|");
}

function verifyRepository<A extends { readonly repo: RepoRefResponse }>(
  ref: WorkflowRepositoryRef,
  response: A,
): Effect.Effect<A, ApiProblemError> {
  const repository = response.repo;
  if (
    repositoryKeyFromWire(repository) &&
    workflowRepositoryKey({
      provider: repository.provider,
      platformHost: repository.platform_host,
      repositoryKey: repositoryKeyFromWire(repository),
    }) === workflowRepositoryKey(ref)
  )
    return Effect.succeed(response);
  return Effect.fail(
    new ApiProblemError({
      operation: "GET workflow data",
      problem: {
        code: "conflict",
        status: 409,
        title: "Repository changed",
        detail: "Repository identity changed. Reload repository details before continuing.",
        type: "about:blank",
      },
    }),
  );
}

function emptySnapshot(ref: WorkflowRepositoryRef): WorkflowActionsSnapshot {
  return {
    ref,
    catalog: null,
    selectedWorkflow: null,
    runs: [],
    runsPage: { nextCursor: null, exhausted: false, loadingMore: false, problem: null },
    jobs: {},
    jobErrors: {},
    loading: notLoading,
    dispatches: {},
    catalogRefreshErrors: {},
    error: null,
  };
}

function isWorkflowRun(value: unknown): value is WorkflowRun {
  return typeof value === "object" && value !== null && typeof (value as { id?: unknown }).id === "string";
}

function upsertRun(runs: readonly WorkflowRun[], run: WorkflowRun): readonly WorkflowRun[] {
  const index = runs.findIndex((candidate) => candidate.id === run.id);
  if (index === -1) return [run, ...runs];
  return runs.map((candidate) => (candidate.id === run.id ? run : candidate));
}

/** A dispatch response may name a run with only its id; never let it replace a listed run. */
function isPartialRun(run: WorkflowRun): boolean {
  return run.status === "" && run.run_number === 0;
}

function mergeNamedRun(
  runs: readonly WorkflowRun[],
  run: WorkflowRun,
): { runs: readonly WorkflowRun[]; run: WorkflowRun } {
  const existing = runs.find((candidate) => candidate.id === run.id);
  if (existing && isPartialRun(run)) return { runs, run: existing };
  return { runs: upsertRun(runs, run), run };
}

/** A refresh reads back at most six pages, so a longer list keeps its older runs and cursor. */
function listedRuns(
  snapshot: WorkflowActionsSnapshot,
  cursor: string | undefined,
  page: { items: WorkflowRun[]; next_cursor?: string; exhausted: boolean },
): { runs: readonly WorkflowRun[]; nextCursor: string | null; exhausted: boolean } {
  const read = { nextCursor: page.next_cursor ?? null, exhausted: page.exhausted };
  const append = (shown: readonly WorkflowRun[], more: readonly WorkflowRun[]) =>
    appendBatch({ items: [...shown] }, { items: [...more] }, (run) => run.id).items;
  if (cursor !== undefined) return { ...read, runs: append(snapshot.runs, page.items) };
  if (snapshot.runs.length <= refreshPages * runsPageSize) return { ...read, runs: page.items };
  const { nextCursor, exhausted } = snapshot.runsPage;
  return { nextCursor, exhausted, runs: append(page.items, snapshot.runs) };
}

function isOutcomeUncertain(error: WorkflowActionsError): boolean {
  return (
    error._tag === "TransientTransportError" ||
    (error._tag === "ApiProblemError" && error.problem.code === "mutationOutcomeUnknown")
  );
}

interface Generations {
  catalog: number;
  runs: number;
}

export function createWorkflowActionsStore(options: WorkflowActionsStoreOptions): WorkflowActionsStore {
  const runtime = options.runtime;
  let enabled = true;
  let snapshots = $state.raw<Readonly<Record<string, WorkflowActionsSnapshot>>>({});
  const generations = new Map<string, Generations>();
  const executions = new Map<string, AppExecution<unknown, never>>();
  // Progress events can arrive before the POST response names the dispatch;
  // hold them until the cycle owns that dispatch id.
  const earlyProgress = new Map<string, WorkflowDispatchProgressEvent>();

  function snapshotFor(ref: WorkflowRepositoryRef): WorkflowActionsSnapshot {
    return snapshots[workflowRepositoryKey(ref)] ?? emptySnapshot(ref);
  }

  function update(
    ref: WorkflowRepositoryRef,
    change: (snapshot: WorkflowActionsSnapshot) => WorkflowActionsSnapshot,
  ): void {
    const key = workflowRepositoryKey(ref);
    snapshots = { ...snapshots, [key]: change(snapshots[key] ?? emptySnapshot(ref)) };
  }

  function nextGeneration(ref: WorkflowRepositoryRef, field: keyof Generations): number {
    const key = workflowRepositoryKey(ref);
    const current = generations.get(key) ?? { catalog: 0, runs: 0 };
    const next = { ...current, [field]: current[field] + 1 };
    generations.set(key, next);
    return next[field];
  }

  function isCurrent(ref: WorkflowRepositoryRef, field: keyof Generations, generation: number): boolean {
    return (generations.get(workflowRepositoryKey(ref))?.[field] ?? 0) === generation;
  }

  function run<A>(
    slot: string,
    operation: string,
    ref: WorkflowRepositoryRef,
    request: (api: GeneratedApiService) => Effect.Effect<A, WorkflowActionsError>,
    onSettled: { onFailure: (error: WorkflowActionsError) => void; onSuccess: (value: A) => void },
  ): void {
    executions.get(slot)?.interrupt();
    const execution = runtime.runCommand(
      Effect.gen(function* () {
        const api = yield* GeneratedApi;
        return yield* request(api);
      }).pipe(
        Effect.matchEffect({
          onFailure: (error) => Effect.sync(() => onSettled.onFailure(error)),
          onSuccess: (value) => Effect.sync(() => onSettled.onSuccess(value)),
        }),
      ),
      {
        operation,
        safeContext: { provider: ref.provider, owner: ref.owner, name: ref.name },
        onFailure: () => {},
      },
    );
    executions.set(slot, execution);
  }

  function readCatalog(
    ref: WorkflowRepositoryRef,
    onDone: (catalog: WorkflowCatalog | null, error: WorkflowActionsError | null) => void,
  ): void {
    const generation = nextGeneration(ref, "catalog");
    update(ref, (snapshot) => ({ ...snapshot, loading: { ...snapshot.loading, catalog: true } }));
    run(
      `${workflowRepositoryKey(ref)}:catalog`,
      "GET workflow catalog",
      ref,
      (api) =>
        api
          .execute("GET workflow catalog", (signal) =>
            providerUsesHostRoute(ref)
              ? api.client.WorkflowsService.listWorkflowsOnHost(providerHostRouteParams(ref), { signal })
              : api.client.WorkflowsService.listWorkflows(providerRouteParams(ref), { signal }),
          )
          .pipe(Effect.flatMap((response) => verifyRepository(ref, response))),
      {
        onFailure: (error) => {
          if (!isCurrent(ref, "catalog", generation)) return;
          update(ref, (snapshot) => ({ ...snapshot, loading: { ...snapshot.loading, catalog: false } }));
          onDone(null, error);
        },
        onSuccess: (catalog) => {
          if (!isCurrent(ref, "catalog", generation)) return;
          const selectedId = snapshotFor(ref).selectedWorkflow?.id;
          const selectedWorkflow = catalog.workflows?.find((workflow) => workflow.id === selectedId) ?? null;
          update(ref, (snapshot) => ({
            ...snapshot,
            catalog,
            selectedWorkflow,
            loading: { ...snapshot.loading, catalog: false },
          }));
          if (selectedId !== undefined && selectedWorkflow === null) selectWorkflow(ref, null);
          onDone(catalog, null);
        },
      },
    );
  }

  function loadCatalog(ref: WorkflowRepositoryRef): void {
    if (!enabled) return;
    const existing = snapshotFor(ref);
    if (existing.catalog !== null || existing.loading.catalog) return;
    readCatalog(ref, (_catalog, error) => {
      update(ref, (snapshot) => ({ ...snapshot, error }));
    });
  }

  function refreshCatalog(ref: WorkflowRepositoryRef, workflowId: string): void {
    if (!enabled || snapshotFor(ref).loading.catalog) return;
    readCatalog(ref, (_catalog, error) => {
      update(ref, (snapshot) => {
        const { [workflowId]: _cleared, ...refreshErrors } = snapshot.catalogRefreshErrors;
        if (error) return { ...snapshot, catalogRefreshErrors: { ...refreshErrors, [workflowId]: error } };
        const { [workflowId]: _cycle, ...dispatches } = snapshot.dispatches;
        return { ...snapshot, catalogRefreshErrors: refreshErrors, dispatches, error: null };
      });
    });
  }

  function readRuns(ref: WorkflowRepositoryRef, workflowId: string, cursor: string | undefined): void {
    const dispatchAtStart = snapshotFor(ref).dispatches[workflowId];
    const count = snapshotFor(ref).runs.length;
    const pages = cursor === undefined ? Math.min(refreshPages, Math.max(1, Math.ceil(count / runsPageSize))) : 1;
    const generation =
      cursor === undefined ? nextGeneration(ref, "runs") : (generations.get(workflowRepositoryKey(ref))?.runs ?? 0);
    run(
      `${workflowRepositoryKey(ref)}:runs`,
      "GET workflow runs",
      ref,
      (api) =>
        Effect.gen(function* () {
          let next = cursor;
          let items: WorkflowRun[] = [];
          let page;
          for (let index = 0; index < pages; index++) {
            page = yield* api
              .execute("GET workflow runs", (signal) =>
                providerUsesHostRoute(ref)
                  ? api.client.WorkflowsService.listWorkflowRunsOnHost(
                      providerHostRouteParams(ref),
                      { workflow_id: workflowId, per_page: runsPageSize, ...(next !== undefined && { cursor: next }) },
                      { signal },
                    )
                  : api.client.WorkflowsService.listWorkflowRuns(
                      providerRouteParams(ref),
                      { workflow_id: workflowId, per_page: runsPageSize, ...(next !== undefined && { cursor: next }) },
                      { signal },
                    ),
              )
              .pipe(Effect.flatMap((response) => verifyRepository(ref, response)));
            items = appendBatch({ items }, { items: page.items ?? [] }, (item) => item.id).items;
            next = page.next_cursor || undefined;
            if (page.exhausted || !next) break;
          }
          return { ...page!, items };
        }),
      {
        onFailure: (error) => {
          if (!isCurrent(ref, "runs", generation)) return;
          update(ref, (snapshot) => ({
            ...snapshot,
            error: cursor === undefined ? error : snapshot.error,
            loading: { ...snapshot.loading, runs: false },
            runsPage: {
              ...snapshot.runsPage,
              loadingMore: false,
              problem:
                cursor === undefined
                  ? snapshot.runsPage.problem
                  : {
                      detail: readErrorMessage(error, "Could not load runs."),
                      retryable: true,
                    },
            },
          }));
        },
        onSuccess: (page) => {
          if (!isCurrent(ref, "runs", generation)) return;
          update(ref, (snapshot) => {
            if (snapshot.selectedWorkflow?.id !== workflowId) return snapshot;
            const items = page.items ?? [];
            const cycle = snapshot.dispatches[workflowId];
            const retainedRun = cycle?.kind === "succeeded" || cycle?.kind === "timed_out" ? cycle.run : undefined;
            const retainRun =
              retainedRun && (cycle !== dispatchAtStart || !items.some((run) => run.id === retainedRun.id));
            const listed = listedRuns(snapshot, cursor, { ...page, items });
            const runs = cursor === undefined && retainRun ? mergeNamedRun(listed.runs, retainedRun).runs : listed.runs;
            return {
              ...snapshot,
              runs,
              runsPage: {
                nextCursor: listed.nextCursor,
                exhausted: listed.exhausted,
                loadingMore: false,
                problem: null,
              },
              loading: { ...snapshot.loading, runs: false },
              error: null,
            };
          });
        },
      },
    );
  }

  function selectWorkflow(ref: WorkflowRepositoryRef, workflowId: string | null): void {
    if (!enabled) return;
    const snapshot = snapshotFor(ref);
    const workflow =
      workflowId === null
        ? null
        : (snapshot.catalog?.workflows?.find((candidate) => candidate.id === workflowId) ?? null);
    executions.get(`${workflowRepositoryKey(ref)}:runs`)?.interrupt();
    nextGeneration(ref, "runs");
    update(ref, (current) => ({
      ...current,
      selectedWorkflow: workflow,
      runs: [],
      runsPage: { nextCursor: null, exhausted: false, loadingMore: false, problem: null },
      loading: { ...current.loading, runs: workflow !== null },
    }));
    if (workflow) readRuns(ref, workflow.id, undefined);
  }

  function loadMoreRuns(ref: WorkflowRepositoryRef): void {
    if (!enabled) return;
    const snapshot = snapshotFor(ref);
    const cursor = snapshot.runsPage.nextCursor;
    if (
      !snapshot.selectedWorkflow ||
      snapshot.loading.runs ||
      !cursor ||
      snapshot.runsPage.exhausted ||
      snapshot.runsPage.loadingMore
    )
      return;
    update(ref, (current) => ({ ...current, runsPage: { ...current.runsPage, loadingMore: true, problem: null } }));
    readRuns(ref, snapshot.selectedWorkflow.id, cursor);
  }

  function refreshRuns(ref: WorkflowRepositoryRef): void {
    if (!enabled) return;
    const snapshot = snapshotFor(ref);
    if (!snapshot.selectedWorkflow) return;
    // A relay hint supersedes a read that may already contain stale status.
    // readRuns interrupts that request and fences out its response.
    update(ref, (current) => ({ ...current, loading: { ...current.loading, runs: true } }));
    readRuns(ref, snapshot.selectedWorkflow.id, undefined);
  }

  function refreshRunsIfIdle(ref: WorkflowRepositoryRef): void {
    const snapshot = snapshotFor(ref);
    if (snapshot.loading.runs || snapshot.runsPage.loadingMore) return;
    refreshRuns(ref);
  }

  function loadJobs(ref: WorkflowRepositoryRef, runId: string): void {
    if (!enabled) return;
    update(ref, (snapshot) => ({
      ...snapshot,
      jobErrors: { ...snapshot.jobErrors, [runId]: undefined },
      loading: {
        ...snapshot.loading,
        jobs: snapshot.loading.jobs.includes(runId) ? snapshot.loading.jobs : [...snapshot.loading.jobs, runId],
      },
    }));
    run(
      `${workflowRepositoryKey(ref)}:jobs:${runId}`,
      "GET workflow run jobs",
      ref,
      (api) =>
        api
          .execute("GET workflow run jobs", (signal) =>
            providerUsesHostRoute(ref)
              ? api.client.WorkflowsService.listWorkflowRunJobsOnHost(
                  { ...providerHostRouteParams(ref), runId },
                  { signal },
                )
              : api.client.WorkflowsService.listWorkflowRunJobs({ ...providerRouteParams(ref), runId }, { signal }),
          )
          .pipe(Effect.flatMap((response) => verifyRepository(ref, response))),
      {
        onFailure: (error) =>
          update(ref, (snapshot) => ({
            ...snapshot,
            jobErrors: { ...snapshot.jobErrors, [runId]: error },
            loading: { ...snapshot.loading, jobs: snapshot.loading.jobs.filter((id) => id !== runId) },
          })),
        onSuccess: (page) =>
          update(ref, (snapshot) => ({
            ...snapshot,
            jobs: { ...snapshot.jobs, [runId]: page.items ?? [] },
            jobErrors: { ...snapshot.jobErrors, [runId]: undefined },
            loading: { ...snapshot.loading, jobs: snapshot.loading.jobs.filter((id) => id !== runId) },
          })),
      },
    );
  }

  function setDispatch(ref: WorkflowRepositoryRef, workflowId: string, state: WorkflowDispatchState | null): void {
    update(ref, (snapshot) => {
      const { [workflowId]: _previous, ...dispatches } = snapshot.dispatches;
      return { ...snapshot, dispatches: state === null ? dispatches : { ...dispatches, [workflowId]: state } };
    });
  }

  function dispatch(input: WorkflowDispatchInput): void {
    if (!enabled) return;
    const { ref, workflowId } = input;
    if (snapshotFor(ref).dispatches[workflowId]?.kind === "pending") return;
    setDispatch(ref, workflowId, { kind: "pending" });
    run(
      `${workflowRepositoryKey(ref)}:dispatch:${workflowId}`,
      "POST workflow dispatch",
      ref,
      (api) =>
        api.execute("POST workflow dispatch", (signal) =>
          providerUsesHostRoute(ref)
            ? api.client.WorkflowsService.dispatchWorkflowOnHost(
                { ...providerHostRouteParams(ref), workflowId },
                { expected_definition_sha: input.expectedDefinitionSha, inputs: input.inputs, ref: input.dispatchRef },
                { signal },
              )
            : api.client.WorkflowsService.dispatchWorkflow(
                { ...providerRouteParams(ref), workflowId },
                { expected_definition_sha: input.expectedDefinitionSha, inputs: input.inputs, ref: input.dispatchRef },
                { signal },
              ),
        ),
      {
        onFailure: (error) => {
          // The dialog showing the outcome may be closed by now.
          if (isProviderRefusal(error)) {
            showFlash(providerMutationFailureMessage(error, "failed to run workflow"), { tone: "danger" });
          }
          setDispatch(
            ref,
            workflowId,
            isOutcomeUncertain(error) ? { kind: "uncertain", error } : { kind: "failed", error },
          );
        },
        onSuccess: (response) => {
          const dispatchId = response.dispatch_id;
          if (response.run) {
            let named = response.run;
            update(ref, (snapshot) => {
              if (snapshot.selectedWorkflow?.id !== workflowId) return snapshot;
              const merged = mergeNamedRun(snapshot.runs, named);
              named = merged.run;
              return { ...snapshot, runs: merged.runs };
            });
            setDispatch(ref, workflowId, { kind: "succeeded", dispatchId, run: named });
          } else {
            setDispatch(ref, workflowId, { kind: "unresolved", dispatchId });
          }
          const early = earlyProgress.get(dispatchId);
          if (early) {
            earlyProgress.delete(dispatchId);
            applyDispatchProgress(early);
          }
        },
      },
    );
  }

  function newDispatchCycle(ref: WorkflowRepositoryRef, workflowId: string): void {
    setDispatch(ref, workflowId, null);
  }

  function applyDispatchProgress(event: WorkflowDispatchProgressEvent): void {
    const key = workflowRepositoryKey({
      provider: event.provider,
      platformHost: event.platform_host,
      repositoryKey: repositoryKeyFromWire(event),
    });
    const snapshot = snapshots[key];
    if (!snapshot) return;
    const run = isWorkflowRun(event.run) ? event.run : undefined;
    const cycle = snapshot.dispatches[event.workflow_id];
    if (cycle?.kind === "pending") earlyProgress.set(event.dispatch_id, event);
    update(snapshot.ref, (current) => {
      const runs =
        run && current.selectedWorkflow?.id === event.workflow_id ? upsertRun(current.runs, run) : current.runs;
      const owned = cycle !== undefined && "dispatchId" in cycle && cycle.dispatchId === event.dispatch_id;
      let dispatches = current.dispatches;
      if (owned) {
        const state: WorkflowDispatchState =
          event.status === "unresolved"
            ? { kind: "unresolved", dispatchId: event.dispatch_id }
            : {
                kind: event.status === "timed_out" ? "timed_out" : "succeeded",
                dispatchId: event.dispatch_id,
                ...(run !== undefined && { run }),
              };
        dispatches = { ...current.dispatches, [event.workflow_id]: state };
      }
      return { ...current, runs, dispatches };
    });
  }

  function setEnabled(nextEnabled: boolean): void {
    enabled = nextEnabled;
    if (nextEnabled) return;
    for (const execution of executions.values()) execution.interrupt();
    executions.clear();
    generations.clear();
    earlyProgress.clear();
    snapshots = {};
  }

  return {
    loadCatalog,
    refreshCatalog,
    selectWorkflow,
    refreshRuns,
    refreshRunsIfIdle,
    loadMoreRuns,
    loadJobs,
    dispatch,
    newDispatchCycle,
    applyDispatchProgress,
    setEnabled,
    getSnapshot: (ref) => snapshots[workflowRepositoryKey(ref)] ?? null,
    getCatalog: (ref) => snapshots[workflowRepositoryKey(ref)]?.catalog ?? null,
    getEnvironments: (ref) => snapshots[workflowRepositoryKey(ref)]?.catalog?.environments ?? [],
    getSelectedWorkflow: (ref) => snapshots[workflowRepositoryKey(ref)]?.selectedWorkflow ?? null,
    getRuns: (ref) => snapshots[workflowRepositoryKey(ref)]?.runs ?? [],
    getJobs: (ref, runId) => snapshots[workflowRepositoryKey(ref)]?.jobs[runId] ?? [],
    getLoading: (ref) => snapshots[workflowRepositoryKey(ref)]?.loading ?? notLoading,
    getDispatch: (ref, workflowId) => snapshots[workflowRepositoryKey(ref)]?.dispatches[workflowId] ?? null,
  };
}
