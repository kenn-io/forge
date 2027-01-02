import { startTestTelemetry } from "../../testing/telemetry.js";
import { makeStartupSnapshot } from "../../../test/startupSnapshot.js";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Effect } from "effect";
import type { ComponentProps } from "svelte";
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vite-plus/test";
import { makeAppRuntime, type OwnedAppRuntime } from "../../app/runtime.js";
import type { GeneratedClient } from "../../api/generated-api.js";
import type { IssueDetail, Label, QuickAction } from "../../api/types.js";
import type { MutationCallbacks } from "../../stores/ordered-mutations.js";
import { NAVIGATE_KEY, STORES_KEY } from "../../context.js";
import { createDetailActivityViewStore } from "../../stores/detail-activity-view.svelte.js";
import { createIssuesStore } from "../../stores/issues.svelte.js";
import { makeTestAppRuntime } from "../../testing/effect-layers.js";
import { dismissFlash, getFlashes } from "../../stores/flash.svelte.js";
import {
  discardWorkspaceLaunch,
  nextWorkspaceLifecycleTick,
  resetWorkspaceCreatePendingForTest,
} from "../../stores/workspace-create-pending.svelte.js";
import type { InlineWorkspaceController, WorkspaceItemIdentity } from "../../workspace-inline.js";
import { openLabelPickerFor } from "./labelPickerCommand.js";
import { createTestController } from "../workspace/inlineWorkspaceTestController.svelte.js";
import { getInlineWorkspaceController, resetWorkspaceHostForTest } from "../../stores/workspace-host.svelte.js";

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
afterEach(resetWorkspaceCreatePendingForTest);

// Create Workspace waits until the page has looked for the item's workspace on
// other machines.
async function waitForWorkspaceLookup(): Promise<void> {
  await waitFor(() =>
    expect((screen.getAllByRole("button", { name: "Create Workspace" })[0] as HTMLButtonElement).disabled).toBe(false),
  );
}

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

import IssueDetailComponent from "./IssueDetail.svelte";
import IssueDetailTestHarness from "./IssueDetailTestHarness.svelte";
import { getCommentDraftKey, setCommentDraft } from "./comment-drafts.svelte.js";
import { makeGeneratedClient } from "../../testing/generated-client.js";
import { repositoryKeyFromWire } from "../../api/repository-key.js";
import { providerCapabilities, repoOperations } from "../../testing/api-fixtures.js";

let issueRuntime: OwnedAppRuntime | null = null;

afterEach(async () => {
  if (issueRuntime === null) return;
  await Effect.runPromise(issueRuntime.disposeEffect);
  issueRuntime = null;
});

const capabilities = providerCapabilities({
  read_repositories: true,
  read_merge_requests: true,
  read_issues: true,
  read_comments: true,
  read_releases: true,
  read_ci: true,
  read_labels: false,
  comment_mutation: false,
  state_mutation: true,
  merge_mutation: false,
  review_mutation: false,
  workflow_approval: false,
  ready_for_review: false,
  draft_mutation: false,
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
});

function issueDetail(): IssueDetail {
  return {
    detail_loaded: true,
    detail_fetched_at: "2026-05-01T12:05:00Z",
    platform_host: "github.com",
    repo_owner: "acme",
    repo_name: "widget",
    repo: {
      capabilities,
      provider: "github",
      platform_host: "github.com",
      platform_repo_id: 1001,
      owner: "acme",
      name: "widget",
      repo_path: "acme/widget",
    },
    issue: {
      ID: 1,
      RepoID: 1,
      PlatformID: 100,
      PlatformExternalID: "ISSUE_1",
      Number: 7,
      URL: "https://github.com/acme/widget/issues/7",
      Title: "Track compact issue activity",
      Author: "octocat",
      Body: "",
      State: "open",
      CommentCount: 1,
      CreatedAt: "2026-05-01T11:00:00Z",
      UpdatedAt: "2026-05-01T12:00:00Z",
      LastActivityAt: "2026-05-01T12:00:00Z",
      ClosedAt: null,
      DetailFetchedAt: "2026-05-01T12:05:00Z",
      Starred: false,
      labels: [],
      assignees: [],
    },
    events: [
      {
        ID: 20,
        IssueID: 1,
        PlatformID: 20,
        PlatformExternalID: "",
        EventType: "issue_comment",
        Author: "alice",
        Summary: "",
        Body: "Issue **activity** preview",
        MetadataJSON: "",
        CreatedAt: "2026-05-01T12:01:00Z",
        DedupeKey: "issue-comment-20",
        DirectURL: "",
        ThreadID: null,
      },
    ],
  };
}

function renderIssueDetail(
  detail: IssueDetail,
  deleteIssueComment = vi.fn(
    (_owner: string, _name: string, _number: number, _commentID: number, callbacks: MutationCallbacks): void => {
      callbacks.onSuccess?.();
      callbacks.onSettled?.();
    },
  ),
  options: {
    staleRefreshing?: boolean;
    defaultExecutionTarget?: string;
    detailLoading?: boolean;
    detailFromCache?: boolean;
    detailSyncing?: boolean;
    deferRefresh?: boolean;
    refreshFailure?: string;
    detailError?: string;
    detailMissing?: boolean;
    inlineWorkspace?: InlineWorkspaceController | null;
    onOpenWorkspace?: (workspaceId: string, hostKey?: string) => void;
    runtimeClient?: GeneratedClient;
    quickActions?: QuickAction[];
    detailProps?: Partial<ComponentProps<typeof IssueDetailComponent>>;
    notTracked?: boolean;
    keepDetailWhenNotTracked?: boolean;
  } = {},
  apiClient: { GET: ReturnType<typeof vi.fn>; POST: ReturnType<typeof vi.fn> } = {
    GET: vi.fn(),
    POST: vi.fn(),
  },
) {
  let envelopeTick = 0;
  let pendingRefreshCallbacks: MutationCallbacks | null = null;
  const issuesStore = {
    loadIssueDetail: vi.fn(),
    endIssueVisit: vi.fn(),
    startIssueDetailPolling: vi.fn(),
    stopIssueDetailPolling: vi.fn(),
    getIssueDetail: () =>
      (options.notTracked && !options.keepDetailWhenNotTracked) || options.detailMissing ? null : detail,
    isIssueDetailNotTracked: () => options.notTracked ?? false,
    getIssueDetailEnvelopeTick: () => envelopeTick,
    isIssueDetailFromCache: () => options.detailFromCache ?? false,
    isIssueDetailLoading: () => options.detailLoading ?? false,
    getIssueDetailError: () => (options.notTracked ? "acme/widget isn't in Forge yet." : (options.detailError ?? null)),
    isIssueStaleRefreshing: () => options.staleRefreshing ?? false,
    isIssueDetailSyncing: () => options.detailSyncing ?? false,
    getIssueDetailLoaded: () => true,
    syncIssueDetailNow: vi.fn(
      (_owner: string, _name: string, _number: number, _identity: unknown, callbacks: MutationCallbacks) => {
        if (options.deferRefresh) {
          options.detailSyncing = true;
          pendingRefreshCallbacks = callbacks;
          return;
        }
        if (options.refreshFailure) callbacks.onFailure?.(options.refreshFailure);
        else callbacks.onSuccess?.();
        callbacks.onSettled?.();
      },
    ),
    loadIssues: vi.fn(),
    toggleIssueStar: vi.fn(),
    setIssueState: vi.fn(),
    editIssueComment: vi.fn(),
    submitIssueComment: vi.fn(),
    deleteIssueComment,
    setIssueLabels: vi.fn(),
    setIssueAssignees: vi.fn(),
    saveIssueBodyInBackground: vi.fn(),
    setLocalIssueBody: vi.fn(),
  };
  const navigate = vi.fn();

  const runtime =
    issueRuntime ?? makeTestAppRuntime(options.runtimeClient ?? (apiClient as unknown as GeneratedClient));
  issueRuntime = runtime;
  let detailProps: ComponentProps<typeof IssueDetailComponent> = {
    owner: "acme",
    name: "widget",
    number: detail.issue.Number,
    provider: "github",
    platformHost: "github.com",
    repoPath: "acme/widget",
    inlineWorkspace: options.inlineWorkspace ?? null,
    onOpenWorkspace: options.onOpenWorkspace,
    ...options.detailProps,
  };
  const result = render(IssueDetailTestHarness, {
    props: {
      runtime,
      detailProps,
    },
    context: new Map<symbol, unknown>([
      [
        STORES_KEY,
        {
          issues: issuesStore,
          activity: { loadActivity: vi.fn() },
          detailActivityView: createDetailActivityViewStore(),
          events: { subscribeWorkspaceEvents: () => () => undefined },
          sync: { refreshSyncStatus: vi.fn() },
          settings: {
            setConfiguredRepos: vi.fn(),
            getWorkspaceSettings: () => ({ default_execution_target: options.defaultExecutionTarget ?? "" }),
            getLaunchTargets: () => launchTargets,
            getQuickActions: () => options.quickActions ?? [],
            getDetailSettings: () => ({ initial_timeline_entry_limit: 250 }),
          },
        },
      ],
      [NAVIGATE_KEY, navigate],
    ]),
  });
  return {
    ...result,
    rerender: (next: Partial<ComponentProps<typeof IssueDetailComponent>>) => {
      detailProps = { ...detailProps, ...next };
      return result.rerender({ runtime, detailProps });
    },
    deleteIssueComment,
    issuesStore,
    navigate,
    settleRefresh: () => {
      options.detailSyncing = false;
      pendingRefreshCallbacks?.onSuccess?.();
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

describe("IssueDetail activity view", () => {
  it.each(["issue", "pr"] as const)("opens the resolved %s after Add", async (itemType) => {
    const added = {
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      name: "widget",
      repo_path: "acme/widget",
    };
    const client = makeGeneratedClient({
      RepositoriesService: {
        bulkAddRepos: (async () => ({ repos: [added], added: [added] })) as never,
        resolveRepoItem: (async () => ({ number: 7, item_type: itemType, repo_tracked: true })) as never,
      },
    });
    const { issuesStore, navigate } = renderIssueDetail(issueDetail(), undefined, {
      notTracked: true,
      runtimeClient: client,
    });
    const loadsBefore = issuesStore.loadIssueDetail.mock.calls.length;

    await fireEvent.click(await screen.findByRole("button", { name: "Add acme/widget" }));

    if (itemType === "issue") {
      await waitFor(() => expect(issuesStore.loadIssueDetail).toHaveBeenCalledTimes(loadsBefore + 1));
      expect(issuesStore.loadIssueDetail).toHaveBeenLastCalledWith(
        "acme",
        "widget",
        7,
        expect.objectContaining({ provider: "github", repoPath: "acme/widget" }),
      );
      expect(navigate).not.toHaveBeenCalled();
    } else {
      await waitFor(() => expect(navigate).toHaveBeenCalledWith("/pulls/github/acme/widget/7"));
      expect(issuesStore.loadIssueDetail).toHaveBeenCalledTimes(loadsBefore);
    }
  });

  it.each([false, true])(
    "offers Retry for an untracked repository with previously loaded content: %s",
    async (showingDetail) => {
      const { issuesStore } = renderIssueDetail(issueDetail(), undefined, {
        notTracked: true,
        keepDetailWhenNotTracked: showingDetail,
      });
      await screen.findByRole("button", { name: "Add acme/widget" });
      if (showingDetail) {
        expect(screen.getByTestId("detail-load-error").textContent).toContain("Showing previously loaded content");
      }
      const loads = issuesStore.loadIssueDetail.mock.calls.length;

      await fireEvent.click(screen.getByRole("button", { name: "Retry" }));

      await waitFor(() => expect(issuesStore.loadIssueDetail.mock.calls.length).toBeGreaterThan(loads));
    },
  );

  it.each([false, true])("allows a cached issue draft only for the selected item (mismatch=%s)", async (mismatch) => {
    const detail = issueDetail();
    detail.repo.capabilities = { ...detail.repo.capabilities, comment_mutation: true };
    detail.repo.operations = repoOperations({ add_comment: { available: true } });
    const number = detail.issue.Number + (mismatch ? 1 : 0);
    const draftKey = getCommentDraftKey("issue", {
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
    const { container, issuesStore } = renderIssueDetail(detail, undefined, {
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
    expect(issuesStore.submitIssueComment).not.toHaveBeenCalled();
  });

  beforeEach(() => {
    localStorage.clear();
  });

  afterEach(() => {
    cleanup();
    for (const item of getFlashes()) dismissFlash(item.id);
  });

  it("offers compact activity rows from the shared View menu without PR filters", async () => {
    const { container } = renderIssueDetail(issueDetail());

    await fireEvent.click(screen.getByRole("button", { name: /view/i }));

    expect(screen.getByRole("button", { name: /normal/i })).toBeTruthy();
    expect(screen.getByRole("button", { name: /compact/i })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /messages/i })).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: /compact/i }));

    expect(localStorage.getItem("kenn-forge-detail-activity-view")).toBe("compact");
    expect(container.querySelectorAll(".event-card--compact-row")).toHaveLength(1);
    expect(container.textContent).toContain("Issue activity preview");
  });

  it("refreshes the whole selected issue from the Activity header", async () => {
    const { issuesStore } = renderIssueDetail(issueDetail());

    await fireEvent.click(screen.getByRole("button", { name: "Refresh detail" }));

    expect(issuesStore.syncIssueDetailNow).toHaveBeenCalledWith(
      "acme",
      "widget",
      7,
      {
        provider: "github",
        platformHost: "github.com",
        repoPath: "acme/widget",
      },
      expect.objectContaining({ onFailure: expect.any(Function) }),
    );
  });

  it("tracks manual refresh progress separately and reports issue sync failures", async () => {
    renderIssueDetail(issueDetail(), undefined, { refreshFailure: "provider unavailable" });

    await fireEvent.click(screen.getByRole("button", { name: "Refresh detail" }));
    expect(getFlashes()).toEqual([expect.objectContaining({ message: "provider unavailable", tone: "danger" })]);

    cleanup();
    const { settleRefresh } = renderIssueDetail(issueDetail(), undefined, { deferRefresh: true });
    await fireEvent.click(screen.getByRole("button", { name: "Refresh detail" }));
    expect((screen.getByRole("button", { name: "Refresh detail" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByLabelText("Refreshing detail")).toBeTruthy();
    expect(document.querySelector(".sync-indicator")).toBeNull();

    settleRefresh();
    await waitFor(() => {
      expect((screen.getByRole("button", { name: "Refresh detail" }) as HTMLButtonElement).disabled).toBe(false);
    });
  });

  it("does not present a background issue sync as a manual refresh", () => {
    renderIssueDetail(issueDetail(), undefined, { detailSyncing: true });

    expect((screen.getByRole("button", { name: "Refresh detail" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.queryByLabelText("Refreshing detail")).toBeNull();
    expect(document.querySelector(".sync-indicator")?.textContent).toContain("Syncing");
  });

  it("blocks manual refresh while issue detail navigation is loading or stale", async () => {
    const loading = renderIssueDetail(issueDetail(), undefined, { detailLoading: true });
    const loadingButton = screen.getByRole("button", { name: "Refresh detail" });

    expect((loadingButton as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.click(loadingButton);
    expect(loading.issuesStore.syncIssueDetailNow).not.toHaveBeenCalled();

    cleanup();
    const navigating = renderIssueDetail(issueDetail());
    await navigating.rerender({ number: 8 });
    const staleButton = screen.getByRole("button", { name: "Refresh detail" });

    expect((staleButton as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.click(staleButton);
    expect(navigating.issuesStore.syncIssueDetailNow).not.toHaveBeenCalled();
  });

  it.each([
    ["with nothing loaded", true],
    ["over previously loaded content", false],
  ])("Retry reloads a failed issue detail %s", async (_state, detailMissing) => {
    const { issuesStore } = renderIssueDetail(issueDetail(), undefined, {
      detailError: "GitHub unavailable",
      detailMissing,
    });
    issuesStore.loadIssueDetail.mockClear();

    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));

    expect(issuesStore.loadIssueDetail).toHaveBeenCalledExactlyOnceWith(
      "acme",
      "widget",
      7,
      expect.objectContaining({ provider: "github", platformHost: "github.com", repoPath: "acme/widget" }),
    );
  });

  it("does not reload issue detail when repositoryKey hydrates for the same repository, but reloads on replacement", async () => {
    const detail = issueDetail();
    const loadedKey = repositoryKeyFromWire(detail.repo);
    expect(loadedKey).toBeDefined();

    const { rerender, issuesStore } = renderIssueDetail(detail, undefined, {
      detailProps: { repositoryKey: undefined },
    });
    expect(issuesStore.loadIssueDetail).toHaveBeenCalledTimes(1);

    await rerender({ repositoryKey: loadedKey });
    expect(issuesStore.loadIssueDetail).toHaveBeenCalledTimes(1);

    await rerender({ repositoryKey: { kind: "id", id: 7999 } });
    expect(issuesStore.loadIssueDetail).toHaveBeenCalledTimes(2);
  });

  it("drops pending manual refresh UI and late failures after an issue reroute", async () => {
    const { failRefresh, rerender } = renderIssueDetail(issueDetail(), undefined, { deferRefresh: true });
    await fireEvent.click(screen.getByRole("button", { name: "Refresh detail" }));
    expect(screen.getByLabelText("Refreshing detail")).toBeTruthy();

    await rerender({ number: 8 });

    await waitFor(() => expect(screen.queryByLabelText("Refreshing detail")).toBeNull());

    failRefresh("old issue failed");
    expect(getFlashes()).toHaveLength(0);
  });

  it("ends the visit and drops a manual refresh failure on unmount", async () => {
    const { failRefresh, unmount, issuesStore } = renderIssueDetail(issueDetail(), undefined, { deferRefresh: true });
    await fireEvent.click(screen.getByRole("button", { name: "Refresh detail" }));

    unmount();
    expect(issuesStore.endIssueVisit).toHaveBeenCalledOnce();
    failRefresh("unmounted issue failed");

    expect(getFlashes()).toHaveLength(0);
  });

  it("keeps a pending issue refresh across an equivalent route alias", async () => {
    const { failRefresh, rerender } = renderIssueDetail(issueDetail(), undefined, { deferRefresh: true });
    await fireEvent.click(screen.getByRole("button", { name: "Refresh detail" }));

    await rerender({ provider: "gh", platformHost: undefined });

    expect(screen.getByLabelText("Refreshing detail")).toBeTruthy();
    failRefresh("current issue failed");
    expect(getFlashes()).toEqual([expect.objectContaining({ message: "current issue failed" })]);
  });

  it("preserves a real issue-store refresh across an equivalent route alias", async () => {
    const cached = issueDetail();
    cached.issue.Title = "Cached issue detail";
    const fresh = issueDetail();
    fresh.issue.Title = "Fresh issue detail";
    const syncResponse = Promise.withResolvers<{ data: IssueDetail; error: undefined }>();
    const get = vi.fn(async (path: string) =>
      path === "/snapshot" ? { data: {}, error: undefined } : { data: cached, error: undefined },
    );
    // The page also looks for the issue's workspace on other machines.
    const detailReads = () => get.mock.calls.filter(([path]) => path !== "/snapshot");
    const post = vi.fn(() => syncResponse.promise);
    issueRuntime = makeTestAppRuntime({ GET: get, POST: post } as unknown as GeneratedClient);
    const issuesStore = createIssuesStore({ runtime: issueRuntime });
    let detailProps: ComponentProps<typeof IssueDetailComponent> = {
      owner: "acme",
      name: "widget",
      number: 7,
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
      autoSync: false,
    };
    const rendered = render(IssueDetailTestHarness, {
      props: { runtime: issueRuntime, detailProps },
      context: new Map<symbol, unknown>([
        [
          STORES_KEY,
          {
            issues: issuesStore,
            activity: { loadActivity: vi.fn() },
            detailActivityView: createDetailActivityViewStore(),
            events: { subscribeWorkspaceEvents: () => () => undefined },
            settings: {
              getWorkspaceSettings: () => ({ default_execution_target: "" }),
              getLaunchTargets: () => launchTargets,
              getQuickActions: () => [],
              getDetailSettings: () => ({ initial_timeline_entry_limit: 250 }),
            },
          },
        ],
        [NAVIGATE_KEY, vi.fn()],
      ]),
    });
    await waitFor(() => expect(detailReads()).toHaveLength(1));
    await waitFor(() => expect(issuesStore.isIssueDetailLoading()).toBe(false));

    await fireEvent.click(screen.getByRole("button", { name: "Refresh detail" }));
    await waitFor(() => expect(issuesStore.isIssueDetailSyncing()).toBe(true));
    detailProps = { ...detailProps, provider: "gh", platformHost: undefined };
    await rendered.rerender({ runtime: issueRuntime, detailProps });
    syncResponse.resolve({ data: fresh, error: undefined });

    await waitFor(() => expect(screen.queryByLabelText("Refreshing detail")).toBeNull());
    expect(detailReads()).toHaveLength(1);
    expect(issuesStore.getIssueDetail()?.issue.Title).toBe("Fresh issue detail");
  });

  it("explains that creating a workspace enables agent sessions", async () => {
    renderIssueDetail(issueDetail());
    await waitForWorkspaceLookup();

    const button = screen.getByRole("button", { name: "Create Workspace" });
    expect(button.getAttribute("aria-describedby")).toBe("issue-create-workspace-description");
    expect(button.getAttribute("title")).toContain("issue worktree");
    expect(button.getAttribute("title")).toContain("launch agents");
    expect(button.getAttribute("title")).toContain("shells");
    expect(document.getElementById("issue-create-workspace-description")?.textContent).toContain(
      button.getAttribute("title"),
    );
  });

  it("places all issue actions before the description", () => {
    const detail = issueDetail();
    detail.issue.Body = "Action placement marker";

    renderIssueDetail(detail);

    const description = screen.getByText("Description");
    for (const action of [
      screen.getByRole("button", { name: "Create Workspace" }),
      screen.getByRole("button", { name: "Close issue" }),
    ]) {
      expect(action.compareDocumentPosition(description) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    }
  });

  it("renders every issue action inside one kit action grid at the grid's size", () => {
    renderIssueDetail(issueDetail());

    const grid = screen.getByRole("group", { name: "Issue actions" });
    expect(grid.classList.contains("kit-adaptive-action-grid")).toBe(true);

    // The grid owns control geometry through its item context. A button that
    // asks for its own size (the old size="sm" row, the split button's pinned
    // height) opts out of that and renders taller or shorter than its
    // neighbours, which is the misalignment this row shipped with.
    for (const name of ["Create Workspace", "Create Workspace options", "Close issue"]) {
      const button = screen.getByRole("button", { name });
      expect(grid.contains(button)).toBe(true);
      expect(button.classList.contains("kit-button--md")).toBe(true);
    }
  });

  it("labels an active stale-detail refresh", () => {
    renderIssueDetail(issueDetail(), undefined, { staleRefreshing: true });

    expect(screen.getByLabelText("Refreshing issue details")).toBeTruthy();
    expect(screen.getByText("Refreshing...")).toBeTruthy();
  });

  it("deletes an ordinary issue comment through the issues store", async () => {
    const detail = issueDetail();
    detail.repo.capabilities.comment_mutation = true;
    detail.repo.operations = repoOperations({
      delete_comment: { available: true },
    });
    const { deleteIssueComment } = renderIssueDetail(detail);

    await fireEvent.click(screen.getByRole("button", { name: "Delete comment" }));
    await fireEvent.click(screen.getByRole("button", { name: "Delete" }));

    await waitFor(() => {
      expect(deleteIssueComment).toHaveBeenCalledWith(
        "acme",
        "widget",
        7,
        20,
        expect.objectContaining({
          onSuccess: expect.any(Function),
          onFailure: expect.any(Function),
          onSettled: expect.any(Function),
        }),
      );
      expect(screen.queryByRole("dialog", { name: "Delete comment?" })).toBeNull();
    });
  });

  it("hides issue comment deletion when the operation is unavailable", () => {
    const detail = issueDetail();
    detail.repo.capabilities.comment_mutation = true;
    detail.repo.operations = repoOperations({
      delete_comment: {
        available: false,
        code: "missing_write_credential",
        unavailable_reason: "No user credential for writes on github.com",
      },
    });

    renderIssueDetail(detail);

    expect(screen.queryByRole("button", { name: "Delete comment" })).toBeNull();
  });

  it("offers a GitHub token when github.com has no write credential", async () => {
    const detail = issueDetail();
    detail.repo.capabilities.comment_mutation = true;
    detail.repo.operations = repoOperations({
      add_comment: {
        available: false,
        code: "missing_write_credential",
        unavailable_reason: "No user credential for writes on github.com",
      },
    });

    renderIssueDetail(
      detail,
      undefined,
      {},
      { GET: vi.fn(async () => ({ data: makeStartupSnapshot() })), POST: vi.fn() },
    );

    expect(await screen.findByRole("button", { name: "Add a GitHub token" })).toBeTruthy();
    expect(screen.queryByText("No user credential for writes on github.com")).toBeNull();
  });
});

describe("IssueDetail inline workspace handoff", () => {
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
    number: 7,
    itemType: "issue",
  };

  it.each([
    ["github.com", true, ""],
    ["github.com", false, "Devbox is in maintenance"],
    ["github.example.com", true, "Devboxes currently support only github.com"],
  ])("checks the saved devbox before creating from %s (workspaceWrite=%s)", async (platformHost, available, reason) => {
    const detail = issueDetail();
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
    renderIssueDetail(
      detail,
      undefined,
      {
        defaultExecutionTarget: "devbox:compute-a",
        detailProps: { platformHost },
      },
      apiClient,
    );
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
          expect.objectContaining({
            params: { path: { connection_id: "compute-a" } },
            body: expect.objectContaining({ platform_repo_id: 1001 }),
          }),
        ),
      );
    }
    snapshot.resolve({ data: { hosts: [] } });
  });

  it("opens a quick action's workspace on the saved devbox beside the issue", async () => {
    const controller = createTestController("split");
    const apiClient = {
      GET: vi.fn().mockResolvedValue({
        data: {
          hosts: [
            {
              configKey: "devbox:compute-a",
              kind: "devbox",
              name: "compute-a",
              operationAvailability: { workspaceWrite: { available: true } },
            },
          ],
        },
      }),
      POST: vi.fn(async (path: string) =>
        path === "/devboxes/{connection_id}/workspaces"
          ? { data: { id: "ws-devbox", status: "provisioning" } }
          : { data: { session: { key: "runtime-1" }, initial_message: { state: "delivered" } } },
      ),
    };
    const { navigate } = renderIssueDetail(
      issueDetail(),
      undefined,
      {
        defaultExecutionTarget: "devbox:compute-a",
        inlineWorkspace: controller,
        quickActions: [{ label: "Triage", agent: "codex", prompt: "Triage this issue" }],
      },
      apiClient,
    );
    const create = screen.getAllByRole("button", { name: "Create Workspace" })[0] as HTMLButtonElement;
    await waitFor(() => expect(create.disabled).toBe(false));

    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    await fireEvent.click(screen.getByRole("menuitem", { name: /Triage/ }));

    await waitFor(() =>
      expect(apiClient.POST).toHaveBeenCalledWith(
        "/devboxes/{connection_id}/workspaces/{id}/runtime/agent-handoffs",
        expect.objectContaining({
          params: { path: { connection_id: "compute-a", id: "ws-devbox" } },
          body: expect.objectContaining({ target_key: "codex", message: "Triage this issue" }),
        }),
      ),
    );
    expect(controller.recordCreated).toHaveBeenCalledWith(identity, {
      id: "ws-devbox",
      status: "provisioning",
      hostKey: "devbox:compute-a",
      hostLabel: "compute-a (devbox)",
    });
    expect(navigate).not.toHaveBeenCalled();
  });

  it("launches in a linked remote workspace, and asks its machine again when its setup failed since", async () => {
    // The link still says ready; only the devbox knows its setup failed since.
    const controller = {
      ...createTestController("split"),
      effectiveWorkspaceRef: () => ({ id: "ws-devbox", status: "ready", hostKey: "devbox:compute-a" }),
    };
    const posts: string[] = [];
    const apiClient = {
      GET: vi.fn().mockResolvedValue({ data: { hosts: [] } }),
      POST: vi.fn(async (path: string) => {
        posts.push(path);
        if (path === "/devboxes/{connection_id}/workspaces") {
          return { data: { id: "ws-devbox", status: "error", reused: true } };
        }
        if (path === "/devboxes/{connection_id}/workspaces/{id}/retry") return { data: { id: "ws-devbox" } };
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
    const { navigate } = renderIssueDetail(
      issueDetail(),
      undefined,
      {
        inlineWorkspace: controller,
        quickActions: [{ label: "Triage", agent: "codex", prompt: "Triage this issue" }],
      },
      apiClient,
    );

    await fireEvent.click(await screen.findByRole("button", { name: "Quick actions" }));
    await fireEvent.click(screen.getByRole("menuitem", { name: /Triage/ }));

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
    renderIssueDetail(issueDetail(), undefined, { defaultExecutionTarget: "devbox:compute-a" }, apiClient);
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

  function deferredWorkspaceApiClient() {
    let resolvePost!: (value: { data?: { id: string; status: string; created?: boolean } }) => void;
    const postPromise = new Promise<{ data?: { id: string; status: string; created?: boolean } }>((resolve) => {
      resolvePost = resolve;
    });
    const apiClient = {
      GET: vi.fn(),
      POST: vi.fn(async () => postPromise),
    };
    return { apiClient, resolvePost };
  }

  function workspaceBranchConflict(existingBranch = "kenn-forge/issue-7-original-title", existingDirectory = false) {
    return {
      type: "urn:kenn-forge:error:issue-workspace-branch-conflict",
      title: "Issue workspace branch conflict",
      detail: "A local branch with the requested name already exists.",
      details: { existingDirectory },
      errors: [
        {
          message: "Requested branch already exists",
          location: "body.git_head_ref",
          value: existingBranch,
        },
        {
          message: "Suggested alternative branch name",
          location: "body.suggested_git_head_ref",
          value: `${existingBranch}-2`,
        },
      ],
    };
  }

  it.each([
    ["github.com", "/issues/{provider}/{owner}/{name}/{number}/workspace"],
    ["github.example.com", "/host/{platform_host}/issues/{provider}/{owner}/{name}/{number}/workspace"],
  ])("creates an issue workspace through the app runtime on %s", async (platformHost, path) => {
    const controller = createTestController("split");
    const { apiClient: runtimeClient, resolvePost } = deferredWorkspaceApiClient();
    const contextClient = {
      GET: vi.fn(),
      POST: vi.fn(async () => ({ error: { title: "legacy client used" } })),
    };
    const detail = issueDetail();
    detail.platform_host = platformHost;
    Object.assign(detail.repo, { Host: platformHost, PlatformHost: platformHost, platform_host: platformHost });
    renderIssueDetail(
      detail,
      undefined,
      {
        inlineWorkspace: controller,
        runtimeClient: runtimeClient as unknown as GeneratedClient,
        detailProps: { platformHost },
      },
      contextClient,
    );

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));
    await waitFor(() =>
      expect(runtimeClient.POST).toHaveBeenCalledWith(
        path,
        expect.objectContaining({ body: expect.objectContaining({ platform_repo_id: 1001 }) }),
      ),
    );
    resolvePost({ data: { id: "ws-runtime", status: "provisioning" } });

    await waitFor(() => expect(controller.recordCreated).toHaveBeenCalled());
    expect(contextClient.POST).not.toHaveBeenCalled();
  });

  it("opens the workspace on a branch already on the server", async () => {
    const controller = createTestController("split");
    const apiClient = {
      GET: vi.fn(),
      POST: vi
        .fn()
        .mockResolvedValueOnce({
          error: { ...workspaceBranchConflict(), details: { ...workspaceBranchConflict().details, remote: true } },
        })
        .mockResolvedValueOnce({ data: { id: "ws-pushed", status: "provisioning" } }),
    };
    renderIssueDetail(issueDetail(), undefined, { inlineWorkspace: controller }, apiClient);

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));
    const usePushedBranch = await screen.findByRole("button", { name: "Use Pushed Branch" });
    expect(screen.getByText("Use the pushed branch")).toBeTruthy();
    expect(
      screen.getByText("Local commits are kept. If pushed changes have diverged, merge or rebase them before pushing."),
    ).toBeTruthy();
    expect(screen.getByText(/has already been pushed\./)).toBeTruthy();
    await fireEvent.click(usePushedBranch);

    await vi.waitFor(() =>
      expect(apiClient.POST.mock.calls[1]?.[1]).toMatchObject({
        body: { git_head_ref: "kenn-forge/issue-7-original-title", reuse_existing_branch: true },
      }),
    );
  });

  it("recovers the expected existing workspace directory", async () => {
    const controller = createTestController("split");
    const conflict = workspaceBranchConflict("kenn-forge/issue-7-original-title", true);
    const apiClient = {
      GET: vi.fn(),
      POST: vi
        .fn()
        .mockResolvedValueOnce({ error: conflict })
        .mockResolvedValueOnce({ data: { id: "ws-recovered", status: "provisioning" } }),
    };
    renderIssueDetail(issueDetail(), undefined, { inlineWorkspace: controller }, apiClient);

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));
    const useExistingDirectory = await screen.findByRole("button", { name: "Use Existing Directory" });
    expect(screen.queryByRole("button", { name: "Use Existing Branch" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Create New Branch" })).toBeNull();
    expect(screen.queryByLabelText("New branch name")).toBeNull();
    await fireEvent.click(useExistingDirectory);

    await vi.waitFor(() =>
      expect(apiClient.POST.mock.calls[1]?.[1]).toMatchObject({
        body: {
          git_head_ref: "kenn-forge/issue-7-original-title",
          reuse_existing_directory: true,
        },
      }),
    );
    await vi.waitFor(() => {
      expect(controller.recordCreated).toHaveBeenCalledWith(identity, {
        id: "ws-recovered",
        status: "provisioning",
      });
    });
  });

  it.each([false, true])("keeps directory recovery errors in the conflict dialog, launch=%s", async (launch) => {
    const telemetry = vi.fn();
    const conflict = workspaceBranchConflict("kenn-forge/issue-7-original-title", true);
    const apiClient = {
      GET: vi.fn(),
      POST: vi
        .fn()
        .mockResolvedValueOnce({ error: conflict })
        .mockResolvedValueOnce({
          error: {
            code: "workspaceDirectoryNotReusable",
            detail: "the expected Kenn Forge worktree directory does not exist",
            details: { reason: "missing" },
          },
        }),
    };
    renderIssueDetail(issueDetail(), undefined, {}, apiClient);
    await waitForWorkspaceLookup();
    await startTestTelemetry(issueRuntime!, (event) => telemetry(event)).ready;

    if (launch) {
      await fireEvent.click(screen.getByRole("button", { name: "Create Workspace options" }));
      await fireEvent.click(screen.getByRole("menuitem", { name: "Codex" }));
    } else await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));
    await fireEvent.click(await screen.findByRole("button", { name: "Use Existing Directory" }));

    expect(await screen.findByRole("dialog", { name: "Existing Workspace Directory" })).toBeTruthy();
    expect(await screen.findByText("the expected Kenn Forge worktree directory does not exist")).toBeTruthy();
    if (!launch) expect(telemetry).not.toHaveBeenCalled();
    else
      await waitFor(() =>
        expect(telemetry).toHaveBeenCalledExactlyOnceWith({
          event: "error_shown",
          properties: { surface: "web", kind: "workspace_opened" },
        }),
      );
  });

  it.each([false, true])("explains when the existing branch is checked out elsewhere, launch=%s", async (launch) => {
    const telemetry = vi.fn();
    const conflict = workspaceBranchConflict();
    const apiClient = {
      GET: vi.fn(),
      POST: vi.fn().mockResolvedValueOnce({ error: conflict }).mockResolvedValueOnce({ error: conflict }),
    };
    renderIssueDetail(issueDetail(), undefined, {}, apiClient);
    await waitForWorkspaceLookup();
    await startTestTelemetry(issueRuntime!, (event) => telemetry(event)).ready;

    if (launch) {
      await fireEvent.click(screen.getByRole("button", { name: "Create Workspace options" }));
      await fireEvent.click(screen.getByRole("menuitem", { name: "Codex" }));
    } else await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));
    await fireEvent.click(await screen.findByRole("button", { name: "Use Existing Branch" }));

    expect(
      await screen.findByText("This branch is checked out in another worktree or clashes with a local branch name."),
    ).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Use Existing Directory" })).toBeNull();
    if (!launch) expect(telemetry).not.toHaveBeenCalled();
    else
      await waitFor(() =>
        expect(telemetry).toHaveBeenCalledExactlyOnceWith({
          event: "error_shown",
          properties: { surface: "web", kind: "workspace_opened" },
        }),
      );
  });

  it("create with inline controller records the override and does not navigate", async () => {
    const controller = createTestController("split");
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    const { issuesStore, navigate } = renderIssueDetail(
      issueDetail(),
      undefined,
      { inlineWorkspace: controller },
      apiClient,
    );

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));
    resolvePost({ data: { id: "ws-new", status: "provisioning" } });

    await vi.waitFor(() => {
      expect(controller.recordCreated).toHaveBeenCalledWith(identity, { id: "ws-new", status: "provisioning" });
    });
    expect(navigate).not.toHaveBeenCalled();
    await vi.waitFor(() => {
      expect(issuesStore.loadIssueDetail).toHaveBeenCalledWith("acme", "widget", 7, {
        provider: "github",
        platformHost: "github.com",
        repoPath: "acme/widget",
      });
    });
  });

  it("records the override when a layout change unmounts the detail mid-create", async () => {
    // Drawer tab and layout changes unmount IssueDetail with the same
    // issue still selected; the successful response must still land its
    // store-level override instead of orphaning the created workspace.
    const controller = createTestController("split");
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    const { issuesStore, navigate, unmount } = renderIssueDetail(
      issueDetail(),
      undefined,
      { inlineWorkspace: controller },
      apiClient,
    );

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));
    const loadCallsBeforeUnmount = issuesStore.loadIssueDetail.mock.calls.length;
    unmount();
    resolvePost({ data: { id: "ws-new", status: "provisioning" } });

    await vi.waitFor(() => {
      expect(controller.recordCreated).toHaveBeenCalledWith(identity, { id: "ws-new", status: "provisioning" });
    });
    expect(navigate).not.toHaveBeenCalled();
    // No refetch from a destroyed component: its frozen identity cannot
    // see that the shared issue store may belong to a new selection.
    expect(issuesStore.loadIssueDetail.mock.calls.length).toBe(loadCallsBeforeUnmount);
  });

  it("an alias-only route re-expression does not discard an in-flight create", async () => {
    // gh vs github and omitted vs concrete default host describe the same
    // issue; such a prop change mid-create must not bump the request
    // generation, or the success would be discarded and the button
    // re-enabled for a duplicate request.
    const controller = createTestController("split");
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    const { rerender } = renderIssueDetail(issueDetail(), undefined, { inlineWorkspace: controller }, apiClient);

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));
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
    const { rerender } = renderIssueDetail(issueDetail(), undefined, { inlineWorkspace: controller }, apiClient);

    await rerender({ provider: "gh", platformHost: undefined });
    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));

    await vi.waitFor(() => expect(apiClient.POST).toHaveBeenCalled());
  });

  it.each(["create", "agent", "quick action"])("reports rejected creation only for launches: %s", async (intent) => {
    const apiClient = {
      GET: vi.fn(),
      POST: vi.fn().mockResolvedValue({ error: { status: 403, title: "Create denied" } }),
    };
    renderIssueDetail(
      issueDetail(),
      undefined,
      { quickActions: [{ label: "Rebase", agent: "codex", prompt: "Rebase this change" }] },
      apiClient,
    );
    await waitForWorkspaceLookup();
    const telemetry = vi.fn();
    await startTestTelemetry(issueRuntime!, (event) => telemetry(event)).ready;
    if (intent === "agent") {
      await fireEvent.click(screen.getAllByRole("button", { name: "Create Workspace options" })[0]!);
      await fireEvent.click(screen.getByRole("menuitem", { name: "Codex" }));
    } else if (intent === "quick action") {
      await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
      await fireEvent.click(screen.getByRole("menuitem", { name: /Rebase/ }));
    } else await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));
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
    const controller = createTestController("split");
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    renderIssueDetail(issueDetail(), undefined, { inlineWorkspace: controller }, apiClient);

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));
    await waitFor(() => expect(apiClient.POST).toHaveBeenCalled());
    resolvePost({ data: { id: "ws-new", status: "creating", created: true } });

    await waitFor(() => expect(controller.recordCreated).toHaveBeenCalled());
    expect(discardWorkspaceLaunch("ws-new", undefined)).toBeNull();
  });

  it("queues the agent selected from Create Workspace options", async () => {
    const controller = createTestController("split");
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    renderIssueDetail(issueDetail(), undefined, { inlineWorkspace: controller }, apiClient);
    await waitForWorkspaceLookup();

    await fireEvent.click(
      screen.getByRole("button", {
        name: "Create Workspace options",
      }),
    );
    await fireEvent.click(screen.getByRole("menuitem", { name: "Codex" }));
    await waitFor(() => expect(apiClient.POST).toHaveBeenCalled());
    resolvePost({ data: { id: "ws-new", status: "creating" } });

    await waitFor(() => expect(controller.recordCreated).toHaveBeenCalled());
    expect(discardWorkspaceLaunch("ws-new", undefined)).toBe("codex");
  });

  it("runs a quick action after creation and keeps it through a branch-conflict retry", async () => {
    const controller = createTestController("split");
    const telemetry = vi.fn();
    const triage = { label: "Triage", agent: "codex", prompt: "/triage-pr\nquestion all assumptions" };
    const posts: Array<{ path: string; options: Record<string, unknown> | undefined }> = [];
    let creates = 0;
    const apiClient = {
      GET: vi.fn(),
      POST: vi.fn(async (path: string, options?: Record<string, unknown>) => {
        posts.push({ path, options });
        if (path.endsWith("/workspace")) {
          creates += 1;
          if (creates === 1) return { error: workspaceBranchConflict() };
          return { data: { id: "ws-existing", status: "ready" } };
        }
        return {
          data: {
            session: { key: "runtime-1", target_key: "codex" },
            initial_message: { state: "delivered", target_key: "codex", message_bytes: 38 },
          },
        };
      }),
    };
    renderIssueDetail(issueDetail(), undefined, { inlineWorkspace: controller, quickActions: [triage] }, apiClient);
    await waitForWorkspaceLookup();
    startTestTelemetry(issueRuntime!, (event) => telemetry(event));

    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    await fireEvent.click(screen.getByRole("menuitem", { name: /Triage/ }));
    await fireEvent.click(await screen.findByRole("button", { name: "Use Existing Branch" }));

    await waitFor(() => expect(posts).toHaveLength(3));
    expect(posts[2]!.path).toBe("/workspaces/{id}/runtime/agent-handoffs");
    expect(posts[2]!.options).toMatchObject({
      params: { path: { id: "ws-existing" } },
      body: { target_key: "codex", message: "/triage-pr\nquestion all assumptions" },
    });
    await waitFor(() => expect(controller.recordCreated).toHaveBeenCalled());
    // The retry succeeded, so the conflict dialog no longer covers the pane.
    await waitFor(() => expect(screen.queryByRole("button", { name: "Use Existing Branch" })).toBeNull());
    await waitFor(() =>
      expect(telemetry).toHaveBeenCalledExactlyOnceWith({
        event: "workspace_opened",
        properties: { item_type: "issue", surface: "web" },
      }),
    );
    expect(discardWorkspaceLaunch("ws-existing", undefined)).toBeNull();
  });

  it("retains the selected agent when reusing an existing branch", async () => {
    const controller = createTestController("split");
    const apiClient = {
      GET: vi.fn(),
      POST: vi
        .fn()
        .mockResolvedValueOnce({ error: workspaceBranchConflict() })
        .mockResolvedValueOnce({ data: { id: "ws-existing", status: "ready" } }),
    };
    renderIssueDetail(issueDetail(), undefined, { inlineWorkspace: controller }, apiClient);
    await waitForWorkspaceLookup();

    await fireEvent.click(
      screen.getByRole("button", {
        name: "Create Workspace options",
      }),
    );
    await fireEvent.click(screen.getByRole("menuitem", { name: "Codex" }));
    await fireEvent.click(
      await screen.findByRole("button", {
        name: "Use Existing Branch",
      }),
    );
    await waitFor(() => expect(apiClient.POST).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(controller.recordCreated).toHaveBeenCalled());
    expect(discardWorkspaceLaunch("ws-existing", undefined)).toBe("codex");
  });

  it("publishes a confirmed creation even after the selection changed", async () => {
    // The workspace exists server-side the moment the response confirms
    // it. Discarding it because the selection moved on would leave the
    // next visit to this issue offering "Create Workspace" again — a
    // duplicate submission. Only presentation (refetch, navigation)
    // stays tied to the live selection.
    const controller = createTestController("split");
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    const { issuesStore, navigate, rerender } = renderIssueDetail(
      issueDetail(),
      undefined,
      { inlineWorkspace: controller },
      apiClient,
    );

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));
    // Navigate to a different issue while the create request is in flight.
    // The route change legitimately triggers its own loadIssueDetail call,
    // so the assertion below checks the call count doesn't grow further
    // once the stale create response lands, not that it's zero.
    await rerender({ number: 8 });
    const loadCallsAfterRerender = issuesStore.loadIssueDetail.mock.calls.length;
    resolvePost({ data: { id: "ws-new", status: "provisioning" } });
    await new Promise((resolve) => setTimeout(resolve, 0));

    expect(controller.recordCreated).toHaveBeenCalledWith(identity, { id: "ws-new", status: "provisioning" });
    expect(issuesStore.loadIssueDetail.mock.calls.length).toBe(loadCallsAfterRerender);
    expect(navigate).not.toHaveBeenCalled();
  });

  it("wires shared workspace creation state into the controller-less action", async () => {
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    const { navigate, rerender, setEnvelopeTick } = renderIssueDetail(issueDetail(), undefined, {}, apiClient);

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));
    await rerender({ number: 8 });
    await rerender({ number: 7 });

    const pendingButton = screen.getByRole("button", { name: "Creating..." });
    expect(pendingButton.hasAttribute("disabled")).toBe(true);
    await fireEvent.click(pendingButton);
    expect(apiClient.POST).toHaveBeenCalledTimes(1);

    resolvePost({ data: { id: "ws-new", status: "provisioning" } });
    await vi.waitFor(() => {
      expect(screen.getByRole("button", { name: "Open Workspace" })).toBeTruthy();
    });
    expect(screen.queryByRole("button", { name: "Create Workspace" })).toBeNull();
    expect(navigate).not.toHaveBeenCalled();

    setEnvelopeTick(nextWorkspaceLifecycleTick());
    await rerender({ number: 8 });
    await rerender({ number: 7 });

    await vi.waitFor(() => {
      expect(screen.getByRole("button", { name: "Create Workspace" })).toBeTruthy();
    });
    expect(screen.queryByRole("button", { name: "Open Workspace" })).toBeNull();
  });
  it("publishes a confirmed creation across a selection round-trip", async () => {
    // A→B→A: returning to the original issue restores an identity that
    // matches the request, but the round-trip bumped the request
    // generation. The confirmed creation must still land its override,
    // or the re-rendered detail shows "Create Workspace" until an
    // unrelated refetch.
    const controller = createTestController("split");
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    const { rerender } = renderIssueDetail(issueDetail(), undefined, { inlineWorkspace: controller }, apiClient);

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));
    await rerender({ number: 8 });
    await rerender({ number: 7 });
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
      GET: vi.fn(),
      POST: vi.fn(async () => postPromise),
    };
    const { rerender } = renderIssueDetail(issueDetail(), undefined, { inlineWorkspace: controller }, apiClient);

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));
    // Navigate to a different issue while the create request is in flight.
    await rerender({ number: 8 });
    resolvePost({ error: { detail: "boom" } });
    await new Promise((resolve) => setTimeout(resolve, 0));

    // A failure toast about an issue the user already left is noise:
    // without the identity guard this would show "boom".
    expect(getFlashes()).toHaveLength(0);
  });

  it("without a controller create navigates to the terminal (today's behavior)", async () => {
    const apiClient = {
      GET: vi.fn(),
      POST: vi.fn(async () => ({ data: { id: "ws-new", status: "provisioning" } })),
    };
    const { navigate } = renderIssueDetail(issueDetail(), undefined, {}, apiClient);

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));

    await vi.waitFor(() => expect(navigate).toHaveBeenCalledWith("/terminal/ws-new"));
  });

  it("opens a created workspace through the host callback when one is provided", async () => {
    const apiClient = {
      GET: vi.fn(),
      POST: vi.fn(async () => ({ data: { id: "ws-new", status: "provisioning" } })),
    };
    const onOpenWorkspace = vi.fn();
    const { navigate } = renderIssueDetail(issueDetail(), undefined, { onOpenWorkspace }, apiClient);

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));

    // Phone-like issue routes hand the host the new workspace; the desktop
    // terminal route is unusable from the phone shell.
    await vi.waitFor(() => expect(onOpenWorkspace).toHaveBeenCalledWith("ws-new"));
    expect(navigate).not.toHaveBeenCalledWith("/terminal/ws-new");
  });

  it("opens a workspace created on another fleet member through the host callback", async () => {
    const buildBNode = "b".repeat(32);
    const apiClient = {
      GET: vi.fn(async () => ({
        data: {
          hosts: [
            {
              configKey: buildBNode,
              kind: "remote",
              name: "build-b",
              operationAvailability: { workspaceWrite: { available: true } },
            },
          ],
        },
      })),
      POST: vi.fn(async () => ({ data: { id: "ws-remote", status: "provisioning" } })),
    };
    const onOpenWorkspace = vi.fn();
    const { navigate } = renderIssueDetail(
      issueDetail(),
      undefined,
      { onOpenWorkspace, defaultExecutionTarget: buildBNode },
      apiClient,
    );

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));

    await vi.waitFor(() => expect(onOpenWorkspace).toHaveBeenCalledWith("ws-remote", buildBNode));
    expect(navigate).not.toHaveBeenCalled();
  });

  it("directs the user to Workspaces when remote workspace deletion failed", async () => {
    const buildBNode = "b".repeat(32);
    const apiClient = {
      GET: vi.fn().mockResolvedValue({
        data: {
          hosts: [
            {
              configKey: buildBNode,
              kind: "remote",
              name: "build-b",
              operationAvailability: { workspaceWrite: { available: true } },
            },
          ],
        },
      }),
      POST: vi.fn().mockResolvedValue({ data: { id: "ws-going", status: "deletion_failed" } }),
    };
    const onOpenWorkspace = vi.fn();
    renderIssueDetail(issueDetail(), undefined, { onOpenWorkspace, defaultExecutionTarget: buildBNode }, apiClient);

    const create = screen.getByRole<HTMLButtonElement>("button", { name: "Create Workspace" });
    await waitFor(() => expect(create.disabled).toBe(false));
    await fireEvent.click(create);

    await waitFor(() =>
      expect(getFlashes()).toEqual([
        expect.objectContaining({
          tone: "warning",
          message: "Workspace deletion on build-b failed. Open Workspaces to retry.",
        }),
      ]),
    );
    expect(onOpenWorkspace).not.toHaveBeenCalled();
  });

  it("opens the workspace another fleet member runs for the issue", async () => {
    const buildBNode = "b".repeat(32);
    const fleetWorkspace = (id: string, number: number) => ({
      id,
      status: "ready",
      fleet_host_key: buildBNode,
      item_type: "issue",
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
      GET: vi.fn(async () => ({
        data: { hosts: [], workspaces: [fleetWorkspace("ws-other-issue", 8), fleetWorkspace("ws-remote", 7)] },
      })),
      POST: vi.fn(),
    };
    const onOpenWorkspace = vi.fn();
    renderIssueDetail(issueDetail(), undefined, { onOpenWorkspace }, apiClient);

    await fireEvent.click(await screen.findByRole("button", { name: "Open Workspace" }));
    expect(onOpenWorkspace).toHaveBeenCalledWith("ws-remote", buildBNode);
    expect(apiClient.POST).not.toHaveBeenCalled();
  });

  it("lets the surface beside the issue claim the workspace another fleet member runs", async () => {
    resetWorkspaceHostForTest();
    onTestFinished(resetWorkspaceHostForTest);
    const buildBNode = "b".repeat(32);
    const apiClient = {
      GET: vi.fn(async () => ({
        data: {
          hosts: [],
          workspaces: [
            {
              id: "ws-remote",
              status: "ready",
              fleet_host_key: buildBNode,
              item_type: "issue",
              item_number: 7,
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
      POST: vi.fn(),
    };
    const controller = getInlineWorkspaceController("issues");
    const identity: WorkspaceItemIdentity = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
      number: 7,
      itemType: "issue",
    };
    // A fresh page: this machine has no workspace for the issue and nothing
    // was created in this tab.
    renderIssueDetail(issueDetail(), undefined, { inlineWorkspace: controller }, apiClient);

    await screen.findByRole("button", { name: "Focus Terminal" });
    // The surface claims from the controller with the detail's own workspace,
    // which names none here.
    expect(controller.effectiveWorkspaceRef(identity, null)).toMatchObject({ id: "ws-remote", hostKey: buildBNode });
  });

  it("discards a create failure that lands after the component unmounted (no flash)", async () => {
    const controller = createTestController("split");
    let resolvePost!: (value: { error?: { detail?: string } }) => void;
    const postPromise = new Promise<{ error?: { detail?: string } }>((resolve) => {
      resolvePost = resolve;
    });
    const apiClient = {
      GET: vi.fn(),
      POST: vi.fn(async () => postPromise),
    };
    renderIssueDetail(issueDetail(), undefined, { inlineWorkspace: controller }, apiClient);

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));
    cleanup();
    resolvePost({ error: { detail: "boom" } });
    await new Promise((resolve) => setTimeout(resolve, 0));

    expect(getFlashes()).toHaveLength(0);
  });

  it("a late create response cannot navigate after unmount (no controller)", async () => {
    const { apiClient, resolvePost } = deferredWorkspaceApiClient();
    const { navigate } = renderIssueDetail(issueDetail(), undefined, {}, apiClient);

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));
    cleanup();
    resolvePost({ data: { id: "ws-new", status: "provisioning" } });
    await new Promise((resolve) => setTimeout(resolve, 0));

    expect(navigate).not.toHaveBeenCalled();
  });

  it("discards a branch-conflict response that lands after the selection changed", async () => {
    const conflictError = {
      type: "urn:kenn-forge:error:issue-workspace-branch-conflict",
      title: "Issue workspace branch conflict",
      detail: "A local branch with the requested name already exists.",
      errors: [
        { message: "Requested branch already exists", location: "body.git_head_ref", value: "kenn-forge/issue-7" },
        {
          message: "Suggested alternative branch name",
          location: "body.suggested_git_head_ref",
          value: "kenn-forge/issue-7-2",
        },
      ],
    };
    let resolvePost!: (value: { error?: typeof conflictError }) => void;
    const postPromise = new Promise<{ error?: typeof conflictError }>((resolve) => {
      resolvePost = resolve;
    });
    const apiClient = {
      GET: vi.fn(),
      POST: vi.fn(async () => postPromise),
    };
    const controller = createTestController("split");
    const { rerender } = renderIssueDetail(issueDetail(), undefined, { inlineWorkspace: controller }, apiClient);

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace" }));
    // Move to a different issue while the request is in flight, then let
    // the conflict land: the dialog must not pop up over the new issue.
    await rerender({ number: 8 });
    resolvePost({ error: conflictError });
    await new Promise((resolve) => setTimeout(resolve, 0));

    expect(screen.queryByText("Branch Name Conflict")).toBeNull();
  });

  it("open action becomes focus-terminal with a secondary open-in-workspaces", async () => {
    const detail = issueDetail();
    detail.workspace = { id: "ws-1", status: "ready" };
    const controller = createTestController("split");
    // No override recorded: the controller passes the envelope ref through.
    controller.effectiveWorkspaceRef = vi.fn((_identity, envelopeRef) => envelopeRef ?? null);

    const { navigate } = renderIssueDetail(detail, undefined, { inlineWorkspace: controller });

    await fireEvent.click(screen.getByRole("button", { name: "Focus Terminal" }));
    expect(controller.focusTerminal).toHaveBeenCalled();

    await fireEvent.click(screen.getByRole("button", { name: "Open in Workspaces" }));
    expect(controller.openInWorkspaces).toHaveBeenCalledWith({ id: "ws-1", status: "ready" });
    expect(navigate).not.toHaveBeenCalled();
  });

  it("runs quick actions and agent launches in the issue's existing workspace", async () => {
    const detail = issueDetail();
    detail.workspace = { id: "ws-1", status: "ready" };
    const controller = createTestController("split");
    controller.effectiveWorkspaceRef = vi.fn((_identity, envelopeRef) => envelopeRef ?? null);
    const triage = { label: "Triage", agent: "codex", prompt: "triage this issue" };
    const posts: Array<{ path: string; options: Record<string, unknown> | undefined }> = [];
    const apiClient = {
      GET: vi.fn(),
      POST: vi.fn(async (path: string, options?: Record<string, unknown>) => {
        posts.push({ path, options });
        return { data: { session: { key: "runtime-1" }, initial_message: { state: "delivered" } } };
      }),
    };
    renderIssueDetail(detail, undefined, { inlineWorkspace: controller, quickActions: [triage] }, apiClient);

    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    await fireEvent.click(screen.getByRole("menuitem", { name: /Triage/ }));

    await waitFor(() => expect(posts).toHaveLength(1));
    expect(posts[0]).toMatchObject({
      path: "/workspaces/{id}/runtime/agent-handoffs",
      options: { params: { path: { id: "ws-1" } }, body: { target_key: "codex", message: "triage this issue" } },
    });
    expect(controller.revealWorkspace).toHaveBeenCalled();

    await fireEvent.click(screen.getByRole("button", { name: "Launch an agent" }));
    await fireEvent.click(screen.getByRole("menuitem", { name: "Codex" }));
    expect(controller.launchSession).toHaveBeenCalledWith("codex");
    expect(posts).toHaveLength(1);
  });

  it.each(["deleting", "deletion_failed"])(
    "routes an inline %s workspace to recovery instead of opening its runtime",
    async (status) => {
      const detail = issueDetail();
      detail.workspace = { id: "ws-1", status };
      const controller = createTestController("split");
      controller.effectiveWorkspaceRef = vi.fn((_identity, envelopeRef) => envelopeRef ?? null);

      const { navigate } = renderIssueDetail(detail, undefined, { inlineWorkspace: controller });

      await fireEvent.click(screen.getByRole("button", { name: "View in Workspaces" }));
      expect(navigate).toHaveBeenCalledWith("/workspaces");
      expect(controller.openInWorkspaces).not.toHaveBeenCalled();
    },
  );

  it("without a controller open renders a single Open Workspace button that navigates", async () => {
    const detail = issueDetail();
    detail.workspace = { id: "ws-1", status: "ready" };

    const { navigate } = renderIssueDetail(detail);

    expect(screen.queryByRole("button", { name: "Focus Terminal" })).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Open Workspace" }));
    expect(navigate).toHaveBeenCalledWith("/terminal/ws-1");
  });

  it.each(["deleting", "deletion_failed"])(
    "routes a %s workspace to recovery instead of opening its runtime",
    async (status) => {
      const detail = issueDetail();
      detail.workspace = { id: "ws-1", status };

      const { navigate } = renderIssueDetail(detail);

      expect(screen.queryByRole("button", { name: "Create Workspace" })).toBeNull();
      await fireEvent.click(screen.getByRole("button", { name: "View in Workspaces" }));
      expect(navigate).toHaveBeenCalledWith("/workspaces");
    },
  );
  it("consults the override layer for button state", () => {
    const detail = issueDetail();
    delete detail.workspace;
    const controller = createTestController("split");
    controller.effectiveWorkspaceRef = vi.fn(() => ({ id: "ws-o", status: "ready" }));

    renderIssueDetail(detail, undefined, { inlineWorkspace: controller });

    expect(screen.queryByRole("button", { name: "Create Workspace" })).toBeNull();
    expect(screen.getByRole("button", { name: "Focus Terminal" })).toBeTruthy();
  });

  it("consults the override layer for button state (tombstone hides an envelope workspace)", () => {
    const detail = issueDetail();
    detail.workspace = { id: "ws-1", status: "ready" };
    const controller = createTestController("split");
    controller.effectiveWorkspaceRef = vi.fn(() => null);

    renderIssueDetail(detail, undefined, { inlineWorkspace: controller });

    expect(screen.queryByRole("button", { name: "Focus Terminal" })).toBeNull();
    expect(screen.getByRole("button", { name: "Create Workspace" })).toBeTruthy();
  });

  it("reconciles the override on identity-matched detail load", () => {
    const detail = issueDetail();
    detail.workspace = { id: "ws-1", status: "ready" };
    const controller = createTestController("split");

    renderIssueDetail(detail, undefined, { inlineWorkspace: controller });

    expect(controller.reconcile).toHaveBeenCalledWith(identity, { id: "ws-1", status: "ready" }, 0);
  });

  it("reconciles when the identity omits the host and the detail carries the provider default", async () => {
    // Activity URLs may omit platform_host; the loaded detail always
    // carries the concrete default host. The identity-match guard must
    // treat them as one item or the override never reconciles.
    const detail = issueDetail();
    detail.workspace = { id: "ws-1", status: "ready" };
    const controller = createTestController("split");

    const { rerender } = renderIssueDetail(detail, undefined, { inlineWorkspace: controller });
    controller.reconcile.mockClear();

    await rerender({ platformHost: undefined });

    expect(controller.reconcile).toHaveBeenCalledWith(
      { ...identity, platformHost: undefined },
      { id: "ws-1", status: "ready" },
      0,
    );
  });

  it("does not reconcile the override for a detail belonging to a different identity", async () => {
    const detail = issueDetail();
    detail.workspace = { id: "ws-1", status: "ready" };
    const controller = createTestController("split");

    const { rerender } = renderIssueDetail(detail, undefined, { inlineWorkspace: controller });
    controller.reconcile.mockClear();

    // Same detail object (still describes issue #7), but props move to a
    // different number: detailMatchesIdentity must now return false so a
    // load for the stale identity can't reconcile an override recorded for
    // the newly-selected issue. Without the guard this would call
    // reconcile with the mismatched identity.
    await rerender({ number: 999 });

    expect(controller.reconcile).not.toHaveBeenCalled();
  });

  it("restores split before opening the label picker while the dock is expanded", async () => {
    // Expanded dock hides this detail (mounted, hidden+inert) but its
    // window-level command listener stays live; without the split reset the
    // picker would open invisibly and pop up on the next collapse.
    const controller = { ...createTestController("expanded"), isClaimedFor: () => true };
    const detail = issueDetail();
    detail.repo.capabilities = providerCapabilities({ ...capabilities, read_labels: true, label_mutation: true });
    renderIssueDetail(
      detail,
      undefined,
      { inlineWorkspace: controller },
      {
        GET: vi.fn(async () => ({ data: { labels: [] } })),
        POST: vi.fn(),
      },
    );

    openLabelPickerFor({
      itemType: "issue",
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
      number: 7,
    });

    expect(await screen.findByRole("dialog", { name: "Edit labels" })).toBeTruthy();
    expect(controller.setDockMode).toHaveBeenCalledWith("split");
  });

  it("loads the issue label catalog through the app runtime", async () => {
    const detail = issueDetail();
    detail.repo.capabilities = providerCapabilities({ ...capabilities, read_labels: true, label_mutation: true });
    const contextClient = {
      GET: vi.fn(async () => ({
        data: { labels: [{ name: "context-label", color: "ededed", description: "" }] },
      })),
      POST: vi.fn(),
    };
    const runtimeClient = {
      GET: vi.fn(async () => ({
        data: { labels: [{ name: "runtime-label", color: "ededed", description: "" }] },
      })),
    } as unknown as GeneratedClient;

    renderIssueDetail(detail, undefined, { runtimeClient }, contextClient);
    openLabelPickerFor({
      itemType: "issue",
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
      number: 7,
    });

    expect(await screen.findByText("runtime-label")).toBeTruthy();
    expect(screen.queryByText("context-label")).toBeNull();
  });

  it("does not apply a closed picker catalog to a reopened issue picker", async () => {
    const detail = issueDetail();
    detail.repo.capabilities = providerCapabilities({ ...capabilities, read_labels: true, label_mutation: true });
    const oldCatalog = Promise.withResolvers<{ data: { labels: Label[] } }>();
    const freshCatalog = Promise.withResolvers<{ data: { labels: Label[] } }>();
    const catalogs = [oldCatalog.promise, freshCatalog.promise];
    // The page also looks for the issue's workspace on other machines.
    const get = vi.fn((path: string) => (path === "/snapshot" ? Promise.resolve({ data: {} }) : catalogs.shift()));
    renderIssueDetail(detail, undefined, {}, { GET: get, POST: vi.fn() });
    const command = {
      itemType: "issue" as const,
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
      number: 7,
    };

    openLabelPickerFor(command);
    expect(await screen.findByRole("dialog", { name: "Edit labels" })).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Close label picker" }));
    openLabelPickerFor(command);
    expect(await screen.findByRole("dialog", { name: "Edit labels" })).toBeTruthy();

    oldCatalog.resolve({
      data: { labels: [{ name: "old-open", color: "ededed", description: "", is_default: false }] },
    });
    await oldCatalog.promise;
    expect(screen.queryByText("old-open")).toBeNull();

    freshCatalog.resolve({
      data: { labels: [{ name: "fresh-open", color: "ededed", description: "", is_default: false }] },
    });
    expect(await screen.findByText("fresh-open")).toBeTruthy();
  });
});

describe("IssueDetail description collapse", () => {
  beforeEach(() => {
    localStorage.clear();
  });

  afterEach(() => {
    cleanup();
  });

  it("collapses and expands a long issue description", async () => {
    const detail = issueDetail();
    detail.issue.Body = "x".repeat(1_501);
    renderIssueDetail(detail);

    await fireEvent.click(screen.getByRole("button", { name: "Collapse description" }));
    const expand = screen.getByRole("button", { name: "Expand description" });
    expect(expand.getAttribute("aria-expanded")).toBe("false");

    await fireEvent.click(expand);
    expect(screen.getByRole("button", { name: "Collapse description" }).getAttribute("aria-expanded")).toBe("true");
  });

  it("expands a collapsed description after issue navigation", async () => {
    const detail = issueDetail();
    detail.issue.Body = "x".repeat(1_501);
    const { rerender } = renderIssueDetail(detail);

    await fireEvent.click(screen.getByRole("button", { name: "Collapse description" }));

    detail.issue.Number = 8;
    await rerender({ number: 8 });
    expect(screen.getByRole("button", { name: "Collapse description" }).getAttribute("aria-expanded")).toBe("true");

    detail.issue.Number = 7;
    await rerender({ number: 7 });
    expect(screen.getByRole("button", { name: "Collapse description" }).getAttribute("aria-expanded")).toBe("true");
  });
});

describe("IssueDetail body copy feedback", () => {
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

  it("shows copied feedback when the clipboard write resolves on the same issue", async () => {
    const detail = issueDetail();
    detail.issue.Body = "body text";
    renderIssueDetail(detail);

    await fireEvent.click(copyButton());
    expect(clipboardMockState.resolvers).toHaveLength(1);
    clipboardMockState.resolvers[0]!(true);
    await new Promise((resolve) => setTimeout(resolve, 0));

    expect(document.querySelector(".body-copy--copied")).not.toBeNull();
  });

  it("drops a clipboard write that resolves after navigating to another issue", async () => {
    const detail = issueDetail();
    detail.issue.Body = "body text";
    const { rerender } = renderIssueDetail(detail);

    await fireEvent.click(copyButton());
    expect(clipboardMockState.resolvers).toHaveLength(1);

    // Navigate to a different issue while the clipboard promise is pending.
    await rerender({ number: detail.issue.Number + 1 });

    clipboardMockState.resolvers[0]!(true);
    await new Promise((resolve) => setTimeout(resolve, 0));

    expect(document.querySelector(".body-copy--copied")).toBeNull();
  });
});

describe("IssueDetail task body saves", () => {
  afterEach(() => {
    cleanup();
    vi.useRealTimers();
  });

  it.each([
    { refreshed: undefined, saved: "- [ ] two\n- [ ] one" },
    { refreshed: "- [ ] new\n- [ ] one\n- [ ] two", saved: undefined },
  ])("moves a dragged task only in the body it was picked up from: $refreshed", async ({ refreshed, saved }) => {
    const detail = issueDetail();
    detail.issue.Body = "- [ ] one\n- [ ] two";
    const { container, issuesStore } = renderIssueDetail(detail);
    const handle = container.querySelector(".task-drag-handle[data-task-index='0']")!;
    const target = container.querySelector(".task-list-item[data-task-index='1']")!;

    await fireEvent.dragStart(handle);
    if (refreshed !== undefined) detail.issue.Body = refreshed;
    await fireEvent.dragOver(target);
    await fireEvent.drop(target);

    expect(issuesStore.setLocalIssueBody.mock.calls.map((call) => call.at(-1))).toEqual(
      saved === undefined ? [] : [saved],
    );
  });

  it("flushes a pending task checkbox save when the detail unmounts", async () => {
    const detail = issueDetail();
    detail.issue.Body = "- [ ] ship the change";
    const view = renderIssueDetail(detail);
    const base = { body: "- [ ] ship the change" };
    view.issuesStore.setLocalIssueBody.mockReturnValue(base);
    const checkbox = await waitFor(() => {
      const found = view.container.querySelector<HTMLInputElement>(".markdown-body input[type='checkbox']");
      if (found === null) throw new Error("task list checkbox not rendered");
      expect(found.dataset.taskIndex).toBe("0");
      return found;
    });
    vi.useFakeTimers();

    await fireEvent.click(checkbox);
    expect(view.issuesStore.saveIssueBodyInBackground).not.toHaveBeenCalled();
    view.unmount();

    expect(view.issuesStore.saveIssueBodyInBackground).toHaveBeenCalledWith(
      "acme",
      "widget",
      7,
      "- [x] ship the change",
      {
        provider: "github",
        platformHost: "github.com",
        repoPath: "acme/widget",
      },
      base,
    );
  });

  it("uses the active provider name for issue external links and sync status", () => {
    const detail = issueDetail();
    detail.repo.provider = "gitlab";
    detail.repo.platform_host = "gitlab.com";
    detail.platform_host = "gitlab.com";

    renderIssueDetail(detail, undefined, {
      detailSyncing: true,
    });

    expect(screen.getByTitle("Open on GitLab")).toBeTruthy();
    expect(screen.getByTitle("Syncing from GitLab")).toBeTruthy();
  });

  it("keeps issue refresh enabled when the route differs only by letter case", async () => {
    const view = renderIssueDetail(issueDetail());
    await view.rerender({ owner: "Acme", name: "Widget", repoPath: "Acme/Widget" });

    expect((screen.getByRole("button", { name: "Refresh detail" }) as HTMLButtonElement).disabled).toBe(false);
  });
});
