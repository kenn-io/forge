import { showFlash as kitShowFlash } from "@kenn-io/kit-ui";
import { dismissFlash } from "../../stores/flash.svelte.js";
import { startTestTelemetry } from "../../testing/telemetry.js";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { Effect } from "effect";
import { flushSync, tick } from "svelte";
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vite-plus/test";
import type { QuickAction, RuntimeSession } from "../../api/types.js";
import { makeAppRuntime, type OwnedAppRuntime } from "../../app/runtime.js";
import { createDiffStore } from "../../stores/diff.svelte.js";
import { createWorkspaceItemSearchStore } from "../../stores/workspace-item-search.svelte.js";
import { clearActiveTabbedPanelDrag, startTabbedPanelTabDrag } from "../shared/tabbed-panel-drag.js";
import type { TabbedPanelNode } from "../shared/tabbed-panel-layout.js";
import { pushModalFrame } from "../../stores/keyboard/modal-stack.svelte.js";
import {
  getPaneLayoutStore,
  promoteSessionBesideWorkspace,
  resetPaneLayoutStoresForTest,
} from "../../stores/paneLayout.svelte.js";
import { sessionPaneKey } from "../../stores/session-pane-key.js";
import {
  beginWorkspaceCreate,
  beginWorkspaceDeletion,
  discardWorkspaceLaunch,
  endWorkspaceDeletion,
  pendingWorkspaceLaunch,
  promoteWorkspaceCreateLaunch,
  queueWorkspaceLaunch,
  recordDiscoveredWorkspace,
  recordWorkspaceCreated,
  resetWorkspaceCreatePendingForTest,
  resolveControllerlessWorkspaceRef,
} from "../../stores/workspace-create-pending.svelte.js";
import type { WorkspaceItemIdentity } from "../../workspace-inline.js";
import {
  runWorkspaceQuickAction,
  quickActionWorkspaces,
  quickActionLaunches,
} from "../../stores/workspace-quick-actions.js";
import { STORES_KEY } from "../../context.js";
import { fixtureState } from "../acp/chat-test-fixtures.js";

const coreActions = vi.hoisted(() => vi.fn(async (_body: unknown, _options?: unknown) => ({ status: "queued" })));

const mocks = vi.hoisted(() => ({
  getWorkspaceRuntime: vi.fn(),
  listWorkspaceTargets: vi.fn(),
  workspaceRuntimeParams: vi.fn(),
  launchWorkspaceSession: vi.fn(),
  mockDispose: vi.fn(),
  mockFit: vi.fn(),
  mockLoadAddon: vi.fn(),
  mockOnData: vi.fn(),
  mockOpen: vi.fn(),
  mockSetTerminalSettings: vi.fn(),
  mockSetACPSettings: vi.fn(),
  quickActions: [] as QuickAction[],
  mockTerminalInstances: [] as Array<{
    buffer: { active: { baseY: number; type: "normal" | "alternate" } };
    focus: ReturnType<typeof vi.fn>;
    modes: {
      applicationCursorKeysMode: boolean;
      bracketedPasteMode: boolean;
      mouseTrackingMode: "none" | "x10" | "vt200" | "drag" | "any";
    };
    options: Record<string, unknown>;
  }>,
  mockUpdateSettings: vi.fn(),
  navigateToURL: vi.fn(),
  offerAddRepository: vi.fn(),
  renameWorkspaceSession: vi.fn(),
  runtime: undefined as unknown as OwnedAppRuntime,
  selectWorkspace: vi.fn(),
  showFlash: vi.fn(),
  stopWorkspaceSession: vi.fn(),
  subscribeWorkspaceEvents: vi.fn(),
  terminalWrite: vi.fn(),
  diffStore: null as unknown as ReturnType<typeof createDiffStore>,
  workspaceItemSearch: null as unknown as ReturnType<typeof createWorkspaceItemSearchStore>,
  workspaceSidebarPreference: "diff" as "diff" | "item",
  detailSessionPlacement: "bottom" as "bottom" | "right" | "left" | "top" | "tab",
}));

let sockets: MockWebSocket[] = [];

function runtimeSockets(): MockWebSocket[] {
  return sockets.filter((socket) => socket.url.includes("/runtime/sessions/"));
}

class MockWebSocket extends EventTarget {
  static OPEN = 1;
  readyState = 1;
  binaryType = "arraybuffer";
  runListenersAttached = false;
  onopen = () => this.dispatchEvent(new Event("open"));
  onmessage = (event: MessageEvent) => this.dispatchEvent(event);
  onclose = (event: CloseEvent) => this.dispatchEvent(event);
  onerror = () => this.dispatchEvent(new Event("error"));

  constructor(public url: string) {
    super();
    sockets.push(this);
  }

  override addEventListener(
    type: string,
    callback: EventListenerOrEventListenerObject | null,
    options?: boolean | AddEventListenerOptions,
  ): void {
    if (type === "message") this.runListenersAttached = true;
    super.addEventListener(type, callback, options);
  }

  send = vi.fn();
  close = vi.fn();
}

vi.mock("@xterm/xterm", () => ({
  Terminal: vi.fn().mockImplementation(function (options) {
    const terminal = {
      buffer: { active: { baseY: 0, type: "normal" as const } },
      cols: 80,
      rows: 24,
      attachCustomKeyEventHandler: vi.fn(),
      clearTextureAtlas: vi.fn(),
      dispose: mocks.mockDispose,
      focus: vi.fn(),
      loadAddon: mocks.mockLoadAddon,
      modes: {
        applicationCursorKeysMode: false,
        bracketedPasteMode: false,
        mouseTrackingMode: "none" as const,
      },
      onBinary: vi.fn(),
      onData: mocks.mockOnData,
      open: mocks.mockOpen,
      parser: {
        registerOscHandler: vi.fn(() => ({ dispose: vi.fn() })),
      },
      refresh: vi.fn(),
      write: mocks.terminalWrite,
      options: { ...options },
    };
    mocks.mockTerminalInstances.push(terminal);
    return terminal;
  }),
}));

vi.mock("@xterm/addon-fit", () => ({
  FitAddon: vi.fn().mockImplementation(function () {
    return {
      fit: mocks.mockFit,
      // The pane measures its own region through the addon; a real one
      // proposes nothing for a container with no content box.
      proposeDimensions: () => ({ cols: 80, rows: 24 }),
    };
  }),
}));

vi.mock("@xterm/addon-webgl", () => ({
  WebglAddon: vi.fn().mockImplementation(function () {
    return {
      dispose: vi.fn(),
      onContextLoss: vi.fn(),
    };
  }),
}));

vi.mock("@xterm/xterm/css/xterm.css", () => ({}));

vi.mock("../../context.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../context.js")>();
  return {
    ...actual,
    getStores: () => ({
      detail: { getDetail: () => null, endDetailVisit: vi.fn() },
      issues: { endIssueVisit: vi.fn() },
      settings: {
        getTerminalSettings: () => ({
          font_family: "",
          font_size: 14,
          scrollback: 1000,
          line_height: 1,
          letter_spacing: 0,
          cursor_blink: true,
          font_ligatures: false,
          hide_tmux_status: false,
          graphics: true,
          tmux_mouse: true,
          retained_sessions: 10,
        }),
        setTerminalSettings: mocks.mockSetTerminalSettings,
        getQuickActions: () => mocks.quickActions,
        getACPSettings: () => ({ font_family: "", font_size: 13 }),
        setACPSettings: mocks.mockSetACPSettings,
        getConfiguredRepos: () => [],
        getModeVisibility: () => ({
          activity: true,
          repos: true,
          docs: false,
          pulls: true,
          issues: true,
          workspaces: true,
        }),
        setModeVisibility: vi.fn(),
        getTerminalFontFamily: () => "",
        getTerminalFontSize: () => 14,
        getTerminalScrollback: () => 1000,
        getTerminalLineHeight: () => 1,
        getTerminalLetterSpacing: () => 0,
        getTerminalCursorBlink: () => true,
        getTerminalFontLigatures: () => false,
        getTerminalGraphics: () => true,
        getWorkspaceSettings: () => ({
          auto_assign_on_create: false,
          default_sidebar_view: mocks.workspaceSidebarPreference,
          detail_session_placement: mocks.detailSessionPlacement,
        }),
      },
      diff: mocks.diffStore,
      workspaceItemSearch: mocks.workspaceItemSearch,
      events: {
        selectWorkspace: mocks.selectWorkspace,
        subscribeWorkspaceEvents: mocks.subscribeWorkspaceEvents,
      },
    }),
  };
});

vi.mock("../../app/runtime-context.js", () => ({
  getAppRuntime: () => mocks.runtime,
}));

vi.mock("../../api/generated-api.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/generated-api.js")>();
  const { GeneratedProblemResponse } = await import("../../api/runtime.js");
  const { makeGeneratedClient } = await import("../../testing/generated-client.js");
  const getRuntime = async (workspaceId: string, hostKey?: string) => {
    const result = await mocks.getWorkspaceRuntime(workspaceId, hostKey);
    if (result instanceof Response) throw new GeneratedProblemResponse(await result.json(), result);
    return result;
  };
  const client = makeGeneratedClient({
    WorkspacesService: {
      listWorkspaceTargets: mocks.listWorkspaceTargets,
      getWorkspaceRuntime: ({ id }: { id: string }, params?: { viewing?: boolean }) => {
        mocks.workspaceRuntimeParams(params);
        return getRuntime(id);
      },
      launchWorkspaceRuntimeSession: ({ id }, body) =>
        mocks.launchWorkspaceSession(id, body.target_key, { region: body.display_region }),
      renameWorkspaceRuntimeSession: ({ id, sessionKey }, body) =>
        mocks.renameWorkspaceSession(id, sessionKey, body.label, undefined),
      stopWorkspaceRuntimeSession: ({ id, sessionKey }: { id: string; sessionKey: string }) =>
        mocks.stopWorkspaceSession(id, sessionKey, undefined),
    },
    FleetService: {
      listFleetWorkspaceTargets: async () => ({ targets: [], kata_available: false }),
      getFleetWorkspaceRuntime: ({ hostKey, id }: { hostKey: string; id: string }) => getRuntime(id, hostKey),
      launchFleetWorkspaceRuntimeSession: ({ hostKey, id }, body) =>
        mocks.launchWorkspaceSession(id, body.target_key, { hostKey, region: body.display_region }),
      renameFleetWorkspaceRuntimeSession: ({ hostKey, id, sessionKey }, body) =>
        mocks.renameWorkspaceSession(id, sessionKey, body.label, hostKey),
      stopFleetWorkspaceRuntimeSession: ({
        hostKey,
        id,
        sessionKey,
      }: {
        hostKey: string;
        id: string;
        sessionKey: string;
      }) => mocks.stopWorkspaceSession(id, sessionKey, hostKey),
    },
  });
  return {
    ...actual,
    GeneratedApiLive: actual.makeGeneratedApiLayer(client),
  };
});

vi.mock("../../api/workspace-runtime.js", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../api/workspace-runtime.js")>()),
  workspaceSessionWebSocketPath: (workspaceId: string, sessionKey: string) =>
    `/ws/v1/workspaces/${workspaceId}/runtime/sessions/${sessionKey}/terminal`,
  workspaceTmuxWebSocketPath: (workspaceId: string) => `/ws/v1/workspaces/${workspaceId}/terminal`,
}));

vi.mock("../../stores/flash.svelte.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../stores/flash.svelte.js")>();
  return { ...actual, showFlash: mocks.showFlash.mockImplementation(actual.showFlash) };
});

vi.mock("../../utils/pageNavigation.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../utils/pageNavigation.js")>();
  return { ...actual, navigateToURL: mocks.navigateToURL };
});

vi.mock("../detail/AddRepositoryDialog.svelte", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../detail/AddRepositoryDialog.svelte")>();
  return { ...actual, offerAddRepository: mocks.offerAddRepository };
});

vi.mock("../detail/PullDetail.svelte", async () => ({
  default: (await import("../../views/PRListViewTestPullDetail.svelte")).default,
}));

vi.mock("../detail/IssueDetail.svelte", async () => ({
  default: (await import("../../views/IssueListViewTestIssueDetail.svelte")).default,
}));

vi.mock("../kata/KataLinksPanel.svelte", async () => ({
  default: (await import("../../views/KataLinksPanelTestDouble.svelte")).default,
}));

// The harness pairs the view with the session terminal pool, which WorkspaceHost
// mounts in the app. Terminals live in the pool now, so the view on its own
// renders portal slots and no terminal would ever appear.
import WorkspaceTerminalView from "./WorkspaceTerminalViewTestHarness.svelte";
import WorkspacePaneControls from "./WorkspacePaneControls.svelte";
import {
  isSessionClaimed,
  mountedSessions,
  resetSessionHostForTest,
  sessionHostPrefix,
  sessionHostKey,
} from "../../stores/session-host.svelte.ts";
import {
  activeHostedSession,
  getInlineWorkspaceController,
  hostedWorkspaceLauncher,
  hostedWorkspaceControls,
  notifyWorkspaceDeleted,
  workspaceControlsBusy,
  resetWorkspaceHostForTest,
} from "../../stores/workspace-host.svelte.ts";
import { navigate } from "../../stores/router.svelte.ts";
import { registerT3CodeFrame } from "../../stores/t3code-frame.svelte.ts";

const runningSession = {
  key: "ws-1:helper",
  workspace_id: "ws-1",
  target_key: "helper",
  label: "Helper",
  kind: "agent",
  status: "running",
  display_region: "workflow",
  created_at: "2026-04-29T00:00:00Z",
} satisfies RuntimeSession;

const reviewerSession = {
  ...runningSession,
  key: "ws-1:reviewer",
  target_key: "reviewer",
  label: "Reviewer",
  created_at: "2026-04-29T00:01:00Z",
} satisfies RuntimeSession;

const duplicateAgentSession = {
  ...runningSession,
  key: "ws-1:helper-b",
  target_key: "helper",
  label: "Helper 2",
  created_at: "2026-04-29T00:02:00Z",
};

const runningShellSession = {
  key: "ws-1_shell_a",
  workspace_id: "ws-1",
  target_key: "plain_shell",
  label: "Shell",
  kind: "plain_shell",
  status: "running",
  display_region: "terminal",
  created_at: "2026-04-29T00:00:00Z",
} satisfies RuntimeSession;

const relaunchedShellSession = {
  ...runningShellSession,
  key: "ws-1_shell_b",
  created_at: "2026-04-29T00:01:00Z",
};

const workspaceResponse = {
  id: "ws-1",
  platform_host: "github.com",
  repo_owner: "acme",
  repo_name: "widget",
  repo: {
    provider: "github",
    platform_host: "github.com",
    owner: "acme",
    name: "widget",
    repo_path: "acme/widget",
  },
  item_type: "pull_request",
  item_number: 7,
  git_head_ref: "feature/session-exit",
  worktree_path: "/tmp/worktree",
  tmux_session: "kenn-forge-ws-1",
  status: "ready",
  enrichment_status: "fresh",
  created_at: "2026-04-29T00:00:00Z",
  mr_head_repo_kind: "same_repo",
};

const workspaceItemIdentity: WorkspaceItemIdentity = {
  provider: workspaceResponse.repo.provider,
  platformHost: workspaceResponse.repo.platform_host,
  owner: workspaceResponse.repo.owner,
  name: workspaceResponse.repo.name,
  repoPath: workspaceResponse.repo.repo_path,
  number: workspaceResponse.item_number,
  itemType: workspaceResponse.item_type,
};

/**
 * Serve any workspace id, not just ws-1.
 *
 * The default stub answers for ws-1 alone, so a test that switches the view to
 * another workspace gets a body with no id, the view never reports that workspace
 * live, and nothing renders - which makes "the overlay is gone" pass for the wrong
 * reason.
 */
function serveAnyWorkspace(): void {
  vi.stubGlobal(
    "fetch",
    vi.fn().mockImplementation((input: Request | URL | string) => {
      const url = input instanceof Request ? input.url : String(input);
      const { pathname } = new URL(url, "http://localhost");
      const match = /\/workspaces\/([^/]+)$/.exec(pathname);
      if (match) {
        return Promise.resolve(
          Response.json({ ...workspaceResponse, id: match[1], tmux_session: `kenn-forge-${match[1]}` }),
        );
      }
      if (pathname.endsWith("/api/v1/workspaces")) {
        return Promise.resolve(Response.json({ workspaces: [workspaceResponse] }));
      }
      return Promise.resolve(Response.json({}));
    }),
  );
}

function runtimeWithSession(createdAt: string) {
  return {
    launch_targets: [],
    sessions: [
      {
        ...runningSession,
        created_at: createdAt,
      },
    ],
  };
}

/** A workspace that can launch but is running nothing yet. */
function runtimeWithLaunchTargetsOnly(sessions: Array<Record<string, unknown>> = []) {
  return {
    launch_targets: [
      {
        key: "helper",
        label: "Helper",
        kind: "agent",
        source: "config",
        available: true,
      },
    ],
    sessions,
  };
}

function runtimeWithStaleSession() {
  return {
    launch_targets: [
      {
        key: "helper",
        label: "Helper",
        kind: "agent",
        source: "config",
        available: true,
      },
    ],
    sessions: [runningSession],
  };
}

function runtimeWithCodexTarget(available = true, sessions: Array<Record<string, unknown>> = []) {
  return {
    launch_targets: [
      {
        key: "codex",
        label: "Codex",
        kind: "agent",
        source: "builtin",
        available,
        ...(available ? {} : { disabled_reason: "Codex is not configured" }),
      },
    ],
    sessions,
  };
}

function runtimeWithTwoWorkflowSessions() {
  return {
    launch_targets: [],
    sessions: [runningSession, reviewerSession],
  };
}

function fetchPath(input: Request | URL | string): string {
  const url = input instanceof Request ? input.url : String(input);
  return new URL(url, "http://localhost").pathname;
}

function runtimeWithDuplicateWorkflowSessions() {
  return {
    launch_targets: [],
    sessions: [runningSession, duplicateAgentSession],
  };
}

function runtimeWithTerminalSession(session = runningShellSession) {
  return {
    launch_targets: [],
    sessions: [session],
  };
}

function runtimeWithTwoTerminalSessions() {
  return {
    launch_targets: [],
    sessions: [
      runningShellSession,
      {
        ...relaunchedShellSession,
        label: "Shell 2",
      },
    ],
  };
}

function persistedTerminalLayout(workflowMode: "tabs" | "grid") {
  return JSON.stringify({
    version: 1,
    open: false,
    dock: "bottom",
    height: 300,
    activeSessionKey: null,
    tree: null,
    sessionRegions: {},
    workflowMode,
    workflowTree: null,
    customSessionLabels: {},
  });
}

/** Home and one session tab in leaves of their own, so a demotion has a
 *  placement it could plausibly lose. */
function persistedSplitWorkflowLayout(sessionKey: string, region: "workflow" | "terminal" = "workflow") {
  return JSON.stringify({
    version: 1,
    open: region === "terminal",
    dock: "bottom",
    height: 300,
    activeSessionKey: region === "terminal" ? sessionKey : null,
    tree: region === "terminal" ? { type: "leaf", id: "dock-leaf", sessionKey } : null,
    sessionRegions: { [sessionKey]: region },
    workflowMode: "tabs",
    workflowTree: {
      type: "split",
      id: "wf-split",
      direction: "horizontal",
      ratio: 0.5,
      first: { type: "leaf", id: "wf-home", tabs: ["home"], activeTabKey: "home" },
      second:
        region === "workflow"
          ? { type: "leaf", id: "wf-session", tabs: [`session:${sessionKey}`], activeTabKey: `session:${sessionKey}` }
          : { type: "leaf", id: "wf-session", tabs: ["home"], activeTabKey: "home" },
    },
    customSessionLabels: {},
  });
}

/**
 * Two workflow sessions, each in its own leaf. A detail pane has no Home tab, so a
 * second session is what gives the strip something to render and a demotion
 * somewhere to land.
 */
function persistedTwoSessionWorkflowLayout(firstKey: string, secondKey: string) {
  return JSON.stringify({
    version: 1,
    open: false,
    dock: "bottom",
    height: 300,
    activeSessionKey: null,
    tree: null,
    sessionRegions: { [firstKey]: "workflow", [secondKey]: "workflow" },
    workflowMode: "tabs",
    workflowTree: {
      type: "split",
      id: "wf-split",
      direction: "horizontal",
      ratio: 0.5,
      first: {
        type: "leaf",
        id: "wf-first",
        tabs: [`session:${firstKey}`],
        activeTabKey: `session:${firstKey}`,
      },
      second: {
        type: "leaf",
        id: "wf-second",
        tabs: [`session:${secondKey}`],
        activeTabKey: `session:${secondKey}`,
      },
    },
    customSessionLabels: {},
  });
}

/**
 * Put the workspace on the PRs detail surface, the way the app does before an
 * embedded view exists: the session publication is surface-scoped, so a command
 * cannot reach a terminal rendered on a page the user is not looking at.
 */
/**
 * What the surface's container reports while the workspace pane is on screen.
 *
 * Promotion refuses without it, because a pane can hold a leaf in the stored tree
 * while rendering nothing (closed, tabbed behind a sibling, under another leaf's
 * zoom), and growing a split off screen looks to the user like the control failed.
 * The container notes this from its own render; a view rendered on its own here has
 * to stand in for it.
 */
function noteWorkspacePaneRendered(surface: "prs" | "issues" | "activity"): void {
  getPaneLayoutStore(surface).notePaneRender({
    activeInputTabKey: "workspace",
    editableTabs: ["conversation", "workspace"],
    onScreenTabs: ["conversation", "workspace"],
    flattened: false,
    soloChromeTabs: [],
  });
}

function claimForPrs(): void {
  navigate("/pulls");
  getInlineWorkspaceController("prs").claim(
    {
      provider: "github",
      platformHost: "github.com",
      owner: "octo",
      name: "repo",
      repoPath: "octo/repo",
      number: 1,
      itemType: "pull",
    },
    { id: "ws-1", status: "ready" },
  );
}

function promoteSession(surface: "prs" | "issues" | "activity", sessionKey: string): string {
  const layout = getPaneLayoutStore(surface);
  const paneKey = sessionPaneKey("ws-1", undefined, sessionKey);
  const leafID = layout.leafIDForTab("conversation");
  if (leafID === null) throw new Error("surface default tree has no conversation leaf");
  if (!layout.promoteTab(paneKey, { kind: "tab", leafID })) throw new Error("promotion refused");
  return paneKey;
}

function splitHoldingLeaf(
  node: TabbedPanelNode | null,
  leafID: string,
): Extract<TabbedPanelNode, { type: "split" }> | null {
  if (node === null || node.type === "leaf") return null;
  if (node.first.id === leafID || node.second.id === leafID) return node;
  return splitHoldingLeaf(node.first, leafID) ?? splitHoldingLeaf(node.second, leafID);
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((r) => {
    resolve = r;
  });
  return { promise, resolve };
}

type RecordedEventListener = (event?: MessageEvent) => void;
type RecordedEventSource = {
  readonly url: string;
  readonly listeners: Record<string, RecordedEventListener>;
};

function installEventSourceRecorder(): RecordedEventSource[] {
  const sources: RecordedEventSource[] = [];
  mocks.subscribeWorkspaceEvents.mockImplementation((subscriber: (event: unknown) => void) => {
    const record: RecordedEventSource = {
      url: "shared-provider-events",
      listeners: {
        open: () => subscriber({ type: "open" }),
        "reconnect.stale": () => subscriber({ type: "reconnect.stale", payload: {} }),
        workspace_status: (event) => subscriber({ type: "workspace_status", payload: JSON.parse(event?.data ?? "{}") }),
        workspace_pr_associated: (event) =>
          subscriber({ type: "workspace_pr_associated", payload: JSON.parse(event?.data ?? "{}") }),
        workspace_diff_ready: (event) =>
          subscriber({ type: "workspace_diff_ready", payload: JSON.parse(event?.data ?? "{}") }),
        workspace_diff_changed: (event) =>
          subscriber({ type: "workspace_diff_changed", payload: JSON.parse(event?.data ?? "{}") }),
      },
    };
    sources.push(record);
    return () => {
      for (const type of Object.keys(record.listeners)) delete record.listeners[type];
    };
  });
  return sources;
}

function latestWorkspaceEventListeners(sources: RecordedEventSource[]): Record<string, RecordedEventListener> {
  return sources.findLast((source) => source.listeners.workspace_status !== undefined)?.listeners ?? {};
}

function capturePollingIntervals(callbacks: Array<{ callback: () => void; delay: number | undefined }>) {
  const setTimeoutLive = globalThis.setTimeout;
  return vi.spyOn(globalThis, "setTimeout").mockImplementation((callback: () => void, delay?: number) => {
    if (delay !== 3000) return setTimeoutLive(callback, delay);
    const scheduled = () => callback();
    const current = callbacks[0];
    if (current === undefined) {
      callbacks.push({ callback: scheduled, delay });
    } else {
      current.callback = scheduled;
      current.delay = delay;
    }
    return setTimeoutLive(() => undefined, 2_147_483_647);
  });
}

// Every Delete entry point opens the same confirmation dialog before any
// request goes out; "Delete workspace" is that dialog's confirm button.
async function clickDeleteAndConfirm(trigger?: HTMLElement): Promise<void> {
  await fireEvent.click(trigger ?? screen.getByRole("button", { name: "Delete" }));
  const confirmButton = await screen.findByRole("button", { name: "Delete workspace" });
  await fireEvent.click(confirmButton);
}

function fakeDataTransfer(): DataTransfer {
  const data = new Map<string, string>();
  return {
    dropEffect: "none",
    effectAllowed: "none",
    getData: (type: string) => data.get(type) ?? "",
    setData: (type: string, value: string) => {
      data.set(type, value);
    },
    setDragImage: vi.fn(),
  } as unknown as DataTransfer;
}

describe("WorkspaceTerminalView", () => {
  beforeEach(async () => {
    coreActions.mockClear();
    mocks.mockOpen.mockImplementation((container: HTMLElement) => {
      const screen = document.createElement("div");
      screen.className = "xterm-screen";
      container.appendChild(screen);
    });
    quickActionWorkspaces.clear();
    quickActionLaunches.clear();
    mocks.quickActions = [];
    mocks.runtime = makeAppRuntime();
    delete window.__BASE_PATH__;
    localStorage.clear();
    await startTestTelemetry(mocks.runtime, coreActions).ready;
    resetSessionHostForTest();
    resetPaneLayoutStoresForTest();
    resetWorkspaceHostForTest();
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "session:ws-1:helper");
    sockets = [];
    resetWorkspaceCreatePendingForTest();
    mocks.diffStore = createDiffStore({ runtime: mocks.runtime });
    mocks.workspaceItemSearch = createWorkspaceItemSearchStore(mocks.runtime);
    mocks.workspaceSidebarPreference = "diff";
    mocks.detailSessionPlacement = "bottom";
    mocks.getWorkspaceRuntime.mockReset();
    mocks.workspaceRuntimeParams.mockReset();
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithStaleSession());
    mocks.listWorkspaceTargets.mockReset();
    mocks.listWorkspaceTargets.mockResolvedValue({ targets: [], kata_available: false });
    mocks.launchWorkspaceSession.mockReset();
    mocks.renameWorkspaceSession.mockReset();
    mocks.selectWorkspace.mockReset();
    mocks.selectWorkspace.mockReturnValue(() => undefined);
    mocks.showFlash.mockReset().mockImplementation(kitShowFlash);
    mocks.renameWorkspaceSession.mockImplementation(
      async (_workspaceId: string, sessionKey: string, label: string) => ({
        ...(sessionKey === duplicateAgentSession.key ? duplicateAgentSession : runningSession),
        key: sessionKey,
        label,
      }),
    );
    mocks.stopWorkspaceSession.mockReset();
    mocks.subscribeWorkspaceEvents.mockReset();
    mocks.subscribeWorkspaceEvents.mockReturnValue(() => undefined);
    mocks.terminalWrite.mockReset();
    mocks.mockTerminalInstances.length = 0;
    mocks.mockSetTerminalSettings.mockReset();
    mocks.mockSetACPSettings.mockReset();
    mocks.mockUpdateSettings.mockReset();
    mocks.mockUpdateSettings.mockImplementation(async ({ terminal, acp }) => ({
      terminal,
      acp: acp ? { font_family: "", font_size: 13, ...acp } : undefined,
    }));

    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: Request | URL | string, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        const url = request.url;
        const { pathname } = new URL(url, "http://localhost");
        if (request.method === "PUT" && pathname.endsWith("/api/v1/settings")) {
          return request
            .clone()
            .json()
            .then((body: unknown) =>
              mocks.mockUpdateSettings(body).then((settings: unknown) => Response.json(settings)),
            );
        }
        if (pathname.endsWith("/workspaces/ws-1")) {
          return Promise.resolve(Response.json(workspaceResponse));
        }
        if (pathname.endsWith("/api/v1/workspaces")) {
          return Promise.resolve(
            Response.json({
              workspaces: [workspaceResponse],
            }),
          );
        }
        return Promise.resolve(Response.json({}));
      }),
    );
    vi.stubGlobal(
      "EventSource",
      class {
        addEventListener(): void {}
        close(): void {}
      },
    );
    vi.stubGlobal(
      "ResizeObserver",
      class {
        observe(): void {}
        unobserve(): void {}
        disconnect(): void {}
      },
    );
    vi.stubGlobal("WebSocket", MockWebSocket);
    vi.stubGlobal("requestAnimationFrame", (callback: FrameRequestCallback) => {
      callback(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);
  });

  afterEach(async () => {
    cleanup();
    dismissFlash();
    await Effect.runPromise(mocks.runtime.disposeEffect);
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("does not start a base terminal while an unused embedded workspace is parked", async () => {
    mocks.getWorkspaceRuntime.mockResolvedValue({ launch_targets: [], sessions: [] });
    claimForPrs();
    noteWorkspacePaneRendered("prs");
    const view = render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", paneSurface: "prs", hostVisible: true },
    });
    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalled());
    await waitFor(() => expect(hostedWorkspaceControls()?.workspaceKey).toContain("ws-1"));
    expect(sockets).toHaveLength(0);

    await view.rerender({ workspaceId: "ws-1", paneSurface: undefined, hostVisible: false });
    await screen.findByRole("tab", { name: "Workspace" });
    await tick();
    expect(sockets).toHaveLength(0);
    expect(mountedSessions()).toHaveLength(0);

    await view.rerender({ workspaceId: "ws-1", hostVisible: true });
    await waitFor(() => expect(sockets).toHaveLength(1));
    const base = sockets[0]!;
    expect(new URL(base.url).pathname).toBe("/ws/v1/workspaces/ws-1/terminal");
    base.onopen();
    await view.rerender({ workspaceId: "ws-1", hostVisible: false });
    await view.rerender({ workspaceId: "ws-1", hostVisible: true });
    expect(sockets).toHaveLength(1);
    expect(base.close).not.toHaveBeenCalled();
    await view.rerender({ workspaceId: "ws-1", paneSurface: "prs", hostVisible: true });
    await waitFor(() => expect(mountedSessions()).toHaveLength(0));
    await view.rerender({ workspaceId: "ws-1", paneSurface: undefined, hostVisible: false });
    await tick();
    expect(mountedSessions()).toHaveLength(0);
    expect(sockets).toHaveLength(1);
    expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
  });

  it("keeps workflow slots renderable through repeated workspace switches", async () => {
    serveAnyWorkspace();
    claimForPrs();
    noteWorkspacePaneRendered("prs");
    mocks.getWorkspaceRuntime.mockImplementation(async (id: string) => ({
      launch_targets: [],
      sessions: [runningSession, reviewerSession].map((session) => ({
        ...session,
        key: `${id}:${session.target_key}`,
        workspace_id: id,
      })),
    }));
    const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" } });
    const expectSession = async (id: string) => {
      await waitFor(() =>
        expect(screen.getByRole("tab", { name: "Helper" }).getAttribute("aria-selected")).toBe("true"),
      );
      await waitFor(() =>
        expect(document.querySelector(`[data-pane-key="session:${id}:helper"] [data-session-host]`)).not.toBeNull(),
      );
    };
    await expectSession("ws-1");
    await waitFor(() => expect(runtimeSockets()).toHaveLength(1));
    await view.rerender({ workspaceId: "ws-1", paneSurface: undefined, hostVisible: false });
    await view.rerender({ workspaceId: "ws-2", paneSurface: "prs", hostVisible: true });
    await expectSession("ws-2");
    await waitFor(() => expect(runtimeSockets()).toHaveLength(2));
    await view.rerender({ workspaceId: "ws-2", paneSurface: undefined, hostVisible: false });
    await view.rerender({ workspaceId: "ws-1", paneSurface: "prs", hostVisible: true });
    await expectSession("ws-1");
    expect(runtimeSockets()).toHaveLength(2);
    expect(runtimeSockets().every((socket) => socket.close.mock.calls.length === 0)).toBe(true);
  });

  it("uses terminal zoom after focusing Workspace beside a docked chat", async () => {
    const chat = { ...reviewerSession, kind: "acp", display_region: "terminal" };
    mocks.getWorkspaceRuntime.mockResolvedValue({ launch_targets: [], sessions: [chat] });
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      JSON.stringify({
        ...JSON.parse(persistedTerminalLayout("tabs")),
        open: true,
      }),
    );
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await screen.findByRole("tab", { name: "Workspace" });
    const dock = await screen.findByRole("group", { name: "Reviewer split drop targets" });
    await fireEvent.focusIn(dock);
    expect(screen.getByRole("button", { name: "Increase ACP font size" })).toBeTruthy();
    const basePane = document.querySelector<HTMLElement>('[data-pane-key="home"]')!;
    expect(basePane).not.toBeNull();
    await fireEvent.focusIn(basePane);
    const increase = screen.getByRole("button", { name: "Increase terminal font size" });
    await fireEvent.focusOut(basePane, { relatedTarget: increase });
    increase.focus();
    await fireEvent.click(increase);
    await waitFor(() =>
      expect(mocks.mockUpdateSettings).toHaveBeenCalledWith({
        terminal: expect.objectContaining({ font_size: 15 }),
      }),
    );
    expect(mocks.mockSetACPSettings).not.toHaveBeenCalled();
  });

  it("restores Workspace split when runtime arrives before workspace details", async () => {
    const detail = deferred<Response>();
    const originalFetch = globalThis.fetch;
    vi.stubGlobal("fetch", (input: Request | URL | string, init?: RequestInit) => {
      const url = input instanceof Request ? input.url : String(input);
      return new URL(url, "http://localhost").pathname === "/api/v1/workspaces/ws-1"
        ? detail.promise
        : originalFetch(input, init);
    });
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    localStorage.setItem("kenn-forge-workspace-terminal-layout:ws-1", persistedSplitWorkflowLayout(runningSession.key));
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalled());
    await waitFor(() =>
      expect(localStorage.getItem("kenn-forge-workspace-terminal-layout:ws-1")).toContain("session:ws-1:helper"),
    );
    // Release details after the independently fetched runtime has settled.
    await new Promise((resolve) => setTimeout(resolve, 0));
    detail.resolve(Response.json(workspaceResponse));
    await screen.findByRole("tab", { name: "Workspace" });
    await screen.findByRole("tab", { name: "Helper" });
    await waitFor(() =>
      expect(JSON.parse(localStorage.getItem("kenn-forge-workspace-terminal-layout:ws-1")!).workflowTree).toMatchObject(
        { type: "split" },
      ),
    );
    await waitFor(() => expect(sockets).toHaveLength(2));
    const base = sockets.find((socket) => new URL(socket.url).pathname === "/ws/v1/workspaces/ws-1/terminal")!;
    expect(base).toBeDefined();
    expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
  });

  it("preserves the Workspace split through a changed runtime in an embedded detail", async () => {
    const storageKey = "kenn-forge-workspace-terminal-layout:ws-1";
    const saved = JSON.parse(persistedSplitWorkflowLayout(runningSession.key));
    saved.workflowTree.ratio = 0.37;
    localStorage.setItem(storageKey, JSON.stringify(saved));
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    const eventSources = installEventSourceRecorder();
    const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await screen.findByRole("tab", { name: "Workspace" });
    await screen.findByRole("tab", { name: "Helper" });
    const storedTree = () => JSON.parse(localStorage.getItem(storageKey)!).workflowTree;
    const expectedPlacement = {
      type: "split",
      id: "wf-split",
      direction: "horizontal",
      ratio: 0.37,
      first: { type: "leaf", id: "wf-home", tabs: expect.arrayContaining(["home"]) },
      second: { type: "leaf", id: "wf-session", tabs: expect.arrayContaining([`session:${runningSession.key}`]) },
    };
    await waitFor(() => expect(storedTree()).toMatchObject(expectedPlacement));

    claimForPrs();
    noteWorkspacePaneRendered("prs");
    await view.rerender({ workspaceId: "ws-1", paneSurface: "prs" });
    await waitFor(() => expect(screen.queryByRole("tab", { name: "Workspace" })).toBeNull());
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());
    const priorReads = mocks.getWorkspaceRuntime.mock.calls.length;
    await waitFor(() => expect(latestWorkspaceEventListeners(eventSources)["reconnect.stale"]).toBeTypeOf("function"));
    latestWorkspaceEventListeners(eventSources)["reconnect.stale"]?.();
    await waitFor(() => expect(mocks.getWorkspaceRuntime.mock.calls.length).toBeGreaterThan(priorReads));
    // Prove the changed snapshot was applied, while allowing the new session's normal insertion.
    await waitFor(() => expect(localStorage.getItem(storageKey)).toContain(`session:${reviewerSession.key}`));
    expect(screen.queryByRole("tab", { name: "Workspace" })).toBeNull();
    expect(storedTree()).toMatchObject(expectedPlacement);

    await view.rerender({ workspaceId: "ws-1", paneSurface: undefined });
    await waitFor(() =>
      expect(screen.getByRole("tab", { name: "Workspace" }).getAttribute("aria-selected")).toBe("true"),
    );
    expect(screen.getByRole("tab", { name: "Helper" }).getAttribute("aria-selected")).toBe("true");
    expect(screen.getAllByRole("tablist", { name: "Workflow group tabs" })).toHaveLength(2);
    expect(storedTree()).toMatchObject(expectedPlacement);
    expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
  });

  it.each(["pending", "failed"] as const)(
    "keeps the shared Workspace base terminal available when discovery is %s",
    async (discovery) => {
      if (discovery === "pending") {
        mocks.getWorkspaceRuntime.mockReturnValue(new Promise(() => undefined));
      } else {
        mocks.getWorkspaceRuntime.mockImplementation(async () =>
          Response.json(
            {
              status: 503,
              code: "serviceUnavailable",
              detail: "Runtime discovery unavailable",
            },
            { status: 503 },
          ),
        );
      }
      localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", hideWorkspaceList: true } });

      const tab = await screen.findByRole("tab", { name: "Workspace" });
      expect(tab.getAttribute("aria-selected")).toBe("true");
      await waitFor(() =>
        expect(mountedSessions()).toContainEqual(
          expect.objectContaining({
            hostKey: sessionHostKey("ws-1", undefined, "ws-1:@workspace", workspaceResponse.created_at),
            websocketPath: "/ws/v1/workspaces/ws-1/terminal",
            label: "Workspace",
            reconnectOnExit: true,
          }),
        ),
      );
      expect(screen.queryByRole("button", { name: "Rename Workspace" })).toBeNull();
      expect(screen.queryByRole("button", { name: "Close Workspace" })).toBeNull();
      await waitFor(() =>
        expect(sockets.some((socket) => new URL(socket.url).pathname.endsWith("/workspaces/ws-1/terminal"))).toBe(true),
      );
      if (discovery === "failed") {
        await waitFor(() =>
          expect(document.querySelector(".runtime-error")?.textContent).toContain("Runtime discovery unavailable"),
        );
      } else {
        await waitFor(() => expect(sockets[0]?.runListenersAttached).toBe(true));
        sockets[0]!.onopen();
        sockets[0]!.onmessage(new MessageEvent("message", { data: JSON.stringify({ type: "exited", code: 0 }) }));
        await waitFor(() => expect(sockets).toHaveLength(2), { timeout: 4_000 });
        expect(mountedSessions()).toHaveLength(1);
        expect(tab.getAttribute("aria-selected")).toBe("true");
      }
      expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
    },
  );

  it("keeps launched sessions first and reuses Workspace across switching, polling, and reopening", async () => {
    localStorage.removeItem("kenn-forge-workspace-active-tab:ws-1");
    const intervalCallbacks: Array<{ callback: () => void; delay: number | undefined }> = [];
    capturePollingIntervals(intervalCallbacks);
    const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await waitFor(() => expect(screen.getByRole("tab", { name: "Helper" }).getAttribute("aria-selected")).toBe("true"));
    await fireEvent.click(screen.getByRole("tab", { name: "Workspace" }));
    await waitFor(() =>
      expect(
        sockets.filter((socket) => new URL(socket.url).pathname.endsWith("/workspaces/ws-1/terminal")),
      ).toHaveLength(1),
    );
    const base = sockets.find((socket) => new URL(socket.url).pathname.endsWith("/workspaces/ws-1/terminal"))!;
    base.onopen();
    await fireEvent.click(screen.getByRole("tab", { name: "Helper" }));
    await fireEvent.click(screen.getByRole("tab", { name: "Workspace" }));
    await fireEvent.keyDown(window, { key: "Escape" });
    intervalCallbacks[0]!.callback();
    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(2));
    await view.rerender({ workspaceId: "" });
    await waitFor(() => expect(screen.queryByRole("tab", { name: "Workspace" })).toBeNull());
    await view.rerender({ workspaceId: "ws-1" });
    await waitFor(() =>
      expect(screen.getByRole("tab", { name: "Workspace" }).getAttribute("aria-selected")).toBe("true"),
    );
    expect(base.close).not.toHaveBeenCalled();
    expect(sockets.filter((socket) => new URL(socket.url).pathname.endsWith("/workspaces/ws-1/terminal"))).toHaveLength(
      1,
    );
    expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
  });

  it.each(["member", "devbox:remote"])("does not offer a local Workspace terminal on %s", async (host) => {
    const originalFetch = globalThis.fetch;
    vi.stubGlobal("fetch", async (input: Request | URL | string, init?: RequestInit) => {
      const url = input instanceof Request ? input.url : String(input);
      if (new URL(url, "http://localhost").pathname.endsWith("/workspaces/ws-1/runtime")) {
        return Response.json(runtimeWithStaleSession());
      }
      return originalFetch(input, init);
    });
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", workspaceHostKey: host } });
    await screen.findByRole("tab", { name: "Helper" });
    expect(screen.queryByRole("tab", { name: "Workspace" })).toBeNull();
    expect(mountedSessions().some((session) => session.hostKey.includes("@workspace"))).toBe(false);
  });

  it.each([
    {
      itemType: "pr",
      ownerType: "pull_request",
      ownerNumber: 7,
      associatedNumber: null,
      targetNumber: 7,
      label: "Use linked PR",
    },
    {
      itemType: "pr",
      ownerType: "adhoc",
      ownerNumber: 0,
      associatedNumber: 42,
      targetNumber: 42,
      label: "Use linked PR",
    },
    {
      itemType: "issue",
      ownerType: "issue",
      ownerNumber: 9,
      associatedNumber: null,
      targetNumber: 9,
      label: "Use linked issue",
    },
    {
      itemType: "pr",
      ownerType: "adhoc",
      ownerNumber: 0,
      associatedNumber: null,
      targetNumber: null,
      label: "Clear PR selection",
    },
  ])(
    "$label restores only an existing linked target for $ownerType #$ownerNumber",
    async ({ itemType, ownerType, ownerNumber, associatedNumber, targetNumber, label }) => {
      mocks.workspaceSidebarPreference = "item";
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      const repo = { ...workspaceResponse.repo, platform_repo_id: 101 };
      const workspace = {
        ...workspaceResponse,
        repo,
        item_type: ownerType,
        item_number: ownerNumber,
        associated_pr_number: associatedNumber,
      };
      const storageKey = 'kenn-forge-workspace-viewed-items:["self","ws-1"]';
      localStorage.setItem(
        storageKey,
        JSON.stringify({
          pr: null,
          issue: null,
          [itemType]: {
            provider: "github",
            platformHost: "github.com",
            platformRepoId: 202,
            owner: "acme",
            name: "other",
            repoPath: "acme/other",
            number: 55,
          },
        }),
      );
      let hidden = true;
      const writes: unknown[] = [];
      mocks.listWorkspaceTargets.mockImplementation(async () => ({
        kata_available: false,
        targets: hidden
          ? []
          : [
              {
                id: 0,
                type: itemType,
                number: targetNumber,
                repo,
                title: "Restored linked target",
                state: "open",
                source: "owner",
                unavailable: false,
                url: "",
              },
            ],
      }));
      const originalFetch = globalThis.fetch;
      vi.stubGlobal("fetch", async (input: Request | URL | string, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        const path = new URL(request.url).pathname;
        if (path === "/api/v1/workspaces/ws-1") return Response.json(workspace);
        if (path === "/api/v1/pulls" || path === "/api/v1/issues") return Response.json([]);
        if (path === "/api/v1/workspaces/ws-1/targets" && request.method === "PUT") {
          const body = await request.json();
          writes.push(body);
          hidden = body.hidden;
          return new Response(null, { status: 204 });
        }
        return originalFetch(input, init);
      });
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", hideWorkspaceList: true } });
      await fireEvent.click(await screen.findByRole("button", { name: "Search PRs and issues" }));
      await fireEvent.click(await screen.findByRole("option", { name: label }));
      expect(JSON.parse(localStorage.getItem(storageKey)!)).toEqual({ pr: null, issue: null });
      if (targetNumber === null) {
        expect(writes).toEqual([]);
        return;
      }
      await waitFor(() =>
        expect(writes).toEqual([
          {
            repository: { provider: "github", platform_host: "github.com", platform_repo_id: 101 },
            type: itemType,
            number: targetNumber,
            hidden: false,
          },
        ]),
      );
      await fireEvent.click(await screen.findByRole("button", { name: /^Targets/ }));
      expect(await screen.findByText("Restored linked target")).toBeTruthy();
    },
  );

  it("keeps a later target removal after an earlier clicked reference finishes resolving", async () => {
    const previousPath = window.location.pathname + window.location.search + window.location.hash;
    onTestFinished(() => navigate(previousPath));
    navigate("/terminal/ws-1");
    mocks.workspaceSidebarPreference = "item";
    localStorage.setItem("kenn-forge-workspace-sidebar-open", "true");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
    const repo = { ...workspaceResponse.repo, platform_repo_id: 101 };
    const target = {
      id: 1,
      type: "issue",
      number: 7,
      repo,
      title: "Linked issue",
      state: "open",
      source: "tracked",
      unavailable: false,
      url: "",
    };
    let hidden = false;
    const writes: boolean[] = [];
    const resolveStarted = Promise.withResolvers<void>();
    const releaseResolution = Promise.withResolvers<void>();
    mocks.listWorkspaceTargets.mockImplementation(async () => ({
      targets: hidden ? [] : [target],
      kata_available: false,
    }));
    const originalFetch = globalThis.fetch;
    vi.stubGlobal("fetch", async (input: Request | URL | string, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(input, init);
      const path = new URL(request.url).pathname;
      if (path === "/api/v1/workspaces/ws-1") return Response.json({ ...workspaceResponse, repo });
      if (path === "/api/v1/repos")
        return Response.json([
          { Platform: "github", PlatformHost: "github.com", PlatformRepoID: 101, Owner: "acme", Name: "widget" },
        ]);
      if (path === "/api/v1/repo/github/acme/widget") return Response.json({ PlatformRepoID: 101 });
      if (path === "/api/v1/repo/github/acme/widget/resolve/7") {
        resolveStarted.resolve();
        await releaseResolution.promise;
        return Response.json({ item_type: "issue", repo_tracked: true, number: 7 });
      }
      if (path === "/api/v1/workspaces/ws-1/targets" && request.method === "PUT") {
        const body = await request.json();
        expect(body.repository.platform_repo_id).toBe(101);
        hidden = body.hidden;
        writes.push(hidden);
        return new Response(null, { status: 204 });
      }
      return originalFetch(input, init);
    });
    const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", hideWorkspaceList: true } });
    await fireEvent.click(await screen.findByRole("button", { name: /^Targets/ }));
    const link = document.createElement("a");
    link.className = "item-ref";
    link.textContent = "Related issue";
    Object.assign(link.dataset, {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
      number: "7",
    });
    view.container.querySelector(".terminal-view")!.append(link);
    await fireEvent.click(link);
    await resolveStarted.promise;
    await fireEvent.click(await screen.findByRole("button", { name: "Remove Issue #7 from targets" }));
    releaseResolution.resolve();
    await waitFor(() => expect(writes).toHaveLength(2));
    expect(writes).toEqual([false, true]);
    expect(hidden).toBe(true);
  });

  it.each(["newer search selection", "newer missing link", "unmount", "no superseding action"] as const)(
    "presents a queued reference only while its selection remains current: %s",
    async (laterAction) => {
      const previousPath = window.location.pathname + window.location.search + window.location.hash;
      onTestFinished(() => navigate(previousPath));
      navigate("/terminal/ws-1");
      mocks.workspaceSidebarPreference = "item";
      localStorage.setItem("kenn-forge-workspace-sidebar-open", "true");
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      const storageKey = 'kenn-forge-workspace-viewed-items:["self","ws-1"]';
      localStorage.setItem(storageKey, JSON.stringify({ pr: null, issue: null }));
      const repo = { ...workspaceResponse.repo, platform_repo_id: 101 };
      const resolveStarted = Promise.withResolvers<void>();
      const releaseResolution = Promise.withResolvers<void>();
      onTestFinished(() => releaseResolution.resolve());
      const writes: number[] = [];
      const originalFetch = globalThis.fetch;
      vi.stubGlobal("fetch", async (input: Request | URL | string, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        const path = new URL(request.url).pathname;
        if (path === "/api/v1/workspaces/ws-1")
          return Response.json({ ...workspaceResponse, repo, item_type: "issue", item_number: 6 });
        if (path === "/api/v1/repos")
          return Response.json([
            { Platform: "github", PlatformHost: "github.com", PlatformRepoID: 101, Owner: "acme", Name: "widget" },
          ]);
        if (path === "/api/v1/pulls") return Response.json([]);
        if (path === "/api/v1/issues")
          return Response.json([{ repo, Number: 8, Title: "Newer issue", State: "open", Author: "maintainer" }]);
        if (path === "/api/v1/repo/github/acme/widget") return Response.json({ PlatformRepoID: 101 });
        if (path === "/api/v1/repo/github/acme/widget/resolve/7") {
          resolveStarted.resolve();
          await releaseResolution.promise;
          return Response.json({ item_type: "issue", repo_tracked: true, number: 7 });
        }
        if (path === "/api/v1/repo/github/acme/widget/resolve/9")
          return Response.json(
            { code: "notFound", title: "Not Found", status: 404, detail: "Item not found" },
            { status: 404 },
          );
        if (path === "/api/v1/workspaces/ws-1/targets" && request.method === "PUT") {
          writes.push((await request.json()).number);
          return new Response(null, { status: 204 });
        }
        return originalFetch(input, init);
      });
      const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", hideWorkspaceList: true } });
      await screen.findByText("Issue acme/widget#6");
      const link = document.createElement("a");
      link.className = "item-ref";
      link.textContent = "Related issue";
      Object.assign(link.dataset, {
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "widget",
        repoPath: "acme/widget",
        number: "7",
      });
      view.container.querySelector(".terminal-view")!.append(link);
      await fireEvent.click(link);
      await resolveStarted.promise;
      if (laterAction === "newer search selection") {
        await fireEvent.click(screen.getByRole("button", { name: "Search PRs and issues" }));
        await fireEvent.click(await screen.findByRole("option", { name: /#8.*Newer issue/ }));
        expect(screen.getByText("Issue acme/widget#8")).toBeTruthy();
      } else if (laterAction === "newer missing link") {
        link.dataset.number = "9";
        await fireEvent.click(link);
      } else if (laterAction === "unmount") {
        view.unmount();
      }
      releaseResolution.resolve();
      if (laterAction === "newer search selection") {
        await waitFor(() => expect(writes).toEqual([7, 8]));
        expect(screen.getByText("Issue acme/widget#8")).toBeTruthy();
        expect(JSON.parse(localStorage.getItem(storageKey)!)).toMatchObject({ issue: { number: 8 } });
      } else {
        await waitFor(() => expect(writes).toEqual([7]));
        if (laterAction === "no superseding action") {
          expect(screen.getByText("Issue acme/widget#7")).toBeTruthy();
          expect(JSON.parse(localStorage.getItem(storageKey)!)).toMatchObject({ issue: { number: 7 } });
        } else {
          if (laterAction === "newer missing link") {
            await waitFor(() =>
              expect(mocks.showFlash).toHaveBeenCalledWith("Item acme/widget#9 not found.", { tone: "danger" }),
            );
            expect(screen.getByText("Issue acme/widget#6")).toBeTruthy();
          }
          expect(JSON.parse(localStorage.getItem(storageKey)!)).toEqual({ pr: null, issue: null });
        }
      }
    },
  );

  it.each([
    ...(["workspace switch", "route change", "route round trip", "unmount", "no superseding action"] as const).flatMap(
      (laterAction) => (["provider page", "not found"] as const).map((outcome) => [laterAction, outcome] as const),
    ),
    ["workspace switch", "network failure"] as const,
    ["no superseding action", "network failure"] as const,
  ])("presents a late lookup result only while its workspace remains current: %s, %s", async (laterAction, outcome) => {
    const externalUrl = outcome === "provider page" ? "https://github.com/acme/widget/issues/7" : undefined;
    const previousPath = window.location.pathname + window.location.search + window.location.hash;
    onTestFinished(() => navigate(previousPath));
    navigate("/terminal/ws-1");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
    mocks.navigateToURL.mockReset();
    const repo = { ...workspaceResponse.repo, platform_repo_id: 101 };
    const resolveStarted = Promise.withResolvers<void>();
    const releaseResolution = Promise.withResolvers<void>();
    onTestFinished(() => releaseResolution.resolve());
    let resolveSettled = false;
    const originalFetch = globalThis.fetch;
    vi.stubGlobal("fetch", async (input: Request | URL | string, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(input, init);
      const path = new URL(request.url).pathname;
      if (path === "/api/v1/workspaces/ws-1" || path === "/api/v1/workspaces/ws-2")
        return Response.json({ ...workspaceResponse, id: path.split("/").at(-1), repo });
      if (path === "/api/v1/repos")
        return Response.json([
          { Platform: "github", PlatformHost: "github.com", PlatformRepoID: 101, Owner: "acme", Name: "widget" },
        ]);
      if (path === "/api/v1/repo/github/acme/widget/resolve/7") {
        resolveStarted.resolve();
        await releaseResolution.promise;
        resolveSettled = true;
        if (outcome === "network failure") throw new TypeError("Failed to fetch");
        return Response.json(
          { code: "notFound", title: "Not Found", status: 404, detail: "Item not found" },
          { status: 404 },
        );
      }
      return originalFetch(input, init);
    });
    const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", hideWorkspaceList: true } });
    await screen.findByRole("button", { name: "Search PRs and issues" });
    const link = document.createElement("a");
    link.className = "item-ref";
    link.textContent = "Related issue";
    Object.assign(link.dataset, {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
      number: "7",
      ...(externalUrl ? { externalUrl } : {}),
    });
    view.container.querySelector(".terminal-view")!.append(link);
    await fireEvent.click(link);
    await resolveStarted.promise;
    if (laterAction === "workspace switch") {
      await view.rerender({ workspaceId: "ws-2", hideWorkspaceList: true });
    } else if (laterAction === "route change") {
      navigate("/settings");
    } else if (laterAction === "route round trip") {
      navigate("/settings");
      navigate("/terminal/ws-1");
    } else if (laterAction === "unmount") {
      view.unmount();
    }
    releaseResolution.resolve();
    await waitFor(() => expect(resolveSettled).toBe(true));
    await new Promise((resolve) => setTimeout(resolve, 0));
    const current = laterAction === "no superseding action";
    const message = {
      "provider page": undefined,
      "not found": "Item acme/widget#7 not found.",
      "network failure": "Could not reach Forge to open acme/widget#7. Try again.",
    }[outcome];
    if (current && externalUrl) await waitFor(() => expect(mocks.navigateToURL).toHaveBeenCalledWith(externalUrl));
    else expect(mocks.navigateToURL).not.toHaveBeenCalled();
    if (current && message)
      await waitFor(() => expect(mocks.showFlash).toHaveBeenCalledWith(message, { tone: "danger" }));
    expect(mocks.showFlash.mock.calls.map(([text]) => text)).toEqual(current && message ? [message] : []);
  });

  it.each(["workspace switch", "no superseding action"] as const)(
    "opens an added repository's item only while the offering workspace stays selected: %s",
    async (laterAction) => {
      const previousPath = window.location.pathname + window.location.search + window.location.hash;
      onTestFinished(() => navigate(previousPath));
      navigate("/terminal/ws-1");
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      mocks.offerAddRepository.mockReset();
      const repo = { ...workspaceResponse.repo, platform_repo_id: 101 };
      const saves: string[] = [];
      const runCommand = vi.spyOn(mocks.runtime, "runCommand");
      const originalFetch = globalThis.fetch;
      vi.stubGlobal("fetch", async (input: Request | URL | string, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        const path = new URL(request.url).pathname;
        if (path === "/api/v1/workspaces/ws-1" || path === "/api/v1/workspaces/ws-2") {
          return Response.json({
            ...workspaceResponse,
            id: path.split("/").at(-1),
            git_head_ref: path.endsWith("ws-2") ? "feature/second-workspace" : workspaceResponse.git_head_ref,
            repo,
          });
        }
        if (path === "/api/v1/repo/github/acme/other/resolve/7")
          return Response.json({ item_type: "issue", repo_tracked: false, number: 7 });
        if (path === "/api/v1/repo/github/acme/other") return Response.json({ PlatformRepoID: 202 });
        if (/^\/api\/v1\/workspaces\/ws-\d\/targets$/.test(path) && request.method === "PUT") {
          saves.push(path);
          return new Response(null, { status: 204 });
        }
        return originalFetch(input, init);
      });
      const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", hideWorkspaceList: true } });
      await screen.findByRole("button", { name: "Search PRs and issues" });
      const link = document.createElement("a");
      link.className = "item-ref";
      link.textContent = "Untracked issue";
      Object.assign(link.dataset, {
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "other",
        repoPath: "acme/other",
        number: "7",
      });
      view.container.querySelector(".terminal-view")!.append(link);
      await fireEvent.click(link);
      await waitFor(() => expect(mocks.offerAddRepository).toHaveBeenCalledTimes(1));
      if (laterAction === "workspace switch") {
        await view.rerender({ workspaceId: "ws-2", hideWorkspaceList: true });
        await waitFor(() =>
          expect(document.querySelector(".header-branch")?.textContent).toBe("feature/second-workspace"),
        );
      }
      const onNavigate = mocks.offerAddRepository.mock.calls[0]![1];
      const commandsBefore = runCommand.mock.results.length;
      onNavigate({
        itemType: "issue",
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "other",
        repoPath: "acme/other",
        number: 7,
      });
      const commands = runCommand.mock.results.slice(commandsBefore).map((result) => result.value);
      await Promise.all(commands.map((command) => command.exit));
      if (laterAction === "workspace switch") {
        expect(commands).toHaveLength(0);
        expect(saves).toEqual([]);
        expect(screen.queryByText("Issue acme/other#7")).toBeNull();
      } else {
        expect(await screen.findByText("Issue acme/other#7")).toBeTruthy();
        await waitFor(() => expect(saves).toEqual(["/api/v1/workspaces/ws-1/targets"]));
      }
    },
  );

  it.each(["another link", "unmount"])("reports an accepted target save failure after %s", async (laterAction) => {
    const previousPath = window.location.pathname + window.location.search + window.location.hash;
    onTestFinished(() => navigate(previousPath));
    navigate("/terminal/ws-1");
    mocks.workspaceSidebarPreference = "item";
    localStorage.setItem("kenn-forge-workspace-sidebar-open", "true");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
    const started = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    onTestFinished(() => release.resolve());
    const writes: number[] = [];
    const originalFetch = globalThis.fetch;
    vi.stubGlobal("fetch", async (input: Request | URL | string, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(input, init);
      const path = new URL(request.url).pathname;
      const repo = {
        Platform: "github",
        PlatformHost: "github.com",
        PlatformRepoID: 101,
        Owner: "acme",
        Name: "widget",
      };
      if (path === "/api/v1/repos") return Response.json([repo]);
      if (path === "/api/v1/repo/github/acme/widget") return Response.json(repo);
      if (path === "/api/v1/repo/github/acme/widget/resolve/7" || path === "/api/v1/repo/github/acme/widget/resolve/8")
        return Response.json({ item_type: "issue", repo_tracked: true, number: Number(path.split("/").at(-1)) });
      if (path === "/api/v1/workspaces/ws-1/targets" && request.method === "PUT") {
        const { number } = await request.json();
        writes.push(number);
        if (number === 7) {
          started.resolve();
          await release.promise;
          return Response.json(
            { code: "serviceUnavailable", title: "Service Unavailable", status: 503, detail: "Worker unavailable" },
            { status: 503 },
          );
        }
        return new Response(null, { status: 204 });
      }
      return originalFetch(input, init);
    });
    const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", hideWorkspaceList: true } });
    await screen.findByRole("button", { name: "Search PRs and issues" });
    const link = document.createElement("a");
    link.className = "item-ref";
    Object.assign(link.dataset, {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
      number: "7",
    });
    view.container.querySelector(".terminal-view")!.append(link);
    await fireEvent.click(link);
    await started.promise;
    if (laterAction === "another link") {
      link.dataset.number = "8";
      await fireEvent.click(link);
    } else {
      view.unmount();
    }
    release.resolve();
    await waitFor(() =>
      expect(mocks.showFlash).toHaveBeenCalledWith("Could not save target. Open it again to retry.", {
        tone: "danger",
      }),
    );
    await waitFor(() => expect(writes).toEqual(laterAction === "another link" ? [7, 8] : [7]));
  });

  it("explains workspace creation in the main pane when no workspaces exist", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: Request | URL | string) => {
        const url = input instanceof Request ? input.url : String(input);
        const { pathname } = new URL(url, "http://localhost");
        if (pathname.endsWith("/api/v1/workspaces")) {
          return Promise.resolve(Response.json({ workspaces: [] }));
        }
        if (pathname.endsWith("/api/v1/snapshot")) {
          return Promise.resolve(
            Response.json({
              workspaces: [],
              hosts: [
                {
                  configKey: "local",
                  diagnostics: [],
                  id: "local",
                  kind: "self",
                  name: "local",
                  operationAvailability: {},
                  platform: "darwin",
                  preferredTransport: "local",
                  reachable: true,
                  tmuxSessions: [],
                },
              ],
            }),
          );
        }
        if (pathname.endsWith("/api/v1/settings")) {
          return Promise.resolve(
            Response.json({
              launch_targets: [
                {
                  key: "configured-agent",
                  label: "Configured Agent",
                  kind: "agent",
                  source: "config",
                  available: true,
                },
                {
                  key: "plain_shell",
                  label: "Shell",
                  kind: "plain_shell",
                  source: "system",
                  available: true,
                },
              ],
            }),
          );
        }
        return Promise.resolve(Response.json({}));
      }),
    );

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "",
      },
    });

    expect(await screen.findByText("Create a workspace to run agents on a branch")).toBeTruthy();
    expect(screen.getByText(/a PR workspace checks out the PR head/i)).toBeTruthy();
    expect(screen.getByText(/From a PR or issue, use the/i)).toBeTruthy();
    expect(screen.getByText(/use New workspace in the sidebar/i)).toBeTruthy();
    const exampleCard = screen.getByLabelText("Workspace workflow example");
    expect(exampleCard).toBeTruthy();
    expect(screen.queryByText("Example workflow")).toBeNull();
    const createWorkspaceButton = screen.getByRole("button", {
      name: "Create Workspace",
    }) as HTMLButtonElement;
    expect(createWorkspaceButton.disabled).toBe(true);
    expect(createWorkspaceButton.getAttribute("title")).toContain("launch agents");
    const capabilityCopy = screen.getByText(/start agents, local review sessions, or a shell/i);
    expect(screen.getByText("You can then launch configured agents via the buttons provided")).toBeTruthy();
    const exampleHeading = await screen.findByText("Launch");
    expect(capabilityCopy.compareDocumentPosition(exampleHeading) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.queryByText("New session")).toBeNull();
    expect(screen.queryByRole("button", { name: /Codex review agent/i })).toBeNull();
    expect(screen.queryByRole("button", { name: /Claude review agent/i })).toBeNull();
    expect((screen.getByRole("button", { name: /Configured Agent/i }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: /Shell/i }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("does not count an embedded workspace that is only displayed or touched", async () => {
    claimForPrs();
    noteWorkspacePaneRendered("prs");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(true, [runningSession]));
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" } });
    const region = await screen.findByRole("region", { name: "Workflow panes" });
    await waitFor(() => expect(screen.queryByText("Loading workspace runtime...")).toBeNull());
    await fireEvent.pointerDown(region);
    await fireEvent.keyDown(region, { key: "a" });
    await fireEvent.wheel(region);
    getInlineWorkspaceController("prs").focusTerminal();
    await tick();
    expect(coreActions).not.toHaveBeenCalled();
  });

  it.each([
    ["ready", false],
    ["error", false],
    ["creating", false],
    ["deleting", true],
    ["ready", true],
  ] as const)(
    "counts a visible standalone workspace with status %s and deletion pending %s",
    async (status, blocked) => {
      const visibility = vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
      if (blocked) beginWorkspaceDeletion("ws-1", undefined);
      const originalFetch = globalThis.fetch;
      vi.stubGlobal(
        "fetch",
        vi.fn((input: Request | URL | string, init?: RequestInit) =>
          fetchPath(input) === "/api/v1/workspaces/ws-1"
            ? Promise.resolve(Response.json({ ...workspaceResponse, status, error_message: "Setup command failed" }))
            : originalFetch(input, init),
        ),
      );
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(true, [runningSession]));
      const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", hostVisible: false } });
      if (status === "ready") await screen.findByRole("tab", { name: runningSession.label });
      else if (status === "error") await screen.findByText("Setup command failed");
      else if (status === "deleting") await screen.findByText("Deleting workspace...");
      else await screen.findByText("Setting up workspace...");
      expect(coreActions).not.toHaveBeenCalled();
      await view.rerender({ workspaceId: "ws-1", hostVisible: true });
      expect(coreActions).not.toHaveBeenCalled();
      visibility.mockReturnValue("visible");
      document.dispatchEvent(new Event("visibilitychange"));
      if (blocked) {
        await tick();
        expect(coreActions).not.toHaveBeenCalled();
        return;
      }
      await waitFor(() =>
        expect(coreActions).toHaveBeenCalledWith(
          { event: "workspace_opened", properties: { item_type: "pull_request", surface: "web" } },
          {},
        ),
      );
      expect(
        coreActions.mock.calls.filter(([event]) => (event as { event: string }).event === "workspace_opened"),
      ).toHaveLength(1);
    },
  );

  it("uses the launch target harness icon for a workflow session tab", async () => {
    const codexSession = {
      ...runningSession,
      target_key: "codex-review",
      label: "Review Agent",
    } satisfies RuntimeSession;
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(true, [codexSession]));

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    const tab = await screen.findByRole("tab", { name: "Review Agent" });
    expect(tab.querySelector(".kit-harness-icon--openai")).not.toBeNull();
  });

  it.each([
    ["matched", "Last push", "GitHub confirms your author and committer identity."],
    ["preserved_author", "Last push", "This commit preserves another author's identity."],
    ["mismatch", "Check push identity", "Check the commit identity before continuing."],
    ["unverified", "Verify push identity", "Push succeeded; GitHub attribution has not been verified."],
  ])("keeps %s push details behind the workspace control", async (status, label, message) => {
    const fallback = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation((input, init) => {
      const request = input instanceof Request ? input : new Request(input, init);
      if (new URL(request.url).pathname.endsWith("/workspaces/ws-1")) {
        return Promise.resolve(
          Response.json({
            ...workspaceResponse,
            commit_attribution: {
              status,
              message,
              repository: "acme/widget",
              branch: "feature/session-exit",
              oid: "0123456789abcdef0123456789abcdef01234567",
              pushed: true,
              expected_github_user_id: 123,
              author_id: 123,
              committer_id: 123,
              author_name: "Alex Example",
              author_email: "alex@example.test",
              committer_name: "Sam Example",
              committer_email: "sam@example.test",
            },
          }),
        );
      }
      return fallback(input, init);
    });
    const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    const trigger = await screen.findByRole("button", { name: label });
    expect(screen.queryByText(message)).toBeNull();
    await fireEvent.click(trigger);
    const dialog = screen.getByRole("dialog", { name: "Last push" });
    expect(within(dialog).getByText(message)).toBeTruthy();
    expect(within(dialog).getByText("Alex Example")).toBeTruthy();
    expect(within(dialog).getByText("sam@example.test")).toBeTruthy();
    expect(within(dialog).getByText("0123456789ab")).toBeTruthy();
    await view.rerender({ workspaceId: "" });
    expect(screen.queryByRole("dialog", { name: "Last push" })).toBeNull();
    await view.rerender({ workspaceId: "ws-1" });
    await screen.findByRole("button", { name: label });
    expect(screen.queryByRole("dialog", { name: "Last push" })).toBeNull();
  });

  it("unfreezes the workspace when a refresh drops push identity", async () => {
    const eventSources = installEventSourceRecorder();
    const attribution = {
      status: "matched",
      message: "GitHub confirms your author and committer identity.",
      repository: "acme/widget",
      branch: "feature/session-exit",
      oid: "0123456789abcdef0123456789abcdef01234567",
      pushed: true,
      expected_github_user_id: 123,
      author_id: 123,
      committer_id: 123,
      author_name: "Alex Example",
      author_email: "alex@example.test",
      committer_name: "Sam Example",
      committer_email: "sam@example.test",
    };
    let includeAttribution = true;
    const fetchMock = vi.fn().mockImplementation((input: Request | URL | string) => {
      const pathname = fetchPath(input);
      if (pathname.endsWith("/workspaces/ws-1")) {
        return Promise.resolve(
          Response.json({
            ...workspaceResponse,
            ...(includeAttribution ? { commit_attribution: attribution } : {}),
          }),
        );
      }
      if (pathname.endsWith("/api/v1/workspaces")) {
        return Promise.resolve(Response.json({ workspaces: [workspaceResponse] }));
      }
      return Promise.resolve(Response.json({}));
    });
    vi.stubGlobal("fetch", fetchMock);
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    await fireEvent.click(await screen.findByRole("button", { name: "Last push" }));
    expect(screen.getByRole("dialog", { name: "Last push" })).toBeTruthy();
    await waitFor(() => expect(document.querySelector<HTMLElement>(".terminal-view")?.inert).toBe(true));

    includeAttribution = false;
    await waitFor(() => expect(latestWorkspaceEventListeners(eventSources).workspace_status).toBeTypeOf("function"));
    latestWorkspaceEventListeners(eventSources).workspace_status?.(
      new MessageEvent("workspace_status", { data: JSON.stringify({ id: "ws-1" }) }),
    );

    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Last push" })).toBeNull());
    expect(screen.queryByRole("button", { name: "Last push" })).toBeNull();
    expect(document.querySelector<HTMLElement>(".terminal-view")?.inert).toBe(false);

    includeAttribution = true;
    latestWorkspaceEventListeners(eventSources).workspace_status?.(
      new MessageEvent("workspace_status", { data: JSON.stringify({ id: "ws-1" }) }),
    );

    await screen.findByRole("button", { name: "Last push" });
    expect(screen.queryByRole("dialog", { name: "Last push" })).toBeNull();
    expect(document.querySelector<HTMLElement>(".terminal-view")?.inert).toBe(false);
  });

  it("persists toolbar font zoom through shared settings", async () => {
    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await fireEvent.click(
      await screen.findByRole("button", {
        name: "Increase terminal font size",
      }),
    );
    await waitFor(() => {
      expect(mocks.mockUpdateSettings).toHaveBeenCalledWith({
        terminal: expect.objectContaining({ font_size: 15 }),
      });
    });
    expect(mocks.mockSetTerminalSettings).toHaveBeenCalledWith(expect.objectContaining({ font_size: 15 }));
  });

  describe.each(["workflow", "dock", "promoted"] as const)("font zoom selection in the %s pane", (region) => {
    it.each(["acp", "plain_shell"] as const)(
      "retains the selected %s session when the toolbar receives focus",
      async (kind) => {
        const workflowSession = { ...runningSession, kind: kind === "acp" ? "agent" : "acp" };
        const selectedSession = {
          ...reviewerSession,
          kind,
          display_region: region === "workflow" ? "workflow" : "terminal",
        };
        mocks.getWorkspaceRuntime.mockResolvedValue({
          launch_targets: [],
          sessions: [workflowSession, selectedSession],
        });
        localStorage.setItem(
          "kenn-forge-workspace-terminal-layout:ws-1",
          region === "workflow"
            ? persistedTwoSessionWorkflowLayout(workflowSession.key, selectedSession.key)
            : JSON.stringify({ ...JSON.parse(persistedTerminalLayout("tabs")), open: true }),
        );
        if (region === "promoted") claimForPrs();
        render(WorkspaceTerminalView, {
          props: { workspaceId: "ws-1", paneSurface: region === "promoted" ? "prs" : undefined },
        });
        if (region === "promoted") render(WorkspacePaneControls);
        await screen.findByRole("tab", { name: /Helper/ });
        const workflowPane = document.querySelector<HTMLElement>('[data-pane-key="session:ws-1:helper"]')!;
        await fireEvent.focusIn(workflowPane);

        let selectedPane: HTMLElement | undefined;
        if (region === "promoted") {
          const layout = getPaneLayoutStore("prs");
          noteWorkspacePaneRendered("prs");
          const paneKey = sessionPaneKey("ws-1", undefined, selectedSession.key);
          expect(promoteSessionBesideWorkspace(layout, paneKey)).toBe(true);
          layout.notePaneRender({
            activeInputTabKey: paneKey,
            editableTabs: ["workspace", paneKey],
            onScreenTabs: ["workspace", paneKey],
            flattened: false,
            soloChromeTabs: [],
          });
          flushSync();
          // The surface releases input ownership when focus moves to its toolbar.
          layout.notePaneRender({ ...layout.paneRender()!, activeInputTabKey: null });
          flushSync();
          const controls = screen.getByRole("button", { name: "Workspace controls" });
          controls.focus();
          await fireEvent.click(controls);
        } else {
          selectedPane =
            region === "workflow"
              ? document.querySelector<HTMLElement>('[data-pane-key="session:ws-1:reviewer"]')!
              : await screen.findByRole("group", { name: "Reviewer split drop targets" });
          await fireEvent.focusIn(selectedPane);
        }

        const target = kind === "acp" ? "ACP" : "terminal";
        const increase = screen.getByRole("button", { name: `Increase ${target} font size` });
        if (selectedPane) await fireEvent.focusOut(selectedPane, { relatedTarget: increase });
        increase.focus();
        await fireEvent.click(increase);
        await waitFor(() =>
          expect(mocks.mockUpdateSettings).toHaveBeenCalledWith(
            kind === "acp" ? { acp: { font_size: 14 } } : { terminal: expect.objectContaining({ font_size: 15 }) },
          ),
        );
        await waitFor(() =>
          expect(kind === "acp" ? mocks.mockSetACPSettings : mocks.mockSetTerminalSettings).toHaveBeenCalledWith(
            expect.objectContaining({ font_size: kind === "acp" ? 14 : 15 }),
          ),
        );
        expect(kind === "acp" ? mocks.mockSetTerminalSettings : mocks.mockSetACPSettings).not.toHaveBeenCalled();

        // Returning to the workflow must replace the retained dock/pane selection.
        await fireEvent.focusIn(workflowPane);
        expect(
          screen.getByRole("group", { name: kind === "acp" ? "Terminal font size" : "ACP font size" }),
        ).toBeTruthy();
      },
    );
  });

  it.each([
    ["Meta+=", { key: "=", metaKey: true }],
    ["Ctrl+-", { key: "-", ctrlKey: true }],
    ["Meta+0", { key: "0", metaKey: true }],
  ] as const)("leaves %s untouched while a terminal is focused", async (_label, init) => {
    const { container } = render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("button", { name: "Increase terminal font size" });
    const terminalInput = document.createElement("textarea");
    container.querySelector(".terminal-container")?.append(terminalInput);
    terminalInput.focus();
    const event = new KeyboardEvent("keydown", {
      ...init,
      bubbles: true,
      cancelable: true,
    });
    terminalInput.dispatchEvent(event);
    await Promise.resolve();

    expect(event.defaultPrevented).toBe(false);
    expect(mocks.mockUpdateSettings).not.toHaveBeenCalled();
  });

  it.each([
    ["starting", "Helper starting", "kit-status-dot--stale"],
    ["error", "Helper unavailable", "kit-status-dot--unclean"],
  ] as const)("maps a %s workflow session to a semantic tab status", async (status, label, className) => {
    mocks.getWorkspaceRuntime.mockResolvedValue({
      launch_targets: [],
      sessions: [{ ...runningSession, status }],
    });

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    expect(await screen.findByRole("tab", { name: `Helper, ${label}` })).toBeTruthy();
    expect(screen.getByLabelText(label).classList.contains(className)).toBe(true);
  });

  it.each([0, 1])(
    "selects the fallback with %s remaining agents when the selected terminal exits",
    async (remaining) => {
      mocks.getWorkspaceRuntime.mockResolvedValue(
        remaining ? runtimeWithTwoWorkflowSessions() : runtimeWithStaleSession(),
      );
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
      await screen.findByRole("region", { name: "Workflow panes" });
      await screen.findByRole("tab", { name: "Helper" });
      await waitFor(() => expect(runtimeSockets()).toHaveLength(1));
      if (remaining === 0) mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      runtimeSockets()[0]!.onmessage(
        new MessageEvent("message", {
          data: JSON.stringify({ type: "exited", code: 0 }),
        }),
      );
      await waitFor(() => expect(screen.queryByRole("tab", { name: /Helper/ })).toBeNull());
      await waitFor(() =>
        expect(
          screen.getByRole("tab", { name: remaining ? "Reviewer" : "Workspace" }).getAttribute("aria-selected"),
        ).toBe("true"),
      );
      expect(localStorage.getItem("kenn-forge-workspace-active-tab:ws-1")).toBe(
        remaining ? "session:ws-1:reviewer" : "home",
      );
      expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
    },
  );

  it("hides pane workspace info until the selected workspace loads", async () => {
    serveAnyWorkspace();
    claimForPrs();
    const { rerender } = render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", paneSurface: "prs" },
    });
    render(WorkspacePaneControls);
    await fireEvent.click(await screen.findByRole("button", { name: "Workspace info" }));
    expect(within(screen.getByRole("dialog", { name: "Workspace info" })).getByText("/tmp/worktree")).toBeTruthy();

    const metadata = deferred<Response>();
    const originalFetch = globalThis.fetch;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: Request | URL | string, init?: RequestInit) =>
        fetchPath(input) === "/api/v1/workspaces/ws-2" ? metadata.promise : originalFetch(input, init),
      ),
    );
    await rerender({ workspaceId: "ws-2", paneSurface: "prs" });
    await waitFor(() => expect(hostedWorkspaceControls()?.workspaceKey).toContain("ws-2"));
    expect(screen.queryByRole("button", { name: "Workspace info" })).toBeNull();
    expect(screen.queryByRole("dialog", { name: "Workspace info" })).toBeNull();

    metadata.resolve(Response.json({ ...workspaceResponse, id: "ws-2", worktree_path: "/tmp/second-worktree" }));
    await fireEvent.click(await screen.findByRole("button", { name: "Workspace info" }));
    expect(
      within(screen.getByRole("dialog", { name: "Workspace info" })).getByText("/tmp/second-worktree"),
    ).toBeTruthy();
  });

  it("shows workspace information without changing the selected terminal", async () => {
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    const agent = await screen.findByRole("tab", { name: /Helper/ });
    await fireEvent.click(await screen.findByRole("button", { name: "Workspace info" }));
    const info = await screen.findByRole("dialog", { name: "Workspace info" });
    expect(within(info).getByText("/tmp/worktree")).toBeTruthy();
    expect(within(info).getByText("acme/widget #7")).toBeTruthy();
    expect(agent.getAttribute("aria-selected")).toBe("true");
    await fireEvent.keyDown(document.body, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "Workspace info" })).toBeNull();
    expect(agent.getAttribute("aria-selected")).toBe("true");
  });

  it("restores workspace focus when the focused workflow content exits", async () => {
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      JSON.stringify({
        version: 1,
        open: false,
        dock: "bottom",
        height: 300,
        activeSessionKey: null,
        tree: null,
        sessionRegions: { "ws-1:helper": "workflow", "ws-1:reviewer": "workflow" },
        workflowMode: "tabs",
        workflowTree: {
          type: "leaf",
          id: "wf-sessions",
          tabs: ["session:ws-1:helper", "session:ws-1:reviewer"],
          activeTabKey: "session:ws-1:helper",
        },
        customSessionLabels: {},
      }),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());
    claimForPrs();
    noteWorkspacePaneRendered("prs");
    const runCommand = mocks.runtime.runCommand.bind(mocks.runtime);
    const recoveryStarted = deferred<void>();
    const releaseRecovery = deferred<void>();
    vi.spyOn(mocks.runtime, "runCommand").mockImplementation((program, options) =>
      runCommand(
        options.operation === "workspace.restore.focus"
          ? Effect.sync(() => recoveryStarted.resolve()).pipe(
              Effect.andThen(Effect.promise(() => releaseRecovery.promise)),
              Effect.andThen(program),
            )
          : program,
        options,
      ),
    );
    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    const focusTarget = await screen.findByRole("button", { name: "Move Helper to terminal" });
    focusTarget.focus();
    expect(document.activeElement).toBe(focusTarget);
    const workflowStage = screen.getByRole("region", { name: "Workflow panes" });
    await waitFor(() =>
      expect(document.querySelectorAll(".workspace-stage .tabbed-panel-leaf.input-active")).toHaveLength(1),
    );
    await waitFor(() => expect(sockets).toHaveLength(1));

    sockets[0]!.onmessage?.(
      new MessageEvent("message", {
        data: JSON.stringify({ type: "exited", code: 0 }),
      }),
    );
    await recoveryStarted.promise;
    workflowStage.dispatchEvent(new FocusEvent("focusout", { bubbles: true, relatedTarget: document.body }));
    flushSync();
    releaseRecovery.resolve();

    await waitFor(() => expect(screen.queryByRole("tab", { name: /Helper/ })).toBeNull());
    expect(focusTarget.isConnected).toBe(false);
    await waitFor(() => expect(document.activeElement).toBe(document.querySelector(".terminal-view")));
  });

  it("starts the runtime request before workspace metadata resolves without fetching it twice", async () => {
    const workspaceRequest = deferred<Response>();
    const runtimeRequest = deferred<ReturnType<typeof runtimeWithStaleSession>>();
    let workspaceRequestStarted = false;
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: Request | URL | string) => {
        const url = input instanceof Request ? input.url : String(input);
        const { pathname } = new URL(url, "http://localhost");
        if (pathname.endsWith("/workspaces/ws-1")) {
          workspaceRequestStarted = true;
          return workspaceRequest.promise;
        }
        if (pathname.endsWith("/api/v1/workspaces")) {
          return Promise.resolve(Response.json({ workspaces: [workspaceResponse] }));
        }
        return Promise.resolve(Response.json({}));
      }),
    );
    mocks.getWorkspaceRuntime.mockReturnValue(runtimeRequest.promise);

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await waitFor(() => expect(workspaceRequestStarted).toBe(true));
    expect(mocks.getWorkspaceRuntime).toHaveBeenCalledWith("ws-1", undefined);

    runtimeRequest.resolve(runtimeWithStaleSession());
    workspaceRequest.resolve(Response.json(workspaceResponse));

    await screen.findByRole("button", { name: "Workspace info" });
    await screen.findByRole("tab", { name: /Helper/ });
    expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(1);
  });

  it("polls local workspace runtime so peer-spawned sessions appear", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    const intervalCallbacks: Array<{ callback: () => void; delay: number | undefined }> = [];
    const setIntervalSpy = capturePollingIntervals(intervalCallbacks);
    const initialRuntime = deferred<{ launch_targets: never[]; sessions: never[] }>();
    mocks.getWorkspaceRuntime
      .mockReturnValueOnce(initialRuntime.promise)
      .mockResolvedValueOnce(runtimeWithSession("2026-04-29T00:03:00Z"));

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledWith("ws-1", undefined));
    await waitFor(() => expect(intervalCallbacks.some((interval) => interval.delay === 3000)).toBe(true));
    initialRuntime.resolve({ launch_targets: [], sessions: [] });
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(screen.queryByRole("tab", { name: /Helper/ })).toBeNull();
    const runtimePoll = intervalCallbacks.find((interval) => interval.delay === 3000);
    expect(runtimePoll).toBeTruthy();

    runtimePoll!.callback();

    await waitFor(() => expect(screen.getByRole("tab", { name: /Helper/ })).toBeTruthy());
    expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(2);
    // The showing view's open read and polls tell the host someone is viewing.
    expect(mocks.workspaceRuntimeParams.mock.calls.map(([params]) => params)).toEqual([
      { viewing: true },
      { viewing: true },
    ]);
    setIntervalSpy.mockRestore();
  });

  it("does not reapply identical runtime polls to an active terminal", async () => {
    const intervalCallbacks: Array<{ callback: () => void; delay: number | undefined }> = [];
    capturePollingIntervals(intervalCallbacks);
    const requestAnimationFrameSpy = vi.fn((callback: FrameRequestCallback) => {
      callback(0);
      return 1;
    });
    vi.stubGlobal("requestAnimationFrame", requestAnimationFrameSpy);
    const layoutStorageSpy = vi.spyOn(Storage.prototype, "setItem");
    const runtimePayload = runtimeWithStaleSession();
    mocks.getWorkspaceRuntime.mockImplementation(async () => structuredClone(runtimePayload));

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("tab", { name: /Helper/ });
    await waitFor(() => expect(mocks.mockTerminalInstances).toHaveLength(1));
    const runtimePoll = intervalCallbacks.find((interval) => interval.delay === 3000);
    expect(runtimePoll).toBeTruthy();
    const runtimeRequestCount = mocks.getWorkspaceRuntime.mock.calls.length;
    const terminalCount = mocks.mockTerminalInstances.length;
    mocks.mockFit.mockClear();
    requestAnimationFrameSpy.mockClear();
    layoutStorageSpy.mockClear();

    runtimePoll!.callback();

    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(runtimeRequestCount + 1));
    await Promise.resolve();
    expect(mocks.mockTerminalInstances).toHaveLength(terminalCount);
    expect(mocks.mockFit).not.toHaveBeenCalled();
    expect(requestAnimationFrameSpy).not.toHaveBeenCalled();
    expect(layoutStorageSpy).not.toHaveBeenCalled();
  });

  it("reapplies an authoritative runtime response after a local rename", async () => {
    const intervalCallbacks: Array<{ callback: () => void; delay: number | undefined }> = [];
    capturePollingIntervals(intervalCallbacks);
    const serverRuntime = runtimeWithStaleSession();
    mocks.getWorkspaceRuntime.mockImplementation(async () => structuredClone(serverRuntime));

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("tab", { name: /Helper/ });
    await fireEvent.click(screen.getByRole("button", { name: "Rename Helper" }));
    const input = await screen.findByRole("textbox", { name: "Name" });
    await fireEvent.input(input, { target: { value: "Review helper" } });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await screen.findByRole("tab", { name: /Review helper/ });

    const runtimePoll = intervalCallbacks.find((interval) => interval.delay === 3000);
    expect(runtimePoll).toBeTruthy();
    runtimePoll!.callback();

    await waitFor(() => expect(screen.getByRole("tab", { name: "Helper" })).toBeTruthy());
    expect(screen.queryByRole("tab", { name: /Review helper/ })).toBeNull();
  });

  it("ignores a runtime poll that started before a local rename", async () => {
    const intervalCallbacks: Array<{ callback: () => void; delay: number | undefined }> = [];
    capturePollingIntervals(intervalCallbacks);
    const stalePoll = deferred<ReturnType<typeof runtimeWithStaleSession>>();
    mocks.getWorkspaceRuntime
      .mockResolvedValueOnce(runtimeWithStaleSession())
      .mockReturnValueOnce(stalePoll.promise)
      .mockResolvedValueOnce({
        ...runtimeWithStaleSession(),
        sessions: [{ ...runningSession, label: "Review helper" }],
      });

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("tab", { name: "Helper" });
    const runtimePoll = intervalCallbacks.find((interval) => interval.delay === 3000);
    expect(runtimePoll).toBeTruthy();
    runtimePoll!.callback();
    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(2));

    await fireEvent.click(screen.getByRole("button", { name: "Rename Helper" }));
    const input = await screen.findByRole("textbox", { name: "Name" });
    await fireEvent.input(input, { target: { value: "Review helper" } });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await screen.findByRole("tab", { name: /Review helper/ });

    stalePoll.resolve(runtimeWithStaleSession());
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(screen.getByRole("tab", { name: /Review helper/ })).toBeTruthy();

    runtimePoll!.callback();
    await waitFor(() => expect(mocks.getWorkspaceRuntime.mock.calls.length).toBeGreaterThanOrEqual(3));
  });

  it("polls remote workspace runtime so peer-spawned sessions appear", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:fleet:member:ws-1", "home");
    const intervalCallbacks: Array<{ callback: () => void; delay: number | undefined }> = [];
    const setIntervalSpy = capturePollingIntervals(intervalCallbacks);
    const initialRuntime = deferred<{ launch_targets: never[]; sessions: never[] }>();
    mocks.getWorkspaceRuntime
      .mockReturnValueOnce(initialRuntime.promise)
      .mockResolvedValueOnce(runtimeWithSession("2026-04-29T00:03:00Z"));

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        workspaceHostKey: "member",
      },
    });

    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledWith("ws-1", "member"));
    await waitFor(() => expect(intervalCallbacks.some((interval) => interval.delay === 3000)).toBe(true));
    initialRuntime.resolve({ launch_targets: [], sessions: [] });
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(screen.queryByRole("tab", { name: /Helper/ })).toBeNull();
    expect(screen.queryByRole("button", { name: "Kata" })).toBeNull();
    const runtimePoll = intervalCallbacks.find((interval) => interval.delay === 3000);
    expect(runtimePoll).toBeTruthy();

    runtimePoll!.callback();

    await waitFor(() => expect(screen.getByRole("tab", { name: /Helper/ })).toBeTruthy());
    expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(2);
    setIntervalSpy.mockRestore();
  });

  it("persists remote terminal layout under the fleet-scoped workspace key", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:fleet:member:ws-1", "home");
    localStorage.removeItem("kenn-forge-workspace-terminal-layout:ws-1");
    mocks.getWorkspaceRuntime.mockResolvedValue({ launch_targets: [], sessions: [] });

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        workspaceHostKey: "member",
      },
    });

    await screen.findByRole("button", { name: "Workspace info" });
    await waitFor(() =>
      expect(localStorage.getItem("kenn-forge-workspace-terminal-layout:fleet:member:ws-1")).toContain(
        '"workflowMode":"tabs"',
      ),
    );
    expect(localStorage.getItem("kenn-forge-workspace-terminal-layout:ws-1")).toBeNull();
  });

  it("does not show remote runtime while same-id local workspace data is still cached", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "session:ws-1:helper");
    localStorage.setItem("kenn-forge-workspace-active-tab:fleet:member:ws-1", "home");
    const remoteWorkspace = deferred<typeof workspaceResponse>();
    const eventSources = installEventSourceRecorder();

    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: Request | URL | string) => {
        const url = input instanceof Request ? input.url : String(input);
        const { pathname } = new URL(url, "http://localhost");
        if (pathname === "/api/v1/workspaces/ws-1") {
          return Promise.resolve(Response.json(workspaceResponse));
        }
        if (pathname === "/api/v1/fleet/hosts/member/workspaces/ws-1") {
          return remoteWorkspace.promise.then((workspace) => Response.json({ ...workspace, fleet_host_key: "member" }));
        }
        if (pathname === "/api/v1/workspaces") {
          return Promise.resolve(
            Response.json({
              workspaces: [workspaceResponse],
            }),
          );
        }
        return Promise.resolve(Response.json({}));
      }),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithStaleSession());
    const { rerender } = render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("tab", { name: /Helper/ });

    mocks.getWorkspaceRuntime.mockClear();
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());
    await rerender({
      workspaceId: "ws-1",
      workspaceHostKey: "member",
    });

    await waitFor(() => expect(latestWorkspaceEventListeners(eventSources)["reconnect.stale"]).toBeTypeOf("function"));
    latestWorkspaceEventListeners(eventSources)["reconnect.stale"]?.();
    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledWith("ws-1", "member"));
    expect(screen.queryByRole("tab", { name: /Reviewer/ })).toBeNull();

    remoteWorkspace.resolve(workspaceResponse);

    await waitFor(() => expect(screen.getByRole("tab", { name: /Reviewer/ })).toBeTruthy());
  });

  it("recovers pending enrichment that completed before the event stream opened", async () => {
    const eventSources = installEventSourceRecorder();
    const pendingWorkspace = {
      ...workspaceResponse,
      enrichment_status: "pending",
    };
    const fetchMock = vi.fn().mockImplementation((input: Request | URL | string) => {
      const url = input instanceof Request ? input.url : String(input);
      const { pathname } = new URL(url, "http://localhost");
      if (pathname.endsWith("/workspaces/ws-1")) {
        return Promise.resolve(Response.json(pendingWorkspace));
      }
      if (pathname.endsWith("/api/v1/workspaces")) {
        return Promise.resolve(Response.json({ workspaces: [pendingWorkspace] }));
      }
      return Promise.resolve(Response.json({}));
    });
    vi.stubGlobal("fetch", fetchMock);
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await waitFor(() => {
      expect(
        fetchMock.mock.calls.some(([input]) => fetchPath(input as Request | URL | string).endsWith("/workspaces/ws-1")),
      ).toBe(true);
    });
    const beforeOpen = fetchMock.mock.calls.filter(([input]) =>
      fetchPath(input as Request | URL | string).endsWith("/workspaces/ws-1"),
    ).length;

    await waitFor(() => expect(latestWorkspaceEventListeners(eventSources).open).toBeTypeOf("function"));
    latestWorkspaceEventListeners(eventSources).open?.();

    await waitFor(() => {
      const afterOpen = fetchMock.mock.calls.filter(([input]) =>
        fetchPath(input as Request | URL | string).endsWith("/workspaces/ws-1"),
      ).length;
      expect(afterOpen).toBe(beforeOpen + 1);
    });
  });

  it("watches local diffs only while the Diff pane is open", async () => {
    const releaseSelection = vi.fn();
    mocks.selectWorkspace.mockReturnValue(releaseSelection);
    const { rerender } = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    const diffButton = await screen.findByRole("button", { name: "Diff" });
    expect(mocks.selectWorkspace).not.toHaveBeenCalled();
    await fireEvent.click(diffButton);
    await waitFor(() => expect(mocks.selectWorkspace).toHaveBeenCalledWith("ws-1"));
    await fireEvent.click(diffButton);
    await waitFor(() => expect(releaseSelection).toHaveBeenCalledOnce());

    await rerender({ workspaceId: "ws-1", workspaceHostKey: "member" });
    expect(mocks.selectWorkspace).toHaveBeenCalledTimes(1);
  });

  it("starts the local diff lease for a saved Diff tab before workspace metadata arrives", async () => {
    localStorage.setItem("kenn-forge-workspace-sidebar-open", "true");
    localStorage.setItem("kenn-forge-workspace-sidebar-tab:ws-1", "diff");
    const metadata = deferred<Response>();
    const originalFetch = globalThis.fetch;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: Request | URL | string, init?: RequestInit) =>
        fetchPath(input) === "/api/v1/workspaces/ws-1" ? metadata.promise : originalFetch(input, init),
      ),
    );
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await screen.findByText("Setting up workspace...");
    await waitFor(() => expect(mocks.selectWorkspace).toHaveBeenCalledWith("ws-1"));

    metadata.resolve(Response.json(workspaceResponse));
    await screen.findByRole("button", { name: "Workspace info" });
    expect(mocks.selectWorkspace).toHaveBeenCalledTimes(1);
  });

  it("keeps an active diff load when selected prewarming becomes ready", async () => {
    window.__BASE_PATH__ = window.location.origin;
    localStorage.setItem("kenn-forge-workspace-sidebar-open", "true");
    localStorage.setItem("kenn-forge-workspace-sidebar-tab:ws-1", "diff");
    const eventSources = installEventSourceRecorder();
    const loadWorkspaceDiff = vi.spyOn(mocks.diffStore, "loadWorkspaceDiff").mockResolvedValue();
    const cancelWorkspaceDiff = vi.spyOn(mocks.diffStore, "cancelWorkspaceDiff");

    render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1" },
      context: new Map([[STORES_KEY, { diff: mocks.diffStore }]]),
    });

    await waitFor(() => expect(loadWorkspaceDiff).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(latestWorkspaceEventListeners(eventSources).workspace_diff_ready).toBeTypeOf("function"),
    );
    const listeners = latestWorkspaceEventListeners(eventSources);
    listeners.workspace_diff_ready?.(
      new MessageEvent("workspace_diff_ready", {
        data: JSON.stringify({ workspace_id: "ws-1", version: "generation:ready" }),
      }),
    );
    const fetchMock = vi.mocked(globalThis.fetch);
    fetchMock.mockClear();
    listeners.workspace_status?.(
      new MessageEvent("workspace_status", {
        data: JSON.stringify({ id: "ws-1" }),
      }),
    );
    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([input]) => fetchPath(input).endsWith("/workspaces/ws-1"))).toBe(true),
    );
    expect(loadWorkspaceDiff).toHaveBeenCalledTimes(1);
    expect(cancelWorkspaceDiff).not.toHaveBeenCalled();

    listeners.workspace_diff_changed?.(
      new MessageEvent("workspace_diff_changed", {
        data: JSON.stringify({ workspace_id: "ws-1", version: "generation:changed" }),
      }),
    );

    await waitFor(() => expect(loadWorkspaceDiff.mock.calls.length).toBeGreaterThan(1));
    expect(loadWorkspaceDiff).toHaveBeenCalledTimes(2);
    expect(cancelWorkspaceDiff).toHaveBeenCalledTimes(1);
    expect(loadWorkspaceDiff).toHaveBeenLastCalledWith(
      "ws-1",
      "head",
      false,
      expect.objectContaining({ preserveVisible: true }),
    );
  });

  it("reloads the diff when a new copy is ready after the tab was hidden", async () => {
    window.__BASE_PATH__ = window.location.origin;
    localStorage.setItem("kenn-forge-workspace-sidebar-open", "true");
    localStorage.setItem("kenn-forge-workspace-sidebar-tab:ws-1", "diff");
    const eventSources = installEventSourceRecorder();
    const loadWorkspaceDiff = vi.spyOn(mocks.diffStore, "loadWorkspaceDiff").mockResolvedValue();
    render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1" },
      context: new Map([[STORES_KEY, { diff: mocks.diffStore }]]),
    });
    await waitFor(() => expect(loadWorkspaceDiff).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(latestWorkspaceEventListeners(eventSources).workspace_diff_ready).toBeTypeOf("function"),
    );

    const visibility = vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
    document.dispatchEvent(new Event("visibilitychange"));
    visibility.mockReturnValue("visible");
    document.dispatchEvent(new Event("visibilitychange"));
    latestWorkspaceEventListeners(eventSources).workspace_diff_ready?.(
      new MessageEvent("workspace_diff_ready", {
        data: JSON.stringify({ workspace_id: "ws-1", version: "generation:2" }),
      }),
    );
    await waitFor(() => expect(loadWorkspaceDiff).toHaveBeenCalledTimes(2));
  });

  it("prewarms a selected fleet diff and reloads it when the remote watch advances", async () => {
    window.__BASE_PATH__ = window.location.origin;
    localStorage.setItem("kenn-forge-workspace-sidebar-open", "true");
    localStorage.setItem("kenn-forge-workspace-sidebar-tab:fleet:member:ws-1", "diff");
    const changed = deferred<Response>();
    let watchCalls = 0;
    const fetchMock = vi.fn().mockImplementation((input: Request | URL | string) => {
      const raw = input instanceof Request ? input.url : String(input);
      const url = new URL(raw, "http://localhost");
      if (url.pathname.endsWith("/fleet/hosts/member/workspaces/ws-1/diff/watch")) {
        watchCalls += 1;
        if (watchCalls === 1) {
          return Promise.resolve(Response.json({ changed: true, version: "fleet:1" }));
        }
        if (watchCalls === 2) return changed.promise;
        return new Promise<Response>(() => {});
      }
      if (url.pathname.endsWith("/fleet/hosts/member/workspaces/ws-1")) {
        return Promise.resolve(Response.json({ ...workspaceResponse, fleet_host_key: "member" }));
      }
      if (url.pathname.endsWith("/api/v1/workspaces")) {
        return Promise.resolve(Response.json({ workspaces: [] }));
      }
      return Promise.resolve(Response.json({}));
    });
    vi.stubGlobal("fetch", fetchMock);
    const loadWorkspaceDiff = vi.spyOn(mocks.diffStore, "loadWorkspaceDiff").mockResolvedValue();

    render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", workspaceHostKey: "member" },
      context: new Map([[STORES_KEY, { diff: mocks.diffStore }]]),
    });

    await waitFor(() => expect(watchCalls).toBe(2));
    await waitFor(() => expect(loadWorkspaceDiff).toHaveBeenCalled());
    const beforeChange = loadWorkspaceDiff.mock.calls.length;

    changed.resolve(Response.json({ changed: true, version: "fleet:2" }));

    await waitFor(() => expect(loadWorkspaceDiff.mock.calls.length).toBeGreaterThan(beforeChange));
    expect(loadWorkspaceDiff).toHaveBeenLastCalledWith(
      "ws-1",
      "head",
      false,
      expect.objectContaining({ workspaceHostKey: "member", preserveVisible: true }),
    );
  });

  it("retries a fleet diff watch while the workspace transitions from creating to ready", async () => {
    window.__BASE_PATH__ = window.location.origin;
    localStorage.setItem("kenn-forge-workspace-sidebar-open", "true");
    localStorage.setItem("kenn-forge-workspace-sidebar-tab:fleet:member:ws-1", "diff");
    vi.spyOn(Math, "random").mockReturnValue(0);
    let watchCalls = 0;
    const fetchMock = vi.fn().mockImplementation((input: Request | URL | string) => {
      const raw = input instanceof Request ? input.url : String(input);
      const url = new URL(raw, "http://localhost");
      if (url.pathname.endsWith("/fleet/hosts/member/workspaces/ws-1/diff/watch")) {
        watchCalls += 1;
        if (watchCalls === 1) {
          return Promise.resolve(Response.json({ detail: "workspace is not ready" }, { status: 409 }));
        }
        if (watchCalls === 2) {
          return Promise.resolve(Response.json({ changed: true, version: "fleet:ready" }));
        }
        return new Promise<Response>(() => {});
      }
      if (url.pathname.endsWith("/fleet/hosts/member/workspaces/ws-1")) {
        return Promise.resolve(Response.json({ ...workspaceResponse, fleet_host_key: "member" }));
      }
      if (url.pathname.endsWith("/api/v1/workspaces")) {
        return Promise.resolve(Response.json({ workspaces: [] }));
      }
      return Promise.resolve(Response.json({}));
    });
    vi.stubGlobal("fetch", fetchMock);
    const loadWorkspaceDiff = vi.spyOn(mocks.diffStore, "loadWorkspaceDiff").mockResolvedValue();

    render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", workspaceHostKey: "member" },
      context: new Map([[STORES_KEY, { diff: mocks.diffStore }]]),
    });

    await waitFor(() => expect(watchCalls).toBe(3), { timeout: 2_000 });
    expect(
      fetchMock.mock.calls.some(([input]) => {
        const raw = input instanceof Request ? input.url : String(input);
        return new URL(raw, "http://localhost").searchParams.get("version") === "fleet:ready";
      }),
    ).toBe(true);
    await waitFor(() => {
      expect(loadWorkspaceDiff).toHaveBeenLastCalledWith(
        "ws-1",
        "head",
        false,
        expect.objectContaining({ workspaceHostKey: "member", preserveVisible: true }),
      );
    });
  });

  it.each(["details", "workflow"] as const)(
    "releases %s focus while waiting for matching workspace state",
    async (focusedRegion) => {
      window.__BASE_PATH__ = window.location.origin;
      localStorage.setItem("kenn-forge-workspace-sidebar-open", "true");
      localStorage.setItem("kenn-forge-workspace-sidebar-tab:ws-1", "diff");
      const workspaceB = { ...workspaceResponse, id: "ws-2", git_head_ref: "feature/two" };
      const workspaceBGate = deferred<typeof workspaceB>();
      const runtimeBGate = deferred<ReturnType<typeof runtimeWithStaleSession>>();
      const eventListeners: Array<Record<string, (event: MessageEvent) => void>> = [];
      const loadWorkspaceDiff = vi.spyOn(mocks.diffStore, "loadWorkspaceDiff").mockResolvedValue();

      vi.stubGlobal(
        "fetch",
        vi.fn().mockImplementation((input: Request | URL | string) => {
          const path = fetchPath(input);
          if (path.endsWith("/workspaces/ws-1")) return Promise.resolve(Response.json(workspaceResponse));
          if (path.endsWith("/workspaces/ws-2")) {
            return workspaceBGate.promise.then((workspace) => Response.json(workspace));
          }
          if (path.endsWith("/api/v1/workspaces")) {
            return Promise.resolve(Response.json({ workspaces: [workspaceResponse, workspaceB] }));
          }
          return Promise.resolve(Response.json({}));
        }),
      );
      vi.stubGlobal(
        "EventSource",
        class {
          private listeners: Record<string, (event: MessageEvent) => void> = {};
          constructor() {
            eventListeners.push(this.listeners);
          }
          addEventListener(type: string, callback: (event: MessageEvent) => void): void {
            this.listeners[type] = callback;
          }
          close(): void {}
        },
      );
      mocks.getWorkspaceRuntime
        .mockResolvedValueOnce(runtimeWithStaleSession())
        .mockReturnValueOnce(runtimeBGate.promise);

      const { rerender } = render(WorkspaceTerminalView, {
        props: { workspaceId: "ws-1" },
        context: new Map([[STORES_KEY, { diff: mocks.diffStore }]]),
      });
      await waitFor(() => expect(loadWorkspaceDiff).toHaveBeenCalledWith("ws-1", "head", false, expect.anything()));

      const inputOwner =
        focusedRegion === "details"
          ? await screen.findByRole("region", { name: "Workspace details pane" })
          : await waitFor(() => {
              const pane = document.querySelector<HTMLElement>('[data-pane-key="session:ws-1:helper"]');
              expect(pane).not.toBeNull();
              return pane!;
            });
      const focusTarget = document.createElement("button");
      inputOwner.append(focusTarget);
      focusTarget.focus();
      expect(document.activeElement).toBe(focusTarget);
      if (focusedRegion === "details") {
        await waitFor(() => expect(inputOwner.classList.contains("input-active")).toBe(true));
      } else {
        await waitFor(() =>
          expect(document.querySelectorAll(".workspace-stage .tabbed-panel-leaf.input-active")).toHaveLength(1),
        );
      }

      await rerender({ workspaceId: "ws-2" });

      // Liveness gating unmounts the stale ws-1 view entirely while ws-2
      // loads: the old toolbar and sidebar are gone, not lingering behind
      // action guards.
      expect(await screen.findByText("Setting up workspace...")).toBeTruthy();
      expect(screen.queryByRole("region", { name: "Workspace Diff" })).toBeNull();
      expect(loadWorkspaceDiff).toHaveBeenCalledTimes(1);
      await waitFor(() => expect(document.activeElement).toBe(document.querySelector(".terminal-view")));
      expect(document.querySelector(".right-sidebar.input-active")).toBeNull();
      expect(document.querySelector(".workspace-stage .tabbed-panel-leaf.input-active")).toBeNull();

      eventListeners
        .findLast((listeners) => listeners.workspace_diff_ready !== undefined)
        ?.workspace_diff_ready?.(
          new MessageEvent("workspace_diff_ready", {
            data: JSON.stringify({ workspace_id: "ws-2", version: "generation:2" }),
          }),
        );
      workspaceBGate.resolve(workspaceB);
      // ws-2's payload landed but its runtime is still pending: the ready
      // view mounts with the details-loading sub-state and the diff still
      // waits for the matching runtime.
      expect(await screen.findByText("Loading workspace details...")).toBeTruthy();
      expect(screen.queryByRole("region", { name: "Workspace Diff" })).toBeNull();
      expect(loadWorkspaceDiff).toHaveBeenCalledTimes(1);

      runtimeBGate.resolve(runtimeWithStaleSession());
      await waitFor(() => expect(loadWorkspaceDiff).toHaveBeenCalledWith("ws-2", "head", false, expect.anything()));
      expect(screen.queryByText("Loading workspace details...")).toBeNull();
    },
  );

  it.each([
    [true, false],
    [true, true],
    [false, false],
  ])("counts runtime failures for embedded=%s, launch=%s", async (embedded, launch) => {
    if (embedded) {
      claimForPrs();
      noteWorkspacePaneRendered("prs");
    }
    if (launch) queueWorkspaceLaunch("ws-1", "codex", undefined);
    mocks.getWorkspaceRuntime.mockRejectedValue(new Error("runtime unavailable"));
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: embedded ? "prs" : undefined } });
    await screen.findByText("runtime unavailable");
    const errors = () =>
      coreActions.mock.calls.filter(([event]) => (event as { event: string }).event === "error_shown");
    if (!embedded || launch)
      await waitFor(() =>
        expect(errors()).toEqual([
          [{ event: "error_shown", properties: { surface: "web", kind: "workspace_opened" } }, {}],
        ]),
      );
    else expect(errors()).toEqual([]);
    expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
  });

  it("renders matching workspace details when runtime loading fails", async () => {
    window.__BASE_PATH__ = window.location.origin;
    localStorage.setItem("kenn-forge-workspace-sidebar-open", "true");
    localStorage.setItem("kenn-forge-workspace-sidebar-tab:ws-1", "diff");
    const loadWorkspaceDiff = vi.spyOn(mocks.diffStore, "loadWorkspaceDiff").mockResolvedValue();

    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: Request | URL | string) => {
        const path = fetchPath(input);
        if (path.endsWith("/workspaces/ws-1")) return Promise.resolve(Response.json(workspaceResponse));
        if (path.endsWith("/api/v1/workspaces")) {
          return Promise.resolve(Response.json({ workspaces: [workspaceResponse] }));
        }
        return Promise.resolve(Response.json({}));
      }),
    );
    vi.stubGlobal(
      "EventSource",
      class {
        addEventListener(): void {}
        close(): void {}
      },
    );
    mocks.getWorkspaceRuntime.mockRejectedValue(new Error("runtime unavailable"));

    render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1" },
      context: new Map([[STORES_KEY, { diff: mocks.diffStore }]]),
    });

    expect(await screen.findByText("runtime unavailable")).toBeTruthy();
    await waitFor(() => expect(loadWorkspaceDiff).toHaveBeenCalledWith("ws-1", "head", false, expect.anything()));
    expect(screen.queryByText("Loading workspace details...")).toBeNull();
  });

  it("treats id-less workspace status events as global invalidation", async () => {
    const eventSources = installEventSourceRecorder();
    const fetchMock = vi.fn().mockImplementation((input: Request | URL | string) => {
      const url = input instanceof Request ? input.url : String(input);
      const { pathname } = new URL(url, "http://localhost");
      if (pathname.endsWith("/workspaces/ws-1")) {
        return Promise.resolve(Response.json(workspaceResponse));
      }
      if (pathname.endsWith("/api/v1/workspaces")) {
        return Promise.resolve(Response.json({ workspaces: [workspaceResponse] }));
      }
      return Promise.resolve(Response.json({}));
    });
    vi.stubGlobal("fetch", fetchMock);
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    fetchMock.mockClear();

    await waitFor(() => expect(latestWorkspaceEventListeners(eventSources).workspace_status).toBeTypeOf("function"));
    latestWorkspaceEventListeners(eventSources).workspace_status?.(
      new MessageEvent("workspace_status", { data: "{}" }),
    );

    await waitFor(() => {
      expect(
        fetchMock.mock.calls.some(([input]) => fetchPath(input as Request | URL | string).endsWith("/workspaces/ws-1")),
      ).toBe(true);
    });
  });

  it("does not overlap runtime polling while a slow fetch is in flight", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:fleet:member:ws-1", "home");
    const intervalCallbacks: Array<{ callback: () => void; delay: number | undefined }> = [];
    const setIntervalSpy = capturePollingIntervals(intervalCallbacks);
    let resolveFirst: (value: ReturnType<typeof runtimeWithStaleSession>) => void = () => undefined;
    const firstFetch = new Promise<ReturnType<typeof runtimeWithStaleSession>>((resolve) => {
      resolveFirst = resolve;
    });
    mocks.getWorkspaceRuntime
      .mockReturnValueOnce(firstFetch)
      .mockResolvedValueOnce(runtimeWithSession("2026-04-29T00:03:00Z"));

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        workspaceHostKey: "member",
      },
    });

    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledWith("ws-1", "member"));
    await waitFor(() => expect(intervalCallbacks.some((interval) => interval.delay === 3000)).toBe(true));
    const runtimePoll = intervalCallbacks.find((interval) => interval.delay === 3000);
    expect(runtimePoll).toBeTruthy();

    runtimePoll!.callback();
    await Promise.resolve();
    expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(1);

    resolveFirst({ launch_targets: [], sessions: [] });
    await waitFor(() => expect(screen.getByRole("button", { name: "Workspace info" })).toBeTruthy());

    runtimePoll!.callback();
    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(2));
    setIntervalSpy.mockRestore();
  });

  it("forces post-launch runtime refresh past an older in-flight poll", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    const intervalCallbacks: Array<{ callback: () => void; delay: number | undefined }> = [];
    const setIntervalSpy = capturePollingIntervals(intervalCallbacks);
    const stalePoll = deferred<ReturnType<typeof runtimeWithTerminalSession>>();
    mocks.getWorkspaceRuntime
      .mockResolvedValueOnce(runtimeWithTerminalSession())
      .mockReturnValueOnce(stalePoll.promise)
      .mockResolvedValueOnce(runtimeWithTerminalSession())
      .mockResolvedValueOnce(runtimeWithTerminalSession(relaunchedShellSession));
    mocks.launchWorkspaceSession.mockResolvedValue(relaunchedShellSession);

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("button", { name: "Workspace info" });
    const terminalButton = screen.getByRole("button", {
      name: "Open terminal panel",
    });
    await fireEvent.click(terminalButton);
    await waitFor(() => expect(sockets.some((socket) => socket.url.includes("ws-1_shell_a"))).toBe(true));
    const runtimePoll = intervalCallbacks.find((interval) => interval.delay === 3000);
    expect(runtimePoll).toBeTruthy();

    runtimePoll!.callback();
    await Promise.resolve();
    expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(2);

    await fireEvent.click(screen.getAllByRole("button", { name: "New terminal" })[0]!);

    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(4));
    await waitFor(() => expect(sockets.some((socket) => socket.url.includes("ws-1_shell_b"))).toBe(true));

    stalePoll.resolve(runtimeWithTerminalSession());
    await new Promise((resolve) => setTimeout(resolve, 0));

    expect(sockets.filter((socket) => socket.url.includes("ws-1_shell_a"))).toHaveLength(1);
    expect(sockets.filter((socket) => socket.url.includes("ws-1_shell_b"))).toHaveLength(1);
    setIntervalSpy.mockRestore();
  });

  it("waits for an in-flight terminal launch to place its shell before applying a runtime poll", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    const intervalCallbacks: Array<{ callback: () => void; delay: number | undefined }> = [];
    const setIntervalSpy = capturePollingIntervals(intervalCallbacks);
    const midLaunchPoll = deferred<ReturnType<typeof runtimeWithTwoTerminalSessions>>();
    const pendingLaunch = deferred<typeof relaunchedShellSession>();
    const secondShell = { ...relaunchedShellSession, label: "Shell 2" };
    mocks.getWorkspaceRuntime
      .mockResolvedValueOnce(runtimeWithTerminalSession())
      .mockReturnValueOnce(midLaunchPoll.promise)
      .mockResolvedValueOnce(runtimeWithTerminalSession())
      .mockResolvedValue(runtimeWithTwoTerminalSessions());
    mocks.launchWorkspaceSession.mockReturnValue(pendingLaunch.promise);

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("button", { name: "Workspace info" });
    await fireEvent.click(screen.getByRole("button", { name: "Open terminal panel" }));
    await waitFor(() => expect(sockets.some((socket) => socket.url.includes("ws-1_shell_a"))).toBe(true));

    const runtimePoll = intervalCallbacks.find((interval) => interval.delay === 3000);
    expect(runtimePoll).toBeTruthy();

    // Start a poll before clicking New terminal so it is already in flight when
    // the launch starts, and resolves with the newly recorded second shell
    // before the launch response settles.
    runtimePoll!.callback();
    await Promise.resolve();
    expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(2);

    await fireEvent.click(screen.getAllByRole("button", { name: "New terminal" })[0]!);
    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1));

    midLaunchPoll.resolve(runtimeWithTwoTerminalSessions());
    // Also fire the periodic poll again while the launch is still in flight.
    runtimePoll!.callback();
    await new Promise((resolve) => setTimeout(resolve, 0));

    // Neither poll may expose the first shell's leaf header before the launch
    // settles and switches the dock leaf to Shell 2.
    expect(screen.queryByRole("button", { name: /^Move (?!terminal panel).+ to workflow$/ })).toBeNull();
    expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(3);

    pendingLaunch.resolve(secondShell);
    await screen.findByRole("button", { name: "Move Shell 2 to workflow" });
    await waitFor(() =>
      expect(document.querySelector(".terminal-leaf [data-session-host]")?.getAttribute("data-session-host")).toContain(
        "ws-1_shell_b",
      ),
    );
    setIntervalSpy.mockRestore();
  });

  it("does not duplicate a split shell across terminal groups when a runtime poll races the launch", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    const intervalCallbacks: Array<{ callback: () => void; delay: number | undefined }> = [];
    const setIntervalSpy = capturePollingIntervals(intervalCallbacks);
    const midLaunchPoll = deferred<ReturnType<typeof runtimeWithTwoTerminalSessions>>();
    const pendingLaunch = deferred<typeof relaunchedShellSession>();
    const secondShell = { ...relaunchedShellSession, label: "Shell 2" };
    mocks.getWorkspaceRuntime
      .mockResolvedValueOnce(runtimeWithTerminalSession())
      .mockReturnValueOnce(midLaunchPoll.promise)
      .mockResolvedValueOnce(runtimeWithTerminalSession())
      .mockResolvedValue(runtimeWithTwoTerminalSessions());
    mocks.launchWorkspaceSession.mockReturnValue(pendingLaunch.promise);

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("button", { name: "Workspace info" });
    await fireEvent.click(screen.getByRole("button", { name: "Open terminal panel" }));
    await waitFor(() => expect(sockets.some((socket) => socket.url.includes("ws-1_shell_a"))).toBe(true));

    const runtimePoll = intervalCallbacks.find((interval) => interval.delay === 3000);
    expect(runtimePoll).toBeTruthy();
    runtimePoll!.callback();
    await Promise.resolve();

    await fireEvent.click(screen.getByRole("button", { name: "Split terminal right" }));
    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1));

    midLaunchPoll.resolve(runtimeWithTwoTerminalSessions());
    await new Promise((resolve) => setTimeout(resolve, 0));

    pendingLaunch.resolve(secondShell);
    await waitFor(() => expect(document.querySelectorAll(".terminal-leaf")).toHaveLength(2));

    const stored = JSON.parse(localStorage.getItem("kenn-forge-workspace-terminal-layout:ws-1") ?? "{}") as {
      terminalGroups?: Array<{ id: string }>;
    };
    expect(stored.terminalGroups).toHaveLength(1);
    setIntervalSpy.mockRestore();
  });

  it("collapses a dock persisted open when no terminal session is left in it", async () => {
    // The last docked session exiting leaves open=true behind; an open dock with
    // nothing in it is a saved-height hole in the stage.
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      JSON.stringify({
        version: 1,
        open: true,
        dock: "bottom",
        height: 300,
        activeSessionKey: null,
        tree: null,
        sessionRegions: {},
        workflowMode: "tabs",
        workflowTree: null,
        customSessionLabels: {},
      }),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());

    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    // The toggle's label flips with `open`, so waiting for "Open terminal
    // panel" is waiting for the reconcile to have closed the dock.
    await screen.findByRole("button", { name: "Open terminal panel" });
    expect(document.querySelector(".terminal-panel.open")).toBeNull();
  });

  it("releases the previous workspace's pooled terminals for bounded retention", async () => {
    const { rerender } = render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1" },
    });

    await screen.findByRole("tab", { name: /Helper/ });
    await waitFor(() => expect(mountedSessions()).toHaveLength(1));
    await waitFor(() => expect(sockets).toHaveLength(1));
    sockets[0]!.onopen();
    const firstPrefix = sessionHostPrefix("ws-1", undefined);
    expect(mountedSessions()[0]?.hostKey.startsWith(firstPrefix)).toBe(true);
    const firstHostKey = mountedSessions()[0]!.hostKey;
    const firstWrapper = document.querySelector(`[data-session-host="${firstHostKey}"]`);
    const firstSocket = sockets[0];

    await rerender({ workspaceId: "ws-2" });

    await waitFor(() => {
      const retained = mountedSessions().find((session) => session.hostKey.startsWith(firstPrefix));
      expect(retained).toBeDefined();
      expect(isSessionClaimed(retained!.hostKey)).toBe(false);
      expect(document.querySelector(`[data-session-host="${firstHostKey}"]`)).toBe(firstWrapper);
      expect(sockets.filter((socket) => socket.url.includes("/workspaces/ws-1/"))).toEqual([firstSocket]);
    });

    await rerender({ workspaceId: "ws-1" });

    await waitFor(() => {
      expect(isSessionClaimed(firstHostKey)).toBe(true);
      expect(sockets.filter((socket) => socket.url.includes("/workspaces/ws-1/"))).toEqual([firstSocket]);
      expect(document.querySelector(`[data-session-host="${firstHostKey}"]`)).toBe(firstWrapper);
    });
  });

  it("shows a retained workspace before its repeat-visit HTTP reads finish", async () => {
    serveAnyWorkspace();
    mocks.getWorkspaceRuntime.mockImplementation(async (id: string) =>
      id === "ws-1" ? runtimeWithStaleSession() : runtimeWithLaunchTargetsOnly(),
    );
    const { rerender } = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await screen.findByRole("tab", { name: /Helper/ });
    await waitFor(() => expect(sockets).toHaveLength(1));
    sockets[0]!.onopen();
    const firstSocket = sockets[0];
    const firstHostKey = mountedSessions()[0]!.hostKey;
    const firstWrapper = document.querySelector(`[data-session-host="${firstHostKey}"]`);

    for (let index = 2; index <= 12; index += 1) {
      await rerender({ workspaceId: `ws-${index}` });
      await screen.findByRole("button", { name: "Workspace info" });
      await waitFor(() => expect(isSessionClaimed(firstHostKey)).toBe(false));
    }

    const metadata = deferred<Response>();
    const refreshedRuntime = deferred<ReturnType<typeof runtimeWithStaleSession>>();
    const originalFetch = globalThis.fetch;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: Request | URL | string, init?: RequestInit) => {
        const url = input instanceof Request ? input.url : String(input);
        return new URL(url, "http://localhost").pathname === "/api/v1/workspaces/ws-1"
          ? metadata.promise
          : originalFetch(input, init);
      }),
    );
    mocks.getWorkspaceRuntime.mockReturnValueOnce(refreshedRuntime.promise);
    await rerender({ workspaceId: "ws-1" });

    // Neither response is available: visibility must come from the previous
    // visit, including the same terminal subtree and connected socket.
    await screen.findByRole("tab", { name: /Helper/ });
    expect(isSessionClaimed(firstHostKey)).toBe(true);
    expect(document.querySelector(`[data-session-host="${firstHostKey}"]`)).toBe(firstWrapper);
    expect(sockets).toEqual([firstSocket]);
    expect(screen.queryByText("Setting up workspace...")).toBeNull();

    refreshedRuntime.resolve({
      ...runtimeWithStaleSession(),
      sessions: [{ ...runningSession, label: "Updated helper" }],
    });
    metadata.resolve(Response.json(workspaceResponse));
    await screen.findByRole("tab", { name: /Updated helper/ });
    expect(sockets).toEqual([firstSocket]);
  });

  it("waits for fresh runtime authority before reattaching a disconnected cached session", async () => {
    serveAnyWorkspace();
    mocks.getWorkspaceRuntime.mockImplementation(async (id: string) =>
      id === "ws-1" ? runtimeWithStaleSession() : runtimeWithLaunchTargetsOnly(),
    );
    const { rerender } = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await screen.findByRole("tab", { name: /Helper/ });
    await waitFor(() => expect(runtimeSockets()).toHaveLength(1));
    runtimeSockets()[0]!.onopen();
    await rerender({ workspaceId: "ws-2" });
    await screen.findByRole("button", { name: "Workspace info" });
    runtimeSockets()[0]!.onclose(new CloseEvent("close"));
    await waitFor(() =>
      expect(mountedSessions().filter((session) => session.websocketPath.includes("/runtime/sessions/"))).toHaveLength(
        0,
      ),
    );

    const refreshedRuntime = deferred<ReturnType<typeof runtimeWithStaleSession>>();
    mocks.getWorkspaceRuntime.mockReturnValue(refreshedRuntime.promise);
    await rerender({ workspaceId: "ws-1" });
    await screen.findByRole("tab", { name: /Helper/ });
    expect(mountedSessions().filter((session) => session.websocketPath.includes("/runtime/sessions/"))).toHaveLength(0);
    expect(runtimeSockets()).toHaveLength(1);

    refreshedRuntime.resolve(runtimeWithSession("2026-04-29T00:05:00Z"));
    await waitFor(() => expect(runtimeSockets()).toHaveLength(2));
    expect(screen.getByRole("tab", { name: /Helper/ }).getAttribute("aria-selected")).toBe("true");
    expect(
      mountedSessions().filter((session) => session.websocketPath.includes("/runtime/sessions/"))[0]?.hostKey,
    ).toContain("00%3A05%3A00Z");
  });

  it("forgets a restored workspace when the refresh reports it deleted", async () => {
    serveAnyWorkspace();
    mocks.getWorkspaceRuntime.mockImplementation(async (id: string) =>
      id === "ws-1" ? runtimeWithStaleSession() : runtimeWithLaunchTargetsOnly(),
    );
    const { rerender } = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await screen.findByRole("tab", { name: /Helper/ });
    await rerender({ workspaceId: "ws-2" });
    await screen.findByRole("button", { name: "Workspace info" });
    const originalFetch = globalThis.fetch;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: Request | URL | string, init?: RequestInit) =>
        fetchPath(input) === "/api/v1/workspaces/ws-1"
          ? Promise.resolve(
              Response.json({ code: "notFound", status: 404, detail: "Workspace removed" }, { status: 404 }),
            )
          : originalFetch(input, init),
      ),
    );
    await rerender({ workspaceId: "ws-1" });
    await screen.findByText("Workspace removed");
    expect(
      coreActions.mock.calls.filter(([event]) => (event as { event: string }).event === "error_shown"),
    ).toHaveLength(0);
    expect(screen.queryByRole("tab", { name: /Helper/ })).toBeNull();

    await rerender({ workspaceId: "ws-2" });
    await screen.findByRole("button", { name: "Workspace info" });
    vi.mocked(globalThis.fetch).mockImplementation(() => deferred<Response>().promise);
    await rerender({ workspaceId: "ws-1" });
    await screen.findByText("Setting up workspace...");
    expect(screen.queryByRole("tab", { name: /Helper/ })).toBeNull();
  });

  it("releases its pooled terminals when the view itself goes away", async () => {
    const { rerender } = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    await screen.findByRole("tab", { name: /Helper/ });
    await waitFor(() => expect(mountedSessions()).toHaveLength(1));
    await waitFor(() => expect(sockets).toHaveLength(1));
    sockets[0]!.onopen();
    const hostKey = mountedSessions()[0]!.hostKey;

    await rerender({ workspaceId: "ws-1", showView: false });

    await waitFor(() => {
      expect(mountedSessions()).toHaveLength(1);
      expect(isSessionClaimed(hostKey)).toBe(false);
    });
  });

  it("shows a relaunched agent with the same key and a new generation", async () => {
    const relaunchedAt = "2026-04-29T00:01:00Z";
    const initialRuntime = deferred<ReturnType<typeof runtimeWithStaleSession>>();
    mocks.getWorkspaceRuntime
      .mockReturnValueOnce(initialRuntime.promise)
      .mockResolvedValueOnce(runtimeWithSession(relaunchedAt));

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("button", { name: "Refresh workspace details" });
    initialRuntime.resolve(runtimeWithStaleSession());
    await screen.findByRole("tab", { name: /Helper/ });
    await waitFor(() => expect(runtimeSockets()).toHaveLength(1));

    runtimeSockets()[0]!.onmessage?.(
      new MessageEvent("message", {
        data: JSON.stringify({ type: "exited", code: 0 }),
      }),
    );

    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.getByRole("tab", { name: /Helper/ })).toBeTruthy());
  });

  it("restores a selected workflow tab without keeping the tiled grid view", async () => {
    localStorage.setItem("kenn-forge-workspace-terminal-layout:ws-1", persistedTerminalLayout("grid"));

    const { container } = render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    const helperTab = await screen.findByRole("tab", {
      name: /Helper/,
    });

    expect(helperTab.getAttribute("aria-selected")).toBe("true");
    expect(container.querySelector(".workspace-stage.grid")).toBeNull();
  });

  it("keeps the agent selected when moving from a PR pane to Workspaces", async () => {
    localStorage.clear();
    const view = render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", paneSurface: "prs" },
    });
    await waitFor(() => expect(document.querySelector(".sole-embedded-session")).not.toBeNull());

    await view.rerender({ workspaceId: "ws-1", paneSurface: undefined });

    await waitFor(() => expect(screen.getByRole("tab", { name: /Helper/ }).getAttribute("aria-selected")).toBe("true"));
  });

  it("restores a shell moved to workflow in another browser", async () => {
    localStorage.clear();
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoTerminalSessions());
    let savedTab = "home";
    const fallback = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      const request = input instanceof Request ? input : new Request(input, init);
      if (new URL(request.url).pathname.endsWith("/view-state")) {
        if (request.method === "PUT") savedTab = (await request.json()).active_tab;
        return Response.json({ active_tab: savedTab });
      }
      return fallback(input, init);
    });
    const first = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await fireEvent.click(await screen.findByRole("button", { name: "Open terminal panel" }));
    await fireEvent.click(screen.getByRole("button", { name: "Shell 2" }));
    await fireEvent.click(await screen.findByRole("button", { name: "Move Shell 2 to workflow" }));
    await waitFor(() => expect(savedTab).toBe("session:ws-1_shell_b"));
    first.unmount();
    localStorage.clear();
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await waitFor(() =>
      expect(screen.getByRole("tab", { name: "Terminal" }).getAttribute("aria-selected")).toBe("true"),
    );
    await waitFor(() =>
      expect(
        document.querySelector(".terminal-panel .session-host-wrapper")?.getAttribute("data-session-host"),
      ).toContain("ws-1_shell_b"),
    );
  });

  it("retries selecting the same tab after its save failed", async () => {
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithDuplicateWorkflowSessions());
    const warning = vi.spyOn(console, "warn").mockImplementation(() => {});
    const savedTabs: string[] = [];
    const fallback = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      const request = input instanceof Request ? input : new Request(input, init);
      if (new URL(request.url).pathname.endsWith("/view-state")) {
        if (request.method === "PUT") {
          savedTabs.push((await request.json()).active_tab);
          if (savedTabs.length === 1) return Response.json({ detail: "temporarily unavailable" }, { status: 503 });
        }
        return Response.json({ active_tab: "home" });
      }
      return fallback(input, init);
    });
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    const tab = await screen.findByRole("tab", { name: /Helper 2/ });
    await fireEvent.click(tab);
    await waitFor(() => expect(warning).toHaveBeenCalled());
    await fireEvent.click(tab);
    await waitFor(() => expect(savedTabs).toEqual(["session:ws-1:helper-b", "session:ws-1:helper-b"]));
  });

  it.each([false, true])(
    "refreshes runtime for a newer saved agent without overriding user selection (%s)",
    async (selectExisting) => {
      localStorage.clear();
      const selection = deferred<Response>();
      const freshRuntime = deferred<ReturnType<typeof runtimeWithDuplicateWorkflowSessions>>();
      const fallback = vi.mocked(fetch).getMockImplementation()!;
      vi.mocked(fetch).mockImplementation((input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (new URL(request.url).pathname.endsWith("/view-state")) {
          if (request.method === "GET") return selection.promise;
          return Promise.resolve(Response.json({ active_tab: "home" }));
        }
        return fallback(input, init);
      });
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithStaleSession());
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
      await screen.findByRole("tab", { name: /Helper/ });

      mocks.getWorkspaceRuntime.mockReturnValue(freshRuntime.promise);
      const response = Response.json({ active_tab: "session:ws-1:helper-b" });
      selection.resolve(response);
      await waitFor(() => expect(response.bodyUsed).toBe(true));
      // Selection does not depend on the changing status suffix in the tab name.
      if (selectExisting) await fireEvent.click(screen.getByRole("tab", { name: /^Helper(?:,|$)/ }));
      freshRuntime.resolve(runtimeWithDuplicateWorkflowSessions());

      const agentTab = await screen.findByRole("tab", { name: /Helper 2/ });
      const selected = selectExisting ? screen.getByRole("tab", { name: /^Helper(?:,|$)/ }) : agentTab;
      await waitFor(() => expect(selected.getAttribute("aria-selected")).toBe("true"));
    },
  );

  it("restores the server-selected agent in a browser without local state", async () => {
    localStorage.clear();
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithDuplicateWorkflowSessions());
    const fallback = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation((input, init) => {
      const request = input instanceof Request ? input : new Request(input, init);
      if (new URL(request.url).pathname === "/api/v1/workspaces/ws-1/view-state") {
        return Promise.resolve(Response.json({ active_tab: `session:${duplicateAgentSession.key}` }));
      }
      return fallback(input, init);
    });

    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    await waitFor(() =>
      expect(screen.getByRole("tab", { name: /Helper 2/ }).getAttribute("aria-selected")).toBe("true"),
    );
  });

  it("remembers the promoted agent used in a PR when opening Workspaces", async () => {
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithDuplicateWorkflowSessions());
    claimForPrs();
    const view = render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", paneSurface: "prs" },
    });
    await screen.findByRole("tab", { name: /Helper 2/ });
    const paneKey = sessionPaneKey("ws-1", undefined, duplicateAgentSession.key);
    const layout = getPaneLayoutStore("prs");
    noteWorkspacePaneRendered("prs");
    expect(promoteSessionBesideWorkspace(layout, paneKey)).toBe(true);
    expect(layout.isTabActive(paneKey)).toBe(true);
    layout.notePaneRender({
      activeInputTabKey: paneKey,
      editableTabs: ["conversation", "workspace", paneKey],
      onScreenTabs: ["conversation", "workspace", paneKey],
      flattened: false,
      soloChromeTabs: [],
    });
    flushSync();

    expect(localStorage.getItem("kenn-forge-workspace-active-tab:ws-1")).toBe("session:ws-1:helper-b");

    await view.rerender({ workspaceId: "ws-1", paneSurface: undefined });

    await waitFor(() =>
      expect(screen.getByRole("tab", { name: /Helper 2/ }).getAttribute("aria-selected")).toBe("true"),
    );
  });

  it.each(["top", "bottom"])("restores a promoted %s-docked session through the Terminal tab", async (dock) => {
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      JSON.stringify({ ...JSON.parse(persistedTerminalLayout("tabs")), dock }),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue({
      launch_targets: [],
      sessions: [runningSession, runningShellSession],
    });
    let savedTab = "";
    const fallback = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      const request = input instanceof Request ? input : new Request(input, init);
      if (new URL(request.url).pathname.endsWith("/view-state")) {
        if (request.method === "PUT") savedTab = (await request.json()).active_tab;
        return Response.json({ active_tab: savedTab });
      }
      return fallback(input, init);
    });
    claimForPrs();
    const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" } });
    await screen.findByRole("tab", { name: /Helper/ });
    const paneKey = sessionPaneKey("ws-1", undefined, runningShellSession.key);
    const layout = getPaneLayoutStore("prs");
    noteWorkspacePaneRendered("prs");
    expect(promoteSessionBesideWorkspace(layout, paneKey)).toBe(true);
    layout.notePaneRender({
      activeInputTabKey: paneKey,
      editableTabs: ["conversation", "workspace", paneKey],
      onScreenTabs: ["conversation", "workspace", paneKey],
      flattened: false,
      soloChromeTabs: [],
    });
    await waitFor(() => expect(savedTab).toBe("terminal"));
    const promotedLayout = JSON.parse(localStorage.getItem("kenn-forge-workspace-terminal-layout:ws-1")!);
    expect(promotedLayout.dock).toBe(dock);
    expect(promotedLayout.open).toBe(false);

    await view.rerender({ workspaceId: "ws-1", paneSurface: undefined });
    await waitFor(() =>
      expect(screen.getByRole("tab", { name: "Terminal" }).getAttribute("aria-selected")).toBe("true"),
    );
    expect(document.querySelector(".terminal-panel")).not.toBeNull();
    view.unmount();
    localStorage.clear();
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await waitFor(() =>
      expect(screen.getByRole("tab", { name: "Terminal" }).getAttribute("aria-selected")).toBe("true"),
    );
    expect(document.querySelector(".terminal-panel")).not.toBeNull();
  });

  it.each([undefined, "peer", "devbox:box"])(
    "saves tab choices for reloads and another browser on %s",
    async (hostKey) => {
      const path = `/api/v1${hostKey === undefined ? "" : hostKey === "peer" ? "/fleet/hosts/peer" : "/devboxes/box"}/workspaces/ws-1/view-state`;
      let savedTab = "";
      const fallback = vi.mocked(fetch).getMockImplementation()!;
      vi.mocked(fetch).mockImplementation(async (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (new URL(request.url).pathname === "/api/v1/devboxes/box/workspaces/ws-1/runtime") {
          return Response.json(runtimeWithDuplicateWorkflowSessions());
        }
        if (new URL(request.url).pathname === path) {
          if (request.method === "PUT") savedTab = (await request.json()).active_tab;
          return Response.json({ active_tab: savedTab });
        }
        return fallback(input, init);
      });
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithDuplicateWorkflowSessions());
      const props = { workspaceId: "ws-1", workspaceHostKey: hostKey };
      const first = render(WorkspaceTerminalView, { props });
      await fireEvent.click(await screen.findByRole("tab", { name: /Helper 2/ }));
      await waitFor(() => expect(savedTab).toBe("session:ws-1:helper-b"));
      first.unmount();

      // A reload must restore the same agent; a fresh browser has no local cache.
      for (const freshBrowser of [false, true]) {
        if (freshBrowser) localStorage.clear();
        const reopened = render(WorkspaceTerminalView, { props });
        await waitFor(() =>
          expect(screen.getByRole("tab", { name: /Helper 2/ }).getAttribute("aria-selected")).toBe("true"),
        );
        reopened.unmount();
      }
    },
  );

  it.each([false, true])(
    "remembers using an already-selected agent in a PR (multiple sessions: %s)",
    async (multiple) => {
      localStorage.clear();
      let savedTab = "";
      const fallback = vi.mocked(fetch).getMockImplementation()!;
      vi.mocked(fetch).mockImplementation(async (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (new URL(request.url).pathname.endsWith("/view-state")) {
          if (request.method === "PUT") savedTab = (await request.json()).active_tab;
          return Response.json({ active_tab: savedTab });
        }
        return fallback(input, init);
      });
      if (multiple) mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithDuplicateWorkflowSessions());
      claimForPrs();
      const first = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" } });
      if (multiple) {
        const tab = await screen.findByRole("tab", { name: "Helper" });
        await waitFor(() => expect(tab.getAttribute("aria-selected")).toBe("true"));
        await fireEvent.click(tab);
      } else {
        await waitFor(() => expect(document.querySelector(".sole-embedded-session")).not.toBeNull());
        await fireEvent.pointerDown(document.querySelector(".sole-embedded-session")!);
      }
      await waitFor(() => expect(savedTab).toBe("session:ws-1:helper"));
      first.unmount();
      localStorage.clear();
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
      await waitFor(() =>
        expect(screen.getByRole("tab", { name: "Helper" }).getAttribute("aria-selected")).toBe("true"),
      );
    },
  );

  it("does not save provisional focus over the server-selected agent during restore", async () => {
    const sessionHost = await import("../../stores/session-host.svelte.ts");
    const requestFocus = vi.spyOn(sessionHost, "requestSessionFocus");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithDuplicateWorkflowSessions());
    const selection = deferred<Response>();
    const savedTabs: string[] = [];
    const fallback = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      const request = input instanceof Request ? input : new Request(input, init);
      if (new URL(request.url).pathname.endsWith("/view-state")) {
        if (request.method === "GET") return selection.promise;
        savedTabs.push((await request.json()).active_tab);
        return Response.json({ active_tab: savedTabs.at(-1) });
      }
      return fallback(input, init);
    });
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" } });
    await screen.findByRole("tab", { name: /Helper 2/ });
    await waitFor(() => expect(mocks.mockTerminalInstances.length).toBeGreaterThan(0));
    // Navigation must wait for the saved preference before restoring keyboard focus.
    expect(requestFocus).not.toHaveBeenCalled();
    selection.resolve(Response.json({ active_tab: "session:ws-1:helper-b" }));
    await waitFor(() =>
      expect(screen.getByRole("tab", { name: /Helper 2/ }).getAttribute("aria-selected")).toBe("true"),
    );
    expect(savedTabs).toEqual([]);
  });

  it("keeps the agent visible across PR visits when the saved tab is unavailable", async () => {
    const sessionHost = await import("../../stores/session-host.svelte.ts");
    const requestFocus = vi.spyOn(sessionHost, "requestSessionFocus");
    // Saving is decided when the request is built, before it reaches the server.
    const viewState = await import("./workspace-view-state.ts");
    const saveTab = vi.spyOn(viewState, "saveWorkspaceViewState");
    const savedTabs: string[] = [];
    const fallback = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      const request = input instanceof Request ? input : new Request(input, init);
      if (new URL(request.url).pathname.endsWith("/view-state")) {
        if (request.method === "PUT") savedTabs.push((await request.json()).active_tab);
        return Response.json({ active_tab: "home" });
      }
      return fallback(input, init);
    });
    const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" } });

    await waitFor(() => expect(requestFocus).toHaveBeenCalled());
    await waitFor(() => expect(document.activeElement?.closest(".sole-embedded-session")).not.toBeNull());
    expect(saveTab).not.toHaveBeenCalled();

    await view.rerender({ workspaceId: "ws-1", paneSurface: undefined });
    await waitFor(() => expect(screen.getByRole("tab", { name: /Helper/ }).getAttribute("aria-selected")).toBe("true"));
    expect(saveTab).not.toHaveBeenCalled();

    await view.rerender({ workspaceId: "ws-1", paneSurface: "prs" });
    await waitFor(() => expect(document.activeElement?.closest(".sole-embedded-session")).not.toBeNull());
    await fireEvent.keyDown(document.activeElement!, { key: "a" });
    await waitFor(() => expect(savedTabs).toEqual(["session:ws-1:helper"]));
    await fireEvent.keyDown(document.activeElement!, { key: "b" });
    await fireEvent.pointerDown(document.activeElement!);
    expect(savedTabs).toEqual(["session:ws-1:helper"]);

    await view.rerender({ workspaceId: "ws-1", paneSurface: undefined });
    await waitFor(() => expect(screen.getByRole("tab", { name: /Helper/ }).getAttribute("aria-selected")).toBe("true"));
  });

  it("saves a top-docked terminal when the user focuses it, not when the pool restores focus", async () => {
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      JSON.stringify({ ...JSON.parse(persistedTerminalLayout("tabs")), dock: "top", open: true }),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue({
      launch_targets: [],
      sessions: [runningSession, runningShellSession],
    });
    const sessionHost = await import("../../stores/session-host.svelte.ts");
    const viewState = await import("./workspace-view-state.ts");
    const saveTab = vi.spyOn(viewState, "saveWorkspaceViewState");
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    const dropTargets = await screen.findByRole("group", { name: "Shell split drop targets" });
    await waitFor(() => expect(dropTargets.querySelector(".session-host-wrapper")).not.toBeNull());
    const terminal = dropTargets.querySelector<HTMLElement>(".session-host-wrapper")!;
    saveTab.mockClear();

    sessionHost.restoreSessionFocus(() => terminal.focus());
    expect(document.activeElement).toBe(terminal);
    expect(saveTab).not.toHaveBeenCalled();

    terminal.blur();
    terminal.focus();
    expect(saveTab).toHaveBeenCalledWith("ws-1", undefined, "terminal");
  });

  it("drops a restored legacy Shell tab after runtime tabs are normalized", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "shell");

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    const agentTab = await screen.findByRole("tab", { name: /Helper/ });

    expect(agentTab.getAttribute("aria-selected")).toBe("true");
    expect(screen.queryByRole("tab", { name: /Shell/ })).toBeNull();
    await waitFor(() => expect(sockets).toHaveLength(1));
  });

  it("closes a terminal-panel shell when its terminal exits", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTerminalSession());

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("button", { name: "Workspace info" });
    const terminalButton = screen.getByRole("button", {
      name: "Open terminal panel",
    });
    await fireEvent.click(terminalButton);
    await waitFor(() => expect(runtimeSockets()).toHaveLength(1));
    expect(screen.queryByLabelText("Terminal selector")).toBeNull();

    runtimeSockets()[0]!.onmessage?.(
      new MessageEvent("message", {
        data: JSON.stringify({ type: "exited", code: 0 }),
      }),
    );

    // The dock does not sit open and empty behind the exit: the reconcile
    // collapses it, and the toggle's label is the collapse signal.
    await screen.findByRole("button", { name: "Open terminal panel" });
    expect(document.querySelector(".terminal-panel.open")).toBeNull();
  });

  it("uses an in-app modal when stopping a running shell", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoTerminalSessions());
    const confirm = vi.fn();
    vi.stubGlobal("confirm", confirm);

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await fireEvent.click(
      await screen.findByRole("button", {
        name: "Open terminal panel",
      }),
    );
    await waitFor(() => expect(runtimeSockets()).toHaveLength(1));

    await fireEvent.click(screen.getByRole("button", { name: "Close Shell" }));

    expect(confirm).not.toHaveBeenCalled();
    expect(mocks.stopWorkspaceSession).not.toHaveBeenCalled();
    expect(await screen.findByRole("dialog", { name: "Stop Shell?" })).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Stop Shell?" })).toBeNull());

    await fireEvent.click(screen.getByRole("button", { name: "Close Shell" }));
    await fireEvent.click(await screen.findByRole("button", { name: "Stop session" }));

    await waitFor(() => expect(mocks.stopWorkspaceSession).toHaveBeenCalledWith("ws-1", "ws-1_shell_a", undefined));
  });

  it("settles a stopped session before its forced runtime refresh returns", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoTerminalSessions());
    mocks.stopWorkspaceSession.mockResolvedValue(undefined);

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await fireEvent.click(await screen.findByRole("button", { name: "Open terminal panel" }));
    await waitFor(() => expect(runtimeSockets()).toHaveLength(1));
    await fireEvent.click(screen.getByRole("button", { name: "Close Shell" }));
    const confirm = await screen.findByRole("dialog", { name: "Stop Shell?" });
    const stalledRefresh = deferred<ReturnType<typeof runtimeWithTwoTerminalSessions>>();
    mocks.getWorkspaceRuntime.mockReturnValue(stalledRefresh.promise);

    await fireEvent.click(within(confirm).getByRole("button", { name: "Stop session" }));
    await waitFor(() => expect(mocks.stopWorkspaceSession).toHaveBeenCalledWith("ws-1", "ws-1_shell_a", undefined));

    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Stop Shell?" })).toBeNull());
    expect(screen.queryByRole("button", { name: "Close Shell" })).toBeNull();
    expect(screen.getByRole("group", { name: "Shell 2 split drop targets" })).toBeTruthy();
    expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();
  });

  it("keeps the Workspace shell in view when the last docked shell exits", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    mocks.getWorkspaceRuntime.mockResolvedValue({ launch_targets: [], sessions: [runningShellSession] });

    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    await screen.findByRole("tab", { name: "Workspace" });
    await fireEvent.click(await screen.findByRole("button", { name: "Open terminal panel" }));
    await waitFor(() => expect(runtimeSockets()).toHaveLength(1));
    mocks.getWorkspaceRuntime.mockResolvedValue({ launch_targets: [], sessions: [] });
    runtimeSockets()[0]!.onmessage?.(
      new MessageEvent("message", { data: JSON.stringify({ type: "exited", code: 0 }) }),
    );

    await screen.findByRole("button", { name: "Open terminal panel" });
    await waitFor(() => expect(mocks.getWorkspaceRuntime.mock.results.length).toBeGreaterThan(1));
    await tick();
    expect(screen.getByRole("tab", { name: "Workspace" }).getAttribute("aria-selected")).toBe("true");
    expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();
  });

  it("selects the Workspace shell instead of the launcher after closing the last session tab", async () => {
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithStaleSession());
    mocks.stopWorkspaceSession.mockResolvedValue(undefined);

    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    await fireEvent.click(await screen.findByRole("tab", { name: /Helper/ }));
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
    await fireEvent.click(screen.getByRole("button", { name: "Close Helper" }));
    const confirmation = await screen.findByRole("dialog", { name: "Stop Helper?" });
    await fireEvent.click(within(confirmation).getByRole("button", { name: "Stop session" }));

    await waitFor(() => expect(screen.queryByRole("tab", { name: /Helper/ })).toBeNull());
    await waitFor(() =>
      expect(screen.getByRole("tab", { name: "Workspace" }).getAttribute("aria-selected")).toBe("true"),
    );
    expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();
  });

  it("uses an in-app modal when renaming a tab", async () => {
    const prompt = vi.fn();
    vi.stubGlobal("prompt", prompt);

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("tab", { name: /Helper/ });
    await fireEvent.click(screen.getByRole("button", { name: "Rename Helper" }));

    expect(prompt).not.toHaveBeenCalled();
    expect(await screen.findByRole("dialog", { name: "Rename tab" })).toBeTruthy();
    const input = screen.getByRole("textbox", { name: "Name" });
    expect((input as HTMLInputElement).value).toBe("Helper");

    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Rename tab" })).toBeNull());
    expect(screen.getByRole("tab", { name: /Helper/ })).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Rename Helper" }));
    const reopenedInput = await screen.findByRole("textbox", {
      name: "Name",
    });
    await fireEvent.input(reopenedInput, {
      target: { value: "Review helper" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(screen.getByRole("tab", { name: /Review helper/ })).toBeTruthy());
    expect(mocks.renameWorkspaceSession).toHaveBeenCalledWith("ws-1", "ws-1:helper", "Review helper", undefined);
  });

  it("renders duplicate runtime labels literally instead of synthesizing names", async () => {
    mocks.getWorkspaceRuntime.mockResolvedValue({
      launch_targets: [],
      sessions: [
        runningSession,
        {
          ...duplicateAgentSession,
          label: runningSession.label,
        },
      ],
    });

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await waitFor(() => expect(screen.getAllByRole("tab", { name: "Helper" })).toHaveLength(2));
    expect(screen.queryByRole("tab", { name: /Helper 2/ })).toBeNull();
  });

  it("renames a workflow tab by its opaque session key", async () => {
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithDuplicateWorkflowSessions());

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("tab", { name: "Helper" });
    await screen.findByRole("tab", { name: /Helper 2/ });

    await fireEvent.click(screen.getByRole("button", { name: "Rename Helper" }));
    const input = await screen.findByRole("textbox", { name: "Name" });
    expect((input as HTMLInputElement).value).toBe("Helper");

    await fireEvent.input(input, {
      target: { value: "Plan review" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(screen.getByRole("tab", { name: /Plan review/ })).toBeTruthy());
    expect(screen.getByRole("tab", { name: /Helper 2/ })).toBeTruthy();
    expect(mocks.renameWorkspaceSession).toHaveBeenCalledWith("ws-1", "ws-1:helper", "Plan review", undefined);
  });
  it("does not reopen the just-exited terminal from stale runtime data", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTerminalSession());

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("button", { name: "Workspace info" });
    const terminalButton = screen.getByRole("button", {
      name: "Open terminal panel",
    });
    await fireEvent.click(terminalButton);
    await waitFor(() => expect(runtimeSockets()).toHaveLength(1));

    runtimeSockets()[0]!.onmessage?.(
      new MessageEvent("message", {
        data: JSON.stringify({ type: "exited", code: 0 }),
      }),
    );
    await screen.findByRole("button", { name: "Open terminal panel" });
    expect(runtimeSockets()).toHaveLength(1);
  });

  // A chat whose agent dies is parked under the same session, and its next
  // message starts the agent again; the open view must not lose it.
  describe("a chat whose agent dies", () => {
    const chat = { ...runningSession, kind: "acp", target_key: "codex", label: "Codex" } satisfies RuntimeSession;
    const transcript = [{ role: "assistant", text: "Working on it" }];
    const sendChatState = (state: Record<string, unknown>) =>
      sockets.at(-1)!.onmessage(
        new MessageEvent("message", {
          data: JSON.stringify(
            fixtureState({
              configOptions: [],
              configuring: false,
              permissions: [],
              busy: false,
              error: "",
              messageOffset: 0,
              messageCount: transcript.length,
              messages: transcript,
              ...state,
            }),
          ),
        }),
      );
    const openChat = async (state: Record<string, unknown>) => {
      const count = sockets.length;
      await waitFor(() => expect(sockets).toHaveLength(count + 1));
      sockets.at(-1)!.onopen();
      sendChatState(state);
      expect(await screen.findAllByText("Working on it")).not.toHaveLength(0);
    };
    // Role queries skip the hidden parking node, so this finds only a chat on screen.
    const expectChatShown = async () => {
      const composer = await screen.findByRole("textbox", { name: "Message agent" });
      expect(within(composer.closest("section.acp-workspace")!).getAllByText("Working on it")).not.toHaveLength(0);
      expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();
    };

    it("opens again from its saved session once the runtime parks it", async () => {
      mocks.getWorkspaceRuntime.mockResolvedValue({ ...runtimeWithStaleSession(), sessions: [chat] });
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
      await openChat({ connected: true });

      mocks.getWorkspaceRuntime.mockResolvedValue({
        ...runtimeWithStaleSession(),
        sessions: [{ ...chat, status: "parked" }],
      });
      sendChatState({ connected: false, dormant: false, error: "Internal error" });

      await openChat({ connected: false, dormant: true });
      await expectChatShown();
    });

    it("opens again when the runtime still reports the parked chat it showed", async () => {
      mocks.getWorkspaceRuntime.mockResolvedValue({
        ...runtimeWithStaleSession(),
        sessions: [{ ...chat, status: "parked" }],
      });
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
      await openChat({ connected: false, dormant: true });
      // The next message started the agent, which died before a runtime poll.
      sendChatState({ connected: true });
      sendChatState({ connected: false, dormant: false, error: "Internal error" });

      await openChat({ connected: false, dormant: true });
      await expectChatShown();
    });

    it("opens again in the pane that embeds it alone", async () => {
      mocks.getWorkspaceRuntime.mockResolvedValue({ ...runtimeWithStaleSession(), sessions: [chat] });
      claimForPrs();
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });
      await openChat({ connected: true });

      mocks.getWorkspaceRuntime.mockResolvedValue({
        ...runtimeWithStaleSession(),
        sessions: [{ ...chat, status: "parked" }],
      });
      sendChatState({ connected: false, dormant: false, error: "Internal error" });

      await openChat({ connected: false, dormant: true });
      await expectChatShown();
    });
  });

  it("closes a chat whose agent exited once the runtime no longer lists it", async () => {
    const chat = { ...runningSession, kind: "acp", target_key: "codex", label: "Codex" } satisfies RuntimeSession;
    mocks.getWorkspaceRuntime.mockResolvedValue({ ...runtimeWithStaleSession(), sessions: [chat] });
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await waitFor(() => expect(sockets).toHaveLength(1));
    sockets[0]!.onopen();
    const state = {
      configOptions: [],
      configuring: false,
      permissions: [],
      busy: false,
      error: "",
      messageOffset: 0,
      messageCount: 0,
      messages: [],
    };
    sockets[0]!.onmessage(
      new MessageEvent("message", { data: JSON.stringify(fixtureState({ ...state, connected: true })) }),
    );
    expect(await screen.findByRole("textbox", { name: "Message agent" })).toBeTruthy();

    mocks.getWorkspaceRuntime.mockResolvedValue({ ...runtimeWithStaleSession(), sessions: [] });
    sockets[0]!.onmessage(
      new MessageEvent("message", {
        data: JSON.stringify(fixtureState({ ...state, connected: false, dormant: false })),
      }),
    );

    await waitFor(() => expect(screen.queryByRole("textbox", { name: "Message agent" })).toBeNull());
    expect(screen.queryByRole("tab", { name: /Codex/ })).toBeNull();
    expect(sockets).toHaveLength(1);
  });

  it("reconnects terminal panes when selecting another shell", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoTerminalSessions());

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    const terminalButton = await screen.findByRole("button", {
      name: "Open terminal panel",
    });
    await fireEvent.click(terminalButton);
    await waitFor(() => expect(sockets.some((socket) => socket.url.includes("ws-1_shell_a"))).toBe(true));

    await fireEvent.click(screen.getByRole("button", { name: "Shell 2" }));

    await waitFor(() => expect(sockets.some((socket) => socket.url.includes("ws-1_shell_b"))).toBe(true));
  });

  it("opens an acknowledged terminal before its runtime refresh returns", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithStaleSession());
    const launch = deferred<typeof runningShellSession>();
    mocks.launchWorkspaceSession.mockReturnValue(launch.promise);
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await screen.findByRole("tab", { name: /Helper/ });
    await fireEvent.click(screen.getByRole("button", { name: "Open terminal panel" }));
    await waitFor(() =>
      expect(mocks.launchWorkspaceSession).toHaveBeenCalledWith("ws-1", "plain_shell", { region: "terminal" }),
    );
    const runtimeRefresh = deferred<ReturnType<typeof runtimeWithTerminalSession>>();
    mocks.getWorkspaceRuntime.mockReturnValue(runtimeRefresh.promise);

    launch.resolve(runningShellSession);

    await waitFor(() => expect(sockets.some((socket) => socket.url.includes("ws-1_shell_a"))).toBe(true));
    expect((screen.getByRole("button", { name: "New terminal" }) as HTMLButtonElement).disabled).toBe(false);
    runtimeRefresh.resolve(runtimeWithTerminalSession());
  });

  it("does not launch another shell when the dock is opened before the runtime read returns", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    const runtimeRead = deferred<ReturnType<typeof runtimeWithTwoTerminalSessions>>();
    mocks.getWorkspaceRuntime.mockReturnValue(runtimeRead.promise);
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    // Until the read returns, the view cannot tell an empty dock from one it has
    // not loaded, and an empty dock auto-launches a shell when opened.
    const open = await screen.findByRole("button", { name: "Open terminal panel" });
    expect((open as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.click(open);
    runtimeRead.resolve(runtimeWithTwoTerminalSessions());
    await waitFor(() => expect((open as HTMLButtonElement).disabled).toBe(false));
    await fireEvent.click(open);

    await waitFor(() => expect(sockets.some((socket) => socket.url.includes("ws-1_shell_a"))).toBe(true));
    expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
  });

  it("renders a split terminal immediately after launching its session", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTerminalSession());
    mocks.launchWorkspaceSession.mockResolvedValue({
      ...relaunchedShellSession,
      label: "Shell 2",
    });

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    const terminalButton = await screen.findByRole("button", {
      name: "Open terminal panel",
    });
    await fireEvent.click(terminalButton);
    await waitFor(() => expect(sockets.some((socket) => socket.url.includes("ws-1_shell_a"))).toBe(true));

    await fireEvent.click(screen.getByRole("button", { name: "Split terminal right" }));

    await waitFor(() => expect(sockets.some((socket) => socket.url.includes("ws-1_shell_b"))).toBe(true));
    expect(screen.getByRole("button", { name: "Shell 2" })).toBeTruthy();
  });

  it("keeps a split terminal when an older runtime poll resolves", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    const intervalCallbacks: Array<{ callback: () => void; delay: number | undefined }> = [];
    capturePollingIntervals(intervalCallbacks);
    const stalePoll = deferred<ReturnType<typeof runtimeWithTerminalSession>>();
    mocks.getWorkspaceRuntime
      .mockResolvedValueOnce(runtimeWithTerminalSession())
      .mockReturnValueOnce(stalePoll.promise)
      .mockResolvedValueOnce(runtimeWithTerminalSession())
      .mockResolvedValueOnce(runtimeWithTwoTerminalSessions());
    mocks.launchWorkspaceSession.mockResolvedValue({
      ...relaunchedShellSession,
      label: "Shell 2",
    });

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("button", { name: "Workspace info" });
    const terminalButton = screen.getByRole("button", {
      name: "Open terminal panel",
    });
    await fireEvent.click(terminalButton);
    await waitFor(() => expect(sockets.some((socket) => socket.url.includes("ws-1_shell_a"))).toBe(true));
    const runtimePoll = intervalCallbacks.find((interval) => interval.delay === 3000);
    expect(runtimePoll).toBeTruthy();
    runtimePoll!.callback();
    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(2));

    await fireEvent.click(screen.getByRole("button", { name: "Split terminal right" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Shell 2" })).toBeTruthy());

    stalePoll.resolve(runtimeWithTerminalSession());
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(screen.getByRole("button", { name: "Shell 2" })).toBeTruthy();

    runtimePoll!.callback();
    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(4));
  });

  it("shows newly discovered terminal sessions without auto-splitting them", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    const intervalCallbacks: Array<{ callback: () => void; delay: number | undefined }> = [];
    const setIntervalSpy = capturePollingIntervals(intervalCallbacks);
    const initialRuntime = deferred<ReturnType<typeof runtimeWithTerminalSession>>();
    mocks.getWorkspaceRuntime
      .mockReturnValueOnce(initialRuntime.promise)
      .mockResolvedValueOnce(runtimeWithTwoTerminalSessions());

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("button", { name: "Refresh workspace details" });
    initialRuntime.resolve(runtimeWithTerminalSession());
    await screen.findByRole("button", { name: "Workspace info" });
    const terminalButton = screen.getByRole("button", {
      name: "Open terminal panel",
    });
    await fireEvent.click(terminalButton);
    await waitFor(() => expect(sockets.some((socket) => socket.url.includes("ws-1_shell_a"))).toBe(true));
    const runtimePoll = intervalCallbacks.find((interval) => interval.delay === 3000);
    expect(runtimePoll).toBeTruthy();

    runtimePoll!.callback();
    await waitFor(() => expect(screen.getByRole("button", { name: "Shell 2" })).toBeTruthy());
    expect(sockets.some((socket) => socket.url.includes("ws-1_shell_b"))).toBe(false);

    await fireEvent.click(screen.getByRole("button", { name: "Shell 2" }));

    await waitFor(() => expect(sockets.some((socket) => socket.url.includes("ws-1_shell_b"))).toBe(true));
    setIntervalSpy.mockRestore();
  });

  it("ignores older runtime responses after terminal cleanup refreshes", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    const initialRuntime = deferred<ReturnType<typeof runtimeWithTerminalSession>>();
    const staleRefresh = deferred<ReturnType<typeof runtimeWithTerminalSession>>();
    const freshRefresh = deferred<ReturnType<typeof runtimeWithTerminalSession>>();
    mocks.getWorkspaceRuntime
      .mockReturnValueOnce(initialRuntime.promise)
      .mockReturnValueOnce(staleRefresh.promise)
      // The launch reads its baseline before the post-launch refresh.
      .mockResolvedValueOnce({ launch_targets: [], sessions: [] })
      .mockReturnValueOnce(freshRefresh.promise);
    mocks.launchWorkspaceSession.mockResolvedValue(relaunchedShellSession);

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("button", { name: "Refresh workspace details" });
    initialRuntime.resolve(runtimeWithTerminalSession());
    const terminalButton = await screen.findByRole("button", {
      name: "Open terminal panel",
    });
    await fireEvent.click(terminalButton);
    await waitFor(() => expect(runtimeSockets()).toHaveLength(1));

    runtimeSockets()[0]!.onmessage?.(
      new MessageEvent("message", {
        data: JSON.stringify({ type: "exited", code: 0 }),
      }),
    );
    await screen.findByRole("button", { name: "Open terminal panel" });

    await fireEvent.click(screen.getAllByRole("button", { name: "New terminal" })[0]!);
    freshRefresh.resolve(runtimeWithTerminalSession(relaunchedShellSession));
    await waitFor(() => expect(runtimeSockets().some((socket) => socket.url.includes("ws-1_shell_b"))).toBe(true));

    staleRefresh.resolve(runtimeWithTerminalSession());
    await new Promise((resolve) => setTimeout(resolve, 0));

    expect(runtimeSockets().filter((socket) => socket.url.includes("ws-1_shell_a"))).toHaveLength(1);
    expect(runtimeSockets().filter((socket) => socket.url.includes("ws-1_shell_b"))).toHaveLength(1);
  });

  it("moves a workflow shell back into the terminal panel", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoTerminalSessions());

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await fireEvent.click(
      await screen.findByRole("button", {
        name: "Open terminal panel",
      }),
    );
    await waitFor(() => expect(runtimeSockets()).toHaveLength(1));
    expect(screen.getByRole("button", { name: "Focus Shell" }).getAttribute("draggable")).toBe("true");
    await fireEvent.click(screen.getByRole("button", { name: "Move Shell to workflow" }));

    await screen.findByRole("tab", { name: /Shell/ });
    await fireEvent.click(screen.getByRole("button", { name: "Move Shell to terminal" }));

    await waitFor(() => expect(screen.queryByRole("tab", { name: /Shell/ })).toBeNull());
    expect(screen.getByRole("button", { name: "Focus Shell" })).toBeTruthy();
  });

  it("keeps one live terminal while a shell moves between the terminal panel and the workflow area", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoTerminalSessions());

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await fireEvent.click(
      await screen.findByRole("button", {
        name: "Open terminal panel",
      }),
    );
    await waitFor(() => expect(runtimeSockets()).toHaveLength(1));
    const socket = runtimeSockets()[0]!;
    expect(socket.url).toContain("ws-1_shell_a");

    await fireEvent.click(screen.getByRole("button", { name: "Move Shell to workflow" }));
    await screen.findByRole("tab", { name: /Shell/ });
    await fireEvent.click(screen.getByRole("button", { name: "Move Shell to terminal" }));
    await waitFor(() => expect(screen.queryByRole("tab", { name: /Shell/ })).toBeNull());

    // One tmux attachment from start to finish. Both regions render the same
    // pooled terminal, so moving between them reparents it instead of tearing
    // the shell down and reattaching to a scrollback-less new one.
    expect(runtimeSockets().filter((candidate) => candidate.url.includes("ws-1_shell_a"))).toHaveLength(1);
    expect(socket.close).not.toHaveBeenCalled();
  });

  it("releases a connected docked terminal when the terminal panel closes", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoTerminalSessions());

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await fireEvent.click(
      await screen.findByRole("button", {
        name: "Open terminal panel",
      }),
    );
    await waitFor(() => expect(runtimeSockets()).toHaveLength(1));
    runtimeSockets()[0]!.onopen();
    const hostKey = mountedSessions().filter((session) => session.websocketPath.includes("/runtime/sessions/"))[0]!
      .hostKey;

    await fireEvent.click(screen.getAllByRole("button", { name: "Close terminal panel" })[0]!);

    await waitFor(() => expect(isSessionClaimed(hostKey)).toBe(false));
    expect(
      mountedSessions()
        .filter((session) => session.websocketPath.includes("/runtime/sessions/"))
        .some((session) => session.hostKey === hostKey),
    ).toBe(true);
    expect(runtimeSockets()[0]!.close).not.toHaveBeenCalled();
  });

  it("shows a workspace sidebar collapse button", async () => {
    const onToggleSidebar = vi.fn();

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        isSidebarToggleEnabled: true,
        onToggleSidebar,
      },
    });

    const collapseButton = await screen.findByRole("button", {
      name: "Collapse Workspaces sidebar",
    });

    await fireEvent.click(collapseButton);

    expect(onToggleSidebar).toHaveBeenCalledTimes(1);
  });

  it.each(["pull_request", "issue", "kata_task", "adhoc"] as const)(
    "offers Kata links for a %s workspace",
    async (itemType) => {
      window.__BASE_PATH__ = window.location.origin;
      const selectedWorkspace = {
        ...workspaceResponse,
        item_type: itemType,
        item_number: itemType === "adhoc" ? 0 : 7,
        associated_pr_number: null,
      };
      vi.stubGlobal(
        "fetch",
        vi.fn().mockImplementation((input: Request | URL | string) => {
          const url = input instanceof Request ? input.url : String(input);
          const { pathname } = new URL(url, "http://localhost");
          if (pathname.endsWith("/workspaces/ws-1")) {
            return Promise.resolve(Response.json(selectedWorkspace));
          }
          if (pathname.endsWith("/api/v1/workspaces")) {
            return Promise.resolve(Response.json({ workspaces: [selectedWorkspace] }));
          }
          return Promise.resolve(Response.json({}));
        }),
      );

      render(WorkspaceTerminalView, {
        props: { workspaceId: "ws-1" },
        context: new Map([
          [
            STORES_KEY,
            {
              diff: mocks.diffStore,
              roborevDaemon: { isAvailable: () => false },
            },
          ],
        ]),
      });

      const kataButton = (await screen.findAllByRole("button", { name: "Kata" })).find((button) =>
        button.classList.contains("panel-toggle-btn"),
      );
      if (!kataButton) throw new Error("Kata details control was not rendered");
      await fireEvent.click(kataButton);

      expect(kataButton.classList.contains("active")).toBe(true);
      const panel = await screen.findByTestId("kata-links-panel");
      expect(JSON.parse(panel.getAttribute("data-subject") ?? "null")).toEqual({
        kind: "workspace",
        workspaceID: "ws-1",
      });
    },
  );

  it("remembers the selected details tab for each workspace", async () => {
    window.__BASE_PATH__ = window.location.origin;
    const adhocWorkspace = {
      ...workspaceResponse,
      id: "ws-2",
      item_type: "adhoc",
      item_number: 0,
      associated_pr_number: null,
      git_head_ref: "feature/adhoc",
      tmux_session: "kenn-forge-ws-2",
    };
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: Request | URL | string) => {
        const url = input instanceof Request ? input.url : String(input);
        const { pathname } = new URL(url, "http://localhost");
        if (pathname.endsWith("/workspaces/ws-1")) {
          return Promise.resolve(Response.json(workspaceResponse));
        }
        if (pathname.endsWith("/workspaces/ws-2")) {
          return Promise.resolve(Response.json(adhocWorkspace));
        }
        if (pathname.endsWith("/api/v1/workspaces")) {
          return Promise.resolve(Response.json({ workspaces: [workspaceResponse, adhocWorkspace] }));
        }
        return Promise.resolve(Response.json({}));
      }),
    );

    const view = render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1" },
      context: new Map([
        [
          STORES_KEY,
          {
            diff: mocks.diffStore,
            roborevDaemon: { isAvailable: () => false },
          },
        ],
      ]),
    });

    const prButton = await screen.findByRole("button", { name: "PR" });
    await fireEvent.click(prButton);
    expect(prButton.classList.contains("active")).toBe(true);

    await view.rerender({ workspaceId: "ws-2" });
    await waitFor(() => {
      expect(screen.queryByRole("button", { name: "PR" })).toBeNull();
      expect(screen.getByRole("button", { name: "Diff" }).classList.contains("active")).toBe(true);
    });

    await view.rerender({ workspaceId: "ws-1" });
    await waitFor(() => expect(screen.getByRole("button", { name: "PR" }).classList.contains("active")).toBe(true));
  });

  it.each([
    ["pull_request", "PR"],
    ["issue", "Issue"],
  ] as const)("defaults a source-backed %s workspace to its item", async (itemType, label) => {
    localStorage.setItem("kenn-forge-workspace-sidebar-open", "true");
    mocks.workspaceSidebarPreference = "item";
    const sourceWorkspace = { ...workspaceResponse, item_type: itemType };
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: Request | URL | string) => {
        const pathname = new URL(input instanceof Request ? input.url : String(input), "http://localhost").pathname;
        if (pathname.endsWith("/workspaces/ws-1")) return Promise.resolve(Response.json(sourceWorkspace));
        if (pathname.endsWith("/api/v1/workspaces"))
          return Promise.resolve(Response.json({ workspaces: [sourceWorkspace] }));
        return Promise.resolve(Response.json({}));
      }),
    );

    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    await waitFor(() => expect(screen.getByRole("button", { name: label }).classList.contains("active")).toBe(true));
  });

  it.each([undefined, "member"])(
    "leaves unlinked workspace details closed until Diff is selected (host %s)",
    async (hostKey) => {
      localStorage.setItem("kenn-forge-workspace-sidebar-open", "true");
      mocks.workspaceSidebarPreference = "item";
      const sourceWorkspace = {
        ...workspaceResponse,
        item_type: "adhoc",
        associated_pr_number: null,
        fleet_host_key: hostKey,
      };
      const fetchMock = vi.fn().mockImplementation((input: Request | URL | string) => {
        const pathname = fetchPath(input);
        if (pathname.endsWith("/workspaces/ws-1")) return Promise.resolve(Response.json(sourceWorkspace));
        if (pathname.endsWith("/api/v1/workspaces"))
          return Promise.resolve(Response.json({ workspaces: [sourceWorkspace] }));
        return Promise.resolve(Response.json({}));
      });
      vi.stubGlobal("fetch", fetchMock);
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", workspaceHostKey: hostKey } });
      const diffButton = await screen.findByRole("button", { name: "Diff" });
      expect(document.querySelector(".right-sidebar")).toBeNull();
      expect(mocks.selectWorkspace).not.toHaveBeenCalled();
      expect(fetchMock.mock.calls.some(([input]) => /\/(files|diff)(\/watch)?$/.test(fetchPath(input)))).toBe(false);

      await fireEvent.click(diffButton);
      await waitFor(() => expect(document.querySelector(".right-sidebar")).not.toBeNull());
      await waitFor(() =>
        expect(fetchMock.mock.calls.some(([input]) => fetchPath(input).endsWith("/files"))).toBe(true),
      );
      if (hostKey) {
        await waitFor(() =>
          expect(fetchMock.mock.calls.some(([input]) => fetchPath(input).endsWith("/diff/watch"))).toBe(true),
        );
      } else {
        await waitFor(() => expect(mocks.selectWorkspace).toHaveBeenCalledWith("ws-1"));
      }
    },
  );

  it("keeps a saved workspace tab ahead of the configured item default", async () => {
    localStorage.setItem("kenn-forge-workspace-sidebar-open", "true");
    localStorage.setItem("kenn-forge-workspace-sidebar-tab:ws-1", "diff");
    mocks.workspaceSidebarPreference = "item";

    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    await waitFor(() => expect(screen.getByRole("button", { name: "Diff" }).classList.contains("active")).toBe(true));
  });

  it("disables middle-pane workspace controls while the selected workspace is deleting", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoTerminalSessions());
    const deleteRequest = deferred<Response>();
    const otherDeleteRequest = deferred<Response>();
    const otherWorkspaceResponse = {
      ...workspaceResponse,
      id: "ws-2",
      item_number: 8,
      worktree_path: "/tmp/worktree-2",
    };
    const fetchMock = vi.fn().mockImplementation((input: Request | URL | string, init?: RequestInit) => {
      const url = input instanceof Request ? input.url : String(input);
      const method = init?.method ?? (input instanceof Request ? input.method : "GET");
      const { pathname } = new URL(url, "http://localhost");
      if (method === "DELETE" && pathname.endsWith("/workspaces/ws-1")) {
        return deleteRequest.promise;
      }
      if (method === "DELETE" && pathname.endsWith("/workspaces/ws-2")) {
        return otherDeleteRequest.promise;
      }
      if (pathname.endsWith("/workspaces/ws-1")) {
        return Promise.resolve(Response.json(workspaceResponse));
      }
      if (pathname.endsWith("/workspaces/ws-2")) {
        return Promise.resolve(Response.json(otherWorkspaceResponse));
      }
      if (pathname.endsWith("/api/v1/workspaces")) {
        return Promise.resolve(Response.json({ workspaces: [workspaceResponse, otherWorkspaceResponse] }));
      }
      if (pathname.endsWith("/workspaces/ws-1/files") || pathname.endsWith("/workspaces/ws-2/files")) {
        return Promise.resolve(Response.json({ stale: false, whitespace_only_count: 0, files: [] }));
      }
      if (pathname.endsWith("/workspaces/ws-1/diff") || pathname.endsWith("/workspaces/ws-2/diff")) {
        return Promise.resolve(Response.json({ stale: false, whitespace_only_count: 0, files: [] }));
      }
      return Promise.resolve(Response.json({}));
    });
    vi.stubGlobal("fetch", fetchMock);
    vi.stubGlobal(
      "confirm",
      vi.fn(() => true),
    );
    window.history.pushState({}, "", "/terminal/ws-1");

    const view = render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("button", { name: "Launch" });
    await fireEvent.click(screen.getByRole("button", { name: "Open terminal panel" }));
    const shellPaneButton = await screen.findByRole("button", { name: "Focus Shell" });
    expect(shellPaneButton.getAttribute("draggable")).toBe("true");

    await clickDeleteAndConfirm();
    await waitFor(() => {
      expect(
        fetchMock.mock.calls.some(([input]) => {
          if (!(input instanceof Request)) return false;
          const { pathname } = new URL(input.url);
          return input.method === "DELETE" && pathname === "/api/v1/workspaces/ws-1";
        }),
      ).toBe(true);
    });

    expect(screen.getAllByRole("button", { name: "Launch" }).every((button) => button.hasAttribute("disabled"))).toBe(
      true,
    );
    expect(screen.getByRole("button", { name: "Diff" }).hasAttribute("disabled")).toBe(true);
    expect(screen.getByRole("button", { name: "PR" }).hasAttribute("disabled")).toBe(true);
    expect(screen.getByRole("button", { name: "Reviews" }).hasAttribute("disabled")).toBe(true);
    expect(screen.getByRole("button", { name: "Delete" }).hasAttribute("disabled")).toBe(true);
    expect(screen.getByRole("button", { name: "Terminal options" }).hasAttribute("disabled")).toBe(true);
    expect(screen.getByRole("button", { name: "Focus Shell" }).hasAttribute("disabled")).toBe(true);
    expect(screen.getByRole("button", { name: "Focus Shell" }).getAttribute("draggable")).toBe("false");
    expect(screen.getByRole("button", { name: "Rename Shell" }).hasAttribute("disabled")).toBe(true);
    expect(screen.getByRole("button", { name: "Move Shell to workflow" }).hasAttribute("disabled")).toBe(true);
    expect(screen.getByRole("button", { name: "Close Shell" }).hasAttribute("disabled")).toBe(true);
    expect(screen.getAllByRole("button", { name: "Shell" }).every((button) => button.hasAttribute("disabled"))).toBe(
      true,
    );
    expect(
      screen.getAllByRole("button", { name: "Shell" }).every((button) => button.getAttribute("draggable") === "false"),
    ).toBe(true);

    window.history.pushState({}, "", "/terminal/ws-2");
    await view.rerender({ workspaceId: "ws-2" });
    // Wait for ws-2's data to be applied (Delete re-enables), not
    // merely for its request to be issued: handleDelete intentionally
    // ignores clicks during the in-place transition window, so
    // clicking earlier races the metadata response's microtasks.
    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Delete" }).hasAttribute("disabled")).toBe(false);
    });
    await clickDeleteAndConfirm();
    await waitFor(() => {
      expect(
        fetchMock.mock.calls.some(([input]) => {
          if (!(input instanceof Request)) return false;
          const { pathname } = new URL(input.url);
          return input.method === "DELETE" && pathname === "/api/v1/workspaces/ws-2";
        }),
      ).toBe(true);
    });
    expect(screen.getByRole("button", { name: "Delete" }).hasAttribute("disabled")).toBe(true);

    window.history.pushState({}, "", "/terminal/ws-1");
    await view.rerender({ workspaceId: "ws-1" });
    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Focus Shell" }).hasAttribute("disabled")).toBe(true);
    });
    expect(screen.getByRole("button", { name: "Focus Shell" }).getAttribute("draggable")).toBe("false");
    expect(screen.getByRole("button", { name: "Rename Shell" }).hasAttribute("disabled")).toBe(true);
    expect(screen.getByRole("button", { name: "Move Shell to workflow" }).hasAttribute("disabled")).toBe(true);
    expect(screen.getByRole("button", { name: "Close Shell" }).hasAttribute("disabled")).toBe(true);

    otherDeleteRequest.resolve(new Response(null, { status: 204 }));
    deleteRequest.resolve(new Response(null, { status: 204 }));
    await waitFor(() => expect(window.location.pathname).toBe("/workspaces"));
  });

  it("renders persisted workspace deletion as progress instead of an interactive terminal", async () => {
    const deletingWorkspace = {
      ...workspaceResponse,
      status: "deleting",
    };
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: Request | URL | string) => {
        const request = input instanceof Request ? input : new Request(input);
        const { pathname } = new URL(request.url);
        if (pathname.endsWith("/workspaces/ws-1")) {
          return Promise.resolve(Response.json(deletingWorkspace));
        }
        if (pathname.endsWith("/api/v1/workspaces")) {
          return Promise.resolve(Response.json({ workspaces: [deletingWorkspace] }));
        }
        return Promise.resolve(Response.json({}));
      }),
    );

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    expect(await screen.findByText("Deleting workspace...")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Launch" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Refresh workspace details" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Delete" })).toBeNull();
  });

  it("offers confirmed force-delete recovery for a persisted deletion failure", async () => {
    const failedWorkspace = {
      ...workspaceResponse,
      status: "deletion_failed",
      error_message: "Workspace deletion failed after stopping its runtime.",
    };
    const fetchMock = vi.fn().mockImplementation((input: Request | URL | string, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(input, init);
      const { pathname, searchParams } = new URL(request.url);
      if (request.method === "DELETE" && pathname.endsWith("/workspaces/ws-1")) {
        expect(searchParams.get("force")).toBe("true");
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      if (pathname.endsWith("/workspaces/ws-1")) {
        return Promise.resolve(Response.json(failedWorkspace));
      }
      if (pathname.endsWith("/api/v1/workspaces")) {
        return Promise.resolve(Response.json({ workspaces: [failedWorkspace] }));
      }
      return Promise.resolve(Response.json({}));
    });
    vi.stubGlobal("fetch", fetchMock);
    window.history.pushState({}, "", "/terminal/ws-1");
    const onWorkspaceDeleted = vi.fn();

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        workspaceHostKey: "member",
        onWorkspaceDeleted,
      },
    });

    expect(await screen.findByText(failedWorkspace.error_message)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Launch" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Delete" })).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "Force delete workspace" }));
    await fireEvent.click(await screen.findByRole("button", { name: "Force delete" }));

    await waitFor(() => {
      expect(
        fetchMock.mock.calls.some(([input, init]) => {
          const request = input instanceof Request ? input : new Request(input, init);
          const { pathname, searchParams } = new URL(request.url);
          return (
            request.method === "DELETE" &&
            pathname === "/api/v1/fleet/hosts/member/workspaces/ws-1" &&
            searchParams.get("force") === "true"
          );
        }),
      ).toBe(true);
    });
    await waitFor(() => expect(onWorkspaceDeleted).toHaveBeenCalledWith("ws-1", "member", workspaceItemIdentity));
  });

  it.each([
    ["discovered", "deleting", "Deleting workspace..."],
    ["discovered", "error", "Workspace setup failed"],
    ["created", "error", "Workspace setup failed"],
    ["discovered", "deletion_failed", "Workspace deletion failed."],
  ])("clears a %s remote workspace confirmed missing while %s", async (source, status, message) => {
    const polls: Array<{ callback: () => void; delay: number | undefined }> = [];
    capturePollingIntervals(polls);
    const ref = { id: "ws-1", hostKey: "member", status };
    if (source === "created") recordWorkspaceCreated(workspaceItemIdentity, ref);
    else recordDiscoveredWorkspace(workspaceItemIdentity, ref);
    const details = vi
      .fn()
      .mockResolvedValueOnce(Response.json({ ...workspaceResponse, status }))
      .mockResolvedValueOnce(
        Response.json({ code: "notFound", status: 404, detail: "fleet host not found" }, { status: 404 }),
      )
      .mockResolvedValueOnce(
        Response.json({ code: "workspaceNotFound", status: 404, detail: "workspace not found" }, { status: 404 }),
      );
    const fetchMock = vi.mocked(fetch);
    const fallback = fetchMock.getMockImplementation()!;
    fetchMock.mockImplementation((input, init) =>
      fetchPath(input) === "/api/v1/fleet/hosts/member/workspaces/ws-1" ? details() : fallback(input, init),
    );
    const onWorkspaceDeleted = vi.fn(notifyWorkspaceDeleted);
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", workspaceHostKey: "member", onWorkspaceDeleted } });

    expect(await screen.findByText(message, { exact: true })).toBeTruthy();
    await waitFor(() => expect(polls).toHaveLength(1));
    const firstPoll = polls[0]!.callback;
    firstPoll();
    await waitFor(() => expect(polls[0]!.callback).not.toBe(firstPoll));
    expect(onWorkspaceDeleted).not.toHaveBeenCalled();
    expect(screen.getByText(message, { exact: true })).toBeTruthy();
    if (status === "error")
      expect(screen.getByRole<HTMLButtonElement>("button", { name: "Retry" }).disabled).toBe(false);
    if (status === "deletion_failed")
      expect(screen.getByRole<HTMLButtonElement>("button", { name: "Force delete workspace" }).disabled).toBe(false);
    expect(resolveControllerlessWorkspaceRef(workspaceItemIdentity, null)).toEqual(ref);

    polls[0]!.callback();
    await waitFor(() => expect(onWorkspaceDeleted).toHaveBeenCalledWith("ws-1", "member", workspaceItemIdentity));
    expect(resolveControllerlessWorkspaceRef(workspaceItemIdentity, null)).toBeNull();
  });

  it.each([
    ["is gone", 404, 1],
    ["still exists", 200, 0],
  ])(
    "confirms a remote workspace the runtime read reports missing, and reports it deleted only when it %s",
    async (_case, workspaceStatus, deletions) => {
      let workspaceReads = 0;
      const notFound = { code: "workspaceNotFound", title: "Not Found", detail: "workspace not found", status: 404 };
      mocks.getWorkspaceRuntime.mockResolvedValue(Response.json(notFound, { status: 404 }));
      const fetchMock = vi.fn().mockImplementation((input: Request | URL | string, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        const { pathname } = new URL(request.url);
        if (request.method === "GET" && pathname === "/api/v1/fleet/hosts/member/workspaces/ws-1") {
          workspaceReads++;
          return Promise.resolve(
            workspaceReads === 1 || workspaceStatus === 200
              ? Response.json(workspaceResponse)
              : Response.json(notFound, { status: 404 }),
          );
        }
        return Promise.resolve(Response.json({}));
      });
      vi.stubGlobal("fetch", fetchMock);
      const onWorkspaceDeleted = vi.fn();

      render(WorkspaceTerminalView, {
        props: { workspaceId: "ws-1", workspaceHostKey: "member", onWorkspaceDeleted },
      });

      await waitFor(() => expect(workspaceReads).toBeGreaterThanOrEqual(2));
      await waitFor(() => expect(onWorkspaceDeleted).toHaveBeenCalledTimes(deletions));
      if (deletions > 0) {
        expect(onWorkspaceDeleted).toHaveBeenCalledWith("ws-1", "member", workspaceItemIdentity);
      }
    },
  );

  it.each([
    ["workspaceSetupInProgress", "creating", "Setting up workspace..."],
    ["workspaceDeletionInProgress", "deleting", "Deleting workspace..."],
  ])("refreshes lifecycle state instead of offering force delete for %s", async (code, status, lifecycleMessage) => {
    let deletionAttempted = false;
    const lifecycleWorkspace = {
      ...workspaceResponse,
      status,
    };
    const fetchMock = vi.fn().mockImplementation((input: Request | URL | string, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(input, init);
      const { pathname } = new URL(request.url);
      if (request.method === "DELETE" && pathname.endsWith("/workspaces/ws-1")) {
        deletionAttempted = true;
        return Promise.resolve(
          Response.json(
            {
              code,
              detail:
                status === "creating"
                  ? "workspace setup is still in progress"
                  : "workspace deletion is already in progress",
              status: 409,
            },
            { status: 409 },
          ),
        );
      }
      if (pathname.endsWith("/workspaces/ws-1")) {
        return Promise.resolve(Response.json(deletionAttempted ? lifecycleWorkspace : workspaceResponse));
      }
      if (pathname.endsWith("/api/v1/workspaces")) {
        return Promise.resolve(
          Response.json({
            workspaces: [deletionAttempted ? lifecycleWorkspace : workspaceResponse],
          }),
        );
      }
      return Promise.resolve(Response.json({}));
    });
    vi.stubGlobal("fetch", fetchMock);

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("button", { name: "Delete" });
    await clickDeleteAndConfirm();

    expect(await screen.findByText(lifecycleMessage)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Force delete" })).toBeNull();
    expect(screen.queryByText("Workspace has uncommitted changes.")).toBeNull();
  });

  it("issues no delete until the confirmation is accepted, and none on cancel", async () => {
    // Delete removes a worktree whose unpushed commits go with it, from a
    // one-click strip button — so every entry point confirms first.
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    const fetchMock = vi.fn().mockImplementation((input: Request | URL | string) => {
      const pathname = fetchPath(input);
      if (pathname.endsWith("/workspaces/ws-1")) {
        return Promise.resolve(Response.json(workspaceResponse));
      }
      if (pathname.endsWith("/api/v1/workspaces")) {
        return Promise.resolve(Response.json({ workspaces: [workspaceResponse] }));
      }
      return Promise.resolve(Response.json({}));
    });
    vi.stubGlobal("fetch", fetchMock);
    window.history.pushState({}, "", "/terminal/ws-1");

    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    await screen.findByRole("button", { name: "Delete" });
    await fireEvent.click(screen.getByRole("button", { name: "Delete" }));

    await screen.findByRole("button", { name: "Delete workspace" });
    const deleteIssued = () =>
      fetchMock.mock.calls.some(([input]) => input instanceof Request && input.method === "DELETE");
    expect(deleteIssued()).toBe(false);

    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => {
      expect(screen.queryByRole("button", { name: "Delete workspace" })).toBeNull();
    });
    expect(deleteIssued()).toBe(false);
    expect(screen.getByRole("button", { name: "Delete" }).hasAttribute("disabled")).toBe(false);
  });

  it("drops a failed delete response after unmounting and remounting the workspace", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    const deleteRequest = deferred<Response>();
    const fetchMock = vi.fn().mockImplementation((input: Request | URL | string, init?: RequestInit) => {
      const url = input instanceof Request ? input.url : String(input);
      const method = init?.method ?? (input instanceof Request ? input.method : "GET");
      const { pathname } = new URL(url, "http://localhost");
      if (method === "DELETE" && pathname.endsWith("/workspaces/ws-1")) {
        return deleteRequest.promise;
      }
      if (pathname.endsWith("/workspaces/ws-1")) {
        return Promise.resolve(Response.json(workspaceResponse));
      }
      if (pathname.endsWith("/api/v1/workspaces")) {
        return Promise.resolve(Response.json({ workspaces: [workspaceResponse] }));
      }
      return Promise.resolve(Response.json({}));
    });
    vi.stubGlobal("fetch", fetchMock);
    window.history.pushState({}, "", "/terminal/ws-1");

    const firstVisit = render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("button", { name: "Delete" });
    await clickDeleteAndConfirm();
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([input]) => input instanceof Request && input.method === "DELETE")).toBe(true);
    });

    firstVisit.unmount();
    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });
    await screen.findByRole("button", { name: "Delete" });

    deleteRequest.resolve(Response.json({ detail: "Old workspace delete failed." }, { status: 500 }));
    await new Promise((resolve) => setTimeout(resolve, 0));

    expect(mocks.showFlash).not.toHaveBeenCalled();
  });

  it("surfaces uncertain delete feedback through the replacement workspace presenter", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    const deleteRequest = Promise.withResolvers<Response>();
    let readsFail = false;
    const fetchMock = vi.fn().mockImplementation((input: Request | URL | string, init?: RequestInit) => {
      const url = input instanceof Request ? input.url : String(input);
      const method = init?.method ?? (input instanceof Request ? input.method : "GET");
      const { pathname } = new URL(url, "http://localhost");
      if (method === "DELETE" && pathname.endsWith("/workspaces/ws-1")) {
        return deleteRequest.promise;
      }
      if (pathname.endsWith("/workspaces/ws-1")) {
        return readsFail
          ? Promise.reject(new TypeError("workspace read unavailable"))
          : Promise.resolve(Response.json(workspaceResponse));
      }
      if (pathname.endsWith("/api/v1/workspaces")) {
        return Promise.resolve(Response.json({ workspaces: [workspaceResponse] }));
      }
      return Promise.resolve(Response.json({}));
    });
    vi.stubGlobal("fetch", fetchMock);
    window.history.pushState({}, "", "/terminal/ws-1");

    const firstVisit = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await screen.findByRole("button", { name: "Delete" });
    await clickDeleteAndConfirm();
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([input]) => input instanceof Request && input.method === "DELETE")).toBe(true);
    });

    firstVisit.unmount();
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await screen.findByRole("button", { name: "Delete" });
    readsFail = true;
    deleteRequest.reject(new TypeError("delete response unavailable"));

    await waitFor(() => {
      expect(mocks.showFlash).toHaveBeenCalledWith(
        "Could not confirm whether the delete completed. Retry will check workspace state before sending anything.",
        { tone: "danger" },
      );
    });
  });

  it("surfaces uncertain delete feedback after switching away and returning to the workspace", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    const deleteRequest = Promise.withResolvers<Response>();
    const otherWorkspaceResponse = {
      ...workspaceResponse,
      id: "ws-2",
      item_number: 8,
      worktree_path: "/tmp/worktree-2",
    };
    let readsFail = false;
    const fetchMock = vi.fn().mockImplementation((input: Request | URL | string, init?: RequestInit) => {
      const url = input instanceof Request ? input.url : String(input);
      const method = init?.method ?? (input instanceof Request ? input.method : "GET");
      const { pathname } = new URL(url, "http://localhost");
      if (method === "DELETE" && pathname.endsWith("/workspaces/ws-1")) {
        return deleteRequest.promise;
      }
      if (pathname.endsWith("/workspaces/ws-1")) {
        return readsFail
          ? Promise.reject(new TypeError("workspace read unavailable"))
          : Promise.resolve(Response.json(workspaceResponse));
      }
      if (pathname.endsWith("/workspaces/ws-2")) {
        return Promise.resolve(Response.json(otherWorkspaceResponse));
      }
      if (pathname.endsWith("/api/v1/workspaces")) {
        return Promise.resolve(Response.json({ workspaces: [workspaceResponse, otherWorkspaceResponse] }));
      }
      return Promise.resolve(Response.json({}));
    });
    vi.stubGlobal("fetch", fetchMock);
    window.history.pushState({}, "", "/terminal/ws-1");

    const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await screen.findByRole("button", { name: "Delete" });
    await clickDeleteAndConfirm();
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([input]) => input instanceof Request && input.method === "DELETE")).toBe(true);
    });

    window.history.pushState({}, "", "/terminal/ws-2");
    await view.rerender({ workspaceId: "ws-2" });
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([input]) => fetchPath(input).endsWith("/workspaces/ws-2"))).toBe(true);
    });
    readsFail = true;
    deleteRequest.reject(new TypeError("delete response unavailable"));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(mocks.showFlash).not.toHaveBeenCalled();

    readsFail = false;
    window.history.pushState({}, "", "/terminal/ws-1");
    await view.rerender({ workspaceId: "ws-1" });

    await waitFor(() => {
      expect(mocks.showFlash).toHaveBeenCalledWith(
        "Could not confirm whether the delete completed. Retry will check workspace state before sending anything.",
        { tone: "danger" },
      );
    });
  });

  it("reports a successful delete even after switching to another workspace", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    const deleteRequest = deferred<Response>();
    const otherWorkspaceResponse = {
      ...workspaceResponse,
      id: "ws-2",
      item_number: 8,
      worktree_path: "/tmp/worktree-2",
    };
    const fetchMock = vi.fn().mockImplementation((input: Request | URL | string, init?: RequestInit) => {
      const url = input instanceof Request ? input.url : String(input);
      const method = init?.method ?? (input instanceof Request ? input.method : "GET");
      const { pathname } = new URL(url, "http://localhost");
      if (method === "DELETE" && pathname.endsWith("/workspaces/ws-1")) {
        return deleteRequest.promise;
      }
      if (pathname.endsWith("/workspaces/ws-1")) {
        return Promise.resolve(Response.json(workspaceResponse));
      }
      if (pathname.endsWith("/workspaces/ws-2")) {
        return Promise.resolve(Response.json(otherWorkspaceResponse));
      }
      if (pathname.endsWith("/api/v1/workspaces")) {
        return Promise.resolve(Response.json({ workspaces: [workspaceResponse, otherWorkspaceResponse] }));
      }
      return Promise.resolve(Response.json({}));
    });
    vi.stubGlobal("fetch", fetchMock);
    window.history.pushState({}, "", "/terminal/ws-1");

    const onWorkspaceDeleted = vi.fn();
    const view = render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        onWorkspaceDeleted,
      },
    });

    await screen.findByRole("button", { name: "Delete" });
    await clickDeleteAndConfirm();
    await waitFor(() => {
      expect(
        fetchMock.mock.calls.some(([input]) => {
          if (!(input instanceof Request)) return false;
          const { pathname } = new URL(input.url);
          return input.method === "DELETE" && pathname === "/api/v1/workspaces/ws-1";
        }),
      ).toBe(true);
    });

    // Switch to another workspace while the delete is still in flight.
    window.history.pushState({}, "", "/terminal/ws-2");
    await view.rerender({ workspaceId: "ws-2" });

    deleteRequest.resolve(new Response(null, { status: 204 }));

    // The server destroyed ws-1 regardless of the current selection:
    // inline claimants, tombstones, and route memory must still hear
    // about it, while navigation stays put on ws-2.
    await waitFor(() =>
      expect(onWorkspaceDeleted).toHaveBeenCalledWith("ws-1", undefined, {
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "widget",
        repoPath: "acme/widget",
        number: 7,
        itemType: "pull_request",
      }),
    );
    expect(window.location.pathname).toBe("/terminal/ws-2");
  });

  it("closes the force-delete prompt and keeps other workspaces usable until deletion completes", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    const forceDeleteRequest = deferred<Response>();
    const otherWorkspaceResponse = {
      ...workspaceResponse,
      id: "ws-2",
      item_number: 8,
      worktree_path: "/tmp/worktree-2",
    };
    const fetchMock = vi.fn().mockImplementation((input: Request | URL | string, init?: RequestInit) => {
      const url = input instanceof Request ? input.url : String(input);
      const method = init?.method ?? (input instanceof Request ? input.method : "GET");
      const { pathname, searchParams } = new URL(url, "http://localhost");
      if (method === "DELETE" && pathname.endsWith("/workspaces/ws-1")) {
        if (searchParams.get("force") === "true") {
          return forceDeleteRequest.promise;
        }
        return Promise.resolve(
          Response.json(
            {
              code: "worktreeDirty",
              detail: "Workspace has uncommitted changes.",
              status: 409,
            },
            { status: 409 },
          ),
        );
      }
      if (pathname.endsWith("/workspaces/ws-1")) {
        return Promise.resolve(Response.json(workspaceResponse));
      }
      if (pathname.endsWith("/workspaces/ws-2")) {
        return Promise.resolve(Response.json(otherWorkspaceResponse));
      }
      if (pathname.endsWith("/api/v1/workspaces")) {
        return Promise.resolve(Response.json({ workspaces: [workspaceResponse, otherWorkspaceResponse] }));
      }
      return Promise.resolve(Response.json({}));
    });
    vi.stubGlobal("fetch", fetchMock);
    window.history.pushState({}, "", "/terminal/ws-1");

    const onWorkspaceDeleted = vi.fn();
    const view = render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        onWorkspaceDeleted,
      },
    });

    await screen.findByRole("button", { name: "Delete" });
    await clickDeleteAndConfirm();

    // The 409 opens the force-delete confirmation; confirming issues the
    // forced DELETE that stays in flight while the user switches away.
    const forceButton = await screen.findByRole<HTMLButtonElement>("button", { name: "Force delete" });
    await waitFor(() => expect(forceButton.disabled).toBe(false));
    await fireEvent.click(forceButton);
    await waitFor(() => {
      expect(
        fetchMock.mock.calls.some(([input]) => {
          if (!(input instanceof Request)) return false;
          const { pathname, searchParams } = new URL(input.url);
          return (
            input.method === "DELETE" && pathname === "/api/v1/workspaces/ws-1" && searchParams.get("force") === "true"
          );
        }),
      ).toBe(true);
    });

    expect(screen.queryByRole("dialog", { name: "Force delete workspace?" })).toBeNull();
    expect(screen.getByRole<HTMLButtonElement>("button", { name: "Delete" }).disabled).toBe(true);

    window.history.pushState({}, "", "/terminal/ws-2");
    await view.rerender({ workspaceId: "ws-2" });
    await waitFor(() => {
      expect(screen.getByRole<HTMLButtonElement>("button", { name: "Delete" }).disabled).toBe(false);
    });

    forceDeleteRequest.resolve(new Response(null, { status: 204 }));

    await waitFor(() =>
      expect(onWorkspaceDeleted).toHaveBeenCalledWith("ws-1", undefined, {
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "widget",
        repoPath: "acme/widget",
        number: 7,
        itemType: "pull_request",
      }),
    );
    expect(window.location.pathname).toBe("/terminal/ws-2");
  });

  it("dismisses a local-commits delete prompt when switching workspaces", async () => {
    const otherWorkspaceResponse = {
      ...workspaceResponse,
      id: "ws-2",
      item_number: 8,
      git_head_ref: "feat/other",
      tmux_session: "forge-ws-2",
    };
    const fetchMock = vi.fn().mockImplementation((input: Request | URL | string, init?: RequestInit) => {
      const url = input instanceof Request ? input.url : String(input);
      const method = init?.method ?? (input instanceof Request ? input.method : "GET");
      const { pathname } = new URL(url, window.location.origin);
      if (pathname.endsWith("/workspaces/local-only-commits")) {
        return Promise.resolve(Response.json({ count: 0, checked_ids: ["ws-1"] }));
      }
      if (pathname.endsWith("/runtime")) {
        return Promise.resolve(Response.json({ launch_targets: [], sessions: [] }));
      }
      if (pathname.endsWith("/workspaces/ws-1") && method === "DELETE") {
        return Promise.resolve(
          Response.json(
            {
              code: "workspaceHasLocalCommits",
              detail: "workspace has 2 commits that exist nowhere else",
              status: 409,
              details: { commitCount: 2 },
            },
            { status: 409 },
          ),
        );
      }
      if (pathname.endsWith("/workspaces/ws-1")) {
        return Promise.resolve(Response.json(workspaceResponse));
      }
      if (pathname.endsWith("/workspaces/ws-2")) {
        return Promise.resolve(Response.json(otherWorkspaceResponse));
      }
      if (pathname.endsWith("/api/v1/workspaces")) {
        return Promise.resolve(Response.json({ workspaces: [workspaceResponse, otherWorkspaceResponse] }));
      }
      return Promise.resolve(Response.json({}));
    });
    vi.stubGlobal("fetch", fetchMock);
    window.history.pushState({}, "", "/terminal/ws-1");

    const view = render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("button", { name: "Delete" });
    await clickDeleteAndConfirm();

    expect(await screen.findByRole("dialog", { name: "Delete 2 commits?" })).toBeTruthy();

    window.history.pushState({}, "", "/terminal/ws-2");
    await view.rerender({ workspaceId: "ws-2" });

    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Delete 2 commits?" })).toBeNull());
  });

  it("disables active workflow terminal input while the selected workspace is deleting", async () => {
    const deleteRequest = deferred<Response>();
    const fetchMock = vi.fn().mockImplementation((input: Request | URL | string, init?: RequestInit) => {
      const url = input instanceof Request ? input.url : String(input);
      const method = init?.method ?? (input instanceof Request ? input.method : "GET");
      const { pathname } = new URL(url, "http://localhost");
      if (method === "DELETE" && pathname.endsWith("/workspaces/ws-1")) {
        return deleteRequest.promise;
      }
      if (pathname.endsWith("/workspaces/ws-1")) {
        return Promise.resolve(Response.json(workspaceResponse));
      }
      if (pathname.endsWith("/api/v1/workspaces")) {
        return Promise.resolve(Response.json({ workspaces: [workspaceResponse] }));
      }
      return Promise.resolve(Response.json({}));
    });
    vi.stubGlobal("fetch", fetchMock);
    vi.stubGlobal(
      "confirm",
      vi.fn(() => true),
    );
    window.history.pushState({}, "", "/terminal/ws-1");

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("tab", { name: /Helper/ });
    await waitFor(() => expect(mocks.mockTerminalInstances.length).toBeGreaterThanOrEqual(1));
    expect(mocks.mockTerminalInstances.some((terminal) => terminal.options.disableStdin === true)).toBe(false);
    const terminalDataHandler = mocks.mockOnData.mock.calls.at(-1)?.[0] as ((data: string) => void) | undefined;
    expect(terminalDataHandler).toBeTypeOf("function");

    await clickDeleteAndConfirm();
    await waitFor(() => {
      expect(
        fetchMock.mock.calls.some(([input]) => {
          if (!(input instanceof Request)) return false;
          const { pathname } = new URL(input.url);
          return input.method === "DELETE" && pathname === "/api/v1/workspaces/ws-1";
        }),
      ).toBe(true);
    });
    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Delete" }).hasAttribute("disabled")).toBe(true);
    });
    sockets.forEach((socket) => socket.send.mockClear());
    terminalDataHandler?.("echo blocked");
    expect(sockets.every((socket) => socket.send.mock.calls.length === 0)).toBe(true);

    deleteRequest.resolve(new Response(null, { status: 204 }));
    await waitFor(() => expect(window.location.pathname).toBe("/workspaces"));
  });
  it("launches an explicitly queued target without a confirmation modal", async () => {
    const admission = deferred<ReturnType<typeof runtimeWithCodexTarget>>();
    const launched = deferred<typeof runningSession>();
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    mocks.getWorkspaceRuntime.mockReturnValueOnce(admission.promise).mockReturnValue(new Promise(() => {}));
    mocks.launchWorkspaceSession.mockReturnValue(launched.promise);

    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(1));
    expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
    admission.resolve(runtimeWithCodexTarget());

    await waitFor(() => {
      expect(mocks.launchWorkspaceSession).toHaveBeenCalledWith("ws-1", "codex", {
        hostKey: undefined,
        region: "workflow",
      });
    });
    expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(1);
    launched.resolve(runningSession);
    expect(
      screen.queryByRole("dialog", {
        name: /Launch default agent/,
      }),
    ).toBeNull();
  });

  it("shows ACP launch progress and opens chat before a held detail or runtime refresh", async () => {
    const events = installEventSourceRecorder();
    const setupPolling: Array<{ callback: () => void; delay: number | undefined }> = [];
    capturePollingIntervals(setupPolling);
    const detailRefresh = deferred<Response>();
    const admission = deferred<ReturnType<typeof runtimeWithCodexTarget>>();
    const acpSession = { ...runningSession, kind: "acp", target_key: "codex", label: "Codex" } satisfies RuntimeSession;
    const launchRequest = deferred<typeof acpSession>();
    let details = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: Request | URL | string) => {
        const url = input instanceof Request ? input.url : String(input);
        if (new URL(url, "http://localhost").pathname.endsWith("/workspaces/ws-1")) {
          details += 1;
          return details === 1 ? Response.json({ ...workspaceResponse, status: "creating" }) : detailRefresh.promise;
        }
        return Response.json({ workspaces: [] });
      }),
    );
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    mocks.getWorkspaceRuntime.mockReturnValueOnce(admission.promise).mockReturnValue(new Promise(() => {}));
    mocks.launchWorkspaceSession.mockReturnValue(launchRequest.promise);
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await waitFor(() => expect(setupPolling.some((timer) => timer.delay === 3000)).toBe(true));
    await waitFor(() => expect(latestWorkspaceEventListeners(events).workspace_status).toBeTypeOf("function"));
    expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
    expect(screen.getByText("Preparing worktree...")).toBeTruthy();
    latestWorkspaceEventListeners(events).workspace_status?.(
      new MessageEvent("workspace_status", { data: JSON.stringify({ id: "ws-1", status: "ready" }) }),
    );
    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(1));
    const acpRuntime = runtimeWithCodexTarget();
    admission.resolve({
      ...acpRuntime,
      launch_targets: acpRuntime.launch_targets.map((target) => ({ ...target, kind: "acp" })),
    });
    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1));
    expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("status", { name: "Launching Codex..." })).toBeTruthy();
    launchRequest.resolve(acpSession);
    expect(await screen.findByRole("textbox", { name: "Message agent" })).toBeTruthy();
    expect(screen.queryByText("Launching Codex...")).toBeNull();
  });

  it("reads a workspace that failed setup again once a quick action launch in it ends, until setup finishes", async () => {
    const polls: Array<{ callback: () => void; delay: number | undefined }> = [];
    capturePollingIntervals(polls);
    const statuses = ["error", "creating", "ready"];
    let details = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: Request | URL | string) => {
        const url = input instanceof Request ? input.url : String(input);
        const path = new URL(url, "http://localhost").pathname;
        if (path.endsWith("/workspaces/ws-1")) {
          details += 1;
          return Response.json({ ...workspaceResponse, status: statuses[details - 1] ?? "ready" });
        }
        return Response.json({ workspaces: [] });
      }),
    );
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await screen.findByRole("button", { name: "Retry" });
    expect(details).toBe(1);

    // The launch's agent started but its prompt was not delivered, so the
    // launch ends without a session.
    quickActionLaunches.set("ws-1", { targetKey: "helper" });
    await tick();
    expect(details).toBe(1);
    quickActionLaunches.delete("ws-1");
    await waitFor(() => expect(details).toBe(2));
    expect(await screen.findByText("Setting up workspace...")).toBeTruthy();
    await waitFor(() => expect(polls).toHaveLength(1));
    polls[0]?.callback();
    await waitFor(() => expect(details).toBe(3));
    await waitFor(() => expect(screen.queryByText("Setting up workspace...")).toBeNull());
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
  });

  it("reads the workspace again after its first read when a quick action launch ended before that read", async () => {
    capturePollingIntervals([]);
    const firstRead = deferred<Response>();
    let details = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: Request | URL | string) => {
        const url = input instanceof Request ? input.url : String(input);
        const path = new URL(url, "http://localhost").pathname;
        if (path.endsWith("/workspaces/ws-1")) {
          details += 1;
          return details === 1 ? firstRead.promise : Response.json({ ...workspaceResponse, status: "ready" });
        }
        return Response.json({ workspaces: [] });
      }),
    );
    quickActionLaunches.set("ws-1", { targetKey: "helper" });
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await waitFor(() => expect(details).toBe(1));
    quickActionLaunches.delete("ws-1");
    await tick();
    expect(details).toBe(1);

    firstRead.resolve(Response.json({ ...workspaceResponse, status: "error" }));
    await waitFor(() => expect(details).toBe(2));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Retry" })).toBeNull());
  });

  it.each(["creating", "deleting"])("handles delayed %s details after retry reaches ready", async (status) => {
    const events = installEventSourceRecorder();
    const oldDetail = deferred<Response>();
    const freshDetail = deferred<Response>();
    const admission = deferred<ReturnType<typeof runtimeWithCodexTarget>>();
    capturePollingIntervals([]);
    let details = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: Request | URL | string) => {
        const url = input instanceof Request ? input.url : String(input);
        const path = new URL(url, "http://localhost").pathname;
        if (path.endsWith("/workspaces/ws-1/retry")) return Response.json({ ...workspaceResponse, status: "creating" });
        if (path.endsWith("/workspaces/ws-1")) {
          details += 1;
          if (details === 1) return Response.json({ ...workspaceResponse, status: "error" });
          return details === 2 ? oldDetail.promise : freshDetail.promise;
        }
        return Response.json({ workspaces: [] });
      }),
    );
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    mocks.getWorkspaceRuntime.mockReturnValue(admission.promise);
    mocks.launchWorkspaceSession.mockReturnValue(new Promise(() => {}));
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await fireEvent.click(await screen.findByRole("button", { name: "Retry" }));
    await waitFor(() => expect(details).toBe(2));
    expect(await screen.findByText("Setting up workspace...")).toBeTruthy();
    latestWorkspaceEventListeners(events).workspace_status?.(
      new MessageEvent("workspace_status", {
        data: JSON.stringify({ id: "ws-1", status: "ready" }),
      }),
    );
    await waitFor(() => expect(details).toBe(3));
    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledOnce());
    freshDetail.resolve(Response.json({ ...workspaceResponse, git_head_ref: "feature/fresh-response" }));
    await screen.findAllByText("feature/fresh-response");
    oldDetail.resolve(Response.json({ ...workspaceResponse, status }));
    await new Promise((resolve) => setTimeout(resolve, 0));
    if (status === "deleting") {
      await screen.findByText("Deleting workspace...");
      expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
      return;
    }
    admission.resolve(runtimeWithCodexTarget());
    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledOnce());
    expect(screen.queryByText("Setting up workspace...")).toBeNull();
    expect(screen.getAllByText("feature/fresh-response").length).toBeGreaterThan(0);
  });

  it("retries failed queued admission through the next fresh runtime poll", async () => {
    const polls: Array<{ callback: () => void; delay: number | undefined }> = [];
    capturePollingIntervals(polls);
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    mocks.getWorkspaceRuntime
      .mockRejectedValueOnce(new Error("admission unavailable"))
      .mockResolvedValue(runtimeWithCodexTarget());
    mocks.launchWorkspaceSession.mockReturnValue(new Promise(() => {}));
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await screen.findByText("admission unavailable");
    expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
    expect(pendingWorkspaceLaunch("ws-1", undefined)?.phase).toBe("queued");
    await waitFor(() => expect(polls).toHaveLength(1));
    polls[0]!.callback();
    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1));
    expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(2);
  });

  it("routes an agent session wheel gesture through the workspace terminal", async () => {
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(true, [runningSession]));

    const { container } = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    await waitFor(() => expect(sockets.length).toBeGreaterThan(0));
    const socket = sockets.find((candidate) => candidate.url.includes(runningSession.key));
    expect(socket).toBeDefined();
    socket!.send.mockClear();
    const terminalContainer = container.querySelector(".terminal-container");
    expect(terminalContainer).not.toBeNull();

    const defaultAllowed = terminalContainer!.dispatchEvent(
      new WheelEvent("wheel", { bubbles: true, cancelable: true, deltaY: -120 }),
    );

    expect(defaultAllowed).toBe(false);
    await waitFor(() => expect(socket!.send).toHaveBeenCalled());
    const payload = socket!.send.mock.calls.at(-1)?.[0];
    expect(new TextDecoder().decode(payload)).toBe("\x1b[A");
  });

  it("shows the selected launch until its session is ready instead of Session launcher", async () => {
    const launchRequest = deferred<typeof runningSession>();
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget());
    mocks.launchWorkspaceSession.mockReturnValue(launchRequest.promise);

    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1));
    expect(screen.queryByRole("region", { name: "Session launcher" })).toBeNull();
    expect(screen.getByRole("status", { name: "Launching Codex..." })).toBeTruthy();

    const runtimeRefresh = deferred<ReturnType<typeof runtimeWithCodexTarget>>();
    mocks.getWorkspaceRuntime.mockReturnValue(runtimeRefresh.promise);
    launchRequest.resolve(runningSession);

    const sessionTab = await screen.findByRole("tab", { name: /Helper/ });
    expect(sessionTab.getAttribute("aria-selected")).toBe("true");
    expect(screen.queryByText("Launching Codex...")).toBeNull();
    runtimeRefresh.resolve(runtimeWithCodexTarget(true, [runningSession]));
  });

  it("returns to Session launcher when an explicit launch fails", async () => {
    const launchRequest = deferred<void>();
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget());
    mocks.launchWorkspaceSession.mockImplementation(async () => {
      await launchRequest.promise;
      throw new Error("Codex could not start");
    });

    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    await screen.findByRole("status", { name: "Launching Codex..." });
    launchRequest.resolve();

    expect(await screen.findByRole("region", { name: "Session launcher" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Codex" }).hasAttribute("disabled")).toBe(false);
    expect(mocks.showFlash).toHaveBeenCalledWith("Codex could not start", { tone: "danger" });
  });

  it("keeps the empty-workspace launcher closed while an explicit launch starts", async () => {
    const launchRequest = deferred<typeof runningSession>();
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget());
    mocks.launchWorkspaceSession.mockReturnValue(launchRequest.promise);
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", paneSurface: "prs" as const },
    });

    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1));
    expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();
    expect(screen.getByRole("status", { name: "Launching Codex..." })).toBeTruthy();
  });

  it("launches an agent picked in the detail header while the workspace loads, beside its running sessions", async () => {
    const metadata = deferred<Response>();
    const fallback = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation((input, init) => {
      const request = input instanceof Request ? input : new Request(input, init);
      if (new URL(request.url).pathname.endsWith("/workspaces/ws-1")) return metadata.promise;
      return fallback(input, init);
    });
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(true, [runningSession]));
    mocks.launchWorkspaceSession.mockResolvedValue({
      ...runningSession,
      key: "ws-1:codex",
      target_key: "codex",
      label: "Codex",
    });
    claimForPrs();
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });

    getInlineWorkspaceController("prs").launchSession("codex");
    expect(pendingWorkspaceLaunch("ws-1", undefined)).toMatchObject({ phase: "queued", targetKey: "codex" });
    metadata.resolve(Response.json(workspaceResponse));

    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledWith("ws-1", "codex", expect.anything()));
  });

  it.each([
    ["right", "horizontal", "after"],
    ["left", "horizontal", "before"],
    ["top", "vertical", "before"],
  ] as const)(
    "opens a session launched from the detail header %s of the detail when placement asks for it",
    async (placement, direction, side) => {
      mocks.detailSessionPlacement = placement;
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(true, [runningSession]));
      mocks.launchWorkspaceSession.mockResolvedValue({
        ...runningSession,
        key: "ws-1:codex",
        target_key: "codex",
        label: "Codex",
      });
      claimForPrs();
      noteWorkspacePaneRendered("prs");
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });
      await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());

      getInlineWorkspaceController("prs").launchSession("codex");

      const layout = getPaneLayoutStore("prs");
      const newPane = sessionPaneKey("ws-1", undefined, "ws-1:codex");
      await waitFor(() => expect(layout.hasTab(newPane)).toBe(true));
      const tree = layout.renderTree(["conversation", "files", "kata", "workspace", newPane]);
      const parent = splitHoldingLeaf(tree, layout.leafIDForTab(newPane)!);
      expect(parent?.direction).toBe(direction);
      const [newSide, detailSide] =
        side === "after" ? [parent?.second, parent?.first] : [parent?.first, parent?.second];
      expect(newSide).toMatchObject({ type: "leaf", tabs: [newPane] });
      expect(detailSide).toMatchObject({ type: "leaf", tabs: expect.arrayContaining(["conversation"]) });
    },
  );

  it("opens a session launched from the detail header as a tab beside the detail when placement asks for the same pane", async () => {
    mocks.detailSessionPlacement = "tab";
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(true, [runningSession]));
    mocks.launchWorkspaceSession.mockResolvedValue({
      ...runningSession,
      key: "ws-1:codex",
      target_key: "codex",
      label: "Codex",
    });
    claimForPrs();
    noteWorkspacePaneRendered("prs");
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });
    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());

    getInlineWorkspaceController("prs").launchSession("codex");

    const layout = getPaneLayoutStore("prs");
    const newPane = sessionPaneKey("ws-1", undefined, "ws-1:codex");
    await waitFor(() => expect(layout.leafIDForTab(newPane)).toBe(layout.leafIDForTab("conversation")));
    expect(layout.isTabActive(newPane)).toBe(true);
  });

  it("keeps a header launch in the workspace pane when its detail destination leaves the screen mid-launch", async () => {
    mocks.detailSessionPlacement = "right";
    const launchRequest = deferred<typeof runningSession>();
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(true, [runningSession]));
    mocks.launchWorkspaceSession.mockReturnValue(launchRequest.promise);
    claimForPrs();
    noteWorkspacePaneRendered("prs");
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });
    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
    const controller = getInlineWorkspaceController("prs");

    controller.launchSession("codex");
    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1));
    // The window narrowed to the single-strip layout while the agent started.
    getPaneLayoutStore("prs").notePaneRender({
      activeInputTabKey: "workspace",
      editableTabs: ["conversation", "workspace"],
      onScreenTabs: ["workspace"],
      flattened: true,
      soloChromeTabs: [],
    });
    launchRequest.resolve({ ...runningSession, key: "ws-1:codex", target_key: "codex", label: "Codex" });

    await waitFor(() => expect(controller.sessionLaunching()).toBe(false));
    expect(getPaneLayoutStore("prs").hasTab(sessionPaneKey("ws-1", undefined, "ws-1:codex"))).toBe(false);
  });

  it("shows the workspace pane when a pane maximized mid-launch covers a header launch's destination", async () => {
    mocks.detailSessionPlacement = "right";
    const launchRequest = deferred<typeof runningSession>();
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(true, [runningSession]));
    mocks.launchWorkspaceSession.mockReturnValue(launchRequest.promise);
    claimForPrs();
    const layout = getPaneLayoutStore("prs");
    layout.splitTab("files", layout.leafIDForTab("conversation")!, "horizontal", "before");
    layout.notePaneRender({
      activeInputTabKey: "conversation",
      editableTabs: ["files", "conversation", "workspace"],
      onScreenTabs: ["files", "conversation", "workspace"],
      flattened: false,
      soloChromeTabs: [],
    });
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });
    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
    const controller = getInlineWorkspaceController("prs");

    controller.launchSession("codex");
    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1));
    const filesLeaf = layout.leafIDForTab("files")!;
    layout.toggleZoom(filesLeaf);
    layout.notePaneRender({
      activeInputTabKey: "files",
      editableTabs: ["files"],
      onScreenTabs: ["files"],
      flattened: false,
      soloChromeTabs: [],
    });
    launchRequest.resolve({ ...runningSession, key: "ws-1:codex", target_key: "codex", label: "Codex" });

    await waitFor(() => expect(controller.sessionLaunching()).toBe(false));
    expect(layout.hasTab(sessionPaneKey("ws-1", undefined, "ws-1:codex"))).toBe(false);
    expect(layout.zoomedLeafID()).toBeNull();
    expect(layout.isTabActive("workspace")).toBe(true);
  });

  it("keeps a session launched from the detail header in the workspace pane when placement is bottom", async () => {
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(true, [runningSession]));
    mocks.launchWorkspaceSession.mockResolvedValue({
      ...runningSession,
      key: "ws-1:codex",
      target_key: "codex",
      label: "Codex",
    });
    claimForPrs();
    noteWorkspacePaneRendered("prs");
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });
    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
    const controller = getInlineWorkspaceController("prs");

    controller.launchSession("codex");

    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(controller.sessionLaunching()).toBe(false));
    expect(getPaneLayoutStore("prs").hasTab(sessionPaneKey("ws-1", undefined, "ws-1:codex"))).toBe(false);
  });

  it("keeps a queued launch waiting while another launch starts during its admission read", async () => {
    const ready = runtimeWithCodexTarget(true, [runningSession]);
    mocks.getWorkspaceRuntime.mockResolvedValue(ready);
    const competing = deferred<typeof runningSession>();
    const launched = { ...runningSession, key: "ws-1:codex", target_key: "codex", label: "Codex" };
    mocks.launchWorkspaceSession.mockReturnValueOnce(competing.promise).mockResolvedValue(launched);
    claimForPrs();
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });
    await waitFor(() => expect(document.querySelector(".sole-embedded-session")).not.toBeNull());

    const admission = deferred<typeof ready>();
    mocks.getWorkspaceRuntime.mockReturnValueOnce(admission.promise);
    const reads = mocks.getWorkspaceRuntime.mock.calls.length;
    queueWorkspaceLaunch("ws-1", "codex", undefined, "existing");
    await waitFor(() => expect(mocks.getWorkspaceRuntime.mock.calls.length).toBeGreaterThan(reads));
    getInlineWorkspaceController("prs").launchSession("codex");
    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1));

    admission.resolve(ready);
    await waitFor(() => expect(mocks.getWorkspaceRuntime.mock.calls.length).toBeGreaterThan(reads + 1));
    expect(pendingWorkspaceLaunch("ws-1", undefined)?.phase).toBe("queued");

    competing.resolve(launched);
    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(2));
  });

  it("tells the detail header a session is starting until its launch settles", async () => {
    const launchRequest = deferred<typeof runningSession>();
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(true, [runningSession]));
    mocks.launchWorkspaceSession.mockReturnValue(launchRequest.promise);
    claimForPrs();
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });
    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
    const controller = getInlineWorkspaceController("prs");
    expect(controller.sessionLaunching()).toBe(false);

    controller.launchSession("codex");
    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1));
    expect(controller.sessionLaunching()).toBe(true);

    launchRequest.resolve({ ...runningSession, key: "ws-1:codex", target_key: "codex", label: "Codex" });
    await waitFor(() => expect(controller.sessionLaunching()).toBe(false));
  });

  it("keeps an accepted create-and-launch intent across an empty refresh and remount", async () => {
    const eventSources = installEventSourceRecorder();
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget());
    mocks.launchWorkspaceSession.mockResolvedValue(runningSession);
    claimForPrs();

    const firstView = render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", paneSurface: "prs" as const },
    });

    await waitFor(() => {
      expect(pendingWorkspaceLaunch("ws-1", undefined)).toMatchObject({
        phase: "awaiting_session",
        sessionKey: runningSession.key,
      });
    });
    expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();

    firstView.unmount();
    render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", paneSurface: "prs" as const },
    });
    await waitFor(() => expect(mocks.getWorkspaceRuntime.mock.calls.length).toBeGreaterThanOrEqual(3));
    expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();

    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(true, [runningSession]));
    await waitFor(() => {
      expect(eventSources.length).toBeGreaterThanOrEqual(2);
      expect(latestWorkspaceEventListeners(eventSources)["reconnect.stale"]).toBeTypeOf("function");
    });
    latestWorkspaceEventListeners(eventSources)["reconnect.stale"]?.();

    await waitFor(() => expect(pendingWorkspaceLaunch("ws-1", undefined)).toBeNull());
    await waitFor(() => expect(document.querySelector(".sole-embedded-session")).not.toBeNull());
    expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1);
  });

  it("continues accepted-launch reconciliation after the initiating view unmounts", async () => {
    const launchRequest = deferred<typeof runningSession>();
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget());
    mocks.launchWorkspaceSession.mockReturnValue(launchRequest.promise);
    claimForPrs();

    const firstView = render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", paneSurface: "prs" as const },
    });
    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1));

    vi.useFakeTimers();
    try {
      launchRequest.resolve(runningSession);
      await vi.advanceTimersByTimeAsync(0);
      expect(pendingWorkspaceLaunch("ws-1", undefined)).toMatchObject({
        phase: "awaiting_session",
        sessionKey: runningSession.key,
      });

      firstView.unmount();
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(true, [runningSession]));
      await vi.advanceTimersByTimeAsync(500);

      expect(pendingWorkspaceLaunch("ws-1", undefined)).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("keeps the accepted-launch deadline active across transient runtime read failures", async () => {
    const launchRequest = deferred<typeof runningSession>();
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget());
    mocks.launchWorkspaceSession.mockReturnValue(launchRequest.promise);
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", paneSurface: "prs" as const },
    });
    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1));

    vi.useFakeTimers();
    try {
      mocks.getWorkspaceRuntime
        .mockRejectedValueOnce(new TypeError("runtime temporarily unavailable"))
        .mockResolvedValue(runtimeWithCodexTarget());
      launchRequest.resolve(runningSession);
      await vi.advanceTimersByTimeAsync(15_000);

      expect(pendingWorkspaceLaunch("ws-1", undefined)).toBeNull();
      expect(mocks.showFlash).toHaveBeenCalledWith("Codex launched, but its session did not become available", {
        tone: "danger",
      });
    } finally {
      vi.useRealTimers();
    }
  });

  it("settles an accepted launch that never appears after the reconciliation window", async () => {
    const launchRequest = deferred<typeof runningSession>();
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget());
    mocks.launchWorkspaceSession.mockReturnValue(launchRequest.promise);
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", paneSurface: "prs" as const },
    });

    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1));
    vi.useFakeTimers();
    try {
      launchRequest.resolve(runningSession);
      await vi.advanceTimersByTimeAsync(0);
      expect(pendingWorkspaceLaunch("ws-1", undefined)).toMatchObject({ phase: "awaiting_session" });

      await vi.advanceTimersByTimeAsync(15_000);
      expect(pendingWorkspaceLaunch("ws-1", undefined)).toBeNull();
      expect(mocks.showFlash).toHaveBeenCalledWith("Codex launched, but its session did not become available", {
        tone: "danger",
      });
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not apply a local launch intent to a same-ID fleet workspace", async () => {
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: Request | URL | string) => {
        const path = fetchPath(input);
        if (path.endsWith("/fleet/hosts/member/workspaces/ws-1")) {
          return Promise.resolve(Response.json({ ...workspaceResponse, fleet_host_key: "member" }));
        }
        if (path.endsWith("/api/v1/workspaces")) {
          return Promise.resolve(Response.json({ workspaces: [] }));
        }
        return Promise.resolve(Response.json({}));
      }),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget());

    render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", workspaceHostKey: "member", paneSurface: "prs" as const },
    });

    expect(await screen.findByRole("dialog", { name: "Launch a session" })).toBeTruthy();
    expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
    expect(pendingWorkspaceLaunch("ws-1", undefined)?.targetKey).toBe("codex");
  });

  it.each([false, true])(
    "keeps the automatic launcher closed for a devbox quick action (quick action: %s)",
    async (withQuickAction) => {
      const handoff = deferred<Response>();
      const originalFetch = globalThis.fetch;
      vi.stubGlobal(
        "fetch",
        vi.fn().mockImplementation((input: Request | URL | string, init?: RequestInit) => {
          const path = fetchPath(input);
          if (path.endsWith("/devboxes/box-1/workspaces/ws-1/runtime/agent-handoffs")) return handoff.promise;
          if (path.endsWith("/devboxes/box-1/workspaces/ws-1/runtime")) {
            return Promise.resolve(Response.json(runtimeWithLaunchTargetsOnly()));
          }
          if (path.endsWith("/devboxes/box-1/workspaces/ws-1")) {
            return Promise.resolve(Response.json(workspaceResponse));
          }
          if (path.endsWith("/api/v1/workspaces")) return Promise.resolve(Response.json({ workspaces: [] }));
          if (path.includes("/devboxes/")) return Promise.resolve(Response.json({}));
          return originalFetch(input, init);
        }),
      );
      if (withQuickAction) {
        runWorkspaceQuickAction(
          mocks.runtime,
          "ws-1",
          "pull_request",
          { label: "Review", agent: "helper", prompt: "Review this change" },
          "devbox:box-1",
        );
      }
      claimForPrs();
      render(WorkspaceTerminalView, {
        props: { workspaceId: "ws-1", workspaceHostKey: "devbox:box-1", paneSurface: "prs" as const },
      });

      if (!withQuickAction) {
        expect(await screen.findByRole("dialog", { name: "Launch a session" })).toBeTruthy();
        return;
      }
      await screen.findByRole("region", { name: "Workflow panes" });
      await waitFor(() => expect(screen.queryByText("Loading workspace runtime...")).toBeNull());
      flushSync();
      expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();
      handoff.resolve(Response.json({ title: "Launch failed", status: 400 }, { status: 400 }));
    },
  );

  it("publishes an accepted launch for its workspace after navigating during launch", async () => {
    const launchRequest = deferred<typeof runningSession>();
    const workspaceB = { ...workspaceResponse, id: "ws-2", status: "provisioning" };
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: Request | URL | string) => {
        const path = fetchPath(input);
        if (path.endsWith("/workspaces/ws-1")) return Promise.resolve(Response.json(workspaceResponse));
        if (path.endsWith("/workspaces/ws-2")) return Promise.resolve(Response.json(workspaceB));
        if (path.endsWith("/api/v1/workspaces")) {
          return Promise.resolve(Response.json({ workspaces: [workspaceResponse, workspaceB] }));
        }
        return Promise.resolve(Response.json({}));
      }),
    );
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget());
    mocks.launchWorkspaceSession.mockReturnValue(launchRequest.promise);

    const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledWith("ws-1", "codex", expect.anything()));

    await view.rerender({ workspaceId: "ws-2" });
    await screen.findByText("Setting up workspace...");
    queueWorkspaceLaunch("ws-2", "codex", undefined);
    launchRequest.resolve(runningSession);

    await waitFor(() => {
      expect(pendingWorkspaceLaunch("ws-1", undefined)).toMatchObject({
        phase: "awaiting_session",
        sessionKey: runningSession.key,
      });
    });
    expect(pendingWorkspaceLaunch("ws-2", undefined)?.targetKey).toBe("codex");
  });

  it("selects an accepted launch after navigating away and back before settlement", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    const launchRequest = deferred<typeof runningSession>();
    const workspaceAReload = deferred<Response>();
    const runtimeReload = Promise.withResolvers<ReturnType<typeof runtimeWithCodexTarget>>();
    const workspaceB = { ...workspaceResponse, id: "ws-2", git_head_ref: "feature/two" };
    let holdWorkspaceA = false;
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: Request | URL | string) => {
        const path = fetchPath(input);
        if (path.endsWith("/workspaces/ws-1")) {
          return holdWorkspaceA ? workspaceAReload.promise : Promise.resolve(Response.json(workspaceResponse));
        }
        if (path.endsWith("/workspaces/ws-2")) return Promise.resolve(Response.json(workspaceB));
        if (path.endsWith("/api/v1/workspaces")) {
          return Promise.resolve(Response.json({ workspaces: [workspaceResponse, workspaceB] }));
        }
        return Promise.resolve(Response.json({}));
      }),
    );
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget());
    mocks.launchWorkspaceSession.mockReturnValue(launchRequest.promise);

    const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledWith("ws-1", "codex", expect.anything()));

    await view.rerender({ workspaceId: "ws-2" });
    await waitFor(() => expect(document.querySelector(".header-branch")?.textContent).toBe("feature/two"));

    holdWorkspaceA = true;
    mocks.getWorkspaceRuntime.mockClear();
    mocks.getWorkspaceRuntime.mockReturnValue(runtimeReload.promise);
    await view.rerender({ workspaceId: "ws-1" });
    await waitFor(() => expect(document.querySelector(".header-branch")?.textContent).toBe("feature/session-exit"));
    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledWith("ws-1", undefined));

    launchRequest.resolve(runningSession);
    await new Promise((resolve) => setTimeout(resolve, 0));
    workspaceAReload.resolve(Response.json(workspaceResponse));

    const sessionTab = await screen.findByRole("tab", { name: /Helper/ });
    expect(sessionTab.getAttribute("aria-selected")).toBe("true");
    await waitFor(() => expect(sockets.some((socket) => socket.url.includes(runningSession.key))).toBe(true));

    runtimeReload.reject(new Error("runtime unavailable"));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(sessionTab.getAttribute("aria-selected")).toBe("true");
    expect(mocks.showFlash).not.toHaveBeenCalled();
  });

  it("waits for fresh runtime before consuming a queued launch on a cached revisit", async () => {
    serveAnyWorkspace();
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(false));
    const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await screen.findByRole("button", { name: "Workspace info" });
    await view.rerender({ workspaceId: "ws-2" });
    await screen.findByRole("button", { name: "Workspace info" });

    const freshRuntime = deferred<ReturnType<typeof runtimeWithCodexTarget>>();
    mocks.getWorkspaceRuntime.mockReturnValue(freshRuntime.promise);
    mocks.launchWorkspaceSession.mockResolvedValue(runningSession);
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    await view.rerender({ workspaceId: "ws-1" });
    await screen.findByRole("status", { name: "Launching Codex..." });
    expect(pendingWorkspaceLaunch("ws-1", undefined)?.targetKey).toBe("codex");
    expect(mocks.showFlash).not.toHaveBeenCalled();

    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(true, [runningSession]));
    freshRuntime.resolve(runtimeWithCodexTarget());
    const tab = await screen.findByRole("tab", { name: /Helper/ });
    expect(tab.getAttribute("aria-selected")).toBe("true");
  });

  it("reads fresh admission when intent is queued after an already-ready workspace renders", async () => {
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(false));
    mocks.launchWorkspaceSession.mockReturnValue(new Promise(() => {}));
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await screen.findByRole("button", { name: "Workspace info" });
    const admission = deferred<ReturnType<typeof runtimeWithCodexTarget>>();
    mocks.getWorkspaceRuntime.mockReturnValue(admission.promise);
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(2));
    expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
    expect(mocks.showFlash).not.toHaveBeenCalled();
    admission.resolve(runtimeWithCodexTarget());
    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1));
    expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(2);
  });

  it("allows an explicit fork-workspace launch", async () => {
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget());
    mocks.launchWorkspaceSession.mockResolvedValue(runningSession);
    const forkWorkspaceResponse = { ...workspaceResponse, mr_head_repo_kind: "fork" };
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: Request | URL | string) => {
        const url = input instanceof Request ? input.url : String(input);
        const { pathname } = new URL(url, "http://localhost");
        if (pathname.endsWith("/workspaces/ws-1")) {
          return Promise.resolve(Response.json(forkWorkspaceResponse));
        }
        if (pathname.endsWith("/api/v1/workspaces")) {
          return Promise.resolve(Response.json({ workspaces: [forkWorkspaceResponse] }));
        }
        return Promise.resolve(Response.json({}));
      }),
    );

    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalled());
    expect(mocks.launchWorkspaceSession.mock.calls[0]?.[2]).toEqual({
      hostKey: undefined,
      region: "workflow",
    });
  });

  it.each([undefined, "prs"] as const)("launches into the clicked workflow split on %s", async (paneSurface) => {
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      persistedTwoSessionWorkflowLayout("ws-1:helper", "ws-1:reviewer"),
    );
    const sessions = [runningSession, reviewerSession];
    const launched = { ...runningSession, key: "ws-1:codex", target_key: "codex", label: "Codex" };
    const pending = deferred<typeof launched>();
    mocks.getWorkspaceRuntime.mockImplementation(async () => runtimeWithCodexTarget(true, sessions));
    mocks.launchWorkspaceSession.mockReturnValue(pending.promise);
    if (paneSurface) claimForPrs();
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface } });

    const reviewer = await screen.findByRole("tab", { name: /Reviewer/ });
    const targetStrip = reviewer.closest<HTMLElement>('[role="tablist"]')!;
    await fireEvent.click(within(targetStrip).getByRole("button", { name: "Launch" }));
    await fireEvent.click(
      within(screen.getByRole("dialog", { name: "Run configurations" })).getByRole("button", { name: "Codex" }),
    );
    // Focus may move while the server starts the session; placement still belongs to the clicked split.
    await fireEvent.click(screen.getByRole("tab", { name: /Helper/ }));
    sessions.push(launched);
    pending.resolve(launched);

    await waitFor(() => {
      expect(within(targetStrip).getByRole("tab", { name: /Codex/ }).getAttribute("aria-selected")).toBe("true");
    });
    expect(within(targetStrip).getByRole("tab", { name: /Reviewer/ })).toBeTruthy();
  });

  it.each([
    ["agent", "conversation"],
    ["agent", "workspace"],
    ["quick action", "conversation"],
    ["quick action", "workspace"],
  ])("launches %s into the promoted pane beside %s", async (launchKind, anchor) => {
    claimForPrs();
    noteWorkspacePaneRendered("prs");
    const layout = getPaneLayoutStore("prs");
    const existingPane = sessionPaneKey("ws-1", undefined, runningSession.key);
    const leafID = layout.leafIDForTab(anchor)!;
    layout.promoteTab(existingPane, { kind: "tab", leafID });
    const sessions = [runningSession, reviewerSession];
    const launched = { ...runningSession, key: "ws-1:codex", target_key: "codex", label: "Codex" };
    mocks.getWorkspaceRuntime.mockImplementation(async () => runtimeWithCodexTarget(true, sessions));
    mocks.launchWorkspaceSession.mockImplementation(async () => {
      sessions.push(launched);
      return launched;
    });
    if (launchKind === "quick action") {
      mocks.quickActions = [{ label: "Review", agent: "codex", prompt: "Review this change" }];
      const originalFetch = globalThis.fetch;
      vi.stubGlobal(
        "fetch",
        vi.fn(async (input: Request | URL | string, init?: RequestInit) => {
          const request = input instanceof Request ? input : new Request(String(input), init);
          if (
            request.method === "POST" &&
            new URL(request.url).pathname === "/api/v1/workspaces/ws-1/runtime/agent-handoffs"
          ) {
            expect(await request.json()).toEqual({ target_key: "codex", message: "Review this change" });
            sessions.push(launched);
            return Response.json({
              session: launched,
              initial_message: { state: "delivered", target_key: "codex", message_bytes: 18 },
            });
          }
          return originalFetch(input, init);
        }),
      );
    }
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" } });
    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
    const controls = render(WorkspacePaneControls, {
      props: {
        leaf: { type: "leaf", id: leafID, tabs: [anchor, existingPane], activeTabKey: existingPane },
      },
    });
    expect(coreActions).not.toHaveBeenCalled();
    await fireEvent.click(await within(controls.container).findByRole("button", { name: "Launch session" }));
    await fireEvent.click(
      within(screen.getByRole("dialog", { name: "Launch a session" })).getByRole("button", {
        name: launchKind === "quick action" ? "Review" : "Codex",
      }),
    );

    await waitFor(() => expect(coreActions).toHaveBeenCalledTimes(1));
    expect(coreActions.mock.calls[0]?.[0]).toMatchObject({
      event: "workspace_opened",
      properties: { item_type: "pull_request" },
    });
    const newPane = sessionPaneKey("ws-1", undefined, "ws-1:codex");
    await waitFor(() => expect(layout.leafIDForTab(newPane)).toBe(leafID));
    expect(layout.isTabActive(newPane)).toBe(true);
    expect(layout.leafIDForTab(existingPane)).toBe(leafID);
  });

  it("launches manually with only workspace display options", async () => {
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget());
    mocks.launchWorkspaceSession.mockResolvedValue({
      ...runningSession,
      key: "ws-1:codex",
      target_key: "codex",
      label: "Codex",
    });

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("button", { name: "Workspace info" });
    await fireEvent.click(screen.getByRole("button", { name: "Launch" }));
    const popover = document.querySelector(".launch-popover");
    if (!popover) throw new Error("expected launch popover to open");
    await fireEvent.click(within(popover as HTMLElement).getByRole("button", { name: "Codex" }));

    await waitFor(() => {
      expect(mocks.launchWorkspaceSession).toHaveBeenCalledWith("ws-1", "codex", {
        hostKey: undefined,
        region: "workflow",
      });
    });
  });

  it.each([false, true])("counts setup failures again after retry, embedded=%s", async (embedded) => {
    if (embedded) {
      claimForPrs();
      noteWorkspacePaneRendered("prs");
      queueWorkspaceLaunch("ws-1", "codex", undefined);
    }
    const events = installEventSourceRecorder();
    capturePollingIntervals([]);
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: Request | URL | string) => {
        const path = new URL(input instanceof Request ? input.url : String(input), "http://localhost").pathname;
        if (path.endsWith("/workspaces/ws-1/retry")) return Response.json({ ...workspaceResponse, status: "creating" });
        if (path.endsWith("/workspaces/ws-1")) return Response.json({ ...workspaceResponse, status: "error" });
        return Response.json({ workspaces: [] });
      }),
    );
    render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", ...(embedded ? { paneSurface: "prs" as const } : {}) },
    });
    await waitFor(() =>
      expect(
        coreActions.mock.calls.filter(([event]) => (event as { event: string }).event === "error_shown"),
      ).toHaveLength(1),
    );
    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await screen.findByText("Setting up workspace...");
    latestWorkspaceEventListeners(events).workspace_status?.(
      new MessageEvent("workspace_status", {
        data: JSON.stringify({ id: "ws-1", status: "error" }),
      }),
    );
    await waitFor(() =>
      expect(
        coreActions.mock.calls.filter(([event]) => (event as { event: string }).event === "error_shown"),
      ).toHaveLength(2),
    );
  });

  it.each([false, true])("counts failed workspace reads again on retry, embedded=%s", async (embedded) => {
    if (embedded) {
      claimForPrs();
      noteWorkspacePaneRendered("prs");
      queueWorkspaceLaunch("ws-1", "codex", undefined);
    }
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: Request | URL | string) => {
        const url = input instanceof Request ? input.url : String(input);
        return new URL(url, "http://localhost").pathname.endsWith("/workspaces/ws-1")
          ? Response.json({ code: "forbidden", title: "Read denied", status: 403 }, { status: 403 })
          : Response.json({ workspaces: [] });
      }),
    );
    render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", ...(embedded ? { paneSurface: "prs" as const } : {}) },
    });
    await screen.findByText("Read denied");
    await waitFor(() =>
      expect(coreActions).toHaveBeenCalledExactlyOnceWith(
        { event: "error_shown", properties: { surface: "web", kind: "workspace_opened" } },
        {},
      ),
    );
    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await screen.findByText("Read denied");
    await waitFor(() => expect(coreActions).toHaveBeenCalledTimes(2));
  });

  it("consumes unavailable explicit intent and flashes its reason", async () => {
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(false));
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await screen.findByRole("button", { name: "Workspace info" });
    expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
    expect(mocks.showFlash).toHaveBeenCalledWith(expect.stringContaining("Codex is not configured"), {
      tone: "danger",
    });
    await waitFor(() =>
      expect(coreActions).toHaveBeenCalledWith(
        { event: "error_shown", properties: { surface: "web", kind: "workspace_opened" } },
        {},
      ),
    );
    expect(discardWorkspaceLaunch("ws-1", undefined)).toBeNull();
  });

  it("consumes missing explicit intent and flashes a generic reason", async () => {
    queueWorkspaceLaunch("ws-1", "missing", undefined);
    mocks.getWorkspaceRuntime.mockResolvedValue({ launch_targets: [], sessions: [] });
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await screen.findByRole("button", { name: "Workspace info" });
    expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
    expect(mocks.showFlash).toHaveBeenCalledWith(expect.stringContaining("is not available in this workspace"), {
      tone: "danger",
    });
    expect(discardWorkspaceLaunch("ws-1", undefined)).toBeNull();
  });

  it("consumes explicit intent without launching when a session exists", async () => {
    queueWorkspaceLaunch("ws-1", "codex", undefined);
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithCodexTarget(true, [runningSession]));
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await screen.findByRole("tab", { name: /Helper/ });
    expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
    expect(mocks.showFlash).not.toHaveBeenCalled();
    expect(discardWorkspaceLaunch("ws-1", undefined)).toBeNull();
  });

  it("publishes the session the pane is showing, so a keyboard command can promote it", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "session:ws-1:helper");
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      persistedTwoSessionWorkflowLayout("ws-1:helper", "ws-1:reviewer"),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    // The active workflow tab holds this session, so it is the one on screen.
    // Only the view can decide that; a palette command sees stores alone.
    await waitFor(() =>
      expect(activeHostedSession("prs")?.paneKey).toBe(sessionPaneKey("ws-1", undefined, "ws-1:helper")),
    );

    await fireEvent.click(await screen.findByRole("tab", { name: /Reviewer/ }));

    // Republished as the user moves around: the other session fills the pane now,
    // so a promote command must act on that one instead.
    await waitFor(() =>
      expect(activeHostedSession("prs")?.paneKey).toBe(sessionPaneKey("ws-1", undefined, "ws-1:reviewer")),
    );
  });

  it("hands its controls to the pane instead of a toolbar while embedded", async () => {
    claimForPrs();

    const { unmount } = render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    // One bar, not three: the pane's tab strip renders these controls, so a
    // toolbar here would be a second copy of them above the terminal.
    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
    expect(document.querySelector(".workspace-toolbar")).toBeNull();

    // Unregistered on the way out, or a pane could open the controls of a
    // workspace no longer hosted there.
    unmount();
    await waitFor(() => expect(hostedWorkspaceControls()).toBeNull());
  });

  it("renders a sole embedded session without workspace or workflow chrome, but keeps its dock", async () => {
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    await waitFor(() => expect(activeHostedSession("prs")?.label).toBe("Helper"));
    expect(document.querySelector(".header-bar")).toBeNull();
    expect(screen.queryByRole("tablist", { name: "Workflow group tabs" })).toBeNull();

    // The header bar and the one-tab strip only restated what the pane's own tab
    // already said. The dock is not chrome: collapsed to a row it is the only route
    // to a shell beside the agent, and without it a one-session workspace is a dead
    // end -- the user cannot get a second terminal at all.
    expect(screen.getByRole("region", { name: "Terminal panel" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Open terminal panel" })).toBeTruthy();
  });

  it("keeps the inner session strip when the pane's own strip is dropped", async () => {
    claimForPrs();
    // The surface reports the workspace leaf as solo-chrome: its strip is gone,
    // so no tab above the terminal names the agent. Rendering the session bare
    // here leaves nothing on screen naming it - the inner strip is the one bar
    // that pane has.
    getPaneLayoutStore("prs").notePaneRender({
      activeInputTabKey: "workspace",
      editableTabs: ["conversation", "workspace"],
      onScreenTabs: ["conversation", "workspace"],
      flattened: false,
      soloChromeTabs: ["workspace"],
    });

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    expect(await screen.findAllByRole("tablist", { name: "Workflow group tabs" })).not.toHaveLength(0);
    expect(screen.getByRole("tab", { name: /Helper/ })).toBeTruthy();
    expect(document.querySelector(".sole-embedded-session")).toBeNull();
  });

  it("keeps the workflow strip for two embedded sessions", async () => {
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      persistedTwoSessionWorkflowLayout("ws-1:helper", "ws-1:reviewer"),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    expect(await screen.findAllByRole("tablist", { name: "Workflow group tabs" })).not.toHaveLength(0);
  });

  it("moves active input ownership only when standalone workflow focus moves", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "session:ws-1:helper");
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      persistedTwoSessionWorkflowLayout("ws-1:helper", "ws-1:reviewer"),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("tab", { name: /Reviewer/ });
    const helperPane = document.querySelector<HTMLElement>('[data-pane-key="session:ws-1:helper"]')!;
    const reviewerPane = document.querySelector<HTMLElement>('[data-pane-key="session:ws-1:reviewer"]')!;
    const activePaneKey = () =>
      document.querySelector(".tabbed-panel-leaf.input-active [data-pane-key]")?.getAttribute("data-pane-key");
    expect(activePaneKey()).toBeUndefined();

    await fireEvent.pointerDown(reviewerPane);
    await fireEvent.wheel(reviewerPane);
    expect(activePaneKey()).toBeUndefined();

    await fireEvent.focusIn(reviewerPane);
    expect(activePaneKey()).toBe("session:ws-1:reviewer");

    await fireEvent.wheel(helperPane);
    await fireEvent.pointerDown(helperPane);
    expect(activePaneKey()).toBe("session:ws-1:reviewer");

    await fireEvent.focusIn(helperPane);
    expect(activePaneKey()).toBe("session:ws-1:helper");

    await fireEvent.focusOut(helperPane, { relatedTarget: document.body });
    expect(activePaneKey()).toBeUndefined();
  });

  it("moves workflow focus ownership while workspace actions are blocked", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "session:ws-1:helper");
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      persistedTwoSessionWorkflowLayout("ws-1:helper", "ws-1:reviewer"),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());

    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    const reviewerPane = await waitFor(() => {
      const pane = document.querySelector<HTMLElement>('[data-pane-key="session:ws-1:reviewer"]');
      expect(pane).not.toBeNull();
      return pane!;
    });
    const activePaneKey = () =>
      document.querySelector(".tabbed-panel-leaf.input-active [data-pane-key]")?.getAttribute("data-pane-key");

    beginWorkspaceDeletion("ws-1", undefined);
    await fireEvent.focusIn(reviewerPane);

    expect(activePaneKey()).toBe("session:ws-1:reviewer");
    endWorkspaceDeletion("ws-1", undefined);
  });

  it("clears workflow focus ownership when the host is parked", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "session:ws-1:helper");
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      persistedTwoSessionWorkflowLayout("ws-1:helper", "ws-1:reviewer"),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());

    const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", hostVisible: true } });
    const reviewerPane = await waitFor(() => {
      const pane = document.querySelector<HTMLElement>('[data-pane-key="session:ws-1:reviewer"]');
      expect(pane).not.toBeNull();
      return pane!;
    });

    await fireEvent.focusIn(reviewerPane);
    expect(document.querySelectorAll(".workspace-stage .tabbed-panel-leaf.input-active")).toHaveLength(1);

    await view.rerender({ workspaceId: "ws-1", hostVisible: false });

    expect(document.querySelectorAll(".workspace-stage .tabbed-panel-leaf.input-active")).toHaveLength(0);
  });

  it("keeps a focused bottom dock active while its header opens the panel", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTerminalSession());

    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    const toggle = await screen.findByRole("button", { name: "Open terminal panel" });
    const panel = toggle.closest(".terminal-panel");
    expect(panel).not.toBeNull();

    await fireEvent.focusIn(toggle);
    expect(panel?.classList.contains("input-active")).toBe(true);

    await fireEvent.click(toggle);
    expect(panel?.classList.contains("open")).toBe(true);
    expect(panel?.classList.contains("input-active")).toBe(true);
  });

  it("moves keyboard focus into the terminal when the panel header opens it", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTerminalSession());

    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    const toggle = await screen.findByRole("button", { name: "Open terminal panel" });
    toggle.focus();
    expect(document.activeElement).toBe(toggle);

    await fireEvent.click(toggle);

    // The click is the user asking to type in the terminal: focus must leave
    // the header button and land inside the pooled terminal, on every open.
    await waitFor(() =>
      expect(document.activeElement?.closest(".terminal-panel .session-host-wrapper")).not.toBeNull(),
    );
    await waitFor(() =>
      expect(mocks.mockTerminalInstances.some((terminal) => terminal.focus.mock.calls.length > 0)).toBe(true),
    );

    const close = screen.getAllByRole("button", { name: "Close terminal panel" })[0]!;
    close.focus();
    await fireEvent.click(close);
    await waitFor(() => expect(screen.queryByRole("button", { name: "Open terminal panel" })).not.toBeNull());

    const reopen = screen.getByRole("button", { name: "Open terminal panel" });
    reopen.focus();
    await fireEvent.click(reopen);

    await waitFor(() =>
      expect(document.activeElement?.closest(".terminal-panel .session-host-wrapper")).not.toBeNull(),
    );
  });

  it("moves keyboard focus into a terminal auto-launched by opening the panel", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    let runtimePayload: unknown = runtimeWithLaunchTargetsOnly();
    mocks.getWorkspaceRuntime.mockImplementation(async () => structuredClone(runtimePayload));
    mocks.launchWorkspaceSession.mockImplementation(async () => {
      runtimePayload = runtimeWithTerminalSession();
      return runningShellSession;
    });

    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    const toggle = await screen.findByRole("button", { name: "Open terminal panel" });
    toggle.focus();
    await fireEvent.click(toggle);

    await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalled());
    await waitFor(() =>
      expect(document.activeElement?.closest(".terminal-panel .session-host-wrapper")).not.toBeNull(),
    );
  });

  it("uses the renderer-validated outer owner for nested workflow chrome", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "session:ws-1:helper");
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      persistedTwoSessionWorkflowLayout("ws-1:helper", "ws-1:reviewer"),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());
    const surfaceLayout = getPaneLayoutStore("prs");
    surfaceLayout.noteFocused("conversation");
    surfaceLayout.notePaneRender({
      activeInputTabKey: "conversation",
      editableTabs: ["conversation", "workspace"],
      onScreenTabs: ["conversation", "workspace"],
      flattened: false,
      soloChromeTabs: [],
    });

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    await screen.findByRole("tab", { name: /Reviewer/ });
    const activeWorkflowLeaves = () => document.querySelectorAll(".workspace-stage .tabbed-panel-leaf.input-active");
    expect(activeWorkflowLeaves()).toHaveLength(0);

    // The renderer can select workspace as a fallback while persisted focus still
    // names a hidden or zoom-covered pane. Nested ownership follows this report,
    // not the stale focus history.
    surfaceLayout.notePaneRender({
      activeInputTabKey: "workspace",
      editableTabs: ["conversation", "workspace"],
      onScreenTabs: ["workspace"],
      flattened: false,
      soloChromeTabs: ["workspace"],
    });
    await waitFor(() => expect(activeWorkflowLeaves()).toHaveLength(1));
  });

  it("gates the workspace sidebar shortcut on the renderer-validated owner", async () => {
    claimForPrs();
    const surfaceLayout = getPaneLayoutStore("prs");
    surfaceLayout.notePaneRender({
      activeInputTabKey: "conversation",
      editableTabs: ["conversation", "workspace"],
      onScreenTabs: ["conversation", "workspace"],
      flattened: false,
      soloChromeTabs: [],
    });

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });
    await screen.findByRole("region", { name: "Workflow panes" });

    await fireEvent.keyDown(window, { key: "]", ctrlKey: true });
    expect(document.querySelector(".right-sidebar")).toBeNull();

    surfaceLayout.notePaneRender({
      activeInputTabKey: "workspace",
      editableTabs: ["conversation", "workspace"],
      onScreenTabs: ["conversation", "workspace"],
      flattened: false,
      soloChromeTabs: ["workspace"],
    });
    await waitFor(() =>
      expect(document.querySelector(".workspace-stage .tabbed-panel-leaf.input-active")).not.toBeNull(),
    );
    await fireEvent.keyDown(window, { key: "]", ctrlKey: true });
    expect(document.querySelector(".right-sidebar")).not.toBeNull();

    await fireEvent.keyDown(window, { key: "]", ctrlKey: true });
    expect(document.querySelector(".right-sidebar")).toBeNull();

    const releaseModal = pushModalFrame("workspace-sidebar-shortcut-test", []);
    try {
      await fireEvent.keyDown(window, { key: "]", ctrlKey: true });
      expect(document.querySelector(".right-sidebar")).toBeNull();
    } finally {
      releaseModal();
    }
  });

  it("keeps the workspace header for a sole standalone session", async () => {
    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await waitFor(() => expect(mocks.mockTerminalInstances.length).toBeGreaterThanOrEqual(1));
    expect(document.querySelector(".header-bar")).not.toBeNull();
  });

  it("offers the sole session's own rename and stop from the pane controls", async () => {
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
    render(WorkspacePaneControls);
    await fireEvent.click(screen.getByRole("button", { name: "Workspace controls" }));

    // Dropping the chrome took the session's own tab actions with it, so without
    // these a single-session workspace has no route to rename or stop the one thing
    // it is running.
    const controls = within(screen.getByRole("dialog", { name: "Workspace controls" }));
    await fireEvent.click(controls.getByRole("button", { name: "Rename session" }));
    expect(await screen.findByRole("dialog", { name: /Rename/ })).toBeTruthy();
  });

  it("leaves session and workspace actions to the chrome that already owns them", async () => {
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      persistedTwoSessionWorkflowLayout("ws-1:helper", "ws-1:reviewer"),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
    render(WorkspacePaneControls);
    await fireEvent.click(screen.getByRole("button", { name: "Workspace controls" }));

    // Two sessions means the header bar and the session strip are both on screen
    // with their own Delete and per-session actions. A second copy in here would be
    // a destructive action with two owners whose disabled and pending states drift.
    const controls = within(screen.getByRole("dialog", { name: "Workspace controls" }));
    expect(controls.queryByRole("button", { name: "Delete" })).toBeNull();
    expect(controls.queryByRole("button", { name: "Rename session" })).toBeNull();
  });

  it("names the branch in the popover and puts delete one click away in the strip", async () => {
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
    render(WorkspacePaneControls);

    // Deleting the worktree is what a maintainer reaches for once a PR is done, and
    // behind the popover it cost a click to open, a target to find, and a second
    // click. It sits in the strip beside the trigger now, and only there: two
    // Deletes with their own disabled and pending states is worse than one.
    const strip = await screen.findByRole("button", { name: /^Delete workspace / });
    expect(strip.closest("[role='dialog']")).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "Workspace controls" }));
    const controls = within(screen.getByRole("dialog", { name: "Workspace controls" }));
    expect(controls.getByText("feature/session-exit").closest("code")).not.toBeNull();
    expect(controls.queryByRole("button", { name: "Delete" })).toBeNull();
  });

  it("leaves commits to the check instead of a fixed line in the delete confirmation", async () => {
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", paneSurface: "prs" as const },
    });
    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
    render(WorkspacePaneControls);
    const served = globalThis.fetch;
    vi.stubGlobal("fetch", (input: Request | URL | string, init?: RequestInit) => {
      const url = new URL(input instanceof Request ? input.url : String(input), "http://localhost");
      return url.pathname.endsWith("/workspaces/local-only-commits")
        ? Promise.resolve(Response.json({ count: 3 }))
        : served(input, init);
    });

    await fireEvent.click(await screen.findByRole("button", { name: /^Delete workspace / }));
    const dialog = await screen.findByRole("dialog", { name: "Delete workspace?" });

    await waitFor(() =>
      expect(dialog.textContent).toContain(
        "3 commits exist only in this workspace. Uncommitted changes are refused and prompt again.",
      ),
    );
    expect(dialog.textContent).not.toContain("nowhere but this worktree");
  });

  it("opens the session launcher directly from the workspace pane header", async () => {
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
    render(WorkspacePaneControls);

    expect(screen.queryByRole("dialog", { name: "Workspace controls" })).toBeNull();
    const launch = await screen.findByRole("button", { name: "Launch session" });
    const deleteWorkspace = screen.getByRole("button", { name: /^Delete workspace / });
    expect(launch.getAttribute("title")).toBe("Launch session");
    expect(launch.compareDocumentPosition(deleteWorkspace) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);

    await fireEvent.click(launch);
    expect(await screen.findByRole("dialog", { name: "Launch a session" })).toBeTruthy();
  });

  it("disables the header session launcher while workspace deletion is pending", async () => {
    const deleteRequest = deferred<Response>();
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: Request | URL | string, init?: RequestInit) => {
        const method = init?.method ?? (input instanceof Request ? input.method : "GET");
        const { pathname } = new URL(input instanceof Request ? input.url : String(input), "http://localhost");
        if (method === "DELETE" && pathname.endsWith("/workspaces/ws-1")) return deleteRequest.promise;
        if (pathname.endsWith("/workspaces/ws-1")) {
          return Promise.resolve(Response.json(workspaceResponse));
        }
        if (pathname.endsWith("/api/v1/workspaces")) {
          return Promise.resolve(Response.json({ workspaces: [workspaceResponse] }));
        }
        return Promise.resolve(Response.json({}));
      }),
    );
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", paneSurface: "prs" as const },
    });
    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
    render(WorkspacePaneControls);
    const launch = await screen.findByRole("button", { name: "Launch session" });
    expect(launch.hasAttribute("disabled")).toBe(false);

    await clickDeleteAndConfirm(screen.getByRole("button", { name: /^Delete workspace / }));
    await waitFor(() => expect(launch.hasAttribute("disabled")).toBe(true));
  });

  it("does not auto-open the session launcher while workspace deletion empties the runtime", async () => {
    const deleteRequest = deferred<Response>();
    const eventSources = installEventSourceRecorder();
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: Request | URL | string, init?: RequestInit) => {
        const method = init?.method ?? (input instanceof Request ? input.method : "GET");
        const { pathname } = new URL(input instanceof Request ? input.url : String(input), "http://localhost");
        if (method === "DELETE" && pathname.endsWith("/workspaces/ws-1")) return deleteRequest.promise;
        if (pathname.endsWith("/workspaces/ws-1")) {
          return Promise.resolve(Response.json(workspaceResponse));
        }
        if (pathname.endsWith("/api/v1/workspaces")) {
          return Promise.resolve(Response.json({ workspaces: [workspaceResponse] }));
        }
        return Promise.resolve(Response.json({}));
      }),
    );
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", paneSurface: "prs" as const },
    });
    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
    render(WorkspacePaneControls);
    await screen.findByRole("button", { name: "Launch session" });

    await clickDeleteAndConfirm(screen.getByRole("button", { name: /^Delete workspace / }));
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
    await waitFor(() => expect(latestWorkspaceEventListeners(eventSources)["reconnect.stale"]).toBeTypeOf("function"));
    latestWorkspaceEventListeners(eventSources)["reconnect.stale"]?.();

    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(2));
    expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();
  });

  it("blocks workspace actions while merge-triggered deletion is pending", async () => {
    beginWorkspaceDeletion("ws-1", undefined);
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", paneSurface: "prs" as const },
    });
    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
    render(WorkspacePaneControls);

    const launch = await screen.findByRole("button", { name: "Launch session" });
    expect(launch.hasAttribute("disabled")).toBe(true);
    expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();
    endWorkspaceDeletion("ws-1", undefined);
  });

  it("leaves workspace strip actions off a broken workspace, whose error panel owns delete", async () => {
    // The strip actions only apply while the workspace is ready. A failed setup
    // cannot launch a session and renders its own Delete beside the Retry the user
    // is already looking at, so the header must offer neither shortcut.
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: Request | URL | string) => {
        const { pathname } = new URL(input instanceof Request ? input.url : String(input), "http://localhost");
        if (/\/workspaces\/[^/]+$/.test(pathname)) {
          return Promise.resolve(
            Response.json({
              ...workspaceResponse,
              status: "error",
              error_message: "tmux session is no longer running: kenn-forge-ws-1",
            }),
          );
        }
        return Promise.resolve(Response.json({}));
      }),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });
    render(WorkspacePaneControls);

    await waitFor(() => expect(screen.getByText(/tmux session is no longer running/)).toBeTruthy());
    expect(screen.getByRole("button", { name: "Delete" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^Delete workspace / })).toBeNull();
    expect(screen.queryByRole("button", { name: "Launch session" })).toBeNull();
  });

  it("carries the dock modes into the pane controls, since the header that held them is gone", async () => {
    // Collapse is the only control that puts the whole workspace away: the pane's own
    // close button hides one pane and leaves a promoted session on screen. Hiding the
    // header bar in a pane took collapse with it, so the popover has to carry it.
    const setMode = vi.fn();
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
        inlineDock: { getMode: () => "split" as const, setMode },
      },
    });

    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
    expect(document.querySelector(".header-bar")).toBeNull();
    render(WorkspacePaneControls);
    await fireEvent.click(screen.getByRole("button", { name: "Workspace controls" }));

    const controls = within(screen.getByRole("dialog", { name: "Workspace controls" }));
    await fireEvent.click(controls.getByRole("button", { name: "Expand Terminal" }));
    expect(setMode).toHaveBeenCalledWith("expanded");

    await fireEvent.click(controls.getByRole("button", { name: "Collapse Terminal" }));
    expect(setMode).toHaveBeenCalledWith("collapsed");
  });

  it("keeps each workspace's own preset apply pending while another one runs", async () => {
    // Two applies in flight at once. With a single owner slot, B's apply overwrote
    // A's and B finishing re-enabled A's control while A's sessions were still being
    // launched - which is an invitation to launch the whole preset twice. Driven on
    // the standalone tab, which is the only place presets are offered.
    serveAnyWorkspace();
    localStorage.setItem(
      "kenn-forge-workspace-layout-presets",
      JSON.stringify([
        {
          id: "preset-1",
          name: "Pair",
          createdAt: "2026-04-29T00:00:00Z",
          updatedAt: "2026-04-29T00:00:00Z",
          sessions: [{ sourceKey: "s1", targetKey: "helper", region: "workflow", label: "Helper" }],
          layout: JSON.parse(persistedSplitWorkflowLayout("s1")),
        },
      ]),
    );
    const launchA = deferred<typeof runningSession>();
    const launchB = deferred<typeof runningSession>();
    mocks.launchWorkspaceSession.mockReturnValueOnce(launchA.promise).mockReturnValueOnce(launchB.promise);
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());

    const { rerender } = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    const presetTrigger = () => screen.getByRole("button", { name: "Workflow presets" });
    async function applyPreset(): Promise<void> {
      await fireEvent.click(presetTrigger());
      await fireEvent.click(screen.getAllByRole("button", { name: /Pair/ })[0]!);
    }

    await waitFor(() => expect(presetTrigger()).toBeTruthy());
    await applyPreset();
    await waitFor(() => expect(presetTrigger().hasAttribute("disabled")).toBe(true));

    await rerender({ workspaceId: "ws-2" });
    await waitFor(() => expect(presetTrigger().hasAttribute("disabled")).toBe(false));
    await applyPreset();
    await waitFor(() => expect(presetTrigger().hasAttribute("disabled")).toBe(true));

    // B finishes first.
    launchB.resolve(runningSession);
    await waitFor(() => expect(presetTrigger().hasAttribute("disabled")).toBe(false));

    await rerender({ workspaceId: "ws-1" });
    await waitFor(() => expect(presetTrigger().hasAttribute("disabled")).toBe(true));

    launchA.resolve(runningSession);
  });

  it("finishes applying a workflow preset when a terminal launch overlaps its final refresh", async () => {
    localStorage.setItem(
      "kenn-forge-workspace-layout-presets",
      JSON.stringify([
        {
          id: "preset-1",
          name: "Pair",
          createdAt: "2026-04-29T00:00:00Z",
          updatedAt: "2026-04-29T00:00:00Z",
          sessions: [{ sourceKey: "s1", targetKey: "helper", region: "workflow", label: "Helper" }],
          layout: JSON.parse(persistedSplitWorkflowLayout("s1")),
        },
      ]),
    );
    const presetLaunch = deferred<typeof runningSession>();
    const shellLaunch = deferred<typeof relaunchedShellSession>();
    let presetCreated = false;
    mocks.launchWorkspaceSession.mockImplementation(async (_id, targetKey) => {
      if (targetKey === "helper") {
        const session = await presetLaunch.promise;
        presetCreated = true;
        return session;
      }
      return shellLaunch.promise;
    });
    mocks.getWorkspaceRuntime.mockImplementation(async () =>
      runtimeWithLaunchTargetsOnly(presetCreated ? [runningShellSession, runningSession] : [runningShellSession]),
    );

    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });

    const presetTrigger = () => screen.getByRole("button", { name: "Workflow presets" });
    await waitFor(() => expect(presetTrigger()).toBeTruthy());
    await fireEvent.click(presetTrigger());
    await fireEvent.click(screen.getAllByRole("button", { name: /Pair/ })[0]!);
    await waitFor(() => expect(presetTrigger().hasAttribute("disabled")).toBe(true));

    // Overlap a standalone terminal launch with the preset's final refresh.
    await fireEvent.click(screen.getAllByRole("button", { name: "New terminal" })[0]!);
    await waitFor(() =>
      expect(mocks.launchWorkspaceSession.mock.calls.some(([, targetKey]) => targetKey === "plain_shell")).toBe(true),
    );

    // Preset finishes while the terminal launch is still pending.
    presetLaunch.resolve(runningSession);

    await waitFor(() => expect(presetTrigger().hasAttribute("disabled")).toBe(false));
    await waitFor(() => expect(screen.getAllByRole("tablist", { name: "Workflow group tabs" })).toHaveLength(2));
    expect(screen.getByRole("tab", { name: /Helper/ })).toBeTruthy();

    shellLaunch.resolve({ ...relaunchedShellSession, label: "Shell 2" });
    await waitFor(() =>
      expect(screen.getAllByRole("button", { name: "New terminal" })[0]!.hasAttribute("disabled")).toBe(false),
    );
  });

  it("leaves workflow presets out of an embedded workspace's controls", async () => {
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
    render(WorkspacePaneControls);
    await fireEvent.click(screen.getByRole("button", { name: "Workspace controls" }));

    // Presets compose a whole multi-session workflow, which is the standalone tab's
    // job; a pane hosts one workspace beside the thing being reviewed.
    const controls = within(screen.getByRole("dialog", { name: "Workspace controls" }));
    expect(controls.queryByRole("button", { name: "Workflow presets" })).toBeNull();
    expect(controls.getByRole("button", { name: "Launch session" })).toBeTruthy();
  });

  it("keeps a terminal settings save busy across a workspace switch", async () => {
    // Terminal font size is an app setting written through one single-flight
    // controller, so a save is in flight for every workspace at once. Keying the busy
    // flag by workspace reported the next one's controls free while the controller was
    // still refusing input - an enabled button that does nothing.
    serveAnyWorkspace();
    const save = deferred<{ terminal: { font_size: number } }>();
    mocks.mockUpdateSettings.mockReturnValueOnce(save.promise);
    claimForPrs();

    const { rerender } = render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });
    await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
    render(WorkspacePaneControls);
    await fireEvent.click(screen.getByRole("button", { name: "Workspace controls" }));
    await fireEvent.click(screen.getByRole("button", { name: "Increase terminal font size" }));
    await waitFor(() => expect(workspaceControlsBusy()).toBe(true));

    await rerender({ workspaceId: "ws-2", paneSurface: "prs" as const });
    await waitFor(() => expect(hostedWorkspaceControls()?.workspaceKey).toContain("ws-2"));
    expect(workspaceControlsBusy()).toBe(true);

    save.resolve({ terminal: { font_size: 15 } });
    await waitFor(() => expect(workspaceControlsBusy()).toBe(false));
  });

  it("names a local workspace after its project in the header", async () => {
    const originalFetch = globalThis.fetch;
    vi.stubGlobal("fetch", async (input: Request | URL | string, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(input, init);
      if (new URL(request.url).pathname === "/api/v1/workspaces/ws-1") {
        return Response.json({
          ...workspaceResponse,
          platform_host: "",
          repo_owner: "",
          repo_name: "example",
          project_id: "project",
          project_path: "/work/example",
          item_type: "adhoc",
          item_number: 0,
          git_head_ref: "kenn-forge/work-1234",
          repo: { provider: "", platform_host: "", owner: "", name: "example", repo_path: "example" },
        });
      }
      return originalFetch(input, init);
    });
    const { container } = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
    await waitFor(() =>
      expect(container.querySelector(".header-name")?.textContent?.trim()).toBe("example · /work/example"),
    );
    expect(container.querySelector(".header-branch")?.textContent?.trim()).toBe("kenn-forge/work-1234");
  });

  it.each([false, true])("keeps workspace controls in the title row (split: %s)", async (split) => {
    if (split) {
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());
      localStorage.setItem(
        "kenn-forge-workspace-terminal-layout:ws-1",
        persistedTwoSessionWorkflowLayout(runningSession.key, reviewerSession.key),
      );
    }
    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("tab", { name: /Helper/ });
    const header = screen.getByRole("button", { name: "Delete" }).closest(".header-bar")!;
    for (const strip of screen.getAllByRole("tablist", { name: "Workflow group tabs" })) {
      expect(within(strip).getByRole("button", { name: "Launch" })).toBeTruthy();
    }
    expect(within(header as HTMLElement).getByRole("button", { name: "Workflow presets" })).toBeTruthy();
    expect(screen.getAllByRole("tablist", { name: "Workflow group tabs" })).toHaveLength(split ? 2 : 1);
    expect(hostedWorkspaceControls()).toBeNull();
  });

  describe("launcher overlay", () => {
    it("reopens the launcher after closing the last session tab", async () => {
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      // A fleet host's workspace has no Workspace shell to fall back on.
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", workspaceHostKey: "member" } });

      const launcher = await screen.findByRole("dialog", { name: "Launch a session" });
      mocks.launchWorkspaceSession.mockResolvedValue(runningSession);
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithStaleSession());
      await fireEvent.click(within(launcher).getByRole("button", { name: "Helper" }));
      await screen.findByRole("tab", { name: /Helper/ });
      expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();

      await fireEvent.click(screen.getByRole("button", { name: "Close Helper" }));
      const confirmation = await screen.findByRole("dialog", { name: "Stop Helper?" });
      mocks.stopWorkspaceSession.mockResolvedValue(undefined);
      const runtimeRefresh = deferred<ReturnType<typeof runtimeWithLaunchTargetsOnly>>();
      mocks.getWorkspaceRuntime.mockReturnValue(runtimeRefresh.promise);
      await fireEvent.click(within(confirmation).getByRole("button", { name: "Stop session" }));

      expect(await screen.findByRole("dialog", { name: "Launch a session" })).toBeTruthy();
      await fireEvent.keyDown(window, { key: "Escape" });
      runtimeRefresh.resolve(runtimeWithLaunchTargetsOnly());
      await waitFor(() => expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull());
    });

    it.each([false, true])("launches a quick action into a new selected tab (split: %s)", async (split) => {
      if (split) {
        localStorage.setItem(
          "kenn-forge-workspace-terminal-layout:ws-1",
          persistedSplitWorkflowLayout(runningSession.key),
        );
      }
      const handoffBodies: unknown[] = [];
      const originalFetch = globalThis.fetch;
      vi.stubGlobal(
        "fetch",
        vi.fn(async (input: Request | URL | string, init?: RequestInit) => {
          const request = input instanceof Request ? input : new Request(String(input), init);
          if (request.url.includes("/workspaces/ws-1/runtime/agent-handoffs")) {
            handoffBodies.push(await request.json());
            mocks.getWorkspaceRuntime.mockResolvedValue({
              ...runtimeWithStaleSession(),
              sessions: [runningSession, duplicateAgentSession],
            });
            return Response.json({
              session: duplicateAgentSession,
              initial_message: { state: "delivered", target_key: "helper", message_bytes: 18 },
            });
          }
          return originalFetch(input, init);
        }),
      );
      mocks.quickActions = [{ label: "Review", agent: "helper", prompt: "Review this change" }];
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
      await screen.findByRole("tab", { name: /Helper/ });
      const strip = screen.getAllByRole("tablist", { name: "Workflow group tabs" })[0]!;
      await fireEvent.click(within(strip).getByRole("button", { name: "Quick actions" }));
      await fireEvent.click(
        within(screen.getByRole("dialog", { name: "Quick actions" })).getByRole("button", { name: "Review Helper" }),
      );
      await waitFor(() => expect(handoffBodies).toEqual([{ target_key: "helper", message: "Review this change" }]));
      await waitFor(() =>
        expect(
          within(strip)
            .getByRole("tab", { name: /Helper 2/ })
            .getAttribute("aria-selected"),
        ).toBe("true"),
      );
      expect(screen.queryByRole("dialog", { name: "Quick actions" })).toBeNull();
    });

    it("has the server deliver a quick action's prompt to the terminal agent open in the pane", async () => {
      const handoffBodies: unknown[] = [];
      const originalFetch = globalThis.fetch;
      vi.stubGlobal(
        "fetch",
        vi.fn(async (input: Request | URL | string, init?: RequestInit) => {
          const request = input instanceof Request ? input : new Request(String(input), init);
          if (!request.url.includes("/workspaces/ws-1/runtime/agent-handoffs")) return originalFetch(input, init);
          handoffBodies.push(await request.json());
          return Response.json({
            session: runningSession,
            initial_message: { state: "delivered", target_key: "helper", message_bytes: 18 },
          });
        }),
      );
      // The action names an agent that is not configured; the open session takes it anyway.
      mocks.quickActions = [{ label: "Review", agent: "missing", prompt: "Review this change" }];
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
      await screen.findByRole("tab", { name: /Helper/ });
      await waitFor(() => expect(sockets).toHaveLength(1));
      const strip = screen.getAllByRole("tablist", { name: "Workflow group tabs" })[0]!;
      await fireEvent.click(within(strip).getByRole("button", { name: "Quick actions" }));
      await fireEvent.click(
        within(screen.getByRole("dialog", { name: "Quick actions" })).getByRole("button", {
          name: "Send Review to Helper",
        }),
      );
      await waitFor(() =>
        expect(handoffBodies).toEqual([{ session_key: runningSession.key, message: "Review this change" }]),
      );
      expect(screen.queryByRole("dialog", { name: "Quick actions" })).toBeNull();
      expect(mocks.showFlash).not.toHaveBeenCalled();
      // The browser types nothing itself, and the send is not a launch.
      expect(
        sockets[0]!.send.mock.calls
          .map(([data]) => (typeof data === "string" ? data : new TextDecoder().decode(data as Uint8Array)))
          .join(""),
      ).not.toContain("Review this change");
      expect(
        within(strip)
          .getAllByRole("tab")
          .map((tab) => tab.textContent?.trim())
          .sort(),
      ).toEqual(["Helper", "Workspace"]);
      expect(
        within(strip)
          .getByRole("tab", { name: /Helper/ })
          .getAttribute("aria-selected"),
      ).toBe("true");
      expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
    });

    it("focuses the terminal once the prompt is delivered, unless the user is typing elsewhere", async () => {
      let handoff = deferred<Response>();
      const delivered = () =>
        Response.json({
          session: runningSession,
          initial_message: { state: "delivered", target_key: "helper", message_bytes: 18 },
        });
      const originalFetch = globalThis.fetch;
      vi.stubGlobal(
        "fetch",
        vi.fn(async (input: Request | URL | string, init?: RequestInit) => {
          const request = input instanceof Request ? input : new Request(String(input), init);
          if (!request.url.includes("/workspaces/ws-1/runtime/agent-handoffs")) return originalFetch(input, init);
          return handoff.promise;
        }),
      );
      mocks.quickActions = [{ label: "Review", agent: "helper", prompt: "Review this change" }];
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
      await screen.findByRole("tab", { name: /Helper/ });
      await waitFor(() => expect(sockets).toHaveLength(1));
      const strip = screen.getAllByRole("tablist", { name: "Workflow group tabs" })[0]!;
      const terminalFocus = mocks.mockTerminalInstances[0]!.focus;
      const send = async () => {
        // Cleared first, so a focus made by the click itself stays visible.
        terminalFocus.mockClear();
        await fireEvent.click(within(strip).getByRole("button", { name: "Quick actions" }));
        await fireEvent.click(
          within(screen.getByRole("dialog", { name: "Quick actions" })).getByRole("button", {
            name: "Send Review to Helper",
          }),
        );
      };

      // Keys typed before the server writes the prompt would be submitted with it.
      await send();
      await new Promise((resolve) => setTimeout(resolve, 20));
      expect(terminalFocus).not.toHaveBeenCalled();
      handoff.resolve(delivered());
      await waitFor(() => expect(terminalFocus).toHaveBeenCalled());

      handoff = deferred<Response>();
      await send();
      const elsewhere = document.createElement("input");
      document.body.append(elsewhere);
      elsewhere.focus();
      handoff.resolve(delivered());
      await new Promise((resolve) => setTimeout(resolve, 50));
      expect(terminalFocus).not.toHaveBeenCalled();
      expect(document.activeElement).toBe(elsewhere);
      elsewhere.remove();
    });

    it.each(["plain_shell", "shell"])(
      "offers no send to a %s session, where a prompt would run as commands",
      async (kind) => {
        mocks.getWorkspaceRuntime.mockResolvedValue({
          ...runtimeWithStaleSession(),
          sessions: [{ ...runningShellSession, kind, display_region: "workflow" }],
        });
        mocks.quickActions = [{ label: "Review", agent: "helper", prompt: "Review this change" }];
        render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
        await screen.findByRole("tab", { name: /Shell/ });
        const strip = screen.getAllByRole("tablist", { name: "Workflow group tabs" })[0]!;
        await fireEvent.click(within(strip).getByRole("button", { name: "Quick actions" }));
        const menu = screen.getByRole("dialog", { name: "Quick actions" });
        expect(within(menu).getByRole("button", { name: "Review Helper" })).toBeTruthy();
        expect(within(menu).queryByRole("button", { name: /^Send Review to/ })).toBeNull();
      },
    );

    it.each([
      { kind: "acp", status: "parked", offered: true },
      { kind: "agent", status: "parked", offered: false },
    ])("offers the send for a parked $kind session: $offered", async ({ kind, status, offered }) => {
      mocks.getWorkspaceRuntime.mockResolvedValue({
        ...runtimeWithStaleSession(),
        sessions: [{ ...runningSession, kind, status }],
      });
      mocks.quickActions = [{ label: "Review", agent: "helper", prompt: "Review this change" }];
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
      await screen.findByRole("tab", { name: /Helper/ });
      const strip = screen.getAllByRole("tablist", { name: "Workflow group tabs" })[0]!;
      await fireEvent.click(within(strip).getByRole("button", { name: "Quick actions" }));
      const menu = screen.getByRole("dialog", { name: "Quick actions" });
      expect(within(menu).queryAllByRole("button", { name: "Send Review to Helper" })).toHaveLength(offered ? 1 : 0);
    });

    it("sends a quick action to a running T3 Code chat, or hands it to the chat as a draft", async () => {
      const t3Session = {
        ...runningSession,
        key: "ws-1:t3",
        target_key: "t3code",
        label: "T3 Chat",
        kind: "t3code",
        t3code_environment_id: "env-local",
        t3code_thread_id: "thread-1",
      } satisfies RuntimeSession;
      mocks.getWorkspaceRuntime.mockResolvedValue({ ...runtimeWithStaleSession(), sessions: [t3Session] });
      const handoffBodies: unknown[] = [];
      const originalFetch = globalThis.fetch;
      vi.stubGlobal(
        "fetch",
        vi.fn(async (input: Request | URL | string, init?: RequestInit) => {
          const request = input instanceof Request ? input : new Request(String(input), init);
          if (!request.url.includes("/workspaces/ws-1/runtime/agent-handoffs")) return originalFetch(input, init);
          handoffBodies.push(await request.json());
          return Response.json({
            session: t3Session,
            initial_message: { state: "delivered", target_key: "t3code", message_bytes: 18 },
          });
        }),
      );
      const drafts: [string, string][] = [];
      let frameShowing = true;
      mocks.quickActions = [{ label: "Review", agent: "helper", prompt: "Review this change" }];
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
      await screen.findByRole("tab", { name: /T3 Chat/ });
      const strip = screen.getAllByRole("tablist", { name: "Workflow group tabs" })[0]!;
      const menuButton = async (name: string) => {
        await fireEvent.click(within(strip).getByRole("button", { name: "Quick actions" }));
        await fireEvent.click(
          within(screen.getByRole("dialog", { name: "Quick actions" })).getByRole("button", { name }),
        );
      };

      await menuButton("Send Review to T3 Chat");
      await waitFor(() =>
        expect(handoffBodies).toEqual([{ session_key: t3Session.key, message: "Review this change" }]),
      );
      expect(drafts).toEqual([]);

      // Stands in for the shared T3 Code frame, which T3CodeFrameHost tests
      // cover. Registered last, so it replaces the one the view mounted.
      onTestFinished(
        registerT3CodeFrame({
          focus: () => false,
          draft: (key, prompt) => {
            if (!frameShowing) return false;
            drafts.push([key, prompt]);
            return true;
          },
          retry: () => {},
        }),
      );
      await menuButton("Edit Review in T3 Chat");
      expect(drafts).toEqual([
        [sessionHostKey("ws-1", undefined, t3Session.key, t3Session.created_at), "Review this change"],
      ]);
      expect(handoffBodies).toHaveLength(1);
      expect(mocks.showFlash).not.toHaveBeenCalled();

      frameShowing = false;
      await menuButton("Edit Review in T3 Chat");
      expect(mocks.showFlash).toHaveBeenCalledWith('"Review" was not put in T3 Chat: its chat is not showing.', {
        tone: "danger",
      });
      expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
    });

    it("offers no draft to a terminal agent", async () => {
      mocks.quickActions = [{ label: "Review", agent: "helper", prompt: "Review this change" }];
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
      await screen.findByRole("tab", { name: /Helper/ });
      const strip = screen.getAllByRole("tablist", { name: "Workflow group tabs" })[0]!;
      await fireEvent.click(within(strip).getByRole("button", { name: "Quick actions" }));
      const menu = screen.getByRole("dialog", { name: "Quick actions" });
      expect(within(menu).getByRole("button", { name: "Send Review to Helper" })).toBeTruthy();
      expect(within(menu).queryByRole("button", { name: /^Edit Review in/ })).toBeNull();
    });

    it("keeps an explicitly opened launcher dismissed when its workspace becomes visible", async () => {
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      claimForPrs();
      const { rerender } = render(WorkspaceTerminalView, {
        props: { workspaceId: "ws-1", paneSurface: "prs" as const, hostVisible: false },
      });
      await waitFor(() => expect(hostedWorkspaceLauncher("prs")).not.toBeNull());

      // Focus Terminal opens the launcher while revealing a previously hidden host.
      hostedWorkspaceLauncher("prs")!();
      await rerender({ workspaceId: "ws-1", paneSurface: "prs" as const, hostVisible: true });
      await screen.findByRole("dialog", { name: "Launch a session" });
      await fireEvent.keyDown(window, { key: "Escape" });

      await waitFor(() => expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull());
    });

    it("preserves an acknowledged handoff after the launching view unmounts", async () => {
      const handoff = deferred<Response>();
      const runCommand = vi.spyOn(mocks.runtime, "runCommand");
      const originalFetch = globalThis.fetch;
      vi.stubGlobal(
        "fetch",
        vi.fn((input: Request | URL | string, init?: RequestInit) => {
          if (String(input instanceof Request ? input.url : input).includes("agent-handoff")) return handoff.promise;
          return originalFetch(input, init);
        }),
      );
      mocks.quickActions = [{ label: "Review", agent: "helper", prompt: "Review this change" }];
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      claimForPrs();
      const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });
      const dialog = await screen.findByRole("dialog", { name: "Launch a session" });
      await fireEvent.click(within(dialog).getByRole("button", { name: "Review" }));
      const execution = runCommand.mock.results.at(-1)!.value;
      view.unmount();
      mocks.getWorkspaceRuntime.mockReturnValue(new Promise(() => {}));
      const session = { ...runningSession, kind: "acp" } satisfies RuntimeSession;
      handoff.resolve(
        Response.json({ session, initial_message: { state: "delivered", target_key: "helper", message_bytes: 18 } }),
      );
      await execution.exit;
      flushSync();
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });
      expect(await screen.findByRole("textbox", { name: "Message agent" })).toBeTruthy();
    });

    it("activates a quick-action session discovered before its acknowledgement without moving it", async () => {
      localStorage.setItem(
        "kenn-forge-workspace-terminal-layout:ws-1",
        persistedTwoSessionWorkflowLayout(runningSession.key, reviewerSession.key),
      );
      const polls: Array<{ callback: () => void; delay: number | undefined }> = [];
      capturePollingIntervals(polls);
      const handoff = deferred<Response>();
      const runCommand = vi.spyOn(mocks.runtime, "runCommand");
      const originalFetch = globalThis.fetch;
      vi.stubGlobal(
        "fetch",
        vi.fn((input: Request | URL | string, init?: RequestInit) => {
          if (String(input instanceof Request ? input.url : input).includes("agent-handoff")) return handoff.promise;
          return originalFetch(input, init);
        }),
      );
      mocks.quickActions = [{ label: "Review", agent: "helper", prompt: "Review this change" }];
      mocks.getWorkspaceRuntime.mockResolvedValue({
        ...runtimeWithStaleSession(),
        sessions: [runningSession, reviewerSession],
      });
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
      const helper = await screen.findByRole("tab", { name: /Helper/ });
      const strip = helper.closest<HTMLElement>('[role="tablist"]')!;
      await fireEvent.click(within(strip).getByRole("button", { name: "Quick actions" }));
      const review = within(screen.getByRole("dialog", { name: "Quick actions" })).getByRole("button", {
        name: "Review Helper",
      });
      expect(review.hasAttribute("disabled")).toBe(false);
      await fireEvent.click(review);
      const execution = runCommand.mock.results.at(-1)!.value;
      mocks.getWorkspaceRuntime.mockResolvedValue({
        ...runtimeWithStaleSession(),
        sessions: [runningSession, reviewerSession, duplicateAgentSession],
      });
      await waitFor(() => expect(polls.some((poll) => poll.delay === 3000)).toBe(true));
      polls.find((poll) => poll.delay === 3000)!.callback();
      const discovered = await within(strip).findByRole("tab", { name: /Helper 2/ });
      expect(helper.getAttribute("aria-selected")).toBe("true");
      expect(discovered.getAttribute("aria-selected")).toBe("false");

      handoff.resolve(
        Response.json({
          session: duplicateAgentSession,
          initial_message: { state: "delivered", target_key: "helper", message_bytes: 18 },
        }),
      );
      await execution.exit;
      await waitFor(() => expect(discovered.getAttribute("aria-selected")).toBe("true"));
      expect(within(strip).getByRole("tab", { name: /Helper 2/ })).toBe(discovered);
      await waitFor(() => expect(sockets.some((socket) => socket.url.includes(duplicateAgentSession.key))).toBe(true));
    });

    it.each(["mounted", "remounted"])(
      "keeps a session promoted before acknowledgement with a %s view",
      async (mountState) => {
        localStorage.setItem(
          "kenn-forge-workspace-terminal-layout:ws-1",
          persistedTwoSessionWorkflowLayout(runningSession.key, reviewerSession.key),
        );
        const polls: Array<{ callback: () => void; delay: number | undefined }> = [];
        capturePollingIntervals(polls);
        const handoff = deferred<Response>();
        const runCommand = vi.spyOn(mocks.runtime, "runCommand");
        const originalFetch = globalThis.fetch;
        vi.stubGlobal(
          "fetch",
          vi.fn((input: Request | URL | string, init?: RequestInit) => {
            if (String(input instanceof Request ? input.url : input).includes("agent-handoff")) return handoff.promise;
            return originalFetch(input, init);
          }),
        );
        mocks.quickActions = [{ label: "Review", agent: "helper", prompt: "Review this change" }];
        const initial = { ...runtimeWithStaleSession(), sessions: [runningSession, reviewerSession] };
        mocks.getWorkspaceRuntime.mockResolvedValue(initial);
        claimForPrs();
        const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });
        const reviewer = await screen.findByRole("tab", { name: /Reviewer/ });
        await fireEvent.click(
          within(reviewer.closest<HTMLElement>('[role="tablist"]')!).getByRole("button", { name: "Quick actions" }),
        );
        const dialog = screen.getByRole("dialog", { name: "Quick actions" });
        await fireEvent.click(within(dialog).getByRole("button", { name: "Review Helper" }));
        const execution = runCommand.mock.results.at(-1)!.value;
        const discovered = { ...initial, sessions: [runningSession, reviewerSession, duplicateAgentSession] };
        mocks.getWorkspaceRuntime.mockResolvedValue(discovered);
        await waitFor(() => expect(polls.some((poll) => poll.delay === 3000)).toBe(true));
        polls.find((poll) => poll.delay === 3000)!.callback();
        await screen.findByRole("tab", { name: /Helper 2/ });
        const paneKey = promoteSession("prs", duplicateAgentSession.key);
        flushSync();
        expect(getPaneLayoutStore("prs").storedTabKeys()).toContain(paneKey);
        const promotedLeaf = getPaneLayoutStore("prs").leafIDForTab(paneKey);
        getPaneLayoutStore("prs").activateTab("conversation");
        expect(getPaneLayoutStore("prs").isTabActive(paneKey)).toBe(false);
        if (mountState === "remounted") {
          view.unmount();
          mocks.getWorkspaceRuntime.mockReturnValue(new Promise(() => {}));
        }
        handoff.resolve(
          Response.json({
            session: duplicateAgentSession,
            initial_message: { state: "delivered", target_key: "helper", message_bytes: 18 },
          }),
        );
        await execution.exit;
        if (mountState === "remounted") {
          render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });
        }
        await waitFor(() => expect(quickActionLaunches.has("ws-1")).toBe(false));
        flushSync();
        expect(getPaneLayoutStore("prs").storedTabKeys()).toContain(paneKey);
        expect(getPaneLayoutStore("prs").leafIDForTab(paneKey)).toBe(promotedLeaf);
        expect(getPaneLayoutStore("prs").isTabActive(paneKey)).toBe(true);
      },
    );

    it("retains a requested split leaf after switching during a quick action", async () => {
      const storageKey = "kenn-forge-workspace-terminal-layout:ws-1";
      localStorage.setItem(storageKey, persistedTwoSessionWorkflowLayout(runningSession.key, reviewerSession.key));
      const handoff = deferred<Response>();
      const runCommand = vi.spyOn(mocks.runtime, "runCommand");
      const originalFetch = globalThis.fetch;
      vi.stubGlobal(
        "fetch",
        vi.fn((input: Request | URL | string, init?: RequestInit) => {
          const url = String(input instanceof Request ? input.url : input);
          if (url.includes("agent-handoff")) return handoff.promise;
          if (url.endsWith("/workspaces/ws-2"))
            return Promise.resolve(Response.json({ ...workspaceResponse, id: "ws-2", git_head_ref: "feature/switch" }));
          return originalFetch(input, init);
        }),
      );
      mocks.quickActions = [{ label: "Review", agent: "helper", prompt: "Review this change" }];
      mocks.getWorkspaceRuntime.mockResolvedValue({
        ...runtimeWithStaleSession(),
        sessions: [runningSession, reviewerSession],
      });
      const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
      await screen.findByRole("tab", { name: /Helper/ });
      const strips = screen.getAllByRole("tablist", { name: "Workflow group tabs" });
      await fireEvent.click(within(strips[1]!).getByRole("button", { name: "Quick actions" }));
      const review = within(screen.getByRole("dialog", { name: "Quick actions" })).getByRole("button", {
        name: "Review Helper",
      });
      expect(review.hasAttribute("disabled")).toBe(false);
      await fireEvent.click(review);
      const execution = runCommand.mock.results.at(-1)!.value;
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      await view.rerender({ workspaceId: "ws-2" });
      await screen.findAllByText("feature/switch");
      handoff.resolve(
        Response.json({
          session: duplicateAgentSession,
          initial_message: { state: "delivered", target_key: "helper", message_bytes: 18 },
        }),
      );
      await execution.exit;
      mocks.getWorkspaceRuntime.mockResolvedValue({
        ...runtimeWithStaleSession(),
        sessions: [runningSession, reviewerSession, duplicateAgentSession],
      });
      await view.rerender({ workspaceId: "ws-1" });
      await screen.findByRole("tab", { name: /Helper 2/ });
      const reviewer = screen.getByRole("tab", { name: /Reviewer/ });
      const targetStrip = reviewer.closest<HTMLElement>('[role="tablist"]')!;
      expect(
        within(targetStrip)
          .getByRole("tab", { name: /Helper 2/ })
          .getAttribute("aria-selected"),
      ).toBe("true");
    });

    it.each(["workflow", "detail", "detail menu"] as const)(
      "honors a requested %s pane after runtime discovers a quick-action session",
      async (surface) => {
        localStorage.setItem(
          "kenn-forge-workspace-terminal-layout:ws-1",
          persistedTwoSessionWorkflowLayout(runningSession.key, reviewerSession.key),
        );
        const polls: Array<{ callback: () => void; delay: number | undefined }> = [];
        capturePollingIntervals(polls);
        const handoff = deferred<Response>();
        const runCommand = vi.spyOn(mocks.runtime, "runCommand");
        const originalFetch = globalThis.fetch;
        vi.stubGlobal(
          "fetch",
          vi.fn((input: Request | URL | string, init?: RequestInit) => {
            if (String(input instanceof Request ? input.url : input).includes("agent-handoff")) return handoff.promise;
            return originalFetch(input, init);
          }),
        );
        mocks.quickActions = [{ label: "Review", agent: "helper", prompt: "Review this change" }];
        const initial = { ...runtimeWithStaleSession(), sessions: [runningSession, reviewerSession] };
        mocks.getWorkspaceRuntime.mockResolvedValue(initial);
        claimForPrs();
        noteWorkspacePaneRendered("prs");
        const layout = getPaneLayoutStore("prs");
        const detailLeaf = layout.leafIDForTab("conversation")!;
        // The detail pane's strip shows these controls only once it holds a session
        // of the workspace, so promote one there first.
        const promotedPane = sessionPaneKey("ws-1", undefined, runningSession.key);
        if (surface !== "workflow") layout.promoteTab(promotedPane, { kind: "tab", leafID: detailLeaf });
        render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" } });
        const reviewer = await screen.findByRole("tab", { name: /Reviewer/ });
        if (surface === "workflow") {
          await fireEvent.click(
            within(reviewer.closest<HTMLElement>('[role="tablist"]')!).getByRole("button", { name: "Quick actions" }),
          );
        } else {
          const controls = render(WorkspacePaneControls, {
            props: {
              leaf: { type: "leaf", id: detailLeaf, tabs: ["conversation", promotedPane], activeTabKey: promotedPane },
            },
          });
          await fireEvent.click(
            await within(controls.container).findByRole("button", {
              name: surface === "detail menu" ? "Quick actions" : "Launch session",
            }),
          );
        }
        const dialog = screen.getByRole("dialog", {
          name: surface === "detail" ? "Launch a session" : "Quick actions",
        });
        const review = within(dialog).getByRole("button", {
          name: surface === "detail" ? "Review" : "Review Helper",
        });
        expect(review.hasAttribute("disabled")).toBe(false);
        await fireEvent.click(review);
        const handoffCommandIndex = runCommand.mock.calls.findIndex(
          ([, options]) => options.operation === "run workspace quick action",
        );
        const execution = runCommand.mock.results[handoffCommandIndex]!.value;
        mocks.getWorkspaceRuntime.mockResolvedValue({
          ...initial,
          sessions: [runningSession, reviewerSession, duplicateAgentSession],
        });
        await waitFor(() => expect(polls.some((poll) => poll.delay === 3000)).toBe(true));
        polls.find((poll) => poll.delay === 3000)!.callback();
        await screen.findByRole("tab", { name: /Helper 2/ });
        handoff.resolve(
          Response.json({
            session: duplicateAgentSession,
            initial_message: { state: "delivered", target_key: "helper", message_bytes: 18 },
          }),
        );
        await execution.exit;
        if (surface === "workflow") {
          const targetStrip = reviewer.closest<HTMLElement>('[role="tablist"]')!;
          await waitFor(() =>
            expect(
              within(targetStrip)
                .getByRole("tab", { name: /Helper 2/ })
                .getAttribute("aria-selected"),
            ).toBe("true"),
          );
        } else {
          const paneKey = sessionPaneKey("ws-1", undefined, duplicateAgentSession.key);
          await waitFor(() => expect(layout.leafIDForTab(paneKey)).toBe(detailLeaf));
          expect(layout.isTabActive(paneKey)).toBe(true);
        }
      },
    );

    it.each(["switch", "unmount"] as const)(
      "keeps a user's dock move across a %s before quick-action acknowledgement",
      async (navigation) => {
        const storageKey = "kenn-forge-workspace-terminal-layout:ws-1";
        localStorage.setItem(storageKey, persistedTwoSessionWorkflowLayout(runningSession.key, reviewerSession.key));
        const polls: Array<{ callback: () => void; delay: number | undefined }> = [];
        capturePollingIntervals(polls);
        const handoff = deferred<Response>();
        const runCommand = vi.spyOn(mocks.runtime, "runCommand");
        const originalFetch = globalThis.fetch;
        vi.stubGlobal(
          "fetch",
          vi.fn((input: Request | URL | string, init?: RequestInit) => {
            const url = String(input instanceof Request ? input.url : input);
            if (url.includes("agent-handoff")) return handoff.promise;
            if (url.endsWith("/workspaces/ws-2"))
              return Promise.resolve(
                Response.json({ ...workspaceResponse, id: "ws-2", git_head_ref: "feature/switch" }),
              );
            return originalFetch(input, init);
          }),
        );
        mocks.quickActions = [{ label: "Review", agent: "helper", prompt: "Review this change" }];
        const initial = { ...runtimeWithStaleSession(), sessions: [runningSession, reviewerSession] };
        const discovered = { ...initial, sessions: [runningSession, reviewerSession, duplicateAgentSession] };
        mocks.getWorkspaceRuntime.mockResolvedValue(initial);
        const view = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
        const reviewer = await screen.findByRole("tab", { name: /Reviewer/ });
        await fireEvent.click(
          within(reviewer.closest<HTMLElement>('[role="tablist"]')!).getByRole("button", { name: "Quick actions" }),
        );
        const review = within(screen.getByRole("dialog", { name: "Quick actions" })).getByRole("button", {
          name: "Review Helper",
        });
        expect(review.hasAttribute("disabled")).toBe(false);
        await fireEvent.click(review);
        const execution = runCommand.mock.results.at(-1)!.value;
        mocks.getWorkspaceRuntime.mockResolvedValue(discovered);
        await waitFor(() => expect(polls.some((poll) => poll.delay === 3000)).toBe(true));
        polls.find((poll) => poll.delay === 3000)!.callback();
        await fireEvent.click(await screen.findByRole("tab", { name: /Helper 2/ }));
        await fireEvent.click(screen.getByRole("button", { name: "Move Helper 2 to terminal" }));
        await waitFor(() => expect(screen.queryByRole("tab", { name: /Helper 2/ })).toBeNull());
        const moved = JSON.parse(localStorage.getItem(storageKey)!);
        if (navigation === "switch") {
          mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
          await view.rerender({ workspaceId: "ws-2" });
          await screen.findAllByText("feature/switch");
        } else {
          view.unmount();
        }
        const runtimeRefresh = deferred<typeof discovered>();
        mocks.getWorkspaceRuntime.mockReturnValue(runtimeRefresh.promise);
        handoff.resolve(
          Response.json({
            session: duplicateAgentSession,
            initial_message: { state: "delivered", target_key: "helper", message_bytes: 18 },
          }),
        );
        await execution.exit;
        if (navigation === "switch") await view.rerender({ workspaceId: "ws-1" });
        else render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
        await waitFor(() => expect(quickActionLaunches.has("ws-1")).toBe(false));
        const presented = JSON.parse(localStorage.getItem(storageKey)!);
        expect(presented.sessionRegions[duplicateAgentSession.key]).toBe("terminal");
        expect(presented.terminalGroups).toEqual(moved.terminalGroups);
        runtimeRefresh.resolve(discovered);
        await screen.findByRole("tab", { name: /Reviewer/ });
        expect(JSON.parse(localStorage.getItem(storageKey)!).sessionRegions[duplicateAgentSession.key]).toBe(
          "terminal",
        );
      },
    );

    it("preserves saved dock grouping across an unmount while a quick action waits", async () => {
      const storageKey = "kenn-forge-workspace-terminal-layout:ws-1";
      const saved = JSON.parse(persistedSplitWorkflowLayout(runningSession.key, "terminal"));
      saved.workflowMode = "grid";
      saved.tree = {
        type: "split",
        id: "saved-dock-split",
        direction: "horizontal",
        ratio: 0.5,
        first: { type: "leaf", id: "saved-helper", sessionKey: runningSession.key },
        second: { type: "leaf", id: "saved-shell", sessionKey: runningShellSession.key },
      };
      saved.terminalGroups = [
        {
          id: "saved-dock-group",
          activeSessionKey: runningSession.key,
          tree: saved.tree,
        },
      ];
      saved.activeTerminalGroupID = "saved-dock-group";
      saved.activeSessionKey = runningSession.key;
      saved.sessionRegions[runningShellSession.key] = "terminal";
      saved.sessionRegions[reviewerSession.key] = "workflow";
      saved.customSessionLabels[reviewerSession.key] = "My reviewer";
      localStorage.setItem(storageKey, JSON.stringify(saved));
      localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
      const handoff = deferred<Response>();
      const runCommand = vi.spyOn(mocks.runtime, "runCommand");
      const originalFetch = globalThis.fetch;
      vi.stubGlobal(
        "fetch",
        vi.fn((input: Request | URL | string, init?: RequestInit) => {
          if (String(input instanceof Request ? input.url : input).includes("agent-handoff")) return handoff.promise;
          return originalFetch(input, init);
        }),
      );
      const authoritativeRuntime = {
        ...runtimeWithStaleSession(),
        sessions: [runningSession, runningShellSession, reviewerSession],
      };
      mocks.getWorkspaceRuntime.mockReturnValue(new Promise(() => {}));
      runWorkspaceQuickAction(mocks.runtime, "ws-1", "pull_request", {
        label: "Review",
        agent: "helper",
        prompt: "Review this change",
      });
      const execution = runCommand.mock.results.at(-1)!.value;
      const firstView = render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
      await screen.findByText("Launching helper...");
      const placed = JSON.parse(localStorage.getItem(storageKey)!);
      expect(placed.workflowMode).toBe("grid");
      firstView.unmount();

      const runtimeRefresh = deferred<typeof authoritativeRuntime>();
      mocks.getWorkspaceRuntime.mockReturnValue(runtimeRefresh.promise);
      handoff.resolve(
        Response.json({
          session: runningSession,
          initial_message: { state: "delivered", target_key: "helper", message_bytes: 18 },
        }),
      );
      await execution.exit;
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1" } });
      await waitFor(() => expect(quickActionLaunches.has("ws-1")).toBe(false));
      const presented = JSON.parse(localStorage.getItem(storageKey)!);
      expect(presented.sessionRegions).toEqual(placed.sessionRegions);
      expect(presented.terminalGroups).toEqual(placed.terminalGroups);
      expect(presented.workflowMode).toBe("grid");
      expect(presented.customSessionLabels).toEqual(placed.customSessionLabels);

      runtimeRefresh.resolve(authoritativeRuntime);
      await screen.findByRole("tab", { name: /Reviewer/ });
      expect(JSON.parse(localStorage.getItem(storageKey)!).terminalGroups).toEqual(placed.terminalGroups);
    });

    it("retains saved session layout before handoff runtime hydration", async () => {
      const storageKey = "kenn-forge-workspace-terminal-layout:ws-1";
      const saved = JSON.parse(persistedSplitWorkflowLayout(runningSession.key));
      saved.customSessionLabels = { [runningSession.key]: "My agent" };
      localStorage.setItem(storageKey, JSON.stringify(saved));
      const runtimeRefresh = deferred<ReturnType<typeof runtimeWithLaunchTargetsOnly>>();
      mocks.getWorkspaceRuntime.mockReturnValue(runtimeRefresh.promise);
      const session = { ...duplicateAgentSession, kind: "acp" } satisfies RuntimeSession;
      claimForPrs();
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });
      await screen.findByText("Loading workspace runtime...");
      expect(JSON.parse(localStorage.getItem(storageKey)!).customSessionLabels[runningSession.key]).toBe("My agent");
      quickActionLaunches.set("ws-1", { targetKey: "helper", session });
      await screen.findByRole("textbox", { name: "Message agent" });
      const layout = JSON.parse(localStorage.getItem(storageKey)!);
      expect(layout.customSessionLabels[runningSession.key]).toBe("My agent");
      expect(layout.sessionRegions[runningSession.key]).toBe("workflow");
      // The handoff's session alone does not tell the detail header which
      // agents the workspace has.
      expect(getInlineWorkspaceController("prs").launchTargets()).toBeNull();

      runtimeRefresh.resolve({ ...runtimeWithLaunchTargetsOnly(), sessions: [session] });
      await waitFor(() => {
        const authoritativeLayout = JSON.parse(localStorage.getItem(storageKey)!);
        expect(authoritativeLayout.customSessionLabels[runningSession.key]).toBeUndefined();
        expect(authoritativeLayout.sessionRegions[runningSession.key]).toBeUndefined();
      });
      await waitFor(() =>
        expect(getInlineWorkspaceController("prs").launchTargets()).toEqual(
          runtimeWithLaunchTargetsOnly().launch_targets,
        ),
      );
    });

    it("runs a configured quick action from the launcher and closes it", async () => {
      const handoffBodies: unknown[] = [];
      const originalFetch = globalThis.fetch;
      vi.stubGlobal(
        "fetch",
        vi.fn(async (input: Request | URL | string, init?: RequestInit) => {
          const request = input instanceof Request ? input : new Request(String(input), init);
          if (request.url.includes("/workspaces/ws-1/runtime/agent-handoffs")) {
            handoffBodies.push(await request.json());
            return Response.json({
              session: runningSession,
              initial_message: { state: "delivered", target_key: "helper", message_bytes: 18 },
            });
          }
          return originalFetch(input, init);
        }),
      );
      mocks.quickActions = [{ label: "Review", agent: "helper", prompt: "Review this change" }];
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      claimForPrs();
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });

      const dialog = await screen.findByRole("dialog", { name: "Launch a session" });
      await fireEvent.click(within(dialog).getByRole("button", { name: "Review" }));

      await waitFor(() => expect(handoffBodies).toEqual([{ target_key: "helper", message: "Review this change" }]));
      expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();
      expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
    });

    it("keeps the launcher closed when a quick action fails", async () => {
      const handoff = deferred<Response>();
      const runCommand = vi.spyOn(mocks.runtime, "runCommand");
      const originalFetch = globalThis.fetch;
      vi.stubGlobal(
        "fetch",
        vi.fn((input: Request | URL | string, init?: RequestInit) => {
          if (String(input instanceof Request ? input.url : input).includes("agent-handoff")) {
            return handoff.promise;
          }
          return originalFetch(input, init);
        }),
      );
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      runWorkspaceQuickAction(mocks.runtime, "ws-1", "pull_request", {
        label: "Review",
        agent: "codex",
        prompt: "Review this change",
      });
      const execution = runCommand.mock.results.at(-1)!.value;
      claimForPrs();
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });

      await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
      await screen.findByRole("region", { name: "Workflow panes" });
      await waitFor(() => expect(screen.queryByText("Loading workspace runtime...")).toBeNull());
      flushSync();
      expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();
      expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();

      handoff.resolve(Response.json({ title: "Launch failed", status: 400 }, { status: 400 }));
      await execution.exit;
      flushSync();
      expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();
      hostedWorkspaceLauncher("prs")!();
      await screen.findByRole("dialog", { name: "Launch a session" });
    });

    it("consumes a completed quick-action handoff when reopened after its session exits", async () => {
      const runCommand = vi.spyOn(mocks.runtime, "runCommand");
      const originalFetch = globalThis.fetch;
      vi.stubGlobal(
        "fetch",
        vi.fn((input: Request | URL | string, init?: RequestInit) => {
          if (String(input instanceof Request ? input.url : input).includes("agent-handoff")) {
            return Promise.resolve(
              Response.json({
                session: runningSession,
                initial_message: { state: "delivered", target_key: "helper", message_bytes: 18 },
              }),
            );
          }
          return originalFetch(input, init);
        }),
      );
      runWorkspaceQuickAction(mocks.runtime, "ws-1", "pull_request", {
        label: "Review",
        agent: "helper",
        prompt: "Review this change",
      });
      await runCommand.mock.results.at(-1)!.value.exit;
      expect(quickActionLaunches.get("ws-1")?.session).toEqual(runningSession);

      // The session has exited while the workspace was not mounted.
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      claimForPrs();
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });

      await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalled());
      await waitFor(() => expect(quickActionLaunches.has("ws-1")).toBe(false));
      await waitFor(() => expect(screen.queryByText(/Launching Helper/)).toBeNull());
      expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();
      expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();
    });

    it("keeps the launcher closed after a quick action succeeds and its session exits", async () => {
      const eventSources = installEventSourceRecorder();
      const handoff = deferred<Response>();
      const acpSession = { ...runningSession, kind: "acp", target_key: "helper" } satisfies RuntimeSession;
      const runCommand = vi.spyOn(mocks.runtime, "runCommand");
      const originalFetch = globalThis.fetch;
      vi.stubGlobal(
        "fetch",
        vi.fn((input: Request | URL | string, init?: RequestInit) => {
          if (String(input instanceof Request ? input.url : input).includes("agent-handoff")) {
            return handoff.promise;
          }
          return originalFetch(input, init);
        }),
      );
      mocks.quickActions = [{ label: "Review", agent: "helper", prompt: "Review this change" }];
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      runWorkspaceQuickAction(mocks.runtime, "ws-1", "pull_request", {
        label: "Review",
        agent: "helper",
        prompt: "Review this change",
      });
      const execution = runCommand.mock.results.at(-1)!.value;
      claimForPrs();
      render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "prs" as const } });

      await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
      await screen.findByRole("region", { name: "Workflow panes" });
      await waitFor(() => expect(screen.queryByText("Loading workspace runtime...")).toBeNull());
      flushSync();
      expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();
      expect(mocks.launchWorkspaceSession).not.toHaveBeenCalled();

      expect(screen.getByRole("status", { name: "Launching Helper..." })).toBeTruthy();
      hostedWorkspaceLauncher("prs")!();
      const pendingLauncher = await screen.findByRole("dialog", { name: "Launch a session" });
      expect(within(pendingLauncher).getByRole("button", { name: "Review" }).hasAttribute("disabled")).toBe(true);
      expect(within(pendingLauncher).getByRole("button", { name: "Helper" }).hasAttribute("disabled")).toBe(false);
      expect(within(pendingLauncher).getByRole("status").textContent?.trim()).toBe("Launching Helper...");
      expect(screen.queryByRole("status", { name: "Launching Helper..." })).toBeNull();
      await fireEvent.click(within(pendingLauncher).getByRole("button", { name: "Close" }));
      const runtimeRefresh = deferred<ReturnType<typeof runtimeWithLaunchTargetsOnly>>();
      mocks.getWorkspaceRuntime.mockReturnValue(runtimeRefresh.promise);
      handoff.resolve(
        Response.json({
          session: acpSession,
          initial_message: { state: "delivered", target_key: "helper", message_bytes: 18 },
        }),
      );
      // The handoff response can precede the next three-second runtime poll.
      await execution.exit;
      flushSync();
      expect(await screen.findByRole("textbox", { name: "Message agent" })).toBeTruthy();
      expect(screen.queryByText("Launching Helper...")).toBeNull();
      expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();

      hostedWorkspaceLauncher("prs")!();
      const readyLauncher = await screen.findByRole("dialog", { name: "Launch a session" });
      expect(within(readyLauncher).getByRole("button", { name: "Review" }).hasAttribute("disabled")).toBe(false);
      await fireEvent.click(within(readyLauncher).getByRole("button", { name: "Close" }));

      runtimeRefresh.resolve({ ...runtimeWithLaunchTargetsOnly(), sessions: [acpSession] });
      mocks.getWorkspaceRuntime.mockResolvedValue({ ...runtimeWithStaleSession(), sessions: [acpSession] });
      await waitFor(() =>
        expect(latestWorkspaceEventListeners(eventSources)["reconnect.stale"]).toBeTypeOf("function"),
      );
      latestWorkspaceEventListeners(eventSources)["reconnect.stale"]?.();
      await waitFor(() => expect(document.querySelector(".sole-embedded-session")).not.toBeNull());
      expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();

      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      latestWorkspaceEventListeners(eventSources)["reconnect.stale"]?.();
      await waitFor(() => expect(document.querySelector(".sole-embedded-session")).toBeNull());
      expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();
    });

    it.each([undefined, "prs"] as const)(
      "keeps the empty launcher inside the terminal frame (%s)",
      async (paneSurface) => {
        localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
        mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
        claimForPrs();

        render(WorkspaceTerminalView, {
          props: {
            workspaceId: "ws-1",
            paneSurface,
          },
        });

        // The pane's one slot goes to a terminal, not to a surface only used to start
        // one; with nothing to show, the launcher is what opens instead of an empty
        // strip.
        await waitFor(() => expect(screen.getByRole("dialog", { name: /Launch a session/ })).toBeTruthy());
        expect(
          screen
            .getByRole("region", { name: "Workflow panes" })
            .contains(screen.getByRole("dialog", { name: "Launch a session" })),
        ).toBe(true);
        expect(screen.queryByRole("tab", { name: "Home" })).toBeNull();
        if (paneSurface === "prs") expect(coreActions).not.toHaveBeenCalled();
      },
    );

    it("removes the automatic launcher at item intent and never remounts it during promotion", async () => {
      const launchRequest = deferred<typeof runningSession>();
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      mocks.launchWorkspaceSession.mockReturnValue(launchRequest.promise);
      claimForPrs();

      render(WorkspaceTerminalView, {
        props: { workspaceId: "ws-1", paneSurface: "prs" as const },
      });

      await screen.findByRole("dialog", { name: "Launch a session" });
      beginWorkspaceCreate(workspaceItemIdentity, "helper");

      await waitFor(() => expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull());
      expect(screen.getByRole("status", { name: "Launching Helper..." })).toBeTruthy();

      const launcherAppearances: Element[] = [];
      const selector = '[role="dialog"][aria-label="Launch a session"]';
      const observer = new MutationObserver((records) => {
        for (const record of records) {
          for (const node of record.addedNodes) {
            if (!(node instanceof Element)) continue;
            if (node.matches(selector)) launcherAppearances.push(node);
            launcherAppearances.push(...node.querySelectorAll(selector));
          }
        }
      });
      observer.observe(document.body, { childList: true, subtree: true });

      try {
        promoteWorkspaceCreateLaunch(workspaceItemIdentity, "ws-1", undefined);

        await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1));
        expect(screen.queryByRole("dialog", { name: "Launch a session" })).toBeNull();
        expect(launcherAppearances).toHaveLength(0);
      } finally {
        observer.disconnect();
      }
    });

    it("leaves a broken workspace's error on screen instead of covering it with the launcher", async () => {
      // A worktree whose setup failed, or whose tmux server dropped its session,
      // reports zero sessions for the same reason it reports an error. Auto-opening
      // the launcher there covered the error message - and its Retry and Delete, the
      // only two useful actions - with an invitation to start an agent inside
      // something that cannot run one.
      vi.stubGlobal(
        "fetch",
        vi.fn().mockImplementation((input: Request | URL | string) => {
          const { pathname } = new URL(input instanceof Request ? input.url : String(input), "http://localhost");
          if (/\/workspaces\/[^/]+$/.test(pathname)) {
            return Promise.resolve(
              Response.json({
                ...workspaceResponse,
                status: "error",
                error_message: "tmux session is no longer running: kenn-forge-ws-1",
              }),
            );
          }
          return Promise.resolve(Response.json({}));
        }),
      );
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      claimForPrs();

      render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });

      await waitFor(() => expect(screen.getByText(/tmux session is no longer running/)).toBeTruthy());
      expect(screen.queryByRole("dialog", { name: /Launch a session/ })).toBeNull();
    });

    it("stays away while a workspace is still being created", async () => {
      // Retry leaves the workspace "creating" while the runtime the view still holds
      // -- zero sessions, from before the failure -- says it has nothing to show.
      // Refusing only "error" would put the launcher over a half-built worktree.
      vi.stubGlobal(
        "fetch",
        vi.fn().mockImplementation((input: Request | URL | string) => {
          const { pathname } = new URL(input instanceof Request ? input.url : String(input), "http://localhost");
          if (/\/workspaces\/[^/]+$/.test(pathname)) {
            return Promise.resolve(Response.json({ ...workspaceResponse, status: "creating" }));
          }
          return Promise.resolve(Response.json({}));
        }),
      );
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      claimForPrs();

      render(WorkspaceTerminalView, {
        props: { workspaceId: "ws-1", paneSurface: "prs" as const },
      });
      render(WorkspacePaneControls);

      await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalled());
      await waitFor(() => expect(screen.queryByRole("dialog", { name: /Launch a session/ })).toBeNull());
      expect(screen.queryByRole("button", { name: "Launch session" })).toBeNull();
    });

    it("gives a recovered workspace its launcher back", async () => {
      // The view withdrew the launcher itself when the workspace broke under it, so
      // the once-per-workspace marker has to come off with it. Kept, it would spend
      // the workspace's one automatic launcher on a state that refused to show it,
      // and the workspace that recovers -- setup finished, still nothing running --
      // would come back with nothing on screen and no way to know why.
      const eventSources = installEventSourceRecorder();
      let status = "ready";
      vi.stubGlobal(
        "fetch",
        vi.fn().mockImplementation((input: Request | URL | string) => {
          const { pathname } = new URL(input instanceof Request ? input.url : String(input), "http://localhost");
          if (/\/workspaces\/[^/]+$/.test(pathname)) {
            return Promise.resolve(
              Response.json({
                ...workspaceResponse,
                status,
                error_message: status === "error" ? "tmux session is no longer running: kenn-forge-ws-1" : null,
              }),
            );
          }
          return Promise.resolve(Response.json({}));
        }),
      );
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      claimForPrs();

      render(WorkspaceTerminalView, {
        props: { workspaceId: "ws-1", paneSurface: "prs" as const },
      });
      await waitFor(() => expect(screen.getByRole("dialog", { name: /Launch a session/ })).toBeTruthy());

      // The tmux server drops the session out from under a workspace the view is
      // already showing a launcher for.
      status = "error";
      await waitFor(() =>
        expect(latestWorkspaceEventListeners(eventSources)["reconnect.stale"]).toBeTypeOf("function"),
      );
      latestWorkspaceEventListeners(eventSources)["reconnect.stale"]?.();
      await waitFor(() => expect(screen.getByText(/tmux session is no longer running/)).toBeTruthy());
      expect(screen.queryByRole("dialog", { name: /Launch a session/ })).toBeNull();

      status = "ready";
      latestWorkspaceEventListeners(eventSources)["reconnect.stale"]?.();
      await waitFor(() => expect(screen.getByRole("dialog", { name: /Launch a session/ })).toBeTruthy());
    });

    it("leaves a docked terminal alone instead of covering it with the launcher", async () => {
      localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
      localStorage.setItem(
        "kenn-forge-workspace-terminal-layout:ws-1",
        persistedSplitWorkflowLayout("ws-1_shell_a", "terminal"),
      );
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTerminalSession());
      claimForPrs();

      render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });

      // The sole-session surface replaces the dock panel without changing the
      // launcher's rule: the terminal is on screen, so the overlay stays away.
      await waitFor(() => expect(document.querySelector(".sole-embedded-session")).not.toBeNull());
      expect(screen.queryByRole("dialog", { name: /Launch a session/ })).toBeNull();
    });

    it("leaves a running workspace's sessions on screen instead of the launcher", async () => {
      localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
      localStorage.setItem("kenn-forge-workspace-terminal-layout:ws-1", persistedSplitWorkflowLayout("ws-1:helper"));
      claimForPrs();

      render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });

      // A remembered Home tab names a tab that does not exist here, so the session
      // takes its place directly rather than the overlay covering a live terminal.
      await waitFor(() => expect(document.querySelector(".sole-embedded-session")).not.toBeNull());
      expect(screen.queryByRole("dialog", { name: /Launch a session/ })).toBeNull();
    });

    it("closes on a successful launch and stays open when one fails", async () => {
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      mocks.launchWorkspaceSession.mockRejectedValueOnce(new Error("helper not on PATH"));
      claimForPrs();

      render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });

      const dialog = await screen.findByRole("dialog", { name: /Launch a session/ });
      await fireEvent.click(within(dialog).getByRole("button", { name: /Helper/ }));

      // A failed launch leaves nothing to show, so closing the overlay would strand
      // the user on an empty pane with the error out of sight.
      await waitFor(() => expect(mocks.showFlash).toHaveBeenCalled());
      expect(screen.getByRole("dialog", { name: /Launch a session/ })).toBeTruthy();

      mocks.launchWorkspaceSession.mockResolvedValueOnce(runningSession);
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithStaleSession());
      await fireEvent.click(within(dialog).getByRole("button", { name: /Helper/ }));

      await waitFor(() => expect(screen.queryByRole("dialog", { name: /Launch a session/ })).toBeNull());
      await waitFor(() => expect(document.querySelector(".sole-embedded-session")).not.toBeNull());
    });

    it("shows a launch on its card while the launcher is open and in the frame once it closes", async () => {
      const launchRequest = deferred<typeof runningSession>();
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      mocks.launchWorkspaceSession.mockReturnValue(launchRequest.promise);
      claimForPrs();

      render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });

      const dialog = await screen.findByRole("dialog", { name: /Launch a session/ });
      await fireEvent.click(within(dialog).getByRole("button", { name: /Helper/ }));
      await waitFor(() => expect(mocks.launchWorkspaceSession).toHaveBeenCalledTimes(1));

      expect(within(dialog).getByRole("status").textContent?.trim()).toBe("Launching Helper...");
      expect(screen.queryByRole("status", { name: "Launching Helper..." })).toBeNull();

      await fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));

      expect(screen.queryByRole("dialog", { name: /Launch a session/ })).toBeNull();
      expect(screen.getByRole("status", { name: "Launching Helper..." })).toBeTruthy();

      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithStaleSession());
      launchRequest.resolve(runningSession);
      await waitFor(() => expect(screen.queryByRole("status", { name: "Launching Helper..." })).toBeNull());
    });

    it("keeps the frame status when the open launcher has no card for the launching target", async () => {
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      claimForPrs();

      render(WorkspaceTerminalView, {
        props: { workspaceId: "ws-1", paneSurface: "prs" as const },
      });

      await screen.findByRole("dialog", { name: /Launch a session/ });
      beginWorkspaceCreate(workspaceItemIdentity, "retired-agent");
      await waitFor(() => expect(screen.queryByRole("dialog", { name: /Launch a session/ })).toBeNull());

      hostedWorkspaceLauncher("prs")!();

      const dialog = await screen.findByRole("dialog", { name: /Launch a session/ });
      expect(within(dialog).getByRole("status").textContent?.trim()).toBe("");
      expect(screen.getByRole("status", { name: "Launching retired-agent..." })).toBeTruthy();
    });

    it("takes back an auto-opened launcher once a session shows up", async () => {
      const eventSources = installEventSourceRecorder();
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      claimForPrs();

      render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });

      await screen.findByRole("dialog", { name: /Launch a session/ });

      // A reconnect (or a first runtime load that lands before its sessions do)
      // reports zero sessions for a moment. The launcher opened over that gap is
      // ours to take back, or it sits on top of the terminal it stood in for.
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithStaleSession());
      await waitFor(() =>
        expect(latestWorkspaceEventListeners(eventSources)["reconnect.stale"]).toBeTypeOf("function"),
      );
      latestWorkspaceEventListeners(eventSources)["reconnect.stale"]?.();

      await waitFor(() => expect(document.querySelector(".sole-embedded-session")).not.toBeNull());
      await waitFor(() => expect(screen.queryByRole("dialog", { name: /Launch a session/ })).toBeNull());
    });

    it("keeps a successful launch when the follow-up runtime reload fails", async () => {
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      claimForPrs();

      render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });

      const dialog = await screen.findByRole("dialog", { name: /Launch a session/ });
      const launchRequest = deferred<typeof runningSession>();
      const launchStarted = deferred<void>();
      mocks.launchWorkspaceSession.mockImplementationOnce(() => {
        launchStarted.resolve();
        return launchRequest.promise;
      });
      await fireEvent.click(within(dialog).getByRole("button", { name: /Helper/ }));
      await launchStarted.promise;
      const runtimeReload = Promise.withResolvers<ReturnType<typeof runtimeWithLaunchTargetsOnly>>();
      mocks.getWorkspaceRuntime.mockReturnValueOnce(runtimeReload.promise);
      launchRequest.resolve(runningSession);

      // The launch response already identifies the running session. A redundant
      // read must not delay the confirmed session or keep the picker open.
      await waitFor(() => expect(document.querySelector(".sole-embedded-session")).not.toBeNull());
      await waitFor(() => expect(screen.queryByRole("dialog", { name: /Launch a session/ })).toBeNull());
      runtimeReload.reject(new Error("runtime unavailable"));
      await new Promise((resolve) => setTimeout(resolve, 0));

      expect(document.querySelector(".sole-embedded-session")).not.toBeNull();
      expect(mocks.showFlash).not.toHaveBeenCalled();
    });

    it("replays a successful launch after remount without discarding a retained peer", async () => {
      mocks.getWorkspaceRuntime.mockResolvedValue({
        ...runtimeWithLaunchTargetsOnly(),
        sessions: [reviewerSession],
      });
      claimForPrs();

      const firstView = render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });
      await waitFor(() => expect(hostedWorkspaceControls()).not.toBeNull());
      await waitFor(() => expect(mountedSessions()).toHaveLength(1));
      await waitFor(() => expect(sockets).toHaveLength(1));
      const peerHostKey = mountedSessions()[0]!.hostKey;
      const peerSocket = sockets[0]!;
      await waitFor(() => expect(peerSocket.runListenersAttached).toBe(true));
      render(WorkspacePaneControls);

      await fireEvent.click(screen.getByRole("button", { name: "Launch session" }));
      const dialog = await screen.findByRole("dialog", { name: /Launch a session/ });
      const launchRequest = deferred<typeof runningSession>();
      const launchStarted = deferred<void>();
      mocks.launchWorkspaceSession.mockImplementationOnce(() => {
        launchStarted.resolve();
        return launchRequest.promise;
      });
      await fireEvent.click(within(dialog).getByRole("button", { name: /Helper/ }));
      await launchStarted.promise;

      const runtimeReload = Promise.withResolvers<ReturnType<typeof runtimeWithLaunchTargetsOnly>>();
      mocks.getWorkspaceRuntime.mockReturnValue(runtimeReload.promise);
      await firstView.rerender({
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
        showView: false,
      });
      await waitFor(() => expect(isSessionClaimed(peerHostKey)).toBe(false));
      expect(peerSocket.close).not.toHaveBeenCalled();
      launchRequest.resolve(runningSession);
      await new Promise((resolve) => setTimeout(resolve, 0));
      expect(peerSocket.close).not.toHaveBeenCalled();

      await firstView.rerender({
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
        showView: true,
      });

      await waitFor(() => expect(activeHostedSession("prs")?.label).toBe("Helper"));
      expect(screen.queryByRole("dialog", { name: /Launch a session/ })).toBeNull();
      expect(mountedSessions().some((session) => session.hostKey === peerHostKey)).toBe(true);
      expect(peerSocket.close).not.toHaveBeenCalled();

      runtimeReload.reject(new Error("runtime unavailable"));
      await new Promise((resolve) => setTimeout(resolve, 0));
      expect(activeHostedSession("prs")?.label).toBe("Helper");
      expect(mountedSessions().some((session) => session.hostKey === peerHostKey)).toBe(true);
      expect(peerSocket.close).not.toHaveBeenCalled();
    });

    it("keeps a successful launch when the follow-up reload returns an API problem", async () => {
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      claimForPrs();

      render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });

      const dialog = await screen.findByRole("dialog", { name: /Launch a session/ });
      const launchRequest = deferred<typeof runningSession>();
      const launchStarted = deferred<void>();
      mocks.launchWorkspaceSession.mockImplementationOnce(() => {
        launchStarted.resolve();
        return launchRequest.promise;
      });
      await fireEvent.click(within(dialog).getByRole("button", { name: /Helper/ }));
      await launchStarted.promise;
      mocks.getWorkspaceRuntime.mockResolvedValueOnce(
        Response.json({ code: "serviceUnavailable", detail: "Runtime authority is unavailable" }, { status: 503 }),
      );
      launchRequest.resolve(runningSession);

      await waitFor(() => expect(document.querySelector(".sole-embedded-session")).not.toBeNull());
      await waitFor(() => expect(screen.queryByRole("dialog", { name: /Launch a session/ })).toBeNull());
      expect(mocks.showFlash).not.toHaveBeenCalled();
    });

    it("does not carry an open launcher into the next workspace", async () => {
      serveAnyWorkspace();
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      claimForPrs();

      const { rerender } = render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });

      await screen.findByRole("dialog", { name: /Launch a session/ });

      // One embedded view serves every selection on the surface, so the overlay
      // has to belong to the workspace it was opened for - otherwise it covers the
      // next one's live terminal, and the once-per-workspace guard would refuse to
      // open the launcher that workspace actually needs.
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithStaleSession());
      await rerender({ workspaceId: "ws-2", paneSurface: "prs" as const });

      await waitFor(() => expect(screen.queryByRole("dialog", { name: /Launch a session/ })).toBeNull());
    });

    it("auto-opens again for a workspace visited after another one", async () => {
      serveAnyWorkspace();
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
      claimForPrs();

      const { rerender } = render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });

      // Dismissed for ws-1, so ws-1 must not get another one...
      await screen.findByRole("dialog", { name: /Launch a session/ });
      await fireEvent.keyDown(window, { key: "Escape" });
      await waitFor(() => expect(screen.queryByRole("dialog", { name: /Launch a session/ })).toBeNull());

      // ...but ws-2 has never been offered one.
      await rerender({ workspaceId: "ws-2", paneSurface: "prs" as const });
      await screen.findByRole("dialog", { name: /Launch a session/ });
      await fireEvent.keyDown(window, { key: "Escape" });
      await waitFor(() => expect(screen.queryByRole("dialog", { name: /Launch a session/ })).toBeNull());

      await rerender({ workspaceId: "ws-1", paneSurface: "prs" as const });

      // Back on ws-1, whose launcher the user already dismissed. A single-slot
      // memory forgets ws-1 the moment ws-2 is offered one, and reopening here
      // traps the user in an overlay they closed.
      // Settled: the runtime for ws-1 has been applied again and nothing reopened.
      await waitFor(() => expect(document.querySelector(".terminal-view")).not.toBeNull());
      expect(screen.queryByRole("dialog", { name: /Launch a session/ })).toBeNull();
    });

    it("hands the palette an opener only while a pane is hosting the workspace", async () => {
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithStaleSession());
      claimForPrs();

      const { unmount } = render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });

      // A palette command sees stores, not components, and the overlay state lives
      // in the view.
      await waitFor(() => expect(hostedWorkspaceLauncher("prs")).not.toBeNull());
      expect(hostedWorkspaceLauncher("issues")).toBeNull();

      unmount();
      await waitFor(() => expect(hostedWorkspaceLauncher("prs")).toBeNull());
    });
  });

  it("selects a replayed launch on the standalone workspace before runtime hydration", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());

    const firstView = render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1" },
    });

    await screen.findByRole("button", { name: "Workspace info" });
    const launchRequest = deferred<typeof runningSession>();
    const launchStarted = deferred<void>();
    mocks.launchWorkspaceSession.mockImplementationOnce(() => {
      launchStarted.resolve();
      return launchRequest.promise;
    });
    const launchButton = screen.getByRole("button", { name: "Launch" });
    await fireEvent.click(launchButton);
    await fireEvent.click(
      within(screen.getByRole("dialog", { name: "Run configurations" })).getByRole("button", { name: "Helper" }),
    );
    await launchStarted.promise;

    firstView.unmount();
    launchRequest.resolve(runningSession);
    await new Promise((resolve) => setTimeout(resolve, 0));

    const workspaceReload = Promise.withResolvers<Response>();
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: Request | URL | string) => {
        const { pathname } = new URL(input instanceof Request ? input.url : String(input), "http://localhost");
        if (pathname.endsWith("/workspaces/ws-1")) return workspaceReload.promise;
        if (pathname.endsWith("/api/v1/workspaces")) {
          return Promise.resolve(Response.json({ workspaces: [workspaceResponse] }));
        }
        return Promise.resolve(Response.json({}));
      }),
    );
    const runtimeReload = Promise.withResolvers<ReturnType<typeof runtimeWithLaunchTargetsOnly>>();
    mocks.getWorkspaceRuntime.mockReturnValue(runtimeReload.promise);
    render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1" },
    });

    await new Promise((resolve) => setTimeout(resolve, 0));
    workspaceReload.resolve(Response.json(workspaceResponse));

    const sessionTab = await screen.findByRole("tab", { name: /Helper/ });
    expect(sessionTab.getAttribute("aria-selected")).toBe("true");
    await waitFor(() => expect(sockets.some((socket) => socket.url.includes(runningSession.key))).toBe(true));

    runtimeReload.reject(new Error("runtime unavailable"));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(sessionTab.getAttribute("aria-selected")).toBe("true");
    expect(mocks.showFlash).not.toHaveBeenCalled();
  });

  it("can reopen the launcher in an empty flattened detail pane", async () => {
    navigate("/issues");
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithLaunchTargetsOnly());
    getPaneLayoutStore("issues").notePaneRender({
      activeInputTabKey: "workspace",
      flattened: true,
      editableTabs: [],
      onScreenTabs: ["workspace"],
      soloChromeTabs: [],
    });
    render(WorkspaceTerminalView, { props: { workspaceId: "ws-1", paneSurface: "issues" } });
    const launcher = await screen.findByRole("dialog", { name: "Launch a session" });
    await fireEvent.click(within(launcher).getByRole("button", { name: "Close" }));
    await fireEvent.click(screen.getByRole("button", { name: "Launch session" }));
    expect(await screen.findByRole("dialog", { name: "Launch a session" })).toBeTruthy();
  });

  it("keeps its controls in the title row when the detail surface is flattened", async () => {
    claimForPrs();
    // What a narrow detail surface reports: one strip for every pane, per-leaf
    // chrome suppressed, so the pane has nowhere to hang a controls button and no
    // tab of its own to name the session.
    getPaneLayoutStore("prs").notePaneRender({
      activeInputTabKey: "workspace",
      flattened: true,
      editableTabs: [],
      onScreenTabs: ["workspace"],
      soloChromeTabs: [],
    });
    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    // Even with a single session, dropping the chrome here would strip the only
    // route to presets, zoom, terminal options, launch and delete.
    await screen.findByRole("button", { name: "Terminal options" });
    const header = screen.getByRole("button", { name: "Delete" }).closest(".header-bar")!;
    expect(within(header as HTMLElement).getByRole("button", { name: "Terminal options" })).toBeTruthy();
  });

  it("publishes the dock's session while the dock is open", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      persistedSplitWorkflowLayout("ws-1_shell_a", "terminal"),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTerminalSession());
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    await waitFor(() =>
      expect(activeHostedSession("prs")?.paneKey).toBe(sessionPaneKey("ws-1", undefined, "ws-1_shell_a")),
    );
  });

  it("shows a sole session whose dock was collapsed, and treats it as current", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      JSON.stringify({
        ...JSON.parse(persistedSplitWorkflowLayout("ws-1_shell_a", "terminal")),
        open: false,
      }),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTerminalSession());
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    // A pane with one session shows it whatever region it was parked in: the
    // alternative is a pane rendering nothing but a collapsed dock bar.
    await waitFor(() => expect(document.querySelector(".sole-embedded-session")).not.toBeNull());
    // And it must be the current one, or the keyboard commands report no session to
    // promote while the user is looking straight at it.
    await waitFor(() => expect(activeHostedSession("prs")?.label).toBe("Shell"));
  });

  it("mounts a session the workflow tree is already showing, with no click first", async () => {
    // Opening a PR whose workspace already has an agent running: its session is the
    // active tab of a workflow leaf before the user touches anything. Mounting used
    // to happen only in the tab strip's select handler, so that pane came up empty
    // and stayed empty until something re-selected the tab -- which read as a broken
    // pane rather than one that needed a click.
    //
    // TWO sessions on purpose. With one, the pane renders it through the sole-session
    // path, which goes nowhere near the workflow tree - so a single session would pass
    // this whether the mounting effect exists or not.
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      JSON.stringify({
        version: 1,
        open: false,
        dock: "bottom",
        height: 300,
        activeSessionKey: null,
        tree: null,
        sessionRegions: { "ws-1:helper": "workflow", "ws-1:reviewer": "workflow" },
        workflowMode: "tabs",
        workflowTree: {
          type: "split",
          id: "wf-split",
          direction: "horizontal",
          ratio: 0.5,
          first: {
            type: "leaf",
            id: "wf-helper",
            tabs: ["session:ws-1:helper"],
            activeTabKey: "session:ws-1:helper",
          },
          second: {
            type: "leaf",
            id: "wf-reviewer",
            tabs: ["session:ws-1:reviewer"],
            activeTabKey: "session:ws-1:reviewer",
          },
        },
        terminalGroups: [],
      }),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    // One per rendered leaf: what the tree shows is what has a terminal.
    await waitFor(() => expect(document.querySelectorAll(".session-terminal-slot").length).toBe(2));
    expect(document.querySelector(".sole-embedded-session")).toBeNull();
  });

  it("publishes a collapsed dock's session without making it current", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "session:ws-1:helper");
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      JSON.stringify({
        version: 1,
        open: false,
        dock: "bottom",
        height: 300,
        activeSessionKey: "ws-1_shell_a",
        tree: { type: "leaf", id: "dock-leaf", sessionKey: "ws-1_shell_a" },
        sessionRegions: { "ws-1:helper": "workflow", "ws-1_shell_a": "terminal" },
        workflowMode: "tabs",
        workflowTree: { type: "leaf", id: "wf-leaf", tabKey: "session:ws-1:helper" },
      }),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue({
      launch_targets: [],
      sessions: [runningSession, runningShellSession],
    });
    claimForPrs();

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    // Two sessions, so the pane keeps its chrome and the collapsed dock really does
    // render nothing: promoting its session by keyboard would move a terminal the
    // user cannot see. Its pane is still offered, since promoting from the strip is
    // a different, deliberate act.
    await waitFor(() => expect(getInlineWorkspaceController("prs").promotableSessions()).toHaveLength(2));
    expect(activeHostedSession("prs")?.label).toBe("Helper");
  });

  it("releases external input ownership when the hosted view leaves a surface", async () => {
    const layout = getPaneLayoutStore("prs");
    const { rerender } = render(WorkspaceTerminalView, {
      props: { workspaceId: "ws-1", paneSurface: "prs" as const },
    });
    layout.setExternalInputActive(true);
    expect(layout.externalInputActive()).toBe(true);

    await rerender({ workspaceId: "ws-1", paneSurface: undefined });

    expect(layout.externalInputActive()).toBe(false);
  });

  describe("promoted sessions", () => {
    it("keeps runtime polling active for a promoted pane while its workspace host is parked", async () => {
      const intervals: Array<{ callback: () => void; delay: number | undefined }> = [];
      capturePollingIntervals(intervals);
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());
      claimForPrs();
      const paneKey = promoteSession("prs", "ws-1:helper");
      getPaneLayoutStore("prs").notePaneRender({
        activeInputTabKey: paneKey,
        editableTabs: [paneKey, "workspace"],
        onScreenTabs: [paneKey],
        flattened: false,
        soloChromeTabs: [],
      });
      render(WorkspaceTerminalView, {
        props: { workspaceId: "ws-1", paneSurface: "prs" as const, hostVisible: false },
      });
      await screen.findByRole("tab", { name: /Reviewer/ });
      await waitFor(() => expect(intervals).toHaveLength(1));
      const readsBeforePoll = mocks.getWorkspaceRuntime.mock.calls.length;

      intervals[0]!.callback();

      await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(readsBeforePoll + 1));
    });

    it("leaves a connected focused workflow terminal to the pool during promotion", async () => {
      localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "session:ws-1:helper");
      localStorage.setItem(
        "kenn-forge-workspace-terminal-layout:ws-1",
        persistedTwoSessionWorkflowLayout("ws-1:helper", "ws-1:reviewer"),
      );
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());
      claimForPrs();
      noteWorkspacePaneRendered("prs");

      render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });

      const terminal = await waitFor(() => {
        const element = document.querySelector<HTMLElement>(
          '[data-pane-key="session:ws-1:helper"] .terminal-container',
        );
        expect(element).not.toBeNull();
        return element!;
      });
      const focusTarget = document.createElement("textarea");
      terminal.append(focusTarget);
      focusTarget.focus();
      await waitFor(() =>
        expect(document.querySelector(".workspace-stage .tabbed-panel-leaf.input-active")).not.toBeNull(),
      );

      const layout = getPaneLayoutStore("prs");
      const paneKey = sessionPaneKey("ws-1", undefined, "ws-1:helper");
      expect(promoteSessionBesideWorkspace(layout, paneKey)).toBe(true);

      await waitFor(() => expect(layout.hasTab(paneKey)).toBe(true));
      await waitFor(() => expect(terminal.closest(".workspace-stage")).toBeNull());
      await new Promise((resolve) => setTimeout(resolve, 0));
      expect(document.activeElement).not.toBe(document.querySelector(".terminal-view"));
      expect(focusTarget.isConnected).toBe(true);
    });

    it.each(["New terminal", "Split terminal right", "Split terminal down"])(
      "counts a %s launch from the external dock",
      async (action) => {
        localStorage.setItem(
          "kenn-forge-workspace-terminal-layout:ws-1",
          JSON.stringify({
            version: 1,
            open: true,
            dock: "bottom",
            height: 300,
            activeSessionKey: "ws-1_shell_a",
            tree: { type: "leaf", id: "dock-leaf", sessionKey: "ws-1_shell_a" },
            sessionRegions: { "ws-1:helper": "workflow", "ws-1_shell_a": "terminal" },
          }),
        );
        mocks.getWorkspaceRuntime.mockResolvedValue({
          launch_targets: [],
          sessions: [runningSession, runningShellSession],
        });
        mocks.launchWorkspaceSession.mockResolvedValue(relaunchedShellSession);
        claimForPrs();
        noteWorkspacePaneRendered("prs");
        promoteSession("prs", "ws-1:helper");
        render(WorkspaceTerminalView, {
          props: { workspaceId: "ws-1", paneSurface: "prs", hostVisible: false },
        });
        const dock = await screen.findByRole("region", { name: "Terminal panel" });
        expect(dock.closest(".terminal-view")).toBeNull();
        expect(coreActions).not.toHaveBeenCalled();

        await fireEvent.click(within(dock).getByRole("button", { name: action }));
        await waitFor(() =>
          expect(mocks.launchWorkspaceSession).toHaveBeenCalledWith("ws-1", "plain_shell", { region: "terminal" }),
        );
        await waitFor(() =>
          expect(coreActions).toHaveBeenCalledExactlyOnceWith(
            { event: "workspace_opened", properties: { item_type: "pull_request", surface: "web" } },
            expect.anything(),
          ),
        );
      },
    );

    it("gives a parked row-only dock the sole workspace actions and live dialogs", async () => {
      localStorage.setItem(
        "kenn-forge-workspace-terminal-layout:ws-1",
        JSON.stringify({
          version: 1,
          open: true,
          dock: "bottom",
          height: 300,
          activeSessionKey: "ws-1_shell_a",
          tree: { type: "leaf", id: "dock-leaf", sessionKey: "ws-1_shell_a" },
          sessionRegions: {
            "ws-1:helper": "workflow",
            "ws-1_shell_a": "terminal",
          },
          workflowMode: "tabs",
          workflowTree: {
            type: "leaf",
            id: "wf-session",
            tabs: ["session:ws-1:helper"],
            activeTabKey: "session:ws-1:helper",
          },
          customSessionLabels: {},
        }),
      );
      mocks.getWorkspaceRuntime.mockResolvedValue({
        launch_targets: [],
        sessions: [runningSession, runningShellSession],
      });
      claimForPrs();
      noteWorkspacePaneRendered("prs");
      const paneKey = promoteSession("prs", "ws-1:helper");

      render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
          hostVisible: false,
        },
      });

      const controller = getInlineWorkspaceController("prs");
      await waitFor(() => expect(controller.workspacePaneRowOnly()).toBe(true));
      expect(controller.dockRow()).not.toBeNull();

      const externalDock = await screen.findByRole("region", { name: "Terminal panel" });
      const layout = getPaneLayoutStore("prs");
      expect(layout.externalInputActive()).toBe(false);
      await fireEvent.wheel(externalDock);
      await fireEvent.pointerDown(externalDock);
      expect(layout.externalInputActive()).toBe(false);
      expect(externalDock.classList.contains("input-active")).toBe(false);

      await fireEvent.focusIn(externalDock);
      expect(layout.externalInputActive()).toBe(true);
      expect(externalDock.classList.contains("input-active")).toBe(true);

      layout.noteFocused(paneKey);
      expect(layout.externalInputActive()).toBe(true);

      await fireEvent.focusOut(externalDock, { relatedTarget: document.body });
      expect(layout.externalInputActive()).toBe(false);
      expect(externalDock.classList.contains("input-active")).toBe(false);

      // Delete sits in every pane of the workspace, so a second pane's controls
      // offer it too.
      render(WorkspacePaneControls);
      expect(screen.getAllByRole("button", { name: /^Delete workspace / })).toHaveLength(2);
      expect(screen.getAllByRole("button", { name: "Workspace controls" })).toHaveLength(2);

      await fireEvent.click(within(externalDock).getByRole("button", { name: /^Delete workspace / }));
      const deleteDialog = await screen.findByRole("dialog", { name: "Delete workspace?" });
      await fireEvent.click(within(deleteDialog).getByRole("button", { name: "Cancel" }));

      await fireEvent.click(within(externalDock).getByRole("button", { name: "Workspace controls" }));
      const controls = await screen.findByRole("dialog", { name: "Workspace controls" });
      await fireEvent.click(within(controls).getByRole("button", { name: "Launch session" }));
      const launcher = await screen.findByRole("dialog", { name: "Launch a session" });
      await fireEvent.click(within(launcher).getByRole("button", { name: "Close" }));

      await fireEvent.click(within(externalDock).getByRole("button", { name: "Move Shell to a pane" }));
      const shellPaneKey = sessionPaneKey("ws-1", undefined, "ws-1_shell_a");
      await waitFor(() => expect(layout.hasTab(shellPaneKey)).toBe(true));

      layout.demoteTab(shellPaneKey);
      layout.demoteTab(paneKey);
      await waitFor(() => expect(controller.workspacePaneRowOnly()).toBe(false));
      expect(controller.dockRow()).toBeNull();
    });

    it("masks a promoted session out of the workflow strip and gives back its placement on demote", async () => {
      localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "session:ws-1:reviewer");
      localStorage.setItem(
        "kenn-forge-workspace-terminal-layout:ws-1",
        persistedTwoSessionWorkflowLayout("ws-1:reviewer", "ws-1:helper"),
      );
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());
      const paneKey = promoteSession("prs", "ws-1:helper");

      render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });

      const reviewerTab = await screen.findByRole("tab", { name: /Reviewer/ });
      // The detail pane is showing this session, so the container must not show it
      // too: two slots for one terminal race for it and one renders empty.
      expect(screen.queryByRole("tab", { name: /Helper/ })).toBeNull();

      getPaneLayoutStore("prs").demoteTab(paneKey);

      const helperTab = await screen.findByRole("tab", { name: /Helper/ });
      // Its own leaf, not merged into the other session's. Masking must not prune
      // the stored tree, or a demotion returns the session to the region and loses
      // the place the user put it in.
      expect(helperTab.closest('[role="tablist"]')).not.toBe(reviewerTab.closest('[role="tablist"]'));
    });

    it("keeps a promoted session's terminal live without a tab of its own", async () => {
      localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
      localStorage.setItem("kenn-forge-workspace-terminal-layout:ws-1", persistedSplitWorkflowLayout("ws-1:helper"));
      promoteSession("prs", "ws-1:helper");

      render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });

      // Nothing in the container renders it, so only the pool can: a promoted
      // session that is not mounted leaves the detail pane's slot empty.
      await waitFor(() =>
        expect(sockets.some((socket) => socket.url.includes("/sessions/ws-1:helper/terminal"))).toBe(true),
      );
    });

    it("masks a promoted session out of the terminal dock too", async () => {
      localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
      localStorage.setItem(
        "kenn-forge-workspace-terminal-layout:ws-1",
        persistedSplitWorkflowLayout("ws-1_shell_a", "terminal"),
      );
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTerminalSession());
      const paneKey = promoteSession("prs", "ws-1_shell_a");
      claimForPrs();
      noteWorkspacePaneRendered("prs");

      render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });

      // A masked leaf must be pruned, not left rendering the dock's
      // session-unavailable placeholder for a session that is alive elsewhere -
      // and an emptied dock collapses rather than sitting open on nothing.
      await screen.findByRole("button", { name: "Open terminal panel" });
      expect(screen.queryByText("Session unavailable")).toBeNull();

      getPaneLayoutStore("prs").demoteTab(paneKey);
      // Back in the dock as the embedded pane's sole session, which renders
      // chrome-free: no dock row at all, and still no placeholder.
      await waitFor(() => {
        expect(document.querySelector(".terminal-panel")).toBeNull();
      });
      expect(screen.queryByText("Session unavailable")).toBeNull();
    });

    it("promotes a docked session from its own control", async () => {
      localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
      localStorage.setItem(
        "kenn-forge-workspace-terminal-layout:ws-1",
        persistedSplitWorkflowLayout("ws-1_shell_a", "terminal"),
      );
      // Two, because the per-session header carrying this control only renders
      // once the dock holds more than one session.
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoTerminalSessions());
      claimForPrs();
      noteWorkspacePaneRendered("prs");

      render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });

      const promote = await screen.findByRole("button", { name: "Move Shell to a pane" });
      await fireEvent.click(promote);

      const layout = getPaneLayoutStore("prs");
      const paneKey = sessionPaneKey("ws-1", undefined, "ws-1_shell_a");
      expect(layout.hasTab(paneKey)).toBe(true);
      // Its own leaf beside the workspace pane, the same placement the palette
      // command uses: a tab stacked behind the workspace pane would look like the
      // control did nothing.
      expect(layout.leafIDForTab(paneKey)).not.toBe(layout.leafIDForTab("workspace"));
      // And masked out of the dock it came from; where the dock puts what is left
      // is the masking tests' subject, not this one's.
      await waitFor(() => expect(screen.queryByRole("button", { name: "Move Shell to a pane" })).toBeNull());
    });

    it("keeps the only docked session available to pane commands without dock chrome", async () => {
      localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
      localStorage.setItem(
        "kenn-forge-workspace-terminal-layout:ws-1",
        persistedSplitWorkflowLayout("ws-1_shell_a", "terminal"),
      );
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTerminalSession());
      claimForPrs();
      noteWorkspacePaneRendered("prs");

      render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
          paneSurface: "prs" as const,
        },
      });

      const paneKey = sessionPaneKey("ws-1", undefined, "ws-1_shell_a");
      await waitFor(() =>
        expect(getInlineWorkspaceController("prs").promotableSessions()).toEqual([{ paneKey, label: "Shell" }]),
      );
      expect(screen.queryByRole("button", { name: "Move Shell to a pane" })).toBeNull();
      // The dock stays on screen in a chrome-free pane, except here: the sole session
      // IS the dock's, so the stage is already showing it. A dock underneath would
      // aim a second slot at the same registry key, and one terminal host cannot be
      // in two places at once.
      expect(screen.queryByRole("region", { name: "Terminal panel" })).toBeNull();
    });

    it("offers no promote control on the standalone Workspaces tab", async () => {
      localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
      localStorage.setItem(
        "kenn-forge-workspace-terminal-layout:ws-1",
        persistedSplitWorkflowLayout("ws-1_shell_a", "terminal"),
      );
      mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoTerminalSessions());

      render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
        },
      });

      // The session's other controls are there, so the header rendered; only the
      // promote one is absent. No detail surface is hosting this workspace, so
      // there is no tree to promote into and the control would lead nowhere.
      await screen.findByRole("button", { name: "Move Shell to workflow" });
      expect(screen.queryByRole("button", { name: "Move Shell to a pane" })).toBeNull();
    });

    it("masks nothing on the standalone Workspaces tab, which has no detail panes", async () => {
      localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "home");
      localStorage.setItem("kenn-forge-workspace-terminal-layout:ws-1", persistedSplitWorkflowLayout("ws-1:helper"));
      promoteSession("prs", "ws-1:helper");

      render(WorkspaceTerminalView, {
        props: {
          workspaceId: "ws-1",
        },
      });

      // Promotion is per surface. A session promoted in the PRs surface is still
      // at home here, and hiding it would leave it unreachable.
      expect(await screen.findByRole("tab", { name: /Helper/ })).toBeTruthy();
    });
  });
  it("demotes a promoted session dropped back on the workflow strip", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "session:ws-1:reviewer");
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      persistedTwoSessionWorkflowLayout("ws-1:reviewer", "ws-1:helper"),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());
    const paneKey = promoteSession("prs", "ws-1:helper");

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    // A pane has no Home tab, so the workspace's other session is the strip the
    // promoted one can be dropped back onto.
    const reviewerTab = await screen.findByRole("tab", { name: /Reviewer/ });
    expect(screen.queryByRole("tab", { name: /Helper/ })).toBeNull();
    await waitFor(() =>
      expect(sockets.some((socket) => socket.url.includes("/sessions/ws-1:helper/terminal"))).toBe(true),
    );
    const socket = sockets.find((candidate) => candidate.url.includes("/sessions/ws-1:helper/terminal"))!;

    // The pane's own drag, arriving from the surface's tree: same scope, and a
    // key in the canonical form the workspace tab does not use.
    const dataTransfer = fakeDataTransfer();
    startTabbedPanelTabDrag({ dataTransfer } as unknown as DragEvent, { scope: "detail:prs", tabKey: paneKey });
    const reviewerStrip = reviewerTab.closest('[role="tablist"]')!;
    await fireEvent.dragOver(reviewerStrip, { dataTransfer, clientX: 5 });
    await fireEvent.drop(reviewerStrip, { dataTransfer, clientX: 5 });
    clearActiveTabbedPanelDrag();

    // Demoted, and placed where it was dropped rather than back in the leaf it
    // came from: the drop names a target, so honoring the stored placement here
    // would ignore the gesture.
    const helperTab = await screen.findByRole("tab", { name: /Helper/ });
    expect(getPaneLayoutStore("prs").hasTab(paneKey)).toBe(false);
    expect(helperTab.closest('[role="tablist"]')).toBe(reviewerStrip);
    // Same shell, still attached: the drop reparents the pooled terminal into the
    // workflow slot rather than tearing it down and reattaching.
    expect(sockets.filter((candidate) => candidate.url.includes("/sessions/ws-1:helper/terminal"))).toHaveLength(1);
    expect(socket.close).not.toHaveBeenCalled();
  });

  it("demotes a promoted session dropped into a terminal split", async () => {
    const persisted = JSON.parse(persistedTwoSessionWorkflowLayout("ws-1:reviewer", "ws-1:helper")) as Record<
      string,
      unknown
    >;
    persisted.open = true;
    persisted.activeSessionKey = "ws-1_shell_a";
    persisted.tree = {
      type: "leaf",
      id: "dock-leaf",
      sessionKey: "ws-1_shell_a",
    };
    persisted.sessionRegions = {
      "ws-1:reviewer": "workflow",
      "ws-1:helper": "workflow",
      "ws-1_shell_a": "terminal",
    };
    localStorage.setItem("kenn-forge-workspace-terminal-layout:ws-1", JSON.stringify(persisted));
    mocks.getWorkspaceRuntime.mockResolvedValue({
      launch_targets: [],
      sessions: [reviewerSession, runningSession, runningShellSession],
    });
    claimForPrs();
    noteWorkspacePaneRendered("prs");
    const paneKey = promoteSession("prs", "ws-1:helper");

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    const terminalTarget = await screen.findByRole("group", {
      name: "Shell split drop targets",
    });
    vi.spyOn(terminalTarget, "getBoundingClientRect").mockReturnValue({
      x: 0,
      y: 0,
      top: 0,
      left: 0,
      right: 400,
      bottom: 300,
      width: 400,
      height: 300,
      toJSON: () => ({}),
    });

    const dataTransfer = fakeDataTransfer();
    startTabbedPanelTabDrag({ dataTransfer } as unknown as DragEvent, { scope: "detail:prs", tabKey: paneKey });
    await fireEvent.dragOver(terminalTarget, {
      dataTransfer,
      clientX: 200,
      clientY: 150,
    });
    await fireEvent.drop(terminalTarget, {
      dataTransfer,
      clientX: 200,
      clientY: 150,
    });
    clearActiveTabbedPanelDrag();

    expect(getPaneLayoutStore("prs").hasTab(paneKey)).toBe(false);
    expect(await screen.findByRole("button", { name: "Move Helper to workflow" })).toBeTruthy();
    expect(screen.getByRole("tab", { name: /Reviewer/ })).toBeTruthy();
  });

  it("refuses a session pane dropped from another workspace", async () => {
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "session:ws-1:reviewer");
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      persistedTwoSessionWorkflowLayout("ws-1:reviewer", "ws-1:helper"),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
        paneSurface: "prs" as const,
      },
    });

    const reviewerTab = await screen.findByRole("tab", { name: /Reviewer/ });
    const helperTab = await screen.findByRole("tab", { name: /Helper/ });
    const helperStrip = helperTab.closest('[role="tablist"]');
    // Same session key, another workspace. A session key is unique only within
    // its own workspace, so this must not move the local session of that name.
    const dataTransfer = fakeDataTransfer();
    startTabbedPanelTabDrag({ dataTransfer } as unknown as DragEvent, {
      scope: "detail:prs",
      tabKey: sessionPaneKey("ws-2", undefined, "ws-1:helper"),
    });
    const reviewerStrip = reviewerTab.closest('[role="tablist"]')!;
    await fireEvent.dragOver(reviewerStrip, { dataTransfer, clientX: 5 });
    await fireEvent.drop(reviewerStrip, { dataTransfer, clientX: 5 });
    clearActiveTabbedPanelDrag();

    expect(screen.getByRole("tab", { name: /Helper/ }).closest('[role="tablist"]')).toBe(helperStrip);
    expect(helperStrip).not.toBe(reviewerStrip);
  });

  it("keeps split pane placement and selection across a reconnectable agent restart", async () => {
    const eventSources = installEventSourceRecorder();
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "session:ws-1:helper");
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      persistedTwoSessionWorkflowLayout("ws-1:reviewer", "ws-1:helper"),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    const reviewerTab = await screen.findByRole("tab", { name: /Reviewer/ });
    const helperTab = await screen.findByRole("tab", { name: /Helper/ });
    const reviewerStrip = reviewerTab.closest('[role="tablist"]');
    const helperStrip = helperTab.closest('[role="tablist"]');
    expect(helperStrip).not.toBe(reviewerStrip);
    expect(helperTab.getAttribute("aria-selected")).toBe("true");

    await waitFor(() =>
      expect(runtimeSockets().filter((socket) => socket.url.includes("/runtime/sessions/ws-1:helper/"))).toHaveLength(
        1,
      ),
    );
    const helperSocket = runtimeSockets().find((socket) => socket.url.includes("/runtime/sessions/ws-1:helper/"))!;
    helperSocket.onopen();
    // A Rex restart marks the detach recoverable so the bridge closes the
    // WebSocket without sending an "exited" control frame.
    helperSocket.onclose(new CloseEvent("close"));

    expect(screen.getByRole("tab", { name: /Helper/ }).closest('[role="tablist"]')).toBe(helperStrip);
    expect(screen.getByRole("tab", { name: /Helper/ }).getAttribute("aria-selected")).toBe("true");

    const resumedHelper = {
      ...runningSession,
      created_at: "2026-04-29T00:05:00Z",
    } satisfies RuntimeSession;
    mocks.getWorkspaceRuntime.mockResolvedValue({
      ...runtimeWithTwoWorkflowSessions(),
      sessions: [reviewerSession, resumedHelper],
    });
    await waitFor(() => expect(latestWorkspaceEventListeners(eventSources).workspace_status).toBeTypeOf("function"));
    latestWorkspaceEventListeners(eventSources).workspace_status?.(
      new MessageEvent("workspace_status", { data: JSON.stringify({ id: "ws-1" }) }),
    );

    await waitFor(() =>
      expect(runtimeSockets().filter((socket) => socket.url.includes("/runtime/sessions/ws-1:helper/"))).toHaveLength(
        2,
      ),
    );
    const resumedHelperTab = screen.getByRole("tab", { name: /Helper/ });
    expect(resumedHelperTab.closest('[role="tablist"]')).not.toBe(
      screen.getByRole("tab", { name: /Reviewer/ }).closest('[role="tablist"]'),
    );
    expect(resumedHelperTab.getAttribute("aria-selected")).toBe("true");
  });

  it("removes a reconnectably detached agent when workspace status forgets it", async () => {
    const eventSources = installEventSourceRecorder();
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "session:ws-1:helper");
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      persistedTwoSessionWorkflowLayout("ws-1:reviewer", "ws-1:helper"),
    );
    mocks.getWorkspaceRuntime.mockResolvedValue(runtimeWithTwoWorkflowSessions());

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("tab", { name: /Helper/ });
    await waitFor(() =>
      expect(runtimeSockets().filter((socket) => socket.url.includes("/runtime/sessions/ws-1:helper/"))).toHaveLength(
        1,
      ),
    );
    const helperSocket = runtimeSockets().find((socket) => socket.url.includes("/runtime/sessions/ws-1:helper/"))!;
    helperSocket.onopen();
    helperSocket.onclose(new CloseEvent("close"));

    mocks.getWorkspaceRuntime.mockResolvedValue({
      ...runtimeWithTwoWorkflowSessions(),
      sessions: [reviewerSession],
    });
    await waitFor(() => expect(latestWorkspaceEventListeners(eventSources).workspace_status).toBeTypeOf("function"));
    latestWorkspaceEventListeners(eventSources).workspace_status?.(
      new MessageEvent("workspace_status", { data: JSON.stringify({ id: "ws-1" }) }),
    );

    await waitFor(() => expect(screen.queryByRole("tab", { name: /Helper/ })).toBeNull());
    expect(screen.getByRole("tab", { name: /Reviewer/ })).toBeTruthy();
  });

  it("forces a fresh runtime read on workspace status while a pre-recovery poll is still in flight", async () => {
    const eventSources = installEventSourceRecorder();
    const intervalCallbacks: Array<{ callback: () => void; delay: number | undefined }> = [];
    capturePollingIntervals(intervalCallbacks);
    localStorage.setItem("kenn-forge-workspace-active-tab:ws-1", "session:ws-1:helper");
    localStorage.setItem(
      "kenn-forge-workspace-terminal-layout:ws-1",
      persistedTwoSessionWorkflowLayout("ws-1:reviewer", "ws-1:helper"),
    );

    const preRecoveryPoll = deferred<ReturnType<typeof runtimeWithTwoWorkflowSessions>>();
    const resumedHelper = {
      ...runningSession,
      created_at: "2026-04-29T00:05:00Z",
    } satisfies RuntimeSession;
    mocks.getWorkspaceRuntime
      .mockResolvedValueOnce(runtimeWithTwoWorkflowSessions())
      .mockReturnValueOnce(preRecoveryPoll.promise)
      .mockResolvedValueOnce({
        ...runtimeWithTwoWorkflowSessions(),
        sessions: [reviewerSession, resumedHelper],
      });

    render(WorkspaceTerminalView, {
      props: {
        workspaceId: "ws-1",
      },
    });

    await screen.findByRole("tab", { name: /Helper/ });
    await waitFor(() =>
      expect(runtimeSockets().filter((socket) => socket.url.includes("/runtime/sessions/ws-1:helper/"))).toHaveLength(
        1,
      ),
    );
    const helperSocket = runtimeSockets().find((socket) => socket.url.includes("/runtime/sessions/ws-1:helper/"))!;
    helperSocket.onopen();
    helperSocket.onclose(new CloseEvent("close"));

    // Start an ordinary poll that overlaps recovery and stays unfinished.
    const runtimePoll = intervalCallbacks.find((interval) => interval.delay === 3000);
    expect(runtimePoll).toBeTruthy();
    runtimePoll!.callback();
    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(2));

    // workspace_status arrives before the in-flight poll finishes and must not
    // reuse the stale request or wait for the next polling interval.
    await waitFor(() => expect(latestWorkspaceEventListeners(eventSources).workspace_status).toBeTypeOf("function"));
    latestWorkspaceEventListeners(eventSources).workspace_status?.(
      new MessageEvent("workspace_status", { data: JSON.stringify({ id: "ws-1" }) }),
    );

    await waitFor(() => expect(mocks.getWorkspaceRuntime).toHaveBeenCalledTimes(3));
    await waitFor(() =>
      expect(runtimeSockets().filter((socket) => socket.url.includes("/runtime/sessions/ws-1:helper/"))).toHaveLength(
        2,
      ),
    );

    // Late resolution of the superseded pre-recovery poll must not revert the resumed pane.
    preRecoveryPoll.resolve(runtimeWithTwoWorkflowSessions());
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(runtimeSockets().filter((socket) => socket.url.includes("/runtime/sessions/ws-1:helper/"))).toHaveLength(2);
    expect(screen.getByRole("tab", { name: /Helper/ }).getAttribute("aria-selected")).toBe("true");
  });
});
