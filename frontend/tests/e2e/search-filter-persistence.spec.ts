import { expect, test, type Page } from "@playwright/test";

import { mockPullFixture } from "../../src/test/mockApiFetch";
import { activitySubject } from "./support/activityPaging";
import { mockApi } from "./support/mockApi";

const pulls = [mockPullFixture(42), mockPullFixture(55)];

function filterPulls(raw: string | null) {
  const q = (raw ?? "").trim().toLowerCase();
  return !q
    ? pulls
    : pulls.filter((pr) => (q === "@acme" ? pr.Author === "marius" : pr.Title.toLowerCase().includes(q)));
}

async function awaitQuery(
  page: Page,
  pathname: string,
  param: string,
  expected: string | null,
  action: () => Promise<unknown> = () => page.reload(),
) {
  const req = page.waitForRequest((r) => {
    const url = new URL(r.url());
    return r.method() === "GET" && url.pathname === pathname && url.searchParams.get(param) === expected;
  });
  await action();
  await req;
}

test.beforeEach(async ({ page }) => {
  await mockApi(page);
  await page.route("**/api/v1/**", (route) => {
    const url = new URL(route.request().url());
    if (route.request().method() !== "GET") return route.fallback();
    const handlers: Record<string, () => unknown> = {
      "/api/v1/repos/github-org-members": () => ({ members: [{ login: "marius", platform_host: "github.com" }] }),
      "/api/v1/pulls": () => filterPulls(url.searchParams.get("q")),
      "/api/v1/activity/thread-events": () => ({ items: [], capped: false }),
      "/api/v1/activity": () => ({
        items: [],
        item_activity: filterPulls(url.searchParams.get("search")).map((pr) => ({
          ...activitySubject(pr.Number),
          event_ledger_revision: "1",
          item_title: pr.Title,
          item_author: pr.Author,
          item_url: pr.URL,
          repo: pr.repo,
        })),
        workspace_activity: [],
        event_cursor: "cursor-1",
        item_activity_capped: false,
        capped: false,
        use_workspace_activity_for_recency: false,
      }),
    };
    const body = handlers[url.pathname]?.();
    return body ? route.fulfill({ json: body }) : route.fallback();
  });
});

test("PR search preserves @org query and filtering across reload, even before debounce settles", async ({ page }) => {
  await page.goto("/pulls");
  const rows = page.locator(".pr-list-row");
  await expect(rows).toHaveCount(2);
  const search = page.getByRole("searchbox", { name: "Search PRs" });
  await search.fill("@acme");
  await expect(rows).toHaveText([/Add browser regression coverage/]);

  await awaitQuery(page, "/api/v1/pulls", "q", "@acme");
  await expect(search).toHaveValue("@acme");
  await expect(page.locator(".query-field__team")).toHaveText("@acme");
  await expect(rows).toHaveText([/Add browser regression coverage/]);

  // Typing writes to storage immediately, so reloading before the 300ms debounce settles keeps the new filter.
  await search.fill("Refactor");
  await awaitQuery(page, "/api/v1/pulls", "q", "Refactor");
  await expect(search).toHaveValue("Refactor");
  await expect(rows).toHaveText([/Refactor theme system/]);

  await page.getByRole("button", { name: "Clear search" }).click();
  await expect(rows).toHaveCount(2);
  await awaitQuery(page, "/api/v1/pulls", "q", null);
  await expect(search).toHaveValue("");
  await expect(rows).toHaveCount(2);
});

for (const [layout, viewport] of [
  ["desktop", { width: 1280, height: 800 }],
  ["mobile", { width: 390, height: 844 }],
] as const) {
  test(`Activity (${layout}) preserves search edits across pre-debounce reload, bare-route restore, and clear`, async ({
    page,
  }) => {
    await page.setViewportSize(viewport);
    await page.goto("/?search=@acme");
    const search = page.getByRole("searchbox", { name: "Search activity" });
    await expect(search).toHaveValue("@acme");
    await expect(page.getByText("Add browser regression coverage")).toBeVisible();
    await expect(page.getByText("Refactor theme system")).toHaveCount(0);

    await search.fill("Refactor");
    await awaitQuery(page, "/api/v1/activity", "search", "Refactor");
    expect(new URL(page.url()).searchParams.get("search")).toBe("Refactor");
    await expect(search).toHaveValue("Refactor");
    await expect(page.getByText("Refactor theme system")).toBeVisible();
    await expect(page.getByText("Add browser regression coverage")).toHaveCount(0);

    // Navigate to "/" with empty sessionStorage so restoration comes from localStorage, not the URL or router session.
    await page.evaluate(() => sessionStorage.clear());
    await awaitQuery(page, "/api/v1/activity", "search", "Refactor", () => page.goto("/"));
    await expect(search).toHaveValue("Refactor");
    await expect(page.getByText("Refactor theme system")).toBeVisible();

    await search.fill("");
    await awaitQuery(page, "/api/v1/activity", "search", null);
    expect(new URL(page.url()).searchParams.has("search")).toBe(false);
    await expect(search).toHaveValue("");
    await expect(page.getByText("Add browser regression coverage")).toBeVisible();
    await expect(page.getByText("Refactor theme system")).toBeVisible();
  });
}
