<script lang="ts">
  import type { WorkspaceTab } from "../../app/tab-title.svelte.js";
  import ErrorShown from "../shared/ErrorShown.svelte";
  import { reportWorkspaceOpenError, reportWorkspaceOpened } from "../../app/telemetry.js";
  import { documentVisible } from "../../browser/document-visible.svelte.js";
  import { Modal, overlayScrollbars, SelectDropdown, Spinner, type SelectDropdownOption } from "@kenn-io/kit-ui";
  import ArrowDownIcon from "@lucide/svelte/icons/arrow-down";
  import MobileNavMenu from "./MobileNavMenu.svelte";
  import ArrowLeftIcon from "@lucide/svelte/icons/arrow-left";
  import ArrowRightIcon from "@lucide/svelte/icons/arrow-right";
  import ArrowUpIcon from "@lucide/svelte/icons/arrow-up";
  import ChevronDownIcon from "@lucide/svelte/icons/chevron-down";
  import ChevronUpIcon from "@lucide/svelte/icons/chevron-up";
  import CornerDownLeftIcon from "@lucide/svelte/icons/corner-down-left";
  import KeyboardIcon from "@lucide/svelte/icons/keyboard";
  import MoreHorizontalIcon from "@lucide/svelte/icons/ellipsis";
  import PlusIcon from "@lucide/svelte/icons/plus";
  import RefreshCwIcon from "@lucide/svelte/icons/refresh-cw";
  import SendIcon from "@lucide/svelte/icons/send";
  import SpaceIcon from "@lucide/svelte/icons/space";
  import SquareIcon from "@lucide/svelte/icons/square";
  import Trash2Icon from "@lucide/svelte/icons/trash-2";
  import ZapIcon from "@lucide/svelte/icons/zap";
  import { Deferred, Effect, Option, Stream } from "effect";
  import { tick, untrack } from "svelte";
  import type { QuickAction, RuntimeSession, TerminalSettings as TerminalSettingsType } from "../../api/types.js";
  import { apiErrorMessage } from "../../api/runtime.js";
  import { ApiProblemError } from "../../api/effect-errors.js";
  import { ProblemCodes, problemDiscardToken, problemLocalCommitCount } from "../../api/problems.js";
  import {
    workspaceSessionWebSocketPath,
    workspaceTmuxWebSocketPath,
    workspaceBaseSessionKey,
    type WorkspaceRuntimeState,
  } from "../../api/workspace-runtime.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { getStores } from "../../context.js";
  import {
    acceptWorkspaceLaunch,
    claimWorkspaceLaunch,
    completeAcceptedWorkspaceLaunch,
    discardWorkspaceLaunch,
    failWorkspaceLaunch,
    isWorkspaceDeletionPending,
    isWorkspaceIdDeleted,
    pendingWorkspaceLaunch,
    type WorkspaceLaunchClaim,
  } from "../../stores/workspace-create-pending.svelte.js";
  import {
    quickActionAgentLabel,
    quickActionKey,
    quickActionLaunches,
    quickActionTarget,
    quickActionWorkspaceKey,
    runQuickActionInSession,
    runWorkspaceQuickAction,
    sharedQuickActionLabels,
    sortQuickActionsByLabel,
  } from "../../stores/workspace-quick-actions.js";
  import { showFlash } from "../../stores/flash.svelte.js";
  import { pushModalFrame } from "../../stores/keyboard/modal-stack.svelte.js";
  import {
    noteSessionDiscarded,
    noteSessionMounted,
    noteSessionReleased,
    onSessionExited,
    requestSessionFocus,
    sendSessionKey,
    sendSessionPastedInput,
    sendSessionPrompt,
    sessionHostKey,
    type SessionHostKey,
  } from "../../stores/session-host.svelte.js";
  import LaunchTargetName from "../terminal/LaunchTargetName.svelte";
  import SessionTerminalSlot from "../terminal/SessionTerminalSlot.svelte";
  import type { TerminalKey } from "../terminal/terminal-key.js";
  import TerminalSettings from "../settings/TerminalSettings.svelte";
  import ConfirmDialog from "../shared/ConfirmDialog.svelte";
  import WorkspaceDeleteDialog from "../terminal/WorkspaceDeleteDialog.svelte";
  import { workspaceEventStream } from "../terminal/workspace-event-stream.js";
  import type { WorkspaceDetail } from "../terminal/workspace-detail.js";
  import {
    makeWorkspaceRuntimeOwner,
    makeWorkspaceRuntimePresenterID,
    WorkspaceRuntimeWorkflow,
    type WorkspaceRuntimeMutationState,
    type WorkspaceRuntimeTarget,
  } from "../terminal/workspace-runtime-workflow.js";
  import {
    loadMobileWorkspaceDetail,
    mobileWorkspaceIdentity,
    mobileWorkspaceLinkedItem,
  } from "./mobile-workspace-detail.js";
  import { deleteMobileWorkspace } from "./mobile-workspace-delete.js";
  import { mobileWorkspaceDisplayName } from "./mobile-workspace-list.js";
  import { workspaceItemAccent, workspaceItemState } from "../terminal/workspace-item-state.js";
  import { sortLaunchTargets } from "../terminal/launchTargets.js";
  import {
    loadMobileWorkspaceSession,
    saveMobileWorkspaceSession,
    selectMobileWorkspaceSession,
  } from "./mobile-workspace-session.js";

  interface Props {
    onWorkspaceTabChange?: (workspace: WorkspaceTab | null) => void;
    workspaceId: string;
    hostKey?: string | undefined;
    visible?: boolean;
    onBack: () => void;
    onMissing: () => void;
    onOpenItem: () => void;
  }

  interface MobileTerminalSession {
    key: string;
    label: string;
    status: string;
    generation: string;
    websocketPath: string;
    cursorWheelInput: boolean;
    runtimeSession: RuntimeSession | null;
  }

  let {
    workspaceId,
    hostKey = undefined,
    visible = true,
    onBack,
    onMissing,
    onOpenItem,
    onWorkspaceTabChange,
  }: Props = $props();
  const appRuntime = getAppRuntime();
  const { events: eventsStore, settings: settingsStore } = getStores();
  const runtimeOwner = makeWorkspaceRuntimeOwner("mobile-workspace");
  const presenterID = makeWorkspaceRuntimePresenterID();
  let queuedLaunchRead: symbol | undefined;

  let workspace = $state.raw<WorkspaceDetail | null>(null);
  $effect(() => {
    onWorkspaceTabChange?.(
      workspace
        ? { hostKey: workspace.fleet_host_key, id: workspace.id, name: mobileWorkspaceDisplayName(workspace) }
        : null,
    );
    return () => onWorkspaceTabChange?.(null);
  });
  const usableWorkspace = $derived(
    workspace?.id === workspaceId &&
      workspace.fleet_host_key === hostKey &&
      workspace.status !== "deleting" &&
      workspace.status !== "deletion_failed" &&
      !isWorkspaceDeletionPending(workspaceId, hostKey) &&
      !(hostKey === undefined && isWorkspaceIdDeleted(workspaceId))
      ? workspace
      : null,
  );
  $effect(() => {
    if (visible && documentVisible() && usableWorkspace) {
      reportWorkspaceOpened(appRuntime, usableWorkspace.item_type);
    }
  });
  let workspaceReadinessGeneration = 0;
  let runtime = $state.raw<WorkspaceRuntimeState | null>(null);
  let selectedSessionKey = $state<string | null>(null);
  // Set while a fallback stands in for the wanted session, which the answer
  // still loading may contain. A provisional choice is never saved.
  let provisionalSelection = false;
  let ownedHostKeys: SessionHostKey[] = [];
  let runtimeErrorAttempt = $state(0);
  let loadError = $state<string | null>(null);
  let runtimeError = $state<string | null>(null);
  let launchingTarget = $state<string | null>(null);
  let stoppingSession = $state<string | null>(null);
  let retryingSetup = $state(false);
  let stopSession = $state.raw<RuntimeSession | null>(null);
  type MobileTerminalDeletePrompt =
    | { kind: "delete" }
    | { kind: "force"; detail: string }
    | { kind: "commits"; commitCount: number; discardToken?: string | undefined; detail: string };
  let deletePrompt = $state<MobileTerminalDeletePrompt | null>(null);
  let deletingWorkspace = $state(false);
  let launchSheetOpen = $state(false);
  let quickActionsSheetOpen = $state(false);
  let terminalOptionsOpen = $state(false);
  let terminalOptionsSaving = $state(false);
  let terminalSettingsDialogOpen = $state(false);
  let terminalSettings = $state<TerminalSettingsType>(settingsStore.getTerminalSettings());
  let composedInput = $state("");
  let inputError = $state<string | null>(null);
  let composerInput = $state<HTMLTextAreaElement | null>(null);
  let composerOpen = $state(false);
  let specialKeysOpen = $state(false);
  let composerDragStartY: number | null = null;

  const sessions = $derived(mobileTerminalSessions(runtime, workspace));
  const launchTargets = $derived(runtime?.launch_targets ?? []);
  const availableLaunchTargets = $derived(sortLaunchTargets(launchTargets.filter((target) => target.available)));
  const sessionOptions = $derived<SelectDropdownOption[]>(
    sessions.map((session) => ({ value: session.key, label: session.label })),
  );
  const selectedSession = $derived(sessions.find((session) => session.key === selectedSessionKey) ?? null);
  const selectedHostKey = $derived(selectedSession ? pooledHostKey(selectedSession) : null);
  const pendingLaunch = $derived(pendingWorkspaceLaunch(workspaceId, hostKey));
  const quickActionLaunch = $derived(quickActionLaunches.get(quickActionWorkspaceKey(workspaceId, hostKey)));
  const quickActionBusy = $derived(quickActionLaunches.has(quickActionWorkspaceKey(workspaceId, hostKey)));
  const supportsHandoff = $derived(hostKey === undefined || hostKey.startsWith("devbox:"));
  const sortedQuickActions = $derived(sortQuickActionsByLabel(settingsStore.getQuickActions(), launchTargets));
  const startingTargetKey = $derived(pendingLaunch?.targetKey ?? quickActionLaunch?.targetKey ?? launchingTarget);
  const startingTargetLabel = $derived(
    launchTargets.find((target) => target.key === startingTargetKey)?.label ?? startingTargetKey,
  );
  let sessionSelectionExplicit = $state(false);
  const showLaunchProgress = $derived(
    startingTargetKey !== null &&
      startingTargetKey !== undefined &&
      !selectedSession?.runtimeSession &&
      !sessionSelectionExplicit,
  );
  const linkedItem = $derived(workspace ? mobileWorkspaceLinkedItem(workspace) : null);
  const linkedItemAccent = $derived(
    workspace && linkedItem ? workspaceItemAccent[workspaceItemState(workspace, linkedItem.itemType)] : undefined,
  );
  const workspaceIdentity = $derived(
    workspace ? mobileWorkspaceIdentity(workspace, hostKey) : hostKey ? `Fleet · ${hostKey}` : "Workspace",
  );

  function target(): WorkspaceRuntimeTarget {
    return { workspaceId, ...(hostKey === undefined ? {} : { hostKey }) };
  }

  function mobileTerminalSessions(
    runtimeState: WorkspaceRuntimeState | null,
    detail: WorkspaceDetail | null,
  ): MobileTerminalSession[] {
    const launched = (runtimeState?.sessions ?? []).map((session) => ({
      key: session.key,
      label: session.label,
      status: session.status,
      generation: session.created_at,
      websocketPath: workspaceSessionWebSocketPath(workspaceId, session.key, hostKey),
      cursorWheelInput: session.kind === "agent",
      runtimeSession: session,
    }));
    if (detail?.status !== "ready" || hostKey !== undefined) return launched;
    return [
      ...launched,
      {
        key: workspaceBaseSessionKey(detail.id),
        label: "Workspace",
        status: "running",
        generation: detail.created_at,
        websocketPath: workspaceTmuxWebSocketPath(workspaceId, hostKey),
        cursorWheelInput: false,
        runtimeSession: null,
      },
    ];
  }

  const selectedChat = $derived(
    selectedSession?.runtimeSession?.kind === "acp" || selectedSession?.runtimeSession?.kind === "t3code",
  );
  // Shells never take quick-action prompts as input; an ACP chat (even parked,
  // since its first message starts its agent) or a running terminal/T3 Code agent does.
  const quickActionTargetSession = $derived.by((): RuntimeSession | null => {
    const session = selectedSession?.runtimeSession;
    if (!session) return null;
    if (session.kind === "acp") {
      return session.status === "running" || session.status === "parked" ? session : null;
    }
    if ((session.kind === "agent" || session.kind === "t3code") && session.status === "running" && supportsHandoff) {
      return session;
    }
    return null;
  });
  const visibleQuickActions = $derived(
    quickActionTargetSession !== null
      ? sortedQuickActions
      : supportsHandoff
        ? sortedQuickActions.filter((action) => quickActionTarget(action, launchTargets)?.available === true)
        : [],
  );
  const sharedLabels = $derived(sharedQuickActionLabels(visibleQuickActions));

  function quickActionPromptPreview(prompt: string): string {
    return (
      prompt
        .split(/\r?\n|\r/)
        .map((line) => line.trim())
        .find((line) => line !== "") ?? ""
    );
  }

  function pooledHostKey(session: MobileTerminalSession): SessionHostKey {
    return sessionHostKey(workspaceId, hostKey, session.key, session.generation);
  }

  function failureMessage(failure: unknown, fallback: string): string {
    if (failure instanceof ApiProblemError) return apiErrorMessage(failure.problem, fallback);
    return failure instanceof Error ? failure.message : fallback;
  }

  function handleWorkspaceMissing(): void {
    onMissing();
  }

  function releaseOwnedSessions(): void {
    for (const key of ownedHostKeys) noteSessionReleased(key);
    ownedHostKeys = [];
  }

  function reconcilePooledSessions(nextSessions: readonly MobileTerminalSession[]): void {
    const desiredKeys = nextSessions.map(pooledHostKey);
    const desired = new Set(desiredKeys);
    for (const session of nextSessions) {
      const pooledKey = pooledHostKey(session);
      noteSessionMounted({
        hostKey: pooledKey,
        ...(hostKey === undefined ? {} : { fleetHostKey: hostKey }),
        websocketPath: session.websocketPath,
        status: session.status,
        kind: session.runtimeSession?.kind,
        label: session.label,
        cursorWheelInput: session.cursorWheelInput,
        reconnectOnExit: session.runtimeSession === null,
        t3codeEnvironmentId: session.runtimeSession?.t3code_environment_id,
        t3codeThreadId: session.runtimeSession?.t3code_thread_id,
      });
    }
    for (const key of ownedHostKeys) {
      if (!desired.has(key)) noteSessionDiscarded(key);
    }
    ownedHostKeys = desiredKeys;
  }

  function applyVisibleSessions(
    nextSessions: readonly MobileTerminalSession[],
    {
      previousSelectedHostKey = selectedHostKey,
      launchedKey,
    }: {
      previousSelectedHostKey?: SessionHostKey | null;
      launchedKey?: string | undefined;
    } = {},
  ): void {
    const preferred =
      launchedKey ??
      (provisionalSelection ? null : selectedSessionKey) ??
      loadMobileWorkspaceSession(workspaceId, hostKey);
    reconcilePooledSessions(nextSessions);
    const nextSelectedSessionKey = selectMobileWorkspaceSession(nextSessions, preferred);
    const nextSelectedSession = nextSessions.find((session) => session.key === nextSelectedSessionKey);
    const nextSelectedHostKey = nextSelectedSession ? pooledHostKey(nextSelectedSession) : null;
    if (previousSelectedHostKey !== null && nextSelectedHostKey !== previousSelectedHostKey) {
      composedInput = "";
      inputError = null;
      composerOpen = false;
      specialKeysOpen = false;
    }
    selectedSessionKey = nextSelectedSessionKey;
    // The base shell comes with the workspace details, the rest with the runtime.
    const sessionsComplete = runtime !== null && (hostKey !== undefined || workspace?.status === "ready");
    provisionalSelection = !sessionsComplete && nextSelectedSessionKey !== preferred;
    if (!provisionalSelection) saveMobileWorkspaceSession(workspaceId, hostKey, selectedSessionKey);
  }

  function applyWorkspace(next: WorkspaceDetail): void {
    workspace = next;
    if (next.status === "ready" && hostKey === undefined) applyVisibleSessions(mobileTerminalSessions(runtime, next));
  }

  function applyRuntime(
    next: WorkspaceRuntimeState,
    { authoritative = true, launchedKey }: { authoritative?: boolean; launchedKey?: string } = {},
  ): void {
    const previousSelectedHostKey = selectedHostKey;
    runtime = next;
    if (
      stopSession &&
      !next.sessions.some(
        (session) => session.key === stopSession?.key && session.created_at === stopSession?.created_at,
      )
    ) {
      stopSession = null;
    }
    applyVisibleSessions(mobileTerminalSessions(next, workspace), { previousSelectedHostKey, launchedKey });
    runtimeError = null;
    if (authoritative) {
      for (const session of next.sessions) {
        completeAcceptedWorkspaceLaunch(workspaceId, hostKey, session.key);
      }
    }
  }

  function reconcileQueuedWorkspaceLaunch(next: WorkspaceRuntimeState): void {
    const pending = pendingWorkspaceLaunch(workspaceId, hostKey);
    if (
      workspace?.id !== workspaceId ||
      workspace.fleet_host_key !== hostKey ||
      workspace.status !== "ready" ||
      pending?.phase !== "queued" ||
      isWorkspaceDeletionPending(workspaceId, hostKey) ||
      (hostKey === undefined && isWorkspaceIdDeleted(workspaceId))
    )
      return;
    if (pending.origin === "create" && next.sessions.length > 0) {
      discardWorkspaceLaunch(workspaceId, hostKey);
      return;
    }
    const launchTarget = next.launch_targets.find((candidate) => candidate.key === pending.targetKey);
    if (
      !launchTarget ||
      (launchTarget.kind !== "agent" && launchTarget.kind !== "acp" && launchTarget.kind !== "t3code") ||
      !launchTarget.available
    ) {
      if (discardWorkspaceLaunch(workspaceId, hostKey) !== null) {
        showFlash(
          `Agent "${pending.targetKey}" could not launch: ${launchTarget?.disabled_reason ?? "not available"}`,
          { tone: "danger" },
        );
        reportWorkspaceOpenError(appRuntime);
      }
      return;
    }
    const claim = claimWorkspaceLaunch(workspaceId, hostKey);
    if (claim) launch(claim.targetKey, claim, next);
  }

  function requestSessionFocusForSelection(): void {
    const session = sessions.find((candidate) => candidate.key === selectedSessionKey);
    if (session) requestSessionFocus(pooledHostKey(session), { soft: true });
  }

  // The page stays mounted behind other routes, so only a shown page views.
  function viewingNow(): boolean {
    return visible && document.visibilityState === "visible";
  }

  function readRuntime(force = false, viewing = false) {
    const id = workspaceId;
    const activeHostKey = hostKey;
    const admission =
      workspace?.id === id &&
      workspace.fleet_host_key === activeHostKey &&
      workspace.status === "ready" &&
      pendingWorkspaceLaunch(id, activeHostKey)?.phase === "queued"
        ? Symbol("queued-launch-read")
        : undefined;
    return Effect.gen(function* () {
      if (admission !== undefined) queuedLaunchRead = admission;
      const workflow = yield* WorkspaceRuntimeWorkflow;
      const result = yield* workflow.read(runtimeOwner, id, activeHostKey, { force, viewing });
      if (Option.isSome(result) && workspaceId === id && hostKey === activeHostKey) {
        yield* Effect.sync(() => {
          applyRuntime(result.value);
          if (admission !== undefined) reconcileQueuedWorkspaceLaunch(result.value);
        });
      }
    }).pipe(
      Effect.catch((failure) =>
        Effect.sync(() => {
          if (workspaceId !== id || hostKey !== activeHostKey) return;
          if (failure instanceof ApiProblemError && failure.problem.code === ProblemCodes.workspaceNotFound) {
            handleWorkspaceMissing();
            return;
          }
          if (force) runtimeErrorAttempt += 1;
          runtimeError = failureMessage(failure, "Runtime unavailable");
        }),
      ),
      Effect.ensuring(
        Effect.sync(() => {
          if (queuedLaunchRead === admission) queuedLaunchRead = undefined;
        }),
      ),
    );
  }

  // Background reloads only refresh metadata for a terminal already on
  // screen, so a transient failure keeps that terminal instead of replacing it.
  function loadWorkspace({ background = false }: { background?: boolean } = {}) {
    const id = workspaceId;
    const activeHostKey = hostKey;
    return Effect.gen(function* () {
      const readinessGeneration = workspaceReadinessGeneration;
      const detail = yield* loadMobileWorkspaceDetail(id, activeHostKey);
      yield* Effect.sync(() => {
        if (workspaceId !== id || hostKey !== activeHostKey) return;
        // Keep accepted readiness when an earlier setup snapshot arrives late.
        if (
          detail.status === "creating" &&
          workspace?.id === id &&
          workspace.fleet_host_key === activeHostKey &&
          workspace.status === "ready" &&
          readinessGeneration !== workspaceReadinessGeneration
        )
          return;
        applyWorkspace(detail);
        loadError = null;
      });
    }).pipe(
      Effect.catch((failure) =>
        Effect.sync(() => {
          if (workspaceId !== id || hostKey !== activeHostKey) return;
          if (failure instanceof ApiProblemError && failure.problem.code === ProblemCodes.workspaceNotFound) {
            handleWorkspaceMissing();
            return;
          }
          if (background && workspace?.id === id && workspace.fleet_host_key === activeHostKey) return;
          loadError = failureMessage(failure, hostKey ? "Fleet workspace unavailable" : "Workspace unavailable");
        }),
      ),
    );
  }

  function loadWorkspaceAndRuntime() {
    return Effect.all(
      [
        loadWorkspace(),
        // A queued launch needs its runtime read after setup is ready. That same
        // response supplies admission and the workflow's lost-response baseline.
        pendingWorkspaceLaunch(workspaceId, hostKey)?.phase === "queued"
          ? Effect.void
          : readRuntime(false, viewingNow()),
      ],
      { concurrency: "unbounded", discard: true },
    );
  }

  function observeMutation(state: WorkspaceRuntimeMutationState): Effect.Effect<boolean> {
    return Effect.sync(() => {
      if (state.operation === "Launch") {
        if (state.kind === "pending") launchingTarget = state.request.targetKey;
        else if (state.kind === "succeeded") {
          launchingTarget = null;
          launchSheetOpen = false;
          const current = runtime ?? { launch_targets: [], sessions: [] };
          applyRuntime(
            {
              ...current,
              sessions: [...current.sessions.filter((session) => session.key !== state.session.key), state.session],
            },
            { authoritative: false, launchedKey: state.session.key },
          );
          requestRuntimeRefresh();
        } else if (state.kind === "failed" || state.kind === "uncertain") {
          launchingTarget = null;
          showMutationFailure(state, "Launch failed");
        }
      }
      if (state.operation === "Stop") {
        if (state.kind === "pending") stoppingSession = state.request.sessionKey;
        else if (state.kind === "succeeded") {
          stoppingSession = null;
          stopSession = null;
          const current = runtime;
          if (current) {
            applyRuntime({
              ...current,
              sessions: current.sessions.filter((session) => session.key !== state.request.sessionKey),
            });
          }
          requestRuntimeRefresh();
        } else if (state.kind === "failed" || state.kind === "uncertain") {
          stoppingSession = null;
          stopSession = null;
          showMutationFailure(state, "Stop failed");
        }
      }
      if (state.operation === "RetrySetup") {
        if (state.kind === "pending") {
          retryingSetup = true;
          runtimeError = null;
        } else if (state.kind === "succeeded") {
          retryingSetup = false;
          applyWorkspace(state.workspace);
          if (state.workspace.status === "ready") requestRuntimeRefresh();
        } else if (state.kind === "failed" || state.kind === "uncertain") {
          retryingSetup = false;
          showMutationFailure(state, "Retry failed");
        }
      }
      return true;
    });
  }

  function showMutationFailure(
    state: Extract<WorkspaceRuntimeMutationState, { kind: "failed" | "uncertain" }>,
    fallback: string,
  ): void {
    const message = failureMessage(state.error, fallback);
    showFlash(message, { tone: "danger" });
    if (state.operation === "Launch") reportWorkspaceOpenError(appRuntime);
  }

  function requestRuntimeRefresh(): void {
    appRuntime.runCommand(readRuntime(true), {
      operation: "refresh mobile workspace runtime",
      safeContext: { workspaceId, remote: Boolean(hostKey) },
      onFailure: () => undefined,
    });
  }

  function refreshWorkspaceState() {
    return Effect.gen(function* () {
      if (workspace?.status !== "ready") yield* loadWorkspace();
      if (workspace?.status === "ready") yield* readRuntime(false, viewingNow());
    });
  }

  function retryWorkspaceSetup(): void {
    if (!workspace || workspace.status !== "error" || retryingSetup) return;
    retryingSetup = true;
    runtimeError = null;
    appRuntime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* WorkspaceRuntimeWorkflow;
        yield* workflow.retrySetup(target());
      }),
      {
        operation: "retry mobile workspace setup",
        safeContext: { workspaceId, remote: Boolean(hostKey) },
        onFailure: (failure) => {
          retryingSetup = false;
          showFlash(failureMessage(failure, "Retry failed"), { tone: "danger" });
        },
      },
    );
  }

  function selectSession(sessionKey: string): void {
    provisionalSelection = false;
    sessionSelectionExplicit = true;
    if (sessionKey !== selectedSessionKey) {
      composedInput = "";
      inputError = null;
      composerOpen = false;
      specialKeysOpen = false;
    }
    selectedSessionKey = sessionKey;
    quickActionsSheetOpen = false;
    terminalOptionsOpen = false;
    saveMobileWorkspaceSession(workspaceId, hostKey, selectedSessionKey);
    requestSessionFocusForSelection();
  }

  function sendComposedInput(): void {
    const key = selectedHostKey;
    if (!key) return;
    if (!sendSessionPastedInput(key, composedInput, "\r")) {
      inputError = "Terminal is reconnecting. Try again in a moment.";
      return;
    }
    composedInput = "";
    inputError = null;
    void tick().then(resizeComposer);
  }

  function sendSpecialKey(keyName: TerminalKey): void {
    const key = selectedHostKey;
    if (!key) return;
    if (!sendSessionKey(key, keyName)) {
      inputError = "Terminal is reconnecting. Try again in a moment.";
    } else {
      inputError = null;
    }
    composerInput?.focus({ preventScroll: true });
  }

  function toggleSpecialKeys(): void {
    specialKeysOpen = !specialKeysOpen;
    composerInput?.focus({ preventScroll: true });
  }

  function resizeComposer(): void {
    const input = composerInput;
    if (!input) return;
    input.style.height = "auto";
    input.style.height = `${input.scrollHeight}px`;
  }

  function handleComposerInput(): void {
    inputError = null;
    resizeComposer();
  }

  function openComposer(): void {
    composerOpen = true;
    void tick().then(() => {
      resizeComposer();
      composerInput?.focus();
    });
  }

  function closeComposer(): void {
    composerInput?.blur();
    composerOpen = false;
    specialKeysOpen = false;
    inputError = null;
  }

  function startComposerDrag(event: PointerEvent): void {
    composerDragStartY = event.clientY;
    const handle = event.currentTarget;
    if (handle instanceof HTMLButtonElement) handle.setPointerCapture(event.pointerId);
  }

  function finishComposerDrag(event: PointerEvent, direction: "open" | "close"): void {
    const handle = event.currentTarget;
    if (handle instanceof HTMLButtonElement && handle.hasPointerCapture(event.pointerId)) {
      handle.releasePointerCapture(event.pointerId);
    }
    const startY = composerDragStartY;
    composerDragStartY = null;
    if (startY === null) return;
    const distance = event.clientY - startY;
    if (direction === "open" && distance < -24) openComposer();
    if (direction === "close" && distance > 24) closeComposer();
  }

  function launch(
    targetKey: string,
    launchClaim?: WorkspaceLaunchClaim,
    admissionRuntime?: WorkspaceRuntimeState,
  ): void {
    if (launchingTarget || stoppingSession || (!launchClaim && pendingLaunch)) return;
    appRuntime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* WorkspaceRuntimeWorkflow;
        yield* workflow.launch(
          target(),
          targetKey,
          "workflow",
          {
            _tag: "Workflow",
            ...(launchClaim
              ? {
                  onSettled: (settlement) => {
                    if (settlement._tag === "Accepted") {
                      const acceptedAt = Date.now();
                      if (acceptWorkspaceLaunch(launchClaim, settlement.sessionKey, acceptedAt)) {
                        const label =
                          launchTargets.find((candidate) => candidate.key === launchClaim.targetKey)?.label ??
                          launchClaim.targetKey;
                        startAcceptedWorkspaceLaunchReconciliation(
                          launchClaim,
                          settlement.sessionKey,
                          acceptedAt,
                          label,
                        );
                      }
                    } else {
                      failWorkspaceLaunch(launchClaim);
                    }
                  },
                }
              : {}),
          },
          admissionRuntime,
        );
      }),
      {
        operation: "launch mobile workspace session",
        safeContext: { workspaceId, targetKey, remote: Boolean(hostKey) },
        onFailure: (failure) => {
          launchingTarget = null;
          if (launchClaim) failWorkspaceLaunch(launchClaim);
          showFlash(failureMessage(failure, "Launch failed"), { tone: "danger" });
          reportWorkspaceOpenError(appRuntime);
        },
      },
    );
  }

  function startAcceptedWorkspaceLaunchReconciliation(
    launchClaim: WorkspaceLaunchClaim,
    sessionKey: string,
    acceptedAt: number,
    label: string,
  ): void {
    const acceptedTarget: WorkspaceRuntimeTarget = {
      workspaceId: launchClaim.workspaceId,
      ...(launchClaim.workspaceHostKey === undefined ? {} : { hostKey: launchClaim.workspaceHostKey }),
    };
    appRuntime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* WorkspaceRuntimeWorkflow;
        yield* workflow.reconcileAcceptedLaunch({
          target: acceptedTarget,
          sessionKey,
          acceptedAt,
          onExpired: Effect.sync(() => {
            if (workspaceId === launchClaim.workspaceId && hostKey === launchClaim.workspaceHostKey) {
              showFlash(`${label} launched, but its session did not become available`, { tone: "danger" });
              reportWorkspaceOpenError(appRuntime);
            }
          }),
        });
      }),
      {
        operation: "reconcile accepted mobile workspace launch",
        safeContext: { workspaceId: launchClaim.workspaceId, remote: Boolean(launchClaim.workspaceHostKey) },
        onFailure: () => undefined,
      },
    );
  }

  function openTerminalOptions(): void {
    if (!workspace || workspace.status !== "ready") return;
    terminalSettings = settingsStore.getTerminalSettings();
    terminalOptionsSaving = false;
    terminalSettingsDialogOpen = false;
    terminalOptionsOpen = true;
  }

  function closeTerminalOptions(): void {
    if (terminalOptionsSaving || terminalSettingsDialogOpen) return;
    terminalOptionsOpen = false;
  }

  function openLaunchSheet(): void {
    if (terminalOptionsSaving) return;
    terminalOptionsOpen = false;
    launchSheetOpen = true;
  }

  function openQuickActionsSheet(): void {
    if (terminalOptionsSaving) return;
    terminalOptionsOpen = false;
    quickActionsSheetOpen = true;
  }

  function sendQuickActionToCurrentSession(action: QuickAction): void {
    const session = quickActionTargetSession;
    if (!session || !usableWorkspace || !selectedHostKey) return;
    quickActionsSheetOpen = false;
    if (session.kind === "acp") {
      if (!sendSessionPrompt(selectedHostKey, action.prompt)) {
        showFlash(`"${action.label}" was not sent: ${session.label} is not connected.`, { tone: "danger" });
      }
      return;
    }
    const id = workspaceId;
    const activeHostKey = hostKey;
    const targetHostKey = selectedHostKey;
    runQuickActionInSession(appRuntime, id, action, session, activeHostKey, () => {
      if (workspaceId === id && hostKey === activeHostKey && selectedHostKey === targetHostKey) {
        requestSessionFocus(targetHostKey, { soft: true });
      }
    });
  }

  function launchQuickAction(action: QuickAction): void {
    if (
      !usableWorkspace ||
      !supportsHandoff ||
      quickActionBusy ||
      launchingTarget !== null ||
      stoppingSession !== null ||
      pendingLaunch !== null
    )
      return;
    quickActionsSheetOpen = false;
    runWorkspaceQuickAction(appRuntime, workspaceId, usableWorkspace.item_type, action, hostKey);
  }

  function promptStopSelectedSession(): void {
    if (selectedSession?.runtimeSession && !stoppingSession && !launchingTarget) {
      terminalOptionsOpen = false;
      stopSession = selectedSession.runtimeSession;
    }
  }

  function stopSelectedSession(): void {
    const session = stopSession;
    if (!session || stoppingSession || launchingTarget) return;
    appRuntime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* WorkspaceRuntimeWorkflow;
        yield* workflow.stop(target(), session.key);
      }),
      {
        operation: "stop mobile workspace session",
        safeContext: { workspaceId, sessionKey: session.key, remote: Boolean(hostKey) },
        onFailure: (failure) => {
          stoppingSession = null;
          stopSession = null;
          showFlash(failureMessage(failure, "Stop failed"), { tone: "danger" });
        },
      },
    );
  }

  function promptDeleteWorkspace(): void {
    if (!usableWorkspace || deletingWorkspace) return;
    terminalOptionsOpen = false;
    deletePrompt = { kind: "delete" };
  }

  function closeDeleteConfirmation(): void {
    if (deletingWorkspace) return;
    deletePrompt = null;
  }

  // A successful delete publishes the deletion, which replaces this route
  // with the workspace list.
  function confirmDeleteWorkspace(
    _event: MouseEvent,
    { discardCommits, discardToken }: { discardCommits: boolean; discardToken?: string | undefined },
  ): void {
    const prompt = deletePrompt;
    if (!prompt || deletingWorkspace) return;
    const force = prompt.kind === "force";
    // A late refusal marks the workspace failed, which usableWorkspace leaves out.
    const current = prompt.kind !== "delete" ? workspace : usableWorkspace;
    if (!current) return;
    const targetHostKey = hostKey;
    deletingWorkspace = true;
    appRuntime.runCommand(
      deleteMobileWorkspace(current, force, discardCommits, discardToken).pipe(
        Effect.tap(() =>
          Effect.sync(() => {
            if (deletePrompt === prompt) deletePrompt = null;
          }),
        ),
        Effect.ensuring(
          Effect.sync(() => {
            deletingWorkspace = false;
          }),
        ),
      ),
      {
        operation: "delete mobile workspace",
        safeContext: { workspaceId: current.id, remote: Boolean(targetHostKey) },
        onFailure: (failure) => {
          if (deletePrompt !== prompt || workspaceId !== current.id || hostKey !== targetHostKey) {
            return;
          }
          const problem = failure instanceof ApiProblemError ? failure.problem : undefined;
          if (!force && problem?.code === ProblemCodes.worktreeDirty) {
            deletePrompt = { kind: "force", detail: failureMessage(failure, "Delete failed.") };
            return;
          }
          if (
            !force &&
            (!discardCommits || Boolean(discardToken)) &&
            problem?.code === ProblemCodes.workspaceHasLocalCommits
          ) {
            deletePrompt = {
              kind: "commits",
              commitCount: problemLocalCommitCount(problem) ?? 1,
              discardToken: problemDiscardToken(problem),
              detail: failureMessage(failure, "Delete failed."),
            };
            return;
          }
          deletePrompt = null;
          showFlash(failureMessage(failure, "Delete failed."), { tone: "danger" });
        },
      },
    );
  }

  $effect(() => {
    if (
      workspace?.id !== workspaceId ||
      workspace.fleet_host_key !== hostKey ||
      workspace.status !== "ready" ||
      pendingLaunch?.phase !== "queued" ||
      launchingTarget ||
      stoppingSession
    )
      return;
    if (
      isWorkspaceDeletionPending(workspaceId, hostKey) ||
      (hostKey === undefined && isWorkspaceIdDeleted(workspaceId))
    )
      return;
    untrack(() => {
      if (queuedLaunchRead === undefined) requestRuntimeRefresh();
    });
  });

  $effect(() => {
    const session = quickActionLaunch?.session;
    const current = runtime ?? { launch_targets: [], sessions: [] };
    if (
      !session ||
      workspace?.id !== workspaceId ||
      workspace.fleet_host_key !== hostKey ||
      workspace.status !== "ready"
    )
      return;
    untrack(() => {
      applyRuntime(
        { ...current, sessions: [...current.sessions.filter((candidate) => candidate.key !== session.key), session] },
        { authoritative: false, launchedKey: session.key },
      );
      quickActionLaunches.delete(quickActionWorkspaceKey(workspaceId, hostKey));
      requestRuntimeRefresh();
    });
  });

  // Item changes are skipped while the retained page is hidden.
  let wasVisible = untrack(() => visible);
  $effect(() => {
    const shown = visible && !wasVisible;
    wasVisible = visible;
    if (!shown) return;
    // Cleanup cancels a pending reload so a late reply cannot reclaim
    // released sessions or navigate away from the next page.
    return untrack(() => {
      if (workspace?.id !== workspaceId) return;
      return appRuntime.runCommand(loadWorkspace({ background: true }), {
        operation: "reload shown mobile workspace",
        safeContext: { workspaceId, remote: Boolean(hostKey) },
        onFailure: () => undefined,
      }).interrupt;
    });
  });

  $effect(() => {
    if (!terminalOptionsOpen) return;
    return untrack(() => pushModalFrame("mobile-workspace-terminal-options", []));
  });

  $effect(() => {
    if (!launchSheetOpen) return;
    return untrack(() => pushModalFrame("mobile-workspace-launch-session", []));
  });

  $effect(() => {
    if (!quickActionsSheetOpen) return;
    return untrack(() => pushModalFrame("mobile-workspace-quick-actions", []));
  });

  $effect(() => {
    const activeWorkspaceId = workspaceId;
    const activeHostKey = hostKey;
    const activeTarget: WorkspaceRuntimeTarget = {
      workspaceId: activeWorkspaceId,
      ...(activeHostKey === undefined ? {} : { hostKey: activeHostKey }),
    };
    workspaceReadinessGeneration += 1;
    sessionSelectionExplicit = false;
    workspace = null;
    runtime = null;
    launchingTarget = null;
    selectedSessionKey = loadMobileWorkspaceSession(activeWorkspaceId, activeHostKey);
    provisionalSelection = false;
    loadError = null;
    runtimeError = null;
    composedInput = "";
    inputError = null;
    composerOpen = false;
    specialKeysOpen = false;
    launchSheetOpen = false;
    quickActionsSheetOpen = false;
    terminalOptionsOpen = false;
    terminalOptionsSaving = false;
    terminalSettingsDialogOpen = false;
    retryingSetup = false;
    deletePrompt = null;
    releaseOwnedSessions();

    const execution = untrack(() =>
      appRuntime.runCommand(
        Effect.scoped(
          Effect.gen(function* () {
            const initialLoad = yield* Deferred.make<void>();
            const workflow = yield* WorkspaceRuntimeWorkflow;
            yield* workflow.claimPresenter(activeTarget, presenterID, observeMutation, {
              presentationIsCurrent: () => workspaceId === activeWorkspaceId && hostKey === activeHostKey,
            });
            yield* Effect.addFinalizer(() =>
              workflow.releasePresenter(activeTarget, presenterID).pipe(Effect.andThen(workflow.release(runtimeOwner))),
            );
            yield* Effect.forkChild(
              workspaceEventStream(eventsStore.subscribeWorkspaceEvents).pipe(
                Stream.runForEach((event) => {
                  if (event._tag === "Open") {
                    // Opening a live stream is not invalidation. Only recover
                    // enrichment that may have completed before subscribing.
                    return Deferred.await(initialLoad).pipe(
                      Effect.andThen(
                        Effect.suspend(() =>
                          workspace?.enrichment_status === "pending" ? loadWorkspace() : Effect.void,
                        ),
                      ),
                      Effect.forkChild,
                      Effect.asVoid,
                    );
                  }
                  if (
                    event._tag === "Status" &&
                    (event.workspaceId === undefined || event.workspaceId === activeWorkspaceId)
                  ) {
                    return Effect.sync(() => {
                      if (
                        activeHostKey === undefined &&
                        event.workspaceId === activeWorkspaceId &&
                        event.status === "ready" &&
                        workspace?.id === activeWorkspaceId &&
                        workspace.status === "creating" &&
                        !isWorkspaceDeletionPending(activeWorkspaceId, activeHostKey) &&
                        !isWorkspaceIdDeleted(activeWorkspaceId)
                      ) {
                        workspaceReadinessGeneration += 1;
                        applyWorkspace({ ...workspace, status: "ready" });
                        if (pendingWorkspaceLaunch(activeWorkspaceId, activeHostKey)?.phase !== "queued") {
                          requestRuntimeRefresh();
                        }
                      }
                    }).pipe(Effect.andThen(loadWorkspace()), Effect.forkChild, Effect.asVoid);
                  }
                  if (event._tag === "ReconnectStale") {
                    return loadWorkspaceAndRuntime().pipe(Effect.forkChild, Effect.asVoid);
                  }
                  // The linked-item pill colors by PR state, and the poll skips
                  // detail once ready. A hidden page reloads when shown again.
                  const itemMayHaveChanged =
                    event._tag === "ItemDataChanged" ||
                    (event._tag === "Associated" && event.workspaceId === activeWorkspaceId);
                  return itemMayHaveChanged && visible
                    ? loadWorkspace({ background: true }).pipe(Effect.forkChild, Effect.asVoid)
                    : Effect.void;
                }),
              ),
              { startImmediately: true },
            );
            yield* loadWorkspaceAndRuntime();
            yield* Deferred.succeed(initialLoad, undefined);
            yield* Effect.forever(Effect.sleep("5 seconds").pipe(Effect.andThen(refreshWorkspaceState())));
          }),
        ),
        {
          operation: "run mobile workspace terminal",
          safeContext: { workspaceId: activeWorkspaceId, remote: Boolean(activeHostKey) },
          onFailure: (failure) => {
            loadError = failureMessage(failure, "Workspace unavailable");
          },
        },
      ),
    );

    const stopExitListener = onSessionExited((exitedHostKey) => {
      const current = runtime;
      if (!current || !ownedHostKeys.includes(exitedHostKey)) return;
      const exited = current.sessions.find(
        (session) => sessionHostKey(workspaceId, hostKey, session.key, session.created_at) === exitedHostKey,
      );
      if (!exited) return;
      // A chat whose agent died stays parked; the runtime read mounts it again.
      if (exited.kind !== "acp") {
        applyRuntime({ ...current, sessions: current.sessions.filter((session) => session !== exited) });
      }
      requestRuntimeRefresh();
    });
    return () => {
      stopExitListener();
      execution.interrupt();
      releaseOwnedSessions();
    };
  });
</script>

<section class="mobile-workspace-terminal" aria-label="Workspace terminal">
  <header class="mobile-workspace-terminal__toolbar">
    <small class="mobile-workspace-terminal__context" title={workspaceIdentity}>{workspaceIdentity}</small>
    <button type="button" class="mobile-workspace-terminal__back" aria-label="Back to workspaces" onclick={onBack}>
      <ArrowLeftIcon size="20" strokeWidth="2" aria-hidden="true" />
    </button>
    {#if sessions.length > 0}
      <div class="mobile-workspace-terminal__switcher">
        <SelectDropdown
          title={selectedChat ? "Chat session" : "Terminal session"}
          value={selectedSessionKey ?? ""}
          options={sessionOptions}
          onchange={selectSession}
        />
      </div>
    {:else}
      <div class="mobile-workspace-terminal__identity">
        <strong>Workspace terminal</strong>
      </div>
    {/if}
    <div class="mobile-workspace-terminal__actions">
      {#if linkedItem}
        <button
          type="button"
          class="mobile-workspace-terminal__item"
          style:--item-accent={linkedItemAccent}
          aria-label={`Open linked ${linkedItem.itemType === "pr" ? "PR" : "issue"} #${linkedItem.number}`}
          onclick={onOpenItem}
        >
          #{linkedItem.number}
        </button>
      {/if}
      <button
        type="button"
        aria-label={selectedChat ? "Chat options" : "Terminal options"}
        aria-haspopup="dialog"
        aria-expanded={terminalOptionsOpen}
        onclick={openTerminalOptions}
        disabled={!workspace || workspace.status !== "ready"}
      >
        <MoreHorizontalIcon size="20" strokeWidth="2" aria-hidden="true" />
      </button>
      <MobileNavMenu />
    </div>
  </header>

  {#if loadError}
    <ErrorShown kind="workspace_opened" scope={quickActionWorkspaceKey(workspaceId, hostKey)} shown={visible} />
    <div class="mobile-workspace-terminal__state error">
      <strong>{hostKey ? `Fleet · ${hostKey}` : "Workspace unavailable"}</strong>
      <span class="mobile-workspace-terminal__detail" {@attach overlayScrollbars({ axis: "y" })}>{loadError}</span>
      <button
        type="button"
        onclick={() => {
          loadError = null;
          appRuntime.runCommand(loadWorkspaceAndRuntime(), {
            operation: "retry mobile workspace",
            safeContext: { workspaceId, remote: Boolean(hostKey) },
            onFailure: () => undefined,
          });
        }}
      >
        <RefreshCwIcon size="18" aria-hidden="true" />Retry
      </button>
    </div>
  {:else if !workspace}
    <div class="mobile-workspace-terminal__state"><Spinner size={18} /><span>Loading workspace…</span></div>
  {:else if workspace.status !== "ready"}
    <div class="mobile-workspace-terminal__state" class:error={workspace.status === "error"}>
      <strong>
        {workspace.status === "creating"
          ? "Setting up workspace…"
          : workspace.status === "deleting"
            ? "Deleting workspace…"
            : workspace.status === "deletion_failed"
              ? "Workspace deletion failed"
              : "Workspace setup failed"}
      </strong>
      {#if workspace.status === "creating" && startingTargetKey}
        <Spinner size={18} /><span role="status">Preparing worktree…</span>
      {/if}
      {#if workspace.error_message}
        <span class="mobile-workspace-terminal__detail" {@attach overlayScrollbars({ axis: "y" })}>
          {workspace.error_message}
        </span>
      {/if}
      {#if runtimeError}
        <span class="mobile-workspace-terminal__detail" {@attach overlayScrollbars({ axis: "y" })}>{runtimeError}</span>
      {/if}
      {#if workspace.status === "error"}
        {#if !retryingSetup}
          <ErrorShown kind="workspace_opened" scope={quickActionWorkspaceKey(workspaceId, hostKey)} shown={visible} />
        {/if}
        <button type="button" disabled={retryingSetup} onclick={retryWorkspaceSetup}>
          {#if retryingSetup}<Spinner size={16} />{:else}<RefreshCwIcon size="18" aria-hidden="true" />{/if}
          Retry
        </button>
      {/if}
    </div>
  {:else if showLaunchProgress && !runtimeError}
    <div class="mobile-workspace-terminal__state" role="status">
      <Spinner size={18} /><strong>Starting {startingTargetLabel}…</strong>
      <span>Worktree ready. Waiting for the agent session.</span>
    </div>
  {:else if !runtime && !runtimeError && !selectedHostKey}
    <div class="mobile-workspace-terminal__state"><Spinner size={18} /><span>Loading terminal sessions…</span></div>
  {:else if runtimeError && !runtime && !selectedHostKey}
    <div class="mobile-workspace-terminal__state error">
      <ErrorShown
        kind="workspace_opened"
        scope={`${quickActionWorkspaceKey(workspaceId, hostKey)}:runtime:${runtimeErrorAttempt}`}
        shown={visible}
      />
      <strong>Terminal runtime unavailable</strong><span>{runtimeError}</span>
      <button type="button" onclick={requestRuntimeRefresh}>
        <RefreshCwIcon size="18" aria-hidden="true" />Reconnect
      </button>
    </div>
  {:else if selectedHostKey}
    <div
      class="mobile-workspace-terminal__stage"
      aria-label={`Selected terminal: ${selectedSession?.label ?? "Terminal"}`}
    >
      {#if runtimeError}
        <div class="mobile-workspace-terminal__runtime-error" role="status">
          <ErrorShown
            kind="workspace_opened"
            scope={`${quickActionWorkspaceKey(workspaceId, hostKey)}:runtime:${runtimeErrorAttempt}`}
            shown={visible}
          />
          <span><strong>Runtime sessions unavailable</strong><small>{runtimeError}</small></span>
          <button type="button" aria-label="Retry runtime sessions" onclick={requestRuntimeRefresh}>
            <RefreshCwIcon size="16" aria-hidden="true" />Retry
          </button>
        </div>
      {/if}
      <div class="mobile-workspace-terminal__viewport" data-terminal-software-keyboard="manual">
        <SessionTerminalSlot hostKey={selectedHostKey} {visible} />
      </div>
      {#if !selectedChat}
        {#if composerOpen}
          <form
            class="mobile-workspace-terminal__composer"
            onsubmit={(event) => {
              event.preventDefault();
              sendComposedInput();
            }}
          >
            <button
              type="button"
              class="mobile-workspace-terminal__composer-handle"
              aria-label="Collapse terminal composer"
              onclick={closeComposer}
              onpointerdown={startComposerDrag}
              onpointerup={(event) => finishComposerDrag(event, "close")}
              onpointercancel={() => (composerDragStartY = null)}
            >
              <span aria-hidden="true"></span>
              <ChevronDownIcon size="16" aria-hidden="true" />
            </button>
            {#if specialKeysOpen}
              <div
                class="mobile-workspace-terminal__special-keys"
                role="group"
                aria-label="Special terminal keys"
                {@attach overlayScrollbars({ axis: "x", visibility: "never" })}
              >
                <button type="button" aria-label="Escape" onclick={() => sendSpecialKey("Escape")}>Esc</button>
                <button type="button" onclick={() => sendSpecialKey("Tab")}>Tab</button>
                <button type="button" aria-label="Arrow left" onclick={() => sendSpecialKey("ArrowLeft")}>
                  <ArrowLeftIcon size="18" aria-hidden="true" />
                </button>
                <button type="button" aria-label="Arrow up" onclick={() => sendSpecialKey("ArrowUp")}>
                  <ArrowUpIcon size="18" aria-hidden="true" />
                </button>
                <button type="button" aria-label="Arrow down" onclick={() => sendSpecialKey("ArrowDown")}>
                  <ArrowDownIcon size="18" aria-hidden="true" />
                </button>
                <button type="button" aria-label="Arrow right" onclick={() => sendSpecialKey("ArrowRight")}>
                  <ArrowRightIcon size="18" aria-hidden="true" />
                </button>
                <button type="button" aria-label="Space" onclick={() => sendSpecialKey("Space")}>
                  <SpaceIcon size="18" aria-hidden="true" />
                </button>
                <button type="button" aria-label="Return" onclick={() => sendSpecialKey("Enter")}>
                  <CornerDownLeftIcon size="18" aria-hidden="true" />
                </button>
              </div>
            {/if}
            <textarea
              bind:this={composerInput}
              aria-label="Terminal command"
              bind:value={composedInput}
              autocomplete="off"
              autocapitalize="none"
              oninput={handleComposerInput}
              rows="1"
              spellcheck="false"
              placeholder="Type terminal input"
            ></textarea>
            <button
              type="button"
              class="mobile-workspace-terminal__special-keys-toggle"
              aria-label={specialKeysOpen ? "Hide special terminal keys" : "Show special terminal keys"}
              aria-expanded={specialKeysOpen}
              onclick={toggleSpecialKeys}
            >
              <KeyboardIcon size="20" aria-hidden="true" />
            </button>
            <button type="submit" class="mobile-workspace-terminal__send" aria-label="Send terminal input">Send</button>
            {#if inputError}<small role="status">{inputError}</small>{/if}
          </form>
        {:else}
          <button
            type="button"
            class="mobile-workspace-terminal__composer-toggle"
            aria-label="Open terminal composer"
            onclick={openComposer}
            onpointerdown={startComposerDrag}
            onpointerup={(event) => finishComposerDrag(event, "open")}
            onpointercancel={() => (composerDragStartY = null)}
          >
            <span aria-hidden="true"></span>
            Compose
            <ChevronUpIcon size="16" aria-hidden="true" />
          </button>
        {/if}
      {/if}
    </div>
  {:else}
    <div class="mobile-workspace-terminal__empty">
      <div><strong>No terminal sessions</strong><span>Launch an agent or shell in this workspace.</span></div>
      <div class="mobile-workspace-terminal__launch-grid">
        {#each availableLaunchTargets as target (target.key)}
          <button
            type="button"
            disabled={launchingTarget !== null || pendingLaunch !== null}
            onclick={() => launch(target.key)}
          >
            {#if launchingTarget === target.key}<Spinner size={16} />{/if}
            {target.kind === "plain_shell" ? "Shell" : target.label}
          </button>
        {/each}
      </div>
    </div>
  {/if}
</section>

{#if terminalOptionsOpen}
  <Modal
    title={selectedChat ? "Chat options" : "Terminal options"}
    ariaLabel={selectedChat ? "Chat options" : "Terminal options"}
    closeLabel={selectedChat ? "Close chat options" : "Close terminal options"}
    width="min(100%, 38rem)"
    maxWidth="100%"
    onclose={closeTerminalOptions}
  >
    <div class="mobile-terminal-options-sheet">
      <div class="mobile-terminal-options-sheet__actions">
        <button
          type="button"
          disabled={
            terminalOptionsSaving || launchingTarget !== null || stoppingSession !== null || pendingLaunch !== null
          }
          onclick={openLaunchSheet}
        >
          <span>
            <PlusIcon size="18" strokeWidth="2" aria-hidden="true" />{selectedChat ? "New session" : "New terminal"}
          </span>
          <small>Launch a shell or configured agent.</small>
        </button>
        {#if visibleQuickActions.length > 0}
          <button
            type="button"
            disabled={
              terminalOptionsSaving ||
              (quickActionTargetSession === null &&
                (quickActionBusy || launchingTarget !== null || stoppingSession !== null || pendingLaunch !== null))
            }
            onclick={openQuickActionsSheet}
          >
            <span><ZapIcon size="18" strokeWidth="2" aria-hidden="true" />Quick actions</span>
            <small>
              {#if quickActionTargetSession && supportsHandoff}
                Send a prompt to {quickActionTargetSession.label} or launch a new session.
              {:else if quickActionTargetSession}
                Send a prompt to {quickActionTargetSession.label}.
              {:else}
                Launch an agent with a preset prompt.
              {/if}
            </small>
          </button>
        {/if}
      </div>

      {#if selectedSession?.runtimeSession}
        <div class="mobile-terminal-options-sheet__danger">
          <button
            type="button"
            aria-label={`Stop ${selectedChat ? "chat" : "terminal"} ${selectedSession.runtimeSession.label}`}
            disabled={terminalOptionsSaving || stoppingSession !== null || launchingTarget !== null}
            onclick={promptStopSelectedSession}
          >
            {#if stoppingSession === selectedSession.runtimeSession.key}
              <Spinner size={16} />
            {:else}
              <SquareIcon size="17" strokeWidth="2" aria-hidden="true" />
            {/if}
            {selectedChat ? "Stop chat…" : "Stop terminal…"}
          </button>
          <small>Terminates the process running in {selectedSession.runtimeSession.label}.</small>
        </div>
      {/if}

      {#if usableWorkspace}
        <div class="mobile-terminal-options-sheet__danger">
          <button
            type="button"
            disabled={
              terminalOptionsSaving || deletingWorkspace || stoppingSession !== null || launchingTarget !== null
            }
            onclick={promptDeleteWorkspace}
          >
            <Trash2Icon size="17" strokeWidth="2" aria-hidden="true" />
            Delete workspace…
          </button>
          <small>Removes the worktree and every session in this workspace.</small>
        </div>
      {/if}

      {#if !selectedChat}
        <section class="mobile-terminal-options-sheet__settings" aria-labelledby="mobile-terminal-settings-heading">
          <h3 id="mobile-terminal-settings-heading">Appearance and behavior</h3>
          <TerminalSettings
            terminal={terminalSettings}
            compact={true}
            livePreview={true}
            onUpdate={(updated) => {
              terminalSettings = updated;
            }}
            onSavingChange={(saving) => {
              terminalOptionsSaving = saving;
            }}
            onFontDialogOpenChange={(open) => {
              terminalSettingsDialogOpen = open;
            }}
          />
        </section>
      {/if}
    </div>
  </Modal>
{/if}

{#if launchSheetOpen}
  <Modal
    title="Launch session"
    ariaLabel="Launch workspace session"
    closeLabel="Close launch session"
    width="min(100%, 38rem)"
    maxWidth="100%"
    onclose={() => (launchSheetOpen = false)}
  >
    <div class="mobile-terminal-sheet">
      <small class="mobile-terminal-sheet__branch">{workspace?.git_head_ref ?? workspaceId}</small>
      <div class="mobile-terminal-sheet__targets">
        {#each availableLaunchTargets as target (target.key)}
          <button
            type="button"
            disabled={launchingTarget !== null || pendingLaunch !== null}
            onclick={() => launch(target.key)}
          >
            <span>
              <strong>
                <LaunchTargetName
                  {target}
                  label={target.kind === "plain_shell" ? "Shell" : target.label}
                  iconSize={16}
                />
              </strong><small>{target.source}</small>
            </span>
            {#if launchingTarget === target.key}
              <Spinner size={16} />
            {:else}
              <PlusIcon size="18" aria-hidden="true" />
            {/if}
          </button>
        {/each}
        {#if availableLaunchTargets.length === 0}<p>No launch targets are available for this workspace.</p>{/if}
      </div>
    </div>
  </Modal>
{/if}

{#if quickActionsSheetOpen}
  <Modal
    title="Quick actions"
    ariaLabel="Quick actions"
    closeLabel="Close quick actions"
    width="min(100%, 38rem)"
    maxWidth="100%"
    onclose={() => (quickActionsSheetOpen = false)}
  >
    <div class="mobile-terminal-sheet">
      {#if quickActionTargetSession}
        <p class="mobile-terminal-sheet__hint">
          {#if supportsHandoff}
            Send to {quickActionTargetSession.label}, or launch a new session.
          {:else}
            Send to {quickActionTargetSession.label}.
          {/if}
        </p>
      {:else}
        <small class="mobile-terminal-sheet__branch">{workspace?.git_head_ref ?? workspaceId}</small>
      {/if}
      <div class="mobile-terminal-sheet__targets">
        {#each visibleQuickActions as action (quickActionKey(action))}
          {@const target = quickActionTarget(action, launchTargets)}
          {@const agentLabel = quickActionAgentLabel(action, launchTargets)}
          {@const shared = sharedLabels.has(action.label.trim().toLowerCase())}
          {@const preview = quickActionPromptPreview(action.prompt)}
          {#if quickActionTargetSession}
            {@const showLaunch = supportsHandoff && target?.available}
            {@const showAgentHint = shared && !showLaunch}
            <div class="mobile-terminal-sheet__quick-row">
              <button
                type="button"
                class="mobile-terminal-sheet__quick-send"
                aria-label={
                  shared
                    ? `Send ${action.label} (${agentLabel}) to ${quickActionTargetSession.label}`
                    : `Send ${action.label} to ${quickActionTargetSession.label}`
                }
                disabled={!usableWorkspace}
                onclick={() => sendQuickActionToCurrentSession(action)}
              >
                <strong>
                  <SendIcon size="15" strokeWidth="2" aria-hidden="true" />
                  <span>{action.label}</span>
                </strong>
                {#if showAgentHint || preview}
                  <small>{showAgentHint ? (preview ? `${agentLabel} · ${preview}` : agentLabel) : preview}</small>
                {/if}
              </button>
              {#if showLaunch && target}
                <button
                  type="button"
                  class="mobile-terminal-sheet__quick-launch"
                  aria-label={`Launch ${action.label} in new ${target.label} session`}
                  title={`Launch new ${target.label} session`}
                  disabled={
                    !usableWorkspace ||
                    quickActionBusy ||
                    launchingTarget !== null ||
                    stoppingSession !== null ||
                    pendingLaunch !== null
                  }
                  onclick={() => launchQuickAction(action)}
                >
                  <PlusIcon size="13" strokeWidth="2.2" aria-hidden="true" />
                  <LaunchTargetName
                    {target}
                    label={target.label}
                    iconSize={14}
                    fallbackIcon
                    loading={quickActionLaunch?.targetKey === action.agent}
                  />
                </button>
              {/if}
            </div>
          {:else if target}
            <button
              type="button"
              aria-label={shared ? `${action.label} ${target.label}` : action.label}
              disabled={
                !usableWorkspace ||
                quickActionBusy ||
                launchingTarget !== null ||
                stoppingSession !== null ||
                pendingLaunch !== null
              }
              onclick={() => launchQuickAction(action)}
            >
              <span>
                <strong><LaunchTargetName {target} label={action.label} iconSize={16} fallbackIcon /></strong>
                <small>{preview ? `${target.label} · ${preview}` : target.label}</small>
              </span>
              {#if quickActionLaunch?.targetKey === action.agent}
                <Spinner size={16} />
              {:else}
                <PlusIcon size="18" aria-hidden="true" />
              {/if}
            </button>
          {/if}
        {/each}
        {#if visibleQuickActions.length === 0}<p>No quick actions are available for this workspace.</p>{/if}
      </div>
    </div>
  </Modal>
{/if}

<ConfirmDialog
  open={stopSession !== null}
  title={selectedChat ? "Stop chat?" : "Stop terminal?"}
  message={stopSession ? `Stop ${selectedChat ? "chat" : "terminal"} "${stopSession.label}"?` : ""}
  hint={
    selectedChat
      ? "This terminates the agent process running in this chat session."
      : "This terminates the process running in this terminal session."
  }
  confirmLabel={selectedChat ? "Stop chat" : "Stop terminal"}
  pendingLabel="Stopping…"
  busy={stoppingSession !== null}
  tone="danger"
  frameId="mobile-workspace-stop-terminal"
  onCancel={() => (stopSession = null)}
  onConfirm={stopSelectedSession}
/>

<!-- A dirty or local-commit refusal turns the open dialog into the matching retry prompt. -->
{#key deletePrompt}
  <WorkspaceDeleteDialog
    workspaceIds={workspace && hostKey === undefined ? [workspace.id] : []}
    serverCommitCount={deletePrompt?.kind === "commits" ? deletePrompt.commitCount : undefined}
    serverDiscardToken={deletePrompt?.kind === "commits" ? deletePrompt.discardToken : undefined}
    open={deletePrompt !== null}
    title={deletePrompt?.kind === "force" ? "Force delete workspace?" : "Delete workspace?"}
    message={
      workspace
        ? `Delete workspace "${mobileWorkspaceDisplayName(workspace)}"?${deletePrompt?.kind === "force" && deletePrompt.detail ? ` ${deletePrompt.detail}` : ""}`
        : ""
    }
    hint={
      deletePrompt?.kind === "force"
        ? hostKey !== undefined
          ? "This discards uncommitted changes and any commits that exist only in this remote workspace, and removes the managed worktree and runtime sessions."
          : "This discards uncommitted changes and removes the managed worktree and runtime sessions."
        : hostKey !== undefined
          ? "This removes its managed worktree and runtime sessions. Remote hosts running an older Forge may discard unpushed commits."
          : "This removes its managed worktree and runtime sessions."
    }
    confirmLabel={deletePrompt?.kind === "force" ? "Force delete workspace" : "Delete workspace"}
    pendingLabel="Deleting…"
    busy={deletingWorkspace}
    tone="danger"
    frameId="mobile-workspace-terminal-delete"
    onCancel={closeDeleteConfirmation}
    onConfirm={confirmDeleteWorkspace}
  />
{/key}

<style>
  .mobile-workspace-terminal {
    flex: 1;
    min-height: 0;
    display: flex;
    flex-direction: column;
    background: var(--bg-primary);
  }
  .mobile-workspace-terminal__toolbar {
    min-height: 3.5rem;
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    align-items: center;
    column-gap: 0.5rem;
    row-gap: 0.25rem;
    padding: 0.375rem 0.5rem;
    border-bottom: thin solid var(--border-default);
    background: var(--bg-surface);
  }
  .mobile-workspace-terminal__toolbar button {
    min-width: 2.75rem;
    min-height: 2.75rem;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    padding: 0 0.625rem;
    border: thin solid var(--border-default);
    border-radius: var(--radius-md);
    color: var(--text-secondary);
    background: var(--bg-inset);
    font: inherit;
  }
  .mobile-workspace-terminal__toolbar button:focus-visible,
  .mobile-workspace-terminal__empty button:focus-visible,
  .mobile-terminal-sheet button:focus-visible,
  .mobile-terminal-options-sheet button:focus-visible {
    outline: 2px solid var(--accent-blue);
    outline-offset: 2px;
  }
  .mobile-workspace-terminal__context {
    grid-column: 1 / -1;
    min-width: 0;
    overflow: hidden;
    padding: 0 0.25rem;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
    line-height: 1.2;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .mobile-workspace-terminal__back {
    padding: 0 !important;
  }
  .mobile-workspace-terminal__switcher {
    min-width: 0;
    position: relative;
  }
  .mobile-workspace-terminal__switcher :global(.kit-select-dropdown) {
    width: 100%;
    min-width: 0;
  }
  .mobile-workspace-terminal__switcher :global(.kit-select-dropdown__trigger) {
    min-height: 2.75rem;
    padding: 0 2rem 0 0.75rem;
    border-color: var(--border-default);
    border-radius: var(--radius-md);
    color: var(--text-primary);
    font-size: var(--font-size-md);
    font-weight: 650;
  }
  .mobile-workspace-terminal__switcher :global(.kit-select-dropdown__option) {
    min-height: 2.75rem;
    font-size: var(--font-size-md);
  }
  .mobile-workspace-terminal__identity {
    min-width: 0;
  }
  .mobile-workspace-terminal__identity strong {
    display: block;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .mobile-workspace-terminal__identity strong {
    color: var(--text-primary);
    font-size: var(--font-size-md);
  }
  .mobile-workspace-terminal__actions {
    display: flex;
    gap: 0.375rem;
  }
  .mobile-workspace-terminal__item {
    min-width: auto !important;
    min-height: 2rem !important;
    color: color-mix(in srgb, var(--item-accent) 25%, var(--bubble-ink)) !important;
    border-color: color-mix(in srgb, var(--item-accent) 70%, #ffffff) !important;
    background: color-mix(in srgb, var(--item-accent) 70%, #ffffff) !important;
    font-family: var(--font-mono) !important;
    font-weight: 700 !important;
  }
  .mobile-workspace-terminal__stage {
    position: relative;
    flex: 1;
    min-height: 0;
    display: flex;
    flex-direction: column;
    background: var(--terminal-bg, var(--bg-primary));
  }
  .mobile-workspace-terminal__runtime-error {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
    padding: 0.5rem 0.75rem;
    color: var(--text-secondary);
    border-bottom: thin solid var(--border-default);
    background: var(--bg-surface);
    font-size: var(--font-size-sm);
  }
  .mobile-workspace-terminal__runtime-error span {
    min-width: 0;
    display: flex;
    flex-direction: column;
  }
  .mobile-workspace-terminal__runtime-error strong {
    color: var(--text-primary);
  }
  .mobile-workspace-terminal__runtime-error small {
    overflow: hidden;
    color: var(--accent-red);
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .mobile-workspace-terminal__runtime-error button {
    min-height: 2.75rem;
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
    padding: 0 0.75rem;
    color: var(--text-primary);
    border: thin solid var(--border-default);
    border-radius: var(--radius-md);
    background: var(--bg-surface);
    font: inherit;
    font-weight: 650;
  }
  .mobile-workspace-terminal__viewport {
    flex: 1;
    min-height: 0;
    display: flex;
  }
  .mobile-workspace-terminal__composer {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 2.75rem auto;
    align-items: end;
    gap: 0.5rem;
    padding: 0.5rem 0.5rem max(0.5rem, env(safe-area-inset-bottom));
    border-top: thin solid var(--border-default);
    background: var(--bg-surface);
  }
  .mobile-workspace-terminal__composer textarea,
  .mobile-workspace-terminal__send,
  .mobile-workspace-terminal__special-keys-toggle {
    min-height: 2.75rem;
    border: thin solid var(--border-default);
    border-radius: var(--radius-md);
    font: inherit;
  }
  .mobile-workspace-terminal__composer textarea {
    width: 100%;
    min-width: 0;
    max-height: 8rem;
    overflow-y: auto;
    resize: none;
    padding: 0.625rem 0.75rem;
    color: var(--text-primary);
    background: var(--bg-inset);
    font-family: var(--font-mono);
    font-size: var(--font-size-md);
    line-height: 1.4;
  }
  .mobile-workspace-terminal__special-keys-toggle {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    padding: 0;
    color: var(--text-secondary);
    background: var(--bg-inset);
  }
  .mobile-workspace-terminal__special-keys-toggle[aria-expanded="true"] {
    color: var(--accent-blue);
    border-color: var(--accent-blue);
    background: color-mix(in srgb, var(--accent-blue) 12%, var(--bg-inset));
  }
  .mobile-workspace-terminal__send {
    padding: 0 1rem;
    color: var(--text-on-accent);
    border-color: var(--accent-blue);
    background: var(--accent-blue);
    font-weight: 700;
  }
  .mobile-workspace-terminal__special-keys {
    grid-column: 1 / -1;
    display: grid;
    grid-template-columns: repeat(8, minmax(2.75rem, 1fr));
    gap: 0.125rem;
    overflow-x: auto;
  }
  .mobile-workspace-terminal__special-keys button {
    min-width: 2.75rem;
    min-height: 2.75rem;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    padding: 0;
    color: var(--text-primary);
    border: thin solid var(--border-default);
    border-radius: var(--radius-sm);
    background: var(--bg-inset);
    font: inherit;
    font-family: var(--font-mono);
    font-size: var(--font-size-sm);
    font-weight: 650;
  }
  .mobile-workspace-terminal__special-keys button:active {
    border-color: var(--accent-blue);
    background: color-mix(in srgb, var(--accent-blue) 16%, var(--bg-inset));
  }
  .mobile-workspace-terminal__composer-handle {
    grid-column: 1 / -1;
    width: 100%;
    min-height: 1.5rem;
    display: flex;
    align-items: center;
    justify-content: center;
    gap: 0.375rem;
    padding: 0;
    color: var(--text-muted);
    border: 0;
    background: transparent;
    touch-action: none;
  }
  .mobile-workspace-terminal__composer-handle > span,
  .mobile-workspace-terminal__composer-toggle > span {
    width: 2.25rem;
    height: 0.25rem;
    border-radius: 999px;
    background: var(--border-strong);
  }
  .mobile-workspace-terminal__composer-toggle {
    position: absolute;
    z-index: 4;
    left: 50%;
    bottom: max(0.5rem, env(safe-area-inset-bottom));
    min-height: 2.75rem;
    display: grid;
    grid-template-columns: 2.25rem auto 2.25rem;
    align-items: center;
    justify-content: center;
    gap: 0.5rem;
    padding: 0 0.75rem;
    color: var(--text-secondary);
    border: thin solid var(--border-default);
    border-radius: 999px;
    background: color-mix(in srgb, var(--bg-surface) 92%, transparent);
    box-shadow: var(--shadow-md);
    font: inherit;
    font-size: var(--font-size-sm);
    font-weight: 650;
    touch-action: none;
    transform: translateX(-50%);
  }
  .mobile-workspace-terminal__composer-toggle > :global(svg) {
    justify-self: center;
  }
  .mobile-workspace-terminal__composer small {
    grid-column: 1 / -1;
    color: var(--accent-red);
    font-size: var(--font-size-sm);
  }
  .mobile-workspace-terminal__composer textarea:focus-visible,
  .mobile-workspace-terminal__composer button:focus-visible,
  .mobile-workspace-terminal__composer-toggle:focus-visible {
    outline: 2px solid var(--accent-blue);
    outline-offset: 2px;
  }
  .mobile-workspace-terminal__state,
  .mobile-workspace-terminal__empty {
    flex: 1;
    min-height: 0;
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 0.75rem;
    padding: 2rem 1rem;
    color: var(--text-muted);
    text-align: center;
    font-size: var(--font-size-md);
  }
  .mobile-workspace-terminal__state strong,
  .mobile-workspace-terminal__empty strong {
    color: var(--text-primary);
    font-size: var(--font-size-xl);
  }
  .mobile-workspace-terminal__state button {
    min-height: 2.75rem;
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
    padding: 0 1rem;
    border: thin solid var(--border-default);
    border-radius: var(--radius-md);
    color: var(--text-primary);
    background: var(--bg-surface);
    font: inherit;
    font-weight: 650;
  }
  .mobile-workspace-terminal__state.error span {
    max-width: 32rem;
    color: var(--accent-red);
  }
  /* Server errors can be any length; scroll them so the actions stay on screen. */
  .mobile-workspace-terminal__detail {
    max-width: 32rem;
    max-height: min(40vh, 16rem);
    overflow-y: auto;
    overscroll-behavior: contain;
    overflow-wrap: anywhere;
    white-space: pre-line;
  }
  .mobile-workspace-terminal__empty > div:first-child {
    display: flex;
    flex-direction: column;
    gap: 0.375rem;
  }
  .mobile-workspace-terminal__launch-grid {
    width: min(100%, 28rem);
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 0.625rem;
  }
  .mobile-workspace-terminal__launch-grid button {
    min-height: 3rem;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 0.5rem;
    padding: 0 0.75rem;
    border: thin solid var(--border-default);
    border-radius: var(--radius-md);
    color: var(--text-primary);
    background: var(--bg-surface);
    font: inherit;
    font-weight: 650;
  }
  :global(.kit-modal-overlay:has(.mobile-terminal-sheet)),
  :global(.kit-modal-overlay:has(.mobile-terminal-options-sheet)) {
    align-items: flex-end;
  }
  :global(.kit-modal-panel:has(.mobile-terminal-sheet)),
  :global(.kit-modal-panel:has(.mobile-terminal-options-sheet)) {
    max-height: 78vh;
    border-bottom: 0;
    border-radius: var(--radius-lg) var(--radius-lg) 0 0;
  }
  :global(.kit-modal-body:has(> .mobile-terminal-sheet)) {
    padding: 0 0 max(1rem, env(safe-area-inset-bottom));
  }
  .mobile-terminal-sheet__branch {
    display: block;
    overflow: hidden;
    padding: 0.625rem 0.875rem;
    color: var(--text-muted);
    border-bottom: thin solid var(--border-muted);
    font-family: var(--font-mono);
    font-size: var(--font-size-sm);
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .mobile-terminal-sheet__hint {
    margin: 0;
    padding: 0.625rem 0.875rem;
    color: var(--text-muted);
    border-bottom: thin solid var(--border-muted);
    font-size: var(--font-size-sm);
  }
  .mobile-terminal-sheet__targets {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    padding: 0 0.875rem;
  }
  .mobile-terminal-sheet__targets > button {
    width: 100%;
    min-width: 0;
    min-height: 4rem;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-4);
    padding: 0.5rem 0;
    border: 0;
    border-bottom: thin solid var(--border-muted);
    color: var(--text-primary);
    background: transparent;
    font: inherit;
    text-align: left;
  }
  .mobile-terminal-sheet__targets > button > span {
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 0.125rem;
  }
  .mobile-terminal-sheet__targets > button > :global(svg) {
    flex: 0 0 auto;
  }
  .mobile-terminal-sheet__targets > button strong {
    min-width: 0;
    max-width: 100%;
    display: flex;
  }
  .mobile-terminal-sheet__targets small {
    max-width: 100%;
    overflow: hidden;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .mobile-terminal-sheet__targets p {
    color: var(--text-muted);
    font-size: var(--font-size-md);
  }
  .mobile-terminal-sheet__quick-row {
    min-width: 0;
    display: flex;
    align-items: center;
    gap: var(--space-3);
    border-bottom: thin solid var(--border-muted);
  }
  .mobile-terminal-sheet__quick-send {
    flex: 1 1 auto;
    min-width: 0;
    min-height: 4rem;
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    justify-content: center;
    gap: var(--space-1);
    padding: 0.5rem 0;
    border: 0;
    background: transparent;
    color: var(--text-primary);
    font: inherit;
    text-align: left;
  }
  .mobile-terminal-sheet__quick-send strong {
    max-width: 100%;
    display: inline-flex;
    align-items: center;
    gap: var(--space-2);
    color: var(--text-primary);
    font-weight: 650;
  }
  .mobile-terminal-sheet__quick-send strong > :global(svg) {
    flex: 0 0 auto;
    color: var(--accent-blue);
  }
  .mobile-terminal-sheet__quick-send strong > span {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .mobile-terminal-sheet__quick-send small {
    max-width: 100%;
  }
  .mobile-terminal-sheet__quick-launch {
    --launch-target-gap: var(--space-2);
    flex: 0 0 auto;
    max-width: 9rem;
    min-height: 2.75rem;
    display: inline-flex;
    align-items: center;
    gap: var(--space-1);
    padding: 0 0.625rem;
    border: thin solid var(--border-default);
    border-radius: var(--radius-md);
    color: var(--text-secondary);
    background: var(--bg-inset);
    font: inherit;
    font-size: var(--font-size-sm);
    font-weight: 600;
  }
  .mobile-terminal-sheet__quick-launch > :global(svg) {
    flex: 0 0 auto;
    color: var(--text-muted);
  }
  .mobile-terminal-sheet__quick-send:disabled,
  .mobile-terminal-sheet__quick-launch:disabled,
  .mobile-terminal-options-sheet__actions > button:disabled {
    opacity: var(--opacity-disabled);
  }
  :global(.kit-modal-body:has(> .mobile-terminal-options-sheet)) {
    padding: 0;
  }
  .mobile-terminal-options-sheet {
    display: grid;
    gap: 0;
    padding-bottom: max(1rem, env(safe-area-inset-bottom));
  }
  .mobile-terminal-options-sheet__actions {
    padding: 0 0.875rem;
    border-bottom: thin solid var(--border-muted);
  }
  .mobile-terminal-options-sheet__actions > button {
    width: 100%;
    min-height: 4rem;
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    justify-content: center;
    gap: 0.125rem;
    padding: 0.5rem 0;
    color: var(--text-primary);
    border: 0;
    background: transparent;
    font: inherit;
    text-align: left;
  }
  .mobile-terminal-options-sheet__actions > button + button {
    border-top: thin solid var(--border-muted);
  }
  .mobile-terminal-options-sheet__actions span {
    display: inline-flex;
    align-items: center;
    gap: 0.625rem;
    font-weight: 650;
  }
  .mobile-terminal-options-sheet__actions small,
  .mobile-terminal-options-sheet__danger small {
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }
  .mobile-terminal-options-sheet__settings {
    padding: 1rem 0.875rem 0;
  }
  .mobile-terminal-options-sheet__settings h3 {
    margin: 0 0 0.875rem;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
    font-weight: 700;
    letter-spacing: var(--letter-spacing-label, 0.04em);
    text-transform: var(--label-transform, uppercase);
  }
  .mobile-terminal-options-sheet__settings :global(.terminal-settings.compact) {
    width: 100%;
  }
  .mobile-terminal-options-sheet__danger {
    display: flex;
    flex-direction: column;
    gap: 0.375rem;
    padding: 0.75rem 0.875rem;
    border-bottom: thin solid var(--border-muted);
  }
  .mobile-terminal-options-sheet__danger > button {
    min-height: 2.75rem;
    display: inline-flex;
    align-items: center;
    justify-content: flex-start;
    gap: 0.5rem;
    padding: 0;
    color: var(--accent-red);
    border: 0;
    background: transparent;
    font: inherit;
    font-weight: 700;
  }
</style>
