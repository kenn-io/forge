<script lang="ts">
  import { Button, overlayScrollbars, Popover } from "@kenn-io/kit-ui";
  import ChevronDownIcon from "@lucide/svelte/icons/chevron-down";
  import GitCommitHorizontalIcon from "@lucide/svelte/icons/git-commit-horizontal";
  import { getStores } from "../../context.js";
  import { repositoryDownloadingMessage } from "../../stores/diff.svelte.js";
  import CommitListItem from "./CommitListItem.svelte";
  import DiffScopeLabel from "./DiffScopeLabel.svelte";
  import { formatDiffScopeLabel } from "./scope-label.js";

  interface Props {
    compact?: boolean;
    disabled?: boolean;
  }

  const { compact = false, disabled = false }: Props = $props();
  const { diff: diffStore } = getStores();

  let open = $state(false);
  let menuEl = $state<HTMLDivElement>();
  let windowWidth = $state(window.innerWidth);
  const narrow = $derived(windowWidth <= 760);

  const commits = $derived(diffStore.getCommits());
  const commitsLoading = $derived(diffStore.isCommitsLoading());
  const commitsError = $derived(diffStore.getCommitsError());
  const scope = $derived(diffStore.getScope());
  const scopeLabel = $derived(formatDiffScopeLabel(scope));

  $effect(() => {
    if (disabled) open = false;
  });

  function isActive(sha: string): boolean {
    if (scope.kind === "commit") return scope.sha === sha;
    if (scope.kind !== "range" || !commits) return false;
    const fromIdx = commits.findIndex((c) => c.sha === scope.fromSha);
    const toIdx = commits.findIndex((c) => c.sha === scope.toSha);
    const idx = commits.findIndex((c) => c.sha === sha);
    if (fromIdx === -1 || toIdx === -1 || idx === -1) return false;
    return idx >= toIdx && idx <= fromIdx;
  }

  function handleCommitClick(sha: string, shiftKey: boolean): void {
    if (disabled) return;
    if (shiftKey && scope.kind === "commit") {
      diffStore.selectRange(scope.sha, sha);
    } else {
      diffStore.selectCommit(sha);
    }
  }
</script>

<svelte:window bind:innerWidth={windowWidth} />

<div class={["diff-scope-picker", compact && "diff-scope-picker--compact"]}>
  <!-- Fixed in the viewport, so a clipping ancestor (the phone Files view
       hides overflow) cannot cut it off. -->
  <Popover
    bind:open
    ariaLabel="Commit range"
    align={narrow ? "start" : "end"}
    padding="none"
    width={narrow ? "360px" : "520px"}
    maxWidth="calc(100vw - 16px)"
    class="diff-scope-picker__menu"
    onopenchange={(next) => {
      if (next) void diffStore.loadCommits();
    }}
  >
    {#snippet trigger({ toggle })}
      <Button
        class="diff-scope-picker__trigger"
        size="sm"
        ariaLabel={`Select commit range: ${scopeLabel}`}
        title="Commits"
        {disabled}
        onclick={toggle}
      >
        <GitCommitHorizontalIcon size={14} strokeWidth={1.8} aria-hidden="true" />
        <DiffScopeLabel {scope} />
        <ChevronDownIcon
          class="diff-scope-picker__chevron"
          size={12}
          strokeWidth={2}
          aria-hidden="true"
        />
      </Button>
    {/snippet}
    <div class="diff-scope-picker__body" bind:this={menuEl}>
      <div class="diff-scope-picker__menu-header">
        <span>Commit range</span>
        {#if scope.kind !== "head"}
          <button
            class="diff-scope-picker__reset"
            type="button"
            disabled={disabled}
            onclick={diffStore.resetToHead}
          >
            Clear
          </button>
        {/if}
      </div>

      {#if commitsLoading}
        <div class="diff-scope-picker__state">Loading commits</div>
      {:else if commitsError}
        <div
          class="diff-scope-picker__state"
          class:diff-scope-picker__state--error={commitsError !== repositoryDownloadingMessage}
        >
          {commitsError}
        </div>
      {:else if commits && commits.length > 0}
        <div class="diff-scope-picker__list" {@attach overlayScrollbars({ axis: "y", host: menuEl })}>
          {#each commits as commit (commit.sha)}
            <CommitListItem
              {commit}
              showStats
              active={isActive(commit.sha)}
              onclick={handleCommitClick}
            />
          {/each}
        </div>
      {:else if commits}
        <div class="diff-scope-picker__state">No commits</div>
      {/if}
    </div>
  </Popover>
</div>

<style>
  .diff-scope-picker {
    min-width: 0;
    flex-shrink: 0;
  }

  :global(.diff-scope-picker__trigger.kit-button) {
    height: 26px;
    gap: var(--space-3);
    padding: 0 var(--space-3);
    font-size: inherit;
    line-height: 1;
  }

  :global(.diff-scope-picker__trigger .diff-scope-label) {
    font-size: var(--font-size-xs);
  }

  :global(.diff-scope-picker__chevron) {
    flex-shrink: 0;
    opacity: 0.55;
  }

  .diff-scope-picker--compact :global(.diff-scope-picker__trigger.kit-button) {
    gap: var(--space-3);
    min-width: 80px;
    max-width: 130px;
    padding: 0 var(--space-4);
    overflow: hidden;
  }

  /* The list scrolls under the header, not the whole panel. */
  .diff-scope-picker :global(.diff-scope-picker__menu) {
    display: flex;
    max-height: min(460px, var(--kit-popover-max-height, 70vh));
    overflow: hidden;
  }

  .diff-scope-picker__body {
    position: relative;
    display: flex;
    flex: 1;
    flex-direction: column;
    min-width: 0;
  }

  .diff-scope-picker__menu-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 7px 10px;
    border-bottom: 1px solid var(--border-muted);
    color: var(--text-muted);
    font-size: var(--font-size-2xs);
    font-weight: 700;
    letter-spacing: var(--letter-spacing-label, 0.06em);
    text-transform: var(--label-transform, uppercase);
  }

  .diff-scope-picker__reset {
    border: 0;
    background: transparent;
    color: var(--accent-blue);
    font-size: var(--font-size-xs);
    font-weight: 600;
  }

  .diff-scope-picker__list {
    display: grid;
    grid-template-columns: max-content max-content minmax(0, 1fr) max-content max-content max-content;
    column-gap: var(--space-3);
    min-height: 0;
    max-height: 390px;
    overflow-y: auto;
    padding: 3px 0;
  }

  .diff-scope-picker__state {
    padding: 12px;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }

  .diff-scope-picker__state--error {
    color: var(--accent-red);
  }

  @media (max-width: 760px) {
    .diff-scope-picker__list {
      grid-template-columns: max-content max-content minmax(0, 1fr) max-content;
    }
  }
</style>
