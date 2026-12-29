import { expect, test } from "@playwright/test";
import { mockIssueFixture } from "../../src/test/mockApiFetch";
import { mockApi } from "./support/mockApi";

test("Has workspace returns a scrolled issue list to the top", async ({ page }) => {
  await mockApi(page);
  const template = mockIssueFixture(7);
  const rows = Array.from({ length: 60 }, (_, index) => ({
    ...template,
    ID: index + 1,
    Number: index + 1,
    Title: `Issue ${index + 1}`,
    workspace: index % 2 === 0 ? { id: `ws-${index}`, status: "ready" } : null,
  }));
  await page.route("**/api/v1/issues?*", async (route) => {
    const params = new URL(route.request().url()).searchParams;
    await route.fulfill({ json: params.has("has_workspace") ? rows.filter((row) => row.workspace) : rows });
  });
  await page.goto("/issues");
  const count = page.locator(".list-count-chip");
  await expect(count).toHaveText("60 issues");
  const viewport = page.locator(".issue-list .kit-scrollbox__viewport");
  await viewport.evaluate((node) => {
    node.scrollTop = node.clientHeight;
  });
  await expect.poll(() => viewport.evaluate((node) => node.scrollTop)).toBeGreaterThan(0);
  await page.locator(".compact-filter-menu .kit-filter-dropdown__btn").click();
  await page.locator(".kit-filter-dropdown__panel").getByRole("button", { name: "Has workspace" }).click();
  await expect(count).toHaveText("30 issues");
  await expect.poll(() => viewport.evaluate((node) => node.scrollTop)).toBe(0);
});
