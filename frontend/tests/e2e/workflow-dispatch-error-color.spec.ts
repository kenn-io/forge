import { expect, test } from "@playwright/test";
import { mockApi, mockSettings } from "./support/mockApi";

test("workflow form field errors render in the danger color", async ({ page }) => {
  await mockApi(page);
  const repo = {
    provider: "github",
    platform_host: "github.com",
    platform_repo_id: 1015,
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
        environments: [],
        workflows: [
          {
            id: "deploy.yml",
            name: "Deploy",
            path: ".github/workflows/deploy.yml",
            state: "active",
            available: true,
            definition_sha: "sha",
            inputs: [{ name: "version", type: "string", required: true, has_default: false }],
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
  await page.getByRole("textbox", { name: "Git ref" }).fill("");
  await page.getByRole("button", { name: "Run workflow" }).click();

  const error = page.getByText("version is required.");
  await expect(error).toBeVisible();
  const colors = await error.evaluate((node) => {
    const probe = document.createElement("span");
    probe.style.color = "var(--accent-red)";
    document.body.append(probe);
    const expected = getComputedStyle(probe).color;
    probe.remove();
    return { actual: getComputedStyle(node).color, expected };
  });
  expect(colors.actual).toBe(colors.expected);
});
