<script lang="ts">
  import { Button, Spinner } from "@kenn-io/kit-ui";
  import { DEFAULT_TOKENIZE_MAX_LENGTH, FileDiff, VirtualizedFileDiff } from "@pierre/diffs";
  import type {
    DiffLineAnnotation,
    ExpansionDirections,
    FileContents,
    FileDiffMetadata,
    FileDiffOptions,
    GetLineIndexUtility,
    SelectedLineRange,
    ThemeTypes,
    Virtualizer,
  } from "@pierre/diffs";
  import { Effect, Result } from "effect";
  import { onMount, untrack } from "svelte";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import type { AppExecution } from "../../app/runtime.js";
  import { makeAnimationFrameScheduler } from "../../browser/animation-frame.js";
  import { makeMicrotaskScheduler } from "../../browser/microtask.js";
  import { observeMutation, observeResize } from "../../browser/observers.js";
  import { isEReader } from "../../stores/theme.svelte.js";
  import type { DiffFile } from "../../api/types.js";
  import {
    appThemeType,
    debugPierreDiff,
    diffFileWithPatch,
    parsePierreFileDiff,
    parsePierreFileDiffWithContents,
    pierreDiffDebugEnabled,
    pierreFileContents,
    sparseContextMayDistortSyntax,
  } from "./pierre-diff.js";
  import {
    renderedCodeColumns,
    renderedCodeSide as renderedPierreCodeSide,
  } from "./pierre-dom.js";
  import {
    DiffContextPrefetch,
    type DiffContextPrefetchPriority,
  } from "./diff-context-prefetch.js";
  import { diffTokenizeMaxLineLength, PierreDiffWorkerPool } from "./pierre-worker-pool.js";
  import type { WorkerPoolManager } from "@pierre/diffs/worker";

  interface Props {
    file: DiffFile | null | undefined;
    active?: boolean;
    contextPrefetchIdentity?: string | undefined;
    viewMode?: "unified" | "split";
    wordWrap?: boolean;
    tabWidth?: number;
    loadFileContext?:
      | ((callbacks: {
          readonly onSuccess: (context: { readonly oldText: string; readonly newText: string }) => void;
          readonly onFailure: (message: string) => void;
          readonly onSettled: () => void;
        }) => void)
      | undefined;
    lineAnnotations?: DiffLineAnnotation<unknown>[];
    transientLineAnnotation?: DiffLineAnnotation<unknown> | null;
    selectedRange?: SelectedLineRange | null;
    selectedRanges?: SelectedLineRange[];
    enableLineSelection?: boolean;
    onLineSelected?: (selection: SelectedLineRange | null) => void;
    onGutterUtilityClick?: (selection: SelectedLineRange) => void;
    renderAnnotation?: (annotation: DiffLineAnnotation<unknown>) => HTMLElement | undefined;
    virtualizer?: Virtualizer | undefined;
  }

  type PierreSide = NonNullable<Parameters<GetLineIndexUtility>[1]>;
  type RenderedLinePair = {
    content: HTMLElement;
    gutter: HTMLElement;
    side: PierreSide | undefined;
  };
  type TransientInsertedAnnotationRow = {
    content: HTMLElement;
    gutter: HTMLElement;
  };
  type TransientAnnotationRow = {
    content?: HTMLElement;
    gutter?: HTMLElement;
    insertedRows?: TransientInsertedAnnotationRow[];
    key: string;
    wrapper: HTMLElement;
  };
  type PendingContextExpansion = {
    direction: ExpansionDirections;
    expansionLineCount: number | undefined;
    fileKey: string;
    hunkIndex: number;
  };
  const emptyFile: DiffFile = {
    path: "",
    old_path: "",
    status: "modified",
    is_binary: false,
    is_generated: false,
    is_whitespace_only: false,
    additions: 0,
    deletions: 0,
    patch: "",
    hunks: [],
  };

  const {
    file = null,
    active = true,
    contextPrefetchIdentity = "",
    viewMode = "unified",
    wordWrap = false,
    tabWidth = 4,
    loadFileContext = undefined,
    lineAnnotations = [],
    transientLineAnnotation = null,
    selectedRange = null,
    selectedRanges = [],
    enableLineSelection = false,
    onLineSelected = undefined,
    onGutterUtilityClick = undefined,
    renderAnnotation = undefined,
    virtualizer = undefined,
  }: Props = $props();
  const runtime = getAppRuntime();

  let host: HTMLElement | undefined = $state();
  let pierreDiff: FileDiff<unknown> | VirtualizedFileDiff<unknown> | undefined;
  let pierreDiffVirtualizer: Virtualizer | undefined;
  let demandContextHandlerRoot: ShadowRoot | undefined;
  let annotationFocusTarget: HTMLElement | undefined;
  let fullContext: { oldFile: FileContents; newFile: FileContents } | undefined = $state();
  let fullContextFileKey = "";
  let fullContextFileDiff: FileDiffMetadata | undefined;
  let fullContextRendered = false;
  let contextLoading = false;
  let contextRequestVersion = 0;
  let contextPrefetchExecution: AppExecution<void, never> | undefined;
  let contextPriorityExecution: AppExecution<void, never> | undefined;
  let contextPrefetchTaskKey = "";
  let manualContextExecution: AppExecution<void, never> | undefined;
  let contextReadyVersion = $state(0);
  let contextError: string | null = $state(null);
  let syntaxContextPrefetchFailedFileKey = "";
  let syntaxContextLoadFailedFileKey = $state("");
  let themeType = $state<ThemeTypes>(appThemeType());
  let rendered = $state(false);
  let renderedFileKey = "";
  let renderAttemptKey = "";
  let cancelReviewRangeFrame = (): void => {};
  let cancelRenderRetryFrame = (): void => {};
  let cancelAnnotationFocusMicrotask = (): void => {};
  let cancelWorkerDrainMicrotask = (): void => {};
  let requestReviewRangeFrame = (): boolean => false;
  let requestRenderRetryFrame = (): boolean => false;
  let requestAnnotationFocusMicrotask = (): boolean => false;
  let requestWorkerDrainMicrotask = (): boolean => false;
  let renderRetryTick = $state(0);
  let renderRetryCount = 0;
  let renderedLineRows = new Map<number, RenderedLinePair[]>();
  let selectedRangeElements = new Set<HTMLElement>();
  let lineAnnotationWrappers = new Map<string, HTMLElement>();
  let transientAnnotationRow: TransientAnnotationRow | undefined;
  let pendingContextExpansion: PendingContextExpansion | undefined;
  // The expansion whose context load failed, replayed by Retry.
  let failedContextExpansion: PendingContextExpansion | undefined;
  let syntaxHighlightWorkerActive = false;
  let syntaxHighlightWorkerPool: WorkerPoolManager | undefined;
  let appWorkerPool = $state.raw<WorkerPoolManager | undefined>();
  let workerPoolReady = $state(false);
  let unsubscribeWorkerStats: (() => void) | undefined;
  const maxImmediateRenderRetries = 5;

  const renderFile = $derived(file ? diffFileWithPatch(file) : emptyFile);
  const fileKey = $derived(`${renderFile.path}\0${renderFile.old_path}\0${renderFile.patch}`);
  const fileHunks = $derived(renderFile.hunks ?? []);
  const pierreFile = $derived.by<FileDiffMetadata | undefined>(() => {
    return parsePierreFileDiff(renderFile, {
      // Pierre marks patch-only diffs as partial and hides expansion controls.
      // Give it sparse line arrays so the controls render; the first click is
      // intercepted, full contents are fetched, and the same expansion replays.
      enableDemandContextExpansion: Boolean(loadFileContext) && hasCollapsedContext(renderFile),
    });
  });
  const hasRenderablePierreDiff = $derived(
    Boolean(
      pierreFile &&
        (pierreFile.hunks.length > 0 || pierreFile.additionLines.length > 0 || pierreFile.deletionLines.length > 0),
    ),
  );
  const emptyTextualDiff = $derived(!renderFile.patch.trim() || !hasRenderablePierreDiff);
  const needsFullContextForSyntax = $derived(
    Boolean(loadFileContext) && hasCollapsedContext(renderFile) && sparseContextMayDistortSyntax(renderFile),
  );

  // E-ink cannot rely on faint tinted bars: e-reader modes show +/- signs and
  // tint rows from the theme's diff marks. Pierre mixes the row overrides into
  // the background, so they take the strong mark colors, not final fills.
  const eReader = $derived(isEReader());
  const eReaderDiffCSS = `
      :host {
        --diffs-bg-addition-override: var(--diff-add-mark);
        --diffs-bg-deletion-override: var(--diff-del-mark);
        --diffs-bg-addition-number-override: var(--diff-add-mark);
        --diffs-bg-deletion-number-override: var(--diff-del-mark);
        --diffs-addition-color-override: var(--diff-add-text);
        --diffs-deletion-color-override: var(--diff-del-text);
        --diffs-fg-number-addition-override: var(--diff-add-text);
        --diffs-fg-number-deletion-override: var(--diff-del-text);
        --diffs-bg-addition-emphasis-override: color-mix(in srgb, var(--diff-add-mark) 28%, transparent);
        --diffs-bg-deletion-emphasis-override: color-mix(in srgb, var(--diff-del-mark) 22%, transparent);
      }`;

  const pierreOptions = $derived.by<FileDiffOptions<unknown, undefined>>(() => ({
    diffStyle: viewMode,
    diffIndicators: eReader ? "classic" : "bars",
    disableFileHeader: true,
    enableLineSelection,
    enableGutterUtility: enableLineSelection,
    hunkSeparators: "line-info",
    lineDiffType: "word",
    lineHoverHighlight: enableLineSelection ? "number" : "disabled",
    ...(onGutterUtilityClick && { onGutterUtilityClick }),
    ...(onLineSelected && { onLineSelected }),
    ...(renderAnnotation && { renderAnnotation }),
    overflow: wordWrap ? "wrap" : "scroll",
    theme: { dark: "pierre-dark", light: "pierre-light" },
    themeType,
    expansionLineCount: 40,
    tokenizeMaxLineLength: diffTokenizeMaxLineLength,
    onPostRender: () => {
      finalizeRenderedDom();
    },
    unsafeCSS: `
      :host {
        display: block;
        font-family: var(--font-mono);
        --diffs-font-family: var(--font-mono);
        --diffs-tab-size: ${tabWidth};
        --diffs-light: var(--text-primary);
        --diffs-light-bg: var(--bg-surface, #fff);
        --diffs-dark-bg: var(--bg-surface, #16161e);
        --diffs-bg-addition-override: light-dark(
          color-mix(in srgb, var(--accent-green) 12%, transparent),
          color-mix(in srgb, var(--accent-green) 38%, black)
        );
        --diffs-bg-deletion-override: light-dark(
          color-mix(in srgb, var(--accent-red) 14%, transparent),
          color-mix(in srgb, var(--accent-red) 54%, black)
        );
        --diffs-addition-color-override: var(--accent-green);
        --diffs-deletion-color-override: var(--accent-red);
        --diffs-fg-number-addition-override: var(--accent-green);
        --diffs-bg-addition-number-override: var(--accent-green);
        --diffs-fg-number-deletion-override: var(--accent-red);
        --diffs-bg-deletion-number-override: var(--accent-red);
        --diffs-bg-addition-emphasis-override: light-dark(
          color-mix(in srgb, var(--accent-green) 22%, transparent),
          color-mix(
            in srgb,
            transparent 76%,
            color-mix(in srgb, var(--accent-green) 42%, black)
          )
        );
        --diffs-bg-deletion-emphasis-override: light-dark(
          color-mix(in srgb, var(--accent-red) 24%, transparent),
          color-mix(
            in srgb,
            transparent 76%,
            color-mix(in srgb, var(--accent-red) 58%, black)
          )
        );
      }
      pre {
        margin: 0;
        border-radius: 0;
      }
      code,
      [data-placeholder] {
        contain: none;
      }
      [data-separator='line-info'] {
        color: var(--diff-text-muted);
      }
      [data-expand-button] {
        cursor: pointer;
      }
      [data-kenn-forge-review-line-number]:focus-visible {
        outline: 2px solid var(--accent-blue);
        outline-offset: -2px;
      }
      ${eReader ? eReaderDiffCSS : ""}
    `,
  }));

  onMount(() => {
    const execution = runtime.runCommand(
      Effect.scoped(
        Effect.gen(function* () {
          const workerPool = yield* PierreDiffWorkerPool;
          const pool = workerPool.pool;
          yield* Effect.sync(() => {
            appWorkerPool = pool;
            workerPoolReady = true;
          });
          const renderRetryScheduler = yield* makeAnimationFrameScheduler(
            Effect.sync(() => {
              renderRetryTick += 1;
            }),
          );
          const reviewRangeScheduler = yield* makeAnimationFrameScheduler(
            Effect.sync(() => {
              applyTransientLineAnnotation();
              applySelectedRanges();
            }),
          );
          const annotationFocusScheduler = yield* makeMicrotaskScheduler(
            Effect.sync(restoreAnnotationFocusAfterMicrotask),
          );
          const workerDrainScheduler = yield* makeMicrotaskScheduler(
            Effect.sync(finalizeRenderedDomIfPending),
          );
          requestRenderRetryFrame = renderRetryScheduler.schedule;
          cancelRenderRetryFrame = renderRetryScheduler.cancel;
          requestReviewRangeFrame = reviewRangeScheduler.schedule;
          cancelReviewRangeFrame = reviewRangeScheduler.cancel;
          requestAnnotationFocusMicrotask = annotationFocusScheduler.schedule;
          cancelAnnotationFocusMicrotask = annotationFocusScheduler.cancel;
          requestWorkerDrainMicrotask = workerDrainScheduler.schedule;
          cancelWorkerDrainMicrotask = workerDrainScheduler.cancel;
          if (typeof MutationObserver !== "undefined") {
            yield* observeMutation(
              document.documentElement,
              () => {
                themeType = appThemeType();
              },
              { attributeFilter: ["class"] },
            );
          }
          if (host && typeof ResizeObserver !== "undefined") {
            yield* observeResize(host, () => {
              if (rendered || emptyTextualDiff) return;
              renderRetryCount = 0;
              renderRetryTick += 1;
            });
          }
          return yield* Effect.never;
        }),
      ),
      {
        operation: "own Pierre diff resources",
        safeContext: {},
        onFailure: () => {},
      },
    );

    return () => {
      execution.interrupt();
      contextPrefetchExecution?.interrupt();
      contextPriorityExecution?.interrupt();
      manualContextExecution?.interrupt();
      cancelSelectedRangesApplication();
      cancelRenderRetry();
      cleanUpPierreDiff();
      contextRequestVersion += 1;
      contextLoading = false;
    };
  });

  $effect(() => {
    const el = host;
    if (!el) return;
    el.addEventListener("focusin", handleAnnotationFocusIn);
    el.addEventListener("focusout", handleAnnotationFocusOut);
    return () => {
      el.removeEventListener("focusin", handleAnnotationFocusIn);
      el.removeEventListener("focusout", handleAnnotationFocusOut);
      annotationFocusTarget = undefined;
    };
  });

  $effect(() => {
    if (renderedFileKey === fileKey && pierreDiffVirtualizer === virtualizer) return;
    renderedFileKey = fileKey;
    pierreDiffVirtualizer = virtualizer;
    cleanUpPierreDiff();
    contextRequestVersion += 1;
    contextLoading = false;
    contextError = null;
    contextPrefetchExecution?.interrupt();
    contextPrefetchExecution = undefined;
    contextPriorityExecution?.interrupt();
    contextPriorityExecution = undefined;
    contextPrefetchTaskKey = "";
    manualContextExecution?.interrupt();
    manualContextExecution = undefined;
    syntaxContextPrefetchFailedFileKey = "";
    syntaxContextLoadFailedFileKey = "";
    fullContext = undefined;
    fullContextFileKey = "";
    fullContextFileDiff = undefined;
    fullContextRendered = false;
    pendingContextExpansion = undefined;
    failedContextExpansion = undefined;
    rendered = emptyTextualDiff;
    renderAttemptKey = "";
    renderRetryCount = 0;
    cancelRenderRetry();
  });

  $effect(() => {
    const generation = contextPrefetchIdentity;
    const requestFileKey = fileKey;
    const priority: DiffContextPrefetchPriority = active ? "foreground" : "background";
    if (!needsFullContextForSyntax || fullContext || (!active && !virtualizer)) return;
    if (priority === "foreground" && syntaxContextLoadFailedFileKey === requestFileKey) return;
    if (priority === "background" && syntaxContextPrefetchFailedFileKey === requestFileKey) return;
    scheduleContextPrefetch(generation, requestFileKey, priority);
  });

  $effect(() => {
    const currentRenderRetryTick = renderRetryTick;
    if (currentRenderRetryTick < 0) return;
    if (!workerPoolReady) return;
    if (emptyTextualDiff) {
      cleanUpPierreDiff();
      renderAttemptKey = "";
      rendered = true;
      return;
    }
    if (!host) return;
    if (!pierreFile) return;
    if (!active && !virtualizer) return;
    pierreDiff ??= createPierreDiff();
    pierreDiff.setOptions(pierreOptions);
    if (pierreDiff instanceof VirtualizedFileDiff && isHostInScrollViewport()) {
      pierreDiff.setVisibility(true);
    }
    if (needsFullContextForSyntax && !fullContext && syntaxContextLoadFailedFileKey !== fileKey) {
      rendered = false;
      clearRenderedDomState();
      return;
    }
    const nextRenderAttemptKey = [
      fileKey,
      viewMode,
      wordWrap,
      tabWidth,
      fullContext ? "full" : "patch",
      enableLineSelection,
      eReader,
      annotationKey(lineAnnotations),
    ].join("\0");
    if (renderAttemptKey === nextRenderAttemptKey) {
      pierreDiff.setSelectedLines(selectedRange);
      scheduleSelectedRangesApplication();
      return;
    }
    rendered = false;
    clearRenderedDomState();
    if (fullContext) {
      if (renderFullContext(fullContext)) {
        renderAttemptKey = nextRenderAttemptKey;
        renderRetryCount = 0;
      } else {
        scheduleRenderRetry();
      }
    } else {
      const didRender = pierreDiff.render({
        fileContainer: host,
        fileDiff: pierreFile,
        forceRender: true,
        lineAnnotations,
      });
      if (didRender) {
        renderAttemptKey = nextRenderAttemptKey;
        renderRetryCount = 0;
        finalizeRenderedDom();
      } else {
        scheduleRenderRetry();
      }
    }
    pierreDiff.setSelectedLines(selectedRange);
    scheduleSelectedRangesApplication();
  });

  $effect(() => {
    if (pierreDiff && pierreFile) {
      pierreDiff.setThemeType(themeType);
    }
  });

  $effect(() => {
    pierreDiff?.setSelectedLines(selectedRange);
    labelGutterUtility();
    scheduleSelectedRangesApplication();
  });

  $effect(() => {
    const rangeKey = selectedRangesKey(selectedRanges);
    if (rangeKey || selectedRanges.length === 0) {
      scheduleSelectedRangesApplication();
    }
  });

  $effect(() => {
    const transientAnnotationKey = transientLineAnnotation
      ? stableAnnotationKey(transientLineAnnotation)
      : "";
    if (!transientAnnotationKey && !transientAnnotationRow) return;
    if (!rendered || !host?.shadowRoot) return;
    cancelSelectedRangesApplication();
    applyTransientLineAnnotation();
    applySelectedRanges();
  });

  function installDemandContextHandler(): void {
    const root = host?.shadowRoot;
    if (!root || root === demandContextHandlerRoot) return;
    removeDemandContextHandler();
    demandContextHandlerRoot = root;
    root.addEventListener("click", handleDemandContextClick, { capture: true });
    root.addEventListener("click", handleGutterUtilityKeyboardClick, { capture: true });
    root.addEventListener("keydown", handleLineNumberKeyboardSelection, { capture: true });
    root.addEventListener("slotchange", handleAnnotationSlotChange);
  }

  function handleAnnotationSlotChange(): void {
    // Annotation content becomes focusable again only once a rebuilt shadow
    // DOM re-slots its wrapper; onPostRender runs before that happens.
    restoreAnnotationFocus();
  }

  function annotationWrapperFor(target: EventTarget | null): HTMLElement | undefined {
    if (!(target instanceof HTMLElement) || !host) return undefined;
    let wrapper: HTMLElement | null = target;
    while (wrapper && wrapper.parentElement !== host) wrapper = wrapper.parentElement;
    if (!wrapper) return undefined;
    const isAnnotation = wrapper.dataset.forgeLineAnnotationWrapper !== undefined ||
      wrapper.dataset.transientAnnotationSlot !== undefined;
    return isAnnotation ? wrapper : undefined;
  }

  function handleAnnotationFocusIn(event: FocusEvent): void {
    const target = event.target;
    annotationFocusTarget = target instanceof HTMLElement && annotationWrapperFor(target)
      ? target
      : undefined;
  }

  function handleAnnotationFocusOut(event: FocusEvent): void {
    // A real focusout means the user (or app) moved focus deliberately.
    // Involuntary focus loss from a re-render unslotting the annotation
    // is browser-dependent: Firefox annuls focus silently (no focusout
    // at all), while Chromium and WebKit fire a focusout with no
    // successor element. Keep the restore target in that involuntary
    // case — identified by the wrapper having lost its slot assignment
    // — so the slotchange handler can reclaim focus once the rebuilt
    // shadow DOM re-slots the annotation.
    if (event.target !== annotationFocusTarget) return;
    if (event.relatedTarget === null) {
      const wrapper = annotationWrapperFor(event.target);
      if (wrapper && wrapper.assignedSlot === null) return;
    }
    annotationFocusTarget = undefined;
  }

  function restoreAnnotationFocus(): void {
    const target = annotationFocusTarget;
    if (!target) return;
    const attempt = (): void => {
      if (annotationFocusTarget !== target) return;
      if (!target.isConnected || host?.contains(target) !== true) return;
      const active = document.activeElement;
      if (active === target) return;
      // Reclaim only focus the browser dropped to the document itself when
      // the diff re-render unslotted the annotation; never steal focus the
      // user has since placed somewhere else.
      if (active !== null && active !== document.body && active !== document.documentElement) {
        return;
      }
      target.focus({ preventScroll: true });
    };
    attempt();
    // Firefox annuls focus for unslotted content asynchronously; re-check
    // once the annulment has landed.
    requestAnnotationFocusMicrotask();
  }

  function restoreAnnotationFocusAfterMicrotask(): void {
    const target = annotationFocusTarget;
    if (!target) return;
    if (!target.isConnected || host?.contains(target) !== true) return;
    const active = document.activeElement;
    if (active === target) return;
    if (active !== null && active !== document.body && active !== document.documentElement) return;
    target.focus({ preventScroll: true });
  }

  function removeDemandContextHandler(): void {
    demandContextHandlerRoot?.removeEventListener("click", handleDemandContextClick, {
      capture: true,
    });
    demandContextHandlerRoot?.removeEventListener("click", handleGutterUtilityKeyboardClick, {
      capture: true,
    });
    demandContextHandlerRoot?.removeEventListener("keydown", handleLineNumberKeyboardSelection, {
      capture: true,
    });
    demandContextHandlerRoot?.removeEventListener("slotchange", handleAnnotationSlotChange);
    demandContextHandlerRoot = undefined;
  }

  function cleanUpPierreDiff(): void {
    removeDemandContextHandler();
    cancelAnnotationFocusMicrotask();
    cancelWorkerDrainMicrotask();
    cancelSelectedRangesApplication();
    cancelRenderRetry();
    clearSelectedRangeElements();
    clearTransientLineAnnotation();
    clearLineAnnotationWrappers();
    renderedLineRows = new Map();
    fullContextFileDiff = undefined;
    syntaxHighlightWorkerActive = false;
    syntaxHighlightWorkerPool = undefined;
    unsubscribeWorkerStats?.();
    unsubscribeWorkerStats = undefined;
    pierreDiff?.cleanUp();
    pierreDiff = undefined;
  }

  function createPierreDiff(): FileDiff<unknown> | VirtualizedFileDiff<unknown> {
    const workerPool = appWorkerPool;
    syntaxHighlightWorkerActive = Boolean(workerPool);
    syntaxHighlightWorkerPool = workerPool;
    unsubscribeWorkerStats?.();
    unsubscribeWorkerStats = workerPool?.subscribeToStatChanges(() => {
      if (rendered) return;
      requestWorkerDrainMicrotask();
    });
    if (!virtualizer) return new FileDiff<unknown>(pierreOptions, workerPool, rerenderPierreDiff);
    return new VirtualizedFileDiff<unknown>(
      pierreOptions,
      virtualizer,
      undefined,
      workerPool,
      rerenderPierreDiff,
    );
  }

  // Pierre hands its own rerenders (highlight results, theme changes, hunk
  // expansion) back to the owner, so they rerun the render with current inputs.
  function rerenderPierreDiff(): void {
    untrack(() => {
      if (!pierreDiff || !host) return;
      if (fullContext && fullContextFileDiff) {
        renderFullContextRange(fullContext, fullContextFileDiff);
      } else if (pierreFile) {
        pierreDiff.render({ fileContainer: host, fileDiff: pierreFile, lineAnnotations });
      }
    });
  }

  function finalizeRenderedDomIfPending(): void {
    if (!rendered) finalizeRenderedDom();
  }

  function cancelRenderRetry(): void {
    cancelRenderRetryFrame();
  }

  function scheduleRenderRetry(): void {
    if (renderRetryCount >= maxImmediateRenderRetries) return;
    if (requestRenderRetryFrame()) renderRetryCount += 1;
  }

  function cancelSelectedRangesApplication(): void {
    cancelReviewRangeFrame();
  }

  function scheduleSelectedRangesApplication(): void {
    if (!rendered || !host?.shadowRoot) return;
    cancelSelectedRangesApplication();
    requestReviewRangeFrame();
  }

  function applySelectedRanges(): void {
    const root = host?.shadowRoot;
    const pre = renderedDiffPre(root);
    if (!root || !pre) return;
    clearSelectedRangeElements();
    if ((!selectedRange && !selectedRanges.length) || !pierreDiff) return;

    const split = pre.getAttribute("data-diff-type") === "split";
    const getLineIndex = getPierreLineIndex(pierreDiff);
    if (selectedRange) {
      markSelectedRange(getLineIndex, split, selectedRange, true);
    }
    for (const range of selectedRanges) {
      markSelectedRange(getLineIndex, split, range, false);
    }
  }

  function markSelectedRange(
    getLineIndex: GetLineIndexUtility,
    split: boolean,
    range: SelectedLineRange,
    active: boolean,
  ): void {
    const startIndexes = getLineIndex(range.start, range.side as PierreSide);
    const endIndexes = getLineIndex(
      range.end,
      (range.endSide ?? range.side) as PierreSide,
    );
    if (!startIndexes || !endIndexes) return;
    const startIndex = split ? startIndexes[1] : startIndexes[0];
    const endIndex = split ? endIndexes[1] : endIndexes[0];
    markSelectedLineIndexes(
      Math.min(startIndex, endIndex),
      Math.max(startIndex, endIndex),
      range.side as PierreSide,
      active,
    );
  }

  function markSelectedLineIndexes(
    first: number,
    last: number,
    side: PierreSide,
    active: boolean,
  ): void {
    const isSingle = first === last;
    for (let lineIndex = first; lineIndex <= last; lineIndex += 1) {
      for (const { content: contentElement, gutter: gutterElement } of renderedLineRows.get(lineIndex) ?? []) {
        let value = isSingle ? "single" : lineIndex === first ? "first" : lineIndex === last ? "last" : "";
        markSelectedRangeElement(contentElement, value, undefined, active);
        markSelectedRangeElement(gutterElement, value, side, active);
        if (
          contentElement.nextSibling instanceof HTMLElement &&
          gutterElement.nextSibling instanceof HTMLElement &&
          contentElement.nextSibling.hasAttribute("data-line-annotation")
        ) {
          if (isSingle) {
            value = "last";
            contentElement.setAttribute("data-selected-line", "first");
          } else if (lineIndex === first || lineIndex === last) {
            value = "";
          }
          markSelectedRangeElement(contentElement.nextSibling, value, undefined, active);
          markSelectedRangeElement(gutterElement.nextSibling, value, side, active);
        }
      }
    }
  }

  function markSelectedRangeElement(
    element: HTMLElement,
    value: string,
    side?: PierreSide,
    active = false,
  ): void {
    selectedRangeElements.add(element);
    element.setAttribute("data-review-range-line", "");
    element.setAttribute("data-selected-line", value);
    if (active) {
      element.setAttribute("data-active-review-range-line", "");
    }
    if (side && element.hasAttribute("data-column-number")) {
      element.classList.add("gutter--selected", side === "deletions" ? "gutter-old" : "gutter-new");
    }
  }

  function clearSelectedRangeElements(): void {
    for (const element of selectedRangeElements) {
      element.removeAttribute("data-review-range-line");
      element.removeAttribute("data-selected-line");
      element.removeAttribute("data-active-review-range-line");
      element.classList.remove("gutter--selected", "gutter-new", "gutter-old");
    }
    selectedRangeElements.clear();
  }

  function clearRenderedDomState(): void {
    clearSelectedRangeElements();
    clearTransientLineAnnotation();
    clearLineAnnotationWrappers();
    renderedLineRows = new Map();
  }

  function parseRenderedLineIndex(element: HTMLElement, split: boolean): number | undefined {
    const indexes = (element.getAttribute("data-line-index") ?? "")
      .split(",")
      .map((value) => Number.parseInt(value, 10))
      .filter((value) => !Number.isNaN(value));
    if (split && indexes.length === 2) return indexes[1];
    if (!split) return indexes[0];
    return undefined;
  }

  function handleDemandContextClick(event: Event): void {
    const target = closestFromEvent(event, "[data-expand-button], [data-unmodified-lines]");
    if (!target) return;
    const separator = target.closest("[data-separator][data-expand-index]");
    const hunkIndex = Number(separator?.getAttribute("data-expand-index"));
    if (!Number.isFinite(hunkIndex)) return;

    event.preventDefault();
    event.stopImmediatePropagation();
    const expandAll = isExpandAllClick(target, event);
    const direction = expandAll ? "both" : expansionDirection(target);
    const expansionLineCount = expandAll ? Number.POSITIVE_INFINITY : undefined;
    debugPierreDiff("expand click intercepted", {
      path: renderFile.path,
      hunkIndex,
      direction,
      expansionLineCount: expansionLineCount ?? "default",
      fullContextLoaded: Boolean(fullContext),
      fullContextRendered,
      sparseCacheKey: pierreFile?.cacheKey,
    });
    pendingContextExpansion = {
      direction,
      expansionLineCount,
      fileKey,
      hunkIndex,
    };
    if (fullContext && fullContextFileKey === fileKey) {
      contextReadyVersion += 1;
      return;
    }
    startFullContextLoad(fileKey);
  }

  function closestFromEvent(event: Event, selector: string): Element | null {
    for (const target of event.composedPath()) {
      if (target instanceof Element) {
        const match = target.closest(selector);
        if (match) return match;
      }
    }
    return null;
  }

  function expansionDirection(button: Element): ExpansionDirections {
    if (button.hasAttribute("data-expand-up")) return "up";
    if (button.hasAttribute("data-expand-down")) return "down";
    return "both";
  }

  function isExpandAllClick(target: Element, event: Event): boolean {
    return target.hasAttribute("data-expand-all-button")
      || (event instanceof MouseEvent && event.shiftKey);
  }

  function expandRenderedHunk(
    hunkIndex: number,
    direction: ExpansionDirections,
    expansionLineCount: number | undefined,
  ): void {
    clearRenderedDomState();
    pierreDiff?.expandHunk(hunkIndex, direction, expansionLineCount);
    if (fullContext && fullContextFileDiff) {
      const didRender = renderFullContextRange(fullContext, fullContextFileDiff);
      debugPierreDiff("expand rerendered full context range", {
        path: renderFile.path,
        hunkIndex,
        didRender,
        fullCacheKey: fullContextFileDiff.cacheKey,
        rows: pierreDiffDebugEnabled() ? expandedContextDebugRows() : [],
      });
      if (!didRender) scheduleRenderRetry();
    }
    removeStalePlaceholderPres();
    applyLineTargetAttributes();
    applyHunkHeaderLabels();
    labelGutterUtility();
    syncLineAnnotationWrappers();
    installDemandContextHandler();
    scheduleSelectedRangesApplication();
    restoreAnnotationFocus();
  }

  function renderFullContext(context: { oldFile: FileContents; newFile: FileContents }): boolean {
    if (!pierreDiff || !host) return false;
    fullContextRendered = false;
    rendered = false;
    clearRenderedDomState();
    fullContextFileDiff = parsePierreFileDiffWithContents(renderFile, context) ?? pierreFile;
    debugPierreDiff("render full context prepared", {
      path: renderFile.path,
      sparseCacheKey: pierreFile?.cacheKey,
      fullCacheKey: fullContextFileDiff?.cacheKey,
      oldCacheKey: context.oldFile.cacheKey,
      newCacheKey: context.newFile.cacheKey,
      oldLength: context.oldFile.contents.length,
      newLength: context.newFile.contents.length,
    });
    if (!fullContextFileDiff) return false;
    const didRender = renderFullContextRange(context, fullContextFileDiff);
    pierreDiff.setSelectedLines(selectedRange);
    if (didRender) {
      fullContextRendered = true;
      finalizeRenderedDom();
    }
    return didRender;
  }

  function replayPendingContextExpansion(): void {
    const pending = pendingContextExpansion;
    if (!pending || pending.fileKey !== fileKey) return;
    pendingContextExpansion = undefined;
    expandRenderedHunk(
      pending.hunkIndex,
      pending.direction,
      pending.expansionLineCount,
    );
  }

  function renderFullContextRange(
    context: { oldFile: FileContents; newFile: FileContents },
    fileDiff: FileDiffMetadata,
  ): boolean {
    if (!pierreDiff || !host) return false;
    const props = {
      fileContainer: host,
      fileDiff,
      oldFile: context.oldFile,
      newFile: context.newFile,
      forceRender: true,
      lineAnnotations,
    } satisfies Parameters<FileDiff<unknown>["render"]>[0];
    if (!(pierreDiff instanceof VirtualizedFileDiff)) {
      return pierreDiff.render({
        ...props,
        renderRange: {
          startingLine: 0,
          totalLines: Number.POSITIVE_INFINITY,
          bufferBefore: 0,
          bufferAfter: 0,
        },
      });
    }
    if (isHostInScrollViewport()) {
      pierreDiff.setVisibility(true);
    }
    if (pierreDiff.fileDiff !== fileDiff) {
      pierreDiff.fileDiff = fileDiff;
      pierreDiff.setMetrics(undefined, true);
    }
    return pierreDiff.render(props);
  }

  // Diagnostic for the scroll-position-deterministic blank-band bug: Pierre's
  // virtual window math places hunks by estimated line positions, and when its
  // believed file top/height drift from the real DOM it can compute a render
  // range that misses the viewport (blank spacer where content belongs).
  // Logging believed-vs-real geometry on every post-render lets a ?debugDiff=1
  // session show which quantity is off at the moment a band blanks.
  function debugVirtualizedRenderState(): void {
    if (!pierreDiffDebugEnabled()) return;
    if (!host || !(pierreDiff instanceof VirtualizedFileDiff)) return;
    const instance = pierreDiff as unknown as {
      height?: number;
      renderRange?: { bufferAfter: number; bufferBefore: number; startingLine: number; totalLines: number };
      top?: number;
    };
    const area = host.closest(".kit-scrollbox__viewport");
    const hostRect = host.getBoundingClientRect();
    const areaRect = area?.getBoundingClientRect();
    const scrollTop = area instanceof HTMLElement ? area.scrollTop : undefined;
    const realTop = areaRect && scrollTop != null ? hostRect.top - areaRect.top + scrollTop : undefined;
    const windowSpecs = (
      virtualizer as unknown as { getWindowSpecs?: () => { bottom: number; top: number } } | undefined
    )?.getWindowSpecs?.();
    debugPierreDiff("virtualized post-render", {
      path: renderFile.path,
      believedTop: instance.top,
      realTop,
      topDrift: instance.top != null && realTop != null ? instance.top - realTop : undefined,
      believedHeight: instance.height,
      realHeight: hostRect.height,
      heightDrift: instance.height != null ? instance.height - hostRect.height : undefined,
      renderRange: instance.renderRange,
      windowSpecs,
      scrollTop,
      viewportHeight: areaRect?.height,
      hostInViewport: isHostInScrollViewport(),
    });
  }

  function finalizeRenderedDom(): boolean {
    debugVirtualizedRenderState();
    removeStalePlaceholderPres();
    applyLineTargetAttributes();
    applyHunkHeaderLabels();
    labelGutterUtility();
    syncLineAnnotationWrappers();

    // Latch visibility: scroll-driven virtualized re-renders fire onPostRender
    // too, and the shared worker pool being busy must not hide content that
    // this render attempt has already shown. Attempt boundaries reset the
    // latch by assigning `rendered = false` before rendering.
    if (renderedDomReady()) rendered = true;
    if (!rendered) return false;

    installDemandContextHandler();
    scheduleSelectedRangesApplication();
    restoreAnnotationFocus();
    if (fullContextRendered) {
      replayPendingContextExpansion();
    }
    return true;
  }

  function renderedDomReady(): boolean {
    if (!syntaxHighlightWorkerActive) return true;
    if (diffRendersPlainText()) return true;
    if (host?.shadowRoot?.querySelector("[data-line] span[style]") != null) return true;
    return !syntaxHighlightWorkerHasPendingWork();
  }

  // Mirrors Pierre's isDiffPlainText/isDiffMassive checks, which @pierre/diffs
  // does not export as of 1.2.11: these diffs render without styled spans, so
  // waiting on worker-pool idleness would hide them for as long as any other
  // file still has highlight tasks queued. Recheck this mirror (and whether
  // upstream now exports the helpers) when bumping @pierre/diffs.
  function diffRendersPlainText(): boolean {
    const fileDiff = fullContextFileDiff ?? pierreFile;
    if (!fileDiff) return false;
    if (fileDiff.lang === "text") return true;
    return Math.max(fileDiff.additionLines.length, fileDiff.deletionLines.length) > DEFAULT_TOKENIZE_MAX_LENGTH;
  }

  function syntaxHighlightWorkerHasPendingWork(): boolean {
    const stats = syntaxHighlightWorkerPool?.getStats();
    return Boolean(stats && (stats.queuedTasks > 0 || stats.activeTasks > 0));
  }

  function requestFullContextText(): Effect.Effect<
    { readonly oldText: string; readonly newText: string },
    string
  > {
    if (!loadFileContext) return Effect.fail("Context loading is unavailable");
    return Effect.callback((resume) => {
      loadFileContext({
        onSuccess: (context) => resume(Effect.succeed(context)),
        onFailure: (message) => resume(Effect.fail(message)),
        onSettled: () => {},
      });
    });
  }

  const loadFullContextEffect = Effect.fn("PierreFileDiff.loadFullContext")(function* (
    requestFileKey: string,
    isCancelled: Effect.Effect<boolean>,
    currentPriority: Effect.Effect<DiffContextPrefetchPriority>,
  ) {
    if (fullContext && fullContextFileKey === requestFileKey) return;
    const version = contextRequestVersion + 1;
    yield* Effect.sync(() => {
      contextRequestVersion = version;
      contextLoading = true;
      contextError = null;
      debugPierreDiff("fetch full context start", {
        path: renderFile.path,
        status: renderFile.status,
      });
    });
    return yield* Effect.gen(function* () {
      const outcome = yield* Effect.result(requestFullContextText());
      const cancelled = yield* isCancelled;
      const priority = yield* currentPriority;
      if (cancelled || version !== contextRequestVersion || fileKey !== requestFileKey) return;

      yield* Effect.sync(() => {
        if (Result.isFailure(outcome)) {
          if (priority === "background") {
            syntaxContextPrefetchFailedFileKey = requestFileKey;
            return;
          }
          syntaxContextLoadFailedFileKey = requestFileKey;
          contextError = outcome.failure;
          failedContextExpansion = pendingContextExpansion;
          pendingContextExpansion = undefined;
          debugPierreDiff("expand failed", {
            path: renderFile.path,
            error: outcome.failure,
          });
          return;
        }

        const { oldText, newText } = outcome.success;
        const context = {
          oldFile: pierreFileContents(renderFile.old_path || renderFile.path, oldText, "full-old"),
          newFile: pierreFileContents(renderFile.path, newText, "full-new"),
        };
        fullContext = context;
        fullContextFileKey = requestFileKey;
        contextReadyVersion += 1;
        debugPierreDiff("fetch full context complete", {
          path: renderFile.path,
          oldLength: oldText.length,
          newLength: newText.length,
          oldCacheKey: context.oldFile.cacheKey,
          newCacheKey: context.newFile.cacheKey,
        });
      });
    }).pipe(
      Effect.ensuring(
        Effect.sync(() => {
          if (version === contextRequestVersion) contextLoading = false;
        }),
      ),
    );
  });

  function scheduleContextPrefetch(
    generation: string,
    requestFileKey: string,
    priority: DiffContextPrefetchPriority,
  ): void {
    const scheduledKey = `${generation}\0${requestFileKey}`;
    if (contextPrefetchTaskKey === scheduledKey) {
      contextPriorityExecution?.interrupt();
      contextPriorityExecution = runtime.runCommand(
        Effect.gen(function* () {
          const prefetch = yield* DiffContextPrefetch;
          yield* prefetch.setPriority(generation, requestFileKey, priority);
        }),
        {
          operation: "prioritize diff context prefetch",
          safeContext: { surface: "diff-file" },
          onFailure: () => {},
        },
      );
      return;
    }

    contextPrefetchExecution?.interrupt();
    contextPrefetchTaskKey = scheduledKey;
    contextPrefetchExecution = runtime.runCommand(
      Effect.gen(function* () {
        const prefetch = yield* DiffContextPrefetch;
        yield* prefetch.run({
          generation,
          id: requestFileKey,
          priority,
          task: (isCancelled, currentPriority) =>
            loadFullContextEffect(requestFileKey, isCancelled, currentPriority),
        });
      }).pipe(
        Effect.ensuring(
          Effect.sync(() => {
            if (contextPrefetchTaskKey === scheduledKey) contextPrefetchTaskKey = "";
          }),
        ),
      ),
      {
        operation: "prefetch diff context",
        safeContext: { surface: "diff-file" },
        onFailure: () => {},
      },
    );
  }

  function retryFullContextLoad(): void {
    syntaxContextLoadFailedFileKey = "";
    pendingContextExpansion = failedContextExpansion?.fileKey === fileKey ? failedContextExpansion : undefined;
    failedContextExpansion = undefined;
    startFullContextLoad(fileKey);
  }

  function startFullContextLoad(requestFileKey: string): void {
    manualContextExecution?.interrupt();
    manualContextExecution = runtime.runCommand(
      loadFullContextEffect(requestFileKey, Effect.succeed(false), Effect.succeed("foreground")),
      {
        operation: "load diff context",
        safeContext: { surface: "diff-file" },
        onFailure: () => {},
      },
    );
  }

  $effect(() => {
    const readyVersion = contextReadyVersion;
    const context = fullContext;
    const requestFileKey = fullContextFileKey;
    if (readyVersion < 0 || !context || requestFileKey !== fileKey) return;
    const pending = pendingContextExpansion;
    if (!fullContextRendered) {
      const didRender = renderFullContext(context);
      debugPierreDiff("expand full context render result", {
        path: renderFile.path,
        hunkIndex: pending?.hunkIndex,
        didRender,
        fullCacheKey: fullContextFileDiff?.cacheKey,
        sparseCacheKey: pierreFile?.cacheKey,
      });
      if (!didRender) {
        if (fullContextFileDiff) scheduleRenderRetry();
        return;
      }
    }
    replayPendingContextExpansion();
    if (pending) {
      debugPierreDiff("expand complete", {
        path: renderFile.path,
        hunkIndex: pending.hunkIndex,
        rows: pierreDiffDebugEnabled() ? expandedContextDebugRows() : [],
      });
    }
  });

  function annotationKey(annotations: DiffLineAnnotation<unknown>[]): string {
    return annotations.map((annotation) => {
      const metadata = annotation.metadata as { id?: unknown } | undefined;
      return [
        annotation.side,
        annotation.lineNumber,
        String(metadata?.id ?? ""),
        stableAnnotationKey(metadata),
      ].join(":");
    }).join("|");
  }

  function stableAnnotationKey(value: unknown): string {
    const seen = new WeakSet<object>();
    return JSON.stringify(value, (_key, current: unknown) => {
      if (!current || typeof current !== "object") return current;
      if (seen.has(current)) return "[Circular]";
      seen.add(current);
      if (Array.isArray(current)) return current;
      return Object.keys(current)
        .sort()
        .reduce<Record<string, unknown>>((sorted, key) => {
          sorted[key] = (current as Record<string, unknown>)[key];
          return sorted;
        }, {});
    }) ?? "";
  }

  function selectedRangesKey(ranges: SelectedLineRange[]): string {
    return ranges.map((range) =>
      `${range.side}:${range.start}:${range.endSide ?? range.side}:${range.end}`
    ).join("|");
  }

  function getPierreLineIndex(diff: FileDiff<unknown>): GetLineIndexUtility {
    return diff.getLineIndex;
  }

  function applyLineTargetAttributes(): void {
    const root = host?.shadowRoot;
    const pre = renderedDiffPre(root);
    if (!root || !pre || !pierreDiff) return;
    for (const target of root.querySelectorAll<HTMLElement>("[data-kenn-forge-review-line-number]")) {
      resetLineNumberKeyboardTarget(target);
    }
    for (const line of root.querySelectorAll<HTMLElement>("[data-diff-path]")) {
      line.removeAttribute("data-diff-path");
      line.removeAttribute("data-diff-old-line");
      line.removeAttribute("data-diff-new-line");
    }

    const split = pre.getAttribute("data-diff-type") === "split";
    refreshRenderedLineRows(pre, split);
    const getLineIndex = getPierreLineIndex(pierreDiff);
    for (const hunk of fileHunks) {
      for (const line of hunk.lines) {
        if (line.old_num != null) {
          markLineTarget(
            pre,
            getLineIndex(line.old_num, "deletions"),
            split,
            "deletions",
            {
              "data-diff-old-line": String(line.old_num),
            },
          );
        }
        if (line.new_num != null) {
          markLineTarget(
            pre,
            getLineIndex(line.new_num, "additions"),
            split,
            "additions",
            {
              "data-diff-new-line": String(line.new_num),
            },
          );
        }
      }
    }
  }

  function configureLineNumberKeyboardTarget(
    gutter: HTMLElement,
    side: PierreSide,
    attributes: Record<string, string>,
  ): void {
    gutter.tabIndex = -1;
    const target = gutter.querySelector<HTMLElement>("[data-line-number-content]");
    if (!target) return;
    if (!enableLineSelection || !onLineSelected) {
      resetLineNumberKeyboardTarget(target);
      return;
    }
    const lineNumber = attributes[side === "additions" ? "data-diff-new-line" : "data-diff-old-line"];
    if (!lineNumber) return;
    target.tabIndex = 0;
    target.setAttribute("role", "button");
    target.setAttribute("data-kenn-forge-review-line-number", "");
    target.setAttribute(
      "aria-label",
      `Select ${side === "additions" ? "new" : "old"} line ${lineNumber} for review`,
    );
  }

  function resetLineNumberKeyboardTarget(target: HTMLElement): void {
    target.tabIndex = -1;
    target.removeAttribute("aria-label");
    target.removeAttribute("data-kenn-forge-review-line-number");
    target.removeAttribute("role");
  }

  function handleLineNumberKeyboardSelection(event: Event): void {
    if (
      !(event instanceof KeyboardEvent) ||
      (event.key !== "Enter" && event.key !== " ") ||
      closestFromEvent(event, "[data-utility-button]")
    ) return;
    const target = closestFromEvent(event, "[data-kenn-forge-review-line-number]");
    if (!(target instanceof HTMLElement)) return;
    const selection = keyboardLineSelection(target);
    if (!selection) return;
    event.preventDefault();
    event.stopImmediatePropagation();
    onLineSelected?.(
      event.shiftKey && selectedRange
        ? {
            start: selectedRange.start,
            side: selectedRange.side ?? selection.side,
            end: selection.end,
            endSide: selection.side,
          }
        : selection,
    );
  }

  function keyboardLineSelection(
    target: HTMLElement,
  ): { start: number; end: number; side: PierreSide } | undefined {
    const gutter = target.closest<HTMLElement>("[data-column-number]");
    if (!gutter) return undefined;
    const newLine = Number.parseInt(gutter.getAttribute("data-diff-new-line") ?? "", 10);
    if (Number.isFinite(newLine)) {
      return { start: newLine, end: newLine, side: "additions" };
    }
    const oldLine = Number.parseInt(gutter.getAttribute("data-diff-old-line") ?? "", 10);
    if (Number.isFinite(oldLine)) {
      return { start: oldLine, end: oldLine, side: "deletions" };
    }
    return undefined;
  }

  function labelGutterUtility(): void {
    const button = host?.shadowRoot?.querySelector("[data-utility-button]");
    if (!(button instanceof HTMLButtonElement)) return;
    button.setAttribute("aria-label", "Add comment to selected lines");
    button.title = "Add comment to selected lines";
  }

  function handleGutterUtilityKeyboardClick(event: Event): void {
    // Pierre handles pointer activation itself. Native keyboard activation
    // emits a click with no detail, so bridge that path to the same callback.
    if (
      !(event instanceof MouseEvent) ||
      event.detail !== 0 ||
      !closestFromEvent(event, "[data-utility-button]") ||
      !selectedRange
    ) return;
    onGutterUtilityClick?.(selectedRange);
    onLineSelected?.(selectedRange);
  }

  function applyTransientLineAnnotation(): void {
    const annotation = transientLineAnnotation;
    if (!annotation || !host || !renderAnnotation) {
      clearTransientLineAnnotation();
      return;
    }

    const slotName = annotationSlotName(annotation);
    const key = [
      slotName,
      stableAnnotationKey(annotation.metadata),
    ].join(":");
    if (transientAnnotationRow?.key === key) {
      if (!hasAnnotationSlot(slotName)) {
        const row = insertTransientAnnotationRow(annotation);
        if (row) {
          transientAnnotationRow = {
            ...transientAnnotationRow,
            ...row,
          };
        }
      }
      return;
    }

    clearTransientLineAnnotation();

    const row = hasAnnotationSlot(slotName) ? undefined : insertTransientAnnotationRow(annotation);
    if (!hasAnnotationSlot(slotName) && !row) return;

    const content = renderAnnotation(annotation);
    if (!content) return;

    const wrapper = document.createElement("div");
    wrapper.dataset.transientAnnotationSlot = "";
    wrapper.slot = slotName;
    wrapper.style.whiteSpace = "normal";
    wrapper.appendChild(content);

    // eslint-disable-next-line svelte/no-dom-manipulating -- Pierre owns this custom element; annotations are passed through its light-DOM slot API.
    host.appendChild(wrapper);
    transientAnnotationRow = {
      key,
      wrapper,
      ...row,
    };
  }

  function clearTransientLineAnnotation(): void {
    const row = transientAnnotationRow;
    row?.wrapper.remove();
    const insertedRows = row?.insertedRows ?? (
      row?.content && row.gutter ? [{ content: row.content, gutter: row.gutter }] : []
    );
    const adjustedColumns = new Map<HTMLElement, number>();
    for (const insertedRow of insertedRows) {
      queueColumnSpanAdjustment(adjustedColumns, insertedRow.content.parentElement, -1);
      queueColumnSpanAdjustment(adjustedColumns, insertedRow.gutter.parentElement, -1);
      insertedRow.content.remove();
      insertedRow.gutter.remove();
    }
    applyColumnSpanAdjustments(adjustedColumns);
    transientAnnotationRow = undefined;
  }

  function syncLineAnnotationWrappers(): void {
    if (!host || !renderAnnotation) {
      clearLineAnnotationWrappers();
      return;
    }
    const activeKeys = new Set<string>();
    for (const annotation of lineAnnotations) {
      const slotName = annotationSlotName(annotation);
      const key = `${slotName}:${stableAnnotationKey(annotation)}`;
      activeKeys.add(key);
      if (lineAnnotationWrappers.has(key)) continue;

      const content = renderAnnotation(annotation);
      if (!content) continue;

      const wrapper = document.createElement("div");
      wrapper.dataset.forgeLineAnnotationWrapper = "";
      wrapper.slot = slotName;
      wrapper.style.whiteSpace = "normal";
      wrapper.appendChild(content);
      // eslint-disable-next-line svelte/no-dom-manipulating -- Pierre owns this custom element; annotations are passed through its light-DOM slot API.
      host.appendChild(wrapper);
      lineAnnotationWrappers.set(key, wrapper);
    }

    for (const [key, wrapper] of lineAnnotationWrappers) {
      if (activeKeys.has(key)) continue;
      lineAnnotationWrappers.delete(key);
      wrapper.remove();
    }
  }

  function clearLineAnnotationWrappers(): void {
    for (const wrapper of lineAnnotationWrappers.values()) {
      wrapper.remove();
    }
    lineAnnotationWrappers.clear();
  }

  function hasAnnotationSlot(slotName: string): boolean {
    const root = host?.shadowRoot;
    if (!root) return false;
    for (const slot of root.querySelectorAll<HTMLSlotElement>("slot")) {
      if (slot.name === slotName) return true;
    }
    return false;
  }

  function insertTransientAnnotationRow(
    annotation: DiffLineAnnotation<unknown>,
  ): { content: HTMLElement; gutter: HTMLElement; insertedRows: TransientInsertedAnnotationRow[] } | undefined {
    const root = host?.shadowRoot;
    const pre = renderedDiffPre(root);
    if (!pre || !pierreDiff) return undefined;

    const split = pre.getAttribute("data-diff-type") === "split";
    const indexes = getPierreLineIndex(pierreDiff)(
      annotation.lineNumber,
      annotation.side as PierreSide,
    );
    if (!indexes) return undefined;

    const lineIndex = split ? indexes[1] : indexes[0];
    const target = renderedLinePair(pre, lineIndex, split, annotation.side as PierreSide);
    if (!target) return undefined;

    const insertedRows: TransientInsertedAnnotationRow[] = [];
    const adjustedColumns = new Map<HTMLElement, number>();
    const targets = transientAnnotationInsertionTargets(pre, target, split);
    const annotationLine = `0,${lineIndex}`;
    const slotName = annotationSlotName(annotation);
    let primaryRow: TransientInsertedAnnotationRow | undefined;
    for (const insertionTarget of targets) {
      const insertedRow = insertAnnotationRowAfter(
        insertionTarget,
        annotationLine,
        insertionTarget.content === target.content ? slotName : undefined,
      );
      if (!insertedRow) continue;
      insertedRows.push(insertedRow);
      if (insertionTarget.content === target.content) {
        primaryRow = insertedRow;
      }
      queueColumnSpanAdjustment(adjustedColumns, insertedRow.content.parentElement, 1);
      queueColumnSpanAdjustment(adjustedColumns, insertedRow.gutter.parentElement, 1);
    }
    applyColumnSpanAdjustments(adjustedColumns);
    primaryRow ??= insertedRows[0];
    if (!primaryRow) return undefined;
    return { ...primaryRow, insertedRows };
  }

  function transientAnnotationInsertionTargets(
    pre: HTMLPreElement,
    target: RenderedLinePair,
    split: boolean,
  ): RenderedLinePair[] {
    if (!split) return [target];
    const targetContentColumn = target.content.parentElement;
    if (!targetContentColumn) return [target];
    const rowIndex = Array.prototype.indexOf.call(targetContentColumn.children, target.content);
    if (rowIndex < 0) return [target];

    const targets: RenderedLinePair[] = [];
    for (const code of renderedCodeColumns(pre)) {
      const [gutter, content] = Array.from(code.children);
      if (!(gutter instanceof HTMLElement) || !(content instanceof HTMLElement)) continue;
      const contentElement = content.children[rowIndex];
      const gutterElement = gutter.children[rowIndex];
      if (!(contentElement instanceof HTMLElement) || !(gutterElement instanceof HTMLElement)) continue;
      targets.push({
        content: contentElement,
        gutter: gutterElement,
        side: renderedPierreCodeSide(code),
      });
    }
    return targets.length > 0 ? targets : [target];
  }

  function insertAnnotationRowAfter(
    target: RenderedLinePair,
    annotationLine: string,
    slotName: string | undefined,
  ): TransientInsertedAnnotationRow | undefined {
    if (!target.content.parentElement || !target.gutter.parentElement) return undefined;
    const gutter = document.createElement("div");
    gutter.setAttribute("data-gutter-buffer", "annotation");
    gutter.setAttribute("data-buffer-size", "1");
    gutter.style.gridRow = "span 1";

    const content = document.createElement("div");
    content.setAttribute("data-line-annotation", annotationLine);
    const annotationContent = document.createElement("div");
    annotationContent.setAttribute("data-annotation-content", "");
    if (slotName) {
      const slot = document.createElement("slot");
      slot.name = slotName;
      annotationContent.appendChild(slot);
    }
    content.appendChild(annotationContent);

    target.gutter.after(gutter);
    target.content.after(content);
    return { content, gutter };
  }

  function queueColumnSpanAdjustment(
    adjustments: Map<HTMLElement, number>,
    column: Element | null,
    delta: number,
  ): void {
    if (!(column instanceof HTMLElement)) return;
    adjustments.set(column, (adjustments.get(column) ?? 0) + delta);
  }

  function applyColumnSpanAdjustments(adjustments: Map<HTMLElement, number>): void {
    for (const [column, delta] of adjustments) {
      const nextSpan = Math.max(1, currentGridRowSpan(column) + delta);
      column.style.setProperty("grid-row", `span ${nextSpan}`);
    }
  }

  function currentGridRowSpan(column: HTMLElement): number {
    const span = /^span\s+(\d+)/.exec(column.style.getPropertyValue("grid-row").trim());
    const rowSpan = span?.[1];
    if (rowSpan) return Number.parseInt(rowSpan, 10);
    return Math.max(1, column.children.length);
  }

  function annotationSlotName(annotation: DiffLineAnnotation<unknown>): string {
    return `annotation-${annotation.side}-${annotation.lineNumber}`;
  }

  function markLineTarget(
    pre: HTMLPreElement,
    indexes: [number, number] | undefined,
    split: boolean,
    side: PierreSide,
    attributes: Record<string, string>,
  ): void {
    if (!indexes) return;
    const lineIndex = split ? indexes[1] : indexes[0];
    if (!Number.isFinite(lineIndex)) return;
    const pair = renderedLinePair(pre, lineIndex, split, side);
    if (!pair) return;
    pair.content.tabIndex = -1;
    configureLineNumberKeyboardTarget(pair.gutter, side, attributes);
    pair.content.setAttribute("data-diff-path", renderFile.path);
    pair.gutter.setAttribute("data-diff-path", renderFile.path);
    for (const [name, value] of Object.entries(attributes)) {
      pair.content.setAttribute(name, value);
      pair.gutter.setAttribute(name, value);
    }
  }

  function isHostInScrollViewport(): boolean {
    if (!host) return false;
    const root = host.closest(".kit-scrollbox__viewport");
    const hostRect = host.getBoundingClientRect();
    const rootRect = root?.getBoundingClientRect() ?? {
      top: 0,
      bottom: window.innerHeight,
    };
    return hostRect.bottom > rootRect.top && hostRect.top < rootRect.bottom;
  }

  function renderedDiffPre(root = host?.shadowRoot): HTMLPreElement | null {
    return root?.querySelector<HTMLPreElement>("pre[data-diff]") ?? null;
  }

  function expandedContextDebugRows(): Array<{
    altLine: string | null;
    line: string | null;
    text: string;
    type: string | null;
  }> {
    const root = host?.shadowRoot;
    if (!root) return [];
    return Array.from(root.querySelectorAll<HTMLElement>("[data-line-type='context-expanded'][data-line]"))
      .slice(0, 12)
      .map((row) => ({
        altLine: row.getAttribute("data-alt-line"),
        line: row.getAttribute("data-line"),
        text: (row.textContent ?? "").trim().slice(0, 120),
        type: row.getAttribute("data-line-type"),
      }));
  }

  function removeStalePlaceholderPres(): void {
    const root = host?.shadowRoot;
    if (!root) return;
    for (const pre of root.querySelectorAll<HTMLPreElement>("pre:not([data-diff])")) {
      if (pre.childElementCount === 0 && !pre.textContent?.trim()) {
        pre.remove();
      }
    }
  }

  function refreshRenderedLineRows(pre: HTMLPreElement, split: boolean): void {
    const next = new Map<number, RenderedLinePair[]>();
    for (const code of renderedCodeColumns(pre)) {
      const side = split ? renderedPierreCodeSide(code) : undefined;
      const [gutter, content] = Array.from(code.children);
      if (!gutter || !content) continue;
      const contentRows = Array.from(content.children);
      const gutterRows = Array.from(gutter.children);
      for (let index = 0; index < contentRows.length; index += 1) {
        const contentElement = contentRows[index];
        const gutterElement = gutterRows[index];
        if (!(contentElement instanceof HTMLElement) || !(gutterElement instanceof HTMLElement)) {
          continue;
        }
        const lineIndex = parseRenderedLineIndex(contentElement, split);
        if (lineIndex == null) continue;
        const rows = next.get(lineIndex) ?? [];
        rows.push({ content: contentElement, gutter: gutterElement, side });
        next.set(lineIndex, rows);
      }
    }
    renderedLineRows = next;
  }

  function linePairMatchesSide(
    pair: RenderedLinePair,
    split: boolean,
    side: PierreSide | undefined,
  ): boolean {
    return !split || side == null || pair.side === side;
  }

  function renderedLinePair(
    pre: HTMLPreElement,
    targetIndex: number,
    split: boolean,
    side?: PierreSide,
  ): RenderedLinePair | undefined {
    const cached = renderedLineRows.get(targetIndex)?.find((pair) =>
      linePairMatchesSide(pair, split, side)
    );
    if (cached) return cached;
    for (const code of renderedCodeColumns(pre)) {
      const codeSide = split ? renderedPierreCodeSide(code) : undefined;
      if (split && side != null && codeSide !== side) continue;
      const [gutter, content] = Array.from(code.children);
      if (!gutter || !content) continue;
      const gutterRows = Array.from(gutter.children);
      for (const contentElement of Array.from(content.children)) {
        if (!(contentElement instanceof HTMLElement)) continue;
        const lineIndex = parseRenderedLineIndex(contentElement, split);
        if (lineIndex === targetIndex) {
          const index = Array.prototype.indexOf.call(content.children, contentElement);
          const gutterElement = gutterRows[index];
          if (gutterElement instanceof HTMLElement) {
            return { content: contentElement, gutter: gutterElement, side: codeSide };
          }
        }
        if ((lineIndex ?? 0) > targetIndex) return undefined;
      }
    }
    return undefined;
  }

  function hasCollapsedContext(f: DiffFile): boolean {
    let previousOldEnd = 1;
    for (const hunk of f.hunks ?? []) {
      if (hunk.old_start > previousOldEnd) return true;
      previousOldEnd = hunk.old_start + hunk.old_count;
    }
    return false;
  }

  function applyHunkHeaderLabels(): void {
    const root = host?.shadowRoot;
    if (!root || !pierreFile) return;

    const labels = root.querySelectorAll<HTMLElement>(
      "[data-separator='line-info'] [data-unmodified-lines]",
    );
    let nextSeparatorHunkIndex = 0;
    for (const label of labels) {
      const separator = label.closest("[data-separator][data-expand-index]");
      let hunkIndex = Number(separator?.getAttribute("data-expand-index"));
      if (!Number.isFinite(hunkIndex)) {
        hunkIndex = nextRenderedSeparatorHunkIndex(pierreFile, nextSeparatorHunkIndex);
      }
      if (Number.isFinite(hunkIndex)) {
        nextSeparatorHunkIndex = Math.max(nextSeparatorHunkIndex, hunkIndex + 1);
      }
      const hunkHeader = Number.isFinite(hunkIndex)
        ? pierreFile.hunks[hunkIndex]?.hunkSpecs?.trim()
        : undefined;
      if (!hunkHeader) continue;

      const lineInfo = label.textContent?.trim() ?? "";
      if (lineInfo.startsWith(`${hunkHeader} - `)) continue;
      label.textContent = lineInfo && lineInfo !== hunkHeader
        ? `${hunkHeader} - ${lineInfo}`
        : hunkHeader;
    }
  }

  function nextRenderedSeparatorHunkIndex(
    fileDiff: FileDiffMetadata,
    startIndex: number,
  ): number {
    let hunkIndex = startIndex;
    while (hunkIndex < fileDiff.hunks.length) {
      if ((fileDiff.hunks[hunkIndex]?.collapsedBefore ?? 0) > 0) return hunkIndex;
      hunkIndex += 1;
    }
    return Number.NaN;
  }
</script>

<div
  class="pierre-diff-shell"
  class:pierre-diff-shell--loading={!rendered}
  aria-busy={!rendered}
>
  <diffs-container
    class="pierre-diff"
    class:pierre-diff--pending={!rendered}
    hidden={emptyTextualDiff}
    bind:this={host}
  ></diffs-container>
  {#if rendered && emptyTextualDiff}
    <div class="empty-textual-diff">No textual changes</div>
  {/if}
  {#if !rendered}
    <div class="pierre-diff-loading">
      <Spinner size={18} label="Loading diff" />
      <span aria-hidden="true">Loading diff</span>
    </div>
  {/if}
</div>
{#if contextError}
  <div class="context-error" role="alert">
    Could not load more context: {contextError}
    <Button size="sm" onclick={retryFullContextLoad}>Retry</Button>
  </div>
{/if}

<style>
  .pierre-diff-shell {
    position: relative;
    min-width: 100%;
    width: 100%;
    background: var(--bg-surface);
  }

  .pierre-diff-shell--loading {
    min-height: 96px;
  }

  .pierre-diff {
    min-width: 100%;
    width: 100%;
  }

  .pierre-diff--pending {
    visibility: hidden;
  }

  .pierre-diff:empty {
    min-height: 48px;
  }

  .empty-textual-diff {
    padding: 20px;
    color: var(--diff-line-num);
    font-size: var(--font-size-sm);
    font-style: italic;
    text-align: center;
  }

  .pierre-diff-loading {
    position: absolute;
    inset: 0;
    display: flex;
    min-height: 96px;
    align-items: center;
    justify-content: center;
    gap: 8px;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
    background: var(--bg-surface);
  }

  .context-error {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 6px 12px;
    color: var(--danger);
    border-top: 1px solid var(--diff-border);
    font-size: var(--font-size-xs);
  }

</style>
