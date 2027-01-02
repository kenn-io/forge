import { cleanup, fireEvent, screen, waitFor } from "@testing-library/svelte";
import { Effect, Layer } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { DEFAULT_TERMINAL_SETTINGS, type ConfigRepo } from "../../api/types.js";
import * as flash from "../../stores/flash.svelte.js";
import { makeStartupSnapshot } from "../../../test/startupSnapshot.js";

const {
  mockAddRepo,
  mockBulkAddRepos,
  mockListUntrackedOpens,
  mockPreviewRepos,
  mockPromoteRepo,
  mockRefreshRepo,
  mockRefreshSyncStatus,
  mockUpdateRepoUIVisibility,
  mockUpdateRepoWorktreeBasePath,
} = vi.hoisted(() => ({
  mockAddRepo: vi.fn(),
  mockBulkAddRepos: vi.fn(),
  mockListUntrackedOpens: vi.fn(),
  mockPreviewRepos: vi.fn(),
  mockPromoteRepo: vi.fn(),
  mockRefreshRepo: vi.fn(),
  mockRefreshSyncStatus: vi.fn(),
  mockUpdateRepoUIVisibility: vi.fn(),
  mockUpdateRepoWorktreeBasePath: vi.fn(),
}));

vi.mock("../../context.js", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../context.js")>()),
  getStores: () => ({
    sync: {
      refreshSyncStatus: mockRefreshSyncStatus,
    },
  }),
}));

vi.mock("../../app/runtime.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../app/runtime.js")>();
  const { makeGeneratedClient } = await import("../../testing/generated-client.js");
  return {
    ...actual,
    makeAppRuntime: () =>
      actual.makeAppRuntime(
        makeGeneratedClient({ RepositoriesService: { listUntrackedRepoOpens: mockListUntrackedOpens } }),
      ),
  };
});

vi.mock("../../stores/settings-workflow.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../stores/settings-workflow.js")>();
  const { ApiProblemError } = await import("../../api/effect-errors.js");
  const runMock = <A>(operation: string, run: () => Promise<A>) =>
    Effect.tryPromise({
      try: run,
      catch: (cause) =>
        new ApiProblemError({
          operation,
          problem: {
            code: "upstreamError",
            detail: cause instanceof Error ? cause.message : String(cause),
            type: "about:blank",
          },
        }),
    });
  return {
    ...actual,
    SettingsWorkflowLive: Layer.mock(actual.SettingsWorkflow)({
      addRepo: (owner, name, options) => runMock("add repository", () => mockAddRepo(owner, name, options)),
      refreshRepo: (owner, name, options) => runMock("refresh repository", () => mockRefreshRepo(owner, name, options)),
      updateRepoWorktreeBasePath: (owner, name, options, path) =>
        runMock("save repository clone path", () => mockUpdateRepoWorktreeBasePath(owner, name, options, path)),
      updateRepoUIVisibility: (owner, name, options, hidden) =>
        runMock("save repository visibility", () => mockUpdateRepoUIVisibility(owner, name, options, hidden)),
      previewRepos: (owner, pattern, options) =>
        runMock("preview repositories", () => mockPreviewRepos(owner, pattern, options)),
      bulkAddRepos: (repos) => runMock("add repositories", () => mockBulkAddRepos(repos)),
      promoteRepo: (repo, path, exactRepoAlreadyAdded) =>
        runMock("promote repository", () => mockPromoteRepo(repo, path, exactRepoAlreadyAdded)),
    }),
  };
});

import type { RepoPreviewResponse } from "../../stores/settings-workflow.js";
import RepoSettings from "./RepoSettings.svelte";
import { renderWithAppRuntime } from "../../../test/renderWithAppRuntime.js";

function settingsResponse(repos: ConfigRepo[] = []) {
  return makeStartupSnapshot({
    repos,
    issues: { hide_bots: false },
    notifications: { mode: "off", restart_required: false },
    terminal: { ...DEFAULT_TERMINAL_SETTINGS, font_size: 14 },
  });
}

function renderRepoSettings(props: {
  repos: ConfigRepo[];
  onUpdate: (repos: ConfigRepo[]) => void;
  owner?: "hub" | "local";
}) {
  return renderWithAppRuntime(RepoSettings, props);
}

function untrackedOpen(owner: string, name: string, count: number) {
  return { provider: "github", host: "github.com", owner, name, count, last_opened_at: new Date().toISOString() };
}

function exactRepo(owner: string, name: string): ConfigRepo {
  return {
    provider: "github",
    platform_host: "github.com",
    owner,
    name,
    repo_path: `${owner}/${name}`,
    is_glob: false,
    hidden_from_ui: false,
    issue_pr_references: false,
    matched_repo_count: 1,
  };
}

describe("RepoSettings", () => {
  beforeEach(() => {
    mockListUntrackedOpens.mockResolvedValue([]);
  });

  afterEach(() => {
    cleanup();
    mockListUntrackedOpens.mockReset();
    mockRefreshSyncStatus.mockReset();
    mockAddRepo.mockReset();
    mockRefreshRepo.mockReset();
    mockUpdateRepoUIVisibility.mockReset();
    mockUpdateRepoWorktreeBasePath.mockReset();
    mockPreviewRepos.mockReset();
    mockBulkAddRepos.mockReset();
    mockPromoteRepo.mockReset();
    for (const item of flash.getFlashes()) flash.dismissFlash(item.id);
  });

  it("labels hub-owned repository sync inventory", () => {
    renderRepoSettings({ repos: [], onUpdate: vi.fn(), owner: "hub" });

    expect(screen.getByText("Repository sync inventory is managed by the fleet hub.")).toBeTruthy();
  });

  it("renders the glob count and refresh action", () => {
    renderRepoSettings({
      repos: [
        {
          provider: "github",
          platform_host: "github.com",
          owner: "roborev-dev",
          name: "*",
          repo_path: "roborev-dev/*",
          is_glob: true,
          hidden_from_ui: false,
          issue_pr_references: false,
          matched_repo_count: 2,
        },
      ],
      onUpdate: vi.fn(),
    });

    expect(screen.getByText("roborev-dev/* (2)", { selector: ".repo-name" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Refresh" })).toBeTruthy();
  });

  it("filters tracked repositories by name", async () => {
    renderRepoSettings({
      repos: [exactRepo("acme", "widget"), exactRepo("acme", "gadget"), exactRepo("other", "widget-docs")],
      onUpdate: vi.fn(),
    });

    await fireEvent.input(screen.getByRole("searchbox", { name: "Filter tracked repositories" }), {
      target: { value: "WIDGET" },
    });

    const names = screen.getAllByText(/./, { selector: ".repo-list .repo-name" }).map((node) => node.textContent);
    expect(names).toEqual(["acme/widget", "other/widget-docs"]);

    await fireEvent.input(screen.getByRole("searchbox", { name: "Filter tracked repositories" }), {
      target: { value: "nothing" },
    });

    expect(screen.queryAllByText(/./, { selector: ".repo-list .repo-name" })).toEqual([]);
    expect(screen.getByText('No tracked repositories match "nothing".')).toBeTruthy();
  });

  it("shows provider icons when configured repos use multiple providers", () => {
    renderRepoSettings({
      repos: [
        {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "widgets",
          repo_path: "acme/widgets",
          is_glob: false,
          hidden_from_ui: false,
          issue_pr_references: false,
          matched_repo_count: 1,
        },
        {
          provider: "forgejo",
          platform_host: "codeberg.org",
          owner: "forge",
          name: "service",
          repo_path: "forge/service",
          is_glob: false,
          hidden_from_ui: false,
          issue_pr_references: false,
          matched_repo_count: 1,
        },
      ],
      onUpdate: vi.fn(),
    });

    expect(screen.getByRole("img", { name: "GitHub" })).toBeTruthy();
    expect(screen.getByRole("img", { name: "Forgejo" })).toBeTruthy();
  });

  it("hides provider icons when configured repos use one provider", () => {
    renderRepoSettings({
      repos: [
        {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "widgets",
          repo_path: "acme/widgets",
          is_glob: false,
          hidden_from_ui: false,
          issue_pr_references: false,
          matched_repo_count: 1,
        },
        {
          provider: "github",
          platform_host: "ghe.example.com",
          owner: "enterprise",
          name: "service",
          repo_path: "enterprise/service",
          is_glob: false,
          hidden_from_ui: false,
          issue_pr_references: false,
          matched_repo_count: 1,
        },
      ],
      onUpdate: vi.fn(),
    });

    expect(screen.queryByRole("img", { name: "GitHub" })).toBeNull();
  });

  it("links to the Add project page for a local repository", async () => {
    renderRepoSettings({
      repos: [],
      onUpdate: vi.fn(),
    });

    const link = screen.getByRole("link", { name: "Add a local repository" });
    expect(link.getAttribute("href")).toBe("/project-intake");
    await fireEvent.click(link);

    expect(window.location.pathname).toBe("/project-intake");
  });

  it("opens the repository import modal and restores focus on close", async () => {
    renderRepoSettings({
      repos: [],
      onUpdate: vi.fn(),
    });

    const trigger = screen.getByRole("button", {
      name: "Add repositories…",
    });
    await fireEvent.click(trigger);

    expect(screen.getByRole("dialog", { name: "Add repositories" })).toBeTruthy();
    expect(screen.getByLabelText("Repository pattern")).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Close" }));
    await waitFor(() => expect(document.activeElement).toBe(trigger));
  });

  it("keeps direct glob add in an advanced section", () => {
    renderRepoSettings({
      repos: [],
      onUpdate: vi.fn(),
    });

    const summary = screen.getByText("Advanced: add provider-scoped repo or tracking glob directly");
    expect(summary).toBeTruthy();
    expect(summary.closest("details")?.hasAttribute("open")).toBe(false);
  });

  it("forwards add/refresh through the settings API", async () => {
    mockAddRepo.mockResolvedValue(settingsResponse());
    mockRefreshRepo.mockResolvedValue(settingsResponse());

    renderRepoSettings({
      repos: [
        {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "*",
          repo_path: "acme/*",
          is_glob: true,
          hidden_from_ui: false,
          issue_pr_references: false,
          matched_repo_count: 1,
        },
      ],
      onUpdate: vi.fn(),
    });

    const input = screen.getByPlaceholderText("provider/owner/name");
    await fireEvent.input(input, {
      target: { value: "github/acme/widget" },
    });
    await fireEvent.keyDown(input, { key: "Enter", keyCode: 229 });
    expect(mockAddRepo).not.toHaveBeenCalled();
    await fireEvent.click(screen.getByRole("button", { name: "Add" }));
    expect(mockAddRepo).toHaveBeenCalledWith("acme", "widget", {
      provider: "github",
    });

    await fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    expect(mockRefreshRepo).toHaveBeenCalledWith("acme", "*", {
      provider: "github",
      host: "github.com",
    });
  });

  it("accepts non-GitHub providers, GitLab subgroups, and custom hosts in direct add", async () => {
    mockAddRepo.mockResolvedValue(settingsResponse());
    renderRepoSettings({ repos: [], onUpdate: vi.fn() });

    const input = screen.getByPlaceholderText("provider/owner/name");
    const addButton = screen.getByRole("button", { name: "Add" });

    await fireEvent.input(input, { target: { value: "gitlab/acme/sub/widget" } });
    await fireEvent.click(addButton);
    expect(mockAddRepo).toHaveBeenLastCalledWith("acme/sub", "widget", { provider: "gitlab" });

    await fireEvent.input(input, { target: { value: "gl/acme/sub/widget" } });
    await fireEvent.click(addButton);
    expect(mockAddRepo).toHaveBeenLastCalledWith("acme/sub", "widget", { provider: "gl" });

    await fireEvent.input(input, { target: { value: "gl/acme.example/sub/widget" } });
    await fireEvent.click(addButton);
    expect(mockAddRepo).toHaveBeenLastCalledWith("acme.example/sub", "widget", { provider: "gl" });

    await fireEvent.input(input, { target: { value: "forgejo/git.example.com/team/tool" } });
    await fireEvent.click(addButton);
    expect(mockAddRepo).toHaveBeenLastCalledWith("team", "tool", {
      provider: "forgejo",
      host: "git.example.com",
    });

    await fireEvent.input(input, { target: { value: "forgejo/team/sub/tool" } });
    await fireEvent.click(addButton);
    expect(screen.getByText('Format: provider/owner/name (or use "Add repositories…" for custom hosts)')).toBeTruthy();
  });

  it("saves a worktree base path for exact repositories", async () => {
    const onUpdate = vi.fn();
    const updatedRepos = [
      {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        worktree_base_path: "/Users/acme/api",
        is_glob: false,
        hidden_from_ui: false,
        issue_pr_references: false,
        matched_repo_count: 1,
      },
    ];
    mockUpdateRepoWorktreeBasePath.mockResolvedValue(settingsResponse(updatedRepos));

    renderRepoSettings({
      repos: [
        {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "api",
          repo_path: "acme/api",
          is_glob: false,
          hidden_from_ui: false,
          issue_pr_references: false,
          matched_repo_count: 1,
        },
      ],
      onUpdate,
    });

    expect(screen.queryByPlaceholderText("~/path/to/existing/clone")).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Configure acme/api" }));
    await fireEvent.click(screen.getByRole("menuitem", { name: "Edit local clone path…" }));

    const path = screen.getByPlaceholderText("~/path/to/existing/clone");
    await fireEvent.input(path, { target: { value: "/Users/acme/api" } });
    await fireEvent.keyDown(path, { key: "Enter", keyCode: 229 });
    expect(mockUpdateRepoWorktreeBasePath).not.toHaveBeenCalled();
    await fireEvent.click(screen.getByRole("button", { name: "Save local clone path for acme/api" }));

    expect(mockUpdateRepoWorktreeBasePath).toHaveBeenCalledWith(
      "acme",
      "api",
      {
        provider: "github",
        host: "github.com",
      },
      "/Users/acme/api",
    );
    await waitFor(() => expect(onUpdate).toHaveBeenCalledWith(updatedRepos));
  });

  it("offers no configure menu on glob rows because visibility and clones are exact-repo settings", () => {
    renderRepoSettings({
      repos: [
        {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "*",
          repo_path: "acme/*",
          is_glob: true,
          issue_pr_references: false,
          matched_repo_count: 3,
          hidden_from_ui: false,
        },
      ],
      onUpdate: vi.fn(),
    });

    expect(screen.queryByRole("button", { name: "Configure acme/* (3)" })).toBeNull();
    expect(screen.queryByRole("button", { name: /^Configure / })).toBeNull();
  });

  it("hides a repository through the settings workflow", async () => {
    const onUpdate = vi.fn();
    const repo = {
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      name: "archive",
      repo_path: "acme/archive",
      is_glob: false,
      issue_pr_references: false,
      matched_repo_count: 1,
      hidden_from_ui: false,
    };
    const updatedRepos = [{ ...repo, hidden_from_ui: true }];
    mockUpdateRepoUIVisibility.mockResolvedValue({ repos: updatedRepos });

    renderRepoSettings({ repos: [repo], onUpdate });
    await fireEvent.click(screen.getByRole("button", { name: "Configure acme/archive" }));
    await fireEvent.click(screen.getByRole("menuitem", { name: "Hide from UI" }));

    expect(mockUpdateRepoUIVisibility).toHaveBeenCalledWith(
      "acme",
      "archive",
      { provider: "github", host: "github.com" },
      true,
    );
    await waitFor(() => expect(onUpdate).toHaveBeenCalledWith(updatedRepos));
  });

  it("preserves confirmed visibility after a failed update", async () => {
    mockUpdateRepoUIVisibility.mockRejectedValue(new Error("could not save visibility"));
    const onUpdate = vi.fn();
    const repo = {
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      name: "archive",
      repo_path: "acme/archive",
      is_glob: false,
      issue_pr_references: false,
      matched_repo_count: 1,
      hidden_from_ui: true,
    };

    renderRepoSettings({ repos: [repo], onUpdate });
    const gear = screen.getByRole("button", { name: "Configure acme/archive" });
    await fireEvent.click(gear);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Show in UI" }));

    await waitFor(() =>
      expect(flash.getFlash()).toMatchObject({ message: "could not save visibility", tone: "danger" }),
    );
    expect(onUpdate).not.toHaveBeenCalled();
    await fireEvent.click(gear);
    expect(screen.getByRole("menuitem", { name: "Show in UI" })).toBeTruthy();
  });

  it("keeps the gear available while disabling a pending visibility action", async () => {
    mockUpdateRepoUIVisibility.mockReturnValue(new Promise(() => {}));
    const repo = {
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      name: "archive",
      repo_path: "acme/archive",
      is_glob: false,
      issue_pr_references: false,
      matched_repo_count: 1,
      hidden_from_ui: false,
    };

    renderRepoSettings({ repos: [repo], onUpdate: vi.fn() });
    const gear = screen.getByRole("button", { name: "Configure acme/archive" });
    await fireEvent.click(gear);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Hide from UI" }));

    expect((gear as HTMLButtonElement).disabled).toBe(false);
    await fireEvent.click(gear);
    expect((screen.getByRole("menuitem", { name: "Hide from UI" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("promotes a glob match to an exact repository with a local clone path", async () => {
    const onUpdate = vi.fn();
    const addedRepos = [
      {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "*",
        repo_path: "acme/*",
        is_glob: true,
        hidden_from_ui: false,
        issue_pr_references: false,
        matched_repo_count: 1,
      },
      {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        is_glob: false,
        hidden_from_ui: false,
        issue_pr_references: false,
        matched_repo_count: 1,
      },
    ];
    const promotedRepos = [
      {
        ...addedRepos[0]!,
      },
      {
        ...addedRepos[1]!,
        worktree_base_path: "/Users/acme/api",
      },
    ];
    mockPreviewRepos.mockResolvedValue({
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      pattern: "*",
      repos: [
        {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "api",
          repo_path: "acme/api",
          description: "HTTP API",
          private: false,
          fork: false,
          pushed_at: null,
          never_pushed: false,
          already_configured: false,
        },
      ],
    });
    mockPromoteRepo.mockResolvedValue(settingsResponse(promotedRepos));

    renderRepoSettings({
      repos: [
        {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "*",
          repo_path: "acme/*",
          is_glob: true,
          hidden_from_ui: false,
          issue_pr_references: false,
          matched_repo_count: 1,
        },
      ],
      onUpdate,
    });

    await fireEvent.click(screen.getByRole("button", { name: "Promote glob repository acme/*" }));
    await screen.findByRole("dialog", { name: "Promote wildcard repository" });
    expect(screen.getByRole("radiogroup", { name: "Wildcard matches" })).toBeTruthy();
    await screen.findByText("acme/api");
    const path = screen.getByLabelText("Local clone path for acme/api");
    await fireEvent.input(path, { target: { value: "/Users/acme/api" } });
    await fireEvent.keyDown(path, { key: "Enter", keyCode: 229 });
    expect(mockPromoteRepo).not.toHaveBeenCalled();
    await fireEvent.click(screen.getByRole("button", { name: "Promote repository" }));

    expect(mockPreviewRepos).toHaveBeenCalledWith("acme", "*", {
      provider: "github",
      host: "github.com",
    });
    expect(mockPromoteRepo).toHaveBeenCalledWith(
      {
        provider: "github",
        host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
      },
      "/Users/acme/api",
      false,
    );
    await waitFor(() => expect(onUpdate).toHaveBeenCalledWith(promotedRepos));
    expect(mockRefreshSyncStatus).toHaveBeenCalled();
  });

  it("focuses the promote search while wildcard matches are loading", async () => {
    let resolvePreview: ((value: RepoPreviewResponse) => void) | undefined;
    mockPreviewRepos.mockReturnValue(
      new Promise((resolve) => {
        resolvePreview = resolve;
      }),
    );

    renderRepoSettings({
      repos: [
        {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "*",
          repo_path: "acme/*",
          is_glob: true,
          hidden_from_ui: false,
          issue_pr_references: false,
          matched_repo_count: 1,
        },
      ],
      onUpdate: vi.fn(),
    });

    await fireEvent.click(screen.getByRole("button", { name: "Promote glob repository acme/*" }));
    await screen.findByRole("dialog", { name: "Promote wildcard repository" });
    const searchInput = screen.getByPlaceholderText("Filter repositories...");

    await waitFor(() => expect(document.activeElement).toBe(searchInput));

    resolvePreview?.({
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      pattern: "*",
      repos: [
        {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "api",
          repo_path: "acme/api",
          description: "HTTP API",
          private: false,
          fork: false,
          pushed_at: null,
          never_pushed: false,
          already_configured: false,
        },
      ],
    });
    await screen.findByText("acme/api");
  });

  it("keeps the promotion open when saving the local clone path fails", async () => {
    const onUpdate = vi.fn();
    mockPreviewRepos.mockResolvedValue({
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      pattern: "*",
      repos: [
        {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "api",
          repo_path: "acme/api",
          description: "HTTP API",
          private: false,
          fork: false,
          pushed_at: null,
          never_pushed: false,
          already_configured: false,
        },
      ],
    });
    mockPromoteRepo.mockRejectedValue(new Error("path does not exist"));

    renderRepoSettings({
      repos: [
        {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "*",
          repo_path: "acme/*",
          is_glob: true,
          hidden_from_ui: false,
          issue_pr_references: false,
          matched_repo_count: 1,
        },
      ],
      onUpdate,
    });

    await fireEvent.click(screen.getByRole("button", { name: "Promote glob repository acme/*" }));
    await screen.findByText("acme/api");
    await fireEvent.input(screen.getByLabelText("Local clone path for acme/api"), {
      target: { value: "/missing/api" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Promote repository" }));

    await waitFor(() => expect(mockPromoteRepo).toHaveBeenCalled());
    await waitFor(() => expect(flash.getFlash()).toMatchObject({ message: "path does not exist", tone: "danger" }));
    expect(screen.queryByText("path does not exist")).toBeNull();
    expect(onUpdate).not.toHaveBeenCalled();
    expect(mockRefreshSyncStatus).not.toHaveBeenCalled();
  });

  it("updates repos and refreshes sync status after import", async () => {
    const importedRepos = [
      {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        is_glob: false,
        hidden_from_ui: false,
        issue_pr_references: false,
        matched_repo_count: 1,
      },
    ];
    const onUpdate = vi.fn();
    mockPreviewRepos.mockResolvedValue({
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      pattern: "*",
      repos: [
        {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "api",
          repo_path: "acme/api",
          description: "HTTP API",
          private: false,
          fork: false,
          pushed_at: null,
          never_pushed: false,
          already_configured: false,
        },
      ],
    });
    mockBulkAddRepos.mockResolvedValue(settingsResponse(importedRepos));
    renderRepoSettings({
      repos: [],
      onUpdate,
    });

    await fireEvent.click(screen.getByRole("button", { name: "Add repositories…" }));
    await fireEvent.input(screen.getByLabelText("Repository pattern"), {
      target: { value: "acme/*" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    await screen.findByText("acme/api");
    await fireEvent.click(screen.getByRole("button", { name: "Add selected repositories" }));

    await waitFor(() => expect(onUpdate).toHaveBeenCalledWith(importedRepos));
    expect(mockRefreshSyncStatus).toHaveBeenCalled();
  });

  it("shows singular and plural open counts", async () => {
    const rows = [untrackedOpen("acme", "repo", 12), untrackedOpen("acme", "widgets", 1)];
    mockListUntrackedOpens.mockResolvedValue(rows);
    renderRepoSettings({ repos: [], onUpdate: vi.fn() });

    await screen.findByText("Suggested from links you opened");
    expect(screen.getAllByRole("button", { name: /^Add acme\// })).toHaveLength(2);
    expect(screen.getByText("Opened 12 times · last just now")).toBeTruthy();
    expect(screen.getByText("Opened once · last just now")).toBeTruthy();
  });

  it("adds a suggested repository for its provider", async () => {
    mockListUntrackedOpens.mockResolvedValue([
      { ...untrackedOpen("acme", "widgets", 4), provider: "gitlab", host: "gitlab.example.com" },
      untrackedOpen("acme", "tools", 2),
    ]);
    let resolveAdd: (value: unknown) => void = () => {};
    mockBulkAddRepos.mockReturnValue(
      new Promise((resolve) => {
        resolveAdd = resolve;
      }),
    );
    const onUpdate = vi.fn();
    renderRepoSettings({ repos: [], onUpdate });

    await fireEvent.click(await screen.findByRole("button", { name: "Add acme/widgets" }));
    const pending = screen.getByRole("button", { name: "Add acme/widgets" });
    expect(pending.textContent?.trim()).toBe("Adding…");
    expect((pending as HTMLButtonElement).disabled).toBe(true);
    expect(mockBulkAddRepos).toHaveBeenCalledWith([
      { provider: "gitlab", host: "gitlab.example.com", owner: "acme", name: "widgets", repo_path: "acme/widgets" },
    ]);
    const second = screen.getByRole("button", { name: "Add acme/tools" });
    expect((second as HTMLButtonElement).disabled).toBe(true);

    resolveAdd(settingsResponse([exactRepo("acme", "widgets")]));
    await waitFor(() => expect(onUpdate).toHaveBeenCalledWith([exactRepo("acme", "widgets")]));
    expect(mockRefreshSyncStatus).toHaveBeenCalled();

    const failed = Promise.withResolvers<ReturnType<typeof settingsResponse>>();
    mockBulkAddRepos.mockReturnValueOnce(failed.promise);
    await fireEvent.click(screen.getByRole("button", { name: "Add acme/tools" }));
    failed.reject(new Error("repository not found"));
    await waitFor(() => expect(flash.getFlash()).toMatchObject({ message: "repository not found", tone: "danger" }));
    expect((screen.getByRole("button", { name: "Add acme/tools" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("names the host of tracked and suggested repositories that share a name", async () => {
    const east = { ...exactRepo("acme", "widgets"), platform_host: "east.example.com" };
    const west = { ...exactRepo("acme", "widgets"), platform_host: "west.example.com" };
    mockListUntrackedOpens.mockResolvedValueOnce([
      { ...untrackedOpen("acme", "widgets", 2), host: west.platform_host },
    ]);
    const view = renderRepoSettings({ repos: [east, exactRepo("acme", "api")], onUpdate: vi.fn() });

    await screen.findByRole("button", { name: "Add west.example.com/acme/widgets" });
    expect(screen.getByText("east.example.com/acme/widgets")).toBeTruthy();
    expect(screen.getByText("acme/api")).toBeTruthy();

    mockListUntrackedOpens.mockResolvedValueOnce([]);
    await view.rerender({ component: RepoSettings, componentProps: { repos: [east, west], onUpdate: vi.fn() } });

    await waitFor(() => expect(screen.queryByText("Suggested from links you opened")).toBeNull());
    for (const host of ["east.example.com", "west.example.com"]) {
      expect(screen.getByText(`${host}/acme/widgets`)).toBeTruthy();
      expect(screen.getByRole("button", { name: `Configure ${host}/acme/widgets` })).toBeTruthy();
      expect(screen.getByRole("button", { name: `Remove ${host}/acme/widgets` })).toBeTruthy();
    }
  });

  it("refetches suggestions when another control changes the tracked list", async () => {
    mockListUntrackedOpens.mockResolvedValueOnce([
      untrackedOpen("acme", "widgets", 4),
      untrackedOpen("acme", "tools", 2),
    ]);
    const view = renderRepoSettings({ repos: [], onUpdate: vi.fn() });
    await screen.findByRole("button", { name: "Add acme/widgets" });

    mockListUntrackedOpens.mockResolvedValueOnce([untrackedOpen("acme", "tools", 2)]);
    await view.rerender({
      component: RepoSettings,
      componentProps: {
        repos: [
          {
            ...exactRepo("acme", "w*"),
            is_glob: true,
            hidden_from_ui: false,
            issue_pr_references: false,
            repo_path: "acme/w*",
          },
        ],
        onUpdate: vi.fn(),
      },
    });

    await waitFor(() => expect(screen.queryByRole("button", { name: "Add acme/widgets" })).toBeNull());
    expect(mockListUntrackedOpens).toHaveBeenCalledTimes(2);
    expect(screen.getByRole("button", { name: "Add acme/tools" })).toBeTruthy();
    mockListUntrackedOpens.mockRejectedValueOnce(new Error("offline"));
    await view.rerender({
      component: RepoSettings,
      componentProps: { repos: [exactRepo("acme", "other")], onUpdate: vi.fn() },
    });
    await waitFor(() => expect(screen.queryByText("Suggested from links you opened")).toBeNull());
  });
});
