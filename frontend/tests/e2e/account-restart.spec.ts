import { expect, test } from "@playwright/test";
import { mockApi } from "./support/mockApi";

test("a saved token awaiting restart updates the account row", async ({ page }, testInfo) => {
  await mockApi(page);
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
  await expect(row).toContainText("Restart Forge");
  await page.screenshot({ path: testInfo.outputPath("account-restart.png") });
});
