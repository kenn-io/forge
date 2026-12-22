<script module lang="ts">
  const _ciStatusInstanceCounter = { value: 0 };
</script>

<script lang="ts">
  import ChevronDownIcon from "@lucide/svelte/icons/chevron-down";
  import LoaderCircleIcon from "@lucide/svelte/icons/loader-circle";
  import { Spinner } from "@kenn-io/kit-ui";
  import DotIcon from "@lucide/svelte/icons/dot";
  import XIcon from "@lucide/svelte/icons/x";
  import CheckIcon from "@lucide/svelte/icons/check";
  import MinusIcon from "@lucide/svelte/icons/minus";
  import HelpCircleIcon from "@lucide/svelte/icons/circle-help";
  import type { CICheck } from "../../api/types.js";
  import { Chip, overlayScrollbars } from "@kenn-io/kit-ui";
  import CITokenCluster from "../shared/CITokenCluster.svelte";
  import { ciStatusIsPending } from "./merge-policy.js";
  import {
    parseCIChecks,
    bucketCIChecks,
    composeAriaLabel,
    safeDiagnosticText,
    type CIBucket,
  } from "../../utils/ci-buckets.js";
  import {
    warnOnUnknownConclusions,
    warnOnMalformedCIChecksJSON,
  } from "../../utils/ci-buckets-warn.js";
  import { prefersReducedMotion } from "../../utils/prefers-reduced-motion.svelte.js";
  import { AGENT_PROMPT_DRAG_MIME, ciFixPrompt, type CIFixPullRequest } from "../../utils/ci-fix-prompt.js";

  interface Props {
    status: string;
    checksJSON: string;
    detailLoaded: boolean;
    detailSyncing: boolean;
    owner: string;
    name: string;
    number: number;
    prKey: string;
    expanded?: boolean;
    showButton?: boolean;
    showPanel?: boolean;
    /** Makes failed rows draggable into an agent chat as a prompt to fix every failed check. */
    fixPullRequest?: CIFixPullRequest | undefined;
    ontoggle?: ((expanded: boolean) => void) | undefined;
  }

  let {
    status,
    checksJSON,
    detailLoaded,
    detailSyncing,
    owner,
    name,
    number,
    prKey,
    expanded = $bindable(false),
    showButton = true,
    showPanel = true,
    fixPullRequest,
    ontoggle,
  }: Props = $props();

  const instanceId = ++_ciStatusInstanceCounter.value;

  const parsed = $derived(parseCIChecks(checksJSON));
  const parseError = $derived(parsed.error);
  const bucketed = $derived(bucketCIChecks(parsed.checks, ciStatusIsPending(status)));
  const hasCheckBucket = $derived(parseError === null && (bucketed.all.length > 0 || bucketed.pendingOverall));
  const isUnavailable = $derived(parseError !== null);
  const shouldRender = $derived(hasCheckBucket || isUnavailable);

  const pendingAnimated = $derived(!prefersReducedMotion());

  $effect(() => {
    if (bucketed.unknown.length > 0) {
      warnOnUnknownConclusions(bucketed.unknown, {
        repo: `${owner}/${name}`,
        number,
      });
    }
  });

  $effect(() => {
    if (parseError !== null) {
      warnOnMalformedCIChecksJSON(checksJSON, parseError, {
        repo: `${owner}/${name}`,
        number,
      });
    }
  });

  function formatDuration(seconds: number | undefined): string {
    if (seconds === undefined || seconds < 0 || !Number.isFinite(seconds)) {
      return "";
    }
    const wholeSeconds = Math.floor(seconds);
    if (wholeSeconds < 60) return `${wholeSeconds}s`;
    const minutes = Math.floor(wholeSeconds / 60);
    const remainingSeconds = wholeSeconds % 60;
    if (minutes < 60) {
      return remainingSeconds === 0
        ? `${minutes}m`
        : `${minutes}m ${remainingSeconds}s`;
    }
    const hours = Math.floor(minutes / 60);
    const remainingMinutes = minutes % 60;
    return remainingMinutes === 0 ? `${hours}h` : `${hours}h ${remainingMinutes}m`;
  }

  function fixPromptDrag(check: CICheck, bucket: CIBucket): ((event: DragEvent) => void) | undefined {
    const pr = fixPullRequest;
    if (bucket !== "failed" || !pr) return undefined;
    return (event) => {
      if (!event.dataTransfer) return;
      event.dataTransfer.setData(
        AGENT_PROMPT_DRAG_MIME,
        ciFixPrompt(check, pr, bucketed.failed.filter((other) => other !== check)),
      );
    };
  }

  function toggleExpanded(): void {
    const next = !expanded;
    if (ontoggle) {
      ontoggle(next);
      return;
    }
    expanded = next;
  }
</script>

{#snippet rowIcon(check: CICheck, bucket: CIBucket)}
  {#if bucket === "failed"}
    <XIcon size={16} strokeWidth={2.6} class="row-icon row-icon-red" />
  {:else if bucket === "pending"}
    {#if pendingAnimated && check.origin !== "required_rule"}
      <span class="spin row-icon row-icon-amber" aria-hidden="true">
        <LoaderCircleIcon size={14} strokeWidth={2.4} />
      </span>
    {:else}
      <DotIcon size={20} class="row-icon row-icon-amber" />
    {/if}
  {:else if bucket === "passed"}
    <CheckIcon size={16} strokeWidth={2.6} class="row-icon row-icon-green" />
  {:else if bucket === "skipped"}
    <MinusIcon size={16} strokeWidth={2.6} class="row-icon row-icon-muted" />
  {:else}
    <HelpCircleIcon size={14} strokeWidth={2.4} class="row-icon row-icon-purple" />
  {/if}
{/snippet}

{#snippet rowNotes(check: CICheck)}
  {#if check.origin === "required_rule"}
    <span class="ci-note">Not reported</span>
  {:else if check.origin === "workflow_run" && check.status === "completed"}
    <span class="ci-note">Workflow run</span>
  {/if}
  {#if check.required}
    <span class="ci-note">Required</span>
  {/if}
{/snippet}

{#snippet checkRow(check: CICheck, bucket: CIBucket)}
  {@const duration = formatDuration(check.duration_seconds)}
  {@const ondragstart = fixPromptDrag(check, bucket)}
  {@const dragTitle = ondragstart
    ? `Drag into an agent chat to ask it to fix ${bucketed.failed.length > 1 ? "every failed check" : "this check"}`
    : undefined}
  {#if check.url}
    <a
      class="ci-row"
      href={check.url}
      title={dragTitle}
      {ondragstart}
      target="_blank"
      rel="noopener noreferrer"
    >
      <span class="ci-icon">{@render rowIcon(check, bucket)}</span>
      <span class="ci-name">{check.name}</span>
      {@render rowNotes(check)}
      {#if duration}
        <span class="ci-duration">{duration}</span>
      {/if}
      {#if check.app}
        <span class="ci-app">{check.app}</span>
      {/if}
      <span class="ci-arrow">→</span>
    </a>
  {:else}
    <!-- Dragging is a pointer shortcut that only fills an agent chat's composer. -->
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div
      class="ci-row ci-row--static"
      draggable={ondragstart ? "true" : undefined}
      title={dragTitle}
      {ondragstart}
    >
      <span class="ci-icon">{@render rowIcon(check, bucket)}</span>
      <span class="ci-name">{check.name}</span>
      {@render rowNotes(check)}
      {#if duration}
        <span class="ci-duration">{duration}</span>
      {/if}
      {#if check.app}
        <span class="ci-app">{check.app}</span>
      {/if}
    </div>
  {/if}
{/snippet}

{#snippet sectionBlock(
  bucket: CIBucket,
  heading: string,
  headingClass: string,
  rows: CICheck[],
)}
  <div class="ci-section ci-section-{bucket}" data-testid="ci-section-{bucket}">
    <div class="ci-section-heading {headingClass}">{heading} ({bucketed[bucket].length})</div>
    {#each rows as check (check)}
      {@render checkRow(check, bucket)}
    {/each}
  </div>
{/snippet}

{#if shouldRender}
  <div class="ci-status">
    {#if showButton}
      {#if isUnavailable && parseError !== null}
        <span class="ci-unavailable-wrap">
          <span
            class="ci-chip-unavailable"
            role="button"
            tabindex="0"
            aria-disabled="true"
            aria-describedby="ci-unavailable-desc-{instanceId}"
            aria-label="CI unavailable: {safeDiagnosticText(parseError)}"
            data-testid="ci-chip"
            title="CI unavailable: {safeDiagnosticText(parseError)}"
          >CI: unavailable</span>
          <span
            class="sr-only kit-sr-only"
            id="ci-unavailable-desc-{instanceId}"
          >CI unavailable: {safeDiagnosticText(parseError)}</span>
          <span
            class="ci-unavailable-popover"
            data-testid="ci-unavailable-popover"
          >CI unavailable: {safeDiagnosticText(parseError)}</span>
        </span>
      {:else}
        <Chip size="sm"
          interactive={true}
          tone="neutral"
          ariaLabel={composeAriaLabel(bucketed)}
          dataTestid="ci-chip"
          onclick={toggleExpanded}
          title={expanded ? "Collapse CI checks" : "Expand CI checks"}
          {expanded}
        >
          <span class="ci-label">CI</span>
          <CITokenCluster {bucketed} size="default" />
          {#snippet trailing()}
            <ChevronDownIcon
              class={["chip-chevron", expanded && "chip-chevron--open"].filter(Boolean).join(" ")}
              size={12}
              strokeWidth={2.4}
              aria-hidden="true"
            />
          {/snippet}
        </Chip>
      {/if}
    {/if}

    {#if showPanel && expanded && !isUnavailable}
      <div class="ci-collapse">
        {#if !detailLoaded}
          {#if detailSyncing}
            <div class="loading-placeholder">
              <Spinner size={14} label="Loading checks" />
              Loading checks...
            </div>
          {:else}
            <div class="loading-placeholder">Detail not yet loaded</div>
          {/if}
        {:else}
          <div class="ci-checks" {@attach overlayScrollbars({ axis: "both" })}>
            <div class="ci-summary">
              {bucketed.all.length} checks{#if bucketed.longestCompletedDurationSeconds !== undefined}
                <!-- eslint-disable-next-line svelte/no-useless-mustaches -->
                {" "}· longest {formatDuration(bucketed.longestCompletedDurationSeconds)}
              {/if}
            </div>
            {#if bucketed.failed.length > 0}
              {@render sectionBlock("failed", "Failed", "ci-section-heading--red", bucketed.failed)}
            {/if}
            {#if bucketed.pending.length > 0}
              {@render sectionBlock("pending", "Pending", "ci-section-heading--amber", bucketed.pending)}
            {/if}
            {#if bucketed.unknown.length > 0}
              {@render sectionBlock("unknown", "Unknown", "ci-section-heading--purple", bucketed.unknown)}
            {/if}
            {#if bucketed.passed.length > 0}
              {@render sectionBlock("passed", "Passed", "ci-section-heading--green", bucketed.passed)}
            {/if}
            {#if bucketed.skipped.length > 0}
              {@render sectionBlock("skipped", "Skipped", "ci-section-heading--muted", bucketed.skipped)}
            {/if}
          </div>
        {/if}
      </div>
    {/if}
  </div>
{/if}

<style>
  .ci-status {
    display: contents;
  }

  .ci-label {
    margin-right: 2px;
    line-height: 1;
    display: inline-flex;
    align-items: center;
  }

  :global(.chip-chevron) {
    flex-shrink: 0;
    vertical-align: middle;
    transition: transform 0.15s;
  }

  :global(.chip-chevron--open) {
    transform: rotate(180deg);
  }

  .ci-collapse {
    flex-basis: 100%;
    width: 100%;
    min-width: 0;
    margin-top: 4px;
  }

  .ci-checks {
    display: flex;
    flex-direction: column;
    width: 100%;
    background: var(--bg-inset);
    border: 1px solid var(--border-muted);
    border-radius: var(--radius-md);
    overflow: auto;
    flex-shrink: 0;
    max-height: min(340px, 50vh);
  }

  .ci-summary {
    font-size: var(--font-size-2xs);
    font-weight: 600;
    color: var(--text-muted);
    padding: 8px 12px 6px;
    border-bottom: 1px solid var(--border-muted);
    font-variant-numeric: tabular-nums;
  }

  .ci-section + .ci-section {
    border-top: 1px solid var(--border-muted);
  }

  .ci-section-heading {
    font-size: var(--font-size-2xs);
    font-weight: 600;
    text-transform: var(--label-transform, uppercase);
    letter-spacing: var(--letter-spacing-label, 0.04em);
    padding: 6px 12px 4px;
    color: var(--text-muted);
  }

  .ci-section-heading--red {
    color: var(--accent-red);
  }

  .ci-section-heading--amber {
    color: var(--accent-amber);
  }

  .ci-section-heading--green {
    color: var(--accent-green);
  }

  .ci-section-heading--muted {
    color: var(--text-muted);
  }

  .ci-section-heading--purple {
    color: var(--accent-purple);
  }

  .ci-row {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 6px 12px;
    font-size: var(--font-size-sm);
    color: var(--text-primary);
    text-decoration: none;
  }

  .ci-row:hover {
    background: var(--bg-surface-hover);
    text-decoration: none;
  }

  .ci-row--static {
    cursor: default;
  }

  .ci-row--static:hover {
    background: transparent;
  }

  .ci-row + .ci-row {
    border-top: 1px solid var(--border-muted);
  }

  .ci-icon {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex-shrink: 0;
    width: 16px;
  }

  :global(.row-icon-red)    { color: var(--accent-red); }
  :global(.row-icon-amber)  { color: var(--accent-amber); }
  :global(.row-icon-green)  { color: var(--accent-green); }
  :global(.row-icon-muted)  { color: var(--text-muted); }
  :global(.row-icon-purple) { color: var(--accent-purple); }

  .ci-name {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .ci-app,
  .ci-note {
    font-size: var(--font-size-2xs);
    color: var(--text-muted);
    flex-shrink: 0;
  }

  .ci-duration {
    font-variant-numeric: tabular-nums;
    font-size: var(--font-size-2xs);
    color: var(--text-muted);
    flex-shrink: 0;
  }

  .ci-arrow {
    color: var(--text-muted);
    flex-shrink: 0;
    font-size: var(--font-size-sm);
  }

  .loading-placeholder {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
    background: var(--bg-inset);
    border: 1px solid var(--border-muted);
    border-radius: var(--radius-md);
    padding: 10px 12px;
    white-space: nowrap;
  }

  .spin {
    display: inline-flex;
    animation: kit-spin 0.9s linear infinite;
  }

  .ci-unavailable-wrap {
    position: relative;
    display: inline-flex;
  }

  .ci-unavailable-popover {
    position: absolute;
    top: calc(100% + 4px);
    left: 0;
    padding: 4px 8px;
    border-radius: 4px;
    background: var(--bg-surface);
    border: 1px solid var(--border-muted);
    color: var(--text-primary);
    font-size: var(--font-size-xs);
    box-shadow: var(--shadow-sm);
    max-width: 320px;
    white-space: normal;
    overflow-wrap: anywhere;
    opacity: 0;
    visibility: hidden;
    transition: opacity 0.12s;
    pointer-events: none;
  }

  .ci-chip-unavailable:hover + .sr-only + .ci-unavailable-popover,
  .ci-chip-unavailable:focus + .sr-only + .ci-unavailable-popover,
  .ci-chip-unavailable:focus-visible + .sr-only + .ci-unavailable-popover {
    opacity: 1;
    visibility: visible;
  }

</style>
