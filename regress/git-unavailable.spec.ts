import { execFileSync } from "node:child_process";
import { mkdtempSync, mkdirSync, realpathSync, rmSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { expect, test } from "@playwright/test";
import { createGitTestRepository } from "../scripts/test-git-fixture.mjs";
import {
  startIsolatedE2EServerWithOptions,
  type IsolatedE2EServer,
} from "../frontend/tests/e2e-full/support/e2eServer";

test("retries a local repository when Git becomes available", async ({ page }) => {
  test.skip(process.platform === "win32", "shell launcher fixture requires Unix");
  const home = mkdtempSync(path.join(os.tmpdir(), "forge-onboarding-home-"));
  const previousHome = process.env.HOME;
  const previousPath = process.env.PATH;
  const cleanups: Array<() => void> = [];
  let server: IsolatedE2EServer | null = null;
  try {
    const repo = createGitTestRepository({ after: (cleanup: () => void) => cleanups.push(cleanup) });
    const repoPath = realpathSync(repo.root);
    const realGit = execFileSync("sh", ["-c", "command -v git"], { encoding: "utf8" }).trim();
    const bin = path.join(home, "bin");
    const sentinel = path.join(home, "unavailable");
    mkdirSync(bin);
    writeFileSync(sentinel, "");
    const quote = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;
    writeFileSync(
      path.join(bin, "git"),
      `#!/bin/sh\nif [ "$PWD" = ${quote(repoPath)} ] && [ -f ${quote(sentinel)} ]; then\n  echo 'xcode-select: note: No developer tools were found' >&2\n  exit 1\nfi\nexec ${quote(realGit)} "$@"\n`,
      { mode: 0o755 },
    );
    process.env.HOME = home;
    process.env.PATH = `${bin}${path.delimiter}${previousPath ?? ""}`;
    server = await startIsolatedE2EServerWithOptions({ freshProcess: true });
    const settings = await (await page.request.get(`${server.info.base_url}/api/v1/settings`)).json();
    for (const repo of settings.repos) {
      const response = await page.request.delete(
        `${server.info.base_url}/api/v1/host/${encodeURIComponent(repo.platform_host)}/repo/${encodeURIComponent(repo.provider)}/${encodeURIComponent(repo.owner)}/${encodeURIComponent(repo.name)}`,
      );
      expect(response.ok()).toBe(true);
    }
    await page.route("**/api/v1/tooling-status", (route) =>
      route.fulfill({ json: { git: { available: true }, gh: { available: false }, glab: { available: false } } }),
    );
    await page.route("**/api/v1/accounts", (route) => route.fulfill({ json: { accounts: [] } }));
    await page.goto(`${server.info.base_url}/`);
    await page.getByLabel("Other location").fill(repoPath);
    await page.getByRole("button", { name: "Add", exact: true }).click();
    await page.getByRole("button", { name: "Continue with 1 repository" }).click();
    await expect(page.getByRole("alert")).toBeVisible();
    if (process.env.REGRESS_SCREENSHOT) {
      await page
        .locator("input:focus, button:focus")
        .evaluateAll((elements) => elements.forEach((element) => (element as HTMLElement).blur()));
      await page.screenshot({ path: process.env.REGRESS_SCREENSHOT });
    }
    await expect(page.getByRole("alert")).toContainText("Git can't run");
    rmSync(sentinel);
    await page.getByRole("button", { name: "Continue with 1 repository" }).click();
    await expect(page).toHaveURL(/\/workspaces$/);
  } finally {
    await server?.stop();
    if (previousHome === undefined) delete process.env.HOME;
    else process.env.HOME = previousHome;
    if (previousPath === undefined) delete process.env.PATH;
    else process.env.PATH = previousPath;
    for (const cleanup of cleanups) cleanup();
    rmSync(home, { recursive: true, force: true });
  }
});
