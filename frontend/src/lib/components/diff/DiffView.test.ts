import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Effect } from "effect";
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vite-plus/test";
import type { DiffFile, DiffResult, FilesResult } from "../../api/types.js";
import { makeAppRuntime, type OwnedAppRuntime } from "../../app/runtime.js";
import { STORES_KEY } from "../../context.js";
import { makeTestAppRuntime } from "../../testing/effect-layers.js";
import { getAllCheatsheetEntries } from "../../stores/keyboard/registry.svelte.js";
import {
  createDiffStore,
  repositoryDownloadingMessage,
  type DiffScrollTarget,
  type DiffStore,
  type LoadWorkspaceDiffOptions,
  type WorkspaceDiffBase,
} from "../../stores/diff.svelte.js";

import { prDraftKey, readPRDraft, takePRDraft, writePRDraft } from "../../stores/pr-drafts.svelte.js";

vi.mock("./DiffFile.svelte", async () => ({
  default: (await import("./DiffViewTestFile.svelte")).default,
}));

import DiffView from "./DiffViewRuntimeHarness.svelte";

let runtime: OwnedAppRuntime | undefined;

function loadWorkspaceDiff(
  store: DiffStore,
  workspaceID: string,
  base: WorkspaceDiffBase,
  stacked = false,
  options: LoadWorkspaceDiffOptions = {},
): Promise<void> {
  const settled = Promise.withResolvers<void>();
  store.loadWorkspaceDiff(workspaceID, base, stacked, options, { onSettled: settled.resolve });
  return settled.promise;
}

if (!globalThis.CSS) {
  globalThis.CSS = {} as typeof CSS;
}
globalThis.CSS.escape ??= (value: string) => value.replace(/"/g, '\\"');

function makeFile(path: string): DiffFile {
  return {
    path,
    old_path: path,
    status: "modified",
    is_binary: false,
    is_generated: false,
    is_whitespace_only: false,
    additions: 1,
    deletions: 1,
    patch: "",
    hunks: [],
  };
}

function makeFileWithLine(path: string, line: number): DiffFile {
  return {
    ...makeFile(path),
    patch: `@@ -${line},1 +${line},1 @@\n line ${line}\n`,
    hunks: [
      {
        old_start: line,
        old_count: 1,
        new_start: line,
        new_count: 1,
        lines: [
          {
            type: "context",
            content: `line ${line}`,
            old_num: line,
            new_num: line,
          },
        ],
      },
    ],
  };
}

function makeDiffStore(overrides: Partial<DiffStore> = {}): DiffStore {
  const activeFile = overrides.getActiveFile?.() ?? "a.ts";
  const diff: DiffResult = {
    stale: false,
    whitespace_only_count: 0,
    files: [makeFile(activeFile)],
  };
  const fileList: FilesResult = {
    stale: false,
    whitespace_only_count: 0,
    files: [makeFile("a.ts"), makeFile("b.ts")],
  };

  return {
    getDiff: () => diff,
    getVisibleDiffFiles: () => diff.files,
    getVisibleFileList: () => fileList,
    isDiffLoading: () => false,
    getDiffError: () => null,
    isDiffRetrying: () => false,
    getTabWidth: () => 4,
    getWordWrap: () => false,
    getRichPreview: () => false,
    getFilePreviewGeneration: () => 0,
    getScrollTarget: () => null,
    consumeScrollTarget: vi.fn(),
    clearScrolling: vi.fn(),
    isScrolling: () => false,
    isFileCollapsed: () => false,
    toggleFileCollapsed: vi.fn(),
    setActiveFile: vi.fn(),
    getActiveFile: () => activeFile,
    requestScrollToFile: vi.fn(),
    stepPrev: vi.fn(),
    stepNext: vi.fn(),
    loadDiff: vi.fn(),
    clearDiff: vi.fn(),
    ...overrides,
  } as unknown as DiffStore;
}

function renderDiffView(
  diff: DiffStore,
  props: {
    keyboardActive?: boolean;
    pageKeyboardActive?: boolean;
    reviewDraftMutation?: boolean;
    supportedReviewActions?: string[];
    diffHeadSHA?: string;
  } = {},
  stores: Record<string, unknown> = {},
) {
  runtime ??= makeAppRuntime();
  return render(DiffView, {
    props: {
      runtime,
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
      number: 1,
      loadOnMount: false,
      ...props,
    },
    context: new Map([[STORES_KEY, { diff, ...stores }]]),
  });
}

describe("DiffView", () => {
  beforeEach(() => {
    runtime = undefined;
  });

  afterEach(async () => {
    vi.useRealTimers();
    cleanup();
    if (runtime !== undefined) await Effect.runPromise(runtime.disposeEffect);
  });

  // The server never restarts a failed first download for a read, only for the
  // pull request sync a page load asks for.
  it("downloads a diff again from Retry after a failed first download", async () => {
    let downloaded = false;
    const post = vi.fn(async () => {
      downloaded = true;
      return { data: undefined, response: new Response(null, { status: 202 }) };
    });
    const data = { files: [makeFile("a.ts")], stale: false, whitespace_only_count: 0 };
    const failure = { error: { title: "unavailable", status: 404 }, response: new Response(null, { status: 404 }) };
    runtime = makeTestAppRuntime({
      POST: post,
      GET: vi.fn(async () => (downloaded ? { data, response: new Response() } : failure)),
    });
    const diff = createDiffStore({ runtime });
    diff.loadDiff("acme", "widgets", 1, {
      provider: "gitlab",
      platformHost: "gitlab.com",
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
    });
    await waitFor(() => expect(diff.getDiffError()).not.toBeNull());
    renderDiffView(diff);
    expect(post).not.toHaveBeenCalled();
    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(diff.getDiff()?.files[0]?.path).toBe("a.ts"));
    expect(post).toHaveBeenCalledTimes(1);
  });

  it("loads the diff again from Retry after a failed load", async () => {
    const retryDiffWithSync = vi.fn();
    const diff = makeDiffStore({
      getDiff: () => null,
      getDiffError: () => "Could not reach Kenn Forge",
      retryDiffWithSync,
    });

    renderDiffView(diff);
    expect(screen.getByText("Could not reach Kenn Forge")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));

    expect(retryDiffWithSync).toHaveBeenCalledTimes(1);
  });

  it("keeps separate line comment drafts for two PRs", async () => {
    const lineDraftKey = async (number: number): Promise<string | undefined> => {
      const view = renderDiffView(makeDiffStore());
      await view.rerender({ number, repositoryKey: { kind: "id", id: 4321 } });
      const key = view.container.querySelector<HTMLElement>("[data-line-draft-key]")?.dataset.lineDraftKey;
      view.unmount();
      return key;
    };

    writePRDraft(await lineDraftKey(1), "for the first PR");

    expect(readPRDraft(await lineDraftKey(2))).toBeUndefined();
    expect(readPRDraft(await lineDraftKey(1))).toBe("for the first PR");
  });

  it("disables Retry while the repository downloads", () => {
    const diff = makeDiffStore({ getDiff: () => null, getDiffError: () => repositoryDownloadingMessage });

    renderDiffView(diff);
    expect(screen.getByText(repositoryDownloadingMessage)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Retry" })).toHaveProperty("disabled", true);
  });

  it("keeps the failure and a disabled Retry in place until a retry settles", async () => {
    let finishRead = () => {};
    let held: Promise<void> | undefined;
    const sync = Promise.withResolvers<void>();
    const failure = { error: { title: "unavailable", status: 404 }, response: new Response(null, { status: 404 }) };
    runtime = makeTestAppRuntime({
      POST: vi.fn(async () => {
        await sync.promise;
        return { data: undefined, response: new Response(null, { status: 202 }) };
      }),
      GET: vi.fn(async () => {
        await held;
        return failure;
      }),
    });
    const diff = createDiffStore({ runtime });
    diff.loadDiff("acme", "widgets", 1, {
      provider: "gitlab",
      platformHost: "gitlab.com",
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
    });
    await waitFor(() => expect(diff.getDiffError()).not.toBeNull());
    renderDiffView(diff);
    const message = screen.getByText(diff.getDiffError()!);
    const retry = screen.getByRole<HTMLButtonElement>("button", { name: "Retry" });
    held = new Promise((resolve) => (finishRead = resolve));

    await fireEvent.click(retry);
    expect(retry.disabled).toBe(true);
    expect(message.isConnected).toBe(true);

    sync.resolve();
    await waitFor(() => expect(diff.isDiffLoading()).toBe(true));
    expect(retry.disabled).toBe(true);
    expect(message.isConnected).toBe(true);

    finishRead();
    await waitFor(() => expect(retry.disabled).toBe(false));
    expect(retry.isConnected).toBe(true);
    expect(screen.getByText(message.textContent!)).toBe(message);
  });

  it.each([
    ["the shown head is current", "head-a", "head-a", "head-a", "head-a", false],
    ["only the provider head is newer", "head-a", "head-a", "head-b", "head-a", true],
    ["both heads are newer", "head-a", "head-b", "head-b", "head-a", true],
    ["the diff names no head", undefined, "head-b", "head-b", "head-b", false],
    ["a closed pull request has the shown diff", "head-a", "head-a", undefined, "head-a", false],
    ["a closed pull request has a newer diff", "head-a", "head-b", undefined, "head-a", true],
    ["a closed pull request's detail lags behind the shown diff", "head-b", "head-a", undefined, "head-b", true],
  ] as const)(
    "keeps the review on the shown head when %s",
    async (_name, shownHead, diffHeadSHA, currentHeadSHA, reviewHead, behind) => {
      const retryDiff = vi.fn();
      const loadDiff = vi.fn();
      const setContext = vi.fn();
      const store = makeDiffStore({ loadDiff, retryDiff });
      const shown = store.getDiff()!;
      if (shownHead !== undefined) shown.diff_head_sha = shownHead;
      runtime ??= makeAppRuntime();
      const diffReviewDraft = {
        setContext,
        clear: vi.fn(),
        getWarning: () => null,
        getError: () => null,
        getComments: () => [],
        getDraft: () => ({ comments: [], supported_actions: ["comment"], native_multiline_ranges: true }),
        isSubmitting: () => false,
        hasPendingCommentEdits: () => false,
        hasUnsentText: () => false,
      };
      const repositoryKey = { kind: "id" as const, id: 1001 };
      const draftKey = prDraftKey(
        {
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "widgets",
          repoPath: "acme/widgets",
          repositoryKey,
        },
        1,
        "summary",
      );
      writePRDraft(draftKey, "Unsent summary");
      onTestFinished(() => void takePRDraft(draftKey));
      render(DiffView, {
        props: {
          runtime,
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "widgets",
          repoPath: "acme/widgets",
          repositoryKey,
          number: 1,
          loadOnMount: false,
          reviewDraftMutation: true,
          supportedReviewActions: ["comment"],
          diffHeadSHA,
          currentHeadSHA,
        },
        context: new Map<symbol, unknown>([[STORES_KEY, { diff: store, diffReviewDraft }]]),
      });

      await waitFor(() => expect(setContext).toHaveBeenLastCalledWith(expect.anything(), 1, true, reviewHead));
      expect((screen.getByRole("button", { name: "Publish review" }) as HTMLButtonElement).disabled).toBe(behind);
      expect(loadDiff).not.toHaveBeenCalled();
      const reload = screen.queryByRole("button", { name: "Reload" });
      expect(reload !== null).toBe(behind);
      if (reload !== null) await fireEvent.click(reload);
      expect(retryDiff).toHaveBeenCalledTimes(behind ? 1 : 0);
    },
  );

  it.each([
    ["Cmd", { metaKey: true }],
    ["Ctrl", { ctrlKey: true }],
    ["Alt", { altKey: true }],
  ])("leaves the diff in place for %s with j or k", async (_name, modifier) => {
    const requestScrollToFile = vi.fn();
    const diff = makeDiffStore({ requestScrollToFile });

    renderDiffView(diff);
    const notPrevented = await Promise.all(["j", "k"].map((key) => fireEvent.keyDown(window, { key, ...modifier })));

    expect(requestScrollToFile).not.toHaveBeenCalled();
    expect(notPrevented).toEqual([true, true]);
  });

  it("lists its keys in the shortcut list only while they work", async () => {
    const listed = (): string[] => getAllCheatsheetEntries().map((entry) => entry.label);
    const view = renderDiffView(makeDiffStore());
    await waitFor(() => expect(listed()).toEqual(["Next file", "Previous file", "Previous commit", "Next commit"]));

    await view.rerender({ keyboardActive: false });

    expect(listed()).toEqual([]);
  });

  it("leaves the commit keys out of the shortcut list for a single commit's diff", async () => {
    const view = renderDiffView(makeDiffStore());
    await view.rerender({ number: 0 });

    expect(getAllCheatsheetEntries().map((entry) => entry.label)).toEqual(["Next file", "Previous file"]);
  });

  it("uses the workspace file list for keyboard navigation", async () => {
    const requestScrollToFile = vi.fn();
    const diff = makeDiffStore({ requestScrollToFile });

    renderDiffView(diff);
    await fireEvent.keyDown(window, { key: "j" });

    expect(requestScrollToFile).toHaveBeenCalledWith("b.ts");
  });

  it("keeps the previous diff rendered while a preserving refresh retries", async () => {
    vi.useFakeTimers();
    const oldFile = makeFile("a.ts");
    const newFile = makeFile("b.ts");
    let filesCalls = 0;
    let signalFailure: () => void = () => {};
    const failureSeen = new Promise<void>((resolve) => {
      signalFailure = resolve;
    });
    const client = {
      GET: vi.fn(async (path: string) => {
        const response = Response.json({});
        if (path.endsWith("/files")) {
          filesCalls += 1;
          if (filesCalls === 2) {
            signalFailure();
            const failed = Response.json({ detail: "refresh failed" }, { status: 500 });
            return { error: await failed.clone().json(), response: failed };
          }
          return {
            data: {
              stale: false,
              files: [filesCalls === 1 ? oldFile : newFile],
              snapshot_version: `generation:${filesCalls}`,
            },
            response,
          };
        }
        return {
          data: {
            stale: false,
            whitespace_only_count: 0,
            files: [filesCalls === 1 ? oldFile : newFile],
            snapshot_version: `generation:${filesCalls}`,
          },
          response,
        };
      }),
    };
    runtime = makeTestAppRuntime(client);
    const diff = createDiffStore({ runtime });
    await loadWorkspaceDiff(diff, "ws-1", "head");
    const { getByText, queryByText } = renderDiffView(diff);
    expect(getByText("a.ts")).toBeTruthy();

    const refresh = loadWorkspaceDiff(diff, "ws-1", "head", false, { preserveVisible: true });
    await failureSeen;

    expect(getByText("a.ts")).toBeTruthy();
    expect(queryByText("refresh failed")).toBeNull();

    await vi.runOnlyPendingTimersAsync();
    await refresh;
    expect(getByText("b.ts")).toBeTruthy();
  });

  it("surfaces refresh errors when the initial workspace snapshot is not yet visible", async () => {
    const file = makeFile("a.ts");
    let filesCalls = 0;
    let releaseInitial: () => void = () => {};
    let signalInitialStarted: () => void = () => {};
    let signalFailure: () => void = () => {};
    const initialStarted = new Promise<void>((resolve) => {
      signalInitialStarted = resolve;
    });
    const initialGate = new Promise<void>((resolve) => {
      releaseInitial = resolve;
    });
    const failureSeen = new Promise<void>((resolve) => {
      signalFailure = resolve;
    });
    const client = {
      GET: vi.fn(async (path: string) => {
        if (path.endsWith("/files")) {
          filesCalls += 1;
          if (filesCalls === 1) {
            signalInitialStarted();
            await initialGate;
            const response = Response.json({});
            return {
              data: { stale: false, files: [file], snapshot_version: "generation:1" },
              response,
            };
          }
          signalFailure();
          const response = Response.json({ detail: "cold refresh failed" }, { status: 500 });
          return { error: await response.clone().json(), response };
        }
        const response = Response.json({});
        return {
          data: {
            stale: false,
            whitespace_only_count: 0,
            files: [file],
            snapshot_version: "generation:1",
          },
          response,
        };
      }),
    };
    runtime = makeTestAppRuntime(client);
    const diff = createDiffStore({ runtime });
    const { getByText, queryByText } = renderDiffView(diff);
    const initialLoad = loadWorkspaceDiff(diff, "ws-1", "head");
    await initialStarted;
    const refresh = loadWorkspaceDiff(diff, "ws-1", "head", false, { preserveVisible: true });
    await failureSeen;
    releaseInitial();
    await Promise.all([initialLoad, refresh]);

    await waitFor(() => expect(getByText("cold refresh failed")).toBeTruthy());
    expect(queryByText("a.ts")).toBeNull();
  });

  it("shows an error when an initial snapshot retry fails", async () => {
    let filesCalls = 0;
    let diffCalls = 0;
    const file = makeFile("a.ts");
    const client = {
      GET: vi.fn(async (path: string) => {
        if (path.endsWith("/files")) {
          filesCalls += 1;
          if (filesCalls === 2) {
            const response = Response.json({ detail: "refresh failed" }, { status: 500 });
            return { error: await response.clone().json(), response };
          }
          const response = Response.json({});
          return { data: { stale: false, files: [file], snapshot_version: "generation:1" }, response };
        }
        diffCalls += 1;
        const response = Response.json(
          { code: "conflict", detail: "snapshot changed", details: { reason: "snapshot_changed" } },
          { status: 409 },
        );
        return { error: await response.clone().json(), response };
      }),
    };
    runtime = makeTestAppRuntime(client);
    const diff = createDiffStore({ runtime });

    await loadWorkspaceDiff(diff, "ws-1", "head");
    const { getByText, queryByText } = renderDiffView(diff);

    expect(getByText("refresh failed")).toBeTruthy();
    expect(queryByText("a.ts")).toBeNull();
    expect(diffCalls).toBe(1);
  });

  it("pages the diff area with PageDown even when focus is outside the diff pane", async () => {
    const diff = makeDiffStore();
    const { container } = renderDiffView(diff);
    const diffArea = container.querySelector(".kit-scrollbox__viewport") as HTMLDivElement;
    Object.defineProperty(diffArea, "clientHeight", {
      configurable: true,
      value: 400,
    });
    Object.defineProperty(diffArea, "scrollHeight", {
      configurable: true,
      value: 2_000,
    });
    const outsideButton = document.createElement("button");
    document.body.append(outsideButton);
    outsideButton.focus();

    try {
      await fireEvent.keyDown(window, { key: "PageDown" });

      expect(diffArea.scrollTop).toBe(336);
      expect(document.activeElement).toBe(diffArea);
    } finally {
      outsideButton.remove();
    }
  });

  it("pages the focused diff area when only local page keys are active", async () => {
    const requestScrollToFile = vi.fn();
    const diff = makeDiffStore({ requestScrollToFile });
    const { container } = renderDiffView(diff, {
      keyboardActive: false,
      pageKeyboardActive: true,
    });
    const diffArea = container.querySelector(".kit-scrollbox__viewport") as HTMLDivElement;
    Object.defineProperty(diffArea, "clientHeight", {
      configurable: true,
      value: 400,
    });
    Object.defineProperty(diffArea, "scrollHeight", {
      configurable: true,
      value: 2_000,
    });
    const outsideButton = document.createElement("button");
    document.body.append(outsideButton);

    try {
      outsideButton.focus();
      await fireEvent.keyDown(window, { key: "PageDown" });
      expect(diffArea.scrollTop).toBe(0);

      diffArea.focus();
      await fireEvent.keyDown(diffArea, { key: "PageDown" });
      await fireEvent.keyDown(diffArea, { key: "j" });

      expect(diffArea.scrollTop).toBe(336);
      expect(document.activeElement).toBe(diffArea);
      expect(requestScrollToFile).not.toHaveBeenCalled();
    } finally {
      outsideButton.remove();
    }
  });

  it("prevents native PageDown scrolling while the focused diff is inactive", () => {
    const diff = makeDiffStore();
    const { container } = renderDiffView(diff, {
      keyboardActive: false,
      pageKeyboardActive: false,
    });
    const diffArea = container.querySelector(".kit-scrollbox__viewport") as HTMLDivElement;
    diffArea.focus();
    const pageDown = new KeyboardEvent("keydown", {
      key: "PageDown",
      bubbles: true,
      cancelable: true,
    });

    diffArea.dispatchEvent(pageDown);

    expect(pageDown.defaultPrevented).toBe(true);
  });

  it("cancels pending programmatic scroll when the user wheels the diff pane", async () => {
    let scrollTarget: DiffScrollTarget | null = { path: "b.ts" };
    const consumeScrollTarget = vi.fn(() => {
      scrollTarget = null;
    });
    const clearScrolling = vi.fn();
    const files = [makeFile("a.ts"), makeFile("b.ts")];
    const result: DiffResult = {
      stale: false,
      whitespace_only_count: 0,
      files,
    };
    const diff = makeDiffStore({
      getDiff: () => result,
      getVisibleDiffFiles: () => files,
      getScrollTarget: () => scrollTarget,
      consumeScrollTarget,
      clearScrolling,
    });

    const { container } = renderDiffView(diff);
    const diffArea = container.querySelector(".kit-scrollbox__viewport") as HTMLDivElement;
    await fireEvent.wheel(diffArea);

    expect(consumeScrollTarget).toHaveBeenCalledOnce();
    expect(clearScrolling).toHaveBeenCalledOnce();
  });

  it("follows the file at the top of a long diff without measuring every file", async () => {
    const files = Array.from({ length: 32 }, (_, index) => makeFile(`src/file-${index}.ts`));
    const setActiveFile = vi.fn();
    const { container } = renderDiffView(
      makeDiffStore({
        getDiff: () => ({ stale: false, whitespace_only_count: 0, files }),
        getVisibleDiffFiles: () => files,
        setActiveFile,
      }),
    );
    const diffArea = container.querySelector<HTMLElement>(".diff-area .kit-scrollbox__viewport")!;
    // Comments render HTML that people write, inside the file they belong to.
    container.querySelector("[data-file-path='src/file-0.ts']")!.innerHTML = '<p data-file-path="999">quoted</p>';
    let measured = 0;
    const rect = vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      const path = (this as HTMLElement).dataset.filePath;
      if (path === undefined) return new DOMRect(0, 40, 800, 600);
      measured++;
      return new DOMRect(0, 40 + Number(/\d+/.exec(path)![0]) * 200 - diffArea.scrollTop, 800, 200);
    });
    onTestFinished(() => rect.mockRestore());

    // A file becomes current when its top is 60px or less below the top of the pane.
    for (const [scrollTop, current] of [
      [0, 0],
      [139, 0],
      [140, 1],
      [3200, 16],
      [6140, 31],
      [60, 0],
    ] as const) {
      diffArea.scrollTop = scrollTop;
      measured = 0;
      await fireEvent.scroll(diffArea);
      expect(setActiveFile).toHaveBeenLastCalledWith(`src/file-${current}.ts`);
      expect(measured).toBeLessThanOrEqual(6);
    }
  });

  it("contains wheel overscroll at diff pane boundaries", async () => {
    const diff = makeDiffStore();
    const { container } = renderDiffView(diff);
    const diffArea = container.querySelector(".kit-scrollbox__viewport") as HTMLDivElement;
    Object.defineProperty(diffArea, "clientHeight", {
      configurable: true,
      value: 400,
    });
    Object.defineProperty(diffArea, "scrollHeight", {
      configurable: true,
      value: 2_000,
    });
    await Promise.resolve();

    expect(diffArea.style.overscrollBehavior).toBe("contain");

    diffArea.scrollTop = 0;
    const topEvent = new WheelEvent("wheel", { deltaY: -120, cancelable: true });
    diffArea.dispatchEvent(topEvent);
    expect(topEvent.defaultPrevented).toBe(true);

    diffArea.scrollTop = 400;
    const middleEvent = new WheelEvent("wheel", { deltaY: 120, cancelable: true });
    diffArea.dispatchEvent(middleEvent);
    expect(middleEvent.defaultPrevented).toBe(false);

    diffArea.scrollTop = 1_600;
    const bottomEvent = new WheelEvent("wheel", { deltaY: 120, cancelable: true });
    diffArea.dispatchEvent(bottomEvent);
    expect(bottomEvent.defaultPrevented).toBe(true);
  });

  it("keeps a scroll target pending until the file is rendered", async () => {
    const consumeScrollTarget = vi.fn();
    const diff = makeDiffStore({
      getScrollTarget: () => ({ path: "b.ts" }),
      consumeScrollTarget,
    });

    renderDiffView(diff);
    await Promise.resolve();

    expect(consumeScrollTarget).not.toHaveBeenCalled();
  });

  it("scrolls only the diff area for a sidebar file jump", async () => {
    const consumeScrollTarget = vi.fn();
    const scrollIntoView = vi.fn();
    const originalScrollIntoView = Element.prototype.scrollIntoView;
    const originalGetBoundingClientRect = Element.prototype.getBoundingClientRect;
    Element.prototype.scrollIntoView = scrollIntoView;
    Element.prototype.getBoundingClientRect = function () {
      if (this instanceof HTMLElement && this.classList.contains("kit-scrollbox__viewport")) {
        return {
          top: 100,
          bottom: 500,
          left: 0,
          right: 500,
          width: 500,
          height: 400,
          x: 0,
          y: 100,
          toJSON: () => ({}),
        } as DOMRect;
      }
      if (this instanceof HTMLElement && this.dataset.filePath === "b.ts") {
        const diffArea = document.querySelector(".kit-scrollbox__viewport") as HTMLDivElement;
        const top = 460 - diffArea.scrollTop;
        return {
          top,
          bottom: top + 40,
          left: 0,
          right: 500,
          width: 500,
          height: 40,
          x: 0,
          y: top,
          toJSON: () => ({}),
        } as DOMRect;
      }
      return originalGetBoundingClientRect.call(this);
    };

    try {
      const files = [makeFile("a.ts"), makeFile("b.ts")];
      const result: DiffResult = {
        stale: false,
        whitespace_only_count: 0,
        files,
      };
      const diff = makeDiffStore({
        getDiff: () => result,
        getVisibleDiffFiles: () => files,
        getScrollTarget: () => ({ path: "b.ts" }),
        consumeScrollTarget,
      });

      const { container } = renderDiffView(diff);

      const diffArea = container.querySelector(".kit-scrollbox__viewport") as HTMLDivElement;
      await waitFor(() => {
        expect(diffArea.scrollTop).toBe(360);
        expect(scrollIntoView).not.toHaveBeenCalled();
        expect(consumeScrollTarget).toHaveBeenCalled();
      });
    } finally {
      Element.prototype.scrollIntoView = originalScrollIntoView;
      Element.prototype.getBoundingClientRect = originalGetBoundingClientRect;
    }
  });

  it("normalizes legacy string scroll targets", async () => {
    const consumeScrollTarget = vi.fn();
    const originalGetBoundingClientRect = Element.prototype.getBoundingClientRect;
    Element.prototype.getBoundingClientRect = function () {
      if (this instanceof HTMLElement && this.classList.contains("kit-scrollbox__viewport")) {
        return {
          top: 100,
          bottom: 500,
          left: 0,
          right: 500,
          width: 500,
          height: 400,
          x: 0,
          y: 100,
          toJSON: () => ({}),
        } as DOMRect;
      }
      if (this instanceof HTMLElement && this.dataset.filePath === "b.ts") {
        const diffArea = document.querySelector(".kit-scrollbox__viewport") as HTMLDivElement;
        const top = 460 - diffArea.scrollTop;
        return {
          top,
          bottom: top + 40,
          left: 0,
          right: 500,
          width: 500,
          height: 40,
          x: 0,
          y: top,
          toJSON: () => ({}),
        } as DOMRect;
      }
      return originalGetBoundingClientRect.call(this);
    };

    try {
      const files = [makeFile("a.ts"), makeFile("b.ts")];
      const result: DiffResult = {
        stale: false,
        whitespace_only_count: 0,
        files,
      };
      const diff = makeDiffStore({
        getDiff: () => result,
        getVisibleDiffFiles: () => files,
        getScrollTarget: () => "b.ts" as unknown as DiffScrollTarget,
        consumeScrollTarget,
      });

      const { container } = renderDiffView(diff);
      const diffArea = container.querySelector(".kit-scrollbox__viewport") as HTMLDivElement;

      await waitFor(() => {
        expect(diffArea.scrollTop).toBe(360);
        expect(consumeScrollTarget).toHaveBeenCalled();
      });
    } finally {
      Element.prototype.getBoundingClientRect = originalGetBoundingClientRect;
    }
  });

  it("keeps a scroll target pending until the file has layout", async () => {
    const consumeScrollTarget = vi.fn();
    const originalGetBoundingClientRect = Element.prototype.getBoundingClientRect;
    let targetMeasurements = 0;

    Element.prototype.getBoundingClientRect = function () {
      if (this instanceof HTMLElement && this.classList.contains("kit-scrollbox__viewport")) {
        return {
          top: 100,
          bottom: 500,
          left: 0,
          right: 500,
          width: 500,
          height: 400,
          x: 0,
          y: 100,
          toJSON: () => ({}),
        } as DOMRect;
      }
      if (this instanceof HTMLElement && this.dataset.filePath === "b.ts") {
        targetMeasurements += 1;
        if (targetMeasurements === 1) {
          return {
            top: 0,
            bottom: 0,
            left: 0,
            right: 0,
            width: 0,
            height: 0,
            x: 0,
            y: 0,
            toJSON: () => ({}),
          } as DOMRect;
        }
        const diffArea = document.querySelector(".kit-scrollbox__viewport") as HTMLDivElement;
        const top = 460 - diffArea.scrollTop;
        return {
          top,
          bottom: top + 40,
          left: 0,
          right: 500,
          width: 500,
          height: 40,
          x: 0,
          y: top,
          toJSON: () => ({}),
        } as DOMRect;
      }
      return originalGetBoundingClientRect.call(this);
    };

    try {
      const files = [makeFile("a.ts"), makeFile("b.ts")];
      const result: DiffResult = {
        stale: false,
        whitespace_only_count: 0,
        files,
      };
      const diff = makeDiffStore({
        getDiff: () => result,
        getVisibleDiffFiles: () => files,
        getScrollTarget: () => ({ path: "b.ts" }),
        consumeScrollTarget,
      });

      const { container } = renderDiffView(diff);

      const diffArea = container.querySelector(".kit-scrollbox__viewport") as HTMLDivElement;
      await waitFor(() => {
        expect(diffArea.scrollTop).toBe(360);
        expect(consumeScrollTarget).toHaveBeenCalled();
        expect(targetMeasurements).toBeGreaterThan(1);
      });
    } finally {
      Element.prototype.getBoundingClientRect = originalGetBoundingClientRect;
    }
  });

  it("refocuses a line target after it is visible before consuming it", async () => {
    const consumeScrollTarget = vi.fn();
    const focus = vi.fn();
    const originalFocus = HTMLElement.prototype.focus;
    const originalGetBoundingClientRect = Element.prototype.getBoundingClientRect;
    HTMLElement.prototype.focus = focus;
    Element.prototype.getBoundingClientRect = function () {
      if (this instanceof HTMLElement && this.classList.contains("kit-scrollbox__viewport")) {
        return {
          top: 100,
          bottom: 500,
          left: 0,
          right: 500,
          width: 500,
          height: 400,
          x: 0,
          y: 100,
          toJSON: () => ({}),
        } as DOMRect;
      }
      if (this instanceof HTMLElement && this.dataset.diffPath === "b.ts" && this.dataset.diffNewLine === "2") {
        const diffArea = document.querySelector(".kit-scrollbox__viewport") as HTMLDivElement;
        const top = 460 - diffArea.scrollTop;
        return {
          top,
          bottom: top + 24,
          left: 0,
          right: 500,
          width: 500,
          height: 24,
          x: 0,
          y: top,
          toJSON: () => ({}),
        } as DOMRect;
      }
      return originalGetBoundingClientRect.call(this);
    };

    try {
      const files = [makeFile("a.ts"), makeFileWithLine("b.ts", 2)];
      const result: DiffResult = {
        stale: false,
        whitespace_only_count: 0,
        files,
      };
      const diff = makeDiffStore({
        getDiff: () => result,
        getVisibleDiffFiles: () => files,
        getScrollTarget: () => ({
          path: "b.ts",
          line: 2,
          side: "right",
        }),
        consumeScrollTarget,
      });

      renderDiffView(diff);

      await waitFor(() => {
        expect(consumeScrollTarget).toHaveBeenCalled();
        expect(focus).toHaveBeenCalledTimes(2);
      });
    } finally {
      HTMLElement.prototype.focus = originalFocus;
      Element.prototype.getBoundingClientRect = originalGetBoundingClientRect;
    }
  });

  describe("jumps over a draw that is not there yet", () => {
    const originalFocus = HTMLElement.prototype.focus;
    const originalGetBoundingClientRect = Element.prototype.getBoundingClientRect;
    let focused: HTMLElement[] = [];

    beforeEach(() => {
      focused = [];
      HTMLElement.prototype.focus = function () {
        focused.push(this);
      };
      Element.prototype.getBoundingClientRect = function () {
        return new DOMRect(0, 100, 500, 400);
      };
    });

    afterEach(() => {
      HTMLElement.prototype.focus = originalFocus;
      Element.prototype.getBoundingClientRect = originalGetBoundingClientRect;
    });

    function renderDraftJump(line: number, textDiff = true) {
      const files = [makeFile("a.ts"), makeFileWithLine("b.ts", 2)];
      const result: DiffResult = { stale: false, whitespace_only_count: 0, files };
      runtime = makeAppRuntime();
      const store = createDiffStore({ runtime });
      const diff = makeDiffStore({
        getDiff: () => result,
        getVisibleDiffFiles: () => files,
        getScrollTarget: store.getScrollTarget,
        requestScrollToFile: store.requestScrollToFile,
        requestScrollToLine: store.requestScrollToLine,
        consumeScrollTarget: store.consumeScrollTarget,
        clearScrolling: store.clearScrolling,
        isScrolling: store.isScrolling,
      });
      const comment = { id: "draft-1", body: "Draft note", path: "b.ts", side: "right", line, line_type: "context" };
      const diffReviewDraft = {
        getComments: () => [comment],
        getDraft: () => null,
        getWarning: () => null,
        getError: () => null,
        isSubmitting: () => false,
        hasPendingCommentEdits: () => false,
        isFromOlderCommit: () => false,
        setCommentEditState: vi.fn(),
        setContext: vi.fn(),
        clear: vi.fn(),
      };
      const { container } = renderDiffView(
        diff,
        { reviewDraftMutation: true, supportedReviewActions: ["comment"], diffHeadSHA: "head" },
        { diffReviewDraft },
      );
      const file = container.querySelector<HTMLElement>('[data-file-path="b.ts"]')!;
      // The box a file's text diff draws into; a rich preview or collapsed file has none.
      if (textDiff) file.append(Object.assign(document.createElement("div"), { className: "text-diff" }));
      const jump = () => fireEvent.click(screen.getByRole("button", { name: `b.ts:${line}` }));
      return { store, file, jump };
    }

    async function frames(count: number): Promise<void> {
      for (let i = 0; i < count; i += 1) {
        await new Promise((resolve) => requestAnimationFrame(resolve));
      }
    }

    it("jumps to a draft comment on a file that is not drawn yet", async () => {
      const { store, file, jump } = renderDraftJump(2);
      const viewport = document.querySelector<HTMLElement>(".kit-scrollbox__viewport")!;
      // b.ts starts below the viewport, and its line is drawn only once it scrolls into view.
      Element.prototype.getBoundingClientRect = function () {
        const top = file.contains(this) ? 1000 - viewport.scrollTop : 100;
        return new DOMRect(0, top, 500, 400);
      };
      const lineEl = file.querySelector<HTMLElement>('[data-diff-new-line="2"]')!;
      lineEl.remove();

      await jump();
      expect(store.getScrollTarget()).toEqual({ path: "b.ts", line: 2, side: "right", draftCommentID: "draft-1" });
      await waitFor(() => expect(file.getBoundingClientRect().top).toBe(100));
      await frames(5);
      expect(store.getScrollTarget()).not.toBeNull();
      expect(focused).toEqual([]);

      const commentEl = document.createElement("div");
      commentEl.dataset.draftCommentId = "draft-1";
      commentEl.getClientRects = () => [new DOMRect()] as unknown as DOMRectList;
      file.append(lineEl, commentEl);

      await waitFor(() => expect(store.getScrollTarget()).toBeNull());
      expect(focused.at(-1)).toBe(commentEl);

      // With the comment drawn, a new jump to it replaces an older pending one.
      focused = [];
      store.requestScrollToLine("a.ts", 99);
      await jump();

      await waitFor(() => expect(store.getScrollTarget()).toBeNull());
      expect(focused.at(-1)).toBe(commentEl);
    });

    it("keeps a file jump pending until the file's viewer is built", async () => {
      const { store, file } = renderDraftJump(2);
      const box = file.querySelector(".text-diff")!;

      store.requestScrollToFile("b.ts");
      await frames(40);
      expect(store.getScrollTarget()).not.toBeNull();

      const host = document.createElement("div");
      host.className = "kit-pierre-diff__container";
      host.attachShadow({ mode: "open" }).innerHTML = "<pre data-diff></pre>";
      box.append(host);

      await waitFor(() => expect(store.getScrollTarget()).toBeNull());
    });

    it("ends a draft jump to a file that draws no text diff, like a rich preview, at the file", async () => {
      const { store, jump } = renderDraftJump(2, false);
      await jump();
      expect(store.getScrollTarget()).toEqual({ path: "b.ts" });
      await frames(40);

      expect(store.getScrollTarget()).toBeNull();
    });
  });

  it("finds line targets rendered inside Pierre shadow roots", async () => {
    const consumeScrollTarget = vi.fn();
    const focus = vi.fn();
    const originalFocus = HTMLElement.prototype.focus;
    const originalGetBoundingClientRect = Element.prototype.getBoundingClientRect;
    HTMLElement.prototype.focus = focus;
    Element.prototype.getBoundingClientRect = function () {
      if (this instanceof HTMLElement && this.classList.contains("kit-scrollbox__viewport")) {
        return {
          top: 100,
          bottom: 500,
          left: 0,
          right: 500,
          width: 500,
          height: 400,
          x: 0,
          y: 100,
          toJSON: () => ({}),
        } as DOMRect;
      }
      if (this instanceof HTMLElement && this.dataset.diffPath === "b.ts" && this.dataset.diffNewLine === "42") {
        const diffArea = document.querySelector(".kit-scrollbox__viewport") as HTMLDivElement;
        const top = 460 - diffArea.scrollTop;
        return {
          top,
          bottom: top + 24,
          left: 0,
          right: 500,
          width: 500,
          height: 24,
          x: 0,
          y: top,
          toJSON: () => ({}),
        } as DOMRect;
      }
      if (this instanceof HTMLElement && this.dataset.filePath === "b.ts") {
        return {
          top: 460,
          bottom: 520,
          left: 0,
          right: 500,
          width: 500,
          height: 60,
          x: 0,
          y: 460,
          toJSON: () => ({}),
        } as DOMRect;
      }
      return originalGetBoundingClientRect.call(this);
    };

    try {
      const files = [makeFile("a.ts"), makeFile("b.ts")];
      const result: DiffResult = {
        stale: false,
        whitespace_only_count: 0,
        files,
      };
      const diff = makeDiffStore({
        getDiff: () => result,
        getVisibleDiffFiles: () => files,
        getScrollTarget: () => ({
          path: "b.ts",
          line: 42,
          side: "right",
        }),
        consumeScrollTarget,
      });

      const { container } = renderDiffView(diff);
      const file = container.querySelector<HTMLElement>('[data-file-path="b.ts"]');
      const host = document.createElement("div");
      const shadowTarget = document.createElement("button");
      shadowTarget.dataset.diffPath = "b.ts";
      shadowTarget.dataset.diffNewLine = "42";
      file?.append(host);
      host.attachShadow({ mode: "open" }).append(shadowTarget);

      await waitFor(() => {
        expect(consumeScrollTarget).toHaveBeenCalled();
        expect(focus).toHaveBeenCalledWith({ preventScroll: true });
      });
    } finally {
      HTMLElement.prototype.focus = originalFocus;
      Element.prototype.getBoundingClientRect = originalGetBoundingClientRect;
    }
  });

  it("keeps a line scroll target pending until that line renders", async () => {
    const consumeScrollTarget = vi.fn();
    const originalGetBoundingClientRect = Element.prototype.getBoundingClientRect;
    Element.prototype.getBoundingClientRect = function () {
      if (this instanceof HTMLElement && this.classList.contains("kit-scrollbox__viewport")) {
        return {
          top: 100,
          bottom: 500,
          left: 0,
          right: 500,
          width: 500,
          height: 400,
          x: 0,
          y: 100,
          toJSON: () => ({}),
        } as DOMRect;
      }
      if (this instanceof HTMLElement && this.dataset.filePath === "b.ts") {
        return {
          top: 120,
          bottom: 180,
          left: 0,
          right: 500,
          width: 500,
          height: 60,
          x: 0,
          y: 120,
          toJSON: () => ({}),
        } as DOMRect;
      }
      return originalGetBoundingClientRect.call(this);
    };

    try {
      const files = [makeFile("a.ts"), makeFile("b.ts")];
      const result: DiffResult = {
        stale: false,
        whitespace_only_count: 0,
        files,
      };
      const diff = makeDiffStore({
        getDiff: () => result,
        getVisibleDiffFiles: () => files,
        getScrollTarget: () => ({
          path: "b.ts",
          line: 42,
          side: "right",
        }),
        consumeScrollTarget,
      });

      renderDiffView(diff);
      await Promise.resolve();

      expect(consumeScrollTarget).not.toHaveBeenCalled();
    } finally {
      Element.prototype.getBoundingClientRect = originalGetBoundingClientRect;
    }
  });

  it("consumes an unreachable line target after bounded retries", async () => {
    const consumeScrollTarget = vi.fn();
    const clearScrolling = vi.fn();
    const originalGetBoundingClientRect = Element.prototype.getBoundingClientRect;
    let scrollTarget: DiffScrollTarget | null = {
      path: "b.ts",
      line: 42,
      side: "right",
    };
    let rafId = 0;

    vi.stubGlobal("requestAnimationFrame", (callback: FrameRequestCallback) => {
      const id = ++rafId;
      queueMicrotask(() => callback(performance.now()));
      return id;
    });
    vi.stubGlobal("cancelAnimationFrame", vi.fn());

    Element.prototype.getBoundingClientRect = function () {
      if (this instanceof HTMLElement && this.classList.contains("kit-scrollbox__viewport")) {
        return {
          top: 100,
          bottom: 500,
          left: 0,
          right: 500,
          width: 500,
          height: 400,
          x: 0,
          y: 100,
          toJSON: () => ({}),
        } as DOMRect;
      }
      if (this instanceof HTMLElement && this.dataset.filePath === "b.ts") {
        return {
          top: 120,
          bottom: 180,
          left: 0,
          right: 500,
          width: 500,
          height: 60,
          x: 0,
          y: 120,
          toJSON: () => ({}),
        } as DOMRect;
      }
      return originalGetBoundingClientRect.call(this);
    };

    try {
      const files = [makeFile("a.ts"), makeFile("b.ts")];
      const result: DiffResult = {
        stale: false,
        whitespace_only_count: 0,
        files,
      };
      const diff = makeDiffStore({
        getDiff: () => result,
        getVisibleDiffFiles: () => files,
        getScrollTarget: () => scrollTarget,
        consumeScrollTarget: () => {
          scrollTarget = null;
          consumeScrollTarget();
        },
        clearScrolling,
      });

      renderDiffView(diff);

      await waitFor(() => {
        expect(consumeScrollTarget).toHaveBeenCalledOnce();
        expect(clearScrolling).toHaveBeenCalledOnce();
      });
    } finally {
      vi.unstubAllGlobals();
      Element.prototype.getBoundingClientRect = originalGetBoundingClientRect;
    }
  });
});
