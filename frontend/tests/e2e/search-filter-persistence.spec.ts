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

async function mockSearchableEndpoints(page: Page) {
  await mockApi(page);

  await page.route("**/api/v1/repos/github-org-members**", async (route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({ members: [{ login: "alice" }] }),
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
    if (route.request().method() !== "GET" || url.pathname !== "/api/v1/activity") {
      await route.fallback();
      return;
    }
    const search = (url.searchParams.get("search") ?? "").trim().toLowerCase();
    const items = [
      {
        id: "pr:10",
        activity_type: "new_pr",
        item_type: "pr",
        item_number: 10,
        item_title: "Org member change",
        item_state: "open",
        item_author: "alice",
        actor: "alice",
        body_preview: "Opened PR",
        created_at: "2026-03-30T14:00:00Z",
        activity_url: "https://github.com/acme/widgets/pull/10",
        repo,
      },
      {
        id: "pr:11",
        activity_type: "new_pr",
        item_type: "pr",
        item_number: 11,
        item_title: "External patch",
        item_state: "open",
        item_author: "outsider",
        actor: "outsider",
        body_preview: "Opened PR",
        created_at: "2026-03-30T13:00:00Z",
        activity_url: "https://github.com/acme/widgets/pull/11",
        repo,
      },
    ];
    const filtered = !search
      ? items
      : search === "@acme"
        ? items.filter((item) => item.item_author === "alice")
        : items.filter((item) => item.item_title.toLowerCase().includes(search));
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({ items: filtered, item_activity: [], capped: false }),
    });
  });

  await page.route("**/api/v1/workspaces**", async (route) => {
    const url = new URL(route.request().url());
    if (route.request().method() !== "GET" || url.pathname !== "/api/v1/workspaces") {
      await route.fallback();
      return;
    }
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        workspaces: [
          {
            id: "ws-acme",
            name: "Org workspace",
            repo_owner: "acme",
            repo_name: "widgets",
            platform_host: "github.com",
            provider: "github",
            repo,
            item_type: "pr",
            item_number: 10,
            item_author: "alice",
            mr_title: "Org member change",
            git_head_ref: "feature/org",
            status: "ready",
            created_at: "2026-03-30T14:00:00Z",
            updated_at: "2026-03-30T14:00:00Z",
          },
          {
            id: "ws-ext",
            name: "External workspace",
            repo_owner: "acme",
            repo_name: "widgets",
            platform_host: "github.com",
            provider: "github",
            repo,
            item_type: "pr",
            item_number: 11,
            item_author: "outsider",
            mr_title: "External patch",
            git_head_ref: "feature/ext",
            status: "ready",
            created_at: "2026-03-30T13:00:00Z",
            updated_at: "2026-03-30T13:00:00Z",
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

  // Typing a new query and reloading immediately before the 300ms debounce fires
  // flushes the pending search on pagehide so the reload keeps the new filter.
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
  const issueRows = page.locator(".issue-list-row");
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
  await activitySearch.fill("@acme");
  await expect(page.getByText("Org member change")).toBeVisible();
  await expect(page.getByText("External patch")).toHaveCount(0);

  const reloadedActivity = page.waitForRequest((request) => {
    const url = new URL(request.url());
    return (
      request.method() === "GET" && url.pathname === "/api/v1/activity" && url.searchParams.get("search") === "@acme"
    );
  });
  await page.reload();
  await reloadedActivity;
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
