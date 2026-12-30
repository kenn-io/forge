import { afterEach, beforeEach, describe, expect, it, onTestFinished } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "vitest-browser-svelte";

import "../../../app.css";
import type { DocsAPI } from "../../api/docs/api";
import type { DocsRoute } from "../../api/docs/route";
import { readDocsDraft, writeDocsDraft } from "../../stores/docs-drafts.svelte";
import DocsWorkspace from "./DocsWorkspaceTestHarness.svelte";
import { createMockDocsBackend } from "./docsTestBackend";
import { flattenTreePaths } from "./folderTreePaths";

const unsavedNotice = "Unsaved changes — Save or Cancel before navigating.";
const refusedSave = "Not saved: file on disk differs or is gone. Copy your text, then Discard.";
const changedFile = "The file changed after this draft was written. Copy your text, then Discard.";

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
    async writeFile(...args) {
      const gate = Promise.withResolvers<void>();
      pending.push(gate);
      await gate.promise;
      return backend.writeFile(...args);
    },
  };
  return { api, pending };
}

// Held writes whose response, and the read that confirms it, can fail.
function failableSaves(backend: DocsAPI) {
  const { api: held, pending } = holdWrites(backend);
  const network = { responsesLost: false, readsFail: false };
  const api: DocsAPI = {
    ...held,
    async writeFile(...args) {
      const digest = await held.writeFile(...args);
      if (network.responsesLost) throw new Error("response lost after commit");
      return digest;
    },
    async readFile(folderID, path, signal) {
      if (network.readsFail && path === "README.md") {
        throw Object.assign(new Error("read failed"), { status: 500, code: "read_failed" });
      }
      return backend.readFile(folderID, path, signal);
    },
  };
  return { api, pending, network };
}

async function openNotesReadme(api: DocsAPI) {
  // The workspace also navigates from inside effects, where a re-render cannot start.
  const onRouteChange = (route: DocsRoute): void => queueMicrotask(() => void screen.rerender({ route }));
  const screen = await render(DocsWorkspace, {
    props: { route: { mode: "docs", folder: "notes", doc: "README.md" }, onRouteChange, api },
  });
  await expect.element(page.getByText("Notes body.")).toBeVisible();
  return {
    unmount: () => screen.unmount(),
    openDoc: (folder: string, doc: string) => onRouteChange({ mode: "docs", folder, doc }),
  };
}

async function editNotesReadme(api: DocsAPI) {
  const workspace = await openNotesReadme(api);
  await button("Edit").click();
  await expect.poll(editorText).toBe("Notes body.");
  return workspace;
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

// Typing looks up completions, which take the first Escape. Moving the cursor ends that.
async function pressEscape(): Promise<void> {
  await type("{ArrowLeft}{Escape}");
}

async function readText(backend: DocsAPI, folderID: string, path: string): Promise<string> {
  return (await backend.readFile(folderID, path)).content;
}

async function markdownFiles(backend: DocsAPI, folderID: string): Promise<Record<string, string>> {
  const paths = flattenTreePaths(await backend.tree(folderID));
  return Object.fromEntries(
    await Promise.all(paths.map(async (path) => [path, await readText(backend, folderID, path)] as const)),
  );
}

async function switchToEngineering(): Promise<void> {
  await page.getByRole("combobox", { name: /^Switch folder:/ }).click();
  await page.getByRole("option", { name: "Engineering" }).click();
}

// These drive the file list and the open note together, which needs a wide workspace.
beforeEach(async () => {
  await page.viewport(1280, 900);
});

afterEach(() => {
  localStorage.clear();
});

describe("docs drafts (browser)", () => {
  it("warns before leaving only while edits are unsaved or saving", async () => {
    const { api, pending } = holdWrites(createBackend());
    const canLeave = () => window.dispatchEvent(new Event("beforeunload", { cancelable: true }));
    await editNotesReadme(api);
    expect(canLeave()).toBe(true);

    await type("A");
    expect(canLeave()).toBe(false);
    await button("Save").click();
    await expect.poll(() => pending.length).toBe(1);
    // Returning to the original text still leaves a write in flight.
    await type("{Backspace}");
    expect(canLeave()).toBe(false);
    pending[0]!.resolve();
    await expect.element(button("Save")).toBeEnabled();
    expect(canLeave()).toBe(false);

    await type("A");
    await expect.element(button("Save")).toBeDisabled();
    expect(canLeave()).toBe(true);
  });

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
    expect(await readText(backend, "notes", "README.md")).toBe("First. Notes body.");

    // The first save is the new clean baseline: undoing back to it leaves nothing to save.
    await type("{Backspace}".repeat("Second. ".length));
    await expect.element(button("Save")).toBeDisabled();
    await type("Third. ");
    await button("Save").click();
    await expect.poll(() => pending.length).toBe(2);
    pending[1]!.resolve();

    await expect.element(page.getByText("First. Third. Notes body.")).toBeVisible();
    await expect.element(button("Edit")).toBeEnabled();
    expect(await readText(backend, "notes", "README.md")).toBe("First. Third. Notes body.");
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
    expect(await readText(backend, "notes", "README.md")).toBe("Notes body.");

    await button("Save").click();
    await expect.poll(() => pending.length).toBe(2);
    pending[1]!.resolve();
    await expect.element(button("Edit")).toBeEnabled();
    expect(await readText(backend, "notes", "README.md")).toBe("First. Second. Notes body.");
  });

  it("refuses to save over a file that changed on disk and keeps the draft", async () => {
    const backend = createBackend();
    await openNotesReadme(backend);
    const { digest } = await backend.readFile("notes", "README.md");
    await backend.writeFile("notes", "README.md", "Notes body. Call the bank.", digest);
    await button("Edit").click();
    await expect.poll(editorText).toBe("Notes body.");

    await type("Water plants. ");
    await button("Save").click();

    await expect.element(page.getByText(refusedSave)).toBeVisible();
    expect(editorText()).toBe("Water plants. Notes body.");
    await expect.element(button("Save")).toBeEnabled();
    await button("Save").click();
    await expect.element(page.getByText(refusedSave)).toBeVisible();
    expect(await readText(backend, "notes", "README.md")).toBe("Notes body. Call the bank.");

    await button("Cancel").click();
    await expect.element(page.getByText("Notes body. Call the bank.")).toBeVisible();
    await button("Edit").click();
    await expect.element(page.getByText(changedFile)).toBeVisible();
    expect(editorText()).toBe("Water plants. Notes body.");
    await button("Save").click();
    await expect.element(page.getByText(refusedSave)).toBeVisible();
    expect(await readText(backend, "notes", "README.md")).toBe("Notes body. Call the bank.");

    await button("Discard").click();
    await expect.element(page.getByText("Notes body. Call the bank.")).toBeVisible();
    await button("Edit").click();
    await expect.poll(editorText).toBe("Notes body. Call the bank.");
  });

  it.each(["untouched edit", "discarded draft", "rename"])(
    "shows the file that replaced the open one: %s",
    async (scenario) => {
      const backend = createBackend();
      const { openDoc } = await openNotesReadme(backend);
      if (scenario === "rename") {
        // Keep the inbox row selected so renaming it does not reopen it.
        await page.getByRole("treeitem", { name: "inbox.md" }).click();
        await expect.element(page.getByText("Inbox body.")).toBeVisible();
        openDoc("notes", "README.md");
      }
      await button("Edit").click();
      await expect.poll(editorText).toBe("Notes body.");
      if (scenario === "discarded draft") await type("Water plants. ");
      await backend.deleteFile("notes", "README.md");
      if (scenario === "discarded draft") {
        await button("Save").click();
        await expect.element(button("Discard")).toBeEnabled();
        await button("Discard").click();
        await expect.poll(() => document.querySelector(".cm-content")).toBeNull();
      }

      async function renameInTree(from: string, to: string): Promise<void> {
        await page.getByRole("treeitem", { name: from }).click({ button: "right" });
        await page.getByRole("menuitem", { name: /Rename/ }).click();
        const treeFocus = () => document.querySelector(".folder-tree")?.shadowRoot?.activeElement;
        await expect.poll(() => treeFocus()?.tagName).toBe("INPUT");
        (treeFocus() as HTMLInputElement).select();
        await userEvent.keyboard(`${to}{Enter}`);
        await expect.element(page.getByRole("treeitem", { name: to })).toBeVisible();
      }
      if (scenario === "rename") {
        // The first rename reloads the tree, freeing the deleted file's name.
        await renameInTree("inbox.md", "guide.md");
        await renameInTree("guide.md", "README.md");
      } else {
        await button("New file").click();
        await page.getByRole("dialog").getByRole("textbox").fill("README.md");
        await button("Create").click();
      }

      await expect.element(button("Edit")).toBeEnabled();
      expect(document.querySelector(".cm-content")).toBeNull();
      expect(page.getByText("Notes body.").elements()).toHaveLength(0);
      if (scenario === "rename") await expect.element(page.getByText("Inbox body.")).toBeVisible();
      await button("Edit").click();
      await expect.poll(editorText).toBe(scenario === "rename" ? "Inbox body." : "");
    },
  );

  it("puts a refused save's message on its own row on a phone-width screen", async () => {
    await page.viewport(390, 640);
    onTestFinished(() => page.viewport(1280, 720));
    const backend = createBackend();
    await editNotesReadme(backend);
    await type("Water plants. ");
    await backend.deleteFile("notes", "README.md");
    await button("Save").click();
    await expect.element(page.getByText(refusedSave)).toBeVisible();

    const box = (selector: string) => document.querySelector(selector)!.getBoundingClientRect();
    const message = box(".save-error");
    expect(message.top).toBeGreaterThanOrEqual(box(".doc-actions").bottom);
    expect(message.top).toBeGreaterThanOrEqual(box(".doc-path").bottom);
    expect(message.width).toBeGreaterThan(box(".doc-toolbar").width - 40);
    const path = document.querySelector(".doc-path")!;
    expect(path.scrollWidth).toBeLessThanOrEqual(path.clientWidth);
  });

  it.each(["Escape", "Cancel"])("keeps the draft on %s and reopens it after a reload", async (close) => {
    const backend = createBackend();
    const first = await editNotesReadme(backend);
    await type("Water plants. ");
    if (close === "Escape") await pressEscape();
    else await button("Cancel").click();
    await expect.element(page.getByText("Notes body.")).toBeVisible();
    expect(await readText(backend, "notes", "README.md")).toBe("Notes body.");
    await first.unmount();

    await openNotesReadme(backend);
    await button("Edit").click();
    await expect.poll(editorText).toBe("Water plants. Notes body.");
    await button("Save").click();
    await expect.element(page.getByText("Water plants. Notes body.")).toBeVisible();
    await button("Edit").click();
    await expect.element(button("Save")).toBeDisabled();
    expect(await readText(backend, "notes", "README.md")).toBe("Water plants. Notes body.");
  });

  it("moves a kept draft with its renamed file", async () => {
    const backend = createBackend();
    await editNotesReadme(backend);
    await type("Water plants. ");
    await pressEscape();
    await button("File actions").click();
    await page.getByRole("menuitem", { name: "Rename…" }).click();
    const dialog = page.getByRole("dialog", { name: "Rename file" });
    await dialog.getByRole("textbox").fill("guide.md");
    await dialog.getByRole("button", { name: "Rename" }).click();
    await expect.poll(shownPath).toBe("guide.md");

    await button("Edit").click();
    await expect.poll(editorText).toBe("Water plants. Notes body.");
    await button("Save").click();
    await expect.element(button("Edit")).toBeEnabled();
    expect(await readText(backend, "notes", "guide.md")).toBe("Water plants. Notes body.");
  });

  it("moves a kept draft when the rename lands but reading the tree back fails", async () => {
    const backend = createBackend();
    let renamed = false;
    const api: DocsAPI = {
      ...backend,
      async renameFile(...args) {
        await backend.renameFile(...args);
        renamed = true;
      },
      async tree(...args) {
        if (renamed) throw Object.assign(new Error("tree failed"), { status: 500, code: "read_failed" });
        return backend.tree(...args);
      },
    };
    await editNotesReadme(api);
    await type("Water plants. ");
    await pressEscape();
    await button("File actions").click();
    await page.getByRole("menuitem", { name: "Rename…" }).click();
    const dialog = page.getByRole("dialog", { name: "Rename file" });
    await dialog.getByRole("textbox").fill("guide.md");
    await dialog.getByRole("button", { name: "Rename" }).click();

    await expect.poll(() => readDocsDraft("notes", "guide.md")?.text).toBe("Water plants. Notes body.");
    expect(readDocsDraft("notes", "README.md")).toBeUndefined();
  });

  it("opens a kept draft whose file is gone, and never recreates the file", async () => {
    const backend = createBackend();
    await editNotesReadme(backend);
    await type("Water plants. ");
    await backend.deleteFile("notes", "README.md");
    await button("Save").click();
    await expect.element(page.getByText(refusedSave)).toBeVisible();
    await button("Cancel").click();

    await button("Edit draft").click();
    await expect.poll(editorText).toBe("Water plants. Notes body.");
    await button("Save").click();
    await expect.element(page.getByText(refusedSave)).toBeVisible();
    expect(await markdownFiles(backend, "notes")).toEqual({ "inbox.md": "Inbox body." });

    await button("Discard").click();
    await expect.element(button("Edit draft")).not.toBeInTheDocument();
    expect(readDocsDraft("notes", "README.md")).toBeUndefined();
  });

  it.each([
    { response: "arrives", responsesLost: false },
    { response: "is lost", responsesLost: true },
  ])("shows the saved note after a failed load when the save response $response", async ({ responsesLost }) => {
    const backend = createBackend();
    const { digest } = await backend.readFile("notes", "README.md");
    writeDocsDraft("notes", "README.md", { text: "Water plants.", digest });
    const { api, pending, network } = failableSaves(backend);
    network.readsFail = true;
    await render(DocsWorkspace, {
      props: { route: { mode: "docs", folder: "notes", doc: "README.md" }, onRouteChange: () => {}, api },
    });
    await button("Edit draft").click();
    await expect.poll(editorText).toBe("Water plants.");

    network.readsFail = false;
    network.responsesLost = responsesLost;
    await button("Save").click();
    await expect.poll(() => pending.length).toBe(1);
    pending[0]!.resolve();
    await expect.element(button("Edit")).toBeEnabled();
    await expect.element(page.getByText("Water plants.")).toBeVisible();
    expect(await readText(backend, "notes", "README.md")).toBe("Water plants.");
  });

  it("refuses to save two drafts joined by a rename", async () => {
    const backend = createBackend();
    writeDocsDraft("notes", "guide.md", { text: "Older draft.", digest: "older" });
    await editNotesReadme(backend);
    await type("Water plants. ");
    await pressEscape();
    await button("File actions").click();
    await page.getByRole("menuitem", { name: "Rename…" }).click();
    const dialog = page.getByRole("dialog", { name: "Rename file" });
    await dialog.getByRole("textbox").fill("guide.md");
    await dialog.getByRole("button", { name: "Rename" }).click();
    await expect.poll(shownPath).toBe("guide.md");

    await button("Edit").click();
    await expect.element(page.getByText(changedFile)).toBeVisible();
    await button("Save").click();
    await expect.element(page.getByText(refusedSave)).toBeVisible();
    expect(await readText(backend, "notes", "guide.md")).toBe("Notes body.");
    expect(readDocsDraft("notes", "guide.md")?.text).toBe("Water plants. Notes body.\nOlder draft.");
  });

  it("asks before Escape drops text when another tab kept its own draft", async () => {
    const backend = createBackend();
    await editNotesReadme(backend);
    await type("Water plants. ");
    writeDocsDraft("notes", "README.md", { text: "Theirs.", digest: "other" });

    await pressEscape();
    const dialog = page.getByRole("dialog", { name: "Discard unsaved changes?" });
    await expect.element(dialog).toBeVisible();
    await userEvent.keyboard("{Escape}");
    await expect.element(dialog).not.toBeInTheDocument();
    expect(editorText()).toBe("Water plants. Notes body.");

    await pressEscape();
    await dialog.getByRole("button", { name: "Discard" }).click();
    await expect.element(page.getByText("Notes body.")).toBeVisible();
    expect(readDocsDraft("notes", "README.md")?.text).toBe("Theirs.");
  });

  it("ignores Escape while a save is running", async () => {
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

  it.each(["\n", "\r"])("saves mixed Windows line endings and %j as LF", async (separator) => {
    const backend = createBackend("Notes\r\n body." + separator.repeat(2));
    await editNotesReadme(backend);

    await type("First. ");
    await button("Save").click();
    await expect.element(button("Edit")).toBeEnabled();
    expect(await readText(backend, "notes", "README.md")).toBe("First. Notes\n body.\n\n");
  });

  it("keeps Windows line endings after edits and recognizes a reverted draft", async () => {
    const backend = createBackend("Notes body.\r\n");
    await editNotesReadme(backend);

    await type("x{Backspace}");
    await expect.element(button("Save")).toBeDisabled();
    await type("First.{Enter}");
    await button("Save").click();
    await expect.element(button("Edit")).toBeEnabled();
    expect(await readText(backend, "notes", "README.md")).toBe("First.\r\nNotes body.\r\n");
  });

  it("closes the editor after saving an untouched file with Windows line endings", async () => {
    const backend = createBackend("Notes body.\r\n");
    await editNotesReadme(backend);

    await type("{ControlOrMeta>}s{/ControlOrMeta}");

    await expect.element(button("Edit")).toBeEnabled();
    expect(await readText(backend, "notes", "README.md")).toBe("Notes body.\r\n");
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
    expect(await readText(backend, "notes", "README.md")).toBe("First. Second. Notes body.");
    expect(await readText(backend, "engineering", "README.md")).toBe("Engineering body.");
  });

  it("opens the other folder and writes nothing when the held draft is cancelled", async () => {
    const backend = createBackend();
    await editNotesReadme(backend);

    await type("First. ");
    await switchToEngineering();
    await expect.poll(shownPath).toBe("Notes / README.md *");
    await button("Cancel").click();

    await expect.element(page.getByText("Engineering body.")).toBeVisible();
    expect(await readText(backend, "notes", "README.md")).toBe("Notes body.");
    expect(await readText(backend, "engineering", "README.md")).toBe("Engineering body.");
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

  it.each([
    { response: "arrives", responseLost: false },
    { response: "is lost", responseLost: true },
  ])(
    "keeps text typed during a save when the response $response and reading the file back fails",
    async ({ responseLost }) => {
      const backend = createBackend();
      const { api, pending, network } = failableSaves(backend);
      const { openDoc } = await editNotesReadme(api);

      // The text typed during the save returns to what was there before it, which
      // still differs from the file once the write lands.
      await type("First. ");
      await button("Save").click();
      await expect.poll(() => pending.length).toBe(1);
      await type("{Backspace}".repeat("First. ".length));
      openDoc("notes", "inbox.md");
      network.responsesLost = responseLost;
      network.readsFail = true;
      pending[0]!.resolve();

      await expect.element(button("Save")).toBeEnabled();
      await expect.element(page.getByText(unsavedNotice)).toBeVisible();
      expect(editorText()).toBe("Notes body.");
      expect(await readText(backend, "notes", "README.md")).toBe("First. Notes body.");

      network.responsesLost = false;
      network.readsFail = false;
      await button("Save").click();
      await expect.poll(() => pending.length).toBe(2);
      pending[1]!.resolve();
      if (responseLost) {
        await expect.element(page.getByText(refusedSave)).toBeVisible();
        expect(editorText()).toBe("Notes body.");
        expect(await readText(backend, "notes", "README.md")).toBe("First. Notes body.");
        return;
      }
      await expect.element(page.getByText("Inbox body.")).toBeVisible();
      expect(await readText(backend, "notes", "README.md")).toBe("Notes body.");
    },
  );

  it("shows the file's real text when an edit with an unknown save outcome is cancelled", async () => {
    const { api, pending, network } = failableSaves(createBackend());
    await editNotesReadme(api);

    await type("First. ");
    await button("Save").click();
    await expect.poll(() => pending.length).toBe(1);
    network.responsesLost = true;
    network.readsFail = true;
    pending[0]!.resolve();
    await expect.element(button("Cancel")).toBeEnabled();
    network.readsFail = false;
    await button("Cancel").click();

    await expect.element(page.getByText("First. Notes body.")).toBeVisible();
    await expect.element(button("Edit")).toBeEnabled();
  });

  it("shows the unsaved notice exactly while a navigation is held", async () => {
    const { api, pending } = holdWrites(createBackend());
    const { openDoc } = await editNotesReadme(api);

    await type("First. ");
    openDoc("notes", "inbox.md");
    await expect.element(page.getByText(unsavedNotice)).toBeVisible();
    await button("Save").click();
    await expect.poll(() => pending.length).toBe(1);
    pending[0]!.reject(Object.assign(new Error("disk full"), { status: 500, code: "write_failed" }));
    await expect.element(button("Save")).toBeEnabled();
    expect(page.getByText(unsavedNotice).elements()).toHaveLength(1);

    openDoc("notes", "README.md");
    await expect.element(page.getByText(unsavedNotice)).not.toBeInTheDocument();
    expect(editorText()).toBe("First. Notes body.");
  });

  it.each([
    { action: "Delete", dialogName: "Delete file", files: { "inbox.md": "Inbox body." } },
    {
      action: "Rename",
      dialogName: "Rename file",
      files: { "inbox.md": "Inbox body.", "guide.md": "First. Notes body." },
    },
  ])("$action keeps its file when the held navigation finishes behind the dialog", async (testCase) => {
    const backend = createBackend();
    const { api, pending } = holdWrites(backend);
    await editNotesReadme(api);

    await type("First. ");
    await button("Save").click();
    await expect.poll(() => pending.length).toBe(1);
    await switchToEngineering();
    await expect.poll(shownPath).toBe("Notes / README.md *");
    await button("File actions").click();
    await page.getByRole("menuitem", { name: `${testCase.action}…` }).click();
    const dialog = page.getByRole("dialog", { name: testCase.dialogName });
    await expect.element(dialog).toBeVisible();
    pending[0]!.resolve();
    await expect.poll(shownPath).toBe("README.md");
    const dialogText = dialog.element().textContent;

    if (testCase.action === "Rename") await dialog.getByRole("textbox").fill("guide.md");
    await dialog.getByRole("button", { name: testCase.action }).click();

    await expect.element(dialog).not.toBeInTheDocument();
    expect(await markdownFiles(backend, "notes")).toEqual(testCase.files);
    expect(await markdownFiles(backend, "engineering")).toEqual({ "README.md": "Engineering body." });
    if (testCase.action === "Delete") expect(dialogText).toContain("Delete Notes / README.md?");
  });

  it("closes the file menu when a held navigation changes the file beside it", async () => {
    const { api, pending } = holdWrites(createBackend());
    await editNotesReadme(api);

    await type("First. ");
    await button("Save").click();
    await expect.poll(() => pending.length).toBe(1);
    await switchToEngineering();
    await expect.poll(shownPath).toBe("Notes / README.md *");
    await button("File actions").click();
    await expect.element(page.getByRole("menu", { name: "File actions" })).toBeVisible();
    pending[0]!.resolve();

    await expect.element(page.getByText("Engineering body.")).toBeVisible();
    expect(page.getByRole("menu", { name: "File actions" }).elements()).toHaveLength(0);
  });

  it("refuses an inline rename of the draft's file after going back to another document", async () => {
    const backend = createBackend();
    const { openDoc } = await openNotesReadme(backend);
    // The tree keeps the row selected after Back, so renaming it does not reopen the file.
    await page.getByRole("treeitem", { name: "inbox.md" }).click();
    await expect.element(page.getByText("Inbox body.")).toBeVisible();
    await button("Edit").click();
    await expect.poll(editorText).toBe("Inbox body.");
    await type("First. ");
    openDoc("notes", "README.md");
    await expect.element(page.getByText(unsavedNotice)).toBeVisible();

    await page.getByRole("treeitem", { name: "inbox.md" }).click({ button: "right" });
    await page.getByRole("menuitem", { name: /Rename/ }).click();
    const treeFocus = () => document.querySelector(".folder-tree")?.shadowRoot?.activeElement;
    await expect.poll(() => treeFocus()?.tagName).toBe("INPUT");
    (treeFocus() as HTMLInputElement).select();
    await userEvent.keyboard("guide.md{Enter}");

    await expect.element(page.getByText(/^Save or cancel the open edit before renaming\./)).toBeVisible();
    await button("Save").click();
    await expect.element(page.getByText("Notes body.")).toBeVisible();
    expect(await markdownFiles(backend, "notes")).toEqual({
      "README.md": "Notes body.",
      "inbox.md": "First. Inbox body.",
    });
  });

  it("allows removing the other folder while a draft is held, and keeps the draft", async () => {
    const backend = createBackend();
    await editNotesReadme(backend);

    await type("First. ");
    await switchToEngineering();
    await expect.poll(shownPath).toBe("Notes / README.md *");
    await button("Remove Engineering").click();
    await page.getByRole("dialog", { name: "Remove folder" }).getByRole("button", { name: "Remove" }).click();

    await expect.poll(shownPath).toBe("README.md *");
    expect(editorText()).toBe("First. Notes body.");
    expect((await backend.listFolders()).map((folder) => folder.id)).toEqual(["notes"]);
  });
});
