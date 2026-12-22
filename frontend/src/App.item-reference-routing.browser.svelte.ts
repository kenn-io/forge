// Timeline references resolve tracked repositories inside Forge.
//
// Seed parity (internal/testutil/fixtures.go): acme/widgets#1 carries
// cross_referenced events to the tracked acme/tools#1 and the untracked
// other/repo#77.

import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";

import { settleUntypedItemRoute } from "./lib/utils/itemRefHandler.js";
import { renderMarkdown } from "./lib/utils/markdown.js";
import { mountBrowserApp, resetKeyboardModuleState, type MountedBrowserApp } from "./test/browserAppHarness.js";
import { jsonResponse, type MockRouteOverride } from "./test/mockApiFetch.js";

// Records the lookups, which run for real, so that a test can wait for one to end.
vi.mock("./lib/utils/itemRefHandler.js", { spy: true });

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
    delete window.__KENN_FORGE_FORCE_MOBILE_ROUTES__;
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

  describe("a #number link opened from its address", () => {
    const lookupRuns = vi.mocked(settleUntypedItemRoute);
    beforeEach(() => void lookupRuns.mockClear());

    const issue = { number: 7, item_type: "issue", repo_tracked: true };
    const pull = { number: 7, item_type: "pr", repo_tracked: true };
    const problem = (status: number, code: string) => jsonResponse({ status, code, title: code, detail: code }, status);

    async function open(provider: string, host: string, resolve: () => Response | Promise<Response>): Promise<string> {
      const html = await renderMarkdown("Fixed by #7", {
        provider,
        platformHost: host,
        owner: "acme",
        name: "widgets",
        repoPath: "acme/widgets",
      });
      const link = new DOMParser().parseFromString(html, "text/html").querySelector("a.item-ref")!;
      const address = link.getAttribute("href")!;
      mounted = await mountBrowserApp(address, {
        overrides: [(req) => (/\/repo\/\w+\/acme\/widgets\/resolve\/7$/.test(req.url.pathname) ? resolve() : null)],
      });
      return address;
    }

    const currentAddress = () => window.location.pathname + window.location.search;
    const issueReads = () =>
      mounted!.api.requests.filter((r) => /\/issues\/\w+\/acme\/widgets\/7(\/|$)/.test(r.url.pathname));

    it.each([
      ["github", "github.com", "/pulls/github/acme/widgets/7"],
      ["github", "ghe.example.com", "/host/ghe.example.com/pulls/github/acme/widgets/7"],
      ["forgejo", "code.example.com", "/host/code.example.com/pulls/forgejo/acme/widgets/7"],
      ["gitea", "git.example.com", "/host/git.example.com/pulls/gitea/acme/widgets/7"],
      ["bitbucket", "bitbucket.org", "/pulls/bitbucket/acme/widgets/7"],
    ])("opens a %s pull request on %s without reading it as an issue", async (provider, host, address) => {
      const entries = window.history.length;
      await open(provider, host, () => jsonResponse(pull));

      await vi.waitFor(() => expect(currentAddress()).toBe(address), WAIT);
      expect(window.history.length).toBe(entries);
      expect(issueReads()).toEqual([]);
    });

    it("opens a pull request in the phone shell", async () => {
      window.__KENN_FORGE_FORCE_MOBILE_ROUTES__ = true;
      await page.viewport(390, 844);
      await open("github", "github.com", () => jsonResponse(pull));

      await vi.waitFor(
        () => expect(document.querySelector(".mobile-detail-header__badge")?.textContent?.trim()).toBe("PR #7"),
        WAIT,
      );
      expect(currentAddress()).toBe("/pulls/github/acme/widgets/7");
    });

    const anyIssueRead = () =>
      mounted!.api.requests.filter((r) => /\/issues\/github\/acme\/widgets\/\d+$/.test(r.url.pathname));

    it("offers nothing else to select while the lookup runs", async () => {
      const lookup = Promise.withResolvers<Response>();
      await open("github", "github.com", () => lookup.promise);
      await vi.waitFor(
        () => expect(mounted!.api.requests.some((r) => r.url.pathname === "/api/v1/issues")).toBe(true),
        WAIT,
      );
      await expect.element(page.getByRole("status", { name: "Loading" })).toBeVisible();
      await userEvent.keyboard("j");

      expect(document.querySelector(".issue-item, .app-top-bar")).toBeNull();
      expect(anyIssueRead()).toEqual([]);
      lookup.resolve(jsonResponse(pull));
      await vi.waitFor(() => expect(currentAddress()).toBe("/pulls/github/acme/widgets/7"), WAIT);
      expect(anyIssueRead()).toEqual([]);
    });

    it("keeps an item opened from the command palette when the lookup answers later", async () => {
      const lookup = Promise.withResolvers<Response>();
      const resolve = vi.fn(() => lookup.promise);
      await open("github", "github.com", resolve);
      await vi.waitFor(() => expect(resolve).toHaveBeenCalledTimes(1), WAIT);
      const run = lookupRuns.mock.results[0]!.value as ReturnType<typeof settleUntypedItemRoute>;
      await userEvent.keyboard("{Control>}k{/Control}");
      await userEvent.keyboard("Add browser regression coverage");
      await page.getByRole("dialog", { name: "Command palette" }).getByText("Add browser regression coverage").click();
      await userEvent.keyboard("{Enter}");
      await vi.waitFor(() => expect(currentAddress()).toBe("/pulls/github/acme/widgets/42"), WAIT);

      lookup.resolve(jsonResponse(pull));
      await run.exit;
      expect(currentAddress()).toBe("/pulls/github/acme/widgets/42");
      await vi.waitFor(() => expect(detailTitle()).toContain("Add browser regression coverage"), WAIT);
    });

    it("looks the number up once when the layout changes from phone to desktop", async () => {
      window.__KENN_FORGE_FORCE_MOBILE_ROUTES__ = true;
      await page.viewport(390, 844);
      const lookup = Promise.withResolvers<Response>();
      await open("github", "github.com", () => lookup.promise);
      await expect.element(page.getByRole("status", { name: "Loading" })).toBeVisible();
      // The menu holds "Open desktop view", which rewrites the address.
      expect(document.querySelector("button[aria-label='Menu']")).toBeNull();
      const phoneType = () => document.documentElement.classList.contains("kit-type-touch");
      expect(phoneType()).toBe(true);

      window.__KENN_FORGE_FORCE_MOBILE_ROUTES__ = false;
      await page.viewport(1280, 900);
      await vi.waitFor(() => expect(phoneType()).toBe(false), WAIT);
      expect(lookupRuns).toHaveBeenCalledTimes(1);
      lookup.resolve(jsonResponse(pull));
      await vi.waitFor(() => expect(currentAddress()).toBe("/pulls/github/acme/widgets/7"), WAIT);
      expect(lookupRuns).toHaveBeenCalledTimes(1);
    });

    it.each([
      ["an issue", () => jsonResponse(issue)],
      ["a number that does not exist", () => problem(404, "notFound")],
      ["a repository Forge does not track", () => jsonResponse({ number: 7, repo_tracked: false })],
    ])("shows the issue page for %s", async (_case, resolve) => {
      await open("github", "github.com", resolve);

      await vi.waitFor(() => expect(currentAddress()).toBe("/issues/github/acme/widgets/7"), WAIT);
      await vi.waitFor(() => expect(issueReads()).not.toEqual([]), WAIT);
    });

    it("keeps the address when the lookup fails, so a reload tries again", async () => {
      const address = await open("github", "github.com", () => problem(502, "upstreamError"));

      await vi.waitFor(
        () =>
          expect(document.querySelector("[role='alert']")?.textContent).toContain(
            "Could not open acme/widgets#7. Try again.",
          ),
        WAIT,
      );
      expect(currentAddress()).toBe(address);
      expect(issueReads()).toEqual([]);
    });

    it("keeps Reload on a narrow screen beside a long repository name", async () => {
      await page.viewport(360, 640);
      mounted = await mountBrowserApp(
        "/issues/github/acme/infrastructure_automation_configuration_management_tools/42?type=unknown",
        { overrides: [(req) => (req.url.pathname.endsWith("/resolve/42") ? problem(502, "upstreamError") : null)] },
      );

      await expect.element(page.getByRole("button", { name: "Reload" })).toBeInViewport({ ratio: 1 });
    });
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
