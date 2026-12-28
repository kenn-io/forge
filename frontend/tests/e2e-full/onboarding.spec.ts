import { execFileSync } from "node:child_process";
import { mkdtempSync, mkdirSync, realpathSync, renameSync, rmSync, symlinkSync } from "node:fs";
import { createGitTestRepository } from "../../../scripts/test-git-fixture.mjs";
import os from "node:os";
import path from "node:path";
import { expect, test, type Page } from "@playwright/test";

import { startIsolatedE2EServerWithOptions, type IsolatedE2EServer } from "./support/e2eServer";

const defaultPlatformHost = "github.com";
const enterprisePlatformHost = "ghe.example.com";

type ConfiguredRepo = {
  provider: string;
  platform_host: string;
  owner: string;
  name: string;
  repo_path: string;
};

type PullRow = {
  repo: {
    platform_host: string;
    repo_path: string;
  };
};

type RepoSummary = {
  Platform: string;
  PlatformHost: string;
  Owner: string;
  Name: string;
};

function hasCommand(command: string, args: string[] = ["--version"]): boolean {
  try {
    execFileSync(command, args, { stdio: "ignore" });
    return true;
  } catch {
    return false;
  }
}

async function removeConfiguredRepositories(page: Page, baseURL: string): Promise<void> {
  const settingsResponse = await page.request.get(`${baseURL}/api/v1/settings`);
  expect(settingsResponse.ok()).toBe(true);
  const settings = (await settingsResponse.json()) as { repos: ConfiguredRepo[] };
  for (const repo of settings.repos) {
    const remove = await page.request.delete(
      `${baseURL}/api/v1/host/${encodeURIComponent(repo.platform_host)}` +
        `/repo/${encodeURIComponent(repo.provider)}/${encodeURIComponent(repo.owner)}/${encodeURIComponent(repo.name)}`,
      { headers: { "content-type": "application/json" } },
    );
    expect(remove.ok(), `failed to remove ${repo.provider}|${repo.platform_host}/${repo.repo_path}`).toBe(true);
  }
}

async function prepareGitHubOnboarding(page: Page, platformHost: string): Promise<void> {
  await page.addInitScript(() => {
    if (sessionStorage.getItem("kenn-forge:e2e-onboarding-initialized") !== "1") {
      localStorage.removeItem("kenn-forge:first-run-onboarding");
      sessionStorage.removeItem("kenn-forge:first-run-onboarding");
      sessionStorage.setItem("kenn-forge:e2e-onboarding-initialized", "1");
    }
  });
  await page.route("**/api/v1/tooling-status", async (route) => {
    await route.fulfill({
      contentType: "application/json",
      body: JSON.stringify({
        git: { available: true, version: "2.50" },
        gh: { available: true, authenticated: true, host: platformHost, user: "maintainer" },
        glab: { available: false, authenticated: false, host: "gitlab.com" },
      }),
    });
  });
  await page.route("**/api/v1/platform/user-repositories**", async (route) => {
    const url = new URL(route.request().url());
    expect(url.searchParams.get("provider")).toBe("github");
    expect(url.searchParams.get("platform_host")).toBe(platformHost);
    expect(url.searchParams.get("limit")).toBe("1000");
    await route.fulfill({
      contentType: "application/json",
      body: JSON.stringify({
        repositories: [
          {
            name_with_owner: "acme/widgets",
            ssh_url: `git@${platformHost}:acme/widgets.git`,
            default_branch: "main",
          },
        ],
      }),
    });
  });
}

async function prepareMockedOnboardingSync(page: Page): Promise<void> {
  // Repository configuration starts a real sync. Its live status must not
  // supersede the synthetic receipt and HTTP status supplied by these tests.
  await page.route("**/api/v1/events**", (route) => route.fulfill({ contentType: "text/event-stream", body: "" }));
  await page.route("**/api/v1/sync", (route) =>
    route.request().method() === "POST"
      ? route.fulfill({ status: 202, json: { instance_id: "instance", generation: 1 } })
      : route.continue(),
  );
}

async function configureWidgetRepository(page: Page, baseURL: string): Promise<void> {
  await page.setViewportSize({ width: 700, height: 900 });
  await page.goto(`${baseURL}/`);
  await expect(page.getByRole("heading", { name: "Which repositories do you work on?" })).toBeVisible();
  await page.getByRole("button", { name: "Continue with GitHub" }).click();
  await expect(page.getByRole("heading", { name: "Choose the repositories you maintain" })).toBeVisible();
  await expect(page.getByRole("listitem", { name: "Choose repos: current" })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(
    true,
  );
  await page.getByRole("checkbox", { name: /acme\/widgets/ }).click();
  await page.getByRole("button", { name: "Configure 1 repository" }).click();
  await expect(page.getByRole("heading", { name: "Open a pull request" })).toBeVisible({ timeout: 30_000 });
}

for (const recovery of [false, true])
  test(`registers a discovered local repository${recovery ? " after GitHub recovery" : ""}`, async ({ page }) => {
    const home = mkdtempSync(path.join(os.tmpdir(), "forge-onboarding-home-"));
    const previousHome = process.env.HOME;
    let server: IsolatedE2EServer | null = null;
    const cleanups: Array<() => void> = [];
    try {
      mkdirSync(path.join(home, "code"), { recursive: true });
      const repo = createGitTestRepository({ after: (cleanup: () => void) => cleanups.push(cleanup) });
      repo.git("commit", "--allow-empty", "-m", "Initial commit");
      const projectPath = path.join(repo.scratch, "alpha");
      renameSync(repo.root, projectPath);
      symlinkSync(projectPath, path.join(home, "code", "alpha"), "dir");
      process.env.HOME = home;
      server = await startIsolatedE2EServerWithOptions({ freshProcess: true });
      await removeConfiguredRepositories(page, server.info.base_url);
      await page.route("**/api/v1/tooling-status", (route) =>
        route.fulfill({
          json: {
            git: { available: true },
            gh: { available: false, authenticated: false },
            glab: { available: false, authenticated: false },
          },
        }),
      );
      await page.route("**/api/v1/accounts", (route) => route.fulfill({ json: { accounts: [] } }));
      if (recovery) {
        await page.route("**/api/v1/platform/user-repositories**", (route) =>
          route.fulfill({ json: { repositories: [] } }),
        );
      }
      await page.goto(`${server.info.base_url}/`);
      await expect(page.getByRole("heading", { name: "Which repositories do you work on?" })).toBeVisible();
      await page.getByRole("checkbox", { name: /alpha/ }).check();
      if (recovery) {
        const github = page.getByRole("listitem").filter({ has: page.getByText("GitHub", { exact: true }) });
        await github.getByRole("button", { name: "Connect with a token" }).click();
        await github.getByRole("button", { name: "Check again" }).click();
        await expect(page.getByRole("heading", { name: "Choose the repositories you maintain" })).toBeVisible();
      } else {
        await page.getByRole("button", { name: "Continue with 1 repository" }).click();
        await expect(page).toHaveURL(/\/workspaces$/);
        await page.getByRole("button", { name: "New workspace" }).click();
        const dialog = page.getByRole("dialog", { name: "New workspace" });
        await expect(dialog.getByRole("button", { name: /Filter repositories:.*alpha/ })).toBeVisible();
        await dialog.getByRole("button", { name: "Create workspace", exact: true }).click();
        await expect(page).toHaveURL(/\/terminal\//);
        await expect(page.getByText(`alpha · ${realpathSync(projectPath)}`, { exact: true }).first()).toBeVisible();
        await expect(page.getByRole("button", { name: /^Workspace ready / })).toBeVisible({ timeout: 30_000 });
      }
      const response = await page.request.get(`${server.info.base_url}/api/v1/projects`);
      const body = (await response.json()) as { projects: { local_path: string }[] };
      expect(body.projects).toHaveLength(1);
      expect(body.projects[0]?.local_path).toBe(realpathSync(projectPath));
    } finally {
      await server?.stop();
      if (previousHome === undefined) delete process.env.HOME;
      else process.env.HOME = previousHome;
      for (const cleanup of cleanups) cleanup();
      rmSync(home, { recursive: true, force: true });
    }
  });

test("registers a repository typed with ~ under Other location", async ({ page }) => {
  const home = mkdtempSync(path.join(os.tmpdir(), "forge-onboarding-home-"));
  const previousHome = process.env.HOME;
  let server: IsolatedE2EServer | null = null;
  const cleanups: Array<() => void> = [];
  try {
    const repo = createGitTestRepository({ after: (cleanup: () => void) => cleanups.push(cleanup) });
    repo.git("commit", "--allow-empty", "-m", "Initial commit");
    // Outside the folders setup scans, so only typing the path can add it.
    mkdirSync(path.join(home, "elsewhere"));
    const projectPath = path.join(home, "elsewhere", "beta");
    renameSync(repo.root, projectPath);
    process.env.HOME = home;
    server = await startIsolatedE2EServerWithOptions({ freshProcess: true });
    await removeConfiguredRepositories(page, server.info.base_url);
    await page.route("**/api/v1/tooling-status", (route) =>
      route.fulfill({
        json: {
          git: { available: true },
          gh: { available: false, authenticated: false },
          glab: { available: false, authenticated: false },
        },
      }),
    );
    await page.route("**/api/v1/accounts", (route) => route.fulfill({ json: { accounts: [] } }));
    await page.goto(`${server.info.base_url}/`);
    await page.getByRole("textbox", { name: "Other location" }).fill("~/elsewhere/beta");
    await page.getByRole("button", { name: "Continue with 1 repository" }).click();
    await expect(page).toHaveURL(/\/workspaces$/);
    const response = await page.request.get(`${server.info.base_url}/api/v1/projects`);
    const body = (await response.json()) as { projects: { local_path: string }[] };
    expect(body.projects.map((project) => project.local_path)).toEqual([realpathSync(projectPath)]);
  } finally {
    await server?.stop();
    if (previousHome === undefined) delete process.env.HOME;
    else process.env.HOME = previousHome;
    for (const cleanup of cleanups) cleanup();
    rmSync(home, { recursive: true, force: true });
  }
});

test("shows the Enterprise sign-in command on its own row", async ({ page }) => {
  let server: IsolatedE2EServer | null = null;
  try {
    server = await startIsolatedE2EServerWithOptions();
    await removeConfiguredRepositories(page, server.info.base_url);
    await page.route("**/api/v1/tooling-status", (route) =>
      route.fulfill({
        json: {
          git: { available: true },
          gh: {
            available: true,
            authenticated: false,
            host: "github-enterprise-super-long-hostname-for-example.organization.example.org",
          },
          glab: { available: false, authenticated: false },
        },
      }),
    );
    await page.route("**/api/v1/accounts", (route) => route.fulfill({ json: { accounts: [] } }));
    await page.setViewportSize({ width: 375, height: 900 });
    await page.goto(`${server.info.base_url}/`);
    const github = page.getByRole("listitem").filter({ has: page.getByText("GitHub", { exact: true }) });
    await github.getByRole("button", { name: "Details" }).click();
    const intro = github.getByText(/For github-enterprise-super-long-hostname-for-example/);
    const command = github.getByRole("button", { name: /Copy GitHub CLI sign-in command/ });
    await expect(intro).toHaveText(/check again:$/);
    await expect(command).toBeVisible();
    const introFontSize = await intro.evaluate((element) => getComputedStyle(element).fontSize);
    await expect(command).toHaveCSS("font-size", introFontSize);
    const introBox = await intro.boundingBox();
    const commandBox = await command.boundingBox();
    expect(introBox).not.toBeNull();
    expect(commandBox).not.toBeNull();
    expect(commandBox!.y).toBeGreaterThanOrEqual(introBox!.y + introBox!.height);
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth),
    ).toBe(true);
  } finally {
    await server?.stop();
  }
});

test("resumes setup after opening the empty pull list when sync is deferred", async ({ page, context }) => {
  let server: IsolatedE2EServer | null = null;
  try {
    server = await startIsolatedE2EServerWithOptions();
    await removeConfiguredRepositories(page, server.info.base_url);
    await prepareGitHubOnboarding(page, defaultPlatformHost);
    const reset = new Date(Date.now() + 3600000).toISOString();
    await page.route("**/api/v1/rate-limits", (route) =>
      route.fulfill({
        json: {
          local_ceilings: {},
          provider_pools: {
            pool: {
              provider: "github",
              platform_host: "github.com",
              principal_label: "account",
              rate_principal: "user:1",
              reserve_buffer: 200,
              sync_paused: false,
              sync_throttle_factor: 1,
              rest: { known: true, remaining: 100, limit: 5000, requests: 0, reset_at: reset },
              graphql: { known: true, remaining: 5000, limit: 5000, requests: 0, reset_at: reset },
            },
          },
        },
      }),
    );
    await page.route("**/api/v1/pulls?**", (route) => route.fulfill({ json: [] }));
    await configureWidgetRepository(page, server.info.base_url);
    await expect(page.getByText("No open pull requests yet")).toBeVisible();
    await page.getByRole("button", { name: "Open pull request view" }).click();
    await expect(page).toHaveURL(/\/pulls$/);
    await expect(page.getByRole("button", { name: "I’ll do this later" })).toBeHidden();
    await page.close();

    const next = await context.newPage();
    await next.goto(server.info.base_url);
    await expect(next.getByRole("heading", { name: "Open a pull request" })).toBeVisible();
  } finally {
    await server?.stop();
  }
});

test("shows the credential recovery action during setup", async ({ page }) => {
  let server: IsolatedE2EServer | null = null;
  try {
    server = await startIsolatedE2EServerWithOptions();
    await removeConfiguredRepositories(page, server.info.base_url);
    await prepareGitHubOnboarding(page, defaultPlatformHost);
    await prepareMockedOnboardingSync(page);
    await page.route("**/api/v1/sync/status", (route) =>
      route.fulfill({
        json: {
          running: false,
          full_sync: {
            instance_id: "instance",
            settled_generation: 1,
            successful_generation: 0,
            last_error:
              "no GitHub credential route for acme/widgets on github.com. Configure a GitHub token for this repository or owner in Forge's config.toml and restart Forge.",
          },
        },
      }),
    );
    await page.setViewportSize({ width: 700, height: 900 });
    await page.goto(`${server.info.base_url}/`);
    await page.getByRole("button", { name: "Continue with GitHub" }).click();
    await page.getByRole("checkbox", { name: /acme\/widgets/ }).click();
    await page.getByRole("button", { name: "Configure 1 repository" }).click();
    await expect(page.getByRole("alert")).toContainText("config.toml and restart Forge");
    await expect(page.getByRole("button", { name: "Retry sync" })).toBeVisible();
  } finally {
    await server?.stop();
  }
});

test("offers retry when accepted sync status is forbidden", async ({ page }) => {
  let server: IsolatedE2EServer | null = null;
  try {
    server = await startIsolatedE2EServerWithOptions();
    await removeConfiguredRepositories(page, server.info.base_url);
    await prepareGitHubOnboarding(page, defaultPlatformHost);
    await prepareMockedOnboardingSync(page);
    await page.route("**/api/v1/sync/status", (route) =>
      route.fulfill({
        status: 403,
        json: { code: "forbidden", status: 403, title: "Forbidden", detail: "Access denied", type: "about:blank" },
      }),
    );
    await page.goto(`${server.info.base_url}/`);
    await page.getByRole("button", { name: "Continue with GitHub" }).click();
    await page.getByRole("checkbox", { name: /acme\/widgets/ }).click();
    await page.getByRole("button", { name: "Configure 1 repository" }).click();
    await expect(page.getByRole("alert")).toContainText("Access denied");
    await expect(page.getByRole("button", { name: "Retry sync" })).toBeVisible();
  } finally {
    await server?.stop();
  }
});

test("keeps setup closed after choosing later with only a local repository", async ({ page, context }) => {
  const previousHome = process.env.HOME;
  let server: IsolatedE2EServer | null = null;
  const cleanups: Array<() => void> = [];
  try {
    const repo = createGitTestRepository({ after: (cleanup: () => void) => cleanups.push(cleanup) });
    repo.git("commit", "--allow-empty", "-m", "Initial commit");
    mkdirSync(path.join(repo.scratch, "code"));
    renameSync(repo.root, path.join(repo.scratch, "code", "alpha"));
    process.env.HOME = repo.scratch;
    server = await startIsolatedE2EServerWithOptions({ freshProcess: true });
    await removeConfiguredRepositories(page, server.info.base_url);
    await prepareGitHubOnboarding(page, defaultPlatformHost);
    await page.goto(server.info.base_url);
    await page.getByRole("checkbox", { name: /alpha/ }).check();
    await page.getByRole("button", { name: "Continue with GitHub" }).click();
    await expect(page.getByRole("heading", { name: "Choose the repositories you maintain" })).toBeVisible();
    const response = await page.request.get(`${server.info.base_url}/api/v1/projects`);
    expect((await response.json()).projects).toHaveLength(1);
    await page.getByRole("button", { name: "I’ll do this later" }).click();
    await expect(page.locator(".activity-feed")).toBeVisible();
    await page.close();

    const next = await context.newPage();
    await next.goto(server.info.base_url);
    await expect(next.locator(".activity-feed")).toBeVisible();
  } finally {
    await server?.stop();
    if (previousHome === undefined) delete process.env.HOME;
    else process.env.HOME = previousHome;
    for (const cleanup of cleanups) cleanup();
  }
});

test("keeps setup closed in a new session after choosing later with a code host repository", async ({ page, context }) => {
  const server = await startIsolatedE2EServerWithOptions();
  try {
    await removeConfiguredRepositories(page, server.info.base_url);
    await prepareGitHubOnboarding(page, defaultPlatformHost);
    await configureWidgetRepository(page, server.info.base_url);
    await page.getByRole("button", { name: "I’ll do this later" }).click();
    await expect(page.locator(".activity-feed")).toBeVisible();
    await page.close();

    const next = await context.newPage();
    await next.goto(server.info.base_url);
    await expect(next.locator(".activity-feed")).toBeVisible();
  } finally {
    await server.stop();
  }
});

test("first run reaches a ready PR workspace", async ({ page }) => {
  test.skip(!hasCommand("git") || !hasCommand("tmux", ["-V"]), "git and tmux are required for workspace setup");
  test.setTimeout(120_000);

  let server: IsolatedE2EServer | null = null;
  try {
    server = await startIsolatedE2EServerWithOptions();
    await removeConfiguredRepositories(page, server.info.base_url);
    await prepareGitHubOnboarding(page, defaultPlatformHost);
    await configureWidgetRepository(page, server.info.base_url);

    const persistedResponse = await page.request.get(`${server.info.base_url}/api/v1/settings`);
    expect(persistedResponse.ok()).toBe(true);
    const persisted = (await persistedResponse.json()) as { repos: ConfiguredRepo[] };
    expect(persisted.repos).toContainEqual(
      expect.objectContaining({
        provider: "github",
        platform_host: defaultPlatformHost,
        repo_path: "acme/widgets",
      }),
    );

    await page.reload();
    await expect(page.getByRole("heading", { name: "Open a pull request" })).toBeVisible({ timeout: 30_000 });
    await expect(page.getByText("Add widget caching layer", { exact: true })).toBeVisible();
    await page.getByRole("button", { name: /Continue with PR/ }).click();
    await page.getByRole("button", { name: "Open PR first" }).click();
    await expect(page).toHaveURL(/\/pulls\/github\/acme\/widgets\/1$/);

    await page.evaluate(() => sessionStorage.removeItem("kenn-forge:first-run-onboarding"));
    await page.goto(`${server.info.base_url}/`);
    await expect(page.getByRole("heading", { name: "Open a pull request" })).toBeVisible({ timeout: 30_000 });
    await page.getByRole("button", { name: /Continue with PR/ }).click();
    await page.getByRole("button", { name: "Create workspace" }).click();

    await expect(page).toHaveURL(/\/terminal\/[^/]+$/, { timeout: 30_000 });
    const workspaceID = decodeURIComponent(new URL(page.url()).pathname.split("/").at(-1) ?? "");
    await expect
      .poll(
        async () => {
          const response = await page.request.get(`${server!.info.base_url}/api/v1/workspaces/${workspaceID}`);
          expect(response.ok()).toBe(true);
          const workspace = (await response.json()) as { status: string; error_message?: string | null };
          if (workspace.status === "error") {
            throw new Error(workspace.error_message ?? `workspace ${workspaceID} failed to become ready`);
          }
          return workspace.status;
        },
        { timeout: 30_000 },
      )
      .toBe("ready");
    await expect
      .poll(async () => {
        const response = await page.request.get(`${server!.info.base_url}/api/v1/workspaces`);
        expect(response.ok()).toBe(true);
        const body = (await response.json()) as { workspaces: Array<{ item_number?: number }> };
        return body.workspaces.some((workspace) => workspace.item_number === 1);
      })
      .toBe(true);
  } finally {
    await server?.stop();
  }
});

test("first sync creates a pull under the authenticated enterprise host", async ({ page }) => {
  test.skip(!hasCommand("git"), "git is required for sync setup");
  test.setTimeout(120_000);

  let server: IsolatedE2EServer | null = null;
  try {
    server = await startIsolatedE2EServerWithOptions({ defaultPlatformHost: enterprisePlatformHost });
    await removeConfiguredRepositories(page, server.info.base_url);
    await prepareGitHubOnboarding(page, enterprisePlatformHost);

    const beforeSyncResponse = await page.request.get(`${server.info.base_url}/api/v1/pulls?limit=100`);
    expect(beforeSyncResponse.ok()).toBe(true);
    const beforeSync = (await beforeSyncResponse.json()) as PullRow[];
    expect(
      beforeSync.some(
        (pull) => pull.repo.platform_host === enterprisePlatformHost && pull.repo.repo_path === "acme/widgets",
      ),
    ).toBe(false);

    await configureWidgetRepository(page, server.info.base_url);

    const persistedResponse = await page.request.get(`${server.info.base_url}/api/v1/settings`);
    expect(persistedResponse.ok()).toBe(true);
    const persisted = (await persistedResponse.json()) as { repos: ConfiguredRepo[] };
    expect(persisted.repos).toContainEqual(
      expect.objectContaining({
        provider: "github",
        platform_host: enterprisePlatformHost,
        repo_path: "acme/widgets",
      }),
    );
    const afterSyncResponse = await page.request.get(`${server.info.base_url}/api/v1/pulls?limit=100`);
    expect(afterSyncResponse.ok()).toBe(true);
    const afterSync = (await afterSyncResponse.json()) as PullRow[];
    expect(afterSync).toContainEqual(
      expect.objectContaining({
        repo: expect.objectContaining({
          platform_host: enterprisePlatformHost,
          repo_path: "acme/widgets",
        }),
      }),
    );
  } finally {
    await server?.stop();
  }
});

test("missing gh stays usable on the mobile entry route", async ({ page }) => {
  let server: IsolatedE2EServer | null = null;
  try {
    server = await startIsolatedE2EServerWithOptions();
    await removeConfiguredRepositories(page, server.info.base_url);
    await page.addInitScript(() => {
      localStorage.removeItem("kenn-forge:first-run-onboarding");
      sessionStorage.removeItem("kenn-forge:first-run-onboarding");
    });
    await page.route("**/api/v1/tooling-status", async (route) => {
      await route.fulfill({
        contentType: "application/json",
        body: JSON.stringify({
          git: { available: true, version: "2.50" },
          gh: { available: false, authenticated: false, host: "github.com" },
          glab: { available: false, authenticated: false },
          github_token: { env: "KENN_FORGE_GITHUB_TOKEN", ready: false },
        }),
      });
    });

    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(`${server.info.base_url}/m`);
    await expect(page.getByRole("heading", { name: "Which repositories do you work on?" })).toBeVisible();
    await expect(page.getByRole("listitem", { name: "Repositories: current" })).toBeVisible();
    await expect(page.getByRole("img", { name: "GitHub" })).toBeVisible();
    await expect(page.getByText("GitLab, Forgejo, or Gitea")).toBeVisible();
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth),
    ).toBe(true);
  } finally {
    await server?.stop();
  }
});

test("Forgejo setup imports and syncs the complete provider identity", async ({ page }) => {
  test.setTimeout(120_000);

  let server: IsolatedE2EServer | null = null;
  try {
    server = await startIsolatedE2EServerWithOptions();
    await removeConfiguredRepositories(page, server.info.base_url);
    await page.addInitScript(() => {
      localStorage.removeItem("kenn-forge:first-run-onboarding");
      sessionStorage.removeItem("kenn-forge:first-run-onboarding");
    });

    await page.goto(`${server.info.base_url}/`);
    await expect(page.getByRole("heading", { name: "Which repositories do you work on?" })).toBeVisible();
    const forgejo = page.getByRole("listitem").filter({ has: page.getByText("Forgejo", { exact: true }) });
    await forgejo.getByRole("button", { name: "Choose repositories" }).click();

    const dialog = page.getByRole("dialog", { name: "Add repositories" });
    await expect(dialog.getByLabel("Host")).toHaveValue("codeberg.org");
    await dialog.getByLabel("Repository pattern").fill("forge-lab/*");
    await dialog.getByRole("button", { name: "Preview" }).click();
    await expect(dialog.getByText("forge-lab/service")).toBeVisible();
    await dialog.getByRole("button", { name: "Add selected repositories" }).click();

    await expect(page.getByRole("heading", { name: "Open a pull request" })).toBeVisible({ timeout: 30_000 });
    const settingsResponse = await page.request.get(`${server.info.base_url}/api/v1/settings`);
    expect(settingsResponse.ok()).toBe(true);
    const settings = (await settingsResponse.json()) as { repos: ConfiguredRepo[] };
    expect(settings.repos).toContainEqual(
      expect.objectContaining({
        provider: "forgejo",
        platform_host: "codeberg.org",
        owner: "forge-lab",
        name: "service",
        repo_path: "forge-lab/service",
      }),
    );
    await expect
      .poll(async () => {
        const response = await page.request.get(`${server!.info.base_url}/api/v1/repos`);
        expect(response.ok()).toBe(true);
        const repos = (await response.json()) as RepoSummary[];
        return repos.some(
          (repo) =>
            repo.Platform === "forgejo" &&
            repo.PlatformHost === "codeberg.org" &&
            repo.Owner === "forge-lab" &&
            repo.Name === "service",
        );
      })
      .toBe(true);
  } finally {
    await server?.stop();
  }
});
