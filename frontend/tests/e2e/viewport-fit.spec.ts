import { expect, test } from "@playwright/test";

import { mockApi } from "./support/mockApi";

test.beforeEach(async ({ page }) => {
  await mockApi(page);
});

test("switching settings categories preserves unsaved drafts", async ({ page }) => {
  await page.goto("/settings");
  await expect(page.locator(".settings-page")).toBeVisible();

  const nav = page.getByRole("navigation", { name: "Settings" });
  await nav
    .getByRole("button")
    .filter({ has: page.getByText("Workspaces", { exact: true }) })
    .click();
  const fontSize = page.getByLabel("Font size", { exact: true });
  await fontSize.fill("17");

  // Panels are hidden, not unmounted, on switch — an unsaved edit must
  // survive a round-trip through another category.
  await nav.getByRole("button", { name: "Activity" }).click();
  await expect(fontSize).toBeHidden();
  await nav
    .getByRole("button")
    .filter({ has: page.getByText("Workspaces", { exact: true }) })
    .click();
  await expect(fontSize).toHaveValue("17");
});
