import { expect, test } from "@playwright/test";
import { mockIssueFixture } from "../../src/test/mockApiFetch";
import { routeClosedPaging } from "./support/closedPaging";
import { mockApi, mockSettings } from "./support/mockApi";

test("Closed issues load bounded pages and reach the end of the history", async ({ page }) => {
  await mockApi(page);
  const template = mockIssueFixture(7);
  // Keep one issue beyond two full 200-row pages.
  const rows = Array.from({ length: 401 }, (_, index) => ({
    ...template,
    ID: index + 1,
    Number: index + 1,
    Title: `Closed issue ${index + 1}`,
    State: "closed",
  }));
  await routeClosedPaging(page, "/api/v1/issues", rows, (row, params) => row.Title.includes(params.get("q") ?? ""));
  await page.goto("/issues");
  const trigger = page.locator(".compact-filter-menu .kit-filter-dropdown__btn");
  await trigger.click();
  await page.locator(".kit-filter-dropdown__panel").getByRole("button", { name: "Closed", exact: true }).click();
  await trigger.click();
  const count = page.locator(".list-count-chip");
  await expect(count).toHaveText("200+ issues");
  await expect(page.locator(".sidebar-group-header__count")).toHaveText("200+");

  const viewport = page.locator(".issue-list .kit-scrollbox__viewport");
  const scrollUntil = async (text: string) => {
    await expect(async () => {
      await viewport.evaluate((node) => {
        node.scrollTop = node.scrollHeight;
      });
      await expect(count).toHaveText(text);
    }).toPass();
  };
  await scrollUntil("400+ issues");
  const row300 = page.getByText("Closed issue 300", { exact: true });
  await row300.scrollIntoViewIfNeeded();
  await row300.click();
  await page.goBack();
  await expect(row300).toBeInViewport();
  await scrollUntil("401 issues");
  await expect(page.locator(".sidebar-group-header__count")).toHaveText("401");
  const search = page.getByRole("searchbox", { name: "Search issues" });
  // Match enough rows to keep the list scrollable, but fewer than a full page.
  await search.fill("3");
  await expect(count).toHaveText("157 issues");
  await expect.poll(() => viewport.evaluate((node) => node.scrollTop)).toBe(0);
  await search.fill("");
  await expect(count).toHaveText("200+ issues");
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

test("Closed issues load past hidden bot rows", async ({ page }) => {
  await mockApi(page);
  await page.route("**/api/v1/settings", async (route) => {
    if (route.request().method() !== "GET") {
      await route.fallback();
      return;
    }
    await route.fulfill({ json: { ...mockSettings, issues: { ...mockSettings.issues, hide_bots: true } } });
  });
  const template = mockIssueFixture(7);
  const rows = Array.from({ length: 250 }, (_, index) => ({
    ...template,
    ID: index + 1,
    Number: index + 1,
    Title: `Closed issue ${index + 1}`,
    State: "closed",
    Author: index < 200 ? "release-bot" : "human-author",
  }));
  await routeClosedPaging(page, "/api/v1/issues", rows);
  const { promise: nextPage, resolve: release } = Promise.withResolvers<void>();
  await page.route("**/api/v1/issues**", async (route) => {
    if (Number(new URL(route.request().url()).searchParams.get("limit")) > 200) await nextPage;
    await route.fallback();
  });
  await page.goto("/issues");
  const trigger = page.locator(".compact-filter-menu .kit-filter-dropdown__btn");
  await trigger.click();
  await page.locator(".kit-filter-dropdown__panel").getByRole("button", { name: "Closed", exact: true }).click();
  await trigger.click();
  await expect(page.locator(".list-count-chip")).toHaveText("0+ issues");
  await expect(page.getByText("No issues found.")).toHaveCount(0);
  release();
  await expect(page.locator(".list-count-chip")).toHaveText("50 issues");
  await expect(page.getByText("Closed issue 201", { exact: true })).toBeVisible();
});
