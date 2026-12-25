import { expect, test, type Page } from "@playwright/test";
import { startIsolatedE2EServer, type IsolatedE2EServer } from "./support/e2eServer";

// Honor PLAYWRIGHT_CHROMIUM_BINARY when set so contributors on systems
// where Playwright's bundled Chromium can't launch (missing host libs)
// can point at a system Chromium. CI uses the bundled binary.
const chromiumBinary = process.env.PLAYWRIGHT_CHROMIUM_BINARY;
if (chromiumBinary) {
  test.use({ launchOptions: { executablePath: chromiumBinary } });
}

// Each test mutates the PR fixture body, so each leases its own
// pooled isolated server. That replaces the old serial run against
// the shared server and lets the tests execute in parallel.
test.describe("PR description task list", () => {
  async function openPullDetail(page: Page): Promise<IsolatedE2EServer> {
    const server = await startIsolatedE2EServer();
    await page.goto(`${server.info.base_url}/pulls/github/acme/widgets/1`);
    await page.locator(".pull-detail").waitFor({ state: "visible", timeout: 15_000 });
    await page.locator(".body-section .markdown-body").waitFor({ state: "visible" });
    // Wait for the page-load background sync to settle so it can't
    // race with our optimistic click and clobber the local body. On
    // a fresh isolated server the sync advances detail_fetched_at,
    // so the indicator clears on the store's first refetch poll.
    await expect(page.locator(".pull-detail .sync-indicator")).toHaveCount(0, { timeout: 15_000 });
    return server;
  }

  test("keeps long checklist text on the checkbox line", async ({ page }) => {
    await page.setViewportSize({ width: 900, height: 720 });
    const server = await openPullDetail(page);
    try {
      const body = page.locator(".body-section .markdown-body");
      const longItem = body.locator(".task-list-item--interactive").filter({ hasText: "Small, scoped PR" });
      await expect(longItem).toBeVisible();

      const metrics = await longItem.evaluate((li) => {
        const checkbox = li.querySelector<HTMLInputElement>('input[type="checkbox"]');
        if (!checkbox) throw new Error("missing task checkbox");

        const walker = document.createTreeWalker(li, NodeFilter.SHOW_TEXT);
        let textNode: Text | null = null;
        let offset = -1;
        while (walker.nextNode()) {
          const node = walker.currentNode as Text;
          offset = node.data.indexOf("Small");
          if (offset >= 0) {
            textNode = node;
            break;
          }
        }
        if (!textNode || offset < 0) throw new Error("missing checklist text");

        const range = document.createRange();
        range.setStart(textNode, offset);
        range.setEnd(textNode, offset + "Small".length);
        const textRect = range.getBoundingClientRect();
        const checkboxRect = checkbox.getBoundingClientRect();

        return {
          checkboxBottom: checkboxRect.bottom,
          checkboxTop: checkboxRect.top,
          textTop: textRect.top,
        };
      });

      expect(metrics.textTop).toBeLessThan(metrics.checkboxBottom);
      expect(Math.abs(metrics.textTop - metrics.checkboxTop)).toBeLessThan(8);
    } finally {
      await server.stop();
    }
  });

  test("spaces a leading note and task boxes like the Markdown around them", async ({ page }) => {
    const server = await openPullDetail(page);
    try {
      await page.locator(".edit-body-btn").click();
      await page.locator(".body-edit-textarea").fill("> [!NOTE]\n> Run the migration.\n\n- [ ] Add the endpoint");
      await page.locator(".body-edit .title-edit-save").click();

      const body = page.locator(".body-section .markdown-body");
      await expect(body.locator(".kit-markdown-alert")).toHaveCSS("margin-top", "0px");
      const gap = await body.locator(".task-list-item").evaluate((li) => {
        const box = li.querySelector(".kit-checkbox")!;
        const text = [...li.childNodes].find((node) => node.textContent?.includes("Add the endpoint"))!;
        const range = document.createRange();
        range.setStart(text, text.textContent!.indexOf("Add"));
        range.setEnd(text, text.textContent!.indexOf("Add") + 1);
        return range.getBoundingClientRect().left - box.getBoundingClientRect().right;
      });
      expect(gap).toBeGreaterThanOrEqual(8);
    } finally {
      await server.stop();
    }
  });

  test("renders highlighted code fences and strips forged Shiki styles through PR detail", async ({ page }) => {
    const server = await openPullDetail(page);
    try {
      await page.locator(".edit-body-btn").click();
      await page
        .locator(".body-edit-textarea")
        .fill(
          [
            "```toml",
            'model_provider = "my-custom"',
            "```",
            "",
            '<pre class="shiki" style="--shiki-light:#000000;--shiki-dark:#000000">',
            '<span style="--shiki-light:#000000;--shiki-dark:#000000">forged</span>',
            "</pre>",
          ].join("\n"),
        );
      await page.locator(".body-edit .title-edit-save").click();

      const body = page.locator(".body-section .markdown-body");
      const highlightedFence = body.locator("pre.shiki[style]").filter({ hasText: "model_provider" });
      const forgedBlock = body.locator("pre.shiki").filter({ hasText: "forged" });
      await expect(highlightedFence).toBeVisible();
      await expect(highlightedFence.locator("span[style]").first()).toBeVisible();
      await expect(forgedBlock).toBeVisible();
      await expect(forgedBlock).not.toHaveAttribute("style", /--shiki-light/);
      await expect(forgedBlock.locator("span")).not.toHaveAttribute("style", /--shiki-light/);
    } finally {
      await server.stop();
    }
  });

  test("checkbox clicks persist when navigation happens before the debounce", async ({ page }) => {
    await page.setViewportSize({ width: 900, height: 720 });
    const server = await openPullDetail(page);
    try {
      // Keep the 400ms save debounce pending until navigation flushes it.
      const now = Date.now();
      await page.clock.install({ time: now });
      await page.clock.pauseAt(now + 1_000);
      const body = page.locator(".body-section .markdown-body");
      const cb0 = body.locator('input[type="checkbox"][data-task-index="0"]');
      const cb1 = body.locator('input[type="checkbox"][data-task-index="1"]');
      const cb0Expected = !(await cb0.isChecked());
      const cb1Expected = !(await cb1.isChecked());
      const checkboxMarker = (checked: boolean) => (checked ? "[x]" : "[ ]");
      const patchRoute = /\/api\/v1\/pulls\/[^/]+\/[^/]+\/[^/]+\/1$/;
      const persisted = page.waitForResponse(
        (resp) => {
          if (resp.request().method() !== "PATCH" || !patchRoute.test(resp.url()) || !resp.ok()) {
            return false;
          }
          const body = resp.request().postData() ?? "";
          return (
            body.includes(`${checkboxMarker(cb0Expected)} Cmd+K opens palette, focus lands in the search input`) &&
            body.includes(`${checkboxMarker(cb1Expected)} Tab/Shift+Tab cycles within the palette dialog only`)
          );
        },
        { timeout: 5_000 },
      );

      await cb0.click();
      await expect(cb0).toBeChecked({ checked: cb0Expected });
      await cb1.click();
      await expect(cb1).toBeChecked({ checked: cb1Expected });

      await page.getByRole("combobox", { name: "Page: PRs", exact: true }).click();
      await page.getByRole("option", { name: "Activity", exact: true }).click();
      await expect(page).toHaveURL(/\/$/);
      await page.clock.resume();
      await persisted;
      await page.goto(`${server.info.base_url}/pulls/github/acme/widgets/1`);
      const reloadedBody = page.locator(".body-section .markdown-body");
      await reloadedBody.waitFor({ state: "visible" });

      await expect(reloadedBody.locator('input[type="checkbox"][data-task-index="0"]')).toBeChecked({
        checked: cb0Expected,
      });
      await expect(reloadedBody.locator('input[type="checkbox"][data-task-index="1"]')).toBeChecked({
        checked: cb1Expected,
      });
    } finally {
      await server.stop();
    }
  });

  test("drag handle reorders a task item and persists on reload", async ({ page }) => {
    const server = await openPullDetail(page);
    try {
      const body = page.locator(".body-section .markdown-body");
      const firstLabel = await body.locator('.task-list-item--interactive[data-task-index="0"]').textContent();
      expect(firstLabel ?? "").toMatch(/Cmd\+K/);

      const handle0 = body.locator('.task-drag-handle[data-task-index="0"]');
      const item2 = body.locator('.task-list-item--interactive[data-task-index="2"]');
      const handleBox = await handle0.boundingBox();
      const targetBox = await item2.boundingBox();
      if (!handleBox || !targetBox) {
        throw new Error("missing bounding boxes for drag");
      }
      const startX = handleBox.x + handleBox.width / 2;
      const startY = handleBox.y + handleBox.height / 2;
      const targetX = targetBox.x + 20;
      // Below the midpoint -> "drop after" so the item lands at index 2.
      const targetY = targetBox.y + targetBox.height * 0.85;
      const saved = page.waitForResponse(
        (response) =>
          response.request().method() === "PATCH" &&
          new URL(response.url()).pathname === "/api/v1/pulls/github/acme/widgets/1",
      );
      await page.mouse.move(startX, startY);
      await page.mouse.down();
      const steps = 8;
      for (let i = 1; i <= steps; i++) {
        await page.mouse.move(startX + ((targetX - startX) * i) / steps, startY + ((targetY - startY) * i) / steps, {
          steps: 4,
        });
      }
      await page.mouse.up();

      expect((await saved).ok()).toBe(true);
      await page.reload();
      const reloadedBody = page.locator(".body-section .markdown-body");
      await reloadedBody.waitFor({ state: "visible" });

      // The originally-first item ("Cmd+K …") now sits at index 2 after
      // the drag; the originally-second item ("Tab/Shift+Tab …") is now
      // at index 0.
      const slot0 = await reloadedBody.locator('.task-list-item--interactive[data-task-index="0"]').textContent();
      const slot2 = await reloadedBody.locator('.task-list-item--interactive[data-task-index="2"]').textContent();
      expect(slot0 ?? "").toMatch(/Tab\/Shift\+Tab/);
      expect(slot2 ?? "").toMatch(/Cmd\+K/);
    } finally {
      await server.stop();
    }
  });

  test("queued body save wins when an older PATCH finishes after a newer click", async ({ page }) => {
    const server = await openPullDetail(page);
    try {
      // Hold the first PATCH response so we can queue a newer body
      // while it's in flight. This exercises the single-flight body-
      // save queue: out-of-order responses must NOT clobber the
      // newer body, and the final persisted body must include both
      // toggles.
      const body = page.locator(".body-section .markdown-body");
      const cb0 = body.locator('input[type="checkbox"][data-task-index="0"]');
      const cb1 = body.locator('input[type="checkbox"][data-task-index="1"]');
      const cb0Initial = await cb0.isChecked();
      const cb1Initial = await cb1.isChecked();

      let patchRequests = 0;
      let releaseFirstPatch: () => void = () => undefined;
      const firstPatchHeld = new Promise<void>((resolve) => {
        releaseFirstPatch = resolve;
      });
      const patchRoute = /\/api\/v1\/pulls\/[^/]+\/[^/]+\/[^/]+\/1$/;
      await page.route(patchRoute, async (route) => {
        if (route.request().method() !== "PATCH") {
          await route.fallback();
          return;
        }
        patchRequests++;
        if (patchRequests === 1) {
          await firstPatchHeld;
        }
        await route.continue();
      });
      // Separate counter for completed responses — route.continue()
      // returns before the server replies, so request counts alone
      // can't tell us a PATCH has actually persisted.
      let patchResponses = 0;
      const onResponse = (resp: import("@playwright/test").Response) => {
        if (resp.request().method() === "PATCH" && patchRoute.test(resp.url())) {
          patchResponses++;
        }
      };
      page.on("response", onResponse);

      // Toggle the first checkbox; debounce fires and starts PATCH A
      // (which the route intercept holds).
      await cb0.click();
      await expect(cb0).toBeChecked({ checked: !cb0Initial });
      // Wait past the 400ms debounce so PATCH A has been dispatched
      // and is now blocked on firstPatchHeld.
      await expect.poll(() => patchRequests, { timeout: 3_000 }).toBe(1);

      // Toggle the second checkbox while PATCH A is in flight. Its
      // debounced save lands in the per-target queue, holding the
      // body with BOTH toggles.
      await cb1.click();
      await expect(cb1).toBeChecked({ checked: !cb1Initial });
      // Give the debounce a chance to fire and queue PATCH B. The
      // queue must hold it back until A returns.
      await page.waitForTimeout(800);
      expect(patchRequests).toBe(1);
      expect(patchResponses).toBe(0);

      // Release PATCH A. The queue then drains and fires PATCH B
      // with the latest body (both toggles). Wait for BOTH PATCH
      // responses to come back from the server before reloading,
      // otherwise the reload could race the second save and see
      // stale data.
      releaseFirstPatch();
      await expect.poll(() => patchResponses, { timeout: 5_000 }).toBe(2);
      expect(patchRequests).toBe(2);

      // Reload and confirm BOTH toggles persisted server-side. If
      // serialization regressed (PATCH A overwrote B's body via an
      // out-of-order response), the second checkbox would revert.
      page.off("response", onResponse);
      await page.unroute(patchRoute);
      await page.reload();
      const reloadedBody = page.locator(".body-section .markdown-body");
      await reloadedBody.waitFor({ state: "visible" });
      await expect(reloadedBody.locator('input[type="checkbox"][data-task-index="0"]')).toBeChecked({
        checked: !cb0Initial,
      });
      await expect(reloadedBody.locator('input[type="checkbox"][data-task-index="1"]')).toBeChecked({
        checked: !cb1Initial,
      });
    } finally {
      await server.stop();
    }
  });
});
