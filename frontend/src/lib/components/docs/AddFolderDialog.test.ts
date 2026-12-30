import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, describe, expect, test, vi } from "vite-plus/test";
import * as flash from "../../stores/flash.svelte.js";
import AddFolderDialogTestHarness from "./AddFolderDialogTestHarness.svelte";
import type { DocsAPI } from "../../api/docs/api";
import { createMockDocsBackend } from "./docsTestBackend";

afterEach(() => {
  cleanup();
  for (const item of flash.getFlashes()) flash.dismissFlash(item.id);
});

function renderDialog(
  opts: {
    api?: DocsAPI;
    open?: boolean;
    initialPath?: string;
    daemonRoster?: readonly string[];
  } = {},
) {
  const api = opts.api ?? createMockDocsBackend();
  const onClose = vi.fn();
  const onAdded = vi.fn();
  const props = {
    open: opts.open ?? true,
    api,
    onClose,
    onAdded,
    initialPath: opts.initialPath ?? "",
    daemonRoster: opts.daemonRoster ?? [],
  };
  const result = render(AddFolderDialogTestHarness, { props });
  return { ...result, api, onClose, onAdded, props };
}

describe("AddFolderDialog", () => {
  test("loads the browser with the synthetic home and lists subfolders", async () => {
    renderDialog();
    await waitFor(() => screen.getByText("Documents"));
    // Hidden by default
    expect(screen.queryByText(".config")).toBeNull();
    expect(screen.getByText("Notes")).toBeTruthy();
    expect(screen.getByText("Projects")).toBeTruthy();
  });

  test("toggling 'Show hidden' reveals dotted folders", async () => {
    renderDialog();
    await waitFor(() => screen.getByText("Documents"));
    const toggle = screen.getByLabelText(/Show hidden/);
    await fireEvent.click(toggle);
    expect(screen.getByText(".config")).toBeTruthy();
  });

  test("interrupts an obsolete folder browse when its initial path changes", async () => {
    const api = createMockDocsBackend();
    const originalBrowse = api.browseDirectories.bind(api);
    let firstSignal: AbortSignal | undefined;
    vi.spyOn(api, "browseDirectories").mockImplementation((path, signal) => {
      if (path !== "/first") return originalBrowse(path, signal);
      firstSignal = signal;
      return new Promise(() => {});
    });
    const rendered = renderDialog({ api, initialPath: "/first" });
    await waitFor(() => expect(api.browseDirectories).toHaveBeenCalledWith("/first", expect.any(AbortSignal)));

    await rendered.rerender({ ...rendered.props, initialPath: "/second" });

    await waitFor(() => expect(firstSignal?.aborted).toBe(true));
  });

  test("Retry lists the folder whose listing failed", async () => {
    const api = createMockDocsBackend();
    const originalBrowse = api.browseDirectories.bind(api);
    const browse = vi.spyOn(api, "browseDirectories").mockRejectedValueOnce(new Error("folder listing unavailable"));
    renderDialog({ api, initialPath: "/Users/mock" });
    await waitFor(() => screen.getByText("folder listing unavailable"));
    expect(screen.queryByText("Loading…")).toBeNull();
    browse.mockImplementation(originalBrowse);

    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));

    await waitFor(() => screen.getByText("Documents"));
    expect(browse).toHaveBeenLastCalledWith("/Users/mock", expect.any(AbortSignal));
    expect(screen.queryByText("folder listing unavailable")).toBeNull();
  });

  test("a failed first listing shows the error without rows or an empty-folder message", async () => {
    const api = createMockDocsBackend();
    vi.spyOn(api, "browseDirectories").mockRejectedValue(new Error("folder listing unavailable"));
    renderDialog({ api });
    await waitFor(() => screen.getByText("folder listing unavailable"));

    expect(screen.queryByText("No subfolders here.")).toBeNull();
    expect(screen.queryByText("Loading…")).toBeNull();
    expect(screen.getByRole("button", { name: "Use this folder" }).hasAttribute("disabled")).toBe(true);
  });

  test("a failed typed folder leaves no old rows to open or pick", async () => {
    const api = createMockDocsBackend();
    const originalBrowse = api.browseDirectories.bind(api);
    const browse = vi.spyOn(api, "browseDirectories");
    renderDialog({ api });
    await waitFor(() => screen.getByText("Documents"));
    browse.mockRejectedValueOnce(new Error("no such folder"));
    const field = screen.getByLabelText("Folder to browse") as HTMLInputElement;

    await fireEvent.input(field, { target: { value: "/Users/mock/Missing" } });
    await fireEvent.keyDown(field, { key: "Enter" });

    await waitFor(() => screen.getByText("no such folder"));
    expect(screen.queryByRole("button", { name: "Documents" })).toBeNull();
    expect(field.value).toBe("/Users/mock/Missing");
    expect(screen.getByRole("button", { name: "Use this folder" }).hasAttribute("disabled")).toBe(true);
    await fireEvent.click(screen.getByRole("button", { name: "Use this folder" }));
    expect((screen.getByPlaceholderText("~/Notes") as HTMLInputElement).value).toBe("");

    browse.mockImplementation(originalBrowse);
    await fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    await waitFor(() => expect(browse).toHaveBeenLastCalledWith("/Users/mock/Missing", expect.any(AbortSignal)));
  });

  test("a listing that finishes after the person typed keeps what they typed", async () => {
    const api = createMockDocsBackend();
    const originalBrowse = api.browseDirectories.bind(api);
    let release: (() => void) | undefined;
    vi.spyOn(api, "browseDirectories").mockImplementation(
      (path, signal) =>
        new Promise((resolve, reject) => {
          release = () => originalBrowse(path, signal).then(resolve, reject);
        }),
    );
    renderDialog({ api });
    const field = screen.getByLabelText("Folder to browse") as HTMLInputElement;
    await waitFor(() => expect(release).toBeDefined());

    await fireEvent.input(field, { target: { value: "/Users/mock/Pro" } });
    release!();

    await waitFor(() => screen.getByText("Documents"));
    expect(field.value).toBe("/Users/mock/Pro");
  });

  test("Refresh and Up don't act on the old folder while a clicked folder is loading", async () => {
    const api = createMockDocsBackend();
    const originalBrowse = api.browseDirectories.bind(api);
    const browse = vi.spyOn(api, "browseDirectories");
    renderDialog({ api });
    await waitFor(() => screen.getByText("Documents"));
    let release: (() => void) | undefined;
    browse.mockImplementation(
      (path, signal) =>
        new Promise((resolve, reject) => {
          release = () => originalBrowse(path, signal).then(resolve, reject);
        }),
    );

    await fireEvent.click(screen.getByRole("button", { name: "Documents" }));
    await waitFor(() => expect(release).toBeDefined());
    expect(browse).toHaveBeenLastCalledWith("/Users/mock/Documents", expect.any(AbortSignal));
    expect(screen.getByRole("button", { name: "Up" }).hasAttribute("disabled")).toBe(true);
    const calls = browse.mock.calls.length;
    await fireEvent.click(screen.getByRole("button", { name: "Refresh" }));

    expect(browse.mock.calls.length).toBe(calls + 1);
    expect(browse).toHaveBeenLastCalledWith("/Users/mock/Documents", expect.any(AbortSignal));
    release!();
    await waitFor(() =>
      expect((screen.getByLabelText("Folder to browse") as HTMLInputElement).value).toBe("/Users/mock/Documents"),
    );
  });

  test("opening a folder hides the previous folder's rows until its listing arrives", async () => {
    const api = createMockDocsBackend();
    const originalBrowse = api.browseDirectories.bind(api);
    const browse = vi.spyOn(api, "browseDirectories");
    renderDialog({ api });
    await waitFor(() => screen.getByText("Documents"));
    const sibling = screen
      .getAllByRole("button")
      .find(
        (b) =>
          b.textContent?.trim() !== "Documents" &&
          b.closest(".docs-folder-picker") &&
          /^(Projects|Pictures|Downloads|Notes)$/.test(b.textContent?.trim() ?? ""),
      );
    expect(sibling).toBeDefined();
    const siblingName = sibling!.textContent!.trim();
    let release: (() => void) | undefined;
    browse.mockImplementation(
      (path, signal) =>
        new Promise((resolve, reject) => {
          release = () => originalBrowse(path, signal).then(resolve, reject);
        }),
    );

    await fireEvent.click(screen.getByRole("button", { name: "Documents" }));
    await waitFor(() => expect(release).toBeDefined());

    expect(screen.queryByRole("button", { name: siblingName })).toBeNull();
    release!();
  });

  test("a path typed during the first listing can't be swapped for the folder that loads", async () => {
    const api = createMockDocsBackend();
    const originalBrowse = api.browseDirectories.bind(api);
    let release: (() => void) | undefined;
    vi.spyOn(api, "browseDirectories").mockImplementation(
      (path, signal) =>
        new Promise((resolve, reject) => {
          release = () => originalBrowse(path, signal).then(resolve, reject);
        }),
    );
    renderDialog({ api });
    const field = screen.getByLabelText("Folder to browse") as HTMLInputElement;
    await waitFor(() => expect(release).toBeDefined());
    await fireEvent.input(field, { target: { value: "/work/notes" } });
    release!();
    await waitFor(() => screen.getByText("Documents"));

    const use = screen.getByRole("button", { name: "Use this folder" });
    expect(use.hasAttribute("disabled")).toBe(true);
  });

  test("editing the browser path turns 'Use this folder' off until that path is listed", async () => {
    const api = createMockDocsBackend();
    renderDialog({ api });
    await waitFor(() => screen.getByText("Documents"));
    const field = screen.getByLabelText("Folder to browse") as HTMLInputElement;
    const use = screen.getByRole("button", { name: "Use this folder" });
    expect(use.hasAttribute("disabled")).toBe(false);

    await fireEvent.input(field, { target: { value: "/Users/mock/Documents" } });
    expect(use.hasAttribute("disabled")).toBe(true);

    await fireEvent.keyDown(field, { key: "Enter" });
    await waitFor(() => expect(use.hasAttribute("disabled")).toBe(false));
    await fireEvent.click(use);
    expect((screen.getByPlaceholderText("~/Notes") as HTMLInputElement).value).toBe("/Users/mock/Documents");
  });

  test("'Use this folder' copies the current browser path into the input", async () => {
    renderDialog();
    await waitFor(() => screen.getByText("Documents"));
    await fireEvent.click(screen.getByRole("button", { name: "Use this folder" }));
    const input = screen.getByPlaceholderText("~/Notes") as HTMLInputElement;
    expect(input.value).toBe("/Users/mock");
  });

  test("a click on a folder opens it and the path field shows it", async () => {
    const api = createMockDocsBackend();
    const browse = vi.spyOn(api, "browseDirectories");
    renderDialog({ api });
    await waitFor(() => screen.getByText("Documents"));

    await fireEvent.click(screen.getByRole("button", { name: "Documents" }));

    await waitFor(() => expect(browse).toHaveBeenLastCalledWith("/Users/mock/Documents", expect.any(AbortSignal)));
    await waitFor(() =>
      expect((screen.getByLabelText("Folder to browse") as HTMLInputElement).value).toBe("/Users/mock/Documents"),
    );
    expect((screen.getByPlaceholderText("~/Notes") as HTMLInputElement).value).toBe("");
  });

  test("ignores Escape while Cancel is disabled during a submit", async () => {
    const backend = createMockDocsBackend();
    const held = Promise.withResolvers<never>();
    const { onClose } = renderDialog({
      api: { ...backend, addFolder: () => held.promise },
      initialPath: "/Users/mock",
    });
    const submit = await screen.findByRole("button", { name: "Add folder" });
    await waitFor(() => expect(submit.hasAttribute("disabled")).toBe(false));
    await fireEvent.click(submit);
    const cancel = screen.getByRole("button", { name: "Cancel" });
    await waitFor(() => expect(cancel.hasAttribute("disabled")).toBe(true));

    await fireEvent.keyDown(document.body, { key: "Escape" });
    expect(onClose).not.toHaveBeenCalled();
  });

  test("submit calls api.addFolder and fires onAdded with the result", async () => {
    const api = createMockDocsBackend();
    const addSpy = vi.spyOn(api, "addFolder");
    const { onAdded, onClose } = renderDialog({ api });
    await waitFor(() => screen.getByText("Documents"));
    const input = screen.getByPlaceholderText("~/Notes") as HTMLInputElement;
    await fireEvent.input(input, { target: { value: "/mock/new-folder" } });
    await fireEvent.click(screen.getByRole("button", { name: "Add folder" }));
    await waitFor(() => expect(addSpy).toHaveBeenCalled());
    expect(addSpy).toHaveBeenCalledWith({ path: "/mock/new-folder" }, expect.any(AbortSignal));
    expect(onAdded).toHaveBeenCalledWith(expect.objectContaining({ id: "new-folder", path: "/mock/new-folder" }));
    expect(onClose).toHaveBeenCalled();
  });

  test("finishes adding when the response is lost but the folder list confirms the path", async () => {
    const backend = createMockDocsBackend();
    const addFolder = vi.fn(async (input: Parameters<DocsAPI["addFolder"]>[0], signal?: AbortSignal) => {
      await backend.addFolder(input, signal);
      throw new Error("response lost after commit");
    });
    const api = { ...backend, addFolder };
    const { onAdded, onClose } = renderDialog({ api });
    await waitFor(() => screen.getByText("Documents"));
    await fireEvent.input(screen.getByPlaceholderText("~/Notes"), { target: { value: "/mock/recovered-folder" } });
    await fireEvent.click(screen.getByRole("button", { name: "Add folder" }));

    await waitFor(() =>
      expect(onAdded).toHaveBeenCalledWith(expect.objectContaining({ path: "/mock/recovered-folder" })),
    );
    expect(onClose).toHaveBeenCalledOnce();
  });

  test("reuses the original folder baseline when retrying retained uncertainty", async () => {
    const backend = createMockDocsBackend();
    let committed = false;
    let failedReconciliation = false;
    const addFolder = vi.fn(async (input: Parameters<DocsAPI["addFolder"]>[0], signal?: AbortSignal) => {
      const folder = await backend.addFolder(input, signal);
      committed = true;
      throw new Error(`response lost after adding ${folder.path}`);
    });
    const listFolders = vi.fn(async (signal?: AbortSignal) => {
      const folders = await backend.listFolders(signal);
      if (committed && !failedReconciliation) {
        failedReconciliation = true;
        throw new Error("folder reconciliation unavailable");
      }
      return folders;
    });
    const api = { ...backend, addFolder, listFolders };
    const { onAdded, onClose } = renderDialog({ api });
    await waitFor(() => screen.getByText("Documents"));
    await fireEvent.input(screen.getByPlaceholderText("~/Notes"), {
      target: { value: "/mock/retained-folder" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Add folder" }));
    await waitFor(() =>
      expect(flash.getFlash()).toMatchObject({
        message: expect.stringMatching(/could not be confirmed/i),
        tone: "danger",
      }),
    );

    await fireEvent.click(screen.getByRole("button", { name: "Add folder" }));

    await waitFor(() =>
      expect(onAdded).toHaveBeenCalledWith(expect.objectContaining({ path: "/mock/retained-folder" })),
    );
    expect(addFolder).toHaveBeenCalledTimes(1);
    expect(onClose).toHaveBeenCalledOnce();
  });

  test("submits a selected daemon binding when multiple daemons are available", async () => {
    const api = createMockDocsBackend();
    const addSpy = vi.spyOn(api, "addFolder");
    renderDialog({ api, daemonRoster: ["home", "work"] });
    await waitFor(() => screen.getByText("Documents"));

    await fireEvent.click(screen.getByRole("combobox", { name: /Daemon/ }));
    await fireEvent.click(screen.getByRole("option", { name: "work" }));
    const input = screen.getByPlaceholderText("~/Notes") as HTMLInputElement;
    await fireEvent.input(input, { target: { value: "/mock/shared-notes" } });
    await fireEvent.click(screen.getByRole("button", { name: "Add folder" }));

    await waitFor(() => expect(addSpy).toHaveBeenCalled());
    expect(addSpy).toHaveBeenCalledWith({ path: "/mock/shared-notes", daemon: "work" }, expect.any(AbortSignal));
  });

  test("leaves a multi-daemon folder unbound until a daemon is selected", async () => {
    const api = createMockDocsBackend();
    const addSpy = vi.spyOn(api, "addFolder");
    renderDialog({ api, daemonRoster: ["home", "work"] });
    await waitFor(() => screen.getByText("Documents"));

    const input = screen.getByPlaceholderText("~/Notes") as HTMLInputElement;
    await fireEvent.input(input, { target: { value: "/mock/shared-notes" } });
    await fireEvent.click(screen.getByRole("button", { name: "Add folder" }));

    await waitFor(() => expect(addSpy).toHaveBeenCalled());
    expect(addSpy).toHaveBeenCalledWith({ path: "/mock/shared-notes" }, expect.any(AbortSignal));
  });

  test("drops a stale selected daemon when the roster shrinks before submit", async () => {
    const api = createMockDocsBackend();
    const addSpy = vi.spyOn(api, "addFolder");
    const rendered = renderDialog({ api, daemonRoster: ["home", "work"] });
    await waitFor(() => screen.getByText("Documents"));

    await fireEvent.click(screen.getByRole("combobox", { name: /Daemon/ }));
    await fireEvent.click(screen.getByRole("option", { name: "work" }));
    await rendered.rerender({ ...rendered.props, daemonRoster: ["home"] });
    const input = screen.getByPlaceholderText("~/Notes") as HTMLInputElement;
    await fireEvent.input(input, { target: { value: "/mock/shared-notes" } });
    await fireEvent.click(screen.getByRole("button", { name: "Add folder" }));

    await waitFor(() => expect(addSpy).toHaveBeenCalled());
    expect(addSpy).toHaveBeenCalledWith({ path: "/mock/shared-notes" }, expect.any(AbortSignal));
  });

  test("server errors surface as an inline message and keep the dialog open", async () => {
    const api = createMockDocsBackend();
    vi.spyOn(api, "addFolder").mockRejectedValue(
      Object.assign(new Error("id taken"), { status: 409, code: "duplicate_folder_id" }),
    );
    const { onAdded, onClose } = renderDialog({ api });
    await waitFor(() => screen.getByText("Documents"));
    const input = screen.getByPlaceholderText("~/Notes") as HTMLInputElement;
    await fireEvent.input(input, { target: { value: "/mock/notes" } });
    await fireEvent.click(screen.getByRole("button", { name: "Add folder" }));
    const alert = await waitFor(() => screen.getByRole("alert"));
    expect(alert.textContent).toContain("id taken");
    expect(onAdded).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
  });

  test("generic add failures use the shared danger flash and keep the dialog open", async () => {
    const api = createMockDocsBackend();
    vi.spyOn(api, "addFolder").mockRejectedValue(new Error("daemon unavailable"));
    const { onAdded, onClose } = renderDialog({ api });
    await waitFor(() => screen.getByText("Documents"));
    await fireEvent.input(screen.getByPlaceholderText("~/Notes"), { target: { value: "/mock/notes" } });
    await fireEvent.click(screen.getByRole("button", { name: "Add folder" }));

    await waitFor(() => expect(flash.getFlash()).toMatchObject({ message: "daemon unavailable", tone: "danger" }));
    expect(screen.queryByText("daemon unavailable")).toBeNull();
    expect(onAdded).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
  });

  test("advanced toggle reveals optional name and id fields", async () => {
    renderDialog();
    await waitFor(() => screen.getByText("Documents"));
    expect(screen.queryByText(/Display name/)).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: /advanced/i }));
    expect(screen.getByText(/Display name/)).toBeTruthy();
    expect(screen.getByText(/Folder id/)).toBeTruthy();
  });

  test("cancel button calls onClose without hitting the API", async () => {
    const api = createMockDocsBackend();
    const addSpy = vi.spyOn(api, "addFolder");
    const { onClose } = renderDialog({ api });
    await waitFor(() => screen.getByText("Documents"));
    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(onClose).toHaveBeenCalled();
    expect(addSpy).not.toHaveBeenCalled();
  });

  test("submit button stays disabled while the path field is empty", async () => {
    renderDialog();
    await waitFor(() => screen.getByText("Documents"));
    const submit = screen.getByRole("button", { name: "Add folder" });
    expect(submit.hasAttribute("disabled")).toBe(true);
  });
});
