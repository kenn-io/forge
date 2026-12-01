import { expect, test } from "@playwright/test";
import type { PullDetail } from "../../src/lib/api/types.js";
import { createMockApiHandler } from "../../src/test/mockApiFetch";
import { mockApi } from "./support/mockApi";

test("the in-queue merge button removes the pull request from the merge queue after confirmation", async ({ page }) => {
  await mockApi(page);
  const api = createMockApiHandler();
  let queued = true;
  const dequeues: string[] = [];
  await page.route("**/api/v1/pulls/github/acme/widgets/42", async (route) => {
    const response = api.handle({ method: "GET", url: new URL(route.request().url()), bodyText: "" });
    const detail = (await response.json()) as PullDetail;
    detail.repo.capabilities.merge_mutation = true;
    detail.repo.capabilities.merge_queue_mutation = true;
    detail.merge_queue_target = { branch: "main", merge_method: "squash" };
    if (queued) {
      detail.merge_queue = {
        branch: "main",
        position: 3,
        state: "queued",
        enqueued_at: "2026-03-30T16:00:00Z",
        observed_at: "2026-03-30T16:00:00Z",
      };
    }
    await route.fulfill({ json: detail });
  });
  await page.route("**/api/v1/pulls/github/acme/widgets/42/merge/queue", async (route) => {
    dequeues.push(route.request().method());
    queued = false;
    await route.fulfill({ json: { status: "dequeued" } });
  });

  await page.goto("/pulls/github/acme/widgets/42");
  const button = page.locator(".btn--merge").first();
  await expect(button).toHaveText("In merge queue");
  await expect(button).toBeEnabled();

  await button.click();
  const confirm = page.getByRole("dialog", { name: "Remove from merge queue?" });
  await expect(confirm).toContainText("#42 will not merge until it is queued again.");
  await confirm.getByRole("button", { name: "Cancel" }).click();
  await expect(confirm).toHaveCount(0);
  expect(dequeues).toEqual([]);

  await button.click();
  await page.getByRole("dialog", { name: "Remove from merge queue?" }).getByRole("button", { name: "Remove" }).click();
  await expect(button).toHaveText("Add to merge queue");
  expect(dequeues).toEqual(["DELETE"]);
});

test("clicking the queue position pill shows the branch merge queue and navigates between queued pull requests", async ({
  page,
}) => {
  await mockApi(page);
  const api = createMockApiHandler();
  const queuedDetails = new Map<number, { position: number; state: string; title: string }>([
    [40, { position: 1, state: "mergeable", title: "Front of merge queue" }],
    [41, { position: 2, state: "awaiting_checks", title: "Middle of merge queue" }],
    [42, { position: 3, state: "queued", title: "Third in merge queue" }],
  ]);

  await page.route("**/api/v1/pulls/github/acme/widgets/*", async (route) => {
    const url = new URL(route.request().url());
    const match = url.pathname.match(/\/pulls\/github\/acme\/widgets\/(\d+)$/);
    if (!match) {
      await route.fallback();
      return;
    }
    const number = Number(match[1]);
    const queuedInfo = queuedDetails.get(number);
    const response = api.handle({
      method: "GET",
      url: new URL("/api/v1/pulls/github/acme/widgets/42", url),
      bodyText: "",
    });
    const detail = (await response.json()) as PullDetail;
    detail.merge_request.ID = number;
    detail.merge_request.Number = number;
    detail.merge_request.Title = queuedInfo?.title ?? detail.merge_request.Title;
    detail.merge_request.URL = `https://github.com/acme/widgets/pull/${number}`;
    detail.merge_request.BaseBranch = "main";
    if (queuedInfo) {
      detail.merge_queue_target = { branch: "main", merge_method: "squash" };
      detail.merge_queue = {
        branch: "main",
        position: queuedInfo.position,
        state: queuedInfo.state,
        enqueued_at: "2026-03-30T16:00:00Z",
        observed_at: "2026-03-30T16:00:00Z",
      };
    }
    await route.fulfill({ json: detail });
  });

  await page.route("**/api/v1/pulls**", async (route) => {
    const url = new URL(route.request().url());
    if (url.pathname !== "/api/v1/pulls" || url.searchParams.get("attributes") !== "merge_queue") {
      await route.fallback();
      return;
    }
    const detailResp = api.handle({
      method: "GET",
      url: new URL("/api/v1/pulls/github/acme/widgets/42", url),
      bodyText: "",
    });
    const baseDetail = (await detailResp.json()) as PullDetail;
    const rows = [...queuedDetails.entries()].map(([number, info]) => ({
      ...baseDetail.merge_request,
      ID: number,
      Number: number,
      Title: info.title,
      URL: `https://github.com/acme/widgets/pull/${number}`,
      BaseBranch: "main",
      repo: baseDetail.repo,
      merge_queue: {
        branch: "main",
        position: info.position,
        state: info.state,
        enqueued_at: "2026-03-30T16:00:00Z",
        observed_at: "2026-03-30T16:00:00Z",
      },
    }));
    await route.fulfill({ json: rows });
  });

  await page.goto("/pulls/github/acme/widgets/42");
  const chip = page.getByTestId("merge-queue-chip");
  await expect(chip).toContainText("#3 in queue");
  await chip.click();

  const panel = page.getByRole("region", { name: "main merge queue" });
  const links = panel.getByRole("list", { name: "Queued pull requests" }).getByRole("link");
  await expect(links).toHaveCount(3);
  await expect(links.nth(0)).toContainText("#40");
  await expect(links.nth(0)).toContainText("Front of merge queue");
  await expect(links.nth(2)).toHaveAttribute("aria-current", "true");

  await links.nth(0).click();
  await expect(page).toHaveURL(/\/pulls\/github\/acme\/widgets\/40$/);
  await expect(page.getByTestId("merge-queue-chip")).toContainText("#1 in queue");
  await expect(panel.getByRole("list", { name: "Queued pull requests" }).getByRole("link").nth(0)).toHaveAttribute(
    "aria-current",
    "true",
  );
});
