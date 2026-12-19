import { expect, test, type Page } from "@playwright/test";

import { mockApi } from "./support/mockApi";

const repo = {
  provider: "github",
  platform_host: "github.com",
  repo_path: "acme/widgets",
  owner: "acme",
  name: "widgets",
  capabilities: {},
};

function pull(number: number, title: string, author: string) {
  return {
    ID: number,
    RepoID: 1,
    GitHubID: 1000 + number,
    Number: number,
    URL: `https://github.com/acme/widgets/pull/${number}`,
    Title: title,
    Author: author,
    State: "open",
    IsDraft: false,
    Body: "",
    HeadBranch: `feature/${number}`,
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
    MergeableState: "clean",
    Starred: false,
    repo_owner: "acme",
    repo_name: "widgets",
    platform_host: "github.com",
    platform_head_sha: `${number}`.padStart(40, "a"),
    head_repo_kind: "same_repo",
    repo,
    worktree_links: [],
  };
}

function issue(number: number, title: string, author: string) {
  return {
    ID: number,
    RepoID: 1,
    GitHubID: 2000 + number,
    Number: number,
    URL: `https://github.com/acme/widgets/issues/${number}`,
    Title: title,
    Author: author,
    State: "open",
    Body: "",
    CommentCount: 0,
    CreatedAt: "2026-03-29T14:00:00Z",
    UpdatedAt: "2026-03-30T14:00:00Z",
    LastActivityAt: "2026-03-30T14:00:00Z",
    ClosedAt: null,
    Starred: false,
    repo_owner: "acme",
    repo_name: "widgets",
    platform_host: "github.com",
    repo,
    labels: [],
    assignees: [],
    worktree_links: [],
  };
}

const workspaceRepo = {
  provider: "github",
  platform_host: "github.com",
  owner: "acme",
  name: "widgets",
  repo_path: "acme/widgets",
};

async function mockSearchableEndpoints(page: Page) {
  await mockApi(page);
  const activityTime = new Date().toISOString();

  await page.route("**/api/v1/repos/github-org-members**", async (route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({ members: [{ login: "alice", platform_host: "github.com" }] }),
    });
  });

  await page.route("**/api/v1/pulls**", async (route) => {
    const url = new URL(route.request().url());
    if (route.request().method() !== "GET" || url.pathname !== "/api/v1/pulls") {
      await route.fallback();
      return;
    }
    const q = (url.searchParams.get("q") ?? "").trim().toLowerCase();
    const rows = [pull(10, "Org member change", "alice"), pull(11, "External patch", "outsider")];
    const filtered = !q
      ? rows
      : q === "@acme"
        ? rows.filter((row) => row.Author === "alice")
        : rows.filter((row) => row.Title.toLowerCase().includes(q));
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(filtered) });
  });

  await page.route("**/api/v1/issues**", async (route) => {
    const url = new URL(route.request().url());
    if (route.request().method() !== "GET" || url.pathname !== "/api/v1/issues") {
      await route.fallback();
      return;
    }
    const q = (url.searchParams.get("q") ?? "").trim().toLowerCase();
    const rows = [issue(20, "Parser crash", "alice"), issue(21, "Layout drift", "outsider")];
    const filtered = !q
      ? rows
      : q === "@acme"
        ? rows.filter((row) => row.Author === "alice")
        : rows.filter((row) => row.Title.toLowerCase().includes(q));
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(filtered) });
  });

  await page.route("**/api/v1/activity**", async (route) => {
    const url = new URL(route.request().url());
    if (route.request().method() !== "GET") {
      await route.fallback();
      return;
    }
    if (url.pathname.endsWith("/thread-events")) {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ items: [], capped: false }),
      });
      return;
    }
    if (url.pathname !== "/api/v1/activity") {
      await route.fallback();
      return;
    }
    const search = (url.searchParams.get("search") ?? "").trim().toLowerCase();
    const items = [
      {
        id: "comment:10",
        cursor: "comment:10",
        activity_type: "comment",
        author: "alice",
        item_type: "pr",
        item_number: 10,
        item_title: "Org member change",
        item_state: "open",
        item_author: "alice",
        item_url: "https://github.com/acme/widgets/pull/10",
        body_preview: "Opened PR",
        created_at: activityTime,
        platform_host: "github.com",
        repo_owner: "acme",
        repo_name: "widgets",
        repo,
      },
      {
        id: "comment:11",
        cursor: "comment:11",
        activity_type: "comment",
        author: "outsider",
        item_type: "pr",
        item_number: 11,
        item_title: "External patch",
        item_state: "open",
        item_author: "outsider",
        item_url: "https://github.com/acme/widgets/pull/11",
        body_preview: "Opened PR",
        created_at: activityTime,
        platform_host: "github.com",
        repo_owner: "acme",
        repo_name: "widgets",
        repo,
      },
    ];
    const subjects = [
      {
        activity_at: activityTime,
        item_number: 10,
        item_state: "open",
        item_title: "Org member change",
        item_type: "pr",
        item_url: "https://github.com/acme/widgets/pull/10",
        item_author: "alice",
        platform_host: "github.com",
        repo_owner: "acme",
        repo_name: "widgets",
        repo,
      },
      {
        activity_at: activityTime,
        item_number: 11,
        item_state: "open",
        item_title: "External patch",
        item_type: "pr",
        item_url: "https://github.com/acme/widgets/pull/11",
        item_author: "outsider",
        platform_host: "github.com",
        repo_owner: "acme",
        repo_name: "widgets",
        repo,
      },
    ];
    const matchesSearch = (entry: { item_author: string; item_title: string }) =>
      !search
        ? true
        : search === "@acme"
          ? entry.item_author === "alice"
          : entry.item_title.toLowerCase().includes(search);
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        items: items.filter(matchesSearch),
        item_activity: subjects.filter(matchesSearch),
        item_activity_capped: false,
        capped: false,
      }),
    });
  });

  await page.route("**/api/v1/snapshot**", async (route) => {
    const url = new URL(route.request().url());
    if (route.request().method() !== "GET" || url.pathname !== "/api/v1/snapshot") {
      await route.fallback();
      return;
    }
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        hosts: [
          {
            configKey: "self",
            diagnostics: [],
            id: "self",
            kind: "self",
            name: "Local",
            operationAvailability: {},
            platform: "linux",
            preferredTransport: "local",
            reachable: true,
            tmuxSessions: [],
          },
        ],
        workspaces: [
          {
            id: "ws-acme",
            platform_host: "github.com",
            repo_owner: "acme",
            repo_name: "widgets",
            repo: workspaceRepo,
            item_type: "pull_request",
            item_number: 10,
            item_author: "alice",
            source_item_visible: true,
            git_head_ref: "feature/org",
            worktree_path: "/tmp/acme-widgets-10",
            tmux_pane_title: null,
            tmux_working: false,
            tmux_activity_source: "unknown",
            tmux_last_output_at: null,
            status: "ready",
            created_at: activityTime,
            item_last_activity_at: activityTime,
            mr_title: "Org member change",
            mr_state: "open",
            mr_is_draft: false,
            mr_additions: 10,
            mr_deletions: 1,
            commits_ahead: 1,
            commits_behind: 0,
          },
          {
            id: "ws-ext",
            platform_host: "github.com",
            repo_owner: "acme",
            repo_name: "widgets",
            repo: workspaceRepo,
            item_type: "pull_request",
            item_number: 11,
            item_author: "outsider",
            source_item_visible: true,
            git_head_ref: "feature/ext",
            worktree_path: "/tmp/acme-widgets-11",
            tmux_pane_title: null,
            tmux_working: false,
            tmux_activity_source: "unknown",
            tmux_last_output_at: null,
            status: "ready",
            created_at: activityTime,
            item_last_activity_at: activityTime,
            mr_title: "External patch",
            mr_state: "open",
            mr_is_draft: false,
            mr_additions: 5,
            mr_deletions: 2,
            commits_ahead: 0,
            commits_behind: 0,
          },
        ],
      }),
    });
  });
}

test("PR search preserves @org query and filtering across page reload, even before debounce settles", async ({
  page,
}) => {
  await mockSearchableEndpoints(page);
  await page.goto("/pulls");

  const rows = page.locator(".pr-list-row");
  await expect(rows).toHaveCount(2);

  const search = page.getByRole("searchbox", { name: "Search PRs" });
  await search.fill("@acme");
  await expect(rows).toHaveText([/Org member change/]);

  const reloadedQuery = page.waitForRequest((request) => {
    const url = new URL(request.url());
    return request.method() === "GET" && url.pathname === "/api/v1/pulls" && url.searchParams.get("q") === "@acme";
  });
  await page.reload();
  await reloadedQuery;

  await expect(search).toHaveValue("@acme");
  await expect(page.locator(".query-field__team")).toHaveText("@acme");
  await expect(rows).toHaveText([/Org member change/]);

  // Typing a new query writes to storage immediately, so reloading before the
  // 300ms debounce settles still keeps the new filter.
  const flushedQuery = page.waitForRequest((request) => {
    const url = new URL(request.url());
    return request.method() === "GET" && url.pathname === "/api/v1/pulls" && url.searchParams.get("q") === "External";
  });
  await search.fill("External");
  await page.reload();
  await flushedQuery;

  await expect(search).toHaveValue("External");
  await expect(rows).toHaveText([/External patch/]);

  await page.getByRole("button", { name: "Clear search" }).click();
  await expect(rows).toHaveCount(2);

  const clearedQuery = page.waitForRequest((request) => {
    const url = new URL(request.url());
    return request.method() === "GET" && url.pathname === "/api/v1/pulls" && !url.searchParams.has("q");
  });
  await page.reload();
  await clearedQuery;
  await expect(search).toHaveValue("");
  await expect(rows).toHaveCount(2);
});

test("Issues, Activity, and Workspaces preserve search filters across reload", async ({ page }) => {
  await mockSearchableEndpoints(page);

  await page.goto("/issues");
  const issueRows = page.locator(".issue-item");
  await expect(issueRows).toHaveCount(2);
  const issueSearch = page.getByRole("searchbox", { name: "Search issues" });
  await issueSearch.fill("@acme");
  await expect(issueRows).toHaveText([/Parser crash/]);

  const reloadedIssues = page.waitForRequest((request) => {
    const url = new URL(request.url());
    return request.method() === "GET" && url.pathname === "/api/v1/issues" && url.searchParams.get("q") === "@acme";
  });
  await page.reload();
  await reloadedIssues;
  await expect(issueSearch).toHaveValue("@acme");
  await expect(issueRows).toHaveText([/Parser crash/]);

  await page.goto("/");
  const activitySearch = page.getByRole("searchbox", { name: "Search activity" });
  await expect(page.getByText("External patch")).toBeVisible();
  const filteredActivity = page.waitForRequest((request) => {
    const url = new URL(request.url());
    return (
      request.method() === "GET" && url.pathname === "/api/v1/activity" && url.searchParams.get("search") === "@acme"
    );
  });
  await activitySearch.fill("@acme");
  await filteredActivity;
  await expect(page.getByText("Org member change")).toBeVisible();
  await expect(page.getByText("External patch")).toHaveCount(0);

  // Navigate to "/" without ?search= so restoration comes from saved storage, not the URL.
  const restoredActivity = page.waitForRequest((request) => {
    const url = new URL(request.url());
    return (
      request.method() === "GET" && url.pathname === "/api/v1/activity" && url.searchParams.get("search") === "@acme"
    );
  });
  await page.goto("/");
  await restoredActivity;
  await expect(activitySearch).toHaveValue("@acme");
  await expect(page.getByText("Org member change")).toBeVisible();
  await expect(page.getByText("External patch")).toHaveCount(0);

  await page.goto("/workspaces");
  const workspaceSearch = page.getByRole("searchbox", { name: "Filter workspaces" });
  await expect(page.getByText("External patch")).toBeVisible();
  await workspaceSearch.fill("@acme");
  await expect(page.getByText("Org member change")).toBeVisible();
  await expect(page.getByText("External patch")).toHaveCount(0);

  await page.reload();
  await expect(workspaceSearch).toHaveValue("@acme");
  await expect(page.getByText("Org member change")).toBeVisible();
  await expect(page.getByText("External patch")).toHaveCount(0);
});

for (const [layout, viewport] of [
  ["desktop", { width: 1280, height: 800 }],
  ["mobile", { width: 390, height: 844 }],
] as const) {
  test(`Activity (${layout}) preserves edits to a search URL when reloaded before debounce settles`, async ({
    page,
  }) => {
    await page.setViewportSize(viewport);
    await mockSearchableEndpoints(page);

    await page.goto("/?search=@acme");
    const activitySearch = page.getByRole("searchbox", { name: "Search activity" });
    await expect(activitySearch).toHaveValue("@acme");
    await expect(page.getByText("Org member change")).toBeVisible();
    await expect(page.getByText("External patch")).toHaveCount(0);

    // Edit an existing non-empty ?search= URL and reload immediately before
    // the 300ms debounce settles.
    const editedReload = page.waitForRequest((request) => {
      const url = new URL(request.url());
      return (
        request.method() === "GET" &&
        url.pathname === "/api/v1/activity" &&
        url.searchParams.get("search") === "External"
      );
    });
    await activitySearch.fill("External");
    await page.reload();
    await editedReload;

    expect(new URL(page.url()).searchParams.get("search")).toBe("External");
    await expect(activitySearch).toHaveValue("External");
    await expect(page.getByText("External patch")).toBeVisible();
    await expect(page.getByText("Org member change")).toHaveCount(0);

    // Clearing the search and reloading before debounce settles also clears
    // both the URL param and saved storage.
    const clearedReload = page.waitForRequest((request) => {
      const url = new URL(request.url());
      return request.method() === "GET" && url.pathname === "/api/v1/activity" && !url.searchParams.has("search");
    });
    await activitySearch.fill("");
    await page.reload();
    await clearedReload;

    expect(new URL(page.url()).searchParams.has("search")).toBe(false);
    await expect(activitySearch).toHaveValue("");
    await expect(page.getByText("Org member change")).toBeVisible();
    await expect(page.getByText("External patch")).toBeVisible();
  });
}
