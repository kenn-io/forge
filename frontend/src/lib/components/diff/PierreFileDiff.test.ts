import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/svelte";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";
import type { DiffLineAnnotation, FileDiffOptions, Virtualizer } from "@pierre/diffs";
import type { DiffFile } from "../../api/types.js";

type LoadFileContextCallbacks = {
  readonly onSuccess: (context: { readonly oldText: string; readonly newText: string }) => void;
  readonly onFailure: (message: string) => void;
  readonly onSettled: () => void;
};

type GlobalWithCSSStyleSheet = {
  CSSStyleSheet?: {
    prototype: CSSStyleSheet & { replaceSync?: (text: string) => void };
  };
};

let originalReplaceSync: ((text: string) => void) | undefined;
let PierreFileDiff: typeof import("./PierreFileDiffRuntimeHarness.svelte").default;

beforeAll(async () => {
  const styleSheetPrototype = (globalThis as GlobalWithCSSStyleSheet).CSSStyleSheet?.prototype;
  originalReplaceSync = styleSheetPrototype?.replaceSync;
  if (styleSheetPrototype) {
    styleSheetPrototype.replaceSync ??= function replaceSync(): void {};
  }
  ({ default: PierreFileDiff } = await import("./PierreFileDiffRuntimeHarness.svelte"));
});

afterAll(() => {
  const styleSheetPrototype = (globalThis as GlobalWithCSSStyleSheet).CSSStyleSheet?.prototype;
  if (!styleSheetPrototype) return;
  if (originalReplaceSync) {
    styleSheetPrototype.replaceSync = originalReplaceSync;
  } else {
    Reflect.deleteProperty(styleSheetPrototype, "replaceSync");
  }
});

const pierre = (() => {
  const counts = {
    cleanUp: 0,
    expand: 0,
    render: 0,
    virtualized: 0,
  };
  let renderResults: boolean[] = [];
  let shadowHtml: string | undefined;
  let events: string[] = [];
  let lastExpansion:
    | {
        direction: unknown;
        expansionLineCount: number | undefined;
        hunkIndex: number;
      }
    | undefined;
  let lastOptions: FileDiffOptions<unknown, undefined> | undefined;
  let lastVirtualizer: unknown;
  const cleanUp = () => {
    counts.cleanUp += 1;
  };
  const renderDiff = (props?: { fileContainer?: HTMLElement }) => {
    counts.render += 1;
    const didRender = renderResults.shift() ?? true;
    events.push(`render:${String(didRender)}`);
    if (didRender && props?.fileContainer) {
      const root = props.fileContainer.shadowRoot ?? props.fileContainer.attachShadow({ mode: "open" });
      root.innerHTML =
        shadowHtml ??
        `
        <pre data-diff-type="unified">
          <code data-unified>
            <div data-gutter>
              <div data-line-index="0" data-line-type="change-addition"></div>
            </div>
            <div data-content>
              <div data-line data-line-index="0" data-line-type="change-addition">func newName() {}</div>
            </div>
          </code>
          <div data-separator data-expand-index="0">
            <button type="button" data-expand-button data-expand-down>expand</button>
          </div>
        </pre>
      `;
    }
    return didRender;
  };
  const metadata = {
    additionLines: ["new line\n"],
    deletionLines: ["old line\n"],
    hunks: [
      {
        collapsedBefore: 0,
        hunkSpecs: "@@ -1,2 +1,2 @@",
      },
    ],
  };
  let parsedMetadata = metadata;
  class FileDiff {
    constructor(options?: FileDiffOptions<unknown, undefined>) {
      lastOptions = options;
    }
    cleanUp = cleanUp;
    expandHunk = (hunkIndex: number, direction: unknown, expansionLineCount?: number) => {
      counts.expand += 1;
      events.push("expand");
      lastExpansion = { direction, expansionLineCount, hunkIndex };
    };
    getLineIndex = (lineNumber: number): [number, number] => [lineNumber, lineNumber];
    render = renderDiff;
    setOptions = (options?: FileDiffOptions<unknown, undefined>) => {
      lastOptions = options;
    };
    setMetrics = () => {};
    setSelectedLines = () => {};
    setThemeType = () => {};
  }
  class VirtualizedFileDiff extends FileDiff {
    constructor(options?: FileDiffOptions<unknown, undefined>, virtualizer?: unknown) {
      super(options);
      counts.virtualized += 1;
      lastVirtualizer = virtualizer;
    }
  }
  return {
    cleanUp,
    cleanUpCount: () => counts.cleanUp,
    expandCount: () => counts.expand,
    events: () => [...events],
    FileDiff,
    lastExpansion: () => lastExpansion,
    lastOptions: () => lastOptions,
    lastVirtualizer: () => lastVirtualizer,
    metadata,
    parsePatchFiles: () => [{ files: [parsedMetadata] }],
    processFile: () => parsedMetadata,
    renderDiff,
    renderCount: () => counts.render,
    reset: () => {
      counts.cleanUp = 0;
      counts.expand = 0;
      counts.render = 0;
      counts.virtualized = 0;
      lastExpansion = undefined;
      events = [];
      renderResults = [];
      shadowHtml = undefined;
      lastOptions = undefined;
      lastVirtualizer = undefined;
      parsedMetadata = metadata;
    },
    setMetadata: (next: typeof metadata) => {
      parsedMetadata = next;
    },
    setRenderResults: (results: boolean[]) => {
      renderResults = [...results];
    },
    setShadowHtml: (html: string | undefined) => {
      shadowHtml = html;
    },
    virtualizedCount: () => counts.virtualized,
    VirtualizedFileDiff,
  };
})();

vi.doMock("@pierre/diffs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@pierre/diffs")>();
  return {
    ...actual,
    FileDiff: pierre.FileDiff,
    parsePatchFiles: pierre.parsePatchFiles,
    processFile: pierre.processFile,
    VirtualizedFileDiff: pierre.VirtualizedFileDiff,
  };
});

const workerPool = (() => {
  let current: unknown;
  return {
    get: () => current,
    reset: () => {
      current = undefined;
    },
    set: (pool: unknown) => {
      current = pool;
    },
  };
})();

function makeBusyWorkerPool(): unknown {
  return {
    getStats: () => ({ activeTasks: 0, queuedTasks: 1 }),
    subscribeToStatChanges: () => () => {},
  };
}

vi.doMock("./pierre-worker-pool.js", async () => {
  const { Context, Layer } = await import("effect");
  class PierreDiffWorkerPool extends Context.Service<PierreDiffWorkerPool, { readonly pool: unknown }>()(
    "test/PierreDiffWorkerPool",
  ) {}
  return {
    diffTokenizeMaxLineLength: 180,
    PierreDiffWorkerPool,
    PierreDiffWorkerPoolLive: Layer.succeed(PierreDiffWorkerPool)({
      get pool() {
        return workerPool.get();
      },
    }),
    syntaxHighlightingDisabledForAutomation: () => false,
  };
});

function makeFile(): DiffFile {
  return {
    path: "src/foo.ts",
    old_path: "src/foo.ts",
    status: "modified",
    is_binary: false,
    is_whitespace_only: false,
    is_generated: false,
    additions: 1,
    deletions: 1,
    patch: `diff --git a/src/foo.ts b/src/foo.ts
--- a/src/foo.ts
+++ b/src/foo.ts
@@ -1,2 +1,2 @@
 line 1
-old line
+new line
`,
    hunks: [
      {
        old_start: 1,
        old_count: 2,
        new_start: 1,
        new_count: 2,
        lines: [
          {
            type: "context",
            content: "line 1",
            old_num: 1,
            new_num: 1,
          },
          { type: "delete", content: "old line", old_num: 2 },
          { type: "add", content: "new line", new_num: 2 },
        ],
      },
    ],
  };
}

function makePatchOnlyFile(): DiffFile {
  return {
    ...makeFile(),
    status: "added",
    old_path: "",
    deletions: 0,
    patch: "@@ -0,0 +1,1 @@\n+export const patchOnly = true;\n",
    hunks: [],
  };
}

function makeMetadataOnlyFile(): DiffFile {
  return {
    ...makeFile(),
    path: "src/new.ts",
    old_path: "src/old.ts",
    status: "renamed",
    additions: 0,
    deletions: 0,
    patch: [
      "diff --git a/src/old.ts b/src/new.ts",
      "similarity index 100%",
      "rename from src/old.ts",
      "rename to src/new.ts",
      "",
    ].join("\n"),
    hunks: [],
  };
}

function makeSyntaxStateGapFile(): DiffFile {
  const path = "src/example.test.ts";
  return {
    ...makeFile(),
    path,
    old_path: path,
    additions: 4,
    deletions: 0,
    patch: `diff --git a/${path} b/${path}
--- a/${path}
+++ b/${path}
@@ -10,3 +10,4 @@ function render() {
 const html = \`
+  <span>new</span>
   <div>
@@ -80,2 +81,4 @@ afterRender();
+vi.doMock("./worker", () => ({
+  run: () => undefined,
+}));
 function makeFile() {}
`,
    hunks: [
      {
        old_start: 10,
        old_count: 3,
        new_start: 10,
        new_count: 4,
        section: "function render() {",
        lines: [
          { type: "context", content: "const html = `", old_num: 10, new_num: 10 },
          { type: "add", content: "  <span>new</span>", new_num: 11 },
          { type: "context", content: "  <div>", old_num: 11, new_num: 12 },
        ],
      },
      {
        old_start: 80,
        old_count: 2,
        new_start: 81,
        new_count: 4,
        section: "afterRender();",
        lines: [
          { type: "add", content: 'vi.doMock("./worker", () => ({', new_num: 81 },
          { type: "add", content: "  run: () => undefined,", new_num: 82 },
          { type: "add", content: "}));", new_num: 83 },
          { type: "context", content: "function makeFile() {}", old_num: 80, new_num: 84 },
        ],
      },
    ],
  };
}

describe("PierreFileDiff", () => {
  afterEach(() => {
    vi.useRealTimers();
    cleanup();
    pierre.reset();
    workerPool.reset();
  });

  it("uses Pierre virtualized diffs when a viewer virtualizer is provided", async () => {
    const virtualizer = { type: "simple" };

    render(PierreFileDiff, {
      props: { file: makeFile(), virtualizer: virtualizer as never },
    });

    await waitFor(() => {
      expect(pierre.renderCount()).toBe(1);
    });

    expect(pierre.virtualizedCount()).toBe(1);
    expect(pierre.lastVirtualizer()).toEqual(virtualizer);
  });

  it("retries when Pierre declines an initial render attempt", async () => {
    pierre.setRenderResults([false, true]);

    render(PierreFileDiff, {
      props: { file: makeFile() },
    });

    await waitFor(() => {
      expect(pierre.renderCount()).toBe(2);
    });
  });

  it("renders patch text even when structured hunks are absent", async () => {
    render(PierreFileDiff, {
      props: { file: makePatchOnlyFile() },
    });

    await waitFor(() => {
      expect(pierre.renderCount()).toBe(1);
    });

    expect(document.querySelector(".kit-pierre-diff__empty")).toBeNull();
  });

  it("falls back to sparse rendering when syntax full-context loading fails", async () => {
    const loadFileContext = vi.fn(
      (callbacks: { readonly onFailure: (message: string) => void; readonly onSettled: () => void }) => {
        callbacks.onFailure("preview failed");
        callbacks.onSettled();
      },
    );

    render(PierreFileDiff, {
      props: { file: makeSyntaxStateGapFile(), loadFileContext },
    });

    await waitFor(() => {
      expect(loadFileContext).toHaveBeenCalled();
    });

    await waitFor(() => {
      expect(document.querySelector(".kit-pierre-diff__context-error")?.textContent).toContain("preview failed");
      expect(pierre.renderCount()).toBe(1);
    });
  });

  it("prefetches syntax context for an offscreen virtualized diff", async () => {
    const { default: PierreFileDiff } = await import("./PierreFileDiffRuntimeHarness.svelte");
    const loadFileContext = vi.fn((callbacks: LoadFileContextCallbacks) => {
      callbacks.onSuccess({ oldText: "old context", newText: "new context" });
      callbacks.onSettled();
    });

    render(PierreFileDiff, {
      props: {
        file: makeSyntaxStateGapFile(),
        active: false,
        contextPrefetchIdentity: "diff-a",
        loadFileContext,
        virtualizer: {} as Virtualizer,
      },
    });

    await waitFor(() => expect(loadFileContext).toHaveBeenCalledOnce());
  });

  it("keeps an active syntax-gap diff hidden while scheduled context is pending", async () => {
    const { default: PierreFileDiff } = await import("./PierreFileDiffRuntimeHarness.svelte");
    let complete = (): void => {};
    const loadFileContext = vi.fn((callbacks: LoadFileContextCallbacks) => {
      complete = () => {
        callbacks.onSuccess({ oldText: "old context", newText: "new context" });
        callbacks.onSettled();
      };
    });

    render(PierreFileDiff, {
      props: {
        file: makeSyntaxStateGapFile(),
        active: true,
        contextPrefetchIdentity: "diff-a",
        loadFileContext,
      },
    });

    await waitFor(() => expect(loadFileContext).toHaveBeenCalledOnce());

    expect(pierre.renderCount()).toBe(0);
    expect(document.querySelector(".kit-pierre-diff__loading")).not.toBeNull();

    complete();

    await waitFor(() => {
      expect(pierre.renderCount()).toBe(1);
      expect(document.querySelector(".kit-pierre-diff__loading")).toBeNull();
    });
  });

  it("reports a failed background prefetch after the file becomes active", async () => {
    const { default: PierreFileDiff } = await import("./PierreFileDiffRuntimeHarness.svelte");
    let fail = (): void => {};
    const virtualizer = {} as Virtualizer;
    const loadFileContext = vi.fn((callbacks: LoadFileContextCallbacks) => {
      fail = () => {
        callbacks.onFailure("visible preview failed");
        callbacks.onSettled();
      };
    });
    const view = render(PierreFileDiff, {
      props: {
        file: makeSyntaxStateGapFile(),
        active: false,
        contextPrefetchIdentity: "diff-a",
        loadFileContext,
        virtualizer,
      },
    });
    await waitFor(() => expect(loadFileContext).toHaveBeenCalledOnce());

    await view.rerender({
      file: makeSyntaxStateGapFile(),
      active: true,
      contextPrefetchIdentity: "diff-a",
      loadFileContext,
      virtualizer,
    });
    fail();

    await waitFor(() => {
      expect(document.querySelector(".kit-pierre-diff__context-error")?.textContent).toContain(
        "visible preview failed",
      );
    });
  });

  it("retries a failed speculative prefetch after the file becomes active", async () => {
    const { default: PierreFileDiff } = await import("./PierreFileDiffRuntimeHarness.svelte");
    let attempts = 0;
    const loadFileContext = vi.fn((callbacks: LoadFileContextCallbacks) => {
      attempts += 1;
      if (attempts === 1) {
        callbacks.onFailure("temporary preview failure");
      } else {
        callbacks.onSuccess({ oldText: "old context", newText: "new context" });
      }
      callbacks.onSettled();
    });
    const view = render(PierreFileDiff, {
      props: {
        file: makeSyntaxStateGapFile(),
        active: false,
        contextPrefetchIdentity: "diff-a",
        loadFileContext,
        virtualizer: {} as Virtualizer,
      },
    });

    await waitFor(() => expect(loadFileContext).toHaveBeenCalledOnce());
    expect(document.querySelector(".kit-pierre-diff__context-error")).toBeNull();
    await view.rerender({
      file: makeSyntaxStateGapFile(),
      active: true,
      contextPrefetchIdentity: "diff-a",
      loadFileContext,
      virtualizer: {} as Virtualizer,
    });

    await waitFor(() => expect(loadFileContext).toHaveBeenCalledTimes(2));
    expect(document.querySelector(".kit-pierre-diff__context-error")).toBeNull();
  });

  it("loads manual context expansion without waiting for proactive prefetch", async () => {
    const { default: PierreFileDiff } = await import("./PierreFileDiffRuntimeHarness.svelte");
    const loadFileContext = vi.fn((callbacks: LoadFileContextCallbacks) => {
      callbacks.onSuccess({ oldText: "old context", newText: "new context" });
      callbacks.onSettled();
    });
    render(PierreFileDiff, {
      props: {
        file: makeSyntaxStateGapFile(),
        active: false,
        contextPrefetchIdentity: "diff-a",
        loadFileContext,
        virtualizer: {} as Virtualizer,
      },
    });

    const expandButton = await waitFor(() => {
      const button = document
        .querySelector(".kit-pierre-diff__container")
        ?.shadowRoot?.querySelector<HTMLElement>("[data-expand-button]");
      expect(button).toBeTruthy();
      return button!;
    });
    await fireEvent.click(expandButton);

    await waitFor(() => expect(loadFileContext).toHaveBeenCalledOnce());
  });

  it("Retry reloads failed context and replays the expansion the user asked for", async () => {
    const loadFileContext = vi.fn((callbacks: LoadFileContextCallbacks) => {
      if (loadFileContext.mock.calls.length === 1) callbacks.onFailure("context unavailable");
      else callbacks.onSuccess({ oldText: "line 1\nold line\n", newText: "line 1\nnew line\n" });
      callbacks.onSettled();
    });
    render(PierreFileDiff, { props: { file: makeFile(), loadFileContext } });
    const expandButton = await waitFor(() => {
      const button = document
        .querySelector(".kit-pierre-diff__container")
        ?.shadowRoot?.querySelector<HTMLElement>("[data-expand-button]");
      expect(button).toBeTruthy();
      return button!;
    });
    await fireEvent.click(expandButton);
    const alert = await waitFor(() => {
      const node = document.querySelector<HTMLElement>(".kit-pierre-diff__context-error");
      expect(node?.textContent).toContain("context unavailable");
      return node!;
    });
    expect(pierre.expandCount()).toBe(0);

    await fireEvent.click(within(alert).getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(pierre.expandCount()).toBe(1));
    expect(loadFileContext).toHaveBeenCalledTimes(2);
    expect(pierre.lastExpansion()).toEqual({ direction: "down", expansionLineCount: undefined, hunkIndex: 0 });
    expect(document.querySelector(".kit-pierre-diff__context-error")).toBeNull();
  });

  it("shows the empty textual state for metadata-only patches", async () => {
    pierre.setMetadata({
      ...pierre.metadata,
      additionLines: [],
      deletionLines: [],
      hunks: [],
    });

    render(PierreFileDiff, {
      props: { file: makeMetadataOnlyFile() },
    });

    await waitFor(() => {
      expect(document.querySelector(".kit-pierre-diff__empty")).not.toBeNull();
    });

    expect(pierre.renderCount()).toBe(0);
  });

  it("replays context expansion after a deferred full-context render", async () => {
    const loadFileContext = vi.fn(
      (callbacks: {
        readonly onSuccess: (context: { readonly oldText: string; readonly newText: string }) => void;
        readonly onSettled: () => void;
      }) => {
        callbacks.onSuccess({ oldText: "line 1\nold line\n", newText: "line 1\nnew line\n" });
        callbacks.onSettled();
      },
    );
    const hadCancelAnimationFrame = "cancelAnimationFrame" in globalThis;
    const hadRequestAnimationFrame = "requestAnimationFrame" in globalThis;
    const originalCancelAnimationFrame = globalThis.cancelAnimationFrame;
    const originalRequestAnimationFrame = globalThis.requestAnimationFrame;
    const frameCallbacks: FrameRequestCallback[] = [];
    globalThis.requestAnimationFrame = ((callback: FrameRequestCallback) => {
      frameCallbacks.push(callback);
      return frameCallbacks.length;
    }) as typeof requestAnimationFrame;
    globalThis.cancelAnimationFrame = (() => {}) as typeof cancelAnimationFrame;
    pierre.setRenderResults([true, false, true, true]);

    try {
      render(PierreFileDiff, {
        props: { file: makeFile(), loadFileContext },
      });

      const expandButton = await waitFor(() => {
        const button = document
          .querySelector(".kit-pierre-diff__container")
          ?.shadowRoot?.querySelector<HTMLElement>("[data-expand-button]");
        expect(button).toBeTruthy();
        return button!;
      });

      await fireEvent.click(expandButton);

      for (const callback of frameCallbacks.splice(0)) {
        callback(performance.now());
      }

      await waitFor(() => {
        expect(pierre.expandCount()).toBe(1);
      });
      const events = pierre.events();
      const failedRenderIndex = events.indexOf("render:false");
      const replayRenderIndex = events.findIndex(
        (event, index) => index > failedRenderIndex && event === "render:true",
      );
      const expandIndex = events.indexOf("expand");
      expect(failedRenderIndex).toBeGreaterThan(-1);
      expect(replayRenderIndex).toBeGreaterThan(failedRenderIndex);
      expect(expandIndex).toBeGreaterThan(replayRenderIndex);
      expect(pierre.lastExpansion()).toEqual({
        direction: "down",
        expansionLineCount: undefined,
        hunkIndex: 0,
      });
      expect(loadFileContext).toHaveBeenCalledTimes(1);
    } finally {
      if (hadRequestAnimationFrame) {
        globalThis.requestAnimationFrame = originalRequestAnimationFrame;
      } else {
        delete (globalThis as { requestAnimationFrame?: unknown }).requestAnimationFrame;
      }
      if (hadCancelAnimationFrame) {
        globalThis.cancelAnimationFrame = originalCancelAnimationFrame;
      } else {
        delete (globalThis as { cancelAnimationFrame?: unknown }).cancelAnimationFrame;
      }
    }
  });

  it("logs virtualized render geometry when diff debugging is enabled", async () => {
    window.localStorage.setItem("kit-ui:debug:diff", "1");
    const debugSpy = vi.spyOn(console, "debug").mockImplementation(() => {});

    try {
      render(PierreFileDiff, {
        props: { file: makeFile(), virtualizer: { type: "simple" } as never },
      });

      const call = await waitFor(() => {
        const found = debugSpy.mock.calls.find(
          ([tag, message]) => tag === "[kit-ui:diff]" && message === "virtualized post-render",
        );
        expect(found).toBeTruthy();
        return found!;
      });
      expect(call[2]).toMatchObject({ path: "src/foo.ts" });
      expect(call[2]).toHaveProperty("believedTop");
      expect(call[2]).toHaveProperty("renderRange");
    } finally {
      debugSpy.mockRestore();
      window.localStorage.removeItem("kit-ui:debug:diff");
    }
  });

  it("passes split diff style to Pierre when side-by-side mode is enabled", async () => {
    render(PierreFileDiff, {
      props: { file: makeFile(), viewMode: "split" },
    });

    await waitFor(() => {
      expect(pierre.renderCount()).toBe(1);
    });

    expect(pierre.lastOptions()?.diffStyle).toBe("split");
  });

  it("caps syntax tokenization line length for Pierre renders", async () => {
    const { diffTokenizeMaxLineLength } = await import("./pierre-worker-pool.js");

    render(PierreFileDiff, {
      props: { file: makeFile() },
    });

    await waitFor(() => {
      expect(pierre.renderCount()).toBe(1);
    });

    expect(pierre.lastOptions()?.tokenizeMaxLineLength).toBe(diffTokenizeMaxLineLength);
  });

  it("keeps shown content visible when a later post-render has no highlighted spans", async () => {
    workerPool.set(makeBusyWorkerPool());
    pierre.setShadowHtml(`
      <pre data-diff-type="unified">
        <code data-unified>
          <div data-gutter>
            <div data-line-index="0" data-line-type="change-addition"></div>
          </div>
          <div data-content>
            <div data-line data-line-index="0" data-line-type="change-addition">
              <span style="color: red">func newName() {}</span>
            </div>
          </div>
        </code>
      </pre>
    `);

    render(PierreFileDiff, {
      props: { file: makeFile() },
    });

    const shell = await waitFor(() => {
      const el = document.querySelector(".kit-pierre-diff__shell");
      expect(el?.getAttribute("aria-busy")).toBe("false");
      return el!;
    });

    // Simulate a scroll-driven Pierre re-render whose rendered window has no
    // highlighted spans yet while the shared worker pool is still busy.
    const container = document.querySelector<HTMLElement>(".kit-pierre-diff__container")!;
    for (const span of container.shadowRoot?.querySelectorAll("[data-line] span[style]") ?? []) {
      span.removeAttribute("style");
    }
    pierre.lastOptions()?.onPostRender?.(container, undefined as never, "update" as never);
    await new Promise((resolve) => setTimeout(resolve, 0));

    expect(shell.getAttribute("aria-busy")).toBe("false");
    expect(document.querySelector(".kit-pierre-diff__loading")).toBeNull();
  });

  it("shows plain-text diffs without waiting for the shared highlight pool to drain", async () => {
    workerPool.set(makeBusyWorkerPool());

    render(PierreFileDiff, {
      props: { file: { ...makeFile(), path: "notes.txt", old_path: "notes.txt" } },
    });

    await waitFor(() => {
      expect(pierre.renderCount()).toBe(1);
      expect(document.querySelector(".kit-pierre-diff__shell")?.getAttribute("aria-busy")).toBe("false");
    });

    expect(document.querySelector(".kit-pierre-diff__loading")).toBeNull();
  });

  it("shows massive diffs beyond the tokenize cap without waiting for the highlight pool", async () => {
    workerPool.set(makeBusyWorkerPool());
    // Pierre forces plain-text rendering past DEFAULT_TOKENIZE_MAX_LENGTH
    // (100k lines), so styled spans never appear for this file either.
    pierre.setMetadata({
      ...pierre.metadata,
      additionLines: Array.from({ length: 100_001 }, () => "line\n"),
    });

    render(PierreFileDiff, {
      props: { file: makeFile() },
    });

    await waitFor(() => {
      expect(pierre.renderCount()).toBe(1);
      expect(document.querySelector(".kit-pierre-diff__shell")?.getAttribute("aria-busy")).toBe("false");
    });

    expect(document.querySelector(".kit-pierre-diff__loading")).toBeNull();
  });

  it("rerenders when annotation metadata changes without moving lines", async () => {
    const file = makeFile();
    const firstAnnotations: DiffLineAnnotation<unknown>[] = [
      {
        side: "additions",
        lineNumber: 2,
        metadata: { id: "thread-1", body: "old body", canReply: false },
      },
    ];
    const nextAnnotations: DiffLineAnnotation<unknown>[] = [
      {
        side: "additions",
        lineNumber: 2,
        metadata: { id: "thread-1", body: "new body", canReply: true },
      },
    ];

    const { rerender } = render(PierreFileDiff, {
      props: { file, lineAnnotations: firstAnnotations },
    });

    await waitFor(() => {
      expect(pierre.renderCount()).toBe(1);
    });

    await rerender({ file, lineAnnotations: nextAnnotations });

    await waitFor(() => {
      expect(pierre.renderCount()).toBe(2);
    });
  });

  it("does not rerender when transient annotation metadata changes", async () => {
    const file = makeFile();

    const { rerender } = render(PierreFileDiff, {
      props: { file },
    });

    await waitFor(() => {
      expect(pierre.renderCount()).toBe(1);
    });

    await rerender({
      file,
      selectedRange: { start: 2, end: 2, side: "additions" },
      transientLineAnnotation: {
        side: "additions",
        lineNumber: 2,
        metadata: { id: "composer:additions:2", body: "draft text" },
      },
    });
    await Promise.resolve();

    expect(pierre.renderCount()).toBe(1);
  });
});
