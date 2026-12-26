<script lang="ts">
  import { Button } from "@kenn-io/kit-ui";
  import EyeOffIcon from "@lucide/svelte/icons/eye-off";
  import MessageSquareReplyIcon from "@lucide/svelte/icons/message-square-reply";
  import SendIcon from "@lucide/svelte/icons/send";
  import XIcon from "@lucide/svelte/icons/x";
  import { Effect } from "effect";
  import { tick, untrack } from "svelte";
  import type { Attachment } from "svelte/attachments";
  import type { AppExecution, AppRuntime } from "../../app/runtime.js";
  import { makeAnimationFrameScheduler } from "../../browser/animation-frame.js";
  import { observeResize } from "../../browser/observers.js";
  import { getStores } from "../../context.js";
  import type { MutationCallbacks } from "../../stores/ordered-mutations.js";
  import { followPRDraft, isSendingPRDraft, readPRDraft, sendPRDraft, takePRDraft, writePRDraft } from "../../stores/pr-drafts.svelte.js";
  import type { StoreInstances } from "../../types.js";
  import { authorName } from "../../utils/author-name.js";
  import type { RepoContext } from "../../utils/markdown.js";
  import MarkdownHtml from "../shared/MarkdownHtml.svelte";
  import type { ReviewThread, ReviewThreadCardPlacement } from "./review-thread-context.js";
  import { reviewThreadLineLabel, reviewThreadProviderHiddenState } from "./review-thread-context.js";

  interface Props {
    runtime: AppRuntime;
    thread: ReviewThread;
    replies?: ReviewThread["replies"];
    placement?: ReviewThreadCardPlacement;
    canReply?: boolean;
    draftKey?: string | undefined;
    repo?: RepoContext | undefined;
    onreply?: ((thread: ReviewThread, body: string, callbacks: MutationCallbacks) => void) | undefined;
  }

  const {
    runtime,
    thread,
    replies: separateReplies,
    placement = "inline",
    canReply = false,
    draftKey,
    repo = undefined,
    onreply,
  }: Props = $props();
  const replies = $derived(separateReplies ?? thread.replies);
  const stores = getStores() as StoreInstances | undefined;
  // Review comments follow the same line-break setting as the timeline.
  const markdownOptions = $derived({
    collapseSingleLineBreaks: stores?.settings?.getDetailSettings().collapse_single_line_breaks ?? false,
  });

  const keptReply = untrack(() => readPRDraft(draftKey));
  let replying = $state(!!keptReply);
  let replyBody = $state(keptReply ?? "");
  let sending = $state(false);
  const submitting = $derived(sending || isSendingPRDraft(draftKey));
  let error = $state<string | null>(null);
  let textareaEl: HTMLTextAreaElement | undefined = $state();
  let panelWidth = $state<string | undefined>();
  let focusExecution: AppExecution<void, never> | null = null;
  // Comments hidden on the provider that the reader opened; 0 is the first comment.
  let expandedHidden = $state<number[]>([]);
  const rootVisible = $derived(
    reviewThreadProviderHiddenState(thread) === null || expandedHidden.includes(0),
  );

  const hasUnsentReply = $derived(
    replying && canReply && !thread.resolved && replyBody.trim() !== "",
  );
  $effect(() => (hasUnsentReply ? stores?.diffReviewDraft?.holdUnsentText() : undefined));

  function providerHiddenLabel(reason: string | null): string {
    if (!reason) return "Hidden on GitHub";
    const label = reason === "OFF_TOPIC" ? "off-topic" : reason.toLowerCase().replaceAll("_", " ");
    return `Hidden on GitHub: ${label.charAt(0).toUpperCase()}${label.slice(1)}`;
  }

  const setupThreadLayout: Attachment<HTMLDivElement> = (node) => {
    const execution = runtime.runCommand(
      Effect.scoped(
        Effect.gen(function* () {
          const layoutScheduler = yield* makeAnimationFrameScheduler(
            Effect.sync(() => updatePanelWidth(node)),
          );
          const scheduleLayout = (): void => {
            layoutScheduler.schedule();
          };
          const container = layoutContainer(node);
          yield* Effect.acquireRelease(
            Effect.sync(() => {
              container?.addEventListener("scroll", scheduleLayout, { passive: true });
              window.addEventListener("resize", scheduleLayout);
              scheduleLayout();
            }),
            () => Effect.sync(() => {
              container?.removeEventListener("scroll", scheduleLayout);
              window.removeEventListener("resize", scheduleLayout);
            }),
          );
          if (typeof ResizeObserver !== "undefined") {
            if (container) yield* observeResize(container, scheduleLayout);
            yield* observeResize(node, scheduleLayout);
          }
          return yield* Effect.never;
        }),
      ),
      {
        operation: "own diff review thread layout",
        safeContext: { threadId: thread.id },
        onFailure: () => {},
      },
    );
    return execution.interrupt;
  };

  function updatePanelWidth(element: HTMLElement): void {
    const container = layoutContainer(element);
    if (!container) {
      panelWidth = undefined;
      return;
    }
    const containerRect = container.getBoundingClientRect();
    const threadRect = element.getBoundingClientRect();
    const available = Math.floor(containerRect.right - threadRect.left - 12);
    panelWidth = available > 0 ? `${available}px` : undefined;
  }

  function layoutContainer(element: HTMLElement): HTMLElement | null {
    const root = element.getRootNode();
    if (root instanceof ShadowRoot && root.host instanceof HTMLElement) {
      return closestLayoutContainer(root.host);
    }
    return closestLayoutContainer(element);
  }

  function closestLayoutContainer(element: HTMLElement): HTMLElement | null {
    return (
      element.closest(".kit-markdown-diff__pane") ??
      element.closest(".kit-markdown-diff__surface") ??
      element.closest(".diff-rich-preview") ??
      element.closest(".preview-shell") ??
      element.closest(".file-content") ??
      element.closest(".diff-area")
    );
  }

  function startReply(): void {
    focusExecution?.interrupt();
    replyBody = readPRDraft(draftKey) ?? "";
    replying = true;
    error = null;
    focusExecution = runtime.runCommand(
      Effect.promise(() => tick()).pipe(
        Effect.andThen(Effect.sync(() => textareaEl?.focus({ preventScroll: true }))),
      ),
      {
        operation: "focus inline review reply",
        safeContext: { threadId: thread.id },
        onFailure: () => {},
      },
    );
  }

  function cancelReply(): void {
    takePRDraft(draftKey);
    closeReply();
  }

  function closeReply(): void {
    focusExecution?.interrupt();
    focusExecution = null;
    replying = false;
    replyBody = "";
    error = null;
  }

  function submitReply(): void {
    if (replyBody.trim() === "") {
      error = "Reply body must not be empty";
      return;
    }
    if (!onreply) return;
    const body = replyBody;
    sending = true;
    error = null;
    void sendPRDraft(draftKey, () => new Promise<void>((resolve, reject) => {
      onreply(thread, body, {
        onSuccess: () => {
          resolve();
          closeReply();
        },
        onSettled: () => {
          sending = false;
          reject(new Error("thread reply failed"));
        },
      });
    }));
  }

  followPRDraft(
    () => (replying ? draftKey : undefined),
    (body) => (replyBody = body),
    closeReply,
  );
</script>

{#snippet comment(
  key: number,
  author: string | undefined,
  body: string,
  metadataJSON: string | undefined,
  last: boolean,
)}
  {@const hiddenState = reviewThreadProviderHiddenState({ metadata_json: metadataJSON })}
  {@const expanded = expandedHidden.includes(key)}
  {#if author}
    <div class="review-thread-author">{author}</div>
  {/if}
  {#if hiddenState}
    <div class="provider-hidden-notice">
      <EyeOffIcon size={14} aria-hidden="true" />
      <span>{providerHiddenLabel(hiddenState.reason)}</span>
      <button
        class="provider-hidden-toggle"
        type="button"
        onclick={() =>
          (expandedHidden = expanded ? expandedHidden.filter((item) => item !== key) : [...expandedHidden, key])}
        aria-expanded={expanded}
      >
        {expanded ? "Collapse" : "Show comment"}
      </button>
    </div>
  {/if}
  {#if !hiddenState || expanded}
    <div
      class="review-thread-body markdown-body"
      class:review-thread-body--with-idle-reply={last && rootVisible && canReply && !thread.resolved && !replying}
    >
      <MarkdownHtml raw={body} {repo} options={markdownOptions} />
    </div>
  {/if}
{/snippet}

<div
  class="inline-review-thread"
  class:inline-review-thread--file-level={placement !== "inline"}
  class:inline-review-thread--idle-reply={rootVisible && canReply && !thread.resolved && !replying}
  data-review-thread-id={thread.id}
  {@attach setupThreadLayout}
  style:--inline-review-thread-width={panelWidth}
  tabindex="-1"
>
  <div class="review-thread-header">
    <span class="review-thread-state">Review Comment</span>
    <span class="review-thread-location">{reviewThreadLineLabel(thread)}</span>
    {#if thread.resolved}
      <span class="review-thread-status">Resolved</span>
    {/if}
    {#if placement === "file"}
      <span class="review-thread-status review-thread-status--outdated">File</span>
    {:else if placement === "another-version"}
      <span class="review-thread-status review-thread-status--outdated">On another version</span>
    {:else if placement === "outdated"}
      <span class="review-thread-status review-thread-status--outdated">Outdated</span>
    {:else if placement === "unavailable"}
      <span class="review-thread-status review-thread-status--outdated">Line unavailable</span>
    {/if}
  </div>
  {@render comment(0, thread.author_login, thread.body, thread.metadata_json, !replies?.length)}
  {#each replies ?? [] as reply, index (reply.ID)}
    <div class="review-thread-comment-reply">
      {@render comment(
        reply.ID,
        authorName(reply, repo && { provider: repo.provider, platform_host: repo.platformHost }),
        reply.Body,
        reply.MetadataJSON,
        index === (replies?.length ?? 0) - 1,
      )}
    </div>
  {/each}
  {#if rootVisible && canReply && !thread.resolved}
    {#if replying}
      <div class="review-thread-reply">
        <textarea
          bind:this={textareaEl}
          bind:value={replyBody}
          oninput={(event) => writePRDraft(draftKey, event.currentTarget.value)}
          placeholder="Reply to thread"
          disabled={submitting}
          rows="3"
        ></textarea>
        {#if error}
          <p class="review-thread-error">{error}</p>
        {/if}
        <div class="review-thread-actions">
          <Button
            class="review-thread-btn"
            size="sm"
            onclick={cancelReply}
            disabled={submitting}
          >
            <XIcon size={14} />
            Cancel
          </Button>
          <Button
            class="review-thread-btn review-thread-btn--primary"
            tone="info"
            surface="solid"
            size="sm"
            onclick={() => void submitReply()}
            disabled={submitting || replyBody.trim() === ""}
          >
            <SendIcon size={14} />
            {submitting ? "Replying..." : "Reply"}
          </Button>
        </div>
      </div>
    {:else}
      <div class="review-thread-actions review-thread-actions--idle">
        <Button
          class="review-thread-btn"
          size="sm"
          surface="soft"
          tone="neutral"
          onclick={startReply}
        >
          <MessageSquareReplyIcon size={14} />
          Reply
        </Button>
      </div>
    {/if}
  {/if}
</div>

<style>
  .inline-review-thread {
    position: sticky;
    left: 12px;
    box-sizing: border-box;
    margin: 6px 0 8px;
    padding: 8px;
    border: 1px solid color-mix(in srgb, var(--accent-purple) 44%, var(--border-muted));
    border-radius: 6px;
    background: color-mix(in srgb, var(--accent-purple) 9%, var(--bg-surface));
    width: var(--inline-review-thread-width, calc(100% - 24px));
    max-width: var(--inline-review-thread-width, calc(100% - 24px));
    min-width: 0;
    scroll-margin-block: 96px;
  }

  .inline-review-thread--idle-reply {
    min-height: 78px;
  }

  .inline-review-thread--file-level {
    margin-top: 8px;
  }

  .inline-review-thread:focus {
    outline: 2px solid var(--accent-purple);
    outline-offset: 2px;
  }

  @container (max-width: 520px) {
    .inline-review-thread {
      left: 8px;
      margin: 6px 0 8px;
    }
  }

  .review-thread-header {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
  }

  .review-thread-state {
    flex-shrink: 0;
    padding: 1px 6px;
    border-radius: 999px;
    background: color-mix(in srgb, var(--accent-purple) 16%, var(--bg-inset));
    color: var(--accent-purple);
    font-size: var(--font-size-2xs);
    font-weight: 700;
    text-transform: var(--label-transform, uppercase);
  }

  .review-thread-location {
    min-width: 0;
    overflow: hidden;
    color: var(--text-muted);
    font-family: var(--font-mono);
    font-size: var(--font-size-xs);
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .review-thread-status {
    flex-shrink: 0;
    padding: 1px 5px;
    border-radius: 999px;
    background: var(--bg-inset);
    color: var(--text-muted);
    font-size: var(--font-size-2xs);
  }

  .review-thread-status--outdated {
    color: var(--accent-orange);
  }

  .review-thread-author {
    margin-top: 6px;
    color: var(--text-secondary);
    font-size: var(--font-size-xs);
    font-weight: 600;
  }

  .review-thread-comment-reply {
    margin-top: 8px;
    padding-top: 2px;
    border-top: 1px solid color-mix(in srgb, var(--accent-purple) 28%, var(--border-muted));
  }

  .review-thread-body {
    margin: 6px 0 0;
    color: var(--text-primary);
    font-size: var(--font-size-sm);
    overflow-wrap: anywhere;
  }

  .review-thread-body--with-idle-reply {
    padding-right: 118px;
  }

  .provider-hidden-notice {
    display: flex;
    align-items: center;
    gap: 6px;
    margin-top: 6px;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }

  .provider-hidden-toggle {
    padding: 0;
    border: 0;
    background: none;
    color: var(--accent-blue);
    font: inherit;
    cursor: pointer;
  }

  .review-thread-reply {
    margin-top: 8px;
  }

  textarea {
    box-sizing: border-box;
    width: 100%;
    min-height: 72px;
    resize: vertical;
    padding: 8px;
    border: 1px solid var(--border-muted);
    border-radius: 4px;
    background: var(--bg-inset);
    color: var(--text-primary);
    font: inherit;
    font-size: var(--font-size-md);
  }

  .review-thread-error {
    margin: 6px 0 0;
    color: var(--accent-red);
    font-size: var(--font-size-sm);
  }

  .review-thread-actions {
    display: flex;
    justify-content: flex-end;
    flex-wrap: wrap;
    gap: 6px;
    margin-top: 8px;
  }

  .review-thread-actions--idle {
    position: absolute;
    right: 12px;
    bottom: 14px;
    margin-top: 0;
  }

  @container (max-width: 420px) {
    .review-thread-actions--idle {
      position: static;
      margin-top: 8px;
    }

    .review-thread-body--with-idle-reply {
      padding-right: 0;
    }
  }

  :global(.review-thread-btn.kit-button) {
    min-height: 28px;
  }

  :global(.review-thread-btn--primary.kit-button) {
    border-color: var(--accent-blue);
    background: var(--accent-blue);
    color: var(--text-on-accent);
  }
</style>
