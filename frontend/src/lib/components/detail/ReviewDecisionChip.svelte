<script lang="ts">
  import { authorName } from "../../utils/author-name.js";
  import type { PREvent } from "../../api/types.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import type { AppExecution } from "../../app/runtime.js";
  import { Chip, type ChipTone } from "@kenn-io/kit-ui";
  import { onDestroy } from "svelte";

  const runtime = getAppRuntime();

  interface Props {
    decision: string;
    repo?: { provider: string; platform_host?: string | undefined };
    events?: PREvent[] | null;
  }

  let { decision, repo, events = [] }: Props = $props();

  let popupOpen = $state(false);
  let wrapEl = $state<HTMLDivElement>();
  let focusoutExecution: AppExecution<void, never> | undefined;

  const approvers = $derived.by(() =>
    approversFromReviewEvents(events ?? []),
  );
  const normalizedDecision = $derived(normalizeReviewDecision(decision));
  const label = $derived(reviewLabel(normalizedDecision, approvers.length));
  const chipTone = $derived(reviewTone(normalizedDecision));
  const canExpand = $derived(
    normalizedDecision === "APPROVED" && approvers.length > 0,
  );

  function normalizeReviewDecision(reviewDecision: string): string {
    return reviewDecision.trim().toUpperCase();
  }

  function reviewTone(reviewDecision: string): ChipTone {
    if (reviewDecision === "APPROVED") return "success";
    if (reviewDecision === "CHANGES_REQUESTED") return "danger";
    return "muted";
  }

  function reviewLabel(reviewDecision: string, approverCount: number): string {
    const words = reviewDecision.replace(/_/g, " ").toLowerCase();
    const baseLabel = words.charAt(0).toUpperCase() + words.slice(1);
    if (reviewDecision === "APPROVED" && approverCount > 1) {
      return `${baseLabel} (${approverCount})`;
    }
    return baseLabel;
  }

  function approversFromReviewEvents(reviewEvents: PREvent[]) {
    const latestByAuthor = new Map<
      string,
      { state: string; createdMs: number; name: string }
    >();
    for (const event of reviewEvents) {
      const reset = event.EventType === "approval_reset";
      if ((event.EventType !== "review" && !reset) || !event.Author) continue;
      const state = reset ? "DISMISSED" : event.Summary.toUpperCase();
      if (
        state !== "APPROVED" &&
        state !== "CHANGES_REQUESTED" &&
        state !== "DISMISSED"
      ) {
        continue;
      }
      const createdMs = Date.parse(event.CreatedAt);
      const previous = latestByAuthor.get(event.Author);
      if (!previous || createdMs >= previous.createdMs) {
        latestByAuthor.set(event.Author, { state, createdMs, name: authorName(event, repo) });
      }
    }
    return Array.from(latestByAuthor.entries())
      .filter(([, review]) => review.state === "APPROVED")
      .map(([author, review]) => ({ author, name: review.name }))
      .sort((left, right) => left.name.localeCompare(right.name));
  }

  function closePopup(): void {
    popupOpen = false;
  }

  function togglePopup(): void {
    if (!canExpand) return;
    popupOpen = !popupOpen;
  }

  function onKeydown(e: KeyboardEvent): void {
    if (popupOpen && e.key === "Escape") {
      closePopup();
    }
  }

  function onDocumentMousedown(e: MouseEvent): void {
    if (!popupOpen) return;
    const target = e.target;
    if (!(target instanceof Node)) return;
    if (!wrapEl?.contains(target)) closePopup();
  }

  function onFocusout(): void {
    focusoutExecution?.interrupt();
    focusoutExecution = runtime.runMicrotask(
      () => {
        if (!popupOpen) return;
        const active = document.activeElement;
        if (active && wrapEl?.contains(active)) return;
        closePopup();
      },
      { operation: "close unfocused review decision", safeContext: {} },
    );
  }

  onDestroy(() => focusoutExecution?.interrupt());
</script>

<svelte:window onkeydown={onKeydown} />
<svelte:document onmousedown={onDocumentMousedown} />

{#if canExpand}
  <div
    class="approval-chip-wrap"
    bind:this={wrapEl}
    onfocusout={onFocusout}
  >
    <Chip size="sm"
      tone={chipTone}
      interactive
      expanded={popupOpen}
      title="Show approving reviewers"
      onclick={togglePopup}
    >
      {label}
    </Chip>
    {#if popupOpen}
      <div class="approval-popup" role="list">
        {#each approvers as approver (approver.author)}
          <div class="approval-popup-item" role="listitem">
            {approver.name}
          </div>
        {/each}
      </div>
    {/if}
  </div>
{:else}
  <Chip size="sm" tone={chipTone}>{label}</Chip>
{/if}

<style>
  .approval-chip-wrap {
    position: relative;
    display: inline-flex;
  }

  .approval-popup {
    position: absolute;
    z-index: 20;
    top: calc(100% + 6px);
    left: 0;
    min-width: 120px;
    max-width: min(220px, 70vw);
    padding: 6px;
    border: 1px solid var(--border-default);
    border-radius: 6px;
    background: var(--bg-surface);
    box-shadow: var(--shadow-lg);
  }

  .approval-popup-item {
    overflow: hidden;
    padding: 4px 6px;
    border-radius: 4px;
    color: var(--text-primary);
    font-size: var(--font-size-sm);
    line-height: 1.3;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .approval-popup-item + .approval-popup-item {
    margin-top: 2px;
  }
</style>
