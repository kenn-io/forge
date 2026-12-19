import { devices, expect, test, type Page } from "@playwright/test";

import { mockIssueFixture } from "../../src/test/mockApiFetch";
import { worklistItem, worklistResponse, worklistRoutes, type WorklistServer } from "../../src/test/worklistFixtures";
import { mockApi } from "./support/mockApi";

test.skip(({ browserName }) => browserName === "firefox", "Firefox does not support Playwright mobile emulation");
test.use({ ...devices["Pixel 5"] });

async function routeWorklists(page: Page, server: WorklistServer): Promise<void> {
  const handle = worklistRoutes(server);
  await page.route("**/api/v1/worklists**", async (route) => {
    const request = route.request();
    const response = handle({
      method: request.method().toUpperCase(),
      url: new URL(request.url()),
      bodyText: request.postData() ?? "",
    });
    if (!response) {
      await route.fallback();
      return;
    }
    await route.fulfill({
      status: response.status,
      contentType: response.headers.get("Content-Type") ?? "application/json",
      body: await response.text(),
    });
  });
}

test("phone menu opens a worklist whose items round-trip through phone detail", async ({ page }, testInfo) => {
  const server: WorklistServer = {
    lists: [worklistResponse(5, "Review queue"), worklistResponse(4, "Stale issues", [])],
    requests: [],
  };
  await mockApi(page);
  await routeWorklists(page, server);

  await page.goto("/m");
  await page.getByRole("button", { name: "Menu" }).click();
  await page.getByRole("navigation", { name: "Phone mode" }).getByRole("button", { name: "Worklists" }).click();

  await expect(page).toHaveURL(/\/m\/worklists\/5$/);
  const items = page.getByRole("region", { name: "Review queue items" });
  const row = items.getByRole("button", { name: "Add browser regression coverage" });
  await expect(row).toBeVisible();
  await expect(items.getByRole("button", { name: "Theme toggle does not stick" })).toBeVisible();

  // The first row ends with the shell menu, and nothing overflows the phone width.
  const width = page.viewportSize()!.width;
  const menuBox = await page.locator(".mobile-worklist__bar").getByRole("button", { name: "Menu" }).boundingBox();
  expect(menuBox).not.toBeNull();
  expect(menuBox!.x + menuBox!.width).toBeLessThanOrEqual(width);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
  const rowBox = await row.boundingBox();
  expect(rowBox).not.toBeNull();
  expect(rowBox!.x + rowBox!.width).toBeLessThanOrEqual(width);
  await page.screenshot({ path: testInfo.outputPath("phone-worklist.png"), fullPage: false });

  const search = page.getByRole("searchbox", { name: "Filter worklist items" });
  await search.fill("regression");
  await expect(items.getByRole("button", { name: "Theme toggle does not stick" })).toHaveCount(0);
  await expect(row).toBeVisible();
  const searchBox = await search.boundingBox();
  expect(searchBox).not.toBeNull();
  expect(searchBox!.x + searchBox!.width).toBeLessThanOrEqual(width);

  await row.click();
  await expect(page).toHaveURL(/\/focus\/pulls\/github\/acme\/widgets\/42\?platform_repo_id=1001$/);
  await expect(page.locator(".mobile-detail-header__badge")).toHaveText("PR #42");
  await expect(page.locator(".mobile-detail-header__back")).toHaveText("Worklist");

  await page.locator(".mobile-detail-header__back").click();
  await expect(page).toHaveURL(/\/m\/worklists\/5$/);
  await expect(row).toBeVisible();
});

test("the phone Filters button opens the worklist filters beside the search", async ({ page }, testInfo) => {
  const server: WorklistServer = { lists: [worklistResponse(5, "Review queue")], requests: [] };
  await mockApi(page);
  await routeWorklists(page, server);

  await page.goto("/m/worklists/5");
  const items = page.getByRole("region", { name: "Review queue items" });
  await expect(items.getByRole("button", { name: "Theme toggle does not stick" })).toBeVisible();

  const width = page.viewportSize()!.width;
  const search = page.getByRole("searchbox", { name: "Filter worklist items" });
  const toggle = page.getByRole("button", { name: "Filter", exact: true });
  const searchBox = (await search.boundingBox())!;
  const toggleBox = (await toggle.boundingBox())!;
  // One row: the button sits right of the search, inside the phone width.
  expect(toggleBox.x).toBeGreaterThan(searchBox.x + searchBox.width - 1);
  expect(Math.abs(toggleBox.y + toggleBox.height / 2 - (searchBox.y + searchBox.height / 2))).toBeLessThan(2);
  expect(toggleBox.x + toggleBox.width).toBeLessThanOrEqual(width);

  await toggle.click();
  const panel = page.getByLabel("Worklist filters");
  await expect(panel).toBeVisible();
  await panel.getByRole("combobox", { name: "Conflicts: Any" }).click();
  await page.getByRole("option", { name: "Merge conflicts", exact: true }).click();

  await expect(items.getByRole("button", { name: "Theme toggle does not stick" })).toHaveCount(0);
  await expect(items.getByRole("button", { name: "Mirror host stub PR" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Filter (1 on)" })).toHaveAttribute("aria-pressed", "true");
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
  const panelBox = (await panel.boundingBox())!;
  expect(panelBox.x + panelBox.width).toBeLessThanOrEqual(width);
  await page.screenshot({ path: testInfo.outputPath("phone-worklist-filters.png"), fullPage: false });
});

test("the open worklist filters scroll with the rows on a short phone", async ({ page }) => {
  const list = worklistResponse(5, "Review queue");
  const pull = list.items[0]!.pull as unknown as { labels: { name: string; color: string }[] };
  pull.labels = Array.from({ length: 20 }, (_, index) => ({ name: `label-${index + 1}`, color: "0969da" }));
  await mockApi(page);
  await routeWorklists(page, { lists: [list], requests: [] });
  await page.setViewportSize({ width: 393, height: 560 });

  await page.goto("/m/worklists/5");
  const items = page.getByRole("region", { name: "Review queue items" });
  await expect(items.getByRole("button", { name: "Theme toggle does not stick" })).toBeVisible();
  await page.getByRole("button", { name: "Filter", exact: true }).click();
  await items.getByRole("button", { name: /^Labels/ }).click();

  // Every label, Clear filters, and the rows below them are reached by scrolling the list.
  const viewport = items.locator(".kit-scrollbox__viewport");
  const lastLabel = items.getByText("label-20", { exact: true });
  const clear = items.getByRole("button", { name: "Clear filters" });
  const row = items.getByRole("button", { name: "Theme toggle does not stick" });
  await expect(clear).not.toBeInViewport();
  for (const target of [lastLabel, clear, row]) {
    for (let step = 0; step < 30; step++) {
      const dir = await target.evaluate(scrollDirection);
      if (dir === 0) break;
      await items.hover({ position: { x: 20, y: 20 } });
      await page.mouse.wheel(0, dir * 180);
      await viewport.evaluate(waitForScrollSettle);
    }
    await expect(target).toBeInViewport();
  }
});

function scrollDirection(element: Element): -1 | 0 | 1 {
  const box = element.getBoundingClientRect();
  const viewport = element.closest(".kit-scrollbox__viewport")?.getBoundingClientRect();
  const top = Math.max(0, viewport?.top ?? 0);
  const bottom = Math.min(window.innerHeight, viewport?.bottom ?? window.innerHeight);
  if (box.top < top) return -1;
  if (box.bottom > bottom) return 1;
  return 0;
}

function waitForScrollSettle(element: Element): Promise<void> {
  return new Promise((resolve) => {
    let prev = element.scrollTop;
    let stable = 0;
    const tick = () => {
      const next = element.scrollTop;
      if (next === prev) {
        stable += 1;
        if (stable >= 3) {
          resolve();
          return;
        }
      } else {
        prev = next;
        stable = 0;
      }
      requestAnimationFrame(tick);
    };
    requestAnimationFrame(tick);
  });
}

test("Back from a phone worklist item lands on the same rows", async ({ page }) => {
  const list = worklistResponse(5, "Review queue");
  const template = list.items[0]!;
  list.items = Array.from({ length: 40 }, (_, index) => ({
    ...template,
    position: index,
    // Item 30 is the PR the mock API serves; the rest only need distinct keys.
    number: index === 29 ? 42 : 1000 + index,
    title: `Queued change ${index + 1}`,
    note: `Change ${index + 1} needs a second look. `.repeat(8),
    section: index < 20 ? "Ready to merge" : "Needs a decision",
  }));
  const server: WorklistServer = { lists: [list], requests: [] };
  await mockApi(page);
  await routeWorklists(page, server);

  await page.goto("/m/worklists/5");
  const viewport = page.locator(".mobile-worklist .kit-scrollbox__viewport");
  const target = page.getByRole("button", { name: "Queued change 30" });
  // An expanded note above the opened row must survive the round trip, or
  // the restored offset lands on different rows.
  const aboveNotes = page
    .locator("li", { has: page.getByRole("button", { name: "Queued change 29" }) })
    .locator(".mobile-worklist__notes");
  await aboveNotes.scrollIntoViewIfNeeded();
  await aboveNotes.click();
  await expect(aboveNotes).toHaveAttribute("aria-expanded", "true");
  await target.scrollIntoViewIfNeeded();
  const parked = await viewport.evaluate((element) => element.scrollTop);
  expect(parked).toBeGreaterThan(0);

  await target.click();
  await expect(page.locator(".mobile-detail-header__badge")).toHaveText("PR #42");
  await page.locator(".mobile-detail-header__back").click();

  await expect(page).toHaveURL(/\/m\/worklists\/5$/);
  await expect(target).toBeVisible();
  await expect(aboveNotes).toHaveAttribute("aria-expanded", "true");
  await expect.poll(() => viewport.evaluate((element) => element.scrollTop)).toBe(parked);

  // A fresh visit from the menu starts at the top.
  await page.locator(".mobile-worklist__bar").getByRole("button", { name: "Menu" }).click();
  await page.getByRole("navigation", { name: "Phone mode" }).getByRole("button", { name: "Worklists" }).click();
  await expect(page).toHaveURL(/\/m\/worklists\/5$/);
  await expect(page.getByRole("button", { name: "Queued change 1", exact: true })).toBeVisible();
  await expect.poll(() => viewport.evaluate((element) => element.scrollTop)).toBe(0);
});

test("Filters opens into view far down a list, and Back from an item keeps its rows", async ({ page }) => {
  const list = worklistResponse(5, "Review queue");
  const template = list.items[0]!;
  const pull = template.pull as unknown as { labels: { name: string; color: string }[] };
  pull.labels = Array.from({ length: 20 }, (_, index) => ({ name: `label-${index + 1}`, color: "0969da" }));
  list.items = Array.from({ length: 40 }, (_, index) => ({
    ...template,
    position: index,
    // Item 30 is the PR the mock API serves; the rest only need distinct keys.
    number: index === 29 ? 42 : 1000 + index,
    title: `Queued change ${index + 1}`,
    note: `Change ${index + 1} needs a second look.`,
    section: "Ready to merge",
  }));
  await mockApi(page);
  await routeWorklists(page, { lists: [list], requests: [] });

  await page.goto("/m/worklists/5");
  const viewport = page.locator(".mobile-worklist .kit-scrollbox__viewport");
  const target = page.getByRole("button", { name: "Queued change 30" });
  await target.scrollIntoViewIfNeeded();
  expect(await viewport.evaluate((element) => element.scrollTop)).toBeGreaterThan(0);

  await page.getByRole("button", { name: "Filter", exact: true }).click();
  const panel = page.getByLabel("Worklist filters");
  await expect(panel.getByRole("button", { name: /^Labels/ })).toBeInViewport();

  // With the panel and its long Labels list open, Back must still land on the opened row.
  await panel.getByRole("button", { name: /^Labels/ }).click();
  await target.scrollIntoViewIfNeeded();
  const rowTop = async () => (await target.boundingBox())!.y;
  const parkedTop = await rowTop();
  await target.click();
  await expect(page.locator(".mobile-detail-header__badge")).toHaveText("PR #42");
  await page.locator(".mobile-detail-header__back").click();

  await expect(page).toHaveURL(/\/m\/worklists\/5$/);
  await expect(target).toBeInViewport();
  // Scroll offsets are whole pixels, so allow subpixel rounding.
  await expect.poll(async () => Math.abs((await rowTop()) - parkedTop)).toBeLessThan(2);
});

test("a long agent note and caveat start truncated and expand in place on tap", async ({ page }) => {
  const list = worklistResponse(5, "Review queue");
  const sentences = (lead: string, count: number) =>
    Array.from({ length: count }, (_, index) => `${lead} sentence ${index + 1} explains what to check next.`).join(" ");
  list.items = [
    {
      ...list.items[0]!,
      note: `${sentences("Note", 12)} Final note sentence.`,
      caveat: `${sentences("Caveat", 6)} Final caveat sentence.`,
      caveat_level: "warning",
    },
  ];
  const server: WorklistServer = { lists: [list], requests: [] };
  await mockApi(page);
  await routeWorklists(page, server);

  await page.goto("/m/worklists/5");
  const notes = page.locator(".mobile-worklist__notes");
  const note = notes.locator(".mobile-worklist__note");
  const caveat = notes.locator(".mobile-worklist__caveat-text");
  const truncated = (element: HTMLElement) => element.scrollHeight > element.clientHeight + 1;
  await expect(notes).toHaveAttribute("aria-expanded", "false");
  expect(await note.evaluate(truncated)).toBe(true);
  expect(await caveat.evaluate(truncated)).toBe(true);
  const collapsedHeight = (await notes.boundingBox())!.height;

  await notes.click();

  await expect(page).toHaveURL(/\/m\/worklists\/5$/);
  await expect(notes).toHaveAttribute("aria-expanded", "true");
  expect(await note.evaluate(truncated)).toBe(false);
  expect(await caveat.evaluate(truncated)).toBe(false);
  expect((await notes.boundingBox())!.height).toBeGreaterThan(collapsedHeight * 2);
  await notes.getByText("Final caveat sentence.", { exact: false }).scrollIntoViewIfNeeded();
  await expect(notes.getByText("Final caveat sentence.", { exact: false })).toBeInViewport();
  const width = page.viewportSize()!.width;
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
  expect((await notes.boundingBox())!.x + (await notes.boundingBox())!.width).toBeLessThanOrEqual(width);

  await notes.click();
  await expect(notes).toHaveAttribute("aria-expanded", "false");
  expect(await note.evaluate(truncated)).toBe(true);
});

test("phone issue detail never shows the previously opened issue while the next one loads", async ({ page }) => {
  const titles = { 7: "Theme toggle does not stick", 8: "Search drops the last character" };
  const list = worklistResponse(5, "Review queue", [
    worklistItem({ position: 0, item_type: "issue", number: 7, title: titles[7] }),
    worklistItem({ position: 1, item_type: "issue", number: 8, title: titles[8] }),
  ]);
  const server: WorklistServer = { lists: [list], requests: [] };
  await mockApi(page);
  await routeWorklists(page, server);
  let release: () => void = () => {};
  const held = new Promise<void>((resolve) => {
    release = resolve;
  });
  await page.route(/\/api\/v1\/issues\/github\/acme\/widgets\/(7|8)(?:\/sync(?:\/async)?)?(?:\?|$)/, async (route) => {
    const number = Number(new URL(route.request().url()).pathname.match(/\/(7|8)(?:\/|$)/)![1]);
    if (number === 8) await held;
    const issue = { ...mockIssueFixture(7), Number: number, Title: number === 7 ? titles[7] : titles[8] };
    await route.fulfill({
      json: {
        issue,
        repo: { ...issue.repo, platform_repo_id: 1001 },
        events: [],
        platform_host: issue.platform_host,
        repo_owner: issue.repo_owner,
        repo_name: issue.repo_name,
        detail_loaded: true,
        detail_fetched_at: "2026-03-30T14:00:00Z",
      },
    });
  });

  await page.goto("/m/worklists/5");
  const main = page.locator(".mobile-main");
  await page.getByRole("button", { name: titles[7] }).click();
  await expect(page.locator(".mobile-detail-header__badge")).toHaveText("Issue #7");
  await expect(main.getByText(titles[7]).first()).toBeVisible();
  await page.locator(".mobile-detail-header__back").click();

  await page.getByRole("button", { name: titles[8] }).click();
  await expect(page.locator(".mobile-detail-header__badge")).toHaveText("Issue #8");
  await expect(main.getByText(titles[7])).toHaveCount(0);

  release();
  await expect(main.getByText(titles[8]).first()).toBeVisible();
});
