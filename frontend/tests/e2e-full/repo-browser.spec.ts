import { expect, test, type Locator, type Page, type Request, type Response } from "@playwright/test";

import { startIsolatedE2EServer } from "./support/e2eServer";

type RepoBrowserEndpoint = "refs" | "tree" | "blob" | "history";

function blobResponse(page: Page, path: string): Promise<Response> {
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

function repoBrowserResponseMatches(
  response: Response,
  endpoint: RepoBrowserEndpoint,
  refName?: string,
  path?: string,
): boolean {
  const url = new URL(response.url());
  return (
    response.request().method() === "GET" &&
    url.pathname === `/api/v1/repo/github/acme/widgets/browser/${endpoint}` &&
    (refName === undefined || url.searchParams.get("ref_name") === refName) &&
    (path === undefined || url.searchParams.get("path") === path) &&
    response.ok()
  );
}

function repoBrowserRequestMatches(
  request: Request,
  endpoint: RepoBrowserEndpoint,
  refName?: string,
  path?: string,
): boolean {
  const url = new URL(request.url());
  return (
    request.method() === "GET" &&
    url.pathname === `/api/v1/repo/github/acme/widgets/browser/${endpoint}` &&
    (refName === undefined || url.searchParams.get("ref_name") === refName) &&
    (path === undefined || url.searchParams.get("path") === path)
  );
}

function repoBrowserResponse(page: Page, endpoint: RepoBrowserEndpoint, refName?: string): Promise<Response> {
  return page.waitForResponse((response) => repoBrowserResponseMatches(response, endpoint, refName));
}

function treeResponse(page: Page, refName: string): Promise<Response> {
  return repoBrowserResponse(page, "tree", refName);
}

function collectRepoBrowserResponseURLs(
  page: Page,
  endpoint: RepoBrowserEndpoint,
  refName?: string,
  path?: string,
): string[] {
  const urls: string[] = [];
  page.on("response", (response) => {
    if (repoBrowserResponseMatches(response, endpoint, refName, path)) {
      urls.push(response.url());
    }
  });
  return urls;
}

function collectRepoBrowserRequestURLs(
  page: Page,
  endpoint: RepoBrowserEndpoint,
  refName?: string,
  path?: string,
): string[] {
  const urls: string[] = [];
  page.on("request", (request) => {
    if (repoBrowserRequestMatches(request, endpoint, refName, path)) {
      urls.push(request.url());
    }
  });
  return urls;
}

async function expectNoMoreRepoBrowserResponses(
  page: Page,
  endpoint: RepoBrowserEndpoint,
  refName?: string,
): Promise<void> {
  await expect(
    page.waitForResponse((response) => repoBrowserResponseMatches(response, endpoint, refName), { timeout: 500 }),
  ).rejects.toThrow();
}

async function expectSingleRepoLoad(page: Page, refsURLs: string[], treeURLs: string[]): Promise<void> {
  expect(refsURLs).toHaveLength(1);
  expect(treeURLs).toHaveLength(1);
  await expectNoMoreRepoBrowserResponses(page, "refs");
  await expectNoMoreRepoBrowserResponses(page, "tree", "main");
  expect(refsURLs).toHaveLength(1);
  expect(treeURLs).toHaveLength(1);
}

async function expectResolvedBranchURL(page: Page): Promise<void> {
  await expect(page).toHaveURL(/\/repo\/browser\?.*ref_sha=[0-9a-f]{40}/);
  const url = new URL(page.url());
  expect(url.pathname).toBe("/repo/browser");
  expect(url.searchParams.get("provider")).toBe("github");
  expect(url.searchParams.get("platform_host")).toBe("github.com");
  expect(url.searchParams.get("repo_path")).toBe("acme/widgets");
  expect(url.searchParams.get("ref_type")).toBe("branch");
  expect(url.searchParams.get("ref_name")).toBe("main");
  expect(url.searchParams.get("path")).toBe("README.md");
  expect(url.searchParams.get("ref_sha")).toMatch(/^[0-9a-f]{40}$/);
}

async function expectHeadingScrolledIntoView(heading: Locator): Promise<void> {
  await expect(heading).toBeVisible();
  const scrollTop = await heading.evaluate((node) => {
    const markdown = node.closest(".repo-browser__markdown");
    if (!markdown) throw new Error("missing markdown scroller");
    return markdown.scrollTop;
  });
  expect(scrollTop).toBeGreaterThan(100);
}

async function boundingWidth(locator: Locator): Promise<number> {
  const box = await locator.boundingBox();
  expect(box).not.toBeNull();
  if (!box) throw new Error("missing element box");
  return box.width;
}

async function dragResizeHandle(page: Page, handle: Locator, deltaX: number): Promise<void> {
  const box = await handle.boundingBox();
  expect(box).not.toBeNull();
  if (!box) throw new Error("resize handle missing");
  const viewport = page.viewportSize();
  const startX = box.x + box.width / 2;
  const targetX = viewport ? Math.max(1, Math.min(viewport.width - 1, startX + deltaX)) : startX + deltaX;

  await page.mouse.move(startX, box.y + box.height / 2);
  await page.mouse.down();
  await page.mouse.move(targetX, box.y + box.height / 2, { steps: 10 });
  await page.mouse.up();
}

async function expectWidthAtLeast(locator: Locator, minWidth: number): Promise<void> {
  await expect.poll(async () => Math.round(await boundingWidth(locator))).toBeGreaterThanOrEqual(minWidth);
}

test.describe("repository source browser", () => {
  test("does not reload repository data when the no-ref route is replaced with the default ref", async ({ page }) => {
    const server = await startIsolatedE2EServer();
    try {
      const refsURLs = collectRepoBrowserResponseURLs(page, "refs");
      const treeURLs = collectRepoBrowserResponseURLs(page, "tree", "main");
      const refsLoaded = repoBrowserResponse(page, "refs");
      const treeLoaded = treeResponse(page, "main");

      await page.goto(`${server.info.base_url}/repo/browser?provider=github&repo_path=acme%2Fwidgets`);
      await refsLoaded;
      await treeLoaded;

      const browser = page.getByRole("region", { name: "Repository source browser" });
      const viewer = browser.getByRole("main", { name: "Selected file" });
      await expect(viewer.locator(".repo-browser__path")).toContainText("README.md");
      await expectResolvedBranchURL(page);

      await expectSingleRepoLoad(page, refsURLs, treeURLs);
    } finally {
      await server.stop();
    }
  });

  test("opens a direct directory route without reading it as a blob", async ({ page }) => {
    const server = await startIsolatedE2EServer();
    try {
      const blobURLs = collectRepoBrowserRequestURLs(page, "blob", undefined, "docs");
      const historyURLs = collectRepoBrowserRequestURLs(page, "history", undefined, "docs");
      const treeLoaded = treeResponse(page, "main");

      await page.goto(
        `${server.info.base_url}/repo/browser?provider=github&repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=docs`,
      );
      await treeLoaded;

      const browser = page.getByRole("region", { name: "Repository source browser" });
      const viewer = browser.getByRole("main", { name: "Selected file" });
      await expect(viewer.locator(".repo-browser__path")).toContainText("docs");
      await expect(viewer.locator(".repo-browser__state")).toHaveText("Select a file");
      await expect(viewer.locator(".repo-browser__source")).toHaveCount(0);
      await expect(viewer.locator(".repo-browser__state--error")).toHaveCount(0);
      await page.waitForTimeout(500);

      expect(blobURLs).toEqual([]);
      expect(historyURLs).toEqual([]);
    } finally {
      await server.stop();
    }
  });

  test("does not reload repository data when the resolved branch SHA is added to the route", async ({ page }) => {
    const server = await startIsolatedE2EServer();
    try {
      const refsURLs = collectRepoBrowserResponseURLs(page, "refs");
      const treeURLs = collectRepoBrowserResponseURLs(page, "tree", "main");
      const refsLoaded = repoBrowserResponse(page, "refs");
      const treeLoaded = treeResponse(page, "main");

      await page.goto(
        `${server.info.base_url}/repo/browser?provider=github&repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main`,
      );
      await refsLoaded;
      await treeLoaded;

      const browser = page.getByRole("region", { name: "Repository source browser" });
      const viewer = browser.getByRole("main", { name: "Selected file" });
      await expect(viewer.locator(".repo-browser__path")).toContainText("README.md");
      await expectResolvedBranchURL(page);

      await expectSingleRepoLoad(page, refsURLs, treeURLs);
    } finally {
      await server.stop();
    }
  });

  test("does not reload repository data after a user ref change updates the route", async ({ page }) => {
    const server = await startIsolatedE2EServer();
    try {
      const refsURLs = collectRepoBrowserResponseURLs(page, "refs");
      const mainTreeURLs = collectRepoBrowserResponseURLs(page, "tree", "main");
      const featureTreeURLs = collectRepoBrowserResponseURLs(page, "tree", "feature/caching");
      const refsLoaded = repoBrowserResponse(page, "refs");
      const mainTreeLoaded = treeResponse(page, "main");

      await page.goto(
        `${server.info.base_url}/repo/browser?provider=github&repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=README.md`,
      );
      await refsLoaded;
      await mainTreeLoaded;

      const browser = page.getByRole("region", { name: "Repository source browser" });
      await browser.getByRole("button", { name: /Select repository ref: branch: main/ }).click();
      await browser.getByRole("combobox", { name: "Search repository refs" }).fill("feature");
      await expect(browser.getByRole("tab", { name: /Branches/ })).toHaveAttribute("aria-selected", "true");
      await expect(browser.getByRole("option", { name: /feature\/caching/ })).toBeVisible();
      await expect(browser.getByRole("option", { name: /tag:/ })).toHaveCount(0);

      const featureTreeLoaded = treeResponse(page, "feature/caching");
      await browser.getByRole("option", { name: /feature\/caching/ }).click();
      await featureTreeLoaded;
      await expect(page).toHaveURL(/ref_name=feature%2Fcaching/);

      // Opening the picker reads the refs once more.
      await expect.poll(() => refsURLs.length).toBe(2);
      expect(mainTreeURLs).toHaveLength(1);
      expect(featureTreeURLs).toHaveLength(1);
      await expectNoMoreRepoBrowserResponses(page, "refs");
      await expectNoMoreRepoBrowserResponses(page, "tree", "feature/caching");
      expect(refsURLs).toHaveLength(2);
      expect(mainTreeURLs).toHaveLength(1);
      expect(featureTreeURLs).toHaveLength(1);
    } finally {
      await server.stop();
    }
  });

  test("reloads the previous ref when browser history returns after a user ref change", async ({ page }) => {
    const server = await startIsolatedE2EServer();
    try {
      const mainTreeURLs = collectRepoBrowserResponseURLs(page, "tree", "main");
      const featureTreeURLs = collectRepoBrowserResponseURLs(page, "tree", "feature/caching");
      const mainTreeLoaded = treeResponse(page, "main");

      await page.goto(
        `${server.info.base_url}/repo/browser?provider=github&repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=README.md`,
      );
      await mainTreeLoaded;
      const initialRoute = page.url();

      const browser = page.getByRole("region", { name: "Repository source browser" });
      await browser.getByRole("button", { name: /Select repository ref: branch: main/ }).click();
      await browser.getByRole("combobox", { name: "Search repository refs" }).fill("feature");
      const featureTreeLoaded = treeResponse(page, "feature/caching");
      await browser.getByRole("option", { name: /feature\/caching/ }).click();
      await featureTreeLoaded;
      await expect(page).toHaveURL(/ref_name=feature%2Fcaching/);

      const restoredMainTree = treeResponse(page, "main");
      await page.goBack();
      await restoredMainTree;

      expect(page.url()).toBe(initialRoute);
      await expect(browser.locator(".repo-browser__ref")).toHaveText("main");
      await expect(browser.getByRole("main", { name: "Selected file" }).locator(".repo-browser__source")).toContainText(
        "# Widget Service",
      );
      expect(mainTreeURLs).toHaveLength(2);
      expect(featureTreeURLs).toHaveLength(1);
    } finally {
      await server.stop();
    }
  });

  test("keeps a failed ref switch out of history and retries the same ref", async ({ page }) => {
    const server = await startIsolatedE2EServer();
    try {
      const mainTreeLoaded = treeResponse(page, "main");
      await page.goto(
        `${server.info.base_url}/repo/browser?provider=github&repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=README.md`,
      );
      await mainTreeLoaded;
      const routeBeforeSwitch = page.url();

      const browser = page.getByRole("region", { name: "Repository source browser" });
      const viewer = browser.getByRole("main", { name: "Selected file" });
      await expect(viewer.locator(".repo-browser__path")).toHaveText("README.md");
      await expect(viewer.locator(".repo-browser__source")).toContainText("# Widget Service");

      let releaseGuideRequest!: () => void;
      let markGuideRequestStarted!: () => void;
      const guideRequestRelease = new Promise<void>((resolve) => {
        releaseGuideRequest = resolve;
      });
      const guideRequestStarted = new Promise<void>((resolve) => {
        markGuideRequestStarted = resolve;
      });
      await page.route("**/browser/blob**", async (route) => {
        if (new URL(route.request().url()).searchParams.get("path") === "docs/guide.md") {
          markGuideRequestStarted();
          await guideRequestRelease;
        }
        await route.continue();
      });
      await browser.getByRole("treeitem", { name: "guide.md" }).click();
      await guideRequestStarted;
      await expect(viewer.locator(".repo-browser__path")).toHaveText("docs/guide.md");

      const failNextTree = await page.request.post(`${server.info.base_url}/__e2e/repo-browser/tree/fail-next`);
      expect(failNextTree.ok()).toBe(true);

      await browser.getByRole("button", { name: /Select repository ref: branch: main/ }).click();
      const search = browser.getByRole("combobox", { name: "Search repository refs" });
      await search.fill("feature");
      const failedTree = page.waitForResponse(
        (response) =>
          repoBrowserRequestMatches(response.request(), "tree", "feature/caching") && response.status() === 500,
      );
      await browser.getByRole("option", { name: /feature\/caching/ }).click();
      await failedTree;

      expect(page.url()).toBe(routeBeforeSwitch);
      await expect(search).toHaveValue("feature");
      await expect(browser.getByRole("alert")).toHaveText("Couldn't load repository ref");
      await expect(browser.locator(".repo-browser__ref")).toHaveText("main");
      await expect(viewer.locator(".repo-browser__path")).toHaveText("README.md");
      await expect(viewer.locator(".repo-browser__source")).toContainText("# Widget Service");
      await expect(browser.getByRole("treeitem", { name: "guide.md" })).toBeVisible();

      releaseGuideRequest();
      await expect(viewer.locator(".repo-browser__path")).toHaveText("README.md");
      await expect(viewer.locator(".repo-browser__source")).toContainText("# Widget Service");

      const featureTreeLoaded = treeResponse(page, "feature/caching");
      await browser.getByRole("option", { name: /feature\/caching/ }).click();
      await featureTreeLoaded;

      await expect(page).toHaveURL(/ref_name=feature%2Fcaching/);
      await expect(browser.locator(".repo-browser__ref")).toHaveText("feature/caching");
      await expect(browser.getByRole("combobox", { name: "Search repository refs" })).toHaveCount(0);
    } finally {
      await server.stop();
    }
  });

  test("does not reload repository data when the active ref is selected again", async ({ page }) => {
    const server = await startIsolatedE2EServer();
    try {
      const refsURLs = collectRepoBrowserResponseURLs(page, "refs");
      const treeURLs = collectRepoBrowserResponseURLs(page, "tree", "main");
      const blobURLs = collectRepoBrowserResponseURLs(page, "blob", undefined, "README.md");
      const refsLoaded = repoBrowserResponse(page, "refs");
      const treeLoaded = treeResponse(page, "main");
      const blobLoaded = blobResponse(page, "README.md");

      await page.goto(
        `${server.info.base_url}/repo/browser?provider=github&repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=README.md`,
      );
      await refsLoaded;
      await treeLoaded;
      await blobLoaded;

      const browser = page.getByRole("region", { name: "Repository source browser" });
      await expect(browser.getByRole("main", { name: "Selected file" }).locator(".repo-browser__path")).toContainText(
        "README.md",
      );
      const routeBeforeReselect = page.url();

      await browser.getByRole("button", { name: /Select repository ref: branch: main/ }).click();
      await browser.getByRole("option", { name: /main/ }).click();

      await expect(browser.getByRole("combobox", { name: "Search repository refs" })).toHaveCount(0);
      expect(page.url()).toBe(routeBeforeReselect);
      // Opening the picker reads the refs once more.
      await expect.poll(() => refsURLs.length).toBe(2);
      expect(treeURLs).toHaveLength(1);
      expect(blobURLs).toHaveLength(1);
      await expectNoMoreRepoBrowserResponses(page, "refs");
      await expectNoMoreRepoBrowserResponses(page, "tree", "main");
      await expectNoMoreRepoBrowserResponses(page, "blob");
      expect(refsURLs).toHaveLength(2);
      expect(treeURLs).toHaveLength(1);
      expect(blobURLs).toHaveLength(1);
    } finally {
      await server.stop();
    }
  });

  test("reloads repository data when a mounted route moves the same branch to a different SHA", async ({ page }) => {
    const server = await startIsolatedE2EServer();
    try {
      const staleSHA = "0".repeat(40);
      const treeURLs = collectRepoBrowserResponseURLs(page, "tree", "main");
      const blobURLs = collectRepoBrowserResponseURLs(page, "blob", undefined, "README.md");
      const initialTreeLoaded = treeResponse(page, "main");
      const initialBlobLoaded = blobResponse(page, "README.md");

      await page.goto(
        `${server.info.base_url}/repo/browser?provider=github&repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=README.md`,
      );
      const initialTree = await initialTreeLoaded;
      const initialTreeBody = (await initialTree.json()) as { ref: { sha: string } };
      await initialBlobLoaded;

      const movedTreeLoaded = treeResponse(page, "main");
      const movedBlobLoaded = blobResponse(page, "README.md");
      await page.evaluate((route) => {
        window.history.pushState({}, "", route);
        window.dispatchEvent(new PopStateEvent("popstate"));
      }, `/repo/browser?provider=github&repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&ref_sha=${staleSHA}&path=README.md`);
      const movedTree = await movedTreeLoaded;
      const movedTreeBody = (await movedTree.json()) as {
        ref: { sha: string; requested_sha?: string; stale: boolean };
      };
      await movedBlobLoaded;

      expect(treeURLs).toHaveLength(2);
      expect(blobURLs).toHaveLength(2);
      expect(new URL(treeURLs[1]!).searchParams.get("ref_sha")).toBe(staleSHA);
      expect(movedTreeBody.ref.sha).toBe(initialTreeBody.ref.sha);
      expect(movedTreeBody.ref.requested_sha).toBe(staleSHA);
      expect(movedTreeBody.ref.stale).toBe(true);
    } finally {
      await server.stop();
    }
  });

  test("opens the focused route repo from the command palette when a stale PR selection exists", async ({ page }) => {
    const server = await startIsolatedE2EServer();
    try {
      await page.goto(`${server.info.base_url}/pulls/github/acme/tools/1`);
      await page.locator(".pull-detail").waitFor({ state: "visible", timeout: 10_000 });

      await page.evaluate((route) => {
        window.history.pushState({}, "", route);
        window.dispatchEvent(new PopStateEvent("popstate"));
      }, "/focus/pulls/github/acme/widgets/1");
      await page.locator(".focus-layout .pull-detail").waitFor({ state: "visible", timeout: 10_000 });

      const readmeLoaded = blobResponse(page, "README.md");
      await page.keyboard.press(process.platform === "darwin" ? "Meta+K" : "Control+K");
      const palette = page.getByRole("dialog", { name: "Command palette" });
      await expect(palette).toBeVisible();
      await palette.getByRole("textbox", { name: "Search command palette" }).fill("repo.browser.open");
      await palette.getByRole("option", { name: /View repository source/ }).click();
      await readmeLoaded;

      const route = new URL(page.url());
      expect(route.pathname).toBe("/repo/browser");
      expect(route.searchParams.get("repo_path")).toBe("acme/widgets");
      const browser = page.getByRole("region", { name: "Repository source browser" });
      await expect(browser.locator(".repo-browser__repo")).toHaveText("acme/widgets");
      await expect(browser.getByRole("main", { name: "Selected file" }).locator(".repo-browser__source")).toContainText(
        "# Widget Service",
      );
    } finally {
      await server.stop();
    }
  });

  test("opens a seeded repository through the real browser API", async ({ page }) => {
    const server = await startIsolatedE2EServer();
    try {
      await page.addInitScript(() => {
        localStorage.setItem("repo-browser-view-mode", "preview");
      });

      const treeLoaded = treeResponse(page, "main");
      const blobLoaded = blobResponse(page, "README.md");

      await page.goto(
        `${server.info.base_url}/repo/browser?provider=github&repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=README.md`,
      );
      const initialTree = await treeLoaded;
      const initialTreeURL = new URL(initialTree.url());
      expect(initialTreeURL.searchParams.get("ref_sha")).not.toBe("main");
      const initialTreeBody = (await initialTree.json()) as { ref: { stale: boolean } };
      expect(initialTreeBody.ref.stale).toBe(false);
      await blobLoaded;

      const browser = page.getByRole("region", { name: "Repository source browser" });
      await expect(browser).toBeVisible();
      await expect(browser.locator(".repo-browser__repo")).toHaveText("acme/widgets");
      await expect(browser.locator(".repo-browser__ref")).toHaveText("main");
      await expect(browser.locator(".repo-browser__tree")).toContainText("handler");

      const viewer = browser.getByRole("main", { name: "Selected file" });
      await expect(viewer.locator(".repo-browser__path")).toContainText("README.md");
      await expect(viewer.locator(".repo-browser__source")).toContainText("# Widget Service");
      await expect(viewer.locator(".repo-browser__markdown")).toHaveCount(0);
      await expect(page).not.toHaveURL(/mode=preview/);

      await browser.getByRole("button", { name: "Preview" }).click();
      await expect(viewer.locator(".repo-browser__markdown h1")).toHaveText("Widget Service");
      await expect(viewer.locator(".repo-browser__source")).toHaveCount(0);
      await expect(page).toHaveURL(/mode=preview/);
      await expect(viewer.getByRole("link", { name: "Tracker" })).toHaveAttribute(
        "href",
        "https://example.com/tracker.png",
      );
      await expect(viewer.locator('.repo-browser__markdown img[src="https://example.com/tracker.png"]')).toHaveCount(0);

      const guideBlobLoaded = blobResponse(page, "docs/guide.md");
      await viewer.getByRole("link", { name: "API reference" }).click();
      await guideBlobLoaded;
      await expect(viewer.locator(".repo-browser__path")).toContainText("docs/guide.md");
      await expect(page).toHaveURL(/path=docs%2Fguide\.md&mode=preview#api-reference$/);
      await expectHeadingScrolledIntoView(viewer.locator("#api-reference"));

      const directGuideBlobLoaded = blobResponse(page, "docs/guide.md");
      await page.goto(
        `${server.info.base_url}/repo/browser?provider=github&repo_path=acme%2Fwidgets&path=docs%2Fguide.md&mode=preview#api-reference`,
      );
      await directGuideBlobLoaded;
      await expectHeadingScrolledIntoView(viewer.locator("#api-reference"));

      await page.evaluate(() => {
        window.history.pushState(
          {},
          "",
          "/repo/browser?provider=github&repo_path=acme%2Fwidgets&path=docs%2Fguide.md&mode=preview",
        );
        window.dispatchEvent(new PopStateEvent("popstate"));
      });
      await expect(page).toHaveURL(/path=docs%2Fguide\.md&mode=preview$/);
      await viewer.locator(".repo-browser__markdown").evaluate((node) => {
        node.scrollTop = 0;
      });
      await page.goBack();
      await expect(page).toHaveURL(/path=docs%2Fguide\.md&mode=preview#api-reference$/);
      await expectHeadingScrolledIntoView(viewer.locator("#api-reference"));

      const history = browser.getByRole("complementary", { name: "File history" });
      await expect(history).toContainText("Initial commit");
      await history.getByRole("button", { name: /Initial commit/ }).click();
      await expect(history.locator(".repo-browser__commit-detail")).toContainText("Initial commit");
    } finally {
      await server.stop();
    }
  });

  test("resizes both source browser rails with stable viewer constraints", async ({ page }) => {
    const server = await startIsolatedE2EServer();
    try {
      await page.setViewportSize({ width: 1280, height: 900 });

      const treeLoaded = treeResponse(page, "main");
      const blobLoaded = blobResponse(page, "README.md");
      await page.goto(
        `${server.info.base_url}/repo/browser?provider=github&repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=README.md&desktop=1`,
      );
      await treeLoaded;
      await blobLoaded;

      const browser = page.getByRole("region", { name: "Repository source browser" });
      const content = browser.locator(".repo-browser__content");
      const sidebar = browser.locator(".repo-browser__sidebar");
      const viewer = browser.getByRole("main", { name: "Selected file" });
      const history = browser.getByRole("complementary", { name: "File history" });
      const filesHandle = browser.getByRole("separator", { name: "Resize file tree" });
      const historyHandle = browser.getByRole("separator", { name: "Resize file history" });

      await expect(viewer.locator(".repo-browser__path")).toContainText("README.md");
      await expect(viewer.locator(".repo-browser__source")).toContainText("# Widget Service");
      await expect(sidebar).toBeVisible();
      await expect(history).toBeVisible();
      await expect(filesHandle).toBeVisible();
      await expect(historyHandle).toBeVisible();

      const initialContentWidth = await boundingWidth(content);
      const initialFilesWidth = await boundingWidth(sidebar);
      const initialViewerWidth = await boundingWidth(viewer);
      const initialHistoryWidth = await boundingWidth(history);
      expect(Math.round(initialFilesWidth)).toBe(340);
      expect(Math.round(initialHistoryWidth)).toBe(320);
      expect(initialViewerWidth).toBeGreaterThanOrEqual(360);

      await dragResizeHandle(page, filesHandle, 80);
      await expect.poll(async () => Math.round(await boundingWidth(sidebar))).toBe(420);
      await expectWidthAtLeast(viewer, 360);
      await expect.poll(async () => Math.round(await boundingWidth(history))).toBe(320);

      await dragResizeHandle(page, historyHandle, -80);
      await expect.poll(async () => Math.round(await boundingWidth(history))).toBe(400);
      await expectWidthAtLeast(viewer, 360);

      await dragResizeHandle(page, filesHandle, 1000);
      await expectWidthAtLeast(viewer, 360);
      await expectWidthAtLeast(history, 260);

      await dragResizeHandle(page, historyHandle, -1000);
      await expectWidthAtLeast(viewer, 360);
      await expectWidthAtLeast(sidebar, 260);
      await expect.poll(async () => Math.round(await boundingWidth(content))).toBe(Math.round(initialContentWidth));

      const constrainedFilesWidth = Math.round(await boundingWidth(sidebar));
      const constrainedHistoryWidth = Math.round(await boundingWidth(history));
      const constrainedViewerWidth = Math.round(await boundingWidth(viewer));
      await browser.getByRole("button", { name: "Preview" }).click();
      await expect(page).toHaveURL(/mode=preview/);
      await expect(viewer.locator(".repo-browser__markdown h1")).toHaveText("Widget Service");
      expect(Math.round(await boundingWidth(sidebar))).toBe(constrainedFilesWidth);
      expect(Math.round(await boundingWidth(history))).toBe(constrainedHistoryWidth);
      expect(Math.round(await boundingWidth(viewer))).toBe(constrainedViewerWidth);
      await browser.getByRole("button", { name: "Source" }).click();
      await expect(viewer.locator(".repo-browser__source")).toContainText("# Widget Service");
      expect(Math.round(await boundingWidth(sidebar))).toBe(constrainedFilesWidth);
      expect(Math.round(await boundingWidth(history))).toBe(constrainedHistoryWidth);
      expect(Math.round(await boundingWidth(viewer))).toBe(constrainedViewerWidth);

      await page.setViewportSize({ width: 900, height: 900 });
      await expect(history).toBeHidden();
      await expect(historyHandle).toBeHidden();
      await expect(sidebar).toBeVisible();
      await expect(filesHandle).toBeVisible();

      await page.setViewportSize({ width: 680, height: 900 });
      await expect(sidebar).toBeHidden();
      await expect(filesHandle).toBeHidden();
    } finally {
      await server.stop();
    }
  });
});
