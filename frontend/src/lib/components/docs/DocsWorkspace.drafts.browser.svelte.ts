import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "vitest-browser-svelte";

import "../../../app.css";
import type { DocsAPI } from "../../api/docs/api";
import type { DocsRoute } from "../../api/docs/route";
import DocsWorkspace from "./DocsWorkspaceTestHarness.svelte";
import { createMockDocsBackend } from "./docsTestBackend";

const unsavedNotice = "Unsaved changes — Save or Cancel before navigating.";

// Both folders hold a README.md, so a draft shown under or saved to the wrong
// folder cannot be told apart by file name alone.
function createBackend(notesBody = "Notes body."): DocsAPI {
  return createMockDocsBackend({
    folders: [
      {
        meta: { id: "notes", name: "Notes", path: "/mock/notes" },
        files: { "README.md": notesBody, "inbox.md": "Inbox body." },
      },
      {
        meta: { id: "engineering", name: "Engineering", path: "/mock/engineering" },
        files: { "README.md": "Engineering body." },
      },
    ],
  });
}

// Holds every write until the test settles it.
function holdWrites(backend: DocsAPI) {
  const pending: PromiseWithResolvers<void>[] = [];
  const api: DocsAPI = {
    ...backend,
    async writeFile(folderID, path, content, signal) {
      const gate = Promise.withResolvers<void>();
      pending.push(gate);
      await gate.promise;
      await backend.writeFile(folderID, path, content, signal);
    },
  };
  return { api, pending };
}

async function editNotesReadme(api: DocsAPI) {
  // The workspace also navigates from inside effects, where a re-render cannot start.
  const onRouteChange = (route: DocsRoute): void => queueMicrotask(() => void screen.rerender({ route }));
  const screen = await render(DocsWorkspace, {
    props: { route: { mode: "docs", folder: "notes", doc: "README.md" }, onRouteChange, api },
  });
  await expect.element(page.getByText("Notes body.")).toBeVisible();
  await button("Edit").click();
  await expect.poll(editorText).toBe("Notes body.");
  return { openDoc: (folder: string, doc: string) => onRouteChange({ mode: "docs", folder, doc }) };
}

function button(name: string) {
  return page.getByRole("button", { name, exact: true });
}

function editorText(): string | null | undefined {
  return document.querySelector(".cm-content")?.textContent;
}

function shownPath(): string | undefined {
  return document.querySelector(".doc-path")?.textContent?.trim();
}

// A fresh editor starts with its cursor at the top, so text lands before the
// existing body and later calls continue where the last one stopped.
async function type(keys: string): Promise<void> {
  document.querySelector<HTMLElement>(".cm-content")!.focus();
  await userEvent.keyboard(keys);
}

async function switchToEngineering(): Promise<void> {
  await page.getByRole("combobox", { name: /^Switch folder:/ }).click();
  await page.getByRole("option", { name: "Engineering" }).click();
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("docs drafts (browser)", () => {
  it("keeps text typed during a save and writes it with the next save", async () => {
    const backend = createBackend();
    const { api, pending } = holdWrites(backend);
    await editNotesReadme(api);

    await type("First. ");
    await button("Save").click();
    await expect.poll(() => pending.length).toBe(1);
    await type("Second. ");
    pending[0]!.resolve();

    await expect.element(button("Save")).toBeEnabled();
    expect(editorText()).toBe("First. Second. Notes body.");
    expect(shownPath()).toBe("README.md *");
    expect(await backend.readFile("notes", "README.md")).toBe("First. Notes body.");

    // The first save is the new clean baseline: undoing back to it leaves nothing to save.
    await type("{Backspace}".repeat("Second. ".length));
    await expect.element(button("Save")).toBeDisabled();
    await type("Third. ");
    await button("Save").click();
    await expect.poll(() => pending.length).toBe(2);
    pending[1]!.resolve();

    await expect.element(page.getByText("First. Third. Notes body.")).toBeVisible();
    await expect.element(button("Edit")).toBeEnabled();
    expect(await backend.readFile("notes", "README.md")).toBe("First. Third. Notes body.");
  });

  it("keeps text typed during a save that fails and lets it be saved again", async () => {
    const backend = createBackend();
    const { api, pending } = holdWrites(backend);
    await editNotesReadme(api);

    await type("First. ");
    await button("Save").click();
    await expect.poll(() => pending.length).toBe(1);
    await type("Second. ");
    pending[0]!.reject(Object.assign(new Error("disk full"), { status: 500, code: "write_failed" }));

    await expect.element(button("Save")).toBeEnabled();
    expect(editorText()).toBe("First. Second. Notes body.");
    expect(await backend.readFile("notes", "README.md")).toBe("Notes body.");

    await button("Save").click();
    await expect.poll(() => pending.length).toBe(2);
    pending[1]!.resolve();
    await expect.element(button("Edit")).toBeEnabled();
    expect(await backend.readFile("notes", "README.md")).toBe("First. Second. Notes body.");
  });

  it("ignores Escape while a save is running", async () => {
    vi.spyOn(window, "confirm").mockReturnValue(true);
    const { api, pending } = holdWrites(createBackend());
    await editNotesReadme(api);

    await type("First. ");
    await button("Save").click();
    await expect.poll(() => pending.length).toBe(1);
    await type("{Escape}{Escape}");
    expect(editorText()).toBe("First. Notes body.");
    pending[0]!.resolve();

    await expect.element(button("Edit")).toBeEnabled();
    await expect.element(page.getByText("First. Notes body.")).toBeVisible();
  });

  it("closes the editor after saving an untouched file with Windows line endings", async () => {
    const backend = createBackend("Notes body.\r\n");
    await editNotesReadme(backend);

    await type("{ControlOrMeta>}s{/ControlOrMeta}");

    await expect.element(button("Edit")).toBeEnabled();
  });

  it("holds a draft through a folder switch and saves it to its own file", async () => {
    const backend = createBackend();
    await editNotesReadme(backend);

    await type("First. ");
    await switchToEngineering();

    await expect.element(page.getByText(unsavedNotice)).toBeVisible();
    await expect.poll(shownPath).toBe("Notes / README.md *");
    expect(editorText()).toBe("First. Notes body.");

    await type("Second. ");
    await button("Save").click();

    await expect.element(page.getByText("Engineering body.")).toBeVisible();
    await expect.poll(shownPath).toBe("README.md");
    expect(await backend.readFile("notes", "README.md")).toBe("First. Second. Notes body.");
    expect(await backend.readFile("engineering", "README.md")).toBe("Engineering body.");
  });

  it("opens the other folder and writes nothing when the held draft is cancelled", async () => {
    vi.spyOn(window, "confirm").mockReturnValue(true);
    const backend = createBackend();
    await editNotesReadme(backend);

    await type("First. ");
    await switchToEngineering();
    await expect.poll(shownPath).toBe("Notes / README.md *");
    await button("Cancel").click();

    await expect.element(page.getByText("Engineering body.")).toBeVisible();
    expect(await backend.readFile("notes", "README.md")).toBe("Notes body.");
    expect(await backend.readFile("engineering", "README.md")).toBe("Engineering body.");
  });

  it("names the draft's own file while another document in the folder waits", async () => {
    const { openDoc } = await editNotesReadme(createBackend());

    await type("First. ");
    openDoc("notes", "inbox.md");

    await expect.element(page.getByText(unsavedNotice)).toBeVisible();
    expect(shownPath()).toBe("README.md *");
    expect(editorText()).toBe("First. Notes body.");
  });

  it("finishes the waiting navigation when the draft is undone", async () => {
    const { openDoc } = await editNotesReadme(createBackend());

    await type("x");
    openDoc("notes", "inbox.md");
    await expect.element(page.getByText(unsavedNotice)).toBeVisible();
    await type("{Backspace}");

    await expect.element(page.getByText("Inbox body.")).toBeVisible();
    await expect.element(button("Edit")).toBeEnabled();
    expect(page.getByText(unsavedNotice).elements()).toHaveLength(0);
  });

  it("finishes a navigation made during a save without an unsaved notice", async () => {
    const { api, pending } = holdWrites(createBackend());
    const { openDoc } = await editNotesReadme(api);

    await type("First. ");
    await button("Save").click();
    await expect.poll(() => pending.length).toBe(1);
    openDoc("notes", "inbox.md");
    await expect.element(page.getByText(unsavedNotice)).toBeVisible();
    pending[0]!.resolve();

    await expect.element(page.getByText("Inbox body.")).toBeVisible();
    expect(page.getByText(unsavedNotice).elements()).toHaveLength(0);
  });
});
