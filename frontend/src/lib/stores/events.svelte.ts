import { whileVisible } from "@kenn-io/kit-ui";
import { Deferred, Effect } from "effect";
import { untrack } from "svelte";
import type { AppRuntime, AppServices } from "../app/runtime.js";
import { getStreamEventsUrl } from "../api/generated/system/system.js";
import { configuredAPIPath } from "../api/runtime-base.js";
import type { SyncStatus } from "../api/types.js";
import {
  providerEventsProgram,
  type ConfigChangedEvent,
  type HubConnectionChangedEvent,
  type DeferredMergeCompletedEvent,
  type PRCIRefreshedEvent,
  type PRCIRefreshQueuedEvent,
  type PRDetailRefreshedEvent,
  type ProviderEvent,
  type ProviderEventsConnectionState,
  type ProviderEventsError,
  type ReconnectStaleEvent,
  type WorkspacePRAssociatedEvent,
  type WorkspacePRRefreshQueuedEvent,
  type WorkspacePushedHeadChangedEvent,
  type WorkspaceCreatedEvent,
  type WorkspaceDeletedEvent,
  type WorkspaceStatusEvent,
  type WorkflowDispatchProgressEvent,
  type WorklistsChangedEvent,
} from "./provider-events-workflow.js";

export interface EventsStoreOptions {
  readonly runtime: AppRuntime;
  readonly getBasePath?: () => string;
  readonly onConnectionStateChange?: (state: ProviderEventsConnectionState) => void;
  readonly onDataChanged?: () => Effect.Effect<void, ProviderEventsError, AppServices>;
  readonly onSyncStatus?: (status: SyncStatus) => Effect.Effect<void, ProviderEventsError, AppServices>;
  readonly onHubConnectionChanged?: (
    event: HubConnectionChangedEvent,
  ) => Effect.Effect<void, ProviderEventsError, AppServices>;
  readonly onConfigChanged?: (event: ConfigChangedEvent) => Effect.Effect<void, ProviderEventsError, AppServices>;
  readonly onReconnectStale?: (event: ReconnectStaleEvent) => Effect.Effect<void, ProviderEventsError, AppServices>;
  readonly onWorkspaceCreated?: (event: WorkspaceCreatedEvent) => Effect.Effect<void, ProviderEventsError, AppServices>;
  readonly onWorkspaceStatus?: (event: WorkspaceStatusEvent) => Effect.Effect<void, ProviderEventsError, AppServices>;
  readonly onWorkspaceDeleted?: (event: WorkspaceDeletedEvent) => Effect.Effect<void, ProviderEventsError, AppServices>;
  readonly onWorkspacePushedHeadChanged?: (
    event: WorkspacePushedHeadChangedEvent,
  ) => Effect.Effect<void, ProviderEventsError, AppServices>;
  readonly onWorkspacePRAssociated?: (
    event: WorkspacePRAssociatedEvent,
  ) => Effect.Effect<void, ProviderEventsError, AppServices>;
  readonly onWorkspacePRRefreshQueued?: (
    event: WorkspacePRRefreshQueuedEvent,
  ) => Effect.Effect<void, ProviderEventsError, AppServices>;
  readonly onPRDetailRefreshed?: (
    event: PRDetailRefreshedEvent,
  ) => Effect.Effect<void, ProviderEventsError, AppServices>;
  readonly onPRCIRefreshQueued?: (
    event: PRCIRefreshQueuedEvent,
  ) => Effect.Effect<void, ProviderEventsError, AppServices>;
  readonly onPRCIRefreshed?: (event: PRCIRefreshedEvent) => Effect.Effect<void, ProviderEventsError, AppServices>;
  readonly onDeferredMergeCompleted?: (
    event: DeferredMergeCompletedEvent,
  ) => Effect.Effect<void, ProviderEventsError, AppServices>;
  readonly onWorklistsChanged?: (event: WorklistsChangedEvent) => Effect.Effect<void, ProviderEventsError, AppServices>;
  readonly onWorkflowDispatchProgress?: (
    event: WorkflowDispatchProgressEvent,
  ) => Effect.Effect<void, ProviderEventsError, AppServices>;
  readonly onTerminalFailure?: (message: string) => void;
  readonly onRecoverableFailure?: (message: string) => void;
}

export type WorkspaceEventsNotification = { readonly type: "open" } | ProviderEvent;

export function createEventsStore(opts: EventsStoreOptions) {
  const getBasePath = opts.getBasePath ?? (() => "/");
  let connectionState = $state<ProviderEventsConnectionState>("disconnected");
  let lastError = $state<string | null>(null);
  let reconnectSignal: Deferred.Deferred<void> | null = null;
  let streamRestartSignal: Deferred.Deferred<void> | null = null;
  let workspaceSelectionSequence = 0;
  const workspaceSelections = new Map<number, string>();
  const workspaceEventSubscribers = new Set<(event: WorkspaceEventsNotification) => void>();

  function setConnectionState(state: ProviderEventsConnectionState): void {
    connectionState = state;
    opts.onConnectionStateChange?.(state);
  }

  function notifyWorkspaceEventSubscribers(event: WorkspaceEventsNotification): void {
    for (const subscriber of workspaceEventSubscribers) subscriber(event);
  }

  function selectedWorkspaceId(): string | undefined {
    return Array.from(workspaceSelections.values()).at(-1);
  }

  function buildURL(): string {
    const workspaceId = selectedWorkspaceId();
    return configuredAPIPath(
      getStreamEventsUrl(workspaceId === undefined ? {} : { workspace_id: workspaceId }),
      getBasePath(),
    );
  }

  function dispatch(event: ProviderEvent): Effect.Effect<void, ProviderEventsError, AppServices> {
    const consequence = (() => {
      switch (event.type) {
        case "data_changed":
          return opts.onDataChanged?.() ?? Effect.void;
        case "sync_status":
          return opts.onSyncStatus?.(event.payload) ?? Effect.void;
        case "hub_connection_changed":
          return opts.onHubConnectionChanged?.(event.payload) ?? Effect.void;
        case "config.changed":
          return opts.onConfigChanged?.(event.payload) ?? Effect.void;
        case "reconnect.stale":
          return opts.onReconnectStale?.(event.payload) ?? Effect.void;
        case "workspace_created":
          return opts.onWorkspaceCreated?.(event.payload) ?? Effect.void;
        case "workspace_status":
          return opts.onWorkspaceStatus?.(event.payload) ?? Effect.void;
        case "workspace_deleted":
          return opts.onWorkspaceDeleted?.(event.payload) ?? Effect.void;
        case "workspace_pushed_head_changed":
          return opts.onWorkspacePushedHeadChanged?.(event.payload) ?? Effect.void;
        case "workspace_pr_associated":
          return opts.onWorkspacePRAssociated?.(event.payload) ?? Effect.void;
        case "workspace_pr_refresh_queued":
          return opts.onWorkspacePRRefreshQueued?.(event.payload) ?? Effect.void;
        case "pr_detail_refreshed":
          return opts.onPRDetailRefreshed?.(event.payload) ?? Effect.void;
        case "pr_ci_refresh_queued":
          return opts.onPRCIRefreshQueued?.(event.payload) ?? Effect.void;
        case "pr_ci_refreshed":
          return opts.onPRCIRefreshed?.(event.payload) ?? Effect.void;
        case "deferred_merge_completed":
          return opts.onDeferredMergeCompleted?.(event.payload) ?? Effect.void;
        case "workflow_dispatch_progress":
          return opts.onWorkflowDispatchProgress?.(event.payload) ?? Effect.void;
        case "worklists_changed":
          return opts.onWorklistsChanged?.(event.payload) ?? Effect.void;
        case "workspace_diff_ready":
        case "workspace_diff_changed":
        case "workflow_runs_changed":
          return Effect.void;
      }
    })();
    return Effect.sync(() => notifyWorkspaceEventSubscribers(event)).pipe(Effect.andThen(consequence));
  }

  const streamAttempt = Effect.gen(function* () {
    const visible = yield* Deferred.make<void>();
    const hide = yield* Deferred.make<void>();
    const waitedForVisibility = document.hidden;
    yield* Effect.acquireRelease(
      Effect.sync(() =>
        whileVisible(() => {
          Deferred.doneUnsafe(visible, Effect.void);
          return () => Deferred.doneUnsafe(hide, Effect.void);
        }),
      ),
      (dispose) => Effect.sync(dispose),
    );
    yield* Deferred.await(visible);
    lastError = null;
    const restart = yield* Deferred.make<void>();
    yield* Effect.sync(() => {
      streamRestartSignal = restart;
    });
    const url = buildURL();
    const hidden = yield* Effect.raceAllFirst([
      providerEventsProgram({
        url,
        waitedForVisibility,
        onState: (state) => {
          setConnectionState(state);
          if (state === "connected") notifyWorkspaceEventSubscribers({ type: "open" });
        },
        onEvent: dispatch,
        onConsequenceFailure: (failure) => {
          const message = `A live update could not refresh ${failure.operation}; later updates will continue.`;
          lastError = message;
          opts.onRecoverableFailure?.(message);
        },
      }).pipe(Effect.as(false)),
      Effect.as(Deferred.await(restart), false),
      Effect.as(Deferred.await(hide), true),
    ]).pipe(
      Effect.ensuring(
        Effect.sync(() => {
          if (streamRestartSignal === restart) streamRestartSignal = null;
        }),
      ),
    );
    if (hidden) setConnectionState("disconnected");
  });

  const waitForReconnect = Effect.gen(function* () {
    const signal = yield* Deferred.make<void>();
    yield* Effect.sync(() => {
      reconnectSignal = signal;
    });
    yield* Deferred.await(signal);
    yield* Effect.sync(() => {
      if (reconnectSignal === signal) reconnectSignal = null;
    });
  });

  const streamEffect = Effect.forever(
    streamAttempt.pipe(
      Effect.scoped,
      Effect.catch((failure) =>
        Effect.sync(() => {
          setConnectionState("disconnected");
          lastError = `Live updates stopped: ${failure.operation}`;
          opts.onTerminalFailure?.(lastError);
        }).pipe(Effect.andThen(waitForReconnect)),
      ),
    ),
  ).pipe(
    Effect.ensuring(
      Effect.sync(() => {
        reconnectSignal = null;
        setConnectionState("disconnected");
      }),
    ),
  );

  function reconnect(): void {
    const signal = reconnectSignal;
    if (signal === null) return;
    opts.runtime.runCommand(Deferred.succeed(signal, undefined), {
      operation: "reconnect provider events",
      safeContext: {},
      onFailure: () => {},
    });
  }

  function restartForWorkspaceSelection(): void {
    const signal = streamRestartSignal;
    if (signal === null) return;
    opts.runtime.runCommand(Deferred.succeed(signal, undefined), {
      operation: "reconnect provider events for workspace selection",
      safeContext: {},
      onFailure: () => {},
    });
  }

  function selectWorkspace(workspaceId: string): () => void {
    const previous = selectedWorkspaceId();
    workspaceSelectionSequence += 1;
    const selection = workspaceSelectionSequence;
    workspaceSelections.set(selection, workspaceId);
    if (selectedWorkspaceId() !== previous) restartForWorkspaceSelection();
    return () => {
      const beforeRelease = selectedWorkspaceId();
      workspaceSelections.delete(selection);
      if (selectedWorkspaceId() !== beforeRelease) restartForWorkspaceSelection();
    };
  }

  function subscribeWorkspaceEvents(subscriber: (event: WorkspaceEventsNotification) => void): () => void {
    workspaceEventSubscribers.add(subscriber);
    // Subscribing can run inside a caller's effect; a later connection change
    // must not rerun that effect.
    if (untrack(() => connectionState) === "connected") subscriber({ type: "open" });
    return () => workspaceEventSubscribers.delete(subscriber);
  }

  function getConnectionState(): ProviderEventsConnectionState {
    return connectionState;
  }

  function getLastError(): string | null {
    return lastError;
  }

  return {
    streamEffect,
    reconnect,
    getConnectionState,
    getLastError,
    selectWorkspace,
    subscribeWorkspaceEvents,
  };
}

export type EventsStore = ReturnType<typeof createEventsStore>;
