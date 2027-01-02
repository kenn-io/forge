<script lang="ts">
  import { Button, EmptyState, Spinner } from "@kenn-io/kit-ui";
  import AlertTriangleIcon from "@lucide/svelte/icons/alert-triangle";
  import { Effect } from "effect";
  import { onMount, tick, untrack } from "svelte";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import type { AppExecution } from "../../app/runtime.js";
  import { nextAnimationFrame } from "../../browser/animation-frame.js";
  import { getStores } from "../../context.js";
  import { repositoryDownloadingMessage, type DiffScrollTarget } from "../../stores/diff.svelte.js";
  import type { DiffReviewDraftComment } from "../../stores/diff-review-draft.svelte.js";
  import type { ReviewThread } from "./review-thread-context.js";
  import { providerItemKey } from "../../stores/provider-key.js";
  import { registerCheatsheetEntries } from "../../stores/keyboard/registry.svelte.js";
  import { navigationKeysEnabled } from "../../stores/keyboard/navigation-keys.svelte.js";
  import type { CheatsheetEntry } from "../../stores/keyboard/types.js";
  import ErrorShown from "../shared/ErrorShown.svelte";

  const stores = getStores();
  const diffStore = stores.diff;
  const diffReviewDraft = stores.diffReviewDraft;
  const runtime = getAppRuntime();
  import { ScrollBox } from "@kenn-io/kit-ui";
  import DiffFileComponent from "./DiffFile.svelte";
  import { DiffContextPrefetch } from "./diff-context-prefetch.js";
  import { DiffLineVirtualizer } from "./diff-line-virtualizer.js";
  import { reviewSideFromValue } from "./review-thread-context.js";
  import DiffReviewDraftTray from "./DiffReviewDraftTray.svelte";

  import type { RepositoryKey } from "../../api/repository-key.js";
  import { pendingEditField, prDraftKey } from "../../stores/pr-drafts.svelte.js";

  interface Props {
    reportErrors?: boolean;
    owner: string;
    name: string;
    number: number;
    loadOnMount?: boolean;
    keyboardActive?: boolean;
    pageKeyboardActive?: boolean;
    richPreviewEnabled?: boolean;
    contextExpansionEnabled?: boolean;
    provider: string;
    repositoryKey?: RepositoryKey | undefined;
    platformHost?: string | undefined;
    itemURL?: string | undefined;
    webURL?: string | undefined;
    defaultBranch?: string | undefined;
    repoPath: string;
    reviewMode?: "enabled" | "disabled";
    diffHeadSHA?: string | undefined;
    /** Newest known head of an open pull request; unset once it is closed. */
    currentHeadSHA?: string | undefined;
    reviewDraftMutation?: boolean;
    canReplyToThreads?: boolean;
    /** Why review authoring is unavailable despite the provider
     * supporting it (missing write credential, rate limit). Rendered
     * where the draft tray would otherwise appear. */
    reviewUnavailableReason?: string | undefined;
    supportedReviewActions?: string[];
    nativeMultilineRanges?: boolean;
    reviewThreads?: ReviewThread[];
    initialScrollTop?: number;
    onScrollTopChange?: ((scrollTop: number) => void) | undefined;
  }

  const {
    reportErrors = false,
    owner,
    name,
    number,
    loadOnMount = true,
    keyboardActive = true,
    pageKeyboardActive = keyboardActive,
    richPreviewEnabled = true,
    contextExpansionEnabled = true,
    provider,
    repositoryKey,
    platformHost,
    itemURL,
    webURL,
    defaultBranch,
    repoPath,
    reviewMode = "enabled",
    diffHeadSHA = undefined,
    currentHeadSHA = undefined,
    reviewDraftMutation = false,
    canReplyToThreads = false,
    reviewUnavailableReason = undefined,
    supportedReviewActions = [],
    nativeMultilineRanges = false,
    reviewThreads = [],
    initialScrollTop = 0,
    onScrollTopChange,
  }: Props = $props();

  let diffArea: HTMLDivElement | undefined = $state();
  let diffContent: HTMLDivElement | undefined = $state();
  let diffVirtualizer: DiffLineVirtualizer | undefined = $state();
  let scrollClearExecution: AppExecution<void, never> | undefined;
  let scrollRestoreExecution: AppExecution<void, never> | undefined;
  let scrollTargetExecution: AppExecution<void, never> | undefined;
  let virtualizerWakeExecution: AppExecution<void, never> | undefined;
  let contextGenerationExecution: AppExecution<void, never> | undefined;
  let scrollTargetRun = 0;
  let scrollingToTarget: DiffScrollTarget | null = null;
  let restoredScrollScope = "";
  const maxScrollTargetAttempts = 240;
  const requiredFileTargetVisibleFrames = 20;
  const requiredLineTargetVisibleFrames = 2;
  // A line jump may open hidden lines, which fetches the whole file and can take a while.
  const maxLineTargetAttempts = 1800;

  onMount(() => {
    if (loadOnMount) {
      diffStore.loadDiff(owner, name, number, {
        provider,
        platformHost,
        owner,
        name,
        repoPath,
      });
    }

    return () => {
      scrollTargetRun += 1;
      scrollClearExecution?.interrupt();
      scrollRestoreExecution?.interrupt();
      scrollTargetExecution?.interrupt();
      virtualizerWakeExecution?.interrupt();
      contextGenerationExecution?.interrupt();
      diffStore.clearDiff();
      diffReviewDraft?.clear();
    };
  });

  const diff = $derived(diffStore.getDiff());
  const visibleFiles = $derived(diffStore.getVisibleDiffFiles());
  const navigationFiles = $derived(diffStore.getVisibleFileList()?.files ?? visibleFiles);
  const loading = $derived(diffStore.isDiffLoading());
  const error = $derived(diffStore.getDiffError());
  const reviewWarning = $derived(diffReviewDraft?.getWarning() ?? null);
  const tabWidth = $derived(diffStore.getTabWidth());
  const wordWrap = $derived(diffStore.getWordWrap());
  const filePreviewGeneration = $derived(diffStore.getFilePreviewGeneration());
  const scopeKind = $derived("getScope" in diffStore ? diffStore.getScope().kind : "head");
  // A pull request can move on while its diff is on screen. The review stays
  // bound to the shown head, so that unsent text and the scroll position
  // survive, and publishing names the code that the reviewer saw.
  const reviewHeadSHA = $derived(diff?.diff_head_sha || diffHeadSHA);
  // Once a pull request is closed, only a newer stored diff counts. Forge may
  // never load a diff for a head that only the provider has moved.
  const loadableHeadSHA = $derived(currentHeadSHA || diffHeadSHA);
  const behindHead = $derived(
    scopeKind === "head" && !!loadableHeadSHA && !!diff?.diff_head_sha && diff.diff_head_sha !== loadableHeadSHA,
  );
  const reloadBlockedReason = $derived.by(() => {
    if (diffReviewDraft?.hasPendingCommentEdits()) return "Save or cancel draft comment edits before reloading";
    if (diffReviewDraft?.hasUnsentText()) return "Submit or cancel unsent comments before reloading";
    return undefined;
  });
  const reviewEnabled = $derived(
    reviewMode === "enabled" &&
      reviewDraftMutation &&
      supportedReviewActions.length > 0 &&
      scopeKind === "head" &&
      !!reviewHeadSHA &&
      !diff?.stale,
  );
  const diffScrollScopeKey = $derived(
    `${provider}\0${platformHost ?? ""}\0${repoPath}\0${number}\0${reviewHeadSHA ?? ""}`,
  );
  const nextContextPrefetchIdentity = $derived(
    `${provider}\0${platformHost ?? ""}\0${repoPath}\0${number}\0${filePreviewGeneration}`,
  );

  $effect(() => {
    const identity = nextContextPrefetchIdentity;
    contextGenerationExecution?.interrupt();
    contextGenerationExecution = runtime.runCommand(
      Effect.gen(function* () {
        const prefetch = yield* DiffContextPrefetch;
        yield* prefetch.setGeneration(identity);
      }),
      {
        operation: "set diff context prefetch generation",
        safeContext: { surface: "diff" },
        onFailure: () => {},
      },
    );
  });

  $effect(() => {
    const nextRef = { provider, platformHost, owner, name, repoPath };
    const nextNumber = number;
    const nextReviewEnabled = reviewEnabled;
    const nextDiffHeadSHA = reviewHeadSHA;
    untrack(() => {
      diffReviewDraft?.setContext(nextRef, nextNumber, nextReviewEnabled, nextDiffHeadSHA);
    });
  });

  $effect(() => {
    const area = diffArea;
    const restoreKey = diffScrollScopeKey;
    const restoreTop = initialScrollTop;
    if (!area || !diff || loading || restoredScrollScope === restoreKey) return;
    restoredScrollScope = restoreKey;
    scrollRestoreExecution?.interrupt();
    scrollRestoreExecution = untrack(() =>
      runtime.runCommand(
        nextAnimationFrame.pipe(
          Effect.andThen(
            Effect.sync(() => {
              if (diffArea !== area) return;
              area.scrollTop = Math.max(0, restoreTop);
              wakeDiffVirtualizer();
            }),
          ),
          Effect.asVoid,
        ),
        { operation: "restore diff scroll position", safeContext: {}, onFailure: () => {} },
      ),
    );
  });

  $effect(() => {
    const area = diffArea;
    const content = diffContent;
    if (!area || !content || typeof ResizeObserver === "undefined" || typeof IntersectionObserver === "undefined") {
      diffVirtualizer = undefined;
      return;
    }

    const virtualizer = new DiffLineVirtualizer();
    virtualizer.setup(area, content);
    diffVirtualizer = virtualizer;

    return () => {
      virtualizer.cleanUp();
      if (diffVirtualizer === virtualizer) {
        diffVirtualizer = undefined;
      }
    };
  });

  function scrollViewportYWithinDiffArea(y: number, offset = 0): void {
    if (!diffArea) return;
    diffArea.scrollTop += y - diffArea.getBoundingClientRect().top - offset;
    wakeDiffVirtualizer();
  }

  function scrollWithinDiffArea(el: Element, offset = 0): void {
    scrollViewportYWithinDiffArea(el.getBoundingClientRect().top, offset);
  }

  function diffFileElement(path: string): HTMLElement | null {
    if (!diffArea) return null;
    for (const el of diffArea.querySelectorAll<HTMLElement>("[data-file-path]")) {
      if (el.dataset.filePath === path) return el;
    }
    return null;
  }

  function isFileVisible(path: string): boolean {
    if (!diffArea) return false;
    const el = diffFileElement(path);
    if (!el) return false;
    const areaRect = diffArea.getBoundingClientRect();
    const elRect = el.getBoundingClientRect();
    return elRect.bottom > areaRect.top && elRect.top < areaRect.bottom;
  }

  function scrollToFile(path: string): boolean {
    if (!diffArea) return false;
    const el = diffFileElement(path);
    if (el) {
      const areaRect = diffArea.getBoundingClientRect();
      const elRect = el.getBoundingClientRect();
      if (areaRect.height <= 0 || elRect.height <= 0) {
        return false;
      }
      diffArea.scrollTop += elRect.top - areaRect.top;
      wakeDiffVirtualizer();
    } else {
      return false;
    }
    return isFileVisible(path);
  }

  function finishProgrammaticScroll(): void {
    // Clear the scrolling flag after the instant scroll so the next user-initiated
    // scroll event resumes active file tracking.
    scrollClearExecution?.interrupt();
    scrollClearExecution = runtime.runCommand(
      nextAnimationFrame.pipe(Effect.andThen(Effect.sync(diffStore.clearScrolling)), Effect.asVoid),
      { operation: "finish programmatic diff scroll", safeContext: {}, onFailure: () => {} },
    );
  }

  function cancelPendingProgrammaticScroll(): void {
    scrollTargetRun += 1;
    scrollTargetExecution?.interrupt();
    scrollingToTarget = null;
    diffStore.consumeScrollTarget();
    diffStore.clearScrolling();
    scrollClearExecution?.interrupt();
  }

  function cancelProgrammaticScrollIfUserOverrides(): void {
    if (scrollingToTarget || normalizeScrollTarget(diffStore.getScrollTarget()) || diffStore.isScrolling()) {
      cancelPendingProgrammaticScroll();
    }
  }

  function queryDiffElement(selector: string): HTMLElement | null {
    if (!diffArea) return null;
    const lightMatch = diffArea.querySelector<HTMLElement>(selector);
    if (lightMatch) return lightMatch;
    for (const host of diffArea.querySelectorAll<HTMLElement>("*")) {
      const match = host.shadowRoot?.querySelector<HTMLElement>(selector);
      if (match) return match;
    }
    return null;
  }

  function lineTargetElement(target: DiffScrollTarget): HTMLElement | null {
    const attr = target.side === "left" ? "data-diff-old-line" : "data-diff-new-line";
    return queryDiffElement(
      `[data-diff-path="${CSS.escape(target.path)}"][${attr}="${CSS.escape(String(target.line))}"]`,
    );
  }

  // A comment Pierre holds but hasn't slotted into a drawn line has no box.
  function draftCommentElement(id: string): HTMLElement | null {
    const el = queryDiffElement(`[data-draft-comment-id="${CSS.escape(id)}"]`);
    return el && el.getClientRects().length > 0 ? el : null;
  }

  function scrollToTarget(target: DiffScrollTarget): boolean {
    if (!diffArea) return false;
    if (target.line == null) return scrollToFile(target.path);

    const commentEl = target.draftCommentID === undefined ? null : draftCommentElement(target.draftCommentID);
    const targetEl = commentEl ?? lineTargetElement(target);
    if (!targetEl) {
      // Lines far from the viewport are not drawn; scroll to where this one will be.
      const file = diffFileElement(target.path);
      const lineTop = file ? diffVirtualizer?.lineTop(file, target.line, target.side) : undefined;
      if (lineTop === undefined) {
        void scrollToFile(target.path);
      } else {
        scrollViewportYWithinDiffArea(lineTop, 72);
      }
      return false;
    }

    scrollWithinDiffArea(targetEl, 72);
    targetEl.dispatchEvent(
      new CustomEvent("diff-line-reached", {
        bubbles: true,
        composed: true,
        detail: { line: target.line, side: target.side ?? "right" },
      }),
    );
    // Its line is on screen, but the draft comment itself is still to come.
    if (target.draftCommentID !== undefined && !commentEl) return false;
    targetEl.focus({ preventScroll: true });
    return true;
  }

  // Unchanged lines around the hunks sit under a bar; a shift-click on it opens them all.
  // The bar below the last change is drawn only once the whole file is loaded, so for a
  // line there, click the bar above it first to load the file, without opening all of its lines.
  // Returns "line" once the line's own bar is clicked, and "file" while waiting on that load.
  function openHiddenLines(
    path: string,
    line: number,
    side: "left" | "right" = "right",
    fileRequested = false,
  ): "line" | "file" | null {
    const hunks = visibleFiles.find((file) => file.path === path)?.hunks ?? [];
    const starts = hunks.map((hunk) => (side === "left" ? hunk.old_start : hunk.new_start));
    // A line inside a change section is under no bar, only not drawn yet.
    if (
      hunks.some(
        (hunk, i) => line >= starts[i]! && line < starts[i]! + (side === "left" ? hunk.old_count : hunk.new_count),
      )
    ) {
      return null;
    }
    const next = starts.findIndex((start) => line < start);
    const bar = next === -1 ? hunks.length : next;
    // Until the diff has rendered, the bar's click handler is not attached.
    const file = diffFileElement(path);
    const root = file?.querySelector<HTMLElement>(
      '.kit-pierre-diff__shell[aria-busy="false"] .kit-pierre-diff__container',
    )?.shadowRoot;
    const buttons = [
      ...(root?.querySelectorAll<HTMLElement>("[data-separator][data-expand-index] [data-expand-button]") ?? []),
    ];
    const barIndex = (button: HTMLElement) => button.closest<HTMLElement>("[data-expand-index]")?.dataset.expandIndex;
    let button = buttons.find((candidate) => barIndex(candidate) === String(bar));
    const opensLine = button !== undefined;
    // Another click would restart the load, so ask for the file only once. A line the virtualizer
    // can place is already loaded, and the bar above it now holds unrelated lines.
    const placed = file && diffVirtualizer?.lineTop(file, line, side) !== undefined;
    if (!opensLine && bar === hunks.length && !fileRequested && !placed)
      button = buttons.findLast((candidate) => !candidate.hasAttribute("data-expand-all-button"));
    const waiting = fileRequested ? "file" : null;
    if (!button) return waiting;
    button.dispatchEvent(new MouseEvent("click", { bubbles: true, composed: true, shiftKey: opensLine }));
    return opensLine ? "line" : "file";
  }

  function isScrollTargetVisible(target: DiffScrollTarget): boolean {
    if (!diffArea) return false;
    if (target.line == null) return isFileVisible(target.path);

    const targetEl =
      target.draftCommentID === undefined ? lineTargetElement(target) : draftCommentElement(target.draftCommentID);
    if (!targetEl) return false;

    const areaRect = diffArea.getBoundingClientRect();
    const elRect = targetEl.getBoundingClientRect();
    return areaRect.height > 0 && elRect.height > 0 && elRect.bottom > areaRect.top && elRect.top < areaRect.bottom;
  }

  function isScrollTargetReady(target: DiffScrollTarget): boolean {
    if (target.line != null) return true;
    const el = diffFileElement(target.path);
    if (!el) return false;
    if (el.querySelector(".binary-notice, .kit-pierre-diff__empty")) return true;
    const shell = el.querySelector(".kit-pierre-diff__shell");
    if (shell?.getAttribute("aria-busy") === "true") return false;
    const host = el.querySelector<HTMLElement>(".kit-pierre-diff__container");
    return host ? host.shadowRoot?.querySelector("pre[data-diff]") != null : !el.querySelector(".text-diff");
  }

  // Where no text diff is drawn, the jump ends at the file.
  function jumpToDraftComment(comment: DiffReviewDraftComment): void {
    const side = reviewSideFromValue(comment.side);
    const drawable =
      draftCommentElement(comment.id) !== null ||
      diffStore.isFileCollapsed(owner, name, number, comment.path) ||
      diffFileElement(comment.path)?.querySelector(".text-diff") != null;
    if (drawable) diffStore.requestScrollToLine(comment.path, comment.line, side, comment.id);
    else diffStore.requestScrollToFile(comment.path);
  }

  function wakeDiffVirtualizer(): void {
    const area = diffArea;
    if (!area) return;
    area.dispatchEvent(new Event("scroll"));
    virtualizerWakeExecution?.interrupt();
    virtualizerWakeExecution = runtime.runCommand(
      nextAnimationFrame.pipe(
        Effect.andThen(
          Effect.sync(() => {
            if (diffArea === area) area.dispatchEvent(new Event("scroll"));
          }),
        ),
        Effect.asVoid,
      ),
      { operation: "wake diff virtualizer", safeContext: {}, onFailure: () => {} },
    );
  }

  // Watch for scroll requests from the sidebar file list (via the store).
  // Only consume the target once diffArea is mounted and diff data is available,
  // so the request is not lost if the user clicks a file before diff renders.
  $effect(() => {
    const target = normalizeScrollTarget(diffStore.getScrollTarget());
    if (!target) {
      scrollTargetExecution?.interrupt();
      scrollingToTarget = null;
      return;
    }
    if (target && diffArea && diff) {
      if (scrollingToTarget && sameScrollTarget(scrollingToTarget, target)) return;
      scrollingToTarget = target;
      const run = scrollTargetRun + 1;
      scrollTargetRun = run;
      scrollTargetExecution?.interrupt();
      scrollTargetExecution = untrack(() =>
        runtime.runCommand(scrollToTargetAfterDom(target, run), {
          operation: "scroll diff to target",
          safeContext: { path: target.path, line: target.line ?? 0 },
          onFailure: () => {},
        }),
      );
    }
  });

  const scrollToTargetAfterDom = Effect.fn("DiffView.scrollToTargetAfterDom")(function* (
    target: DiffScrollTarget,
    run: number,
  ) {
    yield* Effect.promise(() => tick());
    if (scrollTargetRun !== run || !sameScrollTarget(normalizeScrollTarget(diffStore.getScrollTarget()), target))
      return;

    // A collapsed file has no lines to jump to.
    if (target.line != null && diffStore.isFileCollapsed(owner, name, number, target.path)) {
      diffStore.toggleFileCollapsed(owner, name, number, target.path);
    }

    const requiredVisibleFrames =
      target.line == null ? requiredFileTargetVisibleFrames : requiredLineTargetVisibleFrames;
    let visibleFrames = 0;
    let targetReached = false;
    let openedHiddenLines: "line" | "file" | null = null;
    // Only a jump that clicked a bar is still waiting on the file.
    for (
      let attempt = 0;
      attempt < (openedHiddenLines ? maxLineTargetAttempts : maxScrollTargetAttempts);
      attempt += 1
    ) {
      yield* nextAnimationFrame;
      if (scrollTargetRun !== run || !sameScrollTarget(normalizeScrollTarget(diffStore.getScrollTarget()), target))
        return;
      if (!targetReached) {
        targetReached = scrollToTarget(target);
      }
      if (!targetReached) {
        visibleFrames = 0;
        // After a failed file load the line is never drawn.
        if (openedHiddenLines && diffFileElement(target.path)?.querySelector(".kit-pierre-diff__context-error")) break;
        // Line 0 is a whole-file comment, which sits under no bar, and a drawn line only awaits its draft.
        if (target.line && openedHiddenLines !== "line" && !lineTargetElement(target)) {
          openedHiddenLines = openHiddenLines(target.path, target.line, target.side, openedHiddenLines === "file");
        }
        continue;
      }
      if (isScrollTargetVisible(target) && isScrollTargetReady(target)) {
        if (target.line == null) {
          targetReached = scrollToTarget(target);
          if (!targetReached) {
            visibleFrames = 0;
            continue;
          }
        }
        visibleFrames += 1;
      } else {
        targetReached = false;
        visibleFrames = 0;
      }
      if (visibleFrames >= requiredVisibleFrames) {
        scrollToTarget(target);
        diffStore.consumeScrollTarget();
        scrollingToTarget = null;
        finishProgrammaticScroll();
        return;
      }
    }
    if (scrollTargetRun === run && sameScrollTarget(normalizeScrollTarget(diffStore.getScrollTarget()), target)) {
      diffStore.consumeScrollTarget();
      scrollingToTarget = null;
      finishProgrammaticScroll();
    }
  });

  function sameScrollTarget(left: DiffScrollTarget | null, right: DiffScrollTarget): boolean {
    return (
      !!left &&
      left.path === right.path &&
      left.line === right.line &&
      left.side === right.side &&
      left.draftCommentID === right.draftCommentID
    );
  }

  function normalizeScrollTarget(target: DiffScrollTarget | string | null): DiffScrollTarget | null {
    if (typeof target === "string") return { path: target };
    return target;
  }

  // Scroll-based active file tracking.
  // Skipped for one frame after programmatic scroll to avoid re-setting activeFile.
  function onDiffScroll(): void {
    if (diffArea) {
      onScrollTopChange?.(diffArea.scrollTop);
    }
    if (!diffArea || !diffContent || !diff) return;
    if (diffStore.isScrolling()) return;
    const rect = diffArea.getBoundingClientRect();
    const threshold = rect.top + 60;

    // Files are stacked in document order, so bisect for the last one that
    // starts above the threshold instead of measuring all of them. A comment
    // inside a file can carry the same attribute, so take direct children only.
    const files = diffContent.querySelectorAll<HTMLElement>(":scope > [data-file-path]");
    let start = 0;
    let end = files.length;
    while (start < end) {
      const middle = (start + end) >>> 1;
      if (files[middle]!.getBoundingClientRect().top <= threshold) start = middle + 1;
      else end = middle;
    }
    const current = files[start - 1]?.dataset.filePath;
    if (current !== undefined) {
      diffStore.setActiveFile(current);
    }
  }

  function isTextEntryTarget(target: EventTarget | null): boolean {
    if (!(target instanceof HTMLElement)) return false;
    const tag = target.tagName;
    return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || target.isContentEditable;
  }

  function pageDiffArea(direction: 1 | -1): void {
    const area = diffArea;
    if (!area) return;
    cancelPendingProgrammaticScroll();
    const maxTop = Math.max(0, area.scrollHeight - area.clientHeight);
    const pageSize = Math.max(1, area.clientHeight - 64);
    area.scrollTop = Math.min(maxTop, Math.max(0, area.scrollTop + pageSize * direction));
    area.focus({ preventScroll: true });
    wakeDiffVirtualizer();
    onScrollTopChange?.(area.scrollTop);
  }

  function shouldContainWheelAtDiffBoundary(event: WheelEvent, area: HTMLElement): boolean {
    if (event.deltaY === 0) return false;

    const maxScrollTop = Math.max(0, area.scrollHeight - area.clientHeight);
    if (maxScrollTop === 0) return true;
    if (event.deltaY < 0) return area.scrollTop <= 0;
    return area.scrollTop >= maxScrollTop - 1;
  }

  function onDiffUserScrollIntent(event: Event): void {
    cancelProgrammaticScrollIfUserOverrides();
    if (!(event instanceof WheelEvent)) return;

    const area = event.currentTarget instanceof HTMLElement ? event.currentTarget : diffArea;
    if (!area || !shouldContainWheelAtDiffBoundary(event, area)) return;
    event.preventDefault();
  }

  function handlePageKeydown(e: KeyboardEvent): boolean {
    if (isTextEntryTarget(e.target)) return false;

    if (e.key === "PageDown" || e.key === "PageUp") {
      if (e.metaKey || e.ctrlKey || e.altKey || !diff) return false;
      e.preventDefault();
      pageDiffArea(e.key === "PageDown" ? 1 : -1);
      return true;
    }
    return false;
  }

  // j/k keyboard navigation between files; PageUp/PageDown page the diff pane.
  function handleKeydown(e: KeyboardEvent): void {
    if (handlePageKeydown(e)) return;
    if (isTextEntryTarget(e.target)) return;
    if (e.metaKey || e.ctrlKey || e.altKey) return;

    // The list beside the diff takes j and k first while it has the keyboard.
    if ((e.key === "j" || e.key === "k") && navigationKeysEnabled() && !e.defaultPrevented) {
      if (!diff || navigationFiles.length === 0) return;
      e.preventDefault();
      const paths = navigationFiles.map((f) => f.path);
      const currentIdx = diffStore.getActiveFile() ? paths.indexOf(diffStore.getActiveFile()!) : -1;
      let nextIdx: number;
      if (e.key === "j") {
        nextIdx = currentIdx < paths.length - 1 ? currentIdx + 1 : currentIdx;
      } else {
        nextIdx = currentIdx > 0 ? currentIdx - 1 : 0;
      }
      const nextPath = paths[nextIdx] ?? null;
      if (nextPath) diffStore.requestScrollToFile(nextPath);
    }

    if (e.key === "[" || e.key === "]") {
      e.preventDefault();
      if (e.key === "[") {
        diffStore.stepPrev();
      } else {
        diffStore.stepNext();
      }
    }
  }

  function handleDiffAreaKeydown(e: KeyboardEvent): void {
    if (keyboardActive) return;
    if (!pageKeyboardActive) {
      if (
        !isTextEntryTarget(e.target) &&
        (e.key === "PageDown" || e.key === "PageUp") &&
        !e.metaKey &&
        !e.ctrlKey &&
        !e.altKey
      ) {
        e.preventDefault();
      }
      return;
    }
    handlePageKeydown(e);
  }

  $effect(() => {
    if (!keyboardActive) return;
    const entry = (id: string, label: string, key: string): CheatsheetEntry => ({
      id: `diff-view.${id}`,
      label,
      binding: { key },
      scope: "detail-pr",
    });
    // A single commit's diff (number 0) has no commits to step through.
    const unregister = registerCheatsheetEntries("diff-view", [
      ...(navigationKeysEnabled()
        ? [entry("next-file", "Next file", "j"), entry("prev-file", "Previous file", "k")]
        : []),
      ...(number ? [entry("prev-commit", "Previous commit", "["), entry("next-commit", "Next commit", "]")] : []),
    ]);
    window.addEventListener("keydown", handleKeydown);
    return () => {
      unregister();
      window.removeEventListener("keydown", handleKeydown);
    };
  });

  $effect(() => {
    const area = diffArea;
    if (!area) return;

    area.addEventListener("wheel", onDiffUserScrollIntent, { passive: false });
    area.addEventListener("touchstart", onDiffUserScrollIntent);
    area.addEventListener("pointerdown", onDiffUserScrollIntent);
    area.addEventListener("keydown", handleDiffAreaKeydown);

    return () => {
      area.removeEventListener("wheel", onDiffUserScrollIntent);
      area.removeEventListener("touchstart", onDiffUserScrollIntent);
      area.removeEventListener("pointerdown", onDiffUserScrollIntent);
      area.removeEventListener("keydown", handleDiffAreaKeydown);
    };
  });
</script>

<div class="diff-view">
  {#if diff?.stale || behindHead}
    <div class="stale-banner" role="status">
      Diff may be outdated -- showing changes as of an earlier version of this PR.
      {#if behindHead}
        <Button
          size="sm"
          title={reloadBlockedReason}
          disabled={reloadBlockedReason !== undefined}
          onclick={() => diffStore.retryDiff()}
        >
          Reload
        </Button>
      {/if}
    </div>
  {/if}

  <div class="diff-body">
    {#if loading && !diff && !error}
      <div class="diff-state">
        <Spinner size={20} label="Loading diff" />
        <p class="diff-state-msg">Loading diff</p>
      </div>
    {:else if error}
      {@const downloading = error === repositoryDownloadingMessage}
      {@const busy = downloading || loading}
      {#if reportErrors && !downloading}
        <ErrorShown
          kind="pr_viewed"
          scope={`${providerItemKey({ provider, platformHost: platformHost ?? "", owner, name, number })}:diff`}
        />
      {/if}
      <!-- The icon slot is always filled, so the message and Retry stay put. -->
      <EmptyState role="status" title={error}>
        {#snippet icon()}
          {#if busy}
            <Spinner size={24} label="Loading diff" />
          {:else}
            <AlertTriangleIcon size="24" />
          {/if}
        {/snippet}
        <Button size="sm" disabled={busy} onclick={() => diffStore.retryDiffWithSync()}>Retry</Button>
      </EmptyState>
    {:else if diff}
      <div class="diff-main">
        <ScrollBox
          class={["diff-area", { "diff-area--word-wrap": wordWrap }]}
          label="Changed file diffs"
          bind:viewport={diffArea}
          onscroll={onDiffScroll}
          tabindex={-1}
          style="tab-size: {tabWidth}; overscroll-behavior: contain"
        >
          <div class="diff-content" bind:this={diffContent}>
            {#if visibleFiles.length === 0}
              <div class="diff-state diff-state--empty">
                <p class="diff-state-msg">No changed files match this category.</p>
              </div>
            {/if}
            {#each visibleFiles as file, index (file.path)}
              <DiffFileComponent
                {file}
                previousFilePath={visibleFiles[index - 1]?.path}
                nextFilePath={visibleFiles[index + 1]?.path}
                contextPrefetchIdentity={nextContextPrefetchIdentity}
                {provider}
                {platformHost}
                {repositoryKey}
                {itemURL}
                {webURL}
                {defaultBranch}
                {owner}
                {name}
                {repoPath}
                {number}
                {richPreviewEnabled}
                {contextExpansionEnabled}
                {reviewEnabled}
                canReplyToThreads={canReplyToThreads && !diff?.stale}
                diffHeadSHA={reviewHeadSHA}
                diffBehindHead={behindHead}
                lineDraftKey={prDraftKey(
                  { provider, platformHost, repositoryKey, owner, name, repoPath },
                  number,
                  `line:${file.path}`,
                )}
                {nativeMultilineRanges}
                {reviewThreads}
                virtualizer={diffVirtualizer}
              />
            {/each}
            {#if reviewEnabled && diffReviewDraft}
              {#if reviewWarning}
                <div class="review-warning">{reviewWarning}</div>
              {/if}
              <DiffReviewDraftTray
                draftKey={prDraftKey(
                  { provider, platformHost, repositoryKey, owner, name, repoPath },
                  number,
                  "summary",
                )}
                editDraftKey={(comment) =>
                  prDraftKey(
                    { provider, platformHost, repositoryKey, owner, name, repoPath },
                    number,
                    pendingEditField(comment),
                  )
                }
                publishBlocked={behindHead}
                onjump={jumpToDraftComment}
              />
            {:else if reviewUnavailableReason}
              <div class="review-warning">{reviewUnavailableReason}</div>
            {/if}
          </div>
        </ScrollBox>
      </div>
    {/if}
  </div>
</div>

<style>
  .diff-view {
    display: flex;
    flex-direction: column;
    flex: 1;
    overflow: hidden;
    background: var(--diff-bg);
  }

  .stale-banner {
    display: flex;
    align-items: center;
    gap: 12px;
    flex-shrink: 0;
    padding: 6px 16px;
    background: var(--diff-stale-bg);
    color: var(--diff-stale-text);
    border-bottom: 1px solid var(--diff-stale-border);
    font-size: var(--font-size-sm);
  }

  .review-warning {
    flex-shrink: 0;
    padding: 8px 12px;
    border-top: 1px solid var(--diff-stale-border);
    background: var(--diff-stale-bg);
    color: var(--diff-stale-text);
    font-size: var(--font-size-sm);
  }

  .diff-body {
    display: flex;
    flex: 1;
    overflow: hidden;
  }

  .diff-main {
    display: flex;
    flex-direction: column;
    flex: 1;
    min-width: 0;
    overflow: hidden;
  }

  .diff-content {
    min-width: 0;
  }

  .diff-state {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: 8px;
    flex: 1;
  }

  .diff-state--empty {
    min-height: 180px;
  }

  .diff-state-msg {
    font-size: var(--font-size-md);
    color: var(--text-muted);
  }
</style>
