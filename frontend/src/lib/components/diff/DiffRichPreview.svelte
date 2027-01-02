<script lang="ts">
  import { ImagePreview, MarkdownDiff, Notice, resolveMarkdownAnchorSplitLines } from "@kenn-io/kit-ui";
  import type { MarkdownAnchorTarget } from "@kenn-io/kit-ui";
  import Info from "@lucide/svelte/icons/info";
  import type { Snippet } from "svelte";
  import type { AppRuntime } from "../../app/runtime.js";
  import type { DiffFile, FilePreview } from "../../api/types.js";
  import { getStores } from "../../context.js";
  import type { DiffViewMode } from "../../stores/diff.svelte.js";
  import type { MutationCallbacks } from "../../stores/ordered-mutations.js";
  import MarkdownHtml from "../shared/MarkdownHtml.svelte";
  import {
    buildMarkdownRichPreview,
    withUnchangedCounterparts,
    type MarkdownRichPreviewBlock,
  } from "../../utils/markdown-rich-preview.js";
  import DiffReviewThreadInlineComment from "./DiffReviewThreadInlineComment.svelte";
  import {
    reviewThreadVersionPlacement,
    reviewThreadTargetLine,
    reviewThreadTargetSide,
    type ReviewThread,
    type ReviewThreadCardPlacement,
  } from "./review-thread-context.js";
  import { buildForgeHref } from "../../features/repo-browser/repoBrowserViewState.js";

  interface Props {
    runtime: AppRuntime;
    file: DiffFile;
    provider: string;
    platformHost?: string | undefined;
    itemURL?: string | undefined;
    owner: string;
    name: string;
    repoPath: string;
    number: number;
    active: boolean;
    viewMode?: DiffViewMode;
    reviewThreads?: ReviewThread[];
    canReplyToThreads?: boolean;
    replyDraftKey?: ((thread: ReviewThread) => string | undefined) | undefined;
    diffHeadSHA?: string | undefined;
    /** The pull request has moved past the shown diff, so a whole file read now may not match it. */
    diffBehindHead?: boolean;
    onreply?: ((thread: ReviewThread, body: string, callbacks: MutationCallbacks) => void) | undefined;
    /** The line-by-line diff, shown when a Markdown file cannot be previewed whole.
     * `fileCardsShown` keeps it from repeating the file-level and outdated cards shown here. */
    textDiff: Snippet<[fileCardsShown: boolean]>;
    loadFileContext: (callbacks: {
      readonly onSuccess: (context: {
        readonly oldText: string;
        readonly newText: string;
        readonly oldGitLFS?: boolean | undefined;
        readonly newGitLFS?: boolean | undefined;
        readonly oldRef?: string | undefined;
        readonly newRef?: string | undefined;
        readonly oldPath?: string | undefined;
        readonly newPath?: string | undefined;
      }) => void;
      readonly onFailure: (message: string) => void;
      readonly onSettled: () => void;
    }) => void;
  }

  const {
    runtime,
    file,
    provider,
    platformHost,
    itemURL,
    owner,
    name,
    repoPath,
    number,
    active,
    viewMode = "unified",
    reviewThreads = [],
    canReplyToThreads = false,
    replyDraftKey,
    diffHeadSHA,
    diffBehindHead = false,
    onreply,
    textDiff,
    loadFileContext,
  }: Props = $props();
  const repoContext = $derived({ provider, platformHost, itemURL, owner, name, repoPath });
  const { diff: diffStore } = getStores();

  type ReviewThreadPlacement = {
    thread: ReviewThread;
    placement: ReviewThreadCardPlacement;
  };
  type AnchoredMarkdownBlock = MarkdownRichPreviewBlock & {
    leftReviewThreads: ReviewThreadPlacement[];
    rightReviewThreads: ReviewThreadPlacement[];
    reviewThreads: ReviewThreadPlacement[];
  };
  interface AnchoredMarkdownPreview {
    blocks: AnchoredMarkdownBlock[];
    blocksByKey: Map<string, AnchoredMarkdownBlock>;
    fallbackReviewThreads: ReviewThreadPlacement[];
  }

  let loading = $state(false);
  let error = $state<string | null>(null);
  let preview = $state<FilePreview | null>(null);
  let requestVersion = 0;
  // Parsing hunks as Markdown breaks tables and code blocks, so both whole files are loaded.
  let documents = $state.raw<{ before: string; after: string } | null>(null);
  let markdownGitLFS = $state<{ ref?: string | undefined; path: string; isNewSide: boolean } | null>(null);
  let documentsFailed = $state(false);
  let documentsSource: DiffFile | null = null;
  let documentsVersion = 0;

  const isMarkdownFile = $derived(isMarkdownPath(file.path));
  const showTextDiff = $derived(
    isMarkdownFile && (documentsFailed || (diffBehindHead && !documents && !markdownGitLFS)),
  );
  // Building parses the whole file. Each step depends on the last by value, so a
  // reply or resolve that leaves the anchored lines alone only re-places threads.
  const anchorSplitLines = $derived(documents ? JSON.stringify(resolveAnchorSplitLines(file, reviewThreads)) : null);
  const documentBlocks = $derived(
    documents && anchorSplitLines !== null
      ? buildMarkdownRichPreview(documents, repoContext, JSON.parse(anchorSplitLines)).blocks
      : null,
  );
  const markdownPreview = $derived(documentBlocks ? anchorReviewThreads(documentBlocks, reviewThreads) : null);
  const text = $derived(preview ? decodeText(preview.content) : "");
  const dataURL = $derived(preview ? `data:${preview.media_type};base64,${preview.content}` : "");
  const isGitLFS = $derived(Boolean(preview?.git_lfs));
  const lfsForgeHref = $derived(
    resolveLFSForgeHref(
      preview?.ref,
      preview?.path || (file.status === "deleted" && file.old_path ? file.old_path : file.path),
      file.status !== "deleted",
    ),
  );
  const markdownLFSForgeHref = $derived(
    markdownGitLFS ? resolveLFSForgeHref(markdownGitLFS.ref, markdownGitLFS.path, markdownGitLFS.isNewSide) : null,
  );
  const kind = $derived(previewKind(file.path, preview?.media_type ?? ""));
  const displayText = $derived(formatText(file.path, text));
  const fallbackReviewThreads = $derived<ReviewThreadPlacement[]>(
    markdownPreview?.fallbackReviewThreads ??
      // A Markdown line thread waits for its block, or for its line in the text diff.
      reviewThreads
        .map((thread) => ({ thread, placement: reviewThreadFallbackPlacement(thread) }))
        .filter(({ placement }) => !isMarkdownFile || placement !== "unavailable"),
  );
  const fileHeaderReviewThreads = $derived(fallbackReviewThreads.filter(({ placement }) => placement === "file"));
  const detachedReviewThreads = $derived(
    fallbackReviewThreads.filter(({ placement }) => placement !== "file" && placement !== "inline"),
  );

  $effect(() => {
    const sourceFile = file;
    const version = ++requestVersion;
    if (!active || isMarkdownFile) {
      loading = false;
      error = null;
      preview = null;
      return;
    }
    loading = true;
    error = null;
    preview = null;
    diffStore.loadFilePreview(owner, name, number, sourceFile.path, undefined, {
      onSuccess: (result) => {
        if (version !== requestVersion) return;
        preview = result;
      },
      onFailure: (message) => {
        if (version !== requestVersion) return;
        error = message;
      },
      onSettled: () => {
        if (version === requestVersion) loading = false;
      },
    });
  });

  $effect(() => {
    const sourceFile = file;
    if (!active || !isMarkdownFile || diffBehindHead || documentsSource === sourceFile) return;
    documentsSource = sourceFile;
    const version = ++documentsVersion;
    documentsFailed = false;
    markdownGitLFS = null;
    loadFileContext({
      onSuccess: ({ oldText, newText, oldGitLFS, newGitLFS, oldRef, newRef, oldPath, newPath }) => {
        if (version !== documentsVersion) return;
        // The head moved during the read. Drop it and read again once the diff is current.
        if (diffBehindHead) {
          documentsSource = null;
          return;
        }
        if (newGitLFS || oldGitLFS) {
          documents = null;
          markdownGitLFS = newGitLFS
            ? { ref: newRef, path: newPath || sourceFile.path, isNewSide: true }
            : { ref: oldRef, path: oldPath || sourceFile.old_path || sourceFile.path, isNewSide: false };
          return;
        }
        markdownGitLFS = null;
        documents = { before: oldText, after: newText };
      },
      onFailure: () => {
        if (version !== documentsVersion) return;
        documents = null;
        markdownGitLFS = null;
        documentsFailed = true;
      },
      onSettled: () => {},
    });
  });

  function resolveLFSForgeHref(ref: string | undefined, path: string, allowHeadFallback: boolean): string | null {
    const fallbackSHA = allowHeadFallback && diffStore.getScope().kind === "head" ? diffHeadSHA : undefined;
    return buildLFSForgeHref(itemURL, provider, platformHost, ref || fallbackSHA, path);
  }

  function buildLFSForgeHref(
    url: string | undefined,
    providerKind: string,
    host: string | undefined,
    sha: string | undefined,
    path: string,
  ): string | null {
    if (!url) return null;
    if (sha) {
      const repoWebURL = url.replace(/\/(?:-\/merge_requests|pulls?|pull-requests)\/\d+(?:[/?#].*)?$/, "");
      if (repoWebURL && repoWebURL !== url) {
        const href = buildForgeHref(
          { provider: providerKind, ...(host ? { platformHost: host } : {}) },
          repoWebURL,
          { type: "commit", name: "", sha, stale: false },
          path,
        );
        if (href) return href;
      }
    }
    return url;
  }

  function decodeText(content: string): string {
    const binary = atob(content);
    const bytes = new Uint8Array(binary.length);
    for (let i = 0; i < binary.length; i++) {
      bytes[i] = binary.charCodeAt(i);
    }
    return new TextDecoder("utf-8", { fatal: false }).decode(bytes);
  }

  function isMarkdownPath(path: string): boolean {
    return [".md", ".markdown", ".mdown", ".mkd"].includes(extension(path));
  }

  function extension(path: string): string {
    const idx = path.lastIndexOf(".");
    return idx >= 0 ? path.slice(idx).toLowerCase() : "";
  }

  function previewKind(path: string, mediaType: string): "markdown" | "image" | "pdf" | "text" | "unsupported" {
    const ext = extension(path);
    if (mediaType.startsWith("image/")) return "image";
    if (mediaType === "application/pdf") return "pdf";
    if (mediaType.includes("markdown") || [".md", ".markdown", ".mdown", ".mkd"].includes(ext)) return "markdown";
    if (
      mediaType.startsWith("text/") ||
      mediaType.includes("json") ||
      mediaType.includes("yaml") ||
      mediaType.includes("toml") ||
      [".css", ".csv", ".html", ".js", ".jsx", ".ts", ".tsx", ".xml"].includes(ext)
    )
      return "text";
    return "unsupported";
  }

  function formatText(path: string, value: string): string {
    if (extension(path) !== ".json") return value;
    try {
      return `${JSON.stringify(JSON.parse(value), null, 2)}\n`;
    } catch {
      return value;
    }
  }

  function resolveAnchorSplitLines(source: DiffFile, threads: ReviewThread[]) {
    const anchorTargets: MarkdownAnchorTarget[] = [];
    for (const thread of threads) {
      if (thread.line_type === "file" || versionPlacement(thread)) continue;
      anchorTargets.push({
        side: reviewThreadTargetSide(thread) === "left" ? "old" : "new",
        line: reviewThreadTargetLine(thread),
      });
    }
    return resolveMarkdownAnchorSplitLines(source, withUnchangedCounterparts(source.hunks, anchorTargets));
  }

  function anchorReviewThreads(built: MarkdownRichPreviewBlock[], threads: ReviewThread[]): AnchoredMarkdownPreview {
    const blocks: AnchoredMarkdownBlock[] = built.map((block) => ({
      ...block,
      leftReviewThreads: [],
      rightReviewThreads: [],
      reviewThreads: [],
    }));
    const fallbackReviewThreads: ReviewThreadPlacement[] = [];
    for (const thread of threads) {
      if (thread.line_type === "file") {
        fallbackReviewThreads.push({ thread, placement: "file" });
        continue;
      }
      const version = versionPlacement(thread);
      if (version) {
        fallbackReviewThreads.push({ thread, placement: version });
        continue;
      }
      const block = blocks.find((candidate) => blockContainsReviewThread(candidate, thread));
      if (!block) {
        fallbackReviewThreads.push({ thread, placement: "unavailable" });
        continue;
      }
      const placement = { thread, placement: "inline" as const };
      block.reviewThreads.push(placement);
      if (reviewThreadTargetSide(thread) === "left") {
        block.leftReviewThreads.push(placement);
      } else {
        block.rightReviewThreads.push(placement);
      }
    }
    sortReviewThreadPlacements(fallbackReviewThreads);
    const blocksByKey = new Map<string, AnchoredMarkdownBlock>();
    for (const block of blocks) {
      sortReviewThreadPlacements(block.reviewThreads);
      sortReviewThreadPlacements(block.leftReviewThreads);
      sortReviewThreadPlacements(block.rightReviewThreads);
      blocksByKey.set(block.key, block);
    }
    return { blocks, blocksByKey, fallbackReviewThreads };
  }

  function sortReviewThreadPlacements(placements: ReviewThreadPlacement[]): void {
    placements.sort(compareReviewThreadPlacements);
  }

  function compareReviewThreadPlacements(left: ReviewThreadPlacement, right: ReviewThreadPlacement): number {
    const lineDelta = reviewThreadTargetLine(left.thread) - reviewThreadTargetLine(right.thread);
    if (lineDelta !== 0) return lineDelta;
    const sideDelta = sideSortValue(left.thread) - sideSortValue(right.thread);
    if (sideDelta !== 0) return sideDelta;
    const createdAtDelta = Date.parse(left.thread.created_at) - Date.parse(right.thread.created_at);
    if (!Number.isNaN(createdAtDelta) && createdAtDelta !== 0) return createdAtDelta;
    return left.thread.id.localeCompare(right.thread.id);
  }

  function sideSortValue(thread: ReviewThread): number {
    return reviewThreadTargetSide(thread) === "left" ? 0 : 1;
  }

  function blockContainsReviewThread(block: MarkdownRichPreviewBlock, thread: ReviewThread): boolean {
    const line = reviewThreadTargetLine(thread);
    if (reviewThreadTargetSide(thread) === "left") {
      return lineInMappedBlock(line, block.oldLines, block.oldStart, block.oldEnd);
    }
    return lineInMappedBlock(line, block.newLines, block.newStart, block.newEnd);
  }

  function lineInMappedBlock(
    line: number,
    mappedLines: number[] | undefined,
    start: number | undefined,
    end: number | undefined,
  ): boolean {
    if (mappedLines?.length) return mappedLines.includes(line);
    return lineInRange(line, start, end);
  }

  function lineInRange(line: number, start: number | undefined, end: number | undefined): boolean {
    return start != null && end != null && line >= start && line <= end;
  }

  function versionPlacement(thread: ReviewThread) {
    return reviewThreadVersionPlacement(thread, diffHeadSHA, diffStore.getScope());
  }

  function reviewThreadFallbackPlacement(thread: ReviewThread): ReviewThreadCardPlacement {
    if (thread.line_type === "file") return "file";
    return versionPlacement(thread) ?? "unavailable";
  }
</script>

<div class="preview-shell">
  {#if showTextDiff}
    <Notice
      variant="inline"
      live={false}
      class="rich-preview-fallback"
      message={
        documentsFailed
          ? "Couldn't load the full file for a rich preview, so here are the line-by-line changes."
          : "Reload to get a rich preview. Until then, here are the line-by-line changes."
      }
    >
      {#snippet icon()}<Info />{/snippet}
    </Notice>
  {/if}
  {#each fileHeaderReviewThreads as placement (placement.thread.id)}
    <DiffReviewThreadInlineComment
      repo={repoContext}
      {runtime}
      thread={placement.thread}
      placement={placement.placement}
      canReply={canReplyToThreads}
      draftKey={replyDraftKey?.(placement.thread)}
      {onreply}
    />
  {/each}
  {#if showTextDiff}
    {@render textDiff(true)}
  {:else if isMarkdownFile}
    {#if markdownGitLFS}
      <div class="preview-state preview-state--lfs">
        <span>Stored in Git LFS — preview unavailable locally.</span>
        {#if markdownLFSForgeHref}
          <a class="preview-lfs-link" href={markdownLFSForgeHref} target="_blank" rel="noreferrer">Open on forge</a>
        {/if}
      </div>
    {:else if markdownPreview}
      <MarkdownDiff preview={markdownPreview} {viewMode}>
        {#snippet afterBlock({ block })}
          {#each markdownPreview.blocksByKey.get(block.key)?.reviewThreads ?? [] as placement (placement.thread.id)}
            <DiffReviewThreadInlineComment
              repo={repoContext}
              {runtime}
              thread={placement.thread}
              placement={placement.placement}
              canReply={canReplyToThreads}
              draftKey={replyDraftKey?.(placement.thread)}
              {onreply}
            />
          {/each}
        {/snippet}
        {#snippet afterBeforeBlock({ block })}
          {#each markdownPreview.blocksByKey.get(block.key)?.leftReviewThreads ?? [] as placement (placement.thread.id)}
            <DiffReviewThreadInlineComment
              repo={repoContext}
              {runtime}
              thread={placement.thread}
              placement={placement.placement}
              canReply={canReplyToThreads}
              draftKey={replyDraftKey?.(placement.thread)}
              {onreply}
            />
          {/each}
        {/snippet}
        {#snippet afterAfterBlock({ block })}
          {#each
            markdownPreview.blocksByKey.get(block.key)?.rightReviewThreads ?? [] as placement (placement.thread.id)
          }
            <DiffReviewThreadInlineComment
              repo={repoContext}
              {runtime}
              thread={placement.thread}
              placement={placement.placement}
              canReply={canReplyToThreads}
              draftKey={replyDraftKey?.(placement.thread)}
              {onreply}
            />
          {/each}
        {/snippet}
      </MarkdownDiff>
    {:else}
      <div class="preview-state">Loading preview</div>
    {/if}
  {:else if loading}
    <div class="preview-state">Loading preview</div>
  {:else if error}
    <div class="preview-state preview-state--error">{error}</div>
  {:else if preview}
    {#if isGitLFS}
      <div class="preview-state preview-state--lfs">
        <span>Stored in Git LFS — preview unavailable locally.</span>
        {#if lfsForgeHref}
          <a class="preview-lfs-link" href={lfsForgeHref} target="_blank" rel="noreferrer">Open on forge</a>
        {/if}
      </div>
    {:else if kind === "markdown"}
      <div class="diff-rich-preview markdown-body">
        <MarkdownHtml raw={text} repo={repoContext} />
      </div>
    {:else if kind === "image"}
      <ImagePreview src={dataURL} alt={file.path} />
    {:else if kind === "pdf"}
      <object class="diff-object-preview" data={dataURL} type={preview.media_type} aria-label={`${file.path} preview`}>
        <a href={dataURL}>Open PDF preview</a>
      </object>
    {:else if kind === "text"}
      <pre class="diff-text-preview">{displayText}</pre>
    {:else}
      <div class="preview-state">No rich preview for {preview.media_type}</div>
    {/if}
  {:else}
    <div class="preview-state">Loading preview</div>
  {/if}
  {#each detachedReviewThreads as placement (placement.thread.id)}
    <DiffReviewThreadInlineComment
      repo={repoContext}
      {runtime}
      thread={placement.thread}
      placement={placement.placement}
      canReply={canReplyToThreads}
      draftKey={replyDraftKey?.(placement.thread)}
      {onreply}
    />
  {/each}
</div>

<style>
  .preview-shell {
    min-height: 140px;
    background: var(--bg-surface);
  }

  /* A full-width strip under the filename bar, its icon in line with the bar's chevron. */
  .preview-shell > :global(.kit-notice.rich-preview-fallback) {
    padding-left: 14px;
    border-radius: 0;
    border-bottom: 1px solid var(--diff-border);
  }

  .preview-state {
    display: flex;
    align-items: center;
    justify-content: center;
    min-height: 140px;
    padding: 20px;
    color: var(--text-muted);
    font-size: var(--font-size-md);
  }

  .preview-state--error {
    color: var(--accent-red);
  }

  .preview-state--lfs {
    flex-direction: column;
    gap: 6px;
    color: var(--text-secondary);
  }

  .preview-lfs-link {
    color: var(--accent-blue);
    text-decoration: underline;
  }

  .diff-rich-preview {
    box-sizing: border-box;
    max-width: 920px;
    padding: 24px 32px 36px;
    color: var(--text-primary);
  }

  .diff-object-preview {
    width: 100%;
    height: min(72vh, 900px);
    border: 0;
    background: var(--bg-surface);
  }

  .diff-text-preview {
    margin: 0;
    padding: 18px 22px 28px;
    color: var(--diff-text);
    background: var(--diff-bg);
    font-family: var(--font-mono);
    font-size: var(--font-size-sm);
    line-height: 1.55;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }
</style>
