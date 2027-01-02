<script module lang="ts">
  const pullDetailScrollPositions: Record<string, number> = Object.create(null) as Record<string, number>;
</script>

<script lang="ts">
  import AddRepositoryAction from "./AddRepositoryAction.svelte";
  import {
    prDraftKey,
    readPRDraft,
    writePRDraft,
    takePRDraft,
    closePRDraft,
    isPRDraftClosed,
    isSendingPRDraft,
    sendPRDraft,
    readPRDraftBase,
  } from "../../stores/pr-drafts.svelte.js";
  import RepoPrivateIcon from "../shared/RepoPrivateIcon.svelte";
  import { getCommentNavigation, type RoutableItemRef } from "../../stores/router.svelte.js";
  import { openAfterAdd } from "./open-after-add.js";
  import { Effect } from "effect";
  import { pollWhileVisible } from "../../effect/poll-while-visible.js";
  import { onDestroy, tick, untrack } from "svelte";
  import type { Attachment } from "svelte/attachments";
  import type { ApiProblemError, TransientTransportError } from "../../api/effect-errors.js";
  import { executeGeneratedApiRequest } from "../../api/generated-api.js";
  import { apiErrorMessage } from "../../api/runtime.js";
  import { RepositoryReads } from "../../api/repository-reads.js";
  import type { RepoResponse } from "../../api/generated/models/repoResponse.js";
  import { retryIdempotentRead } from "../../api/retry-policy.js";
  import type { AppExecution } from "../../app/runtime.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { reportWorkspaceOpenError } from "../../app/telemetry.js";
  import { nextAnimationFrame } from "../../browser/animation-frame.js";
  import { transientClipboardFeedback } from "../../browser/clipboard-feedback.js";
  import type {
    Label,
    ProviderCapabilities,
    PullDetail,
    PullRequest,
    QuickAction,
    RepoOperations,
  } from "../../api/types.js";
  import type { DetailSyncMode } from "../../stores/detail.svelte.js";
  import type { BodyBase, MutationCallbacks } from "../../stores/ordered-mutations.js";
  import type { CommentReactionContent } from "./comment-reactions.js";
  import { isProblem, problemConflictContext, problemConflictReason, type ConflictReason } from "../../api/problems.js";
  import { showFlash } from "../../stores/flash.svelte.js";
  import { runReturnedWorkspaceQuickAction, runWorkspaceQuickAction } from "../../stores/workspace-quick-actions.js";
  import { detailSessionLaunchLeaf } from "../../stores/paneLayout.svelte.js";
  import type { WorkspaceRuntimeLaunchLeaf } from "../terminal/workspace-runtime-workflow.js";
  import { getStores, getNavigate } from "../../context.js";
  import MarkdownHtml from "../shared/MarkdownHtml.svelte";
  import { providerItemKey } from "../../stores/provider-key.js";
  import ErrorShown from "../shared/ErrorShown.svelte";
  import WorkflowDispatchDialog from "../actions/WorkflowDispatchDialog.svelte";
  import type { WorkflowDispatchRequest } from "../actions/WorkflowDispatchForm.svelte";
  import { workflowDispatchPresentation } from "../actions/workflow-dispatch-presentation.js";
  import { buildPullRequestFilesRoute } from "../../routes.js";
  import { moveTaskListItem, toggleTaskListItem } from "../../utils/task-list.js";
  import type { ApplySuggestionRequest } from "../../utils/markdown-suggestions.js";
  import {
    displayedCapabilities,
    firstUnavailableGate,
    operationGate,
    showsCredentialNotice,
  } from "./operation-gates.js";
  import CredentialNotice from "../accounts/CredentialNotice.svelte";
  import { bucketForCheck, parseCIChecks } from "../../utils/ci-buckets.js";
  import { autoMergeCancelTitle, autoMergeDetailNotice } from "../../utils/auto-merge.js";
  import { authorName } from "../../utils/author-name.js";
  import {
    ciChecksHavePending,
    behindBlocksMerge,
    ciStatusHasFailed,
    mergeActionState,
    mergeCI,
    mergeQueueDialogAsksNothing,
    nativeStackBelowCI,
    mergeRules,
    defaultMergeCommit,
    providerBlocksMerge,
    reviewBlocksMerge,
    reviewIsRequired,
    shouldDeferMergeForCI,
    type MergeActionState,
    type MergeDialogContent,
    type MergeWarningEntry,
  } from "./merge-policy.js";
  import {
    AdaptiveActionGrid,
    FitStages,
    copyToClipboard,
    dismissable,
    escapeLayer,
    formatRelativeTime,
    isComposingKey,
  } from "@kenn-io/kit-ui";
  import EventTimeline from "./EventTimeline.svelte";
  import CollapsibleDescription from "./CollapsibleDescription.svelte";
  import ExternalContextCards from "./ExternalContextCards.svelte";
  import DetailActivityViewMenu from "./DetailActivityViewMenu.svelte";
  import DetailRefreshButton from "./DetailRefreshButton.svelte";
  import CommentBox from "./CommentBox.svelte";
  import ApproveButton from "./ApproveButton.svelte";
  import ApproveWorkflowsButton from "./ApproveWorkflowsButton.svelte";
  import MergeModal from "./MergeModal.svelte";
  import ConfirmDialog from "../shared/ConfirmDialog.svelte";
  import PhoneModal, { mountInAppLayout, pressedInPhoneModal } from "../shared/PhoneModal.svelte";
  import { inPhoneShell } from "../mobile/mobile-nav-menu.js";
  import { registerScopedActions } from "../../stores/keyboard/registry.svelte.js";
  import { nativeStackMergeScope } from "./stack-merge.js";
  import ReadyForReviewButton from "./ReadyForReviewButton.svelte";
  import ReviewDecisionChip from "./ReviewDecisionChip.svelte";
  import MergeQueueChip from "./MergeQueueChip.svelte";
  import { mergeQueueEntryDescription, mergeQueueRemovalReason } from "./merge-queue.js";
  import { countCommitsNotInPR } from "./workspace-commits.js";
  import { runOpenMerge, type PRDetailActionInput } from "./keyboard-actions.js";
  import AlertTriangleIcon from "@lucide/svelte/icons/alert-triangle";
  import CheckIcon from "@lucide/svelte/icons/check";
  import ChevronDownIcon from "@lucide/svelte/icons/chevron-down";
  import ClockIcon from "@lucide/svelte/icons/clock";
  import ExternalLinkIcon from "@lucide/svelte/icons/external-link";
  import FilePenIcon from "@lucide/svelte/icons/file-pen";
  import GitMergeIcon from "@lucide/svelte/icons/git-merge";
  import ListOrderedIcon from "@lucide/svelte/icons/list-ordered";
  import MonitorUpIcon from "@lucide/svelte/icons/monitor-up";
  import PackagePlusIcon from "@lucide/svelte/icons/package-plus";
  import RefreshCwIcon from "@lucide/svelte/icons/refresh-cw";
  import SendHorizontalIcon from "@lucide/svelte/icons/send-horizontal";
  import TagsIcon from "@lucide/svelte/icons/tags";
  import UserCheckIcon from "@lucide/svelte/icons/user-check";
  import UsersIcon from "@lucide/svelte/icons/users";
  import WorkflowIcon from "@lucide/svelte/icons/workflow";
  import XIcon from "@lucide/svelte/icons/x";
  import { Button, Chip, Tabs } from "@kenn-io/kit-ui";
  import { Spinner } from "@kenn-io/kit-ui";
  import LabelRow from "../shared/LabelRow.svelte";
  import WorkspaceCreateSplitButton from "../workspace/WorkspaceCreateSplitButton.svelte";
  import { createDefaultWorkspaceTarget, type WorkspaceHostChoice } from "../../stores/workspace-target.svelte.js";
  import { createItemWorkspace, type ItemWorkspaceRequest } from "../../api/item-workspace.js";
  import { runLinkedRemoteItemQuickAction } from "../../stores/bulk-quick-action.js";
  import { createFleetItemWorkspace, type FleetItemWorkspaceItem } from "../../stores/fleet-item-workspace.svelte.js";
  import WorkspaceHostAlternatives from "../workspace/WorkspaceHostAlternatives.svelte";
  import { ScrollBox } from "@kenn-io/kit-ui";
  import LabelPicker from "./LabelPicker.svelte";
  import PickerModal from "./PickerModal.svelte";
  import UserListEditor from "./UserListEditor.svelte";
  import { loadLabelCatalogWithRefresh } from "./labelCatalogRefresh.js";
  import {
    labelPickerCommandMatches,
    OPEN_LABEL_PICKER_EVENT,
    type OpenLabelPickerDetail,
  } from "./labelPickerCommand.js";
  import { nextCatalogLabels } from "./labelSelection.js";
  import { floatingPopoverStyle } from "@kenn-io/kit-ui";
  import DiffFilesLayout from "../diff/DiffFilesLayout.svelte";
  import { reviewThreadsFromEvents } from "../diff/review-thread-context.js";
  import { reviewThreadTargetLine, reviewThreadTargetSide, type ReviewThread } from "../diff/review-thread-context.js";
  import CIStatus from "./CIStatus.svelte";
  import PRReviewTimeline from "../roborev/PRReviewTimeline.svelte";
  import PRReviewTimelineDrawer from "../roborev/PRReviewTimelineDrawer.svelte";
  import { hasProviderReviews } from "../roborev/pr-review-timeline.js";
  import { createPRRoborevTimeline } from "../../stores/roborev/pr-timeline.svelte.js";
  import StackStatus from "./StackStatus.svelte";
  import MergeWarningsChip from "./MergeWarningsChip.svelte";
  import { providerDisplayLabel } from "../../api/provider-labels.js";
  import DiffSummaryChip from "./DiffSummaryChip.svelte";
  import PRSizeSparkline from "../shared/PRSizeSparkline.svelte";
  import CopyItemNumber from "./CopyItemNumber.svelte";
  import { DiffSummaryFilesResult } from "./diff-summary.js";
  import {
    canonicalProvider,
    providerItemPath,
    providerRepoPath,
    providerRouteParams,
    resolvedPlatformHost,
    type ProviderRouteRef,
    providerHostRouteParams,
    providerUsesHostRoute,
  } from "../../api/provider-routes.js";
  import { supportsLocked } from "../../api/provider-capabilities.js";
  import { buildDiffSummaryKey } from "./diff-summary-key.js";
  import {
    activePRTimelineFilterCount,
    filterPREvents,
    loadPRTimelineFilter,
    savePRTimelineFilter,
    type PRTimelineFilterState,
  } from "./prTimelineFilter.js";
  import type { PullRequestRouteRef } from "../../routes.js";
  import {
    identityEquals,
    hostKeyLabel,
    workspaceRoute,
    type InlineWorkspaceController,
    type WorkspaceItemIdentity,
    type WorkspaceRefLite,
  } from "../../workspace-inline.js";
  import {
    beginWorkspaceCreate,
    endWorkspaceCreate,
    isWorkspaceCreatePending,
    promoteWorkspaceCreateLaunch,
    reconcileWorkspaceCreated,
    recordWorkspaceCreated,
    resolveControllerlessWorkspaceRef,
  } from "../../stores/workspace-create-pending.svelte.js";
  import type { WorkflowDefinition, WorkflowRepositoryRef } from "../../stores/workflow-actions.svelte.js";
  import {
    repositoryKeyAllows,
    repositoryKeyFromWire,
    repositoryKeyString,
    repositoryKeyToWire,
    sameRepositoryKey,
    type RepositoryKey,
  } from "../../api/repository-key.js";

  const CLEAR_LABELS_PENDING = "__clear-label-selection__";

  const {
    detail: detailStore,
    activity,
    diff: diffStore,
    detailActivityView,
    settings,
    sync,
    workflowActions,
    events,
  } = getStores();
  const runtime = getAppRuntime();
  const roborevTimeline = createPRRoborevTimeline({
    runtime,
    baseStores: getStores(),
    owner: "pull-detail-reviews",
    onError: (message) => showFlash(message, { tone: "danger" }),
  });
  const navigate = getNavigate();
  let manualRefreshPending = $state(false);
  let manualRefreshGeneration = 0;

  function isCurrentManualRefresh(requestGeneration: number, requestIdentity: WorkspaceItemIdentity): boolean {
    return (
      !componentDestroyed &&
      requestGeneration === manualRefreshGeneration &&
      identityEquals(requestIdentity, $state.snapshot(itemIdentity))
    );
  }

  function refreshDetail(): void {
    if (
      manualRefreshPending ||
      detailStore.isDetailLoading() ||
      detailStore.isDetailSyncing() ||
      sync?.getProviderAvailable() === false ||
      detailMismatch
    )
      return;
    const requestIdentity = $state.snapshot(itemIdentity);
    const requestGeneration = ++manualRefreshGeneration;
    manualRefreshPending = true;
    detailStore.syncDetailNow(
      owner,
      name,
      number,
      { provider, platformHost, repositoryKey, repoPath },
      {
        onFailure: (message) => {
          if (isCurrentManualRefresh(requestGeneration, requestIdentity)) {
            showFlash(message, { tone: "danger" });
          }
        },
        onSettled: () => {
          if (isCurrentManualRefresh(requestGeneration, requestIdentity)) {
            manualRefreshPending = false;
          }
        },
      },
    );
  }

  const defaultProviderCapabilities: ProviderCapabilities = {
    read_repositories: true,
    read_merge_requests: true,
    read_issues: true,
    read_issue_pr_references: false,
    read_comments: true,
    read_releases: true,
    read_ci: true,
    read_workflows: false,
    read_workflow_runs: false,
    workflow_dispatch: false,
    read_labels: false,
    read_markdown_images: false,
    read_markdown_media: false,
    read_authenticated_user: false,
    comment_reaction: false,
    comment_mutation: true,
    state_mutation: true,
    merge_mutation: true,
    merge_queue_mutation: false,
    merge_credential_rules: false,
    review_mutation: true,
    workflow_approval: true,
    update_branch: false,
    ready_for_review: true,
    draft_mutation: true,
    issue_mutation: true,
    label_mutation: false,
    assignee_mutation: false,
    reviewer_mutation: false,
    thread_reply: false,
    thread_resolve: false,
    review_draft_mutation: false,
    review_thread_resolution: false,
    review_suggestion_application: false,
    read_review_threads: false,
    native_multiline_ranges: false,
    mutation_head_binding: false,
    supported_review_actions: [],
  };

  function currentCapabilities(): ProviderCapabilities {
    return displayedCapabilities(detailStore.getDetail()?.repo, defaultProviderCapabilities);
  }

  interface Props {
    visible?: boolean;
    owner: string;
    name: string;
    number: number;
    provider: string;
    platformHost?: string | undefined;
    repositoryKey?: RepositoryKey | undefined;
    repoPath: string;
    hideTabs?: boolean;
    hideWorkspaceAction?: boolean;
    /** Registers the merge key and command. Only the page's main detail may own them. */
    mergeShortcut?: boolean;
    /**
     * Phone-like PR routes render the primary actions as one kit
     * AdaptiveActionGrid instead of the desktop fit stages and actions menu.
     */
    phonePresentation?: boolean;
    hideStaleWhileLoading?: boolean;
    autoSync?: DetailSyncMode;
    workflowApprovalSync?: boolean;
    onStackMemberNavigate?: (ref: PullRequestRouteRef) => boolean | void;
    onDetailTabChange?: ((tab: "conversation" | "files") => void) | undefined;
    onOpenWorkspace?: ((workspaceId: string, hostKey?: string) => void) | undefined;
    onViewWorkspaces?: (() => void) | undefined;
    inlineWorkspace?: InlineWorkspaceController | null;
  }

  const {
    visible = true,
    owner,
    name,
    number,
    provider,
    platformHost,
    repositoryKey,
    repoPath,
    hideTabs = false,
    hideWorkspaceAction: hideWorkspace = false,
    mergeShortcut = false,
    phonePresentation = false,
    hideStaleWhileLoading = false,
    autoSync = "background",
    workflowApprovalSync = true,
    onStackMemberNavigate,
    onDetailTabChange,
    onOpenWorkspace,
    onViewWorkspaces,
    inlineWorkspace = null,
  }: Props = $props();

  const routeRef = $derived({
    provider,
    platformHost,
    repositoryKey,
    owner,
    name,
    repoPath,
  });
  const labelPickerCommandRef = $derived({
    itemType: "pull" as const,
    provider,
    platformHost,
    owner,
    name,
    repoPath,
    number,
  });
  const itemIdentity = $derived<WorkspaceItemIdentity>({
    provider,
    platformHost,
    owner,
    name,
    repoPath,
    number,
    itemType: "pull",
  });
  const descriptionItemKey = $derived(
    `${canonicalProvider(provider)}:${resolvedPlatformHost(provider, platformHost)}:${owner}/${name}:pull:${number}`,
  );

  let activeTab = $state<"conversation" | "files">("conversation");
  const detailTabs = [
    { id: "conversation", label: "Conversation" },
    { id: "files", label: "Files changed" },
  ];
  let expandedPanel = $state<"ci" | "stack" | "merge" | "queue" | "roborev" | null>(null);
  let pullDetailScroller: HTMLDivElement | undefined = $state();
  let pullDetailScrollRestoreExecution: AppExecution<void, never> | undefined;
  let keepExpandedPanelOnRouteChange: "stack" | "queue" | null = null;
  let timelineFilter = $state<PRTimelineFilterState>(loadPRTimelineFilter());
  const timelineEvents = $derived(detailStore.getDetail()?.events ?? []);
  const filteredTimelineEvents = $derived.by(() =>
    filterPREvents(timelineEvents, timelineFilter, provider, resolvedPlatformHost(provider, platformHost)),
  );
  const hasActiveTimelineFilters = $derived(activePRTimelineFilterCount(timelineFilter) > 0);
  const timelineFilterScope = $derived(JSON.stringify(timelineFilter));

  function requiredChecksNotPassed(checksJSON: string): string[] {
    return parseCIChecks(checksJSON)
      .checks.filter(
        (check) => check.required === true && (bucketForCheck(check) === "failed" || check.origin === "required_rule"),
      )
      .map((check) => check.name);
  }

  function mergeWarningEntries(
    pr: Pick<PullRequest, "State" | "MergeableState" | "CIChecksJSON">,
    merge: MergeActionState | undefined,
    warnings: readonly string[] | null | undefined,
    stale: boolean,
  ): MergeWarningEntry[] {
    const entries: MergeWarningEntry[] = [];
    if (!stale && pr.State === "open") {
      if (pr.MergeableState === "dirty") {
        entries.push({
          kind: "conflict",
          text: "This branch has conflicts that must be resolved before merging.",
        });
      }
      // Warn only when the merge credential is blocked now. Pending required
      // checks also report blocked, and a queue target merges through the queue.
      if (merge !== undefined && !merge.mergeAfterCI && merge.immediate !== "allowed") {
        entries.push({
          kind: "blocked",
          text:
            merge.immediate === "needs_bypass"
              ? "Branch protection or repository rules block this merge. You can bypass them."
              : "Branch protection or repository rules block this merge.",
        });
      }
      // A branch that must catch up before merging gets its own notice.
      if (pr.MergeableState === "behind" && !behindBlocksMerge(pr, mergeQueueTarget !== undefined)) {
        entries.push({
          kind: "behind",
          text: "This branch is behind the base branch.",
        });
      }
      const notPassed = requiredChecksNotPassed(pr.CIChecksJSON);
      if (notPassed.length > 0) {
        entries.push({
          kind: "required-checks",
          text: `Required status checks have not passed: ${notPassed.join(", ")}.`,
        });
      }
    }
    for (const warning of warnings ?? []) {
      entries.push({ kind: "server", text: warning });
    }
    return entries;
  }
  function editTimelineComment(event: { PlatformID: number | null }, body: string, callbacks: MutationCallbacks): void {
    if (stalePR || event.PlatformID === null) {
      callbacks.onFailure?.(
        stalePR ? "Refresh pull request details before editing a comment" : "Comment identifier is unavailable",
      );
      callbacks.onSettled?.();
      return;
    }
    detailStore.editComment(owner, name, number, event.PlatformID, body, callbacks);
  }

  function deleteTimelineComment(event: { PlatformID: number | null }, callbacks: MutationCallbacks): void {
    if (stalePR || event.PlatformID === null) {
      callbacks.onFailure?.(
        stalePR ? "Refresh pull request details before deleting a comment" : "Comment identifier is unavailable",
      );
      callbacks.onSettled?.();
      return;
    }
    detailStore.deleteComment(owner, name, number, event.PlatformID, callbacks);
  }

  function reactToTimelineComment(
    event: { PlatformID: number | null },
    content: CommentReactionContent,
    callbacks: MutationCallbacks,
  ): void {
    if (event.PlatformID === null) {
      callbacks.onSettled?.();
      return;
    }
    detailStore.reactToComment(owner, name, number, event.PlatformID, content, callbacks);
  }

  function applyTimelineSuggestion(
    input: ApplySuggestionRequest,
    callbacks: {
      readonly onResult: (result: boolean | { ok: false; error: string }) => void;
      readonly onSettled: () => void;
    },
  ): void {
    if (stalePR || headActionsBlocked || applySuggestionGate.unavailable || currentPR()?.State !== "open") {
      callbacks.onResult(false);
      callbacks.onSettled();
      return;
    }
    const requestGeneration = mutationRouteGeneration;
    let durableConflict = false;
    detailStore.applyReviewSuggestions(mutationRef, number, input, {
      onConflict: (conflict) => {
        durableConflict = handleStateConflict(
          conflict.reason,
          conflict.context,
          conflict.expectedHeadSha,
          conflict.ref,
          conflict.number,
          requestGeneration,
        );
      },
      onResult: (ok) => {
        if (!ok && durableConflict) {
          callbacks.onResult({
            ok: false,
            error: detailStore.getDetailError() ?? "Pull request state changed.",
          });
          return;
        }
        callbacks.onResult(ok);
      },
      onSettled: callbacks.onSettled,
    });
  }

  function updateTimelineFilter(next: PRTimelineFilterState): void {
    timelineFilter = next;
    savePRTimelineFilter(next);
  }

  function pullDetailScrollKey(): string {
    return [provider, platformHost, repoPath, number, "conversation"].join("\0");
  }

  function rememberPullDetailScroll(): void {
    if (!pullDetailScroller) return;
    pullDetailScrollPositions[pullDetailScrollKey()] = pullDetailScroller.scrollTop;
  }

  function restorePullDetailScroll(): void {
    const restoreKey = pullDetailScrollKey();
    pullDetailScrollRestoreExecution?.interrupt();
    pullDetailScrollRestoreExecution = runtime.runCommand(
      Effect.promise(() => tick()).pipe(
        Effect.andThen(nextAnimationFrame),
        Effect.andThen(
          Effect.sync(() => {
            if (!pullDetailScroller) return;
            pullDetailScroller.scrollTop = pullDetailScrollPositions[restoreKey] ?? 0;
          }),
        ),
      ),
      {
        operation: "restore pull request detail scroll",
        safeContext: { owner, name, number },
        onFailure: () => {},
      },
    );
  }

  function handlePullDetailScroll(): void {
    rememberPullDetailScroll();
  }

  function jumpToReviewThread(thread: ReviewThread): void {
    diffStore.requestScrollToLine(thread.path, reviewThreadTargetLine(thread), reviewThreadTargetSide(thread));
    if (hideTabs) {
      if (onDetailTabChange) {
        onDetailTabChange("files");
        return;
      }
      navigate(buildPullRequestFilesRoute({ ...routeRef, number }));
      return;
    }
    activeTab = "files";
  }

  // Mutating actions (close/reopen, star, save title/body,
  // workspace creation, etc.) read the (owner, name, number) PROPS, but
  // the visible detail is whatever loadDetail last produced. During a
  // route change those drift apart for the brief window before the new
  // load completes. `stalePR` is true in that window, and every mutation
  // handler short-circuits on it so a click during the transition can't
  // operate on the freshly-routed PR while showing the previous one.
  const detailMismatch = $derived.by(() => {
    const d = detailStore.getDetail();
    if (d == null) return false;
    return (
      d.repo_owner !== owner ||
      d.repo_name !== name ||
      (d.merge_request?.Number ?? -1) !== number ||
      // Props may carry provider aliases (gh) or omit the default host
      // (Activity URLs) while the payload is canonical and concrete;
      // treating those as stale would disable every mutation action on a
      // detail that is in fact current.
      canonicalProvider(d.repo?.provider ?? "") !== canonicalProvider(provider) ||
      resolvedPlatformHost(provider, d.repo?.platform_host) !== resolvedPlatformHost(provider, platformHost) ||
      d.repo?.repo_path !== repoPath ||
      !repositoryKeyAllows(repositoryKey, repositoryKeyFromWire(d.repo))
    );
  });

  // A restored snapshot stays readable, but cannot authorize actions until revalidated.
  const stalePR = $derived(detailMismatch || detailStore.isDetailFromCache());
  // URLs may omit the repository ID; the matching detail supplies its verified identity.
  // Derive the key separately so refreshing the same PR keeps its mutation ref stable.
  const mutationRepositoryKey = $derived(
    repositoryKey ?? (detailMismatch ? undefined : repositoryKeyFromWire(detailStore.getDetail()?.repo)),
  );
  const mutationRef = $derived({ ...routeRef, repositoryKey: mutationRepositoryKey });

  // Same comparison shape as PRListView's detailMatchesSelected, but
  // against the inline workspace identity rather than a route ref: the
  // reconcile effect below must not fire the override reconciliation for
  // a detail payload that belongs to a different PR (e.g. one still
  // in-flight from a prior route).
  function detailMatchesIdentity(detail: PullDetail, identity: WorkspaceItemIdentity): boolean {
    return (
      detail.repo_owner === identity.owner &&
      detail.repo_name === identity.name &&
      detail.merge_request.Number === identity.number &&
      canonicalProvider(detail.repo?.provider ?? "") === canonicalProvider(identity.provider) &&
      resolvedPlatformHost(identity.provider, detail.repo?.platform_host) ===
        resolvedPlatformHost(identity.provider, identity.platformHost) &&
      detail.repo?.repo_path === identity.repoPath &&
      repositoryKeyAllows(repositoryKey, repositoryKeyFromWire(detail.repo))
    );
  }

  const shouldAutoRefreshCI = $derived.by(() => {
    const pr = currentPR();
    return Boolean(expandedPanel === "ci" && !stalePR && pr?.State === "open" && ciChecksHavePending(pr.CIChecksJSON));
  });

  $effect(() => {
    if (!shouldAutoRefreshCI) return;
    const execution = untrack(() =>
      runtime.runCommand(
        pollWhileVisible(
          Effect.sync(() => {
            detailStore.refreshPendingCI(owner, name, number, {
              provider,
              platformHost,
              repositoryKey,
              repoPath,
              workflowApprovalSync,
            });
          }),
          "15 seconds",
          { immediate: true },
        ),
        {
          operation: "refresh pending pull request checks",
          safeContext: { owner, name, number },
          onFailure: () => {},
        },
      ),
    );
    return execution.interrupt;
  });

  function retryDetailLoad(): void {
    detailStore.loadDetail(owner, name, number, {
      sync: autoSync,
      workflowApprovalSync,
      provider,
      platformHost,
      repositoryKey,
      repoPath,
    });
  }

  function openAddedItem(item: RoutableItemRef): void {
    openAfterAdd(item, repoPath, "pr", navigate, retryDetailLoad);
  }

  let lastDetailLoadIdentity: WorkspaceItemIdentity | null = null;
  let lastDetailLoadRepositoryKey: RepositoryKey | undefined;
  let lastDetailLoadAutoSync: DetailSyncMode | undefined;
  let lastDetailLoadWorkflowApprovalSync: boolean | undefined;

  $effect(() => {
    const requestOwner = owner;
    const requestName = name;
    const requestNumber = number;
    const requestProvider = provider;
    const requestPlatformHost = platformHost;
    const requestRepositoryKey = repositoryKey;
    const requestRepoPath = repoPath;
    const requestAutoSync = autoSync;
    const requestWorkflowApprovalSync = workflowApprovalSync;
    const requestIdentity = $state.snapshot(itemIdentity);
    const loadedRepositoryKey = untrack(() => {
      const loaded = detailStore.getDetail();
      return loaded &&
        loaded.repo_owner === requestOwner &&
        loaded.repo_name === requestName &&
        (loaded.merge_request?.Number ?? -1) === requestNumber
        ? repositoryKeyFromWire(loaded.repo)
        : undefined;
    });
    const hydratedSameRepository =
      lastDetailLoadRepositoryKey === undefined &&
      requestRepositoryKey !== undefined &&
      (loadedRepositoryKey === undefined || sameRepositoryKey(loadedRepositoryKey, requestRepositoryKey));
    const shouldLoad =
      lastDetailLoadIdentity === null ||
      !identityEquals(lastDetailLoadIdentity, requestIdentity) ||
      (!sameRepositoryKey(lastDetailLoadRepositoryKey, requestRepositoryKey) && !hydratedSameRepository) ||
      lastDetailLoadAutoSync !== requestAutoSync ||
      lastDetailLoadWorkflowApprovalSync !== requestWorkflowApprovalSync;
    if (shouldLoad) {
      lastDetailLoadIdentity = requestIdentity;
      lastDetailLoadRepositoryKey = requestRepositoryKey;
      lastDetailLoadAutoSync = requestAutoSync;
      lastDetailLoadWorkflowApprovalSync = requestWorkflowApprovalSync;
    } else if (hydratedSameRepository) {
      lastDetailLoadRepositoryKey = requestRepositoryKey;
    }
    untrack(() => {
      if (shouldLoad) {
        detailStore.loadDetail(requestOwner, requestName, requestNumber, {
          sync: requestAutoSync,
          workflowApprovalSync: requestWorkflowApprovalSync,
          provider: requestProvider,
          platformHost: requestPlatformHost,
          repositoryKey: requestRepositoryKey,
          repoPath: requestRepoPath,
        });
      }
      detailStore.startDetailPolling(requestOwner, requestName, requestNumber, {
        provider: requestProvider,
        platformHost: requestPlatformHost,
        repositoryKey: requestRepositoryKey,
        repoPath: requestRepoPath,
      });
    });
    return () => detailStore.stopDetailPolling();
  });

  $effect(() => {
    const handler = (event: Event) => onOpenLabelPickerCommand(event);
    window.addEventListener(OPEN_LABEL_PICKER_EVENT, handler);
    return () => window.removeEventListener(OPEN_LABEL_PICKER_EVENT, handler);
  });

  $effect(() => {
    void pullDetailScroller;
    void activeTab;
    void detailStore.getDetail()?.detail_fetched_at;
    pullDetailScrollRestoreExecution?.interrupt();
    if (
      activeTab !== "conversation" ||
      getCommentNavigation({ provider, platformHost, repoPath, number, itemType: "pull" })
    )
      return;
    restorePullDetailScroll();
  });

  onDestroy(() => {
    pullDetailScrollRestoreExecution?.interrupt();
    labelCatalogGeneration += 1;
    labelCatalogExecution?.interrupt();
    branchCopyExecution?.interrupt();
    bodyCopyExecution?.interrupt();
    flushBodySave();
    roborevTimeline.dispose();
    componentDestroyed = true;
  });

  let mutationRouteGeneration = $state(0);

  // Clear modal/edit state on route change so PR A's open modal
  // can't reappear for PR B once `stalePR` clears.
  //
  // Tracks the last identity this effect reset for: a route transition can
  // re-express the same item (gh vs github, omitted vs concrete default
  // host), and an alias-only change must not bump the generations — that
  // would discard an in-flight create's success and re-enable the button
  // for a duplicate request.
  let lastResetIdentity: WorkspaceItemIdentity | null = null;
  let lastResetRepositoryKey: RepositoryKey | undefined;
  $effect(() => {
    // Reset for another provider/host/item or a replacement repository at the same route.
    const current = $state.snapshot(itemIdentity);
    const currentRepositoryKey = mutationRef.repositoryKey;
    if (
      lastResetIdentity !== null &&
      identityEquals(lastResetIdentity, current) &&
      (currentRepositoryKey === undefined ||
        lastResetRepositoryKey === undefined ||
        sameRepositoryKey(lastResetRepositoryKey, currentRepositoryKey))
    ) {
      // Detail hydration and reload gaps do not replace a verified repository.
      lastResetRepositoryKey = currentRepositoryKey ?? lastResetRepositoryKey;
      return;
    }
    lastResetIdentity = current;
    lastResetRepositoryKey = currentRepositoryKey;
    manualRefreshGeneration += 1;
    manualRefreshPending = false;
    mutationRouteGeneration = untrack(() => mutationRouteGeneration) + 1;
    wsRequestGen += 1;
    // The generation bump above stops an in-flight create's finally from
    // resetting this; the new selection starts from a clean flag.
    wsCreating = false;
    const preservedPanel = untrack(() => {
      const keep =
        keepExpandedPanelOnRouteChange !== null && expandedPanel === keepExpandedPanelOnRouteChange
          ? keepExpandedPanelOnRouteChange
          : null;
      keepExpandedPanelOnRouteChange = null;
      return keep;
    });
    showMergeModal = false;
    confirmDequeue = false;
    workflowDialogWorkflowId = null;
    closeActionMenu();
    conflictRefreshRequestID += 1;
    conflictRefreshBusy = false;
    stateConflict = null;
    headConflictContext = null;
    conflictReviewedHead = null;
    conflictRefreshError = null;
    expandedPanel = preservedPanel;
    untrack(() => roborevTimeline.reset());
    editingTitle = false;
    editingBody = false;
    savingTitle = false;
    savingBody = false;
    confirmDiscard = null;
    stateSubmitting = null;
    titleDraft = "";
    bodyDraft = "";
    // Flush any pending checkbox/reorder save before clearing state.
    // pendingBodySave captures the previous PR's identity at schedule
    // time, so this fires against the correct target even though
    // owner/name/number have already changed.
    flushBodySave();
    clearDragState();
    closeLabelPicker();
    labelCatalog = [];
  });

  // Reopen each editor for its unsent edit when a PR is selected, its repository
  // key resolves after load, or its stored draft changes. A draft the user closed
  // waits for Edit.
  const titleDraftKey = $derived(prDraftKey(mutationRef, number, "title"));
  const bodyDraftKey = $derived(prDraftKey(mutationRef, number, "body"));
  const storedTitle = $derived(readTitleDraft(titleDraftKey));
  const storedBody = $derived(readPRDraft(bodyDraftKey));

  $effect(() => {
    const key = titleDraftKey;
    const stored = storedTitle;
    // Watch a pending send only while the editor is closed, so finishing one reopens it.
    if (stored === undefined || untrack(() => editingTitle) || isSendingPRDraft(key) || isPRDraftClosed(key)) return;
    titleDraft = stored;
    titleOrigin = untrack(() => currentPR()?.Title ?? "");
    editingTitle = true;
  });

  $effect(() => {
    const key = bodyDraftKey;
    const stored = storedBody;
    // Watch a pending send only while the editor is closed, so finishing one reopens it.
    if (stored === undefined || untrack(() => editingBody) || isSendingPRDraft(key) || isPRDraftClosed(key)) return;
    untrack(() => loadBodyDraft(stored, readPRDraftBase(key)));
    editingBody = true;
  });

  let copiedBranch = $state<string | null>(null);
  let branchCopyExecution: AppExecution<void, never> | undefined;
  let branchCopySeq = 0;

  function copyBranch(text: string): void {
    const seq = branchCopySeq;
    branchCopyExecution?.interrupt();
    branchCopyExecution = runtime.runCommand(
      transientClipboardFeedback({
        text,
        write: copyToClipboard,
        isActive: () => !componentDestroyed && seq === branchCopySeq,
        onCopied: () => {
          copiedBranch = text;
        },
        onExpired: () => {
          copiedBranch = null;
        },
      }),
      {
        operation: "copy pull request branch",
        safeContext: { owner, name, number },
        onFailure: () => {},
      },
    );
  }

  function onBranchCopyKeydown(event: KeyboardEvent, text: string): void {
    if (event.key !== "Enter" && event.key !== " ") return;
    event.preventDefault();
    copyBranch(text);
  }

  let stateSubmitting = $state<"open" | "closed" | "draft" | null>(null);

  // Title editing
  let editingTitle = $state(false);
  let titleDraft = $state("");
  // The pull request's title when the editor opened.
  let titleOrigin = "";
  // The editor whose text Cancel cannot keep, while the user decides.
  let confirmDiscard = $state<"title" | "body" | null>(null);
  let savingTitle = $state(false);
  const titleSending = $derived(isSendingPRDraft(prDraftKey(mutationRef, number, "title")));
  const bodySending = $derived(isSendingPRDraft(prDraftKey(mutationRef, number, "body")));

  // Joined title drafts hold a line break, which the one-line title box would drop.
  function readTitleDraft(key: string | undefined): string | undefined {
    return readPRDraft(key)?.replace(/\n/g, " ");
  }

  // base is the description the text was typed against, for description edits.
  function saveEdit(
    key: string | undefined,
    text: string,
    stored: string | undefined,
    base: string | null | undefined,
    save: () => Promise<void>,
  ) {
    const other = stored === text ? undefined : readPRDraft(key);
    const otherBase = readPRDraftBase(key);
    const otherClosed = isPRDraftClosed(key);
    writePRDraft(key, text, base);
    return sendPRDraft(key, () => {
      // Sending takes this tab's text. Put the other tab's edit back immediately.
      if (other !== undefined) {
        writePRDraft(key, other, otherBase);
        if (otherClosed) closePRDraft(key);
      }
      return save();
    });
  }

  function currentPR() {
    return detailStore.getDetail()?.merge_request;
  }

  function startEditTitle(): void {
    if (stalePR || contentGate.unavailable || titleSending) return;
    if (!currentCapabilities().state_mutation) return;
    const mr = currentPR();
    if (!mr) return;
    titleDraft = readTitleDraft(prDraftKey(mutationRef, number, "title")) ?? mr.Title;
    titleOrigin = mr.Title;
    editingTitle = true;
  }

  // Typed text is stored as it is typed, unless the repository's identity is
  // unknown or another tab has since stored its own.
  function cancelEditTitle(): void {
    const key = titleDraftKey;
    if (titleDraft !== titleOrigin && titleDraft !== storedTitle) {
      confirmDiscard = "title";
      return;
    }
    if (storedTitle === currentPR()?.Title) takePRDraft(key);
    else closePRDraft(key);
    closeTitleEditor();
  }

  function discardTitle(): void {
    // Different stored text is another tab's.
    if (storedTitle === titleDraft) takePRDraft(titleDraftKey);
    closeTitleEditor();
  }

  function closeTitleEditor(): void {
    editingTitle = false;
    titleDraft = "";
  }

  function discardUnkept(): void {
    if (confirmDiscard === "title") closeTitleEditor();
    else closeBodyEditor();
    confirmDiscard = null;
  }

  function handleStarClick(): void {
    if (stalePR) return;
    const mr = currentPR();
    if (!mr) return;
    detailStore.toggleDetailPRStar(routeRef, number, mr.Starred);
  }

  function saveTitle(): void {
    if (stalePR || contentGate.unavailable) return;
    if (!currentCapabilities().state_mutation) return;
    const mr = currentPR();
    const trimmed = titleDraft.trim();
    if (!trimmed) return;
    const key = prDraftKey(mutationRef, number, "title");
    if (trimmed === mr?.Title) {
      if (readTitleDraft(key) === titleDraft) takePRDraft(key);
      editingTitle = false;
      titleDraft = "";
      return;
    }
    const requestGeneration = mutationRouteGeneration;
    savingTitle = true;
    void saveEdit(
      key,
      titleDraft,
      readTitleDraft(key),
      undefined,
      () =>
        new Promise<void>((resolve, reject) => {
          detailStore.updatePRContent(
            routeRef,
            number,
            { title: trimmed },
            {
              onSuccess: () => {
                resolve();
                if (componentDestroyed || requestGeneration !== mutationRouteGeneration) return;
                editingTitle = false;
                titleDraft = "";
              },
              onFailure: () => reject(new Error("title save failed")),
              onSettled: () => {
                if (componentDestroyed || requestGeneration !== mutationRouteGeneration) return;
                savingTitle = false;
              },
            },
          );
        }),
    ).then(() => {
      // A failed save joins in what another tab typed, so show that in the open editor.
      if (prDraftKey(mutationRef, number, "title") === key) titleDraft = readTitleDraft(key) ?? titleDraft;
    });
  }

  function onTitleKeydown(e: KeyboardEvent): void {
    if (isComposingKey(e)) return;
    if (e.key === "Enter") {
      e.preventDefault();
      saveTitle();
    } else if (e.key === "Escape") {
      e.preventDefault();
      cancelEditTitle();
    }
  }

  // Body editing
  let editingBody = $state(false);
  let bodyDraft = $state("");
  let savingBody = $state(false);
  // The description the editor's text was typed against, stored with the draft.
  // Unknown for a draft stored without one; null for one joined from text typed
  // against different descriptions, which matches none.
  let bodyOrigin = $state<string | null | undefined>();
  // The description Save expects to replace: bodyOrigin until "Show latest".
  let bodyBase = $state<string | null | undefined>();
  // Whether bodyBase is printed above the text box, after "Show latest".
  let bodyLatestShown = $state(false);

  function startEditBody(): void {
    if (stalePR || contentGate.unavailable || bodySending) return;
    if (!currentCapabilities().state_mutation) return;
    const mr = currentPR();
    if (!mr) return;
    const key = prDraftKey(mutationRef, number, "body");
    const stored = readPRDraft(key);
    loadBodyDraft(stored ?? mr.Body, stored === undefined ? mr.Body : readPRDraftBase(key));
    editingBody = true;
  }

  function loadBodyDraft(text: string, base: string | null | undefined): void {
    bodyDraft = text;
    bodyOrigin = base;
    bodyBase = base;
    bodyLatestShown = false;
  }

  function cancelEditBody(): void {
    const key = bodyDraftKey;
    if (bodyDraft !== bodyOrigin && bodyDraft !== storedBody) {
      confirmDiscard = "body";
      return;
    }
    // "Show latest" also stores text nobody has changed.
    if (storedBody === currentPR()?.Body || storedBody === readPRDraftBase(key)) takePRDraft(key);
    else closePRDraft(key);
    closeBodyEditor();
  }

  function discardBody(): void {
    if (storedBody === bodyDraft) takePRDraft(bodyDraftKey);
    closeBodyEditor();
  }

  function closeBodyEditor(): void {
    editingBody = false;
    bodyDraft = "";
  }

  // The editor's notice explains a refused save, if its text box is on screen.
  function bodyNoticeShowing(key: string | undefined): boolean {
    return (
      currentPR()?.Body !== bodyBase &&
      [...document.querySelectorAll<HTMLElement>("[data-body-draft]")].some((el) => el.dataset.bodyDraft === key)
    );
  }

  // Stores the typed text with the description it was typed against.
  function keepBodyDraft(text: string): void {
    writePRDraft(prDraftKey(mutationRef, number, "body"), text, bodyOrigin);
  }

  // Lets Save replace the current description. Not stored, so a restored draft warns again.
  function showLatestBody(): void {
    // Keeps untyped text across navigation; a stored draft may be another tab's.
    if (readPRDraft(prDraftKey(mutationRef, number, "body")) === undefined) keepBodyDraft(bodyDraft);
    bodyBase = currentPR()?.Body;
    bodyLatestShown = true;
  }

  // overwrite saves over whatever the description holds now.
  function saveBody(overwrite = false): void {
    if (stalePR || contentGate.unavailable) return;
    if (!currentCapabilities().state_mutation) return;
    const mr = currentPR();
    const key = prDraftKey(mutationRef, number, "body");
    if (!overwrite && bodyDraft === mr?.Body) {
      if (readPRDraft(key) === bodyDraft) takePRDraft(key);
      editingBody = false;
      bodyDraft = "";
      return;
    }
    const expected = overwrite ? {} : { expected_body: bodyBase! }; // Save is disabled without one
    const requestGeneration = mutationRouteGeneration;
    // The text printed as latest is stale by now if this overwrites a newer one.
    if (overwrite) bodyLatestShown = false;
    savingBody = true;
    void saveEdit(
      key,
      bodyDraft,
      readPRDraft(key),
      bodyOrigin,
      () =>
        new Promise<void>((resolve, reject) => {
          flushBodySave(); // a tick still waiting to send would otherwise overwrite this save
          detailStore.updatePRContent(
            routeRef,
            number,
            { body: bodyDraft, ...expected },
            {
              onSuccess: () => {
                resolve();
                if (componentDestroyed || requestGeneration !== mutationRouteGeneration) return;
                editingBody = false;
                bodyDraft = "";
              },
              onFailure: () => reject(new Error("body save failed")),
              // The notice is about a changed description, which cannot be why an overwrite failed.
              ...(!overwrite && { explainsRefusal: () => bodyNoticeShowing(key) }),
              onSettled: () => {
                if (componentDestroyed || requestGeneration !== mutationRouteGeneration) return;
                savingBody = false;
              },
            },
          );
        }),
    ).then(() => {
      // A failed save joins in what another tab typed, so show that in the open editor.
      if (prDraftKey(mutationRef, number, "body") !== key) return;
      const text = readPRDraft(key);
      const base = readPRDraftBase(key);
      // Text from another tab is checked against what it was typed against, not what this one was.
      if (text !== undefined && (text !== bodyDraft || base !== bodyOrigin)) loadBodyDraft(text, base);
    });
  }

  function onBodyKeydown(e: KeyboardEvent): void {
    if (isComposingKey(e)) return;
    if (e.key === "Escape") {
      e.preventDefault();
      cancelEditBody();
    }
  }

  // Cancel is disabled while a save runs, so Escape does nothing either. Without
  // this it would reach the page and leave the pull request.
  $effect(() => {
    if (!visible || !(savingTitle || savingBody)) return;
    return escapeLayer(() => {});
  });

  function handleStateChange(newState: "open" | "closed" | "draft"): void {
    if (stalePR) return;
    const caps = currentCapabilities();
    if (newState === "draft") {
      if (!caps.draft_mutation) return;
    } else if (!caps.state_mutation) {
      return;
    }
    const requestGeneration = mutationRouteGeneration;
    stateSubmitting = newState;
    detailStore.setPullState(routeRef, number, newState, {
      onSuccess: () => activity.loadActivity(),
      onSettled: () => {
        if (componentDestroyed || requestGeneration !== mutationRouteGeneration) return;
        stateSubmitting = null;
      },
    });
  }

  type RepoSettings = {
    allowSquash: boolean;
    allowMerge: boolean;
    allowRebase: boolean;
    fastForwardMerge: boolean;
    viewerCanMerge: boolean;
    operations?: RepoOperations;
  };

  function mergeSettingsFromRepo(settings: RepoResponse): RepoSettings {
    return {
      allowSquash: settings.AllowSquashMerge,
      allowMerge: settings.AllowMergeCommit,
      allowRebase: settings.AllowRebaseMerge,
      fastForwardMerge: settings.FastForwardMerge ?? false,
      viewerCanMerge: settings.ViewerCanMerge,
      operations: settings.operations,
    };
  }

  let repoSettings = $state<RepoSettings | null>(null);
  let repoSettingsValidated = $state(false);
  let repoSettingsFailed = $state(false);
  let repoSettingsAttempt = $state(0);
  let showMergeModal = $state(false);
  let mergeModalFromKeyboard = $state(false);
  let mergeModalPlaced = $state(false);
  let confirmDequeue = $state(false);
  // Snapshot taken when the merge dialog opens. The workspace is fixed here so a
  // refresh cannot move the user's deletion choice to a replacement workspace.
  let mergeModalSettings = $state<(RepoSettings & { countHeadSha: string; workspaceId: string | undefined }) | null>(
    null,
  );

  // Head-pinning conflict state (context/provider-architecture.md
  // "Head binding"). Merge echoes the rendered reviewed head, while
  // approve sends the latest synced provider head when known. A 409
  // typed merge or head-binding conflicts land here and force a refresh.
  let stateConflict = $state<Exclude<ConflictReason, "conflict"> | null>(null);
  // Provider side-effect context from the conflict response (an
  // approval that could not be revoked, posted review text a retry
  // would repeat); rendered with the stale banner so the consequence
  // is not hidden behind the generic re-review prompt.
  let headConflictContext = $state<string | null>(null);
  let conflictReviewedHead = $state<string | null>(null);
  let conflictRefreshBusy = $state(false);
  let conflictRefreshError = $state<string | null>(null);
  let conflictRefreshRequestID = 0;
  const detailHeadSha = $derived(detailStore.getDetail()?.reviewed_head_sha ?? "");
  const latestPlatformHeadSha = $derived(detailStore.getDetail()?.platform_head_sha ?? "");
  // A typed conflict invalidates the state the user reviewed. Keep every
  // head-bound action closed until route navigation or explicit conflict
  // recovery verifies a fresh workflow context.
  const headActionsBlocked = $derived(stateConflict !== null);
  // Preflight guard for merge: a head-binding provider must never merge
  // against an unbound reviewed diff, so merge stays disabled until diff
  // sync proves the rendered code matches the current head — no request,
  // no 409 round trip.
  const headPinMissing = $derived(
    (detailStore.getDetail()?.repo?.capabilities?.mutation_head_binding ?? false) && detailHeadSha === "",
  );
  // The queued merge button cancels the provider auto-merge or Forge worker.
  const deferredMergePending = $derived(detailStore.getDetail()?.deferred_merge_pending ?? false);
  // The server clears the last failure on retry or success and hides it
  // while the pull request isn't open.
  const deferredMergeFailure = $derived(detailStore.getDetail()?.deferred_merge_failure);
  const autoMergeEnabled = $derived(detailStore.getDetail()?.auto_merge_enabled ?? false);
  const autoMergeEnabledBy = $derived((detailStore.getDetail()?.auto_merge_enabled_by ?? "").trim());
  // Provider auto-merge waits on every requirement the provider enforces (not
  // only CI). Once CI is no longer pending, calling it "Merging after CI"
  // misleads the user into thinking Forge is stuck waiting on passed checks.
  const autoMergeWaitingBeyondCI = $derived.by(() => {
    const pr = detailStore.getDetail()?.merge_request;
    return autoMergeEnabled && pr !== undefined && mergeCI(pr) !== "pending";
  });
  const mergePending = $derived(!stalePR && detailStore.isPullMerging(mutationRef, number));
  // GitHub merge queue state. The entry is present while the PR waits in
  // the queue; the removal persists (server state) after the queue drops
  // it without merging; the target means Merge enqueues instead of merging.
  const mergeQueueEntry = $derived(detailStore.getDetail()?.merge_queue);
  const mergeQueueRemoval = $derived(detailStore.getDetail()?.merge_queue_removal);
  const mergeQueueTarget = $derived(detailStore.getDetail()?.merge_queue_target);
  // The merge button and window states, from the rules as the credential
  // that merges sees them.
  const mergeState = $derived.by(() => {
    const detail = detailStore.getDetail();
    const pr = detail?.merge_request;
    return detail === null || pr === undefined
      ? undefined
      : mergeActionState(
          mergeCI(pr),
          mergeRules(pr, detail.repo.capabilities.merge_credential_rules),
          mergeQueueTarget !== undefined,
        );
  });
  const immediateMergeBlocked = $derived((mergeState?.immediate ?? "allowed") !== "allowed");
  const mergeBypassAllowed = $derived(mergeState?.immediate === "needs_bypass");
  // "Merge after CI" replaces the merge label while an immediate merge is
  // not simply allowed and no merge is queued yet.
  const blockedMergeCanDefer = $derived(
    immediateMergeBlocked && !deferredMergePending && (mergeState?.mergeAfterCI ?? false),
  );
  const mergeDisabledByProvider = $derived(!deferredMergePending && mergeState?.disabledReason !== undefined);
  // The server decides which member a merge would leave behind and applies
  // the same rule when it merges, so the button and the merge route agree.
  const midStackBlocker = $derived(detailStore.getDetail()?.stack?.mid_stack_blocker);
  // A native stack merge lands every unmerged member up to this one.
  const stackMergeCount = $derived.by(() => {
    const count = nativeStackMergeScope(detailStore.getDetail()?.stack, number)?.landing.length ?? 0;
    return count > 1 ? count : undefined;
  });
  const allowMidStackMerges = $derived(settings.getPullRequestSettings().allow_mid_stack_merges);
  const midStackMergeBlocked = $derived(midStackBlocker !== undefined && !allowMidStackMerges);
  // With native stack detection off, Forge sees a GitHub stack only through
  // its branch names, so its top pull request cannot merge the whole stack.
  const nativeStacksOffOnGitHub = $derived(
    !settings.getPullRequestSettings().prefer_github_native_stacks &&
      canonicalProvider(detailStore.getDetail()?.repo?.provider ?? provider) === "github",
  );

  // Why the merge button is disabled. It is shown under the actions as well
  // as in the button's tooltip, because a disabled button's tooltip often
  // never appears. A queue entry and a state conflict have their own notices.
  function mergeBlockedReason(pr: Pick<PullRequest, "State" | "MergeableState">): string | undefined {
    if (stalePR) return "Loading the latest state of this pull request";
    if (!repoSettingsValidated) {
      return repoSettingsFailed ? "Could not load merge settings" : "Checking merge settings";
    }
    // Cancelling a queued merge needs no immediate merge, so the merge
    // operation's availability does not gate it; the cancel route checks.
    if (deferredMergePending) return undefined;
    const gate = operationGate(repoOperations?.merge_pr);
    if (midStackMergeBlocked) {
      const reason = `Merge #${midStackBlocker} first; mid-stack merges are disabled in settings`;
      return nativeStacksOffOnGitHub
        ? `${reason}. To merge a stack made with gh stack from its top, turn on "Prefer GitHub native stacks" in settings`
        : reason;
    }
    if (hasMergeConflicts(pr)) return "Resolve merge conflicts before merging";
    if (mergeDisabledByProvider) {
      return "Blocked by branch protection or repository rules";
    }
    if (headPinMissing) {
      return "The reviewed head commit has not been synced yet; merging is disabled until the next sync records it";
    }
    return gate.unavailable && !showsCredentialNotice(repoOperations?.merge_pr, credentialHost)
      ? gate.reason
      : undefined;
  }

  function handleStateConflict(
    reason: Exclude<ConflictReason, "conflict">,
    context?: string,
    failedHeadSha?: string,
    failedRef: ProviderRouteRef = mutationRef,
    failedNumber: number = number,
    failedGeneration: number = mutationRouteGeneration,
  ): boolean {
    if (
      componentDestroyed ||
      failedGeneration !== mutationRouteGeneration ||
      failedNumber !== number ||
      failedRef.provider !== routeRef.provider ||
      failedRef.platformHost !== routeRef.platformHost ||
      failedRef.owner !== routeRef.owner ||
      failedRef.name !== routeRef.name ||
      failedRef.repoPath !== routeRef.repoPath ||
      !sameRepositoryKey(failedRef.repositoryKey, mutationRef.repositoryKey)
    )
      return false;
    conflictReviewedHead = failedHeadSha ?? detailHeadSha;
    stateConflict = reason;
    headConflictContext = context ?? null;
    conflictRefreshError = null;
    showMergeModal = false;
    refreshConflictState(false);
    return true;
  }

  function conflictHasFreshContext(
    reason: Exclude<ConflictReason, "conflict">,
    reviewedHeadAtConflict: string | null,
  ): boolean {
    const detail = detailStore.getDetail();
    if (!detail) return false;
    const currentReviewedHead = detail.reviewed_head_sha.trim();
    const currentPlatformHead = detail.platform_head_sha.trim();
    const headIsCurrent = currentReviewedHead !== "" && currentReviewedHead === currentPlatformHead;

    if (reason === "not_open") {
      return detail.merge_request.State === "open" && headIsCurrent;
    }
    if (reason === "head_repo_unknown") {
      return detail.merge_request.HeadRepoCloneURL.trim() !== "" && headIsCurrent;
    }
    if (reason === "stale_state") {
      return headIsCurrent && currentReviewedHead !== reviewedHeadAtConflict;
    }
    return headIsCurrent;
  }

  function refreshConflictState(allowRecovery = true): void {
    const reason = stateConflict;
    if (!reason || conflictRefreshBusy) return;
    const requestID = ++conflictRefreshRequestID;
    const routeKey = `${provider}\n${platformHost}\n${repoPath}\n${owner}\n${name}\n${number}\n${mutationRef.repositoryKey ? repositoryKeyString(mutationRef.repositoryKey) : ""}`;
    const reviewedHeadAtConflict = conflictReviewedHead;
    conflictRefreshBusy = true;
    conflictRefreshError = null;
    const finish = (refreshed: boolean): void => {
      const currentRouteKey = `${provider}\n${platformHost}\n${repoPath}\n${owner}\n${name}\n${number}\n${mutationRef.repositoryKey ? repositoryKeyString(mutationRef.repositoryKey) : ""}`;
      if (requestID !== conflictRefreshRequestID || routeKey !== currentRouteKey) return;
      if (stateConflict !== reason) {
        conflictRefreshBusy = false;
        return;
      }
      if (!refreshed) {
        conflictRefreshError = "Could not refresh the pull request. Try again.";
      } else if (allowRecovery && conflictHasFreshContext(reason, reviewedHeadAtConflict)) {
        stateConflict = null;
        headConflictContext = null;
        conflictReviewedHead = null;
      }
      conflictRefreshBusy = false;
    };
    detailStore.syncDetailNow(owner, name, number, mutationRef, { onSuccess: finish, onFailure: () => finish(false) });
  }

  function handleHeadConflict(
    reason: "stale_state" | "head_unknown",
    context: string | undefined,
    failedHeadSha: string,
    failedRef: ProviderRouteRef,
    failedNumber: number,
    failedGeneration: number,
  ): void {
    handleStateConflict(reason, context, failedHeadSha, failedRef, failedNumber, failedGeneration);
  }

  const mergeSettingsIdentity = $derived(
    JSON.stringify([
      canonicalProvider(provider),
      resolvedPlatformHost(provider, platformHost),
      owner,
      name,
      repoPath,
      repositoryKey ? repositoryKeyString(repositoryKey) : null,
    ]),
  );

  $effect(() => {
    // Feed refreshes replace route objects without changing the repository.
    void mergeSettingsIdentity;
    void repoSettingsAttempt;
    const selectedRef = untrack(() => ({ ...routeRef }));
    repoSettings = null;
    repoSettingsValidated = false;
    repoSettingsFailed = false;
    const program = Effect.gen(function* () {
      const reads = yield* RepositoryReads;
      const cached = reads.detailSnapshot(selectedRef);
      if (cached) repoSettings = mergeSettingsFromRepo(cached);
      const settings = yield* executeGeneratedApiRequest("GET repository merge settings", (client, signal) =>
        providerUsesHostRoute(selectedRef)
          ? client.RepositoriesService.getRepoOnHost({ ...providerHostRouteParams(selectedRef) }, { signal })
          : client.RepositoriesService.getRepo({ ...providerRouteParams(selectedRef) }, { signal }),
      ).pipe(retryIdempotentRead);
      reads.rememberDetail(settings);
      repoSettings = mergeSettingsFromRepo(settings);
      repoSettingsValidated = true;
    });
    const execution = runtime.runCommand(program, {
      operation: "load repository merge settings",
      safeContext: { provider: selectedRef.provider, owner: selectedRef.owner, name: selectedRef.name },
      onFailure: () => {
        repoSettingsValidated = false;
        repoSettingsFailed = true;
      },
    });
    return execution.interrupt;
  });

  // What deleting the workspace would lose, counted each time the merge
  // dialog opens against the reviewed head, or else the latest synced one.
  let mergeCommitsNotInPR = $state<number>();
  const mergeModalWorkspaceId = $derived(showMergeModal ? mergeModalSettings?.workspaceId : undefined);
  $effect(() => {
    const id = mergeModalWorkspaceId;
    mergeCommitsNotInPR = undefined;
    const headSha = untrack(() => mergeModalSettings?.countHeadSha);
    if (!id || !headSha) return;
    return countCommitsNotInPR(runtime, id, headSha, (count) => {
      mergeCommitsNotInPR = count;
    });
  });

  const workflowApproval = $derived(detailStore.getDetail()?.workflow_approval);

  // Per-operation mutation availability. The detail payload is the
  // primary source — it is present as soon as the PR loads, so gating
  // never waits on the separate /repo settings request (which can
  // still be in flight or have failed). The settings response is the
  // fallback for older detail payloads without operations.
  const repoOperations = $derived(
    detailStore.getDetail()?.repo?.operations ?? (repoSettingsValidated ? repoSettings?.operations : undefined),
  );
  const credentialHost = $derived(
    detailStore.getDetail()?.repo?.platform_host ?? detailStore.getDetail()?.platform_host ?? platformHost ?? "",
  );
  const credentialNotice = $derived(
    Object.values(repoOperations ?? {}).some((op) => showsCredentialNotice(op, credentialHost)),
  );
  const addCommentGate = $derived(operationGate(repoOperations?.add_comment));
  const editCommentGate = $derived(operationGate(repoOperations?.edit_comment));
  const deleteCommentGate = $derived(operationGate(repoOperations?.delete_comment));
  const reactCommentGate = $derived(operationGate(repoOperations?.react_comment));
  const labelGate = $derived(firstUnavailableGate(repoOperations?.add_label, repoOperations?.remove_label));
  const assigneeGate = $derived(operationGate(repoOperations?.set_assignees));
  const reviewerGate = $derived(operationGate(repoOperations?.set_reviewers));
  // Content edits (title, body, task-list toggles/reorder) and the
  // review-thread affordances are first-class operations, so rate
  // limits gate them just like credential failures.
  const contentGate = $derived(operationGate(repoOperations?.update_content));
  const replyThreadGate = $derived(operationGate(repoOperations?.reply_review_thread));
  const resolveThreadGate = $derived(operationGate(repoOperations?.resolve_review_thread));
  const applySuggestionGate = $derived(operationGate(repoOperations?.apply_review_suggestion));

  function effectiveMergeSettings(settings: RepoSettings, disallowed?: readonly string[] | undefined): RepoSettings {
    if (!disallowed?.length) return settings;
    const blocked = new Set(disallowed);
    return {
      ...settings,
      allowSquash: settings.allowSquash && !blocked.has("squash"),
      allowMerge: settings.allowMerge && !blocked.has("merge"),
      allowRebase: settings.allowRebase && !blocked.has("rebase"),
    };
  }

  function mergeActionLabel(settings: RepoSettings): string {
    if (settings.allowSquash && !settings.allowMerge && !settings.allowRebase) {
      return "Squash and merge";
    }
    if (!settings.allowSquash && settings.allowMerge && !settings.allowRebase) {
      return "Merge";
    }
    if (!settings.allowSquash && !settings.allowMerge && settings.allowRebase) {
      return "Rebase and merge";
    }
    return "Merge";
  }

  function mergeActionHasMenu(settings: RepoSettings): boolean {
    return [settings.allowSquash, settings.allowMerge, settings.allowRebase].filter(Boolean).length > 1;
  }

  function hasEnabledMergeMethod(settings: RepoSettings): boolean {
    return settings.allowSquash || settings.allowMerge || settings.allowRebase;
  }

  function mergeActionShortLabel(settings: RepoSettings): string {
    if (settings.allowSquash && !settings.allowMerge && !settings.allowRebase) {
      return "Squash";
    }
    if (!settings.allowSquash && !settings.allowMerge && settings.allowRebase) {
      return "Rebase";
    }
    return "Merge";
  }

  type MergeButtonPresentation = {
    label: string;
    shortLabel: string;
    icon: "merge" | "deferred" | "queue";
    hasMenu: boolean;
    /** Pull requests that land together in a native stack merge. */
    count?: number;
  };

  // Shared by the live merge button and its FitStages measurement copy so
  // both always measure the same labels.
  function mergeButtonPresentation(settings: RepoSettings): MergeButtonPresentation {
    if (mergeQueueEntry) {
      return { label: "In merge queue", shortLabel: "Queued", icon: "queue", hasMenu: false };
    }
    // A deferred merge may be Forge's CI-wait worker or the provider's own
    // auto-merge. GitHub has not queued anything yet, so neither label may read
    // as a merge queue entry; once CI is no longer pending, provider auto-merge
    // is waiting on non-CI requirements rather than CI.
    if (deferredMergePending) {
      if (autoMergeWaitingBeyondCI) {
        return {
          label: "Auto-merge enabled",
          shortLabel: "Auto-merge",
          icon: "deferred",
          hasMenu: false,
        };
      }
      return {
        label: mergeQueueTarget ? "Queueing after CI" : "Merging after CI",
        shortLabel: "Waiting",
        icon: "deferred",
        hasMenu: false,
      };
    }
    if (mergeQueueTarget) {
      if (stackMergeCount) {
        return { label: "Enqueue stack", shortLabel: "Enqueue", icon: "queue", hasMenu: false, count: stackMergeCount };
      }
      return { label: "Add to merge queue", shortLabel: "Queue", icon: "queue", hasMenu: false };
    }
    if (blockedMergeCanDefer) {
      return {
        label: "Merge after CI",
        shortLabel: "After CI",
        icon: "deferred",
        hasMenu: mergeActionHasMenu(settings),
      };
    }
    if (stackMergeCount) {
      return {
        label: "Merge stack",
        shortLabel: "Merge",
        icon: "merge",
        hasMenu: mergeActionHasMenu(settings),
        count: stackMergeCount,
      };
    }
    return {
      label: mergeActionLabel(settings),
      shortLabel: mergeActionShortLabel(settings),
      icon: "merge",
      hasMenu: mergeActionHasMenu(settings),
    };
  }

  function mergeButtonAriaLabel(button: MergeButtonPresentation, compact: boolean): string | undefined {
    if (button.count) return `${button.label}: ${button.count} pull requests`;
    return compact ? button.label : undefined;
  }

  function hasMergeConflicts(pr: Pick<PullRequest, "State" | "MergeableState">): boolean {
    return pr.State === "open" && pr.MergeableState === "dirty";
  }

  // The merge dialog props that decide what it shows besides its buttons.
  function mergeDialogContent(d: PullDetail): MergeDialogContent {
    const p = d.merge_request;
    return {
      deferUntilChecksPass: shouldDeferMergeForCI(p.CIStatus, p.CIChecksJSON),
      ciFailed: ciStatusHasFailed(p.CIStatus),
      isDraft: p.IsDraft,
      alreadyQueued: deferredMergePending,
      immediateMergeBlocked,
      canBypassRules: mergeBypassAllowed,
      workspaceId: d.workspace?.id,
      stackNote: midStackBlocker ? `Stack position ${d.stack?.position ?? "?"} of ${d.stack?.size ?? "?"}.` : undefined,
      nativeStack: d.stack?.native ? d.stack : undefined,
    };
  }

  // A merge queue merge opens the merge dialog only when the dialog would show
  // something besides its buttons. Otherwise the button enqueues.
  function enqueueWithoutDialog(): boolean {
    const d = detailStore.getDetail();
    if (!d?.merge_queue_target || !mergeQueueDialogAsksNothing(mergeDialogContent(d))) return false;
    // A native stack merge lands the members below too, so their CI decides
    // whether the dialog has to warn about a failure or offer to wait.
    const below = nativeStackBelowCI(d.stack?.native ? d.stack : undefined, number);
    if (below.failed.length > 0 || below.pending.length > 0) return false;
    const p = d.merge_request;
    const ref = mutationRef;
    const requestNumber = number;
    const requestGeneration = mutationRouteGeneration;
    const headSha = detailHeadSha.trim();
    const commit = defaultMergeCommit({
      provider: ref.provider,
      number: requestNumber,
      title: p.Title,
      body: p.Body,
      author: p.Author,
      authorDisplayName: p.AuthorDisplayName,
    });
    // Send what the merge dialog sends unedited: the server merges directly
    // with this method if the queue was turned off since the last sync.
    const allowedSettings = repoSettings ? effectiveMergeSettings(repoSettings, d.disallowed_merge_methods) : null;
    const method = allowedSettings?.allowSquash
      ? "squash"
      : allowedSettings?.allowMerge
        ? "merge"
        : allowedSettings?.allowRebase
          ? "rebase"
          : "squash";
    detailStore.mergePull(
      ref,
      requestNumber,
      {
        commit_title: commit.title,
        commit_message: commit.message,
        method,
        ...(headSha !== "" && { expected_head_sha: headSha }),
      },
      false,
      {
        onProblem: (problem) => {
          if (!isProblem(problem)) return;
          const reason = problemConflictReason(problem);
          if (reason && reason !== "conflict") {
            handleStateConflict(
              reason,
              problemConflictContext(problem),
              headSha,
              ref,
              requestNumber,
              requestGeneration,
            );
          }
        },
        onFailure: (message) => showFlash(`${ref.repoPath} #${requestNumber}: ${message}`, { tone: "danger" }),
      },
    );
    return true;
  }

  function buildOpenMergeInput(
    pr: Pick<PullRequest, "State" | "IsDraft" | "MergeableState" | "platform_head_sha">,
    capabilities: ProviderCapabilities,
    fromKeyboard = false,
  ): PRDetailActionInput {
    return {
      pr: {
        State: pr.State,
        IsDraft: pr.IsDraft,
        MergeableState: pr.MergeableState,
        // Same rendered-head source as the button gating and MergeModal:
        // the detail envelope's reviewed_head_sha. The raw platform head
        // can advance before diff sync proves the new code was reviewed.
        platform_head_sha: detailHeadSha,
      },
      ref: routeRef,
      number,
      viewerCan: {
        approve: false,
        merge: capabilities.merge_mutation,
        markReady: false,
        markDraft: false,
        approveWorkflows: false,
      },
      repoSettings,
      // Treat a blocked head as stale for gating: the merge modal must
      // not open while the reviewed head is unknown.
      stale: stalePR || !repoSettingsValidated || headActionsBlocked || midStackMergeBlocked || mergePending,
      stores: { detail: detailStore },
      requireHeadPin: capabilities.mutation_head_binding,
      ...(detailHeadSha !== "" && { expectedHeadSha: detailHeadSha }),
      setMergeModalOpen: (open: boolean) => {
        if (open) {
          if (repoSettings === null) return;
          // A stray key must not enqueue, so the key always asks first.
          if (!fromKeyboard && enqueueWithoutDialog()) return;
          mergeModalFromKeyboard = fromKeyboard;
          mergeModalSettings = {
            ...repoSettings,
            countHeadSha: detailHeadSha || latestPlatformHeadSha,
            workspaceId: detailStore.getDetail()?.workspace?.id,
          };
        }
        showMergeModal = open;
      },
      onAfterOpenMerge: closeActionMenu,
    };
  }

  function placeMergeModal(host: HTMLElement): () => void {
    // The key can open it while its pane is hidden. Elsewhere it stays with its panel.
    const removeHost = mergeShortcut ? mountInAppLayout(host) : undefined;
    mergeModalPlaced = true;
    return () => {
      mergeModalPlaced = false;
      removeHost?.();
    };
  }

  function offersMerge(pr: Pick<PullRequest, "State">, capabilities: ProviderCapabilities): boolean {
    return (
      pr.State === "open" &&
      repoSettings !== null &&
      hasEnabledMergeMethod(repoSettings) &&
      (repoOperations?.merge_pr !== undefined || (capabilities.merge_mutation && repoSettings.viewerCanMerge))
    );
  }

  /** Whether something stops a new merge or enqueue. Cancelling and leaving the queue have their own rules. */
  function newMergeBlocked(pr: Pick<PullRequest, "State" | "MergeableState">): boolean {
    return (
      stalePR ||
      !repoSettingsValidated ||
      operationGate(repoOperations?.merge_pr).unavailable ||
      midStackMergeBlocked ||
      hasMergeConflicts(pr) ||
      mergeDisabledByProvider ||
      headActionsBlocked ||
      headPinMissing
    );
  }

  function canMergeFromKeyboard(): boolean {
    const pr = currentPR();
    return (
      pr !== undefined &&
      offersMerge(pr, currentCapabilities()) &&
      !mergePending &&
      !mergeQueueEntry &&
      !deferredMergePending &&
      !newMergeBlocked(pr)
    );
  }

  $effect(() => {
    if (!mergeShortcut || repoSettings === null) return;
    return registerScopedActions("pull-merge", [
      {
        id: "pr.merge",
        label: mergeButtonPresentation(
          effectiveMergeSettings(repoSettings, detailStore.getDetail()?.disallowed_merge_methods),
        ).label,
        scope: "detail-pr",
        binding: { key: "m" },
        priority: 0,
        navigation: true,
        when: canMergeFromKeyboard,
        handler: () => {
          const pr = currentPR();
          if (pr) runOpenMerge(buildOpenMergeInput(pr, currentCapabilities(), true));
        },
      },
    ]);
  });

  const worktreeLinks = $derived(detailStore.getDetail()?.worktree_links ?? []);
  const hasWorktreeLinks = $derived(worktreeLinks.length > 0);
  const labels = $derived(detailStore.getDetail()?.merge_request?.labels ?? []);
  const prAssignees = $derived(detailStore.getDetail()?.merge_request?.assignees ?? []);
  const prReviewers = $derived(detailStore.getDetail()?.merge_request?.requested_reviewers ?? []);
  const prTeamReviewers = $derived.by(() => {
    const detail = detailStore.getDetail();
    return (detail?.merge_request?.requested_teams ?? []).map((slug) => `${detail?.repo_owner}/${slug}`);
  });
  let labelPickerOpen = $state(false);
  let labelCatalog = $state<Label[]>([]);
  let labelCatalogSyncing = $state(false);
  let labelPickerError = $state<string | null>(null);
  let labelCatalogFailed = $state(false);
  let pendingLabel = $state<string | null>(null);
  let labelPickerAnchor = $state<HTMLDivElement>();
  let labelPickerPopover = $state<HTMLDivElement>();
  // Phone detail, and other views in the phone shell such as a workspace's
  // linked PR, open forms and menus as phone modals.
  const phoneShell = inPhoneShell();
  const phoneModals = $derived(phonePresentation || phoneShell);
  let labelPickerLaunchedFromActionMenu = $state(false);
  let labelPickerAutofocusFilter = $state(false);
  let labelPickerStyle = $state("");
  let labelCatalogExecution: AppExecution<void, ApiProblemError | TransientTransportError> | null = null;
  let labelCatalogGeneration = 0;

  // The detail lists only this Forge's workspaces; a workspace for this pull
  // request on another machine comes from the fleet snapshot.
  const fleetWorkspaceItem = $derived.by((): FleetItemWorkspaceItem | null => {
    const detail = detailStore.getDetail();
    if (settings.workspacesDisabled || !detail || detail.workspace || !detailMatchesIdentity(detail, itemIdentity))
      return null;
    return {
      kind: "pull",
      repo: {
        provider: itemIdentity.provider,
        platformHost: detail.platform_host,
        repositoryKey: repositoryKeyFromWire(detail.repo),
        owner: detail.repo_owner,
        name: detail.repo_name,
        repoPath: itemIdentity.repoPath,
      },
      number: detail.merge_request.Number,
    };
  });
  const fleetWorkspace = createFleetItemWorkspace(
    runtime,
    () => fleetWorkspaceItem,
    () => itemIdentity,
    () => detailStore.getDetailEnvelopeTick(),
  );
  const envelopeWorkspace = $derived(detailStore.getDetail()?.workspace ?? null);
  const workspace = $derived(
    stalePR
      ? null
      : inlineWorkspace
        ? inlineWorkspace.effectiveWorkspaceRef(itemIdentity, envelopeWorkspace)
        : // Without a controller there is no override store: the shared
          // resolver stands in — the confirmed created record wins over a
          // stale cached envelope, and an envelope still carrying a
          // session-deleted workspace ID is masked instead of re-offering
          // "Open Workspace" for a workspace that no longer exists.
          resolveControllerlessWorkspaceRef(itemIdentity, envelopeWorkspace),
  );
  const workspaceDeletionLifecycle = $derived(
    workspace?.status === "deleting" || workspace?.status === "deletion_failed",
  );

  // Once a detail load lands for the identity this component is currently
  // showing, let the inline controller drop its override if the envelope
  // now agrees (or update its bookkeeping if the envelope disagrees). A
  // load for a stale/mismatched identity must not reconcile — that would
  // let a slow response for PR A clear an override this component just
  // recorded for PR B.
  $effect(() => {
    const detail = detailStore.getDetail();
    if (!detail) return;
    if (!detailMatchesIdentity(detail, itemIdentity)) return;
    // The shared created-record reconciles the same way, controller or
    // not: an identity-matched envelope that carries the workspace is
    // authoritative, and a null envelope whose request started after the
    // creation was recorded (the tick comparison) is authoritative for
    // absence — another client deleted the workspace. Reading the tick
    // here also reruns this effect when a refreshed envelope's content
    // is identical and the detail object itself is not reassigned.
    const envelopeTick = detailStore.getDetailEnvelopeTick();
    reconcileWorkspaceCreated(itemIdentity, detail.workspace ?? null, envelopeTick);
    if (inlineWorkspace) inlineWorkspace.reconcile(itemIdentity, detail.workspace ?? null, envelopeTick);
  });

  let wsCreating = $state(false);
  const hideWorkspaceAction = $derived(hideWorkspace || settings.workspacesDisabled);
  const workspaceTarget = createDefaultWorkspaceTarget(
    runtime,
    events.subscribeWorkspaceEvents,
    () => settings.getWorkspaceSettings().default_execution_target ?? "",
    () => itemIdentity,
  );
  // A create before the lookup ends would add a second workspace beside the
  // one it may find, on whichever machine the create targets.
  const fleetLookupPending = $derived(fleetWorkspace.pending(fleetWorkspaceItem));
  // The shared pending store outlives this component and its local flag:
  // route resets and remounts clear wsCreating while the POST is still in
  // flight, and a round-trip back to this PR must keep the button disabled
  // or a second click sends a duplicate create.
  const wsCreateBlocked = $derived(wsCreating || isWorkspaceCreatePending(itemIdentity));
  // Bumped per create request and on identity change (route-reset effect
  // above): a workspace-create response whose generation no longer matches
  // arrived for a PR this component stopped showing and must not touch any
  // state. Destroy alone is weaker — the same PR can still be selected
  // (tab/layout change), so a success still records its store-level
  // override; only local state, flash, and navigation are skipped.
  let wsRequestGen = 0;
  let componentDestroyed = false;
  const createWorkspaceTitle =
    "Create a PR head worktree, then open Workspaces to launch agents, shells, or local review sessions on that branch.";
  const createWorkspaceDescriptionId = "pull-create-workspace-description";
  let actionMenuOpen = $state(false);
  let primaryActionStage = $state(0);
  let actionMenuWrapEl = $state<HTMLDivElement>();
  let workflowActionControlEl = $state<HTMLDivElement>();

  function closeActionMenu(): void {
    actionMenuOpen = false;
  }

  let workflowDialogWorkflowId = $state<string | null>(null);
  let actionMenuTriggerEl = $state<HTMLButtonElement>();
  // Kit Button owns its element, so the host wrapper captures the trigger.
  const captureActionMenuTrigger: Attachment<HTMLElement> = (host) => {
    const button = host.querySelector<HTMLButtonElement>(":scope > .actions-menu-trigger");
    if (!button) return;
    actionMenuTriggerEl = button;
    return () => {
      if (actionMenuTriggerEl === button) actionMenuTriggerEl = undefined;
    };
  };
  const workflowRepositoryKey = $derived(!stalePR ? repositoryKeyFromWire(detailStore.getDetail()?.repo) : undefined);
  const workflowRef = $derived<WorkflowRepositoryRef | null>(
    workflowRepositoryKey ? { ...routeRef, repositoryKey: workflowRepositoryKey } : null,
  );
  const workflowCatalogDemandEnabled = $derived(
    workflowRef !== null &&
      settings.isModeVisible("actions") &&
      currentCapabilities().read_workflows &&
      currentCapabilities().workflow_dispatch,
  );
  const workflowSnapshot = $derived(workflowRef ? workflowActions.getSnapshot(workflowRef) : null);
  const workflowCatalog = $derived(
    workflowCatalogDemandEnabled && workflowRef ? (workflowActions.getCatalog(workflowRef)?.workflows ?? []) : [],
  );
  const workflowDialogWorkflow = $derived(
    workflowCatalog.find((workflow) => workflow.id === workflowDialogWorkflowId) ?? null,
  );
  $effect(() => {
    if (workflowDialogWorkflowId !== null && workflowDialogWorkflow === null) workflowDialogWorkflowId = null;
  });
  const workflowProviderLabel = $derived(
    `${providerDisplayLabel(detailStore.getDetail()?.repo?.provider ?? provider)} Actions`,
  );
  const hasPrimaryPRActions = $derived(detailStore.getDetail()?.merge_request.State !== "merged" && !stalePR);
  // The Actions menu holds the buttons. A phone workspace's linked PR gets it too.
  const actionsCollapsed = $derived(!phonePresentation && hasPrimaryPRActions && primaryActionStage === 2);
  const hasWorkflowActions = $derived(
    workflowCatalogDemandEnabled && (workflowCatalog.length > 0 || !workflowSnapshot?.catalog),
  );
  const showActionSurface = $derived(hasPrimaryPRActions || hasWorkflowActions);
  const workflowInitialRef = $derived.by(() => {
    const detail = detailStore.getDetail();
    if (!detail || stalePR) return "";
    return detail.merge_request.State === "open" && detail.head_repo_kind === "same_repo"
      ? detail.merge_request.HeadBranch
      : detail.merge_request.BaseBranch;
  });
  const workflowDialogPresentation = $derived.by(() =>
    workflowDispatchPresentation(workflowSnapshot, workflowDialogWorkflow?.id ?? null),
  );

  function openWorkflowDialog(workflow: WorkflowDefinition): void {
    if (stalePR || !workflowCatalogDemandEnabled) return;
    workflowDialogWorkflowId = workflow.id;
    closeActionMenu();
  }

  function submitWorkflow(request: WorkflowDispatchRequest): void {
    const workflow = workflowDialogWorkflow;
    if (stalePR || !workflowCatalogDemandEnabled || !workflowRef || !workflow) return;
    workflowActions.dispatch({
      ref: workflowRef,
      workflowId: workflow.id,
      expectedDefinitionSha: workflow.definition_sha,
      dispatchRef: request.ref,
      inputs: request.inputs,
    });
  }

  function retryWorkflowCatalog(): void {
    if (stalePR || !workflowCatalogDemandEnabled || !workflowRef) return;
    workflowActions.loadCatalog(workflowRef);
  }

  function reloadWorkflowCatalog(): void {
    const workflow = workflowDialogWorkflow;
    if (stalePR || !workflowCatalogDemandEnabled || !workflowRef || !workflow) return;
    workflowActions.refreshCatalog(workflowRef, workflow.id);
  }

  function newWorkflowDispatchCycle(): void {
    const workflow = workflowDialogWorkflow;
    if (stalePR || !workflowCatalogDemandEnabled || !workflowRef || !workflow) return;
    workflowActions.newDispatchCycle(workflowRef, workflow.id);
  }

  function closeWorkflowDialog(): void {
    workflowDialogWorkflowId = null;
  }

  const workflowCatalogKey = $derived(
    workflowCatalogDemandEnabled && workflowRef
      ? [
          workflowRef.provider,
          workflowRef.platformHost ?? "",
          workflowRef.owner,
          workflowRef.name,
          repositoryKeyString(workflowRef.repositoryKey),
          workflowRef.repoPath ?? "",
        ].join("\0")
      : null,
  );
  $effect(() => {
    const key = workflowCatalogKey;
    if (!key) return;
    const ref = untrack(() => workflowRef);
    if (!ref) return;
    untrack(() => workflowActions.loadCatalog(ref));
    return () => {
      workflowDialogWorkflowId = null;
      closeActionMenu();
    };
  });

  // An open pull request in the merge queue reads Queued, as the provider's
  // header shows it, so the two headers agree for the same state.
  function visiblePRState(
    pr: Pick<PullRequest, "State" | "IsDraft">,
    queued: boolean,
  ): "merged" | "closed" | "draft" | "queued" | "open" {
    if (pr.State === "merged") return "merged";
    if (pr.State === "closed") return "closed";
    if (pr.IsDraft) return "draft";
    if (queued) return "queued";
    return "open";
  }

  function visiblePRStateLabel(pr: Pick<PullRequest, "State" | "IsDraft">, queued: boolean): string {
    const state = visiblePRState(pr, queued);
    return state.charAt(0).toUpperCase() + state.slice(1);
  }

  function closeLabelPicker(): void {
    labelCatalogGeneration += 1;
    labelCatalogExecution?.interrupt();
    labelCatalogExecution = null;
    labelPickerOpen = false;
    labelPickerError = null;
    pendingLabel = null;
    labelPickerLaunchedFromActionMenu = false;
    labelPickerAutofocusFilter = false;
  }

  function positionLabelPicker(): void {
    if (labelPickerLaunchedFromActionMenu) {
      labelPickerStyle = [
        "left: 50%",
        "top: 50%",
        "width: min(360px, calc(100dvw - 24px))",
        "transform: translate(-50%, -50%)",
        "--label-picker-max-height: min(560px, calc(100dvh - 48px))",
      ].join("; ");
      return;
    }

    if (!labelPickerAnchor) return;
    const popoverHeight = labelPickerPopover?.getBoundingClientRect().height;
    labelPickerStyle = floatingPopoverStyle({
      trigger: labelPickerAnchor.getBoundingClientRect(),
      viewportWidth: window.innerWidth,
      viewportHeight: window.innerHeight,
      ...(popoverHeight !== undefined ? { popoverHeight } : {}),
      align: "end",
      edgeGap: 12,
      maxWidth: 360,
      constrainWidth: true,
    });
  }

  function visibleLabelPickerAnchor(): HTMLDivElement | undefined {
    const anchors = Array.from(document.querySelectorAll<HTMLDivElement>(".label-editor-anchor"));
    return (
      anchors.find((anchor) => {
        const rect = anchor.getBoundingClientRect();
        const style = getComputedStyle(anchor);
        return style.display !== "none" && style.visibility !== "hidden" && rect.width > 0 && rect.height > 0;
      }) ?? anchors[0]
    );
  }

  function onOpenLabelPickerCommand(event: Event): void {
    const detail = (event as CustomEvent<OpenLabelPickerDetail>).detail;
    if (!labelPickerCommandMatches(labelPickerCommandRef, detail)) return;
    // While the inline dock is expanded this detail stays mounted but
    // hidden/inert, so opening the picker here would build an invisible
    // overlay that pops up on the next collapse. The command is an explicit
    // detail operation: restore split first so the picker lands visibly.
    if (inlineWorkspace?.isClaimedFor(itemIdentity) && inlineWorkspace.getDockMode() === "expanded") {
      inlineWorkspace.setDockMode("split");
    }
    openLabelPicker();
  }

  function openLabelPicker(event?: MouseEvent): void {
    if (labelGate.unavailable) return;
    labelPickerAnchor =
      (event?.currentTarget as HTMLElement | null)?.closest<HTMLDivElement>(".label-editor-anchor") ??
      visibleLabelPickerAnchor();
    const launchedFromActionMenu = Boolean(labelPickerAnchor?.closest(".actions-menu-popover"));
    if (event !== undefined && labelPickerOpen) {
      if (launchedFromActionMenu) {
        closeActionMenu();
      }
      closeLabelPicker();
      return;
    }
    labelPickerLaunchedFromActionMenu = launchedFromActionMenu;
    labelPickerAutofocusFilter = event !== undefined && !(window.matchMedia?.("(pointer: coarse)").matches ?? false);
    if (labelPickerLaunchedFromActionMenu) {
      closeActionMenu();
    }
    labelPickerOpen = true;
    labelPickerError = null;
    labelCatalogFailed = false;
    labelCatalogSyncing = true;
    const generation = ++labelCatalogGeneration;
    labelCatalogExecution?.interrupt();
    const selectedRef = {
      provider: routeRef.provider,
      platformHost: routeRef.platformHost,
      owner: routeRef.owner,
      name: routeRef.name,
      repoPath: routeRef.repoPath,
    };
    const selectedNumber = number;
    const isCurrent = () =>
      labelPickerOpen &&
      labelCatalogGeneration === generation &&
      canonicalProvider(selectedRef.provider) === canonicalProvider(routeRef.provider) &&
      resolvedPlatformHost(selectedRef.provider, selectedRef.platformHost) ===
        resolvedPlatformHost(routeRef.provider, routeRef.platformHost) &&
      selectedRef.owner === routeRef.owner &&
      selectedRef.name === routeRef.name &&
      selectedRef.repoPath === routeRef.repoPath &&
      selectedNumber === number;
    const program = Effect.gen(function* () {
      yield* Effect.promise(() => tick());
      yield* Effect.sync(positionLabelPicker);
      yield* loadLabelCatalogWithRefresh({
        isActive: isCurrent,
        loadOnce: executeGeneratedApiRequest("GET pull request label catalog", (client, signal) =>
          providerUsesHostRoute(selectedRef)
            ? client.RepositoriesService.listRepoLabelsOnHost({ ...providerHostRouteParams(selectedRef) }, { signal })
            : client.RepositoriesService.listRepoLabels({ ...providerRouteParams(selectedRef) }, { signal }),
        ).pipe(
          Effect.map((data) => ({
            labels: data.labels ?? [],
            stale: data.stale ?? false,
            syncing: data.syncing ?? false,
          })),
        ),
        onUpdate: (catalog) =>
          Effect.gen(function* () {
            yield* Effect.sync(() => {
              if (!isCurrent()) return;
              labelCatalog = catalog.labels;
              labelCatalogSyncing = Boolean(catalog.stale || catalog.syncing);
            });
            yield* Effect.promise(() => tick());
            yield* Effect.sync(() => {
              if (isCurrent()) positionLabelPicker();
            });
          }),
      });
    }).pipe(
      Effect.ensuring(
        Effect.sync(() => {
          if (isCurrent()) labelCatalogSyncing = false;
        }),
      ),
    );
    labelCatalogExecution = runtime.runCommand(program, {
      operation: "load pull request label catalog",
      safeContext: { owner: selectedRef.owner, name: selectedRef.name },
      onFailure: (failure) => {
        if (!isCurrent()) return;
        labelCatalogFailed = true;
        labelPickerError =
          failure._tag === "ApiProblemError"
            ? (failure.problem.detail ?? failure.problem.title ?? "failed to load labels")
            : "Could not reach Kenn Forge";
      },
    });
  }

  $effect(() => {
    if (!labelPickerOpen) return;

    function updatePosition(): void {
      positionLabelPicker();
    }

    window.addEventListener("resize", updatePosition);
    window.addEventListener("scroll", updatePosition, true);
    return () => {
      window.removeEventListener("resize", updatePosition);
      window.removeEventListener("scroll", updatePosition, true);
    };
  });

  function toggleLabel(labelName: string): void {
    if (labelGate.unavailable) return;
    if (pendingLabel !== null) return;
    const requestGeneration = mutationRouteGeneration;
    pendingLabel = labelName;
    labelPickerError = null;
    labelCatalogFailed = false;
    const nextLabels = nextCatalogLabels(labels, labelCatalog, labelName);
    detailStore.setPullLabels(owner, name, number, nextLabels, {
      onFailure: (message) => {
        if (componentDestroyed || requestGeneration !== mutationRouteGeneration) return;
        labelPickerError = message;
      },
      onSettled: () => {
        if (componentDestroyed || requestGeneration !== mutationRouteGeneration) return;
        pendingLabel = null;
      },
    });
  }

  function clearLabels(): void {
    if (labelGate.unavailable) return;
    if (pendingLabel !== null || labels.length === 0) return;
    const requestGeneration = mutationRouteGeneration;
    pendingLabel = CLEAR_LABELS_PENDING;
    labelPickerError = null;
    labelCatalogFailed = false;
    detailStore.setPullLabels(owner, name, number, [], {
      onFailure: (message) => {
        if (componentDestroyed || requestGeneration !== mutationRouteGeneration) return;
        labelPickerError = message;
      },
      onSettled: () => {
        if (componentDestroyed || requestGeneration !== mutationRouteGeneration) return;
        pendingLabel = null;
      },
    });
  }

  function loadUserCandidates(query: string) {
    return executeGeneratedApiRequest("GET pull request user candidates", (client, signal) =>
      providerUsesHostRoute(routeRef)
        ? client.RepositoriesService.getCommentAutocompleteOnHost(
            { ...providerHostRouteParams(routeRef) },
            { trigger: "@", q: query, limit: 25 },
            { signal },
          )
        : client.RepositoriesService.getCommentAutocomplete(
            { ...providerRouteParams(routeRef) },
            { trigger: "@", q: query, limit: 25 },
            { signal },
          ),
    ).pipe(
      retryIdempotentRead,
      Effect.map((data) => data.users ?? []),
      Effect.mapError(
        (failure) =>
          new Error(
            failure._tag === "ApiProblemError"
              ? (failure.problem.detail ?? failure.problem.title ?? "failed to load users")
              : "Could not reach Kenn Forge",
          ),
      ),
    );
  }

  function loadReviewerAccounts() {
    return executeGeneratedApiRequest("GET pull request reviewer accounts", (client, signal) =>
      providerUsesHostRoute(routeRef)
        ? client.PullRequestsService.getPrReviewerAccountsOnHost(
            { ...providerHostRouteParams(routeRef), number },
            { signal },
          )
        : client.PullRequestsService.getPrReviewerAccounts({ ...providerRouteParams(routeRef), number }, { signal }),
    ).pipe(
      retryIdempotentRead,
      Effect.mapError(
        (failure) =>
          new Error(
            failure._tag === "ApiProblemError"
              ? (failure.problem.detail ?? failure.problem.title ?? "Could not load reviewer accounts")
              : "Could not reach Kenn Forge",
          ),
      ),
    );
  }

  function userAvatarURL(username: string): string {
    if (canonicalProvider(provider) !== "github") return "";
    const login = encodeURIComponent(username.trim());
    const host =
      detailStore.getDetail()?.repo?.platform_host ?? detailStore.getDetail()?.platform_host ?? platformHost ?? "";
    if (login === "" || host === "") return "";
    return `https://${host}/${login}.png?size=40`;
  }

  $effect(() => {
    if (!actionMenuOpen) return;
    // An open menu that is not on screen would take the next Escape unseen: this
    // detail stays mounted behind the Files tab, and a merge removes the actions.
    if (!visible || !showActionSurface) {
      closeActionMenu();
      return;
    }
    // The phone workflow menu is a modal, which dismisses itself.
    if (phoneModals && !actionsCollapsed) return;
    return dismissable({
      // A phone modal opened from the menu leaves its markup, but not the menu.
      owners: () => [actionMenuWrapEl, workflowActionControlEl, ...document.querySelectorAll("[data-phone-modal]")],
      dismiss: closeActionMenu,
      escapeFocus: () => actionMenuTriggerEl,
    });
  });

  function isLabelPickerControlTarget(target: Node): boolean {
    if (!(target instanceof Element)) return false;
    return Boolean(target.closest(".label-editor-anchor") || target.closest(".actions-menu-trigger"));
  }

  function onDocumentMousedown(e: MouseEvent): void {
    if (pressedInPhoneModal(e.target)) return;
    const target = e.target as Node;
    if (labelPickerOpen) {
      if (
        !labelPickerPopover?.contains(target) &&
        !labelPickerAnchor?.contains(target) &&
        !isLabelPickerControlTarget(target)
      ) {
        closeLabelPicker();
      }
    }
  }

  // Re-checks the identity at call time (not just at the caller's check)
  // before refetching: refetchDetailForIdentity is fired without an
  // await on its result, so the selection can move on in the interim.
  function refetchDetailForIdentity(identity: WorkspaceItemIdentity): void {
    if (!identityEquals(identity, $state.snapshot(itemIdentity))) return;
    detailStore.refreshDetailOnly(owner, name, number, {
      provider,
      platformHost,
      repositoryKey,
      repoPath,
    });
  }

  // A quick action from this header opens where the user's placement setting
  // says, like an agent launched from it.
  function quickActionLeaf(): WorkspaceRuntimeLaunchLeaf | undefined {
    if (!inlineWorkspace) return undefined;
    return detailSessionLaunchLeaf(inlineWorkspace.surface, settings.getWorkspaceSettings().detail_session_placement);
  }

  function workspaceRequest(identity: WorkspaceItemIdentity, detail: PullDetail): ItemWorkspaceRequest {
    return {
      kind: "pull",
      repo: {
        provider: identity.provider,
        platformHost: detail.platform_host,
        repositoryKey: repositoryKeyFromWire(detail.repo),
        owner: detail.repo_owner,
        name: detail.repo_name,
        repoPath: identity.repoPath,
      },
      number: detail.merge_request.Number,
    };
  }

  // Runs in the workspace this pull request already has, then shows it the way
  // a create does: the inline pane, or the workspace route.
  function runQuickActionInWorkspace(ref: WorkspaceRefLite, action: QuickAction): void {
    const { id: workspaceId, hostKey } = ref;
    closeActionMenu();
    if (hostKey !== undefined) {
      const detail = detailStore.getDetail();
      if (!detail) return;
      const clickedIdentity = $state.snapshot(itemIdentity);
      // A view with no pane beside the item opens the workspace the action
      // ran in once it is known: its machine may replace the linked one.
      const openWorkspace = inlineWorkspace
        ? undefined
        : (workspace: WorkspaceRefLite) => {
            if (componentDestroyed || !identityEquals(clickedIdentity, $state.snapshot(itemIdentity))) return;
            if (onOpenWorkspace) onOpenWorkspace(workspace.id, workspace.hostKey);
            else navigate(workspaceRoute(workspace));
          };
      runLinkedRemoteItemQuickAction(
        runtime,
        clickedIdentity,
        workspaceRequest(clickedIdentity, detail),
        { ...ref, hostKey },
        "pull_request",
        action,
        quickActionLeaf(),
        openWorkspace,
      );
      inlineWorkspace?.revealWorkspace();
      return;
    }
    runWorkspaceQuickAction(runtime, workspaceId, "pull_request", action, hostKey, undefined, quickActionLeaf());
    if (inlineWorkspace) inlineWorkspace.revealWorkspace();
    else if (onOpenWorkspace) onOpenWorkspace(workspaceId, hostKey);
    else navigate(workspaceRoute(ref));
  }

  // A quick action never queues a frontend launch: the server launches the
  // agent and delivers the prompt once the workspace is ready.
  // hostChoice overrides the saved default, for a machine offered when that
  // default cannot take the workspace.
  function createWorkspace(
    launchTargetKey?: string,
    quickAction?: QuickAction,
    hostChoice?: WorkspaceHostChoice,
  ): void {
    if (stalePR || (!hostChoice && workspaceTarget.reason)) return;
    const detail = detailStore.getDetail();
    if (!detail) return;
    const requestIdentity = $state.snapshot(itemIdentity);
    // A create for this item is already in flight somewhere (this
    // instance before a round-trip, or a predecessor before a remount).
    if (isWorkspaceCreatePending(requestIdentity)) return;
    const requestGen = ++wsRequestGen;
    // The identity comparison also covers the microtask gap where props
    // already moved to a new item but the route-reset effect (which bumps
    // the generation) hasn't flushed yet.
    const identityLeft = () =>
      requestGen !== wsRequestGen || !identityEquals(requestIdentity, $state.snapshot(itemIdentity));
    const responseIsStale = () => componentDestroyed || identityLeft();
    const request = workspaceRequest(requestIdentity, detail);

    wsCreating = true;
    beginWorkspaceCreate(requestIdentity, launchTargetKey);
    const hostKey = hostChoice ? hostChoice.hostKey : workspaceTarget.hostKey;
    const program = createItemWorkspace(hostKey, request).pipe(
      Effect.flatMap((data) =>
        Effect.sync(() => {
          if (data?.id && hostKey) {
            // Another machine can return the item's workspace while it is being
            // deleted. It never becomes ready and no deletion event for it
            // reaches this Forge, so it is not linked.
            if (data.status === "deleting" || data.status === "deletion_failed") {
              if (quickAction) {
                runReturnedWorkspaceQuickAction(
                  runtime,
                  { id: data.id, status: data.status },
                  "pull_request",
                  quickAction,
                  hostKey,
                );
              } else if (!responseIsStale()) {
                const label = (hostChoice ? hostChoice.label : workspaceTarget.hostLabel) ?? hostKeyLabel(hostKey);
                const message =
                  data.status === "deletion_failed"
                    ? `Workspace deletion on ${label} failed. Open Workspaces to retry.`
                    : `This pull request's workspace on ${label} is being deleted. Try again once it is gone.`;
                showFlash(message, { tone: "warning" });
              }
              return;
            }
            promoteWorkspaceCreateLaunch(requestIdentity, data.id, hostKey, data.reused ? "existing" : "create");
            // The pane beside the item hosts a workspace on any machine, so a
            // remote one opens there like a local one.
            const createdRef = {
              id: data.id,
              status: data.status ?? "provisioning",
              hostKey,
              hostLabel: hostChoice ? hostChoice.label : workspaceTarget.hostLabel,
            };
            recordWorkspaceCreated(requestIdentity, createdRef);
            inlineWorkspace?.recordCreated(requestIdentity, createdRef);
            if (quickAction) {
              runReturnedWorkspaceQuickAction(
                runtime,
                { id: data.id, status: data.status },
                "pull_request",
                quickAction,
                hostKey,
                quickActionLeaf(),
              );
            }
            if (responseIsStale()) return;
            if (inlineWorkspace) return;
            if (onOpenWorkspace) onOpenWorkspace(data.id, hostKey);
            else navigate(workspaceRoute({ id: data.id, hostKey }));
            return;
          }
          if (data?.id) {
            // Publish the confirmed creation to identity-scoped shared state
            // BEFORE any liveness guard: the workspace exists server-side
            // even when the selection moved on or this component unmounted.
            const createdRef = {
              id: data.id,
              status: data.status ?? "provisioning",
            };
            promoteWorkspaceCreateLaunch(requestIdentity, createdRef.id, undefined);
            recordWorkspaceCreated(requestIdentity, createdRef);
            inlineWorkspace?.recordCreated(requestIdentity, createdRef);
            if (quickAction) {
              runWorkspaceQuickAction(
                runtime,
                createdRef.id,
                "pull_request",
                quickAction,
                undefined,
                undefined,
                quickActionLeaf(),
              );
            }
          }
          if (responseIsStale() || !data?.id) return;
          if (inlineWorkspace) {
            refetchDetailForIdentity(requestIdentity);
          } else if (onOpenWorkspace) {
            // Hosts without an inline controller (phone-like PR routes)
            // decide where a fresh workspace opens; the desktop terminal
            // route is unusable from a phone shell.
            onOpenWorkspace(data.id);
          } else {
            navigate(`/terminal/${data.id}`);
          }
        }),
      ),
      Effect.ensuring(
        Effect.sync(() => {
          endWorkspaceCreate(requestIdentity);
          if (!responseIsStale()) wsCreating = false;
        }),
      ),
    );
    runtime.runCommand(program, {
      operation: "create pull request workspace",
      safeContext: {
        provider: requestIdentity.provider,
        owner: requestIdentity.owner,
        name: requestIdentity.name,
        number: requestIdentity.number,
      },
      onFailure: (failure) => {
        // The default may have gone offline since this page checked it.
        if (!hostChoice && hostKey) workspaceTarget.recheck();
        if (responseIsStale()) return;
        const message =
          failure._tag === "ApiProblemError"
            ? (failure.problem.detail ?? failure.problem.title ?? "failed to create workspace")
            : "Could not reach Kenn Forge";
        showFlash(message, { tone: "danger" });
        if (launchTargetKey || quickAction) reportWorkspaceOpenError(runtime);
      },
    });
  }

  // Task-list checkbox clicks update the body locally for instant
  // feedback, then debounce a PATCH so a flurry of clicks collapses
  // into a single save. Avoids GitHub-style per-click blocking saves.
  // The target (owner/name/number) AND the body to save are captured
  // when scheduling so a route change before the debounce settles can't
  // redirect the save or lose the edit.
  type PendingBodySave = {
    owner: string;
    name: string;
    number: number;
    body: string;
    base: BodyBase | undefined;
    provider: string;
    platformHost?: string | undefined;
    repoPath: string;
    draftKey: string | undefined;
  };
  let bodySaveExecution: AppExecution<void, never> | undefined;
  let pendingBodySave: PendingBodySave | null = null;
  const BODY_SAVE_DEBOUNCE_MS = 400;

  function scheduleBodySave(body: string, base: BodyBase | undefined): void {
    pendingBodySave = {
      owner,
      name,
      number,
      body,
      base,
      provider,
      platformHost,
      repoPath,
      draftKey: prDraftKey(mutationRef, number, "body"),
    };
    bodySaveExecution?.interrupt();
    bodySaveExecution = runtime.runCommand(
      Effect.sleep(`${BODY_SAVE_DEBOUNCE_MS} millis`).pipe(
        Effect.andThen(
          Effect.sync(() => {
            bodySaveExecution = undefined;
            savePendingBody();
          }),
        ),
      ),
      {
        operation: "debounce pull request task body save",
        safeContext: { owner, name, number },
        onFailure: () => {},
      },
    );
  }

  function flushBodySave(): void {
    bodySaveExecution?.interrupt();
    bodySaveExecution = undefined;
    savePendingBody();
  }

  function savePendingBody(): void {
    const target = pendingBodySave;
    pendingBodySave = null;
    if (target === null) return;
    detailStore.savePRBodyInBackground(
      {
        provider: target.provider,
        platformHost: target.platformHost,
        owner: target.owner,
        name: target.name,
        repoPath: target.repoPath,
      },
      target.number,
      target.body,
      target.base,
      () => bodyNoticeShowing(target.draftKey),
    );
  }

  function onBodyClick(event: MouseEvent): void {
    const target = event.target as HTMLElement | null;
    if (!target) return;
    if (target.tagName !== "INPUT") return;
    if ((target as HTMLInputElement).type !== "checkbox") return;
    const raw = target.getAttribute("data-task-index");
    if (raw === null) return;
    if (stalePR || !currentCapabilities().state_mutation || contentGate.unavailable) {
      event.preventDefault();
      return;
    }
    const index = parseInt(raw, 10);
    if (Number.isNaN(index)) return;
    const mr = currentPR();
    if (!mr) return;
    const newBody = toggleTaskListItem(mr.Body, index);
    if (newBody === mr.Body) return;
    // We manage state ourselves; let the visual flip persist via the
    // optimistic store update rather than the browser's default toggle
    // (which would race with our re-render).
    event.preventDefault();
    const base = detailStore.setLocalPRBody(provider, platformHost, owner, name, number, newBody);
    scheduleBodySave(newBody, base);
  }

  // Drag-to-reorder for task-list items. The handle (rendered by the
  // markdown layer as `<span class="task-drag-handle" draggable>`) is
  // the drag source; the enclosing `<li class="task-list-item">` is
  // the drop target. Drop position relative to the target's vertical
  // midpoint decides before/after placement.
  let dragSourceIndex = $state<number | null>(null);
  // The body dragSourceIndex counts tasks in. A refresh during the drag can
  // give that index to another task.
  let dragSourceBody: string | undefined;
  let dropTargetIndex = $state<number | null>(null);
  let dropTargetSide = $state<"before" | "after">("before");

  function findTaskItemIndex(el: HTMLElement | null): number | null {
    let cur: HTMLElement | null = el;
    while (cur) {
      if (cur.classList && cur.classList.contains("task-list-item")) {
        const raw = cur.getAttribute("data-task-index");
        if (raw === null) return null;
        const idx = parseInt(raw, 10);
        return Number.isNaN(idx) ? null : idx;
      }
      cur = cur.parentElement;
    }
    return null;
  }

  function onBodyDragStart(event: DragEvent): void {
    if (stalePR || !currentCapabilities().state_mutation) return;
    const target = event.target as HTMLElement | null;
    if (!target?.classList?.contains("task-drag-handle")) return;
    const raw = target.getAttribute("data-task-index");
    if (raw === null) return;
    const idx = parseInt(raw, 10);
    if (Number.isNaN(idx)) return;
    dragSourceIndex = idx;
    dragSourceBody = currentPR()?.Body;
    if (event.dataTransfer) {
      event.dataTransfer.effectAllowed = "move";
      // Firefox requires a non-empty payload to start a drag.
      event.dataTransfer.setData("text/plain", String(idx));
    }
  }

  function onBodyDragOver(event: DragEvent): void {
    if (dragSourceIndex === null) return;
    const target = event.target as HTMLElement | null;
    const idx = findTaskItemIndex(target);
    if (idx === null) return;
    event.preventDefault(); // allow drop
    if (event.dataTransfer) event.dataTransfer.dropEffect = "move";
    let li: HTMLElement | null = target;
    while (li && !(li.classList && li.classList.contains("task-list-item"))) {
      li = li.parentElement;
    }
    let side: "before" | "after" = "before";
    if (li) {
      const rect = li.getBoundingClientRect();
      side = event.clientY < rect.top + rect.height / 2 ? "before" : "after";
    }
    dropTargetSide = side;
    dropTargetIndex = idx;
    updateDropIndicatorClasses(event.currentTarget as HTMLElement, idx, side);
  }

  function onBodyDragLeave(event: DragEvent): void {
    const related = event.relatedTarget as HTMLElement | null;
    const body = event.currentTarget as HTMLElement;
    if (!related || !body.contains(related)) {
      dropTargetIndex = null;
      clearDropIndicatorClasses(body);
    }
  }

  function updateDropIndicatorClasses(root: HTMLElement, idx: number, side: "before" | "after"): void {
    clearDropIndicatorClasses(root);
    const li = root.querySelector(`.task-list-item--interactive[data-task-index="${idx}"]`);
    if (!li) return;
    li.classList.add(side === "before" ? "task-drop-before" : "task-drop-after");
  }

  function clearDropIndicatorClasses(root: HTMLElement): void {
    root.querySelectorAll(".task-drop-before").forEach((el) => el.classList.remove("task-drop-before"));
    root.querySelectorAll(".task-drop-after").forEach((el) => el.classList.remove("task-drop-after"));
  }

  function onBodyDrop(event: DragEvent): void {
    const body = event.currentTarget as HTMLElement;
    if (dragSourceIndex === null) {
      clearDragState(body);
      return;
    }
    event.preventDefault();
    const from = dragSourceIndex;
    const to = dropTargetIndex;
    const side = dropTargetSide;
    clearDragState(body);
    if (to === null || to === from) return;
    if (stalePR || !currentCapabilities().state_mutation || contentGate.unavailable) return;
    const mr = currentPR();
    if (!mr || mr.Body !== dragSourceBody) return;
    const newBody = moveTaskListItem(mr.Body, from, to, side);
    if (newBody === mr.Body) return;
    const base = detailStore.setLocalPRBody(provider, platformHost, owner, name, number, newBody);
    scheduleBodySave(newBody, base);
  }

  function onBodyDragEnd(event: DragEvent): void {
    clearDragState(event.currentTarget as HTMLElement);
  }

  function clearDragState(root?: HTMLElement | null): void {
    dragSourceIndex = null;
    dropTargetIndex = null;
    dropTargetSide = "before";
    if (root) clearDropIndicatorClasses(root);
  }

  function loadDiffSummaryFiles() {
    return executeGeneratedApiRequest("GET pull request diff summary files", (client, signal) =>
      providerUsesHostRoute(routeRef)
        ? client.PullRequestsService.getPullFilesOnHost(
            { ...providerHostRouteParams(routeRef), number: number },
            { signal },
          )
        : client.PullRequestsService.getPullFiles({ ...providerRouteParams(routeRef), number: number }, { signal }),
    ).pipe(
      retryIdempotentRead,
      Effect.map((data) => new DiffSummaryFilesResult(data.stale ?? true, data.files ?? [])),
      Effect.mapError(
        (failure) =>
          new Error(
            failure._tag === "ApiProblemError"
              ? (failure.problem.detail ?? failure.problem.title ?? "failed to load changed files")
              : "Could not reach Kenn Forge",
          ),
      ),
    );
  }
  // Body-copy feedback is parent-controlled: the kit CopyButton's internal
  // copied state is not observable from CSS, and the reveal-on-hover wrap
  // must keep the button visible for the whole copied window even after
  // the pointer leaves.
  let bodyCopied = $state(false);
  let bodyCopyExecution: AppExecution<void, never> | undefined;
  let bodyCopySeq = 0;

  function copyBody(text: string): void {
    const seq = bodyCopySeq;
    bodyCopyExecution?.interrupt();
    bodyCopyExecution = runtime.runCommand(
      transientClipboardFeedback({
        text,
        write: copyToClipboard,
        isActive: () => !componentDestroyed && seq === bodyCopySeq,
        onCopied: () => {
          bodyCopied = true;
        },
        onExpired: () => {
          bodyCopied = false;
        },
      }),
      {
        operation: "copy pull request body",
        safeContext: { owner, name, number },
        onFailure: () => {},
      },
    );
  }

  $effect(() => {
    // The component is reused across item navigation; the copied feedback
    // (and its pending reset timer) belongs to the item it was copied from.
    void [provider, platformHost, owner, name, number];
    branchCopySeq++;
    branchCopyExecution?.interrupt();
    branchCopyExecution = undefined;
    copiedBranch = null;
    bodyCopySeq++;
    bodyCopyExecution?.interrupt();
    bodyCopyExecution = undefined;
    bodyCopied = false;
  });
</script>

<svelte:document onmousedown={onDocumentMousedown} />

<ConfirmDialog
  open={confirmDiscard !== null}
  title={confirmDiscard === "title" ? "Discard title edit?" : "Discard description edit?"}
  message="This text can't be kept as a draft."
  confirmLabel="Discard"
  tone="danger"
  frameId="discard-pr-edit"
  onCancel={() => {
    confirmDiscard = null;
  }}
  onConfirm={discardUnkept}
/>

{#snippet retryButton()}
  <Button size="sm" onclick={retryDetailLoad}>Retry</Button>
{/snippet}

{#if
  !detailStore.isDetailLoading() &&
  detailStore.getDetailError() !== null &&
  (detailStore.getDetail() === null || detailMismatch)
}
  <ErrorShown
    kind="pr_viewed"
    scope={`${providerItemKey({ provider, platformHost: platformHost ?? "", owner, name, number })}:detail`}
    shown={visible}
  />
{/if}

{#if detailStore.isDetailLoading() && (detailStore.getDetail() === null || (detailMismatch && hideStaleWhileLoading))}
  <div class="state-center"><p class="state-msg">Loading…</p></div>
{:else if
  detailStore.getDetailError() !== null &&
  (detailStore.getDetail() === null || (detailMismatch && hideStaleWhileLoading))
}
  <div class="state-center">
    {#if detailStore.isDetailNotTracked()}
      {#key `${provider}:${platformHost}:${repoPath}#${number}`}
        <!-- Muted, so only a failed add shows in red. -->
        <div class="state-msg">
          <AddRepositoryAction
            ref={{ provider, platformHost, owner, name, repoPath, number, itemType: "pr" }}
            message={detailStore.getDetailError() ?? ""}
            label={`Add ${repoPath}`}
            onResolved={openAddedItem}
            centered
            otherActions={retryButton}
          />
        </div>
      {/key}
    {:else}
      <p class="state-msg state-msg--error">Error: {detailStore.getDetailError()}</p>
      {@render retryButton()}
    {/if}
  </div>
{:else}
  {@const detail = detailStore.getDetail()}
  {@const detailLoadError = detailStore.getDetailError() !== null}
  {#if detail !== null}
    {@const pr = detail.merge_request}
    {@const detailRepositoryKey = repositoryKeyFromWire(detail.repo)}
    {@const capabilities = displayedCapabilities(detail.repo, defaultProviderCapabilities)}
    {@const canUpdateBranch =
      pr.State === "open" &&
      capabilities.update_branch &&
      (repoOperations?.update_branch?.available ||
        pr.MergeableState === "behind" ||
        detailStore.pullBranchUpdate(mutationRef, number) !== undefined)}
    {@const branchBehindBlocksMerge = behindBlocksMerge(pr, mergeQueueTarget !== undefined)}
    {@const canUpdateBranchFromActions = canUpdateBranch && !branchBehindBlocksMerge}
    {@const canReadyAction = pr.State === "open" && pr.IsDraft && capabilities.ready_for_review}
    {@const canDraftAction = pr.State === "open" && !pr.IsDraft && capabilities.draft_mutation}
    {@const canApproveAction = pr.State === "open" && capabilities.review_mutation}
    {@const canWorkflowsAction =
      pr.State === "open" &&
      capabilities.workflow_approval &&
      workflowApproval?.checked === true &&
      workflowApproval.required === true}
    {@const canMergeAction = offersMerge(pr, capabilities)}
    {@const canCloseAction = pr.State === "open" && capabilities.state_mutation}
    {@const canReopenAction = pr.State === "closed" && capabilities.state_mutation}
    {@const lockedSupported = supportsLocked(
      detail.repo?.provider ?? provider,
      detail.repo?.platform_host ?? detail.platform_host,
      detail.repo?.owner ?? owner,
      detail.repo?.name ?? name,
    )}
    <div class="pull-detail-wrap">
      {#if detailLoadError}
        <div class="detail-load-error" data-testid="detail-load-error">
          {#if detailStore.isDetailNotTracked()}
            {#if !detailMismatch}
              <div>Couldn't refresh this pull request. Showing previously loaded content.</div>
            {/if}
            {#key `${provider}:${platformHost}:${repoPath}#${number}`}
              <AddRepositoryAction
                ref={{ provider, platformHost, owner, name, repoPath, number, itemType: "pr" }}
                message={
                  detailMismatch
                    ? `Couldn't load this pull request: ${detailStore.getDetailError()}`
                    : (detailStore.getDetailError() ?? "")
                }
                label={`Add ${repoPath}`}
                onResolved={openAddedItem}
                otherActions={retryButton}
              />
            {/key}
          {:else}
            {detailMismatch
              ? "Couldn't load this pull request:"
              : "Couldn't refresh this pull request. Showing previously loaded content:"}
            {detailStore.getDetailError()}
            {@render retryButton()}
          {/if}
        </div>
      {/if}
      {#if !hideTabs}
        <div class="detail-tabs">
          <Tabs
            tabs={detailTabs}
            value={activeTab}
            ariaLabel="Pull request detail"
            onchange={(id) => {
              activeTab = id === "files" ? "files" : "conversation";
            }}
          >
            {#snippet tab(item)}
              {item.label}
              {#if item.id === "files"}
                {#if pr.Additions > 0}
                  <span class="files-stat files-stat--add">+{pr.Additions}</span>
                {/if}
                {#if pr.Deletions > 0}
                  <span class="files-stat files-stat--del">-{pr.Deletions}</span>
                {/if}
              {/if}
            {/snippet}
          </Tabs>
        </div>
      {/if}
      {#if !hideTabs && activeTab === "files"}
        <DiffFilesLayout
          {provider}
          {platformHost}
          itemURL={pr.URL}
          {owner}
          {name}
          {repoPath}
          {number}
          repositoryKey={detailRepositoryKey}
          diffHeadSHA={detail.diff_head_sha}
          currentHeadSHA={pr.State === "open" ? detail.platform_head_sha : undefined}
          {capabilities}
          operations={repoOperations}
          reviewThreads={reviewThreadsFromEvents(detail.events)}
        />
      {:else}
        <ScrollBox
          label="Pull request conversation"
          bind:viewport={pullDetailScroller}
          onscroll={handlePullDetailScroll}
        >
          <div class="pull-detail">
            <div
              class="pull-detail-content"
              class:pull-detail-content--has-compact-actions={showActionSurface}
              class:pull-detail-content--actions-menu={actionsCollapsed}
            >
              {#if detailStore.isDetailSyncing() && !manualRefreshPending}
                <!-- Sits in the padding above the content's top-right corner so it never reflows the header. -->
                <span class="sync-indicator" title="Syncing from GitHub">
                  <Spinner size={10} label="Syncing from GitHub" />
                </span>
              {/if}
              {#snippet labelActionButton(iconSize = 16)}
                <Button
                  class="btn--labels"
                  label="Labels"
                  shortLabel="Labels"
                  size="sm"
                  surface="soft"
                  tone="neutral"
                  disabled={stalePR || labelGate.unavailable}
                  title={labelGate.unavailable ? labelGate.reason : undefined}
                  onclick={openLabelPicker}
                >
                  <TagsIcon size={iconSize} aria-hidden="true" />
                </Button>
              {/snippet}

              {#if credentialNotice}
                <CredentialNotice
                  host={credentialHost}
                  message="Merging, reviewing, and commenting need your GitHub account."
                  onReady={retryDetailLoad}
                />
              {/if}
              <!-- Header -->
              <div class="detail-header">
                {#if editingTitle}
                  <div class="title-edit">
                    <!-- svelte-ignore a11y_autofocus -->
                    <input
                      type="text"
                      class="title-edit-input"
                      bind:value={titleDraft}
                      oninput={(event) =>
                        writePRDraft(prDraftKey(mutationRef, number, "title"), event.currentTarget.value)
                      }
                      onkeydown={onTitleKeydown}
                      disabled={savingTitle}
                      autofocus
                    />
                    <button
                      class="title-edit-save"
                      onclick={saveTitle}
                      disabled={savingTitle || !titleDraft.trim() || contentGate.unavailable}
                      title={contentGate.unavailable ? contentGate.reason : undefined}
                    >
                      {savingTitle ? "Saving..." : "Save"}
                    </button>
                    <button class="title-edit-cancel" onclick={cancelEditTitle} disabled={savingTitle}>Cancel</button>
                    {#if storedTitle !== undefined}
                      <button class="title-edit-cancel" onclick={discardTitle} disabled={savingTitle}>Discard</button>
                    {/if}
                  </div>
                {:else if capabilities.state_mutation}
                  <div class="title-line">
                    <h2 class="detail-title">{pr.Title}</h2>
                    {#if !stalePR}
                      <button
                        class="edit-title-btn"
                        onclick={startEditTitle}
                        disabled={contentGate.unavailable || titleSending}
                        title={contentGate.unavailable ? contentGate.reason : undefined}
                      >
                        Edit
                      </button>
                    {/if}
                    {#if !stalePR}
                      <button class="star-btn" onclick={handleStarClick} title={pr.Starred ? "Unstar" : "Star"}>
                        {#if pr.Starred}
                          <svg
                            class="star-detail-icon star-detail-icon--active"
                            width="16"
                            height="16"
                            viewBox="0 0 16 16"
                            fill="currentColor"
                          >
                            <path
                              d="M8 .25a.75.75 0 01.673.418l1.882 3.815 4.21.612a.75.75 0 01.416 1.279l-3.046 2.97.719 4.192a.75.75 0 01-1.088.791L8 12.347l-3.766 1.98a.75.75 0 01-1.088-.79l.72-4.194L.818 6.374a.75.75 0 01.416-1.28l4.21-.611L7.327.668A.75.75 0 018 .25z"
                            />
                          </svg>
                        {:else}
                          <svg class="star-detail-icon" width="16" height="16" viewBox="0 0 16 16" fill="currentColor">
                            <path
                              d="M8 .25a.75.75 0 01.673.418l1.882 3.815 4.21.612a.75.75 0 01.416 1.279l-3.046 2.97.719 4.192a.75.75 0 01-1.088.791L8 12.347l-3.766 1.98a.75.75 0 01-1.088-.79l.72-4.194L.818 6.374a.75.75 0 01.416-1.28l4.21-.611L7.327.668A.75.75 0 018 .25zm0 2.445L6.615 5.5a.75.75 0 01-.564.41l-3.097.45 2.24 2.184a.75.75 0 01.216.664l-.528 3.084 2.769-1.456a.75.75 0 01.698 0l2.77 1.456-.53-3.084a.75.75 0 01.216-.664l2.24-2.183-3.096-.45a.75.75 0 01-.564-.41L8 2.694z"
                            />
                          </svg>
                        {/if}
                      </button>
                    {/if}
                    <a class="gh-link" href={pr.URL} target="_blank" rel="noopener noreferrer" title="Open on GitHub">
                      <svg width="14" height="14" viewBox="0 0 16 16" fill="none" xmlns="http://www.w3.org/2000/svg">
                        <path
                          d="M6 3H3a1 1 0 0 0-1 1v9a1 1 0 0 0 1 1h9a1 1 0 0 0 1-1v-3"
                          stroke="currentColor"
                          stroke-width="1.5"
                          stroke-linecap="round"
                        />
                        <path
                          d="M10 2h4v4"
                          stroke="currentColor"
                          stroke-width="1.5"
                          stroke-linecap="round"
                          stroke-linejoin="round"
                        />
                        <path d="M8 8L14 2" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" />
                      </svg>
                    </a>
                  </div>
                {/if}
              </div>

              <!-- Meta row -->
              <div class="meta-row">
                <span class="meta-item">
                  {detail.repo_owner}/{detail.repo_name}<RepoPrivateIcon isPrivate={detail.repo.private} />
                </span>
                <span class="meta-sep">·</span>
                <CopyItemNumber kind="pull" number={pr.Number} url={pr.URL} />
                <span class="meta-sep">·</span>
                <span class="meta-item">{authorName(pr, detail.repo)}</span>
                <span class="meta-sep">·</span>
                <span class="meta-item">{formatRelativeTime(pr.CreatedAt)}</span>
                {#if pr.HeadBranch}
                  <span class="meta-sep meta-sep--branch">·</span>
                  <span class="meta-branch">
                    <span
                      role="button"
                      tabindex="0"
                      class="branch-name-btn branch-name-btn--head"
                      class:branch-name-btn--copied={copiedBranch === pr.HeadBranch}
                      title={copiedBranch === pr.HeadBranch ? "Copied!" : "Click to copy"}
                      onclick={() => copyBranch(pr.HeadBranch)}
                      onkeydown={(event) => onBranchCopyKeydown(event, pr.HeadBranch)}
                    >
                      <svg class="branch-icon" width="12" height="12" viewBox="0 0 16 16" fill="currentColor">
                        <path
                          d="M11.75 2.5a.75.75 0 100 1.5.75.75 0 000-1.5zm-2.25.75a2.25 2.25 0 113 2.122V6c0 .73-.593 1.322-1.325 1.322H9.457A4.377 4.377 0 006.5 8.579V11.128a2.251 2.251 0 11-1.5 0V4.872a2.251 2.251 0 111.5 0v1.836A5.877 5.877 0 0111.175 5.5h.075V5.372A2.25 2.25 0 019.5 3.25zM4.75 12a.75.75 0 100 1.5.75.75 0 000-1.5zM4 3.25a.75.75 0 111.5 0 .75.75 0 01-1.5 0z"
                        />
                      </svg>
                      {pr.HeadBranch}
                    </span><span class="branch-target">
                      &#8288;
                      <span class="branch-arrow">&rarr;</span>
                      <button
                        class="branch-name-btn"
                        class:branch-name-btn--copied={copiedBranch === pr.BaseBranch}
                        title={copiedBranch === pr.BaseBranch ? "Copied!" : "Click to copy"}
                        onclick={() => copyBranch(pr.BaseBranch)}
                      >
                        {pr.BaseBranch}
                      </button>
                    </span>
                  </span>
                {/if}
              </div>

              <div class="chips-row">
                {#if !(pr.IsLocked && lockedSupported)}
                  {@const stateLabel = visiblePRStateLabel(pr, mergeQueueEntry !== undefined)}
                  {@const visibleState = visiblePRState(pr, mergeQueueEntry !== undefined)}
                  <Chip
                    size="sm"
                    tone={
                      visibleState === "merged"
                        ? "merged"
                        : visibleState === "closed"
                          ? "danger"
                          : visibleState === "draft" || visibleState === "queued"
                            ? "warning"
                            : "success"
                    }
                  >
                    {stateLabel}
                  </Chip>
                {/if}
                {#if pr.IsLocked && lockedSupported}
                  <Chip size="sm" tone="warning" title="This pull request is locked">Locked</Chip>
                {/if}
                <CIStatus
                  status={pr.CIStatus}
                  checksJSON={pr.CIChecksJSON}
                  detailLoaded={detailStore.getDetailLoaded()}
                  detailSyncing={detailStore.isDetailSyncing()}
                  {owner}
                  {name}
                  number={pr.Number}
                  prKey={pr.PlatformExternalID}
                  expanded={expandedPanel === "ci"}
                  ontoggle={(next) => {
                    expandedPanel = next ? "ci" : null;
                  }}
                  showPanel={false}
                />
                {#if detail.workspace || hasProviderReviews(detail.events)}
                  <Chip
                    size="sm"
                    interactive={true}
                    tone="neutral"
                    dataTestid="roborev-chip"
                    onclick={() => {
                      expandedPanel = expandedPanel === "roborev" ? null : "roborev";
                    }}
                    title={expandedPanel === "roborev" ? "Hide Roborev reviews" : "Show Roborev reviews"}
                    expanded={expandedPanel === "roborev"}
                  >
                    Roborev
                    {#snippet trailing()}
                      <ChevronDownIcon
                        class={["chip-chevron", expandedPanel === "roborev" && "chip-chevron--open"]
                          .filter(Boolean)
                          .join(" ")}
                        size={12}
                        strokeWidth={2.4}
                        aria-hidden="true"
                      />
                    {/snippet}
                  </Chip>
                {/if}
                <MergeWarningsChip
                  warnings={mergeWarningEntries(pr, mergeState, detail.warnings, stalePR)}
                  pullURL={pr.URL}
                  providerLabel={providerDisplayLabel(detail.repo?.provider ?? provider)}
                  expanded={expandedPanel === "merge"}
                  ontoggle={(next) => {
                    expandedPanel = next ? "merge" : null;
                  }}
                />
                <MergeQueueChip
                  entry={detail.merge_queue}
                  removal={detail.merge_queue_removal}
                  {provider}
                  {platformHost}
                  {repoPath}
                  {number}
                  baseBranch={pr.BaseBranch}
                  pullURL={pr.URL}
                  expanded={expandedPanel === "queue"}
                  ontoggle={(next) => {
                    expandedPanel = next ? "queue" : null;
                  }}
                  onmembernavigate={(ref) => {
                    keepExpandedPanelOnRouteChange = "queue";
                    expandedPanel = "queue";
                    return onStackMemberNavigate?.(ref);
                  }}
                />
                <StackStatus
                  {owner}
                  {name}
                  {number}
                  {provider}
                  {platformHost}
                  {repoPath}
                  initialStack={detail.stack ?? null}
                  expanded={expandedPanel === "stack"}
                  ontoggle={(next) => {
                    expandedPanel = next ? "stack" : null;
                  }}
                  onmembernavigate={(ref) => {
                    keepExpandedPanelOnRouteChange = "stack";
                    expandedPanel = "stack";
                    return onStackMemberNavigate?.(ref);
                  }}
                />
                {#if pr.ReviewDecision && (pr.State === "open" || !reviewIsRequired(pr))}
                  <ReviewDecisionChip repo={detail.repo} decision={pr.ReviewDecision} events={detail.events} />
                {/if}
                {#if pr.Additions > 0 || pr.Deletions > 0}
                  <DiffSummaryChip
                    additions={pr.Additions}
                    deletions={pr.Deletions}
                    summaryKey={buildDiffSummaryKey(owner, name, number, detail, pr)}
                    loadFiles={loadDiffSummaryFiles}
                  />
                {/if}
                <PRSizeSparkline
                  history={pr.diff_size_history}
                  currentHead={pr.platform_head_sha}
                  currentBase={pr.platform_base_sha ?? ""}
                />
                {#if hasWorktreeLinks}
                  <Chip size="sm" tone="workspace">Worktree</Chip>
                {/if}
                <LabelRow {labels} />
                {#if capabilities.read_labels && capabilities.label_mutation}
                  <div class="label-editor-anchor label-editor-anchor--inline">
                    {@render labelActionButton()}
                  </div>
                {/if}
                {#key mutationRouteGeneration}
                  <UserListEditor
                    label="Assignees"
                    users={prAssignees}
                    canEdit={capabilities.assignee_mutation}
                    disabled={stalePR || assigneeGate.unavailable}
                    disabledReason={assigneeGate.unavailable ? assigneeGate.reason : undefined}
                    loadCandidates={loadUserCandidates}
                    avatarUrlForUser={userAvatarURL}
                    onchange={(next, callbacks) => detailStore.setPullAssignees(owner, name, number, next, callbacks)}
                  >
                    {#snippet icon()}
                      <UsersIcon size={12} aria-hidden="true" />
                    {/snippet}
                  </UserListEditor>
                {/key}
                {#key `${provider}:${platformHost}:${owner}:${name}:${number}`}
                  <UserListEditor
                    label="Reviewers"
                    loadAccounts={
                      canonicalProvider(provider) === "bitbucket" &&
                      (platformHost ?? "bitbucket.org") === "bitbucket.org"
                        ? loadReviewerAccounts
                        : undefined
                    }
                    users={prReviewers}
                    canEdit={capabilities.reviewer_mutation}
                    disabled={stalePR || reviewerGate.unavailable}
                    disabledReason={reviewerGate.unavailable ? reviewerGate.reason : undefined}
                    loadCandidates={loadUserCandidates}
                    avatarUrlForUser={userAvatarURL}
                    onchange={(next, callbacks) => detailStore.setPullReviewers(owner, name, number, next, callbacks)}
                  >
                    {#snippet icon()}
                      <UserCheckIcon size={12} aria-hidden="true" />
                    {/snippet}
                  </UserListEditor>
                {/key}
                <UserListEditor
                  label="Team reviewers"
                  users={prTeamReviewers}
                  canEdit={false}
                  loadCandidates={loadUserCandidates}
                  onchange={() => {}}
                >
                  {#snippet icon()}
                    <UserCheckIcon size={12} aria-hidden="true" />
                  {/snippet}
                </UserListEditor>
                {#if labelPickerOpen}
                  {#snippet labelPicker()}
                    <LabelPicker
                      catalogLabels={labelCatalog}
                      selectedLabels={labels}
                      syncing={labelCatalogSyncing}
                      {pendingLabel}
                      error={labelPickerError}
                      autofocusFilter={labelPickerAutofocusFilter}
                      disabled={labelGate.unavailable}
                      disabledReason={labelGate.unavailable ? labelGate.reason : undefined}
                      ontoggle={toggleLabel}
                      onclear={clearLabels}
                      onclose={closeLabelPicker}
                      onretry={labelCatalogFailed ? () => openLabelPicker() : undefined}
                    />
                  {/snippet}
                  {#if phoneModals}
                    <PickerModal ariaLabel="Edit labels" onclose={closeLabelPicker}>
                      {@render labelPicker()}
                    </PickerModal>
                  {:else}
                    <!-- Escape precedence: a non-empty filter claims Escape to clear itself
                 (kit SearchInput stops propagation); only an empty-field Escape
                 bubbles here and dismisses the picker. -->
                    <div
                      class="label-editor-popover"
                      style={labelPickerStyle}
                      bind:this={labelPickerPopover}
                      role="presentation"
                      onkeydown={(event) => {
                        if (event.key === "Escape") {
                          event.stopPropagation();
                          closeLabelPicker();
                        }
                      }}
                    >
                      {@render labelPicker()}
                    </div>
                  {/if}
                {/if}
                <CIStatus
                  status={pr.CIStatus}
                  checksJSON={pr.CIChecksJSON}
                  detailLoaded={detailStore.getDetailLoaded()}
                  detailSyncing={detailStore.isDetailSyncing()}
                  {owner}
                  {name}
                  number={pr.Number}
                  prKey={pr.PlatformExternalID}
                  expanded={expandedPanel === "ci"}
                  showButton={false}
                  fixPullRequest={{
                    owner,
                    name,
                    number: pr.Number,
                    url: pr.URL,
                    headBranch: pr.HeadBranch,
                    headRepoCloneURL: pr.HeadRepoCloneURL,
                    headSha: pr.platform_head_sha ?? "",
                  }}
                />
                {#if expandedPanel === "roborev"}
                  <PRReviewTimeline
                    timeline={roborevTimeline}
                    events={detail.events}
                    headSha={detail.platform_head_sha}
                    workspaceId={detail.workspace?.status === "ready" ? detail.workspace.id : null}
                    workspacePending={detail.workspace != null && detail.workspace.status !== "ready"}
                    onRefresh={refreshDetail}
                  />
                {/if}
              </div>

              {#snippet updateBranchAction(compactLabels = false)}
                {@const gate = operationGate(repoOperations?.update_branch)}
                {@const phase = detailStore.pullBranchUpdate(mutationRef, number)}
                <Button
                  size="sm"
                  surface="soft"
                  disabled={
                    stalePR || headActionsBlocked || gate.unavailable || !latestPlatformHeadSha || phase !== undefined
                  }
                  title={
                    gate.unavailable
                      ? gate.reason
                      : phase
                        ? "Refresh to check progress. If the head does not change, check the pull request on the provider."
                        : "Merge the latest base branch into this branch"
                  }
                  label={
                    phase === "submitting"
                      ? "Updating…"
                      : phase === "requested"
                        ? "Update requested"
                        : phase === "uncertain"
                          ? "Check provider"
                          : "Update branch"
                  }
                  onclick={() => {
                    closeActionMenu();
                    detailStore.updatePullBranch(mutationRef, number, latestPlatformHeadSha);
                  }}
                >
                  <RefreshCwIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                </Button>
              {/snippet}

              {#snippet readyAction(compactLabels = false)}
                {@const readyGate = operationGate(repoOperations?.mark_ready_for_review)}
                <ReadyForReviewButton
                  {owner}
                  {name}
                  {number}
                  {provider}
                  {platformHost}
                  {repoPath}
                  size="sm"
                  compactLabel={compactLabels}
                  disabled={stalePR || readyGate.unavailable}
                  title={readyGate.unavailable ? readyGate.reason : undefined}
                  oncompleted={closeActionMenu}
                />
              {/snippet}

              {#snippet approveAction(compactLabels = false)}
                {@const approveGate = operationGate(repoOperations?.submit_review)}
                <ApproveButton
                  {owner}
                  {name}
                  {number}
                  {provider}
                  {platformHost}
                  repositoryKey={mutationRef.repositoryKey}
                  {repoPath}
                  size="sm"
                  disabled={stalePR || headActionsBlocked || approveGate.unavailable}
                  expectedHeadSha={detailHeadSha}
                  platformHeadSha={latestPlatformHeadSha}
                  requireHeadPin={capabilities.mutation_head_binding}
                  supportedReviewActions={capabilities.supported_review_actions ?? []}
                  routeGeneration={mutationRouteGeneration}
                  title={approveGate.unavailable ? approveGate.reason : undefined}
                  onheadconflict={handleHeadConflict}
                />
              {/snippet}

              {#snippet workflowsAction(compactLabels = false)}
                {@const workflowGate = operationGate(repoOperations?.approve_workflow)}
                <ApproveWorkflowsButton
                  {owner}
                  {name}
                  {number}
                  {provider}
                  {platformHost}
                  {repoPath}
                  count={workflowApproval?.count ?? 0}
                  size="sm"
                  compactLabel={compactLabels}
                  disabled={stalePR || workflowGate.unavailable}
                  title={workflowGate.unavailable ? workflowGate.reason : undefined}
                  oncompleted={closeActionMenu}
                />
              {/snippet}

              {#snippet mergeAction(compactLabels = false)}
                {@const mergeOp = repoOperations?.merge_pr}
                {#if mergePending}
                  {@const pendingLabel = mergeQueueEntry
                    ? "Removing from merge queue"
                    : autoMergeWaitingBeyondCI
                      ? "Cancelling auto-merge"
                      : deferredMergePending
                        ? "Cancelling queued merge"
                        : mergeQueueTarget
                          ? "Adding to merge queue"
                          : "Merging"}
                  <Button
                    class="btn--merge"
                    disabled
                    tone="success"
                    surface="soft"
                    size="sm"
                    label={
                      mergeQueueEntry
                        ? "Removing"
                        : deferredMergePending
                          ? "Cancelling"
                          : mergeQueueTarget
                            ? "Adding"
                            : "Merging"
                    }
                    ariaLabel={pendingLabel}
                  >
                    <Spinner size={14} label={pendingLabel} />
                  </Button>
                {:else if
                  repoSettings &&
                  hasEnabledMergeMethod(repoSettings) &&
                  (mergeOp !== undefined || (capabilities.merge_mutation && repoSettings.viewerCanMerge))
                }
                  {@const mergeSettings = effectiveMergeSettings(
                    repoSettings,
                    detailStore.getDetail()?.disallowed_merge_methods,
                  )}
                  {@const mergeButton = mergeButtonPresentation(mergeSettings)}
                  {@const mergeTitle = mergeQueueEntry
                    ? mergeQueueEntryDescription(mergeQueueEntry)
                    : stateConflict && !deferredMergePending
                      ? "Refresh and re-review the pull request before merging"
                      : (mergeBlockedReason(pr) ??
                        (deferredMergePending ? autoMergeCancelTitle(autoMergeEnabled, autoMergeEnabledBy) : ""))}
                  <Button
                    class={
                      mergeQueueEntry
                        ? "btn--merge btn--merge-in-queue"
                        : deferredMergePending
                          ? "btn--merge btn--merge-queued"
                          : "btn--merge"
                    }
                    disabled={
                      stalePR ||
                      !repoSettingsValidated ||
                      (mergeQueueEntry !== undefined && !capabilities.merge_queue_mutation) ||
                      (!mergeQueueEntry && !deferredMergePending && newMergeBlocked(pr))
                    }
                    title={mergeTitle}
                    onclick={() => {
                      if (stalePR || !repoSettingsValidated) return;
                      if (mergeQueueEntry) {
                        if (capabilities.merge_queue_mutation) confirmDequeue = true;
                        return;
                      }
                      if (deferredMergePending) {
                        detailStore.cancelDeferredMerge(mutationRef, number);
                        return;
                      }
                      if (newMergeBlocked(pr)) return;
                      runOpenMerge(buildOpenMergeInput(pr, capabilities));
                    }}
                    tone="success"
                    surface={mergeQueueEntry || deferredMergePending ? "soft" : "solid"}
                    size="sm"
                    ariaLabel={mergeButtonAriaLabel(mergeButton, compactLabels)}
                    label={compactLabels ? mergeButton.shortLabel : mergeButton.label}
                  >
                    {#if mergeButton.icon === "deferred"}
                      <ClockIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                    {:else if mergeButton.icon === "queue"}
                      <ListOrderedIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                    {:else}
                      <GitMergeIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                    {/if}
                    {#snippet trailing()}
                      {#if mergeButton.count}
                        <Chip size="sm">{mergeButton.count}</Chip>
                      {/if}
                      {#if mergeButton.hasMenu}
                        <ChevronDownIcon size="13" strokeWidth="2.2" aria-hidden="true" />
                      {/if}
                    {/snippet}
                  </Button>
                {/if}
              {/snippet}

              {#snippet draftAction()}
                {@const draftGate = operationGate(repoOperations?.mark_draft)}
                <Button
                  class="btn--draft"
                  disabled={stateSubmitting !== null || stalePR || draftGate.unavailable}
                  title={draftGate.unavailable ? draftGate.reason : undefined}
                  onclick={() => {
                    if (stalePR || draftGate.unavailable) return;
                    closeActionMenu();
                    handleStateChange("draft");
                  }}
                  surface="soft"
                  size="sm"
                  label={stateSubmitting === "draft" ? "Converting..." : "Convert to draft"}
                >
                  <FilePenIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                </Button>
              {/snippet}

              {#snippet closeAction(compactLabels = false)}
                {@const closeGate = operationGate(repoOperations?.close_pr)}
                <Button
                  class="btn--close"
                  disabled={stateSubmitting !== null || stalePR || closeGate.unavailable}
                  title={closeGate.unavailable ? closeGate.reason : undefined}
                  onclick={() => {
                    if (stalePR || closeGate.unavailable) return;
                    closeActionMenu();
                    handleStateChange("closed");
                  }}
                  tone="danger"
                  surface="outline"
                  size="sm"
                  label={stateSubmitting === "closed" ? "Closing..." : "Close"}
                >
                  <XIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                </Button>
              {/snippet}

              {#snippet reopenAction(compactLabels = false)}
                {@const reopenGate = operationGate(repoOperations?.reopen_pr)}
                <Button
                  class="btn--reopen"
                  disabled={stateSubmitting !== null || stalePR || reopenGate.unavailable}
                  title={reopenGate.unavailable ? reopenGate.reason : undefined}
                  onclick={() => {
                    if (stalePR || reopenGate.unavailable) return;
                    closeActionMenu();
                    handleStateChange("open");
                  }}
                  tone="success"
                  surface="solid"
                  size="sm"
                  label={stateSubmitting === "open" ? "Reopening..." : "Reopen"}
                >
                  <RefreshCwIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                </Button>
              {/snippet}

              {#snippet primaryActionButtons(compactLabels = false)}
                {#if canUpdateBranchFromActions}{@render updateBranchAction(compactLabels)}{/if}
                {#if canReadyAction}{@render readyAction(compactLabels)}{/if}
                {#if canApproveAction}{@render approveAction(compactLabels)}{/if}
                {#if canWorkflowsAction}{@render workflowsAction(compactLabels)}{/if}
                {#if canMergeAction}{@render mergeAction(compactLabels)}{/if}
                <!-- Draft leaves the compact row first so Create Workspace keeps its
             place in narrow drawers; the command palette still converts. -->
                {#if canDraftAction && !compactLabels}{@render draftAction()}{/if}
                {#if canCloseAction}{@render closeAction(compactLabels)}{/if}
                {#if canReopenAction}{@render reopenAction(compactLabels)}{/if}
              {/snippet}

              {#snippet workspaceActionButton(compactLabels = false)}
                {#if workspace}
                  {#if inlineWorkspace}
                    <WorkspaceCreateSplitButton
                      label="Focus Terminal"
                      size="sm"
                      launchTargets={
                        workspace.hostKey === undefined
                          ? settings.getLaunchTargets()
                          : (inlineWorkspace.launchTargets() ?? [])
                      }
                      quickActionTargets={
                        workspace.hostKey === undefined || inlineWorkspace.launchTargets() != null
                          ? settings.getLaunchTargets()
                          : undefined
                      }
                      disabled={stalePR || workspaceDeletionLifecycle}
                      launchBusy={inlineWorkspace.sessionLaunching()}
                      onCreate={(targetKey) => {
                        closeActionMenu();
                        if (targetKey !== undefined) inlineWorkspace.launchSession(targetKey);
                      }}
                      quickActions={settings.getQuickActions()}
                      remoteHost={workspace.hostKey !== undefined}
                      onQuickAction={(action) => runQuickActionInWorkspace(workspace, action)}
                    >
                      {#snippet primary()}
                        <Button
                          class="btn--workspace create-primary"
                          disabled={stalePR || workspaceDeletionLifecycle}
                          onclick={() => {
                            if (stalePR || workspaceDeletionLifecycle) return;
                            closeActionMenu();
                            inlineWorkspace.focusTerminal();
                          }}
                          tone="info"
                          surface="soft"
                          size="sm"
                          ariaLabel={compactLabels ? "Focus Terminal" : undefined}
                          label={compactLabels ? "Terminal" : "Focus Terminal"}
                        >
                          <MonitorUpIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                        </Button>
                      {/snippet}
                    </WorkspaceCreateSplitButton>
                    <Button
                      class="btn--workspace-secondary"
                      disabled={stalePR}
                      onclick={() => {
                        if (stalePR) return;
                        closeActionMenu();
                        if (workspaceDeletionLifecycle) {
                          navigate("/workspaces");
                        } else {
                          inlineWorkspace.openInWorkspaces(workspace);
                        }
                      }}
                      tone="neutral"
                      surface="soft"
                      size="sm"
                      ariaLabel={
                        compactLabels
                          ? workspaceDeletionLifecycle
                            ? "View in Workspaces"
                            : "Open in Workspaces"
                          : undefined
                      }
                      label={
                        workspaceDeletionLifecycle
                          ? compactLabels
                            ? "Workspaces"
                            : "View in Workspaces"
                          : compactLabels
                            ? "Workspaces"
                            : "Open in Workspaces"
                      }
                    >
                      <ExternalLinkIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                    </Button>
                  {:else}
                    <!-- No hosted view here to launch a session in, so only quick
                 actions, which the server runs. -->
                    <WorkspaceCreateSplitButton
                      label="Open Workspace"
                      size="sm"
                      launchTargets={settings.getLaunchTargets()}
                      disabled={stalePR || workspaceDeletionLifecycle}
                      quickActions={settings.getQuickActions()}
                      remoteHost={workspace.hostKey !== undefined}
                      onQuickAction={(action) => runQuickActionInWorkspace(workspace, action)}
                    >
                      {#snippet primary()}
                        <Button
                          class="btn--workspace create-primary"
                          disabled={stalePR}
                          onclick={() => {
                            if (stalePR) return;
                            closeActionMenu();
                            if (workspaceDeletionLifecycle) {
                              if (onViewWorkspaces) onViewWorkspaces();
                              else navigate("/workspaces");
                            } else if (onOpenWorkspace) {
                              onOpenWorkspace(workspace.id, workspace.hostKey);
                            } else {
                              navigate(workspaceRoute(workspace));
                            }
                          }}
                          tone="info"
                          surface="soft"
                          size="sm"
                          ariaLabel={
                            compactLabels
                              ? workspaceDeletionLifecycle
                                ? "View in Workspaces"
                                : "Open Workspace"
                              : undefined
                          }
                          label={
                            workspaceDeletionLifecycle
                              ? compactLabels
                                ? "Workspaces"
                                : "View in Workspaces"
                              : compactLabels
                                ? "Workspace"
                                : "Open Workspace"
                          }
                        >
                          <MonitorUpIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                        </Button>
                      {/snippet}
                    </WorkspaceCreateSplitButton>
                  {/if}
                {:else}
                  <WorkspaceCreateSplitButton
                    label="Create Workspace"
                    busyLabel="Creating..."
                    size="sm"
                    launchTargets={settings.getLaunchTargets()}
                    busy={wsCreateBlocked}
                    disabled={stalePR || fleetLookupPending || workspaceTarget.reason !== ""}
                    disabledReason={
                      stalePR
                        ? "Refresh details before creating a workspace."
                        : fleetLookupPending
                          ? "Checking other machines for a workspace."
                          : workspaceTarget.reason || workspaceTarget.hint || createWorkspaceTitle
                    }
                    descriptionId={createWorkspaceDescriptionId}
                    onCreate={(targetKey) => createWorkspace(targetKey)}
                    quickActions={settings.getQuickActions()}
                    onQuickAction={(action) => createWorkspace(undefined, action)}
                    remoteHost={workspaceTarget.hostKey !== undefined}
                  />
                  {#if !stalePR && workspaceTarget.alternatives.length > 0}
                    <WorkspaceHostAlternatives
                      reason={workspaceTarget.reason}
                      choices={workspaceTarget.alternatives}
                      disabled={wsCreateBlocked || fleetLookupPending}
                      onChoose={(choice) => createWorkspace(undefined, undefined, choice)}
                    />
                  {/if}
                {/if}
              {/snippet}
              {#snippet workflowActionsMenu(presentation: "inline" | "floating" | "modal")}
                <section
                  class={[
                    "workflow-actions-menu",
                    {
                      "actions-menu-popover workflow-actions-menu--floating": presentation === "floating",
                      "workflow-actions-menu--modal": presentation === "modal",
                    },
                  ]}
                  aria-label={workflowProviderLabel}
                >
                  {#if presentation !== "modal"}
                    <div class="workflow-actions-menu__label">{workflowProviderLabel}</div>
                  {/if}
                  {#if workflowSnapshot?.loading.catalog}
                    <p role="status">Loading workflows…</p>
                  {:else if workflowSnapshot?.error && !workflowSnapshot?.catalog}
                    <p role="alert">Could not load workflows.</p>
                    <button type="button" class="workflow-actions-menu__item" onclick={retryWorkflowCatalog}>
                      Retry workflows
                    </button>
                  {/if}
                  {#each workflowCatalog as workflow (workflow.id)}
                    <button
                      type="button"
                      class="workflow-actions-menu__item"
                      title={!workflow.available ? workflow.unavailable_reason || "Unavailable" : undefined}
                      onclick={() => openWorkflowDialog(workflow)}
                    >
                      <WorkflowIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                      <span>{workflow.name}</span>
                    </button>
                  {/each}
                </section>
              {/snippet}
              {#snippet workflowDispatchAction(compactLabels = false)}
                <div
                  class="workflow-actions-control"
                  bind:this={workflowActionControlEl}
                  {@attach captureActionMenuTrigger}
                >
                  <Button
                    class="actions-menu-trigger"
                    onclick={() => {
                      actionMenuOpen = !actionMenuOpen;
                    }}
                    tone="neutral"
                    surface="soft"
                    size="sm"
                    ariaExpanded={actionMenuOpen}
                    ariaLabel={compactLabels ? "Run workflow" : undefined}
                    label={compactLabels ? "Workflow" : "Run workflow"}
                  >
                    <WorkflowIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                    {#snippet trailing()}
                      <ChevronDownIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                    {/snippet}
                  </Button>
                  {#if actionMenuOpen && phoneModals}
                    <!-- A trigger-anchored menu runs off the screen when this button
                 sits in the right column of the phone action grid. -->
                    <PhoneModal title={workflowProviderLabel} width={360} showClose onClose={closeActionMenu}>
                      {@render workflowActionsMenu("modal")}
                    </PhoneModal>
                  {:else if actionMenuOpen}
                    {@render workflowActionsMenu("floating")}
                  {/if}
                </div>
              {/snippet}

              {#snippet measuredPrimaryActions(compactLabels = false)}
                <div class="actions-row actions-row--primary actions-row--measure" aria-hidden="true" inert>
                  {#if pr.State === "open"}
                    {#if canUpdateBranchFromActions}
                      <Button size="sm" label="Update branch">
                        <RefreshCwIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                      </Button>
                    {/if}
                    {#if pr.IsDraft && capabilities.ready_for_review}
                      <Button size="sm" label={compactLabels ? "Ready" : "Ready for review"}>
                        <SendHorizontalIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                      </Button>
                    {/if}
                    {#if capabilities.review_mutation}
                      <div class="approve-action-measure">
                        <Button size="sm" label="Approve">
                          <CheckIcon size="14" strokeWidth="2.4" aria-hidden="true" />
                        </Button>
                        {#if capabilities.supported_review_actions?.includes("request_changes")}
                          <span class="approve-action-measure__options"></span>
                        {/if}
                      </div>
                    {/if}
                    {#if capabilities.workflow_approval && workflowApproval?.checked && workflowApproval.required}
                      {@const count = workflowApproval.count ?? 0}
                      <Button
                        size="sm"
                        label={
                          compactLabels
                            ? count > 1
                              ? `Workflows (${count})`
                              : "Workflows"
                            : count > 1
                              ? `Approve workflows (${count})`
                              : "Approve workflows"
                        }
                      >
                        <WorkflowIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                      </Button>
                    {/if}
                    {@const mergeOp = repoOperations?.merge_pr}
                    {#if
                      repoSettings &&
                      (mergeOp !== undefined || (capabilities.merge_mutation && repoSettings.viewerCanMerge))
                    }
                      {@const measuredMergeButton = mergeButtonPresentation(
                        effectiveMergeSettings(repoSettings, detailStore.getDetail()?.disallowed_merge_methods),
                      )}
                      <Button
                        size="sm"
                        label={compactLabels ? measuredMergeButton.shortLabel : measuredMergeButton.label}
                      >
                        {#if measuredMergeButton.icon === "deferred"}
                          <ClockIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                        {:else if measuredMergeButton.icon === "queue"}
                          <ListOrderedIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                        {:else}
                          <GitMergeIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                        {/if}
                        {#snippet trailing()}
                          {#if measuredMergeButton.count}
                            <Chip size="sm">{measuredMergeButton.count}</Chip>
                          {/if}
                          {#if measuredMergeButton.hasMenu}
                            <ChevronDownIcon size="13" strokeWidth="2.2" aria-hidden="true" />
                          {/if}
                        {/snippet}
                      </Button>
                    {/if}
                    {#if canDraftAction && !compactLabels}
                      <Button size="sm" label={stateSubmitting === "draft" ? "Converting..." : "Convert to draft"}>
                        <FilePenIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                      </Button>
                    {/if}
                    {#if capabilities.state_mutation}
                      <Button size="sm" label={stateSubmitting === "closed" ? "Closing..." : "Close"}>
                        <XIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                      </Button>
                    {/if}
                  {:else if pr.State === "closed" && capabilities.state_mutation}
                    <Button size="sm" label={stateSubmitting === "open" ? "Reopening..." : "Reopen"}>
                      <RefreshCwIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                    </Button>
                  {/if}
                </div>
              {/snippet}

              {#snippet measuredUtilityActions(compactLabels = false)}
                <div class="actions-row actions-row--utility actions-row--measure" aria-hidden="true" inert>
                  {#if !hideWorkspaceAction}
                    {#if workspace}
                      {#if inlineWorkspace}
                        <div class="workspace-create-measure">
                          <Button
                            class="workspace-create-measure__primary"
                            size="sm"
                            label={compactLabels ? "Terminal" : "Focus Terminal"}
                          >
                            <MonitorUpIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                          </Button>
                          {#if settings.getQuickActions().length > 0}
                            <span class="workspace-create-measure__options"></span>
                          {/if}
                          <span class="workspace-create-measure__options"></span>
                        </div>
                        <Button
                          size="sm"
                          label={
                            compactLabels
                              ? "Workspaces"
                              : workspaceDeletionLifecycle
                                ? "View in Workspaces"
                                : "Open in Workspaces"
                          }
                        >
                          <ExternalLinkIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                        </Button>
                      {:else}
                        <div class="workspace-create-measure">
                          <Button
                            class="workspace-create-measure__primary"
                            size="sm"
                            label={
                              workspaceDeletionLifecycle
                                ? compactLabels
                                  ? "Workspaces"
                                  : "View in Workspaces"
                                : compactLabels
                                  ? "Workspace"
                                  : "Open Workspace"
                            }
                          >
                            <MonitorUpIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                          </Button>
                          {#if settings.getQuickActions().length > 0}
                            <span class="workspace-create-measure__options"></span>
                          {/if}
                        </div>
                      {/if}
                    {:else}
                      <div class="workspace-create-measure">
                        <Button
                          class="workspace-create-measure__primary"
                          size="sm"
                          label={wsCreateBlocked ? "Creating..." : "Create Workspace"}
                        >
                          <PackagePlusIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                        </Button>
                        {#if settings.getQuickActions().length > 0}
                          <span class="workspace-create-measure__options"></span>
                        {/if}
                        <span class="workspace-create-measure__options"></span>
                      </div>
                    {/if}
                  {/if}
                  {#if hasWorkflowActions}
                    <Button size="sm" label={compactLabels ? "Workflow" : "Run workflow"}>
                      <WorkflowIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                      {#snippet trailing()}
                        <ChevronDownIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                      {/snippet}
                    </Button>
                  {/if}
                </div>
              {/snippet}

              {#snippet fullPrimaryActionMeasure()}
                {#if hasPrimaryPRActions}{@render measuredPrimaryActions(false)}{/if}
                {@render measuredUtilityActions(false)}
              {/snippet}

              {#snippet compactPrimaryActionMeasure()}
                {#if hasPrimaryPRActions}{@render measuredPrimaryActions(true)}{/if}
                {@render measuredUtilityActions(true)}
              {/snippet}

              {#snippet menuPrimaryActionMeasure()}
                <div class="actions-row actions-row--primary actions-row--measure" aria-hidden="true" inert>
                  <Button class="actions-menu-trigger" tone="neutral" surface="soft" size="sm" label="Actions">
                    {#snippet trailing()}
                      <ChevronDownIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                    {/snippet}
                  </Button>
                </div>
              {/snippet}

              <!-- Approve / Merge / Close / Reopen actions -->
              {#if !settings.workspacesDisabled && !workspace}
                <span id={createWorkspaceDescriptionId} class="kit-sr-only">
                  {stalePR
                    ? "Refresh details before creating a workspace."
                    : workspaceTarget.reason || workspaceTarget.hint || createWorkspaceTitle}
                </span>
              {/if}
              {#if showActionSurface}
                <div class="primary-actions-wrap">
                  {#if phonePresentation}
                    {@const phoneActionItems = [
                      ...(canUpdateBranchFromActions ? [{ id: "update-branch", content: updateBranchAction }] : []),
                      ...(canReadyAction ? [{ id: "ready", content: readyAction }] : []),
                      ...(canApproveAction ? [{ id: "approve", content: approveAction }] : []),
                      ...(canWorkflowsAction ? [{ id: "workflows", content: workflowsAction }] : []),
                      ...(canMergeAction ? [{ id: "merge", content: mergeAction }] : []),
                      ...(canDraftAction ? [{ id: "draft", content: draftAction }] : []),
                      ...(canCloseAction ? [{ id: "close", content: closeAction }] : []),
                      ...(canReopenAction ? [{ id: "reopen", content: reopenAction }] : []),
                      ...(hideWorkspaceAction ? [] : [{ id: "workspace", content: workspaceActionButton }]),
                      ...(hasWorkflowActions ? [{ id: "dispatch-workflow", content: workflowDispatchAction }] : []),
                    ]}
                    <AdaptiveActionGrid
                      class="phone-actions-grid"
                      items={phoneActionItems}
                      ariaLabel="Pull request actions"
                      layout="fill"
                      frame="none"
                      padding={0}
                      rowGap={2}
                      columnGap={2}
                      collapseBelow={0}
                    />
                  {:else}
                    <FitStages
                      class="primary-actions-fit"
                      bind:stage={primaryActionStage}
                      onstagechange={(stage) => {
                        if (stage !== 2) closeActionMenu();
                      }}
                      stages={
                        hasPrimaryPRActions
                          ? [fullPrimaryActionMeasure, compactPrimaryActionMeasure, menuPrimaryActionMeasure]
                          : [fullPrimaryActionMeasure, compactPrimaryActionMeasure]
                      }
                    />
                    <div
                      class={[
                        "actions-menu-wrap",
                        {
                          "actions-menu-wrap--menu": hasPrimaryPRActions && primaryActionStage === 2,
                        },
                      ]}
                      bind:this={actionMenuWrapEl}
                    >
                      <div
                        class={[
                          "primary-actions-live",
                          {
                            "actions-menu-popover": hasPrimaryPRActions && primaryActionStage === 2,
                            "primary-actions-live--open":
                              hasPrimaryPRActions && primaryActionStage === 2 && actionMenuOpen,
                          },
                        ]}
                        aria-hidden={hasPrimaryPRActions && primaryActionStage === 2 && !actionMenuOpen}
                        inert={hasPrimaryPRActions && primaryActionStage === 2 && !actionMenuOpen}
                      >
                        {#if hasPrimaryPRActions}
                          <div class="actions-row actions-row--primary">
                            {@render primaryActionButtons(primaryActionStage === 1)}
                          </div>
                          {#if actionMenuOpen && capabilities.read_labels && capabilities.label_mutation}
                            <div
                              class="actions-menu-popover__item actions-menu-popover__item--labels label-editor-anchor"
                            >
                              {@render labelActionButton(14)}
                            </div>
                          {/if}
                        {/if}
                        {#if
                          !hideWorkspaceAction ||
                          (hasWorkflowActions && (!hasPrimaryPRActions || primaryActionStage !== 2))
                        }
                          <div
                            class="actions-row actions-row--utility"
                            class:actions-row--workspace={!hideWorkspaceAction}
                          >
                            {#if !hideWorkspaceAction}
                              {@render workspaceActionButton(primaryActionStage === 1)}
                            {/if}
                            {#if hasWorkflowActions && (!hasPrimaryPRActions || primaryActionStage !== 2)}
                              {@render workflowDispatchAction(primaryActionStage === 1)}
                            {/if}
                          </div>
                        {/if}
                        {#if actionMenuOpen && hasWorkflowActions && hasPrimaryPRActions && primaryActionStage === 2}
                          {@render workflowActionsMenu("inline")}
                        {/if}
                      </div>
                      {#if hasPrimaryPRActions && primaryActionStage === 2}
                        <div class="actions-menu-trigger-host" {@attach captureActionMenuTrigger}>
                          <Button
                            class="actions-menu-trigger"
                            onclick={() => {
                              actionMenuOpen = !actionMenuOpen;
                            }}
                            tone="neutral"
                            surface="soft"
                            size="sm"
                            ariaExpanded={actionMenuOpen}
                            label="Actions"
                          >
                            {#snippet trailing()}
                              <ChevronDownIcon size="14" strokeWidth="2.2" aria-hidden="true" />
                            {/snippet}
                          </Button>
                        </div>
                      {/if}
                    </div>
                  {/if}
                  {#if hasPrimaryPRActions}
                    {@const mergeBlocked =
                      canMergeAction && !mergePending && !mergeQueueEntry && !stateConflict
                        ? mergeBlockedReason(pr)
                        : undefined}
                    {#if mergeBlocked}
                      <p class="merge-blocked-notice" role="status">
                        Merge unavailable: {mergeBlocked}.
                        {#if
                          mergeDisabledByProvider &&
                          canonicalProvider(detail.repo?.provider ?? provider) === "github" &&
                          pr.URL
                        }
                          <a href={pr.URL} target="_blank" rel="noopener noreferrer">
                            GitHub's merge box names the rule
                          </a>
                        {/if}
                        {#if repoSettingsFailed && !stalePR}
                          <Button size="sm" onclick={() => repoSettingsAttempt++}>Retry</Button>
                        {/if}
                      </p>
                    {:else if canMergeAction && !mergePending && !mergeQueueEntry && !stateConflict && autoMergeEnabled}
                      {@const providerKind = canonicalProvider(detail.repo?.provider ?? provider)}
                      {@const providerName = providerDisplayLabel(detail.repo?.provider ?? provider)}
                      {@const ciConfirmedPassed = ["success", "passed"].includes(pr.CIStatus.trim().toLowerCase())}
                      {@const notice = autoMergeDetailNotice({
                        providerName,
                        providerKind,
                        autoMergeEnabledBy,
                        hasConflicts: hasMergeConflicts(pr),
                        ciState: mergeCI(pr),
                        ciConfirmedPassed,
                        blockedByRules: mergeState?.disabledReason !== undefined,
                        branchBehind: branchBehindBlocksMerge,
                        reviewBlocked: reviewBlocksMerge(pr, mergeState),
                      })}
                      {#if notice}
                        <p class="merge-blocked-notice" role="status">
                          {notice.message}
                          {#if notice.linkKind === "github_rules" && pr.URL}
                            <a href={pr.URL} target="_blank" rel="noopener noreferrer">
                              GitHub's merge box names the rule
                            </a>
                          {:else if notice.linkKind === "provider" && pr.URL}
                            <a href={pr.URL} target="_blank" rel="noopener noreferrer">View on {providerName}</a>
                          {/if}
                        </p>
                      {/if}
                    {:else if repoSettingsFailed && pr.State === "open"}
                      <p class="merge-blocked-notice" role="status">
                        Couldn't load merge settings.
                        <Button size="sm" onclick={() => repoSettingsAttempt++}>Retry</Button>
                      </p>
                    {/if}
                    {#if branchBehindBlocksMerge}
                      <div class="merge-block-notice" role="status">
                        <AlertTriangleIcon
                          class="merge-block-notice__icon"
                          size="14"
                          strokeWidth="2.2"
                          aria-hidden="true"
                        />
                        <div class="merge-block-notice__text">
                          <p>This branch is behind {pr.BaseBranch} and must be updated before merging.</p>
                        </div>
                        {#if canUpdateBranch}{@render updateBranchAction()}{/if}
                      </div>
                    {/if}
                    {#if reviewBlocksMerge(pr, mergeState)}
                      <div class="merge-block-notice" role="status">
                        <AlertTriangleIcon
                          class="merge-block-notice__icon"
                          size="14"
                          strokeWidth="2.2"
                          aria-hidden="true"
                        />
                        <div class="merge-block-notice__text">
                          <p>This pull request needs an approving review before merging.</p>
                        </div>
                      </div>
                    {/if}
                    {#if mergeQueueRemoval && !mergeQueueEntry}
                      <p class="merge-queue-removal-notice" role="status">
                        Removed from the merge queue {formatRelativeTime(mergeQueueRemoval.removed_at)}:
                        {mergeQueueRemovalReason(mergeQueueRemoval)}.
                        {#if mergeQueueRemoval.failed_checks?.length}
                          Failed in the merge group:
                          {#each mergeQueueRemoval.failed_checks as check, index (index)}
                            {index > 0 ? ", " : ""}
                            {#if check.url}
                              <a href={check.url} target="_blank" rel="noopener noreferrer">{check.name}</a>
                            {:else}
                              {check.name}
                            {/if}
                          {/each}.
                        {/if}
                      </p>
                    {/if}
                    {#if deferredMergeFailure}
                      <p class="deferred-merge-failure-notice" role="status">
                        Merge after CI failed for commit {deferredMergeFailure.head_sha.slice(0, 7)}:
                        {deferredMergeFailure.message.replace(/\.$/, "")}.
                      </p>
                    {/if}
                    {#if stateConflict === "stale_state"}
                      <span class="action-error action-error--state" role="status">
                        The head commit changed since this pull request was reviewed. Re-review the latest changes
                        before approving or merging.
                        {#if headConflictContext}
                          {headConflictContext}.
                        {/if}
                      </span>
                    {:else if stateConflict === "not_open"}
                      <span class="action-error action-error--state" role="status">
                        This pull request is no longer open. Its current state is being refreshed before any further
                        action.
                      </span>
                    {:else if stateConflict === "head_repo_unknown"}
                      <span class="action-error action-error--state" role="status">
                        The head repository is no longer available. Merge is unavailable while the pull request state
                        refreshes.
                      </span>
                    {:else if headActionsBlocked}
                      <span class="action-error action-error--state" role="status">
                        The head commit has not been synced yet. After the next sync records it, refresh the reviewed
                        state before approving or merging.
                      </span>
                    {/if}
                    {#if stateConflict}
                      <div class="state-conflict-recovery">
                        <Button
                          class="btn--conflict-refresh"
                          disabled={conflictRefreshBusy}
                          onclick={() => refreshConflictState()}
                          tone="neutral"
                          surface="soft"
                          size="sm"
                          label={conflictRefreshBusy ? "Refreshing reviewed state..." : "Refresh reviewed state"}
                        >
                          <RefreshCwIcon size="14" aria-hidden="true" />
                        </Button>
                        {#if conflictRefreshError}
                          <span class="action-error" role="alert">{conflictRefreshError}</span>
                        {/if}
                      </div>
                    {/if}
                  {/if}
                </div>
              {/if}

              {#if workflowDialogWorkflow && workflowCatalogDemandEnabled && workflowRef}
                <WorkflowDispatchDialog
                  open={true}
                  workflow={workflowDialogWorkflow}
                  environments={workflowActions.getEnvironments(workflowRef)}
                  initialRef={workflowInitialRef}
                  operation={repoOperations?.dispatch_workflow}
                  state={workflowDialogPresentation}
                  reloading={workflowActions.getLoading(workflowRef).catalog}
                  trigger={actionMenuTriggerEl ?? null}
                  onsubmit={submitWorkflow}
                  onclose={closeWorkflowDialog}
                  onreload={reloadWorkflowCatalog}
                  onnewcycle={newWorkflowDispatchCycle}
                />
              {/if}

              <ConfirmDialog
                open={confirmDequeue && mergeQueueEntry !== undefined}
                title="Remove from merge queue?"
                message={`#${number} will not merge until it is queued again.`}
                confirmLabel="Remove"
                tone="danger"
                frameId="merge-queue-remove-confirm"
                onCancel={() => {
                  confirmDequeue = false;
                }}
                onConfirm={() => {
                  confirmDequeue = false;
                  detailStore.dequeuePull(mutationRef, number);
                }}
              />

              {#if showMergeModal && mergeModalSettings}
                {@const d = detailStore.getDetail()!}
                {@const p = d.merge_request}
                {@const settings = mergeModalSettings}
                {@const disallowedMethods = new Set(d.disallowed_merge_methods ?? [])}
                <!-- The dialog renders once its host is out of the pane, which the Files
             tab hides, or it could not take focus. -->
                <div style:display="contents" {@attach placeMergeModal}>
                  {#if mergeModalPlaced}
                    <MergeModal
                      {owner}
                      {name}
                      {number}
                      {provider}
                      {platformHost}
                      repositoryKey={repositoryKeyFromWire(d.repo)}
                      {repoPath}
                      prTitle={p.Title}
                      prBody={p.Body}
                      prAuthor={p.Author}
                      prAuthorDisplayName={p.AuthorDisplayName}
                      allowSquash={settings.allowSquash && !disallowedMethods.has("squash")}
                      allowMerge={settings.allowMerge && !disallowedMethods.has("merge")}
                      allowRebase={settings.allowRebase && !disallowedMethods.has("rebase")}
                      fastForwardMerge={settings.fastForwardMerge}
                      squashOnMerge={p.squash_on_merge ?? false}
                      expectedHeadSha={detailHeadSha}
                      commitsNotInPR={mergeCommitsNotInPR}
                      requireHeadPin={capabilities.mutation_head_binding}
                      routeGeneration={mutationRouteGeneration}
                      {...mergeDialogContent(d)}
                      workspaceId={settings.workspaceId}
                      mergeQueue={d.merge_queue_target !== undefined}
                      onstateconflict={handleStateConflict}
                      focusPrimary={mergeModalFromKeyboard}
                      onclose={() => {
                        showMergeModal = false;
                      }}
                    />
                  {/if}
                </div>
              {/if}

              <!-- A detail still showing the previous pull request would load its cards
           under the new number, then again once the right detail lands. -->
              {#if detailRepositoryKey && !detailMismatch}
                <ExternalContextCards
                  ref={routeRef}
                  repositoryKey={detailRepositoryKey}
                  {number}
                  headSha={detail.platform_head_sha}
                />
              {/if}

              <!-- PR body -->
              <div class="section body-section">
                {#if editingBody}
                  {@const bodyOutdated = !savingBody && bodyBase !== pr.Body}
                  <div class="section-header">
                    <span class="section-title-inline">Description</span>
                  </div>
                  <div class="body-edit">
                    {#if bodyLatestShown && !bodyOutdated && bodyBase !== undefined}
                      <section class="body-latest" aria-label="Latest description">
                        <span class="body-latest__label">
                          Latest description. Save replaces this, so copy what you want to keep into your draft.
                        </span>
                        {#if bodyBase}
                          <!-- Source, not Markdown: rendering hides comments and link targets that Save would erase. -->
                          <div class="body-latest__text">{bodyBase}</div>
                        {:else}
                          <span class="body-latest__empty">The description is empty.</span>
                        {/if}
                      </section>
                    {/if}
                    <!-- svelte-ignore a11y_autofocus -->
                    <textarea
                      class="body-edit-textarea"
                      data-body-draft={visible ? prDraftKey(mutationRef, number, "body") : undefined}
                      bind:value={bodyDraft}
                      oninput={(event) => keepBodyDraft(event.currentTarget.value)}
                      onkeydown={onBodyKeydown}
                      disabled={savingBody}
                      autofocus
                    ></textarea>
                    {#if bodyOutdated}
                      <div class="body-edit-notice">
                        <span class="action-error" role="status">
                          {bodyBase === undefined
                            ? "This unsent draft is from an earlier version of Forge."
                            : "The description changed since you started editing."}
                        </span>
                        <button class="body-edit-choice" onclick={showLatestBody}>Show latest</button>
                        <button
                          class="body-edit-choice"
                          onclick={() => saveBody(true)}
                          disabled={contentGate.unavailable}
                          title={contentGate.unavailable ? contentGate.reason : undefined}
                        >
                          Save mine anyway
                        </button>
                      </div>
                    {/if}
                    <div class="body-edit-actions">
                      <button
                        class="title-edit-save"
                        onclick={() => saveBody()}
                        disabled={savingBody || contentGate.unavailable || bodyOutdated}
                        title={contentGate.unavailable ? contentGate.reason : undefined}
                      >
                        {savingBody ? "Saving..." : "Save"}
                      </button>
                      <button class="title-edit-cancel" onclick={cancelEditBody} disabled={savingBody}>Cancel</button>
                      {#if storedBody !== undefined}
                        <button class="title-edit-cancel" onclick={discardBody} disabled={savingBody}>Discard</button>
                      {/if}
                    </div>
                  </div>
                {:else if pr.Body}
                  {#key descriptionItemKey}
                    <CollapsibleDescription source={pr.Body} copied={bodyCopied} oncopy={() => copyBody(pr.Body)}>
                      {#snippet headerActions()}
                        {#if capabilities.state_mutation && !stalePR}
                          <button
                            class="edit-body-btn"
                            onclick={startEditBody}
                            disabled={contentGate.unavailable || bodySending}
                            title={contentGate.unavailable ? contentGate.reason : undefined}
                          >
                            Edit
                          </button>
                        {/if}
                      {/snippet}
                      <!-- svelte-ignore a11y_click_events_have_key_events -->
                      <!-- svelte-ignore a11y_no_static_element_interactions -->
                      <div
                        class="inset-box__content markdown-body"
                        class:dragging={dragSourceIndex !== null}
                        onclick={onBodyClick}
                        ondragstart={onBodyDragStart}
                        ondragover={onBodyDragOver}
                        ondragleave={onBodyDragLeave}
                        ondrop={onBodyDrop}
                        ondragend={onBodyDragEnd}
                      >
                        <MarkdownHtml
                          raw={pr.Body}
                          repo={{ provider, platformHost, owner, name, repoPath, itemURL: pr.URL }}
                          options={{
                            interactiveTasks: capabilities.state_mutation && !contentGate.unavailable,
                            collapseSingleLineBreaks: true,
                          }}
                        />
                      </div>
                    </CollapsibleDescription>
                  {/key}
                {:else}
                  <div class="section-header">
                    <span class="section-title-inline">Description</span>
                    {#if capabilities.state_mutation && !stalePR}
                      <button
                        class="edit-body-btn"
                        onclick={startEditBody}
                        disabled={contentGate.unavailable || bodySending}
                        title={contentGate.unavailable ? contentGate.reason : undefined}
                      >
                        Edit
                      </button>
                    {/if}
                  </div>
                  {#if capabilities.state_mutation && !stalePR}
                    <button
                      class="add-description-btn"
                      onclick={startEditBody}
                      disabled={contentGate.unavailable}
                      title={contentGate.unavailable ? contentGate.reason : undefined}
                    >
                      Add a description
                    </button>
                  {/if}
                {/if}
              </div>

              <!-- Comment box -->
              <div class="section">
                <CommentBox
                  {owner}
                  {name}
                  {number}
                  provider={detail.repo.provider}
                  platformHost={detail.platform_host}
                  repositoryKey={repositoryKeyFromWire(detail.repo)}
                  repoPath={detail.repo.repo_path}
                  disabled={stalePR || !capabilities.comment_mutation || addCommentGate.unavailable}
                  editorDisabled={detailMismatch || !capabilities.comment_mutation || addCommentGate.unavailable}
                  disabledReason={
                    addCommentGate.unavailable && !showsCredentialNotice(repoOperations?.add_comment, credentialHost)
                      ? addCommentGate.reason
                      : undefined
                  }
                />
              </div>

              <!-- Activity -->
              <div class="section">
                <div class="section-title-row">
                  <h3 class="section-title">Activity</h3>
                  <div class="section-title-actions">
                    <DetailRefreshButton
                      disabled={
                        detailStore.isDetailLoading() ||
                        detailStore.isDetailSyncing() ||
                        detailMismatch ||
                        sync?.getProviderAvailable() === false
                      }
                      disabledReason={sync?.getProviderAvailable() === false ? "Hub unavailable" : undefined}
                      refreshing={manualRefreshPending}
                      onRefresh={refreshDetail}
                    />
                    <DetailActivityViewMenu
                      viewMode={detailActivityView.getMode()}
                      onViewChange={(mode) => detailActivityView.setMode(mode)}
                      timelineOrder={detailActivityView.getOrder()}
                      onOrderChange={(order) => detailActivityView.setOrder(order)}
                      filter={timelineFilter}
                      onFilterChange={updateTimelineFilter}
                    />
                  </div>
                </div>
                {#if detailStore.getDiscussionLoaded()}
                  {#key mutationRouteGeneration}
                    <EventTimeline
                      {visible}
                      events={filteredTimelineEvents}
                      orderingEvents={timelineEvents}
                      {provider}
                      {platformHost}
                      itemURL={pr.URL}
                      repositoryKey={mutationRepositoryKey}
                      repoOwner={owner}
                      repoName={name}
                      {repoPath}
                      {number}
                      itemType="pull"
                      currentHeadSHA={latestPlatformHeadSha}
                      canResolveReviewThreads={
                        capabilities.review_thread_resolution && !stalePR && !resolveThreadGate.unavailable
                      }
                      canReplyToThreads={capabilities.thread_reply && !stalePR && !replyThreadGate.unavailable}
                      filtered={hasActiveTimelineFilters}
                      filterScope={timelineFilterScope}
                      showCommitDetails={timelineFilter.showCommitDetails}
                      activityViewMode={detailActivityView.getMode()}
                      timelineOrder={detailActivityView.getOrder()}
                      initialEntryLimit={settings.getDetailSettings().initial_timeline_entry_limit}
                      mountInStages={!pullDetailScrollPositions[pullDetailScrollKey()]}
                      itemIdentity={`${provider}:${platformHost ?? ""}:${repoPath}:${number}`}
                      onEditComment={
                        capabilities.comment_mutation && !stalePR && !editCommentGate.unavailable
                          ? editTimelineComment
                          : undefined
                      }
                      onDeleteComment={
                        capabilities.comment_mutation && !stalePR && !deleteCommentGate.unavailable
                          ? deleteTimelineComment
                          : undefined
                      }
                      onReactToComment={
                        capabilities.comment_reaction && !stalePR && !reactCommentGate.unavailable
                          ? reactToTimelineComment
                          : undefined
                      }
                      onApplySuggestion={
                        capabilities.review_suggestion_application &&
                        !stalePR &&
                        pr.State === "open" &&
                        !headActionsBlocked &&
                        !applySuggestionGate.unavailable
                          ? applyTimelineSuggestion
                          : undefined
                      }
                      {jumpToReviewThread}
                    />
                  {/key}
                {:else if detailStore.isDetailSyncing() || detailStore.isDetailLoading()}
                  <div class="loading-placeholder">
                    <Spinner size={14} label="Syncing" />
                    Loading discussion...
                  </div>
                {:else}
                  <div class="loading-placeholder">Detail not yet loaded</div>
                {/if}
              </div>
            </div>
          </div>
        </ScrollBox>
        <PRReviewTimelineDrawer timeline={roborevTimeline} events={detail.events} headSha={detail.platform_head_sha} />
      {/if}
    </div>
  {/if}
{/if}

<style>
  .state-center {
    display: flex;
    flex-direction: column;
    gap: 8px;
    align-items: center;
    justify-content: center;
    height: 100%;
  }

  .state-msg {
    font-size: var(--font-size-root);
    color: var(--text-muted);
  }

  .state-msg--error {
    color: var(--accent-red);
  }

  .pull-detail-wrap {
    display: flex;
    flex-direction: column;
    flex: 1;
    min-height: 0;
    overflow: hidden;
  }

  .detail-load-error {
    padding: 6px 16px;
    background: var(--accent-red-soft, color-mix(in srgb, var(--accent-red) 12%, transparent));
    color: var(--accent-red);
    border-bottom: 1px solid var(--border-subtle);
    font-size: var(--font-size-sm);
    flex-shrink: 0;
  }

  .pull-detail {
    position: relative;
    padding: 20px 24px;
    display: flex;
    flex-direction: column;
    min-width: 0;
    overflow-x: hidden;
    width: 100%;
  }

  /* Wrap long lines inside fenced code blocks at all widths. The detail
     panel clips horizontal overflow (overflow-x: hidden above), so an
     unwrapped <pre> line in a PR body or comment gets cut off; this view
     also renders in the desktop-width yet equally narrow workspace
     sidebar. Scope to <pre> only -- white-space/overflow-wrap/word-break
     all inherit to the inner <code> -- so inline code keeps the
     table-cell reset in app.css that lets wide tables scroll instead of
     squeezing columns. */
  .pull-detail :global(.markdown-body pre) {
    max-width: 100%;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    word-break: break-word;
  }

  .pull-detail-content {
    container: pull-detail / inline-size;
    position: relative;
    display: flex;
    flex-direction: column;
    gap: 16px;
    width: 100%;
    max-width: 800px;
    margin-inline: auto;
  }

  .label-editor-anchor {
    position: relative;
  }

  .label-editor-popover {
    position: fixed;
    z-index: var(--z-popover);
  }

  .detail-header {
    position: relative;
    display: flex;
    align-items: flex-start;
    gap: var(--space-4);
  }

  .title-line {
    display: flex;
    align-items: flex-start;
    gap: var(--space-4);
    flex: 1;
    min-width: 0;
  }

  .detail-title {
    font-size: var(--font-size-xl);
    font-weight: 600;
    color: var(--text-primary);
    line-height: 1.35;
    min-width: 0;
  }

  .edit-title-btn {
    background: none;
    border: none;
    color: var(--text-muted);
    cursor: pointer;
    padding: 0;
    font-size: var(--font-size-2xs);
    flex-shrink: 0;
    margin-top: 3px;
  }

  .edit-title-btn:hover {
    color: var(--accent-blue);
  }

  .title-edit {
    display: flex;
    align-items: center;
    gap: 6px;
    flex: 1;
  }

  .title-edit-input {
    flex: 1;
    font-size: var(--font-size-lg);
    font-weight: 600;
    font-family: var(--font-sans);
    padding: 4px 8px;
    background: var(--bg-inset);
    border: 1px solid var(--accent-blue);
    border-radius: var(--radius-sm);
    color: var(--text-primary);
    outline: none;
  }

  .title-edit-save,
  .title-edit-cancel,
  .body-edit-choice {
    font-size: var(--font-size-2xs);
    padding: 4px 10px;
    border-radius: var(--radius-sm);
    cursor: pointer;
    white-space: nowrap;
  }

  .title-edit-save {
    background: var(--accent-blue);
    color: var(--text-on-accent);
    border: none;
  }

  .title-edit-save:disabled {
    opacity: var(--opacity-disabled);
    cursor: not-allowed;
  }

  .title-edit-cancel,
  .body-edit-choice {
    background: transparent;
    color: var(--text-secondary);
    border: 1px solid var(--border-default);
  }

  .title-edit-cancel:disabled,
  .body-edit-choice:disabled {
    opacity: var(--opacity-disabled);
    cursor: not-allowed;
  }

  .gh-link {
    flex-shrink: 0;
    color: var(--text-muted);
    display: flex;
    align-items: center;
    margin-top: 3px;
    transition: color 0.1s;
  }

  .gh-link:hover {
    color: var(--accent-blue);
    text-decoration: none;
  }

  .star-btn {
    flex-shrink: 0;
    display: flex;
    align-items: center;
    margin-top: 3px;
    cursor: pointer;
    background: none;
    border: none;
    padding: 0;
  }

  .star-detail-icon {
    color: var(--text-muted);
    transition: color 0.1s;
  }

  .star-detail-icon:hover {
    color: var(--accent-amber);
  }

  .star-detail-icon--active {
    color: var(--accent-amber);
  }

  .meta-row {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 4px;
  }

  .meta-item {
    font-size: var(--font-size-sm);
    color: var(--text-secondary);
  }

  .meta-sep {
    font-size: var(--font-size-sm);
    color: var(--text-muted);
  }

  .sync-indicator {
    position: absolute;
    right: 0;
    bottom: calc(100% + 5px);
    display: flex;
    /* Quick syncs, like the one that runs when a PR is opened, finish before this shows. */
    animation: sync-indicator-fade-in 0.2s ease-out 0.4s backwards;
  }

  @keyframes sync-indicator-fade-in {
    from {
      opacity: 0;
    }
  }

  .meta-branch {
    display: inline-flex;
    align-items: center;
    gap: var(--space-1);
    font-size: var(--font-size-sm);
  }

  .branch-icon {
    color: var(--text-muted);
    margin-right: var(--space-1);
    vertical-align: -0.1em;
  }

  .branch-target {
    display: inline-flex;
    align-items: baseline;
    gap: var(--space-1);
    white-space: nowrap;
  }

  .branch-name-btn {
    min-width: 0;
    position: relative;
    color: var(--text-secondary);
    font-family: var(--font-mono);
    font-size: var(--font-size-sm);
    background: none;
    border: none;
    padding: 1px 4px;
    border-radius: 3px;
    cursor: pointer;
    transition:
      background 0.15s,
      color 0.15s;
  }

  .branch-name-btn:hover {
    background: var(--bg-surface-hover);
    color: var(--text-primary);
  }

  .branch-name-btn--copied {
    color: var(--accent-green);
    background: color-mix(in srgb, var(--accent-green) 10%, transparent);
  }

  .branch-name-btn--copied::after {
    content: "Copied!";
    position: absolute;
    bottom: calc(100% + 6px);
    left: 50%;
    transform: translateX(-50%);
    font-family: inherit;
    font-size: var(--font-size-2xs);
    font-weight: 600;
    letter-spacing: 0.02em;
    color: var(--text-on-accent);
    background: var(--accent-green);
    padding: 2px 8px;
    border-radius: 4px;
    white-space: nowrap;
    pointer-events: none;
    animation: copied-pop 0.2s ease-out;
  }

  @keyframes copied-pop {
    from {
      opacity: 0;
      transform: translateX(-50%) translateY(4px);
    }
    to {
      opacity: 1;
      transform: translateX(-50%) translateY(0);
    }
  }

  .branch-arrow {
    color: var(--text-muted);
  }

  .chips-row {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
    min-width: 0;
  }

  .chips-row :global(.btn--labels) {
    min-height: 22px;
    padding: 0 8px;
    border-radius: 8px;
    font-size: var(--font-size-xs);
    font-weight: 600;
  }

  .chips-row :global(.btn--labels svg) {
    width: 13px;
    height: 13px;
  }

  @container pull-detail (max-width: 640px) {
    .detail-header {
      flex-wrap: wrap;
    }

    .title-edit {
      flex-wrap: wrap;
    }

    .title-edit-input {
      flex-basis: 100%;
    }
  }

  .primary-actions-wrap {
    position: relative;
    min-width: 0;
  }

  .primary-actions-wrap :global(.primary-actions-fit) {
    position: absolute;
    inset: 0 0 auto; /* kit-ui-check-ignore: zero-height hidden FitStages measurement layer, not an overlay */
    width: 100%;
    height: 0;
    overflow: hidden;
    visibility: hidden;
    pointer-events: none;
  }

  .primary-actions-wrap :global(.actions-row--measure) {
    flex-wrap: nowrap;
  }

  .actions-row {
    display: flex;
    align-items: flex-start;
    flex-wrap: wrap;
    gap: 8px;
    min-width: 0;
    max-width: 100%;
  }

  .approve-action-measure {
    display: inline-flex;
  }

  .approve-action-measure__options {
    width: 24px;
    flex: 0 0 24px;
  }

  .workspace-create-measure {
    display: inline-flex;
  }

  .workspace-create-measure :global(.workspace-create-measure__primary) {
    padding-inline: var(--space-4);
  }

  .workspace-create-measure__options {
    width: 24px;
    flex: 0 0 24px;
  }

  .actions-row :global(.approve-section),
  .actions-row :global(.ready-section),
  .actions-row :global(.workflow-approval-section) {
    min-width: 0;
  }

  .actions-row :global(.kit-button) {
    max-width: 100%;
  }

  /* Phone routes: one kit action grid. Kit stretches its own direct controls in
   * grid mode; the compound wrappers here (approve, ready, workflows, create
   * split button) are custom items and need the same fill. */
  .primary-actions-wrap :global(.phone-actions-grid .kit-adaptive-action-grid__item > .approve-section),
  .primary-actions-wrap :global(.phone-actions-grid .kit-adaptive-action-grid__item > .ready-section),
  .primary-actions-wrap :global(.phone-actions-grid .kit-adaptive-action-grid__item > .workflow-approval-section),
  .primary-actions-wrap :global(.phone-actions-grid .kit-adaptive-action-grid__item > .workspace-create-split),
  .primary-actions-wrap :global(.phone-actions-grid .kit-adaptive-action-grid__item > .workflow-actions-control) {
    width: 100%;
    min-width: 0;
  }

  .primary-actions-wrap :global(.phone-actions-grid.kit-adaptive-action-grid--grid .approve-section > .kit-button),
  .primary-actions-wrap :global(.phone-actions-grid.kit-adaptive-action-grid--grid .ready-section > .kit-button),
  .primary-actions-wrap
    :global(.phone-actions-grid.kit-adaptive-action-grid--grid .workflow-approval-section > .kit-button),
  .primary-actions-wrap
    :global(.phone-actions-grid.kit-adaptive-action-grid--grid .workspace-create-split > .create-primary),
  .primary-actions-wrap
    :global(.phone-actions-grid.kit-adaptive-action-grid--grid .workflow-actions-control > .kit-button) {
    width: 100%;
  }

  .primary-actions-wrap :global(.phone-actions-grid .kit-button) {
    min-height: var(--detail-mobile-hit-target, 37px);
  }

  .primary-actions-live {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 8px;
  }

  .actions-menu-wrap {
    display: contents;
  }

  .workflow-actions-control {
    position: relative;
    min-width: 0;
  }

  .actions-menu-wrap--menu {
    display: block;
    position: relative;
    z-index: 65;
  }

  .actions-menu-trigger-host {
    display: inline-flex;
  }

  .actions-menu-wrap--menu .primary-actions-live {
    display: none;
  }

  .actions-menu-wrap--menu .primary-actions-live--open {
    display: flex;
  }

  .primary-actions-live > .actions-menu-popover__item {
    display: none;
  }

  .actions-menu-wrap--menu .primary-actions-live > .actions-menu-popover__item {
    display: block;
  }

  .actions-menu-popover {
    position: absolute;
    z-index: 20;
    top: calc(100% + 6px);
    left: 0;
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-width: min(240px, calc(100cqw - 48px));
    max-width: calc(100cqw - 48px);
    padding: 8px;
    border: 1px solid var(--border-default);
    border-radius: var(--radius-md, 8px);
    background: var(--bg-surface);
    box-shadow: var(--shadow-lg);
  }

  .workflow-actions-menu {
    width: 100%;
    min-width: 0;
    padding-top: var(--space-3);
    border-top: 1px solid var(--border-default);
  }

  .workflow-actions-menu--floating {
    right: auto;
    left: 0;
    width: min(240px, calc(100cqw - 48px));
    padding-top: var(--space-4);
  }

  .workflow-actions-menu--modal {
    padding-top: 0;
    border-top: 0;
  }

  .workflow-actions-menu__label {
    padding: 0 var(--space-2) var(--space-2);
    color: var(--text-muted);
    font-size: var(--font-size-xs);
    font-weight: 600;
  }

  .workflow-actions-menu__item {
    display: flex;
    width: 100%;
    align-items: center;
    gap: var(--space-3);
    min-height: 28px;
    padding: var(--space-2) var(--space-4);
    border: 0;
    border-radius: var(--radius-sm);
    background: transparent;
    color: var(--text-primary);
    font: inherit;
    font-size: var(--font-size-sm);
    text-align: left;
    cursor: pointer;
  }

  .workflow-actions-menu__item:hover {
    background: var(--bg-surface-hover);
  }

  .workflow-actions-menu__item:focus-visible {
    outline: 2px solid var(--focus-ring);
    outline-offset: 1px;
  }

  .workflow-actions-menu__item:disabled {
    color: var(--text-muted);
    cursor: not-allowed;
    opacity: var(--opacity-disabled);
  }

  .actions-menu-popover :global(.kit-button) {
    width: 100%;
    justify-content: flex-start;
  }

  .actions-menu-popover__item {
    width: 100%;
    min-width: 0;
  }

  .actions-menu-popover__item--labels {
    position: relative;
  }

  .actions-menu-popover__item--labels.label-editor-anchor {
    width: 100%;
  }

  .actions-menu-popover :global(.approve-section),
  .actions-menu-popover :global(.ready-section),
  .actions-menu-popover :global(.workflow-approval-section) {
    width: 100%;
  }

  .actions-menu-popover :global(.approve-section--open) {
    gap: 8px;
  }

  .actions-menu-popover :global(.approve-popover) {
    position: static;
    width: 100%;
    box-shadow: none;
  }

  .actions-menu-popover :global(.approve-actions) {
    flex-wrap: wrap;
  }

  .actions-menu-popover > .actions-row--primary,
  .actions-menu-popover > .actions-row--utility {
    flex-direction: column;
    width: 100%;
  }

  .actions-menu-popover :global(.workspace-create-split) {
    width: 100%;
  }

  .pull-detail-content--actions-menu .label-editor-anchor--inline {
    display: none;
  }

  .action-error {
    font-size: var(--font-size-xs);
    color: var(--accent-red, #d73a49);
  }

  .action-error--state {
    display: block;
    margin-top: 6px;
  }

  .merge-blocked-notice {
    margin: 6px 0 0;
    color: var(--text-secondary);
    font-size: var(--font-size-xs);
    line-height: 1.4;
    overflow-wrap: anywhere;
  }

  .merge-block-notice {
    box-sizing: border-box;
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-2) var(--space-3);
    margin: 6px 0 0;
    padding: var(--space-3) var(--space-4);
    border: 1px solid color-mix(in srgb, var(--accent-amber) 40%, var(--border-default));
    border-radius: var(--radius-sm);
    background: color-mix(in srgb, var(--accent-amber) 7%, var(--bg-surface));
    color: var(--text-primary);
    font-size: var(--font-size-xs);
    line-height: 1.4;
  }

  .merge-block-notice :global(.merge-block-notice__icon) {
    flex-shrink: 0;
    color: var(--accent-amber);
  }

  .merge-block-notice__text {
    flex: 1 1 200px;
    min-width: 0;
    overflow-wrap: anywhere;
  }

  .merge-block-notice__text p {
    margin: 0;
  }

  .merge-queue-removal-notice,
  .deferred-merge-failure-notice {
    box-sizing: border-box;
    margin: 6px 0 0;
    padding: var(--space-3) var(--space-4);
    border: 1px solid color-mix(in srgb, var(--accent-red) 40%, var(--border-default));
    border-radius: var(--radius-sm);
    background: color-mix(in srgb, var(--accent-red) 7%, var(--bg-surface));
    color: var(--text-primary);
    font-size: var(--font-size-xs);
    line-height: 1.4;
    overflow-wrap: anywhere;
  }

  .state-conflict-recovery {
    display: flex;
    align-items: center;
    gap: 8px;
    margin-top: 6px;
  }

  .section {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .section-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
  }

  .section-title-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
  }

  .section-title-actions {
    display: flex;
    align-items: center;
    gap: var(--space-3);
  }

  .section-title {
    font-size: var(--font-size-md);
    font-weight: var(--font-weight-semibold);
    text-transform: var(--label-transform, uppercase);
    letter-spacing: var(--letter-spacing-label, 0.05em);
    color: var(--text-primary);
  }

  .section-title-inline {
    font-size: var(--font-size-md);
    font-weight: var(--font-weight-semibold);
    text-transform: var(--label-transform, uppercase);
    letter-spacing: var(--letter-spacing-label, 0.05em);
    color: var(--text-primary);
  }

  .inset-box__content {
    padding: var(--space-2) 0;
    font-size: var(--font-size-root);
    color: var(--text-primary);
    word-break: break-word;
    line-height: 1.6;
  }
  .inset-box__content > :global(:first-child) {
    margin-top: 0;
  }

  .inset-box__content > :global(:last-child) {
    margin-bottom: 0;
  }

  .files-stat {
    font-family: var(--font-mono);
    font-size: var(--font-size-sm);
    font-weight: 600;
  }

  .files-stat--add {
    color: var(--accent-green);
  }

  .files-stat--del {
    color: var(--accent-red);
  }

  .loading-placeholder {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: 8px;
    padding: 24px 0;
    font-size: var(--font-size-sm);
    color: var(--text-muted);
  }

  .detail-tabs {
    background: var(--bg-surface);
    flex-shrink: 0;
  }

  .edit-body-btn {
    background: none;
    border: none;
    color: var(--text-muted);
    cursor: pointer;
    padding: 0;
    font-size: var(--font-size-2xs);
  }

  .edit-body-btn:hover {
    color: var(--accent-blue);
  }

  .body-edit {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .body-edit-textarea {
    width: 100%;
    min-height: 120px;
    font-family: var(--font-mono);
    font-size: var(--font-size-xs);
    line-height: 1.5;
    padding: 10px;
    background: var(--bg-inset);
    border: 1px solid var(--accent-blue);
    border-radius: var(--radius-sm);
    color: var(--text-primary);
    resize: vertical;
    outline: none;
  }

  .body-edit-actions {
    display: flex;
    gap: 6px;
  }

  .body-edit-notice {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 6px;
    /* Sets the notice and its choices apart from Save and Cancel. */
    margin-bottom: 6px;
  }

  .body-latest {
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding: var(--space-3) var(--space-4);
    border: 1px solid var(--border-default);
    border-radius: var(--radius-sm);
    background: var(--bg-inset);
  }

  .body-latest__label {
    font-size: var(--font-size-xs);
    font-weight: var(--font-weight-semibold);
    color: var(--text-secondary);
  }

  .body-latest__text {
    max-height: 320px;
    overflow-y: auto;
    font-family: var(--font-mono);
    font-size: var(--font-size-xs);
    line-height: 1.5;
    white-space: pre-wrap;
    word-break: break-word;
  }

  .body-latest__empty {
    font-size: var(--font-size-xs);
    color: var(--text-muted);
  }

  .add-description-btn {
    background: none;
    border: 1px dashed var(--border-default);
    border-radius: var(--radius-sm);
    color: var(--text-muted);
    padding: 12px;
    width: 100%;
    cursor: pointer;
    font-size: var(--font-size-xs);
    text-align: center;
  }

  .add-description-btn:hover {
    border-color: var(--accent-blue);
    color: var(--accent-blue);
  }

  @media (max-width: 640px) {
    .pull-detail {
      --detail-mobile-type-xs: var(--mobile-type-xs, var(--font-size-xs));
      --detail-mobile-type-sm: var(--mobile-type-sm, var(--font-size-sm));
      --detail-mobile-type-body: var(--mobile-type-body, 13px);
      --detail-mobile-type-title: var(--mobile-type-title, var(--font-size-xl));
      --detail-mobile-space-xs: 6.5px;
      --detail-mobile-space-sm: 10px;
      --detail-mobile-space-md: 13px;
      --detail-mobile-hit-target: 37px;
      padding: var(--detail-mobile-space-md);
      font-size: var(--font-size-md);
      line-height: 1.5;
    }

    .pull-detail-content {
      gap: var(--detail-mobile-space-md);
      max-width: 100%;
    }

    .sync-indicator {
      bottom: calc(100% + 2px);
    }

    .detail-header,
    .title-line {
      gap: var(--detail-mobile-space-sm);
    }

    .detail-title {
      font-size: var(--font-size-xl);
      line-height: 1.25;
    }

    .edit-title-btn,
    .edit-body-btn,
    .star-btn,
    .gh-link {
      min-width: var(--detail-mobile-hit-target);
      min-height: var(--detail-mobile-hit-target);
      justify-content: center;
      padding: var(--detail-mobile-space-xs);
      margin-top: 0;
      font-size: var(--font-size-sm);
    }

    .pull-detail-content .meta-row :global(.copy-number-btn) {
      min-width: 24px;
      min-height: 24px;
      padding: 0;
      border-radius: 3px;
      font-size: var(--font-size-sm);
      line-height: 1.35;
    }

    .meta-row,
    .chips-row,
    .actions-row,
    .body-edit-notice,
    .body-edit-actions {
      gap: var(--detail-mobile-space-xs);
    }

    .meta-item,
    .meta-sep,
    .meta-branch,
    .branch-name-btn,
    .section-title,
    .section-title-inline,
    .files-stat,
    .action-error,
    .body-latest__label,
    .body-latest__empty,
    .loading-placeholder,
    .detail-tabs :global(.kit-tabs__tab) {
      font-size: var(--font-size-sm);
      line-height: 1.35;
    }

    .meta-sep--branch {
      display: none;
    }

    .inset-box__content,
    .body-edit-textarea,
    .body-latest__text,
    .title-edit-input,
    .title-edit-save,
    .title-edit-cancel,
    .body-edit-choice,
    .add-description-btn,
    .detail-load-error,
    :global(.markdown-body) {
      font-size: var(--font-size-md);
      line-height: 1.55;
    }

    .inset-box__content {
      padding: var(--detail-mobile-space-sm) var(--detail-mobile-space-md);
    }

    :global(.markdown-body pre),
    :global(.markdown-body code) {
      max-width: 100%;
      white-space: pre-wrap;
      overflow-wrap: anywhere;
      word-break: break-word;
    }

    :global(.markdown-body code) {
      font-size: 0.9em;
    }

    .pull-detail :global(.kit-chip),
    .pull-detail :global(.state-chip),
    .pull-detail :global(.status-chip) {
      min-height: calc(var(--detail-mobile-hit-target) * 0.65);
      padding: 2.5px var(--detail-mobile-space-xs);
      border-radius: 999px;
      font-size: var(--font-size-xs);
      line-height: 1.25;
    }

    .actions-row :global(.kit-button),
    .actions-menu-trigger-host :global(.kit-button),
    .detail-tabs :global(.kit-tabs__tab),
    .title-edit-save,
    .title-edit-cancel,
    .add-description-btn {
      min-height: var(--detail-mobile-hit-target);
    }
  }
</style>
