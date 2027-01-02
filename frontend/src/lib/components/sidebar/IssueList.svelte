<script lang="ts">
  import NoCodeHostRepos from "./NoCodeHostRepos.svelte";
  import QuerySearchInput from "../shared/QuerySearchInput.svelte";
  import PinnedFilterStrip from "../shared/PinnedFilterStrip.svelte";
  import ListLoadErrorBanner from "../shared/ListLoadErrorBanner.svelte";
  import SearchTeamStatus from "../shared/SearchTeamStatus.svelte";
  import { syncSearchTeamMembers } from "../../stores/github-team-members.svelte.js";
  import { parseSearchQuery } from "../../utils/search-query.js";
  import { Effect } from "effect";
  import { pollWhileVisible } from "../../effect/poll-while-visible.js";
  import { onDestroy, untrack } from "svelte";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { getStores, getNavigate, getSidebar } from "../../context.js";
  import IssueItem from "./IssueItem.svelte";
  import ItemActionsMenu from "./ItemActionsMenu.svelte";
  import { Button, type MenuAnchorPoint } from "@kenn-io/kit-ui";
  import type { ListItemTarget } from "../../stores/item-actions.js";
  import { createRangeSelection, isSelectAllShortcut } from "../../utils/range-selection.svelte.js";
  import GroupedSidebarSection from "../shared/GroupedSidebarSection.svelte";
  import ListEndItem from "./ListEndItem.svelte";
  import ListCountChip from "./ListCountChip.svelte";
  import LabelFilterMenu from "../shared/LabelFilterMenu.svelte";
  import { rememberedLabelChoices } from "../../utils/label-filter.js";
  import { getGlobalRepo } from "../../stores/filter.svelte.js";
  import { createDebouncedSearch, writeSearchFilter } from "../../stores/search-filter.js";
  import { issueListFilterMenu } from "../shared/list-filter-menus.js";
  import { FilterDropdown, ScrollBox, showListTop, SidebarToggle, StatusDot } from "@kenn-io/kit-ui";
  import type { Issue } from "../../api/types.js";
  import { createRepoLabelFormatter } from "../../utils/repo-label.js";
  import {
    INITIAL_RENDER_BUDGET,
    RENDER_BUDGET_STEP,
    applyGroupRenderBudget,
    effectiveRenderBudget,
    observeElementHeight,
    revealWhenNear,
    targetBudgetForScroll,
  } from "../../utils/render-budget.js";
  import { singleProviderDisplayLabel } from "../../api/provider-labels.js";
  import { buildIssueRoute, type IssueRouteRef } from "../../routes.js";

  const { issues, sync, grouping, collapsedRepos, settings } = getStores();
  const runtime = getAppRuntime();
  const navigate = getNavigate();
  const { toggleSidebar } = getSidebar();

  interface Props {
    sidebarWidth?: number;
  }

  const { sidebarWidth = 340 }: Props = $props();

  // Playwright-measured in Inter with a buffered "9999 issues" count label and
  // the icon-only visibility control: the full issue filter row first fits at 442px.
  const COMPACT_FILTER_MAX_WIDTH = 441;

  let searchInput = $state(issues.getIssueSearchQuery() ?? "");
  const searchDebounce = createDebouncedSearch(
    runtime,
    "debounce issue sidebar search",
    applySearch,
    issues.setIssueSearchQuery,
  );
  const listError = $derived(issues.getIssuesError());
  const syncProviderLabel = $derived(
    singleProviderDisplayLabel((settings.getConfiguredRepos?.() ?? []).map((repo) => repo.provider)),
  );
  const effectiveSearch = $derived(issues.getEffectiveIssueSearchQuery?.() ?? issues.getIssueSearchQuery() ?? "");
  const includedSearchTeams = $derived(parseSearchQuery(effectiveSearch).includeTeams);
  $effect(() => syncSearchTeamMembers(runtime, includedSearchTeams, { refreshTrigger: issues.getRefreshRevision() }));
  const repoLabelFormatter = $derived(
    createRepoLabelFormatter(
      issues.getIssues().map((issue) => ({
        provider: issue.repo.provider,
        platformHost: issue.repo.platform_host,
        owner: issue.repo.owner,
        name: issue.repo.name,
        repoPath: issue.repo.repo_path,
      })),
      { showOrgNames: !grouping.getHideOrgName() },
    ),
  );

  $effect(() => {
    searchInput = untrack(() => issues.getIssueSearchQuery() ?? "");
    const execution = untrack(() =>
      runtime.runCommand(pollWhileVisible(Effect.sync(issues.loadIssues), "15 seconds", { immediate: true }), {
        operation: "poll issue sidebar",
        safeContext: {},
        onFailure: () => {},
      }),
    );
    const unsubscribeSync = sync.subscribeSyncCompleteWithoutLiveUpdates(issues.loadIssues);

    return () => {
      execution.interrupt();
      unsubscribeSync();
    };
  });

  onDestroy(() => searchDebounce.flush());

  function applySearch(q: string | undefined, submitted = false): void {
    issues.setIssueSearchQuery(q);
    issues.loadIssues(undefined, { submitted: submitted && q !== undefined });
  }

  function onSearchInput(value: string): void {
    searchInput = value;
    writeSearchFilter("issues", value);
    issues.searchTextChanged();
    searchDebounce.schedule(value);
  }

  const issueLabelChoices = rememberedLabelChoices(issues.getIssues, issues.getLabelFilters, () =>
    JSON.stringify([issues.getIssueFilterState(), effectiveSearch, getGlobalRepo()]),
  );
  const labelChoices = $derived(issueLabelChoices());
  const filterMenu = $derived(
    issueListFilterMenu({
      issues,
      grouping,
      labelMenu: labelFilterMenu,
      reload: () => issues.loadIssues(),
    }),
  );
  const useCompactFilters = $derived(sidebarWidth <= COMPACT_FILTER_MAX_WIDTH);
  // Only animate compact/expanded swaps after the mode changes on resize;
  // playing the collapse-in transform on initial mount shifts the compact
  // trigger and its anchored dropdown for the first 120ms.
  let lastCompactFilters: boolean | undefined;
  function trackCompactFilterTransition(node: HTMLElement): void {
    const compact = useCompactFilters;
    if (lastCompactFilters !== undefined && compact !== lastCompactFilters) {
      node.dataset.animateFilterMode = "true";
    }
    lastCompactFilters = compact;
  }

  function routeRefForIssue(issue: Issue): IssueRouteRef {
    return {
      provider: issue.repo.provider,
      platformHost: issue.repo.platform_host,
      owner: issue.repo.owner,
      name: issue.repo.name,
      repoPath: issue.repo.repo_path,
      number: issue.Number,
    };
  }

  function handleSelect(ref: IssueRouteRef): void {
    issues.selectIssue(ref.owner, ref.name, ref.number, ref.provider, ref.platformHost, ref.repoPath);
    navigate(buildIssueRoute(ref));
  }

  function isSelected(ref: IssueRouteRef): boolean {
    const sel = issues.getSelectedIssue();
    return (
      sel !== null &&
      sel.owner === ref.owner &&
      sel.name === ref.name &&
      sel.number === ref.number &&
      sel.provider === ref.provider &&
      sel.platformHost === ref.platformHost
    );
  }

  // Mount rows progressively so large result sets do not block the main
  // thread on every filter change. The budget resets when the query changes.
  const renderViewKey = $derived(
    JSON.stringify([
      getGlobalRepo(),
      issues.getIssueFilterState(),
      effectiveSearch,
      issues.getIssueFilterStarred(),
      issues.getWorkspace(),
      issues.getInvolvesMe(),
      issues.getUnassigned(),
      issues.getReferencedByPR(),
      issues.getHideBots(),
      [...issues.getLabelFilters()],
      grouping.getGroupByRepo(),
    ]),
  );
  let listViewport = $state<HTMLDivElement>();
  $effect(() => {
    void renderViewKey;
    if (listViewport) showListTop(listViewport);
  });
  let renderBudget = $derived.by(() => {
    void renderViewKey;
    return INITIAL_RENDER_BUDGET;
  });

  const displayGroups = $derived(
    grouping.getGroupByRepo()
      ? [...issues.issuesByRepo().entries()].map(([repo, items]) => ({
          repo,
          items,
          count: items.length,
          collapsed: collapsedRepos.isCollapsed("issues", repo),
        }))
      : null,
  );

  const selectedDisplayIndex = $derived.by(() => {
    if (issues.getSelectedIssue() === null) return -1;
    const ordered =
      displayGroups === null
        ? issues.getFilteredIssues()
        : displayGroups.flatMap((group) => (group.collapsed ? [] : group.items));
    return ordered.findIndex((issue) => isSelected(routeRefForIssue(issue)));
  });

  const mountBudget = $derived(effectiveRenderBudget(renderBudget, selectedDisplayIndex));
  const renderedGroups = $derived(displayGroups === null ? null : applyGroupRenderBudget(displayGroups, mountBudget));
  const renderedFlatIssues = $derived(issues.getFilteredIssues().slice(0, mountBudget));
  const unmountedCount = $derived(
    renderedGroups === null
      ? Math.max(0, issues.getFilteredIssues().length - renderedFlatIssues.length)
      : renderedGroups.unmountedCount,
  );
  const unmountedGroupCount = $derived(renderedGroups === null ? 0 : renderedGroups.unmountedGroupCount);
  const hasUnmountedRows = $derived(unmountedCount > 0);
  const DEFAULT_ROW_HEIGHT_PX = 60;
  const DEFAULT_HEADER_HEIGHT_PX = 30;
  let measuredRowHeight = $state(DEFAULT_ROW_HEIGHT_PX);
  let measuredHeaderHeight = $state(DEFAULT_HEADER_HEIGHT_PX);
  const unmountedSpacerHeight = $derived(
    Math.round(unmountedCount * measuredRowHeight + unmountedGroupCount * measuredHeaderHeight),
  );

  $effect(() => {
    void [renderedFlatIssues.length, renderedGroups?.groups.length];
    if (!listViewport) return;
    const stopRow = observeElementHeight(listViewport, ".issue-item", DEFAULT_ROW_HEIGHT_PX, (next) => {
      if (next !== untrack(() => measuredRowHeight)) measuredRowHeight = next;
    });
    const stopHeader = observeElementHeight(
      listViewport,
      ".sidebar-group-heading",
      DEFAULT_HEADER_HEIGHT_PX,
      (next) => {
        if (next !== untrack(() => measuredHeaderHeight)) measuredHeaderHeight = next;
      },
    );
    return () => {
      stopRow?.();
      stopHeader?.();
    };
  });

  function revealMoreRows(): void {
    renderBudget = targetBudgetForScroll({
      viewport: listViewport,
      currentBudget: mountBudget,
      unmountedRows: unmountedCount,
      spacerHeightPx: unmountedSpacerHeight,
      step: RENDER_BUDGET_STEP,
    });
  }

  // On-screen order: issues in collapsed groups or not yet mounted are not
  // selectable, so a range never reaches issues the user cannot see.
  const renderedIssues = $derived(
    renderedGroups === null
      ? renderedFlatIssues
      : renderedGroups.groups.flatMap((group) => (group.collapsed ? [] : group.items)),
  );
  const issueSelection = createRangeSelection<Issue>({
    rows: () => renderedIssues,
    key: (issue) => String(issue.ID),
    openedKey: () => {
      const opened = renderedIssues.find((issue) => isSelected(routeRefForIssue(issue)));
      return opened ? String(opened.ID) : null;
    },
  });
  let contextMenu = $state.raw<{
    targets: ListItemTarget[];
    anchor: MenuAnchorPoint;
    row: HTMLElement | undefined;
  } | null>(null);
  let contextMenuOpen = $state(false);

  function handleRowClick(event: MouseEvent, issue: Issue): void {
    if (issueSelection.activate(event, issue)) handleSelect(routeRefForIssue(issue));
  }

  function openContextMenu(event: MouseEvent, issue: Issue): void {
    event.preventDefault();
    // Right-clicking outside the selection acts on that issue alone.
    const multi = issueSelection.selected.length > 1 && issueSelection.has(issue);
    if (!multi) issueSelection.clear();
    contextMenu = {
      targets: (multi ? issueSelection.selected : [issue]).map((item) => ({ kind: "issue", item })),
      anchor: { x: event.clientX, y: event.clientY },
      row: event.currentTarget instanceof HTMLElement ? event.currentTarget : undefined,
    };
    contextMenuOpen = true;
  }

  // Menu actions change items on the provider; the open issue reloads too,
  // in case it was one of them.
  function reloadAfterItemAction(): void {
    issues.loadIssues(undefined, { fresh: true });
    runtime.runCommand(issues.refreshActiveIssueDetailEffect(), {
      operation: "refresh issue detail after list action",
      safeContext: {},
      onFailure: () => {},
    });
  }

  function handleSelectionKeys(event: KeyboardEvent): void {
    if (isSelectAllShortcut(event)) {
      event.preventDefault();
      issueSelection.selectAll();
    }
  }
</script>

{#snippet labelFilterMenu()}
  <LabelFilterMenu
    choices={labelChoices}
    oncycle={(name) => issues.cycleLabelFilter(name)}
    emptyText="No labels on loaded issues"
  />
{/snippet}

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div class="issue-list" onkeydown={handleSelectionKeys}>
  <div class="filter-bar" class:filter-bar--compact={useCompactFilters} {@attach trackCompactFilterTransition}>
    <ListCountChip count={issues.getFilteredIssues().length} capped={issues.isIssueListCapped()} noun="issues" />
    <div class="state-toggle">
      {#each filterMenu.state.items as item (item.id)}
        <button class="state-btn" class:state-btn--active={item.active} onclick={item.onSelect}>
          {item.shortLabel}
        </button>
      {/each}
    </div>
    <div class="group-toggle">
      {#each filterMenu.group.items as item (item.id)}
        <button class="group-btn" class:group-btn--active={item.active} onclick={item.onSelect}>
          {item.shortLabel}
        </button>
      {/each}
    </div>
    <div class="compact-filter-menu">
      <FilterDropdown
        label="Filter"
        title="Filter"
        active={filterMenu.changed}
        showBadge={false}
        sections={filterMenu.sections}
        resetLabel="Reset view"
        onReset={filterMenu.reset}
        minWidth="160px"
      />
    </div>
    <div class="issue-visibility-menu">
      <FilterDropdown
        label="Visibility"
        title="Issue visibility"
        active={filterMenu.filterCount > 0}
        showBadge={false}
        sections={filterMenu.filterSections}
        resetLabel="Reset visibility"
        onReset={filterMenu.clearFilters}
        minWidth="180px"
      />
    </div>
    <SidebarToggle state="expanded" label="sidebar" onclick={toggleSidebar} class="kit-sidebar-toggle--push" />
  </div>
  <div class="search-bar">
    <div class="search-wrap">
      <QuerySearchInput
        bind:value={searchInput}
        size="sm"
        block
        placeholder="Search issues..."
        ariaLabel="Search issues"
        oninput={onSearchInput}
        onsubmit={searchDebounce.submit}
      />
    </div>
    <button
      class="star-filter-btn"
      class:star-filter-btn--active={filterMenu.starred.active}
      onclick={filterMenu.starred.onSelect}
      title={filterMenu.starred.active ? "Show all" : "Show starred only"}
    >
      {#if filterMenu.starred.active}
        <svg width="12" height="12" viewBox="0 0 16 16" fill="currentColor">
          <path
            d="M8 .25a.75.75 0 01.673.418l1.882 3.815 4.21.612a.75.75 0 01.416 1.279l-3.046 2.97.719 4.192a.75.75 0 01-1.088.791L8 12.347l-3.766 1.98a.75.75 0 01-1.088-.79l.72-4.194L.818 6.374a.75.75 0 01.416-1.28l4.21-.611L7.327.668A.75.75 0 018 .25z"
          />
        </svg>
      {:else}
        <svg width="12" height="12" viewBox="0 0 16 16" fill="currentColor">
          <path
            d="M8 .25a.75.75 0 01.673.418l1.882 3.815 4.21.612a.75.75 0 01.416 1.279l-3.046 2.97.719 4.192a.75.75 0 01-1.088.791L8 12.347l-3.766 1.98a.75.75 0 01-1.088-.79l.72-4.194L.818 6.374a.75.75 0 01.416-1.28l4.21-.611L7.327.668A.75.75 0 018 .25zm0 2.445L6.615 5.5a.75.75 0 01-.564.41l-3.097.45 2.24 2.184a.75.75 0 01.216.664l-.528 3.084 2.769-1.456a.75.75 0 01.698 0l2.77 1.456-.53-3.084a.75.75 0 01.216-.664l2.24-2.183-3.096-.45a.75.75 0 01-.564-.41L8 2.694z"
          />
        </svg>
      {/if}
    </button>
  </div>
  <PinnedFilterStrip
    surface="issues"
    searchText={searchInput}
    onchange={() => issues.loadIssues()}
    onclearsearch={() => {
      searchDebounce.cancel();
      searchInput = "";
      issues.setIssueSearchQuery(undefined);
    }}
  />

  {#if issues.getIssueFilterState() !== "open"}
    <p class="state-note">Older closed items may be missing</p>
  {/if}
  {#if listError !== null && issues.getIssues().length > 0}
    <ListLoadErrorBanner error={listError} onretry={() => issues.loadIssues()} />
  {:else if listError === null && includedSearchTeams.length > 0}
    <SearchTeamStatus teams={includedSearchTeams} banner />
  {/if}
  <ScrollBox class="list-body" label="Issues" bind:viewport={listViewport}>
    {#if settings.isSettingsLoaded() && !settings.hasConfiguredRepos()}
      <NoCodeHostRepos />
    {:else if issues.isIssuesLoading() && issues.getIssues().length === 0}
      <p class="state-message">Loading…</p>
    {:else if issues.getIssuesError() !== null && issues.getIssues().length === 0}
      <p class="state-message state-message--error">
        Error: {issues.getIssuesError()}<br /><span class="state-retry">
          <Button size="sm" onclick={() => issues.loadIssues()}>Retry</Button>
        </span>
      </p>
    {:else if issues.getIssues().length === 0 && sync.getSyncState()?.running}
      <div class="state-message sync-message">
        <StatusDot
          status="working"
          label={syncProviderLabel ? `Syncing issues from ${syncProviderLabel}` : "Syncing issues"}
          size={6}
          animated
        />
        <span aria-hidden="true">{syncProviderLabel ? `Syncing from ${syncProviderLabel}…` : "Syncing…"}</span>
      </div>
    {:else if issues.getIssues().length === 0 && !sync.getSyncState()?.last_run_at}
      <p class="state-message">Waiting for first sync…</p>
    {:else if issues.getFilteredIssues().length === 0 && !issues.isIssueListCapped() && filterMenu.filterCount > 0}
      <p class="state-message">No issues match these filters.</p>
    {:else if issues.getIssues().length === 0 && !issues.isIssueListCapped()}
      <p class="state-message">No issues found.</p>
    {:else}
      {#if renderedGroups !== null}
        {#each renderedGroups.groups as { repo, items: repoIssues, count, collapsed } (repo)}
          {@const repoLabel = repoIssues[0]
            ? repoLabelFormatter.format({
                provider: repoIssues[0].repo.provider,
                platformHost: repoIssues[0].repo.platform_host,
                owner: repoIssues[0].repo.owner,
                name: repoIssues[0].repo.name,
                repoPath: repoIssues[0].repo.repo_path,
              })
            : repo}
          <GroupedSidebarSection
            label={repoLabel}
            isPrivate={repoIssues[0]?.repo.private}
            count={issues.isIssueListCapped() ? `${count}+` : count}
            {collapsed}
            onclick={() => collapsedRepos.toggle("issues", repo)}
          >
            {#each repoIssues as issue (issue.ID)}
              {@const issueRef = routeRefForIssue(issue)}
              <IssueItem
                {issue}
                repoLabel={repoLabelFormatter.format({
                  provider: issue.repo.provider,
                  platformHost: issue.repo.platform_host,
                  owner: issue.repo.owner,
                  name: issue.repo.name,
                  repoPath: issue.repo.repo_path,
                })}
                showRepo={false}
                selected={isSelected(issueRef)}
                multiSelected={issueSelection.has(issue)}
                onclick={(event) => handleRowClick(event, issue)}
                oncontextmenu={(event) => openContextMenu(event, issue)}
              />
            {/each}
          </GroupedSidebarSection>
        {/each}
      {:else}
        {#each renderedFlatIssues as issue (issue.ID)}
          {@const issueRef = routeRefForIssue(issue)}
          <IssueItem
            {issue}
            repoLabel={repoLabelFormatter.format({
              provider: issue.repo.provider,
              platformHost: issue.repo.platform_host,
              owner: issue.repo.owner,
              name: issue.repo.name,
              repoPath: issue.repo.repo_path,
            })}
            showRepo={true}
            selected={isSelected(issueRef)}
            multiSelected={issueSelection.has(issue)}
            onclick={(event) => handleRowClick(event, issue)}
            oncontextmenu={(event) => openContextMenu(event, issue)}
          />
        {/each}
      {/if}
      {#if hasUnmountedRows}
        {#key mountBudget}
          <div
            class="render-sentinel"
            style:height={unmountedSpacerHeight > 0 ? `${unmountedSpacerHeight}px` : undefined}
            aria-hidden="true"
            {@attach revealWhenNear(revealMoreRows)}
          ></div>
        {/key}
      {/if}
    {/if}
    {#if !hasUnmountedRows && issues.isIssueListCapped()}
      <ListEndItem
        rows={issues.getMoreRows()}
        more={true}
        idle={!issues.isIssuesLoading()}
        label="issues"
        onmore={issues.loadMoreIssues}
      />
    {/if}
  </ScrollBox>
  <div class="sidebar-footer">
    <button class="add-repo-link" onclick={() => navigate("/settings?section=settings-repositories")}>
      + Add repository
    </button>
  </div>
</div>

<ItemActionsMenu
  bind:open={contextMenuOpen}
  anchor={contextMenu?.anchor}
  returnFocus={contextMenu?.row}
  targets={contextMenu?.targets ?? []}
  onChanged={reloadAfterItemAction}
  selectionActive={issueSelection.active}
  onClearSelection={() => issueSelection.clear()}
/>

<style>
  .render-sentinel {
    min-height: 1px;
    overflow-anchor: none;
  }

  .issue-list {
    display: flex;
    flex-direction: column;
    height: 100%;
    width: 100%;
  }

  .filter-bar {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 6px 10px;
    border-bottom: 1px solid var(--border-muted);
    flex-shrink: 0;
    background: var(--bg-surface);
    overflow: hidden;
  }

  .search-bar {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 6px 10px;
    border-bottom: 1px solid var(--border-default);
    flex-shrink: 0;
    background: var(--bg-surface);
  }

  .search-wrap {
    flex: 1;
    min-width: 0;
  }

  .star-filter-btn {
    display: flex;
    align-items: center;
    justify-content: center;
    width: 26px;
    height: 26px;
    border-radius: var(--radius-sm);
    color: var(--text-muted);
    cursor: pointer;
    flex-shrink: 0;
    transition:
      color 0.1s,
      background 0.1s;
  }

  .star-filter-btn:hover {
    color: var(--accent-amber);
    background: var(--bg-surface-hover);
  }

  .star-filter-btn--active {
    color: var(--accent-amber);
  }

  .state-message {
    padding: 24px 16px;
    font-size: var(--font-size-md);
    color: var(--text-muted);
    text-align: center;
  }

  .state-retry {
    display: inline-block;
    margin-top: 8px;
  }

  .state-message--error {
    color: var(--accent-red);
  }

  .sync-message {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: 8px;
  }

  .sidebar-footer {
    padding: 8px 12px;
    border-top: 1px solid var(--border-muted);
    flex-shrink: 0;
  }

  .add-repo-link {
    font-size: var(--font-size-sm);
    color: var(--text-muted);
    cursor: pointer;
    transition: color 0.1s;
    padding: 0;
  }

  .add-repo-link:hover {
    color: var(--accent-blue);
  }

  .state-toggle {
    display: flex;
    gap: 2px;
    background: var(--bg-inset);
    border-radius: 6px;
    padding: 2px;
    transform-origin: right center;
  }

  .compact-filter-menu {
    display: none;
    flex-shrink: 0;
    transform-origin: left center;
  }

  .issue-visibility-menu {
    display: block;
  }

  .issue-visibility-menu :global(.kit-filter-dropdown__btn) {
    width: 28px;
    justify-content: center;
    padding-inline: 0;
  }

  .issue-visibility-menu :global(.kit-filter-dropdown__trigger-label),
  .issue-visibility-menu :global(.kit-filter-dropdown__trigger-detail) {
    display: none;
  }

  .compact-filter-menu :global(.kit-filter-dropdown__btn) {
    width: 26px;
    justify-content: center;
    padding: 3px;
  }

  .compact-filter-menu :global(.kit-filter-dropdown__trigger-label),
  .compact-filter-menu :global(.kit-filter-dropdown__trigger-detail) {
    display: none;
  }

  .state-btn {
    font-size: var(--font-size-xs);
    padding: 2px 8px;
    border: none;
    border-radius: 4px;
    background: transparent;
    color: var(--text-muted);
    cursor: pointer;
    white-space: nowrap;
  }
  .state-btn--active {
    background: var(--bg-surface);
    color: var(--text-primary);
    box-shadow: var(--shadow-sm);
  }
  .state-note {
    font-size: var(--font-size-xs);
    color: var(--text-muted);
    padding: 4px 10px;
    margin: 0;
    border-bottom: 1px solid var(--border-muted);
  }
  .group-toggle {
    display: flex;
    gap: 2px;
    background: var(--bg-inset);
    border-radius: 6px;
    padding: 2px;
    transform-origin: right center;
  }
  .group-btn {
    font-size: var(--font-size-xs);
    padding: 2px 8px;
    border: none;
    border-radius: 4px;
    background: transparent;
    color: var(--text-muted);
    cursor: pointer;
    white-space: nowrap;
  }
  .group-btn--active {
    background: var(--bg-surface);
    color: var(--text-primary);
    box-shadow: var(--shadow-sm);
  }

  .filter-bar--compact .state-toggle,
  .filter-bar--compact .group-toggle {
    display: none;
  }

  .filter-bar--compact .issue-visibility-menu {
    display: none;
  }

  .filter-bar--compact .compact-filter-menu {
    display: block;
  }

  .filter-bar:global([data-animate-filter-mode]) .state-toggle,
  .filter-bar:global([data-animate-filter-mode]) .group-toggle {
    animation: sidebar-filter-pop-out 120ms ease-out;
  }

  .filter-bar:global([data-animate-filter-mode]).filter-bar--compact .compact-filter-menu {
    animation: sidebar-filter-collapse-in 120ms ease-out;
  }

  @keyframes sidebar-filter-collapse-in {
    from {
      opacity: 0.2;
      transform: translateX(-10px) scale(0.82);
    }
    to {
      opacity: 1;
      transform: translateX(0) scale(1);
    }
  }

  @keyframes sidebar-filter-pop-out {
    from {
      opacity: 0;
      transform: translateX(8px) scale(0.92);
    }
    to {
      opacity: 1;
      transform: translateX(0) scale(1);
    }
  }

  @media (prefers-reduced-motion: reduce) {
    .filter-bar:global([data-animate-filter-mode]) .state-toggle,
    .filter-bar:global([data-animate-filter-mode]) .group-toggle,
    .filter-bar:global([data-animate-filter-mode]).filter-bar--compact .compact-filter-menu {
      animation: none;
    }
  }
</style>
