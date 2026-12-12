import { expect, test } from "@playwright/test";
import { mockActionsDeploy } from "./support/actionsWorkflows";

test("scrolls to the oldest workflow run", async ({ page }) => {
  await mockActionsDeploy(page, {
    runs: async (route, repo) => {
      const older = new URL(route.request().url()).searchParams.has("cursor");
      const items = Array.from({ length: older ? 1 : 50 }, (_, i) => ({
        actor: "user-a",
        conclusion: "success",
        created_at: "2026-08-27T12:30:00Z",
        event: "workflow_dispatch",
        head_sha: "0123456789abcdef",
        id: String(older ? 51 : i + 1),
        name: "Deploy",
        ref: "main",
        run_number: older ? 1 : 51 - i,
        status: "completed",
        workflow_id: "deploy.yml",
      }));
      await route.fulfill({ json: { repo, items, exhausted: older, ...(older ? {} : { next_cursor: "older" }) } });
    },
  });
  await page.goto("/actions");
  await page.getByRole("button", { name: /Deploy/ }).click();
  const viewport = page.getByRole("region", { name: "Recent workflow runs" });
  await expect(async () => {
    await viewport.evaluate((node) => {
      node.scrollTop = node.scrollHeight;
    });
    await expect(page.getByRole("button", { name: "Run 1 Deploy" })).toBeVisible();
  }).toPass();
});
