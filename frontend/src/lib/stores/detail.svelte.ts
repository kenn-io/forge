import { runCommentReaction } from "./comment-reaction-command.js";
import { createAcknowledgedProjections } from "./acknowledged-projections.js";
import { Effect, Result } from "effect";
import { SvelteMap } from "svelte/reactivity";
import type { AppExecution, AppRuntime } from "../app/runtime.js";
import { ApiProblemError, TransientTransportError } from "../api/effect-errors.js";
import { executeGeneratedApiRequest, type GeneratedApi } from "../api/generated-api.js";
import { retryIdempotentRead } from "../api/retry-policy.js";
import { nextIdlePeriod } from "../browser/idle.js";
import type {
  ApprovePRInputBody,
  EditPRContentInputBody,
  GithubStateInputBody,
  Label,
  MergeParams,
  PREvent,
  PullDetail,
  PullRequest,
  RequestChangesPRInputBody,
  UnsetStarredParams,
} from "../api/types.js";
import type { ApplySuggestionRequest } from "../utils/markdown-suggestions.js";
import { recordUntrackedRepoOpen } from "../utils/itemRefHandler.js";
import {
  isProblem,
  ProblemCodes,
  problemConflictContext,
  problemConflictReason,
  problemRetryAfter,
  untrackedRepositoryMessage,
  type ConflictReason,
  type ProblemBody,
} from "../api/problems.js";
import {
  canonicalProvider,
  providerDefaultHost,
  providerRouteParams,
  resolvedPlatformHost,
  type ProviderRouteRef,
  providerHostRouteParams,
  providerUsesHostRoute,
} from "../api/provider-routes.js";
import { DetailWorkflow, type DetailReadError } from "./detail-workflow.js";
import { showFlash } from "./flash.svelte.js";
import type { CommentReactionRequestContent as CommentReactionContent } from "../api/generated/models/commentReactionRequestContent.js";
import { nextWorkspaceLifecycleTick } from "./workspace-create-pending.svelte.js";
import { membershipChange } from "./membership.js";
import { providerItemKey, providerMutationKey } from "./provider-key.js";
import {
  invokeMutationCallback,
  invokeMutationFailure,
  isProviderRefusal,
  ProviderMutations,
  type ProviderMutationError,
  providerMutationFailureMessage,
  providerMutationProblem,
  type MutationCallbacks,
  type ProviderMutationFailure,
  type ProviderMutationService,
  type VersionedCommand,
  type BodyBase,
} from "./ordered-mutations.js";
import { finishPullMerge, isPullMerging as isMerging, pullMergeKey, startPullMerge } from "./pull-merges.svelte.js";
import { createRecentDetails } from "./recent-details.js";
import {
  repositoryKeyAllows,
  repositoryKeyFromWire,
  repositoryKeyString,
  sameRepositoryKey,
  type RepositoryKey,
} from "../api/repository-key.js";

export type DetailSyncMode = boolean | "background";

export interface DetailRequestOptions {
  sync?: DetailSyncMode;
  workflowApprovalSync?: boolean;
  provider: string;
  platformHost?: string | undefined;
  repositoryKey?: RepositoryKey | undefined;
  repoPath: string;
}

type DetailRequestRef = {
  owner: string;
  name: string;
  number: number;
  provider: string;
  platformHost?: string | undefined;
  repositoryKey?: RepositoryKey | undefined;
  repoPath: string;
};

interface PullCommentMutationState {
  readonly event: PREvent;
  readonly index: number;
  readonly present: boolean;
}

export interface DetailStoreOptions {
  getAirplaneMode?: () => boolean;
  runtime: AppRuntime;
  getPage?: () => string;
  onDetailSynchronized?: () => void;
  pulls?: {
    loadPulls: () => void;
    optimisticStarUpdate?: (ref: ProviderRouteRef, number: number, starred: boolean) => void;
  };
  sync?: {
    subscribeSyncComplete: (cb: () => void) => () => void;
    refreshSyncStatus?: () => void;
  };
}

export interface ProviderActionCallbacks extends MutationCallbacks {
  readonly onProblem?: (problem: ProblemBody) => void;
}

// "Queued" acknowledges a deferred (merge after CI) request; "Enqueued"
// means the provider added the pull request to its merge queue, which
// merges it later. Neither implies the provider merge completed.
export type MergePullOutcome =
  | { readonly _tag: "Queued" }
  | { readonly _tag: "Enqueued" }
  | { readonly _tag: "Merged"; readonly cleanupWarning?: string };

export type MergePullCallbacks = Omit<ProviderActionCallbacks, "onSuccess"> & {
  readonly onSuccess?: (outcome: MergePullOutcome) => void;
};

export interface DetailRefreshCallbacks extends MutationCallbacks {}

export interface DetailSyncCallbacks {
  readonly onSuccess?: (refreshed: boolean) => void;
  readonly onFailure?: (message: string) => void;
  readonly onSettled?: () => void;
}

interface DetailRefreshResult {
  readonly applied: boolean;
  readonly fetchedAt?: string;
}

export interface ApplySuggestionConflict {
  reason: Exclude<ConflictReason, "conflict">;
  context?: string | undefined;
  expectedHeadSha: string;
  ref: ProviderRouteRef;
  number: number;
}

export interface ApplySuggestionCallbacks {
  readonly onConflict?: (conflict: ApplySuggestionConflict) => void;
  readonly onResult?: (applied: boolean) => void;
  readonly onSettled?: () => void;
}

function apiErrorMessage(error: { detail?: string; title?: string }, fallback: string): string {
  const message = error.detail ?? error.title ?? fallback;
  if (!isProblem(error)) return message;

  const retryAt = problemRetryAfter(error);
  if (!retryAt) return message;

  const localRetryTime = retryAt.toLocaleTimeString(undefined, {
    hour: "2-digit",
    minute: "2-digit",
    hourCycle: "h23",
  });
  return `${message}; retry at ${localRetryTime}`;
}

function detailReadErrorMessage(error: ApiProblemError | TransientTransportError, owner: string, name: string): string {
  if (error._tag === "ApiProblemError") {
    if (error.problem.code === ProblemCodes.repoNotFound) {
      return untrackedRepositoryMessage(owner, name);
    }
    if (error.problem.code === ProblemCodes.pullNotFound) {
      return "This pull request is not available from the provider.";
    }
    return apiErrorMessage(error.problem, "failed to load pull request");
  }
  return "Could not reach Kenn Forge";
}

const invokeDetailSyncSuccess = (
  callback: ((refreshed: boolean) => void) | undefined,
  refreshed: boolean,
): Effect.Effect<void> =>
  callback === undefined
    ? Effect.void
    : Effect.sync(() => callback(refreshed)).pipe(Effect.catchCause(() => Effect.void));

const invokeApplySuggestionConflict = (
  callback: ((conflict: ApplySuggestionConflict) => void) | undefined,
  conflict: ApplySuggestionConflict,
): Effect.Effect<void> =>
  callback === undefined
    ? Effect.void
    : Effect.sync(() => callback(conflict)).pipe(Effect.catchCause(() => Effect.void));

function applySuggestionRefreshReason(problem: ProblemBody): Exclude<ConflictReason, "conflict"> | undefined {
  const reason: ConflictReason | undefined = problemConflictReason(problem);
  if (
    reason === "stale_state" ||
    reason === "head_unknown" ||
    reason === "not_open" ||
    reason === "head_repo_unknown"
  ) {
    return reason;
  }
  return undefined;
}

function syncIntentRank(mode: DetailSyncMode): number {
  if (mode === true) return 2;
  if (mode === "background") return 1;
  return 0;
}

function strongerSyncMode(a: DetailSyncMode, b: DetailSyncMode): DetailSyncMode {
  return syncIntentRank(b) > syncIntentRank(a) ? b : a;
}

function needsWorkflowApprovalSync(detail: PullDetail | null, enabled: boolean): boolean {
  if (!enabled || !detail) return false;
  const pr = detail.merge_request;
  return Boolean(
    detail.repo?.capabilities?.workflow_approval &&
    pr?.State === "open" &&
    detail.workflow_approval?.checked === false &&
    pr.CIHadPending,
  );
}

interface SavedDetail {
  readonly detail: PullDetail;
  readonly envelopeTick: number;
  readonly loaded: boolean;
  readonly discussionLoaded: boolean;
  readonly observedFetchedAt: string | undefined;
}

function detailFromRow(row: PullRequest): PullDetail {
  const { stack: _placement, ...shared } = row;
  return {
    ...shared,
    merge_request: { ...shared, DetailFetchedAt: null },
    events: [],
    platform_head_sha: row.platform_head_sha ?? "",
    platform_base_sha: row.platform_base_sha ?? "",
    reviewed_head_sha: "",
    diff_head_sha: "",
    merge_base_sha: "",
    workflow_approval: row.workflow_approval ?? { checked: false, required: false, count: 0 },
    deferred_merge_pending: row.deferred_merge_pending ?? false,
  };
}

export function createDetailStore(opts: DetailStoreOptions) {
  const runtime = opts.runtime;
  const getPage = opts.getPage ?? (() => "");
  const onDetailSynchronized = opts.onDetailSynchronized ?? (() => {});
  const pullsDep = opts.pulls;
  const syncDep = opts.sync;

  // --- state ---

  // Detail envelopes are replaced immutably. Keeping the large event array raw
  // avoids proxying thousands of timeline objects that are never mutated in place.
  let detail = $state.raw<PullDetail | null>(null);
  const branchUpdates = new SvelteMap<string, { head: string; phase: "submitting" | "requested" | "uncertain" }>();
  // Earlier requests cannot validate a later visit restored from cache.
  let detailCacheTick = $state(0);
  // Lifecycle tick captured when the request that produced the current
  // envelope STARTED (not when it landed). Workspace-create reconciliation
  // compares it against a creation confirmation's tick to tell a stale
  // pre-create "no workspace" apart from an authoritative post-create one.
  // Reactive so reconcile effects rerun even when a refreshed envelope's
  // content is identical and `detail` itself is not reassigned.
  let detailEnvelopeTick = $state(0);
  const acknowledgedMembership = createAcknowledgedProjections();
  let loading = $state(false);
  // Each read creates its own ref, even for the same pull. Only its owner can clear the indicator.
  let syncing = $state.raw<DetailRequestRef | null>(null);
  let storeError = $state<string | null>(null);
  // The read error naming an untracked repository; any later error replaces it.
  let notTracked: { error: string | null; key: string } | null = null;
  let detailLoaded = $state(false);
  let discussionLoaded = $state(false);
  let syncGeneration = 0;
  let selectionGeneration = 0;
  let detailRequestSequence = 0;
  const latestSuccessfulDetailRequestSequenceBySelection = new Map<string, number>();
  const inFlightDetailRefreshSequencesBySelection = new Map<string, Set<number>>();
  let activeSelectionKey: string | null = null;
  let detailVisitKey: string | null = null;
  // Tracks the PR (if any) whose local body has been edited since
  // the last server confirmation. While set, background sync paths
  // preserve the local body when applying refreshed server data for
  // THIS specific PR — a poll on a different PR is unaffected, and
  // navigating away doesn't strand the flag on the wrong target.
  type UnsavedTarget = {
    provider: string;
    platformHost: string | undefined;
    repositoryKey: RepositoryKey | undefined;
    owner: string;
    name: string;
    number: number;
    body: string;
    base: BodyBase;
  };
  let unsavedLocalBody = $state<UnsavedTarget | null>(null);
  let activeLoad: {
    key: string;
    execution: AppExecution<void, DetailReadError> | null;
    syncMode: DetailSyncMode;
    workflowApprovalSync: boolean;
  } | null = null;
  // Latest detail_fetched_at seen in any server payload for the current
  // selection. The store's own detail_fetched_at intentionally freezes
  // while refreshes are content-identical, so background-sync convergence
  // must baseline against this value — the frozen store timestamp would
  // make the previous cycle's sync look like this cycle's completion and
  // end the convergence loop before the new sync has landed.
  let lastObservedFetchedAt: string | undefined;
  const recentDetails = createRecentDetails<SavedDetail>(100);
  // The pull request last highlighted or chosen in search.
  let previewRef: DetailRequestRef | null = null;
  let previewRead: AppExecution<PullDetail, DetailReadError> | null = null;
  // Provider synchronization is eventually complete. Keep a successfully
  // deleted comment hidden locally until an ordinary sync no longer returns it.
  const hiddenDeletedCommentIDs: Record<string, number[]> = {};
  const pendingCommentMutationStates = new Map<
    number,
    { readonly baseline: PullCommentMutationState; readonly count: number }
  >();

  // --- polling ---

  let detailPollingGeneration = 0;
  let activeDetailRef: DetailRequestRef | null = null;
  let unsubSyncComplete: (() => void) | null = null;

  // --- reads ---

  function getDetail(): PullDetail | null {
    return detail;
  }

  function isDetailFromCache(): boolean {
    return detailCacheTick !== 0;
  }

  function getDetailEnvelopeTick(): number {
    return detailEnvelopeTick;
  }

  function isDetailLoading(): boolean {
    return loading;
  }

  function isDetailSyncing(): boolean {
    return syncing !== null;
  }

  function getDetailError(): string | null {
    return storeError;
  }

  // ref limits the answer to the pull request whose load raised the error.
  function isDetailNotTracked(ref?: DetailRequestRef): boolean {
    return storeError !== null && storeError === notTracked?.error && (!ref || notTracked.key === notTrackedKey(ref));
  }

  function getDetailLoaded(): boolean {
    return detailLoaded;
  }

  function getDiscussionLoaded(): boolean {
    return discussionLoaded;
  }

  // --- internal helpers ---

  function prKey(ref: DetailRequestRef): string {
    return JSON.stringify([
      providerItemKey({
        provider: ref.provider,
        platformHost: concretePlatformHost(ref),
        owner: ref.owner,
        name: ref.name,
        number: ref.number,
      }),
      ref.repoPath,
      ref.repositoryKey ? repositoryKeyString(ref.repositoryKey) : null,
    ]);
  }

  function detailRequestRef(
    owner: string,
    name: string,
    number: number,
    options: DetailRequestOptions | DetailRequestRef,
  ): DetailRequestRef {
    return {
      owner,
      name,
      number,
      provider: options.provider,
      platformHost: options.platformHost,
      repositoryKey: options.repositoryKey,
      repoPath: options.repoPath,
    };
  }

  // Apply a fresh PullDetail from the server. When the user has an
  // unsynced local body edit on the same PR, keep that body so a
  // polling refresh can't revert a pending optimistic toggle. Match on
  // provider + platformHost too so an unrelated repo with the same
  // owner/name/number (different host or provider) doesn't inherit
  // another repo's pending body.
  function withPreservedLocalBody(next: PullDetail, saved = false): PullDetail {
    next = withHiddenDeletedComments(next, saved);
    if (!unsavedLocalBody) return next;
    if (!detail) return next;
    if (
      !sameBodyTarget(
        unsavedLocalBody.provider,
        unsavedLocalBody.platformHost,
        next.repo?.provider,
        next.repo?.platform_host,
      ) ||
      unsavedLocalBody.owner !== next.repo_owner ||
      unsavedLocalBody.name !== next.repo_name ||
      unsavedLocalBody.number !== next.merge_request?.Number
    ) {
      return next;
    }
    if (
      !unsavedLocalBody.repositoryKey ||
      !sameRepositoryKey(unsavedLocalBody.repositoryKey, repositoryKeyFromWire(next.repo))
    ) {
      unsavedLocalBody = null;
      return next;
    }
    if (
      detail.repo_owner !== next.repo_owner ||
      detail.repo_name !== next.repo_name ||
      detail.merge_request?.Number !== next.merge_request?.Number
    ) {
      return next;
    }
    return {
      ...next,
      merge_request: {
        ...next.merge_request,
        Body: detail.merge_request.Body,
      },
    };
  }

  function withHiddenDeletedComments(next: PullDetail, saved = false): PullDetail {
    if (Object.keys(hiddenDeletedCommentIDs).length === 0) return next;
    const key = prKey({
      repositoryKey: repositoryKeyFromWire(next.repo),
      repoPath: next.repo.repo_path,
      provider: next.repo.provider,
      platformHost: resolvedPlatformHost(next.repo.provider, next.repo.platform_host),
      owner: next.repo_owner,
      name: next.repo_name,
      number: next.merge_request.Number,
    });
    const hidden = hiddenDeletedCommentIDs[key];
    if (!hidden || hidden.length === 0) return next;
    const events = next.events ?? [];
    // A saved view was stored without the comment, which does not mean the provider removed it.
    const stillHidden = saved
      ? hidden
      : hidden.filter((id) => events.some((event) => event.EventType === "issue_comment" && event.PlatformID === id));
    if (stillHidden.length === 0) {
      delete hiddenDeletedCommentIDs[key];
      return next;
    }
    hiddenDeletedCommentIDs[key] = stillHidden;
    return {
      ...next,
      events: events.filter(
        (event) =>
          event.EventType !== "issue_comment" || event.PlatformID === null || !stillHidden.includes(event.PlatformID),
      ),
    };
  }

  function hideDeletedComment(ref: DetailRequestRef, commentID: number): void {
    const key = prKey(ref);
    const hidden = hiddenDeletedCommentIDs[key] ?? [];
    if (!hidden.includes(commentID)) hiddenDeletedCommentIDs[key] = [...hidden, commentID];
    if (!isDetailShowingRef(ref) || !detail) return;
    detail = {
      ...detail,
      events: (detail.events ?? []).filter(
        (event) => event.EventType !== "issue_comment" || event.PlatformID !== commentID,
      ),
    };
  }

  function hasUnsavedLocalBody(): boolean {
    return unsavedLocalBody !== null;
  }

  // Callers pass route vocabulary (gh, omitted default host) while
  // payloads carry canonical values; every provider/host comparison
  // between the two must normalize both sides or a mutation on an
  // aliased route silently no-ops against its own current detail.
  function sameBodyTarget(
    aProvider: string | undefined,
    aHost: string | undefined,
    bProvider: string | undefined,
    bHost: string | undefined,
  ): boolean {
    const a = canonicalProvider(aProvider ?? "");
    const b = canonicalProvider(bProvider ?? "");
    return a === b && resolvedPlatformHost(a, aHost) === resolvedPlatformHost(b, bHost);
  }

  function isDetailShowingRef(ref: DetailRequestRef): boolean {
    return (
      detail !== null &&
      detail.repo_owner === ref.owner &&
      detail.repo_name === ref.name &&
      detail.merge_request.Number === ref.number &&
      sameBodyTarget(detail.repo?.provider, detail.repo?.platform_host, ref.provider, ref.platformHost) &&
      detail.repo?.repo_path === ref.repoPath &&
      repositoryKeyAllows(ref.repositoryKey, repositoryKeyFromWire(detail.repo))
    );
  }

  function currentDetailRef(owner: string, name: string, number: number): DetailRequestRef {
    if (!detail?.repo?.provider || !detail.repo.repo_path) {
      throw new Error("pull detail missing provider repo identity");
    }
    return detailRequestRef(owner, name, number, {
      provider: detail.repo.provider,
      platformHost: detail.repo.platform_host,
      repositoryKey: repositoryKeyFromWire(detail.repo),
      repoPath: detail.repo.repo_path,
    });
  }

  function concretePlatformHost(ref: Pick<DetailRequestRef, "provider" | "platformHost">): string {
    const host = ref.platformHost ?? providerDefaultHost(ref.provider);
    if (!host) throw new Error("pull detail missing platform host");
    return host;
  }

  function pullMutationKey(ref: DetailRequestRef, family: string): string {
    return providerMutationKey(
      "pull",
      {
        provider: ref.provider,
        platformHost: concretePlatformHost(ref),
        owner: ref.owner,
        name: ref.name,
        number: ref.number,
      },
      family,
    );
  }

  function pullCommentState(
    events: ReadonlyArray<PREvent>,
    commentID: number,
    fallback: PullCommentMutationState,
  ): PullCommentMutationState {
    const index = events.findIndex((event) => event.EventType === "issue_comment" && event.PlatformID === commentID);
    const event = events[index];
    return index === -1 || event === undefined ? { ...fallback, present: false } : { event, index, present: true };
  }

  function applyPullCommentState(
    ref: DetailRequestRef,
    commentID: number,
    state: PullCommentMutationState,
  ): Effect.Effect<void> {
    return Effect.sync(() => {
      if (!isDetailShowingRef(ref) || detail === null) return;
      const events = [...(detail.events ?? [])];
      const currentIndex = events.findIndex(
        (event) => event.EventType === "issue_comment" && event.PlatformID === commentID,
      );
      if (!state.present) {
        if (currentIndex !== -1) events.splice(currentIndex, 1);
      } else if (currentIndex === -1) {
        events.splice(Math.min(state.index, events.length), 0, state.event);
      } else {
        events[currentIndex] = state.event;
      }
      detail = { ...detail, events };
    });
  }

  function trackPullCommentMutation(commentID: number, baseline: PullCommentMutationState): void {
    const current = pendingCommentMutationStates.get(commentID);
    pendingCommentMutationStates.set(commentID, {
      baseline: current?.baseline ?? baseline,
      count: (current?.count ?? 0) + 1,
    });
  }

  function releasePullCommentMutation(commentID: number): void {
    const current = pendingCommentMutationStates.get(commentID);
    if (current === undefined || current.count === 1) {
      pendingCommentMutationStates.delete(commentID);
      return;
    }
    pendingCommentMutationStates.set(commentID, { ...current, count: current.count - 1 });
  }

  function rebasePullMutations(
    ref: DetailRequestRef,
    authoritative: PullDetail,
    envelopeTick: number,
    installEnvelope: () => boolean,
  ) {
    if (!repositoryKeyAllows(ref.repositoryKey, repositoryKeyFromWire(authoritative.repo)))
      return Effect.succeed(false);
    return Effect.gen(function* () {
      const mutations = yield* ProviderMutations;
      const labels = authoritative.merge_request.labels ?? [];
      const rebaseEntries: Array<{ readonly key: string; readonly confirmed: Effect.Effect<void> }> = [
        {
          key: pullMutationKey(ref, "labels"),
          confirmed: Effect.sync(() => {
            if (isDetailShowingRef(ref) && detail !== null) {
              detail = { ...detail, merge_request: { ...detail.merge_request, labels } };
            }
          }),
        },
      ];
      const assignees = authoritative.merge_request.assignees ?? [];
      rebaseEntries.push({
        key: pullMutationKey(ref, "assignees"),
        confirmed: Effect.sync(() => {
          if (isDetailShowingRef(ref) && detail !== null) {
            detail = { ...detail, merge_request: { ...detail.merge_request, assignees } };
          }
        }),
      });
      const reviewers = authoritative.merge_request.requested_reviewers ?? [];
      rebaseEntries.push({
        key: pullMutationKey(ref, "reviewers"),
        confirmed: Effect.sync(() => {
          if (isDetailShowingRef(ref) && detail !== null) {
            detail = { ...detail, merge_request: { ...detail.merge_request, requested_reviewers: reviewers } };
          }
        }),
      });
      const content = {
        title: authoritative.merge_request.Title,
        body: authoritative.merge_request.Body,
      };
      rebaseEntries.push({
        key: pullMutationKey(ref, "content"),
        confirmed: Effect.sync(() => {
          if (isDetailShowingRef(ref) && detail !== null) {
            detail = {
              ...detail,
              merge_request: {
                ...detail.merge_request,
                Title: content.title,
                Body: content.body,
              },
            };
          }
        }),
      });
      const starred = Boolean(authoritative.merge_request.Starred);
      rebaseEntries.push({
        key: pullMutationKey(ref, "star"),
        confirmed: Effect.sync(() => {
          if (isDetailShowingRef(ref) && detail !== null) {
            detail = { ...detail, merge_request: { ...detail.merge_request, Starred: starred } };
          }
          pullsDep?.optimisticStarUpdate?.(ref, ref.number, starred);
        }),
      });
      for (const [commentID, tracked] of pendingCommentMutationStates) {
        const state = pullCommentState(authoritative.events ?? [], commentID, tracked.baseline);
        rebaseEntries.push({
          key: pullMutationKey(ref, `comment\u0000${commentID}`),
          confirmed: applyPullCommentState(ref, commentID, state),
        });
      }
      return yield* acknowledgedMembership.rebase(
        mutations,
        envelopeTick,
        Effect.sync(() => {
          const applied = installEnvelope();
          if (applied && detailEnvelopeTick >= detailCacheTick) detailCacheTick = 0;
          return applied;
        }),
        rebaseEntries,
      );
    });
  }

  function refreshPullsIfActive(): void {
    if (["pulls", "mobile-pulls", "focus"].includes(getPage()) && pullsDep) {
      pullsDep.loadPulls();
    }
  }

  // The list reloads wait for an idle period so they never compete with
  // installing and painting the detail that triggered them.
  function reconcileListsAfterDetailSync(): void {
    runtime.runCommand(
      nextIdlePeriod.pipe(
        Effect.andThen(
          Effect.sync(() => {
            refreshPullsIfActive();
            onDetailSynchronized();
          }),
        ),
      ),
      { operation: "reconcile lists after pull request detail", safeContext: {}, onFailure: () => {} },
    );
  }

  // shownNumber is the pull request whose detail started the action, when the
  // action targets another one, as a native stack merge of another member does.
  // The shown pull request must still be on screen and is refreshed after; the
  // target orders the mutation with other actions on it.
  function runPullAction(
    routeRef: ProviderRouteRef,
    number: number,
    operation: string,
    commit: (ref: DetailRequestRef) => Effect.Effect<void, ProviderMutationError, GeneratedApi>,
    callbacks: ProviderActionCallbacks,
    shownNumber: number = number,
  ): void {
    const ref = detailRequestRef(routeRef.owner, routeRef.name, shownNumber, routeRef);
    const targetRef = shownNumber === number ? ref : detailRequestRef(routeRef.owner, routeRef.name, number, routeRef);
    if (!isDetailShowingRef(ref)) {
      const message = "The selected pull request changed before the provider action started.";
      invokeMutationFailure(callbacks.onFailure, message);
      try {
        callbacks.onSettled?.();
      } catch {
        // Presentation callbacks do not own command acceptance.
      }
      return;
    }
    let mutationSettled = false;
    const program = Effect.gen(function* () {
      const mutations = yield* ProviderMutations;
      yield* submitDetailMutation(mutations, targetRef, {
        key: pullMutationKey(targetRef, "actions"),
        baseline: undefined,
        optimistic: undefined,
        apply: () => Effect.void,
        commit: commit(targetRef),
        refreshOnStale: executeGeneratedApiRequest(`sync after ${operation}`, (client, signal) =>
          providerUsesHostRoute(targetRef)
            ? client.PullRequestsService.syncPullOnHost({ ...providerHostRouteParams(targetRef), number }, { signal })
            : client.PullRequestsService.syncPull({ ...providerRouteParams(targetRef), number }, { signal }),
        ).pipe(Effect.asVoid),
      });
      const shouldReconcile = yield* Effect.sync(() => {
        mutationSettled = true;
        return isDetailShowingRef(ref);
      });
      yield* Effect.sync(refreshPullsIfActive);
      yield* invokeMutationCallback(callbacks.onSuccess);
      yield* invokeMutationCallback(callbacks.onSettled);
      if (shouldReconcile) yield* refreshDetailOnlyEffect(ref.owner, ref.name, shownNumber, ref);
    }).pipe(
      Effect.ensuring(
        Effect.gen(function* () {
          if (!mutationSettled) yield* invokeMutationCallback(callbacks.onSettled);
        }),
      ),
    );

    runtime.runCommand(program, {
      operation,
      safeContext: {
        provider: ref.provider,
        platformHost: concretePlatformHost(ref),
        owner: ref.owner,
        name: ref.name,
        number,
      },
      onFailure: (failure) => {
        if (mutationSettled) {
          showFlash("The provider action completed, but the latest pull request could not be refreshed.", {
            tone: "danger",
          });
          return;
        }
        const message = providerMutationFailureMessage(failure, `failed to ${operation}`);
        if (callbacks.onFailure === undefined) showFlash(message, { tone: "danger" });
        const problem = providerMutationProblem(failure);
        if (problem !== undefined) {
          try {
            callbacks.onProblem?.(problem);
          } catch {
            // Presentation callbacks must not change the mutation acknowledgement.
          }
        }
        invokeMutationFailure(callbacks.onFailure, message);
      },
    });
  }

  function approvePull(
    ref: ProviderRouteRef,
    number: number,
    input: ApprovePRInputBody,
    callbacks: ProviderActionCallbacks = {},
  ): void {
    runPullAction(
      ref,
      number,
      "approve pull request",
      (ref) =>
        executeGeneratedApiRequest("POST approve pull request", (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.PullRequestsService.approvePullOnHost({ ...providerHostRouteParams(ref), number: number }, input, {
                signal,
              })
            : client.PullRequestsService.approvePull({ ...providerRouteParams(ref), number: number }, input, {
                signal,
              }),
        ).pipe(Effect.asVoid),
      callbacks,
    );
  }

  function pullBranchUpdate(ref: ProviderRouteRef, number: number) {
    const key = pullMergeKey(ref, number);
    return key === undefined ? undefined : branchUpdates.get(key)?.phase;
  }

  function updatePullBranch(ref: ProviderRouteRef, number: number, expectedHeadSha: string): void {
    const key = pullMergeKey(ref, number);
    // runPullAction would report a navigated-away detail as a failure, which
    // must not fence this item as uncertain.
    if (key === undefined || branchUpdates.has(key)) return;
    if (!isDetailShowingRef(detailRequestRef(ref.owner, ref.name, number, ref))) return;
    branchUpdates.set(key, { head: expectedHeadSha, phase: "submitting" });
    runPullAction(
      ref,
      number,
      "update pull request branch",
      (requestRef) =>
        executeGeneratedApiRequest("POST update pull request branch", (client, signal) =>
          providerUsesHostRoute(requestRef)
            ? client.PullRequestsService.updatePullBranchOnHost(
                { ...providerHostRouteParams(requestRef), number },
                { expected_head_sha: expectedHeadSha },
                { signal },
              )
            : client.PullRequestsService.updatePullBranch(
                { ...providerRouteParams(requestRef), number },
                { expected_head_sha: expectedHeadSha },
                { signal },
              ),
        ).pipe(Effect.asVoid),
      {
        onSuccess: () => {
          branchUpdates.set(key, { head: expectedHeadSha, phase: "requested" });
          showFlash("Branch update requested. Waiting for the provider to update the head.", { tone: "info" });
          if (isDetailShowingRef(detailRequestRef(ref.owner, ref.name, number, ref))) {
            syncDetailNow(ref.owner, ref.name, number, ref);
          }
        },
        // runPullAction reports onProblem before onFailure. Explicit rejections
        // clear the fence; unknown outcomes and transport failures stay fenced.
        onProblem: (problem) => {
          if (problem.code !== ProblemCodes.mutationOutcomeUnknown) branchUpdates.delete(key);
        },
        onFailure: (message) => {
          if (branchUpdates.has(key)) branchUpdates.set(key, { head: expectedHeadSha, phase: "uncertain" });
          showFlash(message, { tone: "danger" });
        },
      },
    );
  }

  function markPullReady(ref: ProviderRouteRef, number: number, callbacks: ProviderActionCallbacks = {}): void {
    runPullAction(
      ref,
      number,
      "mark pull request ready for review",
      (ref) =>
        executeGeneratedApiRequest("POST mark pull request ready for review", (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.PullRequestsService.markPullReadyForReviewOnHost(
                { ...providerHostRouteParams(ref), number: number },
                { signal },
              )
            : client.PullRequestsService.markPullReadyForReview(
                { ...providerRouteParams(ref), number: number },
                { signal },
              ),
        ).pipe(Effect.asVoid),
      callbacks,
    );
  }

  function requestPullChanges(
    ref: ProviderRouteRef,
    number: number,
    input: RequestChangesPRInputBody,
    callbacks: ProviderActionCallbacks = {},
  ): void {
    runPullAction(
      ref,
      number,
      "request changes on pull request",
      (ref) =>
        executeGeneratedApiRequest("POST request changes on pull request", (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.PullRequestsService.requestPullChangesOnHost(
                { ...providerHostRouteParams(ref), number: number },
                input,
                { signal },
              )
            : client.PullRequestsService.requestPullChanges({ ...providerRouteParams(ref), number: number }, input, {
                signal,
              }),
        ).pipe(Effect.asVoid),
      callbacks,
    );
  }

  function approvePullWorkflows(ref: ProviderRouteRef, number: number, callbacks: ProviderActionCallbacks = {}): void {
    runPullAction(
      ref,
      number,
      "approve pull request workflows",
      (ref) =>
        executeGeneratedApiRequest("POST approve pull request workflows", (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.PullRequestsService.approvePullWorkflowsOnHost(
                { ...providerHostRouteParams(ref), number: number },
                { signal },
              )
            : client.PullRequestsService.approvePullWorkflows(
                { ...providerRouteParams(ref), number: number },
                { signal },
              ),
        ).pipe(Effect.asVoid),
      callbacks,
    );
  }

  function isPullMerging(ref: ProviderRouteRef, number: number): boolean {
    return isMerging(ref, number);
  }

  function cancelDeferredMerge(ref: ProviderRouteRef, number: number): void {
    const key = pullMergeKey(ref, number);
    if (key === undefined || !startPullMerge(key)) return;
    runPullAction(
      ref,
      number,
      "cancel deferred merge",
      (ref) =>
        executeGeneratedApiRequest("DELETE deferred pull request merge", (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.PullRequestsService.cancelDeferredMergePullOnHost(
                { ...providerHostRouteParams(ref), number },
                { signal },
              )
            : client.PullRequestsService.cancelDeferredMergePull({ ...providerRouteParams(ref), number }, { signal }),
        ).pipe(Effect.asVoid),
      {
        onSettled: () => finishPullMerge(key),
      },
    );
  }

  function dequeuePull(ref: ProviderRouteRef, number: number): void {
    const key = pullMergeKey(ref, number);
    if (key === undefined || !startPullMerge(key)) return;
    runPullAction(
      ref,
      number,
      "remove from merge queue",
      (ref) =>
        executeGeneratedApiRequest("DELETE pull request merge queue entry", (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.PullRequestsService.dequeuePullOnHost({ ...providerHostRouteParams(ref), number }, { signal })
            : client.PullRequestsService.dequeuePull({ ...providerRouteParams(ref), number }, { signal }),
        ).pipe(Effect.asVoid),
      {
        onSettled: () => finishPullMerge(key),
      },
    );
  }

  function mergePull(
    ref: ProviderRouteRef,
    number: number,
    input: MergeParams,
    deferred: boolean,
    callbacks: MergePullCallbacks = {},
    shownNumber: number = number,
  ): void {
    const key = pullMergeKey(ref, number);
    if (key === undefined) {
      invokeMutationFailure(callbacks.onFailure, "Refresh the pull request to verify its repository before merging.");
      callbacks.onSettled?.();
      return;
    }
    if (!startPullMerge(key)) return;
    let workspaceCleanupWarning: string | undefined;
    let addedToMergeQueue = false;
    const commit = (ref: DetailRequestRef) =>
      deferred
        ? executeGeneratedApiRequest("POST deferred pull request merge", (client, signal) =>
            providerUsesHostRoute(ref)
              ? client.PullRequestsService.deferMergePullOnHost(
                  { ...providerHostRouteParams(ref), number: number },
                  input,
                  { signal },
                )
              : client.PullRequestsService.deferMergePull({ ...providerRouteParams(ref), number: number }, input, {
                  signal,
                }),
          ).pipe(Effect.asVoid)
        : executeGeneratedApiRequest("POST pull request merge", (client, signal) =>
            providerUsesHostRoute(ref)
              ? client.PullRequestsService.mergePullOnHost({ ...providerHostRouteParams(ref), number: number }, input, {
                  signal,
                })
              : client.PullRequestsService.mergePull({ ...providerRouteParams(ref), number: number }, input, {
                  signal,
                }),
          ).pipe(
            Effect.flatMap((result) => {
              if (!result.merged && result.queued === true) {
                return Effect.sync(() => {
                  addedToMergeQueue = true;
                });
              }
              if (!result.merged) {
                return Effect.fail(
                  new ApiProblemError({
                    operation: "POST pull request merge",
                    problem: {
                      code: ProblemCodes.conflict,
                      detail: result.message || "The pull request could not be merged.",
                      details: { reason: "conflict" },
                      status: 409,
                      title: "Merge did not complete",
                      type: "about:blank",
                    },
                  }),
                );
              }
              return Effect.sync(() => {
                workspaceCleanupWarning = result.workspace_cleanup_warning;
              });
            }),
            Effect.asVoid,
          );
    runPullAction(
      ref,
      number,
      deferred ? "schedule pull request merge" : "merge pull request",
      commit,
      {
        ...callbacks,
        onSettled: () => {
          finishPullMerge(key);
          callbacks.onSettled?.();
        },
        onSuccess: () => {
          onDetailSynchronized();
          if (addedToMergeQueue) {
            showFlash(`Added ${ref.repoPath} #${number} to the merge queue.`, { tone: "success" });
            callbacks.onSuccess?.({ _tag: "Enqueued" });
            return;
          }
          if (workspaceCleanupWarning) {
            showFlash(`Pull request merged, but the workspace was not pruned: ${workspaceCleanupWarning}`, {
              tone: "warning",
            });
          }
          callbacks.onSuccess?.(
            deferred
              ? { _tag: "Queued" }
              : workspaceCleanupWarning === undefined
                ? { _tag: "Merged" }
                : { _tag: "Merged", cleanupWarning: workspaceCleanupWarning },
          );
        },
      },
      shownNumber,
    );
  }

  // A refreshed payload whose content matches the displayed detail must
  // not replace it: the sync timestamp moves on every background poll,
  // and swapping in an equal-but-new object re-rendered the whole PR
  // panel (and re-ran the scroll-restore effect) every polling cycle
  // even though nothing about the PR changed.
  function detailContentUnchanged(next: PullDetail): boolean {
    if (detail === null) return false;
    // Only the fetch timestamp is volatile-by-design; everything else —
    // including warnings, which the PR panel renders — is content.
    const strip = (d: PullDetail): string => {
      const { detail_fetched_at: _fetchedAt, ...rest } = d;
      return JSON.stringify(rest);
    };
    return strip(detail) === strip(next);
  }

  function applyDetailAvailability(next: PullDetail): void {
    const key = pullMergeKey(
      {
        provider: next.repo.provider,
        platformHost: next.repo.platform_host,
        repositoryKey: repositoryKeyFromWire(next.repo),
      },
      next.merge_request.Number,
    );
    const update = key === undefined ? undefined : branchUpdates.get(key);
    if (
      key !== undefined &&
      update &&
      update.phase !== "submitting" &&
      ((next.platform_head_sha && next.platform_head_sha !== update.head) || next.merge_request.State !== "open")
    ) {
      branchUpdates.delete(key);
      showFlash("Branch changed. Pull request refreshed.", { tone: "info" });
    }

    const sameItem =
      detail !== null &&
      !!repositoryKeyFromWire(next.repo) &&
      sameRepositoryKey(repositoryKeyFromWire(detail.repo), repositoryKeyFromWire(next.repo)) &&
      detail.repo.provider === next.repo.provider &&
      detail.repo.platform_host === next.repo.platform_host &&
      detail.merge_request.Number === next.merge_request.Number;
    detailLoaded = next.detail_loaded ?? false;
    discussionLoaded = detailLoaded || (sameItem && discussionLoaded);
  }

  function applyRefreshedDetail(next: PullDetail): void {
    applyDetailAvailability(next);
    if (detailContentUnchanged(next)) return;
    detail = next;
  }

  // Applies an envelope payload and its request-start tick atomically. A
  // response whose request started before the currently applied envelope's
  // request is stale: applying its payload while the newer tick stands
  // would let pre-creation "no workspace" data masquerade as authoritative.
  // Rejecting it keeps last-started-wins consistent across every
  // detail-producing path, including sync and PATCH responses that lack
  // the GET paths' per-selection sequence guards.
  function applyEnvelopeAt(envelopeTick: number, assign: () => void): boolean {
    if (envelopeTick < detailEnvelopeTick) return false;
    assign();
    detailEnvelopeTick = envelopeTick;
    return true;
  }

  function noteObservedFetchedAt(fetchedAt: string | null | undefined): void {
    if (fetchedAt != null) lastObservedFetchedAt = fetchedAt;
  }

  function observedFetchedAtBaseline(): string | undefined {
    return lastObservedFetchedAt ?? detail?.detail_fetched_at;
  }

  function failClosedAfterApplySuggestionConflict(reason: Exclude<ConflictReason, "conflict">): void {
    if (!detail) return;
    if (reason === "not_open") {
      detail = {
        ...detail,
        merge_request: {
          ...detail.merge_request,
          State: "closed",
        },
      };
      return;
    }
    detail = {
      ...detail,
      platform_head_sha: "",
    };
  }

  // Route refs and load refs can differ in whether they know the repository key.
  function notTrackedKey(ref: DetailRequestRef): string {
    return prKey({ ...ref, repositoryKey: undefined });
  }

  // --- writes ---

  function savedDetailKey(ref: DetailRequestRef): string {
    return JSON.stringify([prKey(ref), ref.repoPath]);
  }

  // A selection made from a URL may not know the repository ID.
  function isSelected(ref: DetailRequestRef): boolean {
    return activeSelectionKey === prKey(ref) || activeSelectionKey === prKey({ ...ref, repositoryKey: undefined });
  }

  // The caller marks the view as cached; it stays read-only until revalidated.
  function showSavedDetail(saved: SavedDetail): void {
    // Do not rebase mutations or advance workspace freshness from a saved view.
    detail = withPreservedLocalBody(saved.detail, true);
    detailEnvelopeTick = saved.envelopeTick;
    detailLoaded = saved.loaded;
    discussionLoaded = saved.discussionLoaded;
    lastObservedFetchedAt = saved.observedFetchedAt;
  }

  // Saves what search already knows about a pull request and reads the rest, so
  // opening it has something to show before its own read finishes.
  function previewPull(row: PullRequest): void {
    const ref: DetailRequestRef = {
      provider: row.repo.provider,
      platformHost: row.repo.platform_host,
      repositoryKey: repositoryKeyFromWire(row.repo),
      owner: row.repo.owner,
      name: row.repo.name,
      repoPath: row.repo.repo_path,
      number: row.Number,
    };
    // The open page reads its own pull request, and a later preview would outrank that read.
    if (!ref.repositoryKey || isSelected(ref)) return;
    const key = savedDetailKey(ref);
    // Rows built from activity have no description, which would read as an empty one.
    if (!recentDetails.get(key) && row.Body !== undefined) {
      recentDetails.remember(key, {
        detail: detailFromRow(row),
        envelopeTick: 0,
        loaded: false,
        discussionLoaded: false,
        observedFetchedAt: undefined,
      });
    }
    if (previewRef && savedDetailKey(previewRef) === key) return;
    previewRef = ref;
    previewRead?.interrupt();
    const envelopeTick = nextWorkspaceLifecycleTick();
    previewRead = runtime.runCommand(
      executeGeneratedApiRequest("GET pull request preview", (client, signal) => {
        // A plain read would count as a view and change which pull requests the
        // server keeps fresh from the provider.
        const init = { signal, headers: { "Cache-Control": "only-if-cached" } };
        return providerUsesHostRoute(ref)
          ? client.PullRequestsService.getPullOnHost({ ...providerHostRouteParams(ref), number: ref.number }, init)
          : client.PullRequestsService.getPull({ ...providerRouteParams(ref), number: ref.number }, init);
      }).pipe(
        Effect.tap((data) =>
          Effect.sync(() => {
            if (!sameRepositoryKey(ref.repositoryKey, repositoryKeyFromWire(data.repo))) return;
            const saved: SavedDetail = {
              detail: { ...data, events: data.events ?? [] },
              envelopeTick,
              loaded: data.detail_loaded,
              discussionLoaded: data.detail_loaded,
              observedFetchedAt: data.detail_fetched_at,
            };
            recentDetails.remember(key, saved);
            if (isSelected(ref) && isDetailFromCache()) showSavedDetail(saved);
          }),
        ),
      ),
      {
        operation: "preview pull request detail",
        safeContext: { provider: ref.provider, number: ref.number },
        onFailure: () => {},
      },
    );
  }

  function rememberDetail(): void {
    if (!detail) return;
    const ref = currentDetailRef(detail.repo_owner, detail.repo_name, detail.merge_request.Number);
    if (!ref.repositoryKey || !isSelected(ref)) return;
    recentDetails.remember(savedDetailKey(ref), {
      detail,
      envelopeTick: detailEnvelopeTick,
      loaded: detailLoaded,
      discussionLoaded,
      observedFetchedAt: lastObservedFetchedAt,
    });
  }

  function submitDetailMutation<A>(
    mutations: ProviderMutationService,
    ref: DetailRequestRef,
    command: VersionedCommand<A, GeneratedApi>,
  ) {
    return mutations.submit(command).pipe(
      // A settled write may have updated or rolled back while this item was hidden.
      Effect.ensuring(Effect.sync(() => recentDetails.delete(savedDetailKey(ref)))),
    );
  }

  function clearDetail(): void {
    rememberDetail();
    activeDetailRef = null;
    ++syncGeneration;
    ++selectionGeneration;
    activeSelectionKey = null;
    acknowledgedMembership.clear();
    activeLoad = null;
    latestSuccessfulDetailRequestSequenceBySelection.clear();
    detail = null;
    detailCacheTick = 0;
    loading = false;
    syncing = null;
    storeError = null;
    detailLoaded = false;
    discussionLoaded = false;
    unsavedLocalBody = null;
    lastObservedFetchedAt = undefined;
    runtime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* DetailWorkflow;
        yield* workflow.clear;
      }),
      {
        operation: "clear pull request detail",
        safeContext: {},
        onFailure: () => {},
      },
    );
  }

  function beginDetailVisit(owner: string, name: string, number: number, options: DetailRequestOptions): void {
    const requestRef = detailRequestRef(owner, name, number, options);
    const visitKey = providerItemKey({
      provider: requestRef.provider,
      platformHost: concretePlatformHost(requestRef),
      owner,
      name,
      number,
    });
    if (detailVisitKey !== visitKey) {
      detailVisitKey = visitKey;
      recordUntrackedRepoOpen(runtime, {
        provider: requestRef.provider,
        host: concretePlatformHost(requestRef),
        owner,
        name,
        item_type: "pr",
        number,
      });
    }
  }

  function startDetailLoad(owner: string, name: string, number: number, options: DetailRequestOptions): void {
    const syncMode = options.sync ?? true;
    const requestRef = detailRequestRef(owner, name, number, options);
    // Dedup by item identity only. A second caller with a different
    // sync mode joins the in-flight load and may promote the sync
    // intent if its requested mode is stronger.
    const key = prKey(requestRef);
    beginDetailVisit(owner, name, number, options);
    if (activeSelectionKey !== key) {
      acknowledgedMembership.clear();
      rememberDetail();
      // A pull request URL has no repository ID, but the chosen search row does.
      const savedRef =
        previewRef && prKey({ ...previewRef, repositoryKey: undefined }) === key ? previewRef : requestRef;
      const previous = savedRef.repositoryKey ? recentDetails.get(savedDetailKey(savedRef)) : undefined;
      detailCacheTick = previous ? nextWorkspaceLifecycleTick() : 0;
      // The observed-timestamp baseline belongs to the previous selection;
      // carrying it over would let another PR's sync clock gate this one.
      lastObservedFetchedAt = undefined;
      discussionLoaded = false;
      if (previous) {
        showSavedDetail(previous);
      } else if (isDetailShowingRef({ ...requestRef, repositoryKey: undefined })) {
        detail = null;
        detailLoaded = false;
        unsavedLocalBody = null;
      }
      activeSelectionKey = key;
      ++selectionGeneration;
    }
    if (loading && activeLoad?.key === key && activeLoad.execution !== null) {
      activeLoad.syncMode = strongerSyncMode(activeLoad.syncMode, syncMode);
      activeLoad.workflowApprovalSync ||= options.workflowApprovalSync ?? true;
      return;
    }

    const gen = ++syncGeneration;
    const currentLoad: {
      key: string;
      execution: AppExecution<void, DetailReadError> | null;
      syncMode: DetailSyncMode;
      workflowApprovalSync: boolean;
    } = {
      key,
      execution: null,
      syncMode,
      workflowApprovalSync: options.workflowApprovalSync ?? true,
    };
    activeLoad = currentLoad;

    // Keep the previously loaded detail visible while the new one
    // is in flight. Nulling `detail` here flipped consumers to a
    // "Loading…" empty state for every prop change, which produced
    // a visible flash when, for example, the workspace right
    // sidebar updates from one PR to another. Consumers that need
    // a "first load" empty state should check `detail === null`
    // alongside `loading`.
    // A repository just added has nothing to show yet; drop the other item
    // still on screen so the page shows loading instead.
    if (isDetailNotTracked() && !isDetailShowingRef(requestRef)) detail = null;
    loading = true;
    syncing = null;
    storeError = null;
    if (!isDetailShowingRef(requestRef)) detailLoaded = false;
    const envelopeTick = nextWorkspaceLifecycleTick();
    const read = executeGeneratedApiRequest("GET pull request", (client, signal) =>
      providerUsesHostRoute(requestRef)
        ? client.PullRequestsService.getPullOnHost(
            { ...providerHostRouteParams(requestRef), number: requestRef.number },
            { signal },
          )
        : client.PullRequestsService.getPull(
            { ...providerRouteParams(requestRef), number: requestRef.number },
            { signal },
          ),
    ).pipe(
      retryIdempotentRead,
      Effect.map((data): PullDetail => ({ ...data, events: data.events ?? [] })),
    );
    const program = Effect.gen(function* () {
      const workflow = yield* DetailWorkflow;
      const initialRead = yield* Effect.result(workflow.read(key, read));
      let recoveredBySync = false;
      let data: PullDetail;
      if (Result.isSuccess(initialRead)) {
        data = initialRead.success;
      } else if (
        currentLoad.syncMode !== false &&
        initialRead.failure._tag === "ApiProblemError" &&
        initialRead.failure.problem.code === ProblemCodes.pullNotFound
      ) {
        data = yield* executeGeneratedApiRequest("POST synchronize missing pull request", (client, signal) =>
          providerUsesHostRoute(requestRef)
            ? client.PullRequestsService.syncPullOnHost(
                { ...providerHostRouteParams(requestRef), number: requestRef.number },
                { signal },
              )
            : client.PullRequestsService.syncPull(
                { ...providerRouteParams(requestRef), number: requestRef.number },
                { signal },
              ),
        ).pipe(Effect.map((synced): PullDetail => ({ ...synced, events: synced.events ?? [] })));
        recoveredBySync = true;
      } else {
        return yield* Effect.fail(initialRead.failure);
      }
      reconcileListsAfterDetailSync();
      if (gen !== syncGeneration) return;
      const applied = yield* rebasePullMutations(requestRef, data, envelopeTick, () => {
        if (gen !== syncGeneration || activeSelectionKey !== key) return false;
        const didApply = applyEnvelopeAt(envelopeTick, () => {
          applyDetailAvailability(data);
          detail = withPreservedLocalBody(data);
        });
        if (didApply) noteObservedFetchedAt(data.detail_fetched_at);
        return didApply;
      });
      if (applied && !recoveredBySync) {
        const finalSyncMode = currentLoad.syncMode;
        if (finalSyncMode === true) {
          launchDetailSync(owner, name, number, requestRef);
        } else if (finalSyncMode === "background") {
          if (needsWorkflowApprovalSync(detail, currentLoad.workflowApprovalSync)) {
            launchDetailSync(owner, name, number, requestRef);
          } else {
            launchBackgroundDetailSync(owner, name, number, gen, observedFetchedAtBaseline(), requestRef);
          }
        }
      }
    }).pipe(
      Effect.ensuring(
        Effect.sync(() => {
          if (gen === syncGeneration) loading = false;
          if (activeLoad === currentLoad) activeLoad = null;
        }),
      ),
    );
    const execution = runtime.runCommand(program, {
      operation: "load pull request detail",
      safeContext: {
        provider: requestRef.provider,
        platformHost: concretePlatformHost(requestRef),
        owner,
        name,
        number,
      },
      onFailure: (failure) => {
        if (gen !== syncGeneration) return;
        storeError = detailReadErrorMessage(failure, owner, name);
        const missing = failure._tag === "ApiProblemError" && failure.problem.code === ProblemCodes.repoNotFound;
        notTracked = missing ? { error: storeError, key: notTrackedKey(requestRef) } : null;
      },
    });
    currentLoad.execution = execution;
  }

  function loadDetail(owner: string, name: string, number: number, options: DetailRequestOptions): void {
    startDetailLoad(owner, name, number, options);
  }

  function enqueueBackgroundDetailSyncEffect(
    owner: string,
    name: string,
    number: number,
    gen: number,
    previousFetchedAt: string | undefined,
    identity: DetailRequestRef,
  ): Effect.Effect<void, ApiProblemError | TransientTransportError, GeneratedApi | ProviderMutations> {
    return Effect.suspend(() => {
      const ref = detailRequestRef(owner, name, number, identity);
      if (gen === syncGeneration) syncing = ref;
      return executeGeneratedApiRequest("POST asynchronous pull request synchronization", (client, signal) =>
        providerUsesHostRoute(ref)
          ? client.PullRequestsService.enqueuePrSyncOnHost(
              { ...providerHostRouteParams(ref), number: ref.number },
              { signal },
            )
          : client.PullRequestsService.enqueuePrSync({ ...providerRouteParams(ref), number: ref.number }, { signal }),
      ).pipe(
        Effect.andThen(refreshAfterBackgroundDetailSyncEffect(owner, name, number, gen, previousFetchedAt, ref)),
        Effect.ensuring(
          Effect.sync(() => {
            if (syncing === ref) syncing = null;
            syncDep?.refreshSyncStatus?.();
          }),
        ),
      );
    });
  }

  function refreshAfterBackgroundDetailSyncEffect(
    owner: string,
    name: string,
    number: number,
    gen: number,
    previousFetchedAt: string | undefined,
    identity: DetailRequestRef,
  ): Effect.Effect<void, never, GeneratedApi | ProviderMutations> {
    return Effect.gen(function* () {
      for (const ms of [300, 700, 1_500, 3_000, 5_000]) {
        yield* Effect.sleep(ms);
        // Convergence is judged on the response's fetch timestamp, not the
        // store's: content-identical refreshes intentionally leave the
        // store timestamp untouched while the server has advanced.
        const result = yield* Effect.result(refreshDetailOnlyEffect(owner, name, number, identity, gen, true));
        if (Result.isSuccess(result) && result.success.fetchedAt && result.success.fetchedAt !== previousFetchedAt) {
          reconcileListsAfterDetailSync();
          return;
        }
      }
    });
  }

  function launchBackgroundDetailSync(
    owner: string,
    name: string,
    number: number,
    gen: number,
    previousFetchedAt: string | undefined,
    identity: DetailRequestRef,
  ): void {
    runtime.runCommand(enqueueBackgroundDetailSyncEffect(owner, name, number, gen, previousFetchedAt, identity), {
      operation: "synchronize pull request detail in background",
      safeContext: { owner, name, number },
      onFailure: () => {},
    });
  }

  function refreshDetailOnly(
    owner: string,
    name: string,
    number: number,
    identity: DetailRequestOptions,
    callbacks: DetailRefreshCallbacks = {},
  ): void {
    const program = refreshDetailOnlyEffect(owner, name, number, identity).pipe(
      Effect.tap(() => invokeMutationCallback(callbacks.onSuccess)),
      Effect.ensuring(invokeMutationCallback(callbacks.onSettled)),
    );
    runtime.runCommand(program, {
      operation: "refresh pull request detail",
      safeContext: { owner, name, number },
      onFailure: (failure) => invokeMutationFailure(callbacks.onFailure, detailReadErrorMessage(failure, owner, name)),
    });
  }

  function refreshRequest(owner: string, name: string, number: number, identity: DetailRequestOptions) {
    const ref = detailRequestRef(owner, name, number, identity);
    if (!isDetailShowingRef(ref)) return { ref, key: prKey(ref) };
    const verified = { ...ref, repositoryKey: ref.repositoryKey ?? repositoryKeyFromWire(detail?.repo) };
    const verifiedKey = prKey(verified);
    if (activeSelectionKey === verifiedKey) return { ref: verified, key: verifiedKey };
    const routeKey = prKey({ ...verified, repositoryKey: undefined });
    // A mutation can know the repository ID even when the selection began from a direct URL.
    // Keep the original selection key without dropping the mutation's verified ID.
    return { ref, key: activeSelectionKey === routeKey ? routeKey : prKey(ref) };
  }

  function refreshDetailOnlyEffect(
    owner: string,
    name: string,
    number: number,
    identity: DetailRequestOptions,
    expectedGeneration = syncGeneration,
    observeStaleSuccess = false,
  ): Effect.Effect<DetailRefreshResult, ApiProblemError | TransientTransportError, GeneratedApi | ProviderMutations> {
    return Effect.suspend(() => {
      const { ref, key } = refreshRequest(owner, name, number, identity);
      const requestSequence = ++detailRequestSequence;
      const envelopeTick = nextWorkspaceLifecycleTick();
      let activeSequences = inFlightDetailRefreshSequencesBySelection.get(key);
      if (activeSequences === undefined) {
        activeSequences = new Set();
        inFlightDetailRefreshSequencesBySelection.set(key, activeSequences);
      }
      activeSequences.add(requestSequence);
      const ownership = (): "current" | "irrelevant" | "superseded" => {
        if (activeSelectionKey !== key) return "irrelevant";
        if (
          expectedGeneration !== syncGeneration ||
          requestSequence < (latestSuccessfulDetailRequestSequenceBySelection.get(key) ?? 0)
        ) {
          return "superseded";
        }
        return "current";
      };
      const superseded = () =>
        TransientTransportError.make({
          operation: "reconcile pull request detail after superseded provider event",
          cause: new Error("a foreground detail read replaced event reconciliation"),
        });
      const read = executeGeneratedApiRequest("GET pull request detail after provider event", (client, signal) =>
        providerUsesHostRoute(ref)
          ? client.PullRequestsService.getPullOnHost(
              { ...providerHostRouteParams(ref), number: ref.number },
              { signal },
            )
          : client.PullRequestsService.getPull({ ...providerRouteParams(ref), number: ref.number }, { signal }),
      );
      return read.pipe(
        Effect.matchEffect({
          onFailure: (failure) =>
            Effect.sync(ownership).pipe(
              Effect.flatMap((status) =>
                status === "current"
                  ? Effect.fail(failure)
                  : status === "superseded"
                    ? Effect.fail(superseded())
                    : Effect.succeed<DetailRefreshResult>({ applied: false }),
              ),
            ),
          onSuccess: (data) =>
            Effect.gen(function* () {
              const status = ownership();
              const observed = {
                applied: false,
                ...(data.detail_fetched_at != null && { fetchedAt: data.detail_fetched_at }),
              };
              if (status === "irrelevant" || (status === "superseded" && observeStaleSuccess)) return observed;
              if (status === "superseded") return yield* Effect.fail(superseded());
              latestSuccessfulDetailRequestSequenceBySelection.set(key, requestSequence);
              const next: PullDetail = { ...data, events: data.events ?? [] };
              let supersededWhileInstalling = false;
              const applied = yield* rebasePullMutations(ref, next, envelopeTick, () => {
                const installStatus = ownership();
                if (installStatus === "irrelevant") return false;
                if (installStatus === "superseded") {
                  supersededWhileInstalling = true;
                  return false;
                }
                const didApply = applyEnvelopeAt(envelopeTick, () => {
                  storeError = null;
                  applyRefreshedDetail(withPreservedLocalBody(next));
                });
                if (didApply) noteObservedFetchedAt(data.detail_fetched_at);
                return didApply;
              });
              if (supersededWhileInstalling) return yield* Effect.fail(superseded());
              return {
                applied,
                ...(data.detail_fetched_at != null && { fetchedAt: data.detail_fetched_at }),
              };
            }),
        }),
        Effect.ensuring(
          Effect.sync(() => {
            const current = inFlightDetailRefreshSequencesBySelection.get(key);
            if (current === undefined) return;
            current.delete(requestSequence);
            if (current.size === 0) inFlightDetailRefreshSequencesBySelection.delete(key);
          }),
        ),
      );
    });
  }

  function isNewerFetchedAt(candidate: string | undefined, current: string | undefined): boolean {
    if (!candidate) return false;
    if (!current) return true;
    const candidateMs = Date.parse(candidate);
    const currentMs = Date.parse(current);
    if (Number.isFinite(candidateMs) && Number.isFinite(currentMs)) {
      return candidateMs > currentMs;
    }
    return candidate !== current;
  }

  function detailMissingSyncedState(next: PullDetail): boolean {
    if (detail === null) return true;
    if (Boolean(next.detail_loaded) && (!detailLoaded || !discussionLoaded)) return true;
    if (isNewerFetchedAt(next.detail_fetched_at, detail.detail_fetched_at)) return true;
    return JSON.stringify(detail.events) !== JSON.stringify(withHiddenDeletedComments(next).events);
  }

  function hasOverlappingInFlightDetailRead(key: string, startedReadSequence: number): boolean {
    const active = inFlightDetailRefreshSequencesBySelection.get(key);
    if (active === undefined) return false;
    for (const seq of active) {
      if (seq > startedReadSequence) return true;
    }
    return false;
  }

  function syncDetailEffect(
    owner: string,
    name: string,
    number: number,
    identity: DetailRequestOptions,
  ): Effect.Effect<boolean, ApiProblemError | TransientTransportError, GeneratedApi | ProviderMutations> {
    return Effect.suspend(() => {
      const { ref, key } = refreshRequest(owner, name, number, identity);
      const expectedGeneration = syncGeneration;
      const startedReadSequence = detailRequestSequence;
      const envelopeTick = nextWorkspaceLifecycleTick();
      const isCurrent = () => expectedGeneration === syncGeneration && activeSelectionKey === key;
      if (isCurrent()) syncing = ref;
      return executeGeneratedApiRequest("POST synchronize pull request detail", (client, signal) =>
        providerUsesHostRoute(ref)
          ? client.PullRequestsService.syncPullOnHost(
              { ...providerHostRouteParams(ref), number: ref.number },
              { signal },
            )
          : client.PullRequestsService.syncPull({ ...providerRouteParams(ref), number: ref.number }, { signal }),
      ).pipe(
        Effect.map((data): PullDetail => ({ ...data, events: data.events ?? [] })),
        Effect.tap(() => Effect.sync(reconcileListsAfterDetailSync)),
        Effect.flatMap((next) =>
          Effect.gen(function* () {
            let rejectedByNewerEnvelope = false;
            let applied = yield* rebasePullMutations(ref, next, envelopeTick, () => {
              if (!isCurrent()) return false;
              storeError = null;
              const didApply = applyEnvelopeAt(envelopeTick, () => {
                applyRefreshedDetail(withPreservedLocalBody(next));
              });
              if (didApply) {
                noteObservedFetchedAt(next.detail_fetched_at);
              } else {
                rejectedByNewerEnvelope = true;
              }
              return didApply;
            });
            // A read started while POST /sync was in flight carries a newer
            // envelope tick and can hold pre-sync SQLite state (such as
            // detail_loaded=false or missing posted comments). Re-read SQLite
            // after the sync commits both when that read already rejected this
            // envelope and when it is still pending so it is superseded without
            // clobbering any workspace created during the sync.
            const needsPostSyncRead =
              isCurrent() &&
              ((!applied && rejectedByNewerEnvelope && detailMissingSyncedState(next)) ||
                hasOverlappingInFlightDetailRead(key, startedReadSequence));
            if (needsPostSyncRead) {
              const followUp = yield* Effect.result(
                refreshDetailOnlyEffect(owner, name, number, ref, expectedGeneration, true),
              );
              if (Result.isSuccess(followUp) && followUp.success.applied) {
                applied = true;
              }
            }
            // An overlapping read may already carry this synchronized action context.
            return (
              applied ||
              (isCurrent() &&
                !detailMissingSyncedState(next) &&
                detail?.merge_request.State === next.merge_request.State &&
                detail?.reviewed_head_sha === next.reviewed_head_sha &&
                detail?.platform_head_sha === next.platform_head_sha &&
                detail?.merge_request.HeadRepoCloneURL === next.merge_request.HeadRepoCloneURL)
            );
          }),
        ),
        Effect.ensuring(
          Effect.sync(() => {
            if (syncing === ref) syncing = null;
            syncDep?.refreshSyncStatus?.();
          }),
        ),
      );
    });
  }

  function launchDetailSync(owner: string, name: string, number: number, identity: DetailRequestOptions): void {
    runtime.runCommand(syncDetailEffect(owner, name, number, identity), {
      operation: "synchronize pull request detail",
      safeContext: { owner, name, number },
      onFailure: () => {},
    });
  }

  function syncDetailNow(
    owner: string,
    name: string,
    number: number,
    identity: DetailRequestOptions,
    callbacks: DetailSyncCallbacks = {},
  ): void {
    const ref = detailRequestRef(owner, name, number, identity);
    activeLoad = null;
    if (activeSelectionKey !== prKey(ref)) {
      acknowledgedMembership.clear();
      detailLoaded = false;
      discussionLoaded = false;
    }
    activeSelectionKey = prKey(ref);
    syncGeneration += 1;
    const program = syncDetailEffect(owner, name, number, ref).pipe(
      Effect.tap((refreshed) => invokeDetailSyncSuccess(callbacks.onSuccess, refreshed)),
      Effect.ensuring(invokeMutationCallback(callbacks.onSettled)),
    );
    runtime.runCommand(program, {
      operation: "synchronize pull request detail",
      safeContext: { owner, name, number },
      onFailure: (failure) => invokeMutationFailure(callbacks.onFailure, detailReadErrorMessage(failure, owner, name)),
    });
  }

  function refreshPendingCI(
    owner: string,
    name: string,
    number: number,
    identity: DetailRequestOptions,
    callbacks: DetailRefreshCallbacks = {},
  ): void {
    const ref = detailRequestRef(owner, name, number, identity);
    if (syncing || !isDetailShowingRef(ref)) {
      callbacks.onSettled?.();
      return;
    }
    const key = prKey(ref);
    const gen = syncGeneration;
    const envelopeTick = nextWorkspaceLifecycleTick();
    if (gen === syncGeneration) syncing = ref;
    const request = executeGeneratedApiRequest("POST refresh pull request CI checks", (client, signal) =>
      providerUsesHostRoute(ref)
        ? client.PullRequestsService.refreshPullCiOnHost(
            { ...providerHostRouteParams(ref), number: ref.number },
            { signal },
          )
        : client.PullRequestsService.refreshPullCi({ ...providerRouteParams(ref), number: ref.number }, { signal }),
    ).pipe(Effect.map((data): PullDetail => ({ ...data, events: data.events ?? [] })));
    const program = Effect.gen(function* () {
      const workflow = yield* DetailWorkflow;
      const next = yield* workflow.refreshCI(key, request);
      if (gen !== syncGeneration) return;
      yield* rebasePullMutations(ref, next, envelopeTick, () => {
        if (gen !== syncGeneration || !isDetailShowingRef(ref)) return false;
        storeError = null;
        const didApply = applyEnvelopeAt(envelopeTick, () => {
          applyRefreshedDetail(withPreservedLocalBody(next));
        });
        if (didApply) {
          noteObservedFetchedAt(next.detail_fetched_at);
          const warning = next.warnings?.[0];
          if (warning) showFlash(warning, { tone: "warning" });
        }
        return didApply;
      });
      if (needsWorkflowApprovalSync(detail, identity.workflowApprovalSync ?? true)) {
        yield* syncDetailEffect(owner, name, number, ref);
      }
      if (gen === syncGeneration) refreshPullsIfActive();
      yield* invokeMutationCallback(callbacks.onSuccess);
    }).pipe(
      Effect.ensuring(
        Effect.gen(function* () {
          yield* Effect.sync(() => {
            if (syncing === ref) syncing = null;
            syncDep?.refreshSyncStatus?.();
          });
          yield* invokeMutationCallback(callbacks.onSettled);
        }),
      ),
    );
    runtime.runCommand(program, {
      operation: "refresh pull request CI checks",
      safeContext: { owner, name, number },
      onFailure: (failure) => {
        const message = detailReadErrorMessage(failure, owner, name);
        showFlash(message, { tone: "danger" });
        invokeMutationFailure(callbacks.onFailure, message);
      },
    });
  }

  function setPullState(
    routeRef: ProviderRouteRef,
    number: number,
    state: GithubStateInputBody["state"],
    callbacks: ProviderActionCallbacks = {},
  ): void {
    runPullAction(
      routeRef,
      number,
      "change pull request state",
      (ref) =>
        executeGeneratedApiRequest("POST pull request state", (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.PullRequestsService.setPrGithubStateOnHost(
                { ...providerHostRouteParams(ref), number: number },
                { state },
                { signal },
              )
            : client.PullRequestsService.setPrGithubState(
                { ...providerRouteParams(ref), number: number },
                { state },
                { signal },
              ),
        ).pipe(Effect.asVoid),
      callbacks,
    );
  }

  function setPullLabels(
    owner: string,
    name: string,
    number: number,
    labels: Label[],
    callbacks: MutationCallbacks = {},
  ): void {
    const change = membershipChange(
      (detail?.merge_request.labels ?? []).map((label) => label.name),
      labels.map((label) => label.name),
    );
    const program = Effect.gen(function* () {
      const ref = yield* Effect.try({
        try: () => currentDetailRef(owner, name, number),
        catch: (cause) => TransientTransportError.make({ operation: "update pull request labels", cause }),
      });
      const key = `pull\u0000${providerItemKey({
        provider: ref.provider,
        platformHost: concretePlatformHost(ref),
        owner,
        name,
        number,
      })}\u0000labels`;
      const previousLabels = detail?.merge_request.labels ?? [];
      const mutations = yield* ProviderMutations;
      const commit = executeGeneratedApiRequest("PATCH pull request labels", (client, signal) =>
        providerUsesHostRoute(ref)
          ? client.PullRequestsService.updatePrLabelsOnHost(
              { ...providerHostRouteParams(ref), number: number },
              change,
              { signal },
            )
          : client.PullRequestsService.updatePrLabels({ ...providerRouteParams(ref), number: number }, change, {
              signal,
            }),
      ).pipe(Effect.map((response) => response.labels ?? []));
      const refreshOnStale = executeGeneratedApiRequest(
        "sync pull request after stale label mutation",
        (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.PullRequestsService.syncPullOnHost({ ...providerHostRouteParams(ref), number: number }, { signal })
            : client.PullRequestsService.syncPull({ ...providerRouteParams(ref), number: number }, { signal }),
      ).pipe(Effect.map((response) => response.merge_request.labels ?? []));
      const apply = (nextLabels: Label[]) =>
        Effect.sync(() => {
          if (isDetailShowingRef(ref) && detail) {
            detail = { ...detail, merge_request: { ...detail.merge_request, labels: nextLabels } };
          }
        });
      const acknowledge = (confirmed: Label[]) =>
        Effect.sync(() => {
          if (activeSelectionKey === prKey(ref) || activeSelectionKey === prKey({ ...ref, repositoryKey: undefined })) {
            acknowledgedMembership.record(key, nextWorkspaceLifecycleTick(), apply(confirmed));
          }
        });
      yield* submitDetailMutation(mutations, ref, {
        key,
        baseline: previousLabels,
        optimistic: labels,
        apply,
        commit: commit.pipe(Effect.tap(acknowledge)),
        refreshOnStale: refreshOnStale.pipe(Effect.tap(acknowledge)),
      });
      yield* Effect.sync(refreshPullsIfActive);
      yield* invokeMutationCallback(callbacks.onSuccess);
    }).pipe(Effect.ensuring(invokeMutationCallback(callbacks.onSettled)));

    runtime.runCommand(program, {
      operation: "update pull request labels",
      safeContext: { owner, name, number },
      onFailure: (failure) => {
        const message = providerMutationFailureMessage(failure, "failed to update labels");
        showFlash(message, { tone: "danger" });
        invokeMutationFailure(callbacks.onFailure, message);
      },
    });
  }

  function setPullAssignees(
    owner: string,
    name: string,
    number: number,
    assignees: string[],
    callbacks: MutationCallbacks = {},
  ): void {
    const change = membershipChange(detail?.merge_request.assignees ?? [], assignees);
    const program = Effect.gen(function* () {
      const ref = yield* Effect.try({
        try: () => currentDetailRef(owner, name, number),
        catch: (cause) => TransientTransportError.make({ operation: "update pull request assignees", cause }),
      });
      const key = `pull\u0000${providerItemKey({
        provider: ref.provider,
        platformHost: concretePlatformHost(ref),
        owner,
        name,
        number,
      })}\u0000assignees`;
      const previousAssignees = detail?.merge_request.assignees ?? [];
      const mutations = yield* ProviderMutations;
      const commit = executeGeneratedApiRequest("PATCH pull request assignees", (client, signal) =>
        providerUsesHostRoute(ref)
          ? client.PullRequestsService.updatePrAssigneesOnHost(
              { ...providerHostRouteParams(ref), number: number },
              change,
              { signal },
            )
          : client.PullRequestsService.updatePrAssignees({ ...providerRouteParams(ref), number: number }, change, {
              signal,
            }),
      ).pipe(Effect.map((response) => response.assignees ?? []));
      const refreshOnStale = executeGeneratedApiRequest(
        "sync pull request after stale assignee mutation",
        (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.PullRequestsService.syncPullOnHost({ ...providerHostRouteParams(ref), number: number }, { signal })
            : client.PullRequestsService.syncPull({ ...providerRouteParams(ref), number: number }, { signal }),
      ).pipe(Effect.map((response) => response.merge_request.assignees ?? []));
      const apply = (nextAssignees: string[]) =>
        Effect.sync(() => {
          if (isDetailShowingRef(ref) && detail) {
            detail = {
              ...detail,
              merge_request: { ...detail.merge_request, assignees: nextAssignees },
            };
          }
        });
      const acknowledge = (confirmed: string[]) =>
        Effect.sync(() => {
          if (activeSelectionKey === prKey(ref) || activeSelectionKey === prKey({ ...ref, repositoryKey: undefined })) {
            acknowledgedMembership.record(key, nextWorkspaceLifecycleTick(), apply(confirmed));
          }
        });
      yield* submitDetailMutation(mutations, ref, {
        key,
        baseline: previousAssignees,
        optimistic: assignees,
        apply,
        commit: commit.pipe(Effect.tap(acknowledge)),
        refreshOnStale: refreshOnStale.pipe(Effect.tap(acknowledge)),
      });
      yield* Effect.sync(refreshPullsIfActive);
      yield* invokeMutationCallback(callbacks.onSuccess);
    }).pipe(Effect.ensuring(invokeMutationCallback(callbacks.onSettled)));

    runtime.runCommand(program, {
      operation: "update pull request assignees",
      safeContext: { owner, name, number },
      onFailure: (failure) => {
        const message = providerMutationFailureMessage(failure, "failed to update assignees");
        showFlash(message, { tone: "danger" });
        invokeMutationFailure(callbacks.onFailure, message);
      },
    });
  }

  function setPullReviewers(
    owner: string,
    name: string,
    number: number,
    reviewers: string[],
    callbacks: MutationCallbacks = {},
  ): void {
    const change = membershipChange(detail?.merge_request.requested_reviewers ?? [], reviewers);
    const program = Effect.gen(function* () {
      const ref = yield* Effect.try({
        try: () => currentDetailRef(owner, name, number),
        catch: (cause) => TransientTransportError.make({ operation: "update pull request reviewers", cause }),
      });
      const key = `pull\u0000${providerItemKey({
        provider: ref.provider,
        platformHost: concretePlatformHost(ref),
        owner,
        name,
        number,
      })}\u0000reviewers`;
      const previousReviewers = detail?.merge_request.requested_reviewers ?? [];
      const mutations = yield* ProviderMutations;
      const commit = executeGeneratedApiRequest("PATCH pull request reviewers", (client, signal) =>
        providerUsesHostRoute(ref)
          ? client.PullRequestsService.updatePrReviewersOnHost(
              { ...providerHostRouteParams(ref), number: number },
              change,
              { signal },
            )
          : client.PullRequestsService.updatePrReviewers({ ...providerRouteParams(ref), number: number }, change, {
              signal,
            }),
      ).pipe(Effect.map((response) => response.reviewers ?? []));
      const refreshOnStale = executeGeneratedApiRequest(
        "sync pull request after stale reviewer mutation",
        (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.PullRequestsService.syncPullOnHost({ ...providerHostRouteParams(ref), number: number }, { signal })
            : client.PullRequestsService.syncPull({ ...providerRouteParams(ref), number: number }, { signal }),
      ).pipe(Effect.map((response) => response.merge_request.requested_reviewers ?? []));
      const apply = (nextReviewers: string[]) =>
        Effect.sync(() => {
          if (isDetailShowingRef(ref) && detail) {
            detail = {
              ...detail,
              merge_request: { ...detail.merge_request, requested_reviewers: nextReviewers },
            };
          }
        });
      const acknowledge = (confirmed: string[]) =>
        Effect.sync(() => {
          if (activeSelectionKey === prKey(ref) || activeSelectionKey === prKey({ ...ref, repositoryKey: undefined })) {
            acknowledgedMembership.record(key, nextWorkspaceLifecycleTick(), apply(confirmed));
          }
        });
      yield* submitDetailMutation(mutations, ref, {
        key,
        baseline: previousReviewers,
        optimistic: reviewers,
        apply,
        commit: commit.pipe(Effect.tap(acknowledge)),
        refreshOnStale: refreshOnStale.pipe(Effect.tap(acknowledge)),
      });
      yield* Effect.sync(refreshPullsIfActive);
      yield* invokeMutationCallback(callbacks.onSuccess);
    }).pipe(Effect.ensuring(invokeMutationCallback(callbacks.onSettled)));

    runtime.runCommand(program, {
      operation: "update pull request reviewers",
      safeContext: { owner, name, number },
      onFailure: (failure) => {
        const message = providerMutationFailureMessage(failure, "failed to update reviewers");
        showFlash(message, { tone: "danger" });
        invokeMutationFailure(callbacks.onFailure, message);
      },
    });
  }

  type PRContentProjection = {
    readonly title?: string;
    readonly body?: string;
  };

  type PreparedPRContentUpdate = {
    readonly ref: DetailRequestRef;
    readonly state: { settled: boolean };
    readonly program: Effect.Effect<void, ProviderMutationFailure, ProviderMutations>;
  };

  function preparePRContentUpdate(
    routeRef: ProviderRouteRef,
    number: number,
    fields: EditPRContentInputBody,
    callbacks: MutationCallbacks = {},
    requireVisible: boolean,
    base?: BodyBase,
  ): PreparedPRContentUpdate | undefined {
    const requestedRef = detailRequestRef(routeRef.owner, routeRef.name, number, routeRef);
    const visibleDetail = isDetailShowingRef(requestedRef) ? detail : null;
    const ref = visibleDetail
      ? { ...requestedRef, repositoryKey: repositoryKeyFromWire(visibleDetail.repo) }
      : requestedRef;
    if (requireVisible && visibleDetail === null) return undefined;
    // An edit made over unsaved ticks started from what those ticks started from:
    // the provider never had the ticked text if their save is dropped or fails.
    const sentBase =
      base ??
      (unsavedLocalBody !== null &&
      unsavedLocalBody.body === fields.expected_body &&
      sameRepositoryKey(unsavedLocalBody.repositoryKey, ref.repositoryKey) &&
      sameBodyTarget(unsavedLocalBody.provider, unsavedLocalBody.platformHost, ref.provider, ref.platformHost) &&
      unsavedLocalBody.owner === ref.owner &&
      unsavedLocalBody.name === ref.name &&
      unsavedLocalBody.number === number
        ? unsavedLocalBody.base
        : undefined);
    const baseline: PRContentProjection = {
      ...(fields.title !== undefined && { title: visibleDetail?.merge_request.Title ?? fields.title }),
      ...(fields.body !== undefined && { body: visibleDetail?.merge_request.Body ?? fields.body }),
    };
    const optimistic: PRContentProjection = { ...fields };
    let mutationTick = 0;
    const apply = (projection: PRContentProjection) =>
      Effect.sync(() => {
        if (!isDetailShowingRef(ref) || detail === null) return;
        const projectedBody =
          projection.body !== undefined &&
          unsavedLocalBody !== null &&
          sameRepositoryKey(unsavedLocalBody.repositoryKey, ref.repositoryKey) &&
          sameBodyTarget(unsavedLocalBody.provider, unsavedLocalBody.platformHost, ref.provider, ref.platformHost) &&
          unsavedLocalBody.owner === ref.owner &&
          unsavedLocalBody.name === ref.name &&
          unsavedLocalBody.number === number &&
          unsavedLocalBody.body !== projection.body
            ? unsavedLocalBody.body
            : projection.body;
        detail = {
          ...detail,
          merge_request: {
            ...detail.merge_request,
            ...(projection.title !== undefined && { Title: projection.title }),
            ...(projectedBody !== undefined && { Body: projectedBody }),
          },
        };
        detailEnvelopeTick = Math.max(detailEnvelopeTick, mutationTick);
      });
    const state = { settled: false };
    let confirmedDetail: { readonly detail: PullDetail; readonly envelopeTick: number } | undefined;
    let acknowledgedUnsavedTarget: UnsavedTarget | null = null;
    const program = Effect.gen(function* () {
      const mutations = yield* ProviderMutations;
      mutationTick = nextWorkspaceLifecycleTick();
      const commit = Effect.suspend(() => {
        const envelopeTick = nextWorkspaceLifecycleTick();
        const request = sentBase === undefined ? fields : { ...fields, expected_body: sentBase.body };
        return executeGeneratedApiRequest("PATCH pull request content", (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.PullRequestsService.editPrContentOnHost(
                { ...providerHostRouteParams(ref), number: number },
                request,
                { signal },
              )
            : client.PullRequestsService.editPrContent({ ...providerRouteParams(ref), number: number }, request, {
                signal,
              }),
        ).pipe(
          Effect.map((response): PullDetail => ({ ...response, events: response.events ?? [] })),
          Effect.tap((response) =>
            Effect.sync(() => {
              confirmedDetail = { detail: response, envelopeTick };
              if (sentBase !== undefined) sentBase.body = response.merge_request.Body;
              if (
                fields.body !== undefined &&
                unsavedLocalBody !== null &&
                unsavedLocalBody.body === fields.body &&
                sameRepositoryKey(unsavedLocalBody.repositoryKey, ref.repositoryKey) &&
                sameRepositoryKey(unsavedLocalBody.repositoryKey, repositoryKeyFromWire(response.repo)) &&
                sameBodyTarget(
                  unsavedLocalBody.provider,
                  unsavedLocalBody.platformHost,
                  ref.provider,
                  ref.platformHost,
                ) &&
                unsavedLocalBody.owner === ref.owner &&
                unsavedLocalBody.name === ref.name &&
                unsavedLocalBody.number === number
              ) {
                acknowledgedUnsavedTarget = unsavedLocalBody;
              }
            }),
          ),
          Effect.map((response): PRContentProjection => ({
            ...(fields.title !== undefined && { title: response.merge_request.Title }),
            ...(fields.body !== undefined && { body: response.merge_request.Body }),
          })),
        );
      });
      const refreshOnStale = Effect.suspend(() => {
        const refreshTick = nextWorkspaceLifecycleTick();
        // A stored read, not a sync: the server stored the description it refused
        // over, and a sync can fail while that read still works.
        return executeGeneratedApiRequest("GET pull request after stale content mutation", (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.PullRequestsService.getPullOnHost({ ...providerHostRouteParams(ref), number: number }, { signal })
            : client.PullRequestsService.getPull({ ...providerRouteParams(ref), number: number }, { signal }),
        ).pipe(
          Effect.map((response): PullDetail => ({ ...response, events: response.events ?? [] })),
          // The refused edit must not stay on screen, even if this read fails.
          Effect.ensuring(
            Effect.sync(() => {
              if (sentBase !== undefined && unsavedLocalBody?.base === sentBase) unsavedLocalBody = null;
            }),
          ),
          Effect.tap((response) =>
            rebasePullMutations(ref, response, refreshTick, () => {
              if (!isDetailShowingRef(ref)) return false;
              return applyEnvelopeAt(refreshTick, () => {
                applyRefreshedDetail(withPreservedLocalBody(response));
                noteObservedFetchedAt(response.detail_fetched_at);
              });
            }),
          ),
          Effect.map((response): PRContentProjection => ({
            title: response.merge_request.Title,
            body: response.merge_request.Body,
          })),
        );
      }).pipe(Effect.provideService(ProviderMutations, mutations));
      yield* submitDetailMutation(mutations, ref, {
        key: pullMutationKey(ref, "content"),
        // A failed save shows the last confirmed text, not the ticked text.
        baseline: { ...baseline, ...(sentBase !== undefined && { body: sentBase.body }) },
        optimistic,
        apply,
        commit,
        refreshOnStale,
      });
      state.settled = true;
      if (acknowledgedUnsavedTarget !== null && unsavedLocalBody === acknowledgedUnsavedTarget) {
        unsavedLocalBody = null;
      }
      const confirmed = confirmedDetail;
      if (confirmed !== undefined) {
        yield* rebasePullMutations(ref, confirmed.detail, confirmed.envelopeTick, () => {
          if (!isDetailShowingRef(ref)) return false;
          return applyEnvelopeAt(confirmed.envelopeTick, () => {
            applyRefreshedDetail(withPreservedLocalBody(confirmed.detail));
            noteObservedFetchedAt(confirmed.detail.detail_fetched_at);
          });
        });
      }
      refreshPullsIfActive();
      yield* invokeMutationCallback(callbacks.onSuccess);
    }).pipe(Effect.ensuring(invokeMutationCallback(callbacks.onSettled)));
    return { ref, state, program };
  }

  function flashUnlessExplained(
    failure: ProviderMutationFailure,
    message: string,
    explainsRefusal: MutationCallbacks["explainsRefusal"],
  ): void {
    if (failure._tag === "MutationNeedsReview" && explainsRefusal?.()) return;
    showFlash(message, { tone: "danger" });
  }

  function updatePRContent(
    routeRef: ProviderRouteRef,
    number: number,
    fields: EditPRContentInputBody,
    callbacks: MutationCallbacks = {},
  ): void {
    const update = preparePRContentUpdate(routeRef, number, fields, callbacks, true);
    if (update === undefined) {
      invokeMutationFailure(callbacks.onFailure, "The selected pull request changed before the edit started.");
      Effect.runSync(invokeMutationCallback(callbacks.onSettled));
      return;
    }
    let admitted = false;
    const body = fields.body;
    const program =
      body === undefined
        ? update.program
        : Effect.gen(function* () {
            if (
              unsavedLocalBody !== null &&
              sameRepositoryKey(unsavedLocalBody.repositoryKey, update.ref.repositoryKey) &&
              sameBodyTarget(
                unsavedLocalBody.provider,
                unsavedLocalBody.platformHost,
                update.ref.provider,
                update.ref.platformHost,
              ) &&
              unsavedLocalBody.owner === update.ref.owner &&
              unsavedLocalBody.name === update.ref.name &&
              unsavedLocalBody.number === number
            ) {
              unsavedLocalBody = null;
            }
            const workflow = yield* DetailWorkflow;
            const mutations = yield* ProviderMutations;
            yield* workflow
              .submitLatestWrite(
                prKey(update.ref),
                Effect.sync(() => {
                  admitted = true;
                }).pipe(Effect.andThen(update.program), Effect.provideService(ProviderMutations, mutations)),
              )
              .pipe(
                // A save that never ran, replaced or dropped with a refused one, still has to settle.
                Effect.ensuring(
                  Effect.suspend(() => (admitted ? Effect.void : invokeMutationCallback(callbacks.onSettled))),
                ),
              );
            if (!admitted) invokeMutationFailure(callbacks.onFailure, "A newer save replaced this edit.");
          });
    runtime.runCommand(program, {
      operation: "update pull request content",
      safeContext: {
        provider: update.ref.provider,
        platformHost: concretePlatformHost(update.ref),
        owner: update.ref.owner,
        name: update.ref.name,
        number,
      },
      onFailure: (failure) => {
        if (update.state.settled) {
          showFlash("Pull request content was updated, but the latest detail could not be reconciled.", {
            tone: "danger",
          });
          return;
        }
        const message = providerMutationFailureMessage(failure, "failed to update pull request");
        flashUnlessExplained(failure, message, callbacks.explainsRefusal);
        invokeMutationFailure(callbacks.onFailure, message);
      },
    });
  }

  // Replaces the in-memory PR body without touching the server. Pair
  // with savePRBodyInBackground for instant-feedback edits (e.g. task-
  // list checkbox clicks): apply the change locally first, then push
  // it asynchronously so the click never blocks on the network. Marks
  // the body as unsaved so a background refresh can't revert it
  // before the debounced PATCH lands. Returns the description the unsaved
  // edits started from, for the save to send as expected_body.
  function setLocalPRBody(
    provider: string,
    platformHost: string | undefined,
    owner: string,
    name: string,
    number: number,
    body: string,
  ): BodyBase | undefined {
    if (
      !detail ||
      !sameBodyTarget(detail.repo?.provider, detail.repo?.platform_host, provider, platformHost) ||
      detail.repo_owner !== owner ||
      detail.repo_name !== name ||
      detail.merge_request.Number !== number
    ) {
      return undefined;
    }
    const repositoryKey = repositoryKeyFromWire(detail.repo);
    const sameUnsavedItem =
      unsavedLocalBody !== null &&
      sameRepositoryKey(unsavedLocalBody.repositoryKey, repositoryKey) &&
      sameBodyTarget(unsavedLocalBody.provider, unsavedLocalBody.platformHost, provider, platformHost) &&
      unsavedLocalBody.owner === owner &&
      unsavedLocalBody.name === name &&
      unsavedLocalBody.number === number;
    unsavedLocalBody = {
      provider,
      platformHost,
      repositoryKey,
      owner,
      name,
      number,
      body,
      base: sameUnsavedItem ? unsavedLocalBody!.base : { body: detail.merge_request.Body },
    };
    detail = {
      ...detail,
      merge_request: { ...detail.merge_request, Body: body },
    };
    return unsavedLocalBody.base;
  }

  // Task-list interactions have already projected the body locally.
  // Submit the captured edit through the same acknowledged per-pull
  // content queue as explicit title/body saves so transport order and
  // response ownership cannot escape the application runtime.
  function savePRBodyInBackground(
    routeRef: ProviderRouteRef,
    number: number,
    body: string,
    base?: BodyBase,
    explainsRefusal?: MutationCallbacks["explainsRefusal"],
  ): void {
    const update = preparePRContentUpdate(routeRef, number, { body }, {}, false, base);
    if (update === undefined) return;
    const program = Effect.gen(function* () {
      const workflow = yield* DetailWorkflow;
      const mutations = yield* ProviderMutations;
      yield* workflow.submitLatestWrite(
        prKey(update.ref),
        update.program.pipe(Effect.provideService(ProviderMutations, mutations)),
      );
    });
    runtime.runCommand(program, {
      operation: "save pull request body in background",
      safeContext: {
        provider: update.ref.provider,
        platformHost: concretePlatformHost(update.ref),
        owner: update.ref.owner,
        name: update.ref.name,
        number,
      },
      onFailure: (failure) => {
        const message = providerMutationFailureMessage(failure, "failed to update pull request body");
        flashUnlessExplained(failure, message, explainsRefusal);
      },
    });
  }

  function startDetailPolling(owner: string, name: string, number: number, identity: DetailRequestOptions): void {
    const ref = detailRequestRef(owner, name, number, identity);
    activeDetailRef = ref;
    const pollingGeneration = ++detailPollingGeneration;
    if (unsubSyncComplete !== null) {
      unsubSyncComplete();
      unsubSyncComplete = null;
    }
    const pollOnce = Effect.suspend(() =>
      syncing || opts.getAirplaneMode?.()
        ? Effect.void
        : enqueueBackgroundDetailSyncEffect(owner, name, number, syncGeneration, observedFetchedAtBaseline(), ref),
    ).pipe(Effect.catch(() => Effect.void));
    const program = Effect.gen(function* () {
      const workflow = yield* DetailWorkflow;
      yield* workflow.stopPolling;
      if (pollingGeneration !== detailPollingGeneration) return;
      yield* Effect.sleep("60 seconds");
      if (pollingGeneration !== detailPollingGeneration) return;
      yield* workflow.poll(pollOnce, "60 seconds");
    });
    runtime.runCommand(program, {
      operation: "poll pull request detail",
      safeContext: {
        provider: ref.provider,
        platformHost: concretePlatformHost(ref),
        owner,
        name,
        number,
      },
      onFailure: () => {},
    });
    if (syncDep) {
      unsubSyncComplete = syncDep.subscribeSyncComplete(() => {
        if (!syncing) refreshDetailOnly(owner, name, number, ref);
        launchDetailSync(owner, name, number, ref);
      });
    }
  }

  function stopDetailPolling(): void {
    activeDetailRef = null;
    detailPollingGeneration += 1;
    if (unsubSyncComplete !== null) {
      unsubSyncComplete();
      unsubSyncComplete = null;
    }
    const program = Effect.gen(function* () {
      const workflow = yield* DetailWorkflow;
      yield* workflow.stopPolling;
    });
    runtime.runCommand(program, {
      operation: "stop pull request detail polling",
      safeContext: {},
      onFailure: () => {},
    });
  }

  function refreshActiveDetailEffect() {
    return Effect.suspend(() => {
      const ref = activeDetailRef;
      return ref === null || syncing
        ? Effect.void
        : refreshDetailOnlyEffect(ref.owner, ref.name, ref.number, ref).pipe(Effect.asVoid);
    });
  }

  function toggleDetailPRStar(routeRef: ProviderRouteRef, number: number, currentlyStarred: boolean): void {
    const ref = detailRequestRef(routeRef.owner, routeRef.name, number, routeRef);
    if (!isDetailShowingRef(ref) || detail === null) return;
    const baseline = detail.merge_request.Starred ?? currentlyStarred;
    const optimistic = !baseline;
    let mutationTick = 0;
    const apply = (starred: boolean) =>
      Effect.sync(() => {
        optimisticDetailStarUpdate(ref, number, starred, mutationTick);
        pullsDep?.optimisticStarUpdate?.(ref, number, starred);
      });
    const starredItem: UnsetStarredParams = {
      item_type: "pr",
      provider: ref.provider,
      platform_host: concretePlatformHost(ref),
      owner: ref.owner,
      name: ref.name,
      number,
    };
    const program = Effect.gen(function* () {
      const mutations = yield* ProviderMutations;
      mutationTick = nextWorkspaceLifecycleTick();
      const commit = (
        baseline
          ? executeGeneratedApiRequest<void>("DELETE pull request star", (client, signal) =>
              client.SettingsService.unsetStarred(starredItem, { signal }),
            )
          : executeGeneratedApiRequest<void>("PUT pull request star", (client, signal) =>
              client.SettingsService.setStarred(starredItem, { signal }),
            )
      ).pipe(Effect.as(optimistic));
      const refreshOnStale = executeGeneratedApiRequest(
        "GET pull request after stale star mutation",
        (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.PullRequestsService.getPullOnHost({ ...providerHostRouteParams(ref), number: number }, { signal })
            : client.PullRequestsService.getPull({ ...providerRouteParams(ref), number: number }, { signal }),
      ).pipe(Effect.map((response) => response.merge_request.Starred ?? baseline));
      yield* submitDetailMutation(mutations, ref, {
        key: pullMutationKey(ref, "star"),
        baseline,
        optimistic,
        apply,
        commit,
        refreshOnStale,
      });
      refreshPullsIfActive();
    });
    runtime.runCommand(program, {
      operation: baseline ? "unstar pull request" : "star pull request",
      safeContext: {
        provider: ref.provider,
        platformHost: concretePlatformHost(ref),
        owner: ref.owner,
        name: ref.name,
        number,
      },
      onFailure: (failure) => {
        const message = providerMutationFailureMessage(
          failure,
          baseline ? "failed to unstar pull request" : "failed to star pull request",
        );
        showFlash(message, { tone: "danger" });
      },
    });
  }

  function optimisticDetailStarUpdate(
    routeRef: ProviderRouteRef,
    number: number,
    starred: boolean,
    envelopeTick = 0,
  ): void {
    const ref = detailRequestRef(routeRef.owner, routeRef.name, number, routeRef);
    recentDetails.delete(savedDetailKey(ref));
    if (!isDetailShowingRef(ref) || detail === null) return;
    detail = { ...detail, merge_request: { ...detail.merge_request, Starred: starred } };
    detailEnvelopeTick = Math.max(detailEnvelopeTick, envelopeTick);
  }

  function submitComment(
    owner: string,
    name: string,
    number: number,
    body: string,
    callbacks: MutationCallbacks = {},
  ): void {
    let mutationSettled = false;
    const program = Effect.gen(function* () {
      const ref = yield* Effect.try({
        try: () => currentDetailRef(owner, name, number),
        catch: (cause) => TransientTransportError.make({ operation: "post pull request comment", cause }),
      });
      const key = pullMutationKey(ref, "comment-posts");
      const mutations = yield* ProviderMutations;
      const commit = executeGeneratedApiRequest("POST pull request comment", (client, signal) =>
        providerUsesHostRoute(ref)
          ? client.PullRequestsService.postPrCommentOnHost(
              { ...providerHostRouteParams(ref), number: number },
              { body },
              { signal },
            )
          : client.PullRequestsService.postPrComment(
              { ...providerRouteParams(ref), number: number },
              { body },
              { signal },
            ),
      ).pipe(Effect.asVoid);
      yield* submitDetailMutation(mutations, ref, {
        key,
        baseline: undefined,
        optimistic: undefined,
        apply: () => Effect.void,
        commit,
        refreshOnStale: executeGeneratedApiRequest(
          "sync pull request after stale comment submission",
          (client, signal) =>
            providerUsesHostRoute(ref)
              ? client.PullRequestsService.syncPullOnHost(
                  { ...providerHostRouteParams(ref), number: number },
                  { signal },
                )
              : client.PullRequestsService.syncPull({ ...providerRouteParams(ref), number: number }, { signal }),
        ).pipe(Effect.asVoid),
      });
      const gen = yield* Effect.sync(() => {
        mutationSettled = true;
        if (!isDetailShowingRef(ref)) return undefined;
        syncing = null;
        return ++syncGeneration;
      });
      yield* invokeMutationCallback(callbacks.onSuccess);
      yield* invokeMutationCallback(callbacks.onSettled);
      if (gen === undefined) return;
      // An overlapping same-generation SSE refresh may supersede this pre-sync
      // read; do not abort before syncDetailEffect runs.
      yield* refreshDetailOnlyEffect(owner, name, number, ref, gen, true);
      if (gen === syncGeneration) {
        yield* syncDetailEffect(owner, name, number, ref);
      }
    }).pipe(
      Effect.ensuring(
        Effect.gen(function* () {
          if (!mutationSettled) yield* invokeMutationCallback(callbacks.onSettled);
        }),
      ),
    );

    runtime.runCommand(program, {
      operation: "post pull request comment",
      safeContext: { owner, name, number },
      onFailure: (failure) => {
        if (mutationSettled) {
          showFlash("Comment was posted, but the latest discussion could not be refreshed.", { tone: "danger" });
          return;
        }
        const message = providerMutationFailureMessage(failure, "failed to post comment");
        showFlash(message, { tone: "danger" });
        invokeMutationFailure(callbacks.onFailure, message);
      },
    });
  }

  function editComment(
    owner: string,
    name: string,
    number: number,
    commentID: number,
    body: string,
    callbacks: MutationCallbacks = {},
  ): void {
    let mutationSettled = false;
    const program = Effect.gen(function* () {
      const ref = yield* Effect.try({
        try: () => currentDetailRef(owner, name, number),
        catch: (cause) => TransientTransportError.make({ operation: "edit pull request comment", cause }),
      });
      const previousEvents = detail?.events ?? [];
      const previousIndex = previousEvents.findIndex(
        (event) => event.EventType === "issue_comment" && event.PlatformID === commentID,
      );
      const previousEvent = previousEvents[previousIndex];
      if (previousIndex === -1 || previousEvent === undefined) {
        return yield* Effect.fail(
          TransientTransportError.make({
            operation: "edit pull request comment",
            cause: new Error("comment is no longer present in the selected pull request"),
          }),
        );
      }
      const key = pullMutationKey(ref, `comment\u0000${commentID}`);
      const baseline: PullCommentMutationState = { event: previousEvent, index: previousIndex, present: true };
      const optimistic: PullCommentMutationState = { ...baseline, event: { ...previousEvent, Body: body } };
      const mutations = yield* ProviderMutations;
      const commit = executeGeneratedApiRequest("PATCH pull request comment", (client, signal) =>
        providerUsesHostRoute(ref)
          ? client.PullRequestsService.editPrCommentOnHost(
              { ...providerHostRouteParams(ref), number: number, commentId: commentID },
              { body },
              { signal },
            )
          : client.PullRequestsService.editPrComment(
              { ...providerRouteParams(ref), number: number, commentId: commentID },
              { body },
              { signal },
            ),
      ).pipe(Effect.as(optimistic));
      const refreshOnStale = executeGeneratedApiRequest(
        "sync pull request after stale comment edit",
        (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.PullRequestsService.syncPullOnHost({ ...providerHostRouteParams(ref), number: number }, { signal })
            : client.PullRequestsService.syncPull({ ...providerRouteParams(ref), number: number }, { signal }),
      ).pipe(Effect.map((response) => pullCommentState(response.events ?? [], commentID, baseline)));
      const apply = (state: PullCommentMutationState) => applyPullCommentState(ref, commentID, state);
      yield* Effect.sync(() => trackPullCommentMutation(commentID, baseline));
      yield* submitDetailMutation(mutations, ref, {
        key,
        baseline,
        optimistic,
        apply,
        commit,
        refreshOnStale,
      }).pipe(Effect.ensuring(Effect.sync(() => releasePullCommentMutation(commentID))));
      const shouldReconcile = yield* Effect.sync(() => {
        mutationSettled = true;
        return isDetailShowingRef(ref);
      });
      yield* invokeMutationCallback(callbacks.onSuccess);
      yield* invokeMutationCallback(callbacks.onSettled);
      if (shouldReconcile) yield* refreshDetailOnlyEffect(owner, name, number, ref);
    }).pipe(
      Effect.ensuring(
        Effect.gen(function* () {
          if (!mutationSettled) yield* invokeMutationCallback(callbacks.onSettled);
        }),
      ),
    );

    runtime.runCommand(program, {
      operation: "edit pull request comment",
      safeContext: { owner, name, number, commentID },
      onFailure: (failure) => {
        if (mutationSettled) {
          showFlash("Comment was edited, but the latest discussion could not be refreshed.", { tone: "danger" });
          return;
        }
        const message = providerMutationFailureMessage(failure, "failed to edit comment");
        showFlash(message, { tone: "danger" });
        invokeMutationFailure(callbacks.onFailure, message);
      },
    });
  }

  function deleteComment(
    owner: string,
    name: string,
    number: number,
    commentID: number,
    callbacks: MutationCallbacks = {},
  ): void {
    let mutationSettled = false;
    let mutationRef: DetailRequestRef | undefined;
    const program = Effect.gen(function* () {
      const ref = yield* Effect.try({
        try: () => currentDetailRef(owner, name, number),
        catch: (cause) => TransientTransportError.make({ operation: "delete pull request comment", cause }),
      });
      mutationRef = ref;
      const previousEvents = detail?.events ?? [];
      const commentIndex = previousEvents.findIndex(
        (event) => event.EventType === "issue_comment" && event.PlatformID === commentID,
      );
      const previousEvent = previousEvents[commentIndex];
      if (commentIndex === -1 || previousEvent === undefined) {
        return yield* Effect.fail(
          TransientTransportError.make({
            operation: "delete pull request comment",
            cause: new Error("comment is no longer present in the selected pull request"),
          }),
        );
      }
      const key = pullMutationKey(ref, `comment\u0000${commentID}`);
      const baseline: PullCommentMutationState = { event: previousEvent, index: commentIndex, present: true };
      const optimistic: PullCommentMutationState = { ...baseline, present: false };
      const mutations = yield* ProviderMutations;
      const commit = executeGeneratedApiRequest("DELETE pull request comment", (client, signal) =>
        providerUsesHostRoute(ref)
          ? client.PullRequestsService.deletePrCommentOnHost(
              { ...providerHostRouteParams(ref), number: number, commentId: commentID },
              { headers: { "Content-Type": "application/json" }, signal },
            )
          : client.PullRequestsService.deletePrComment(
              { ...providerRouteParams(ref), number: number, commentId: commentID },
              { headers: { "Content-Type": "application/json" }, signal },
            ),
      ).pipe(Effect.as(optimistic));
      const refreshOnStale = executeGeneratedApiRequest(
        "sync pull request after stale comment deletion",
        (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.PullRequestsService.syncPullOnHost({ ...providerHostRouteParams(ref), number: number }, { signal })
            : client.PullRequestsService.syncPull({ ...providerRouteParams(ref), number: number }, { signal }),
      ).pipe(Effect.map((response) => pullCommentState(response.events ?? [], commentID, baseline)));
      const apply = (state: PullCommentMutationState) => applyPullCommentState(ref, commentID, state);
      yield* Effect.sync(() => {
        storeError = null;
        trackPullCommentMutation(commentID, baseline);
      });
      yield* submitDetailMutation(mutations, ref, {
        key,
        baseline,
        optimistic,
        apply,
        commit,
        refreshOnStale,
      }).pipe(Effect.ensuring(Effect.sync(() => releasePullCommentMutation(commentID))));
      yield* Effect.sync(() => hideDeletedComment(ref, commentID));
      const shouldReconcile = yield* Effect.sync(() => {
        mutationSettled = true;
        return isDetailShowingRef(ref);
      });
      yield* invokeMutationCallback(callbacks.onSuccess);
      yield* invokeMutationCallback(callbacks.onSettled);
      if (shouldReconcile) {
        const reconciled = yield* syncDetailEffect(owner, name, number, ref);
        if (!reconciled && isDetailShowingRef(ref)) {
          return yield* Effect.fail(
            TransientTransportError.make({
              operation: "refresh pull request after comment deletion",
              cause: new Error("pull request synchronization did not return detail"),
            }),
          );
        }
      }
    }).pipe(
      Effect.ensuring(
        Effect.gen(function* () {
          if (!mutationSettled) yield* invokeMutationCallback(callbacks.onSettled);
        }),
      ),
    );

    runtime.runCommand(program, {
      operation: "delete pull request comment",
      safeContext: { owner, name, number, commentID },
      onFailure: (failure) => {
        if (mutationSettled) {
          showFlash("Comment was deleted, but the latest discussion could not be refreshed.", { tone: "danger" });
          return;
        }
        const message = providerMutationFailureMessage(failure, "failed to delete comment");
        showFlash(message, { tone: "danger" });
        invokeMutationFailure(callbacks.onFailure, message);
      },
    });
  }

  function replyToDiscussion(
    owner: string,
    name: string,
    number: number,
    discussionID: string,
    body: string,
    callbacks: MutationCallbacks = {},
  ): void {
    let mutationSettled = false;
    const program = Effect.gen(function* () {
      const ref = yield* Effect.try({
        try: () => currentDetailRef(owner, name, number),
        catch: (cause) => TransientTransportError.make({ operation: "reply to pull request discussion", cause }),
      });
      const key = pullMutationKey(ref, `discussion\u0000${discussionID}\u0000replies`);
      const mutations = yield* ProviderMutations;
      const commit = executeGeneratedApiRequest("POST pull request discussion reply", (client, signal) =>
        providerUsesHostRoute(ref)
          ? client.PullRequestsService.replyToDiscussionOnHost(
              { ...providerHostRouteParams(ref), number: number, discussionId: discussionID },
              { body },
              { signal },
            )
          : client.PullRequestsService.replyToDiscussion(
              { ...providerRouteParams(ref), number: number, discussionId: discussionID },
              { body },
              { signal },
            ),
      ).pipe(Effect.asVoid);
      yield* submitDetailMutation(mutations, ref, {
        key,
        baseline: undefined,
        optimistic: undefined,
        apply: () => Effect.void,
        commit,
        refreshOnStale: executeGeneratedApiRequest("sync pull request after stale discussion reply", (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.PullRequestsService.syncPullOnHost({ ...providerHostRouteParams(ref), number: number }, { signal })
            : client.PullRequestsService.syncPull({ ...providerRouteParams(ref), number: number }, { signal }),
        ).pipe(Effect.asVoid),
      });
      const shouldReconcile = yield* Effect.sync(() => {
        mutationSettled = true;
        return isDetailShowingRef(ref);
      });
      yield* invokeMutationCallback(callbacks.onSuccess);
      yield* invokeMutationCallback(callbacks.onSettled);
      if (shouldReconcile) yield* refreshDetailOnlyEffect(owner, name, number, ref);
    }).pipe(
      Effect.ensuring(
        Effect.gen(function* () {
          if (!mutationSettled) yield* invokeMutationCallback(callbacks.onSettled);
        }),
      ),
    );

    runtime.runCommand(program, {
      operation: "reply to pull request discussion",
      safeContext: { owner, name, number, discussionID },
      onFailure: (failure) => {
        if (mutationSettled) {
          showFlash("Reply was posted, but the latest discussion could not be refreshed.", { tone: "danger" });
          return;
        }
        const message = providerMutationFailureMessage(failure, "failed to reply to thread");
        showFlash(message, { tone: "danger" });
        invokeMutationFailure(callbacks.onFailure, message);
      },
    });
  }

  // Reaction counts are not synced, so an acknowledged reaction changes no
  // local state: the flash is its only confirmation.
  function reactToComment(
    owner: string,
    name: string,
    number: number,
    commentID: number,
    content: CommentReactionContent,
    callbacks: MutationCallbacks = {},
  ): void {
    const action = Effect.gen(function* () {
      const ref = yield* Effect.try({
        try: () => currentDetailRef(owner, name, number),
        catch: (cause) => TransientTransportError.make({ operation: "react to pull request comment", cause }),
      });
      const mutations = yield* ProviderMutations;
      const commit = executeGeneratedApiRequest("POST pull request comment reaction", (client, signal) =>
        providerUsesHostRoute(ref)
          ? client.PullRequestsService.reactPrCommentOnHost(
              { ...providerHostRouteParams(ref), number: number, commentId: commentID },
              { content },
              { signal },
            )
          : client.PullRequestsService.reactPrComment(
              { ...providerRouteParams(ref), number: number, commentId: commentID },
              { content },
              { signal },
            ),
      ).pipe(Effect.asVoid);
      yield* submitDetailMutation(mutations, ref, {
        key: pullMutationKey(ref, `comment\u0000${commentID}\u0000reaction`),
        baseline: undefined,
        optimistic: undefined,
        apply: () => Effect.void,
        commit,
        refreshOnStale: Effect.void,
      });
    });
    runCommentReaction(runtime, action, "react to pull request comment", { owner, name, number, commentID }, callbacks);
  }

  function applyReviewSuggestions(
    routeRef: ProviderRouteRef,
    number: number,
    input: ApplySuggestionRequest,
    callbacks: ApplySuggestionCallbacks = {},
  ): void {
    const ref = detailRequestRef(routeRef.owner, routeRef.name, number, routeRef);
    const requestSelectionGeneration = selectionGeneration;
    const expectedHeadSHA = isDetailShowingRef(ref) ? (detail?.platform_head_sha ?? "") : "";
    if (!isDetailShowingRef(ref)) {
      try {
        callbacks.onResult?.(false);
      } catch {
        // Presentation callbacks do not own command acceptance.
      }
      try {
        callbacks.onSettled?.();
      } catch {
        // Presentation callbacks do not own command acceptance.
      }
      return;
    }
    const program = Effect.gen(function* () {
      if (requestSelectionGeneration !== selectionGeneration || !isDetailShowingRef(ref)) return false;
      const request = executeGeneratedApiRequest("POST apply pull request review suggestions", (client, signal) =>
        providerUsesHostRoute(ref)
          ? client.PullRequestsService.applyPrReviewSuggestionsOnHost(
              { ...providerHostRouteParams(ref), number: number },
              {
                expected_head_sha: expectedHeadSHA,
                ...(input.message ? { message: input.message } : {}),
                suggestions: input.suggestions.map((suggestion) => ({
                  thread_id: suggestion.threadID,
                  replacement: suggestion.replacement,
                })),
              },
              { signal },
            )
          : client.PullRequestsService.applyPrReviewSuggestions(
              { ...providerRouteParams(ref), number: number },
              {
                expected_head_sha: expectedHeadSHA,
                ...(input.message ? { message: input.message } : {}),
                suggestions: input.suggestions.map((suggestion) => ({
                  thread_id: suggestion.threadID,
                  replacement: suggestion.replacement,
                })),
              },
              { signal },
            ),
      );
      const requestResult = yield* Effect.result(
        request.pipe(Effect.ensuring(Effect.sync(() => recentDetails.delete(savedDetailKey(ref))))),
      );
      if (requestSelectionGeneration !== selectionGeneration || !isDetailShowingRef(ref)) {
        if (
          Result.isFailure(requestResult) &&
          requestResult.failure._tag === "ApiProblemError" &&
          applySuggestionRefreshReason(requestResult.failure.problem)
        ) {
          return false;
        }
        if (Result.isFailure(requestResult)) {
          return yield* Effect.fail(requestResult.failure);
        }
        showFlash("Suggestion was applied after navigation. Refresh before applying it again.", {
          tone: "warning",
        });
        return true;
      }
      if (Result.isFailure(requestResult)) {
        if (requestResult.failure._tag !== "ApiProblemError") {
          return yield* Effect.fail(requestResult.failure);
        }
        const problem = requestResult.failure.problem;
        const message = apiErrorMessage(problem, "failed to apply suggestion");
        const refreshReason = applySuggestionRefreshReason(problem);
        if (refreshReason) {
          const conflict: ApplySuggestionConflict = {
            reason: refreshReason,
            context: problemConflictContext(problem),
            expectedHeadSha: expectedHeadSHA,
            ref,
            number,
          };
          if (callbacks.onConflict !== undefined) {
            yield* invokeApplySuggestionConflict(callbacks.onConflict, conflict);
          } else if (isDetailShowingRef(ref)) {
            syncGeneration += 1;
            const syncResult = yield* Effect.result(syncDetailEffect(ref.owner, ref.name, number, ref));
            const refreshed = Result.isSuccess(syncResult) && syncResult.success;
            if (!refreshed && isDetailShowingRef(ref)) {
              failClosedAfterApplySuggestionConflict(refreshReason);
            }
          }
          storeError = message;
          if (isProviderRefusal(requestResult.failure)) showFlash(message, { tone: "danger" });
          return false;
        }
        return yield* Effect.fail(requestResult.failure);
      }
      syncGeneration += 1;
      yield* Effect.result(syncDetailEffect(ref.owner, ref.name, number, ref));
      return true;
    }).pipe(
      Effect.catch((failure) =>
        Effect.sync(() => {
          showFlash(detailReadErrorMessage(failure, ref.owner, ref.name), { tone: "danger" });
          return false;
        }),
      ),
      Effect.tap((applied) => invokeDetailSyncSuccess(callbacks.onResult, applied)),
      Effect.ensuring(invokeMutationCallback(callbacks.onSettled)),
    );
    runtime.runCommand(program, {
      operation: "apply pull request review suggestions",
      safeContext: {
        provider: ref.provider,
        platformHost: concretePlatformHost(ref),
        owner: ref.owner,
        name: ref.name,
        number,
      },
      onFailure: () => {},
    });
  }

  return {
    getDetail,
    isDetailFromCache,
    getDetailEnvelopeTick,
    isDetailLoading,
    isDetailSyncing,
    getDetailError,
    isDetailNotTracked,
    getDetailLoaded,
    getDiscussionLoaded,
    clearDetail,
    beginDetailVisit,
    endDetailVisit: () => {
      detailVisitKey = null;
    },
    previewPull,
    loadDetail,
    refreshDetailOnly,
    refreshDetailOnlyEffect,
    refreshActiveDetailEffect,
    syncDetailEffect,
    syncDetailNow,
    refreshPendingCI,
    setPullState,
    setPullLabels,
    setPullAssignees,
    setPullReviewers,
    approvePull,
    requestPullChanges,
    markPullReady,
    updatePullBranch,
    pullBranchUpdate,
    approvePullWorkflows,
    mergePull,
    cancelDeferredMerge,
    dequeuePull,
    isPullMerging,
    updatePRContent,
    setLocalPRBody,
    savePRBodyInBackground,
    hasUnsavedLocalBody,
    startDetailPolling,
    stopDetailPolling,
    toggleDetailPRStar,
    optimisticDetailStarUpdate,
    submitComment,
    editComment,
    deleteComment,
    replyToDiscussion,
    reactToComment,
    applyReviewSuggestions,
  };
}

export type DetailStore = ReturnType<typeof createDetailStore>;
