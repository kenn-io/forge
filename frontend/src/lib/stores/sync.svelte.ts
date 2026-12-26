import { Deferred, Duration, Effect, Option } from "effect";
import { pollWhileVisible } from "../effect/poll-while-visible.js";
import type { AppRuntime, AppServices } from "../app/runtime.js";
import { executeGeneratedApiRequest, type GeneratedApi } from "../api/generated-api.js";
import { isTransientPickerReadFailure, retryIdempotentRead } from "../api/retry-policy.js";
import { ApiProblemError } from "../api/effect-errors.js";
import { ProblemCodes } from "../api/problems.js";
import type { FullSyncStatus, TriggerSyncResponse } from "../api/generated/models/index.js";
import type { RateLimitsResponse, SyncStatus } from "../api/types.js";
import { SyncWorkflow, type SyncReadError } from "./sync-workflow.js";

export interface SyncStoreOptions {
  runtime: AppRuntime;
  getPriorityRepos?: (() => string | undefined) | undefined;
  // Runs when a polled status read reaches the hub while provider data is
  // marked unavailable. Defaults to marking it available.
  onHubAnswered?: (() => Effect.Effect<void, never, AppServices>) | undefined;
}

export function readErrorMessage(error: SyncReadError, fallback: string): string {
  if (error._tag === "ApiProblemError") {
    return error.problem.detail ?? error.problem.title ?? fallback;
  }
  return "Could not reach Kenn Forge";
}

type SyncReceipt = Required<Pick<TriggerSyncResponse, "instance_id" | "generation">>;

function isSyncReceipt(accepted: TriggerSyncResponse | undefined): accepted is TriggerSyncResponse & SyncReceipt {
  return (
    !!accepted &&
    !!accepted.instance_id &&
    typeof accepted.generation === "number" &&
    Number.isSafeInteger(accepted.generation) &&
    accepted.generation >= 1
  );
}

function waitFailure(message: string) {
  return Effect.fail(
    new ApiProblemError({
      operation: "wait for sync",
      problem: { code: ProblemCodes.serviceUnavailable, detail: message },
    }),
  );
}

function lastRunAdvanced(previous: string, next: string): boolean {
  if (next === "") return false;
  if (previous === "") return true;
  return Date.parse(next) > Date.parse(previous);
}

function parsePriorityRepos(value: string | undefined): string[] {
  return (value ?? "")
    .split(",")
    .map((part) => part.trim())
    .filter((part) => part !== "");
}

export function createSyncStore(opts: SyncStoreOptions) {
  const runtime = opts.runtime;
  const getPriorityRepos = opts.getPriorityRepos ?? (() => undefined);

  let status = $state<SyncStatus | null>(null);
  let providerAvailable = $state(true);
  let rateLimits = $state.raw<RateLimitsResponse>({ provider_pools: {}, local_ceilings: {} });
  let wasRunning = false;
  let onSyncCompleteOnce: (() => void) | null = null;
  const syncCompleteListeners = new Set<() => void>();
  const statusObservers = new Set<(next: SyncStatus | null, fresh: boolean, failure?: SyncReadError) => void>();
  let receiptEpoch = 0;
  let currentIntervalMs = 30_000;
  let liveUpdatesConnected = false;
  let refreshGeneration = 0;
  // The trigger endpoint can acknowledge before status observes the new run.
  // Retain the optimistic state until status reports running or advances past
  // the authoritative pre-trigger completion time.
  let triggeredSyncLastRunAt: string | null | undefined;
  let pollWakeSignal: Deferred.Deferred<void> | null = null;

  function getSyncState(): SyncStatus | null {
    return status;
  }

  function getRateLimits(): RateLimitsResponse {
    return rateLimits;
  }

  function getProviderAvailable(): boolean {
    return providerAvailable;
  }

  function setProviderAvailable(available: boolean): void {
    providerAvailable = available;
  }

  function setLiveUpdatesConnected(connected: boolean): void {
    liveUpdatesConnected = connected;
    adjustPollingSpeed(status?.running ?? false);
  }

  function onNextSyncComplete(fn: () => void): void {
    onSyncCompleteOnce = fn;
  }

  function subscribeSyncComplete(fn: () => void): () => void {
    syncCompleteListeners.add(fn);
    return () => {
      syncCompleteListeners.delete(fn);
    };
  }

  // For list reloads that the server's end-of-sync data_changed already
  // covers: while live updates are connected, that event reloads the visible
  // list, so reloading here as well would read every list twice per sync.
  function subscribeSyncCompleteWithoutLiveUpdates(fn: () => void): () => void {
    return subscribeSyncComplete(() => {
      if (!liveUpdatesConnected) fn();
    });
  }

  function applySyncStatus(next: SyncStatus | null, fresh = false): void {
    if (next) for (const observer of statusObservers) observer(next, fresh);
    const isRunning = next?.running ?? false;
    if (triggeredSyncLastRunAt !== undefined) {
      const nextLastRunAt = next?.last_run_at ?? "";
      if (isRunning || (triggeredSyncLastRunAt !== null && lastRunAdvanced(triggeredSyncLastRunAt, nextLastRunAt))) {
        triggeredSyncLastRunAt = undefined;
      } else {
        return;
      }
    }

    status = next;
    if (wasRunning && !isRunning) {
      if (onSyncCompleteOnce) {
        const callback = onSyncCompleteOnce;
        onSyncCompleteOnce = null;
        callback();
      }
      for (const listener of syncCompleteListeners) listener();
    }
    wasRunning = isRunning;
    adjustPollingSpeed(isRunning);
  }

  // A settled receipt proves the accepted run finished, so the optimistic
  // pre-trigger gate must not hold back the status that reports it.
  function settleTriggeredSync(
    resume: ((effect: Effect.Effect<void, SyncReadError>) => void) | undefined,
    outcome: Effect.Effect<void, SyncReadError>,
  ): void {
    triggeredSyncLastRunAt = undefined;
    resume?.(outcome);
  }

  // Same fence as reconcileSyncStatusProgram, for a status read alone.
  function fencedSyncStatusRead() {
    const generation = refreshGeneration;
    const epoch = receiptEpoch;
    return syncStatusRead().pipe(
      Effect.tap((next) =>
        Effect.sync(() => {
          if (generation === refreshGeneration) applySyncStatus(next, epoch === receiptEpoch && epoch > 0);
        }),
      ),
    );
  }

  function syncStatusRead() {
    return Effect.suspend(() => {
      const epoch = receiptEpoch;
      return executeGeneratedApiRequest("GET /sync/status", (client, signal) =>
        client.SyncService.getSyncStatus(undefined, { signal }),
      ).pipe(
        retryIdempotentRead,
        Effect.tapError((failure) =>
          Effect.sync(() => {
            // Live progress can supersede a status snapshot, but it cannot
            // resolve an HTTP read failure. Only reads started after sync
            // acceptance can fail the wait for that accepted sync.
            for (const observer of statusObservers) observer(null, epoch === receiptEpoch && epoch > 0, failure);
          }),
        ),
      );
    });
  }

  function rateLimitsRead() {
    return executeGeneratedApiRequest("GET /rate-limits", (client) => client.SyncService.getRateLimits()).pipe(
      retryIdempotentRead,
    );
  }

  function refreshSyncStatusProgram() {
    const generation = refreshGeneration;
    const epoch = receiptEpoch;
    return Effect.gen(function* () {
      const workflow = yield* SyncWorkflow;
      const snapshot = yield* workflow.refresh(generation, syncStatusRead(), rateLimitsRead());
      const hubAnswered = Option.isSome(snapshot.status);
      // Rate limits never arrive through sync status events, so apply them
      // even when an SSE status event advanced refreshGeneration mid-flight.
      yield* Effect.sync(() => {
        if (Option.isSome(snapshot.rateLimits)) {
          rateLimits = snapshot.rateLimits.value;
        }
        if (generation === refreshGeneration && Option.isSome(snapshot.status)) {
          applySyncStatus(snapshot.status.value, epoch === receiptEpoch && epoch > 0);
        }
      });
      return hubAnswered;
    });
  }

  function refreshSyncStatus(): void {
    runtime.runCommand(refreshSyncStatusProgram(), {
      operation: "refresh sync status",
      safeContext: {},
      onFailure: () => {},
    });
  }

  const refreshSyncStatusEffect = Effect.suspend(refreshSyncStatusProgram);

  // Rate limits never arrive through sync status events, so this read is not
  // tied to refreshGeneration: a status event that lands while it is in flight
  // must not discard it. Use it after a change that moves a quota or ceiling.
  function refreshRateLimits(): void {
    runtime.runCommand(
      rateLimitsRead().pipe(
        Effect.map((next) => {
          rateLimits = next;
        }),
      ),
      {
        operation: "refresh rate limits",
        safeContext: {},
        onFailure: () => {},
      },
    );
  }

  function reconcileSyncStatusProgram() {
    const generation = refreshGeneration;
    const epoch = receiptEpoch;
    return Effect.gen(function* () {
      const [nextStatus, nextRateLimits] = yield* Effect.all([syncStatusRead(), Effect.option(rateLimitsRead())], {
        concurrency: "unbounded",
      });
      yield* Effect.sync(() => {
        if (Option.isSome(nextRateLimits)) rateLimits = nextRateLimits.value;
        if (generation === refreshGeneration) {
          applySyncStatus(nextStatus, epoch === receiptEpoch && epoch > 0);
        }
      });
    });
  }

  const reconcileSyncStatusEffect = Effect.suspend(reconcileSyncStatusProgram);

  function setSyncStatus(next: SyncStatus): void {
    refreshGeneration += 1;
    applySyncStatus(next);
  }

  function triggeredSyncProgram<A>(request: Effect.Effect<A, SyncReadError, GeneratedApi>, retry = false) {
    let previous = status;
    refreshGeneration += 1;
    let baselineLastRunAt = previous ? (previous.last_run_at ?? "") : null;

    return Effect.gen(function* () {
      if (previous === null && !retry) {
        const baseline = yield* Effect.option(syncStatusRead());
        baselineLastRunAt = Option.isSome(baseline) ? (baseline.value.last_run_at ?? "") : null;
      }
      yield* Effect.sync(() => {
        triggeredSyncLastRunAt = baselineLastRunAt;
        status = {
          ...(previous?.relay && { relay: previous.relay }),
          ...(previous?.repo_errors && { repo_errors: previous.repo_errors }),
          running: true,
          last_run_at: baselineLastRunAt ?? "",
          last_error: "",
        };
        wasRunning = true;
        adjustPollingSpeed(true);
      });
      const attempt = Effect.suspend(() => {
        if (triggeredSyncLastRunAt === undefined && status) {
          previous = status;
          triggeredSyncLastRunAt = status.last_run_at ?? "";
          status = { ...status, running: true };
          wasRunning = true;
          refreshGeneration += 1;
          adjustPollingSpeed(true);
        }
        return request;
      });
      const result = yield* retry
        ? retryIdempotentRead(
            attempt,
            (failure) =>
              isTransientPickerReadFailure(failure) &&
              !(failure instanceof ApiProblemError && failure.problem.code === ProblemCodes.serviceUnavailable),
          )
        : request;
      if (!retry) yield* Effect.suspend(refreshSyncStatusProgram);
      return result;
    }).pipe(
      Effect.tapError((failure) =>
        Effect.sync(() => {
          triggeredSyncLastRunAt = undefined;
          status = {
            ...(previous?.relay && { relay: previous.relay }),
            ...(previous?.repo_errors && { repo_errors: previous.repo_errors }),
            running: false,
            last_run_at: previous?.last_run_at ?? baselineLastRunAt ?? "",
            last_error: readErrorMessage(failure, "failed to trigger sync"),
          };
          wasRunning = false;
          adjustPollingSpeed(false);
        }),
      ),
      Effect.onInterrupt(() =>
        Effect.sync(() => {
          if (triggeredSyncLastRunAt === undefined) return;
          triggeredSyncLastRunAt = undefined;
          status = previous;
          wasRunning = previous?.running ?? false;
          adjustPollingSpeed(wasRunning);
        }),
      ),
    );
  }

  function runTriggeredSync(request: Effect.Effect<unknown, SyncReadError, GeneratedApi>): void {
    runtime.runCommand(triggeredSyncProgram(request), {
      operation: "trigger provider sync",
      safeContext: {},
      onFailure: () => {},
    });
  }

  function fullSyncRequest() {
    const priorityRepos = parsePriorityRepos(getPriorityRepos());
    return executeGeneratedApiRequest("POST /sync", (client, signal) =>
      client.SyncService.triggerSync(priorityRepos.length > 0 ? { priority_repo: priorityRepos } : undefined, {
        signal,
      }),
    );
  }

  function triggerSyncEffect() {
    return triggeredSyncProgram(fullSyncRequest());
  }

  function triggerOnboardingSyncEffect() {
    return Effect.gen(function* () {
      const previous = status;
      let receipt: SyncReceipt | undefined;
      let acceptedEpoch = 0;
      let lastObserved: SyncStatus | undefined;
      const observed = new Map<string, FullSyncStatus>();
      let outcome: Effect.Effect<void, SyncReadError> | undefined;
      let resume: ((effect: Effect.Effect<void, SyncReadError>) => void) | undefined;
      const observe = (next: SyncStatus | null, fresh: boolean, failure?: SyncReadError) => {
        if (outcome) return;
        if (failure) {
          if (receipt && fresh && acceptedEpoch === receiptEpoch && !isTransientPickerReadFailure(failure)) {
            outcome = waitFailure(readErrorMessage(failure, "Could not read sync status."));
            status = lastObserved ?? previous;
            wasRunning = status?.running ?? false;
            adjustPollingSpeed(wasRunning);
            settleTriggeredSync(resume, outcome);
          }
          return;
        }
        if (!next) return;
        lastObserved = next;
        const full = next.full_sync;
        if (!full) return;
        if (receipt && full.instance_id !== receipt.instance_id) {
          if (fresh) outcome = waitFailure("Sync service restarted.");
        } else {
          const previous = observed.get(full.instance_id);
          if (!previous || full.settled_generation >= previous.settled_generation) observed.set(full.instance_id, full);
        }
        const latest = receipt && observed.get(receipt.instance_id);
        if (receipt && latest) {
          if (latest.successful_generation >= receipt.generation) outcome = Effect.void;
          else if (latest.settled_generation >= receipt.generation)
            outcome = waitFailure(latest.last_error || "Sync failed. Retry sync.");
        }
        if (outcome) settleTriggeredSync(resume, outcome);
      };
      yield* Effect.sync(() => statusObservers.add(observe));
      return yield* Effect.gen(function* () {
        const accepted = yield* triggeredSyncProgram(fullSyncRequest(), true);
        if (!isSyncReceipt(accepted)) {
          return yield* waitFailure("Could not confirm sync status.");
        }
        receipt = { instance_id: accepted.instance_id, generation: accepted.generation };
        acceptedEpoch = ++receiptEpoch;
        const latest = observed.get(receipt.instance_id);
        if (latest) {
          const saved = lastObserved;
          observe({ running: false, full_sync: latest }, false);
          lastObserved = saved;
        }
        if (outcome) {
          if (lastObserved) applySyncStatus(lastObserved);
          return yield* outcome;
        }
        const wait = Effect.callback<void, SyncReadError>((callback) => {
          resume = callback;
          if (outcome) callback(outcome);
        });
        const refresh = Effect.suspend(fencedSyncStatusRead).pipe(Effect.ignore, Effect.andThen(Effect.never));
        return yield* Effect.raceFirst(wait, refresh);
      }).pipe(
        Effect.onInterrupt(() =>
          Effect.sync(() => {
            if (triggeredSyncLastRunAt === undefined && !lastObserved) return;
            triggeredSyncLastRunAt = undefined;
            status = lastObserved ?? previous;
            wasRunning = status?.running ?? false;
            adjustPollingSpeed(wasRunning);
          }),
        ),
        Effect.ensuring(Effect.sync(() => statusObservers.delete(observe))),
      );
    });
  }

  function triggerSync(): void {
    runtime.runCommand(triggerSyncEffect(), {
      operation: "trigger provider sync",
      safeContext: {},
      onFailure: () => {},
    });
  }

  function triggerRepoSync(repo: string): void {
    runTriggeredSync(
      executeGeneratedApiRequest("POST /sync", (client) => client.SyncService.triggerSync({ only_repo: [repo] })),
    );
  }

  function adjustPollingSpeed(running: boolean): void {
    const targetMs = running && !liveUpdatesConnected ? 2_000 : 30_000;
    if (targetMs === currentIntervalMs) return;
    currentIntervalMs = targetMs;
    const signal = pollWakeSignal;
    if (signal !== null) {
      runtime.runCommand(Deferred.succeed(signal, undefined), {
        operation: "wake sync polling for cadence change",
        safeContext: { intervalMs: targetMs },
        onFailure: () => {},
      });
    }
  }

  const waitForPollingCadence = Effect.gen(function* () {
    const signal = yield* Deferred.make<void>();
    const intervalMs = currentIntervalMs;
    yield* Effect.sync(() => {
      pollWakeSignal = signal;
    });
    yield* Effect.raceFirst(Effect.sleep(Duration.millis(intervalMs)), Deferred.await(signal)).pipe(
      Effect.ensuring(
        Effect.sync(() => {
          if (pollWakeSignal === signal) pollWakeSignal = null;
        }),
      ),
    );
  });

  const restoreProviderAvailability =
    opts.onHubAnswered ??
    (() =>
      Effect.sync(() => {
        providerAvailable = true;
      }));

  // On a spoke the status read goes through the hub. A read that timed out
  // marks provider data unavailable without dropping the hub event stream,
  // so no hub_connection_changed event arrives to clear it; a later status
  // read that the hub answers does.
  const pollSyncStatus = Effect.suspend(refreshSyncStatusProgram).pipe(
    Effect.andThen((hubAnswered) => (hubAnswered && !providerAvailable ? restoreProviderAvailability() : Effect.void)),
  );

  const pollingEffect = pollWhileVisible(pollSyncStatus, waitForPollingCadence, {
    immediate: true,
  }).pipe(
    Effect.ensuring(
      Effect.sync(() => {
        pollWakeSignal = null;
      }),
    ),
  );

  return {
    getSyncState,
    getRateLimits,
    getProviderAvailable,
    setProviderAvailable,
    setLiveUpdatesConnected,
    onNextSyncComplete,
    subscribeSyncComplete,
    subscribeSyncCompleteWithoutLiveUpdates,
    refreshSyncStatus,
    refreshRateLimits,
    refreshSyncStatusEffect,
    reconcileSyncStatusEffect,
    setSyncStatus,
    triggerSyncEffect,
    triggerOnboardingSyncEffect,
    triggerSync,
    triggerRepoSync,
    pollingEffect,
  };
}

export type SyncStore = ReturnType<typeof createSyncStore>;
