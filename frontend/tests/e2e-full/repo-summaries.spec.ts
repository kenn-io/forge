import { expect, test, type Page } from "@playwright/test";
import { startIsolatedE2EServer, startIsolatedE2EServerWithOptions } from "./support/e2eServer";

function repoBrowserBlobLoaded(page: Page, path: string) {
  return page.waitForResponse((response) => {
    const url = new URL(response.url());
    return (
      response.request().method() === "GET" &&
      url.pathname === "/api/v1/repo/github/acme/widgets/browser/blob" &&
      url.searchParams.get("path") === path &&
      response.ok()
    );
  });
}

test.describe("repository summaries", () => {
  test("hides a configured non-github default host in repo labels", async ({ page }) => {
    const server = await startIsolatedE2EServerWithOptions({
      defaultPlatformHost: "ghe.example.com",
    });
    try {
      await page.goto(`${server.info.base_url}/repos`);

      const repoCards = page.locator(".repo-card");
      const enterpriseCard = repoCards
        .filter({
          has: page.getByRole("button", {
            name: /enterprise\s*\/\s*service/,
          }),
        })
        .first();
      await expect(enterpriseCard).toBeVisible();
      await expect(enterpriseCard.getByText("ghe.example.com")).toHaveCount(0);

      const githubCard = repoCards
        .filter({
          has: page.getByRole("button", {
            name: /acme\s*\/\s*widgets/,
          }),
        })
        .first();
      await expect(githubCard).toBeVisible();
      await expect(githubCard.getByText("github.com")).toBeVisible();
    } finally {
      await server.stop();
    }
  });

  test("opens the source browser from a repository card through the real backend", async ({ page }) => {
    const server = await startIsolatedE2EServer();
    try {
      const readmeLoaded = repoBrowserBlobLoaded(page, "README.md");
      await page.goto(`${server.info.base_url}/repos`);

      const widgetsCard = page
        .locator(".repo-card")
        .filter({
          has: page.getByRole("button", {
            name: /acme\s*\/\s*widgets/,
          }),
        })
        .first();
      await widgetsCard.waitFor({ state: "visible", timeout: 10_000 });
      await widgetsCard.getByRole("button", { name: "View repository source for acme widgets on github.com" }).click();
      await readmeLoaded;

      await expect(page).toHaveURL(/\/repo\/browser\?provider=github/);
      const browser = page.getByRole("region", { name: "Repository source browser" });
      await expect(browser).toBeVisible();
      await expect(browser.locator(".repo-browser__repo")).toHaveText("acme/widgets");
      const viewer = browser.getByRole("main", { name: "Selected file" });
      await expect(viewer.locator(".repo-browser__path")).toContainText("README.md");
      await expect(viewer.locator(".repo-browser__source")).toContainText("# Widget Service");
    } finally {
      await server.stop();
    }
  });

  test("remembers filters after tab changes", async ({ page }) => {
    await page.goto("/repos");

    await page.getByPlaceholder("Filter repositories").fill("acme");
    await page.getByRole("button", { name: "Has issues" }).click();
    await page.locator(".repo-page__sort-dropdown").getByRole("button", { name: "Name" }).click();
    await page.locator(".kit-filter-dropdown__panel").getByRole("button", { name: "Open issues" }).click();

    const repoCards = page.locator(".repo-card");
    await expect(repoCards).toHaveCount(2);
    await expect(repoCards.nth(0).getByRole("button", { name: /acme\s*\/\s*widgets/ })).toBeVisible();
    await expect(repoCards.nth(1).getByRole("button", { name: /acme\s*\/\s*tools/ })).toBeVisible();
    await expect(page.getByRole("button", { name: /acme\s*\/\s*archived/ })).toHaveCount(0);

    await page.getByRole("button", { name: "PRs", exact: true }).click();
    await expect(page).toHaveURL(/\/pulls$/);

    await page.getByRole("button", { name: "Repos", exact: true }).click();
    await expect(page).toHaveURL(/\/repos$/);
    await expect(page.getByPlaceholder("Filter repositories")).toHaveValue("acme");
    await expect(page.getByRole("button", { name: "Has issues" })).toHaveClass(/repo-page__filter--active/);
    await expect(page.locator(".repo-page__sort-dropdown").getByRole("button", { name: "Open issues" })).toBeVisible();

    await expect(repoCards).toHaveCount(2);
    await expect(repoCards.nth(0).getByRole("button", { name: /acme\s*\/\s*widgets/ })).toBeVisible();
    await expect(repoCards.nth(1).getByRole("button", { name: /acme\s*\/\s*tools/ })).toBeVisible();
    await expect(page.getByRole("button", { name: /acme\s*\/\s*archived/ })).toHaveCount(0);
  });

  test("the repository selector shows the open PR count from the repository card", async ({ page }) => {
    const server = await startIsolatedE2EServer();
    try {
      await page.goto(`${server.info.base_url}/repos`);
      const widgetsCard = page
        .locator(".repo-card")
        .filter({ has: page.getByRole("button", { name: /acme\s*\/\s*widgets/ }) })
        .first();
      const openPRs = widgetsCard.getByRole("button", { name: /\d+\s+Open PRs/ });
      await expect(openPRs).toBeVisible();
      const count = Number(/\d+/.exec((await openPRs.textContent()) ?? "")?.[0]);
      expect(count).toBeGreaterThan(0);

      await page.goto(`${server.info.base_url}/pulls`);
      await page.getByRole("button", { name: /Select repository/ }).click();
      await expect(page.getByRole("option", { name: /acme\/widgets/ })).toHaveAccessibleDescription(
        `${count} open ${count === 1 ? "pull request" : "pull requests"}`,
      );
    } finally {
      await server.stop();
    }
  });

  test("shows repo stats and can create an issue", async ({ page }) => {
    await page.goto("/repos");

    const widgetsCard = page
      .locator(".repo-card")
      .filter({
        has: page.getByRole("button", {
          name: /acme\s*\/\s*widgets/,
        }),
      })
      .first();

    await widgetsCard.waitFor({ state: "visible", timeout: 10_000 });
    await expect(page.getByText("Total repos")).toBeVisible();
    await expect(widgetsCard).toContainText("Open PRs");
    await expect(widgetsCard).toContainText("Recent open issues");
    await expect(
      widgetsCard.getByRole("link", {
        name: "Open acme/widgets on GitHub",
      }),
    ).toHaveAttribute("href", "https://github.com/acme/widgets");

    await expect(widgetsCard.getByRole("button", { name: "View PRs" })).toHaveCount(0);
    await expect(widgetsCard.getByRole("button", { name: "View issues" })).toHaveCount(0);

    await widgetsCard.getByRole("button", { name: /\d+\s+Open PRs/ }).click();
    await expect(page).toHaveURL(/\/pulls$/);

    await page.goto("/repos");
    await widgetsCard.waitFor({ state: "visible", timeout: 10_000 });
    await widgetsCard.getByRole("button", { name: /\d+\s+Open issues/ }).click();
    await expect(page).toHaveURL(/\/issues$/);

    await page.goto("/repos");
    await widgetsCard.waitFor({ state: "visible", timeout: 10_000 });
    await widgetsCard.getByRole("button", { name: "New issue" }).click();

    const dialog = page.getByRole("dialog", {
      name: "New issue in acme/widgets",
    });
    await expect(dialog).toBeVisible();
    await dialog.getByPlaceholder("Issue title").fill("Repo overview follow-up");

    const bodyEditor = dialog.getByRole("textbox", {
      name: "Describe the problem, context, or follow-up work",
    });
    await bodyEditor.click();
    await page.keyboard.type("Add additional filters @al");
    await expect(page.getByRole("option", { name: /@alice/ })).toBeVisible();
    await page.keyboard.press("Enter");
    await expect(bodyEditor).toContainText("@alice");

    await dialog.getByRole("button", { name: "Create issue" }).click();

    await expect(page).toHaveURL(/\/issues\/github\/acme\/widgets\/\d+$/);
    await page.locator(".issue-detail").waitFor({
      state: "visible",
      timeout: 10_000,
    });
    await expect(page.locator(".issue-detail")).toContainText("Repo overview follow-up");
    await expect(
      page.locator(".issue-detail .kit-color-label", {
        hasText: "created-from-repos",
      }),
    ).toBeVisible();
  });

  test("keeps a half-written issue after leaving the Repos page", async ({ page }) => {
    const card = page
      .locator(".repo-card")
      .filter({ has: page.getByRole("button", { name: /acme\s*\/\s*widgets/ }) })
      .first();
    const title = page.getByPlaceholder("Issue title");
    const body = page.getByRole("textbox", { name: "Describe the problem, context, or follow-up work" });
    await page.goto("/repos");
    await card.getByRole("button", { name: "New issue" }).click();
    await title.fill("Half a title");
    await body.fill("Half a body");

    await page.goto("/pulls");
    await page.goto("/repos");
    await card.getByRole("button", { name: "New issue" }).click();
    await expect(title).toHaveValue("Half a title");
    await expect(body).toHaveText("Half a body");
  });

  test("anchors the new issue dialog to the bottom of a phone viewport", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto("/repos");

    const widgetsCard = page
      .locator(".repo-card")
      .filter({ has: page.getByRole("button", { name: /acme\s*\/\s*widgets/ }) })
      .first();
    await widgetsCard.waitFor({ state: "visible", timeout: 10_000 });
    await widgetsCard.getByRole("button", { name: "New issue" }).click();

    const dialog = page.getByRole("dialog", { name: "New issue in acme/widgets" });
    await expect(dialog).toBeVisible();
    await expect(dialog.getByRole("heading", { name: "New issue in acme/widgets" })).toBeVisible();
    await expect(dialog.getByRole("button", { name: "Create issue" })).toBeVisible();

    const box = await dialog.boundingBox();
    expect(box).not.toBeNull();
    expect(Math.abs(844 - (box!.y + box!.height))).toBeLessThanOrEqual(2);
  });

  test("stacks the repository toolbar before its controls overflow", async ({ page }) => {
    await page.setViewportSize({ width: 940, height: 900 });
    await page.goto("/repos");
    await page.locator(".repo-page__toolbar").waitFor({ state: "visible" });

    const narrow = await page.evaluate(() => {
      const toolbar = document.querySelector<HTMLElement>(".repo-page__toolbar");
      const search = document.querySelector<HTMLElement>(".repo-page__search");
      const filters = document.querySelector<HTMLElement>(".repo-page__filters");
      const sort = document.querySelector<HTMLElement>(".repo-page__sort");
      if (!toolbar || !search || !filters || !sort) return null;
      const toolbarRect = toolbar.getBoundingClientRect();
      const searchRect = search.getBoundingClientRect();
      const filtersRect = filters.getBoundingClientRect();
      const sortRect = sort.getBoundingClientRect();
      return {
        overflowX: toolbar.scrollWidth - toolbar.clientWidth,
        searchBottom: searchRect.bottom,
        filtersTop: filtersRect.top,
        sortTop: sortRect.top,
        sortRight: sortRect.right,
        toolbarRight: toolbarRect.right,
      };
    });
    expect(narrow).not.toBeNull();
    expect(narrow!.overflowX).toBeLessThanOrEqual(1);
    expect(narrow!.filtersTop).toBeGreaterThanOrEqual(narrow!.searchBottom);
    expect(narrow!.sortTop).toBeGreaterThan(narrow!.filtersTop);
    expect(narrow!.sortRight).toBeLessThanOrEqual(narrow!.toolbarRight + 1);

    await page.setViewportSize({ width: 961, height: 900 });
    const wide = await page.evaluate(() => {
      const toolbar = document.querySelector<HTMLElement>(".repo-page__toolbar");
      const search = document.querySelector<HTMLElement>(".repo-page__search");
      const filters = document.querySelector<HTMLElement>(".repo-page__filters");
      const sort = document.querySelector<HTMLElement>(".repo-page__sort");
      if (!toolbar || !search || !filters || !sort) return null;
      const toolbarRect = toolbar.getBoundingClientRect();
      const searchRect = search.getBoundingClientRect();
      const filtersRect = filters.getBoundingClientRect();
      const sortRect = sort.getBoundingClientRect();
      return {
        overflowX: toolbar.scrollWidth - toolbar.clientWidth,
        searchTop: searchRect.top,
        filtersTop: filtersRect.top,
        sortTop: sortRect.top,
        sortRight: sortRect.right,
        toolbarRight: toolbarRect.right,
      };
    });
    expect(wide).not.toBeNull();
    expect(wide!.overflowX).toBeLessThanOrEqual(1);
    expect(Math.abs(wide!.filtersTop - wide!.searchTop)).toBeLessThanOrEqual(1);
    expect(Math.abs(wide!.sortTop - wide!.searchTop)).toBeLessThanOrEqual(1);
    expect(wide!.sortRight).toBeLessThanOrEqual(wide!.toolbarRight + 1);
  });

  test("keeps an issue draft retryable after the first request is interrupted", async ({ page }) => {
    const server = await startIsolatedE2EServer();
    try {
      let removedWebURL = false;
      await page.route("**/api/v1/repos/summary", async (route) => {
        const response = await route.fetch();
        const summaries = await response.json();
        for (const summary of summaries) {
          if (summary.repo?.provider === "github" && summary.repo?.repo_path === "acme/widgets") {
            delete summary.web_url;
            removedWebURL = true;
          }
        }
        await route.fulfill({ response, json: summaries });
      });
      let webURLReads = 0;
      await page.route("**/api/v1/**/web-url**", (route) => {
        webURLReads++;
        return route.abort("connectionfailed");
      });
      let interruptNextCreate = true;
      await page.route("**/api/v1/issues/github/acme/widgets", async (route) => {
        if (interruptNextCreate && route.request().method() === "POST") {
          interruptNextCreate = false;
          await route.abort("connectionfailed");
        } else {
          await route.continue();
        }
      });
      await page.goto(`${server.info.base_url}/repos`);

      const widgetsCard = page
        .locator(".repo-card")
        .filter({ has: page.getByRole("button", { name: /acme\s*\/\s*widgets/ }) })
        .first();
      await widgetsCard.waitFor({ state: "visible", timeout: 10_000 });
      await widgetsCard.getByRole("button", { name: "New issue" }).click();

      const dialog = page.getByRole("dialog", { name: "New issue in acme/widgets" });
      const title = dialog.getByPlaceholder("Issue title");
      const create = dialog.getByRole("button", { name: "Create issue" });
      await title.fill("Retry interrupted issue creation");
      await create.click();

      await expect(dialog).toContainText(
        "Forge couldn't confirm whether it created the issue. Check the issue list before trying again.",
      );
      await expect(page.locator(".kit-flash-stack").getByRole("status")).toHaveCount(0);
      await expect(title).toHaveValue("Retry interrupted issue creation");
      await expect(create).toBeDisabled();
      const issueList = dialog.getByRole("link", { name: "Open issue list" });
      await expect(issueList).toBeVisible();
      await expect(issueList).toHaveAttribute("href", "https://github.com/acme/widgets/issues");
      expect(removedWebURL).toBe(true);
      expect(webURLReads).toBe(0);
      await dialog.getByRole("checkbox", { name: "I checked the provider's issue list and want to retry." }).click();
      await expect(create).toBeEnabled();
      await create.click();
      await expect(page).toHaveURL(/\/issues\/github\/acme\/widgets\/\d+$/);
      await expect(page.locator(".issue-detail")).toContainText("Retry interrupted issue creation");
    } finally {
      await server.stop();
    }
  });

  test("shows security vulnerability counters, filters, severity sort, and alert details", async ({ page }) => {
    const server = await startIsolatedE2EServer();
    try {
      await page.goto(`${server.info.base_url}/repos`);

      const openVulnsBtn = page.getByRole("button", { name: /Open vulnerabilities/ });
      await expect(openVulnsBtn).toBeVisible();
      await expect(openVulnsBtn).toContainText("5");

      // Sort by security severity: acme/widgets (critical) precedes acme/tools (high)
      await page.locator(".repo-page__sort-dropdown").getByRole("button", { name: "Name" }).click();
      await page.locator(".kit-filter-dropdown__panel").getByRole("button", { name: "Security severity" }).click();

      const cards = page.locator(".repo-card");
      await expect(cards.nth(0)).toContainText("acme");
      await expect(cards.nth(0)).toContainText("widgets");
      await expect(cards.nth(0)).toContainText("4 vulnerabilities");
      await expect(cards.nth(1)).toContainText("tools");
      await expect(cards.nth(1)).toContainText("1 vulnerability");

      // Clicking the summary counter filters down to repositories with open vulnerabilities
      await openVulnsBtn.click();
      await expect(cards).toHaveCount(2);

      // Narrow further with Critical severity in the Security filter dropdown
      await page
        .locator(".repo-page__security-dropdown")
        .getByRole("button", { name: /Security/ })
        .click();
      await page.locator(".kit-filter-dropdown__panel").getByRole("button", { name: "Critical" }).click();
      await expect(cards).toHaveCount(1);
      await expect(cards.first()).toContainText("widgets");

      // Open the Security Alerts modal and inspect the critical CVE alert
      await cards
        .first()
        .getByRole("button", { name: /4 vulnerabilities/ })
        .click();
      const dialog = page.getByRole("dialog", { name: /Security alerts for acme\/widgets/ });
      await expect(dialog).toBeVisible();
      await expect(dialog).toContainText("CVE-2026-1042");
      await expect(dialog).toContainText("golang.org/x/net");
      await expect(dialog).toContainText("0.34.0");
    } finally {
      await server.stop();
    }
  });
});
