import { devices, expect, test, type Locator, type Page } from "@playwright/test";

import { mockApi } from "./support/mockApi";

test.skip(({ browserName }) => browserName === "firefox", "Firefox does not support Playwright mobile emulation");
test.use({ ...devices["Pixel 5"] });

test("phone PR title editor keeps both actions on screen", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 800 });
  await mockApi(page);
  await page.goto("/pulls/github/acme/widgets/42");
  await page.locator(".edit-title-btn").click();

  await expect(page.locator(".title-edit-save")).toBeInViewport({ ratio: 1 });
  await expect(page.locator(".title-edit-cancel")).toBeInViewport({ ratio: 1 });
});

test.describe("narrow desktop window", () => {
  test.use({
    viewport: { width: 700, height: 800 },
    userAgent: devices["Desktop Chrome"].userAgent,
    deviceScaleFactor: 1,
    isMobile: false,
    hasTouch: false,
  });

  test("PR title editor keeps both actions on screen", async ({ page }) => {
    await mockApi(page);
    await page.goto("/pulls/github/acme/widgets/42");
    await page.locator(".edit-title-btn").click();

    await expect(page.locator(".title-edit-save")).toBeInViewport({ ratio: 1 });
    await expect(page.locator(".title-edit-cancel")).toBeInViewport({ ratio: 1 });
  });
});

test("phone PR detail renders the primary actions as one kit action grid", async ({ page }, testInfo) => {
  await mockApi(page);

  await page.goto("/pulls/github/acme/widgets/42");

  // The detail lives in the phone shell: its header is the first row, names
  // the PR, offers Back to the list, and carries the shell menu at its end.
  const header = page.locator(".mobile-shell .mobile-detail-header");
  await expect(page.locator(".mobile-detail-header__badge")).toHaveText("PR #42");
  await expect(page.locator(".mobile-detail-header__back")).toHaveText("Pull requests");
  const headerBox = await header.boundingBox();
  expect(headerBox).not.toBeNull();
  expect(headerBox!.y).toBe(0);
  const menuBox = await header.getByRole("button", { name: "Menu" }).boundingBox();
  expect(menuBox).not.toBeNull();
  expect(menuBox!.x + menuBox!.width).toBeLessThanOrEqual(page.viewportSize()!.width);

  const grid = page.getByRole("group", { name: "Pull request actions" });
  await expect(grid).toBeVisible();
  await expect(grid.getByRole("button", { name: "Approve" })).toBeVisible();
  await expect(grid.getByRole("button", { name: "Close" })).toBeVisible();
  // Phone labels never truncate, even with the longest lifecycle label.
  const convert = grid.getByRole("button", { name: "Convert to draft" });
  await expect(convert).toBeVisible();
  expect(await convert.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  await expect(page.locator(".actions-menu-trigger")).toHaveCount(0);
  await expect(page.locator(".actions-row--measure")).toHaveCount(0);

  // Every action stays inside the viewport: no horizontal overflow from the grid.
  const box = await grid.boundingBox();
  expect(box).not.toBeNull();
  expect(box!.x).toBeGreaterThanOrEqual(0);
  expect(box!.x + box!.width).toBeLessThanOrEqual(page.viewportSize()!.width);

  await page.screenshot({ path: testInfo.outputPath("phone-pr-actions.png"), fullPage: false });

  // A deep link has no list history, so Back lands on the phone PR list.
  await page.locator(".mobile-detail-header__back").click();
  await expect(page).toHaveURL(/\/m\/pulls$/);
  await expect(page.locator(".mobile-shell .pull-item").first()).toBeVisible();
});

// The panel fits the viewport, and no page control paints over the modal:
// every sampled point on screen lands in its overlay.
async function expectUncoveredOnScreen(page: Page, dialog: Locator): Promise<void> {
  const box = await dialog.boundingBox();
  expect(box).not.toBeNull();
  const viewport = page.viewportSize()!;
  expect(box!.x).toBeGreaterThanOrEqual(0);
  expect(box!.y).toBeGreaterThanOrEqual(0);
  expect(box!.x + box!.width).toBeLessThanOrEqual(viewport.width);
  expect(box!.y + box!.height).toBeLessThanOrEqual(viewport.height);
  const uncovered = await dialog.evaluate((panel) => {
    const overlay = panel.closest(".kit-modal-overlay")!;
    const points: string[] = [];
    for (let y = 5; y < window.innerHeight; y += 20) {
      for (let x = 5; x < window.innerWidth; x += 20) {
        if (!overlay.contains(document.elementFromPoint(x, y))) points.push(`${x},${y}`);
      }
    }
    return points;
  });
  expect(uncovered).toEqual([]);
}

test("phone PR review form and label picker open as modals on screen", async ({ page }) => {
  await mockApi(page);

  await page.goto("/pulls/github/acme/widgets/42");
  const grid = page.getByRole("group", { name: "Pull request actions" });
  await grid.getByRole("button", { name: "Approve" }).click();

  const modal = page.locator('[role="dialog"][aria-modal="true"]');
  await expect(modal).toHaveAttribute("aria-label", "Submit pull request review");
  await expectUncoveredOnScreen(page, modal);
  // The modal keeps the phone touch-target floor.
  const cancel = modal.getByRole("button", { name: "Cancel" });
  expect((await cancel.boundingBox())!.height).toBeGreaterThanOrEqual(38);
  await cancel.click();
  await expect(modal).toHaveCount(0);

  await page.getByRole("button", { name: "Labels" }).click();
  await expect(modal).toHaveAttribute("aria-label", "Edit labels");
  await expectUncoveredOnScreen(page, modal);
  // Phone fields stay at 16px or larger, or iOS zooms the page on focus.
  const filter = modal.getByRole("searchbox", { name: "Filter labels" });
  expect(Number.parseFloat(await filter.evaluate((el) => getComputedStyle(el).fontSize))).toBeGreaterThanOrEqual(16);
  await modal.getByRole("button", { name: "Close label picker" }).click();
  await expect(modal).toHaveCount(0);
});

test("phone PR list keyboard focus moves row to row and the search field shows one focus ring", async ({ page }) => {
  await mockApi(page);
  // A flat list puts rows right after the scroll region; grouping adds repo headings between.
  await page.addInitScript(() => localStorage.setItem("kenn-forge:groupingMode", "flat"));

  await page.goto("/m/pulls");
  const rows = page.locator(".mobile-shell .pull-item");
  await expect(rows.nth(1)).toBeVisible();

  // Tab from the search field reaches the Filters toggle, the shell menu, the
  // Pin filter control, the labelled scroll region, the first row, then the
  // second row: the row's hover-only star control must not take a tab stop of
  // its own.
  const wrapper = page.locator(".mobile-triage-search-bar__search .kit-text-input");
  const restingBorder = await wrapper.evaluate((el) => getComputedStyle(el).borderTopColor);

  await page.getByRole("button", { name: "Filter", exact: true }).focus();
  await page.keyboard.press("Shift+Tab");
  const search = page.getByRole("searchbox", { name: "Search PRs" });
  await expect(search).toBeFocused();

  // The kit text field signals keyboard focus with its wrapper border alone;
  // a second outline ring around the same wrapper reads as double chrome.
  await expect(wrapper).not.toHaveCSS("border-top-color", restingBorder);
  await expect(wrapper).toHaveCSS("outline-style", "none");

  await page.keyboard.press("Tab");
  await expect(page.getByRole("button", { name: "Filter", exact: true })).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(page.getByRole("button", { name: "Menu" })).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(page.getByRole("button", { name: "Pin filter" })).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(page.getByRole("region", { name: "Focus list" })).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(rows.nth(0)).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(rows.nth(1)).toBeFocused();
});

test("phone PR detail tabs are one tab stop and switch with the arrow keys", async ({ page }) => {
  await mockApi(page);

  await page.goto("/pulls/github/acme/widgets/42");
  const conversation = page.getByRole("tab", { name: "Conversation" });
  const files = page.getByRole("tab", { name: /Files changed/ });
  await expect(conversation).toHaveAttribute("aria-selected", "true");

  // Tab from the detail header's last control lands on the active tab, and
  // the next Tab leaves the strip for the panel instead of walking the tabs.
  await page.locator(".mobile-detail-header").getByRole("button", { name: "Menu" }).focus();
  await page.keyboard.press("Tab");
  await expect(conversation).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(files).not.toBeFocused();
  await expect(conversation).toHaveAttribute("aria-selected", "true");

  // Arrow keys are what switch tabs.
  await conversation.focus();
  await page.keyboard.press("ArrowRight");
  await expect(files).toBeFocused();
  await expect(files).toHaveAttribute("aria-selected", "true");
  await expect(page.locator(".files-view")).toBeVisible();
});

test("phone PR detail never shows the previously opened PR while the next one loads", async ({ page }) => {
  await mockApi(page);
  let release: () => void = () => {};
  const held = new Promise<void>((resolve) => {
    release = resolve;
  });
  await page.route(/\/api\/v1\/pulls\/github\/acme\/widgets\/55(?:\/|$)/, async (route) => {
    await held;
    await route.fallback();
  });

  await page.goto("/m/pulls");
  const main = page.locator(".mobile-main");
  await page.locator(".mobile-shell .pull-item", { hasText: "Add browser regression coverage" }).click();
  await expect(main.getByText("Add browser regression coverage").first()).toBeVisible();
  await page.locator(".mobile-detail-header__back").click();

  await page.locator(".mobile-shell .pull-item", { hasText: "Refactor theme system" }).click();
  await expect(page.locator(".mobile-detail-header__badge")).toHaveText("PR #55");
  await expect(main.getByText("Add browser regression coverage")).toHaveCount(0);

  release();
  await expect(main.getByText("Refactor theme system").first()).toBeVisible();
});
