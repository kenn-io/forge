<script lang="ts">
  import type { Snippet } from "svelte";
  import ItemTableCells from "../shared/ItemTableCells.svelte";
  import RepoPrivateIcon from "../shared/RepoPrivateIcon.svelte";
  import { preventShiftTextSelection } from "../../utils/range-selection.svelte.js";
  import type { PullRequest } from "../../api/types.js";
  import { getStores, getHostState } from "../../context.js";
  import { formatRelativeTime } from "@kenn-io/kit-ui";
  import { hashColor } from "@kenn-io/kit-ui";
  import LabelRow from "../shared/LabelRow.svelte";
  import PullStatusIcons from "../shared/PullStatusIcons.svelte";
  import AgentStatusIndicator from "../shared/AgentStatusIndicator.svelte";
  import SidebarTitlePopover from "./SidebarTitlePopover.svelte";
  import { repoColorKey } from "../../utils/repo-label.js";
  import { effectiveActivity } from "../../utils/effective-activity.js";
  import { authorName } from "../../utils/author-name.js";

  const { pulls, activity } = getStores();
  const hostState = getHostState();

  interface Props {
    pr: PullRequest;
    selected: boolean;
    showRepo: boolean;
    repoLabel: string;
    /** Part of a shift/Cmd-click multi-row selection. */
    multiSelected?: boolean;
    /** One line in the columns of the enclosing item table instead of the two-line row. */
    table?: boolean;
    stackControl?: Snippet | undefined;
    onclick: (event: MouseEvent) => void;
    oncontextmenu?: (event: MouseEvent) => void;
  }

  const {
    pr,
    selected,
    showRepo,
    repoLabel,
    multiSelected = false,
    table = false,
    stackControl,
    onclick,
    oncontextmenu,
  }: Props = $props();

  function handleStarClick(e: MouseEvent): void {
    e.stopPropagation();
    pulls.togglePRStar(
      {
        provider: pr.repo.provider,
        platformHost: pr.repo.platform_host,
        owner: pr.repo.owner,
        name: pr.repo.name,
        repoPath: pr.repo.repo_path,
      },
      pr.Number,
      pr.Starred,
    );
  }

  let el = $state<HTMLButtonElement>();

  $effect(() => {
    if (!selected || !el) return;
    const row = el;
    // Scrolling forces a layout. Waiting for the frame lets the detail the
    // selection opens render first, so the page lays out once, not twice.
    const frame = requestAnimationFrame(() => row.scrollIntoView({ block: "nearest", behavior: "smooth" }));
    return () => cancelAnimationFrame(frame);
  });

  const activityTime = $derived(
    effectiveActivity(pr.LastActivityAt, pr.last_workspace_activity_at, activity.getUseWorkspaceActivityForRecency()),
  );
  const ago = $derived(formatRelativeTime(activityTime.at));
  const isActiveWorktree = $derived.by(() => {
    const key = hostState.getActiveWorktreeKey?.();
    if (!key || !pr.worktree_links) return false;
    return pr.worktree_links.some((l) => l.worktree_key === key);
  });

  type PRState = "open" | "draft" | "closed" | "merged";
  const prState = $derived.by((): PRState => {
    if (pr.State === "merged") return "merged";
    if (pr.State === "closed") return "closed";
    if (pr.IsDraft) return "draft";
    return "open";
  });

  const stateColors: Record<PRState, string> = {
    open: "var(--accent-green)",
    draft: "var(--accent-amber)",
    closed: "var(--accent-red)",
    merged: "var(--accent-purple)",
  };

  const labels = $derived(pr.labels ?? []);
  const colorKey = $derived(
    repoColorKey({
      provider: pr.repo.provider,
      platformHost: pr.repo.platform_host,
      owner: pr.repo.owner,
      name: pr.repo.name,
      repoPath: pr.repo.repo_path,
    }),
  );
</script>

{#snippet starControl()}
  <span
    class="star-btn"
    role="button"
    tabindex="-1"
    onclick={handleStarClick}
    onkeydown={(e) => {
      if (e.key === "Enter" || e.key === " ") {
        e.preventDefault();
        handleStarClick(e as unknown as MouseEvent);
      }
    }}
    title={pr.Starred ? "Unstar" : "Star"}
  >
    {#if pr.Starred}
      <svg class="star-icon star-icon--active" width="12" height="12" viewBox="0 0 16 16" fill="currentColor">
        <path
          d="M8 .25a.75.75 0 01.673.418l1.882 3.815 4.21.612a.75.75 0 01.416 1.279l-3.046 2.97.719 4.192a.75.75 0 01-1.088.791L8 12.347l-3.766 1.98a.75.75 0 01-1.088-.79l.72-4.194L.818 6.374a.75.75 0 01.416-1.28l4.21-.611L7.327.668A.75.75 0 018 .25z"
        />
      </svg>
    {:else}
      <svg class="star-icon" width="12" height="12" viewBox="0 0 16 16" fill="currentColor">
        <path
          d="M8 .25a.75.75 0 01.673.418l1.882 3.815 4.21.612a.75.75 0 01.416 1.279l-3.046 2.97.719 4.192a.75.75 0 01-1.088.791L8 12.347l-3.766 1.98a.75.75 0 01-1.088-.79l.72-4.194L.818 6.374a.75.75 0 01.416-1.28l4.21-.611L7.327.668A.75.75 0 018 .25zm0 2.445L6.615 5.5a.75.75 0 01-.564.41l-3.097.45 2.24 2.184a.75.75 0 01.216.664l-.528 3.084 2.769-1.456a.75.75 0 01.698 0l2.77 1.456-.53-3.084a.75.75 0 01.216-.664l2.24-2.183-3.096-.45a.75.75 0 01-.564-.41L8 2.694z"
        />
      </svg>
    {/if}
  </span>
{/snippet}

{#snippet labelChips()}
  <LabelRow {labels} compact />
{/snippet}

<!-- The status every PR row shows: a pending merge, the merge queue, CI, review, and workspace. -->
{#snippet statusCell()}
  <PullStatusIcons
    {pr}
    {stackControl}
    showCI={pulls.isTablePartShown("ci")}
    showReview={pulls.isTablePartShown("review")}
    showStack={pulls.isTablePartShown("stack")}
  />{#if pulls.isTablePartShown("star")}{@render starControl()}{/if}
{/snippet}

<button
  class="pull-item pr-list-row"
  class:pull-item--table={table}
  class:selected
  class:active-worktree={isActiveWorktree}
  class:multi-selected={multiSelected}
  aria-pressed={multiSelected || undefined}
  bind:this={el}
  onmousedown={preventShiftTextSelection}
  {onclick}
  {oncontextmenu}
>
  {#if table}
    <ItemTableCells
      repo={
        showRepo && pulls.isTablePartShown("repo")
          ? {
              label: pr.repo.name,
              colorKey,
              isPrivate: pr.repo.private,
              title: `${pr.repo.platform_host}/${pr.repo.repo_path || `${pr.repo.owner}/${pr.repo.name}`}`,
            }
          : undefined
      }
      author={pulls.isTablePartShown("author") ? authorName(pr, pr.repo) : undefined}
      state={prState === "open" ? undefined : prState}
      reference={`#${pr.Number}`}
      title={pr.Title}
      agentState={pr.workspace?.agent_state}
      afterTitle={labels.length > 0 && pulls.isTablePartShown("labels") ? labelChips : undefined}
      status={statusCell}
      time={pulls.isTablePartShown("when") ? ago : undefined}
      timeTitle={activityTime.fromWorkspace ? "Recent workspace activity" : undefined}
      timeLabel={activityTime.fromWorkspace ? `Recent workspace activity, ${ago}` : undefined}
      linkUrl={pr.URL}
      linkLabel="Open pull request in provider"
      linkTitle="Open pull request"
      insideButton
    />
  {:else}
    <p class="title">
      <span class="state-dot" style="background: {stateColors[prState]}"></span>
      <span class="title-text">{pr.Title}</span>
      <LabelRow {labels} compact />
      <span class="title-status">
        <AgentStatusIndicator state={pr.workspace?.agent_state} />
        <span class="item-number">#{pr.Number}</span>
      </span>
    </p>
    <div class="meta-row">
      <span class="meta-left">
        {#if showRepo}
          <span class="repo-name" style={`color: ${hashColor(colorKey)}`} title={repoLabel}>{repoLabel}</span>
          <RepoPrivateIcon isPrivate={pr.repo.private} />
          <span class="meta-sep">·</span>
        {/if}
        <span class="meta-text">{authorName(pr, pr.repo)}</span>
      </span>
      <span class="meta-right">
        <PullStatusIcons {pr} />
        {@render starControl()}
        <span
          class="time"
          title={activityTime.fromWorkspace ? "Recent workspace activity" : undefined}
          aria-label={activityTime.fromWorkspace ? `Recent workspace activity, ${ago}` : undefined}
        >
          {ago}
        </span>
      </span>
    </div>
  {/if}
</button>
<SidebarTitlePopover
  target={el}
  title={pr.Title}
  repository={repoLabel}
  branch={pr.HeadBranch}
  truncationSelector={table ? ".item-title" : ".title-text"}
/>

<style>
  .pull-item {
    display: block;
    width: 100%;
    text-align: left;
    padding: 6px 10px;
    border-bottom: 1px solid var(--sidebar-list-border-muted, var(--border-muted));
    background: var(--sidebar-row-bg, var(--bg-surface));
    cursor: pointer;
    transition: background 0.1s;
    border-start-start-radius: 0;
    border-end-start-radius: 0;
    border-left: 3px solid transparent;
  }

  .pull-item:hover {
    background: var(--sidebar-row-hover-bg, var(--bg-surface-hover));
  }

  .pull-item.selected {
    background: var(--bg-row-selected, var(--bg-inset));
    border-left-color: var(--accent-blue);
  }

  .pull-item.selected:hover {
    background: var(--sidebar-row-hover-bg, var(--bg-surface-hover));
  }

  .pull-item.multi-selected,
  .pull-item.multi-selected:hover {
    background: color-mix(in srgb, var(--accent-blue) 14%, var(--sidebar-row-bg, var(--bg-surface)));
  }

  .pull-item:focus-visible {
    outline: none;
    box-shadow: inset 0 0 0 1px var(--accent-blue);
  }

  .pull-item.active-worktree {
    border-left-color: var(--accent-teal, var(--accent-green));
  }

  .pull-item.selected.active-worktree {
    border-left-color: var(--accent-blue);
  }

  /* A row of the enclosing item table: its cells take the table's column tracks. */
  .pull-item--table {
    display: grid;
    grid-template-columns: subgrid;
    grid-column: 1 / -1;
    align-items: center;
    padding-block: 5px;
  }

  .title {
    display: flex;
    align-items: center;
    gap: 6px;
    font-size: var(--font-size-md);
    font-weight: 500;
    color: var(--text-primary);
    overflow: hidden;
    margin-bottom: 2px;
  }

  .title-status {
    display: inline-flex;
    align-items: center;
    gap: var(--space-3);
    margin-left: auto;
    flex-shrink: 0;
  }

  /* Starts at its floor and grows only into space the labels leave, so the
   * title gives up its room before any chip does. It shrinks below the floor
   * only when the fixed content beside it, such as the status and number,
   * needs the room. */
  .title-text {
    flex: 1 1 3rem;
    min-width: 0;
    max-width: max-content;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .pull-item.selected .title-text {
    font-weight: 600;
  }

  .state-dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    flex-shrink: 0;
  }

  .item-number {
    margin-left: auto;
    flex-shrink: 0;
    font-size: var(--font-size-xs);
    color: var(--text-muted);
  }

  .meta-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .meta-left {
    display: flex;
    align-items: center;
    gap: 6px;
    flex: 1 1 auto;
    min-width: 0;
  }

  .meta-text {
    font-size: var(--font-size-xs);
    color: var(--text-muted);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    flex: 0 4 auto;
    min-width: 0;
  }

  .repo-name {
    font-size: var(--font-size-xs);
    font-weight: 500;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    flex: 0 1 auto;
    min-width: 0;
  }

  .meta-sep {
    color: var(--text-muted);
    flex-shrink: 0;
  }

  .meta-right {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-shrink: 0;
  }

  .time {
    font-size: var(--font-size-xs);
    color: var(--text-muted);
  }

  .star-btn {
    display: flex;
    align-items: center;
    justify-content: center;
    flex-shrink: 0;
    opacity: 0;
    transition: opacity 0.15s;
    cursor: pointer;
  }

  .pull-item:hover .star-btn {
    opacity: 0.6;
  }

  .star-btn:hover {
    opacity: 1 !important;
  }

  .star-btn:has(.star-icon--active) {
    opacity: 1;
  }

  .star-icon {
    color: var(--text-muted);
    transition: color 0.1s;
  }

  .star-btn:hover .star-icon {
    color: var(--accent-amber);
  }

  .star-icon--active {
    color: var(--accent-amber);
  }

  :global(.mobile-main) .pull-item {
    min-height: var(--focus-mobile-hit-target, 44px);
    font-size: var(--font-size-md);
    padding: var(--focus-mobile-space-sm, 10px) var(--focus-mobile-space-md, 13px);
    border-bottom: thin solid var(--border-muted);
    border-start-start-radius: 0;
    border-end-start-radius: 0;
    border-left-width: 3px;
  }

  :global(.mobile-main) .title {
    gap: var(--focus-mobile-space-xs, 6px);
    margin-bottom: var(--focus-mobile-space-xs, 6.5px);
    font-size: var(--font-size-xl);
    line-height: 1.3;
  }

  :global(.mobile-main) .title-text {
    white-space: normal;
    display: -webkit-box;
    -webkit-box-orient: vertical;
    -webkit-line-clamp: 2;
    line-clamp: 2;
  }

  :global(.mobile-main) .state-dot {
    width: 10px;
    height: 10px;
  }

  :global(.mobile-main) .meta-row {
    gap: var(--focus-mobile-space-sm, 8px);
  }

  :global(.mobile-main) .meta-text,
  :global(.mobile-main) .time,
  :global(.mobile-main) .item-number,
  :global(.mobile-main) .repo-name {
    font-size: var(--font-size-sm);
    line-height: 1.35;
  }

  :global(.mobile-main) .meta-right {
    gap: var(--focus-mobile-space-xs, 6px);
  }

  :global(.mobile-main) :global(.kit-chip),
  :global(.mobile-main) :global(.state-chip) {
    min-height: calc(var(--focus-mobile-hit-target, 37px) * 0.65);
    padding: 2.5px var(--focus-mobile-space-xs, 6.5px);
    border-radius: 999px;
    font-size: var(--font-size-xs);
    line-height: 1.25;
  }
</style>
