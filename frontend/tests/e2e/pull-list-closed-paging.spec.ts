import { expect, test } from "@playwright/test";
import { mockPullFixture } from "../../src/test/mockApiFetch";
import { routeClosedPaging } from "./support/closedPaging";
import { mockApi } from "./support/mockApi";

test("Closed loads bounded pages and reaches the end of the history", async ({ page }) => {
  await mockApi(page);
  const template = mockPullFixture(42);
  const rows = Array.from({ length: 450 }, (_, index) => ({
    ...template,
    ID: index + 1,
    Number: index + 1,
    Title: `Closed change ${index + 1}`,
    State: "closed",
    IsDraft: index === 200 || index === 201,
  }));
  const limits = await routeClosedPaging(page, "/api/v1/pulls", rows, (row, params) => {
    const attributes = (params.get("attributes") ?? "").split(",");
    if (attributes.includes("draft")) return row.IsDraft;
    if (attributes.includes("not_draft")) return !row.IsDraft;
    return true;
  });
  await page.goto("/pulls");
  await page.locator(".compact-filter-menu .kit-filter-dropdown__btn").click();
  await page.locator(".kit-filter-dropdown__panel").getByRole("button", { name: "Closed", exact: true }).click();
  await page.locator(".compact-filter-menu .kit-filter-dropdown__btn").click();
  const count = page.locator(".list-count-chip");
  await expect(count).toHaveText("200+ PRs");
  expect(limits.at(-1)).toBe(200);
  await expect(page.locator(".sidebar-group-header__count")).toHaveText("200+");

  const viewport = page.locator('[data-test="pr-list"] .kit-scrollbox__viewport');
  const trigger = page.locator(".compact-filter-menu .kit-filter-dropdown__btn");
  const panel = page.locator(".kit-filter-dropdown__panel");
  // Draft runs on the server, so the two drafts past the first page show up at once.
  const draft = panel.locator(".kit-filter-dropdown__item", { hasText: "Draft" });
  await trigger.click();
  await draft.click();
  await trigger.click();
  await expect(page.getByText("Closed change 201", { exact: true })).toBeVisible();
  await expect(page.getByText("Closed change 202", { exact: true })).toBeVisible();
  await expect(count).toHaveText("2 PRs");
  expect(limits.at(-1)).toBe(200);
  await trigger.click();
  // Draft cycles from only drafts through hiding drafts back to off.
  await draft.click();
  await expect(draft).toHaveAccessibleName(/, left out of results$/);
  await expect(count).toHaveText("200+ PRs");
  await draft.click();
  await expect(draft).toHaveAttribute("aria-pressed", "false");
  await trigger.click();
  await expect(count).toHaveText("200+ PRs");
  const scrollUntil = async (text: string) => {
    await expect(async () => {
      await viewport.evaluate((node) => {
        node.scrollTop = node.scrollHeight;
      });
      await expect(count).toHaveText(text);
    }).toPass();
  };
  await scrollUntil("400+ PRs");
  expect(limits.at(-1)).toBe(400);
  await expect(page.locator(".sidebar-group-header__count")).toHaveText("400+");
  const row300 = page.getByText("Closed change 300", { exact: true });
  await row300.scrollIntoViewIfNeeded();
  await row300.click();
  await page.goBack();
  await expect(row300).toBeInViewport();
  await scrollUntil("450 PRs");
  expect(limits.at(-1)).toBe(600);
  await expect(page.locator(".sidebar-group-header__count")).toHaveText("450");
  const search = page.getByRole("searchbox", { name: "Search PRs" });
  await search.fill("300");
  await expect.poll(() => viewport.evaluate((node) => node.scrollTop)).toBe(0);
  await search.fill("");
  await expect.poll(() => viewport.evaluate((node) => node.scrollHeight > node.clientHeight)).toBe(true);
  await viewport.evaluate((node) => {
    node.scrollTop = node.scrollHeight / 2;
  });
  await expect.poll(() => viewport.evaluate((node) => node.scrollTop)).toBeGreaterThan(0);
  await page.getByRole("button", { name: "Select repository: Global" }).click();
  await page
    .getByRole("listbox", { name: "Repositories" })
    .getByRole("option", { name: "github/github.com/acme/widgets" })
    .click();
  await expect.poll(() => viewport.evaluate((node) => node.scrollTop)).toBe(0);
});

test("Closed title search opens an unloaded pull request", async ({ page }) => {
  await mockApi(page);
  const template = mockPullFixture(42);
  const rows = Array.from({ length: 401 }, (_, index) => ({
    ...template,
    URL: `https://github.com/project-a/widgets/pull/${index + 1}`,
    Author: "user-a",
    repo_owner: "project-a",
    repo: { ...template.repo, owner: "project-a", repo_path: "project-a/widgets" },
    ID: index + 1,
    Number: index + 1,
    Title: `Closed change ${index + 1}`,
    State: "closed",
  }));
  await routeClosedPaging(page, "/api/v1/pulls", rows, (row, params) => {
    const title = params.get("title_contains");
    return title === null || row.Title.includes(title);
  });
  await page.route("**/api/v1/pulls/github/project-a/widgets/201", async (route) => {
    const selected = rows[200]!;
    await route.fulfill({
      json: {
        merge_request: selected,
        repo: selected.repo,
        repo_owner: selected.repo_owner,
        repo_name: selected.repo_name,
        platform_host: selected.platform_host,
        platform_head_sha: selected.platform_head_sha,
        reviewed_head_sha: selected.platform_head_sha,
        detail_loaded: true,
        detail_fetched_at: "2026-03-30T14:00:00Z",
        deferred_merge_pending: false,
        worktree_links: selected.worktree_links,
      },
    });
  });
  await page.goto("/pulls");
  const trigger = page.locator(".compact-filter-menu .kit-filter-dropdown__btn");
  await trigger.click();
  await page.locator(".kit-filter-dropdown__panel").getByRole("button", { name: "Closed", exact: true }).click();
  await trigger.click();
  await expect(page.locator(".list-count-chip")).toHaveText("200+ PRs");

  await page.keyboard.press("Meta+K");
  const dialog = page.getByRole("dialog", { name: "Command palette" });
  await dialog.getByRole("textbox", { name: "Search command palette" }).fill("Closed change 201");
  await dialog.locator(".palette-row", { hasText: "Closed change 201" }).click();
  await expect(page).toHaveURL(/\/pulls\/github\/project-a\/widgets\/201$/);
  await expect(page.getByRole("heading", { name: "Closed change 201" })).toBeVisible();
});

test("workspace-filtered limited list searches unloaded titles", async ({ page }) => {
  await page.addInitScript(() =>
    localStorage.setItem("kenn-forge:filters:pulls", JSON.stringify({ state: "closed", attributes: ["no_workspace"] })),
  );
  await mockApi(page);
  const template = mockPullFixture(42);
  const row = {
    ...template,
    Title: "Older repair",
    Author: "user-a",
    State: "closed",
    URL: "https://github.com/project-a/widgets/pull/42",
    repo_owner: "project-a",
    repo: { ...template.repo, owner: "project-a", repo_path: "project-a/widgets" },
  };
  await page.route("**/api/v1/pulls**", async (route) => {
    const url = new URL(route.request().url());
    const title = url.searchParams.get("title_contains");
    await route.fulfill({ json: title === null ? [] : [row] });
  });
  await page.goto("/pulls");
  await expect(page.locator(".list-count-chip")).toHaveText("0 PRs");
  await page.keyboard.press("Meta+K");
  const dialog = page.getByRole("dialog", { name: "Command palette" });
  const titleRequest = page.waitForRequest(
    (request) => new URL(request.url()).searchParams.get("title_contains") === "Older repair",
  );
  await dialog.getByRole("textbox", { name: "Search command palette" }).fill("Older repair");
  expect(new URL((await titleRequest).url()).searchParams.get("attributes")).toBe("no_workspace");
  await expect(dialog.locator(".palette-row", { hasText: "Older repair" })).toBeVisible();
  await dialog.locator(".palette-row", { hasText: "Older repair" }).click();
  await expect(page).toHaveURL(/\/pulls\/github\/project-a\/widgets\/42$/);
});
