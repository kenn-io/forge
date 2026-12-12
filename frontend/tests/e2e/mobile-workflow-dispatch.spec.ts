import { devices, expect, test } from "@playwright/test";

import { mockActionsDeploy } from "./support/actionsWorkflows";

test.skip(({ browserName }) => browserName === "firefox", "Firefox does not support Playwright mobile emulation");
test.use({ ...devices["Pixel 5"] });

test("phone workflow form sizes the environment picker like the Git ref field", async ({ page }) => {
  await mockActionsDeploy(page, {
    environments: [{ name: "staging" }, { name: "production" }],
    inputs: [
      { name: "environment", type: "environment", required: true, has_default: false },
      { name: "region", type: "choice", required: false, has_default: false, options: ["us-east", "eu-west"] },
    ],
    runs: async (route, repo) => route.fulfill({ json: { repo, items: [], exhausted: true } }),
  });

  await page.goto("/actions");
  await page.getByRole("button", { name: /Deploy/ }).click();

  const ref = page.getByLabel("Git ref");
  await expect(ref).toBeVisible();
  const environment = page.getByRole("combobox", { name: "environment", exact: true });
  await expect(environment).toBeVisible();
  const refBox = await ref.boundingBox();
  const pickerBox = await environment.boundingBox();
  const regionBox = await page.getByRole("combobox", { name: "region", exact: true }).boundingBox();
  expect(refBox).not.toBeNull();
  expect(pickerBox).not.toBeNull();
  expect(regionBox).not.toBeNull();
  expect(pickerBox!.width).toBeCloseTo(refBox!.width, 0);
  expect(regionBox!.width).toBeCloseTo(refBox!.width, 0);
  expect(pickerBox!.x).toBeCloseTo(refBox!.x, 0);
});
