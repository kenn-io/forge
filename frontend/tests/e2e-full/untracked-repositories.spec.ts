import { expect, test } from "@playwright/test";
import { startIsolatedE2EServer, startIsolatedE2EServerWithOptions } from "./support/e2eServer";

// A fresh process keeps counts recorded by other specs out of this one's list.
test("suggests an opened untracked repository in Settings", async ({ page, context }) => {
  const server = await startIsolatedE2EServerWithOptions({ freshProcess: true });
  try {
    const base = server.info.base_url;
    const providerURL = "https://github.com/other/repo/pull/77";
    let providerLoads = 0;
    await context.route(providerURL, (route) => {
      providerLoads += 1;
      return route.fulfill({ contentType: "text/html", body: "provider" });
    });
    const opens = async () => {
      const response = await page.request.get(`${base}/api/v1/repos/untracked-opens`);
      expect(response.ok()).toBe(true);
      const rows = (await response.json()) as Array<{ name: string; count: number }>;
      return rows.find((row) => row.name === "repo")?.count ?? 0;
    };
    await page.goto(`${base}/pulls/github/acme/widgets/1`);
    const link = page.getByRole("link", { name: /External follow-up PR other\/repo#77/ });

    // Forge records the open when it resolves the clicked reference.
    await link.click();
    await page.getByRole("dialog").getByRole("button", { name: "Cancel" }).click();
    await expect(page.getByRole("dialog")).toHaveCount(0);
    await expect.poll(opens).toBe(1);

    // A modified click leaves opening the provider page to the browser. Chromium
    // doesn't report a cross-site background tab as a page, so watch its load.
    await link.click({ modifiers: ["ControlOrMeta"] });
    await expect.poll(() => providerLoads).toBe(1);
    await expect.poll(opens).toBe(2);

    await link.click();
    const [providerTab] = await Promise.all([
      context.waitForEvent("page"),
      page.getByRole("dialog").getByRole("button", { name: "Open on GitHub" }).click(),
    ]);
    await expect(providerTab).toHaveURL(providerURL);
    expect(providerLoads).toBe(2);
    await expect.poll(opens).toBe(3);

    await page.goto(`${base}/settings?section=settings-repositories`);
    const suggestions = page.locator(".repo-suggestions");
    await expect(suggestions.getByText("Suggested from links you opened")).toBeVisible();
    await expect(suggestions.getByRole("button", { name: "Add other/repo" })).toBeVisible();
  } finally {
    await server.stop();
  }
});

test("adds an untracked repository from a reference and opens the pull request", async ({ page }) => {
  const server = await startIsolatedE2EServer();
  try {
    const base = server.info.base_url;
    await page.goto(`${base}/pulls/github/acme/widgets/1`);
    await page.getByRole("link", { name: /External follow-up PR other\/repo#77/ }).click();
    await expect(page.getByRole("dialog")).toContainText("other/repo isn't in Forge yet.");
    await page.getByRole("button", { name: "Add and open" }).click();

    await expect(page).toHaveURL(`${base}/pulls/github/other/repo/77`);
    await expect(page.locator(".pull-detail .detail-title")).toContainText("External follow-up PR");
    await expect(page.getByRole("dialog")).toHaveCount(0);
  } finally {
    await server.stop();
  }
});

test("adds an untracked repository from its pull request page", async ({ page }) => {
  const server = await startIsolatedE2EServer();
  try {
    const base = server.info.base_url;
    await page.goto(`${base}/pulls/github/other/repo/77`);
    await expect(page.getByText("other/repo isn't in Forge yet.")).toBeVisible();
    await page.getByRole("button", { name: "Add other/repo" }).click();

    await expect(page.locator(".pull-detail .detail-title")).toContainText("External follow-up PR");
    await expect(page).toHaveURL(`${base}/pulls/github/other/repo/77`);
  } finally {
    await server.stop();
  }
});
