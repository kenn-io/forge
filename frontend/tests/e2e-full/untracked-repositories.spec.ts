import { expect, test } from "@playwright/test";
import { startIsolatedE2EServerWithOptions } from "./support/e2eServer";

// A fresh process keeps counts recorded by other specs out of this one's list.
test("suggests an opened untracked repository in Settings", async ({ page }) => {
  const server = await startIsolatedE2EServerWithOptions({ freshProcess: true });
  try {
    const base = server.info.base_url;
    await page.route("https://github.com/other/repo/pull/77", (route) =>
      route.fulfill({ contentType: "text/html", body: "Provider destination" }),
    );
    await page.goto(`${base}/pulls/github/acme/widgets/1`);
    // Opening the initial tracked PR also records a visit at this endpoint.
    // Wait for the clicked repository before Settings reads its suggestions.
    const recorded = page.waitForResponse((response) => {
      const request = response.request();
      if (!response.url().endsWith("/api/v1/repos/untracked-opens") || request.method() !== "POST") return false;
      const body = request.postDataJSON();
      return body.provider === "github" && body.owner === "other" && body.name === "repo" && body.number === 77;
    });
    await page.getByRole("link", { name: /External follow-up PR other\/repo#77/ }).click();
    expect((await recorded).ok()).toBe(true);

    await page.goto(`${base}/settings?section=settings-repositories`);
    const suggestions = page.locator(".repo-suggestions");
    await expect(suggestions.getByText("Suggested from links you opened")).toBeVisible();
    await expect(suggestions.getByRole("button", { name: "Add other/repo" })).toBeVisible();
  } finally {
    await server.stop();
  }
});

test("opens Repositories settings directly from an untracked pull request error", async ({ page }) => {
  const server = await startIsolatedE2EServerWithOptions({ freshProcess: true });
  try {
    const base = server.info.base_url;
    await page.goto(`${base}/pulls/github/other/repo/77`);
    await expect(page.getByText("other/repo is not tracked in Forge.")).toBeVisible();
    await expect(page.getByText(/Settings → Repositories/)).toHaveCount(0);
    await page.getByRole("button", { name: "Open repository settings" }).click();
    await expect(page).toHaveURL(/\/settings\?section=settings-repositories$/);
    const suggestions = page.locator(".repo-suggestions");
    await expect(suggestions.getByRole("button", { name: "Add other/repo" })).toBeVisible();
  } finally {
    await server.stop();
  }
});
