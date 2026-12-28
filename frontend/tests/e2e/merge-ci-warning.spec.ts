import { expect, test } from "@playwright/test";
import type { PullDetail } from "../../src/lib/api/types.js";
import { createMockApiHandler } from "../../src/test/mockApiFetch";
import { mockApi } from "./support/mockApi";

test("warns about failed CI before an explicit immediate merge", async ({ page }) => {
  await mockApi(page);
  const api = createMockApiHandler();
  await page.route("**/api/v1/pulls/github/acme/widgets/42", async (route) => {
    const response = api.handle({ method: "GET", url: new URL(route.request().url()), bodyText: "" });
    const detail = (await response.json()) as PullDetail;
    detail.merge_request.CIStatus = "failure";
    detail.merge_request.CIChecksJSON = JSON.stringify([
      { name: "build", status: "completed", conclusion: "failure", url: "", app: "CI" },
      { name: "integration", status: "in_progress", conclusion: "", url: "", app: "CI" },
    ]);
    await route.fulfill({ json: detail });
  });

  const mergeRequests: string[] = [];
  await page.route("**/api/v1/pulls/github/acme/widgets/42/merge**", async (route) => {
    mergeRequests.push(new URL(route.request().url()).pathname);
    await route.fulfill({ json: { merged: true, sha: "merge-sha", message: "merged" } });
  });

  await page.goto("/pulls/github/acme/widgets/42");
  await page.locator(".btn--merge").first().click();
  const dialog = page.getByRole("dialog", { name: "Merge Pull Request" });
  await expect(dialog.getByRole("alert")).toHaveText(
    "CI has failed. Merging now will include changes with failing checks.",
  );
  await expect(dialog.getByRole("button", { name: "Merge after CI" })).toHaveCount(0);
  expect(mergeRequests).toEqual([]);
  await dialog.getByRole("button", { name: "Merge Anyway" }).click();
  await expect(dialog).toHaveCount(0);
  expect(mergeRequests).toEqual(["/api/v1/pulls/github/acme/widgets/42/merge"]);
});

test("the queued merge button cancels auto-merge while branch rules block merging", async ({ page }) => {
  await mockApi(page);
  const api = createMockApiHandler();
  let queued = true;
  const cancellations: string[] = [];
  await page.route("**/api/v1/pulls/github/acme/widgets/42", async (route) => {
    const response = api.handle({ method: "GET", url: new URL(route.request().url()), bodyText: "" });
    const detail = (await response.json()) as PullDetail;
    detail.deferred_merge_pending = queued;
    detail.merge_request.MergeableState = "blocked";
    detail.merge_request.merge_rules = "blocked";
    detail.merge_request.CIStatus = "pending";
    await route.fulfill({ json: detail });
  });
  await page.route("**/api/v1/pulls/github/acme/widgets/42/merge/deferred", async (route) => {
    cancellations.push(route.request().method());
    queued = route.request().method() === "POST";
    await route.fulfill({ json: { status: queued ? "queued" : "cancelled" } });
  });

  await page.goto("/pulls/github/acme/widgets/42");
  const button = page.locator(".btn--merge").first();
  await expect(button).toHaveText("Merging after CI");
  await expect(button).toBeEnabled();
  await button.click();
  await expect(button).toHaveText("Merge after CI");
  expect(cancellations).toEqual(["DELETE"]);
  await expect(page.getByRole("dialog", { name: "Merge Pull Request" })).toHaveCount(0);
  await button.click();
  const dialog = page.getByRole("dialog", { name: "Merge Pull Request" });
  await dialog.getByRole("button", { name: "Merge after CI", exact: true }).click();
  await expect(button).toHaveText("Merging after CI");
  expect(cancellations).toEqual(["DELETE", "POST"]);
});

test("a refused merge after CI shows the checks the server found", async ({ page }) => {
  await mockApi(page);
  const api = createMockApiHandler();
  let checksRead = false;
  let detailReads = 0;
  const mergeRequests: string[] = [];
  await page.route("**/api/v1/pulls/github/acme/widgets/42", async (route) => {
    const response = api.handle({ method: "GET", url: new URL(route.request().url()), bodyText: "" });
    const detail = (await response.json()) as PullDetail;
    detail.merge_request.CIStatus = checksRead ? "success" : "";
    detail.merge_request.CIChecksJSON = "";
    // The second read shows the sync that opening the page started as finished.
    // Until then the page keeps reading, which would hide a missing refresh.
    detail.detail_fetched_at = `2026-04-28T12:00:0${Math.min(++detailReads, 2)}Z`;
    if (checksRead) detail.merge_request.ci_observed_at = "2026-04-28T12:00:00Z";
    else delete detail.merge_request.ci_observed_at;
    await route.fulfill({ json: detail });
  });
  await page.route("**/api/v1/pulls/github/acme/widgets/42/merge**", async (route) => {
    if (route.request().method() !== "POST") return route.fallback();
    mergeRequests.push(new URL(route.request().url()).pathname);
    checksRead = true;
    await route.fulfill({
      status: 409,
      contentType: "application/problem+json",
      json: {
        type: "about:blank",
        title: "Conflict",
        status: 409,
        code: "conflict",
        detail: "no checks are pending; check the CI status, then merge again",
        details: { reason: "no_pending_checks" },
      },
    });
  });

  await page.goto("/pulls/github/acme/widgets/42");
  const button = page.locator(".btn--merge").first();
  await expect.poll(() => detailReads).toBe(2);
  await button.click();
  const dialog = page.getByRole("dialog", { name: "Merge Pull Request" });
  const mergeAfterCI = dialog.getByRole("button", { name: "Merge after CI", exact: true });
  await expect(dialog).toContainText("Checks are pending or not read yet.");
  await mergeAfterCI.click();
  await expect(page.getByText("no checks are pending; check the CI status, then merge again")).toBeVisible();

  await button.click();
  await expect(dialog).toBeVisible();
  await expect(mergeAfterCI).toHaveCount(0);
  expect(mergeRequests).toEqual(["/api/v1/pulls/github/acme/widgets/42/merge/deferred"]);
});

test("provider auto-merge shows Auto-merge enabled instead of Merging after CI once CI has passed", async ({
  page,
}) => {
  await mockApi(page);
  const api = createMockApiHandler();
  let autoMerge = true;
  await page.route("**/api/v1/pulls/github/acme/widgets/42", async (route) => {
    const response = api.handle({ method: "GET", url: new URL(route.request().url()), bodyText: "" });
    const detail = (await response.json()) as PullDetail;
    detail.deferred_merge_pending = autoMerge;
    detail.auto_merge_enabled = autoMerge;
    detail.merge_request.CIStatus = "success";
    detail.merge_request.CIChecksJSON = JSON.stringify([
      { name: "build", status: "completed", conclusion: "success", url: "", app: "GitHub Actions" },
    ]);
    await route.fulfill({ json: detail });
  });
  await page.route("**/api/v1/pulls/github/acme/widgets/42/merge/deferred", async (route) => {
    autoMerge = false;
    await route.fulfill({ json: { status: "cancelled" } });
  });

  await page.goto("/pulls/github/acme/widgets/42");
  const button = page.locator(".btn--merge").first();
  await expect(button).toHaveText("Auto-merge enabled");
  await expect(page.getByText(/Auto-merge is enabled on GitHub; CI has passed/)).toBeVisible();
  await button.click();
  await expect(button).toHaveText("Merge");
});

test("provider auto-merge names who enabled it and why GitHub is holding the PR", async ({ page }) => {
  await mockApi(page);
  const api = createMockApiHandler();
  await page.route("**/api/v1/pulls/github/acme/widgets/42", async (route) => {
    const response = api.handle({ method: "GET", url: new URL(route.request().url()), bodyText: "" });
    const detail = (await response.json()) as PullDetail;
    detail.deferred_merge_pending = true;
    detail.auto_merge_enabled = true;
    detail.auto_merge_enabled_by = "alice";
    detail.merge_request.MergeableState = "dirty";
    detail.merge_request.CIStatus = "failure";
    detail.merge_request.CIChecksJSON = JSON.stringify([
      { name: "build", status: "completed", conclusion: "failure", url: "", app: "GitHub Actions" },
    ]);
    await route.fulfill({ json: detail });
  });

  await page.goto("/pulls/github/acme/widgets/42");
  const button = page.locator(".btn--merge").first();
  await expect(button).toHaveText("Auto-merge enabled");
  await expect(button).toHaveAttribute("title", "Cancel auto-merge (enabled by @alice)");
  await expect(
    page.getByText(/Auto-merge is enabled by @alice, but merge conflicts block merging; CI checks are also failing/),
  ).toBeVisible();
});
