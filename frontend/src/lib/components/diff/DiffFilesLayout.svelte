<script lang="ts">
  import { overlayScrollbars, SplitResizeHandle } from "@kenn-io/kit-ui";
  import { sharedStoredText } from "../../utils/stored-text.js";
  import { Effect } from "effect";
  import { untrack } from "svelte";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { observeResize } from "../../browser/observers.js";
  import type { ProviderCapabilities, RepoOperations } from "../../api/types.js";
  import type { SplitResizeEvent } from "@kenn-io/kit-ui";
  import { operationGate } from "../detail/operation-gates.js";
  import DiffSidebar from "./DiffSidebar.svelte";
  import DiffToolbar from "./DiffToolbar.svelte";
  import DiffView from "./DiffView.svelte";
  import type { ReviewThread } from "./review-thread-context.js";
  import { SPLIT_HANDLE_SIZE } from "../../utils/split-handle.js";

  import type { RepositoryKey } from "../../api/repository-key.js";

  interface Props {
    reportErrors?: boolean;
    provider: string;
    repositoryKey?: RepositoryKey | undefined;
    platformHost?: string | undefined;
    itemURL?: string | undefined;
    webURL?: string | undefined;
    defaultBranch?: string | undefined;
    owner: string;
    name: string;
    repoPath: string;
    number: number;
    diffHeadSHA?: string | undefined;
    currentHeadSHA?: string | undefined;
    capabilities?: ProviderCapabilities | undefined;
    /** Per-operation mutation availability from the detail payload;
     * gates review publishing and thread replies alongside the
     * capability flags. Absent entries gate nothing. */
    operations?: RepoOperations | undefined;
    reviewThreads?: ReviewThread[];
    initialScrollTop?: number;
    onScrollTopChange?: ((scrollTop: number) => void) | undefined;
    keyboardActive?: boolean;
    pageKeyboardActive?: boolean;
    /** Phone-like presentation: one-row toolbar, file tree hidden until the
     * user turns on the file list from the overflow menu. */
    phonePresentation?: boolean;
  }

  const {
    provider,
    repositoryKey,
    platformHost,
    itemURL,
    webURL,
    defaultBranch,
    reportErrors = false,
    owner,
    name,
    repoPath,
    number,
    diffHeadSHA = undefined,
    currentHeadSHA = undefined,
    capabilities = undefined,
    operations = undefined,
    reviewThreads = [],
    initialScrollTop = 0,
    onScrollTopChange,
    keyboardActive = true,
    pageKeyboardActive = keyboardActive,
    phonePresentation = false,
  }: Props = $props();

  const reviewDraftGate = $derived(operationGate(operations?.review_draft));
  const runtime = getAppRuntime();
  const replyThreadGate = $derived(operationGate(operations?.reply_review_thread));
  // When the provider supports review authoring but the operation is
  // unavailable (missing write credential, rate limit), the authoring
  // affordances disappear — surface why instead of leaving the user
  // guessing.
  const reviewUnavailableReason = $derived(
    (capabilities?.review_draft_mutation ?? false) && reviewDraftGate.unavailable ? reviewDraftGate.reason : undefined,
  );

  const storageKey = "diff-file-tree-width";
  const defaultFileTreeWidth = 280;
  const minFileTreeWidth = 200;
  const maxFileTreeWidth = 520;
  const minDiffPaneWidth = 320;
  const resizeHandleWidth = SPLIT_HANDLE_SIZE;
  let fileTreeResizeStartWidth = 0;

  function safeGetItem(key: string): string | null {
    return sharedStoredText(key).read();
  }

  function safeSetItem(key: string, value: string): void {
    sharedStoredText(key).write(value);
  }

  function layoutMaxFileTreeWidth(): number {
    if (filesLayoutWidth <= 0) {
      return maxFileTreeWidth;
    }
    return Math.max(0, filesLayoutWidth - minDiffPaneWidth - resizeHandleWidth);
  }

  function minAllowedFileTreeWidth(): number {
    return Math.min(minFileTreeWidth, layoutMaxFileTreeWidth());
  }

  function maxAllowedFileTreeWidth(): number {
    return Math.min(maxFileTreeWidth, layoutMaxFileTreeWidth());
  }

  function clampFileTreeWidth(width: number): number {
    return Math.max(minAllowedFileTreeWidth(), Math.min(maxAllowedFileTreeWidth(), Math.round(width)));
  }

  function loadFileTreeWidth(): number {
    const raw = safeGetItem(storageKey) ?? "";
    return /^\d+$/.test(raw) ? clampFileTreeWidth(Number(raw)) : defaultFileTreeWidth;
  }

  let filesLayout: HTMLDivElement | undefined = $state();
  let filesLayoutWidth = $state(0);
  let fileTreeWidth = $state(loadFileTreeWidth());
  let fileTreeHidden = $state(untrack(() => phonePresentation));

  function toggleFileTree(): void {
    fileTreeHidden = !fileTreeHidden;
  }

  function saveFileTreeWidth(width: number): void {
    safeSetItem(storageKey, String(width));
  }

  function updateFilesLayoutWidth(width: number): void {
    if (!Number.isFinite(width) || width <= 0) return;
    filesLayoutWidth = Math.round(width);
    fileTreeWidth = clampFileTreeWidth(fileTreeWidth);
  }

  function handleFileTreeResizeStart(): void {
    fileTreeResizeStartWidth = fileTreeWidth;
  }

  function widthFromResize(event: SplitResizeEvent): number {
    return clampFileTreeWidth(fileTreeResizeStartWidth + event.delta);
  }

  function handleFileTreeResize(event: SplitResizeEvent): void {
    fileTreeWidth = widthFromResize(event);
  }

  function handleFileTreeResizeEnd(event: SplitResizeEvent): void {
    const finalWidth = widthFromResize(event);
    fileTreeWidth = finalWidth;
    saveFileTreeWidth(finalWidth);
  }

  $effect(() => {
    const layout = filesLayout;
    if (!layout) return;

    updateFilesLayoutWidth(layout.getBoundingClientRect().width);
    if (typeof ResizeObserver === "undefined") return;
    const execution = untrack(() =>
      runtime.runCommand(
        Effect.scoped(
          observeResize(layout, (entries) => {
            updateFilesLayoutWidth(entries[0]?.contentRect.width ?? layout.getBoundingClientRect().width);
          }).pipe(Effect.andThen(Effect.never)),
        ),
        { operation: "observe diff files layout", safeContext: {}, onFailure: () => {} },
      ),
    );
    return execution.interrupt;
  });
</script>

<div class="files-view">
  <DiffToolbar phone={phonePresentation} fileListHidden={fileTreeHidden} onToggleFileList={toggleFileTree} />
  <div class="files-layout" bind:this={filesLayout}>
    {#if !fileTreeHidden}
      <aside
        class="files-sidebar"
        aria-label="Changed files"
        style:--diff-file-tree-width={`${fileTreeWidth}px`}
        {@attach overlayScrollbars({ axis: "y" })}
      >
        <DiffSidebar showCommits={false} onCollapseFileTree={toggleFileTree} />
      </aside>
      <SplitResizeHandle
        ariaLabel="Resize file tree"
        orientation="horizontal"
        ariaValueMin={minAllowedFileTreeWidth()}
        ariaValueMax={maxAllowedFileTreeWidth()}
        ariaValueNow={fileTreeWidth}
        onResizeStart={handleFileTreeResizeStart}
        onResize={handleFileTreeResize}
        onResizeEnd={handleFileTreeResizeEnd}
      />
    {/if}
    <div class="files-main">
      <DiffView
        {reportErrors}
        {provider}
        {repositoryKey}
        {platformHost}
        {itemURL}
        {webURL}
        {defaultBranch}
        {owner}
        {name}
        {repoPath}
        {number}
        {diffHeadSHA}
        {currentHeadSHA}
        {reviewThreads}
        reviewDraftMutation={(capabilities?.review_draft_mutation ?? false) && !reviewDraftGate.unavailable}
        canReplyToThreads={(capabilities?.thread_reply ?? false) && !replyThreadGate.unavailable}
        {reviewUnavailableReason}
        {keyboardActive}
        {pageKeyboardActive}
        supportedReviewActions={capabilities?.supported_review_actions ?? []}
        nativeMultilineRanges={capabilities?.native_multiline_ranges ?? false}
        {initialScrollTop}
        {onScrollTopChange}
      />
    </div>
  </div>
</div>

<style>
  .files-view {
    display: flex;
    flex: 1;
    flex-direction: column;
    min-height: 0;
    overflow: hidden;
  }

  .files-layout {
    display: flex;
    flex: 1;
    min-height: 0;
    overflow: hidden;
  }

  .files-sidebar {
    width: var(--diff-file-tree-width, 280px);
    flex-shrink: 0;
    background: var(--bg-surface);
    overflow-y: auto;
    display: flex;
    flex-direction: column;
  }

  .files-main {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
    overflow: hidden;
  }

  @media (max-width: 760px) {
    .files-layout {
      flex-direction: column;
    }

    .files-sidebar {
      width: 100%;
      max-height: 35vh;
      border-right: none;
      border-bottom: 1px solid var(--border-default);
    }

    .files-layout > :global(.kit-split-resize-handle) {
      display: none;
    }

    .files-main {
      flex: 1;
      min-height: 0;
    }
  }
</style>
