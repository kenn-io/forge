import { expect, test } from "@playwright/test";
import { mockIssueFixture, mockPullFixture } from "../../src/test/mockApiFetch";
import { mockApi } from "./support/mockApi";

for (const kind of ["issues", "pulls"] as const) {
  test(`${kind} page passes its capped All list to the status bar`, async ({ page }) => {
    await mockApi(page);
    const template = kind === "issues" ? mockIssueFixture(7) : mockPullFixture(42);
    const rows = Array.from({ length: 250 }, (_, index) => ({
      ...template,
      ID: index + 1,
      Number: index + 1,
      Title: `Item ${index + 1}`,
      State: index < 200 ? "closed" : "open",
    }));
    for (const endpoint of ["issues", "pulls"]) {
      await page.route(`**/api/v1/${endpoint}**`, async (route) => {
        const url = new URL(route.request().url());
        if (route.request().method() !== "GET" || url.pathname !== `/api/v1/${endpoint}`) {
          await route.fallback();
          return;
        }
        const state = url.searchParams.get("state");
        const filtered =
          endpoint === kind ? rows.filter((row) => !state || state === "all" || row.State === state) : [];
        const limit = Number(url.searchParams.get("limit")) || filtered.length;
        await route.fulfill({ json: filtered.slice(0, limit) });
      });
    }

    await page.goto(`/${kind}`);
    const counts = page.locator(".kit-status-bar__section--left .status-item");

    const trigger = page.locator(".compact-filter-menu .kit-filter-dropdown__btn");
    await trigger.click();
    await page
      .locator(".kit-filter-dropdown__panel")
      .getByRole("button", { name: "All states", exact: true })
      .first()
      .click();
    await trigger.click();
    await expect(counts).toHaveText(
      kind === "issues" ? ["0 PRs", "0+ issues", "0+ code-host repos"] : ["0+ PRs", "0 issues", "0+ code-host repos"],
    );
  });
}

test("overdue checks show the items behind the count on demand", async ({ page }) => {
  await mockApi(page);
  const items = [
    {
      host: "github.com",
      repository: "acme/widgets",
      kind: "pr",
      number: 42,
      last_checked_at: "2026-08-14T08:30:00Z",
      reason: "failed",
    },
    {
      host: "gitlab.com",
      repository: "acme/tools",
      kind: "issue",
      number: 7,
      reason: "budget",
      reset_at: "2026-08-15T10:00:00Z",
    },
  ];
  let expandedReads = 0;
  await page.route("**/api/v1/sync/status**", async (route) => {
    const expanded = new URL(route.request().url()).searchParams.get("include_overdue") === "true";
    if (expanded) expandedReads++;
    await route.fulfill({
      json: { running: false, detail_refresh_overdue: items.length, overdue_items: expanded ? items : undefined },
    });
  });
  await page.goto("/pulls");
  const trigger = page.getByRole("button", { name: "2 overdue checks" });
  await expect(trigger).toBeVisible();
  expect(expandedReads).toBe(0);
  await trigger.click();
  const dialog = page.getByRole("dialog", { name: "Overdue checks" });
  const pr = dialog.getByRole("listitem").filter({ hasText: "acme/widgets" });
  await expect(pr).toContainText("PR #42");
  await expect(pr).toContainText("Last checked");
  await expect(pr).toContainText("Last refresh failed");
  const issue = dialog.getByRole("listitem").filter({ hasText: "acme/tools" });
  await expect(issue).toContainText("Issue #7");
  await expect(issue).toContainText("Never checked");
  await expect(issue).toContainText("Waiting for sync budget");
  await expect(issue).toContainText("Resets");
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
  await expect(trigger).toBeFocused();
});
