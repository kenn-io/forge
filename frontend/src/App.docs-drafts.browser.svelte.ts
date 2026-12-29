import { afterEach, beforeEach, describe, expect, it } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";

import "./App.svelte";
import "./lib/components/docs/DocMarkdownEditor.svelte";
import type { DocsAPIError } from "./lib/api/docs/types.js";
import { navigate } from "./lib/stores/router.svelte.js";
import { createMockDocsBackend } from "./lib/components/docs/docsTestBackend.js";
import {
  mountBrowserApp,
  pressKey,
  resetKeyboardModuleState,
  type MountedBrowserApp,
} from "./test/browserAppHarness.js";
import { jsonResponse, type MockFetchOverride } from "./test/mockApiFetch.js";

function createNotes() {
  return createMockDocsBackend({
    folders: [
      {
        meta: { id: "notes", name: "Notes", path: "/mock/notes" },
        files: { "README.md": "Landing body.", "plan.md": "Plan body." },
      },
    ],
  });
}

function docsRoutes(backend: ReturnType<typeof createNotes>, isRepo = false): MockFetchOverride {
  return async (req) => {
    const path = req.url.pathname.replace("/api/v1/docs/folders", "");
    if (path === req.url.pathname) return null;
    if (path === "") return jsonResponse({ folders: await backend.listFolders() });
    if (path === "/notes/tree") return jsonResponse(await backend.tree("notes"));
    if (path === "/notes/git") return jsonResponse({ is_repo: isRepo, entries: [] });
    if (path === "/notes/git/changes")
      return jsonResponse({ is_repo: true, changes: [], ignored_non_markdown_count: 0 });
    if (path !== "/notes/file") return null;
    const file = req.url.searchParams.get("path")!;
    if (req.method === "GET") return jsonResponse({ path: file, ...(await backend.readFile("notes", file)) });
    const body = JSON.parse(req.bodyText) as { content: string; base_digest: string };
    return backend.writeFile("notes", file, body.content, body.base_digest).then(
      (digest) => jsonResponse({ digest }),
      (error: DocsAPIError) =>
        jsonResponse({ code: "conflict", detail: error.message, details: { reason: error.code } }, error.status),
    );
  };
}

function button(name: string) {
  return page.getByRole("button", { name, exact: true });
}

function editorText(): string | null | undefined {
  return document.querySelector(".cm-content")?.textContent;
}

// A narrow header folds its tabs into a dropdown.
async function openMode(name: string): Promise<void> {
  const dropdown = page.getByRole("combobox", { name: /^Page:/ });
  if (dropdown.elements().length === 0) {
    await button(name).click();
    return;
  }
  await dropdown.click();
  await page.getByRole("option", { name, exact: true }).click();
}

// App.svelte and the editor are imported above so that loading them does not
// count against the first test.
describe("Docs drafts across modes", () => {
  let app: MountedBrowserApp | undefined;

  beforeEach(async () => {
    await page.viewport(1280, 900);
  });

  afterEach(async () => {
    app?.unmount();
    app = undefined;
    localStorage.clear();
    await resetKeyboardModuleState();
  });

  async function draftPlan(backend = createNotes(), extra: MockFetchOverride[] = [], isRepo = false): Promise<void> {
    app = await mountBrowserApp("/docs?folder=notes&doc=plan.md", {
      overrides: [...extra, docsRoutes(backend, isRepo)],
    });
    await expect.element(page.getByText("Plan body.")).toBeVisible();
    await button("Edit").click();
    await expect.poll(editorText).toBe("Plan body.");
    document.querySelector<HTMLElement>(".cm-content")!.focus();
    await userEvent.keyboard("Draft. ");
    expect(editorText()).toBe("Draft. Plan body.");
  }

  // Which layout a mode uses depends on the width, so a narrow window reaches
  // every other mode through a layout that replaces the desktop shell.
  it.each([
    { width: 1280, path: "/pulls" },
    { width: 600, path: "/pulls" },
    { width: 600, path: "/" },
  ])("keeps the edit while $path is open at $width px", async ({ width, path }) => {
    await page.viewport(width, 900);
    await draftPlan();

    navigate(path);
    await expect.element(page.getByRole("region", { name: "Document" })).not.toBeInTheDocument();
    history.back();

    await expect.element(button("Save")).toBeEnabled();
    await expect.element(page.getByRole("textbox").filter({ hasText: "Draft. Plan body." })).toBeVisible();
  });

  it("returns to the edited note from the Docs tab and refuses to overwrite a newer file", async () => {
    await page.viewport(600, 900);
    const backend = createNotes();
    await draftPlan(backend);
    const { digest } = await backend.readFile("notes", "plan.md");

    await openMode("Activity");
    await expect.element(button("Save")).not.toBeInTheDocument();
    await backend.writeFile("notes", "plan.md", "Changed elsewhere.", digest);
    await page.viewport(1280, 900);
    await openMode("Docs");

    await expect.poll(() => location.search).toBe("?folder=notes&doc=plan.md");
    await expect.poll(editorText).toBe("Draft. Plan body.");
    await button("Save").click();
    await expect.element(page.getByText(/^Not saved: file on disk differs/)).toBeVisible();
    expect(editorText()).toBe("Draft. Plan body.");
    expect((await backend.readFile("notes", "plan.md")).content).toBe("Changed elsewhere.");
  });

  it("returns to the edited note from the Docs tab after leaving with Back", async () => {
    app = await mountBrowserApp("/pulls", { overrides: [docsRoutes(createNotes())] });
    navigate("/docs?folder=notes&doc=plan.md");
    await expect.element(page.getByText("Plan body.")).toBeVisible();
    await button("Edit").click();
    await expect.poll(editorText).toBe("Plan body.");
    document.querySelector<HTMLElement>(".cm-content")!.focus();
    await userEvent.keyboard("Draft. ");

    history.back();
    await expect.poll(() => location.pathname).toBe("/pulls");
    await openMode("Docs");

    await expect.poll(() => location.search).toBe("?folder=notes&doc=plan.md");
    expect(editorText()).toBe("Draft. Plan body.");
  });

  async function leaveBeforeFoldersLoad(): Promise<void> {
    const requested = Promise.withResolvers<void>();
    const answer = Promise.withResolvers<void>();
    const holdFolders: MockFetchOverride = async (req) => {
      if (req.url.pathname === "/api/v1/docs/folders") {
        requested.resolve();
        await answer.promise;
      }
      return null;
    };
    app = await mountBrowserApp("/docs", { overrides: [holdFolders, docsRoutes(createNotes())] });
    await requested.promise;
    navigate("/pulls");
    answer.resolve();
    // The workspace has the folders once its hidden picker exists.
    await expect.poll(() => document.querySelector(".docs-list .folder-select")).not.toBeNull();
  }

  it.each([1280, 600])("picks the default folder only while Docs is shown at %i px", async (width) => {
    await page.viewport(width, 900);
    await leaveBeforeFoldersLoad();
    expect(location.pathname).toBe("/pulls");

    navigate("/docs");
    await expect.poll(() => location.search).toContain("folder=notes");
    expect(location.pathname).toBe("/docs");
  });

  it("opens the requested note instead of the default folder", async () => {
    await leaveBeforeFoldersLoad();

    navigate("/docs?folder=notes&doc=plan.md");
    await expect.element(page.getByText("Plan body.")).toBeVisible();
    expect(location.search).toBe("?folder=notes&doc=plan.md");
  });

  it.each(
    [1280, 600].flatMap((width) => ["New file", "Add folder", "Publish to git"].map((dialog) => ({ width, dialog }))),
  )("frees the keyboard when Docs is left with $dialog open at $width px", async ({ width, dialog }) => {
    await page.viewport(width, 900);
    app = await mountBrowserApp("/pulls", { overrides: [docsRoutes(createNotes(), true)] });
    navigate("/docs?folder=notes");
    await button(dialog).click();
    await expect.element(page.getByRole("dialog")).toBeVisible();

    history.back();
    await expect.poll(() => location.pathname).toBe("/pulls");
    await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
    pressKey("k", { ctrl: true });
    await expect.element(page.getByRole("dialog", { name: "Command palette" })).toBeVisible();
  });

  it("shows an open dialog again with its text when the user returns", async () => {
    app = await mountBrowserApp("/docs?folder=notes&doc=plan.md", { overrides: [docsRoutes(createNotes())] });
    await button("New file").click();
    await page.getByRole("dialog").getByRole("textbox").fill("draft-name");

    navigate("/repos");
    await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
    navigate("/docs?folder=notes&doc=plan.md");

    await expect.element(page.getByRole("dialog").getByRole("textbox")).toHaveValue("draft-name");
  });

  it("finishes a running publish and keeps typed text while Docs is hidden", async () => {
    const publish = Promise.withResolvers<Response>();
    let publishing = false;
    const files = [{ path: "plan.md", status: "modified" }];
    const git: MockFetchOverride = (req) => {
      if (req.url.pathname.endsWith("/git/changes")) {
        return jsonResponse({
          is_repo: true,
          changes: files,
          ignored_non_markdown_count: 0,
          suggested_message: "docs",
        });
      }
      if (!req.url.pathname.endsWith("/git/publish")) return null;
      publishing = true;
      return publish.promise;
    };
    await draftPlan(createNotes(), [git], true);
    await button("Publish to git").click();
    await button("Commit & Push").click();
    await expect.poll(() => publishing).toBe(true);
    await page.viewport(600, 900);

    navigate("/");
    await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
    publish.resolve(
      jsonResponse({ commit: "1234567890", short_commit: "1234567", branch: "main", pushed: true, files }),
    );
    history.back();

    await expect.element(page.getByText("Committed and pushed 1 file as 1234567.")).toBeVisible();
    await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
    expect(editorText()).toBe("Draft. Plan body.");
  });
});
