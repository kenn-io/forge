import { expect, test, type Page } from "@playwright/test";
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

test("workflow form errors render in the danger color", async ({ page }) => {
  await mockActionsDeploy(page, {
    inputs: [{ name: "version", type: "string", required: true, has_default: false }],
    runs: async (route, repo) => route.fulfill({ json: { repo, items: [], exhausted: true } }),
  });
  await page.route("**/api/v1/actions/github/org-a/project-a/workflows/deploy.yml/dispatch", async (route) =>
    route.fulfill({
      status: 422,
      contentType: "application/problem+json",
      json: { title: "Unprocessable", status: 422 },
    }),
  );
  const color = (locator: ReturnType<Page["getByText"]>, token: string) =>
    locator.evaluate((node, name) => {
      const probe = document.createElement("span");
      probe.style.color = `var(${name})`;
      document.body.append(probe);
      const expected = getComputedStyle(probe).color;
      probe.remove();
      return { actual: getComputedStyle(node).color, expected };
    }, token);

  await page.goto("/actions");
  await page.getByRole("button", { name: /Deploy/ }).click();
  await page.getByRole("textbox", { name: "Git ref" }).fill("");
  await page.getByRole("button", { name: "Run workflow" }).click();
  const fieldError = page.getByText("version is required.");
  await expect(fieldError).toBeVisible();
  const field = await color(fieldError, "--accent-red");
  expect(field.actual).toBe(field.expected);

  await page.getByRole("textbox", { name: "Git ref" }).fill("main");
  await page.getByRole("textbox", { name: /version/ }).fill("1.0");
  await page.getByRole("button", { name: "Run workflow" }).click();
  const notice = page.getByRole("region", { name: "Workflow dispatch form" }).getByRole("alert");
  await expect(notice).toBeVisible();
  const failed = await color(notice, "--accent-red");
  expect(failed.actual).toBe(failed.expected);
});
