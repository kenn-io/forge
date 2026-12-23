import { Effect } from "effect";
import { pollWhileVisible } from "./effect/poll-while-visible.js";
import { ApiProblemError } from "./api/effect-errors.js";
import { createRoborevClient } from "./api/roborev/client.js";
import type { RoborevClient } from "./api/roborev/client.js";
import { executeGeneratedApiRequest } from "./api/generated-api.js";
import { ProblemCodes } from "./api/problems.js";
import type { ProviderRouteRef } from "./api/provider-routes.js";
import { retryIdempotentRead } from "./api/retry-policy.js";
import type { HostStateAccessors, StoreInstances, UIConfig } from "./types.js";
import type { AppRuntime, AppServices } from "./app/runtime.js";
import type { ProviderEventsError } from "./stores/provider-events-workflow.js";
import type { PullsStoreOptions } from "./stores/pulls.svelte.js";
import type { IssuesStoreOptions } from "./stores/issues.svelte.js";
import type { DetailStoreOptions } from "./stores/detail.svelte.js";
import type { ActivityStoreOptions } from "./stores/activity.svelte.js";
import type { DiffStoreOptions } from "./stores/diff.svelte.js";
import { createPullsStore } from "./stores/pulls.svelte.js";
import { createIssuesStore } from "./stores/issues.svelte.js";
import { createDetailStore } from "./stores/detail.svelte.js";
import { createActivityStore } from "./stores/activity.svelte.js";
import { createSyncStore } from "./stores/sync.svelte.js";
import { createDiffStore } from "./stores/diff.svelte.js";
import { createDiffReviewDraftStore } from "./stores/diff-review-draft.svelte.js";
import { createRepoBrowserStore } from "./stores/repo-browser.svelte.js";
import { createGroupingStore } from "./stores/grouping.svelte.js";
import { createDetailActivityViewStore } from "./stores/detail-activity-view.svelte.js";
import { createCollapsedReposStore } from "./stores/collapsedRepos.svelte.js";
import { createSettingsStore } from "./stores/settings.svelte.js";
import { createPinnedQueryFiltersStore } from "./stores/pinned-query-filters.svelte.js";
import { SettingsWorkflow } from "./stores/settings-workflow.js";
import { createWorkflowActionsStore } from "./stores/workflow-actions.svelte.js";
import { ExternalContextWorkflow } from "./stores/external-context-workflow.svelte.js";
import { createWorkspaceItemSearchStore } from "./stores/workspace-item-search.svelte.js";
import { beginTerminalSettingsHydration } from "./stores/terminal-settings-persistence.js";
import { beginWorkspaceSettingsHydration } from "./stores/workspace-settings-persistence.js";
import { beginRoborevSettingsHydration } from "./stores/roborev-settings-persistence.js";
import { beginACPSettingsHydration } from "./stores/acp-settings-persistence.js";
import { applySettingsHydration } from "./stores/settings-hydration.js";
import { createEventsStore } from "./stores/events.svelte.js";
import { createWorklistsStore } from "./stores/worklists.svelte.js";
import type { PullRequestRouteRef, RoutedItemRef } from "./routes.js";
import { notifyWorkspaceDeleted } from "./stores/workspace-host.svelte.js";
import { isWorkspacePage, type Page } from "./stores/router.svelte.js";

export interface AppStoreOptions {
  runtime: AppRuntime;
  hostState?: HostStateAccessors;
  config?: UIConfig;
  getPage?: () => string;
  getActivitySelection?: () => RoutedItemRef | null;
  roborevBaseUrl?: string;
  /** `pullRequest` names the pull request an error is about, so the message can open it. */
  onError?: (msg: string, pullRequest?: PullRequestRouteRef) => void;
  onWarning?: (msg: string) => void;
  onNotification?: (msg: string) => void;
}

export interface AppStoreComposition {
  readonly stores: StoreInstances;
  readonly listAgentStatusPolling: Effect.Effect<void, never, AppServices>;
  readonly roborevClient?: RoborevClient;
}

// Each read keeps its own cadence, so one that stays pending cannot hold back the others.
function pollEachWhileVisible<R>(polls: ReadonlyArray<Effect.Effect<void, never, R>>) {
  return Effect.all(
    polls.map((poll) => pollWhileVisible(poll, "5 seconds", { immediate: true })),
    { concurrency: "unbounded", discard: true },
  );
}

export function createAppStores(options: AppStoreOptions): AppStoreComposition {
  const {
    runtime,
    hostState = {},
    config = {},
    getPage = () => "",
    getActivitySelection = () => null,
    roborevBaseUrl,
    onError,
    onWarning,
    onNotification,
  } = options;
  const appRuntime = runtime;
  const hs = hostState;
  const cfg = config;
  const gp = getPage;
  const getSelectedActivity = getActivitySelection;
  const roborevBase = roborevBaseUrl;
  const errorCb = onError;
  const warningCb = onWarning;
  const notificationCb = onNotification;
  const grouping = createGroupingStore();
  const detailActivityView = createDetailActivityViewStore();
  const collapsedRepos = createCollapsedReposStore();
  const settingsStore = createSettingsStore();
  const pinnedFiltersStore = createPinnedQueryFiltersStore();
  const resolveSearch = (surface: "pulls" | "issues" | "activity") => (typed: string | undefined) =>
    pinnedFiltersStore.activeQueryTokens(surface, settingsStore.getPinnedFilters(), typed);
  const workflowActions = createWorkflowActionsStore({ runtime: appRuntime });
  const workspaceItemSearch = createWorkspaceItemSearchStore(appRuntime);
  // Startup, the worklists view, and live updates all read worklists; the store
  // reports each failed read here so a hub outage raises the same banner.
  const worklistsStore = createWorklistsStore({ onReadFailure: noteHubFailure });
  const detailStarProjection: {
    current?: (ref: ProviderRouteRef, number: number, starred: boolean, envelopeTick: number) => void;
  } = {};

  const pullsOpts: PullsStoreOptions = { runtime: appRuntime };
  if (hs.getGlobalRepo) {
    pullsOpts.getGlobalRepo = hs.getGlobalRepo;
  }
  pullsOpts.getGroupByRepo = hs.getGroupByRepo ?? grouping.getGroupByRepo;
  pullsOpts.resolveSearchQuery = resolveSearch("pulls");
  pullsOpts.optimisticDetailStarUpdate = (ref, number, starred, envelopeTick) => {
    detailStarProjection.current?.(ref, number, starred, envelopeTick);
  };
  const pullsStore = createPullsStore(pullsOpts);

  const syncStore = createSyncStore({
    runtime: appRuntime,
    getPriorityRepos: hs.getGlobalRepo,
    onHubAnswered: () =>
      reconcileProviderStateAfterHubConnection().pipe(
        Effect.catch(() =>
          Effect.sync(() => errorCb?.("Forge reached the hub again but could not refresh the current view.")),
        ),
      ),
  });

  const activityOpts: ActivityStoreOptions = { runtime: appRuntime };
  if (hs.getGlobalRepo) {
    activityOpts.getGlobalRepo = hs.getGlobalRepo;
  }
  if (cfg.basePath != null) {
    const bp = cfg.basePath;
    activityOpts.getBasePath = () => bp;
  }
  activityOpts.resolveSearchQuery = resolveSearch("activity");
  const activityStore = createActivityStore(activityOpts);

  function reconcileActivityAfterDetailSync(): void {
    if (gp() !== "activity" && gp() !== "mobile-activity") {
      activityStore.markActivityStale();
      return;
    }
    appRuntime.runCommand(activityStore.reconcileActivityEffect(), {
      operation: "reconcile activity after detail sync",
      safeContext: {},
      onFailure: () => {},
    });
  }

  const detailOpts: DetailStoreOptions = {
    runtime: appRuntime,
    getPage: gp,
    getAirplaneMode: settingsStore.getAirplaneMode,
    onDetailSynchronized: reconcileActivityAfterDetailSync,
    pulls: {
      loadPulls: pullsStore.loadPulls,
      optimisticStarUpdate: pullsStore.optimisticStarUpdate,
    },
    sync: syncStore,
  };
  const detailStore = createDetailStore(detailOpts);
  detailStarProjection.current = detailStore.optimisticDetailStarUpdate;

  const issuesOpts: IssuesStoreOptions = {
    runtime: appRuntime,
    getPage: gp,
    getAirplaneMode: settingsStore.getAirplaneMode,
    onDetailSynchronized: reconcileActivityAfterDetailSync,
    sync: {
      refreshSyncStatus: syncStore.refreshSyncStatus,
    },
  };
  if (hs.getGlobalRepo) {
    issuesOpts.getGlobalRepo = hs.getGlobalRepo;
  }
  issuesOpts.supportsIssuePRReferences = () => {
    return settingsStore.getConfiguredRepos().some((repo) => repo.issue_pr_references);
  };
  issuesOpts.getGroupByRepo = hs.getGroupByRepo ?? grouping.getGroupByRepo;
  issuesOpts.resolveSearchQuery = resolveSearch("issues");
  const issuesStore = createIssuesStore(issuesOpts);

  const diffOpts: DiffStoreOptions = { runtime: appRuntime };
  const diffStore = createDiffStore(diffOpts);
  const repoBrowserStore = createRepoBrowserStore();
  const diffReviewDraftStore = createDiffReviewDraftStore({
    runtime: appRuntime,
    onPublished: (ref, number) =>
      detailStore.refreshDetailOnlyEffect(ref.owner, ref.name, number, {
        provider: ref.provider,
        platformHost: ref.platformHost,
        repoPath: ref.repoPath,
      }),
    onStalePublish: (ref, number) =>
      detailStore.syncDetailEffect(ref.owner, ref.name, number, {
        provider: ref.provider,
        platformHost: ref.platformHost,
        repoPath: ref.repoPath,
      }),
  });

  function handleConfigChanged(event: { valid: boolean }) {
    if (!event.valid) return Effect.void;
    return Effect.gen(function* () {
      yield* (yield* ExternalContextWorkflow).invalidate;
      const terminalHydration = yield* Effect.sync(() => beginTerminalSettingsHydration(settingsStore));
      const workspaceHydration = yield* Effect.sync(() => beginWorkspaceSettingsHydration(settingsStore));
      const roborevHydration = yield* Effect.sync(() => beginRoborevSettingsHydration(settingsStore));
      const acpHydration = yield* Effect.sync(() => beginACPSettingsHydration(settingsStore));
      const settings = yield* executeGeneratedApiRequest("GET settings after config change", (client, signal) =>
        client.SettingsService.getSettings({ signal }),
      ).pipe(retryIdempotentRead);
      yield* Effect.sync(() => {
        applySettingsHydration(
          { settings: settingsStore, activity: activityStore, issues: issuesStore },
          settings,
          terminalHydration,
          workspaceHydration,
          roborevHydration,
          acpHydration,
        );
      });
      yield* Effect.all([refreshVisibleData(), refreshWorkspaceItemSearch(), refreshWorklistSummaries()], {
        concurrency: "unbounded",
        discard: true,
      });
    });
  }

  function refreshSelectedActivityDetail() {
    if (gp() !== "activity" && gp() !== "mobile-activity") return Effect.void;
    const selection = getSelectedActivity();
    if (selection?.itemType !== "pr") return Effect.void;
    return detailStore.refreshDetailOnlyEffect(selection.owner, selection.name, selection.number, {
      provider: selection.provider,
      platformHost: selection.platformHost,
      repoPath: selection.repoPath,
    });
  }

  function noteHubFailure(failure: unknown): void {
    if (failure instanceof ApiProblemError && failure.problem.code === ProblemCodes.hubUnavailable) {
      syncStore.setProviderAvailable(false);
    }
  }

  function observeHubFailure<A, E, R>(effect: Effect.Effect<A, E, R>): Effect.Effect<A, E, R> {
    return effect.pipe(Effect.tapError((failure) => Effect.sync(() => noteHubFailure(failure))));
  }

  // Workspace pages show counts from the search cache in the status bar;
  // elsewhere only the picker reads it, so a change just marks it stale.
  function refreshWorkspaceItemSearch() {
    return isWorkspacePage(gp() as Page)
      ? workspaceItemSearch.refreshEffect
      : Effect.sync(workspaceItemSearch.markStale);
  }

  // The store records a failed read and reports a hub outage, so it must not
  // fail the refresh it rides on.
  function refreshWorklistSummaries() {
    return worklistsStore.refreshSummariesEffect().pipe(Effect.ignore);
  }

  // A detail with no diff head is waiting on Git, and the Files tab has no
  // poll of its own. Unset when the loaded detail is not waiting.
  function readDetailAwaitingDiff() {
    const detail = detailStore.getDetail();
    if (!detail?.repo || detail.diff_head_sha) return undefined;
    return detailStore.refreshDetailOnlyEffect(detail.repo_owner, detail.repo_name, detail.merge_request.Number, {
      provider: detail.repo.provider,
      platformHost: detail.repo.platform_host,
      repoPath: detail.repo.repo_path,
    });
  }

  // For pages that can show a pull request beside what they otherwise refresh.
  // A failed detail read is reported like other reads but leaves that refresh running.
  function withDetailAwaitingDiff<E, R>(
    refresh: Effect.Effect<void, E, R>,
    refreshDetail: boolean,
  ): Effect.Effect<void, E, R | AppServices> {
    const detail = Effect.suspend(() => (refreshDetail && readDetailAwaitingDiff()) || Effect.void).pipe(
      observeHubFailure,
      Effect.ignore,
    );
    return Effect.all([refresh, detail], { concurrency: "unbounded", discard: true });
  }

  function refreshVisibleData(refreshDetail = true): Effect.Effect<void, ProviderEventsError, AppServices> {
    switch (gp()) {
      case "terminal":
        return refreshDetail ? observeHubFailure(detailStore.refreshActiveDetailEffect()) : Effect.void;
      case "mobile-workspace-item":
        // Its Files tab is not polled, so there may be no active detail to read.
        return Effect.suspend(() => {
          if (!refreshDetail) return Effect.void;
          const awaiting = readDetailAwaitingDiff();
          return awaiting
            ? awaiting.pipe(observeHubFailure, Effect.ignore)
            : observeHubFailure(detailStore.refreshActiveDetailEffect());
        });
      case "pulls":
        return withDetailAwaitingDiff(observeHubFailure(pullsStore.reconcilePullsEffect()), refreshDetail);
      case "mobile-pulls":
        return observeHubFailure(pullsStore.reconcilePullsEffect());
      case "queues":
        return withDetailAwaitingDiff(Effect.void, refreshDetail);
      case "issues":
      case "mobile-issues":
        return observeHubFailure(issuesStore.reconcileIssuesEffect());
      case "activity":
      case "mobile-activity":
        return observeHubFailure(
          Effect.all(
            [activityStore.reconcileActivityEffect(), ...(refreshDetail ? [refreshSelectedActivityDetail()] : [])],
            {
              concurrency: "unbounded",
              discard: true,
            },
          ),
        );
      case "worklists":
      case "mobile-worklists":
        return withDetailAwaitingDiff(worklistsStore.refreshOpenDetailEffect(), refreshDetail);
      case "focus":
        return withDetailAwaitingDiff(
          observeHubFailure(
            Effect.all([pullsStore.reconcilePullsEffect(), issuesStore.reconcileIssuesEffect()], {
              concurrency: "unbounded",
              discard: true,
            }),
          ),
          refreshDetail,
        );
      default:
        return Effect.void;
    }
  }

  // The visible Activity page refreshes through refreshVisibleData; a hidden
  // retained feed is only marked and reconciles when it is shown again.
  function refreshRetainedActivity() {
    return gp() !== "activity" && gp() !== "mobile-activity"
      ? Effect.sync(activityStore.markActivityStale)
      : Effect.void;
  }

  function reconcileProviderState() {
    return Effect.all(
      [
        refreshVisibleData(),
        refreshRetainedActivity(),
        issuesStore.refreshActiveIssueDetailEffect(),
        syncStore.reconcileSyncStatusEffect,
        refreshWorkspaceItemSearch(),
        refreshWorklistSummaries(),
      ],
      { concurrency: "unbounded", discard: true },
    );
  }

  // A connected hub leaves availability as it is while the visible view
  // reconciles: a banner already shown stays until the refresh lands, and a
  // reconnect that found the hub connected never raises one.
  function reconcileProviderStateAfterHubConnection() {
    return reconcileProviderState().pipe(
      Effect.tapError(() =>
        executeGeneratedApiRequest("probe hub availability after projection refresh failure", (client, signal) =>
          client.SyncService.getSyncStatus(undefined, { signal }),
        ).pipe(
          Effect.andThen(Effect.sync(() => syncStore.setProviderAvailable(true))),
          Effect.catch(() => Effect.void),
        ),
      ),
      Effect.andThen(Effect.sync(() => syncStore.setProviderAvailable(true))),
    );
  }

  const eventBasePath = cfg.basePath;
  const eventsStore = createEventsStore({
    runtime: appRuntime,
    ...(eventBasePath != null && {
      getBasePath: () => eventBasePath,
    }),
    onDataChanged: () =>
      observeHubFailure(
        Effect.all(
          [
            refreshVisibleData(),
            refreshRetainedActivity(),
            issuesStore.refreshActiveIssueDetailEffect(),
            refreshWorkspaceItemSearch(),
            refreshWorklistSummaries(),
          ],
          {
            concurrency: "unbounded",
            discard: true,
          },
        ),
      ),
    onWorkspaceStatus: () =>
      settingsStore.getWorkspaceSettings().show_agent_status_in_lists ? refreshVisibleData(false) : Effect.void,
    onConnectionStateChange: (state) => syncStore.setLiveUpdatesConnected(state === "connected"),
    onSyncStatus: (status) => Effect.sync(() => syncStore.setSyncStatus(status)),
    onHubConnectionChanged: ({ connected }) =>
      connected ? reconcileProviderStateAfterHubConnection() : Effect.sync(() => syncStore.setProviderAvailable(false)),
    onConfigChanged: handleConfigChanged,
    onWorklistsChanged: () => worklistsStore.refreshAllEffect(),
    onWorkspaceDeleted: (event) =>
      Effect.gen(function* () {
        yield* Effect.sync(() =>
          notifyWorkspaceDeleted(event.workspace_id, undefined, {
            provider: event.provider,
            platformHost: event.platform_host,
            owner: event.owner,
            name: event.name,
            repoPath: event.repo_path,
            number: event.number,
            itemType: event.item_type,
          }),
        );
        yield* refreshVisibleData();
      }),
    ...(errorCb !== undefined && { onTerminalFailure: errorCb, onRecoverableFailure: errorCb }),
    onPRDetailRefreshed: (ref) => {
      const detail = detailStore.getDetail();
      if (
        detail?.repo?.provider === ref.provider &&
        detail.repo.platform_host === ref.platform_host &&
        detail.repo.repo_path === ref.repo_path &&
        detail.repo_owner === ref.owner &&
        detail.repo_name === ref.name &&
        detail.merge_request?.Number === ref.number
      ) {
        return detailStore.refreshDetailOnlyEffect(ref.owner, ref.name, ref.number, {
          provider: ref.provider,
          platformHost: ref.platform_host,
          repoPath: ref.repo_path,
        });
      }
      return Effect.void;
    },
    onPRCIRefreshed: (ref) => {
      const detail = detailStore.getDetail();
      if (
        detail?.repo?.provider === ref.provider &&
        detail.repo.platform_host === ref.platform_host &&
        detail.repo.repo_path === ref.repo_path &&
        detail.repo_owner === ref.owner &&
        detail.repo_name === ref.name &&
        detail.merge_request?.Number === ref.number
      ) {
        return detailStore.refreshDetailOnlyEffect(ref.owner, ref.name, ref.number, {
          provider: ref.provider,
          platformHost: ref.platform_host,
          repoPath: ref.repo_path,
        });
      }
      return Effect.void;
    },
    onWorkflowDispatchProgress: (event) => Effect.sync(() => workflowActions.applyDispatchProgress(event)),
    onDeferredMergeCompleted: (event) =>
      Effect.gen(function* () {
        const refreshes: Array<Effect.Effect<void, ProviderEventsError, AppServices>> = [
          pullsStore.reconcilePullsEffect(),
          activityStore.reconcileActivityEffect(),
        ];
        const detail = detailStore.getDetail();
        if (
          detail?.repo?.provider === event.provider &&
          detail.repo.platform_host === event.platform_host &&
          detail.repo.repo_path === event.repo_path &&
          detail.repo_owner === event.owner &&
          detail.repo_name === event.name &&
          detail.merge_request?.Number === event.number
        ) {
          refreshes.push(
            detailStore.refreshDetailOnlyEffect(event.owner, event.name, event.number, {
              provider: event.provider,
              platformHost: event.platform_host,
              repoPath: event.repo_path,
            }),
          );
        }
        yield* Effect.all(refreshes, { concurrency: "unbounded", discard: true });
        yield* Effect.sync(() => {
          if (event.status === "merged") {
            if (event.workspace_cleanup_warning) {
              warningCb?.(
                `${event.owner}/${event.name}#${event.number} merged, but the workspace was not pruned: ${event.workspace_cleanup_warning}`,
              );
            } else {
              notificationCb?.(`${event.owner}/${event.name}#${event.number} merged after CI passed.`);
            }
          } else if (event.status === "queued") {
            notificationCb?.(
              `${event.owner}/${event.name}#${event.number} was added to the merge queue after CI passed.`,
            );
          } else {
            errorCb?.(
              `Deferred merge for ${event.owner}/${event.name}#${event.number} failed: ${event.error ?? "checks did not pass"}`,
              {
                provider: event.provider,
                platformHost: event.platform_host,
                repoPath: event.repo_path,
                owner: event.owner,
                name: event.name,
                number: event.number,
              },
            );
          }
        });
      }),
    // The replay ring rolled past the client's cursor while it was
    // disconnected. Missed events cannot be assumed to replay, so reconcile
    // the visible view.
    onReconnectStale: ({ hub_connected }) =>
      hub_connected === false
        ? Effect.sync(() => syncStore.setProviderAvailable(false))
        : reconcileProviderStateAfterHubConnection(),
  });

  const si: StoreInstances = {
    workspaceItemSearch,
    pulls: pullsStore,
    issues: issuesStore,
    detail: detailStore,
    activity: activityStore,
    sync: syncStore,
    diff: diffStore,
    repoBrowser: repoBrowserStore,
    diffReviewDraft: diffReviewDraftStore,
    grouping,
    detailActivityView,
    collapsedRepos,
    settings: settingsStore,
    pinnedFilters: pinnedFiltersStore,
    events: eventsStore,
    workflowActions,
    worklists: worklistsStore,
  };

  let roborevClient: RoborevClient | undefined;
  if (roborevBase) {
    const bp = (cfg.basePath ?? "/").replace(/\/$/, "");
    roborevClient = createRoborevClient(bp + roborevBase);
  }

  // Agent hook reports do not emit workspace events. Refresh Activity badges
  // from workspaces without downloading the feed's event history again.
  const listAgentStatusPolling = pollEachWhileVisible([
    Effect.gen(function* () {
      const previous = settingsStore.getLaunchTargets();
      const workflow = yield* SettingsWorkflow;
      const local = yield* workflow.readLocal;
      if (settingsStore.getLaunchTargets() === previous) settingsStore.setLaunchTargets(local.launch_targets ?? []);
    }).pipe(Effect.catch(() => Effect.void)),
    Effect.suspend(() => {
      if (!settingsStore.getWorkspaceSettings().show_agent_status_in_lists) return Effect.void;
      const page = gp();
      if (page === "activity" || page === "mobile-activity") return activityStore.refreshAgentStatusEffect();
      return page === "worklists" || page === "mobile-worklists" ? Effect.void : refreshVisibleData(false);
    }).pipe(Effect.catch(() => Effect.void)),
  ]);

  return { stores: si, listAgentStatusPolling, ...(roborevClient !== undefined && { roborevClient }) };
}
