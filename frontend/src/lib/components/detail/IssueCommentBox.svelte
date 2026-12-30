<script lang="ts">
  import { getStores } from "../../context.js";
  import CommentEditor from "./CommentEditor.svelte";
  import {
    beginCommentSubmit,
    clearCommentDraft,
    finishCommentSubmit,
    getCommentDraft,
    getCommentDraftKey,
    isCommentSubmitPending,
    setCommentDraft,
  } from "./comment-drafts.svelte.js";
  import type { RepositoryKey } from "../../api/repository-key.js";

  const { issues } = getStores();

  interface Props {
    owner: string;
    name: string;
    number: number;
    provider: string;
    platformHost?: string | undefined;
    repositoryKey?: RepositoryKey | undefined;
    repoPath: string;
    disabled?: boolean;
    editorDisabled?: boolean;
    /** Shown under the editor when the box is disabled for a reason
     * the user can act on (e.g. missing write credential). */
    disabledReason?: string | undefined;
  }

  const {
    owner,
    name,
    number,
    provider,
    platformHost,
    repositoryKey,
    repoPath,
    disabled = false,
    editorDisabled = disabled,
    disabledReason = undefined,
  }: Props = $props();

  const currentDraftKey = $derived(
    getCommentDraftKey("issue", {
      provider,
      platformHost: platformHost ?? "",
      repositoryKey,
      repoPath,
      owner,
      name,
      number,
    }),
  );
  const body = $derived(getCommentDraft(currentDraftKey));

  const isEmpty = $derived(body.trim() === "");
  const isPostingCurrent = $derived(isCommentSubmitPending(currentDraftKey));

  function handleSubmit(): void {
    if (isEmpty || isPostingCurrent || disabled) return;
    const submittedOwner = owner;
    const submittedName = name;
    const submittedNumber = number;
    const submittedBody = body;
    const submittedDraftKey = currentDraftKey;
    beginCommentSubmit(submittedDraftKey);
    issues.submitIssueComment(submittedOwner, submittedName, submittedNumber, submittedBody, {
      onSuccess: () => {
        clearCommentDraft(submittedDraftKey, submittedBody);
      },
      onSettled: () => {
        finishCommentSubmit(submittedDraftKey);
      },
    });
  }
</script>

<div class="comment-box">
  {#key currentDraftKey}
    <div class="comment-editor-shell">
      <CommentEditor
        {owner}
        {name}
        {provider}
        {platformHost}
        {repoPath}
        itemType="issue"
        itemNumber={number}
        value={body}
        disabled={isPostingCurrent || editorDisabled}
        oninput={(nextBody) => {
          setCommentDraft(currentDraftKey, nextBody);
        }}
        onsubmit={() => {
          handleSubmit();
        }}
      />
      <button
        class="submit-btn"
        onclick={handleSubmit}
        disabled={isEmpty || isPostingCurrent || disabled}
        title={disabled && disabledReason !== undefined ? disabledReason : undefined}
      >
        {isPostingCurrent ? "Posting\u2026" : "Comment"}
      </button>
    </div>
  {/key}
  {#if disabled && disabledReason !== undefined}
    <p class="error-msg">{disabledReason}</p>
  {/if}
</div>

<style>
  .comment-box {
    display: flex;
    flex-direction: column;
    gap: var(--focus-detail-space-sm, 8px);
  }

  .error-msg {
    font-size: var(--font-size-sm);
    color: var(--accent-red);
  }

  .comment-editor-shell {
    position: relative;
  }

  .comment-editor-shell :global(.comment-editor-input) {
    min-height: 80px;
    max-height: 75dvh;
    padding-bottom: calc(var(--focus-detail-hit-target, 39.5px) + var(--focus-detail-space-sm, 7.5px));
  }

  .submit-btn {
    position: absolute;
    right: var(--focus-detail-space-sm, 8px);
    bottom: var(--focus-detail-space-sm, 8px);
    font-size: var(--font-size-root);
    font-weight: 500;
    padding: var(--focus-detail-space-xs, 6px) var(--focus-detail-space-md, 14px);
    background: var(--accent-blue);
    color: var(--text-on-accent);
    border-radius: var(--radius-sm);
    cursor: pointer;
    z-index: 1;
    transition: opacity 0.15s;
  }

  .submit-btn:hover:enabled {
    opacity: 0.85;
  }

  .submit-btn:disabled {
    opacity: var(--opacity-disabled);
    cursor: not-allowed;
  }
</style>
