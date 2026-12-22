<script lang="ts">
  import { FileTree, preparePresortedFileTreeInput } from "@pierre/trees";
  import type { FileTreeOptions } from "@pierre/trees";
  import { Effect, FiberHandle } from "effect";
  import { onMount, untrack } from "svelte";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { makeAnimationFrameScheduler } from "../../browser/animation-frame.js";
  import { observeResize } from "../../browser/observers.js";
  import type { DiffFile } from "../../api/types.js";
  import type { FileTreeEntry, FileTreeRowTextDecoration } from "./file-tree-entry.js";

  type TreeGitStatus = NonNullable<FileTreeOptions["gitStatus"]>[number];
  type TreeRowDecoration = NonNullable<FileTreeOptions["renderRowDecoration"]>;

  const VIRTUALIZED_INITIAL_VISIBLE_ROWS = 40;
  const VIRTUALIZED_OVERSCAN = 12;
  const SCROLL_SETTLE_DELAY_MS = 100;

  interface Props {
    files: readonly DiffFile[] | null | undefined;
    entries?: readonly FileTreeEntry[] | null | undefined;
    selectedPath?: string | null;
    selectedPathRevealKey?: number;
    ariaLabel?: string;
    virtualized?: boolean;
    decorationKey?: unknown;
    getRowDecoration?: ((path: string) => FileTreeRowTextDecoration | null) | undefined;
    onSelect?: (path: string) => void;
    onVisiblePathsChange?: ((paths: readonly string[]) => void) | undefined;
  }

  const {
    files,
    entries = undefined,
    selectedPath = null,
    selectedPathRevealKey = 0,
    ariaLabel = "Changed files",
    virtualized = false,
    decorationKey = undefined,
    getRowDecoration = undefined,
    onSelect,
    onVisiblePathsChange = undefined,
  }: Props = $props();
  const runtime = getAppRuntime();

  let host: HTMLElement | undefined = $state();
  let tree: FileTree | undefined;
  let renderedStructureKey = "";
  let renderedGitStatusKey = "";
  let syncingSelection = false;
  let selectedPathForFrame: string | undefined;
  let cancelSelectedPathFrame = (): void => {};
  let requestSelectedPathFrame = (): boolean => false;
  let lastSelectedPathRevealKey: number | null = null;
  let lastEmittedVisiblePathsKey = "";
  let currentEntryDecorations = new Map<string, FileTreeRowTextDecoration>();
  let currentGetRowDecoration: ((path: string) => FileTreeRowTextDecoration | null) | undefined;
  let currentOnVisiblePathsChange: ((paths: readonly string[]) => void) | undefined;

  const safeEntries = $derived.by<FileTreeEntry[]>(() => {
    if (entries) return [...entries];
    return (files ?? []).map((file) => ({
      path: file.path,
      status: file.status === "copied" ? "renamed" : file.status,
    }));
  });
  const treePaths = $derived(safeEntries.map((file) => file.path));
  const treeStructureKey = $derived(`${virtualized ? "v" : "f"}\0${treePaths.join("\0")}`);
  const treeGitStatus = $derived(
    safeEntries.flatMap((file): TreeGitStatus[] =>
      file.status
        ? [
            {
              path: file.path,
              status: file.status,
            },
          ]
        : [],
    ),
  );
  const treeGitStatusKey = $derived(treeGitStatus.map((item) => `${item.path}:${item.status}`).join("\0"));
  const entryDecorations = $derived.by(() => {
    const map = new Map<string, FileTreeRowTextDecoration>();
    for (const file of safeEntries) {
      if (!file.decoration) continue;
      map.set(file.path, {
        text: file.decoration,
        ...(file.decorationTitle ? { title: file.decorationTitle } : {}),
      });
    }
    return map;
  });

  const treeUnsafeCSS = `
      [data-type='item'] {
        box-sizing: border-box;
        max-width: calc(100% - var(--trees-item-margin-x) * 2);
        overflow: hidden;
      }
      [data-item-section='icon'],
      [data-item-section='git'],
      [data-item-section='decoration'],
      [data-item-section='action'] {
        flex-shrink: 0;
      }
      [data-item-section='decoration'] {
        max-width: 4ch;
        overflow: hidden;
        color: var(--text-muted);
        text-overflow: ellipsis;
      }
      [data-item-section='content'] {
        flex: 1 1 auto;
        max-width: none;
      }
      [data-truncate-group-container='middle'],
      [data-truncate-container],
      [data-truncate-grid] {
        width: 100%;
        max-width: 100%;
      }
      [data-truncate-group-container='middle'] > div {
        min-width: 0;
        overflow: hidden;
      }
      /* Fractional zoom can round a single measured line above 1lh.
         Real overflow wraps the hidden measurement text to at least 2lh. */
      @container measure (height < 1.5lh) {
        [data-truncate-marker] {
          opacity: 0;
        }
      }
      [data-item-git-status='deleted'] [data-item-section='content'] {
        text-decoration: line-through;
        opacity: 0.7;
      }
    `;

  function resolveRowDecoration(path: string): FileTreeRowTextDecoration | null {
    const external = currentGetRowDecoration?.(path);
    if (external?.text) return external;
    return currentEntryDecorations.get(path) ?? null;
  }

  const lookupRowDecoration: TreeRowDecoration = (context) => {
    if (context.row.kind !== "file") return null;
    const decoration = resolveRowDecoration(context.item.path);
    if (!decoration?.text) return null;
    return {
      text: decoration.text,
      ...(decoration.title && { title: decoration.title }),
    };
  };

  onMount(() => {
    const execution = runtime.runCommand(
      Effect.scoped(
        Effect.gen(function* () {
          const scheduler = yield* makeAnimationFrameScheduler(
            Effect.sync(() => {
              const path = selectedPathForFrame;
              selectedPathForFrame = undefined;
              if (path) scrollPathIntoView(path);
            }),
          );
          requestSelectedPathFrame = scheduler.schedule;
          cancelSelectedPathFrame = scheduler.cancel;
          return yield* Effect.never;
        }),
      ),
      {
        operation: "own diff file tree selection reveal",
        safeContext: {},
        onFailure: () => {},
      },
    );
    return () => {
      execution.interrupt();
      cancelSelectedPathFrame();
    };
  });

  $effect(() => {
    currentOnVisiblePathsChange = onVisiblePathsChange;
  });

  $effect(() => {
    const activeHost = host;
    const nextStructureKey = treeStructureKey;
    if (!activeHost) return;

    const paths = untrack(() => treePaths);
    const gitStatus = untrack(() => treeGitStatus);
    const gitStatusKey = untrack(() => treeGitStatusKey);
    const isVirtualized = untrack(() => virtualized);
    currentEntryDecorations = untrack(() => entryDecorations);
    currentGetRowDecoration = untrack(() => getRowDecoration);
    currentOnVisiblePathsChange = untrack(() => onVisiblePathsChange);

    const preparedTreeInput = preparePresortedFileTreeInput(paths);
    const nextTree = new FileTree({
      preparedInput: preparedTreeInput,
      initialExpansion: "open",
      initialVisibleRowCount: isVirtualized ? VIRTUALIZED_INITIAL_VISIBLE_ROWS : Math.max(100, paths.length * 4),
      overscan: isVirtualized ? VIRTUALIZED_OVERSCAN : Math.max(100, paths.length * 4),
      flattenEmptyDirectories: true,
      density: "compact",
      icons: { set: "complete", colored: false },
      gitStatus,
      renderRowDecoration: lookupRowDecoration,
      onSelectionChange: handleTreeSelection,
      unsafeCSS: treeUnsafeCSS,
    });
    tree = nextTree;
    renderedStructureKey = nextStructureKey;
    renderedGitStatusKey = gitStatusKey;
    lastEmittedVisiblePathsKey = "";
    untrack(() => {
      nextTree.render({ fileTreeContainer: activeHost });
      syncSelectedPath();
    });

    let observerExecution: ReturnType<typeof runtime.runCommand> | undefined;
    if (currentOnVisiblePathsChange) {
      untrack(() => {
        emitVisiblePaths(nextTree, activeHost, isVirtualized);
      });
      observerExecution = untrack(() =>
        runtime.runCommand(
          Effect.scoped(observeVisiblePaths(nextTree, activeHost, isVirtualized)),
          {
            operation: "observe visible file tree rows",
            safeContext: {},
            onFailure: () => {},
          },
        ),
      );
    }

    return () => {
      observerExecution?.interrupt();
      nextTree.cleanUp();
      if (tree === nextTree) {
        tree = undefined;
        renderedStructureKey = "";
        renderedGitStatusKey = "";
      }
    };
  });

  $effect(() => {
    const nextGitStatusKey = treeGitStatusKey;
    const nextGitStatus = treeGitStatus;
    if (!tree || renderedGitStatusKey === nextGitStatusKey) return;
    if (untrack(() => renderedStructureKey !== treeStructureKey)) return;
    tree.setGitStatus(nextGitStatus);
    renderedGitStatusKey = nextGitStatusKey;
  });

  $effect(() => {
    void decorationKey;
    const nextGetRowDecoration = getRowDecoration;
    const nextEntryDecorations = entryDecorations;
    currentGetRowDecoration = nextGetRowDecoration;
    currentEntryDecorations = nextEntryDecorations;
    if (!host || !tree) return;
    if (untrack(() => renderedStructureKey !== treeStructureKey)) return;
    const activeHost = host;
    const activeTree = tree;
    untrack(() => {
      if (!hasMountedDecorationChange(activeHost)) return;
      activeTree.render({ fileTreeContainer: activeHost });
    });
  });

  $effect(() => {
    syncSelectedPath();
  });

  function observeVisiblePaths(activeTree: FileTree, activeHost: HTMLElement, isVirtualized: boolean) {
    return Effect.gen(function* () {
      const frameScheduler = yield* makeAnimationFrameScheduler(
        Effect.sync(() => emitVisiblePaths(activeTree, activeHost, isVirtualized)),
      );
      const runScrollSettle = yield* FiberHandle.makeRuntime<never, never, void>();

      yield* Effect.acquireRelease(
        Effect.sync(() => activeTree.subscribe(() => frameScheduler.schedule())),
        (unsubscribe) => Effect.sync(() => unsubscribe()),
      );

      const scrollEl = activeHost.shadowRoot?.querySelector<HTMLElement>("[data-file-tree-virtualized-scroll='true']");
      if (scrollEl) {
        const onScroll = () => {
          runScrollSettle(
            Effect.sleep(`${SCROLL_SETTLE_DELAY_MS} millis`).pipe(
              Effect.andThen(Effect.sync(() => emitVisiblePaths(activeTree, activeHost, isVirtualized))),
            ),
          );
        };
        yield* Effect.acquireRelease(
          Effect.sync(() => {
            scrollEl.addEventListener("scroll", onScroll, { passive: true });
          }),
          () =>
            Effect.sync(() => {
              scrollEl.removeEventListener("scroll", onScroll);
            }),
        );
        if (typeof ResizeObserver !== "undefined") {
          yield* observeResize(scrollEl, () => {
            frameScheduler.schedule();
          });
        }
      }

      return yield* Effect.never;
    });
  }

  function computeVisibleFilePaths(activeTree: FileTree, activeHost: HTMLElement, isVirtualized: boolean): string[] {
    const totalRows = activeTree.getVisibleCount();
    if (totalRows <= 0) return [];
    const itemHeight = Math.max(1, activeTree.getItemHeight());
    const scrollEl = activeHost.shadowRoot?.querySelector<HTMLElement>("[data-file-tree-virtualized-scroll='true']");
    const scrollTop = scrollEl?.scrollTop ?? 0;
    const measuredHeight = scrollEl ? scrollEl.getBoundingClientRect().height || scrollEl.clientHeight : 0;
    const fallbackHeight = (isVirtualized ? VIRTUALIZED_INITIAL_VISIBLE_ROWS : totalRows) * itemHeight;
    const viewportHeight = measuredHeight > 0 ? measuredHeight : fallbackHeight;
    const buffer = isVirtualized ? VIRTUALIZED_OVERSCAN : 0;
    const startIndex = Math.max(0, Math.floor(scrollTop / itemHeight) - buffer);
    const endIndex = Math.min(totalRows - 1, Math.ceil((scrollTop + viewportHeight) / itemHeight) - 1 + buffer);
    if (endIndex < startIndex) return [];
    const rows = activeTree.getVisibleRows(startIndex, endIndex);
    const paths: string[] = [];
    for (const row of rows) {
      if (row.kind === "file") {
        paths.push(row.path);
      }
    }
    return paths;
  }

  function emitVisiblePaths(activeTree: FileTree, activeHost: HTMLElement, isVirtualized: boolean): void {
    const callback = currentOnVisiblePathsChange;
    if (!callback) return;
    const paths = computeVisibleFilePaths(activeTree, activeHost, isVirtualized);
    const key = paths.join("\0");
    if (key === lastEmittedVisiblePathsKey) return;
    lastEmittedVisiblePathsKey = key;
    callback(paths);
  }

  function hasMountedDecorationChange(activeHost: HTMLElement): boolean {
    const root = activeHost.shadowRoot;
    if (!root) return false;
    for (const rowEl of root.querySelectorAll<HTMLElement>("[data-item-type='file'][data-item-path]")) {
      const path = rowEl.dataset.itemPath;
      if (!path) continue;
      const next = resolveRowDecoration(path);
      const span = rowEl.querySelector<HTMLElement>("[data-item-section='decoration'] > span");
      const currentText = span?.textContent ?? "";
      const currentTitle = span?.getAttribute("title") ?? "";
      const nextText = next?.text ?? "";
      const nextTitle = next?.title ?? "";
      if (currentText !== nextText || currentTitle !== nextTitle) {
        return true;
      }
    }
    return false;
  }

  function handleTreeSelection(paths: readonly string[]): void {
    if (syncingSelection) return;
    const selection = window.getSelection();
    if (selection && !selection.isCollapsed) return;
    const path = paths[0];
    if (path) onSelect?.(path);
  }

  function syncSelectedPath(): void {
    if (!tree) return;
    syncingSelection = true;
    for (const selected of tree.getSelectedPaths()) {
      if (selected !== selectedPath) {
        tree.getItem(selected)?.deselect();
      }
    }
    const selectedItem = selectedPath ? tree.getItem(selectedPath) : undefined;
    if (selectedItem) {
      selectedItem.select();
    }
    revealSelectedPathIfRequested(selectedPath, !!selectedItem);
    syncingSelection = false;
  }

  function revealSelectedPathIfRequested(path: string | null, canRevealPath: boolean): void {
    const isInitialSync = lastSelectedPathRevealKey === null;
    if (!isInitialSync && selectedPathRevealKey === lastSelectedPathRevealKey) return;
    lastSelectedPathRevealKey = selectedPathRevealKey;
    if (selectedPathRevealKey === 0) return;
    if (!path || !canRevealPath) return;
    const parts = path.split("/");
    for (let depth = 1; depth <= parts.length; depth += 1) {
      const item = tree?.getItem(parts.slice(0, depth).join("/"));
      if (item && "expand" in item) item.expand();
    }
    tree?.focusNearestPath(path);
    if (virtualized) {
      tree?.scrollToPath(path, { offset: "nearest", focus: false });
    }
    scheduleSelectedPathIntoView(path);
  }

  function scheduleSelectedPathIntoView(path: string): void {
    scrollPathIntoView(path);
    selectedPathForFrame = path;
    requestSelectedPathFrame();
  }

  function scrollPathIntoView(path: string): void {
    const root = host?.shadowRoot;
    if (!root) return;
    for (const item of root.querySelectorAll<HTMLElement>("[data-item-path]")) {
      if (item.dataset.itemPath !== path) continue;
      if (typeof item.scrollIntoView !== "function") return;
      item.scrollIntoView({ block: "nearest" });
      return;
    }
  }
</script>

<div
  class="diff-file-tree"
  bind:this={host}
  style:--trees-fg-override="var(--text-primary)"
  style:--trees-fg-muted-override="var(--text-secondary)"
  style:--trees-bg-override="transparent"
  style:--trees-bg-muted-override="var(--bg-surface-hover)"
  style:--trees-accent-override="var(--accent-blue)"
  style:--trees-selected-fg-override="var(--text-primary)"
  style:--trees-selected-bg-override="color-mix(in srgb, var(--accent-blue) 10%, transparent)"
  style:--trees-border-color-override="transparent"
  style:--trees-font-family-override="var(--font-mono)"
  style:--trees-font-size-override="var(--font-size-xs)"
  style:--trees-border-radius-override="var(--radius-sm)"
  style:--trees-padding-inline-override="8px"
  style:--trees-item-padding-x-override="6px"
  style:--trees-item-margin-x-override="4px"
  style:--trees-icon-width-override="14px"
  style:--trees-git-lane-width-override="16px"
  style:--trees-action-lane-width-override="0px"
  style:--trees-file-icon-color="var(--text-muted)"
  style:--trees-git-added-color-override="var(--accent-green)"
  style:--trees-git-deleted-color-override="var(--accent-red)"
  style:--trees-git-modified-color-override="var(--accent-amber)"
  style:--trees-git-renamed-color-override="var(--accent-blue)"
  aria-label={ariaLabel}
></div>

<style>
  .diff-file-tree {
    display: block;
    flex: 1 1 auto;
    width: 100%;
    height: 100%;
    min-height: 0;
  }
</style>
