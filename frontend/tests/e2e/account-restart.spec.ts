import { expect, test } from "@playwright/test";
import { mockApi } from "./support/mockApi";

test.use({ deviceScaleFactor: 2 });

test("a saved token awaiting restart updates the account row", async ({ page }, testInfo) => {
  await mockApi(page);
  await page.addInitScript(() => localStorage.setItem("kenn-forge-theme", "light"));
  let saved = false;
  await page.route("**/api/v1/accounts", async (route) => {
    if (route.request().method() === "POST") {
      saved = true;
      await route.fulfill({
        json: {
          kind: "github",
          host: "github.com",
          login: "user-a",
          ready: false,
          reason: "Restart Forge to use the connected token.",
        },
      });
    } else {
      await route.fulfill({
        json: {
          accounts: [
            {
              kind: "github",
              host: "github.com",
              ready: !saved,
              ...(saved ? { reason: "Restart Forge to use the connected token." } : {}),
            },
          ],
          githubSignIn: false,
        },
      });
    }
  });
  await page.goto("/settings");
  await page
    .getByRole("navigation", { name: "Settings" })
    .getByRole("button", { name: /Accounts/ })
    .click();
  const row = page.locator(".account").filter({ hasText: "github.com" });
  await expect(row.getByText("Ready", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Add account" }).click();
  await page.getByLabel("Token").fill("example-token");
  await page.getByRole("button", { name: "Connect", exact: true }).click();
  await expect(page.getByRole("status")).toContainText("Restart Forge");
  await expect(row.getByText("Ready", { exact: true })).toHaveCount(0);
  await expect(page.getByText("Restart Forge to use the connected token.")).toHaveCount(1);
  await expect(row.getByRole("button", { name: "Connect" })).toHaveCount(0);
  await page.evaluate(() => document.fonts.ready);
  const panel = page.locator(".settings-panel:visible");
  await panel.screenshot({ path: testInfo.outputPath("account-restart-light.png") });
  await page.getByRole("button", { name: "Toggle theme" }).click();
  await expect(page.locator("html")).toHaveClass(/dark/);
  await page.waitForTimeout(1000);
  await panel.screenshot({ path: testInfo.outputPath("account-restart-dark.png") });
  await page.getByRole("button", { name: "Cancel" }).click();
  await expect(row).toContainText("Restart Forge");
  await expect(row.getByRole("button", { name: "Connect" })).toBeVisible();
});
