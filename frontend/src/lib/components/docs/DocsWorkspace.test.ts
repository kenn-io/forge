import { EditorView } from "@codemirror/view";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { afterEach, beforeEach, describe, expect, test, vi } from "vite-plus/test";
import { Effect } from "effect";
import { makeAppRuntime } from "../../app/runtime";
import { discardDocsDraft, readDocsDraft, writeDocsDraft } from "../../stores/docs-drafts.svelte.js";
import { dismissFlash, getFlashes } from "../../stores/flash.svelte.js";
import DocsWorkspace from "./DocsWorkspaceTestHarness.svelte";
import { createMockDocsBackend } from "./docsTestBackend";
import { renderDocsMarkdown } from "../../api/docs/markdown";
import { defaultDocsRoute, docsHref, type DocsRoute } from "../../api/docs/route";

const kataRoster = vi.hoisted(() => ({ fetch: vi.fn() }));

vi.mock("../../api/kata/integration.js", () => ({
  fetchKataDaemons: kataRoster.fetch,
  searchKataReferences: vi.fn(async () => []),
}));

vi.mock("../../api/docs/markdown", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/docs/markdown")>();
  return { ...actual, renderDocsMarkdown: vi.fn(actual.renderDocsMarkdown) };
});

beforeEach(() => {
  kataRoster.fetch.mockResolvedValue([
    { id: "home", url: "http://kata.test", default: true, auth: "none", health: "connected" },
    { id: "work", url: "http://work.kata.test", default: false, auth: "none", health: "connected" },
  ]);
});

afterEach(() => {
  cleanup();
  // The anchor-from-hash tests set a hash; clear it so it can't leak into
  // tests that assume a bare URL. Assigning location.hash would queue a
  // popstate that lands in the next test.
  if (typeof window !== "undefined") window.history.replaceState(null, "", window.location.pathname);
});

async function editNote() {
  await fireEvent.click(screen.getByRole("button", { name: "Edit" }));
  const save = await screen.findByRole("button", { name: "Save" });
  const content = await waitFor(() => {
    const element = document.querySelector<HTMLElement>(".cm-content");
    expect(element).toBeTruthy();
    return element!;
  });
  EditorView.findFromDOM(content)!.dispatch({ changes: { from: 0, insert: "Edited.\n" } });
  await waitFor(() => expect(save.hasAttribute("disabled")).toBe(false));
  return save;
}

function renderWorkspace(overrides: Partial<DocsRoute> = {}) {
  const route: DocsRoute = { ...defaultDocsRoute, ...overrides };
  const onRouteChange = vi.fn();
  const api = createMockDocsBackend();
  const result = render(DocsWorkspace, { props: { route, onRouteChange, api } });
  return { ...result, onRouteChange, api };
}

async function openFolderMenu() {
  const trigger = await waitFor(() => {
    const control = screen.getByRole("combobox", { name: /^Switch folder:/ });
    if (control.hasAttribute("disabled")) throw new Error("folder selector still disabled");
    return control;
  });
  await fireEvent.click(trigger);
  return screen.getByRole("listbox");
}

// jsdom has no scrollIntoView; record what each call would scroll to.
function captureScrolls<T>(read: (element: HTMLElement) => T) {
  const proto = window.HTMLElement.prototype as { scrollIntoView?: () => void };
  const original = proto.scrollIntoView;
  const originalURL = window.location.href;
  const scrolled: T[] = [];
  proto.scrollIntoView = function (this: HTMLElement) {
    scrolled.push(read(this));
  };
  const restore = () => {
    window.history.replaceState(null, "", originalURL);
    if (original) proto.scrollIntoView = original;
    else delete proto.scrollIntoView;
  };
  return { scrolled, restore };
}

function sharedHeadingBackend() {
  return createMockDocsBackend({
    folders: [
      {
        meta: { id: "notes", name: "Notes", path: "/notes" },
        files: {
          "one.md": "# One\n\n## Architecture\n\nFirst.\n",
          "two.md": "# Two\n\n## Architecture\n\nSecond.\n",
        },
      },
    ],
  });
}

describe("DocsWorkspace", () => {
  test("lists folders and auto-selects the first one", async () => {
    const { onRouteChange } = renderWorkspace();
    const menu = await openFolderMenu();
    expect(within(menu).getByRole("option", { name: "Notes" })).toBeTruthy();
    expect(within(menu).getByRole("option", { name: "Engineering" })).toBeTruthy();
    expect(onRouteChange).toHaveBeenCalledWith(
      expect.objectContaining({ mode: "docs", folder: "notes", doc: null }),
      expect.objectContaining({ replace: true }),
    );
  });

  test("replaces a stale folder route with the first available folder", async () => {
    const { onRouteChange } = renderWorkspace({ folder: "missing", doc: "README.md" });

    await waitFor(() => {
      expect(onRouteChange).toHaveBeenCalledWith({ mode: "docs", folder: "notes", doc: null }, { replace: true });
    });
  });

  test("clears a stale folder route when no folders remain", async () => {
    const route: DocsRoute = { mode: "docs", folder: "missing", doc: "README.md" };
    const onRouteChange = vi.fn();
    const api = createMockDocsBackend({ folders: [] });
    render(DocsWorkspace, { props: { route, onRouteChange, api } });

    await waitFor(() => {
      expect(onRouteChange).toHaveBeenCalledWith({ mode: "docs", folder: null, doc: null }, { replace: true });
    });
  });

  // Tree DOM and filename search are now owned by FolderTree (a thin
  // bridge to @pierre/trees). Those interactions are tested at the
  // unit level (flattenTreePaths) and rely on the library for the
  // DOM; jsdom can't drive its virtualization + DnD reliably. The
  // wrapper-level tests for selection round-trips live alongside the
  // bridge module.

  test("switching folders clears the selected doc", async () => {
    const { onRouteChange } = renderWorkspace({ folder: "notes", doc: "README.md" });
    await waitFor(() => screen.getByText("Notes"));
    onRouteChange.mockClear();
    const menu = await openFolderMenu();
    await fireEvent.click(within(menu).getByRole("option", { name: "Engineering" }));
    expect(onRouteChange).toHaveBeenCalledWith({
      mode: "docs",
      folder: "engineering",
      doc: null,
    });
  });

  test("auto-opens root README.md when landing on a folder with no doc selected", async () => {
    const { onRouteChange } = renderWorkspace({ folder: "notes" });
    await waitFor(() =>
      expect(onRouteChange).toHaveBeenCalledWith(
        expect.objectContaining({ mode: "docs", folder: "notes", doc: "README.md" }),
        expect.objectContaining({ replace: true }),
      ),
    );
  });

  test("renders doc body once a doc is selected", async () => {
    renderWorkspace({ folder: "notes", doc: "README.md" });
    await waitFor(() => {
      expect(screen.getByRole("heading", { name: /Welcome to Notes/ })).toBeTruthy();
    });
  });

  test("route doc identity does not collide when folder ids contain delimiters", async () => {
    const api = createMockDocsBackend({
      folders: [
        {
          meta: { id: "a::b", name: "First", path: "/first" },
          files: { "c.md": "# First Doc\n" },
        },
        {
          meta: { id: "a", name: "Second", path: "/second" },
          files: { "b::c.md": "# Second Doc\n" },
        },
      ],
    });
    const route: DocsRoute = { mode: "docs", folder: "a::b", doc: "c.md" };
    const { rerender } = render(DocsWorkspace, {
      props: { route, onRouteChange: vi.fn(), api },
    });

    await waitFor(() => expect(screen.getByRole("heading", { name: "First Doc" })).toBeTruthy());
    await rerender({ route: { mode: "docs", folder: "a", doc: "b::c.md" }, onRouteChange: vi.fn(), api });

    await waitFor(() => expect(screen.getByRole("heading", { name: "Second Doc" })).toBeTruthy());
  });

  test("switching documents aborts the obsolete file request", async () => {
    const backend = createMockDocsBackend();
    let obsoleteSignal: AbortSignal | undefined;
    const readFile = vi.fn((folderID: string, relPath: string, signal?: AbortSignal) => {
      if (folderID === "notes") {
        obsoleteSignal = signal;
        return new Promise<Awaited<ReturnType<typeof backend.readFile>>>(() => {});
      }
      return backend.readFile(folderID, relPath);
    });
    const api = { ...backend, readFile };
    const onRouteChange = vi.fn();
    const { rerender } = render(DocsWorkspace, {
      props: {
        route: { mode: "docs", folder: "notes", doc: "README.md" },
        onRouteChange,
        api,
      },
    });
    await waitFor(() => expect(readFile).toHaveBeenCalledWith("notes", "README.md", expect.any(AbortSignal)));

    await rerender({
      route: { mode: "docs", folder: "engineering", doc: "index.md" },
      onRouteChange,
      api,
    });

    await waitFor(() => expect(obsoleteSignal?.aborted).toBe(true));
    await waitFor(() => expect(screen.getByRole("heading", { name: "Engineering Wiki" })).toBeTruthy());
  });

  test("warns when the active folder daemon binding is stale", async () => {
    const api = createMockDocsBackend({
      folders: [
        {
          meta: { id: "archive", name: "Archive", path: "/archive", daemon: "gone" },
          files: { "README.md": "# Archive\n" },
        },
      ],
    });

    render(DocsWorkspace, {
      props: {
        route: { mode: "docs", folder: "archive", doc: "README.md" },
        onRouteChange: vi.fn(),
        api,
      },
    });

    await waitFor(() => screen.getByRole("heading", { name: "Archive" }));
    const warning = screen.getByRole("status");
    expect(warning.textContent).toContain("gone");
    expect(warning.textContent).toContain("cannot be opened");
  });

  test("does not warn before the daemon roster has resolved", async () => {
    kataRoster.fetch.mockReturnValueOnce(new Promise(() => {}));
    const api = createMockDocsBackend({
      folders: [
        {
          meta: { id: "notes", name: "Notes", path: "/notes", daemon: "work" },
          files: { "README.md": "# Notes\n" },
        },
      ],
    });

    render(DocsWorkspace, {
      props: {
        route: { mode: "docs", folder: "notes", doc: "README.md" },
        onRouteChange: vi.fn(),
        api,
      },
    });

    await waitFor(() => screen.getByRole("heading", { name: "Notes" }));
    expect(screen.queryByRole("status")).toBeNull();
  });

  test("opens a task link clicked before the daemon roster has resolved", async () => {
    kataRoster.fetch.mockReturnValueOnce(new Promise(() => {}));
    const onOpenKataReference = vi.fn();
    const api = createMockDocsBackend({
      folders: [
        {
          meta: { id: "notes", name: "Notes", path: "/notes", daemon: "work" },
          files: { "README.md": "Open #rent\n" },
        },
      ],
    });

    render(DocsWorkspace, {
      props: {
        route: { mode: "docs", folder: "notes", doc: "README.md" },
        onRouteChange: vi.fn(),
        onOpenKataReference,
        api,
      },
    });

    await fireEvent.click(await screen.findByRole("link", { name: "#rent" }));

    expect(onOpenKataReference).toHaveBeenCalledExactlyOnceWith("rent", undefined, "work", "reference");
  });

  test("strips YAML frontmatter from the rendered output", async () => {
    renderWorkspace({ folder: "notes", doc: "README.md" });
    await waitFor(() => screen.getByRole("heading", { name: /Welcome to Notes/ }));
    expect(screen.queryByText(/title: Notes/)).toBeNull();
  });

  test("builds a heading outline from the rendered doc", async () => {
    renderWorkspace({ folder: "notes", doc: "Projects/reader.md" });
    const outline = await screen.findByRole("complementary", { name: "Document outline" });
    expect(within(outline).getByRole("button", { name: "Reader" })).toBeTruthy();
    expect(within(outline).getByRole("button", { name: "Architecture" })).toBeTruthy();
  });

  test.each([
    { hash: "#architecture", source: "## Architecture\n", id: "architecture" },
    { hash: "#Usage", source: "## Usage\n", id: "usage" },
    { hash: "#Getting%20Started", source: "## Getting Started\n", id: "getting-started" },
    { hash: "#FAQ", source: '## FAQ\n\n<h2 id="FAQ">Questions</h2>\n', id: "FAQ" },
  ])("scrolls to the heading named in the URL hash $hash", async ({ hash, source, id }) => {
    const { scrolled, restore } = captureScrolls((element) => element.id);
    try {
      window.history.replaceState(null, "", hash);
      const api = createMockDocsBackend({
        folders: [{ meta: { id: "notes", name: "Notes", path: "/notes" }, files: { "one.md": source } }],
      });
      render(DocsWorkspace, {
        props: { route: { mode: "docs", folder: "notes", doc: "one.md" }, onRouteChange: vi.fn(), api },
      });
      await waitFor(() => expect(scrolled).toContain(id));
    } finally {
      restore();
    }
  });

  test("does not re-apply a consumed hash anchor to a later document", async () => {
    const { scrolled, restore } = captureScrolls((element) => element.id);
    try {
      const api = sharedHeadingBackend();
      window.history.replaceState(null, "", "#architecture");
      const onRouteChange = vi.fn();
      const { rerender } = render(DocsWorkspace, {
        props: { route: { mode: "docs", folder: "notes", doc: "one.md" }, onRouteChange, api },
      });
      await waitFor(() => expect(screen.getByRole("heading", { name: "Architecture" })).toBeTruthy());
      await waitFor(() => expect(scrolled).toContain("architecture"));

      // Navigate to another doc that shares the heading id, the way a
      // folder switch + landing auto-open does (no explicit anchor). The
      // consumed hash anchor must not scroll the new document.
      scrolled.length = 0;
      await rerender({ route: { mode: "docs", folder: "notes", doc: "two.md" }, onRouteChange, api });
      await waitFor(() => expect(screen.getByRole("heading", { name: "Two", level: 1 })).toBeTruthy());
      await new Promise((resolve) => setTimeout(resolve, 0));
      expect(scrolled).not.toContain("architecture");
    } finally {
      restore();
    }
  });

  test("scrolls to the section again after going Back to its document", async () => {
    const { scrolled, restore } = captureScrolls(
      (element) => element.closest(".doc-markdown")?.querySelector("h1")?.textContent,
    );
    try {
      const api = sharedHeadingBackend();
      const onRouteChange = vi.fn();
      const { rerender } = render(DocsWorkspace, {
        props: { route: { mode: "docs", folder: "notes", doc: "two.md" }, onRouteChange, api },
      });
      await screen.findByRole("heading", { name: "Two" });

      // The router's popstate listener updates the route before the view's runs.
      window.history.replaceState(null, "", "/docs?folder=notes&doc=one.md#architecture");
      const back = rerender({ route: { mode: "docs", folder: "notes", doc: "one.md" }, onRouteChange, api });
      window.dispatchEvent(new PopStateEvent("popstate"));
      await back;

      await waitFor(() => expect(scrolled).toEqual(["One"]));
    } finally {
      restore();
    }
  });

  test("does not carry the section of a document that failed to load to another folder", async () => {
    const { scrolled, restore } = captureScrolls((element) => element.id);
    try {
      const api = createMockDocsBackend({
        folders: [
          { meta: { id: "notes", name: "Notes", path: "/notes" }, files: { "one.md": "# One\n" } },
          { meta: { id: "other", name: "Other", path: "/other" }, files: { "README.md": "# Other\n\n## Usage\n" } },
        ],
      });
      const onRouteChange = vi.fn();
      const { rerender } = render(DocsWorkspace, {
        props: { route: { mode: "docs", folder: "notes", doc: "one.md" }, onRouteChange, api },
      });
      await screen.findByRole("heading", { name: "One" });

      // Back to a document that has since been deleted.
      window.history.replaceState(null, "", "/docs?folder=notes&doc=gone.md#usage");
      const back = rerender({ route: { mode: "docs", folder: "notes", doc: "gone.md" }, onRouteChange, api });
      window.dispatchEvent(new PopStateEvent("popstate"));
      await back;
      await screen.findByText("file not found: gone.md");

      await rerender({ route: { mode: "docs", folder: "other", doc: "README.md" }, onRouteChange, api });
      await screen.findByRole("heading", { name: "Usage" });
      await new Promise((resolve) => setTimeout(resolve, 0));
      expect(scrolled).not.toContain("usage");
    } finally {
      restore();
    }
  });

  test.each([
    {
      name: "same-page link",
      href: "#usage",
      role: "link",
      target: "Jump",
      url: "one.md#usage",
      options: { replace: true },
    },
    {
      name: "cross-document link",
      href: "two.md#usage",
      role: "link",
      target: "Jump",
      url: "two.md#usage",
      options: undefined,
    },
    {
      name: "outline entry",
      href: "#usage",
      role: "button",
      target: "Install",
      url: "one.md#install",
      options: { replace: true },
    },
  ])("keeps the section of a $name in the address", async ({ href, role, target, url, options }) => {
    const api = createMockDocsBackend({
      folders: [
        {
          meta: { id: "notes", name: "Notes", path: "/notes" },
          files: { "one.md": `[Jump](${href})\n\n## Usage\n\n## Install\n`, "two.md": "## Usage\n" },
        },
      ],
    });
    const onRouteChange = vi.fn();
    render(DocsWorkspace, {
      props: { route: { mode: "docs", folder: "notes", doc: "one.md" }, onRouteChange, api },
    });
    await fireEvent.click(await screen.findByRole(role, { name: target }));
    expect(onRouteChange).toHaveBeenCalledTimes(1);
    const [next, changeOptions] = onRouteChange.mock.calls[0] as [DocsRoute, { replace?: boolean }?];
    expect(docsHref(next)).toBe(`/docs?folder=notes&doc=${url}`);
    expect(changeOptions).toEqual(options);
  });

  test.each([
    { name: "section link", role: "link", target: "Jump" },
    { name: "outline entry", role: "button", target: "Install" },
  ])("does not render the document again after a $name changes the address", async ({ role, target }) => {
    const api = createMockDocsBackend({
      folders: [
        {
          meta: { id: "notes", name: "Notes", path: "/notes" },
          files: { "one.md": "[Jump](#usage)\n\n## Usage\n\n## Install\n" },
        },
      ],
    });
    const onRouteChange = vi.fn();
    const { rerender } = render(DocsWorkspace, {
      props: { route: { mode: "docs", folder: "notes", doc: "one.md" }, onRouteChange, api },
    });
    const control = await screen.findByRole(role, { name: target });
    await new Promise((resolve) => setTimeout(resolve, 0));
    vi.mocked(renderDocsMarkdown).mockClear();

    await fireEvent.click(control);
    const [next] = onRouteChange.mock.calls[0] as [DocsRoute];
    await rerender({ route: next, onRouteChange, api });

    expect(renderDocsMarkdown).not.toHaveBeenCalled();
  });

  test("clicking a wikilink emits a route change to the resolved doc", async () => {
    const { onRouteChange } = renderWorkspace({ folder: "notes", doc: "README.md" });
    await waitFor(() => screen.getByRole("heading", { name: /Welcome to Notes/ }));
    onRouteChange.mockClear();
    const wikilink = screen.getAllByRole("link").find((el) => el.getAttribute("data-wikilink") === "resolved");
    expect(wikilink).toBeTruthy();
    await fireEvent.click(wikilink!);
    expect(onRouteChange).toHaveBeenCalledWith(
      expect.objectContaining({ mode: "docs", doc: expect.stringMatching(/\.md$/) }),
    );
  });

  test("relative image src is rewritten to the blob URL", async () => {
    renderWorkspace({ folder: "notes", doc: "Projects/reader.md" });
    const img = await waitFor(() => {
      const found = document.querySelector("img[alt='logo']");
      if (!found) throw new Error("logo image not yet rendered");
      return found;
    });
    expect(img.getAttribute("src") ?? "").toMatch(/^data:image\/png/);
  });

  test("clicking Edit swaps the viewer for the editor toolbar", async () => {
    renderWorkspace({ folder: "notes", doc: "README.md" });
    await waitFor(() => expect(screen.getByRole("heading", { name: /Welcome to Notes/ })).toBeTruthy());
    await fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    expect(await screen.findByRole("button", { name: "Cancel" })).toBeTruthy();
    expect(screen.getByRole("button", { name: /Save/i })).toBeTruthy();
    // The rendered heading should be gone — we're now in the editor.
    expect(screen.queryByRole("heading", { name: /Welcome to Notes/ })).toBeNull();
  });

  test("Cancel restores the viewer when the draft is untouched", async () => {
    renderWorkspace({ folder: "notes", doc: "README.md" });
    await waitFor(() => expect(screen.getByRole("heading", { name: /Welcome to Notes/ })).toBeTruthy());
    await fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    await fireEvent.click(await screen.findByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("button", { name: "Edit" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: /Welcome to Notes/ })).toBeTruthy();
  });

  test("edit is disabled with a reason until the note reads as UTF-8", async () => {
    const backend = createMockDocsBackend();
    const reason = "This file isn't UTF-8. Convert it to UTF-8, then reload to edit.";
    let file = { content: "# J\uFFFDrg", digest: "latin-1", valid_utf8: false };
    const api = { ...backend, readFile: vi.fn(async () => file) };
    const route: DocsRoute = { mode: "docs", folder: "notes", doc: "README.md" };
    const { rerender } = render(DocsWorkspace, { props: { route, onRouteChange: vi.fn(), api } });
    await waitFor(() => expect(screen.getByRole("heading", { name: "J\uFFFDrg" })).toBeTruthy());
    expect(screen.getByRole("button", { name: "Edit" }).hasAttribute("disabled")).toBe(true);
    expect(screen.getByText(reason)).toBeTruthy();
    // A UTF-8 note may hold a literal replacement character.
    file = { content: "# Jörg \uFFFD", digest: "utf-8", valid_utf8: true };
    await rerender({ route: { ...route, doc: "projects.md" } });
    await waitFor(() => expect(screen.getByRole("heading", { name: "Jörg \uFFFD" })).toBeTruthy());
    expect(screen.getByRole("button", { name: "Edit" }).hasAttribute("disabled")).toBe(false);
    expect(screen.queryByText(reason)).toBeNull();
  });

  test("finishes saving when the write response is lost but the document read confirms the content", async () => {
    const backend = createMockDocsBackend();
    const writeFile = vi.fn(async (...args: Parameters<typeof backend.writeFile>) => {
      await backend.writeFile(...args);
      throw new Error("response lost after commit");
    });
    const api = { ...backend, writeFile };
    render(DocsWorkspace, {
      props: {
        route: { mode: "docs", folder: "notes", doc: "README.md" },
        onRouteChange: vi.fn(),
        api,
      },
    });
    await screen.findByRole("heading", { name: /Welcome to Notes/ });

    await fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    await fireEvent.click(await screen.findByRole("button", { name: "Save" }));

    await waitFor(() => expect(screen.getByRole("button", { name: "Edit" })).toBeTruthy());
  });

  test("keeps the draft open when a lost save response is followed by a read that isn't UTF-8", async () => {
    const backend = createMockDocsBackend();
    let submitted: string | null = null;
    const writeFile = vi.fn(async (_folderID: string, _path: string, content: string) => {
      submitted = content;
      throw new Error("response lost");
    });
    const readFile = vi.fn(async (folderID: string, path: string, signal?: AbortSignal) =>
      submitted === null
        ? backend.readFile(folderID, path, signal)
        : { content: submitted, digest: "latin-1", valid_utf8: false },
    );
    render(DocsWorkspace, {
      props: {
        route: { mode: "docs", folder: "notes", doc: "README.md" },
        onRouteChange: vi.fn(),
        api: { ...backend, writeFile, readFile },
      },
    });
    await screen.findByRole("heading", { name: /Welcome to Notes/ });

    await fireEvent.click(await editNote());

    // The button reads "Saving…" until the save settles.
    expect(await screen.findByRole("button", { name: "Save" })).toBeTruthy();
    expect(submitted).toContain("Edited.");
    expect(document.querySelector(".cm-content")?.textContent).toContain("Edited.");
  });

  test("Add folder action opens the AddFolderDialog", async () => {
    renderWorkspace();
    await fireEvent.click(await screen.findByRole("button", { name: /Add folder/ }));
    await waitFor(() => screen.getByRole("dialog", { name: "Add folder" }));
  });

  test("treats a created file as committed when its response is lost but the tree confirms it", async () => {
    const backend = createMockDocsBackend();
    const createFile = vi.fn(async (folderID: string, path: string, content?: string, signal?: AbortSignal) => {
      await backend.createFile(folderID, path, content, signal);
      throw new Error("response lost after commit");
    });
    const tree = vi.fn(backend.tree);
    const api = { ...backend, createFile, tree };
    const onRouteChange = vi.fn();
    render(DocsWorkspace, {
      props: { route: { mode: "docs", folder: "notes", doc: null }, onRouteChange, api },
    });
    await screen.findByRole("button", { name: "New file" });
    const initialTreeCalls = tree.mock.calls.length;

    await fireEvent.click(screen.getByRole("button", { name: "New file" }));
    const dialog = await screen.findByRole("dialog", { name: "New file" });
    await fireEvent.input(within(dialog).getByRole("textbox", { name: "Filename" }), {
      target: { value: "Recovered" },
    });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Create" }));

    await waitFor(() =>
      expect(onRouteChange).toHaveBeenCalledWith({ mode: "docs", folder: "notes", doc: "Recovered.md" }),
    );
    expect(tree.mock.calls.length).toBeGreaterThan(initialTreeCalls);
  });

  test("refreshes a replacement workspace without calling the departed mutation presenter", async () => {
    const backend = createMockDocsBackend();
    const createStarted = Promise.withResolvers<void>();
    const releaseCreate = Promise.withResolvers<void>();
    const createFile = vi.fn(async (folderID: string, path: string, content?: string, signal?: AbortSignal) => {
      createStarted.resolve();
      await releaseCreate.promise;
      return backend.createFile(folderID, path, content, signal);
    });
    const tree = vi.fn(backend.tree);
    const api = { ...backend, createFile, tree };
    const runtime = makeAppRuntime();
    const departedRouteChange = vi.fn();
    try {
      const departed = render(DocsWorkspace, {
        props: {
          route: { mode: "docs", folder: "notes", doc: null },
          onRouteChange: departedRouteChange,
          api,
          runtime,
        },
      });
      await screen.findByRole("button", { name: "New file" });
      departedRouteChange.mockClear();
      await fireEvent.click(screen.getByRole("button", { name: "New file" }));
      const dialog = await screen.findByRole("dialog", { name: "New file" });
      await fireEvent.input(within(dialog).getByRole("textbox", { name: "Filename" }), {
        target: { value: "Replacement" },
      });
      await fireEvent.click(within(dialog).getByRole("button", { name: "Create" }));
      await createStarted.promise;

      departed.unmount();
      render(DocsWorkspace, {
        props: {
          route: { mode: "docs", folder: "notes", doc: null },
          onRouteChange: vi.fn(),
          api,
          runtime,
        },
      });
      await screen.findByRole("button", { name: "New file" });
      const replacementTreeCalls = tree.mock.calls.length;

      releaseCreate.resolve();

      await waitFor(() => expect(tree.mock.calls.length).toBeGreaterThan(replacementTreeCalls));
      expect(departedRouteChange).not.toHaveBeenCalled();
    } finally {
      releaseCreate.resolve();
      await Effect.runPromise(runtime.disposeEffect);
    }
  });

  test.each([
    { open: ["New file"], dialog: "New file", submit: "Create", request: "createFile", input: "draft" },
    { open: ["File actions", "Rename…"], dialog: "Rename file", submit: "Rename", request: "renameFile", input: "new" },
    { open: ["File actions", "Delete…"], dialog: "Delete file", submit: "Delete", request: "deleteFile" },
    { open: ["Rename Notes"], dialog: "Rename folder", submit: "Rename", request: "renameFolder", input: "New" },
    { open: ["Remove Notes"], dialog: "Remove folder", submit: "Remove", request: "removeFolder" },
  ])("$dialog ignores Escape while it saves", async ({ open, dialog: name, submit, request, input }) => {
    const held = Promise.withResolvers<never>();
    const api = { ...createMockDocsBackend(), [request]: () => held.promise };
    const route: DocsRoute = { mode: "docs", folder: "notes", doc: "README.md" };
    render(DocsWorkspace, { props: { route, onRouteChange: vi.fn(), api } });
    await screen.findByRole("button", { name: "Edit" });
    for (const label of open) {
      await fireEvent.click(await screen.findByRole(label.endsWith("…") ? "menuitem" : "button", { name: label }));
    }
    const dialog = within(await screen.findByRole("dialog", { name }));
    if (input) await fireEvent.input(dialog.getByRole("textbox"), { target: { value: input } });
    await fireEvent.click(dialog.getByRole("button", { name: submit }));
    await waitFor(() => {
      const cancel = dialog.getByRole<HTMLButtonElement>("button", { name: "Cancel" });
      expect(cancel.disabled || cancel.ariaDisabled === "true").toBe(true);
    });

    await fireEvent.keyDown(document.body, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name })).not.toBeNull();
  });

  describe("note drafts when storage is full", () => {
    const draft = { text: "unsaved", digest: "original" };
    function rejectWrite(): never {
      throw new DOMException("Storage full", "QuotaExceededError");
    }

    beforeEach(() => {
      for (const flash of getFlashes()) dismissFlash(flash.id);
    });

    afterEach(() => {
      vi.restoreAllMocks();
      discardDocsDraft("notes", "README.md");
      discardDocsDraft("notes", "new.md");
      for (const flash of getFlashes()) dismissFlash(flash.id);
    });

    test("a deleted note with a canceled edit does not block reload", async () => {
      vi.spyOn(Storage.prototype, "setItem").mockImplementation(rejectWrite);
      const { onRouteChange } = renderWorkspace({ folder: "notes", doc: "README.md" });
      await screen.findByRole("button", { name: "Edit" });
      await editNote();
      await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
      expect(readDocsDraft("notes", "README.md")?.text).toContain("Edited.");
      await fireEvent.click(screen.getByRole("button", { name: "File actions" }));
      await fireEvent.click(await screen.findByRole("menuitem", { name: "Delete…" }));
      const dialog = within(await screen.findByRole("dialog", { name: "Delete file" }));
      await fireEvent.click(dialog.getByRole("button", { name: "Delete" }));
      await waitFor(() =>
        expect(onRouteChange.mock.calls[0]?.[0]).toEqual({ mode: "docs", folder: "notes", doc: null }),
      );
      expect(window.dispatchEvent(new Event("beforeunload", { cancelable: true }))).toBe(true);
    });

    async function renameNote(retry = false) {
      const { api, onRouteChange, rerender } = renderWorkspace({ folder: "notes", doc: "README.md" });
      await fireEvent.click(await screen.findByRole("button", { name: "File actions" }));
      await fireEvent.click(await screen.findByRole("menuitem", { name: "Rename…" }));
      const dialog = within(await screen.findByRole("dialog", { name: "Rename file" }));
      await fireEvent.input(dialog.getByRole("textbox"), { target: { value: "new.md" } });
      const rename = dialog.getByRole("button", { name: "Rename" });
      if (retry) {
        const failure = Object.assign(new Error("tree failed"), { status: 500, code: "read_failed" });
        vi.spyOn(api, "tree").mockRejectedValueOnce(failure);
        await fireEvent.click(rename);
        await waitFor(() => expect(getFlashes().some((flash) => flash.tone === "danger")).toBe(true));
      }
      await fireEvent.click(rename);
      await waitFor(() => expect(onRouteChange).toHaveBeenCalled());
      await rerender({ route: onRouteChange.mock.calls[0]![0] });
    }

    test("warns once when retrying a rename after the file list failed to refresh", async () => {
      vi.spyOn(Storage.prototype, "setItem").mockImplementation(rejectWrite);
      writeDocsDraft("notes", "README.md", draft);
      await renameNote(true);
      expect(getFlashes().filter((flash) => flash.tone === "warning")).toHaveLength(1);
    });

    test("explains once how to recover a draft that stayed under the old name", async () => {
      writeDocsDraft("notes", "README.md", draft);
      vi.spyOn(Storage.prototype, "setItem").mockImplementation(rejectWrite);
      await renameNote();
      expect(readDocsDraft("notes", "README.md")).toEqual(draft);
      expect(getFlashes().map((flash) => flash.message)).toEqual([
        "Your draft stayed under README.md. Rename new.md back to README.md to edit it.",
      ]);
    });

    test("warns when the renamed draft lasts only in this tab", async () => {
      vi.spyOn(Storage.prototype, "setItem").mockImplementation(rejectWrite);
      writeDocsDraft("notes", "README.md", draft);
      await renameNote();
      expect(readDocsDraft("notes", "new.md")).toEqual(draft);
      expect(readDocsDraft("notes", "README.md")).toBeUndefined();
      expect(getFlashes().map((flash) => flash.message)).toEqual([
        "Your draft for new.md is only in this tab. Save it before closing or reloading.",
      ]);
    });
  });

  test("renaming the active folder updates the selector", async () => {
    const backend = createMockDocsBackend();
    const renameFolder = vi.fn((id: string, name: string, signal?: AbortSignal) =>
      backend.renameFolder(id, name, signal),
    );
    const api = { ...backend, renameFolder };
    const route: DocsRoute = { mode: "docs", folder: "notes", doc: null };
    render(DocsWorkspace, { props: { route, onRouteChange: vi.fn(), api } });
    await fireEvent.click(await screen.findByRole("button", { name: "Rename Notes" }));
    const dialog = await waitFor(() => screen.getByRole("dialog", { name: "Rename folder" }));
    const input = within(dialog).getByRole("textbox") as HTMLInputElement;
    await fireEvent.input(input, { target: { value: "Personal Notes" } });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Rename" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Rename folder" })).toBeNull());
    expect(renameFolder).toHaveBeenCalledWith("notes", "Personal Notes", expect.any(AbortSignal));
    expect(screen.getByRole("combobox", { name: "Switch folder: Personal Notes" })).toBeTruthy();
  });

  test("removing the active folder switches to the remaining one", async () => {
    const { onRouteChange } = renderWorkspace({ folder: "notes" });
    await screen.findByRole("combobox", { name: "Switch folder: Notes" });
    onRouteChange.mockClear();
    await fireEvent.click(screen.getByRole("button", { name: "Remove Notes" }));
    const dialog = await waitFor(() => screen.getByRole("dialog", { name: "Remove folder" }));
    await fireEvent.click(within(dialog).getByRole("button", { name: "Remove" }));
    await waitFor(() =>
      expect(onRouteChange).toHaveBeenCalledWith({
        mode: "docs",
        folder: "engineering",
        doc: null,
      }),
    );
  });

  test("publish button is hidden for non-git folders", async () => {
    const api = createMockDocsBackend({
      folders: [{ meta: { id: "x", name: "X", path: "/x" }, files: { "README.md": "# x" } }],
    });
    const route: DocsRoute = { mode: "docs", folder: "x", doc: null };
    const { queryByRole } = render(DocsWorkspace, {
      props: { route, onRouteChange: vi.fn(), api },
    });
    await waitFor(() => expect(queryByRole("button", { name: /publish/i })).toBeNull());
  });

  test("unsafe git config keeps the publish action and surfaces the safety error", async () => {
    const backend = createMockDocsBackend({
      folders: [{ meta: { id: "x", name: "X", path: "/x" }, files: { "README.md": "# x" } }],
    });
    const unsafeError = () => {
      const err = new Error("docs publish refuses repositories with command-bearing git config") as Error & {
        status?: number;
        code?: string;
      };
      err.status = 400;
      err.code = "unsafe_git_config";
      return err;
    };
    const api = {
      ...backend,
      gitStatus: async () => {
        throw unsafeError();
      },
      gitChanges: async () => {
        throw unsafeError();
      },
    };
    const route: DocsRoute = { mode: "docs", folder: "x", doc: null };
    const { findByRole } = render(DocsWorkspace, {
      props: { route, onRouteChange: vi.fn(), api },
    });
    const button = await findByRole("button", { name: /publish/i });
    await fireEvent.click(button);
    const dialog = await findByRole("dialog", { name: /commit & push docs/i });
    await waitFor(() => expect(within(dialog).getByText(/command-bearing config or attributes/i)).toBeTruthy());
  });

  test("pull button is hidden for non-git folders", async () => {
    const api = createMockDocsBackend({
      folders: [{ meta: { id: "x", name: "X", path: "/x" }, files: { "README.md": "# x" } }],
    });
    const route: DocsRoute = { mode: "docs", folder: "x", doc: null };
    const { queryByRole } = render(DocsWorkspace, {
      props: { route, onRouteChange: vi.fn(), api },
    });
    await waitFor(() => expect(queryByRole("button", { name: "Pull from git" })).toBeNull());
  });

  test("pull reports the commit and refreshes tree, git status, and the open doc", async () => {
    const backend = createMockDocsBackend({
      folders: [
        {
          meta: { id: "x", name: "X", path: "/x" },
          files: { "README.md": "# x" },
          git: { "README.md": "modified" },
        },
      ],
    });
    const tree = vi.fn(backend.tree);
    const gitStatus = vi.fn(backend.gitStatus);
    const readFile = vi.fn(backend.readFile);
    const gitPull = vi.fn(async () => ({
      branch: "main",
      upstream: "origin/main",
      up_to_date: false,
      commit: "abcdef1234567890abcdef1234567890abcdef12",
      short_commit: "abcdef1",
    }));
    const api = { ...backend, tree, gitStatus, readFile, gitPull };
    const route: DocsRoute = { mode: "docs", folder: "x", doc: "README.md" };
    const { findByRole } = render(DocsWorkspace, {
      props: { route, onRouteChange: vi.fn(), api },
    });
    const button = await findByRole("button", { name: "Pull from git" });
    await waitFor(() => expect(readFile).toHaveBeenCalled());
    const treeCalls = tree.mock.calls.length;
    const statusCalls = gitStatus.mock.calls.length;
    const readCalls = readFile.mock.calls.length;
    await fireEvent.click(button);
    await waitFor(() => expect(screen.getByRole("status").textContent).toContain("Pulled to abcdef1"));
    expect(gitPull).toHaveBeenCalledWith("x", expect.any(AbortSignal));
    expect(tree.mock.calls.length).toBeGreaterThan(treeCalls);
    expect(gitStatus.mock.calls.length).toBeGreaterThan(statusCalls);
    expect(readFile.mock.calls.length).toBeGreaterThan(readCalls);
  });

  test("keeps a confirmed pull successful when the tree refresh fails", async () => {
    const backend = createMockDocsBackend({
      folders: [
        {
          meta: { id: "x", name: "X", path: "/x" },
          files: { "README.md": "# x" },
          git: { "README.md": "modified" },
        },
      ],
    });
    let failTreeRefresh = false;
    const tree = vi.fn(async (folderID: string, signal?: AbortSignal) => {
      if (failTreeRefresh) throw new Error("tree refresh unavailable");
      return backend.tree(folderID, signal);
    });
    const gitPull = vi.fn(async () => ({
      branch: "main",
      upstream: "origin/main",
      up_to_date: false,
      commit: "abcdef1234567890abcdef1234567890abcdef12",
      short_commit: "abcdef1",
    }));
    const api = { ...backend, tree, gitPull };
    render(DocsWorkspace, {
      props: {
        route: { mode: "docs", folder: "x", doc: "README.md" },
        onRouteChange: vi.fn(),
        api,
      },
    });
    await screen.findByRole("heading", { name: "x" });
    failTreeRefresh = true;

    await fireEvent.click(screen.getByRole("button", { name: "Pull from git" }));

    await waitFor(() => expect(screen.getByRole("status").textContent).toContain("Pulled to abcdef1"));
    expect(screen.getByRole("status").textContent).toContain("tree");
    expect(screen.getByRole("status").textContent).not.toContain("Pull failed");
  });

  test("pull reports an up-to-date repo", async () => {
    const backend = createMockDocsBackend({
      folders: [
        {
          meta: { id: "x", name: "X", path: "/x" },
          files: { "README.md": "# x" },
          git: { "README.md": "modified" },
        },
      ],
    });
    const route: DocsRoute = { mode: "docs", folder: "x", doc: null };
    const { findByRole } = render(DocsWorkspace, {
      props: { route, onRouteChange: vi.fn(), api: backend },
    });
    const button = await findByRole("button", { name: "Pull from git" });
    await fireEvent.click(button);
    await waitFor(() => expect(screen.getByRole("status").textContent).toContain("Already up to date."));
  });

  test("pull failure surfaces the error in the notice line", async () => {
    const backend = createMockDocsBackend({
      folders: [
        {
          meta: { id: "x", name: "X", path: "/x" },
          files: { "README.md": "# x" },
          git: { "README.md": "modified" },
        },
      ],
    });
    const gitPull = vi.fn(async () => {
      const err = new Error("local branch and upstream have diverged; resolve with a git client") as Error & {
        status?: number;
        code?: string;
      };
      err.status = 409;
      err.code = "diverged";
      throw err;
    });
    const api = { ...backend, gitPull };
    const route: DocsRoute = { mode: "docs", folder: "x", doc: null };
    const { findByRole } = render(DocsWorkspace, {
      props: { route, onRouteChange: vi.fn(), api },
    });
    const button = await findByRole("button", { name: "Pull from git" });
    await fireEvent.click(button);
    await waitFor(() => expect(screen.getByRole("status").textContent).toContain("diverged"));
  });

  test("retries an idempotent pull when its response is lost", async () => {
    const backend = createMockDocsBackend();
    let attempts = 0;
    const gitPull = vi.fn(async (folderID: string, signal?: AbortSignal) => {
      const result = await backend.gitPull(folderID, signal);
      attempts += 1;
      if (attempts === 1) throw new Error("response lost after pull");
      return result;
    });
    const api = { ...backend, gitPull };
    render(DocsWorkspace, {
      props: {
        route: { mode: "docs", folder: "notes", doc: "README.md" },
        onRouteChange: vi.fn(),
        api,
      },
    });
    await screen.findByRole("heading", { name: /Welcome to Notes/ });

    await fireEvent.click(screen.getByRole("button", { name: "Pull from git" }));

    await waitFor(() => expect(screen.getByRole("status").textContent).toContain("Already up to date."));
    expect(gitPull).toHaveBeenCalledTimes(2);
  });

  test("edit is disabled while a pull is in flight so a draft can't capture pre-pull content", async () => {
    const backend = createMockDocsBackend();
    let resolvePull!: (v: {
      branch: string;
      upstream: string;
      up_to_date: boolean;
      commit: string;
      short_commit: string;
    }) => void;
    const gitPull = vi.fn(
      () =>
        new Promise<{
          branch: string;
          upstream: string;
          up_to_date: boolean;
          commit: string;
          short_commit: string;
        }>((resolve) => {
          resolvePull = resolve;
        }),
    );
    const api = { ...backend, gitPull };
    const route: DocsRoute = { mode: "docs", folder: "notes", doc: "README.md" };
    render(DocsWorkspace, { props: { route, onRouteChange: vi.fn(), api } });
    await waitFor(() => expect(screen.getByRole("heading", { name: /Welcome to Notes/ })).toBeTruthy());
    const editButton = screen.getByRole("button", { name: "Edit" });
    expect(editButton.hasAttribute("disabled")).toBe(false);
    await fireEvent.click(screen.getByRole("button", { name: "Pull from git" }));
    // Opening the editor mid-pull would capture the pre-pull body and a
    // later save would overwrite the pulled content, so Edit must stay
    // unavailable until the pull settles.
    expect(editButton.hasAttribute("disabled")).toBe(true);
    await waitFor(() => expect(gitPull).toHaveBeenCalledWith("notes", expect.any(AbortSignal)));
    resolvePull({
      branch: "main",
      upstream: "origin/main",
      up_to_date: true,
      commit: "0000000000000000000000000000000000000000",
      short_commit: "0000000",
    });
    await waitFor(() => expect(screen.getByRole("status").textContent).toContain("Already up to date."));
    expect(editButton.hasAttribute("disabled")).toBe(false);
  });

  test("switching folders does not cancel an accepted pull's reconciliation", async () => {
    const backend = createMockDocsBackend();
    let releaseTree!: () => void;
    const treeGate = new Promise<void>((resolve) => {
      releaseTree = resolve;
    });
    let deferNotesTree = false;
    const tree = vi.fn(async (folderID: string) => {
      if (deferNotesTree && folderID === "notes") await treeGate;
      return backend.tree(folderID);
    });
    const gitStatus = vi.fn(backend.gitStatus);
    const readFile = vi.fn(backend.readFile);
    const gitPull = vi.fn(async () => ({
      branch: "main",
      upstream: "origin/main",
      up_to_date: true,
      commit: "0000000000000000000000000000000000000000",
      short_commit: "0000000",
    }));
    const api = { ...backend, tree, gitStatus, readFile, gitPull };
    const onRouteChange = vi.fn();
    const route: DocsRoute = { mode: "docs", folder: "notes", doc: "README.md" };
    const { rerender } = render(DocsWorkspace, { props: { route, onRouteChange, api } });
    await waitFor(() => expect(screen.getByRole("heading", { name: /Welcome to Notes/ })).toBeTruthy());
    const mountTreeCalls = tree.mock.calls.length;
    const notesStatusCalls = gitStatus.mock.calls.filter((c) => c[0] === "notes").length;
    const notesReads = readFile.mock.calls.filter((c) => c[0] === "notes").length;
    deferNotesTree = true;
    await fireEvent.click(screen.getByRole("button", { name: "Pull from git" }));
    // The pull resolved and its tree refresh is now parked on the gate.
    await waitFor(() => expect(tree.mock.calls.length).toBeGreaterThan(mountTreeCalls));
    await rerender({ route: { mode: "docs", folder: "engineering", doc: null }, onRouteChange, api });
    await waitFor(() => expect(gitStatus).toHaveBeenCalledWith("engineering", expect.any(AbortSignal)));
    releaseTree();
    await waitFor(() =>
      expect(gitStatus.mock.calls.filter((c) => c[0] === "notes").length).toBeGreaterThan(notesStatusCalls),
    );
    expect(readFile.mock.calls.filter((c) => c[0] === "notes").length).toBeGreaterThan(notesReads);
    // The old folder's pull outcome must not be announced over the new view.
    expect(screen.queryByRole("status")?.textContent ?? "").not.toContain("Already up to date.");
  });

  test("pull button is disabled while the editor is open", async () => {
    renderWorkspace({ folder: "notes", doc: "README.md" });
    await waitFor(() => expect(screen.getByRole("heading", { name: /Welcome to Notes/ })).toBeTruthy());
    const button = screen.getByRole("button", { name: "Pull from git" });
    expect(button.hasAttribute("disabled")).toBe(false);
    await fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    await screen.findByRole("button", { name: "Cancel" });
    expect(button.hasAttribute("disabled")).toBe(true);
    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(button.hasAttribute("disabled")).toBe(false));
  });

  test("publish button opens the PublishDocsDialog for a git-backed folder", async () => {
    const api = createMockDocsBackend({
      folders: [
        {
          meta: { id: "x", name: "X", path: "/x" },
          files: { "README.md": "# x" },
          git: { "README.md": "modified" },
        },
      ],
    });
    const route: DocsRoute = { mode: "docs", folder: "x", doc: null };
    const { findByRole, getByRole } = render(DocsWorkspace, {
      props: { route, onRouteChange: vi.fn(), api },
    });
    const button = await findByRole("button", { name: /publish/i });
    await fireEvent.click(button);
    await findByRole("dialog", { name: /commit & push docs/i });
    expect(getByRole("textbox", { name: /commit message/i })).toBeTruthy();
  });

  test("only turns short #tag references into Kata links for folders bound to a Kata daemon", async () => {
    const api = createMockDocsBackend({
      folders: [
        {
          meta: { id: "plain", name: "Plain", path: "/plain" },
          files: { "README.md": "# Plain\n\nKeep #todo and app/#91wk as plain text.\n" },
        },
        {
          meta: { id: "bound", name: "Bound", path: "/bound", daemon: "home" },
          files: { "README.md": "# Bound\n\nTrack #91wk and app/#91wk here.\n" },
        },
      ],
    });
    const { rerender } = render(DocsWorkspace, {
      props: { route: { mode: "docs", folder: "plain", doc: "README.md" }, onRouteChange: vi.fn(), api },
    });
    await waitFor(() => expect(screen.getByRole("heading", { name: "Plain" })).toBeTruthy());
    expect(document.querySelector(".kata-link")).toBeNull();

    await rerender({
      route: { mode: "docs", folder: "bound", doc: "README.md" },
      onRouteChange: vi.fn(),
      api,
    });
    await waitFor(() => expect(screen.getByRole("heading", { name: "Bound" })).toBeTruthy());
    const kataLinks = [...document.querySelectorAll<HTMLAnchorElement>(".kata-link")];
    expect(kataLinks.map((a) => a.textContent)).toEqual(["#91wk", "app/#91wk"]);
  });
});
