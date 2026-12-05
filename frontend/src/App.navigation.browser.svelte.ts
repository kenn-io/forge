// Browser-tier reimplementation of part of frontend/tests/e2e-full/navigation.spec.ts.
// What lives here is the app-shell navigation that needs only the activity feed
// and the PR/issue lists: selecting an activity item and returning to it after a
// detour preserves the selection in the URL and reopens the split view, the
// legacy /mail route falls through to Activity, and clicking a list row opens
// the detail pane. The app is mounted for real with those feeds mocked at the
// fetch boundary.
//
// A real Chromium page provides matchMedia/ResizeObserver/IntersectionObserver/
// canvas natively, so the jsdom installAppDomGlobals() shim is gone; the browser
// harness stubs only EventSource.
//
// The cross-mode tab tour (Kata/Docs shells), the Kata-shell specifics, the
// direct Docs loads, and the settings/diff route toggle stay in Playwright:
// they depend on the external mode-shell backends and diff rendering, which
// are full-stack concerns.

import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { tick } from "svelte";

import {
  emitBrowserEventSource,
  mountBrowserApp,
  pressKey,
  resetKeyboardModuleState,
  type MountedBrowserApp,
} from "./test/browserAppHarness.js";
import { jsonResponse, mockSettings, type MockRouteOverride } from "./test/mockApiFetch.js";

const WAIT = 10_000;

function repoRef(owner: string, name: string) {
  return {
    provider: "github",
    platform_host: "github.com",
    repo_path: `${owner}/${name}`,
    owner,
    name,
    capabilities: { read_repositories: true, read_merge_requests: true, read_issues: true, read_comments: true },
  };
}

function pull(owner: string, name: string, number: number, title: string) {
  return {
    ID: 4000 + number,
    RepoID: 1,
    GitHubID: 4100 + number,
    Number: number,
    URL: `https://github.com/${owner}/${name}/pull/${number}`,
    Title: title,
    Author: "alice",
    State: "open",
    IsDraft: false,
    Body: "Related issue #7.",
    HeadBranch: "feature/x",
    BaseBranch: "main",
    Additions: 1,
    Deletions: 0,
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
  };
}

function issueRow(owner: string, name: string, number: number, title: string) {
  return {
    ID: 7000 + number,
    RepoID: 1,
    GitHubID: 7100 + number,
    Number: number,
    URL: `https://github.com/${owner}/${name}/issues/${number}`,
    Title: title,
    Author: "alice",
    State: "open",
    Body: "Related pull request #42.",
    CommentCount: 0,
    LabelsJSON: "[]",
    CreatedAt: "2026-03-28T14:00:00Z",
    UpdatedAt: "2026-03-30T14:00:00Z",
    LastActivityAt: "2026-03-30T14:00:00Z",
    ClosedAt: null,
    Starred: false,
    platform_host: "github.com",
    repo_owner: owner,
    repo_name: name,
    repo: repoRef(owner, name),
  };
}

const pulls = [pull("acme", "widgets", 42, "Add browser regression coverage")];
const issues = [issueRow("acme", "widgets", 7, "Theme toggle does not stick")];

function activityEvent() {
  return {
    id: "pr:42",
    cursor: "pr:42",
    activity_type: "comment",
    author: "marius",
    body_preview: "",
    created_at: "2026-03-30T14:00:00Z",
    item_number: 42,
    item_state: "open",
    item_title: "Add browser regression coverage",
    item_type: "pr",
    item_url: "https://github.com/acme/widgets/pull/42",
    platform_host: "github.com",
    repo_owner: "acme",
    repo_name: "widgets",
    repo: { ...repoRef("acme", "widgets"), capabilities: {} },
  };
}

function flatSettings(): MockRouteOverride {
  return (req) => {
    if (req.method !== "GET" || req.url.pathname !== "/api/v1/settings") return null;
    return jsonResponse({
      ...mockSettings,
      activity: {
        ...mockSettings.activity,
        view_mode: "flat",
        collapse_threads: false,
      },
    });
  };
}

function overrides(): MockRouteOverride[] {
  return [
    flatSettings(),
    (req) =>
      req.method === "GET" && req.url.pathname === "/api/v1/activity"
        ? jsonResponse({ capped: false, items: [activityEvent()] })
        : null,
    (req) => (req.method === "GET" && req.url.pathname === "/api/v1/pulls" ? jsonResponse(pulls) : null),
    (req) => (req.method === "GET" && req.url.pathname === "/api/v1/issues" ? jsonResponse(issues) : null),
    (req) => {
      const pr = req.url.pathname.match(/^\/api\/v1\/pulls\/github\/acme\/widgets\/(\d+)$/);
      if (req.method === "GET" && pr) {
        const found = pulls.find((p) => p.Number === Number(pr[1])) ?? pulls[0]!;
        return jsonResponse({
          merge_request: found,
          repo: repoRef("acme", "widgets"),
          repo_owner: "acme",
          repo_name: "widgets",
          platform_host: "github.com",
          platform_head_sha: found.platform_head_sha,
          reviewed_head_sha: found.platform_head_sha,
          detail_loaded: true,
          detail_fetched_at: "2026-03-30T14:00:00Z",
          worktree_links: [],
        });
      }
      const iss = req.url.pathname.match(/^\/api\/v1\/issues\/github\/acme\/widgets\/(\d+)$/);
      if (req.method === "GET" && iss) {
        const found = issues.find((i) => i.Number === Number(iss[1])) ?? issues[0]!;
        return jsonResponse({
          issue: found,
          repo: repoRef("acme", "widgets"),
          events: [],
          platform_host: "github.com",
          repo_owner: "acme",
          repo_name: "widgets",
          detail_loaded: true,
          detail_fetched_at: "2026-03-30T14:00:00Z",
        });
      }
      return null;
    },
  ];
}

// Look the tab up by role. `page.elementLocator` on a tab builds a selector from the label's
// CSS-generated copy, which names no element.
function viewTab(label: string) {
  return page.getByRole("navigation", { name: "Page", exact: true }).getByRole("button", { name: label, exact: true });
}

describe("view navigation", () => {
  vi.setConfig({ testTimeout: 30_000 });

  let mounted: MountedBrowserApp | null = null;

  beforeEach(async () => {
    await page.viewport(1280, 900);
  });

  afterEach(async () => {
    mounted?.unmount();
    mounted = null;
    localStorage.clear();
    await resetKeyboardModuleState();
  });

  it("returning to Activity from PRs restores the selected item", async () => {
    mounted = await mountBrowserApp("/", { overrides: overrides() });
    await vi.waitFor(() => expect(document.querySelector(".activity-table .activity-row")).not.toBeNull(), WAIT);

    await page.elementLocator(document.querySelector(".activity-table .activity-row")!).click();
    await vi.waitFor(() => expect(document.querySelector(".activity-shell--split")).not.toBeNull(), WAIT);
    expect(window.location.search).toContain("selected=pr%3A");

    await viewTab("PRs").click();
    await vi.waitFor(() => expect(window.location.pathname).toMatch(/^\/pulls\//), WAIT);

    await viewTab("Activity").click();
    await vi.waitFor(() => expect(document.querySelector(".activity-shell--split")).not.toBeNull(), WAIT);
    expect(window.location.search).toContain("selected=pr%3A");
  });

  it("shows cached Activity and Workspaces across Settings while navigation refreshes are held open", async () => {
    const workspace = {
      id: "ws-cached",
      repo: repoRef("acme", "widgets"),
      platform_host: "github.com",
      repo_owner: "acme",
      repo_name: "widgets",
      item_type: "pull_request",
      item_number: 42,
      source_item_visible: true,
      git_head_ref: "feature/cached-navigation",
      worktree_path: "/tmp/ws-cached",
      status: "ready",
      created_at: "2026-03-30T14:00:00Z",
      tmux_activity_source: "unknown",
      tmux_last_output_at: null,
      tmux_working: false,
      mr_title: "Cached workspace",
    };
    let holdRefreshes = false;
    const releases: Array<() => void> = [];
    const heldPaths = new Set<string>();
    const routes: MockRouteOverride = (req) => {
      const path = req.url.pathname;
      if (req.method !== "GET" || (path !== "/api/v1/snapshot" && path !== "/api/v1/activity")) return null;
      const body =
        path === "/api/v1/snapshot"
          ? {
              hosts: [],
              workspaces: [{ ...workspace, mr_title: holdRefreshes ? "Updated workspace" : "Cached workspace" }],
            }
          : { capped: false, items: [activityEvent()] };
      if (!holdRefreshes) return jsonResponse(body);
      heldPaths.add(path);
      return new Response(
        new ReadableStream<Uint8Array>({
          start(controller) {
            releases.push(() => {
              controller.enqueue(new TextEncoder().encode(JSON.stringify(body)));
              controller.close();
            });
          },
        }),
        { headers: { "content-type": "application/json" } },
      );
    };
    mounted = await mountBrowserApp("/", { overrides: [routes, ...overrides()] });
    const activityRow = page.getByText("Add browser regression coverage", { exact: true });
    await expect.element(activityRow).toBeVisible();
    await viewTab("Workspaces").click();
    await expect.element(page.getByText("Cached workspace", { exact: true })).toBeVisible();

    holdRefreshes = true;
    try {
      emitBrowserEventSource("data_changed", {});
      // The hidden feed is only marked stale; returning starts its refresh.
      await viewTab("Activity").click();
      await vi.waitFor(() => expect(heldPaths.has("/api/v1/activity")).toBe(true));
      await expect.element(activityRow).toBeVisible();
      await viewTab("Workspaces").click();
      await vi.waitFor(() => expect(heldPaths.has("/api/v1/snapshot")).toBe(true));
      await expect.element(page.getByText("Cached workspace", { exact: true })).toBeVisible();

      await page.getByTitle("Settings").click();
      await vi.waitFor(() => expect(window.location.pathname).toBe("/settings"), WAIT);
      await viewTab("Workspaces").click();
      await vi.waitFor(() => expect(window.location.pathname).toBe("/workspaces"), WAIT);
      await expect.element(page.getByText("Cached workspace", { exact: true })).toBeVisible();
      expect(page.getByText("Loading workspaces...", { exact: true }).query()).toBeNull();
    } finally {
      holdRefreshes = false;
      releases.forEach((release) => release());
    }
    await expect.element(page.getByText("Updated workspace", { exact: true })).toBeVisible();
  });

  it("returning to Activity from the settings gear restores the selected item", async () => {
    mounted = await mountBrowserApp("/", { overrides: overrides() });
    await vi.waitFor(() => expect(document.querySelector(".activity-table .activity-row")).not.toBeNull(), WAIT);

    await page.elementLocator(document.querySelector(".activity-table .activity-row")!).click();
    await vi.waitFor(() => expect(document.querySelector(".activity-shell--split")).not.toBeNull(), WAIT);
    expect(window.location.search).toContain("selected=pr%3A");

    await page.getByTitle("Settings").click();
    await vi.waitFor(() => expect(window.location.pathname).toBe("/settings"), WAIT);

    await viewTab("Activity").click();
    await vi.waitFor(() => expect(document.querySelector(".activity-shell--split")).not.toBeNull(), WAIT);
    expect(window.location.search).toContain("selected=pr%3A");
  });

  it("opens a new workspace from the global repository cache while its refresh is stalled", async () => {
    let holdRefresh = false;
    let held = false;
    let release = () => {};
    const routes: MockRouteOverride = (req) => {
      if (req.method !== "GET" || req.url.pathname !== "/api/v1/repos") return null;
      const body = [
        {
          ID: 9,
          Platform: "github",
          PlatformHost: "github.com",
          PlatformRepoID: 9,
          Owner: "acme",
          Name: holdRefresh ? "updated-repo" : "cached-only",
        },
      ];
      if (!holdRefresh) return jsonResponse(body);
      held = true;
      return new Response(
        new ReadableStream<Uint8Array>({
          start(controller) {
            release = () => {
              controller.enqueue(new TextEncoder().encode(JSON.stringify(body)));
              controller.close();
            };
          },
        }),
        { headers: { "content-type": "application/json" } },
      );
    };
    mounted = await mountBrowserApp("/workspaces", { overrides: [routes, ...overrides()] });
    await page.getByRole("button", { name: /Select repository:/ }).click();
    await expect.element(page.getByText("cached-only", { exact: true })).toBeVisible();
    pressKey("Escape");

    holdRefresh = true;
    try {
      await page.getByRole("button", { name: "New workspace", exact: true }).click();
      const dialog = page.getByRole("dialog", { name: "New workspace" });
      await vi.waitFor(() => expect(held).toBe(true));
      await expect.element(dialog.getByRole("button", { name: "Filter repositories: acme/cached-only" })).toBeVisible();
      await dialog.getByRole("button", { name: "Filter repositories: acme/cached-only" }).click();
      await expect.element(dialog.getByRole("option", { name: /acme\/cached-only/ })).toBeVisible();
    } finally {
      release();
    }
    const dialog = page.getByRole("dialog", { name: "New workspace" });
    await expect.element(dialog.getByRole("option", { name: /acme\/updated-repo/ })).toBeVisible();
    await dialog.getByRole("option", { name: /acme\/updated-repo/ }).click();
    await expect.element(dialog.getByRole("button", { name: "Create workspace", exact: true })).toBeEnabled();
    await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
    await expect.element(dialog).not.toBeInTheDocument();
  });

  it.each(
    [
      { source: "pr:42", enabled: "pr", target: "issue:7", number: 7, label: "Issues", detail: ".issue-detail" },
      { source: "issue:7", enabled: "issue", target: "pr:42", number: 42, label: "PRs", detail: ".pull-detail" },
    ].flatMap((testCase) => ["flat", "threaded"].map((view) => ({ ...testCase, view }))),
  )("opening $label from $view Activity enables its filter and scrolls to the selected row", async (testCase) => {
    const fillerItems = Array.from({ length: 60 }, (_, index) => ({
      ...activityEvent(),
      id: index === 0 ? testCase.source : `${testCase.enabled}:${100 + index}`,
      item_type: testCase.enabled,
      item_number: index === 0 ? Number(testCase.source.split(":")[1]) : 100 + index,
      item_title: `Activity item ${index}`,
    }));
    const targetItem = {
      ...activityEvent(),
      id: testCase.target,
      item_type: testCase.target.split(":")[0],
      item_number: testCase.number,
      created_at: "2026-03-01T14:00:00Z",
    };
    let linkClicked = false;
    let releaseActivity: (() => void) | undefined;
    mounted = await mountBrowserApp(
      `/?selected=${testCase.source}&provider=github&repo_path=acme%2Fwidgets&item_types=${testCase.enabled}&event_types=comment&view=${testCase.view}`,
      {
        overrides: [
          (req) => {
            const resolved = req.url.pathname.match(/^\/api\/v1\/repo\/github\/acme\/widgets\/resolve\/(7|42)$/);
            if (req.method === "POST" && resolved) {
              linkClicked = true;
              return jsonResponse({ repo_tracked: true, item_type: resolved[1] === "42" ? "pr" : "issue" });
            }
            if (req.method === "GET" && req.url.pathname === "/api/v1/activity") {
              if (!linkClicked) return jsonResponse({ capped: false, items: fillerItems });
              return new Response(
                new ReadableStream({
                  start(controller) {
                    releaseActivity = () => {
                      controller.enqueue(
                        new TextEncoder().encode(
                          JSON.stringify({
                            capped: false,
                            items: [...fillerItems, targetItem],
                          }),
                        ),
                      );
                      controller.close();
                    };
                  },
                }),
                { headers: { "content-type": "application/json" } },
              );
            }
            return null;
          },
          ...overrides(),
        ],
      },
    );
    const filter = page.getByRole("switch", { name: testCase.label, exact: true });
    await expect.element(filter).not.toBeChecked();
    await page.getByRole("link", { name: `#${testCase.number}`, exact: true }).click();

    await vi.waitFor(() => expect(document.querySelector(testCase.detail)).not.toBeNull(), WAIT);
    expect(window.location.pathname).toBe("/");
    expect(new URLSearchParams(window.location.search).get("selected")).toBe(testCase.target);
    expect(new URLSearchParams(window.location.search).get("event_types")).toBe("comment");
    await expect.element(filter).toBeChecked();
    await expect
      .element(page.getByRole("switch", { name: testCase.enabled === "pr" ? "PRs" : "Issues", exact: true }))
      .toBeChecked();

    await vi.waitFor(() => expect(releaseActivity).toBeDefined(), WAIT);
    if (testCase.target === "pr:42") {
      await page.getByRole("tab", { name: "Files changed", exact: true }).click();
      await page.getByRole("tab", { name: "Conversation", exact: true }).click();
    }
    releaseActivity!();
    await vi.waitFor(() => {
      const row = document.querySelector<HTMLElement>(".activity-feed .selected");
      expect(row?.textContent).toContain(`#${testCase.number}`);
      const viewport = row!.closest<HTMLElement>(".kit-scrollbox__viewport")!;
      expect(viewport.scrollTop).toBeGreaterThan(0);
      expect(row!.getBoundingClientRect().top).toBeGreaterThanOrEqual(viewport.getBoundingClientRect().top);
      expect(row!.getBoundingClientRect().bottom).toBeLessThanOrEqual(viewport.getBoundingClientRect().bottom + 1);
    }, WAIT);

    const viewport = document.querySelector<HTMLElement>(".activity-feed .kit-scrollbox__viewport")!;
    await page.getByRole("link", { name: `#${testCase.source.split(":")[1]}`, exact: true }).click();
    await vi.waitFor(() => {
      expect(document.querySelector(".activity-feed .selected")?.textContent).toContain(
        `#${testCase.source.split(":")[1]}`,
      );
      expect(viewport.scrollTop).toBe(0);
    }, WAIT);
  });

  it("keeps Activity filter shortcuts and Escape isolated from the open detail pane", async () => {
    mounted = await mountBrowserApp("/", { overrides: overrides() });
    await vi.waitFor(() => expect(document.querySelector(".activity-table .activity-row")).not.toBeNull(), WAIT);

    await page.elementLocator(document.querySelector(".activity-table .activity-row")!).click();
    await vi.waitFor(() => expect(document.querySelector(".activity-shell--split")).not.toBeNull(), WAIT);

    await page.elementLocator(document.querySelector(".activity-feed .kit-filter-dropdown__btn")!).click();
    await vi.waitFor(() => expect(document.querySelector(".kit-filter-dropdown__panel")).not.toBeNull(), WAIT);

    const paletteShortcut = pressKey("k", { meta: true });
    await tick();
    expect(paletteShortcut.defaultPrevented).toBe(true);
    expect(document.querySelector("[role='dialog'][aria-label='Command palette']")).toBeNull();
    expect(document.querySelector(".kit-filter-dropdown__panel")).not.toBeNull();

    pressKey("Escape");
    await vi.waitFor(() => expect(document.querySelector(".kit-filter-dropdown__panel")).toBeNull(), WAIT);
    expect(document.querySelector(".activity-shell--split")).not.toBeNull();

    pressKey("Escape");
    await vi.waitFor(() => expect(document.querySelector(".activity-shell--split")).toBeNull(), WAIT);
  });
  it("clicking a PR row opens the detail pane", async () => {
    mounted = await mountBrowserApp("/pulls", { overrides: overrides() });
    await vi.waitFor(() => expect(document.querySelector(".pull-item")).not.toBeNull(), WAIT);
    expect(document.querySelector(".pull-detail")).toBeNull();

    await page.elementLocator(document.querySelector(".pull-item")!).click();
    await vi.waitFor(() => expect(document.querySelector(".pull-detail")).not.toBeNull(), WAIT);
  });

  it("clicking an issue row opens the detail pane", async () => {
    mounted = await mountBrowserApp("/issues", { overrides: overrides() });
    await vi.waitFor(() => expect(document.querySelector(".issue-item")).not.toBeNull(), WAIT);
    expect(document.querySelector(".issue-detail")).toBeNull();

    await page.elementLocator(document.querySelector(".issue-item")!).click();
    await vi.waitFor(() => expect(document.querySelector(".issue-detail")).not.toBeNull(), WAIT);
  });
});
