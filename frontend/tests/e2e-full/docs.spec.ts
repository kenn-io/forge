import { execFileSync } from "node:child_process";
import { expect, test, type Locator, type Page } from "@playwright/test";
import { copyFile, mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import {
  DocsPane,
  createDocsFixture,
  createDocsTempDir,
  docsPublishCommitMessage,
  docsPublishRemoteHead,
  startDocsPublishServer,
  startDocsServer,
} from "./support/docsFixture";
import { startIsolatedE2EServer } from "./support/e2eServer";

async function createEngineeringDocsFixture(): Promise<string> {
  const dir = await createDocsTempDir("kenn-forge-engineering-docs-e2e-");
  await mkdir(dir, { recursive: true });
  await writeFile(
    path.join(dir, "index.md"),
    ["# Engineering Wiki", "", "## Systems", "", "This folder lands on index.md.", ""].join("\n"),
  );
  return dir;
}

// A README that lands tall enough that scrolling to its "## Architecture"
// heading (id "architecture") moves the scroll container measurably and
// pushes the h1 out of view. Both anchor fixtures share the heading id so
// a stale anchor would scroll the second folder's landing doc.
async function createTallAnchorDocsFixture(h1: string): Promise<string> {
  const dir = await createDocsTempDir("kenn-forge-anchor-docs-e2e-");
  await mkdir(dir, { recursive: true });
  // Each paragraph needs a blank line after it or markdown folds them
  // into one short block that never overflows the scroll container.
  const filler = Array.from({ length: 80 }, (_, i) => `Filler paragraph ${i + 1}.`).flatMap((p) => [p, ""]);
  await writeFile(
    path.join(dir, "README.md"),
    [
      `# ${h1}`,
      "",
      ...filler.slice(0, -22),
      "## Nearby",
      "",
      ...filler.slice(-22),
      "## Architecture",
      "",
      "Architecture section body.",
      "",
    ].join("\n"),
  );
  return dir;
}

async function docScrollTop(page: Page): Promise<number> {
  return page.locator(".doc-scroll").evaluate((el) => el.scrollTop);
}

async function resizeDocsWorkspace(page: Page, width: number): Promise<void> {
  await page.setViewportSize({ width, height: 844 });
  // The header applies its width class after a debounced resize. Wait for that
  // layout change so it cannot move a file row between mouse down and mouse up.
  await expect(page.locator("#app")).toHaveClass(width < 500 ? /container-narrow/ : /container-medium/);
}

test.describe("docs workspace", () => {
  test("opens the configured folder, navigates tree rows, outline entries, wikilinks, and blobs", async ({ page }) => {
    const server = await startDocsServer(page);
    try {
      await page.goto(`${server.info.base_url}/docs`);

      const folderButton = page.getByRole("combobox", { name: /^Switch folder:/ });
      await expect(folderButton).toContainText("Notes");
      await expect(page).toHaveURL(/folder=notes/);
      await expect(page).toHaveURL(/doc=README\.md/);
      await expect(page.getByRole("heading", { name: "Welcome to Notes" })).toBeVisible();

      await page.getByRole("treeitem", { name: "Projects" }).click();
      await page.getByRole("treeitem", { name: "roadmap.md" }).click();
      await expect(page).toHaveURL(/doc=Projects(%2F|\/)roadmap\.md/);
      await expect(page.getByRole("heading", { name: "Roadmap", level: 1 })).toBeVisible();

      const outline = page.getByRole("complementary", { name: "Document outline" });
      await expect(outline.getByRole("button", { name: "Roadmap" })).toBeVisible();
      await expect(outline.getByRole("button", { name: "Architecture" })).toBeVisible();

      await page.goto(`${server.info.base_url}/docs?folder=notes&doc=README.md`);
      const wikilink = page.locator('a[data-wikilink="resolved"][data-doc-link="Projects/roadmap.md"]').first();
      await wikilink.click();
      await expect(page.getByRole("heading", { name: "Roadmap", level: 1 })).toBeVisible();

      await page.goto(`${server.info.base_url}/docs?folder=notes&doc=README.md`);
      const logo = page.locator('img[alt="logo"]');
      await expect(logo).toBeVisible();
      await expect(logo).toHaveAttribute("src", /\/api\/v1\/docs\/folders\/notes\/blob\?path=assets%2Flogo\.png/);

      const zoomButton = page.getByRole("button", { name: "Open image in expanded view" });
      await expect(zoomButton).toHaveCount(1);
      await logo.hover();
      await zoomButton.click();

      const dialog = page.getByRole("dialog", { name: "logo" });
      await expect(dialog).toBeVisible();
      await expect(dialog.locator('img[alt="logo"]')).toHaveAttribute(
        "src",
        /\/api\/v1\/docs\/folders\/notes\/blob\?path=assets%2Flogo\.png/,
      );
      await dialog.getByRole("button", { name: "Close expanded view" }).click();
      await expect(dialog).toBeHidden();
    } finally {
      await server.stop();
    }
  });

  test("shows image embeds from beside the note and from another folder", async ({ page }) => {
    const docsRoot = await createDocsFixture();
    await writeFile(path.join(docsRoot, "Projects", "plan.md"), "# Plan\n\n![[chart.png]]\n\n![[logo.png]]\n");
    await copyFile(path.join(docsRoot, "assets", "logo.png"), path.join(docsRoot, "Projects", "chart.png"));
    const server = await startIsolatedE2EServer();
    try {
      const folder = await page.request.post(`${server.info.base_url}/api/v1/docs/folders`, {
        data: { id: "notes", name: "Notes", path: docsRoot },
      });
      expect(folder.status()).toBe(201);
      await page.goto(`${server.info.base_url}/docs?folder=notes&doc=Projects/plan.md`);

      for (const name of ["chart.png", "logo.png"]) {
        const image = page.locator(".doc-markdown").getByRole("img", { name });
        await expect.poll(() => image.evaluate((img: HTMLImageElement) => img.naturalWidth)).toBe(1);
      }
      await expect(page.getByRole("treeitem", { name: "roadmap.md" })).toBeVisible();
      await expect(page.getByRole("treeitem", { name: "chart.png" })).toHaveCount(0);
    } finally {
      await server.stop();
    }
  });

  test("filters the file tree by filename search", async ({ page }) => {
    const server = await startDocsServer(page);
    try {
      await page.goto(`${server.info.base_url}/docs`);
      await expect(page.getByRole("heading", { name: "Welcome to Notes" })).toBeVisible();

      await page.getByRole("textbox", { name: /Search/ }).fill("road");

      await expect(page.getByRole("treeitem", { name: "roadmap.md" })).toBeVisible();
      await expect(page.getByRole("treeitem", { name: "README.md" })).toHaveCount(0);
      await expect(page.getByRole("treeitem", { name: "inbox.md" })).toHaveCount(0);
    } finally {
      await server.stop();
    }
  });

  test("switching folders through the chip loads the selected folder landing doc", async ({ page }) => {
    const notesRoot = await createDocsFixture();
    const engineeringRoot = await createEngineeringDocsFixture();
    const server = await startIsolatedE2EServer();
    try {
      const notes = await page.request.post(`${server.info.base_url}/api/v1/docs/folders`, {
        data: {
          id: "notes",
          name: "Notes",
          path: notesRoot,
        },
      });
      expect(notes.status()).toBe(201);
      const engineering = await page.request.post(`${server.info.base_url}/api/v1/docs/folders`, {
        data: {
          id: "engineering",
          name: "Engineering",
          path: engineeringRoot,
        },
      });
      expect(engineering.status()).toBe(201);

      await page.goto(`${server.info.base_url}/docs`);
      await expect(page.getByRole("heading", { name: "Welcome to Notes" })).toBeVisible();

      await page.getByRole("combobox", { name: /^Switch folder:/ }).click();
      await page.getByRole("option", { name: /Engineering/ }).click();

      await expect(page).toHaveURL(/folder=engineering/);
      await expect(page).toHaveURL(/doc=index\.md/);
      await expect(page.getByRole("heading", { name: "Engineering Wiki", level: 1 })).toBeVisible();
    } finally {
      await server.stop();
    }
  });

  test("a consumed URL-hash anchor does not scroll the next folder's landing doc", async ({ page }) => {
    const alphaRoot = await createTallAnchorDocsFixture("Alpha Home");
    const betaRoot = await createTallAnchorDocsFixture("Beta Home");
    const server = await startIsolatedE2EServer();
    try {
      for (const [id, name, root] of [
        ["alpha", "Alpha", alphaRoot],
        ["beta", "Beta", betaRoot],
      ] as const) {
        const res = await page.request.post(`${server.info.base_url}/api/v1/docs/folders`, {
          data: { id, name, path: root },
        });
        expect(res.status()).toBe(201);
      }

      // Deep link straight to the Architecture anchor in alpha; the doc
      // must scroll down to it (scrollTop > 0, h1 pushed out of view).
      await page.goto(`${server.info.base_url}/docs?folder=alpha&doc=README.md#architecture`);
      await expect(page.getByRole("heading", { name: "Architecture", level: 2 })).toBeVisible();
      await expect.poll(() => docScrollTop(page)).toBeGreaterThan(0);
      await expect(page.getByRole("heading", { name: "Alpha Home", level: 1 })).not.toBeInViewport();

      // Switch folders via the chip — landing auto-open loads beta/README
      // without an explicit anchor. The consumed anchor must not be reused:
      // beta opens at the top with its h1 in view.
      await page.getByRole("combobox", { name: /^Switch folder:/ }).click();
      await page.getByRole("option", { name: /Beta/ }).click();
      await expect(page).toHaveURL(/folder=beta/);
      await expect(page.getByRole("heading", { name: "Beta Home", level: 1 })).toBeVisible();
      // Let any stale-anchor scroll microtask fire before asserting it didn't.
      await page.waitForTimeout(300);
      expect(await docScrollTop(page)).toBe(0);
      await expect(page.getByRole("heading", { name: "Beta Home", level: 1 })).toBeInViewport();
    } finally {
      await server.stop();
    }
  });

  test("outline follows scrolling again after selecting the last heading", async ({ page }) => {
    const root = await createTallAnchorDocsFixture("Alpha Home");
    const server = await startIsolatedE2EServer();
    try {
      const res = await page.request.post(`${server.info.base_url}/api/v1/docs/folders`, {
        data: { id: "alpha", name: "Alpha", path: root },
      });
      expect(res.status()).toBe(201);
      await page.goto(`${server.info.base_url}/docs?folder=alpha&doc=README.md`);
      const outline = page.getByRole("complementary", { name: "Document outline" });
      await outline.getByRole("button", { name: "Architecture" }).click();
      await expect.poll(() => docScrollTop(page)).toBeGreaterThan(0);
      // The jump leaves "Nearby" in the top quarter of the view.
      // Let the jump reach the observer before checking the selection survives it.
      await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
      const active = outline.locator(".active");
      await expect(active).toHaveText("Architecture");
      await page.locator(".doc-scroll").evaluate((el) => el.scrollTo(0, 0));
      await expect(active).toHaveText("Alpha Home");
    } finally {
      await server.stop();
    }
  });

  test("jumping to a section on a phone leaves the layout in place", async ({ page }) => {
    const root = await createTallAnchorDocsFixture("Alpha Home");
    const server = await startIsolatedE2EServer();
    try {
      const res = await page.request.post(`${server.info.base_url}/api/v1/docs/folders`, {
        data: { id: "alpha", name: "Alpha", path: root },
      });
      expect(res.status()).toBe(201);

      await page.setViewportSize({ width: 390, height: 844 });
      await page.goto(`${server.info.base_url}/docs?folder=alpha&doc=README.md#architecture`);
      await expect.poll(() => docScrollTop(page)).toBeGreaterThan(0);
      await expect(page.getByRole("heading", { name: "Architecture" })).toBeInViewport({ ratio: 1 });
      await expect(page.getByRole("button", { name: "Back to files" })).toBeInViewport({ ratio: 1 });
      await new DocsPane(page).fileActionsTrigger().focus();
      await expect(new DocsPane(page).fileActionsTrigger()).toBeInViewport({ ratio: 1 });
      expect(await page.locator(".docs-workspace").evaluate((el) => el.scrollLeft)).toBe(0);
      await resizeDocsWorkspace(page, 641);
      await expect(page.getByRole("button", { name: "Remove Alpha" })).toBeInViewport({ ratio: 1 });
    } finally {
      await server.stop();
    }
  });

  test("shows one of the file list and the note at phone width", async ({ page }) => {
    const server = await startDocsServer(page);
    try {
      await page.setViewportSize({ width: 390, height: 844 });
      const back = page.getByRole("button", { name: "Back to files" });
      const folderButton = page.getByRole("combobox", { name: /^Switch folder:/ });
      const inbox = page.getByRole("treeitem", { name: "inbox.md" });
      const inboxHeading = page.getByRole("heading", { name: "Inbox" });
      const roadmapHeading = page.getByRole("heading", { name: "Roadmap", level: 1 });

      // Opened by its address: the note alone, and Back leads to the list, not the landing page.
      await page.goto(`${server.info.base_url}/docs?folder=notes&doc=Projects/roadmap.md`);
      await expect(roadmapHeading).toBeVisible();
      await expect(folderButton).toBeHidden();
      expect((await page.locator(".docs-detail").boundingBox())?.width).toBe(390);
      await back.click();
      await expect(folderButton).toBeVisible();
      await expect(page).not.toHaveURL(/doc=/);
      await expect(roadmapHeading).toBeHidden();

      // Picked from the list: both Backs reach it, and the same file opens again.
      await inbox.click();
      await expect(inboxHeading).toBeVisible();
      await expect(inbox).toBeHidden();
      await back.click();
      await expect(page).not.toHaveURL(/doc=/);
      await inbox.click();
      await expect(inboxHeading).toBeVisible();
      await page.goBack();
      await expect(inbox).toBeVisible();

      // A link inside a note: browser Back steps through notes, Back to files skips to the list.
      await page.getByRole("treeitem", { name: "README.md" }).click();
      await page.locator('a[data-wikilink="resolved"]').first().click();
      await expect(roadmapHeading).toBeVisible();
      await page.goBack();
      await expect(page.getByRole("heading", { name: "Welcome to Notes" })).toBeVisible();
      await page.goForward();
      await back.click();
      await expect(inbox).toBeVisible();
      await expect(page).not.toHaveURL(/doc=/);

      // Back to files is a new step, so browser Back reopens the note.
      await page.goBack();
      await expect(roadmapHeading).toBeVisible();
      await back.press("Enter");

      await resizeDocsWorkspace(page, 900);
      await inbox.click();
      await expect(inboxHeading).toBeVisible();
      await expect(inbox).toBeVisible();
      await expect(back).toBeHidden();
    } finally {
      await server.stop();
    }
  });

  test("shows the file list, not a landing page, on entering or switching folders at phone width", async ({ page }) => {
    const server = await startDocsServer(page);
    try {
      const res = await page.request.post(`${server.info.base_url}/api/v1/docs/folders`, {
        data: { id: "beta", name: "Beta", path: await createTallAnchorDocsFixture("Beta Home") },
      });
      expect(res.status()).toBe(201);
      await page.setViewportSize({ width: 390, height: 844 });
      const readme = page.getByRole("treeitem", { name: "README.md" });
      const inbox = page.getByRole("treeitem", { name: "inbox.md" });
      const back = page.getByRole("button", { name: "Back to files" });

      await page.goto(`${server.info.base_url}/docs`);
      await expect(inbox).toBeVisible();
      await expect(readme).toBeVisible();
      await expect(back).toHaveCount(0);

      await page.getByRole("combobox", { name: /^Switch folder:/ }).click();
      await page.getByRole("option", { name: /Beta/ }).click();
      await expect(page).toHaveURL(/folder=beta/);
      await expect(readme).toBeVisible();
      await expect(inbox).toHaveCount(0);
      await expect(back).toHaveCount(0);

      // Widening doesn't open the landing page after the fact.
      await resizeDocsWorkspace(page, 900);
      await expect(page.getByText("Select a document")).toBeVisible();
      await expect(page).not.toHaveURL(/doc=/);

      await resizeDocsWorkspace(page, 390);
      await readme.click();
      await expect(page.getByRole("heading", { name: "Beta Home", level: 1 })).toBeVisible();

      // A folder switched in a wide window is the one Back to files lists.
      await resizeDocsWorkspace(page, 900);
      await page.getByRole("combobox", { name: /^Switch folder:/ }).click();
      await page.getByRole("option", { name: /Notes/ }).click();
      await expect(page.getByRole("heading", { name: "Welcome to Notes" })).toBeVisible();
      await resizeDocsWorkspace(page, 390);
      await back.click();
      await expect(inbox).toBeVisible();
      await expect(page).toHaveURL(/folder=notes/);
      await expect(page).not.toHaveURL(/doc=/);
    } finally {
      await server.stop();
    }
  });

  test("keeps the file list when Docs is left before the files load at phone width", async ({ page }) => {
    const server = await startDocsServer(page);
    try {
      await page.setViewportSize({ width: 390, height: 844 });
      let release = () => {};
      const held = new Promise<void>((resolve) => (release = resolve));
      await page.route("**/api/v1/docs/folders/notes/tree*", async (route) => {
        await held;
        await route.continue();
      });
      const show = (path: string) =>
        page.evaluate((next) => {
          history.pushState(null, "", next);
          dispatchEvent(new PopStateEvent("popstate"));
        }, path);

      await page.goto(`${server.info.base_url}/settings`);
      const requested = page.waitForRequest("**/api/v1/docs/folders/notes/tree*");
      await show("/docs");
      await requested;
      await show("/settings");
      const loaded = page.waitForResponse("**/api/v1/docs/folders/notes/tree*");
      release();
      await (await loaded).finished();
      await expect(page.locator(".docs-shell [role=treeitem]").first()).toBeAttached();
      await expect(page).toHaveURL(/\/settings$/);

      await show("/docs?folder=notes");
      await expect(page.getByRole("treeitem", { name: "inbox.md" })).toBeVisible();
      await expect(page).not.toHaveURL(/doc=/);
    } finally {
      await server.stop();
    }
  });

  test("creates, rejects duplicate, renames, and deletes markdown files", async ({ page }) => {
    const server = await startDocsServer(page);
    try {
      await page.goto(`${server.info.base_url}/docs`);
      await expect(page).toHaveURL(/doc=README\.md/);
      const docs = new DocsPane(page);

      await docs.createFile("test-new.md");
      await expect(page).toHaveURL(/doc=test-new\.md/);
      await expect(docs.treeRow("test-new.md")).toBeVisible();

      const message = await docs.createFileExpectingError("README.md");
      expect(message.toLowerCase()).toContain("already exists");

      await docs.renameCurrentFile("Welcome.md");
      await expect(page).toHaveURL(/doc=Welcome\.md/);
      await expect(docs.treeRow("Welcome.md")).toBeVisible();
      await expect(page.getByRole("treeitem", { name: "test-new.md" })).toHaveCount(0);

      await page.goto(`${server.info.base_url}/docs?folder=notes&doc=inbox.md`);
      await expect(page).toHaveURL(/doc=inbox\.md/);
      await docs.deleteCurrentFile();
      await expect(page).not.toHaveURL(/doc=inbox\.md/);
      await expect(page.getByRole("treeitem", { name: "inbox.md" })).toHaveCount(0);
    } finally {
      await server.stop();
    }
  });

  test("reconciles a created file when the server commits before the response is lost", async ({ page }) => {
    const server = await startDocsServer(page);
    let createCommitted = false;
    try {
      await page.route("**/api/v1/docs/folders/notes/file**", async (route) => {
        if (route.request().method() !== "POST" || createCommitted) {
          await route.continue();
          return;
        }
        const response = await route.fetch();
        expect(response.status()).toBe(201);
        createCommitted = true;
        await route.abort("connectionfailed");
      });
      await page.goto(`${server.info.base_url}/docs`);
      await expect(page).toHaveURL(/doc=README\.md/);
      const docs = new DocsPane(page);

      await docs.createFile("recovered-create.md");

      expect(createCommitted).toBe(true);
      await expect(page).toHaveURL(/doc=recovered-create\.md/);
      await expect(docs.treeRow("recovered-create.md")).toBeVisible();
      await page.reload();
      await expect(docs.treeRow("recovered-create.md")).toBeVisible();
    } finally {
      await page.unrouteAll({ behavior: "ignoreErrors" });
      await server.stop();
    }
  });

  test("saves edited markdown and renders the updated document", async ({ page }) => {
    const server = await startDocsServer(page);
    try {
      await page.goto(`${server.info.base_url}/docs?folder=notes&doc=README.md`);
      await expect(page.getByRole("heading", { name: "Welcome to Notes" })).toBeVisible();

      const editor = await openDocsEditor(page);
      await replaceEditorText(page, editor, "# Updated Notes\n\nSaved through the docs editor.\n");

      const saveResponse = page.waitForResponse(
        (response) =>
          response.request().method() === "PUT" &&
          response.url().includes("/api/v1/docs/folders/notes/file") &&
          response.ok(),
      );
      await page.getByRole("button", { name: "Save", exact: true }).click();
      await saveResponse;

      await expect(page.getByRole("heading", { name: "Updated Notes", level: 1 })).toBeVisible();
      await expect(page.getByText("Saved through the docs editor.")).toBeVisible();

      await page.reload();
      await expect(page.getByRole("heading", { name: "Updated Notes", level: 1 })).toBeVisible();
      await expect(page.getByText("Saved through the docs editor.")).toBeVisible();
    } finally {
      await server.stop();
    }
  });

  test("reconciles an edited document when the server commits before the response is lost", async ({ page }) => {
    const server = await startDocsServer(page);
    let saveCommitted = false;
    try {
      await page.route("**/api/v1/docs/folders/notes/file**", async (route) => {
        if (route.request().method() !== "PUT" || saveCommitted) {
          await route.continue();
          return;
        }
        const response = await route.fetch();
        expect(response.ok()).toBe(true);
        saveCommitted = true;
        await route.abort("connectionfailed");
      });
      await page.goto(`${server.info.base_url}/docs?folder=notes&doc=README.md`);
      await expect(page.getByRole("heading", { name: "Welcome to Notes" })).toBeVisible();
      const editor = await openDocsEditor(page);
      await replaceEditorText(page, editor, "# Recovered Save\n\nConfirmed from the authoritative file read.\n");

      await page.getByRole("button", { name: "Save", exact: true }).click();

      await expect.poll(() => saveCommitted).toBe(true);
      await expect(page.getByRole("heading", { name: "Recovered Save", level: 1 })).toBeVisible();
      await expect(page.getByText("Confirmed from the authoritative file read.")).toBeVisible();
      await page.reload();
      await expect(page.getByRole("heading", { name: "Recovered Save", level: 1 })).toBeVisible();
    } finally {
      await page.unrouteAll({ behavior: "ignoreErrors" });
      await server.stop();
    }
  });

  test("publishes markdown changes from the docs UI", async ({ page }) => {
    const fixture = await startDocsPublishServer(page);
    try {
      execFileSync("git", ["commit", "--quiet", "--allow-empty", "-m", "made outside Docs"], {
        cwd: fixture.workDir,
        env: fixture.gitEnv,
      });
      await page.goto(`${fixture.server.info.base_url}/docs?folder=publish&doc=README.md`);
      await expect(page.getByRole("heading", { name: "Publish Fixture", level: 1 })).toBeVisible();

      const publishButton = page.getByRole("button", { name: "Publish to git" });
      await expect(publishButton).toBeEnabled();
      await publishButton.click();

      const dialog = page.getByRole("dialog", { name: "Commit & Push Docs" });
      await expect(dialog).toBeVisible();
      const changeRow = dialog.locator(".file-row").filter({ hasText: "new.md" });
      await expect(changeRow).toBeVisible();
      await expect(changeRow).toContainText("untracked");
      await expect(dialog.getByText("made outside Docs")).toBeVisible();
      await expect(dialog.getByRole("textbox", { name: "Commit message" })).toHaveValue(
        /docs: update new\.md[\s\S]*- new\.md/,
      );

      const publishResponse = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          response.url().includes("/api/v1/docs/folders/publish/git/publish") &&
          response.ok(),
      );
      await dialog.getByRole("button", { name: "Commit & Push" }).click();
      const body = (await (await publishResponse).json()) as {
        commit: string;
        files: Array<{ path: string; status: string }>;
        short_commit: string;
      };

      expect(body.files).toEqual([expect.objectContaining({ path: "new.md", status: "untracked" })]);
      await expect(dialog).toBeHidden();
      await expect(
        page.getByRole("status").filter({
          hasText: new RegExp(`Committed and pushed 1 file as ${body.short_commit}\\.`),
        }),
      ).toBeVisible();
      expect(docsPublishRemoteHead(fixture)).toBe(body.commit);
      expect(docsPublishCommitMessage(fixture, "origin/main^")).toBe("made outside Docs");

      await publishButton.click();
      const cleanDialog = page.getByRole("dialog", { name: "Commit & Push Docs" });
      await expect(cleanDialog.getByText("No changed Markdown files to publish.")).toBeVisible();
      await expect(cleanDialog.getByRole("button", { name: "Commit & Push" })).toBeDisabled();
    } finally {
      await fixture.stop();
    }
  });

  test("keeps a real git pull successful when its tree refresh fails", async ({ page }) => {
    const fixture = await startDocsPublishServer(page);
    const updaterDir = await mkdtemp(path.join(os.tmpdir(), "kenn-forge-docs-pull-updater-"));
    let pullConfirmed = false;
    try {
      execFileSync("git", ["clone", "--quiet", "--branch", "main", fixture.remoteDir, updaterDir], {
        env: fixture.gitEnv,
        stdio: ["ignore", "pipe", "pipe"],
      });
      await writeFile(path.join(updaterDir, "README.md"), "# Pulled Docs\n\nUpdated by the remote fixture.\n");
      execFileSync("git", ["add", "README.md"], {
        cwd: updaterDir,
        env: fixture.gitEnv,
        stdio: ["ignore", "pipe", "pipe"],
      });
      execFileSync(
        "git",
        [
          "-c",
          "user.name=Kenn Forge E2E",
          "-c",
          "user.email=kenn-forge-e2e@example.invalid",
          "commit",
          "-m",
          "docs: update pull fixture",
        ],
        { cwd: updaterDir, env: fixture.gitEnv, stdio: ["ignore", "pipe", "pipe"] },
      );
      execFileSync("git", ["push", "--quiet", "origin", "HEAD:main"], {
        cwd: updaterDir,
        env: fixture.gitEnv,
        stdio: ["ignore", "pipe", "pipe"],
      });
      const expectedShortCommit = execFileSync("git", ["rev-parse", "--short", "HEAD"], {
        cwd: updaterDir,
        env: fixture.gitEnv,
        encoding: "utf8",
        stdio: ["ignore", "pipe", "pipe"],
      }).trim();

      await page.route("**/api/v1/docs/folders/publish/git/pull", async (route) => {
        const response = await route.fetch();
        expect(response.ok(), await response.text()).toBe(true);
        pullConfirmed = true;
        await route.fulfill({ response });
      });
      await page.route("**/api/v1/docs/folders/publish/tree", async (route) => {
        if (!pullConfirmed) {
          await route.continue();
          return;
        }
        await route.fulfill({
          status: 502,
          contentType: "application/problem+json",
          body: JSON.stringify({
            title: "Docs tree unavailable",
            status: 502,
            detail: "tree refresh unavailable",
            code: "upstreamError",
          }),
        });
      });

      await page.goto(`${fixture.server.info.base_url}/docs?folder=publish&doc=README.md`);
      await expect(page.getByRole("heading", { name: "Publish Fixture", level: 1 })).toBeVisible();
      await page.getByRole("button", { name: "Pull from git" }).click();

      const notice = page.getByRole("status").filter({ hasText: `Pulled to ${expectedShortCommit}.` });
      await expect(notice).toBeVisible();
      await expect(notice).toContainText("tree");
      await expect(notice).not.toContainText("Pull failed");
      await expect(page.getByRole("heading", { name: "Pulled Docs", level: 1 })).toBeVisible();
    } finally {
      await page.unrouteAll({ behavior: "ignoreErrors" });
      await rm(updaterDir, { recursive: true, force: true });
      await fixture.stop();
    }
  });

  test("keeps a delayed publish success from closing a replacement dialog", async ({ page }) => {
    const fixture = await startDocsPublishServer(page);
    const releaseBrowserResponse = Promise.withResolvers<void>();
    let publishRequests = 0;
    try {
      const notesRoot = await createDocsFixture();
      const notes = await page.request.post(`${fixture.server.info.base_url}/api/v1/docs/folders`, {
        data: { id: "notes", name: "Notes", path: notesRoot },
      });
      expect(notes.status()).toBe(201);

      const backendCommitted = Promise.withResolvers<{ commit: string }>();
      await page.route("**/api/v1/docs/folders/publish/git/publish", async (route) => {
        publishRequests += 1;
        const response = await route.fetch();
        const body = (await response.json()) as { commit: string };
        backendCommitted.resolve(body);
        await releaseBrowserResponse.promise;
        await route.fulfill({ response });
      });

      await page.goto(`${fixture.server.info.base_url}/docs?folder=publish&doc=README.md`);
      await page.getByRole("button", { name: "Publish to git" }).click();
      const dialog = page.getByRole("dialog", { name: "Commit & Push Docs" });
      const submittedMessage = "docs: publish the captured folder";
      await dialog.getByRole("textbox", { name: "Commit message" }).fill(submittedMessage);
      await dialog.getByRole("button", { name: "Commit & Push" }).click();

      const published = await backendCommitted.promise;
      expect(docsPublishRemoteHead(fixture)).toBe(published.commit);
      expect(docsPublishCommitMessage(fixture)).toBe(submittedMessage);

      await replaceDocsRoute(page, "notes", "README.md");
      await expect(dialog.getByText(/not a git repository/i)).toBeVisible();
      const publishResponse = page.waitForResponse("**/api/v1/docs/folders/publish/git/publish");
      releaseBrowserResponse.resolve();
      await (await publishResponse).finished();

      await expect.poll(() => publishRequests).toBe(1);
      await expect(dialog).toBeVisible();
      await expect(dialog.getByText(/not a git repository/i)).toBeVisible();
    } finally {
      releaseBrowserResponse.resolve();
      await page.unroute("**/api/v1/docs/folders/publish/git/publish");
      await fixture.stop();
    }
  });

  test("shows a retained post-commit publish failure after returning to its folder", async ({ page }) => {
    const fixture = await startDocsPublishServer(page);
    const releaseBrowserResponse = Promise.withResolvers<void>();
    let publishRequests = 0;
    try {
      const notesRoot = await createDocsFixture();
      const notes = await page.request.post(`${fixture.server.info.base_url}/api/v1/docs/folders`, {
        data: { id: "notes", name: "Notes", path: notesRoot },
      });
      expect(notes.status()).toBe(201);

      const backendCommitted = Promise.withResolvers<{ commit: string }>();
      await page.route("**/api/v1/docs/folders/publish/git/publish", async (route) => {
        publishRequests += 1;
        const response = await route.fetch();
        const body = (await response.json()) as { commit: string };
        backendCommitted.resolve(body);
        await releaseBrowserResponse.promise;
        await route.fulfill({
          status: 502,
          contentType: "application/problem+json",
          body: JSON.stringify({
            title: "Docs publish failed",
            status: 502,
            detail: "push failed: response unavailable",
            code: "upstreamError",
            details: { reason: "pushFailedAfterCommit", commit: body.commit },
          }),
        });
      });

      await page.goto(`${fixture.server.info.base_url}/docs?folder=publish&doc=README.md`);
      await page.getByRole("button", { name: "Publish to git" }).click();
      const dialog = page.getByRole("dialog", { name: "Commit & Push Docs" });
      const submittedMessage = "docs: preserve the failed publish outcome";
      await dialog.getByRole("textbox", { name: "Commit message" }).fill(submittedMessage);
      const failedResponse = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          response.url().includes("/api/v1/docs/folders/publish/git/publish") &&
          response.status() === 502,
      );
      await dialog.getByRole("button", { name: "Commit & Push" }).click();

      const published = await backendCommitted.promise;
      expect(docsPublishRemoteHead(fixture)).toBe(published.commit);
      expect(docsPublishCommitMessage(fixture)).toBe(submittedMessage);

      await replaceDocsRoute(page, "notes", "README.md");
      await expect(dialog.getByText(/not a git repository/i)).toBeVisible();
      releaseBrowserResponse.resolve();
      await failedResponse;

      await page.route("**/api/v1/docs/folders/publish/git/changes", async (route) => {
        await route.fulfill({
          status: 502,
          contentType: "application/problem+json",
          body: JSON.stringify({
            title: "Docs preview unavailable",
            status: 502,
            detail: "preview unavailable",
            code: "upstreamError",
          }),
        });
      });
      await replaceDocsRoute(page, "publish", "README.md");
      await expect(
        dialog.getByText(new RegExp(`Committed ${published.commit.slice(0, 7)} locally, but push failed`, "i")),
      ).toBeVisible();
      await expect(dialog.getByText("preview unavailable")).toBeVisible();
      await expect(dialog).toBeVisible();
      await expect.poll(() => publishRequests).toBe(1);
    } finally {
      releaseBrowserResponse.resolve();
      await page.unroute("**/api/v1/docs/folders/publish/git/publish");
      await page.unroute("**/api/v1/docs/folders/publish/git/changes");
      await fixture.stop();
    }
  });

  test("keeps the publish action and explains the block for unsafe git attributes", async ({ page }) => {
    const fixture = await startDocsPublishServer(page);
    try {
      await writeFile(path.join(fixture.workDir, ".gitattributes"), "*.md filter=evil\n");

      // Anchor the test on the real wire behavior: the git status request
      // must come back as the 400 unsafeGitConfig envelope, not is_repo=false.
      const gitStatus = page.waitForResponse(
        (response) =>
          response.url().includes("/api/v1/docs/folders/publish/git") &&
          !response.url().includes("/git/changes") &&
          response.status() === 400,
      );
      await page.goto(`${fixture.server.info.base_url}/docs?folder=publish&doc=README.md`);
      await expect(page.getByRole("heading", { name: "Publish Fixture", level: 1 })).toBeVisible();
      await gitStatus;

      const publishButton = page.getByRole("button", { name: "Publish to git" });
      await expect(publishButton).toBeEnabled();
      await publishButton.click();

      const dialog = page.getByRole("dialog", { name: "Commit & Push Docs" });
      await expect(dialog).toBeVisible();
      await expect(dialog.getByText(/command-bearing config or attributes/i)).toBeVisible();
      await expect(dialog.getByRole("button", { name: "Commit & Push" })).toHaveCount(0);
    } finally {
      await fixture.stop();
    }
  });

  test("strips unsafe raw HTML from real markdown files", async ({ page }) => {
    const docsRoot = await createDocsFixture();
    await writeFile(
      path.join(docsRoot, "unsafe.md"),
      [
        "# Unsafe Fixture",
        "",
        'Before <img src=x onerror="alert(1)"><script>alert(1)</script> after.',
        "",
        "![safe](assets/logo.png)",
        "",
      ].join("\n"),
    );
    const server = await startIsolatedE2EServer();
    try {
      const folder = await page.request.post(`${server.info.base_url}/api/v1/docs/folders`, {
        data: {
          id: "notes",
          name: "Notes",
          path: docsRoot,
        },
      });
      expect(folder.status()).toBe(201);

      await page.goto(`${server.info.base_url}/docs?folder=notes&doc=unsafe.md`);
      await expect(page.getByRole("heading", { name: "Unsafe Fixture", level: 1 })).toBeVisible();

      const rendered = page.locator(".doc-markdown");
      await expect(rendered).toContainText("Before");
      await expect(rendered).toContainText("after.");
      await expect(rendered.locator("script")).toHaveCount(0);
      await expect(rendered.locator('img[onerror], img[src="x"]')).toHaveCount(0);
      await expect(rendered.getByRole("img", { name: "safe" })).toHaveAttribute(
        "src",
        /\/api\/v1\/docs\/folders\/notes\/blob\?path=assets%2Flogo\.png/,
      );
    } finally {
      await server.stop();
    }
  });

  test("follows links, anchors, and images written in HTML", async ({ page }) => {
    const docsRoot = await createDocsFixture();
    const filler = Array.from({ length: 80 }, (_, i) => `Filler paragraph ${i + 1}.`).flatMap((p) => [p, ""]);
    await writeFile(
      path.join(docsRoot, "html.md"),
      [
        '<h1 align="center">HTML Fixture</h1>',
        "",
        '<p align="center"><img src="assets/logo.png" alt="HTML logo" width="40"></p>',
        '<img src="https://images.example/raw.png" alt="remote">',
        "",
        '<a href="Projects/roadmap.md">Roadmap link</a> [Usage link](#usage) [Setup link](#setup-on-linux)',
        "",
        ...filler,
        '<h2 align="center">Usage</h2>',
        "",
        ...filler,
        '<a name="setup-on-linux"></a>Setup section',
        "",
        ...filler,
      ].join("\n"),
    );
    const remoteRequests: string[] = [];
    page.on("request", (request) => {
      if (new URL(request.url()).host === "images.example") remoteRequests.push(request.url());
    });
    const server = await startIsolatedE2EServer();
    try {
      const folder = await page.request.post(`${server.info.base_url}/api/v1/docs/folders`, {
        data: { id: "notes", name: "Notes", path: docsRoot },
      });
      expect(folder.status()).toBe(201);
      await page.goto(`${server.info.base_url}/docs?folder=notes&doc=html.md`);

      const rendered = page.locator(".doc-markdown");
      const logo = rendered.getByRole("img", { name: "HTML logo" });
      await expect(logo).toBeVisible();
      await expect.poll(() => logo.evaluate((image: HTMLImageElement) => image.naturalWidth)).toBe(1);
      expect((await logo.boundingBox())?.width).toBe(40);
      await expect(rendered.locator("img")).toHaveCount(1);
      expect(remoteRequests).toEqual([]);

      await rendered.getByRole("link", { name: "Usage link" }).click();
      await expect(rendered.getByRole("heading", { name: "Usage" })).toBeInViewport();
      await rendered.getByRole("link", { name: "Setup link" }).click();
      await expect(rendered.getByText("Setup section")).toBeInViewport();

      await rendered.getByRole("link", { name: "Roadmap link" }).click();
      await expect(page).toHaveURL(/folder=notes&doc=Projects(%2F|\/)roadmap\.md/);
      await expect(page.getByRole("heading", { name: "Roadmap", level: 1 })).toBeVisible();
    } finally {
      await server.stop();
    }
  });

  test("shows task list state in the preview", async ({ page }) => {
    const docsRoot = await createDocsFixture();
    await writeFile(
      path.join(docsRoot, "tasks.md"),
      [
        "# Tasks",
        "",
        "- [x] ship release",
        "- [ ] write notes",
        "  - [x] draft",
        "- plain item",
        "",
        "1. [x] tag build",
        "2. [ ] announce",
        "",
      ].join("\n"),
    );
    const server = await startIsolatedE2EServer();
    try {
      const folder = await page.request.post(`${server.info.base_url}/api/v1/docs/folders`, {
        data: { id: "notes", name: "Notes", path: docsRoot },
      });
      expect(folder.status()).toBe(201);
      await page.goto(`${server.info.base_url}/docs?folder=notes&doc=tasks.md`);

      const rendered = page.locator(".doc-markdown");
      const done = rendered.getByRole("listitem").filter({ hasText: "ship release" }).getByRole("checkbox");
      const open = rendered.getByRole("listitem").filter({ hasText: "write notes" }).getByRole("checkbox").first();
      await expect(done).toBeVisible();
      await expect(done).toBeChecked();
      await expect(done).toBeDisabled();
      await expect(open).not.toBeChecked();
      await expect(rendered.getByRole("checkbox")).toHaveCount(5);
      await expect(rendered.getByRole("listitem").filter({ hasText: "ship release" })).toHaveCSS(
        "list-style-type",
        "none",
      );

      const numbered = rendered.getByRole("listitem").filter({ hasText: "tag build" });
      await expect(numbered).toHaveCSS("list-style-type", "decimal");
      // The number sits left of the item, so a checkbox pulled left would cover it.
      const item = await numbered.boundingBox();
      const box = await numbered.getByRole("checkbox").boundingBox();
      expect(box!.x).toBeGreaterThanOrEqual(item!.x);
    } finally {
      await server.stop();
    }
  });

  test("renders Mermaid fences from real markdown files", async ({ page }) => {
    const docsRoot = await createDocsFixture();
    await writeFile(
      path.join(docsRoot, "diagram.md"),
      ["# Diagram Fixture", "", "```mermaid", "graph TD", "  A --> B", "```", ""].join("\n"),
    );
    const server = await startIsolatedE2EServer();
    try {
      const folder = await page.request.post(`${server.info.base_url}/api/v1/docs/folders`, {
        data: {
          id: "notes",
          name: "Notes",
          path: docsRoot,
        },
      });
      expect(folder.status()).toBe(201);

      await page.goto(`${server.info.base_url}/docs?folder=notes&doc=diagram.md`);
      await expect(page.getByRole("heading", { name: "Diagram Fixture", level: 1 })).toBeVisible();

      const rendered = page.locator(".doc-markdown");
      await expect(rendered.locator("code.language-mermaid")).toHaveCount(0);
      await expect(rendered.locator("pre.mermaid.kit-mermaid-viewer .kit-mermaid-viewer__pan svg")).toBeVisible();
      await expect(rendered.getByRole("button", { name: "Copy Mermaid source" })).toBeVisible();
      await expect(rendered.getByRole("button", { name: "Open diagram in expanded view" })).toBeVisible();
    } finally {
      await server.stop();
    }
  });

  test("strips protocol-relative links and images from real markdown files", async ({ page }) => {
    const docsRoot = await createDocsFixture();
    await writeFile(
      path.join(docsRoot, "protorel.md"),
      [
        "# Protorel Fixture",
        "",
        "[md link](//evil.example/x) and ![md img](//evil.example/x.png) inline.",
        "",
        '<a href="//evil.example/raw">raw slashes</a>',
        '<a href="\\\\evil.example/bs">raw backslashes</a>',
        '<a href="/\\evil.example/mix">raw mixed</a>',
        '<img src="//evil.example/raw.png" alt="raw img">',
        "",
        "[ok root](/docs/readme)",
        "",
      ].join("\n"),
    );
    const server = await startIsolatedE2EServer();
    try {
      const folder = await page.request.post(`${server.info.base_url}/api/v1/docs/folders`, {
        data: {
          id: "notes",
          name: "Notes",
          path: docsRoot,
        },
      });
      expect(folder.status()).toBe(201);

      await page.goto(`${server.info.base_url}/docs?folder=notes&doc=protorel.md`);
      await expect(page.getByRole("heading", { name: "Protorel Fixture", level: 1 })).toBeVisible();

      const rendered = page.locator(".doc-markdown");
      // No rendered href/src may point at the protocol-relative host.
      await expect(rendered.locator('a[href*="evil.example"], img[src*="evil.example"]')).toHaveCount(0);
      // The single-slash root link must survive unchanged.
      await expect(rendered.locator('a[href="/docs/readme"]')).toHaveCount(1);
    } finally {
      await server.stop();
    }
  });

  test("preserves doc-only deep links while auto-selecting the first folder", async ({ page }) => {
    const server = await startDocsServer(page);
    try {
      await page.goto(`${server.info.base_url}/docs?doc=Projects/roadmap.md`);

      await expect(page).toHaveURL(/folder=notes/);
      await expect(page).toHaveURL(/doc=Projects(%2F|\/)roadmap\.md/);
      await expect(page.getByRole("heading", { name: "Roadmap", level: 1 })).toBeVisible();
    } finally {
      await server.stop();
    }
  });

  test("renders formatting tags, aligned tables, decoded outline entities, relative and accented wikilinks, and plain hashtags", async ({
    page,
  }) => {
    const docsRoot = await createDocsTempDir("kenn-forge-docs-rich-e2e-");
    const nfdCafe = "Cafe\u0301.md";
    await mkdir(path.join(docsRoot, "notes"), { recursive: true });
    await mkdir(path.join(docsRoot, "team", "ops"), { recursive: true });
    await writeFile(path.join(docsRoot, "Deploy Guide.md"), "# Deploy Guide\n\nDeployment steps.\n");
    await writeFile(path.join(docsRoot, "team", "ops", "Runbook.md"), "# Runbook\n\nOperations checklist.\n");
    await writeFile(path.join(docsRoot, "notes", nfdCafe), "# Caf\u00e9 Notes\n\nAccented filename note.\n");
    await writeFile(
      path.join(docsRoot, "notes", "guide.md"),
      [
        "# Guide",
        "",
        "## Pourquoi&nbsp;? &mdash; Formatting",
        "",
        '<ol start="5"><li>Fifth step</li></ol>',
        "",
        "<p>Press <kbd>Ctrl</kbd> for H<sub>2</sub>O<sup>2</sup> and keep #todo plain.</p>",
        "",
        "<dl><dt>Latency</dt><dd>Measured end to end</dd></dl>",
        "",
        "| Left | Center | Right |",
        "| :--- | :---: | ---: |",
        "| alpha | beta | 42 |",
        "",
        "Links: [[../Deploy Guide.md]], [[ops/Runbook]], and [[Caf\u00e9]].",
        "",
      ].join("\n"),
    );

    const server = await startIsolatedE2EServer();
    try {
      const folder = await page.request.post(`${server.info.base_url}/api/v1/docs/folders`, {
        data: { id: "rich", name: "Rich Docs", path: docsRoot },
      });
      expect(folder.status()).toBe(201);

      await page.goto(`${server.info.base_url}/docs?folder=rich&doc=notes/guide.md`);
      await expect(page.getByRole("heading", { name: "Guide", level: 1 })).toBeVisible();

      const outline = page.getByRole("complementary", { name: "Document outline" });
      await expect(outline.getByRole("button", { name: "Pourquoi\u00a0? — Formatting" })).toBeVisible();

      const rendered = page.locator(".doc-markdown");
      await expect(rendered.locator('ol[start="5"]')).toBeVisible();
      await expect(rendered.locator("kbd", { hasText: "Ctrl" })).toBeVisible();
      await expect(rendered.locator("sub", { hasText: "2" })).toBeVisible();
      await expect(rendered.locator("sup", { hasText: "2" })).toBeVisible();
      await expect(rendered.locator("dl dt", { hasText: "Latency" })).toBeVisible();
      await expect(rendered.locator("dl dd", { hasText: "Measured end to end" })).toBeVisible();
      await expect(rendered.locator(".kata-link")).toHaveCount(0);

      await expect
        .poll(() => rendered.locator('td[align="center"]').evaluate((el) => getComputedStyle(el).textAlign))
        .toBe("center");
      await expect
        .poll(() => rendered.locator('td[align="right"]').evaluate((el) => getComputedStyle(el).textAlign))
        .toBe("right");

      await rendered.locator('a[data-doc-link="Deploy Guide.md"]').click();
      await expect(page.getByRole("heading", { name: "Deploy Guide", level: 1 })).toBeVisible();

      await page.goto(`${server.info.base_url}/docs?folder=rich&doc=notes/guide.md`);
      await rendered.locator('a[data-doc-link="team/ops/Runbook.md"]').click();
      await expect(page.getByRole("heading", { name: "Runbook", level: 1 })).toBeVisible();

      await page.goto(`${server.info.base_url}/docs?folder=rich&doc=notes/guide.md`);
      await rendered.locator(`a[data-doc-link="notes/${nfdCafe}"]`).click();
      await expect(page.getByRole("heading", { name: "Caf\u00e9 Notes", level: 1 })).toBeVisible();
    } finally {
      await server.stop();
    }
  });
});

async function openDocsEditor(page: Page): Promise<Locator> {
  const editButton = page.getByRole("button", { name: "Edit", exact: true });
  await expect(editButton).toBeEnabled();
  await editButton.click();
  const editor = page.locator(".cm-editor .cm-content");
  await expect(editor).toBeVisible();
  await editor.click();
  return editor;
}

async function replaceEditorText(page: Page, editor: Locator, value: string): Promise<void> {
  await editor.focus();
  await page.keyboard.press("ControlOrMeta+A");
  await page.keyboard.press("Delete");
  await page.keyboard.insertText(value);
}

async function replaceDocsRoute(page: Page, folder: string, doc: string): Promise<void> {
  await page.evaluate(
    ({ nextFolder, nextDoc }) => {
      const next = new URL(window.location.href);
      next.searchParams.set("folder", nextFolder);
      next.searchParams.set("doc", nextDoc);
      window.history.pushState({}, "", next);
      window.dispatchEvent(new PopStateEvent("popstate"));
    },
    { nextFolder: folder, nextDoc: doc },
  );
  await expect(page).toHaveURL(new RegExp(`folder=${encodeURIComponent(folder)}`));
}
