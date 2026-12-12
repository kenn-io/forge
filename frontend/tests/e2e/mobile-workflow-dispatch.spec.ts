import { devices, expect, test } from "@playwright/test";

import { mockApi, mockSettings } from "./support/mockApi";

test.skip(({ browserName }) => browserName === "firefox", "Firefox does not support Playwright mobile emulation");
test.use({ ...devices["Pixel 5"] });

test("phone workflow form sizes the environment picker like the Git ref field", async ({ page }) => {
  await mockApi(page);
  const repo = {
    provider: "github",
    platform_host: "github.com",
    platform_repo_id: 1014,
    owner: "org-a",
    name: "project-a",
    repo_path: "org-a/project-a",
    default_branch: "main",
    capabilities: { read_workflows: true, read_workflow_runs: true, workflow_dispatch: true },
    operations: { dispatch_workflow: { available: true } },
  };
  await page.route("**/api/v1/settings", async (route) =>
    route.fulfill({ json: { ...mockSettings, modes: { ...mockSettings.modes, actions: true } } }),
  );
  await page.route("**/api/v1/repos/summary", async (route) =>
    route.fulfill({ json: [{ owner: "org-a", name: "project-a", platform_host: "github.com", repo }] }),
  );
  await page.route("**/api/v1/actions/github/org-a/project-a/workflows", async (route) =>
    route.fulfill({
      json: {
        repo,
        environments: [{ name: "staging" }, { name: "production" }],
        workflows: [
          {
            id: "deploy.yml",
            name: "Deploy",
            path: ".github/workflows/deploy.yml",
            state: "active",
            available: true,
            definition_sha: "sha",
            inputs: [
              { name: "environment", type: "environment", required: true, has_default: false },
              { name: "region", type: "choice", required: false, has_default: false, options: ["us-east", "eu-west"] },
            ],
          },
        ],
      },
    }),
  );
  await page.route("**/api/v1/actions/github/org-a/project-a/runs**", async (route) =>
    route.fulfill({ json: { repo, items: [], exhausted: true } }),
  );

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
