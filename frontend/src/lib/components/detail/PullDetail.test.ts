import { startTestTelemetry } from "../../testing/telemetry.js";
import { makeStartupSnapshot } from "../../../test/startupSnapshot.js";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { Effect } from "effect";
import { tick, type ComponentProps } from "svelte";
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vite-plus/test";
import type { DiffResult, Label, PullDetail, RepoOperations, RuntimeSession } from "../../api/types.js";
import { quickActionLaunches, quickActionWorkspaces } from "../../stores/workspace-quick-actions.js";
import { loadFleetSnapshot } from "../../api/fleet-snapshot.js";
import { makeAppRuntime, type OwnedAppRuntime } from "../../app/runtime.js";
import { NAVIGATE_KEY, STORES_KEY } from "../../context.js";
import { createDetailActivityViewStore } from "../../stores/detail-activity-view.svelte.js";
import { createDetailStore } from "../../stores/detail.svelte.js";
import { makeTestAppRuntime } from "../../testing/effect-layers.js";
import { makeGeneratedClient } from "../../testing/generated-client.js";
import { createSettingsStore } from "../../stores/settings.svelte.js";
import { createWorkflowActionsStore } from "../../stores/workflow-actions.svelte.js";
import { dismissFlash, getFlashes, showFlash } from "../../stores/flash.svelte.js";
import {
  createdWorkspaceRef,
  discardWorkspaceLaunch,
  nextWorkspaceLifecycleTick,
  pendingWorkspaceLaunch,
  resetWorkspaceCreatePendingForTest,
} from "../../stores/workspace-create-pending.svelte.js";
import type { GeneratedClient } from "../../api/generated-api.js";
import type { ProblemBody } from "../../api/problems.js";
import type { ProviderRouteRef } from "../../api/provider-routes.js";
import type { DetailSyncCallbacks, MergePullCallbacks, ProviderActionCallbacks } from "../../stores/detail.svelte.js";
import type { InlineWorkspaceController, WorkspaceItemIdentity } from "../../workspace-inline.js";
import { openLabelPickerFor } from "./labelPickerCommand.js";
import { createTestController } from "../workspace/inlineWorkspaceTestController.svelte.js";
import * as workspaceHost from "../../stores/workspace-host.svelte.js";

const launchTargets = [
  {
    key: "codex",
    label: "Codex",
    kind: "agent",
    source: "builtin",
    command: ["codex"],
    available: true,
    disabled_reason: "",
  },
];

// The pending-create store is module-scoped so it can survive component
// remounts; tests that leave a deferred create unresolved must not leak
// that pending identity into later tests.
afterEach(() => {
  resetWorkspaceCreatePendingForTest();
  quickActionLaunches.clear();
  quickActionWorkspaces.clear();
});

// Create Workspace waits until the page has looked for the item's workspace on
// other machines.
async function waitForWorkspaceLookup(): Promise<void> {
  await waitFor(() =>
    expect((screen.getAllByRole("button", { name: "Create Workspace" })[0] as HTMLButtonElement).disabled).toBe(false),
  );
}

let detailRuntime: OwnedAppRuntime | null = null;

afterEach(async () => {
  if (detailRuntime === null) return;
  await Effect.runPromise(detailRuntime.disposeEffect);
  detailRuntime = null;
});

afterEach(() => {
  vi.unstubAllGlobals();
});

const markdownMockState = vi.hoisted(() => ({
  pending: false,
  pendingPromise: new Promise<string>(() => undefined),
}));

const clipboardMockState = vi.hoisted(() => ({
  resolvers: [] as Array<(ok: boolean) => void>,
}));

vi.mock("@kenn-io/kit-ui", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@kenn-io/kit-ui")>();
  return {
    ...actual,
    copyToClipboard: vi.fn(() => new Promise<boolean>((resolve) => clipboardMockState.resolvers.push(resolve))),
  };
});

vi.mock("../../utils/markdown.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../utils/markdown.js")>();
  return {
    ...actual,
    renderMarkdown: vi.fn((raw: string, repo?: unknown, opts?: unknown) =>
      markdownMockState.pending
        ? markdownMockState.pendingPromise
        : actual.renderMarkdown(
            raw,
            repo as Parameters<typeof actual.renderMarkdown>[1],
            opts as Parameters<typeof actual.renderMarkdown>[2],
          ),
    ),
  };
});

import PullDetailComponent from "./PullDetail.svelte";
import PullDetailTestHarness from "./PullDetailTestHarness.svelte";
import { getCommentDraftKey, setCommentDraft } from "./comment-drafts.svelte.js";
import { closePRDraft, isPRDraftClosed, prDraftKey, readPRDraft, writePRDraft } from "../../stores/pr-drafts.svelte.js";
import { repositoryKeyFromWire } from "../../api/repository-key.js";
import { prEvent, providerCapabilities, repoOperations } from "../../testing/api-fixtures.js";
import type { RouteMethod, RouteMockClient } from "../../testing/test/route-mock-client.js";
import { isProblem } from "../../api/problems.js";

const capabilities = providerCapabilities({
  read_repositories: true,
  read_merge_requests: true,
  read_issues: true,
  read_comments: true,
  read_releases: true,
  read_ci: true,
  read_workflows: false,
  read_workflow_runs: false,
  workflow_dispatch: false,
  read_labels: false,
  comment_mutation: false,
  state_mutation: true,
  merge_mutation: false,
  merge_credential_rules: true,
  review_mutation: false,
  workflow_approval: false,
  ready_for_review: false,
  issue_mutation: false,
  label_mutation: false,
});

// Above the IDs written out in this file.
let nextReviewEventID = 1_000_000;

function reviewEvent(author: string, summary = "APPROVED", createdAt = "2026-05-01T12:00:00Z") {
  return prEvent({
    ID: nextReviewEventID++,
    MergeRequestID: 1,
    PlatformID: 1,
    PlatformExternalID: "",
    EventType: "review",
    Author: author,
    Summary: summary,
    Body: "",
    MetadataJSON: "",
    CreatedAt: createdAt,
    DedupeKey: `review-${author}-${summary}-${createdAt}`,
  });
}

function pullDetail(): PullDetail {
  return {
    detail_loaded: true,
    detail_fetched_at: "2026-05-01T12:05:00Z",
    deferred_merge_pending: false,
    diff_head_sha: "head",
    merge_base_sha: "base",
    platform_base_sha: "base",
    platform_head_sha: "head",
    reviewed_head_sha: "head",
    head_repo_kind: "same_repo",
    platform_host: "github.com",
    repo_owner: "acme",
    repo_name: "widget",
    warnings: [],
    workflow_approval: {
      checked: true,
      count: 0,
      required: false,
    },
    worktree_links: [],
    repo: {
      capabilities,
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      name: "widget",
      repo_path: "acme/widget",
      platform_repo_id: 1001,
    },
    merge_request: {
      ID: 1,
      RepoID: 1,
      PlatformID: 100,
      PlatformExternalID: "PR_1",
      Number: 1,
      URL: "https://github.com/acme/widget/pull/1",
      Title: "Make approval counts visible",
      Author: "octocat",
      AuthorDisplayName: "Octocat",
      State: "open",
      IsDraft: false,
      IsLocked: false,
      Body: "",
      HeadBranch: "feature",
      BaseBranch: "main",
      HeadRepoCloneURL: "https://github.com/acme/widget.git",
      Additions: 0,
      Deletions: 0,
      CommentCount: 0,
      ReviewDecision: "APPROVED",
      CIStatus: "",
      CIChecksJSON: "",
      CIHadPending: false,
      CreatedAt: "2026-05-01T11:00:00Z",
      UpdatedAt: "2026-05-01T12:00:00Z",
      LastActivityAt: "2026-05-01T12:00:00Z",
      MergedAt: null,
      ClosedAt: null,
      MergeableState: "clean",
      DetailFetchedAt: "2026-05-01T12:05:00Z",
      FilesChanged: null,
      MergeCommitSHA: "",
      merge_rules: "",
      Starred: false,
      labels: [],
    },
    events: [
      reviewEvent("alice", "APPROVED", "2026-05-01T12:00:00Z"),
      reviewEvent("bob", "APPROVED", "2026-05-01T11:59:00Z"),
    ],
  };
}

interface RepoSettingsFixture {
  AllowSquashMerge: boolean;
  AllowMergeCommit: boolean;
  AllowRebaseMerge: boolean;
  ViewerCanMerge: boolean;
  operations?: RepoOperations | undefined;
}

type PullDetailApiClient = Pick<RouteMockClient, "GET" | "POST">;

/** Reads the problem and merge cleanup warning from a mocked route response. */
function routeOutcome(result: unknown): { error: ProblemBody | undefined; warning: string | undefined } {
  if (typeof result !== "object" || result === null) return { error: undefined, warning: undefined };
  const error = "error" in result && isProblem(result.error) ? result.error : undefined;
  const data = "data" in result ? result.data : undefined;
  const warning =
    typeof data === "object" &&
    data !== null &&
    "workspace_cleanup_warning" in data &&
    typeof data.workspace_cleanup_warning === "string"
      ? data.workspace_cleanup_warning
      : undefined;
  return { error, warning };
}

function renderPullDetail(
  detail: PullDetail,
  repoSettings: RepoSettingsFixture = {
    AllowSquashMerge: false,
    AllowMergeCommit: false,
    AllowRebaseMerge: false,
    ViewerCanMerge: true,
  },
  apiClient: PullDetailApiClient = {
    GET: vi.fn(async () => ({
      data: repoSettings,
    })),
    POST: vi.fn(async () => ({
      data: {},
    })),
  },
  options: {
    hideWorkspaceAction?: boolean;
    defaultExecutionTarget?: string;
    phonePresentation?: boolean;
    onOpenWorkspace?: (workspaceId: string, hostKey?: string) => void;
    subscribeWorkspaceEvents?: (subscriber: (event: { type: "open" }) => void) => () => void;
    hideTabs?: boolean;
    detailLoading?: boolean;
    detailFromCache?: boolean;
    detailSyncing?: boolean;
    deferRefresh?: boolean;
    refreshFailure?: string;
    diff?: ReturnType<typeof makeReviewSuggestionDiffStore>;
    diffReviewDraft?: { setRouteContext: ReturnType<typeof vi.fn>; isSubmitting: () => boolean };
    inlineWorkspace?: InlineWorkspaceController | null;
    onDetailTabChange?: ((tab: "conversation" | "files") => void) | undefined;
    runtimeClient?: GeneratedClient | RouteMockClient;
    actionsModeVisible?: boolean;
    store?: ReturnType<typeof createDetailStore>;
    storeOverrides?: Partial<ReturnType<typeof createDetailStore>>;
    detailProps?: Partial<ComponentProps<typeof PullDetailComponent>>;
    sync?: { refreshSyncStatus: () => void; getProviderAvailable: () => boolean };
  } = {},
) {
  let envelopeTick = 0;
  let pendingRefreshCallbacks: DetailSyncCallbacks | null = null;
  const runProviderAction = (path: string, body: unknown, callbacks: ProviderActionCallbacks): void => {
    if (apiClient.POST === undefined) throw new Error("the test API client has no POST route");
    void apiClient.POST(path, { body }).then((result) => {
      const { error, warning } = routeOutcome(result);
      if (error !== undefined) {
        callbacks.onProblem?.(error);
        callbacks.onFailure?.(error.detail ?? error.title ?? "provider action failed");
      } else {
        if (warning) {
          showFlash(`Pull request merged, but the workspace was not pruned: ${warning}`, { tone: "warning" });
        }
        callbacks.onSuccess?.();
      }
      callbacks.onSettled?.();
    });
  };
  const runMergeAction = (path: string, body: unknown, callbacks: MergePullCallbacks): void => {
    if (apiClient.POST === undefined) throw new Error("the test API client has no POST route");
    void apiClient.POST(path, { body }).then((result) => {
      const { error, warning } = routeOutcome(result);
      if (error !== undefined) {
        callbacks.onProblem?.(error);
        callbacks.onFailure?.(error.detail ?? error.title ?? "provider action failed");
      } else {
        if (warning) {
          showFlash(`Pull request merged, but the workspace was not pruned: ${warning}`, { tone: "warning" });
        }
        callbacks.onSuccess?.(
          path.endsWith("/merge/deferred")
            ? { _tag: "Queued" }
            : warning === undefined
              ? { _tag: "Merged" }
              : { _tag: "Merged", cleanupWarning: warning },
        );
      }
      callbacks.onSettled?.();
    });
  };
  const detailStore = {
    loadDetail: vi.fn(async () => undefined),
    startDetailPolling: vi.fn(),
    stopDetailPolling: vi.fn(),
    getDetail: () => detail,
    getDetailEnvelopeTick: () => envelopeTick,
    isDetailFromCache: () => options.detailFromCache ?? false,
    isDetailLoading: () => options.detailLoading ?? false,
    getDetailError: () => null,
    isDetailSyncing: () => options.detailSyncing ?? false,
    isPullMerging: () => false,
    pullBranchUpdate: () => undefined,
    getDetailLoaded: () => true,
    getDiscussionLoaded: () => true,
    setPullState: vi.fn(
      (_ref: ProviderRouteRef, _number: number, _state: string, callbacks: ProviderActionCallbacks) => {
        callbacks.onSuccess?.();
        callbacks.onSettled?.();
      },
    ),
    toggleDetailPRStar: vi.fn(),
    updatePRContent: vi.fn(),
    refreshPendingCI: vi.fn(async () => undefined),
    syncDetailNow: vi.fn(
      (_owner: string, _name: string, _number: number, _identity: unknown, callbacks: DetailSyncCallbacks) => {
        if (options.deferRefresh) {
          options.detailSyncing = true;
          pendingRefreshCallbacks = callbacks;
          return;
        }
        if (options.refreshFailure) callbacks.onFailure?.(options.refreshFailure);
        else callbacks.onSuccess?.(true);
        callbacks.onSettled?.();
      },
    ),
    refreshDetailOnly: vi.fn(
      (_owner: string, _name: string, _number: number, _identity: unknown, callbacks?: { onSettled?: () => void }) => {
        callbacks?.onSettled?.();
      },
    ),
    approvePull: vi.fn((_ref: ProviderRouteRef, _number: number, body: unknown, callbacks: ProviderActionCallbacks) =>
      runProviderAction("/approve", body, callbacks),
    ),
    requestPullChanges: vi.fn(
      (_ref: ProviderRouteRef, _number: number, body: unknown, callbacks: ProviderActionCallbacks) =>
        runProviderAction("/request-changes", body, callbacks),
    ),
    markPullReady: vi.fn((_ref: ProviderRouteRef, _number: number, callbacks: ProviderActionCallbacks) =>
      runProviderAction("/ready-for-review", undefined, callbacks),
    ),
    approvePullWorkflows: vi.fn((_ref: ProviderRouteRef, _number: number, callbacks: ProviderActionCallbacks) =>
      runProviderAction("/approve-workflows", undefined, callbacks),
    ),
    mergePull: vi.fn(
      (_ref: ProviderRouteRef, _number: number, body: unknown, deferred: boolean, callbacks: MergePullCallbacks) =>
        runMergeAction(deferred ? "/merge/deferred" : "/merge", body, callbacks),
    ),
    cancelDeferredMerge: vi.fn(),
    dequeuePull: vi.fn(),
    editComment: vi.fn(),
    submitComment: vi.fn(),
    savePRBodyInBackground: vi.fn(),
    setLocalPRBody: vi.fn(),
    applyReviewSuggestions: vi.fn(
      (
        _owner: string,
        _name: string,
        _number: number,
        _input: unknown,
        callbacks: { onResult?: (value: boolean) => void; onSettled?: () => void },
      ) => {
        callbacks.onResult?.(true);
        callbacks.onSettled?.();
      },
    ),
  };
  const navigate = vi.fn();

  const runtime = detailRuntime ?? makeTestAppRuntime(options.runtimeClient ?? apiClient);
  detailRuntime = runtime;
  const settings = createSettingsStore();
  settings.setLaunchTargets(launchTargets);
  settings.setWorkspaceSettings({
    ...settings.getWorkspaceSettings(),
    default_execution_target: options.defaultExecutionTarget ?? "",
  });
  settings.setDetailSettings({ ...settings.getDetailSettings(), initial_timeline_entry_limit: 250 });
  settings.setModeVisibility({
    ...settings.getModeVisibility(),
    actions: options.actionsModeVisible ?? false,
  });
  const workflowActions = createWorkflowActionsStore({ runtime });
  let detailProps: ComponentProps<typeof PullDetailComponent> = {
    owner: "acme",
    name: "widget",
    number: detail.merge_request.Number,
    provider: "github",
    platformHost: "github.com",
    repoPath: "acme/widget",
    hideWorkspaceAction: options.hideWorkspaceAction ?? true,
    phonePresentation: options.phonePresentation ?? false,
    hideTabs: options.hideTabs ?? false,
    inlineWorkspace: options.inlineWorkspace ?? null,
    onDetailTabChange: options.onDetailTabChange,
    onOpenWorkspace: options.onOpenWorkspace,
    ...options.detailProps,
  };
  const rendered = render(PullDetailTestHarness, {
    props: {
      runtime,
      detailProps,
    },
    context: new Map<symbol, unknown>([
      [
        STORES_KEY,
        {
          detail: options.store ?? { ...detailStore, ...options.storeOverrides },
          ...(options.diff === undefined ? {} : { diff: options.diff }),
          ...(options.diffReviewDraft === undefined ? {} : { diffReviewDraft: options.diffReviewDraft }),
          pulls: { loadPulls: vi.fn() },
          activity: { loadActivity: vi.fn() },
          detailActivityView: createDetailActivityViewStore(),
          events: { subscribeWorkspaceEvents: options.subscribeWorkspaceEvents ?? (() => () => undefined) },
          settings,
          ...(options.sync === undefined ? {} : { sync: options.sync }),
          workflowActions,
        },
      ],
      [NAVIGATE_KEY, navigate],
    ]),
  });
  return {
    ...rendered,
    rerender: (next: Partial<ComponentProps<typeof PullDetailComponent>>) => {
      detailProps = { ...detailProps, ...next };
      return rendered.rerender({ runtime, detailProps });
    },
    detailStore,
    navigate,
    settings,
    workflowActions,
    settleRefresh: () => {
      options.detailSyncing = false;
      pendingRefreshCallbacks?.onSuccess?.(true);
      pendingRefreshCallbacks?.onSettled?.();
      pendingRefreshCallbacks = null;
    },
    failRefresh: (message: string) => {
      options.detailSyncing = false;
      pendingRefreshCallbacks?.onFailure?.(message);
      pendingRefreshCallbacks?.onSettled?.();
      pendingRefreshCallbacks = null;
    },
    setEnvelopeTick: (tick: number) => {
      envelopeTick = tick;
    },
  };
}

function addReviewSuggestionToDetail(detail: PullDetail): void {
  detail.repo.capabilities.review_suggestion_application = true;
  detail.repo.operations = repoOperations();
  detail.events = [
    prEvent({
      ID: 501,
      MergeRequestID: detail.merge_request.ID,
      PlatformID: 501,
      PlatformExternalID: "review-comment-501",
      EventType: "review_comment",
      Author: "reviewer",
      Summary: "",
      Body: ["This can return directly.", "", "```suggestion", "return client.publishThreads();", "```"].join("\n"),
      MetadataJSON: "",
      CreatedAt: "2026-05-01T12:01:00Z",
      DedupeKey: "review-comment-501",
      ThreadID: null,
      Resolvable: true,
      Resolved: false,
      diff_thread: {
        id: "501",
        provider_comment_id: "review-comment-501",
        path: "src/review.ts",
        side: "right",
        start_side: "right",
        start_line: 10,
        line: 11,
        new_line: 11,
        line_type: "context",
        diff_head_sha: "head",
        commit_sha: "head",
        body: "This can return directly.",
        author_login: "reviewer",
        resolved: false,
        can_resolve: true,
        created_at: "2026-05-01T12:01:00Z",
        updated_at: "2026-05-01T12:01:00Z",
      },
    }),
  ];
}

function makeReviewSuggestionDiffStore() {
  const diff: DiffResult = {
    stale: false,
    whitespace_only_count: 0,
    files: [
      {
        path: "src/review.ts",
        old_path: "src/review.ts",
        status: "modified",
        is_binary: false,
        is_generated: false,
        is_whitespace_only: false,
        patch: "",
        additions: 2,
        deletions: 0,
        hunks: [
          {
            old_start: 9,
            old_count: 1,
            new_start: 9,
            new_count: 3,
            lines: [
              {
                type: "context",
                old_num: 9,
                new_num: 9,
                content: "const client = setup();",
              },
              {
                type: "add",
                new_num: 10,
                content: "client.enableReviews();",
              },
              {
                type: "add",
                new_num: 11,
                content: "client.publishThreads();",
              },
              {
                type: "context",
                old_num: 10,
                new_num: 12,
                content: "return client;",
              },
            ],
          },
        ],
      },
    ],
  };
  return {
    getDiff: () => diff,
    isDiffLoading: () => false,
    getCurrentPR: () => ({
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
      number: 1,
    }),
    getTabWidth: () => 4,
    loadDiff: vi.fn(),
    requestScrollToLine: vi.fn(),
  };
}

function getActionMenuLabelsButton(): HTMLButtonElement {
  const button = document.querySelector<HTMLButtonElement>(".actions-menu-popover .btn--labels");
  if (button === null) {
    throw new Error("actions menu Labels button not found");
  }
  return button;
}

const releaseWorkflow = {
  available: true,
  definition_sha: "release-definition",
  id: "release.yml",
  inputs: [],
  name: "Release",
  path: ".github/workflows/release.yml",
  state: "active",
  web_url: "https://github.com/acme/widget/actions/workflows/release.yml",
} as const;

function enableWorkflowActions(detail: PullDetail): void {
  detail.repo.capabilities = {
    ...detail.repo.capabilities,
    read_workflows: true,
    read_workflow_runs: true,
    workflow_dispatch: true,
  };
  detail.repo.operations = repoOperations({
    ...detail.repo.operations,
    dispatch_workflow: { available: true },
  });
}

function workflowClient(detail: PullDetail, workflows: readonly object[] = [releaseWorkflow]) {
  const repoSettings = {
    AllowSquashMerge: true,
    AllowMergeCommit: false,
    AllowRebaseMerge: false,
    ViewerCanMerge: true,
    operations: detail.repo.operations,
  };
  const GET = vi.fn<RouteMethod>(async (path) => {
    if (path.endsWith("/workflows")) {
      return {
        data: {
          repo: detail.repo,
          environments: [],
          workflows,
        },
      };
    }
    if (path.endsWith("/runs")) {
      return {
        data: {
          repo: detail.repo,
          items: [],
          exhausted: true,
        },
      };
    }
    return { data: repoSettings };
  });
  const POST = vi.fn<RouteMethod>(async () => ({ data: { accepted: true, dispatch_id: "dispatch-1" } }));
  return {
    client: { GET, POST },
    GET,
    POST,
    repoSettings,
  };
}

async function openReleaseWorkflow(detail: PullDetail, options: Parameters<typeof renderPullDetail>[3] = {}) {
  enableWorkflowActions(detail);
  const api = workflowClient(detail);
  const rendered = renderPullDetail(detail, api.repoSettings, api.client, {
    actionsModeVisible: true,
    runtimeClient: api.client,
    ...options,
  });
  await waitFor(() => {
    expect(api.GET.mock.calls.some(([path]) => String(path).endsWith("/workflows"))).toBe(true);
  });
  await fireEvent.click(await screen.findByRole("button", { name: "Run workflow" }));
  const release = await screen.findByRole("button", { name: "Release" });
  await fireEvent.click(release);
  return { ...rendered, api };
}

describe("PullDetail provider workflow actions", () => {
  afterEach(() => {
    cleanup();
  });

  it.each(["open", "merged"] as const)(
    "does not demand or render workflows for a %s pull request when Actions mode is disabled",
    async (state) => {
      const detail = pullDetail();
      detail.merge_request.State = state;
      enableWorkflowActions(detail);
      const api = workflowClient(detail);

      renderPullDetail(detail, api.repoSettings, api.client, {
        actionsModeVisible: false,
        runtimeClient: api.client,
      });
      await tick();

      expect(api.GET.mock.calls.some(([path]) => String(path).includes("/actions/"))).toBe(false);
      expect(screen.queryByRole("button", { name: "Release" })).toBeNull();
      expect(screen.queryByText("GitHub Actions")).toBeNull();
    },
  );

  it.each(["read_workflows", "workflow_dispatch"] as const)(
    "does not demand workflows when %s is unavailable",
    async (capability) => {
      const detail = pullDetail();
      enableWorkflowActions(detail);
      detail.repo.capabilities[capability] = false;
      const api = workflowClient(detail);

      renderPullDetail(detail, api.repoSettings, api.client, {
        actionsModeVisible: true,
        runtimeClient: api.client,
      });
      await tick();

      expect(api.GET.mock.calls.some(([path]) => String(path).includes("/actions/"))).toBe(false);
      expect(screen.queryByText("GitHub Actions")).toBeNull();
    },
  );

  it("opens a workflow GitHub rejected so Reload workflows can recover it", async () => {
    const detail = pullDetail();
    enableWorkflowActions(detail);
    const rejected = { ...releaseWorkflow, available: false, unavailable_reason: "Invalid workflow file: line 3." };
    const api = workflowClient(detail, [rejected]);
    renderPullDetail(detail, api.repoSettings, api.client, { actionsModeVisible: true, runtimeClient: api.client });
    await waitFor(() => {
      expect(api.GET.mock.calls.some(([path]) => String(path).endsWith("/workflows"))).toBe(true);
    });
    await fireEvent.click(await screen.findByRole("button", { name: "Run workflow" }));
    await fireEvent.click(await screen.findByRole("button", { name: "Release" }));
    expect(await screen.findByRole("button", { name: "Reload workflows" })).toBeTruthy();
  });

  it("demands the exact provider repository and labels its workflow section from provider metadata", async () => {
    const detail = pullDetail();
    enableWorkflowActions(detail);
    detail.repo.provider = "gitlab";
    detail.repo.platform_host = "gitlab.example.com";
    detail.platform_host = "gitlab.example.com";
    detail.repo_owner = "group";
    detail.repo.repo_path = "group/widget";
    detail.repo.owner = "group";
    detail.repo.name = "widget";
    const api = workflowClient(detail);

    renderPullDetail(detail, api.repoSettings, api.client, {
      actionsModeVisible: true,
      runtimeClient: api.client,
      detailProps: {
        provider: "gitlab",
        platformHost: "gitlab.example.com",
        owner: "group",
        name: "widget",
        repoPath: "group/widget",
      },
    });

    await waitFor(() => {
      expect(api.GET).toHaveBeenCalledWith(
        "/host/{platform_host}/actions/{provider}/{owner}/{name}/workflows",
        expect.objectContaining({
          params: {
            path: {
              provider: "gitlab",
              platform_host: "gitlab.example.com",
              owner: "group",
              name: "widget",
            },
          },
        }),
      );
    });
    await fireEvent.click(await screen.findByRole("button", { name: "Run workflow" }));

    expect(await screen.findByText("GitLab Actions")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Release" })).toBeTruthy();
  });

  it("keeps workflow dispatch available in the phone action grid", async () => {
    const detail = pullDetail();
    enableWorkflowActions(detail);
    const api = workflowClient(detail);

    renderPullDetail(detail, api.repoSettings, api.client, {
      actionsModeVisible: true,
      runtimeClient: api.client,
      phonePresentation: true,
    });

    await waitFor(() => {
      expect(api.GET.mock.calls.some(([path]) => String(path).endsWith("/workflows"))).toBe(true);
    });
    const grid = screen.getByRole("group", { name: "Pull request actions" });
    await fireEvent.click(await within(grid).findByRole("button", { name: "Run workflow" }));

    expect(await screen.findByRole("region", { name: "GitHub Actions" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Release" })).toBeTruthy();
  });

  it("keeps the actions menu open across same-PR detail refreshes and closes it on repository change", async () => {
    const firstDetail = pullDetail();
    enableWorkflowActions(firstDetail);
    const refreshedDetail = pullDetail();
    enableWorkflowActions(refreshedDetail);
    refreshedDetail.merge_request.Title = "Refreshed pull title";

    let activeDetail = firstDetail;
    const baseApi = workflowClient(firstDetail);
    let detailFetches = 0;
    const GET = vi.fn(async (path: string, options?: Parameters<typeof baseApi.GET>[1]) => {
      if (path.includes("/pulls/")) {
        detailFetches += 1;
        return { data: activeDetail };
      }
      if (path.endsWith("/workflows")) {
        return {
          data: {
            repo: activeDetail.repo,
            environments: [],
            workflows: [releaseWorkflow],
          },
        };
      }
      return baseApi.GET(path, options);
    });
    const client = { GET, POST: baseApi.POST };
    detailRuntime = makeTestAppRuntime(client);
    const detailStore = createDetailStore({ runtime: detailRuntime });

    const { rerender } = renderPullDetail(firstDetail, baseApi.repoSettings, client, {
      actionsModeVisible: true,
      runtimeClient: client,
      store: detailStore,
    });

    await waitFor(() => {
      expect(detailFetches).toBeGreaterThanOrEqual(1);
      expect(GET.mock.calls.some(([path]) => String(path).endsWith("/workflows"))).toBe(true);
    });
    await fireEvent.click(await screen.findByRole("button", { name: "Run workflow" }));
    expect(await screen.findByRole("region", { name: "GitHub Actions" })).toBeTruthy();

    activeDetail = refreshedDetail;
    const fetchesBeforeRefresh = detailFetches;
    await detailStore.loadDetail("acme", "widget", 1, {
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
      sync: false,
    });
    await waitFor(() => {
      expect(detailFetches).toBeGreaterThan(fetchesBeforeRefresh);
    });
    await tick();

    expect(screen.getByRole("region", { name: "GitHub Actions" })).toBeTruthy();

    await rerender({ name: "other", repoPath: "acme/other", number: 2 });
    await tick();
    expect(screen.queryByRole("region", { name: "GitHub Actions" })).toBeNull();
  });

  it("opens the shared confirmation without dispatching when a workflow is selected", async () => {
    const detail = pullDetail();
    const { api } = await openReleaseWorkflow(detail);

    expect(screen.getByRole("dialog", { name: "Run workflow" })).toBeTruthy();
    expect(document.querySelector(".actions-menu-popover")).toBeNull();
    expect(api.POST).not.toHaveBeenCalled();
  });

  it.each([
    { state: "open", kind: "same_repo", expected: "feature" },
    { state: "open", kind: "fork", expected: "main" },
    { state: "open", kind: "unknown", expected: "main" },
    { state: "merged", kind: "same_repo", expected: "main" },
    { state: "closed", kind: "same_repo", expected: "main" },
  ] as const)("defaults a $state $kind pull request workflow to $expected", async ({ state, kind, expected }) => {
    const detail = pullDetail();
    detail.merge_request.State = state;
    detail.head_repo_kind = kind;

    await openReleaseWorkflow(detail);

    expect(screen.getByRole<HTMLInputElement>("textbox", { name: "Git ref" }).value).toBe(expected);
  });

  it("keeps the provider workflow ref editable", async () => {
    await openReleaseWorkflow(pullDetail());
    const ref = screen.getByRole<HTMLInputElement>("textbox", { name: "Git ref" });

    await fireEvent.input(ref, { target: { value: "release/2026-08" } });

    expect(ref.value).toBe("release/2026-08");
  });

  it.each(["closed", "merged"] as const)("keeps the discussion mounted while a %s PR reloads", async (state) => {
    const detail = pullDetail();
    detail.merge_request.CIStatus = "success";
    detail.merge_request.CIChecksJSON = JSON.stringify([
      { name: "unit tests", status: "completed", conclusion: "success" },
    ]);
    detail.events = [{ ...reviewEvent("reviewer"), EventType: "issue_comment", Body: "Keep this discussion visible." }];
    const pending = Promise.withResolvers<{ data: PullDetail }>();
    let reloading = false;
    const api = {
      GET: vi.fn(async (path: string) =>
        path.includes("/repos/") ? { data: { ViewerCanMerge: false } } : reloading ? pending.promise : { data: detail },
      ),
    };
    detailRuntime = makeTestAppRuntime(api as unknown as GeneratedClient);
    const detailStore = createDetailStore({ runtime: detailRuntime });
    const settings = createSettingsStore();
    settings.setModeVisibility({ ...settings.getModeVisibility(), actions: false });
    render(PullDetailTestHarness, {
      props: {
        runtime: detailRuntime,
        detailProps: {
          owner: "acme",
          name: "widget",
          number: 1,
          provider: "github",
          platformHost: "github.com",
          repoPath: "acme/widget",
          autoSync: false,
          hideWorkspaceAction: true,
        },
      },
      context: new Map<symbol, unknown>([
        [
          STORES_KEY,
          {
            detail: detailStore,
            pulls: { loadPulls: vi.fn() },
            activity: { loadActivity: vi.fn() },
            detailActivityView: createDetailActivityViewStore(),
            events: { subscribeWorkspaceEvents: () => () => undefined },
            settings,
            workflowActions: createWorkflowActionsStore({ runtime: detailRuntime }),
          },
        ],
        [NAVIGATE_KEY, vi.fn()],
      ]),
    });
    const comment = await screen.findByText("Keep this discussion visible.");
    reloading = true;
    detailStore.loadDetail("acme", "widget", 1, {
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
      sync: false,
    });
    await tick();
    expect(comment.isConnected).toBe(true);
    expect(screen.queryByText("Detail not yet loaded")).toBeNull();

    pending.resolve({
      data: {
        ...detail,
        merge_request: { ...detail.merge_request, State: state },
        detail_loaded: false,
      },
    });
    await waitFor(() => expect(detailStore.getDetail()?.merge_request.State).toBe(state));
    expect(comment.isConnected).toBe(true);
    expect(screen.queryByText("Detail not yet loaded")).toBeNull();
    await fireEvent.click(screen.getByTestId("ci-chip"));
    expect(screen.getByText("Detail not yet loaded")).toBeTruthy();
    expect(screen.queryByText("unit tests")).toBeNull();
    expect(comment.isConnected).toBe(true);
  });

  it("keeps only the workflow action surface on a merged pull request", async () => {
    const detail = pullDetail();
    detail.merge_request.State = "merged";
    detail.repo.capabilities.review_mutation = true;
    detail.repo.capabilities.merge_mutation = true;
    enableWorkflowActions(detail);
    const api = workflowClient(detail);

    renderPullDetail(detail, api.repoSettings, api.client, {
      actionsModeVisible: true,
      runtimeClient: api.client,
    });
    await waitFor(() => {
      expect(api.GET.mock.calls.some(([path]) => String(path).endsWith("/workflows"))).toBe(true);
    });

    expect(await screen.findByRole("button", { name: "Run workflow" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Approve" })).toBeNull();
    expect(screen.queryByRole("button", { name: /merge/i })).toBeNull();
    expect(screen.queryByRole("button", { name: "Close" })).toBeNull();
  });

  it("keeps workflow actions accessible after an initial catalog failure and retries in place", async () => {
    const detail = pullDetail();
    enableWorkflowActions(detail);
    const api = workflowClient(detail);
    const get = api.GET.getMockImplementation()!;
    let catalogFailed = false;
    api.GET.mockImplementation(async (path, options) => {
      if (path.endsWith("/workflows") && !catalogFailed) {
        catalogFailed = true;
        throw new Error("Unavailable");
      }
      return get(path, options);
    });
    renderPullDetail(detail, api.repoSettings, api.client, {
      actionsModeVisible: true,
      runtimeClient: api.client,
    });

    await fireEvent.click(await screen.findByRole("button", { name: "Run workflow" }));
    await fireEvent.click(await screen.findByRole("button", { name: "Retry workflows" }));

    expect(await screen.findByRole("button", { name: "Release" })).toBeTruthy();
    expect(screen.queryByText("Could not load workflows.")).toBeNull();
  });

  it("routes definition-conflict recovery through a real catalog refresh without replaying POST", async () => {
    const rendered = await openReleaseWorkflow(pullDetail());
    const refreshCatalog = vi.spyOn(rendered.workflowActions, "refreshCatalog");
    rendered.api.POST.mockResolvedValue({
      error: {
        code: "conflict",
        detail: "Workflow definition changed.",
        details: { reason: "workflow_definition_changed" },
        status: 409,
        title: "Conflict",
        type: "about:blank",
      },
      response: new Response(null, { status: 409 }),
    });

    await fireEvent.click(
      within(screen.getByRole("dialog", { name: "Run workflow" })).getByRole("button", {
        name: "Run workflow",
      }),
    );
    const reload = await screen.findByRole("button", { name: "Reload workflows" });
    rendered.api.GET.mockResolvedValue({
      data: {
        repo: pullDetail().repo,
        environments: [],
        workflows: [
          {
            ...releaseWorkflow,
            definition_sha: "release-definition-v2",
            inputs: [
              { name: "version", type: "string", required: true, description: "Release version", has_default: false },
            ],
          },
        ],
      },
    });
    await fireEvent.click(reload);

    expect(refreshCatalog).toHaveBeenCalledWith(
      expect.objectContaining({
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "widget",
      }),
      "release.yml",
    );
    expect(rendered.api.POST).toHaveBeenCalledTimes(1);
    const version = await screen.findByRole("textbox", { name: /version/i });
    await fireEvent.input(version, { target: { value: "1.2.3" } });
    rendered.api.POST.mockResolvedValue({ data: { accepted: true, dispatch_id: "dispatch-2" } });
    await fireEvent.click(
      within(screen.getByRole("dialog", { name: "Run workflow" })).getByRole("button", { name: "Run workflow" }),
    );
    await waitFor(() => expect(rendered.api.POST).toHaveBeenCalledTimes(2));
    expect(rendered.api.POST).toHaveBeenLastCalledWith(
      expect.any(String),
      expect.objectContaining({
        body: {
          expected_definition_sha: "release-definition-v2",
          ref: "feature",
          inputs: { version: "1.2.3" },
        },
      }),
    );
  });

  it("closes an open workflow dialog when the refreshed catalog removes that workflow", async () => {
    const rendered = await openReleaseWorkflow(pullDetail());
    rendered.api.GET.mockResolvedValue({ data: { repo: pullDetail().repo, environments: [], workflows: [] } });
    rendered.workflowActions.refreshCatalog(
      {
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "widget",
        repoPath: "acme/widget",
        repositoryKey: { kind: "id", id: 1001 },
      },
      "release.yml",
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Run workflow" })).toBeNull());
    expect(rendered.api.POST).not.toHaveBeenCalled();
  });

  it("closes the confirmation without dispatch when Actions mode is disabled", async () => {
    const detail = pullDetail();
    const rendered = await openReleaseWorkflow(detail);

    rendered.settings.setModeVisibility({
      ...rendered.settings.getModeVisibility(),
      actions: false,
    });
    await tick();

    expect(screen.queryByRole("dialog", { name: "Run workflow" })).toBeNull();
    expect(screen.queryByText("GitHub Actions")).toBeNull();
    expect(rendered.api.POST).not.toHaveBeenCalled();

    rendered.settings.setModeVisibility({
      ...rendered.settings.getModeVisibility(),
      actions: true,
    });
    await tick();
    expect(screen.queryByRole("dialog", { name: "Run workflow" })).toBeNull();
  });
});

describe("PullDetail activity refresh", () => {
  it.each([
    { provider: "gitlab" },
    { platformHost: "code.example.com" },
    { owner: "other-team", name: "other-widget", repoPath: "other-team/other-widget" },
    { repositoryKey: { kind: "id", id: 7999 } },
  ] satisfies Partial<ComponentProps<typeof PullDetailComponent>>[])(
    "reloads merge settings after a repository change: %j",
    async (next) => {
      const detail = pullDetail();
      detail.repo.capabilities.merge_mutation = true;
      const initialSettings = {
        AllowSquashMerge: true,
        AllowMergeCommit: false,
        AllowRebaseMerge: false,
        ViewerCanMerge: true,
      };
      const refreshedSettings = Promise.withResolvers<{ data: typeof initialSettings }>();
      let refreshing = false;
      const apiClient = {
        GET: vi.fn(async () => (refreshing ? refreshedSettings.promise : { data: initialSettings })),
        POST: vi.fn(async () => ({ data: {} })),
      };
      const { rerender } = renderPullDetail(detail, initialSettings, apiClient, {
        detailProps: { repositoryKey: repositoryKeyFromWire(detail.repo) },
      });
      await screen.findByRole("button", { name: "Squash and merge" });

      const initialReads = apiClient.GET.mock.calls.length;
      refreshing = true;
      detail.repo.provider = next.provider ?? detail.repo.provider;
      detail.repo.platform_host = next.platformHost ?? detail.repo.platform_host;
      detail.repo_owner = next.owner ?? detail.repo_owner;
      detail.repo_name = next.name ?? detail.repo_name;
      detail.repo.repo_path = next.repoPath ?? detail.repo.repo_path;
      if (next.repositoryKey?.kind === "id") detail.repo.platform_repo_id = next.repositoryKey.id;
      await rerender(next);
      await waitFor(() => expect(apiClient.GET.mock.calls.length).toBeGreaterThan(initialReads));
      expect(screen.queryByRole("button", { name: "Squash and merge" })).toBeNull();
      refreshedSettings.resolve({
        data: { ...initialSettings, AllowSquashMerge: false, AllowRebaseMerge: true },
      });
      expect(await screen.findByRole("button", { name: "Rebase and merge" })).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Squash and merge" })).toBeNull();
    },
  );

  it("retries merge settings that failed with none cached", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    const settings = { AllowSquashMerge: true, AllowMergeCommit: false, AllowRebaseMerge: false, ViewerCanMerge: true };
    let failing = true;
    const apiClient = {
      GET: vi.fn(async () =>
        failing
          ? { error: { title: "Internal Server Error", status: 500 }, response: new Response(null, { status: 500 }) }
          : { data: settings },
      ),
      POST: vi.fn(async () => ({ data: {} })),
    };
    renderPullDetail(detail, settings, apiClient);

    const notice = await screen.findByText(/Couldn't load merge settings/);
    failing = false;
    await fireEvent.click(within(notice).getByRole("button", { name: "Retry" }));

    expect(await screen.findByRole("button", { name: "Squash and merge" })).toBeTruthy();
    expect(screen.queryByText(/Couldn't load merge settings/)).toBeNull();
  });

  it("retries merge settings that failed to revalidate for a queued pull request", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.repo.capabilities.merge_queue_mutation = true;
    detail.merge_queue_target = { branch: "main", merge_method: "squash" };
    detail.merge_queue = {
      branch: "main",
      position: 2,
      state: "awaiting_checks",
      enqueued_at: "2026-05-01T12:00:00Z",
      observed_at: "2026-05-01T12:04:00Z",
    };
    const settings = {
      Platform: "github",
      PlatformHost: "github.com",
      PlatformRepoID: 1001,
      Owner: "acme",
      Name: "widget",
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    };
    let failing = false;
    const apiClient = {
      GET: vi.fn(async () =>
        failing
          ? { error: { title: "Internal Server Error", status: 500 }, response: new Response(null, { status: 500 }) }
          : { data: settings },
      ),
      POST: vi.fn(async () => ({ data: {} })),
    };
    const options = { detailProps: { repositoryKey: { kind: "id" as const, id: 1001 } } };
    const first = renderPullDetail(detail, settings, apiClient, options);
    await waitFor(() =>
      expect(screen.getByRole<HTMLButtonElement>("button", { name: "In merge queue" }).disabled).toBe(false),
    );
    first.unmount();

    failing = true;
    renderPullDetail(detail, settings, apiClient, options);
    const notice = await screen.findByText(/Couldn't load merge settings/);
    failing = false;
    await fireEvent.click(within(notice).getByRole("button", { name: "Retry" }));

    await waitFor(() =>
      expect(screen.getByRole<HTMLButtonElement>("button", { name: "In merge queue" }).disabled).toBe(false),
    );
  });

  it("does not reload pull detail when repositoryKey hydrates for the same repository, but reloads on replacement", async () => {
    const detail = pullDetail();
    const loadedKey = repositoryKeyFromWire(detail.repo);
    expect(loadedKey).toBeDefined();

    const { rerender, detailStore } = renderPullDetail(detail, undefined, undefined, {
      detailProps: { repositoryKey: undefined },
    });
    expect(detailStore.loadDetail).toHaveBeenCalledTimes(1);

    await rerender({ repositoryKey: loadedKey });
    expect(detailStore.loadDetail).toHaveBeenCalledTimes(1);

    await rerender({ repositoryKey: { kind: "id", id: 7999 } });
    expect(detailStore.loadDetail).toHaveBeenCalledTimes(2);
  });

  it.each([false, true])("allows a cached pull draft only for the selected item (mismatch=%s)", async (mismatch) => {
    const detail = pullDetail();
    detail.repo.capabilities = { ...detail.repo.capabilities, comment_mutation: true };
    detail.repo.operations = repoOperations({ add_comment: { available: true } });
    const number = detail.merge_request.Number + (mismatch ? 1 : 0);
    const draftKey = getCommentDraftKey("pull", {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
      number,
      repositoryKey: repositoryKeyFromWire(detail.repo),
    });
    setCommentDraft(draftKey, "Draft while refreshing");
    onTestFinished(() => setCommentDraft(draftKey, ""));
    const { container, detailStore } = renderPullDetail(detail, undefined, undefined, {
      detailFromCache: true,
      detailLoading: true,
      detailProps: { number },
    });

    await waitFor(() =>
      expect(container.querySelector(".comment-editor-input")?.textContent).toBe("Draft while refreshing"),
    );
    expect(container.querySelector(".comment-editor-input")?.getAttribute("contenteditable")).toBe(String(!mismatch));
    const submit = screen.getByRole("button", { name: "Comment" }) as HTMLButtonElement;
    expect(submit.disabled).toBe(true);
    await fireEvent.click(submit);
    expect(detailStore.submitComment).not.toHaveBeenCalled();
  });

  afterEach(() => {
    cleanup();
    for (const item of getFlashes()) dismissFlash(item.id);
  });

  it.each([false, true])("loads external context only for the detail it shows (mismatch=%s)", async (mismatch) => {
    const detail = pullDetail();
    const client = {
      GET: vi.fn<RouteMethod>(async () => ({ data: {} })),
      POST: vi.fn<RouteMethod>(async () => ({ data: {} })),
    };
    renderPullDetail(detail, undefined, client, {
      runtimeClient: client,
      detailProps: { number: detail.merge_request.Number + (mismatch ? 1 : 0) },
    });
    const loadsContext = () => client.GET.mock.calls.some(([path]) => String(path).includes("/external-context/"));

    if (mismatch) {
      await new Promise((resolve) => setTimeout(resolve, 100));
      expect(loadsContext()).toBe(false);
    } else {
      await waitFor(() => expect(loadsContext()).toBe(true));
    }
  });

  it("refreshes the whole selected pull request from the Activity header", async () => {
    const { detailStore } = renderPullDetail(pullDetail());

    await fireEvent.click(screen.getByRole("button", { name: "Refresh detail" }));

    expect(detailStore.syncDetailNow).toHaveBeenCalledWith(
      "acme",
      "widget",
      1,
      {
        provider: "github",
        platformHost: "github.com",
        repoPath: "acme/widget",
      },
      expect.objectContaining({ onFailure: expect.any(Function) }),
    );
  });

  it("tracks manual refresh progress separately and reports pull-request sync failures", async () => {
    renderPullDetail(pullDetail(), undefined, undefined, {
      refreshFailure: "provider unavailable",
    });

    await fireEvent.click(screen.getByRole("button", { name: "Refresh detail" }));
    expect(getFlashes()).toEqual([expect.objectContaining({ message: "provider unavailable", tone: "danger" })]);

    cleanup();
    const { settleRefresh } = renderPullDetail(pullDetail(), undefined, undefined, { deferRefresh: true });
    await fireEvent.click(screen.getByRole("button", { name: "Refresh detail" }));
    expect((screen.getByRole("button", { name: "Refresh detail" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByLabelText("Refreshing detail")).toBeTruthy();
    expect(screen.queryByRole("status", { name: "Syncing from GitHub" })).toBeNull();

    settleRefresh();
    await waitFor(() => {
      expect((screen.getByRole("button", { name: "Refresh detail" }) as HTMLButtonElement).disabled).toBe(false);
    });
  });

  it("does not present a background pull-request sync as a manual refresh", () => {
    renderPullDetail(pullDetail(), undefined, undefined, { detailSyncing: true });

    expect((screen.getByRole("button", { name: "Refresh detail" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.queryByLabelText("Refreshing detail")).toBeNull();
    expect(screen.getByRole("status", { name: "Syncing from GitHub" })).toBeTruthy();
  });

  it("uses the active provider name for pull-request external links and sync status", () => {
    const detail = pullDetail();
    detail.repo.provider = "gitlab";
    detail.repo.platform_host = "gitlab.com";
    detail.platform_host = "gitlab.com";

    renderPullDetail(detail, undefined, undefined, {
      detailSyncing: true,
    });

    expect(screen.getByRole("status", { name: "Syncing from GitLab" })).toBeTruthy();
    expect(screen.getByTitle("Open on GitLab")).toBeTruthy();
  });

  it("keeps pull-request refresh enabled when the route differs only by letter case", async () => {
    const view = renderPullDetail(pullDetail());
    await view.rerender({ owner: "Acme", name: "Widget", repoPath: "Acme/Widget" });

    expect((screen.getByRole("button", { name: "Refresh detail" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("blocks manual refresh while pull-request detail navigation is loading or stale", async () => {
    const loading = renderPullDetail(pullDetail(), undefined, undefined, { detailLoading: true });
    const loadingButton = screen.getByRole("button", { name: "Refresh detail" });

    expect((loadingButton as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.click(loadingButton);
    expect(loading.detailStore.syncDetailNow).not.toHaveBeenCalled();

    cleanup();
    const navigating = renderPullDetail(pullDetail());
    await navigating.rerender({ number: 2 });
    const staleButton = screen.getByRole("button", { name: "Refresh detail" });

    expect((staleButton as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.click(staleButton);
    expect(navigating.detailStore.syncDetailNow).not.toHaveBeenCalled();
  });

  it("drops pending manual refresh UI and late failures after a pull-request reroute", async () => {
    const { failRefresh, rerender } = renderPullDetail(pullDetail(), undefined, undefined, { deferRefresh: true });
    await fireEvent.click(screen.getByRole("button", { name: "Refresh detail" }));
    expect(screen.getByLabelText("Refreshing detail")).toBeTruthy();

    await rerender({ number: 2 });

    await waitFor(() => expect(screen.queryByLabelText("Refreshing detail")).toBeNull());

    failRefresh("old pull request failed");
    expect(getFlashes()).toHaveLength(0);
  });

  it("drops a manual refresh failure after the pull-request detail unmounts", async () => {
    const { failRefresh, unmount } = renderPullDetail(pullDetail(), undefined, undefined, { deferRefresh: true });
    await fireEvent.click(screen.getByRole("button", { name: "Refresh detail" }));

    unmount();
    failRefresh("unmounted pull request failed");

    expect(getFlashes()).toHaveLength(0);
  });

  it("keeps a pending pull-request refresh across an equivalent route alias", async () => {
    const { failRefresh, rerender } = renderPullDetail(pullDetail(), undefined, undefined, { deferRefresh: true });
    await fireEvent.click(screen.getByRole("button", { name: "Refresh detail" }));

    await rerender({ provider: "gh", platformHost: undefined });

    expect(screen.getByLabelText("Refreshing detail")).toBeTruthy();
    failRefresh("current pull request failed");
    expect(getFlashes()).toEqual([expect.objectContaining({ message: "current pull request failed" })]);
  });

  it("preserves a real pull-request store refresh across an equivalent route alias", async () => {
    const cached = pullDetail();
    cached.merge_request.Title = "Cached pull request detail";
    const fresh = pullDetail();
    fresh.merge_request.Title = "Fresh pull request detail";
    const syncResponse = Promise.withResolvers<{ data: PullDetail; error: undefined }>();
    const get = vi.fn(async (path: string) =>
      path.startsWith("/pulls/")
        ? { data: cached, error: undefined }
        : {
            data: {
              AllowSquashMerge: false,
              AllowMergeCommit: false,
              AllowRebaseMerge: false,
              ViewerCanMerge: true,
            },
            error: undefined,
          },
    );
    const post = vi.fn(() => syncResponse.promise);
    detailRuntime = makeTestAppRuntime({ GET: get, POST: post } as unknown as GeneratedClient);
    const detailStore = createDetailStore({ runtime: detailRuntime });
    let detailProps: ComponentProps<typeof PullDetailComponent> = {
      owner: "acme",
      name: "widget",
      number: cached.merge_request.Number,
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
      hideWorkspaceAction: true,
      autoSync: false,
    };
    const rendered = render(PullDetailTestHarness, {
      props: { runtime: detailRuntime, detailProps },
      context: new Map<symbol, unknown>([
        [
          STORES_KEY,
          {
            detail: detailStore,
            pulls: { loadPulls: vi.fn() },
            activity: { loadActivity: vi.fn() },
            detailActivityView: createDetailActivityViewStore(),
            events: { subscribeWorkspaceEvents: () => () => undefined },
            settings: {
              getWorkspaceSettings: () => ({ default_execution_target: "" }),
              getLaunchTargets: () => launchTargets,
              getDetailSettings: () => ({ initial_timeline_entry_limit: 250 }),
              isModeVisible: () => false,
            },
          },
        ],
        [NAVIGATE_KEY, vi.fn()],
      ]),
    });
    const detailGets = () => get.mock.calls.filter(([path]) => path.startsWith("/pulls/"));
    await waitFor(() => expect(detailGets()).toHaveLength(1));
    await waitFor(() => expect(detailStore.isDetailLoading()).toBe(false));

    await fireEvent.click(screen.getByRole("button", { name: "Refresh detail" }));
    await waitFor(() => expect(detailStore.isDetailSyncing()).toBe(true));
    detailProps = { ...detailProps, provider: "gh", platformHost: undefined };
    await rendered.rerender({ runtime: detailRuntime, detailProps });
    syncResponse.resolve({ data: fresh, error: undefined });

    await waitFor(() => expect(screen.queryByLabelText("Refreshing detail")).toBeNull());
    expect(detailGets()).toHaveLength(1);
    expect(detailStore.getDetail()?.merge_request.Title).toBe("Fresh pull request detail");
  });
});

describe("PullDetail pending mutations across selections", () => {
  beforeEach(() => localStorage.clear());
  afterEach(() => {
    cleanup();
    for (const item of getFlashes()) dismissFlash(item.id);
  });

  const labelCatalog: [Label, Label] = [
    { name: "bug", color: "ff0000", description: "", is_default: false },
    { name: "enhancement", color: "00ff00", description: "", is_default: false },
  ];

  it("sends a pending tick before the editor's save, so the tick cannot overwrite it", async () => {
    const view = renderPendingMutations((detail) => {
      detail.merge_request.Body = "- [ ] write notes";
    });
    await screen.findByRole("heading", { name: "Pull request 1" });
    const checkbox = await screen.findByRole("checkbox");
    // The tick's delayed send must still be waiting when Save is clicked, however slow the run.
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    onTestFinished(() => {
      vi.useRealTimers();
    });
    await fireEvent.click(checkbox);
    await fireEvent.click(view.container.querySelector<HTMLButtonElement>(".edit-body-btn")!);
    const editor = view.container.querySelector<HTMLTextAreaElement>(".body-edit-textarea")!;
    await fireEvent.input(editor, { target: { value: "My edit" } });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    vi.useRealTimers();
    await waitFor(() => expect(view.mutation).toHaveBeenCalledTimes(1));
    view.pulls[0].merge_request.Body = "- [x] write notes";
    await view.finishMutation(1);

    await waitFor(() => expect(view.mutation).toHaveBeenCalledTimes(2));
    expect(view.mutation.mock.calls.map(([, options]) => (options?.body as { body: string }).body)).toEqual([
      "- [x] write notes",
      "My edit",
    ]);
  });

  it.each([
    { saving: true, flashes: 0 },
    { saving: false, flashes: 1 },
  ])("flashes $flashes times for a refused tick, editor saving: $saving", async ({ saving, flashes }) => {
    const view = renderPendingMutations((detail) => {
      detail.merge_request.Body = "- [ ] write notes";
    });
    await screen.findByRole("heading", { name: "Pull request 1" });
    await fireEvent.click(await screen.findByRole("checkbox"));
    if (saving) {
      await fireEvent.click(view.container.querySelector<HTMLButtonElement>(".edit-body-btn")!);
      const editor = view.container.querySelector<HTMLTextAreaElement>(".body-edit-textarea")!;
      await fireEvent.input(editor, { target: { value: "My edit" } });
      await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    }
    await waitFor(() => expect(view.mutation).toHaveBeenCalledTimes(1));
    view.pulls[0].merge_request.Body = "Their edit";
    await view.finishMutation(1, {
      error: { code: "conflict", title: "Conflict", details: { reason: "stale_state" } },
    });

    if (saving) expect(await screen.findByText(/The description changed since you started editing/)).toBeTruthy();
    else expect(await screen.findByText("Their edit", { exact: true })).toBeTruthy();
    await waitFor(() => expect(getFlashes()).toHaveLength(flashes));
    expect(view.mutation.mock.calls.filter(([path]) => !path.endsWith("/sync"))).toHaveLength(1);
  });

  it("still offers the latest description after a reload fails", async () => {
    const view = renderPendingMutations((detail) => {
      detail.merge_request.Body = "- [ ] write notes";
    });
    const editor = () => view.container.querySelector<HTMLTextAreaElement>(".body-edit-textarea")!;
    await screen.findByRole("heading", { name: "Pull request 1" });
    await fireEvent.click(await screen.findByRole("checkbox"));
    await fireEvent.click(view.container.querySelector<HTMLButtonElement>(".edit-body-btn")!);
    await fireEvent.input(editor(), { target: { value: "My edit" } });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(view.mutation).toHaveBeenCalledTimes(1));
    view.pulls[0].merge_request.Body = "Their edit";
    view.reloads.set(1, Promise.resolve({ error: { code: "badRequest", title: "Unavailable" } }));
    await view.finishMutation(1, {
      error: { code: "conflict", title: "Conflict", details: { reason: "stale_state" } },
    });

    // Show latest prints the last text Forge had.
    await fireEvent.click(await screen.findByRole("button", { name: "Show latest" }));
    expect(screen.getByRole("region", { name: "Latest description" }).textContent).toContain("- [ ] write notes");
    expect(getFlashes()).toEqual([]);

    // Pull request 2 holds the same text pull request 1 fell back to, under an outdated draft.
    const older = { ...view.pulls[1].merge_request, Body: "Older description" };
    typeInAnotherTab({ ...view.pulls[1], merge_request: older }, "Old draft");
    await view.rerender({ number: 2 });
    await screen.findByRole("heading", { name: "Pull request 2" });
    await waitFor(() => expect(editor()?.value).toBe("Old draft"));
    expect(screen.getByText("The description changed since you started editing.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Show latest" })).toBeTruthy();

    // A later read that works brings their text.
    view.reloads.delete(1);
    await view.rerender({ number: 1 });
    await screen.findByRole("heading", { name: "Pull request 1" });
    await waitFor(() => expect(editor()?.value).toBe("My edit"));
    await fireEvent.click(await screen.findByRole("button", { name: "Show latest" }));
    await waitFor(() =>
      expect(screen.getByRole("region", { name: "Latest description" }).textContent).toContain("Their edit"),
    );
  });

  it("sends a draft matching the cached description on Save mine anyway", async () => {
    const view = renderPendingMutations((detail) => {
      detail.merge_request.Body = "- [ ] write notes";
    });
    const editor = () => view.container.querySelector<HTMLTextAreaElement>(".body-edit-textarea")!;
    await screen.findByRole("heading", { name: "Pull request 1" });
    await fireEvent.click(await screen.findByRole("checkbox"));
    await fireEvent.click(view.container.querySelector<HTMLButtonElement>(".edit-body-btn")!);
    await fireEvent.input(editor(), { target: { value: "My edit" } });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(view.mutation).toHaveBeenCalledTimes(1));
    view.pulls[0].merge_request.Body = "Their edit";
    view.reloads.set(1, Promise.resolve({ error: { code: "badRequest", title: "Unavailable" } }));
    await view.finishMutation(1, {
      error: { code: "conflict", title: "Conflict", details: { reason: "stale_state" } },
    });
    const overwrite = await screen.findByRole("button", { name: "Save mine anyway" });

    // Forge falls back to the unticked text, but the provider holds theirs.
    await fireEvent.input(editor(), { target: { value: "- [ ] write notes" } });
    view.nextMutation(1);
    await fireEvent.click(overwrite);
    await waitFor(() =>
      expect(view.mutation).toHaveBeenLastCalledWith(
        "/pulls/{provider}/{owner}/{name}/{number}",
        expect.objectContaining({ body: { body: "- [ ] write notes" } }),
      ),
    );
    // Ends the send, which would otherwise block the next test's editor.
    await view.finishMutation(1);
  });

  function renderPendingMutations(configure?: (detail: PullDetail) => void, initialNumber = 1) {
    const pulls: [PullDetail, PullDetail] = [pullDetail(), pullDetail()];
    const pullNumbered = (number: number): PullDetail => {
      const pull = pulls[number - 1];
      if (pull === undefined) throw new Error(`no pull request ${number}`);
      return pull;
    };
    pulls.forEach((detail, index) => {
      detail.merge_request = {
        ...detail.merge_request,
        ID: index + 1,
        Number: index + 1,
        URL: `https://github.com/acme/widget/pull/${index + 1}`,
        Title: `Pull request ${index + 1}`,
        Body: `Description ${index + 1}`,
      };
      configure?.(detail);
    });
    type MutationResponse = { data?: unknown; error?: ProblemBody };
    const responses = pulls.map(() => Promise.withResolvers<MutationResponse>());
    const responseFor = (number: number) => {
      const response = responses[number - 1];
      if (response === undefined) throw new Error(`no mutation response for pull request ${number}`);
      return response;
    };
    const reloads = new Map<number, Promise<{ data?: PullDetail; error?: ProblemBody }>>();
    const mutation = vi.fn((path: string, options?: Record<string, unknown>) => {
      if (path === "/pulls/{provider}/{owner}/{name}/{number}/sync") {
        const { number } = (options?.params as { path: { number: number } }).path;
        const synced = pullNumbered(number);
        return Promise.resolve({ data: { ...synced, merge_request: { ...synced.merge_request } } });
      }
      if (
        path !== "/pulls/{provider}/{owner}/{name}/{number}" &&
        path !== "/pulls/{provider}/{owner}/{name}/{number}/github-state" &&
        path !== "/pulls/{provider}/{owner}/{name}/{number}/labels" &&
        path !== "/pulls/{provider}/{owner}/{name}/{number}/assignees" &&
        path !== "/pulls/{provider}/{owner}/{name}/{number}/comments/{comment_id}"
      ) {
        throw new Error(`Unexpected mutation: ${path}`);
      }
      const {
        path: { number },
      } = options?.params as { path: { number: number } };
      return responseFor(number).promise;
    });
    detailRuntime = makeTestAppRuntime({
      GET: vi.fn(async (path: string, options?: Record<string, unknown>) => {
        if (path === "/repo/{provider}/{owner}/{name}/labels") return { data: { labels: labelCatalog } };
        if (path === "/repo/{provider}/{owner}/{name}/comment-autocomplete")
          return { data: { users: ["alice", "bob"] } };
        if (path !== "/pulls/{provider}/{owner}/{name}/{number}") return { data: {} };
        const {
          path: { number },
        } = options?.params as { path: { number: number } };
        return reloads.get(number) ?? { data: pullNumbered(number) };
      }),
      PUT: mutation,
      PATCH: mutation,
      POST: mutation,
    });
    const commands = vi.spyOn(detailRuntime, "runCommand");
    const store = createDetailStore({ runtime: detailRuntime });
    const view = renderPullDetail(pulls[0], undefined, undefined, {
      store,
      detailProps: {
        number: initialNumber,
        repositoryKey: repositoryKeyFromWire(pulls[0].repo),
        autoSync: false,
        hideStaleWhileLoading: true,
      },
    });
    const finishMutation = async (number: number, response: MutationResponse = { data: pullNumbered(number) }) => {
      const index = commands.mock.calls.findIndex(
        ([, options]) =>
          options.safeContext.number === number &&
          [
            "update pull request content",
            "change pull request state",
            "update pull request labels",
            "update pull request assignees",
            "edit pull request comment",
            "save pull request body in background",
          ].includes(options.operation),
      );
      expect(index).toBeGreaterThanOrEqual(0);
      responseFor(number).resolve(response);
      const result = commands.mock.results[index];
      if (result?.type !== "return") throw new Error("mutation command did not start");
      expect((await result.value.exit)._tag).toBe(response.error ? "Failure" : "Success");
      await tick();
    };
    const selectCachedPull = async (number: number) => {
      const pending = Promise.withResolvers<{ data: PullDetail }>();
      reloads.set(number, pending.promise);
      await view.rerender({ number });
      await waitFor(() => expect(store.isDetailFromCache()).toBe(true));
      expect(screen.getByRole("heading", { name: `Pull request ${number}` })).toBeTruthy();
      reloads.delete(number);
      pending.resolve({ data: pullNumbered(number) });
      await waitFor(() => expect(store.isDetailFromCache()).toBe(false));
    };
    // Forgets the answered saves, so the next one waits for its own answer.
    const nextMutation = (number: number) => {
      responses[number - 1] = Promise.withResolvers<MutationResponse>();
      mutation.mockClear();
      commands.mockClear();
    };
    return { ...view, store, pulls, reloads, mutation, nextMutation, finishMutation, selectCachedPull };
  }

  it.each([
    ["route", false],
    ["route", true],
    ["repository ID", false],
    ["repository ID", true],
  ] as const)("discards another repository's label catalog after a %s change (failure=%s)", async (change, fail) => {
    const oldDetail = pullDetail();
    const nextDetail = pullDetail();
    const nextName = change === "route" ? "other" : "widget";
    const retainedLabel: Label = { name: "priority", color: "0000ff", description: "", is_default: false };
    for (const [index, detail] of [oldDetail, nextDetail].entries()) {
      detail.repo.capabilities = { ...capabilities, read_labels: true, label_mutation: true };
      detail.merge_request.Title = `Repository ${index + 1} pull request`;
    }
    nextDetail.repo_name = nextName;
    nextDetail.repo = {
      ...nextDetail.repo,
      name: nextName,
      repo_path: `acme/${nextName}`,
      platform_repo_id: 1002,
    };
    nextDetail.merge_request.RepoID = 2;
    nextDetail.merge_request.labels = [labelCatalog[0], retainedLabel];
    let selectedDetail = oldDetail;
    const pendingCatalog = Promise.withResolvers<{ data?: { labels: Label[] }; error?: ProblemBody }>();
    const loadCatalog = vi
      .fn()
      .mockResolvedValueOnce({ data: { labels: labelCatalog } })
      .mockImplementation(() => pendingCatalog.promise);
    const mutation = vi.fn(async () => ({ data: { labels: [retainedLabel] } }));
    detailRuntime = makeTestAppRuntime({
      GET: vi.fn(async (path: string, options?: Record<string, unknown>) => {
        if (path === "/repo/{provider}/{owner}/{name}/labels") return loadCatalog(options);
        if (path === "/pulls/{provider}/{owner}/{name}/{number}") return { data: selectedDetail };
        return { data: {} };
      }),
      PATCH: mutation,
    });
    const store = createDetailStore({ runtime: detailRuntime });
    const view = renderPullDetail(oldDetail, undefined, undefined, {
      store,
      detailProps: {
        repositoryKey: repositoryKeyFromWire(oldDetail.repo),
        autoSync: false,
        hideStaleWhileLoading: true,
      },
    });
    await screen.findByRole("heading", { name: oldDetail.merge_request.Title });
    await fireEvent.click(screen.getByRole("button", { name: "Labels" }));
    await screen.findByRole("menuitemcheckbox", { name: "enhancement" });

    selectedDetail = nextDetail;
    await view.rerender({
      name: nextName,
      repoPath: `acme/${nextName}`,
      repositoryKey: repositoryKeyFromWire(nextDetail.repo),
    });
    await screen.findByRole("heading", { name: nextDetail.merge_request.Title });
    await fireEvent.click(screen.getByRole("button", { name: "Labels" }));
    await waitFor(() => expect(loadCatalog).toHaveBeenCalledTimes(2));
    expect(loadCatalog).toHaveBeenLastCalledWith(
      expect.objectContaining({
        params: { path: { provider: "github", owner: "acme", name: nextName } },
      }),
    );
    const picker = within(screen.getByRole("dialog", { name: "Edit labels" }));
    if (fail) {
      pendingCatalog.resolve({
        error: { code: "internalError", status: 500, title: "Catalog unavailable", type: "about:blank" },
      });
      await picker.findByRole("alert");
    }
    expect(picker.queryAllByRole("menuitemcheckbox")).toHaveLength(0);
    expect(mutation).not.toHaveBeenCalled();
    if (fail) return;

    pendingCatalog.resolve({ data: { labels: [labelCatalog[0], retainedLabel] } });
    await picker.findByRole("menuitemcheckbox", { name: "priority" });
    await fireEvent.click(picker.getByRole("menuitemcheckbox", { name: "bug" }));
    await waitFor(() =>
      expect(mutation).toHaveBeenCalledWith(
        "/pulls/{provider}/{owner}/{name}/{number}/labels",
        expect.objectContaining({
          params: { path: { provider: "github", owner: "acme", name: nextName, number: 1 } },
          body: { add: [], remove: ["bug"] },
        }),
      ),
    );
  });

  it.each(["toggle", "clear"] as const)(
    "keeps pending assignee %s acknowledgements with their cached PR",
    async (action) => {
      const view = renderPendingMutations((detail) => {
        detail.repo.capabilities = { ...detail.repo.capabilities, assignee_mutation: true };
        detail.merge_request.assignees = ["alice"];
      }, 2);
      await screen.findByRole("heading", { name: "Pull request 2" });
      await view.rerender({ number: 1 });
      await screen.findByRole("heading", { name: "Pull request 1" });
      for (const number of [1, 2]) {
        if (number === 2) await view.selectCachedPull(2);
        await fireEvent.click(screen.getByRole("button", { name: "Edit assignees" }));
        const picker = within(await screen.findByRole("dialog", { name: "Edit assignees" }));
        const bob = await picker.findByRole("menuitemcheckbox", { name: "bob" });
        await fireEvent.click(action === "toggle" ? bob : picker.getByRole("button", { name: "Clear selected users" }));
        await waitFor(() =>
          expect(view.mutation).toHaveBeenCalledWith(
            "/pulls/{provider}/{owner}/{name}/{number}/assignees",
            expect.objectContaining({
              params: { path: { provider: "github", owner: "acme", name: "widget", number } },
              body: action === "toggle" ? { add: ["bob"], remove: [] } : { add: [], remove: ["alice"] },
            }),
          ),
        );
      }

      const picker = within(screen.getByRole("dialog", { name: "Edit assignees" }));
      const bob = picker.getByRole("menuitemcheckbox", { name: /bob/ }) as HTMLButtonElement;
      expect(bob.disabled).toBe(true);
      const response = { data: { assignees: action === "toggle" ? ["alice", "bob"] : [] } };
      await view.finishMutation(1, response);
      expect(bob.disabled).toBe(true);
      if (action === "toggle") expect(picker.getByText("Saving…")).toBeTruthy();
      await view.finishMutation(2, response);
      expect(bob.disabled).toBe(false);
      expect(bob.getAttribute("aria-checked")).toBe(String(action === "toggle"));
    },
  );

  it("keeps pending comment edits separate when navigating to a cached PR", async () => {
    // jsdom has no layout API for ProseMirror's selection scrolling.
    for (const [name, value] of Object.entries({
      getClientRects: () => [],
      getBoundingClientRect: () => new DOMRect(),
    })) {
      const descriptor = Object.getOwnPropertyDescriptor(Range.prototype, name);
      Object.defineProperty(Range.prototype, name, { configurable: true, value });
      onTestFinished(() => {
        if (descriptor) Object.defineProperty(Range.prototype, name, descriptor);
        else Reflect.deleteProperty(Range.prototype, name);
      });
    }
    const view = renderPendingMutations((detail) => {
      detail.repo.capabilities = { ...detail.repo.capabilities, comment_mutation: true };
      detail.events = [
        {
          ...reviewEvent("alice"),
          ID: detail.merge_request.Number + 100,
          PlatformID: detail.merge_request.Number + 100,
          EventType: "issue_comment",
          Body: `Comment on PR ${detail.merge_request.Number}`,
        },
      ];
    }, 2);
    await screen.findByRole("heading", { name: "Pull request 2" });
    await view.rerender({ number: 1 });
    await screen.findByRole("heading", { name: "Pull request 1" });
    for (const number of [1, 2]) {
      if (number === 2) await view.selectCachedPull(2);
      const edit = (await screen.findByRole("button", { name: "Edit comment" })) as HTMLButtonElement;
      expect(edit.disabled).toBe(false);
      expect((screen.getByRole("button", { name: "Delete comment" }) as HTMLButtonElement).disabled).toBe(false);
      await fireEvent.click(edit);
      const input = view.container.querySelector<HTMLElement>(".edit-panel .comment-editor-input")!;
      input.focus();
      input.innerHTML = `<p>Edited comment on PR ${number}</p>`;
      await fireEvent.input(input);
      // Let ProseMirror's DOM observer publish the edited content before saving.
      await new Promise((resolve) => setTimeout(resolve, 0));
      await waitFor(() =>
        expect(view.container.querySelector<HTMLButtonElement>(".edit-action--primary")?.disabled).toBe(false),
      );
      await fireEvent.click(screen.getByRole("button", { name: "Save" }));
      await waitFor(() =>
        expect(view.mutation).toHaveBeenCalledWith(
          "/pulls/{provider}/{owner}/{name}/{number}/comments/{comment_id}",
          expect.objectContaining({
            params: { path: { provider: "github", owner: "acme", name: "widget", number, comment_id: number + 100 } },
            body: { body: `Edited comment on PR ${number}` },
          }),
        ),
      );
    }
    await view.finishMutation(1, { data: {} });
    expect(view.container.querySelector(".edit-panel .comment-editor-input")?.textContent).toBe(
      "Edited comment on PR 2",
    );
    expect((screen.getByRole("button", { name: "Saving..." }) as HTMLButtonElement).disabled).toBe(true);
    const [editedEvent] = view.pulls[1].events;
    if (editedEvent === undefined) throw new Error("pull request 2 has no comment");
    editedEvent.Body = "Edited comment on PR 2";
    await view.finishMutation(2, { data: {} });
    expect(view.container.querySelector(".edit-panel")).toBeNull();
    expect(screen.getByText("Edited comment on PR 2", { exact: true })).toBeTruthy();
  });

  it.each([
    ["toggle", false],
    ["toggle", true],
    ["clear", false],
    ["clear", true],
  ] as const)("keeps an old %s-label result out of the next picker (failure=%s)", async (action, failFirst) => {
    const view = renderPendingMutations((detail) => {
      detail.repo.capabilities = { ...detail.repo.capabilities, read_labels: true, label_mutation: true };
      detail.merge_request.labels = [labelCatalog[0]];
    });
    await screen.findByRole("heading", { name: "Pull request 1" });
    await fireEvent.click(screen.getByRole("button", { name: "Labels" }));
    await screen.findByRole("menuitemcheckbox", { name: "enhancement" });
    await fireEvent.click(
      action === "toggle"
        ? screen.getByRole("menuitemcheckbox", { name: "enhancement" })
        : screen.getByRole("button", { name: "Clear selected labels" }),
    );
    await waitFor(() =>
      expect(view.mutation).toHaveBeenCalledWith(
        "/pulls/{provider}/{owner}/{name}/{number}/labels",
        expect.objectContaining({
          params: { path: { provider: "github", owner: "acme", name: "widget", number: 1 } },
          body: action === "toggle" ? { add: ["enhancement"], remove: [] } : { add: [], remove: ["bug"] },
        }),
      ),
    );

    await view.rerender({ number: 2 });
    await screen.findByRole("heading", { name: "Pull request 2" });
    await fireEvent.click(screen.getByRole("button", { name: "Labels" }));
    await fireEvent.click(await screen.findByRole("menuitemcheckbox", { name: "enhancement" }));
    await waitFor(() =>
      expect(view.mutation).toHaveBeenCalledWith(
        "/pulls/{provider}/{owner}/{name}/{number}/labels",
        expect.objectContaining({
          params: { path: { provider: "github", owner: "acme", name: "widget", number: 2 } },
          body: { add: ["enhancement"], remove: [] },
        }),
      ),
    );

    await view.finishMutation(
      1,
      failFirst
        ? {
            error: {
              code: "internalError",
              status: 500,
              title: "Label update failed",
              detail: "PR 1 label update failed",
              type: "about:blank",
            },
          }
        : { data: { labels: action === "toggle" ? labelCatalog : [] } },
    );
    const picker = within(screen.getByRole("dialog", { name: "Edit labels" }));
    const pending = picker.getByRole("menuitemcheckbox", { name: /enhancement/ }) as HTMLButtonElement;
    expect(pending.disabled).toBe(true);
    expect(picker.getByText("Saving…")).toBeTruthy();
    expect(picker.queryByRole("alert")).toBeNull();

    await view.finishMutation(2, { data: { labels: labelCatalog } });
    expect(pending.disabled).toBe(false);
    expect(pending.getAttribute("aria-checked")).toBe("true");
    expect(picker.queryByRole("alert")).toBeNull();
  });

  it("keeps the title editor open when Enter is pressed on an empty title", async () => {
    const view = renderPendingMutations();
    await screen.findByRole("heading", { name: "Pull request 1" });
    await fireEvent.click(view.container.querySelector<HTMLButtonElement>(".edit-title-btn")!);
    const editor = view.container.querySelector<HTMLInputElement>(".title-edit-input")!;
    await fireEvent.input(editor, { target: { value: "" } });
    await fireEvent.keyDown(editor, { key: "Enter" });

    expect(view.container.querySelector<HTMLInputElement>(".title-edit-input")?.value).toBe("");
    expect(view.mutation).not.toHaveBeenCalled();
  });

  it.each([
    ["title", "Enter", { isComposing: true }],
    ["title", "Escape", { isComposing: true }],
    ["body", "Escape", { isComposing: true }],
    // Safari ends a composition with isComposing false and key code 229.
    ["title", "Enter", { keyCode: 229 }],
    ["body", "Escape", { keyCode: 229 }],
  ] as const)("leaves the %s edit open when an input method uses %s (%o)", async (field, key, composing) => {
    const view = renderPendingMutations();
    const selector = field === "title" ? ".title-edit-input" : ".body-edit-textarea";
    const editor = () => view.container.querySelector<HTMLInputElement | HTMLTextAreaElement>(selector);
    await screen.findByRole("heading", { name: "Pull request 1" });
    await fireEvent.click(view.container.querySelector<HTMLButtonElement>(`.edit-${field}-btn`)!);
    await fireEvent.input(editor()!, { target: { value: "にほん" } });
    await fireEvent.keyDown(editor()!, { key, ...composing });

    expect(editor()?.value).toBe("にほん");
    // The editor is disabled while a save is being sent.
    expect(editor()?.disabled).toBe(false);
    expect(view.mutation).not.toHaveBeenCalled();

    await fireEvent.keyDown(editor()!, { key: "Escape" });
    expect(editor()).toBeNull();
  });

  it.each([
    { field: "title", close: "Escape" },
    { field: "title", close: "Cancel" },
    { field: "body", close: "Escape" },
    { field: "body", close: "Cancel" },
  ] as const)("keeps a $field draft closed with $close until Edit, and Discard drops it", async ({ field, close }) => {
    const view = renderPendingMutations();
    const selector = field === "title" ? ".title-edit-input" : ".body-edit-textarea";
    const editor = () => view.container.querySelector<HTMLInputElement | HTMLTextAreaElement>(selector);
    const edit = async () => {
      const button = await waitFor(() => {
        const found = view.container.querySelector<HTMLButtonElement>(`.edit-${field}-btn`);
        expect(found?.disabled).toBe(false);
        return found!;
      });
      await fireEvent.click(button);
    };
    const closeEditor = () =>
      close === "Escape"
        ? fireEvent.keyDown(editor()!, { key: "Escape" })
        : fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await screen.findByRole("heading", { name: "Pull request 1" });

    await edit();
    const original = editor()!.value;
    expect(screen.queryByRole("button", { name: "Discard" })).toBeNull();
    await fireEvent.input(editor()!, { target: { value: "Unsent edit" } });
    await closeEditor();
    expect(editor()).toBeNull();

    // Coming back to the pull request does not reopen an editor the user closed.
    await view.rerender({ number: 2 });
    await screen.findByRole("heading", { name: "Pull request 2" });
    await view.rerender({ number: 1 });
    await screen.findByRole("heading", { name: "Pull request 1" });
    expect(editor()).toBeNull();

    await edit();
    expect(editor()!.value).toBe("Unsent edit");
    await fireEvent.click(screen.getByRole("button", { name: "Discard" }));
    expect(editor()).toBeNull();
    await edit();
    expect(editor()!.value).toBe(original);
  });

  it.each(["title", "body"] as const)("restores an unsent %s edit after switching PRs", async (field) => {
    const view = renderPendingMutations();
    const editorSelector = field === "title" ? ".title-edit-input" : ".body-edit-textarea";
    const editor = () => view.container.querySelector<HTMLInputElement | HTMLTextAreaElement>(editorSelector)!;
    const edit = () => view.container.querySelector<HTMLButtonElement>(`.edit-${field}-btn`)!;
    await screen.findByRole("heading", { name: "Pull request 1" });
    await fireEvent.click(edit());
    await fireEvent.input(editor(), { target: { value: "Unsent edit" } });
    await view.rerender({ number: 2 });
    await screen.findByRole("heading", { name: "Pull request 2" });
    await fireEvent.click(edit());
    expect(editor().value).not.toBe("Unsent edit");
    if (field === "body") view.pulls[0].merge_request.Body = "Their edit";
    await view.rerender({ number: 1 });
    await waitFor(() => expect(editor()?.value).toBe("Unsent edit"));
    if (field === "title") {
      await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
      expect(editor()).toBeNull();
      return;
    }
    // The button's title names why the pull request is not ready for edits yet.
    await waitFor(() => {
      const save = screen.getByRole<HTMLButtonElement>("button", { name: "Save" });
      expect(save.getAttribute("title")).toBeNull();
      expect(save.disabled).toBe(false);
    });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(view.mutation).toHaveBeenCalledWith(
        "/pulls/{provider}/{owner}/{name}/{number}",
        expect.objectContaining({ body: { body: "Unsent edit", expected_body: "Description 1" } }),
      ),
    );
    await view.finishMutation(1);
  });

  it.each(["title", "body"] as const)(
    "hides a sending %s and blocks editing after returning to its PR",
    async (field) => {
      const view = renderPendingMutations();
      const selector = field === "title" ? ".title-edit-input" : ".body-edit-textarea";
      const editor = () => view.container.querySelector<HTMLInputElement | HTMLTextAreaElement>(selector);
      const edit = () => view.container.querySelector<HTMLButtonElement>(`.edit-${field}-btn`);
      await screen.findByRole("heading", { name: "Pull request 1" });
      await fireEvent.click(edit()!);
      await fireEvent.input(editor()!, { target: { value: "Submitted text" } });
      await fireEvent.click(screen.getByRole("button", { name: "Save" }));
      await waitFor(() => expect(view.mutation).toHaveBeenCalledTimes(1));
      await view.rerender({ number: 2 });
      await screen.findByRole("heading", { name: "Pull request 2" });
      await view.rerender({ number: 1 });
      await waitFor(() => expect(edit()).toBeTruthy());
      expect(editor()).toBeNull();
      expect(edit()?.disabled).toBe(true);
      if (field === "title") view.pulls[0].merge_request.Title = "Submitted text";
      else view.pulls[0].merge_request.Body = "Submitted text";
      await view.finishMutation(1);
      expect(editor()).toBeNull();
      expect(edit()?.disabled).toBe(false);
    },
  );

  it("keeps an emptied body edit when switching PRs", async () => {
    const view = renderPendingMutations();
    const editor = () => view.container.querySelector<HTMLTextAreaElement>(".body-edit-textarea");
    await screen.findByRole("heading", { name: "Pull request 1" });
    await fireEvent.click(view.container.querySelector<HTMLButtonElement>(".edit-body-btn")!);
    await fireEvent.input(editor()!, { target: { value: "" } });
    expect(editor()?.value).toBe("");
    await view.rerender({ number: 2 });
    await screen.findByRole("heading", { name: "Pull request 2" });
    await view.rerender({ number: 1 });
    await waitFor(() => expect(editor()?.value).toBe(""));
  });

  it.each(["title", "body"] as const)("restores a failed %s save after returning to its PR", async (field) => {
    const view = renderPendingMutations();
    const selector = field === "title" ? ".title-edit-input" : ".body-edit-textarea";
    const editor = () => view.container.querySelector<HTMLInputElement | HTMLTextAreaElement>(selector);
    await screen.findByRole("heading", { name: "Pull request 1" });
    await fireEvent.click(view.container.querySelector<HTMLButtonElement>(`.edit-${field}-btn`)!);
    await fireEvent.input(editor()!, { target: { value: "Restore this edit" } });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(view.mutation).toHaveBeenCalledTimes(1));
    await view.rerender({ number: 2 });
    await screen.findByRole("heading", { name: "Pull request 2" });
    await view.rerender({ number: 1 });
    await waitFor(() => expect(view.container.querySelector(`.edit-${field}-btn`)).toBeTruthy());
    expect(editor()).toBeNull();
    await view.finishMutation(1, { error: { code: "upstreamError", title: "Save failed" } });
    await waitFor(() => expect(editor()?.value).toBe("Restore this edit"));
  });

  it.each(["title", "body"] as const)("reopens a failed %s save once, without duplicating it", async (field) => {
    const view = renderPendingMutations();
    const selector = field === "title" ? ".title-edit-input" : ".body-edit-textarea";
    const editor = () => view.container.querySelector<HTMLInputElement | HTMLTextAreaElement>(selector);
    await screen.findByRole("heading", { name: "Pull request 1" });
    await fireEvent.click(view.container.querySelector<HTMLButtonElement>(`.edit-${field}-btn`)!);
    await fireEvent.input(editor()!, { target: { value: "First edit" } });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(view.mutation).toHaveBeenCalledTimes(1));
    await view.rerender({ number: 2 });
    await screen.findByRole("heading", { name: "Pull request 2" });
    await view.rerender({ number: 1 });
    await waitFor(() =>
      expect(view.container.querySelector<HTMLButtonElement>(`.edit-${field}-btn`)?.disabled).toBe(true),
    );
    await view.finishMutation(1, { error: { code: "upstreamError", title: "Save failed" } });
    await waitFor(() => expect(editor()?.value).toBe("First edit"));
  });

  it.each([
    ["title", false],
    ["title", true],
    ["body", false],
    ["body", true],
  ] as const)("keeps a pending %s save scoped to its selection (next PR saving=%s)", async (field, savingNext) => {
    const view = renderPendingMutations();
    const editorSelector = field === "title" ? ".title-edit-input" : ".body-edit-textarea";
    const editor = () => view.container.querySelector<HTMLInputElement | HTMLTextAreaElement>(editorSelector)!;
    const editButton = () => view.container.querySelector<HTMLButtonElement>(`.edit-${field}-btn`)!;
    await screen.findByRole("heading", { name: "Pull request 1" });
    await fireEvent.click(editButton());
    await fireEvent.input(editor(), { target: { value: "Saved on PR 1" } });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(view.mutation).toHaveBeenCalledWith(
        "/pulls/{provider}/{owner}/{name}/{number}",
        expect.objectContaining({
          params: { path: { provider: "github", owner: "acme", name: "widget", number: 1 } },
          body: { [field]: "Saved on PR 1", ...(field === "body" && { expected_body: "Description 1" }) },
        }),
      ),
    );

    await view.rerender({ number: 2 });
    await screen.findByRole("heading", { name: "Pull request 2" });
    await fireEvent.click(editButton());
    expect(editor().disabled).toBe(false);
    await fireEvent.input(editor(), { target: { value: "Draft on PR 2" } });
    if (savingNext) {
      await fireEvent.click(screen.getByRole("button", { name: "Save" }));
      await waitFor(() => expect(view.mutation).toHaveBeenCalledTimes(2));
    }

    await view.finishMutation(1);
    expect(editor()).not.toBeNull();
    expect(editor().value).toBe("Draft on PR 2");
    expect(editor().disabled).toBe(savingNext);
    if (!savingNext) {
      await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    }
    await waitFor(() =>
      expect(view.mutation).toHaveBeenCalledWith(
        "/pulls/{provider}/{owner}/{name}/{number}",
        expect.objectContaining({
          params: { path: { provider: "github", owner: "acme", name: "widget", number: 2 } },
          body: { [field]: "Draft on PR 2", ...(field === "body" && { expected_body: "Description 2" }) },
        }),
      ),
    );
    if (field === "title") view.pulls[1].merge_request.Title = "Draft on PR 2";
    else view.pulls[1].merge_request.Body = "Draft on PR 2";
    await view.finishMutation(2);
    expect(editor()).toBeNull();
    expect(await screen.findByText("Draft on PR 2", { exact: true })).toBeTruthy();
  });

  it("keeps a refused description edit and offers to show the latest or overwrite it", async () => {
    const view = renderPendingMutations();
    const editor = () => view.container.querySelector<HTMLTextAreaElement>(".body-edit-textarea")!;
    const save = () => screen.getByRole<HTMLButtonElement>("button", { name: "Save" });
    const notice = () => screen.queryByText("The description changed since you started editing.");
    const latest = () => screen.queryByRole("region", { name: "Latest description" });
    const sent = () =>
      view.mutation.mock.calls
        .filter(([path]) => !path.endsWith("/sync"))
        .map(([, options]) => options?.body as { body: string; expected_body?: string });
    const refuse = async (theirs: string) => {
      view.pulls[0].merge_request.Body = theirs;
      await view.finishMutation(1, {
        error: { code: "conflict", title: "Conflict", details: { reason: "stale_state" } },
      });
      await waitFor(() => expect(notice()).toBeTruthy());
    };
    await screen.findByRole("heading", { name: "Pull request 1" });
    await fireEvent.click(view.container.querySelector<HTMLButtonElement>(".edit-body-btn")!);
    await fireEvent.input(editor(), { target: { value: "My edit" } });
    expect(notice()).toBeNull();
    await fireEvent.click(save());
    await waitFor(() => expect(sent()).toHaveLength(1));
    await refuse("- [ ] their task <!-- keep -->");
    expect(editor().value).toBe("My edit");
    expect(save().disabled).toBe(true);
    expect(latest()).toBeNull();
    expect(getFlashes()).toEqual([]);

    await fireEvent.click(screen.getByRole("button", { name: "Show latest" }));
    expect(notice()).toBeNull();
    // The source, so nothing Save would erase is hidden.
    expect(latest()?.textContent).toContain("- [ ] their task <!-- keep -->");
    expect(latest()?.textContent).toContain("Save replaces this, so copy what you want to keep into your draft.");
    expect(editor().value).toBe("My edit");
    expect(save().disabled).toBe(false);

    // The draft keeps the description it started from, so returning warns again.
    await fireEvent.input(editor(), { target: { value: "My edit" } });
    await view.rerender({ number: 2 });
    await screen.findByRole("heading", { name: "Pull request 2" });
    await view.rerender({ number: 1 });
    await screen.findByRole("heading", { name: "Pull request 1" });
    await waitFor(() => expect(editor()?.value).toBe("My edit"));
    await waitFor(() => expect(notice()).toBeTruthy());
    expect(save().disabled).toBe(true);
    await fireEvent.click(screen.getByRole("button", { name: "Show latest" }));
    await waitFor(() => expect(save().disabled).toBe(false));

    view.nextMutation(1);
    await fireEvent.click(save());
    await waitFor(() => expect(sent()).toEqual([{ body: "My edit", expected_body: "- [ ] their task <!-- keep -->" }]));
    await refuse("Their second edit");
    expect(latest()).toBeNull();
    expect(save().disabled).toBe(true);

    view.nextMutation(1);
    await fireEvent.click(screen.getByRole("button", { name: "Save mine anyway" }));
    await waitFor(() => expect(sent()).toEqual([{ body: "My edit" }]));
    view.pulls[0].merge_request.Body = "My edit";
    await view.finishMutation(1);
    await waitFor(() => expect(editor()).toBeNull());
    expect(screen.getByText("My edit", { exact: true })).toBeTruthy();
  });

  // Stores a description draft the way another tab on the same pull request would.
  function typeInAnotherTab(detail: PullDetail, text: string) {
    const key = prDraftKey(
      {
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "widget",
        repoPath: "acme/widget",
        repositoryKey: repositoryKeyFromWire(detail.repo),
      },
      detail.merge_request.Number,
      "body",
    );
    writePRDraft(key, text, detail.merge_request.Body);
    return key;
  }

  it("warns before saving another tab's draft kept after this tab saved", async () => {
    const view = renderPendingMutations();
    const editor = () => view.container.querySelector<HTMLTextAreaElement>(".body-edit-textarea");
    const edit = () => view.container.querySelector<HTMLButtonElement>(".edit-body-btn")!;
    await screen.findByRole("heading", { name: "Pull request 1" });
    await fireEvent.click(edit());
    await fireEvent.input(editor()!, { target: { value: "My edit" } });
    typeInAnotherTab(view.pulls[0], "Their draft");
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(view.mutation).toHaveBeenCalledTimes(1));
    view.pulls[0].merge_request.Body = "My edit";
    await view.finishMutation(1);
    await waitFor(() => expect(editor()).toBeNull());

    await fireEvent.click(edit());

    expect(editor()!.value).toBe("Their draft");
    expect(screen.getByText("The description changed since you started editing.")).toBeTruthy();
    expect(screen.getByRole<HTMLButtonElement>("button", { name: "Save" }).disabled).toBe(true);
  });

  it("flashes a refused description edit when the editor is not on screen", async () => {
    const view = renderPendingMutations();
    const editor = () => view.container.querySelector<HTMLTextAreaElement>(".body-edit-textarea")!;
    await screen.findByRole("heading", { name: "Pull request 1" });
    await fireEvent.click(view.container.querySelector<HTMLButtonElement>(".edit-body-btn")!);
    await fireEvent.input(editor(), { target: { value: "My edit" } });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(view.mutation).toHaveBeenCalledTimes(1));
    await view.rerender({ number: 2 });
    await screen.findByRole("heading", { name: "Pull request 2" });
    view.pulls[0].merge_request.Body = "Their edit";
    await view.finishMutation(1, {
      error: { code: "conflict", title: "Conflict", details: { reason: "stale_state" } },
    });

    await waitFor(() => expect(getFlashes()).toHaveLength(1));
  });

  it("warns again for a draft typed after showing the latest description", async () => {
    const view = renderPendingMutations();
    const editor = () => view.container.querySelector<HTMLTextAreaElement>(".body-edit-textarea")!;
    await screen.findByRole("heading", { name: "Pull request 1" });
    await fireEvent.click(view.container.querySelector<HTMLButtonElement>(".edit-body-btn")!);
    view.pulls[0].merge_request = { ...view.pulls[0].merge_request, Body: "Their edit" };
    view.reloads.set(1, Promise.resolve({ data: { ...view.pulls[0] } }));
    await view.store.refreshDetailOnly("acme", "widget", 1, {
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
    });
    const show = await screen.findByRole("button", { name: "Show latest" });
    const key = typeInAnotherTab(view.pulls[0], "Their draft");
    await fireEvent.click(show);
    expect(readPRDraft(key)).toBe("Their draft");
    await fireEvent.input(editor(), { target: { value: "My edit" } });
    await view.rerender({ number: 2 });
    await screen.findByRole("heading", { name: "Pull request 2" });
    await view.rerender({ number: 1 });
    await waitFor(() => expect(editor()?.value).toBe("My edit"));
    await waitFor(() => expect(screen.getByText("The description changed since you started editing.")).toBeTruthy());
    expect(screen.getByRole<HTMLButtonElement>("button", { name: "Save" }).disabled).toBe(true);
  });

  it("asks before saving a restored description draft that kept no original", async () => {
    const view = renderPendingMutations();
    const editor = () => view.container.querySelector<HTMLTextAreaElement>(".body-edit-textarea");
    await screen.findByRole("heading", { name: "Pull request 1" });
    await fireEvent.click(view.container.querySelector<HTMLButtonElement>(".edit-body-btn")!);
    await fireEvent.input(editor()!, { target: { value: "My edit" } });
    await view.rerender({ number: 2 });
    await screen.findByRole("heading", { name: "Pull request 2" });
    const keys = Object.keys(localStorage).filter((key) => key.includes("body"));
    expect(keys).toHaveLength(1);
    // Earlier versions stored only the text.
    for (const key of keys) localStorage.setItem(key, JSON.stringify("My edit"));
    view.pulls[0].merge_request.Body = "Their edit";
    await view.rerender({ number: 1 });
    await screen.findByRole("heading", { name: "Pull request 1" });
    await waitFor(() => expect(editor()?.value).toBe("My edit"));
    // The button's title names why the pull request is not ready for edits yet.
    await waitFor(() => {
      const save = screen.getByRole<HTMLButtonElement>("button", { name: "Save" });
      expect(save.getAttribute("title")).toBeNull();
      expect(save.disabled).toBe(true);
    });
    expect(screen.getByText("This unsent draft is from an earlier version of Forge.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Save mine anyway" })).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Show latest" }));
    expect(screen.getByRole("region", { name: "Latest description" }).textContent).toContain("Their edit");
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(view.mutation).toHaveBeenCalledWith(
        "/pulls/{provider}/{owner}/{name}/{number}",
        expect.objectContaining({ body: { body: "My edit", expected_body: "Their edit" } }),
      ),
    );
    // Ends the send, which would otherwise block the next test's editor.
    await view.finishMutation(1);
  });

  it("keeps pending state changes scoped to their selections", async () => {
    const view = renderPendingMutations();
    await screen.findByRole("heading", { name: "Pull request 1" });
    await fireEvent.click(screen.getByRole("button", { name: "Close" }));
    await waitFor(() =>
      expect(view.mutation).toHaveBeenCalledWith(
        "/pulls/{provider}/{owner}/{name}/{number}/github-state",
        expect.objectContaining({
          params: { path: { provider: "github", owner: "acme", name: "widget", number: 1 } },
          body: { state: "closed" },
        }),
      ),
    );

    await view.rerender({ number: 2 });
    await screen.findByRole("heading", { name: "Pull request 2" });
    const close = screen.getByRole("button", { name: "Close" }) as HTMLButtonElement;
    expect(close.disabled).toBe(false);
    await fireEvent.click(close);
    await waitFor(() =>
      expect(view.mutation).toHaveBeenCalledWith(
        "/pulls/{provider}/{owner}/{name}/{number}/github-state",
        expect.objectContaining({
          params: { path: { provider: "github", owner: "acme", name: "widget", number: 2 } },
          body: { state: "closed" },
        }),
      ),
    );

    await view.finishMutation(1);
    const closing = screen.getByRole("button", { name: "Closing..." }) as HTMLButtonElement;
    expect(closing.disabled).toBe(true);
    view.pulls[1].merge_request.State = "closed";
    await view.finishMutation(2);
    const reopen = (await screen.findByRole("button", { name: "Reopen" })) as HTMLButtonElement;
    expect(reopen.disabled).toBe(false);
  });
});

describe("PullDetail approvals", () => {
  beforeEach(() => {
    localStorage.clear();
  });

  afterEach(() => {
    markdownMockState.pending = false;
    markdownMockState.pendingPromise = new Promise<string>(() => undefined);
    cleanup();
    for (const item of getFlashes()) dismissFlash(item.id);
    vi.useRealTimers();
  });
  it("uses the standard syncing indicator without duplicate progress UI", () => {
    renderPullDetail(pullDetail(), undefined, undefined, {
      detailSyncing: true,
    });

    expect(screen.getByRole("status", { name: "Syncing from GitHub" })).toBeTruthy();
    expect(document.querySelector(".refresh-banner")).toBeNull();
    expect(screen.queryByText("Refreshing...")).toBeNull();
  });

  // The full render can wait up to 30s on a video attachment check, so the
  // first paint must already accept task toggles.
  it("keeps task checkboxes usable while highlighted markdown is pending", () => {
    markdownMockState.pending = true;
    const detail = pullDetail();
    detail.merge_request.Body = ["- [ ] pending task", "", "```toml", 'model_provider = "my-custom"', "```"].join("\n");

    const { container } = renderPullDetail(detail);

    const checkbox = container.querySelector<HTMLInputElement>(".markdown-body input[type='checkbox']");
    expect(checkbox).not.toBeNull();
    expect(checkbox?.disabled).toBe(false);
    expect(checkbox?.dataset.taskIndex).toBe("0");
  });

  it("moves a task above the sibling following a nested checklist", async () => {
    const detail = pullDetail();
    detail.merge_request.Body = "- [ ] Prepare\n- [ ] Verify\n  - [ ] Linux\n- [ ] Publish";
    const setLocalPRBody = vi.fn();
    const { container } = renderPullDetail(detail, undefined, undefined, { storeOverrides: { setLocalPRBody } });
    const handle = container.querySelector(".task-drag-handle[data-task-index='0']")!;
    const target = container.querySelector(".task-list-item[data-task-index='3']")!;

    await fireEvent.dragStart(handle);
    await fireEvent(target, new MouseEvent("dragover", { bubbles: true, clientY: -1 }));
    await fireEvent.drop(target);

    expect(setLocalPRBody.mock.calls[0]?.at(-1)).toBe("- [ ] Verify\n  - [ ] Linux\n- [ ] Prepare\n- [ ] Publish");
  });

  it.each([
    { refreshed: undefined, saved: "- [ ] two\n- [ ] one" },
    { refreshed: "- [ ] new\n- [ ] one\n- [ ] two", saved: undefined },
  ])("moves a dragged task only in the body it was picked up from: $refreshed", async ({ refreshed, saved }) => {
    const detail = pullDetail();
    detail.merge_request.Body = "- [ ] one\n- [ ] two";
    const setLocalPRBody = vi.fn();
    const { container } = renderPullDetail(detail, undefined, undefined, { storeOverrides: { setLocalPRBody } });
    const handle = container.querySelector(".task-drag-handle[data-task-index='0']")!;
    const target = container.querySelector(".task-list-item[data-task-index='1']")!;

    await fireEvent.dragStart(handle);
    if (refreshed !== undefined) detail.merge_request.Body = refreshed;
    await fireEvent.dragOver(target);
    await fireEvent.drop(target);

    expect(setLocalPRBody.mock.calls.map((call) => call.at(-1))).toEqual(saved === undefined ? [] : [saved]);
  });

  it("explains that creating a workspace enables agent sessions", async () => {
    renderPullDetail(pullDetail(), undefined, undefined, { hideWorkspaceAction: false });
    await waitForWorkspaceLookup();

    const buttons = screen.getAllByRole("button", { name: "Create Workspace" });
    expect(buttons.length).toBeGreaterThan(0);
    for (const button of buttons) {
      expect(button.getAttribute("aria-describedby")).toBe("pull-create-workspace-description");
      expect(button.getAttribute("title")).toContain("PR head worktree");
      expect(button.getAttribute("title")).toContain("launch agents");
      expect(button.getAttribute("title")).toContain("local review sessions");
      expect(document.getElementById("pull-create-workspace-description")?.textContent).toContain(
        button.getAttribute("title"),
      );
    }
  });

  it("normalizes backend review decision casing before enabling approver popup", async () => {
    const detail = pullDetail();
    detail.merge_request.ReviewDecision = "approved";

    renderPullDetail(detail);

    const trigger = screen.getByRole("button", {
      name: "Approved (2)",
    });
    await fireEvent.click(trigger);

    const popup = document.querySelector(".approval-popup");
    expect(popup?.textContent).toContain("alice");
    expect(popup?.textContent).toContain("bob");
  });

  it("auto-refreshes pending CI checks while the CI panel is expanded", async () => {
    vi.useFakeTimers();
    const detail = pullDetail();
    detail.merge_request.CIStatus = "pending";
    detail.merge_request.CIChecksJSON = JSON.stringify([
      {
        name: "build",
        status: "in_progress",
        conclusion: "",
        url: "https://example.com/build",
        app: "GitHub Actions",
      },
    ]);

    const { detailStore } = renderPullDetail(detail);

    expect(detailStore.refreshPendingCI).not.toHaveBeenCalled();

    await fireEvent.click(
      screen.getByRole("button", {
        name: /CI:\s*1\s*pending\s*check/i,
      }),
    );

    expect(detailStore.refreshPendingCI).toHaveBeenCalledTimes(1);

    await vi.advanceTimersByTimeAsync(15_000);

    expect(detailStore.refreshPendingCI).toHaveBeenCalledTimes(2);
    expect(detailStore.refreshPendingCI).toHaveBeenCalledWith("acme", "widget", 1, {
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
      workflowApprovalSync: true,
    });
  });

  it("stops pending CI refreshes when the detail unmounts", async () => {
    vi.useFakeTimers();
    const detail = pullDetail();
    detail.merge_request.CIStatus = "pending";
    detail.merge_request.CIChecksJSON = JSON.stringify([
      {
        name: "build",
        status: "in_progress",
        conclusion: "",
        url: "https://example.com/build",
        app: "GitHub Actions",
      },
    ]);
    const view = renderPullDetail(detail);
    await fireEvent.click(screen.getByRole("button", { name: /CI:\s*1\s*pending\s*check/i }));
    expect(view.detailStore.refreshPendingCI).toHaveBeenCalledTimes(1);

    view.unmount();
    await vi.advanceTimersByTimeAsync(30_000);

    expect(view.detailStore.refreshPendingCI).toHaveBeenCalledTimes(1);
  });

  it("cancels pending conversation scroll restoration when the detail unmounts", async () => {
    const callbacks: FrameRequestCallback[] = [];
    const cancelFrame = vi.fn();
    vi.stubGlobal(
      "requestAnimationFrame",
      vi.fn((callback: FrameRequestCallback) => {
        callbacks.push(callback);
        return callbacks.length;
      }),
    );
    vi.stubGlobal("cancelAnimationFrame", cancelFrame);
    const view = renderPullDetail(pullDetail());
    await waitFor(() => expect(callbacks.length).toBeGreaterThan(0));
    const viewport = view.container.querySelector<HTMLDivElement>(".kit-scrollbox__viewport");
    expect(viewport).not.toBeNull();
    let scrollWrites = 0;
    Object.defineProperty(viewport, "scrollTop", {
      configurable: true,
      get: () => 42,
      set: () => {
        scrollWrites += 1;
      },
    });

    view.unmount();
    for (const callback of callbacks) callback(performance.now());
    await Promise.resolve();
    await Promise.resolve();

    expect(cancelFrame).toHaveBeenCalled();
    expect(scrollWrites).toBe(0);
  });

  it("uses one shared expanded slot for CI and stack status", async () => {
    const detail = pullDetail();
    detail.merge_request.Number = 2;
    detail.merge_request.MergeableState = "dirty";
    detail.stack = {
      native: false,
      stack_id: 1,
      stack_name: "session-recovery",
      position: 2,
      size: 3,
      health: "blocked",
      members: [
        {
          mergeable_state: "",
          reviewed_head_sha: "",
          number: 1,
          title: "base schema",
          state: "open",
          ci_status: "failure",
          review_decision: "APPROVED",
          position: 1,
          is_draft: false,
          base_branch: "main",
          blocked_by: null,
        },
        {
          mergeable_state: "",
          reviewed_head_sha: "",
          number: 2,
          title: "session storage",
          state: "open",
          ci_status: "pending",
          review_decision: "APPROVED",
          position: 2,
          is_draft: false,
          base_branch: "feat/base-schema",
          blocked_by: 1,
        },
        {
          mergeable_state: "",
          reviewed_head_sha: "",
          number: 3,
          title: "UI polish",
          state: "open",
          ci_status: "success",
          review_decision: "",
          position: 3,
          is_draft: false,
          base_branch: "feat/session-storage",
          blocked_by: 1,
        },
      ],
    };
    detail.merge_request.CIStatus = "pending";
    detail.merge_request.CIChecksJSON = JSON.stringify([
      {
        name: "frontend / vp check",
        status: "completed",
        conclusion: "failure",
        url: "https://example.com/frontend",
        app: "GitHub Actions",
      },
      {
        name: "e2e / chromium",
        status: "in_progress",
        conclusion: "",
        url: "https://example.com/e2e",
        app: "GitHub Actions",
      },
    ]);

    const apiClient = {
      GET: vi.fn(async () => {
        return {
          data: {
            AllowSquashMerge: false,
            AllowMergeCommit: false,
            AllowRebaseMerge: false,
            ViewerCanMerge: true,
          },
        };
      }),
    };

    renderPullDetail(detail, undefined, apiClient);

    await fireEvent.click(
      screen.getByRole("button", {
        name: /CI:\s*1 failed check,\s*1 pending check/i,
      }),
    );

    expect(screen.getByText("frontend / vp check")).toBeTruthy();

    await fireEvent.click(
      await screen.findByRole("button", {
        name: /Stacked: 2\/3, 1 downstack CI failure/i,
      }),
    );

    expect(screen.queryByText("frontend / vp check")).toBeNull();
    expect(screen.getByText("3 PRs · current 2/3 · downstack CI failure")).toBeTruthy();
    expect(document.querySelector(".stack-row--current .stack-dot--current")).toBeTruthy();
    expect(screen.getByText("blocked by #1")).toBeTruthy();

    const stackLinks = Array.from(document.querySelectorAll<HTMLButtonElement>(".stack-member-link")).map((button) =>
      button.textContent?.trim(),
    );
    expect(stackLinks).toEqual(["#3 UI polish", "#2 session storage", "#1 base schema"]);
    expect(document.querySelector(".stack-base-name")?.textContent?.trim()).toBe("main");

    await fireEvent.click(screen.getByTestId("merge-warnings-chip"));

    expect(screen.queryByText("3 PRs · current 2/3 · downstack CI failure")).toBeNull();
    expect(screen.getByText("This branch has conflicts that must be resolved before merging.")).toBeTruthy();
  });

  it("does not probe stack context for unstacked pull details", () => {
    const apiClient = {
      GET: vi.fn<RouteMethod>(async () => ({
        data: {
          AllowSquashMerge: false,
          AllowMergeCommit: false,
          AllowRebaseMerge: false,
          ViewerCanMerge: true,
        },
      })),
    };

    renderPullDetail(pullDetail(), undefined, apiClient);

    const paths = apiClient.GET.mock.calls.map(([path]) => String(path));
    expect(paths.some((path) => path.endsWith("/stack"))).toBe(false);
  });

  it("closes the label picker when the labels action is clicked twice", async () => {
    const detail = pullDetail();
    detail.repo.capabilities = {
      ...capabilities,
      read_labels: true,
      label_mutation: true,
    };

    renderPullDetail(detail);

    const labelsAction = screen.getByRole("button", { name: "Labels" });
    await fireEvent.click(labelsAction);

    expect(await screen.findByRole("dialog", { name: "Edit labels" })).toBeTruthy();

    await fireEvent.click(labelsAction);

    expect(screen.queryByRole("dialog", { name: "Edit labels" })).toBeNull();
  });

  it("loads the label catalog through the app runtime", async () => {
    const detail = pullDetail();
    detail.repo.capabilities = {
      ...capabilities,
      read_labels: true,
      label_mutation: true,
    };
    const repoSettings = {
      AllowSquashMerge: false,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    };
    const contextClient = {
      GET: vi.fn(async (path: string) =>
        path.endsWith("/labels")
          ? { data: { labels: [{ name: "context-label", color: "ededed", description: "" }] } }
          : { data: repoSettings },
      ),
      POST: vi.fn(async () => ({ data: {} })),
    };
    const runtimeClient = {
      GET: vi.fn(async (path: string) =>
        path.endsWith("/labels")
          ? { data: { labels: [{ name: "runtime-label", color: "ededed", description: "" }] } }
          : { data: repoSettings },
      ),
    } as unknown as GeneratedClient;

    renderPullDetail(detail, repoSettings, contextClient, { runtimeClient });
    await fireEvent.click(screen.getByRole("button", { name: "Labels" }));

    expect(await screen.findByText("runtime-label")).toBeTruthy();
    expect(screen.queryByText("context-label")).toBeNull();
  });

  it("closes and invalidates the label catalog when the pull route changes", async () => {
    const detail = pullDetail();
    detail.repo.capabilities = {
      ...capabilities,
      read_labels: true,
      label_mutation: true,
    };
    const oldCatalog = Promise.withResolvers<{ data: { labels: Label[] } }>();
    const apiClient = {
      GET: vi.fn((path: string) =>
        path.endsWith("/labels")
          ? oldCatalog.promise
          : Promise.resolve({
              data: {
                AllowSquashMerge: false,
                AllowMergeCommit: false,
                AllowRebaseMerge: false,
                ViewerCanMerge: true,
              },
            }),
      ),
      POST: vi.fn(async () => ({ data: {} })),
    };
    const { rerender } = renderPullDetail(detail, undefined, apiClient);

    await fireEvent.click(screen.getByRole("button", { name: "Labels" }));
    expect(await screen.findByRole("dialog", { name: "Edit labels" })).toBeTruthy();

    await rerender({ name: "other", repoPath: "acme/other", number: 2 });
    expect(screen.queryByRole("dialog", { name: "Edit labels" })).toBeNull();

    oldCatalog.resolve({
      data: { labels: [{ name: "old-route", color: "ededed", description: "", is_default: false }] },
    });
    await oldCatalog.promise;
    expect(screen.queryByText("old-route")).toBeNull();
  });

  it("toggles the label picker from the visible Labels action", async () => {
    const detail = pullDetail();
    detail.repo.capabilities = {
      ...capabilities,
      read_labels: true,
      label_mutation: true,
    };

    renderPullDetail(detail);

    const labelsTrigger = screen.getByRole("button", {
      name: "Labels",
    });
    await fireEvent.click(labelsTrigger);

    expect(await screen.findByRole("dialog", { name: "Edit labels" })).toBeTruthy();
    expect(document.querySelector(".actions-menu-popover")).toBeNull();

    await fireEvent.mouseDown(labelsTrigger);
    await fireEvent.click(labelsTrigger);

    expect(screen.queryByRole("dialog", { name: "Edit labels" })).toBeNull();
  });

  it("opens the visible Labels action as a non-modal popover", async () => {
    const detail = pullDetail();
    detail.repo.capabilities = {
      ...capabilities,
      read_labels: true,
      label_mutation: true,
    };

    renderPullDetail(detail);

    await fireEvent.click(screen.getByRole("button", { name: "Labels" }));

    expect(await screen.findByRole("dialog", { name: "Edit labels" })).toBeTruthy();
    expect(document.querySelector(".label-editor-backdrop")).toBeNull();

    await fireEvent.mouseDown(document.body);
    expect(screen.queryByRole("dialog", { name: "Edit labels" })).toBeNull();
  });

  it("uses the shared View menu to persist compact activity rows", async () => {
    const detail = pullDetail();
    detail.events = [
      {
        ID: 30,
        MergeRequestID: 1,
        PlatformID: 30,
        PlatformExternalID: "",
        EventType: "issue_comment",
        Author: "alice",
        Summary: "",
        Body: "Compact **activity** preview",
        MetadataJSON: "",
        CreatedAt: "2026-05-01T12:03:00Z",
        DedupeKey: "comment-30",
        DirectURL: "",
        ThreadID: null,
        Resolvable: false,
        Resolved: false,
      },
    ];
    const { container } = renderPullDetail(detail);

    expect(screen.queryByRole("button", { name: /filters/i })).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: /view/i }));
    await fireEvent.click(screen.getByRole("button", { name: /compact/i }));

    expect(localStorage.getItem("kenn-forge-detail-activity-view")).toBe("compact");
    expect(container.querySelectorAll(".event-card--compact-row")).toHaveLength(1);
    expect(container.textContent).toContain("Compact activity preview");
  });

  it("does not describe GitHub unstable mergeability as required checks", () => {
    const detail = pullDetail();
    detail.merge_request.MergeableState = "unstable";
    detail.merge_request.CIStatus = "failure";
    detail.merge_request.CIChecksJSON = JSON.stringify([
      {
        name: "e2e",
        status: "completed",
        conclusion: "failure",
        url: "https://example.com/e2e",
        app: "GitHub Actions",
      },
    ]);

    renderPullDetail(detail);

    expect(screen.queryByTestId("merge-warnings-chip")).toBeNull();
  });

  it("shows required CI warnings behind the merge warnings chip", async () => {
    const detail = pullDetail();
    detail.merge_request.CIStatus = "failure";
    detail.merge_request.CIChecksJSON = JSON.stringify([
      {
        name: "build",
        status: "completed",
        conclusion: "failure",
        url: "https://example.com/build",
        app: "GitHub Actions",
        required: true,
      },
    ]);

    renderPullDetail(detail);

    const chip = screen.getByTestId("merge-warnings-chip");
    expect(chip.textContent).toContain("1 merge warning");
    expect(screen.queryByText("Required status checks have not passed: build.")).toBeNull();

    await fireEvent.click(chip);

    expect(screen.getByText("Required status checks have not passed: build.")).toBeTruthy();
  });

  describe("required review notice", () => {
    const noticeText = "This pull request needs an approving review before merging.";

    function reviewRequiredDetail(): PullDetail {
      const detail = pullDetail();
      detail.merge_request.MergeableState = "blocked";
      detail.merge_request.merge_rules = "blocked";
      detail.merge_request.ReviewDecision = "review_required";
      return detail;
    }

    it("shows the notice and the chip while the required review blocks the merge", () => {
      renderPullDetail(reviewRequiredDetail());

      expect(screen.getByText(noticeText).closest("[role=status]")).not.toBeNull();
      expect(screen.getByText("Review required")).toBeTruthy();
    });

    it("keeps the notice while required checks are pending", () => {
      const detail = reviewRequiredDetail();
      detail.merge_request.CIStatus = "pending";

      renderPullDetail(detail);

      expect(screen.getByText(noticeText)).toBeTruthy();
    });

    it("keeps only the chip when the merge credential is not blocked", () => {
      const detail = reviewRequiredDetail();
      detail.merge_request.merge_rules = "clear";

      renderPullDetail(detail);

      expect(screen.queryByText(noticeText)).toBeNull();
      expect(screen.getByText("Review required")).toBeTruthy();
    });

    it("shows nothing new when the provider reports no required review", () => {
      const detail = reviewRequiredDetail();
      detail.merge_request.ReviewDecision = "";

      renderPullDetail(detail);

      expect(screen.queryByText(noticeText)).toBeNull();
      expect(screen.queryByText("Review required")).toBeNull();
    });

    it("shows nothing for a merged pull request", () => {
      const detail = reviewRequiredDetail();
      detail.merge_request.State = "merged";

      renderPullDetail(detail);

      expect(screen.queryByText(noticeText)).toBeNull();
      expect(screen.queryByText("Review required")).toBeNull();
    });
  });

  describe("behind-base notice", () => {
    const noticeText = "This branch is behind main and must be updated before merging.";

    function behindDetail(updateBranch: boolean): PullDetail {
      const detail = pullDetail();
      detail.merge_request.MergeableState = "behind";
      detail.repo.capabilities = { ...capabilities, update_branch: updateBranch };
      return detail;
    }

    it("offers the only Update branch action from the notice when the provider can update", () => {
      renderPullDetail(behindDetail(true));

      const notice = screen.getByText(noticeText).closest<HTMLElement>("[role=status]");
      expect(notice).not.toBeNull();
      expect(within(notice!).getByRole("button", { name: "Update branch" })).toBeTruthy();
      expect(screen.getAllByRole("button", { name: "Update branch" })).toHaveLength(1);
      expect(screen.queryByTestId("merge-warnings-chip")).toBeNull();
    });

    it("shows the notice without an update action when the provider cannot update", () => {
      renderPullDetail(behindDetail(false));

      expect(screen.getByText(noticeText)).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Update branch" })).toBeNull();
    });

    it("keeps Update branch in the actions when a branch is behind but not blocked", () => {
      const detail = behindDetail(true);
      detail.merge_request.MergeableState = "clean";
      detail.repo.operations = repoOperations({ update_branch: { available: true } });

      renderPullDetail(detail);

      expect(screen.queryByText(noticeText)).toBeNull();
      expect(screen.getByRole("button", { name: "Update branch" }).closest("[role=status]")).toBeNull();
    });

    it("keeps a merge queue target's behind state as a merge warning", async () => {
      const detail = behindDetail(false);
      detail.merge_queue_target = { branch: "main", merge_method: "squash" };

      renderPullDetail(detail);

      expect(screen.queryByText(noticeText)).toBeNull();

      await fireEvent.click(screen.getByTestId("merge-warnings-chip"));

      expect(screen.getByText("This branch is behind the base branch.")).toBeTruthy();
    });

    it("hides the notice for a closed pull request", () => {
      const detail = behindDetail(true);
      detail.merge_request.State = "closed";

      renderPullDetail(detail);

      expect(screen.queryByText(noticeText)).toBeNull();
    });

    it("hides the notice while the detail is stale for the route", () => {
      const detail = behindDetail(true);
      detail.repo_owner = "someone-else";

      renderPullDetail(detail);

      expect(screen.queryByText(noticeText)).toBeNull();
    });
  });

  it("names a required check that never reported in the merge warnings", async () => {
    const detail = pullDetail();
    detail.merge_request.CIStatus = "pending";
    detail.merge_request.CIChecksJSON = JSON.stringify([
      { name: "lint", status: "completed", conclusion: "success", url: "", app: "", required: true },
      {
        name: "deploy-gate",
        status: "expected",
        conclusion: "",
        url: "",
        app: "",
        required: true,
        origin: "required_rule",
      },
    ]);

    renderPullDetail(detail);

    await fireEvent.click(screen.getByTestId("merge-warnings-chip"));

    expect(screen.getByText("Required status checks have not passed: deploy-gate.")).toBeTruthy();
  });

  it("raises no required-checks warning while a required check is running", () => {
    const detail = pullDetail();
    detail.merge_request.CIStatus = "pending";
    detail.merge_request.CIChecksJSON = JSON.stringify([
      { name: "lint", status: "in_progress", conclusion: "", url: "", app: "", required: true },
    ]);

    renderPullDetail(detail);

    expect(screen.queryByTestId("merge-warnings-chip")).toBeNull();
  });

  it("raises no required-checks warning when every required check passed", () => {
    const detail = pullDetail();
    detail.merge_request.CIStatus = "success";
    detail.merge_request.CIChecksJSON = JSON.stringify([
      { name: "lint", status: "completed", conclusion: "success", url: "", app: "", required: true },
    ]);

    renderPullDetail(detail);

    expect(screen.queryByTestId("merge-warnings-chip")).toBeNull();
  });

  it("labels the chip Conflicts and links to the provider when the branch is dirty", async () => {
    const detail = pullDetail();
    detail.merge_request.MergeableState = "dirty";

    renderPullDetail(detail);

    const chip = screen.getByTestId("merge-warnings-chip");
    expect(chip.textContent).toContain("Conflicts");

    await fireEvent.click(chip);

    expect(screen.getByText("This branch has conflicts that must be resolved before merging.")).toBeTruthy();
    const link = screen.getByRole("link", { name: "View on GitHub" });
    expect(link.getAttribute("href")).toBe(detail.merge_request.URL);
  });

  it.each([
    ["blocked", "Branch protection or repository rules block this merge."],
    ["blocked_bypassable", "Branch protection or repository rules block this merge. You can bypass them."],
  ])("warns when the rules block the merge credential (%s)", async (rules, text) => {
    const detail = pullDetail();
    detail.merge_request.MergeableState = "blocked";
    detail.merge_request.merge_rules = rules;
    detail.merge_request.CIStatus = "success";

    renderPullDetail(detail);

    const chip = screen.getByTestId("merge-warnings-chip");
    expect(chip.textContent).toContain("1 merge warning");

    await fireEvent.click(chip);

    expect(screen.getByText(text)).toBeTruthy();
  });

  it.each([
    ["the merge credential sees the rules as clear", "clear", "success"],
    ["the merge credential's answer has not arrived", "", "success"],
    ["required checks are still running", "blocked", "pending"],
  ])("does not warn about rules when %s", (_case, rules, ciStatus) => {
    const detail = pullDetail();
    detail.merge_request.MergeableState = "blocked";
    detail.merge_request.merge_rules = rules;
    detail.merge_request.CIStatus = ciStatus;

    renderPullDetail(detail);

    expect(screen.queryByTestId("merge-warnings-chip")).toBeNull();
  });

  it("shows only server warnings on the chip when the detail is stale", async () => {
    const detail = pullDetail();
    detail.repo_owner = "someone-else";
    detail.merge_request.MergeableState = "dirty";
    detail.warnings = ["Example sync warning"];

    renderPullDetail(detail);

    const chip = screen.getByTestId("merge-warnings-chip");
    expect(chip.textContent).toContain("1 merge warning");

    await fireEvent.click(chip);

    expect(screen.getByText("Example sync warning")).toBeTruthy();
    expect(screen.queryByText("This branch has conflicts that must be resolved before merging.")).toBeNull();
  });

  it("does not render the merge button when repo permissions disallow merging", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;

    renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: true,
      AllowRebaseMerge: true,
      ViewerCanMerge: false,
    });

    await vi.waitFor(() => {
      expect(screen.queryByRole("button", { name: /merge/i })).toBeNull();
    });
  });

  it("renders the merge button as disabled with reason when operations.merge_pr.available is false", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    const retryAt = "2026-05-19T14:35:00Z";
    const localRetryTime = new Date(retryAt).toLocaleTimeString(undefined, {
      hour: "2-digit",
      minute: "2-digit",
      hourCycle: "h23",
    });

    renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
      operations: repoOperations({
        merge_pr: {
          available: false,
          code: "rate_limited",
          unavailable_reason: "github.com rate-limited",
          retry_at: retryAt,
        },
      }),
    });

    const button = await vi.waitFor(() => {
      const found = screen.queryByRole("button", { name: /merge/i });
      expect(found).not.toBeNull();
      return found as HTMLButtonElement;
    });
    expect(button.disabled).toBe(true);
    expect(button.title).toBe(`github.com rate-limited; retry at ${localRetryTime}`);
  });

  it("lets the user cancel a queued merge while an immediate merge is rate-limited", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.deferred_merge_pending = true;

    const { detailStore } = renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
      operations: repoOperations({
        merge_pr: { available: false, code: "rate_limited", unavailable_reason: "github.com rate-limited" },
      }),
    });

    const queued = await screen.findByRole<HTMLButtonElement>("button", { name: "Merging after CI" });
    expect(queued.disabled).toBe(false);
    await fireEvent.click(queued);
    expect(detailStore.cancelDeferredMerge).toHaveBeenCalledTimes(1);
  });

  it("disables ready-for-review with reason when its operation is unavailable", async () => {
    // A GitHub App split host with no user write credential reports
    // missing_write_credential on every mutation; non-merge actions
    // must disable with the reason instead of failing at request time.
    const detail = pullDetail();
    detail.repo.capabilities.ready_for_review = true;
    detail.merge_request.IsDraft = true;

    renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
      operations: repoOperations({
        mark_ready_for_review: {
          available: false,
          code: "missing_write_credential",
          unavailable_reason: "No user credential for writes on github.com",
        },
      }),
    });

    const button = await vi.waitFor(() => {
      const found = screen.queryByRole("button", { name: /ready for review/i });
      expect(found).not.toBeNull();
      expect((found as HTMLButtonElement).disabled).toBe(true);
      return found as HTMLButtonElement;
    });
    expect(button.disabled).toBe(true);
    expect(button.title).toBe("No user credential for writes on github.com");
  });

  it("keeps the credential reason off the comment box while the sign-in notice shows", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.comment_mutation = true;

    const repoSettings = {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
      operations: repoOperations({
        add_comment: {
          available: false,
          code: "missing_write_credential",
          unavailable_reason: "No user credential for writes on github.com",
        },
      }),
    };
    renderPullDetail(detail, repoSettings, undefined, {
      runtimeClient: {
        GET: vi.fn(async (path: string) => ({
          data:
            path === "/settings/local"
              ? makeStartupSnapshot()
              : path === "/snapshot"
                ? { hosts: [], workspaces: [] }
                : repoSettings,
        })),
        POST: vi.fn(),
      },
    });

    expect(await screen.findByText("Merging, reviewing, and commenting need your GitHub account.")).toBeTruthy();
    expect(await screen.findByRole("button", { name: "Add a GitHub token" })).toBeTruthy();
    expect(screen.queryByText("No user credential for writes on github.com")).toBeNull();
  });

  describe("Convert to draft action", () => {
    function draftableDetail(): PullDetail {
      const detail = pullDetail();
      detail.repo.capabilities = {
        ...capabilities,
        draft_mutation: true,
        ready_for_review: true,
      } as PullDetail["repo"]["capabilities"];
      return detail;
    }

    it("converts an open pull request through the shared state mutation", async () => {
      const { detailStore } = renderPullDetail(draftableDetail());

      await fireEvent.click(screen.getByRole("button", { name: "Convert to draft" }));

      expect(detailStore.setPullState).toHaveBeenCalledWith(
        {
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "widget",
          repoPath: "acme/widget",
        },
        1,
        "draft",
        expect.objectContaining({ onSuccess: expect.any(Function), onSettled: expect.any(Function) }),
      );
    });

    it("offers Ready for review in its place on a draft", () => {
      renderPullDetail(draftableDetail());
      expect(screen.getByRole("button", { name: "Convert to draft" })).toBeTruthy();
      expect(screen.queryByRole("button", { name: /ready for review/i })).toBeNull();
      cleanup();

      const detail = draftableDetail();
      detail.merge_request.IsDraft = true;
      renderPullDetail(detail);

      expect(screen.getByRole("button", { name: /ready for review/i })).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Convert to draft" })).toBeNull();
    });

    it("stays hidden for a provider without the capability", () => {
      renderPullDetail(draftableDetail());
      expect(screen.getByRole("button", { name: "Convert to draft" })).toBeTruthy();
      cleanup();

      const detail = draftableDetail();
      detail.repo.capabilities = {
        ...detail.repo.capabilities,
        draft_mutation: false,
      };
      renderPullDetail(detail);

      expect(screen.queryByRole("button", { name: "Convert to draft" })).toBeNull();
    });

    it("stays hidden on a closed pull request", () => {
      renderPullDetail(draftableDetail());
      expect(screen.getByRole("button", { name: "Convert to draft" })).toBeTruthy();
      cleanup();

      const detail = draftableDetail();
      detail.merge_request.State = "closed";
      renderPullDetail(detail);

      expect(screen.queryByRole("button", { name: "Convert to draft" })).toBeNull();
    });

    it("disables with the reason when the operation is unavailable", async () => {
      const detail = draftableDetail();
      detail.repo.operations = repoOperations({
        mark_draft: {
          available: false,
          code: "missing_write_credential",
          unavailable_reason: "No user credential for writes on github.com",
        },
      });

      const { detailStore } = renderPullDetail(detail);

      const button = screen.getByRole<HTMLButtonElement>("button", { name: "Convert to draft" });
      expect(button.disabled).toBe(true);
      expect(button.title).toBe("No user credential for writes on github.com");
      await fireEvent.click(button);
      expect(detailStore.setPullState).not.toHaveBeenCalled();
    });

    it("names only the running conversion while it is in flight", async () => {
      const { detailStore } = renderPullDetail(draftableDetail());
      let settle = () => {};
      detailStore.setPullState.mockImplementation((_ref, _number, _state, callbacks) => {
        settle = () => callbacks.onSettled?.();
      });

      await fireEvent.click(screen.getByRole("button", { name: "Convert to draft" }));

      const converting = screen.getByRole<HTMLButtonElement>("button", { name: "Converting..." });
      expect(converting.disabled).toBe(true);
      const close = screen.getByRole<HTMLButtonElement>("button", { name: "Close" });
      expect(close.disabled).toBe(true);
      expect(screen.queryByRole("button", { name: "Closing..." })).toBeNull();

      settle();
      await waitFor(() => expect(screen.getByRole("button", { name: "Convert to draft" })).toBeTruthy());
    });

    it("joins the phone action grid", () => {
      renderPullDetail(draftableDetail(), undefined, undefined, { phonePresentation: true });

      const grid = screen.getByRole("group", { name: "Pull request actions" });
      expect(within(grid).getByRole("button", { name: "Convert to draft" })).toBeTruthy();
    });
  });

  it("gates actions from the detail payload before repo settings resolve", async () => {
    // The detail payload carries repo.operations as the primary
    // source; the separate /repo settings request is only a fallback.
    // Here the settings response has no operations at all, so only a
    // payload-sourced gate can disable the button.
    const detail = pullDetail();
    detail.repo.capabilities.ready_for_review = true;
    detail.merge_request.IsDraft = true;
    detail.repo.operations = repoOperations({
      mark_ready_for_review: {
        available: false,
        code: "missing_write_credential",
        unavailable_reason: "No user credential for writes on github.com",
      },
    });

    renderPullDetail(detail);

    const button = await vi.waitFor(() => {
      const found = screen.queryByRole("button", { name: /ready for review/i });
      expect(found).not.toBeNull();
      return found as HTMLButtonElement;
    });
    expect(button.disabled).toBe(true);
    expect(button.title).toBe("No user credential for writes on github.com");
  });

  it("hides review suggestion apply actions when the pull request is not open", async () => {
    const detail = pullDetail();
    addReviewSuggestionToDetail(detail);
    detail.merge_request.State = "closed";

    renderPullDetail(detail);

    expect(screen.getByText("This can return directly.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Commit suggestion" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Add suggestion to batch" })).toBeNull();
  });

  it.each([false, true])("offers to resolve a review thread only on a confirmed detail (cached=%s)", async (cached) => {
    const detail = pullDetail();
    addReviewSuggestionToDetail(detail);
    detail.repo.capabilities.review_thread_resolution = true;
    renderPullDetail(detail, undefined, undefined, {
      detailFromCache: cached,
      diff: makeReviewSuggestionDiffStore(),
      diffReviewDraft: { setRouteContext: vi.fn(), isSubmitting: () => false },
    });

    await screen.findByText("This can return directly.");
    expect(screen.queryAllByRole("button", { name: "Resolve" })).toHaveLength(cached ? 0 : 1);
  });

  it("uses the controlled detail tab when a focused review thread jumps to its diff", async () => {
    const detail = pullDetail();
    addReviewSuggestionToDetail(detail);
    const onDetailTabChange = vi.fn();
    const { navigate } = renderPullDetail(detail, undefined, undefined, {
      hideTabs: true,
      diff: makeReviewSuggestionDiffStore(),
      diffReviewDraft: {
        setRouteContext: vi.fn(),
        isSubmitting: () => false,
      },
      onDetailTabChange,
    });

    await fireEvent.click(await screen.findByRole("button", { name: "Jump to diff" }));

    expect(onDetailTabChange).toHaveBeenCalledWith("files");
    expect(navigate).not.toHaveBeenCalled();
  });

  it("routes a failed suggestion refresh through shared conflict recovery", async () => {
    const detail = pullDetail();
    addReviewSuggestionToDetail(detail);
    const repoSettings = {
      AllowSquashMerge: false,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
      operations: detail.repo.operations,
    };
    const apiClient = {
      GET: vi.fn(async (path: string) => {
        if (path.includes("/repos/")) {
          return { data: repoSettings };
        }
        return { data: detail };
      }),
      POST: vi.fn(async (path: string) => {
        if (path.endsWith("/review-suggestions/apply")) {
          return {
            error: {
              code: "conflict",
              type: "about:blank",
              detail: "target changed since it was reviewed; refresh and retry",
              details: { reason: "stale_state" },
            },
          };
        }
        if (path.endsWith("/sync")) {
          return {
            error: {
              code: "sync_failed",
              type: "about:blank",
              detail: "provider refresh failed",
            },
          };
        }
        return { data: {} };
      }),
    };
    detailRuntime = makeTestAppRuntime(apiClient as unknown as GeneratedClient);
    const detailStore = createDetailStore({ runtime: detailRuntime });
    detailStore.loadDetail("acme", "widget", 1, {
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
      sync: false,
    });
    await waitFor(() => expect(detailStore.isDetailLoading()).toBe(false));

    render(PullDetailTestHarness, {
      props: {
        runtime: detailRuntime,
        detailProps: {
          owner: "acme",
          name: "widget",
          number: 1,
          provider: "github",
          platformHost: "github.com",
          repoPath: "acme/widget",
          hideWorkspaceAction: true,
          // Background sync would re-fetch the original fixture and race
          // the fail-closed state this test asserts.
          autoSync: false,
        },
      },
      context: new Map<symbol, unknown>([
        [
          STORES_KEY,
          {
            detail: detailStore,
            pulls: { loadPulls: vi.fn() },
            activity: { loadActivity: vi.fn() },
            diff: makeReviewSuggestionDiffStore(),
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
            detailActivityView: createDetailActivityViewStore(),
            events: { subscribeWorkspaceEvents: () => () => undefined },
            settings: {
              getWorkspaceSettings: () => ({ default_execution_target: "" }),
              getLaunchTargets: () => [],
              getDetailSettings: () => ({ initial_timeline_entry_limit: 250 }),
              isModeVisible: () => false,
            },
          },
        ],
        [NAVIGATE_KEY, vi.fn()],
      ]),
    });

    const commitButton = await vi.waitFor(() => {
      const found = screen.getByRole("button", { name: "Commit suggestion" }) as HTMLButtonElement;
      expect(found.disabled).toBe(false);
      return found;
    });
    await fireEvent.click(commitButton);

    await vi.waitFor(() => {
      expect(screen.queryByRole("button", { name: "Commit suggestion" })).toBeNull();
      expect(screen.queryByRole("button", { name: "Add suggestion to batch" })).toBeNull();
      expect(screen.getByText(/head commit changed since this pull request was reviewed/i)).toBeTruthy();
      expect(screen.getByRole("alert").textContent).toContain("Could not refresh the pull request");
    });
  });

  it("disables approve with reason when submit_review is unavailable", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.review_mutation = true;

    renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
      operations: repoOperations({
        submit_review: {
          available: false,
          code: "missing_write_credential",
          unavailable_reason: "No user credential for writes on github.com",
        },
      }),
    });

    const button = await vi.waitFor(() => {
      const found = screen.queryByRole("button", { name: /^approve$/i });
      expect(found).not.toBeNull();
      expect((found as HTMLButtonElement).disabled).toBe(true);
      return found as HTMLButtonElement;
    });
    expect(button.disabled).toBe(true);
    expect(button.title).toBe("No user credential for writes on github.com");
  });

  it("opens the merge modal in deferred mode when CI is still pending", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.merge_request.CIStatus = "pending";
    detail.merge_request.CIChecksJSON = JSON.stringify([
      {
        name: "build",
        status: "in_progress",
        conclusion: "",
        url: "https://example.com/build",
        app: "GitHub Actions",
      },
    ]);

    renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    });

    await fireEvent.click(await screen.findByRole("button", { name: "Squash and merge" }));

    expect(screen.getByRole("dialog", { name: "Merge Pull Request" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Merge after CI" })).toBeTruthy();
  });

  it("tells the merge modal which native stack members stay open", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.merge_request.Number = 1;
    detail.stack = {
      stack_id: 1,
      stack_name: "feature",
      position: 1,
      size: 2,
      health: "ready",
      native: true,
      members: [
        {
          reviewed_head_sha: "",
          number: 1,
          title: "base",
          state: "open",
          ci_status: "success",
          review_decision: "",
          mergeable_state: "clean",
          position: 1,
          is_draft: false,
          base_branch: "main",
          blocked_by: null,
        },
        {
          reviewed_head_sha: "",
          number: 2,
          title: "follow-up",
          state: "open",
          ci_status: "success",
          review_decision: "",
          mergeable_state: "clean",
          position: 2,
          is_draft: false,
          base_branch: "feature/base",
          blocked_by: null,
        },
      ],
    };

    renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    });

    await fireEvent.click(await screen.findByRole("button", { name: "Squash and merge" }));

    const dialog = screen.getByRole("dialog", { name: "Merge Pull Request" });
    expect(within(dialog).getByText("Only this pull request merges.")).toBeTruthy();
    expect(within(dialog).getByText(/#2\s+stays open/)).toBeTruthy();
  });

  function twoMemberStack(native: boolean): NonNullable<PullDetail["stack"]> {
    return {
      stack_id: 1,
      stack_name: "feature",
      position: 2,
      size: 2,
      health: "ready",
      native,
      ...(native ? {} : { mid_stack_blocker: 1 }),
      members: [
        {
          reviewed_head_sha: "",
          number: 1,
          title: "base",
          state: "open",
          ci_status: "success",
          review_decision: "",
          mergeable_state: "clean",
          position: 1,
          is_draft: false,
          base_branch: "main",
          blocked_by: null,
        },
        {
          reviewed_head_sha: "",
          number: 2,
          title: "follow-up",
          state: "open",
          ci_status: "success",
          review_decision: "",
          mergeable_state: "clean",
          position: 2,
          is_draft: false,
          base_branch: "feature/base",
          blocked_by: null,
        },
      ],
    };
  }

  it("merges a native stack from its top member while mid-stack merges are disabled", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.merge_request.Number = 2;
    detail.stack = twoMemberStack(true);

    renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    });

    const button = await screen.findByRole("button", { name: "Merge stack: 2 pull requests" });
    expect((button as HTMLButtonElement).disabled).toBe(false);
    await fireEvent.click(button);

    const dialog = screen.getByRole("dialog", { name: "Merge Stack" });
    expect(within(dialog).getByRole("button", { name: "Squash and merge 2 pull requests" })).toBeTruthy();
  });

  it("offers Enqueue stack for a native stack whose base has a merge queue", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.merge_request.Number = 2;
    detail.stack = twoMemberStack(true);
    detail.merge_queue_target = { branch: "main", merge_method: "squash" };

    renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    });

    const button = await screen.findByRole("button", { name: "Enqueue stack: 2 pull requests" });
    expect((button as HTMLButtonElement).disabled).toBe(false);
    expect(within(button).getByText("2")).toBeTruthy();
  });

  it("blocks merging an inferred stack member the server reports would leave one behind", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.merge_request.Number = 2;
    detail.stack = twoMemberStack(false);

    renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    });

    const button = await screen.findByRole("button", { name: "Squash and merge" });
    expect((button as HTMLButtonElement).disabled).toBe(true);
    expect(button.title).toBe("Merge #1 first; mid-stack merges are disabled in settings");
  });

  it("tells the user to turn on native stacks when a GitHub stack top is blocked with them off", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.merge_request.Number = 2;
    detail.stack = twoMemberStack(false);

    const { settings } = renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    });
    settings.setPullRequestSettings({ allow_mid_stack_merges: false, prefer_github_native_stacks: false });

    const button = await screen.findByRole("button", { name: "Squash and merge" });
    await waitFor(() => {
      expect(button.title).toBe(
        'Merge #1 first; mid-stack merges are disabled in settings. To merge a stack made with gh stack from its top, turn on "Prefer GitHub native stacks" in settings',
      );
    });
    expect((button as HTMLButtonElement).disabled).toBe(true);
  });

  it("does not suggest GitHub native stacks for a blocked stack on another provider", async () => {
    const detail = pullDetail();
    detail.repo.provider = "gitlab";
    detail.repo.platform_host = "gitlab.example.com";
    detail.repo.capabilities.merge_mutation = true;
    detail.merge_request.Number = 2;
    detail.stack = twoMemberStack(false);

    const { settings } = renderPullDetail(
      detail,
      { AllowSquashMerge: true, AllowMergeCommit: false, AllowRebaseMerge: false, ViewerCanMerge: true },
      undefined,
      { detailProps: { provider: "gitlab", platformHost: "gitlab.example.com" } },
    );
    settings.setPullRequestSettings({ allow_mid_stack_merges: false, prefer_github_native_stacks: false });

    const button = await screen.findByRole("button", { name: "Squash and merge" });
    expect(button.title).toBe("Merge #1 first; mid-stack merges are disabled in settings");
  });

  it("does not offer a merge action when no merge method is enabled", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.repo.operations = repoOperations({
      merge_pr: { available: true },
    });

    const settings = {
      AllowSquashMerge: false,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    };
    const apiClient = {
      GET: vi.fn(async () => ({ data: settings })),
      POST: vi.fn(async () => ({ data: {} })),
    };
    renderPullDetail(detail, settings, apiClient);

    await waitFor(() => expect(apiClient.GET).toHaveBeenCalled());
    await tick();
    expect(screen.queryByRole("button", { name: /^merge$/i })).toBeNull();
  });

  it("leaves the workspace to its deletion event when cleanup fails after a merge", async () => {
    const notifyWorkspaceDeleted = vi.spyOn(workspaceHost, "notifyWorkspaceDeleted");
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.workspace = { id: "ws-1", status: "ready" };
    const apiClient = {
      GET: vi.fn(async (path: string) => ({
        data:
          path === "/workspaces/{id}"
            ? { commits_not_in_pr_head: 0 }
            : { AllowSquashMerge: true, AllowMergeCommit: false, AllowRebaseMerge: false, ViewerCanMerge: true },
      })),
      POST: vi.fn<RouteMethod>(async () => ({
        data: {
          merged: true,
          sha: "merge-sha",
          message: "merged",
          workspace_cleanup_warning: "workspace has uncommitted changes",
        },
        error: undefined,
      })),
    };
    renderPullDetail(
      detail,
      {
        AllowSquashMerge: true,
        AllowMergeCommit: false,
        AllowRebaseMerge: false,
        ViewerCanMerge: true,
      },
      apiClient,
    );

    await fireEvent.click(await screen.findByRole("button", { name: "Squash and merge" }));
    await waitFor(() =>
      expect(screen.getByRole<HTMLInputElement>("checkbox", { name: "Delete workspace after merge" }).checked).toBe(
        true,
      ),
    );
    await fireEvent.click(
      within(screen.getByRole("dialog", { name: "Merge Pull Request" })).getByRole("button", {
        name: "Squash and merge",
      }),
    );

    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Merge Pull Request" })).toBeNull());
    await waitFor(() => {
      expect(getFlashes()).toContainEqual(
        expect.objectContaining({
          message: expect.stringMatching(/merged.*workspace was not pruned.*uncommitted changes/i),
          tone: "warning",
        }),
      );
    });
    expect(apiClient.POST.mock.calls.at(-1)?.[1]).toMatchObject({ body: { delete_workspace_id: "ws-1" } });
    expect(notifyWorkspaceDeleted).not.toHaveBeenCalled();
    notifyWorkspaceDeleted.mockRestore();
  });

  it.each([
    { diff: "reviewed", reviewedHead: "head", platformHead: "synced-head" },
    { diff: "unavailable", reviewedHead: "", platformHead: "head" },
  ])(
    "counts commits against the head the merge dialog opened with ($diff diff)",
    async ({ reviewedHead, platformHead }) => {
      const detail = pullDetail();
      detail.reviewed_head_sha = reviewedHead;
      detail.platform_head_sha = platformHead;
      detail.repo.capabilities.merge_mutation = true;
      detail.workspace = { id: "ws-1", status: "ready" };
      let current = detail;
      const settings = {
        AllowSquashMerge: true,
        AllowMergeCommit: false,
        AllowRebaseMerge: false,
        ViewerCanMerge: true,
      };
      const reads: unknown[] = [];
      const apiClient = {
        GET: vi.fn(async (path: string, options?: Record<string, unknown>) => {
          if (path.startsWith("/repo/")) return { data: settings };
          if (path !== "/workspaces/{id}") return { data: current };
          reads.push(options?.["params"]);
          return { data: { commits_not_in_pr_head: 2 } };
        }),
        POST: vi.fn<RouteMethod>(async () => ({ data: {} })),
      };
      detailRuntime = makeTestAppRuntime(apiClient as unknown as GeneratedClient);
      const store = createDetailStore({ runtime: detailRuntime });
      const ref = { provider: "github", platformHost: "github.com", repoPath: "acme/widget", sync: false };
      store.loadDetail("acme", "widget", 1, ref);
      await waitFor(() => expect(store.isDetailLoading()).toBe(false));
      renderPullDetail(detail, settings, apiClient, { store, detailProps: { autoSync: false } });

      await fireEvent.click(await screen.findByRole("button", { name: "Squash and merge" }));
      const dialog = within(screen.getByRole("dialog", { name: "Merge Pull Request" }));
      const checkbox = dialog.getByRole<HTMLInputElement>("checkbox", { name: "Delete workspace after merge" });
      await waitFor(() =>
        expect(dialog.getByRole("status").textContent).toContain("2 commits in this workspace aren't"),
      );
      await fireEvent.click(checkbox);

      current = {
        ...detail,
        reviewed_head_sha: "newer-head",
        platform_head_sha: "newer-head",
        workspace: { id: "ws-2", status: "ready" },
      };
      store.loadDetail("acme", "widget", 1, ref);

      await waitFor(() => expect(store.getDetail()?.workspace?.id).toBe("ws-2"));
      await tick();
      expect(dialog.getByRole("status").textContent).toContain("2 commits in this workspace aren't");
      expect(reads).toEqual([{ path: { id: "ws-1" }, query: { pr_head: "head" } }]);
      await fireEvent.click(dialog.getByRole("button", { name: "Squash and merge" }));
      await waitFor(() =>
        expect(apiClient.POST.mock.calls.at(-1)?.[1]).toMatchObject({ body: { delete_workspace_id: "ws-1" } }),
      );
    },
  );

  it("closes the merge modal immediately, shows progress, and reports a delayed rejection", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    let resolveMerge!: (value: unknown) => void;
    const apiClient = {
      GET: vi.fn(async (path: string) => ({
        data: path.startsWith("/repo/")
          ? {
              AllowSquashMerge: true,
              AllowMergeCommit: false,
              AllowRebaseMerge: false,
              ViewerCanMerge: true,
            }
          : detail,
      })),
      POST: vi.fn(
        () =>
          new Promise((resolve) => {
            resolveMerge = resolve;
          }),
      ),
    };
    detailRuntime = makeTestAppRuntime(apiClient as unknown as GeneratedClient);
    const store = createDetailStore({ runtime: detailRuntime });
    store.loadDetail("acme", "widget", 1, {
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
      sync: false,
    });
    await waitFor(() => expect(store.isDetailLoading()).toBe(false));
    renderPullDetail(
      detail,
      {
        AllowSquashMerge: true,
        AllowMergeCommit: false,
        AllowRebaseMerge: false,
        ViewerCanMerge: true,
      },
      apiClient,
      { store, detailProps: { autoSync: false } },
    );

    await fireEvent.click(await screen.findByRole("button", { name: "Squash and merge" }));
    await fireEvent.click(
      within(screen.getByRole("dialog", { name: "Merge Pull Request" })).getByRole("button", {
        name: "Squash and merge",
      }),
    );
    expect(screen.queryByRole("dialog", { name: "Merge Pull Request" })).toBeNull();
    expect(screen.getByRole<HTMLButtonElement>("button", { name: "Merging" }).disabled).toBe(true);
    await waitFor(() => expect(apiClient.POST).toHaveBeenCalledOnce());
    resolveMerge({
      error: {
        code: "conflict",
        type: "about:blank",
        status: 409,
        detail: "merge blocked by provider",
        details: { reason: "conflict" },
      },
    });
    await waitFor(() =>
      expect(getFlashes()).toContainEqual(
        expect.objectContaining({
          message: expect.stringContaining("merge blocked by provider"),
          tone: "danger",
        }),
      ),
    );
    expect(screen.getByRole<HTMLButtonElement>("button", { name: "Squash and merge" }).disabled).toBe(false);
  });

  it("opens the merge modal in deferred mode when aggregate CI is pending without check rows", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.merge_request.CIStatus = "pending";
    detail.merge_request.CIChecksJSON = "";

    renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    });

    await fireEvent.click(await screen.findByRole("button", { name: "Squash and merge" }));

    expect(screen.getByRole("dialog", { name: "Merge Pull Request" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Merge after CI" })).toBeTruthy();
  });

  it("cancels a queued merge when its button is clicked", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.deferred_merge_pending = true;
    detail.merge_request.CIStatus = "pending";
    detail.merge_request.CIChecksJSON = JSON.stringify([
      {
        name: "build",
        status: "in_progress",
        conclusion: "",
        url: "https://example.com/build",
        app: "GitHub Actions",
      },
    ]);

    const { detailStore } = renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    });

    const queued = await vi.waitFor(() => {
      const found = screen.queryByRole("button", { name: "Merging after CI" });
      expect(found).not.toBeNull();
      return found as HTMLButtonElement;
    });
    expect(queued.disabled).toBe(false);
    expect(queued.title).toBe("Cancel queued merge");

    await fireEvent.click(queued);
    expect(detailStore.cancelDeferredMerge).toHaveBeenCalledTimes(1);
    expect(detailStore.cancelDeferredMerge.mock.calls[0]?.[1]).toBe(detail.merge_request.Number);
    expect(screen.queryByRole("dialog", { name: "Merge Pull Request" })).toBeNull();
  });

  describe("when the provider reports the merge is blocked", () => {
    const squashOnly = {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    };

    function blockedDetail(): PullDetail {
      const detail = pullDetail();
      detail.repo.capabilities.merge_mutation = true;
      detail.merge_request.MergeableState = "blocked";
      detail.merge_request.merge_rules = "blocked";
      return detail;
    }

    function inProgressCheck(): string {
      return JSON.stringify([
        {
          name: "lint",
          status: "completed",
          conclusion: "success",
          url: "https://example.com/lint",
          app: "GitHub Actions",
        },
        {
          name: "build",
          status: "in_progress",
          conclusion: "",
          url: "https://example.com/build",
          app: "GitHub Actions",
        },
      ]);
    }

    it("disables the merge button and names the reason when every reported check passed", async () => {
      // Without readable rules, a required check that has not reported yet has
      // no row; only the provider's blocked state reveals it.
      const detail = blockedDetail();
      detail.merge_request.CIStatus = "success";
      detail.merge_request.CIChecksJSON = JSON.stringify([
        {
          name: "lint",
          status: "completed",
          conclusion: "success",
          url: "https://example.com/lint",
          app: "GitHub Actions",
        },
      ]);

      renderPullDetail(detail, squashOnly);

      const merge = await screen.findByRole<HTMLButtonElement>("button", { name: "Squash and merge" });
      expect(merge.disabled).toBe(true);
      expect(merge.title).toBe("Blocked by branch protection or repository rules");
      await fireEvent.click(merge);
      expect(screen.queryByRole("dialog", { name: "Merge Pull Request" })).toBeNull();
    });

    it("says why the merge is unavailable where the user can see it", async () => {
      // A disabled button's tooltip often never appears, so the reason is also
      // shown as text, with a link to GitHub, which names the blocking rule.
      const detail = blockedDetail();
      detail.merge_request.CIStatus = "success";
      detail.merge_request.CIChecksJSON = "[]";
      detail.merge_request.URL = "https://github.com/acme/widgets/pull/1";

      renderPullDetail(detail, squashOnly);

      await screen.findByRole<HTMLButtonElement>("button", { name: "Squash and merge" });
      const notice = await screen.findByText(/Merge unavailable: Blocked by branch protection or repository rules/);
      const link = within(notice).getByRole<HTMLAnchorElement>("link", { name: "GitHub's merge box names the rule" });
      expect(link.href).toBe("https://github.com/acme/widgets/pull/1");
    });

    it("shows no merge notice when the merge is available", async () => {
      const detail = blockedDetail();
      detail.merge_request.merge_rules = "clear";
      detail.merge_request.CIStatus = "success";
      detail.merge_request.CIChecksJSON = "[]";

      renderPullDetail(detail, squashOnly);

      const merge = await screen.findByRole<HTMLButtonElement>("button", { name: "Squash and merge" });
      await waitFor(() => expect(merge.disabled).toBe(false));
      expect(screen.queryByText(/Merge unavailable/)).toBeNull();
    });

    it("offers only a merge after CI while checks are pending", async () => {
      const detail = blockedDetail();
      detail.merge_request.CIStatus = "pending";
      detail.merge_request.CIChecksJSON = inProgressCheck();

      renderPullDetail(detail, squashOnly);

      expect(screen.queryByRole("button", { name: "Squash and merge" })).toBeNull();
      const mergeAfterCI = await screen.findByRole<HTMLButtonElement>("button", { name: "Merge after CI" });
      expect(mergeAfterCI.disabled).toBe(false);
      await fireEvent.click(mergeAfterCI);

      const dialog = within(screen.getByRole("dialog", { name: "Merge Pull Request" }));
      expect(dialog.getByRole("button", { name: "Merge after CI" })).toBeTruthy();
      expect(dialog.queryByRole("button", { name: "Merge now" })).toBeNull();
    });

    it("still lets the user cancel a queued merge the rules block from merging now", async () => {
      const detail = blockedDetail();
      detail.deferred_merge_pending = true;
      detail.merge_request.CIStatus = "pending";
      detail.merge_request.CIChecksJSON = inProgressCheck();

      const { detailStore } = renderPullDetail(detail, squashOnly);

      const queued = await screen.findByRole<HTMLButtonElement>("button", { name: "Merging after CI" });
      expect(queued.disabled).toBe(false);
      await fireEvent.click(queued);
      expect(detailStore.cancelDeferredMerge).toHaveBeenCalledTimes(1);
    });

    it("labels provider auto-merge as Auto-merge enabled with a status notice once CI has passed", async () => {
      const detail = pullDetail();
      detail.repo.capabilities.merge_mutation = true;
      detail.deferred_merge_pending = true;
      detail.auto_merge_enabled = true;
      detail.merge_request.CIStatus = "success";
      detail.merge_request.CIChecksJSON = JSON.stringify([
        {
          name: "build",
          status: "completed",
          conclusion: "success",
          url: "https://example.com/build",
          app: "GitHub Actions",
        },
      ]);
      detail.merge_request.URL = "https://github.com/acme/widgets/pull/1";

      const { detailStore } = renderPullDetail(detail, squashOnly);

      const button = await screen.findByRole<HTMLButtonElement>("button", { name: "Auto-merge enabled" });
      expect(button.disabled).toBe(false);
      expect(button.title).toBe("Cancel auto-merge");
      expect(screen.queryByRole("button", { name: "Merging after CI" })).toBeNull();
      const notice = await screen.findByText(/Auto-merge is enabled on GitHub; CI has passed/);
      const link = within(notice).getByRole<HTMLAnchorElement>("link", { name: "View on GitHub" });
      expect(link.href).toBe("https://github.com/acme/widgets/pull/1");

      await fireEvent.click(button);
      expect(detailStore.cancelDeferredMerge).toHaveBeenCalledTimes(1);
    });

    it("uses neutral auto-merge wording when no CI status or checks are reported", async () => {
      const detail = pullDetail();
      detail.repo.capabilities.merge_mutation = true;
      detail.deferred_merge_pending = true;
      detail.auto_merge_enabled = true;
      detail.merge_request.CIStatus = "";
      detail.merge_request.CIChecksJSON = "";
      detail.merge_request.URL = "https://github.com/acme/widgets/pull/1";

      const { detailStore } = renderPullDetail(detail, squashOnly);

      const button = await screen.findByRole<HTMLButtonElement>("button", { name: "Auto-merge enabled" });
      expect(button.disabled).toBe(false);
      const notice = await screen.findByText(/Auto-merge is enabled on GitHub and waiting on its merge requirements/);
      expect(notice.textContent).not.toContain("CI has passed");
      const link = within(notice).getByRole<HTMLAnchorElement>("link", { name: "View on GitHub" });
      expect(link.href).toBe("https://github.com/acme/widgets/pull/1");

      await fireEvent.click(button);
      expect(detailStore.cancelDeferredMerge).toHaveBeenCalledTimes(1);
    });

    it("names blocking rules when provider auto-merge waits after CI passed and rules block the merge", async () => {
      const detail = blockedDetail();
      detail.deferred_merge_pending = true;
      detail.auto_merge_enabled = true;
      detail.merge_request.CIStatus = "success";
      detail.merge_request.CIChecksJSON = JSON.stringify([
        {
          name: "build",
          status: "completed",
          conclusion: "success",
          url: "https://example.com/build",
          app: "GitHub Actions",
        },
      ]);
      detail.merge_request.URL = "https://github.com/acme/widgets/pull/1";

      renderPullDetail(detail, squashOnly);

      const button = await screen.findByRole<HTMLButtonElement>("button", { name: "Auto-merge enabled" });
      expect(button.disabled).toBe(false);
      const notice = await screen.findByText(
        /Auto-merge is enabled, but branch protection or repository rules block merging/,
      );
      const link = within(notice).getByRole<HTMLAnchorElement>("link", { name: "GitHub's merge box names the rule" });
      expect(link.href).toBe("https://github.com/acme/widgets/pull/1");
    });

    it("names who enabled auto-merge and explains merge conflicts or failed CI holding it", async () => {
      const detail = pullDetail();
      detail.repo.capabilities.merge_mutation = true;
      detail.deferred_merge_pending = true;
      detail.auto_merge_enabled = true;
      detail.auto_merge_enabled_by = "alice";
      detail.merge_request.MergeableState = "dirty";
      detail.merge_request.CIStatus = "failure";
      detail.merge_request.CIChecksJSON = JSON.stringify([
        {
          name: "build",
          status: "completed",
          conclusion: "failure",
          url: "https://example.com/build",
          app: "GitHub Actions",
        },
      ]);
      detail.merge_request.URL = "https://github.com/acme/widgets/pull/1";

      renderPullDetail(detail, squashOnly);

      const button = await screen.findByRole<HTMLButtonElement>("button", { name: "Auto-merge enabled" });
      expect(button.disabled).toBe(false);
      expect(button.title).toBe("Cancel auto-merge (enabled by @alice)");
      const notice = await screen.findByText(
        /Auto-merge is enabled by @alice, but merge conflicts block merging; CI checks are also failing/,
      );
      const link = within(notice).getByRole<HTMLAnchorElement>("link", { name: "View on GitHub" });
      expect(link.href).toBe("https://github.com/acme/widgets/pull/1");
    });

    it("shows who enabled auto-merge while CI is still pending", async () => {
      const detail = pullDetail();
      detail.repo.capabilities.merge_mutation = true;
      detail.deferred_merge_pending = true;
      detail.auto_merge_enabled = true;
      detail.auto_merge_enabled_by = "bob";
      detail.merge_request.CIStatus = "pending";
      detail.merge_request.CIChecksJSON = JSON.stringify([
        { name: "build", status: "in_progress", conclusion: "", url: "", app: "GitHub Actions" },
      ]);
      detail.merge_request.URL = "https://github.com/acme/widgets/pull/1";

      renderPullDetail(detail, squashOnly);

      const button = await screen.findByRole<HTMLButtonElement>("button", { name: "Merging after CI" });
      expect(button.title).toBe("Cancel auto-merge (enabled by @bob)");
      await screen.findByText(/Auto-merge is enabled by @bob on GitHub; waiting for CI checks/);
    });

    it("merges without a bypass when the merge credential sees the rules clear", async () => {
      // Split auth: the sync App sees the pull request blocked, the user who
      // merges does not.
      const detail = blockedDetail();
      detail.merge_request.merge_rules = "clear";
      detail.merge_request.CIStatus = "success";

      renderPullDetail(detail, squashOnly);

      const merge = await screen.findByRole<HTMLButtonElement>("button", { name: "Squash and merge" });
      expect(merge.disabled).toBe(false);
      await fireEvent.click(merge);

      const dialog = within(screen.getByRole("dialog", { name: "Merge Pull Request" }));
      expect(dialog.queryByRole("checkbox", { name: "Bypass branch protection and repository rules" })).toBeNull();
      expect(dialog.getByRole<HTMLButtonElement>("button", { name: "Squash and merge" }).disabled).toBe(false);
    });

    it("offers a merge after CI without a bypass tick while checks are pending", async () => {
      const detail = blockedDetail();
      detail.merge_request.merge_rules = "blocked_bypassable";
      detail.merge_request.CIStatus = "pending";
      detail.merge_request.CIChecksJSON = inProgressCheck();

      renderPullDetail(detail, squashOnly);

      await fireEvent.click(await screen.findByRole<HTMLButtonElement>("button", { name: "Merge after CI" }));

      const dialog = within(screen.getByRole("dialog", { name: "Merge Pull Request" }));
      expect(dialog.getByRole<HTMLButtonElement>("button", { name: "Merge after CI" }).disabled).toBe(false);
      expect(dialog.getByRole<HTMLButtonElement>("button", { name: "Merge now" }).disabled).toBe(true);
    });

    it("lets a merge credential that may bypass the rules merge after choosing to bypass", async () => {
      const detail = blockedDetail();
      detail.merge_request.merge_rules = "blocked_bypassable";
      detail.merge_request.CIStatus = "success";

      renderPullDetail(detail, squashOnly);

      const merge = await screen.findByRole<HTMLButtonElement>("button", { name: "Squash and merge" });
      expect(merge.disabled).toBe(false);
      await fireEvent.click(merge);

      const dialog = within(screen.getByRole("dialog", { name: "Merge Pull Request" }));
      expect(dialog.getByRole("checkbox", { name: "Bypass branch protection and repository rules" })).toBeTruthy();
      expect(dialog.getByRole<HTMLButtonElement>("button", { name: "Squash and merge" }).disabled).toBe(true);
    });

    it("still adds the pull request to the base branch's merge queue", async () => {
      const detail = blockedDetail();
      detail.merge_queue_target = { branch: "main", merge_method: "squash" };

      renderPullDetail(detail, squashOnly);

      expect((await screen.findByRole<HTMLButtonElement>("button", { name: "Add to merge queue" })).disabled).toBe(
        false,
      );
    });
  });

  it("adds the pull request to the merge queue without a dialog when there is nothing to decide", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    // The server merges directly with the request's method if the queue was
    // turned off since sync, so the method must be one the repository allows.
    detail.merge_queue_target = { branch: "main", merge_method: "merge" };

    const settings = { AllowSquashMerge: true, AllowMergeCommit: false, AllowRebaseMerge: false, ViewerCanMerge: true };
    const apiClient = {
      GET: vi.fn(async () => ({ data: settings })),
      POST: vi.fn(async () => ({ data: {} })),
    };
    renderPullDetail(detail, settings, apiClient);

    const enqueue = await screen.findByRole("button", { name: "Add to merge queue" });
    expect(screen.queryByRole("button", { name: "Merge" })).toBeNull();
    await fireEvent.click(enqueue);

    expect(screen.queryByRole("dialog")).toBeNull();
    await waitFor(() => expect(apiClient.POST).toHaveBeenCalledOnce());
    expect(apiClient.POST).toHaveBeenCalledWith("/merge", {
      body: expect.objectContaining({ method: "squash", expected_head_sha: "head" }),
    });
  });

  it("opens the merge queue dialog when the workspace could be deleted after the merge", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.merge_queue_target = { branch: "main", merge_method: "squash" };
    detail.workspace = { id: "ws-1", status: "ready" };

    const settings = { AllowSquashMerge: true, AllowMergeCommit: true, AllowRebaseMerge: false, ViewerCanMerge: true };
    const apiClient = {
      GET: vi.fn(async () => ({ data: settings })),
      POST: vi.fn(async () => ({ data: {} })),
    };
    renderPullDetail(detail, settings, apiClient);

    await fireEvent.click(await screen.findByRole("button", { name: "Add to merge queue" }));

    const dialog = within(screen.getByRole("dialog", { name: "Add to merge queue" }));
    expect(dialog.getByRole("checkbox", { name: "Delete workspace after merge" })).toBeTruthy();
    expect(apiClient.POST).not.toHaveBeenCalled();
  });

  it.each([
    {
      condition: "CI is still running",
      button: "Add to merge queue",
      primary: "Add to queue after CI",
      setup: (detail: PullDetail) => {
        detail.merge_request.CIStatus = "pending";
        detail.merge_request.CIChecksJSON = JSON.stringify([
          {
            name: "build",
            status: "in_progress",
            conclusion: "",
            url: "https://example.com/build",
            app: "GitHub Actions",
          },
        ]);
      },
    },
    {
      condition: "CI has failed",
      button: "Add to merge queue",
      primary: "Add to merge queue",
      setup: (detail: PullDetail) => {
        detail.merge_request.CIStatus = "failure";
      },
    },
    {
      condition: "the pull request is a draft",
      button: "Add to merge queue",
      primary: "Add to merge queue",
      setup: (detail: PullDetail) => {
        detail.merge_request.IsDraft = true;
      },
    },
  ])("opens the merge queue dialog without submitting when $condition", async ({ button, primary, setup }) => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.merge_queue_target = { branch: "main", merge_method: "squash" };
    setup(detail);

    const settings = { AllowSquashMerge: true, AllowMergeCommit: false, AllowRebaseMerge: false, ViewerCanMerge: true };
    const apiClient = {
      GET: vi.fn(async () => ({ data: settings })),
      POST: vi.fn(async () => ({ data: {} })),
    };
    renderPullDetail(detail, settings, apiClient);

    await fireEvent.click(await screen.findByRole("button", { name: button }));

    const dialog = within(screen.getByRole("dialog", { name: "Add to merge queue" }));
    expect(dialog.getByRole("button", { name: primary })).toBeTruthy();
    expect(apiClient.POST).not.toHaveBeenCalled();
  });

  function bottomOfStackDetail(native: boolean): PullDetail {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.merge_queue_target = { branch: "main", merge_method: "squash" };
    detail.merge_request.Number = 1;
    detail.stack = {
      stack_id: 1,
      stack_name: "feature",
      position: 1,
      size: 2,
      health: "ready",
      native,
      members: [
        {
          number: 1,
          title: "base",
          state: "open",
          ci_status: "success",
          review_decision: "",
          mergeable_state: "clean",
          position: 1,
          is_draft: false,
          base_branch: "main",
          blocked_by: null,
          reviewed_head_sha: "head",
        },
        {
          number: 2,
          title: "follow-up",
          state: "open",
          ci_status: "success",
          review_decision: "",
          mergeable_state: "clean",
          position: 2,
          is_draft: false,
          base_branch: "feature/base",
          blocked_by: null,
          reviewed_head_sha: "follow-up-head",
        },
      ],
    };
    return detail;
  }

  it.each([
    { stack: "a stack the provider does not own", native: false },
    { stack: "a stack the provider owns", native: true },
  ])("adds the bottom of $stack to the merge queue without a dialog", async ({ native }) => {
    const settings = { AllowSquashMerge: true, AllowMergeCommit: false, AllowRebaseMerge: false, ViewerCanMerge: true };
    const apiClient = {
      GET: vi.fn(async () => ({ data: settings })),
      POST: vi.fn(async () => ({ data: {} })),
    };
    renderPullDetail(bottomOfStackDetail(native), settings, apiClient);

    await fireEvent.click(await screen.findByRole("button", { name: "Add to merge queue" }));

    expect(screen.queryByRole("dialog")).toBeNull();
    await waitFor(() => expect(apiClient.POST).toHaveBeenCalledOnce());
  });

  it("offers to wait instead of enqueueing a native stack when a member below still runs CI", async () => {
    const detail = bottomOfStackDetail(true);
    const stack = detail.stack!;
    // This pull request sits second, above #5, whose CI is still running.
    stack.position = 2;
    stack.members = [
      { ...stack.members[0]!, number: 5, ci_status: "pending" },
      { ...stack.members[1]!, number: 1 },
    ];
    const settings = { AllowSquashMerge: true, AllowMergeCommit: false, AllowRebaseMerge: false, ViewerCanMerge: true };
    const apiClient = {
      GET: vi.fn(async () => ({ data: settings })),
      POST: vi.fn(async () => ({ data: {} })),
    };
    renderPullDetail(detail, settings, apiClient);

    await fireEvent.click(await screen.findByRole("button", { name: /Enqueue stack/ }));

    const dialog = within(screen.getByRole("dialog", { name: "Add stack to merge queue" }));
    expect(dialog.getByRole("button", { name: "Add to queue after CI" })).toBeTruthy();
    expect(apiClient.POST).not.toHaveBeenCalled();
  });

  it("removes a queued pull request from the merge queue after the user confirms", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.repo.capabilities.merge_queue_mutation = true;
    detail.merge_queue_target = { branch: "main", merge_method: "squash" };
    detail.merge_queue = {
      branch: "main",
      position: 2,
      state: "awaiting_checks",
      enqueued_at: "2026-05-01T12:00:00Z",
      observed_at: "2026-05-01T12:04:00Z",
    };

    const { detailStore } = renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    });

    const inQueue = await screen.findByRole<HTMLButtonElement>("button", { name: "In merge queue" });
    expect(inQueue.disabled).toBe(false);
    expect(inQueue.title).toContain("Added ");
    expect(screen.queryByRole("button", { name: "Add to merge queue" })).toBeNull();
    expect(screen.getByText("#2 in queue")).toBeTruthy();

    await fireEvent.click(inQueue);
    const confirm = screen.getByRole("dialog", { name: "Remove from merge queue?" });
    await fireEvent.click(within(confirm).getByRole("button", { name: "Cancel" }));
    expect(detailStore.dequeuePull).not.toHaveBeenCalled();
    expect(screen.queryByRole("dialog", { name: "Remove from merge queue?" })).toBeNull();

    await fireEvent.click(inQueue);
    await fireEvent.click(
      within(screen.getByRole("dialog", { name: "Remove from merge queue?" })).getByRole("button", { name: "Remove" }),
    );
    expect(detailStore.dequeuePull).toHaveBeenCalledTimes(1);
    expect(detailStore.dequeuePull.mock.calls[0]?.[1]).toBe(detail.merge_request.Number);
  });

  it("keeps the in-queue merge action disabled where the provider cannot dequeue", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.repo.capabilities.merge_queue_mutation = false;
    detail.merge_queue_target = { branch: "main", merge_method: "squash" };
    detail.merge_queue = {
      branch: "main",
      position: 2,
      state: "awaiting_checks",
      enqueued_at: "2026-05-01T12:00:00Z",
      observed_at: "2026-05-01T12:04:00Z",
    };

    renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    });

    const inQueue = await screen.findByRole<HTMLButtonElement>("button", { name: "In merge queue" });
    expect(inQueue.disabled).toBe(true);
  });

  it.each([
    { queue: "a queued entry", state: "queued" },
    { queue: "a stacked entry the queue reports as unmergeable", state: "unmergeable" },
  ])("labels the pull request state Queued for $queue, as the provider's header does", async ({ state }) => {
    const detail = pullDetail();
    detail.merge_queue_target = { branch: "feature/base", merge_method: "squash" };
    detail.merge_queue = {
      branch: "main",
      position: 2,
      state,
      enqueued_at: "2026-05-01T12:00:00Z",
      observed_at: "2026-05-01T12:04:00Z",
    };

    const { container } = renderPullDetail(detail);

    await screen.findByText("#2 in queue");
    const chipTexts = [...container.querySelectorAll(".chips-row .kit-chip")].map((chip) => chip.textContent?.trim());
    expect(chipTexts).toContain("Queued");
    expect(chipTexts).not.toContain("Open");
    expect(container.querySelector(".chips-row .kit-chip--tone-danger")).toBeNull();
  });

  it("keeps the Open state for a pull request outside the merge queue", async () => {
    const { container } = renderPullDetail(pullDetail());

    await waitFor(() => {
      const chipTexts = [...container.querySelectorAll(".chips-row .kit-chip")].map((chip) => chip.textContent?.trim());
      expect(chipTexts).toContain("Open");
    });
  });

  it("keeps a persistent notice with the humanized reason after the merge queue removes the pull request", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.merge_queue_target = { branch: "main", merge_method: "squash" };
    detail.merge_queue_removal = {
      branch: "main",
      removed_at: "2026-05-01T12:00:00Z",
      reason: "branch_protection_failure",
    };

    renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    });

    const notice = await screen.findByText(/^Removed from the merge queue /);
    expect(notice.textContent?.replace(/\s+/g, " ")).toContain(": Branch protection failure.");
    expect(screen.getByText("Removed from queue")).toBeTruthy();
    expect((await screen.findByRole<HTMLButtonElement>("button", { name: "Add to merge queue" })).disabled).toBe(false);
  });

  it("names and links the merge group checks that failed when the queue removed the pull request", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.merge_queue_target = { branch: "main", merge_method: "squash" };
    detail.merge_queue_removal = {
      branch: "main",
      removed_at: "2026-05-01T12:00:00Z",
      reason: "failed_checks",
      failed_checks: [
        { name: "unit tests", url: "https://github.com/acme/widget/actions/runs/1/job/3" },
        { name: "ci/external" },
      ],
    };

    renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    });

    const notice = await screen.findByText(/^Removed from the merge queue /);
    expect(notice.textContent?.replace(/\s+/g, " ")).toContain(
      ": Failed checks. Failed in the merge group: unit tests, ci/external.",
    );
    const link = screen.getByRole<HTMLAnchorElement>("link", { name: "unit tests" });
    expect(link.href).toBe("https://github.com/acme/widget/actions/runs/1/job/3");
    expect(screen.queryByRole("link", { name: "ci/external" })).toBeNull();
  });

  it("says why the last merge after CI failed", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.deferred_merge_failure = {
      head_sha: "0123456789abcdef",
      message: "At least 1 approving review is required.",
    };

    renderPullDetail(detail);

    const notice = await screen.findByText(/^Merge after CI failed /);
    expect(notice.textContent?.replace(/\s+/g, " ").trim()).toBe(
      "Merge after CI failed for commit 0123456: At least 1 approving review is required.",
    );
  });

  it("expands the merge queue list when clicking the queue position chip and navigates to another queued PR", async () => {
    const detail = pullDetail();
    detail.merge_request.BaseBranch = "main";
    detail.merge_queue_target = { branch: "main", merge_method: "squash" };
    detail.merge_queue = {
      branch: "main",
      position: 2,
      state: "awaiting_checks",
      enqueued_at: "2026-05-01T12:00:00Z",
      observed_at: "2026-05-01T12:04:00Z",
    };

    const onStackMemberNavigate = vi.fn(() => true);
    const runtimeGet = vi.fn(async (path: string) => {
      if (path === "/pulls") {
        return {
          data: [
            {
              ...detail.merge_request,
              ID: 10,
              Number: 10,
              Title: "Ahead in queue",
              URL: "https://github.com/acme/widget/pull/10",
              repo: detail.repo,
              merge_queue: {
                branch: "main",
                position: 1,
                state: "mergeable",
                enqueued_at: "2026-05-01T11:55:00Z",
                observed_at: "2026-05-01T12:04:00Z",
              },
            },
            {
              ...detail.merge_request,
              repo: detail.repo,
              merge_queue: detail.merge_queue,
            },
          ],
        };
      }
      return { data: {} };
    });

    renderPullDetail(detail, undefined, undefined, {
      runtimeClient: { GET: runtimeGet } as unknown as GeneratedClient,
      detailProps: { onStackMemberNavigate },
    });

    const chip = await screen.findByTestId("merge-queue-chip");
    expect(chip.textContent?.trim()).toBe("#2 in queue");
    await fireEvent.click(chip);

    const panel = await screen.findByRole("region", { name: "main merge queue" });
    const list = await within(panel).findByRole("list", { name: "Queued pull requests" });
    const rows = within(list).getAllByRole("link");
    expect(rows.map((row) => row.textContent?.replace(/\s+/g, " ").trim())).toEqual([
      expect.stringContaining("#10 Ahead in queue"),
      expect.stringContaining(`#${detail.merge_request.Number} ${detail.merge_request.Title}`),
    ]);
    expect(rows[1]?.getAttribute("aria-current")).toBe("true");

    await fireEvent.click(rows[0]!);
    expect(onStackMemberNavigate).toHaveBeenCalledWith(
      expect.objectContaining({
        provider: "github",
        owner: "acme",
        name: "widget",
        number: 10,
      }),
    );
  });

  it.each(["failure", "failed", "error", "cancelled", "canceled", "timed_out"])(
    "warns before merging when aggregate CI is %s without check rows",
    async (status) => {
      const detail = pullDetail();
      detail.repo.capabilities.merge_mutation = true;
      detail.merge_request.CIStatus = status;
      detail.merge_request.CIChecksJSON = "";

      renderPullDetail(detail, {
        AllowSquashMerge: true,
        AllowMergeCommit: false,
        AllowRebaseMerge: false,
        ViewerCanMerge: true,
      });

      await fireEvent.click(await screen.findByRole("button", { name: "Squash and merge" }));

      const dialog = within(screen.getByRole("dialog", { name: "Merge Pull Request" }));
      expect(dialog.getByRole("alert").textContent).toContain(
        "CI has failed. Merging now will include changes with failing checks.",
      );
      expect(dialog.getByRole("button", { name: "Merge Anyway" })).toBeTruthy();
      expect(dialog.queryByRole("button", { name: "Merge after CI" })).toBeNull();
    },
  );

  it("warns before merging when aggregate CI has failed with a check still running", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.merge_request.CIStatus = "failure";
    detail.merge_request.CIChecksJSON = JSON.stringify([
      {
        name: "build",
        status: "completed",
        conclusion: "failure",
        url: "https://example.com/build",
        app: "GitHub Actions",
      },
      {
        name: "integration",
        status: "in_progress",
        conclusion: "",
        url: "https://example.com/integration",
        app: "GitHub Actions",
      },
    ]);

    renderPullDetail(detail, {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    });

    await fireEvent.click(await screen.findByRole("button", { name: "Squash and merge" }));

    expect(screen.getByRole("dialog", { name: "Merge Pull Request" })).toBeTruthy();
    // A failed aggregate with a still-running check must not route to deferred
    // merge, since the backend would reject that with a 409.
    expect(screen.queryByRole("button", { name: "Merge after CI" })).toBeNull();
    expect(screen.getByRole("alert").textContent).toContain("CI has failed.");
    expect(screen.getByRole("button", { name: "Merge Anyway" })).toBeTruthy();
  });

  it("keeps a newer head conflict after an overlapping approval succeeds", async () => {
    const detail = pullDetail();
    detail.repo.capabilities.merge_mutation = true;
    detail.repo.capabilities.review_mutation = true;
    let resolveApprove!: (value: unknown) => void;
    const approveRequest = new Promise((resolve) => {
      resolveApprove = resolve;
    });
    let resolveMerge!: (value: unknown) => void;
    const mergeRequest = new Promise((resolve) => {
      resolveMerge = resolve;
    });
    const apiClient = {
      GET: vi.fn(async () => ({
        data: {
          AllowSquashMerge: true,
          AllowMergeCommit: false,
          AllowRebaseMerge: false,
          ViewerCanMerge: true,
        },
      })),
      POST: vi.fn((path: string) => {
        if (path.endsWith("/approve")) return approveRequest;
        if (path.endsWith("/merge")) return mergeRequest;
        return Promise.resolve({ data: {} });
      }),
    };
    const { detailStore } = renderPullDetail(
      detail,
      {
        AllowSquashMerge: true,
        AllowMergeCommit: false,
        AllowRebaseMerge: false,
        ViewerCanMerge: true,
      },
      apiClient,
    );

    await fireEvent.click(await screen.findByRole("button", { name: "Approve" }));
    await fireEvent.click(
      within(screen.getByRole("dialog", { name: "Submit pull request review" })).getByRole("button", {
        name: "Approve",
      }),
    );
    await vi.waitFor(() => {
      expect(apiClient.POST.mock.calls.some(([path]) => String(path).endsWith("/approve"))).toBe(true);
    });
    await fireEvent.click(await screen.findByRole("button", { name: "Squash and merge" }));
    await fireEvent.click(
      within(screen.getByRole("dialog", { name: "Merge Pull Request" })).getByRole("button", {
        name: "Squash and merge",
      }),
    );

    resolveMerge({
      error: {
        code: "conflict",
        type: "about:blank",
        status: 409,
        detail: "head changed",
        details: { reason: "stale_state" },
      },
    });
    await vi.waitFor(() => {
      expect(screen.getByText(/head commit changed since this pull request was reviewed/i)).toBeTruthy();
    });

    resolveApprove({
      data: { status: "approved" },
      error: undefined,
      response: new Response("{}"),
    });
    await vi.waitFor(() => {
      expect(screen.queryByRole("dialog", { name: "Submit pull request review" })).toBeNull();
    });

    expect(screen.getByText(/head commit changed since this pull request was reviewed/i)).toBeTruthy();
    expect((screen.getByRole("button", { name: "Approve" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it.each(["route cycle", "unmount", "repository replacement", "repository replacement cycle"])(
    "reports a delayed merge conflict without refreshing an old view after %s",
    async (navigation) => {
      const detail = pullDetail();
      detail.repo.capabilities.merge_mutation = true;
      detail.repo.capabilities.review_mutation = true;
      let resolveMerge: ((value: unknown) => void) | undefined;
      const apiClient = {
        GET: vi.fn(async () => ({
          data: {
            AllowSquashMerge: true,
            AllowMergeCommit: false,
            AllowRebaseMerge: false,
            ViewerCanMerge: true,
          },
        })),
        POST: vi.fn(
          () =>
            new Promise((resolve) => {
              resolveMerge = resolve;
            }),
        ),
      };
      const { rerender, detailStore, unmount } = renderPullDetail(
        detail,
        {
          AllowSquashMerge: true,
          AllowMergeCommit: false,
          AllowRebaseMerge: false,
          ViewerCanMerge: true,
        },
        apiClient,
      );

      await fireEvent.click(await screen.findByRole("button", { name: "Squash and merge" }));
      await fireEvent.click(
        within(screen.getByRole("dialog", { name: "Merge Pull Request" })).getByRole("button", {
          name: "Squash and merge",
        }),
      );
      expect((screen.getByRole("button", { name: "Approve" }) as HTMLButtonElement).disabled).toBe(false);
      if (navigation === "unmount") {
        unmount();
      } else if (navigation.startsWith("repository replacement")) {
        detail.repo.platform_repo_id = 7999;
        await rerender({ repositoryKey: { kind: "id", id: 7999 } });
        if (navigation === "repository replacement cycle") {
          detail.repo.platform_repo_id = 7101;
          await rerender({ repositoryKey: { kind: "id", id: 7101 } });
        }
      } else {
        await rerender({
          owner: "acme",
          name: "other-widget",
          number: 2,
          provider: "gitlab",
          platformHost: "gitlab.example.com",
          repoPath: "acme/other-widget",
          hideWorkspaceAction: true,
        });
        await rerender({
          owner: "acme",
          name: "widget",
          number: 1,
          provider: "github",
          platformHost: "github.com",
          repoPath: "acme/widget",
          hideWorkspaceAction: true,
        });
      }
      resolveMerge?.({
        error: {
          code: "conflict",
          type: "about:blank",
          status: 409,
          detail: "head changed",
          details: { reason: "stale_state" },
        },
      });

      await vi.waitFor(() =>
        expect(getFlashes()).toContainEqual(
          expect.objectContaining({
            message: "acme/widget #1: head changed",
            tone: "danger",
          }),
        ),
      );
      expect(detailStore.syncDetailNow).not.toHaveBeenCalled();
      expect(screen.queryByText(/head commit changed since/i)).toBeNull();
    },
  );

  it("keeps a delayed merge conflict when a list refresh drops the route repository ID", async () => {
    const current = pullDetail();
    current.repo.capabilities.merge_mutation = true;
    const merge = Promise.withResolvers<unknown>();
    const refreshedDetail = Promise.withResolvers<{ data: PullDetail }>();
    let reloading = false;
    const repoSettings = {
      AllowSquashMerge: true,
      AllowMergeCommit: false,
      AllowRebaseMerge: false,
      ViewerCanMerge: true,
    };
    detailRuntime = makeTestAppRuntime({
      GET: vi.fn(async (path: string) =>
        path.startsWith("/pulls/") ? (reloading ? refreshedDetail.promise : { data: current }) : { data: repoSettings },
      ),
      POST: vi.fn(() => merge.promise),
    });
    const store = createDetailStore({ runtime: detailRuntime });
    const { rerender } = renderPullDetail(current, repoSettings, undefined, {
      store,
      detailProps: { autoSync: false, repositoryKey: repositoryKeyFromWire(current.repo) },
    });
    await fireEvent.click(await screen.findByRole("button", { name: "Squash and merge" }));
    await fireEvent.click(
      within(await screen.findByRole("dialog", { name: "Merge Pull Request" })).getByRole("button", {
        name: "Squash and merge",
      }),
    );
    await screen.findByText("Merging");

    reloading = true;
    await rerender({ repositoryKey: undefined });
    await waitFor(() => expect(store.getDetail()).toBeNull());
    refreshedDetail.resolve({ data: current });
    await waitFor(() => expect(store.getDetail()?.repo.platform_repo_id).toBe(current.repo.platform_repo_id));
    merge.resolve({
      error: {
        code: "conflict",
        type: "about:blank",
        status: 409,
        detail: "pull request closed",
        details: { reason: "not_open" },
      },
    });
    expect(await screen.findByText(/this pull request is no longer open/i)).toBeTruthy();
  });

  it.each(["open", "submitted"])(
    "clears %s merge state when refreshed detail identifies a replacement repository",
    async (phase) => {
      let current = pullDetail();
      current.repo.capabilities.merge_mutation = true;
      const merge = Promise.withResolvers<unknown>();
      const repoSettings = {
        AllowSquashMerge: true,
        AllowMergeCommit: false,
        AllowRebaseMerge: false,
        ViewerCanMerge: true,
      };
      detailRuntime = makeTestAppRuntime({
        GET: vi.fn(async (path: string) => ({ data: path.startsWith("/pulls/") ? current : repoSettings })),
        POST: vi.fn(() => merge.promise),
      });
      const store = createDetailStore({ runtime: detailRuntime });
      const sync = vi.spyOn(store, "syncDetailNow");
      renderPullDetail(current, repoSettings, undefined, {
        store,
        detailProps: { autoSync: false },
      });
      await fireEvent.click(await screen.findByRole("button", { name: "Squash and merge" }));
      const modal = await screen.findByRole("dialog", { name: "Merge Pull Request" });
      if (phase === "submitted") {
        await fireEvent.click(within(modal).getByRole("button", { name: "Squash and merge" }));
        await screen.findByText("Merging");
      }

      current = { ...current, repo: { ...current.repo, platform_repo_id: 7999 } };
      store.loadDetail("acme", "widget", 1, {
        provider: "github",
        platformHost: "github.com",
        repoPath: "acme/widget",
        sync: false,
      });
      await waitFor(() => expect(store.getDetail()?.repo.platform_repo_id).toBe(7999));
      await waitFor(() => expect(screen.queryByRole("dialog", { name: "Merge Pull Request" })).toBeNull());
      if (phase === "submitted") {
        merge.resolve({
          error: {
            code: "conflict",
            type: "about:blank",
            status: 409,
            detail: "head changed",
            details: { reason: "stale_state" },
          },
        });
        await waitFor(() => expect(getFlashes()).toContainEqual(expect.objectContaining({ tone: "danger" })));
        expect(sync).not.toHaveBeenCalled();
        expect(screen.queryByText(/head commit changed since/i)).toBeNull();
      }
    },
  );
});

describe("PullDetail inline workspace handoff", () => {
  beforeEach(() => {
    localStorage.clear();
  });

  afterEach(() => {
    cleanup();
    for (const item of getFlashes()) dismissFlash(item.id);
  });

  const identity: WorkspaceItemIdentity = {
    provider: "github",
    platformHost: "github.com",
    owner: "acme",
    name: "widget",
    repoPath: "acme/widget",
    number: 1,
    itemType: "pull",
  };

  it.each([
    ["github.com", true, ""],
    ["github.com", false, "Devbox is in maintenance"],
    ["github.example.com", true, "Devboxes currently support only github.com"],
  ])("checks the saved devbox before creating from %s (workspaceWrite=%s)", async (platformHost, available, reason) => {
    const detail = pullDetail();
    detail.platform_host = platformHost;
    Object.assign(detail.repo, { Host: platformHost, PlatformHost: platformHost, platform_host: platformHost });
    const snapshot = Promise.withResolvers<unknown>();
    const apiClient = {
      GET: vi.fn().mockImplementation(() =>
        reason
          ? Promise.resolve({
              data: {
                hosts: [
                  {
                    configKey: "devbox:compute-a",
                    kind: "devbox",
                    operationAvailability: { workspaceWrite: { available, unavailableReason: reason } },
                  },
                ],
              },
            })
          : snapshot.promise,
      ),
      POST: vi.fn().mockResolvedValue({ data: { id: "ws-devbox", status: "provisioning" } }),
    };
    renderPullDetail(detail, undefined, apiClient, {
      hideWorkspaceAction: false,
      defaultExecutionTarget: "devbox:compute-a",
      detailProps: { platformHost },
    });
    const create = screen.getAllByRole("button", { name: "Create Workspace" })[0]!;
    if (reason) {
      await waitFor(() => expect(create.getAttribute("title")).toContain(reason));
      expect((create as HTMLButtonElement).disabled).toBe(true);
      await fireEvent.click(create);
      expect(apiClient.POST).not.toHaveBeenCalled();
    } else {
      // A devbox create also waits until the page has looked for a workspace
      // on other machines.
      expect((create as HTMLButtonElement).disabled).toBe(true);
      snapshot.resolve({
        data: {
          hosts: [
            {
              configKey: "devbox:compute-a",
              kind: "devbox",
              operationAvailability: { workspaceWrite: { available: true } },
            },
          ],
          workspaces: [],
        },
      });
      await waitFor(() => expect((create as HTMLButtonElement).disabled).toBe(false));
      await fireEvent.click(create);
      await waitFor(() =>
        expect(apiClient.POST).toHaveBeenCalledWith(
          "/devboxes/{connection_id}/workspaces",
          expect.objectContaining({ params: { path: { connection_id: "compute-a" } } }),
        ),
      );
    }
    snapshot.resolve({ data: { hosts: [] } });
  });

  it("shows a quiet status hint after directory failure and still creates on the saved devbox", async () => {
    const snapshot = Promise.withResolvers<unknown>();
    const apiClient = {
      GET: vi
        .fn()
        .mockImplementation((path: string) =>
          path === "/snapshot" ? snapshot.promise : Promise.resolve({ data: {} }),
        ),
      POST: vi.fn().mockResolvedValue({ data: { id: "ws-devbox", status: "provisioning" } }),
    };
    renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      defaultExecutionTarget: "devbox:compute-a",
    });
    const create = screen.getAllByRole("button", { name: "Create Workspace" })[0] as HTMLButtonElement;
    await waitFor(() => expect(apiClient.GET).toHaveBeenCalledWith("/snapshot", expect.anything()));
    snapshot.reject(new Error("directory unavailable"));
    await waitFor(() => expect(create.title).toContain("Preferred devbox status unavailable."));
    expect(document.getElementById(create.getAttribute("aria-describedby")!)?.textContent).toContain(
      "Preferred devbox status unavailable.",
    );
    expect(create.disabled).toBe(false);
    await fireEvent.click(create);
    await waitFor(() =>
      expect(apiClient.POST).toHaveBeenCalledWith(
        "/devboxes/{connection_id}/workspaces",
        expect.objectContaining({ params: { path: { connection_id: "compute-a" } } }),
      ),
    );
  });

  it("creates on the saved devbox when cached availability is unavailable and directory refresh fails", async () => {
    const snapshot = Promise.withResolvers<unknown>();
    const apiClient = {
      GET: vi
        .fn()
        .mockResolvedValueOnce({
          data: {
            hosts: [
              {
                configKey: "devbox:compute-a",
                kind: "devbox",
                operationAvailability: {
                  workspaceWrite: { available: false, unavailableReason: "Devbox is in maintenance" },
                },
              },
            ],
          },
        })
        .mockImplementation((path: string) =>
          path === "/snapshot" ? snapshot.promise : Promise.resolve({ data: {} }),
        ),
      POST: vi.fn().mockResolvedValue({ data: { id: "ws-devbox", status: "provisioning" } }),
    };
    detailRuntime = makeTestAppRuntime(apiClient);
    const warm = detailRuntime.runCommand(loadFleetSnapshot(), {
      operation: "warm workspace directory",
      safeContext: {},
      onFailure: () => {},
    });
    expect((await warm.exit)._tag).toBe("Success");

    renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      defaultExecutionTarget: "devbox:compute-a",
    });
    const create = screen.getAllByRole("button", { name: "Create Workspace" })[0] as HTMLButtonElement;
    await waitFor(() => expect(apiClient.GET.mock.calls.filter(([path]) => path === "/snapshot")).toHaveLength(2));
    snapshot.reject(new Error("directory unavailable"));
    await waitFor(() => expect(create.title).toContain("Preferred devbox status unavailable."));
    expect(create.disabled).toBe(false);
    await fireEvent.click(create);
    await waitFor(() =>
      expect(apiClient.POST).toHaveBeenCalledWith(
        "/devboxes/{connection_id}/workspaces",
        expect.objectContaining({
          params: { path: { connection_id: "compute-a" } },
          body: {
            provider: "github",
            platform_host: "github.com",
            platform_repo_id: 1001,
            owner: "acme",
            name: "widget",
            mr_number: 1,
          },
        }),
      ),
    );
    expect(apiClient.POST).toHaveBeenCalledTimes(1);
  });

  const hubNode = "a".repeat(32);
  const buildBNode = "b".repeat(32);
  function fleetHosts(buildBWrite: { available: boolean; unavailableReason?: string }) {
    return [
      {
        configKey: "c".repeat(32),
        kind: "self",
        name: "build-a",
        baseURL: "https://build-a.example.test",
        operationAvailability: { workspaceWrite: { available: true } },
      },
      {
        configKey: hubNode,
        kind: "remote",
        federationRole: "hub",
        name: "forge-hub",
        baseURL: "https://forge-hub.example.test",
        operationAvailability: { workspaceWrite: { available: true } },
      },
      {
        configKey: buildBNode,
        kind: "remote",
        federationRole: "spoke",
        name: "build-b",
        baseURL: "https://build-b.example.test",
        operationAvailability: { workspaceWrite: buildBWrite },
      },
    ];
  }

  it("creates on the fleet member the saved default names by origin", async () => {
    const apiClient = {
      GET: vi.fn().mockResolvedValue({ data: { hosts: fleetHosts({ available: true }) } }),
      POST: vi.fn().mockResolvedValue({ data: { id: "ws-remote", status: "provisioning" } }),
    };
    const { navigate } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      defaultExecutionTarget: "https://build-b.example.test",
    });
    const create = screen.getAllByRole("button", { name: "Create Workspace" })[0] as HTMLButtonElement;
    await waitFor(() => expect(create.disabled).toBe(false));
    await fireEvent.click(create);
    await waitFor(() =>
      expect(apiClient.POST).toHaveBeenCalledWith(
        "/fleet/hosts/{host_key}/workspaces",
        expect.objectContaining({
          params: { path: { host_key: buildBNode } },
          body: expect.objectContaining({ owner: "acme", name: "widget", mr_number: 1 }),
        }),
      ),
    );
    await waitFor(() => expect(navigate).toHaveBeenCalledWith(`/terminal/fleet/${buildBNode}/ws-remote`));
  });

  it("opens a quick action's workspace on the default fleet member beside the pull request", async () => {
    const controller = createTestController("split");
    const apiClient = {
      GET: vi.fn().mockResolvedValue({ data: { hosts: fleetHosts({ available: true }) } }),
      POST: vi.fn(async (path: string) =>
        path === "/fleet/hosts/{host_key}/workspaces"
          ? { data: { id: "ws-remote", status: "provisioning" } }
          : { data: { session: { key: "runtime-1" }, initial_message: { state: "delivered" } } },
      ),
    };
    const { navigate, settings } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
      defaultExecutionTarget: "https://build-b.example.test",
    });
    settings.setQuickActions([{ label: "Review", agent: "claude", prompt: "Review this change" }]);
    const create = screen.getAllByRole("button", { name: "Create Workspace" })[0] as HTMLButtonElement;
    await waitFor(() => expect(create.disabled).toBe(false));

    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    await fireEvent.click(screen.getByRole("menuitem", { name: /Review/ }));

    await waitFor(() =>
      expect(apiClient.POST).toHaveBeenCalledWith(
        "/fleet/hosts/{host_key}/workspaces/{id}/runtime/agent-handoffs",
        expect.objectContaining({
          params: { path: { host_key: buildBNode, id: "ws-remote" } },
          body: expect.objectContaining({ target_key: "claude", message: "Review this change" }),
        }),
      ),
    );
    expect(controller.recordCreated).toHaveBeenCalledWith(identity, {
      id: "ws-remote",
      status: "provisioning",
      hostKey: buildBNode,
      hostLabel: "build-b",
    });
    expect(navigate).not.toHaveBeenCalled();
  });

  it("launches in a linked remote workspace, and asks its machine again when its setup failed since", async () => {
    // The link still says ready; only the devbox knows its setup failed since.
    const controller = {
      ...createTestController("split"),
      effectiveWorkspaceRef: () => ({ id: "ws-remote", status: "ready", hostKey: "devbox:compute-a" }),
    };
    const posts: string[] = [];
    const apiClient = {
      GET: vi.fn().mockResolvedValue({ data: { hosts: [] } }),
      POST: vi.fn(async (path: string) => {
        posts.push(path);
        if (path === "/devboxes/{connection_id}/workspaces") {
          return { data: { id: "ws-remote", status: "error", reused: true } };
        }
        if (path === "/devboxes/{connection_id}/workspaces/{id}/retry") return { data: { id: "ws-remote" } };
        // The first handoff finds the setup failure; the one after the retry runs.
        if (posts.filter((posted) => posted === path).length === 1) {
          return {
            error: { status: 409, code: "conflict", title: "Conflict", detail: "workspace setup failed: clone failed" },
            response: new Response(null, { status: 409 }),
          };
        }
        return { data: { session: { key: "runtime-1" }, initial_message: { state: "delivered" } } };
      }),
    };
    const { settings, navigate } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });
    // This machine lacks the agent; the devbox validates its own.
    settings.setLaunchTargets([]);
    settings.setQuickActions([{ label: "Review", agent: "claude", prompt: "Review this change" }]);

    await fireEvent.click(await screen.findByRole("button", { name: "Quick actions" }));
    const review = screen.getByRole("menuitem", { name: /Review/ });
    expect(review.hasAttribute("disabled")).toBe(false);
    await fireEvent.click(review);

    await waitFor(() =>
      expect(posts).toEqual([
        "/devboxes/{connection_id}/workspaces/{id}/runtime/agent-handoffs",
        "/devboxes/{connection_id}/workspaces",
        "/devboxes/{connection_id}/workspaces/{id}/retry",
        "/devboxes/{connection_id}/workspaces/{id}/runtime/agent-handoffs",
      ]),
    );
    // The recovered action reports no failure.
    expect(getFlashes()).toEqual([]);
    expect(controller.revealWorkspace).toHaveBeenCalled();
    expect(navigate).not.toHaveBeenCalled();
  });

  it("offers a linked remote workspace's own agents in the header launch menu", async () => {
    const controller = {
      ...createTestController("split"),
      effectiveWorkspaceRef: () => ({ id: "ws-remote", status: "ready", hostKey: "devbox:compute-a" }),
      launchTargets: () => [
        { key: "devbox-agent", label: "Devbox Agent", kind: "agent" as const, source: "builtin", available: true },
      ],
    };
    const { settings } = renderPullDetail(pullDetail(), undefined, undefined, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });
    settings.setLaunchTargets([{ source: "builtin", key: "codex", label: "Codex", kind: "agent", available: true }]);

    await fireEvent.click(await screen.findByRole("button", { name: "Launch an agent" }));
    expect(screen.queryByRole("menuitem", { name: "Codex" })).toBeNull();
    await fireEvent.click(screen.getByRole("menuitem", { name: "Devbox Agent" }));
    expect(controller.launchSession).toHaveBeenCalledWith("devbox-agent");
  });

  it("keeps T3 Code quick actions off a linked remote workspace whose own agents omit it", async () => {
    const controller = {
      ...createTestController("split"),
      effectiveWorkspaceRef: () => ({ id: "ws-remote", status: "ready", hostKey: "devbox:compute-a" }),
      // The remote runtime read has already dropped T3 Code.
      launchTargets: () => [
        { key: "devbox-agent", label: "Devbox Agent", kind: "agent" as const, source: "builtin", available: true },
      ],
    };
    const apiClient = { GET: vi.fn().mockResolvedValue({ data: { hosts: [] } }), POST: vi.fn() };
    const { settings } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });
    settings.setLaunchTargets([
      { source: "builtin", key: "t3code", label: "T3 Code", kind: "t3code", available: true },
    ]);
    settings.setQuickActions([
      { label: "Chat", agent: "t3code", prompt: "summarize this change" },
      { label: "Review", agent: "devbox-agent", prompt: "Review this change" },
    ]);

    await fireEvent.click(await screen.findByRole("button", { name: "Quick actions" }));
    // The other machine's own agents decide, and they have no T3 Code.
    const chat = screen.getByRole("menuitem", { name: /Chat/ }) as HTMLButtonElement;
    expect(chat.disabled).toBe(true);
    expect(chat.textContent).toContain('Agent "t3code" is not configured');
    // An agent only the other machine has stays offered there.
    expect((screen.getByRole("menuitem", { name: /Review/ }) as HTMLButtonElement).disabled).toBe(false);
    await fireEvent.click(chat);
    expect(apiClient.POST).not.toHaveBeenCalled();
  });

  it("names an unavailable default and creates on a machine the user picks instead", async () => {
    const apiClient = {
      GET: vi.fn().mockResolvedValue({
        data: { hosts: fleetHosts({ available: false, unavailableReason: "Host is offline." }) },
      }),
      POST: vi.fn().mockResolvedValue({ data: { id: "ws-hub", status: "provisioning" } }),
    };
    renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      defaultExecutionTarget: "https://build-b.example.test",
    });
    const notice = within(await screen.findByRole("group", { name: "Create on another machine" }));
    expect(notice.getByRole("status").textContent).toBe(
      "Your default machine, build-b, is unavailable: Host is offline.",
    );
    const create = screen.getAllByRole("button", { name: "Create Workspace" })[0] as HTMLButtonElement;
    expect(create.disabled).toBe(true);
    expect(notice.getAllByRole("button").map((button) => button.textContent?.trim())).toEqual([
      "Create on build-a (this machine)",
      "Create on forge-hub",
    ]);
    await fireEvent.click(notice.getByRole("button", { name: "Create on forge-hub" }));
    await waitFor(() =>
      expect(apiClient.POST).toHaveBeenCalledWith(
        "/fleet/hosts/{host_key}/workspaces",
        expect.objectContaining({ params: { path: { host_key: hubNode } } }),
      ),
    );
    expect(apiClient.POST).toHaveBeenCalledTimes(1);
  });

  it("opens a workspace created on another fleet member through the host callback", async () => {
    const apiClient = {
      GET: vi.fn().mockResolvedValue({ data: { hosts: fleetHosts({ available: true }) } }),
      POST: vi.fn().mockResolvedValue({ data: { id: "ws-remote", status: "provisioning" } }),
    };
    const onOpenWorkspace = vi.fn();
    const { navigate } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      defaultExecutionTarget: "https://build-b.example.test",
      onOpenWorkspace,
    });
    const create = screen.getAllByRole("button", { name: "Create Workspace" })[0] as HTMLButtonElement;
    await waitFor(() => expect(create.disabled).toBe(false));
    await fireEvent.click(create);
    await waitFor(() => expect(onOpenWorkspace).toHaveBeenCalledWith("ws-remote", buildBNode));
    expect(navigate).not.toHaveBeenCalled();
  });

  it("opens the replacement once a remote workspace's machine reports it gone, with no pane beside the item", async () => {
    const posts: string[] = [];
    const apiClient = {
      GET: vi.fn().mockResolvedValue({ data: { hosts: fleetHosts({ available: true }) } }),
      POST: vi.fn<RouteMethod>(async (path, init) => {
        const id = init?.params?.path?.id;
        posts.push(id ? `${path} ${id}` : path);
        if (path === "/fleet/hosts/{host_key}/workspaces") {
          return { data: { id: posts.length === 1 ? "ws-remote" : "ws-new", status: "ready" } };
        }
        if (id === "ws-remote") {
          return {
            error: { status: 404, code: "workspaceNotFound", title: "Not Found", detail: "workspace not found" },
            response: new Response(null, { status: 404 }),
          };
        }
        return { data: { session: { key: "runtime-1" }, initial_message: { state: "delivered" } } };
      }),
    };
    const onOpenWorkspace = vi.fn();
    const { settings } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      defaultExecutionTarget: "https://build-b.example.test",
      onOpenWorkspace,
    });
    settings.setQuickActions([{ label: "Review", agent: "claude", prompt: "Review this change" }]);
    const create = screen.getAllByRole("button", { name: "Create Workspace" })[0] as HTMLButtonElement;
    await waitFor(() => expect(create.disabled).toBe(false));
    await fireEvent.click(create);
    await waitFor(() => expect(onOpenWorkspace).toHaveBeenCalledWith("ws-remote", buildBNode));
    onOpenWorkspace.mockClear();

    await fireEvent.click(await screen.findByRole("button", { name: "Quick actions" }));
    await fireEvent.click(screen.getByRole("menuitem", { name: /Review/ }));

    await waitFor(() => expect(onOpenWorkspace).toHaveBeenCalledExactlyOnceWith("ws-new", buildBNode));
    await waitFor(() =>
      expect(posts).toEqual([
        "/fleet/hosts/{host_key}/workspaces",
        "/fleet/hosts/{host_key}/workspaces/{id}/runtime/agent-handoffs ws-remote",
        "/fleet/hosts/{host_key}/workspaces",
        "/fleet/hosts/{host_key}/workspaces/{id}/runtime/agent-handoffs ws-new",
      ]),
    );
    expect(getFlashes()).toEqual([]);
  });

  it.each([
    ["deleting", "This pull request's workspace on build-b is being deleted. Try again once it is gone."],
    ["deletion_failed", "Workspace deletion on build-b failed. Open Workspaces to retry."],
  ])("shows recovery guidance for a remote workspace in %s", async (status, message) => {
    const apiClient = {
      GET: vi.fn().mockResolvedValue({ data: { hosts: fleetHosts({ available: true }) } }),
      POST: vi.fn().mockResolvedValue({ data: { id: "ws-going", status } }),
    };
    const onOpenWorkspace = vi.fn();
    renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      defaultExecutionTarget: "https://build-b.example.test",
      onOpenWorkspace,
    });
    const create = screen.getAllByRole("button", { name: "Create Workspace" })[0] as HTMLButtonElement;
    await waitFor(() => expect(create.disabled).toBe(false));
    await fireEvent.click(create);
    await waitFor(() =>
      expect(getFlashes()).toEqual([
        expect.objectContaining({
          tone: "warning",
          message,
        }),
      ]),
    );
    expect(onOpenWorkspace).not.toHaveBeenCalled();
    const detail = pullDetail();
    expect(
      createdWorkspaceRef({
        provider: detail.repo.provider,
        platformHost: detail.platform_host,
        owner: detail.repo_owner,
        name: detail.repo_name,
        repoPath: detail.repo.repo_path,
        number: detail.merge_request.Number,
        itemType: "pull",
      }),
    ).toBeNull();
    expect(screen.getAllByRole("button", { name: "Create Workspace" })[0]).toBeTruthy();
  });

  it("enables creation when an unavailable default machine comes back", async () => {
    let snapshots = 0;
    const apiClient = {
      GET: vi.fn(async (path: string) => {
        if (path !== "/snapshot") return { data: {} };
        snapshots += 1;
        return {
          data: {
            hosts: fleetHosts(
              snapshots === 1 ? { available: false, unavailableReason: "Host is offline." } : { available: true },
            ),
          },
        };
      }),
      POST: vi.fn(),
    };
    let notify: ((event: { type: "open" }) => void) | undefined;
    renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      defaultExecutionTarget: "https://build-b.example.test",
      subscribeWorkspaceEvents: (subscriber) => {
        notify = subscriber;
        return () => undefined;
      },
    });
    const create = screen.getAllByRole("button", { name: "Create Workspace" })[0] as HTMLButtonElement;
    await screen.findByRole("group", { name: "Create on another machine" });
    expect(create.disabled).toBe(true);
    await waitFor(() => expect(notify).toBeDefined());
    notify!({ type: "open" });
    await waitFor(() => expect(create.disabled).toBe(false));
    expect(screen.queryByRole("group", { name: "Create on another machine" })).toBeNull();
  });

  it("offers other machines when the saved devbox cannot take the repository", async () => {
    const apiClient = {
      GET: vi.fn().mockResolvedValue({ data: { hosts: fleetHosts({ available: true }) } }),
      POST: vi.fn(),
    };
    const detail = pullDetail();
    detail.repo.platform_host = "ghe.example.com";
    detail.platform_host = "ghe.example.com";
    renderPullDetail(detail, undefined, apiClient, {
      hideWorkspaceAction: false,
      defaultExecutionTarget: "devbox:compute-a",
      detailProps: { platformHost: "ghe.example.com" },
    });
    const notice = within(await screen.findByRole("group", { name: "Create on another machine" }));
    expect(notice.getAllByRole("button").map((button) => button.textContent?.trim())).toEqual([
      "Create on build-a (this machine)",
      "Create on forge-hub",
      "Create on build-b",
    ]);
  });

  it("opens the workspace another fleet member runs for the pull request", async () => {
    const fleetWorkspace = (id: string, number: number) => ({
      id,
      status: "ready",
      fleet_host_key: buildBNode,
      item_type: "pull_request",
      item_number: number,
      platform_host: "github.com",
      repo_owner: "acme",
      repo_name: "widget",
      repo: {
        provider: "github",
        platform_host: "github.com",
        platform_repo_id: 1001,
        owner: "acme",
        name: "widget",
        repo_path: "acme/widget",
      },
    });
    const apiClient = {
      GET: vi.fn().mockResolvedValue({
        data: {
          hosts: fleetHosts({ available: true }),
          workspaces: [fleetWorkspace("ws-other-pr", 2), fleetWorkspace("ws-remote", 1)],
        },
      }),
      POST: vi.fn(),
    };
    const onOpenWorkspace = vi.fn();
    // This machine has no workspace for the pull request and no default machine.
    renderPullDetail(pullDetail(), undefined, apiClient, { hideWorkspaceAction: false, onOpenWorkspace });

    const open = (await screen.findAllByRole("button", { name: "Open Workspace" }))[0]!;
    expect(screen.queryByRole("button", { name: "Create Workspace" })).toBeNull();
    await fireEvent.click(open);
    expect(onOpenWorkspace).toHaveBeenCalledWith("ws-remote", buildBNode);
    expect(apiClient.POST).not.toHaveBeenCalled();
  });

  it.each([
    ["this machine", undefined],
    // A node ID is sent before the snapshot names its machine, so this default
    // is ready while the lookup is still running.
    ["another fleet member", buildBNode],
  ])("holds Create Workspace on %s until it has looked for one on other machines", async (_label, target) => {
    const snapshot = Promise.withResolvers<unknown>();
    const apiClient = { GET: vi.fn(() => snapshot.promise), POST: vi.fn() };
    renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      ...(target ? { defaultExecutionTarget: target } : {}),
    });

    const create = screen.getAllByRole("button", { name: "Create Workspace" })[0] as HTMLButtonElement;
    expect(create.disabled).toBe(true);
    expect(create.getAttribute("title")).toBe("Checking other machines for a workspace.");
    snapshot.resolve({ data: { hosts: fleetHosts({ available: true }), workspaces: [] } });
    await waitFor(() => expect(create.disabled).toBe(false));
  });

  it("lets the surface beside the pull request claim the workspace another fleet member runs", async () => {
    workspaceHost.resetWorkspaceHostForTest();
    onTestFinished(workspaceHost.resetWorkspaceHostForTest);
    const apiClient = {
      GET: vi.fn().mockResolvedValue({
        data: {
          hosts: fleetHosts({ available: true }),
          workspaces: [
            {
              id: "ws-remote",
              status: "ready",
              fleet_host_key: buildBNode,
              item_type: "pull_request",
              item_number: 1,
              platform_host: "github.com",
              repo_owner: "acme",
              repo_name: "widget",
              repo: {
                provider: "github",
                platform_host: "github.com",
                platform_repo_id: 1001,
                owner: "acme",
                name: "widget",
                repo_path: "acme/widget",
              },
            },
          ],
        },
      }),
      POST: vi.fn(),
    };
    const controller = workspaceHost.getInlineWorkspaceController("prs");
    const identity = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
      number: 1,
      itemType: "pull",
    };
    // A fresh page: this machine has no workspace for the pull request and
    // nothing was created in this tab.
    renderPullDetail(pullDetail(), undefined, apiClient, { hideWorkspaceAction: false, inlineWorkspace: controller });

    expect((await screen.findAllByRole("button", { name: "Focus Terminal" })).length).toBeGreaterThan(0);
    // The surface claims from the controller with the detail's own workspace,
    // which names none here.
    expect(controller.effectiveWorkspaceRef(identity, null)).toMatchObject({ id: "ws-remote", hostKey: buildBNode });
  });

  it("opens the existing workspace on the default fleet member instead of failing a repeat create", async () => {
    const fleetWorkspace = (id: string, number: number) => ({
      id,
      status: "ready",
      fleet_host_key: buildBNode,
      item_type: "pull_request",
      item_number: number,
      platform_host: "github.com",
      repo_owner: "acme",
      repo_name: "widget",
      repo: {
        provider: "github",
        platform_host: "github.com",
        platform_repo_id: 1001,
        owner: "acme",
        name: "widget",
        repo_path: "acme/widget",
      },
    });
    // Another tab created the workspace after this page looked for one.
    let posted = false;
    const apiClient = {
      GET: vi.fn(async () => ({
        data: {
          hosts: fleetHosts({ available: true }),
          workspaces: posted
            ? [fleetWorkspace("ws-other-pr", 2), fleetWorkspace("ws-existing", 1)]
            : [fleetWorkspace("ws-other-pr", 2)],
        },
      })),
      POST: vi.fn(async () => {
        posted = true;
        return {
          error: {
            type: "about:blank",
            title: "Conflict",
            status: 409,
            code: "workspaceAlreadyExists",
            detail: "workspace already exists for this MR",
          },
          response: new Response(null, { status: 409 }),
        };
      }),
    };
    const { navigate } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      defaultExecutionTarget: "https://build-b.example.test",
    });
    const create = screen.getAllByRole("button", { name: "Create Workspace" })[0] as HTMLButtonElement;
    await waitFor(() => expect(create.disabled).toBe(false));
    await fireEvent.click(create);
    await waitFor(() => expect(navigate).toHaveBeenCalledWith(`/terminal/fleet/${buildBNode}/ws-existing`));
    expect(getFlashes()).toEqual([]);
  });

  it.each([
    ["a new workspace", false, "create"],
    ["the workspace that already exists", true, "existing"],
  ] as const)(
    "asks for the agent chosen at create in %s on the default fleet member",
    async (_label, exists, origin) => {
      // The existing workspace was created elsewhere after this page loaded.
      let posted = false;
      const apiClient = {
        GET: vi.fn(async () => ({
          data: {
            hosts: fleetHosts({ available: true }),
            workspaces: !(exists && posted)
              ? []
              : [
                  {
                    id: "ws-existing",
                    status: "ready",
                    fleet_host_key: buildBNode,
                    item_type: "pull_request",
                    item_number: 1,
                    platform_host: "github.com",
                    repo_owner: "acme",
                    repo_name: "widget",
                    repo: {
                      provider: "github",
                      platform_host: "github.com",
                      platform_repo_id: 1001,
                      owner: "acme",
                      name: "widget",
                      repo_path: "acme/widget",
                    },
                  },
                ],
          },
        })),
        POST: vi.fn(async () => {
          posted = true;
          return exists
            ? {
                error: { type: "about:blank", title: "Conflict", status: 409, code: "workspaceAlreadyExists" },
                response: new Response(null, { status: 409 }),
              }
            : { data: { id: "ws-new", status: "creating" } };
        }),
      };
      renderPullDetail(pullDetail(), undefined, apiClient, {
        hideWorkspaceAction: false,
        defaultExecutionTarget: "https://build-b.example.test",
      });
      const options = screen.getAllByRole("button", { name: "Create Workspace options" })[0] as HTMLButtonElement;
      await waitFor(() => expect(options.disabled).toBe(false));
      await fireEvent.click(options);
      await fireEvent.click(screen.getByRole("menuitem", { name: "Codex" }));
      const workspaceId = exists ? "ws-existing" : "ws-new";
      await waitFor(() =>
        expect(pendingWorkspaceLaunch(workspaceId, buildBNode)).toMatchObject({ targetKey: "codex", origin }),
      );
    },
  );

  it("keeps rechecking after a failed read when the saved devbox cannot take the repository", async () => {
    let snapshots = 0;
    const apiClient = {
      GET: vi.fn(async (path: string) => {
        if (path !== "/snapshot") return { data: {} };
        snapshots += 1;
        if (snapshots === 1) throw new Error("directory unavailable");
        return { data: { hosts: fleetHosts({ available: true }) } };
      }),
      POST: vi.fn(),
    };
    let notify: ((event: { type: "open" }) => void) | undefined;
    const detail = pullDetail();
    detail.repo.platform_host = "ghe.example.com";
    detail.platform_host = "ghe.example.com";
    renderPullDetail(detail, undefined, apiClient, {
      hideWorkspaceAction: false,
      defaultExecutionTarget: "devbox:compute-a",
      detailProps: { platformHost: "ghe.example.com" },
      subscribeWorkspaceEvents: (subscriber) => {
        notify = subscriber;
        return () => undefined;
      },
    });
    await waitFor(() => expect(notify).toBeDefined());
    expect(screen.queryByRole("group", { name: "Create on another machine" })).toBeNull();
    notify!({ type: "open" });
    expect(await screen.findByRole("group", { name: "Create on another machine" })).toBeTruthy();
  });

  it("offers other machines after a create fails because the default went offline", async () => {
    let offline = false;
    const apiClient = {
      GET: vi.fn(async (path: string) =>
        path === "/snapshot"
          ? {
              data: {
                hosts: fleetHosts(
                  offline ? { available: false, unavailableReason: "Host is offline." } : { available: true },
                ),
              },
            }
          : { data: {} },
      ),
      POST: vi.fn(async () => {
        offline = true;
        return {
          error: {
            type: "about:blank",
            title: "Bad Gateway",
            status: 502,
            code: "upstreamError",
            detail: "host offline",
          },
          response: new Response(null, { status: 502 }),
        };
      }),
    };
    renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      defaultExecutionTarget: "https://build-b.example.test",
    });
    const create = screen.getAllByRole("button", { name: "Create Workspace" })[0] as HTMLButtonElement;
    await waitFor(() => expect(create.disabled).toBe(false));
    expect(screen.queryByRole("group", { name: "Create on another machine" })).toBeNull();
    await fireEvent.click(create);
    const notice = within(await screen.findByRole("group", { name: "Create on another machine" }));
    expect(notice.getByRole("status").textContent).toBe(
      "Your default machine, build-b, is unavailable: Host is offline.",
    );
    expect(create.disabled).toBe(true);
  });

  it("leaves agent checks for a quick action on another machine to that machine", async () => {
    const apiClient = {
      GET: vi.fn().mockResolvedValue({ data: { hosts: fleetHosts({ available: true }) } }),
      POST: vi.fn(),
    };
    const { settings } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      defaultExecutionTarget: "https://build-b.example.test",
    });
    settings.setQuickActions([{ label: "Review", agent: "claude", prompt: "Review this change" }]);
    const create = screen.getAllByRole("button", { name: "Create Workspace" })[0] as HTMLButtonElement;
    await waitFor(() => expect(create.disabled).toBe(false));
    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    expect((screen.getByRole("menuitem", { name: /Review/ }) as HTMLButtonElement).disabled).toBe(false);
  });

  function deferredWorkspaceApiClient() {
    let resolvePost!: (value: { data?: { id: string; status: string; created?: boolean } }) => void;
    const postPromise = new Promise<{ data?: { id: string; status: string; created?: boolean } }>((resolve) => {
      resolvePost = resolve;
    });
    const apiClient = {
      GET: vi.fn(async () => ({ data: {} })),
      POST: vi.fn(async () => postPromise),
    };
    return { apiClient, resolvePost };
  }

  it("creates a pull workspace through the app runtime", async () => {
    const controller = createTestController("split");
    const { apiClient: runtimeClient, resolvePost } = deferredWorkspaceApiClient();
    const contextClient = {
      GET: vi.fn(async () => ({ data: {} })),
      POST: vi.fn(async () => ({ error: { title: "legacy client used" } })),
    };
    renderPullDetail(pullDetail(), undefined, contextClient, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
      runtimeClient: runtimeClient as unknown as GeneratedClient,
    });

    await fireEvent.click(screen.getAllByRole("button", { name: "Create Workspace" })[0]!);
    await waitFor(() =>
      expect(runtimeClient.POST).toHaveBeenCalledWith(
        "/workspaces",
        expect.objectContaining({ body: expect.objectContaining({ platform_repo_id: 1001 }) }),
      ),
    );
    resolvePost({ data: { id: "ws-runtime", status: "provisioning" } });

    await waitFor(() => expect(controller.recordCreated).toHaveBeenCalled());
    expect(contextClient.POST).not.toHaveBeenCalled();
  });

  it("create with inline controller records the override and does not navigate", async () => {
    const controller = createTestController("split");
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    const { detailStore, navigate } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });

    await fireEvent.click(screen.getAllByRole("button", { name: "Create Workspace" })[0]!);
    resolvePost({ data: { id: "ws-new", status: "provisioning" } });

    await vi.waitFor(() => {
      expect(controller.recordCreated).toHaveBeenCalledWith(identity, { id: "ws-new", status: "provisioning" });
    });
    expect(navigate).not.toHaveBeenCalled();
    await vi.waitFor(() => {
      expect(detailStore.refreshDetailOnly).toHaveBeenCalledWith("acme", "widget", 1, {
        provider: "github",
        platformHost: "github.com",
        repoPath: "acme/widget",
      });
    });
  });

  it("records the override when a layout change unmounts the detail mid-create", async () => {
    // Tab switches, split-view toggles, and breakpoint crossings unmount
    // PullDetail with the same PR still selected; the successful response
    // must still land its store-level override instead of orphaning the
    // created workspace.
    const controller = createTestController("split");
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    const { detailStore, navigate, unmount } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });

    await fireEvent.click(screen.getAllByRole("button", { name: "Create Workspace" })[0]!);
    unmount();
    resolvePost({ data: { id: "ws-new", status: "provisioning" } });

    await vi.waitFor(() => {
      expect(controller.recordCreated).toHaveBeenCalledWith(identity, { id: "ws-new", status: "provisioning" });
    });
    expect(navigate).not.toHaveBeenCalled();
    // No refetch from a destroyed component: its frozen identity cannot
    // see that the shared detail store may belong to a new selection.
    expect(detailStore.refreshDetailOnly).not.toHaveBeenCalled();
  });

  it("an alias-only route re-expression does not discard an in-flight create", async () => {
    // gh vs github and omitted vs concrete default host describe the same
    // PR; such a prop change mid-create must not bump the request
    // generation, or the success would be discarded and the button
    // re-enabled for a duplicate request.
    const controller = createTestController("split");
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    const { rerender } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });

    await fireEvent.click(screen.getAllByRole("button", { name: "Create Workspace" })[0]!);
    await rerender({ provider: "gh", platformHost: undefined });
    resolvePost({ data: { id: "ws-new", status: "provisioning" } });

    await vi.waitFor(() => {
      expect(controller.recordCreated).toHaveBeenCalledWith(identity, { id: "ws-new", status: "provisioning" });
    });
  });

  it("keeps mutation actions live when the identity omits the host or aliases the provider", async () => {
    // Activity URLs may omit platform_host and route segments may carry
    // gh/gl aliases while the payload is canonical and concrete; the
    // stale guard must not block mutations on a detail that is current.
    const controller = createTestController("split");
    const { apiClient } = deferredWorkspaceApiClient();
    const { rerender } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });

    await rerender({ provider: "gh", platformHost: undefined });
    await fireEvent.click(screen.getAllByRole("button", { name: "Create Workspace" })[0]!);

    await vi.waitFor(() => expect(apiClient.POST).toHaveBeenCalled());
  });

  it.each(["create", "agent", "quick action"])("reports rejected creation only for launches: %s", async (intent) => {
    const apiClient = {
      GET: vi.fn(async () => ({ data: {} })),
      POST: vi.fn().mockResolvedValue({ error: { status: 403, title: "Create denied" } }),
    };
    const { settings } = renderPullDetail(pullDetail(), undefined, apiClient, { hideWorkspaceAction: false });
    await waitForWorkspaceLookup();
    settings.setQuickActions([{ label: "Review", agent: "codex", prompt: "Review this change" }]);
    const telemetry = vi.fn();
    await startTestTelemetry(detailRuntime!, (event) => telemetry(event)).ready;
    if (intent === "agent") {
      await fireEvent.click(screen.getAllByRole("button", { name: "Create Workspace options" })[0]!);
      await fireEvent.click(screen.getByRole("menuitem", { name: "Codex" }));
    } else if (intent === "quick action") {
      await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
      await fireEvent.click(screen.getByRole("menuitem", { name: /Review/ }));
    } else await fireEvent.click(screen.getAllByRole("button", { name: "Create Workspace" })[0]!);
    await waitFor(() =>
      expect(getFlashes()).toEqual(expect.arrayContaining([expect.objectContaining({ message: "Create denied" })])),
    );
    if (intent === "create") expect(telemetry).not.toHaveBeenCalled();
    else
      await waitFor(() =>
        expect(telemetry).toHaveBeenCalledExactlyOnceWith({
          event: "error_shown",
          properties: { surface: "web", kind: "workspace_opened" },
        }),
      );
  });

  it("keeps the primary workspace create action launch-free", async () => {
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    const { navigate } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
    });

    await fireEvent.click(screen.getAllByRole("button", { name: "Create Workspace" })[0]!);
    await waitFor(() => expect(apiClient.POST).toHaveBeenCalled());
    resolvePost({ data: { id: "ws-new", status: "creating", created: true } });

    await waitFor(() => expect(navigate).toHaveBeenCalledWith("/terminal/ws-new"));
    expect(discardWorkspaceLaunch("ws-new", undefined)).toBeNull();
  });

  it("opens a created workspace through the host callback when one is provided", async () => {
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    const onOpenWorkspace = vi.fn();
    const { navigate } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      onOpenWorkspace,
    });

    await fireEvent.click(screen.getAllByRole("button", { name: "Create Workspace" })[0]!);
    await waitFor(() => expect(apiClient.POST).toHaveBeenCalled());
    resolvePost({ data: { id: "ws-new", status: "creating", created: true } });

    await waitFor(() => expect(onOpenWorkspace).toHaveBeenCalledWith("ws-new"));
    expect(navigate).not.toHaveBeenCalledWith("/terminal/ws-new");
  });

  it("queues the agent selected from Create Workspace options", async () => {
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    const { navigate } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
    });
    await waitForWorkspaceLookup();

    await fireEvent.click(
      screen.getAllByRole("button", {
        name: "Create Workspace options",
      })[0]!,
    );
    await fireEvent.click(screen.getByRole("menuitem", { name: "Codex" }));
    await waitFor(() => expect(apiClient.POST).toHaveBeenCalled());
    resolvePost({ data: { id: "ws-new", status: "creating" } });

    await waitFor(() => expect(navigate).toHaveBeenCalledWith("/terminal/ws-new"));
    expect(discardWorkspaceLaunch("ws-new", undefined)).toBe("codex");
  });

  it("retains an ACP quick-action handoff for the workspace view after creation", async () => {
    const controller = createTestController("split");
    const telemetry = vi.fn();
    const rebase = { label: "Rebase", agent: "chat", prompt: "rebase this pull request onto main" };
    const session: RuntimeSession = {
      key: "runtime-1",
      workspace_id: "ws-new",
      target_key: "chat",
      label: "Chat agent",
      kind: "acp",
      display_region: "workflow",
      status: "running",
      created_at: "2026-10-01T00:00:00Z",
    };
    const handoff = Promise.withResolvers<{ data: { session: RuntimeSession; initial_message: { state: string } } }>();
    const posts: Array<{ path: string; options: Record<string, unknown> | undefined }> = [];
    const apiClient = {
      GET: vi.fn(async () => ({ data: {} })),
      POST: vi.fn(async (path: string, options?: Record<string, unknown>) => {
        posts.push({ path, options });
        if (path === "/workspaces") return { data: { id: "ws-new", status: "creating", created: true } };
        return handoff.promise;
      }),
    };
    const { navigate, settings } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });
    await waitForWorkspaceLookup();
    settings.setLaunchTargets([{ source: "builtin", key: "chat", label: "Chat agent", kind: "acp", available: true }]);
    startTestTelemetry(detailRuntime!, (event) => telemetry(event));
    settings.setQuickActions([rebase]);

    await fireEvent.click(await screen.findByRole("button", { name: "Quick actions" }));
    expect(screen.getByRole("menuitem", { name: /Rebase/ }).hasAttribute("disabled")).toBe(false);
    await fireEvent.click(screen.getByRole("menuitem", { name: /Rebase/ }));

    await waitFor(() => expect(posts).toHaveLength(2));
    expect(posts[0]!.path).toBe("/workspaces");
    expect(posts[1]!.path).toBe("/workspaces/{id}/runtime/agent-handoffs");
    expect(posts[1]!.options).toMatchObject({
      params: { path: { id: "ws-new" } },
      body: { target_key: "chat", message: "rebase this pull request onto main" },
    });
    await waitFor(() => expect(controller.recordCreated).toHaveBeenCalled());
    expect(navigate).not.toHaveBeenCalledWith("/terminal/ws-new");
    await waitFor(() =>
      expect(telemetry).toHaveBeenCalledExactlyOnceWith({
        event: "workspace_opened",
        properties: { item_type: "pull_request", surface: "web" },
      }),
    );
    // A quick action never queues a frontend launch; the server owns it.
    expect(discardWorkspaceLaunch("ws-new", undefined)).toBeNull();
    expect(quickActionLaunches.get("ws-new")).toMatchObject({ targetKey: "chat" });
    expect(quickActionLaunches.get("ws-new")?.session).toBeUndefined();
    handoff.resolve({ data: { session, initial_message: { state: "delivered" } } });
    await waitFor(() => expect(quickActionLaunches.get("ws-new")?.session).toEqual(session));
    expect(getFlashes()).toEqual([]);
  });

  it("reports a quick action whose agent launched without its prompt", async () => {
    const apiClient = {
      GET: vi.fn(async () => ({ data: {} })),
      POST: vi.fn(async (path: string) => {
        if (path === "/workspaces") return { data: { id: "ws-new", status: "creating", created: true } };
        return {
          error: {
            status: 503,
            code: "serviceUnavailable",
            title: "Service Unavailable",
            detail: "agent handoff timed out waiting for agent input to become ready",
            details: { session_key: "runtime-1", target_key: "codex", initial_message_state: "not_delivered" },
          },
        };
      }),
    };
    const { settings } = renderPullDetail(pullDetail(), undefined, apiClient, { hideWorkspaceAction: false });
    await waitForWorkspaceLookup();
    settings.setQuickActions([{ label: "Rebase", agent: "codex", prompt: "rebase this" }]);

    await fireEvent.click(await screen.findByRole("button", { name: "Quick actions" }));
    await fireEvent.click(screen.getByRole("menuitem", { name: /Rebase/ }));

    await waitFor(() =>
      expect(getFlashes()).toEqual([
        expect.objectContaining({
          tone: "warning",
          message:
            '"Rebase" launched its agent, but the prompt was not delivered: agent handoff timed out waiting for agent input to become ready',
        }),
      ]),
    );
  });

  it("reports an unconfirmed prompt delivery without claiming the prompt was lost", async () => {
    const apiClient = {
      GET: vi.fn(async () => ({ data: {} })),
      POST: vi.fn(async (path: string) => {
        if (path === "/workspaces") return { data: { id: "ws-new", status: "creating", created: true } };
        return {
          error: {
            status: 500,
            code: "internalError",
            title: "Internal Server Error",
            detail: "terminal write interrupted",
            details: { session_key: "runtime-1", target_key: "codex", initial_message_state: "uncertain" },
          },
        };
      }),
    };
    const { settings } = renderPullDetail(pullDetail(), undefined, apiClient, { hideWorkspaceAction: false });
    await waitForWorkspaceLookup();
    settings.setQuickActions([{ label: "Rebase", agent: "codex", prompt: "rebase this" }]);

    await fireEvent.click(await screen.findByRole("button", { name: "Quick actions" }));
    await fireEvent.click(screen.getByRole("menuitem", { name: /Rebase/ }));

    await waitFor(() =>
      expect(getFlashes()).toEqual([
        expect.objectContaining({
          tone: "warning",
          message:
            '"Rebase" launched its agent, but prompt delivery is unconfirmed: terminal write interrupted. Check the agent before sending the prompt again.',
        }),
      ]),
    );
  });

  it("publishes a confirmed creation even after the selection changed", async () => {
    // The workspace exists server-side the moment the response confirms
    // it. Discarding it because the selection moved on would leave the
    // next visit to this PR offering "Create Workspace" again — a
    // duplicate submission. Only presentation (refetch, navigation)
    // stays tied to the live selection.
    const controller = createTestController("split");
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    const { detailStore, navigate, rerender } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });

    await fireEvent.click(screen.getAllByRole("button", { name: "Create Workspace" })[0]!);
    // Navigate to a different PR while the create request is in flight.
    await rerender({ number: 2 });
    resolvePost({ data: { id: "ws-new", status: "provisioning" } });
    await new Promise((resolve) => setTimeout(resolve, 0));

    expect(controller.recordCreated).toHaveBeenCalledWith(identity, { id: "ws-new", status: "provisioning" });
    expect(detailStore.refreshDetailOnly).not.toHaveBeenCalled();
    expect(navigate).not.toHaveBeenCalled();
  });

  it("wires shared workspace creation state into the controller-less action", async () => {
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    const { navigate, rerender, setEnvelopeTick } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
    });

    await fireEvent.click(screen.getAllByRole("button", { name: "Create Workspace" })[0]!);
    await rerender({ number: 2 });
    await rerender({ number: 1 });

    const pendingButton = screen.getAllByRole("button", { name: "Creating..." })[0]!;
    expect(pendingButton.hasAttribute("disabled")).toBe(true);
    await fireEvent.click(pendingButton);
    expect(apiClient.POST).toHaveBeenCalledTimes(1);

    resolvePost({ data: { id: "ws-new", status: "provisioning" } });
    await vi.waitFor(() => {
      expect(screen.getAllByRole("button", { name: "Open Workspace" }).length).toBeGreaterThan(0);
    });
    expect(screen.queryByRole("button", { name: "Create Workspace" })).toBeNull();
    expect(navigate).not.toHaveBeenCalled();

    setEnvelopeTick(nextWorkspaceLifecycleTick());
    await rerender({ number: 2 });
    await rerender({ number: 1 });

    await vi.waitFor(() => {
      expect(screen.getAllByRole("button", { name: "Create Workspace" }).length).toBeGreaterThan(0);
    });
    expect(screen.queryByRole("button", { name: "Open Workspace" })).toBeNull();
  });
  it("publishes a confirmed creation across a selection round-trip", async () => {
    // A→B→A: returning to the original PR restores an identity that
    // matches the request, but the round-trip bumped the request
    // generation. The confirmed creation must still land its override,
    // or the re-rendered detail shows "Create Workspace" until an
    // unrelated refetch.
    const controller = createTestController("split");
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    const { rerender } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });

    await fireEvent.click(screen.getAllByRole("button", { name: "Create Workspace" })[0]!);
    await rerender({ number: 2 });
    await rerender({ number: 1 });
    resolvePost({ data: { id: "ws-new", status: "provisioning" } });

    await vi.waitFor(() => {
      expect(controller.recordCreated).toHaveBeenCalledWith(identity, { id: "ws-new", status: "provisioning" });
    });
  });

  it("discards a create failure that lands after the selection changed (no flash)", async () => {
    const controller = createTestController("split");
    let resolvePost!: (value: { error?: { detail?: string } }) => void;
    const postPromise = new Promise<{ error?: { detail?: string } }>((resolve) => {
      resolvePost = resolve;
    });
    const apiClient = {
      GET: vi.fn(async () => ({ data: {} })),
      POST: vi.fn(async () => postPromise),
    };
    const { rerender } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });

    await fireEvent.click(screen.getAllByRole("button", { name: "Create Workspace" })[0]!);
    // Navigate to a different PR while the create request is in flight.
    await rerender({ number: 2 });
    resolvePost({ error: { detail: "boom" } });
    await new Promise((resolve) => setTimeout(resolve, 0));

    // A failure toast about a PR the user already left is noise: without
    // the identity guard this would show "boom".
    expect(getFlashes()).toHaveLength(0);
  });

  it("without a controller create navigates to the terminal (today's behavior)", async () => {
    const apiClient = {
      GET: vi.fn(async () => ({ data: {} })),
      POST: vi.fn(async () => ({ data: { id: "ws-new", status: "provisioning" } })),
    };
    const { navigate } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
    });

    await fireEvent.click(screen.getAllByRole("button", { name: "Create Workspace" })[0]!);

    await vi.waitFor(() => expect(navigate).toHaveBeenCalledWith("/terminal/ws-new"));
  });

  it("a late create response cannot navigate after unmount (no controller)", async () => {
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    const { navigate } = renderPullDetail(pullDetail(), undefined, apiClient, {
      hideWorkspaceAction: false,
    });

    await fireEvent.click(screen.getAllByRole("button", { name: "Create Workspace" })[0]!);
    cleanup();
    resolvePost({ data: { id: "ws-new", status: "provisioning" } });
    await new Promise((resolve) => setTimeout(resolve, 0));

    expect(navigate).not.toHaveBeenCalled();
  });

  it("open action becomes focus-terminal with a secondary open-in-workspaces", async () => {
    const detail = pullDetail();
    detail.workspace = { id: "ws-1", status: "ready" };
    const controller = createTestController("split");
    // No override recorded: the controller passes the envelope ref through.
    controller.effectiveWorkspaceRef = vi.fn((_identity, envelopeRef) => envelopeRef ?? null);

    const { navigate } = renderPullDetail(detail, undefined, undefined, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });

    await fireEvent.click(screen.getAllByRole("button", { name: "Focus Terminal" })[0]!);
    expect(controller.focusTerminal).toHaveBeenCalled();

    await fireEvent.click(screen.getAllByRole("button", { name: "Open in Workspaces" })[0]!);
    expect(controller.openInWorkspaces).toHaveBeenCalledWith({ id: "ws-1", status: "ready" });
    expect(navigate).not.toHaveBeenCalled();
  });

  it("runs quick actions and agent launches in the pull request's existing workspace", async () => {
    const detail = pullDetail();
    detail.workspace = { id: "ws-1", status: "ready" };
    const controller = createTestController("split");
    controller.effectiveWorkspaceRef = vi.fn((_identity, envelopeRef) => envelopeRef ?? null);
    const posts: Array<{ path: string; options: Record<string, unknown> | undefined }> = [];
    const apiClient = {
      GET: vi.fn(async () => ({ data: {} })),
      POST: vi.fn(async (path: string, options?: Record<string, unknown>) => {
        posts.push({ path, options });
        return { data: { session: { key: "runtime-1" }, initial_message: { state: "delivered" } } };
      }),
    };
    const { settings } = renderPullDetail(detail, undefined, apiClient, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });
    settings.setLaunchTargets([{ source: "builtin", key: "codex", label: "Codex", kind: "agent", available: true }]);
    settings.setQuickActions([{ label: "Rebase", agent: "codex", prompt: "rebase this pull request onto main" }]);

    await fireEvent.click(await screen.findByRole("button", { name: "Quick actions" }));
    await fireEvent.click(screen.getByRole("menuitem", { name: /Rebase/ }));

    await waitFor(() => expect(posts).toHaveLength(1));
    expect(posts[0]).toMatchObject({
      path: "/workspaces/{id}/runtime/agent-handoffs",
      options: {
        params: { path: { id: "ws-1" } },
        body: { target_key: "codex", message: "rebase this pull request onto main" },
      },
    });
    expect(controller.revealWorkspace).toHaveBeenCalled();

    await fireEvent.click(screen.getByRole("button", { name: "Launch an agent" }));
    await fireEvent.click(screen.getByRole("menuitem", { name: "Codex" }));
    expect(controller.launchSession).toHaveBeenCalledWith("codex");
    expect(posts).toHaveLength(1);
  });

  it("holds the header agent menu while a session starts, leaving quick actions usable", async () => {
    const detail = pullDetail();
    detail.workspace = { id: "ws-1", status: "ready" };
    const controller = createTestController("split");
    controller.effectiveWorkspaceRef = vi.fn((_identity, envelopeRef) => envelopeRef ?? null);
    controller.sessionLaunching = () => true;
    const { settings } = renderPullDetail(detail, undefined, undefined, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });
    settings.setLaunchTargets([{ source: "builtin", key: "codex", label: "Codex", kind: "agent", available: true }]);
    settings.setQuickActions([{ label: "Rebase", agent: "codex", prompt: "rebase this pull request onto main" }]);

    expect((await screen.findByRole("button", { name: "Quick actions" })).hasAttribute("disabled")).toBe(false);
    expect(screen.getByRole("button", { name: "Launch an agent" }).hasAttribute("disabled")).toBe(true);
  });

  it.each(["deleting", "deletion_failed"])(
    "routes an inline %s workspace to recovery instead of opening its runtime",
    async (status) => {
      const detail = pullDetail();
      detail.workspace = { id: "ws-1", status };
      const controller = createTestController("split");
      controller.effectiveWorkspaceRef = vi.fn((_identity, envelopeRef) => envelopeRef ?? null);

      const { navigate } = renderPullDetail(detail, undefined, undefined, {
        hideWorkspaceAction: false,
        inlineWorkspace: controller,
      });

      await fireEvent.click(screen.getAllByRole("button", { name: "View in Workspaces" })[0]!);
      expect(navigate).toHaveBeenCalledWith("/workspaces");
      expect(controller.openInWorkspaces).not.toHaveBeenCalled();
    },
  );

  it("phone presentation renders the actions as one kit action grid instead of fit stages", async () => {
    const detail = pullDetail();
    detail.repo.capabilities = { ...detail.repo.capabilities, review_mutation: true };
    detail.workspace = { id: "ws-1", status: "ready" };

    const { navigate } = renderPullDetail(detail, undefined, undefined, {
      hideWorkspaceAction: false,
      phonePresentation: true,
    });

    const grid = screen.getByRole("group", { name: "Pull request actions" });
    expect(grid.classList.contains("kit-adaptive-action-grid")).toBe(true);
    expect(within(grid).getByRole("button", { name: "Approve" })).toBeTruthy();
    expect(within(grid).getByRole("button", { name: "Close" })).toBeTruthy();
    expect(document.querySelector(".actions-menu-trigger")).toBeNull();
    expect(document.querySelector(".actions-row--measure")).toBeNull();
    expect(screen.getAllByRole("button", { name: "Open Workspace" })).toHaveLength(1);

    await fireEvent.click(within(grid).getByRole("button", { name: "Open Workspace" }));
    expect(navigate).toHaveBeenCalledWith("/terminal/ws-1");
  });

  it.each([false, true])("shows background sync progress with phonePresentation=%s", (phonePresentation) => {
    renderPullDetail(pullDetail(), undefined, undefined, { phonePresentation, detailSyncing: true });

    expect(screen.getByRole("status", { name: "Syncing from GitHub" })).toBeTruthy();
  });

  it("without a controller open renders a single Open Workspace button that navigates", async () => {
    const detail = pullDetail();
    detail.workspace = { id: "ws-1", status: "ready" };

    const { navigate } = renderPullDetail(detail, undefined, undefined, {
      hideWorkspaceAction: false,
    });

    expect(screen.queryByRole("button", { name: "Focus Terminal" })).toBeNull();
    await fireEvent.click(screen.getAllByRole("button", { name: "Open Workspace" })[0]!);
    expect(navigate).toHaveBeenCalledWith("/terminal/ws-1");
  });

  it.each(["deleting", "deletion_failed"])(
    "routes a %s workspace to recovery instead of opening its runtime",
    async (status) => {
      const detail = pullDetail();
      detail.workspace = { id: "ws-1", status };

      const { navigate } = renderPullDetail(detail, undefined, undefined, {
        hideWorkspaceAction: false,
      });

      expect(screen.queryByRole("button", { name: "Create Workspace" })).toBeNull();
      await fireEvent.click(screen.getAllByRole("button", { name: "View in Workspaces" })[0]!);
      expect(navigate).toHaveBeenCalledWith("/workspaces");
    },
  );
  it("consults the override layer for button state", () => {
    const detail = pullDetail();
    delete detail.workspace;
    const controller = createTestController("split");
    controller.effectiveWorkspaceRef = vi.fn(() => ({ id: "ws-o", status: "ready" }));

    renderPullDetail(detail, undefined, undefined, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });

    expect(screen.queryByRole("button", { name: "Create Workspace" })).toBeNull();
    expect(screen.getAllByRole("button", { name: "Focus Terminal" }).length).toBeGreaterThan(0);
  });

  it("consults the override layer for button state (tombstone hides an envelope workspace)", () => {
    const detail = pullDetail();
    detail.workspace = { id: "ws-1", status: "ready" };
    const controller = createTestController("split");
    controller.effectiveWorkspaceRef = vi.fn(() => null);

    renderPullDetail(detail, undefined, undefined, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });

    expect(screen.queryByRole("button", { name: "Focus Terminal" })).toBeNull();
    expect(screen.getAllByRole("button", { name: "Create Workspace" }).length).toBeGreaterThan(0);
  });

  it("reconciles the override on identity-matched detail load", () => {
    const detail = pullDetail();
    detail.workspace = { id: "ws-1", status: "ready" };
    const controller = createTestController("split");

    renderPullDetail(detail, undefined, undefined, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });

    expect(controller.reconcile).toHaveBeenCalledWith(identity, { id: "ws-1", status: "ready" }, 0);
  });

  it("reconciles when the identity omits the host and the detail carries the provider default", async () => {
    // Activity URLs may omit platform_host; the loaded detail always
    // carries the concrete default host. The identity-match guard must
    // treat them as one item or the override never reconciles.
    const detail = pullDetail();
    detail.workspace = { id: "ws-1", status: "ready" };
    const controller = createTestController("split");

    const { rerender } = renderPullDetail(detail, undefined, undefined, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });
    controller.reconcile.mockClear();

    await rerender({ platformHost: undefined });

    expect(controller.reconcile).toHaveBeenCalledWith(
      { ...identity, platformHost: undefined },
      { id: "ws-1", status: "ready" },
      0,
    );
  });

  it("does not reconcile the override for a detail belonging to a different identity", async () => {
    const detail = pullDetail();
    detail.workspace = { id: "ws-1", status: "ready" };
    const controller = createTestController("split");

    const { rerender } = renderPullDetail(detail, undefined, undefined, {
      hideWorkspaceAction: false,
      inlineWorkspace: controller,
    });
    controller.reconcile.mockClear();

    // Same detail object (still describes PR #1), but props move to a
    // different number: detailMatchesIdentity must now return false so a
    // load for the stale identity can't reconcile an override recorded for
    // the newly-selected PR. Without the guard this would call reconcile
    // with the mismatched identity.
    await rerender({ number: 999 });

    expect(controller.reconcile).not.toHaveBeenCalled();
  });

  it("restores split before opening the label picker while the dock is expanded", async () => {
    // Expanded dock hides this detail (mounted, hidden+inert) but its
    // window-level command listener stays live; without the split reset the
    // picker would open invisibly and pop up on the next collapse.
    const controller = { ...createTestController("expanded"), isClaimedFor: () => true };
    const detail = pullDetail();
    detail.repo.capabilities = { ...capabilities, read_labels: true, label_mutation: true };
    renderPullDetail(detail, undefined, undefined, { inlineWorkspace: controller });

    openLabelPickerFor({
      itemType: "pull",
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
      number: 1,
    });

    expect(await screen.findByRole("dialog", { name: "Edit labels" })).toBeTruthy();
    expect(controller.setDockMode).toHaveBeenCalledWith("split");
  });

  it("label picker command leaves the dock mode alone when this detail is not claimed", async () => {
    // getDockMode() can read "expanded" from a surface whose claim belongs
    // to nothing (panel inactive -> detail fully visible): the command must
    // not collapse a dock it is not hidden behind.
    const controller = createTestController("expanded");
    const detail = pullDetail();
    detail.repo.capabilities = { ...capabilities, read_labels: true, label_mutation: true };
    renderPullDetail(detail, undefined, undefined, { inlineWorkspace: controller });

    openLabelPickerFor({
      itemType: "pull",
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
      number: 1,
    });

    expect(await screen.findByRole("dialog", { name: "Edit labels" })).toBeTruthy();
    expect(controller.setDockMode).not.toHaveBeenCalled();
  });
});

describe("PullDetail description collapse", () => {
  beforeEach(() => {
    localStorage.clear();
  });

  afterEach(() => {
    cleanup();
  });

  it("offers an expanded collapse control for a long pull description", () => {
    const detail = pullDetail();
    detail.merge_request.Body = "x".repeat(1_501);
    renderPullDetail(detail);

    const collapse = screen.getByRole("button", { name: "Collapse description" });
    expect(collapse.getAttribute("aria-expanded")).toBe("true");
  });

  it("does not offer collapse at the long-description threshold", () => {
    const detail = pullDetail();
    detail.merge_request.Body = "x".repeat(1_500);
    renderPullDetail(detail);

    expect(screen.queryByRole("button", { name: "Collapse description" })).toBeNull();
  });

  it("expands a collapsed description after pull navigation", async () => {
    const detail = pullDetail();
    detail.merge_request.Body = "x".repeat(1_501);
    const { rerender } = renderPullDetail(detail);

    await fireEvent.click(screen.getByRole("button", { name: "Collapse description" }));
    expect(screen.getByRole("button", { name: "Expand description" }).getAttribute("aria-expanded")).toBe("false");

    detail.merge_request.Number = 2;
    await rerender({ number: 2 });

    expect(screen.getByRole("button", { name: "Collapse description" }).getAttribute("aria-expanded")).toBe("true");

    detail.merge_request.Number = 1;
    await rerender({ number: 1 });

    expect(screen.getByRole("button", { name: "Collapse description" }).getAttribute("aria-expanded")).toBe("true");
  });
});

describe("PullDetail body copy feedback", () => {
  beforeEach(() => {
    localStorage.clear();
    clipboardMockState.resolvers.length = 0;
  });

  afterEach(() => {
    cleanup();
  });

  function copyButton(): HTMLButtonElement {
    const button = document.querySelector<HTMLButtonElement>(".kit-copy-btn.body-copy");
    if (button === null) {
      throw new Error("body copy button not found");
    }
    return button;
  }

  it("shows copied feedback when the clipboard write resolves on the same pull", async () => {
    const detail = pullDetail();
    detail.merge_request.Body = "body text";
    renderPullDetail(detail);

    await fireEvent.click(copyButton());
    expect(clipboardMockState.resolvers).toHaveLength(1);
    clipboardMockState.resolvers[0]!(true);
    await new Promise((resolve) => setTimeout(resolve, 0));

    expect(document.querySelector(".body-copy--copied")).not.toBeNull();
  });

  it("drops a clipboard write that resolves after navigating to another pull", async () => {
    const detail = pullDetail();
    detail.merge_request.Body = "body text";
    const { rerender } = renderPullDetail(detail);

    await fireEvent.click(copyButton());
    expect(clipboardMockState.resolvers).toHaveLength(1);

    // Navigate to a different pull while the clipboard promise is pending.
    await rerender({ number: detail.merge_request.Number + 1 });

    clipboardMockState.resolvers[0]!(true);
    await new Promise((resolve) => setTimeout(resolve, 0));

    expect(document.querySelector(".body-copy--copied")).toBeNull();
  });

  it("drops branch-copy feedback that resolves after navigating to another pull", async () => {
    const detail = pullDetail();
    const { rerender } = renderPullDetail(detail);

    await fireEvent.click(screen.getByRole("button", { name: "main" }));
    expect(clipboardMockState.resolvers).toHaveLength(1);
    detail.merge_request.Number += 1;
    await rerender({ number: detail.merge_request.Number });

    clipboardMockState.resolvers[0]!(true);
    await Promise.resolve();
    await Promise.resolve();

    expect(screen.getByRole("button", { name: "main" }).getAttribute("title")).toBe("Click to copy");
  });
});

describe("PullDetail task body saves", () => {
  afterEach(() => {
    cleanup();
    vi.useRealTimers();
  });

  it("flushes a pending task checkbox save when the detail unmounts", async () => {
    const detail = pullDetail();
    detail.merge_request.Body = "- [ ] ship the change";
    const base = { body: "- [ ] ship the change" };
    const view = renderPullDetail(detail, undefined, undefined, {
      storeOverrides: { setLocalPRBody: vi.fn(() => base) },
    });
    const checkbox = await waitFor(() => {
      const found = view.container.querySelector<HTMLInputElement>(".markdown-body input[type='checkbox']");
      if (found === null) throw new Error("task list checkbox not rendered");
      expect(found.dataset.taskIndex).toBe("0");
      return found;
    });
    vi.useFakeTimers();

    await fireEvent.click(checkbox);
    expect(view.detailStore.savePRBodyInBackground).not.toHaveBeenCalled();
    view.unmount();

    expect(view.detailStore.savePRBodyInBackground).toHaveBeenCalledWith(
      {
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "widget",
        repoPath: "acme/widget",
      },
      1,
      "- [x] ship the change",
      base,
      expect.any(Function),
    );
  });
});

describe("PullDetail adding an untracked repository", () => {
  function renderUntracked(repoPath: string, added: { name: string; repo_path: string }, showingDetail = false) {
    const client = makeGeneratedClient({
      RepositoriesService: {
        bulkAddRepos: (async () => ({
          repos: [{ provider: "github", owner: "acme", name: added.name }],
          added: [{ provider: "github", platform_host: "github.com", owner: "acme", ...added }],
        })) as never,
        resolveRepoItem: (async () => ({ number: 12, item_type: "pr", repo_tracked: true })) as never,
      },
    });
    detailRuntime = makeTestAppRuntime(client);
    const store = {
      getDetail: () => (showingDetail ? pullDetail() : null),
      getDetailError: () => `${repoPath} isn't in Forge yet.`,
      isDetailNotTracked: () => true,
      isDetailLoading: () => false,
      loadDetail: vi.fn(async () => undefined),
    };
    const [owner, name] = repoPath.split("/") as [string, string];
    const rendered = renderPullDetail(pullDetail(), undefined, undefined, {
      runtimeClient: client,
      storeOverrides: store,
      sync: { refreshSyncStatus: vi.fn(), getProviderAvailable: () => true },
      detailProps: { owner, name, repoPath, number: showingDetail ? 1 : 12 },
    });
    return { ...rendered, store };
  }

  it("opens the resolved repository after Add", async () => {
    const { navigate } = renderUntracked("acme/old-name", { name: "new-name", repo_path: "acme/new-name" });

    await fireEvent.click(await screen.findByRole("button", { name: "Add acme/old-name" }));

    await waitFor(() => expect(navigate).toHaveBeenCalledWith("/pulls/github/acme/new-name/12"));
  });

  it.each([false, true])(
    "offers Retry for an untracked repository with previously loaded content: %s",
    async (showingDetail) => {
      const repo = { name: "widget", repo_path: "acme/widget" };
      const { store } = renderUntracked("acme/widget", repo, showingDetail);
      await screen.findByRole("button", { name: "Add acme/widget" });
      if (showingDetail) {
        expect(screen.getByTestId("detail-load-error").textContent).toContain("Showing previously loaded content");
      }
      const loads = vi.mocked(store.loadDetail).mock.calls.length;

      await fireEvent.click(screen.getByRole("button", { name: "Retry" }));

      await waitFor(() => expect(vi.mocked(store.loadDetail).mock.calls.length).toBeGreaterThan(loads));
    },
  );
});

describe("PullDetail saves with a draft from another tab", () => {
  afterEach(() => {
    cleanup();
    localStorage.clear();
  });

  function editPR(field: "title" | "body") {
    type UpdatePRContent = ReturnType<typeof createDetailStore>["updatePRContent"];
    let callbacks: Parameters<UpdatePRContent>[3];
    const sent: Parameters<UpdatePRContent>[2][] = [];
    const key = prDraftKey(
      {
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "widget",
        repoPath: "acme/widget",
        repositoryKey: { kind: "id", id: 1001 },
      },
      1,
      field,
    );
    const { container, unmount } = renderPullDetail(pullDetail(), undefined, undefined, {
      detailProps: { repositoryKey: { kind: "id", id: 1001 } },
      storeOverrides: {
        updatePRContent: vi.fn<UpdatePRContent>((_ref, _number, content, next) => {
          sent.push(content);
          callbacks = next;
        }),
      },
    });
    const editor = () =>
      container.querySelector<HTMLInputElement>(field === "title" ? ".title-edit-input" : ".body-edit-textarea")!;

    const fail = () => {
      callbacks!.onFailure?.("provider unavailable");
      callbacks!.onSettled?.();
    };
    const save = () => fireEvent.click(container.querySelector(".title-edit-save")!);
    const succeed = () => {
      callbacks!.onSuccess?.();
      callbacks!.onSettled?.();
    };
    // The other tab's description edit was typed against the same description.
    const typeElsewhere = (text: string, base = pullDetail().merge_request.Body) =>
      writePRDraft(key, text, field === "body" ? base : undefined);
    // What a save sends: a description also names the text it was typed against.
    const request = (text: string) =>
      field === "body" ? { body: text, expected_body: pullDetail().merge_request.Body } : { title: text };
    return { container, unmount, key, editor, sent, save, fail, succeed, typeElsewhere, request };
  }

  it.each(["title", "body"] as const)("keeps the other tab's unsent %s when saving without changes", async (field) => {
    const { container, key, editor, sent, save, typeElsewhere } = editPR(field);
    await fireEvent.click(container.querySelector(`.edit-${field}-btn`)!);
    typeElsewhere("Theirs");
    await save();

    expect(editor()).toBeNull();
    expect(sent).toEqual([]);
    expect(readPRDraft(key)).toBe("Theirs");
  });

  it.each(["title", "body"] as const)("asks before Escape drops a %s another tab has replaced", async (field) => {
    const { container, key, editor, typeElsewhere } = editPR(field);
    await fireEvent.click(container.querySelector(`.edit-${field}-btn`)!);
    await fireEvent.input(editor(), { target: { value: "Mine" } });
    typeElsewhere("Theirs");

    await fireEvent.keyDown(editor(), { key: "Escape" });
    const dialog = () => screen.findByRole("dialog", { name: /^Discard .* edit\?$/ });
    await fireEvent.click(within(await dialog()).getByRole("button", { name: "Cancel" }));
    expect(editor().value).toBe("Mine");

    await fireEvent.keyDown(editor(), { key: "Escape" });
    await fireEvent.click(within(await dialog()).getByRole("button", { name: "Discard" }));
    expect(editor()).toBeNull();
    expect(readPRDraft(key)).toBe("Theirs");
  });

  it.each(["title", "body"] as const)("asks before closing a restored %s another tab has replaced", async (field) => {
    const { key, editor, typeElsewhere } = editPR(field);
    typeElsewhere("Mine");
    await waitFor(() => expect(editor()?.value).toBe("Mine"));
    typeElsewhere("Theirs");

    await fireEvent.keyDown(editor(), { key: "Escape" });
    expect(await screen.findByRole("dialog", { name: /^Discard .* edit\?$/ })).toBeTruthy();
    expect(editor().value).toBe("Mine");
    expect(readPRDraft(key)).toBe("Theirs");
  });

  it.each(["title", "body"] as const)("keeps the other tab's closed %s closed after a save", async (field) => {
    const { container, key, editor, save, succeed, typeElsewhere } = editPR(field);
    await fireEvent.click(container.querySelector(`.edit-${field}-btn`)!);
    await fireEvent.input(editor(), { target: { value: "Mine" } });
    typeElsewhere("Theirs");
    closePRDraft(key);
    await save();
    succeed();

    await waitFor(() => expect(editor()).toBeNull());
    expect(readPRDraft(key)).toBe("Theirs");
    expect(isPRDraftClosed(key)).toBe(true);
  });

  it.each(["title", "body"] as const)("drops a %s typed back to the original on Escape", async (field) => {
    const { container, key, editor } = editPR(field);
    await fireEvent.click(container.querySelector(`.edit-${field}-btn`)!);
    const original = editor().value;
    await fireEvent.input(editor(), { target: { value: "Mine" } });
    await fireEvent.input(editor(), { target: { value: original } });
    await fireEvent.keyDown(editor(), { key: "Escape" });
    expect(editor()).toBeNull();
    expect(readPRDraft(key)).toBeUndefined();
  });

  it("keeps warning about a changed description after its draft is closed and reopened", async () => {
    const { container, editor, typeElsewhere } = editPR("body");
    typeElsewhere("Mine", "An older description");
    await waitFor(() => expect(editor()?.value).toBe("Mine"));
    await fireEvent.keyDown(editor(), { key: "Escape" });
    await fireEvent.click(container.querySelector(".edit-body-btn")!);
    expect(editor().value).toBe("Mine");
    expect(screen.getByText("The description changed since you started editing.")).toBeTruthy();
  });

  it.each(["title", "body"] as const)("keeps the other tab's unsent %s when a save succeeds", async (field) => {
    const { container, editor, sent, save, succeed, key, typeElsewhere, request } = editPR(field);
    await fireEvent.click(container.querySelector(`.edit-${field}-btn`)!);
    await fireEvent.input(editor(), { target: { value: "Mine" } });
    typeElsewhere("Theirs");
    await save();
    succeed();

    await waitFor(() => expect(editor()).toBeNull());
    expect(sent).toEqual([request("Mine")]);
    expect(readPRDraft(key)).toBe("Theirs");
  });

  it.each(["title", "body"] as const)("keeps the other tab's unsent %s when a save fails", async (field) => {
    const { container, key, editor, sent, save, fail, typeElsewhere, request } = editPR(field);
    // The one-line title box joins the two edits with a space.
    const joined = field === "title" ? "Mine Theirs" : "Mine\nTheirs";

    await fireEvent.click(container.querySelector(`.edit-${field}-btn`)!);
    await fireEvent.input(editor(), { target: { value: "Mine" } });
    typeElsewhere("Theirs");
    await save();
    fail();
    await waitFor(() => expect(editor().value).toBe(joined));
    expect(readPRDraft(key)).toBe("Mine\nTheirs");

    await save();
    fail();
    await waitFor(() => expect(readPRDraft(key)).toBeDefined());

    expect(sent).toEqual([request("Mine"), request(joined)]);
    expect(editor().value).toBe(joined);
    expect(readPRDraft(key)?.replace("\n", " ")).toBe(joined.replace("\n", " "));
  });

  it.each([
    ["title", "body", ".title-edit-input", ".body-edit-textarea"],
    ["body", "title", ".body-edit-textarea", ".title-edit-input"],
  ] as const)(
    "keeps the %s editor closed after success while typing in the %s",
    async (field, other, closed, typed) => {
      const { container, editor, save, succeed, typeElsewhere } = editPR(field);
      await fireEvent.click(container.querySelector(`.edit-${field}-btn`)!);
      await fireEvent.input(editor(), { target: { value: "Mine" } });
      typeElsewhere("Theirs");
      await save();
      succeed();
      await waitFor(() => expect(editor()).toBeNull());

      await fireEvent.click(container.querySelector(`.edit-${other}-btn`)!);
      await fireEvent.input(container.querySelector(typed)!, { target: { value: "Unrelated" } });

      expect(container.querySelector(closed)).toBeNull();
    },
  );

  it.each(["title", "body"] as const)(
    "waits for a pending %s save before reopening both edits on failure",
    async (field) => {
      const first = editPR(field);
      await fireEvent.click(first.container.querySelector(`.edit-${field}-btn`)!);
      await fireEvent.input(first.editor(), { target: { value: "Mine" } });
      first.typeElsewhere("Theirs");
      await first.save();
      first.unmount();

      const next = editPR(field);
      const pendingEditor = next.editor();
      first.fail();
      expect(pendingEditor).toBeNull();
      const expected = field === "title" ? "Mine Theirs" : "Mine\nTheirs";
      await waitFor(() => expect(next.editor().value).toBe(expected));
    },
  );

  it.each(["title", "body"] as const)(
    "reopens the other tab's %s after returning to a pending save that succeeds",
    async (field) => {
      const first = editPR(field);
      await fireEvent.click(first.container.querySelector(`.edit-${field}-btn`)!);
      await fireEvent.input(first.editor(), { target: { value: "Mine" } });
      first.typeElsewhere("Theirs");
      await first.save();
      first.unmount();

      const next = editPR(field);
      expect(next.editor()).toBeNull();
      first.succeed();

      await waitFor(() => expect(next.editor()?.value).toBe("Theirs"));
    },
  );

  it.each(["title", "body"] as const)("shows both %s edits in the open editor", async (field) => {
    const { container, editor, save, fail, typeElsewhere } = editPR(field);

    await fireEvent.click(container.querySelector(`.edit-${field}-btn`)!);
    await fireEvent.input(editor(), { target: { value: "Mine" } });
    // The other tab typed last, so the shared draft holds its text when this tab saves.
    typeElsewhere("Theirs");
    await save();
    typeElsewhere("Theirs, extended");
    fail();

    // The one-line title box joins the edits with a space.
    const expected = field === "title" ? "Mine Theirs, extended" : "Mine\nTheirs, extended";
    await waitFor(() => expect(editor().value).toBe(expected));
  });

  it("warns about a description joined with text typed against another one", async () => {
    const { container, editor, sent, save, fail, typeElsewhere } = editPR("body");
    await fireEvent.click(container.querySelector(".edit-body-btn")!);
    await fireEvent.input(editor(), { target: { value: "Mine" } });
    typeElsewhere("Theirs", "An older description");
    await save();
    fail();

    await waitFor(() => expect(editor().value).toBe("Mine\nTheirs"));
    expect(screen.getByText("The description changed since you started editing.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Show latest" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Save mine anyway" })).toBeTruthy();
    expect(screen.getByRole<HTMLButtonElement>("button", { name: "Save" }).disabled).toBe(true);
    await fireEvent.click(screen.getByRole("button", { name: "Show latest" }));
    await save();
    // Show latest lets the joined text replace the description it showed.
    expect(sent).toEqual([
      { body: "Mine", expected_body: "" },
      { body: "Mine\nTheirs", expected_body: "" },
    ]);
  });
});
