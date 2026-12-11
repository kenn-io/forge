// Timeline references resolve tracked repositories inside Forge. An untracked
// reference offers to add its repository, then opens the item.
//
// Seed parity (internal/testutil/fixtures.go): acme/widgets#1 carries
// cross_referenced events to the tracked acme/tools#1 and the untracked
// other/repo#77.

import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";

import { mountBrowserApp, resetKeyboardModuleState, type MountedBrowserApp } from "./test/browserAppHarness.js";
import { jsonResponse, type MockRouteOverride } from "./test/mockApiFetch.js";
import { navigate } from "./lib/stores/router.svelte.js";

const WAIT = 10_000;

function repoRef(owner: string, name: string) {
  return {
    provider: "github",
    platform_host: "github.com",
    repo_path: `${owner}/${name}`,
    owner,
    name,
    capabilities: {
      read_repositories: true,
      read_merge_requests: true,
      read_issues: true,
      read_comments: true,
      state_mutation: true,
    },
  };
}

function crossRefEvent(id: number, owner: string, name: string, number: number, title: string, author: string) {
  return {
    ID: id,
    MergeRequestID: 1001,
    PlatformID: 8000 + id,
    EventType: "cross_referenced",
    Author: author,
    Body: "",
    Summary: `Referenced from ${owner}/${name}#${number}`,
    MetadataJSON: JSON.stringify({
      source_type: "PullRequest",
      source_owner: owner,
      source_repo: name,
      source_number: number,
      source_title: title,
      source_url: `https://github.com/${owner}/${name}/pull/${number}`,
      is_cross_repository: true,
      will_close_target: false,
    }),
    DedupeKey: `w1-cross-${owner}-${name}-${number}`,
    CreatedAt: "2026-03-30T14:00:00Z",
    ThreadID: null,
    Resolvable: false,
    Resolved: false,
  };
}

function pullDetail(owner: string, name: string, number: number, title: string, events: unknown[]) {
  return {
    merge_request: {
      ID: 1000 + number,
      RepoID: name === "tools" ? 2 : 1,
      GitHubID: 1100 + number,
      Number: number,
      URL: `https://github.com/${owner}/${name}/pull/${number}`,
      Title: title,
      Author: "alice",
      State: "open",
      IsDraft: false,
      MergeableState: "clean",
      Body: "",
      HeadBranch: "feature/x",
      BaseBranch: "main",
      Additions: 10,
      Deletions: 1,
      CommentCount: 0,
      ReviewDecision: "",
      CIStatus: "success",
      CIChecksJSON: "[]",
      CreatedAt: "2026-03-29T14:00:00Z",
      UpdatedAt: "2026-03-30T14:00:00Z",
      LastActivityAt: "2026-03-30T14:00:00Z",
      MergedAt: null,
      ClosedAt: null,
      Starred: false,
      repo_owner: owner,
      repo_name: name,
      platform_host: "github.com",
      platform_head_sha: `${number}aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa${number}`,
      repo: repoRef(owner, name),
      worktree_links: [],
    },
    repo: repoRef(owner, name),
    events,
    repo_owner: owner,
    repo_name: name,
    platform_host: "github.com",
    platform_head_sha: `${number}aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa${number}`,
    reviewed_head_sha: `${number}aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa${number}`,
    detail_loaded: true,
    detail_fetched_at: "2026-03-30T14:00:00Z",
    worktree_links: [],
  };
}

const widgetsEvents = [
  crossRefEvent(1, "acme", "tools", 1, "Add CLI flag parser", "dave"),
  crossRefEvent(2, "other", "repo", 77, "External follow-up PR", "mallory"),
];

function overrides(): MockRouteOverride[] {
  return [
    (req) =>
      req.url.pathname === "/api/v1/repos"
        ? jsonResponse(
            ["widgets", "tools"].map((Name, index) => ({
              ID: index + 1,
              PlatformRepoID: 1001 + index,
              Owner: "acme",
              Name,
              Platform: "github",
              PlatformHost: "github.com",
              AllowSquashMerge: true,
              AllowMergeCommit: true,
              AllowRebaseMerge: true,
              ViewerCanMerge: true,
              LastSyncStartedAt: null,
              LastSyncCompletedAt: null,
              LastSyncError: "",
              CreatedAt: "2026-03-01T00:00:00Z",
            })),
          )
        : null,
    // Match the detail GET and the background /sync/async POST so the sync does
    // not 404 against the default fixtures and clobber the loaded detail.
    (req) =>
      /^\/api\/v1\/pulls\/github\/acme\/widgets\/1(\/sync\/async)?$/.test(req.url.pathname)
        ? jsonResponse(pullDetail("acme", "widgets", 1, "Add widget caching layer", widgetsEvents))
        : null,
    (req) =>
      /^\/api\/v1\/pulls\/github\/acme\/tools\/1(\/sync\/async)?$/.test(req.url.pathname)
        ? jsonResponse(pullDetail("acme", "tools", 1, "Add CLI flag parser", []))
        : null,
    (req) =>
      req.method === "POST" && req.url.pathname === "/api/v1/repo/github/acme/tools/resolve/1"
        ? jsonResponse({ number: 1, item_type: "pr", repo_tracked: true })
        : null,
    (req) =>
      req.method === "POST" && req.url.pathname === "/api/v1/repo/github/other/repo/resolve/77"
        ? jsonResponse({ number: 77, item_type: "pr", repo_tracked: false })
        : null,
  ];
}

function detailTitle(): string {
  return document.querySelector(".pull-detail .detail-title")?.textContent ?? "";
}

describe("item references through the timeline", () => {
  vi.setConfig({ testTimeout: 30_000 });

  let mounted: MountedBrowserApp | null = null;

  beforeEach(async () => {
    await page.viewport(1280, 900);
  });

  afterEach(async () => {
    mounted?.unmount();
    mounted = null;
    vi.restoreAllMocks();
    localStorage.clear();
    await resetKeyboardModuleState();
  });

  it("routes a tracked cross-repository reference internally", async () => {
    mounted = await mountBrowserApp("/pulls/github/acme/widgets/1", { overrides: overrides() });
    await vi.waitFor(() => expect(detailTitle()).toContain("Add widget caching layer"), WAIT);

    await page.getByRole("link", { name: "Add CLI flag parser", exact: false }).click();

    await vi.waitFor(() => expect(window.location.pathname).toBe("/pulls/github/acme/tools/1"), WAIT);
    await vi.waitFor(() => expect(detailTitle()).toContain("Add CLI flag parser"), WAIT);
    expect(mounted.api.requests.some((r) => r.url.pathname === "/api/v1/repo/github/acme/tools/resolve/1")).toBe(true);
  });

  // Answers the add and the resolve for other/repo, and the pull request read
  // once added; until then the read says the repository isn't tracked.
  function addOverrides(pullRead: () => Response | Promise<Response> = () => otherPull()) {
    let added = false;
    return [
      (req: { method: string; url: URL }) => {
        if (req.method === "POST" && req.url.pathname === "/api/v1/repos/bulk") {
          added = true;
          return jsonResponse(
            {
              repos: [
                {
                  provider: "github",
                  platform_host: "github.com",
                  owner: "other",
                  name: "repo",
                  repo_path: "other/repo",
                },
              ],
            },
            201,
          );
        }
        if (req.method === "POST" && req.url.pathname === "/api/v1/repo/github/other/repo/resolve/77")
          return jsonResponse({ number: 77, item_type: "pr", repo_tracked: added });
        if (!/^\/api\/v1\/pulls\/github\/other\/repo\/77(\/sync\/async)?$/.test(req.url.pathname)) return null;
        if (added) return pullRead();
        return jsonResponse({ status: 404, code: "repoNotFound", title: "Not Found", detail: "repo not found" }, 404);
      },
      ...overrides(),
    ];
  }

  function otherPull(): Response {
    return jsonResponse(pullDetail("other", "repo", 77, "External follow-up PR", []));
  }

  it("adds an untracked cross-repository reference's repository and opens it", async () => {
    mounted = await mountBrowserApp("/pulls/github/acme/widgets/1", { overrides: addOverrides() });
    await vi.waitFor(() => expect(detailTitle()).toContain("Add widget caching layer"), WAIT);

    await page.getByRole("link", { name: "External follow-up PR", exact: false }).click();
    await page.getByRole("button", { name: "Add and open" }).click();

    await vi.waitFor(() => expect(window.location.pathname).toBe("/pulls/github/other/repo/77"), WAIT);
    await vi.waitFor(() => expect(detailTitle()).toContain("External follow-up PR"), WAIT);
    const bulk = mounted.api.requests.find((r) => r.url.pathname === "/api/v1/repos/bulk");
    expect(JSON.parse(bulk?.bodyText ?? "{}")).toEqual({
      repos: [{ provider: "github", host: "github.com", owner: "other", name: "repo", repo_path: "other/repo" }],
    });
  });

  it("adds an untracked pull request's repository from its page and shows loading until it opens", async () => {
    const release = Promise.withResolvers<void>();
    mounted = await mountBrowserApp("/pulls/github/acme/widgets/1", {
      overrides: addOverrides(async () => {
        await release.promise;
        return otherPull();
      }),
    });
    await vi.waitFor(() => expect(detailTitle()).toContain("Add widget caching layer"), WAIT);

    navigate("/pulls/github/other/repo/77");
    await page.getByRole("button", { name: "Add other/repo" }).click();

    await vi.waitFor(() => expect(document.body.textContent).toContain("Loading…"), WAIT);
    expect(detailTitle()).not.toContain("Add widget caching layer");
    release.resolve();
    await vi.waitFor(() => expect(detailTitle()).toContain("External follow-up PR"), WAIT);
  });

  it("saves a newly added item as a workspace target", async () => {
    const workspace = {
      id: "ws-1",
      repo: repoRef("acme", "widgets"),
      platform_host: "github.com",
      repo_owner: "acme",
      repo_name: "widgets",
      item_type: "pull_request",
      item_number: 1,
      source_item_visible: true,
      git_head_ref: "feature/x",
      worktree_path: "/tmp/worktrees/ws-1",
      tmux_session: "kenn-forge-ws-1",
      status: "ready",
      enrichment_status: "fresh",
      created_at: "2026-03-30T14:00:00Z",
    };
    const initial = pullDetail("acme", "widgets", 1, "Add widget caching layer", []);
    initial.merge_request.Body = "See [follow-up](https://github.com/other/repo/pull/77).";
    localStorage.setItem("kenn-forge-workspace-sidebar-open", "true");
    localStorage.setItem("kenn-forge-workspace-sidebar-tab:ws-1", "pr");
    mounted = await mountBrowserApp("/terminal/ws-1", {
      overrides: [
        (req) => {
          const path = req.url.pathname;
          if (path === "/api/v1/workspaces") return jsonResponse({ workspaces: [workspace] });
          if (path === "/api/v1/workspaces/ws-1") return jsonResponse(workspace);
          if (path === "/api/v1/workspaces/ws-1/runtime") return jsonResponse({ launch_targets: [], sessions: [] });
          if (req.method === "PUT" && path === "/api/v1/workspaces/ws-1/targets") return jsonResponse({});
          if (path === "/api/v1/repo/github/other/repo") {
            return jsonResponse({ ID: 3, PlatformRepoID: 1003, Owner: "other", Name: "repo", Platform: "github" });
          }
          if (/^\/api\/v1\/pulls\/github\/acme\/widgets\/1(\/sync(?:\/async)?)?$/.test(path))
            return jsonResponse(initial);
          return null;
        },
        ...addOverrides(),
      ],
    });

    const sidebar = page.getByRole("region", { name: "Workspace details pane" });
    await sidebar.getByRole("link", { name: "follow-up", exact: false }).click();
    await page.getByRole("button", { name: "Add and open" }).click();

    await expect.element(sidebar.getByRole("heading", { name: "External follow-up PR", exact: true })).toBeVisible();
    await vi.waitFor(() => {
      const saved = mounted!.api.requests.filter(
        (r) => r.method === "PUT" && r.url.pathname === "/api/v1/workspaces/ws-1/targets",
      );
      expect(saved.map((r) => JSON.parse(r.bodyText ?? "{}").number)).toEqual([77]);
    }, WAIT);
  });

  it.each([
    ["pr", "https://github.com/acme/tools/pull/1", "Add CLI flag parser"],
    ["issue", "https://github.com/acme/widgets/issues/7", "Theme toggle does not stick"],
  ] as const)("keeps a linked %s inside the current workspace", async (itemType, url, title) => {
    const workspace = {
      id: "ws-1",
      repo: repoRef("acme", "widgets"),
      platform_host: "github.com",
      repo_owner: "acme",
      repo_name: "widgets",
      item_type: "pull_request",
      item_number: 1,
      source_item_visible: true,
      git_head_ref: "feature/x",
      worktree_path: "/tmp/worktrees/ws-1",
      tmux_session: "kenn-forge-ws-1",
      status: "ready",
      enrichment_status: "fresh",
      created_at: "2026-03-30T14:00:00Z",
    };
    const initial = pullDetail("acme", "widgets", 1, "Add widget caching layer", widgetsEvents);
    initial.merge_request.Body = `See [linked item](${url}).`;
    localStorage.setItem("kenn-forge-workspace-sidebar-open", "true");
    localStorage.setItem("kenn-forge-workspace-sidebar-tab:ws-1", "pr");
    mounted = await mountBrowserApp("/terminal/ws-1", {
      overrides: [
        (req) => {
          const path = req.url.pathname;
          if (path === "/api/v1/workspaces") return jsonResponse({ workspaces: [workspace] });
          if (path === "/api/v1/workspaces/ws-1") return jsonResponse(workspace);
          if (path === "/api/v1/workspaces/ws-1/runtime") return jsonResponse({ launch_targets: [], sessions: [] });
          if (/^\/api\/v1\/pulls\/github\/acme\/widgets\/1(\/sync(?:\/async)?)?$/.test(path))
            return jsonResponse(initial);
          if (path === "/api/v1/repo/github/acme/widgets/resolve/7") {
            return jsonResponse({ number: 7, item_type: "issue", repo_tracked: true });
          }
          return null;
        },
        ...overrides(),
      ],
    });

    const sidebar = page.getByRole("region", { name: "Workspace details pane" });
    await sidebar.getByRole("link", { name: itemType === "pr" ? title : "linked item", exact: false }).click();

    await expect.element(sidebar.getByRole("heading", { name: title, exact: true })).toBeVisible();
    expect(window.location.pathname).toBe("/terminal/ws-1");
    expect(
      JSON.parse(localStorage.getItem('kenn-forge-workspace-viewed-items:["self","ws-1"]')!)[itemType].number,
    ).toBe(itemType === "pr" ? 1 : 7);
  });
});
