import type { Page, Route } from "@playwright/test";

import { mockApi, mockSettings } from "./mockApi";

type WorkflowInput = Record<string, unknown>;

export async function mockActionsDeploy(
  page: Page,
  options: {
    environments?: { name: string }[];
    inputs?: WorkflowInput[];
    runs: (route: Route, repo: unknown) => Promise<void>;
  },
): Promise<void> {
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
        environments: options.environments ?? [],
        workflows: [
          {
            id: "deploy.yml",
            name: "Deploy",
            path: ".github/workflows/deploy.yml",
            state: "active",
            available: true,
            definition_sha: "sha",
            inputs: options.inputs ?? [],
          },
        ],
      },
    }),
  );
  await page.route("**/api/v1/actions/github/org-a/project-a/runs**", async (route) => options.runs(route, repo));
}
