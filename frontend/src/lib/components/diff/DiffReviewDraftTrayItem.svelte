<script lang="ts">
  import { Card, Chip, IconButton } from "@kenn-io/kit-ui";
  import { Effect } from "effect";
  import { onDestroy, onMount, tick, untrack } from "svelte";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import type { AppExecution } from "../../app/runtime.js";
  import { nextAnimationFrame } from "../../browser/animation-frame.js";
  import { observeResize } from "../../browser/observers.js";
  import CheckIcon from "@lucide/svelte/icons/check";
  import PencilIcon from "@lucide/svelte/icons/pencil";
  import XIcon from "@lucide/svelte/icons/x";
  import type {
    DiffReviewDraftComment,
    DiffReviewDraftCommentEditState,
  } from "../../stores/diff-review-draft.svelte.js";
  import type { MutationCallbacks } from "../../stores/ordered-mutations.js";
  import { followPRDraft, isSendingPRDraft, readPRDraft, sendPRDraft, takePRDraft, writePRDraft } from "../../stores/pr-drafts.svelte.js";

  interface Props {
    comment: DiffReviewDraftComment;
    draftKey?: string | undefined;
    location: string;
    olderCommit: boolean;
    disabled: boolean;
    onjump?: ((comment: DiffReviewDraftComment) => void) | undefined;
    ondelete: (id: string) => void;
    onsave: (comment: DiffReviewDraftComment, body: string, callbacks: MutationCallbacks) => void;
    oneditstatechange: (id: string, state: DiffReviewDraftCommentEditState) => void;
  }

  const { comment, draftKey, location, olderCommit, disabled, onjump, ondelete, onsave, oneditstatechange }: Props = $props();
  const runtime = getAppRuntime();

  let expanded = $state(false);
  const keptBody = untrack(() => readPRDraft(draftKey));
  let editing = $state(keptBody !== undefined);
  let draftBody = $state(keptBody ?? "");
  let saving = $state(false);
  let truncated = $state(false);
  let bodyElement: HTMLParagraphElement | undefined = $state();
  let editorElement: HTMLTextAreaElement | undefined = $state();
  let measureExecution: AppExecution<void, never> | undefined;
  let focusExecution: AppExecution<void, never> | undefined;
  const editStateID = $derived(`tray:${comment.id}`);
  const editDisabled = $derived(disabled || saving || isSendingPRDraft(draftKey));
  const saveDisabled = $derived(editDisabled || draftBody.trim() === "");

  function measureTruncation(): void {
    if (!bodyElement) {
      truncated = false;
      return;
    }
    truncated = bodyElement.scrollHeight > bodyElement.clientHeight + 1
      || bodyElement.scrollWidth > bodyElement.clientWidth + 1;
  }

  function queueMeasure(): void {
    measureExecution?.interrupt();
    measureExecution = runtime.runCommand(
      nextAnimationFrame.pipe(Effect.andThen(Effect.sync(measureTruncation)), Effect.asVoid),
      { operation: "measure review draft truncation", safeContext: {}, onFailure: () => {} },
    );
  }

  function queueMeasureAfterTick(): void {
    measureExecution?.interrupt();
    measureExecution = runtime.runCommand(
      Effect.promise(() => tick()).pipe(
        Effect.andThen(nextAnimationFrame),
        Effect.andThen(Effect.sync(measureTruncation)),
        Effect.asVoid,
      ),
      { operation: "measure review draft after layout", safeContext: {}, onFailure: () => {} },
    );
  }

  function toggleExpanded(): void {
    expanded = !expanded;
    queueMeasureAfterTick();
  }

  function draftDirty(body: string): boolean {
    return body !== comment.body;
  }

  function reportEditState(active: boolean, body = draftBody): void {
    oneditstatechange(editStateID, {
      active,
      dirty: active && draftDirty(body),
    });
  }

  function beginEdit(): void {
    draftBody = readPRDraft(draftKey) ?? comment.body;
    editing = true;
    reportEditState(true);
    expanded = true;
    focusExecution?.interrupt();
    focusExecution = runtime.runCommand(
      Effect.promise(() => tick()).pipe(
        Effect.andThen(Effect.sync(() => editorElement?.focus())),
      ),
      { operation: "focus review draft editor", safeContext: {}, onFailure: () => {} },
    );
  }

  function cancelEdit(): void {
    takePRDraft(draftKey);
    closeEdit();
  }

  function closeEdit(): void {
    draftBody = comment.body;
    editing = false;
    reportEditState(false);
  }

  function handleDraftBodyInput(event: Event): void {
    draftBody = (event.currentTarget as HTMLTextAreaElement).value;
    writePRDraft(draftKey, draftBody);
    reportEditState(true);
  }

  function saveEdit(): void {
    if (saveDisabled) return;
    if (draftBody === comment.body) {
      cancelEdit();
      return;
    }
    const body = draftBody;
    saving = true;
    void sendPRDraft(draftKey, () => new Promise<void>((resolve, reject) => {
      onsave(comment, body, {
        onSuccess: () => {
          resolve();
          closeEdit();
        },
        onSettled: () => {
          saving = false;
          reject(new Error("pending comment save failed"));
        },
      });
    }));
  }

  followPRDraft(
    () => (editing ? draftKey : undefined),
    (body) => {
      draftBody = body;
      reportEditState(true);
    },
    closeEdit,
  );

  function scheduleMeasure(_body: string, _expanded: boolean): void {
    queueMeasureAfterTick();
  }

  onMount(() => {
    const element = bodyElement;
    const observerExecution = element === undefined || typeof ResizeObserver === "undefined"
      ? undefined
      : runtime.runCommand(
        Effect.scoped(observeResize(element, queueMeasure).pipe(Effect.andThen(Effect.never))),
        { operation: "observe review draft body", safeContext: {}, onFailure: () => {} },
      );
    queueMeasure();

    return () => {
      observerExecution?.interrupt();
      measureExecution?.interrupt();
      focusExecution?.interrupt();
    };
  });

  onDestroy(() => {
    reportEditState(false);
  });

  $effect(() => scheduleMeasure(comment.body, expanded));
</script>

<Card level="default" padding="sm" class="draft-item">
  <div class="draft-item__layout">
    <div class="draft-content">
      <div class="draft-location">
        <button
          class="draft-jump"
          type="button"
          onclick={() => onjump?.(comment)}
        >
          {location}
        </button>
        {#if olderCommit}
          <Chip size="xs" tone="warning" uppercase={false}>older commit</Chip>
        {/if}
      </div>
      {#if editing}
        <textarea
          bind:this={editorElement}
          value={draftBody}
          class="draft-editor"
          aria-label="Draft comment body"
          rows="3"
          disabled={editDisabled}
          oninput={handleDraftBodyInput}
        ></textarea>
      {:else}
        <p
          bind:this={bodyElement}
          class={["draft-body", expanded && "draft-body--expanded"]}
        >
          {comment.body}
        </p>
        {#if truncated || expanded}
          <button class="draft-expand" type="button" onclick={toggleExpanded}>
            {expanded ? "Show less" : "Show full comment"}
          </button>
        {/if}
      {/if}
    </div>
    <div class="draft-actions">
      {#if editing}
        <IconButton
          size="sm"
          tone="success"
          ariaLabel="Save draft comment"
          onclick={saveEdit}
          disabled={saveDisabled}
        >
          <CheckIcon size={13} />
        </IconButton>
        <IconButton
          size="sm"
          ariaLabel="Cancel editing draft comment"
          onclick={cancelEdit}
          disabled={editDisabled}
        >
          <XIcon size={13} />
        </IconButton>
      {:else}
        <IconButton
          size="sm"
          ariaLabel="Edit draft comment"
          onclick={beginEdit}
          disabled={disabled}
        >
          <PencilIcon size={13} />
        </IconButton>
        <IconButton
          size="sm"
          tone="danger"
          ariaLabel="Delete draft comment"
          onclick={() => ondelete(comment.id)}
          disabled={disabled}
        >
          <XIcon size={13} />
        </IconButton>
      {/if}
    </div>
  </div>
</Card>

<style>
  :global(.draft-item) {
    min-width: 0;
  }

  .draft-item__layout {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    align-items: start;
    gap: var(--space-4);
    min-width: 0;
  }

  .draft-content {
    display: grid;
    gap: var(--space-1);
    min-width: 0;
  }

  .draft-body {
    display: -webkit-box;
    margin: 0;
    overflow: hidden;
    color: var(--text-primary);
    font-size: var(--font-size-sm);
    line-height: 1.42;
    overflow-wrap: anywhere;
    line-clamp: 2;
    -webkit-box-orient: vertical;
    -webkit-line-clamp: 2;
  }

  .draft-body--expanded {
    display: block;
    line-clamp: unset;
    -webkit-line-clamp: unset;
  }

  .draft-editor {
    box-sizing: border-box;
    width: 100%;
    min-height: 78px;
    resize: vertical;
    padding: 7px 8px;
    border: 1px solid var(--border-muted);
    border-radius: var(--radius-md);
    background: var(--bg-inset);
    color: var(--text-primary);
    font: inherit;
    font-size: var(--font-size-sm);
    line-height: 1.42;
  }

  .draft-location {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    min-width: 0;
  }

  /* Keep the xs size where the phone detail view enlarges chips. */
  .draft-location :global(.kit-chip.kit-chip--xs) {
    min-height: 16px;
    padding: 1px 6px;
    font-size: var(--font-size-2xs);
    line-height: 1.15;
  }

  .draft-jump {
    display: block;
    min-width: 0;
    padding: 0;
    border: 0;
    overflow: hidden;
    background: transparent;
    color: var(--text-muted);
    font-family: var(--font-mono);
    font-size: var(--font-size-xs);
    line-height: 1.35;
    text-align: left;
    text-overflow: ellipsis;
    white-space: nowrap;
    cursor: pointer;
  }

  .draft-jump:hover {
    color: var(--accent-blue);
    text-decoration: underline;
  }

  .draft-expand {
    justify-self: start;
    padding: 0;
    border: 0;
    background: transparent;
    color: var(--accent-blue);
    font-size: var(--font-size-xs);
    font-weight: 600;
    line-height: 1.4;
    cursor: pointer;
  }

  .draft-expand:hover {
    text-decoration: underline;
  }

  .draft-actions {
    display: flex;
    gap: 4px;
  }
</style>
