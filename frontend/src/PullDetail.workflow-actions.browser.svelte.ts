import { page, userEvent } from "vite-plus/test/browser";
import { tick } from "svelte";
import { cleanup, render } from "vitest-browser-svelte";
import { Effect } from "effect";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import "./app.css";
import type { GeneratedClient } from "./lib/api/generated-api.js";
import type { PullDetail } from "./lib/api/types.js";
import { type OwnedAppRuntime } from "./lib/app/runtime.js";
import { NAVIGATE_KEY, STORES_KEY } from "./lib/context.js";
import PullDetailTestHarness from "./lib/components/detail/PullDetailTestHarness.svelte";
import { createDetailActivityViewStore } from "./lib/stores/detail-activity-view.svelte.js";
import { createSettingsStore } from "./lib/stores/settings.svelte.js";
import { makeTestAppRuntime } from "./lib/testing/effect-layers.js";

const WAIT = { timeout: 10_000, interval: 50 } as const;

const workflow = {
  available: true,
  definition_sha: "release-definition",
  id: "release.yml",
  inputs: [],
  name: "Release",
  path: ".github/workflows/release.yml",
  state: "active",
  web_url: "https://github.com/acme/widgets/actions/workflows/release.yml",
} as const;

function pullDetail(): PullDetail {
  const capabilities: PullDetail["repo"]["capabilities"] = {
    read_repositories: true,
    read_merge_requests: true,
    read_issues: true,
    read_issue_pr_references: true,
    read_comments: true,
    read_releases: true,
    read_ci: true,
    read_workflows: true,
    read_workflow_runs: true,
    workflow_dispatch: true,
    read_labels: true,
    read_markdown_images: true,
    read_markdown_media: true,
    read_authenticated_user: true,
    comment_reaction: false,
    comment_mutation: false,
    state_mutation: true,
    merge_mutation: true,
    merge_queue_mutation: false,
    merge_credential_rules: false,
    label_mutation: true,
    assignee_mutation: false,
    reviewer_mutation: false,
    review_mutation: true,
    workflow_approval: false,
    update_branch: false,
    ready_for_review: false,
    draft_mutation: false,
    issue_mutation: false,
    review_draft_mutation: false,
    review_thread_resolution: false,
    review_suggestion_application: false,
    read_review_threads: false,
    native_multiline_ranges: false,
    mutation_head_binding: false,
    thread_reply: false,
    thread_resolve: false,
    supported_review_actions: [],
  };
  const unavailable = { available: false } as const;
  const operations: NonNullable<PullDetail["repo"]["operations"]> = {
    add_comment: unavailable,
    add_label: { available: true },
    apply_review_suggestion: unavailable,
    approve_workflow: unavailable,
    close_issue: unavailable,
    close_pr: { available: true },
    create_issue: unavailable,
    delete_comment: unavailable,
    dispatch_workflow: { available: true },
    edit_comment: unavailable,
    mark_draft: unavailable,
    mark_ready_for_review: unavailable,
    merge_pr: { available: true },
    react_comment: unavailable,
    remove_label: { available: true },
    reopen_issue: unavailable,
    reopen_pr: unavailable,
    reply_review_thread: unavailable,
    resolve_review_thread: unavailable,
    review_draft: unavailable,
    set_assignees: unavailable,
    set_reviewers: unavailable,
    submit_review: { available: true },
    update_branch: unavailable,
    update_content: unavailable,
  };
  const repo: PullDetail["repo"] = {
    provider: "github",
    platform_host: "github.com",
    owner: "acme",
    name: "widgets",
    repo_path: "acme/widgets",
    platform_repo_id: 1005,
    default_branch: "main",
    capabilities,
    operations,
  };
  return {
    detail_loaded: true,
    detail_fetched_at: "2026-08-28T12:00:00Z",
    deferred_merge_pending: false,
    diff_head_sha: "head",
    head_repo_kind: "same_repo",
    merge_base_sha: "base",
    platform_base_sha: "base",
    platform_head_sha: "head",
    reviewed_head_sha: "head",
    platform_host: "github.com",
    repo_owner: "acme",
    repo_name: "widgets",
    warnings: [],
    workflow_approval: { checked: false, count: 0, required: false },
    worktree_links: [],
    repo,
    merge_request: {
      ID: 1,
      RepoID: 1,
      PlatformID: 42,
      PlatformExternalID: "PR_42",
      merge_rules: "",
      Number: 42,
      URL: "https://github.com/acme/widgets/pull/42",
      Title: "Add browser regression coverage",
      Author: "marius",
      AuthorDisplayName: "Marius",
      State: "open",
      IsDraft: false,
      IsLocked: false,
      Body: "Adds browser coverage for provider workflows.",
      HeadBranch: "feature/workflow-actions",
      BaseBranch: "main",
      HeadRepoCloneURL: "https://github.com/acme/widgets.git",
      Additions: 12,
      FilesChanged: 3,
      MergeCommitSHA: "",
      Deletions: 2,
      CommentCount: 0,
      ReviewDecision: "APPROVED",
      CIStatus: "success",
      CIChecksJSON: "[]",
      CIHadPending: false,
      CreatedAt: "2026-08-28T10:00:00Z",
      UpdatedAt: "2026-08-28T12:00:00Z",
      LastActivityAt: "2026-08-28T12:00:00Z",
      MergedAt: null,
      ClosedAt: null,
      MergeableState: "clean",
      DetailFetchedAt: "2026-08-28T12:00:00Z",
      Starred: false,
      labels: [],
    },
    events: [],
  };
}

let runtime: OwnedAppRuntime | null = null;
let catalogClaimed = $state(false);

function visibleActionsTriggers(): HTMLButtonElement[] {
  return Array.from(document.querySelectorAll<HTMLButtonElement>("button.actions-menu-trigger")).filter((button) => {
    if (button.closest("[aria-hidden='true']")) return false;
    return getComputedStyle(button).display !== "none";
  });
}

function visibleButton(name: string): HTMLButtonElement | null {
  return (
    Array.from(document.querySelectorAll<HTMLButtonElement>("button")).find(
      (button) =>
        button.textContent?.trim() === name &&
        !button.closest("[aria-hidden='true']") &&
        getComputedStyle(button).display !== "none" &&
        button.offsetParent !== null,
    ) ?? null
  );
}

afterEach(async () => {
  cleanup();
  if (runtime) await Effect.runPromise(runtime.disposeEffect);
  runtime = null;
  catalogClaimed = false;
});

async function renderWorkflowDetail(phoneShell = false) {
  const state = $state<{ detail: PullDetail; loading: boolean; syncing: boolean; error: string | null }>({
    detail: pullDetail(),
    loading: false,
    syncing: false,
    error: null,
  });
  const detail = state.detail;
  const apiClient = {
    GET: vi.fn(async () => ({
      data: {
        AllowSquashMerge: true,
        AllowMergeCommit: false,
        AllowRebaseMerge: false,
        ViewerCanMerge: true,
        operations: detail.repo.operations,
      },
    })),
    POST: vi.fn(async () => ({ data: {} })),
  } as unknown as GeneratedClient;
  runtime = makeTestAppRuntime(apiClient);
  const settings = createSettingsStore();
  settings.setModeVisibility({ ...settings.getModeVisibility(), actions: true });
  settings.setDetailSettings({ ...settings.getDetailSettings(), initial_timeline_entry_limit: 250 });
  const workflowActions = {
    loadCatalog: vi.fn(() => {
      catalogClaimed = true;
    }),
    refreshCatalog: vi.fn(),
    selectWorkflow: vi.fn(),
    loadMoreRuns: vi.fn(),
    loadJobs: vi.fn(),
    dispatch: vi.fn(),
    newDispatchCycle: vi.fn(),
    applyDispatchProgress: vi.fn(),
    setEnabled: vi.fn(),
    getSnapshot: vi.fn(() => null),
    getCatalog: () => (catalogClaimed ? { repo: state.detail.repo, environments: [], workflows: [workflow] } : null),
    getEnvironments: () => [],
    getSelectedWorkflow: vi.fn(() => null),
    getRuns: vi.fn(() => []),
    getJobs: vi.fn(() => []),
    getLoading: vi.fn(() => ({ catalog: false, runs: false, jobs: [] })),
    getDispatch: () => null,
  };
  const detailStore = {
    loadDetail: vi.fn(),
    startDetailPolling: vi.fn(),
    stopDetailPolling: vi.fn(),
    getDetail: () => state.detail,
    getDetailEnvelopeTick: () => 0,
    isDetailFromCache: () => false,
    isDetailLoading: () => state.loading,
    getDetailError: () => state.error,
    isDetailSyncing: () => state.syncing,
    isDetailNotTracked: () => false,
    getDetailLoaded: () => true,
    getDiscussionLoaded: () => true,
    setPullState: vi.fn(),
    toggleDetailPRStar: vi.fn(),
    updatePRContent: vi.fn(),
    refreshPendingCI: vi.fn(),
    syncDetailNow: vi.fn(),
    refreshDetailOnly: vi.fn(),
    approvePull: vi.fn(),
    requestPullChanges: vi.fn(),
    markPullReady: vi.fn(),
    approvePullWorkflows: vi.fn(),
    mergePull: vi.fn(),
    isPullMerging: () => false,
    editComment: vi.fn(),
    savePRBodyInBackground: vi.fn(),
    setLocalPRBody: vi.fn(),
    applyReviewSuggestions: vi.fn(),
  };
  const wrapper = document.createElement("div");
  wrapper.style.width = "900px";
  document.body.appendChild(wrapper);

  const detailProps = $state({
    owner: "acme",
    name: "widgets",
    number: 42,
    provider: "github",
    platformHost: "github.com",
    repoPath: "acme/widgets",
    hideTabs: true,
    phonePresentation: false,
    hideWorkspaceAction: false,
    autoSync: false,
  });

  await render(PullDetailTestHarness, {
    target: wrapper,
    props: {
      runtime,
      detailProps,
      phoneShell,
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
          workflowActions,
        },
      ],
      [NAVIGATE_KEY, vi.fn()],
    ]),
  });

  return { state, detailProps, workflowActions, wrapper };
}

describe("PullDetail provider workflow actions", () => {
  it("keeps the header and actions stationary when background sync toggles in narrow panels", async () => {
    const viewport = { width: window.innerWidth, height: window.innerHeight };
    await page.viewport(1280, 900);
    try {
      const { state, wrapper } = await renderWorkflowDetail();
      await vi.waitFor(() => expect(visibleButton("Run workflow")).not.toBeNull(), WAIT);
      await document.fonts.ready;

      const metadata = wrapper.querySelector<HTMLElement>(".meta-row")!;
      const chips = wrapper.querySelector<HTMLElement>(".chips-row")!;
      for (let width = 320; width <= 900; width += 20) {
        wrapper.style.width = `${width}px`;
        await new Promise(requestAnimationFrame);
        const metadataHeight = metadata.getBoundingClientRect().height;
        const chipsTop = chips.getBoundingClientRect().top;

        state.syncing = true;
        await tick();
        await expect.element(page.getByRole("status", { name: "Syncing from GitHub" })).toBeVisible();
        expect(metadata.getBoundingClientRect().height, `metadata height at ${width}px`).toBe(metadataHeight);
        expect(chips.getBoundingClientRect().top).toBe(chipsTop);

        state.syncing = false;
        await tick();
        await expect.element(page.getByRole("status", { name: "Syncing from GitHub" })).not.toBeInTheDocument();
        expect(metadata.getBoundingClientRect().height).toBe(metadataHeight);
        expect(chips.getBoundingClientRect().top).toBe(chipsTop);
      }
      wrapper.remove();
    } finally {
      await page.viewport(viewport.width, viewport.height);
    }
  });

  it("hides the sync spinner during a short sync and reveals it during a long one", async () => {
    const { state, wrapper } = await renderWorkflowDetail();
    await vi.waitFor(() => expect(visibleButton("Run workflow")).not.toBeNull(), WAIT);

    state.syncing = true;
    await tick();
    const indicator = wrapper.querySelector<HTMLElement>(".sync-indicator")!;
    expect(indicator).not.toBeNull();
    // Step the real CSS animation to fixed times so slow runners cannot race it.
    const [reveal] = indicator.getAnimations();
    expect(reveal).toBeDefined();
    reveal!.pause();
    const opacityAt = (ms: number) => {
      reveal!.currentTime = ms;
      return Number(getComputedStyle(indicator).opacity);
    };

    expect(opacityAt(0)).toBe(0);
    expect(opacityAt(350)).toBe(0);
    expect(opacityAt(1_000)).toBe(1);
    wrapper.remove();
  });

  it("keeps a requested-changes draft on refresh and clears it for a replacement repository", async () => {
    const { state, wrapper } = await renderWorkflowDetail();
    state.detail.repo.capabilities.supported_review_actions = ["request_changes"];
    state.detail.merge_request.CIStatus = "pending";
    await tick();

    const options = page.getByRole("button", { name: "Review options" });
    const requestChanges = page.getByRole("menuitem", { name: "Request changes" });
    const draft = page.getByRole("textbox", { name: "Requested changes" });
    await options.click();
    await requestChanges.click();
    await draft.fill("Please add a test.");

    state.detail = { ...state.detail, merge_request: { ...state.detail.merge_request, CIStatus: "success" } };
    await tick();
    await expect.element(draft).toHaveValue("Please add a test.");

    state.detail = { ...state.detail, repo: { ...state.detail.repo, platform_repo_id: 1002 } };
    await tick();
    await expect.element(draft).not.toBeInTheDocument();
    await options.click();
    await requestChanges.click();
    await expect.element(draft).toHaveValue("");
    wrapper.remove();
  });

  it("keeps review menus usable across compact and phone layouts", async () => {
    const { state, detailProps, wrapper } = await renderWorkflowDetail();
    state.detail.repo.capabilities.supported_review_actions = ["comment", "request_changes"];
    await tick();
    const live = page.getByRole("button", { name: "Review options" });
    await expect.element(live).toBeVisible();

    // Both FitStages probes must include the complete control's measured width.
    await vi.waitFor(() => {
      const actual = live.element().closest(".approve-section")!.getBoundingClientRect().width;
      const probes = wrapper.querySelectorAll(".actions-row--measure .approve-action-measure");
      expect(probes.length).toBeGreaterThan(0);
      for (const probe of probes) expect(probe.getBoundingClientRect().width).toBeCloseTo(actual, 0);
    }, WAIT);

    // Keyboard ownership remains at the trigger, even though the menu floats.
    live.element().focus();
    await userEvent.keyboard("{ArrowUp}");
    const item = page.getByRole("menuitem", { name: "Request changes" });
    await expect.element(item).toHaveFocus();
    await userEvent.keyboard("{Escape}");
    await expect.element(live).toHaveFocus();
    await userEvent.keyboard("{ArrowDown}");
    await expect.element(item).toHaveFocus();
    await userEvent.keyboard("{Shift>}{Tab}{/Shift}");
    await expect.element(page.getByRole("button", { name: "Approve", exact: true })).toHaveFocus();
    await expect.element(item).not.toBeInTheDocument();

    await page.getByRole("button", { name: "Approve", exact: true }).click();
    await live.click();
    await page.getByRole("textbox", { name: "Review comment" }).click();
    await expect.element(item).not.toBeInTheDocument();
    await live.click();
    await item.click();
    await expect.element(page.getByRole("textbox", { name: "Requested changes" })).toHaveFocus();
    await page.getByRole("button", { name: "Cancel", exact: true }).click();

    // Compare Tab from the menu with the browser's normal next control.
    live.element().focus();
    await userEvent.keyboard("{Tab}");
    const nextControl = document.activeElement;
    live.element().focus();
    await userEvent.keyboard("{ArrowDown}");
    await expect.element(item).toHaveFocus();
    await userEvent.keyboard("{Tab}");
    expect(document.activeElement).toBe(nextControl);
    await expect.element(item).not.toBeInTheDocument();

    await live.click();
    state.detail.repo.capabilities.supported_review_actions = [];
    await expect.element(item).not.toBeInTheDocument();
    state.detail.repo.capabilities.supported_review_actions = ["request_changes"];

    wrapper.style.width = "180px";
    await vi.waitFor(() => expect(visibleButton("Actions")).not.toBeNull(), WAIT);
    await page.getByRole("button", { name: "Actions", exact: true }).click();
    await live.click();
    await item.click();
    await expect.element(page.getByRole("textbox", { name: "Requested changes" })).toBeVisible();
    await expect.element(page.getByRole("textbox", { name: "Requested changes" })).toHaveFocus();
    await page.getByRole("button", { name: "Cancel", exact: true }).click();

    detailProps.phonePresentation = true;
    wrapper.style.width = "390px";
    await vi.waitFor(() => {
      const section = wrapper.querySelector(".phone-actions-grid .approve-section");
      expect(section).not.toBeNull();
      const control = section!.querySelector(".review-buttons")!;
      expect(control.getBoundingClientRect().width).toBeCloseTo(section!.getBoundingClientRect().width, 0);
      expect(section!.querySelector(".btn--approve")!.getBoundingClientRect().width).toBeGreaterThan(94);
    }, WAIT);
  });

  it("opens the phone workflow menu as a modal inside the viewport", async () => {
    const viewport = { width: window.innerWidth, height: window.innerHeight };
    await page.viewport(390, 844);
    try {
      const { detailProps, wrapper } = await renderWorkflowDetail();
      detailProps.phonePresentation = true;
      wrapper.style.width = "390px";
      await vi.waitFor(
        () => expect(wrapper.querySelector(".phone-actions-grid .workflow-actions-control")).not.toBeNull(),
        WAIT,
      );

      await page.getByRole("button", { name: "Run workflow" }).click();
      const dialog = page.getByRole("dialog", { name: "GitHub Actions" });
      await dialog.getByRole("button", { name: "Close" }).click();
      await expect.element(dialog).not.toBeInTheDocument();

      await page.getByRole("button", { name: "Run workflow" }).click();
      await expect.element(dialog).toHaveAttribute("aria-modal", "true");
      const rect = dialog.element().getBoundingClientRect();
      expect(rect.left).toBeGreaterThanOrEqual(0);
      expect(rect.right).toBeLessThanOrEqual(window.innerWidth);
      expect(rect.bottom).toBeLessThanOrEqual(window.innerHeight);

      await dialog.getByRole("button", { name: "Release" }).click();
      await expect.element(dialog).not.toBeInTheDocument();
      await vi.waitFor(() => expect(document.querySelector("input[aria-label='Git ref']")).not.toBeNull(), WAIT);
      wrapper.remove();
    } finally {
      await page.viewport(viewport.width, viewport.height);
    }
  });

  it("keeps the phone-shell review modal on top and its actions inside the panel at 320px", async () => {
    const viewport = { width: window.innerWidth, height: window.innerHeight };
    await page.viewport(320, 700);
    try {
      // A workspace's linked PR renders the desktop action layout inside the
      // phone shell, so the form opens from the Actions menu's stacking layer.
      const { state, wrapper } = await renderWorkflowDetail(true);
      state.detail.repo.capabilities.supported_review_actions = ["comment", "request_changes"];
      wrapper.style.width = "180px";
      await vi.waitFor(() => expect(visibleButton("Actions")).not.toBeNull(), WAIT);
      visibleButton("Actions")!.click();
      await vi.waitFor(() => expect(visibleButton("Approve")).not.toBeNull(), WAIT);
      visibleButton("Approve")!.click();

      const dialog = page.getByRole("dialog", { name: "Submit pull request review" });
      await expect.element(dialog).toHaveAttribute("aria-modal", "true");
      const panel = dialog.element().getBoundingClientRect();
      const overlay = dialog.element().closest(".kit-modal-overlay")!;
      const uncovered: string[] = [];
      for (let y = 5; y < window.innerHeight; y += 20) {
        for (let x = 5; x < window.innerWidth; x += 20) {
          if (!overlay.contains(document.elementFromPoint(x, y))) uncovered.push(`${x},${y}`);
        }
      }
      expect(uncovered).toEqual([]);

      const actions = ["Cancel", "Request changes", "Approve"].map((name) =>
        dialog.getByRole("button", { name, exact: true }).element().getBoundingClientRect(),
      );
      for (const rect of actions) {
        expect(rect.left).toBeGreaterThanOrEqual(panel.left);
        expect(rect.right).toBeLessThanOrEqual(panel.right);
      }
      for (const [index, rect] of actions.entries()) {
        for (const other of actions.slice(index + 1)) {
          const overlaps =
            rect.left < other.right && other.left < rect.right && rect.top < other.bottom && other.top < rect.bottom;
          expect(overlaps).toBe(false);
        }
      }

      // The modal belongs to the menu: a press inside it, or the Escape that
      // closes it, leaves the menu open.
      const menuButton = visibleButton("Actions")!;
      dialog.element().dispatchEvent(new MouseEvent("mousedown", { bubbles: true }));
      await userEvent.keyboard("{Escape}");
      await expect.element(dialog).not.toBeInTheDocument();
      expect(menuButton.getAttribute("aria-expanded")).toBe("true");

      await userEvent.keyboard("{Escape}");
      await vi.waitFor(() => expect(menuButton.getAttribute("aria-expanded")).toBe("false"));
      expect(document.activeElement).toBe(menuButton);

      menuButton.click();
      await vi.waitFor(() => expect(menuButton.getAttribute("aria-expanded")).toBe("true"));
      document.body.dispatchEvent(new MouseEvent("mousedown", { bubbles: true }));
      await vi.waitFor(() => expect(menuButton.getAttribute("aria-expanded")).toBe("false"));
      wrapper.remove();
    } finally {
      await page.viewport(viewport.width, viewport.height);
    }
  });

  it("compacts workflow dispatch with the measured action rows before anything collapses", async () => {
    const { wrapper } = await renderWorkflowDetail();

    await vi.waitFor(() => expect(visibleButton("Run workflow")).not.toBeNull(), WAIT);
    const host = document.querySelector<HTMLElement>(".primary-actions-fit")!;
    const [full, compact] = Array.from(
      host.querySelectorAll<HTMLElement>(".kit-fit-stages__probe"),
      (probe) => probe.getBoundingClientRect().width,
    );
    expect(compact).toBeLessThan(full!);
    const chrome = wrapper.getBoundingClientRect().width - host.getBoundingClientRect().width;
    wrapper.style.width = `${Math.ceil(compact!) + chrome + 1}px`;

    await vi.waitFor(() => {
      const workflowTrigger = document.querySelector<HTMLButtonElement>(".workflow-actions-control > button");
      expect(workflowTrigger?.textContent?.trim()).toBe("Workflow");
      expect(workflowTrigger!.getAttribute("aria-label")).toBe("Run workflow");
      expect(visibleButton("Actions")).toBeNull();
      expect(document.querySelector(".pull-detail-content--actions-menu")).toBeNull();
    }, WAIT);
  });

  it("places workflow dispatch beside workspace tools while primary actions collapse only under pressure", async () => {
    const { wrapper } = await renderWorkflowDetail();

    let workflowTrigger: HTMLButtonElement | null = null;
    let workspaceTrigger: HTMLButtonElement | null = null;
    await vi.waitFor(() => {
      expect(visibleActionsTriggers()).toHaveLength(1);
      workflowTrigger = visibleButton("Run workflow");
      workspaceTrigger = visibleButton("Create Workspace");
      expect(workflowTrigger).not.toBeNull();
      expect(workspaceTrigger).not.toBeNull();
      expect(workflowTrigger!.closest(".actions-row--utility")).toBe(
        workspaceTrigger!.closest(".actions-row--utility"),
      );
      expect(workflowTrigger!.getBoundingClientRect().height).toBe(workspaceTrigger!.getBoundingClientRect().height);
      expect(visibleButton("Actions")).toBeNull();
      expect(visibleButton("Approve")).not.toBeNull();
      expect(visibleButton("Squash and merge")).not.toBeNull();
      expect(visibleButton("Close")).not.toBeNull();
    }, WAIT);

    workflowTrigger!.click();
    await vi.waitFor(() => {
      const workflowMenu = document.querySelector<HTMLElement>(".workflow-actions-menu--floating");
      expect(workflowMenu).not.toBeNull();
      expect(workflowMenu!.textContent).toContain("GitHub Actions");
      expect(visibleButton("Release")).not.toBeNull();
      const triggerRect = workflowTrigger!.getBoundingClientRect();
      const menuRect = workflowMenu!.getBoundingClientRect();
      expect(Math.abs(menuRect.left - triggerRect.left)).toBeLessThanOrEqual(1);
      expect(menuRect.top).toBeGreaterThanOrEqual(triggerRect.bottom);
      expect(menuRect.width).toBeGreaterThanOrEqual(220);
    }, WAIT);

    workflowTrigger!.click();
    // Narrow enough to collapse into the Actions menu, wide enough that a
    // control left at its natural width would leave a gap inside it.
    wrapper.style.width = "320px";
    await vi.waitFor(() => {
      expect(document.querySelector(".pull-detail-content--actions-menu")).not.toBeNull();
      expect(visibleActionsTriggers()).toHaveLength(1);
      expect(visibleButton("Actions")).not.toBeNull();
      expect(visibleButton("Run workflow")).toBeNull();
      expect(visibleButton("Create Workspace")).toBeNull();
      expect(visibleButton("Approve")).toBeNull();
      expect(visibleButton("Squash and merge")).toBeNull();
      expect(visibleButton("Close")).toBeNull();
    }, WAIT);

    visibleButton("Actions")!.click();
    await vi.waitFor(() => {
      const menu = document.querySelector<HTMLElement>(".actions-menu-popover");
      expect(menu).not.toBeNull();
      const labels = Array.from(
        menu!.querySelectorAll("button"),
        (button) => button.getAttribute("aria-label") ?? button.textContent?.trim(),
      );
      expect(labels).toEqual(
        expect.arrayContaining(["Approve", "Squash and merge", "Close", "Labels", "Create Workspace", "Release"]),
      );
      expect(menu!.textContent).toContain("GitHub Actions");
      expect(visibleActionsTriggers()).toHaveLength(1);
      // Every menu control spans the same width, the create split included.
      const closeRect = visibleButton("Close")!.getBoundingClientRect();
      const splitRect = visibleButton("Create Workspace")!.closest(".workspace-create-split")!.getBoundingClientRect();
      expect(Math.abs(splitRect.left - closeRect.left)).toBeLessThanOrEqual(1);
      expect(Math.abs(splitRect.right - closeRect.right)).toBeLessThanOrEqual(1);
    }, WAIT);

    wrapper.remove();
  });

  it("keeps workflow drafts bound to the selected PR through delayed and failed navigation", async () => {
    const { state, detailProps, workflowActions, wrapper } = await renderWorkflowDetail();
    await vi.waitFor(() => expect(visibleButton("Run workflow")).not.toBeNull(), WAIT);
    visibleButton("Run workflow")!.click();
    await vi.waitFor(() => expect(visibleButton("Release")).not.toBeNull(), WAIT);
    visibleButton("Release")!.click();
    await vi.waitFor(() => expect(document.querySelector("input[aria-label='Git ref']")).not.toBeNull(), WAIT);
    const oldRef = document.querySelector<HTMLInputElement>("input[aria-label='Git ref']")!;
    expect(oldRef.value).toBe("feature/workflow-actions");
    oldRef.value = "draft-for-widgets";
    oldRef.dispatchEvent(new Event("input", { bubbles: true }));

    workflowActions.loadCatalog.mockClear();
    state.loading = true;
    detailProps.name = "gadgets";
    detailProps.repoPath = "acme/gadgets";
    await tick();
    expect(document.querySelector("input[aria-label='Git ref']")).toBeNull();
    expect(visibleButton("Run workflow")).toBeNull();
    expect(workflowActions.loadCatalog).not.toHaveBeenCalled();

    state.loading = false;
    state.error = "Could not load pull request";
    await tick();
    expect(visibleButton("Run workflow")).toBeNull();
    expect(workflowActions.dispatch).not.toHaveBeenCalled();

    state.error = null;
    state.detail = {
      ...state.detail,
      repo_name: "gadgets",
      repo: { ...state.detail.repo, name: "gadgets", repo_path: "acme/gadgets", platform_repo_id: 1006 },
      merge_request: { ...state.detail.merge_request, HeadBranch: "feature/gadgets" },
    };
    await vi.waitFor(() => expect(visibleButton("Run workflow")).not.toBeNull(), WAIT);
    expect(document.querySelector("input[aria-label='Git ref']")).toBeNull();
    visibleButton("Run workflow")!.click();
    await vi.waitFor(() => expect(visibleButton("Release")).not.toBeNull(), WAIT);
    visibleButton("Release")!.click();
    await vi.waitFor(() => {
      expect(document.querySelector<HTMLInputElement>("input[aria-label='Git ref']")?.value).toBe("feature/gadgets");
    }, WAIT);
    document.querySelector<HTMLButtonElement>("button[type='submit']")!.click();
    expect(workflowActions.dispatch).toHaveBeenCalledWith(
      expect.objectContaining({
        ref: expect.objectContaining({
          name: "gadgets",
          repoPath: "acme/gadgets",
          repositoryKey: { kind: "id", id: 1006 },
        }),
        dispatchRef: "feature/gadgets",
      }),
    );

    // Even an immediately available PR in the same repository starts without
    // the previous PR's open dialog; the repository catalog itself is reusable.
    detailProps.number = 43;
    state.detail = {
      ...state.detail,
      merge_request: { ...state.detail.merge_request, Number: 43, HeadBranch: "feature/next-pr" },
    };
    await tick();
    expect(document.querySelector("input[aria-label='Git ref']")).toBeNull();
    expect(visibleButton("Run workflow")).not.toBeNull();
    wrapper.remove();
  });

  it("closes the draft when a different permanent repository ID takes over the same route", async () => {
    const { state, workflowActions, wrapper } = await renderWorkflowDetail();
    await vi.waitFor(() => expect(visibleButton("Run workflow")).not.toBeNull(), WAIT);
    visibleButton("Run workflow")!.click();
    await vi.waitFor(() => expect(visibleButton("Release")).not.toBeNull(), WAIT);
    visibleButton("Release")!.click();
    await vi.waitFor(() => expect(document.querySelector("input[aria-label='Git ref']")).not.toBeNull(), WAIT);
    const oldRef = document.querySelector<HTMLInputElement>("input[aria-label='Git ref']")!;
    oldRef.value = "old-repository-draft";
    oldRef.dispatchEvent(new Event("input", { bubbles: true }));

    state.detail = { ...state.detail, merge_request: { ...state.detail.merge_request, Title: "Refreshed title" } };
    await tick();
    expect(document.querySelector<HTMLInputElement>("input[aria-label='Git ref']")?.value).toBe("old-repository-draft");

    state.detail = { ...state.detail, repo: { ...state.detail.repo, platform_repo_id: 1002 } };
    await tick();
    expect(document.querySelector("input[aria-label='Git ref']")).toBeNull();
    expect(workflowActions.loadCatalog).toHaveBeenLastCalledWith(
      expect.objectContaining({ repositoryKey: { kind: "id", id: 1002 } }),
    );
    visibleButton("Run workflow")!.click();
    await vi.waitFor(() => expect(visibleButton("Release")).not.toBeNull(), WAIT);
    visibleButton("Release")!.click();
    await vi.waitFor(
      () =>
        expect(document.querySelector<HTMLInputElement>("input[aria-label='Git ref']")?.value).toBe(
          "feature/workflow-actions",
        ),
      WAIT,
    );
    document.querySelector<HTMLButtonElement>("button[type='submit']")!.click();
    expect(workflowActions.dispatch).toHaveBeenCalledWith(
      expect.objectContaining({
        ref: expect.objectContaining({ repositoryKey: { kind: "id", id: 1002 } }),
        dispatchRef: "feature/workflow-actions",
      }),
    );
    wrapper.remove();
  });
});
