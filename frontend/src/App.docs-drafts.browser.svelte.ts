import { afterEach, beforeEach, describe, expect, it } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";

import "./App.svelte";
import "./lib/components/docs/DocMarkdownEditor.svelte";
import type { DocsAPIError } from "./lib/api/docs/types.js";
import { navigate } from "./lib/stores/router.svelte.js";
import { createMockDocsBackend } from "./lib/components/docs/docsTestBackend.js";
import { mountBrowserApp, resetKeyboardModuleState, type MountedBrowserApp } from "./test/browserAppHarness.js";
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

function docsRoutes(backend: ReturnType<typeof createNotes>): MockFetchOverride {
  return async (req) => {
    const path = req.url.pathname.replace("/api/v1/docs/folders", "");
    if (path === req.url.pathname) return null;
    if (path === "") return jsonResponse({ folders: await backend.listFolders() });
    if (path === "/notes/tree") return jsonResponse(await backend.tree("notes"));
    if (path === "/notes/git") return jsonResponse({ is_repo: false, entries: [] });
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

  async function draftPlan(backend = createNotes()): Promise<void> {
    app = await mountBrowserApp("/docs?folder=notes&doc=plan.md", { overrides: [docsRoutes(backend)] });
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
});
