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
  import { getStores, getNavigate, getSidebar, getHostState } from "../../context.js";
  import { FilterDropdown, overlayScrollbars, ScrollBox, showListTop, SidebarToggle, StatusDot } from "@kenn-io/kit-ui";
  import DiffSidebar from "../diff/DiffSidebar.svelte";
  import GroupedSidebarSection from "../shared/GroupedSidebarSection.svelte";
  import PullRows from "./PullRows.svelte";
  import ItemTableHeaders, { itemTableColumns } from "../shared/ItemTableHeaders.svelte";
  import ListEndItem from "./ListEndItem.svelte";
  import ListCountChip from "./ListCountChip.svelte";
  import LabelFilterMenu from "../shared/LabelFilterMenu.svelte";
  import ItemActionsMenu from "./ItemActionsMenu.svelte";
  import { Button, type MenuAnchorPoint } from "@kenn-io/kit-ui";
  import type { ListItemTarget } from "../../stores/item-actions.js";
  import { createRangeSelection, isSelectAllShortcut } from "../../utils/range-selection.svelte.js";
  import type { PullRequest } from "../../api/types.js";
  import type { PullSidebarRow } from "../../utils/pull-stack-tree.js";
  import { pullListFilterMenu } from "../shared/list-filter-menus.js";
  import { repoGroups, repoItemLabel, type RepoGroup } from "../shared/repo-groups.js";
  import { createRepoLabelFormatter } from "../../utils/repo-label.js";
  import { rememberedLabelChoices } from "../../utils/label-filter.js";
  import { getGlobalRepo } from "../../stores/filter.svelte.js";
  import { createDebouncedSearch, writeSearchFilter } from "../../stores/search-filter.js";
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
  import { buildPullRequestFilesRoute, buildPullRequestRoute, type PullRequestRouteRef } from "../../routes.js";

  const { pulls, sync, grouping, collapsedRepos, settings, detail } = getStores();
  const runtime = getAppRuntime();
  const navigate = getNavigate();
  const hostState = getHostState();
  const { toggleSidebar } = getSidebar();

  const activeWorktreeKey = $derived(hostState.getActiveWorktreeKey?.());
  const syncProviderLabel = $derived(
    singleProviderDisplayLabel((settings.getConfiguredRepos?.() ?? []).map((repo) => repo.provider)),
  );
  const groupingMode = $derived(grouping.getGroupingMode());
  // Playwright-measured with the local PR filter icon and sidebar toggle:
  // the full PR filter row needs 423px, so collapse with a small buffer.
  const COMPACT_FILTER_MAX_WIDTH = 430;
  // Keep the full filter groups visible at medium widths, but collapse the
  // local PR filter trigger label before it crowds the sidebar toggle.
  const LOCAL_FILTER_ICON_ONLY_MAX_WIDTH = 520;
  // Table rows stay on one line down to this width; narrower sidebars use two-line rows.
  const TABLE_MIN_WIDTH = 340;
  // At or below this width the table drops When to leave room for titles.
  const NARROW_TABLE_MAX_WIDTH = 560;
  // The item cell's minimum: half the row in a narrow table, and otherwise room for any one
  // status indicator, never more than half the row so large text cannot push the table past
  // its sidebar. Repo and Author shrink to leave it.
  const NARROW_TABLE_TITLE_MIN = "50%";
  const TABLE_TITLE_MIN = "min(10rem, 50%)";

  interface Props {
    getDetailTab?: () => string;
    showSelectedDiffSidebar?: boolean;
    sidebarWidth?: number;
  }
  const {
    getDetailTab: _getDetailTab = () => "conversation",
    showSelectedDiffSidebar = true,
    sidebarWidth = 340,
  }: Props = $props();

  let searchInput = $state(pulls.getSearchQuery() ?? "");
  const searchDebounce = createDebouncedSearch(
    runtime,
    "debounce pull request sidebar search",
    applySearch,
    pulls.setSearchQuery,
  );
  const listError = $derived(pulls.getError());
  const effectiveSearch = $derived(pulls.getEffectiveSearchQuery?.() ?? pulls.getSearchQuery() ?? "");
  const includedSearchTeams = $derived(parseSearchQuery(effectiveSearch).includeTeams);
  $effect(() => syncSearchTeamMembers(runtime, includedSearchTeams, { refreshTrigger: pulls.getRefreshRevision() }));
  const visiblePulls = $derived(pulls.getFilteredPulls());
  const tableLayout = $derived(pulls.getListLayout() === "table" && sidebarWidth >= TABLE_MIN_WIDTH);
  const narrowTable = $derived(sidebarWidth <= NARROW_TABLE_MAX_WIDTH);
  const repoLabelFormatter = $derived(
    createRepoLabelFormatter(
      visiblePulls.map((pr) => ({
        provider: pr.repo.provider,
        platformHost: pr.repo.platform_host,
        owner: pr.repo.owner,
        name: pr.repo.name,
        repoPath: pr.repo.repo_path,
      })),
      { showOrgNames: !grouping.getHideOrgName() },
    ),
  );

  $effect(() => {
    searchInput = untrack(() => pulls.getSearchQuery() ?? "");
    const execution = untrack(() =>
      runtime.runCommand(pollWhileVisible(Effect.sync(pulls.loadPulls), "15 seconds", { immediate: true }), {
        operation: "poll pull request sidebar",
        safeContext: {},
        onFailure: () => {},
      }),
    );
    const unsubscribeSync = sync.subscribeSyncCompleteWithoutLiveUpdates(pulls.loadPulls);

    return () => {
      execution.interrupt();
      unsubscribeSync();
    };
  });

  onDestroy(() => searchDebounce.flush());

  function applySearch(q: string | undefined, submitted = false): void {
    pulls.setSearchQuery(q);
    pulls.loadPulls(undefined, { submitted: submitted && q !== undefined });
  }

  function onSearchInput(value: string): void {
    searchInput = value;
    writeSearchFilter("pulls", value);
    pulls.searchTextChanged();
    searchDebounce.schedule(value);
  }

  const pullLabelChoices = rememberedLabelChoices(pulls.getPulls, pulls.getLabelFilters, () =>
    JSON.stringify([pulls.getFilterState(), effectiveSearch, getGlobalRepo()]),
  );
  const labelChoices = $derived(pullLabelChoices());
  const filterMenu = $derived(
    pullListFilterMenu({
      pulls,
      grouping,
      labelMenu: labelFilterMenu,
      reload: () => pulls.loadPulls(),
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
  const useIconOnlyLocalFilters = $derived(sidebarWidth <= LOCAL_FILTER_ICON_ONLY_MAX_WIDTH);

  const groupedPulls = $derived(groupingMode === "byRepo" ? repoGroups(pulls.pullsByRepo(), repoLabelFormatter) : null);

  function routeRefForPull(pr: PullRequest): PullRequestRouteRef {
    return {
      provider: pr.repo.provider,
      platformHost: pr.repo.platform_host,
      owner: pr.repo.owner,
      name: pr.repo.name,
      repoPath: pr.repo.repo_path,
      number: pr.Number,
    };
  }

  function handleSelect(ref: PullRequestRouteRef): void {
    pulls.selectPR(ref.owner, ref.name, ref.number, ref.provider, ref.platformHost, ref.repoPath);
    if (_getDetailTab() === "files") {
      navigate(buildPullRequestFilesRoute(ref));
    } else {
      navigate(buildPullRequestRoute(ref));
    }
  }

  function isSelected(ref: PullRequestRouteRef): boolean {
    const sel = pulls.getSelectedPR();
    return (
      sel !== null &&
      sel.owner === ref.owner &&
      sel.name === ref.name &&
      sel.number === ref.number &&
      sel.provider === ref.provider &&
      sel.platformHost === ref.platformHost
    );
  }

  function pullMatchesSelection(pr: PullRequest, sel: NonNullable<ReturnType<typeof pulls.getSelectedPR>>): boolean {
    return (
      pr.Number === sel.number &&
      pr.repo.provider === sel.provider &&
      pr.repo.platform_host === sel.platformHost &&
      pr.repo.repo_path === sel.repoPath &&
      pr.repo.owner === sel.owner &&
      pr.repo.name === sel.name
    );
  }

  const selectedPRGroup = $derived.by(() => {
    const sel = pulls.getSelectedPR();
    const groups = groupedPulls;
    if (sel === null || groups === null) return null;
    return groups.find((group) => group.items.some((p) => pullMatchesSelection(p, sel))) ?? null;
  });

  const keepSelectedGroupExpanded = $derived(
    showSelectedDiffSidebar && _getDetailTab() === "files" && selectedPRGroup !== null,
  );

  const selectedVisiblePR = $derived.by(() => {
    const sel = pulls.getSelectedPR();
    if (sel === null) return null;
    const items = selectedPRGroup?.items ?? visiblePulls;
    const pr = pulls.getSidebarRows(items).find((row) => pullMatchesSelection(row.pr, sel))?.pr;
    if (!pr) return null;
    // Collapsed grouped modes hide the selected PR row, so the files tab
    // renders the fallback file list instead of losing the diff sidebar.
    if (
      selectedPRGroup !== null &&
      !keepSelectedGroupExpanded &&
      collapsedRepos.isCollapsed("pulls", selectedPRGroup.collapseKey)
    ) {
      return null;
    }
    return pr;
  });

  const isDiffFocus = $derived(showSelectedDiffSidebar && _getDetailTab() === "files" && selectedVisiblePR !== null);

  // True when in files tab and selected PR isn't actually rendered in sidebar
  // (either filtered out of list, or in user-collapsed repo group).
  const needsFallbackFileList = $derived(
    showSelectedDiffSidebar &&
      _getDetailTab() === "files" &&
      pulls.getSelectedPR() !== null &&
      selectedVisiblePR === null,
  );

  // Mount rows progressively: large result sets (thousands of closed PRs)
  // otherwise block the main thread for seconds on every filter change.
  // The budget resets whenever the query or grouping changes.
  const renderViewKey = $derived(
    JSON.stringify([
      getGlobalRepo(),
      pulls.getFilterState(),
      effectiveSearch,
      pulls.getFilterStarred(),
      pulls.getInvolvesMe(),
      pulls.getUnassigned(),
      pulls.getAttributeFilters(),
      // A Map serializes as {}, so list its entries.
      [...pulls.getLabelFilters()],
      groupingMode,
      pulls.getStackTree(),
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

  function isGroupCollapsed(group: RepoGroup<PullRequest>): boolean {
    const hasSelectedPR = keepSelectedGroupExpanded && selectedPRGroup?.key === group.key;
    return collapsedRepos.isCollapsed("pulls", group.collapseKey) && !hasSelectedPR;
  }

  const displayGroups = $derived(
    groupedPulls?.map((group) => ({
      ...group,
      items: pulls.getSidebarRows(group.items),
      count: group.items.length,
      collapsed: isGroupCollapsed(group),
    })) ?? null,
  );

  const flatRows = $derived(pulls.getSidebarRows(visiblePulls));

  const selectedDisplayIndex = $derived.by(() => {
    const sel = pulls.getSelectedPR();
    if (sel === null) return -1;
    const ordered =
      displayGroups === null ? flatRows : displayGroups.flatMap((group) => (group.collapsed ? [] : group.items));
    return ordered.findIndex((row) => pullMatchesSelection(row.pr, sel));
  });

  const mountBudget = $derived(effectiveRenderBudget(renderBudget, selectedDisplayIndex));
  const renderedGroups = $derived(displayGroups === null ? null : applyGroupRenderBudget(displayGroups, mountBudget));
  // Grouping by repository names the repo in the group heading, so its column goes.
  const tableColumns = $derived({
    repo: renderedGroups === null && pulls.isTablePartShown("repo"),
    author: pulls.isTablePartShown("author"),
    when: !narrowTable && pulls.isTablePartShown("when"),
  });
  const renderedFlatRows = $derived(flatRows.slice(0, mountBudget));
  const unmountedCount = $derived(
    renderedGroups === null ? Math.max(0, flatRows.length - renderedFlatRows.length) : renderedGroups.unmountedCount,
  );
  const unmountedGroupCount = $derived(renderedGroups === null ? 0 : renderedGroups.unmountedGroupCount);
  const hasUnmountedRows = $derived(unmountedCount > 0);
  const fallbackRowHeight = $derived(tableLayout ? 34 : 68);
  const DEFAULT_HEADER_HEIGHT_PX = 30;
  let measuredRowHeight = $state(68);
  let measuredHeaderHeight = $state(DEFAULT_HEADER_HEIGHT_PX);
  const unmountedSpacerHeight = $derived(
    Math.round(unmountedCount * measuredRowHeight + unmountedGroupCount * measuredHeaderHeight),
  );

  $effect(() => {
    void [tableLayout, renderedFlatRows.length, renderedGroups?.groups.length];
    if (!listViewport) return;
    const stopRow = observeElementHeight(listViewport, ".pull-item", fallbackRowHeight, (next) => {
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

  // On-screen order: rows in collapsed groups or not yet mounted are not
  // selectable, so a range never reaches PRs the user cannot see.
  const renderedPulls = $derived(
    renderedGroups === null
      ? renderedFlatRows.map((row) => row.pr)
      : renderedGroups.groups.flatMap((group) => (group.collapsed ? [] : group.items.map((row) => row.pr))),
  );
  const pullSelection = createRangeSelection<PullRequest>({
    rows: () => renderedPulls,
    key: (pr) => String(pr.ID),
    openedKey: () => {
      const opened = renderedPulls.find((pr) => isSelected(routeRefForPull(pr)));
      return opened ? String(opened.ID) : null;
    },
  });
  let contextMenu = $state.raw<{
    targets: ListItemTarget[];
    anchor: MenuAnchorPoint;
    row: HTMLElement | undefined;
  } | null>(null);
  let contextMenuOpen = $state(false);

  function handleRowClick(event: MouseEvent, pr: PullRequest): void {
    if (pullSelection.activate(event, pr)) handleSelect(routeRefForPull(pr));
  }

  function openContextMenu(event: MouseEvent, pr: PullRequest): void {
    event.preventDefault();
    // Right-clicking outside the selection acts on that PR alone.
    const multi = pullSelection.selected.length > 1 && pullSelection.has(pr);
    if (!multi) pullSelection.clear();
    contextMenu = {
      targets: (multi ? pullSelection.selected : [pr]).map((item) => ({ kind: "pull", item })),
      anchor: { x: event.clientX, y: event.clientY },
      row: event.currentTarget instanceof HTMLElement ? event.currentTarget : undefined,
    };
    contextMenuOpen = true;
  }

  // Menu actions change items on the provider; the open PR reloads too, in
  // case it was one of them.
  function reloadAfterItemAction(): void {
    pulls.loadPulls(undefined, { fresh: true });
    const sel = pulls.getSelectedPR();
    if (sel) {
      detail.refreshDetailOnly(sel.owner, sel.name, sel.number, {
        provider: sel.provider,
        platformHost: sel.platformHost,
        repoPath: sel.repoPath,
      });
    }
  }

  function handleSelectionKeys(event: KeyboardEvent): void {
    if (isSelectAllShortcut(event)) {
      event.preventDefault();
      pullSelection.selectAll();
    }
  }

  const isSelectedActiveWorktree = $derived.by(() => {
    const key = activeWorktreeKey;
    const pr = selectedVisiblePR;
    if (!key || !pr || !pr.worktree_links) return false;
    return pr.worktree_links.some((l) => l.worktree_key === key);
  });
</script>

{#snippet labelFilterMenu()}
  <LabelFilterMenu
    choices={labelChoices}
    oncycle={(name) => pulls.cycleLabelFilter(name)}
    emptyText="No labels on loaded pull requests"
  />
{/snippet}

{#snippet selectedDiffFiles(_pr: PullRequest, prSelected: boolean)}
  {#if showSelectedDiffSidebar && prSelected && _getDetailTab() === "files"}
    <div class="diff-files-wrap" {@attach overlayScrollbars({ axis: "y" })}>
      <DiffSidebar showCommits={false} />
    </div>
  {/if}
{/snippet}

{#snippet listRows()}
  {#if renderedGroups !== null}
    {#each renderedGroups.groups as group (group.key)}
      <GroupedSidebarSection
        label={group.label}
        isPrivate={group.isPrivate}
        count={pulls.isListCapped() ? `${group.count}+` : group.count}
        collapsed={group.collapsed}
        onclick={() => collapsedRepos.toggle("pulls", group.collapseKey)}
      >
        {@render pullRows(group.items, false)}
      </GroupedSidebarSection>
    {/each}
  {:else}
    {@render pullRows(renderedFlatRows, true)}
  {/if}
{/snippet}

{#snippet pullRows(rows: PullSidebarRow[], showRepo: boolean)}
  <PullRows
    {rows}
    {showRepo}
    table={tableLayout}
    repoLabel={(pr) => repoItemLabel(pr, repoLabelFormatter)}
    isSelected={(pr) => isSelected(routeRefForPull(pr))}
    isMultiSelected={(pr) => pullSelection.has(pr)}
    onclick={handleRowClick}
    oncontextmenu={openContextMenu}
    below={selectedDiffFiles}
  />
{/snippet}

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div class="pull-list" onkeydown={handleSelectionKeys}>
  <div class="filter-bar" class:filter-bar--compact={useCompactFilters} {@attach trackCompactFilterTransition}>
    <ListCountChip count={visiblePulls.length} capped={pulls.isListCapped()} noun="PRs" />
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
        badgeCount={filterMenu.filterCount}
        sections={filterMenu.sections}
        resetLabel="Reset view"
        onReset={filterMenu.reset}
        minWidth="190px"
      />
    </div>
    <div class="local-filter-menu" class:local-filter-menu--icon-only={useIconOnlyLocalFilters}>
      <FilterDropdown
        label="Filter"
        title="Filter"
        active={filterMenu.filterCount > 0}
        badgeCount={filterMenu.filterCount}
        sections={filterMenu.filterSections}
        resetLabel="Clear filters"
        onReset={filterMenu.clearFilters}
        minWidth="190px"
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
        placeholder="Search PRs..."
        ariaLabel="Search PRs"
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
    surface="pulls"
    searchText={searchInput}
    onchange={() => pulls.loadPulls()}
    onclearsearch={() => {
      searchDebounce.cancel();
      searchInput = "";
      pulls.setSearchQuery(undefined);
    }}
  />

  {#if pulls.getFilterState() !== "open"}
    <p class="state-note">Older closed items may be missing</p>
  {/if}
  {#if listError !== null && pulls.getPulls().length > 0}
    <ListLoadErrorBanner error={listError} onretry={() => pulls.loadPulls()} />
  {:else if listError === null && includedSearchTeams.length > 0}
    <SearchTeamStatus teams={includedSearchTeams} banner />
  {/if}
  <ScrollBox
    bind:viewport={listViewport}
    dataTest="pr-list"
    label="Pull requests"
    class={[
      "list-body",
      {
        "list-body--diff-focus": isDiffFocus,
        "list-body--diff-focus-worktree": isDiffFocus && isSelectedActiveWorktree,
      },
    ]}
  >
    {#if settings.isSettingsLoaded() && !settings.hasConfiguredRepos()}
      <NoCodeHostRepos />
    {:else if pulls.isLoading() && pulls.getPulls().length === 0}
      <p class="state-message">Loading…</p>
    {:else if pulls.getError() !== null && pulls.getPulls().length === 0}
      <p class="state-message state-message--error">
        Error: {pulls.getError()}<br /><span class="state-retry">
          <Button size="sm" onclick={() => pulls.loadPulls()}>Retry</Button>
        </span>
      </p>
    {:else if visiblePulls.length === 0 && sync.getSyncState()?.running && pulls.getPulls().length === 0}
      <div class="state-message sync-message">
        <StatusDot
          status="working"
          label={syncProviderLabel ? `Syncing pull requests from ${syncProviderLabel}` : "Syncing pull requests"}
          size={6}
          animated
        />
        <span aria-hidden="true">{syncProviderLabel ? `Syncing from ${syncProviderLabel}…` : "Syncing…"}</span>
      </div>
    {:else if visiblePulls.length === 0 && !sync.getSyncState()?.last_run_at && pulls.getPulls().length === 0}
      <p class="state-message">Waiting for first sync…</p>
    {:else if visiblePulls.length === 0 && filterMenu.filterCount > 0}
      <p class="state-message">No pull requests match these filters.</p>
    {:else if visiblePulls.length === 0}
      <p class="state-message">No pull requests found.</p>
    {:else}
      <!-- One wrapper for both layouts: crossing the table width restyles the rows in place,
           so a focused row keeps focus and the list keeps its scroll position. -->
      <div
        class={[
          tableLayout && "pull-table",
          tableLayout && renderedGroups !== null && "pull-table--grouped",
          tableLayout && narrowTable && "pull-table--narrow",
        ]}
        style:grid-template-columns={
          tableLayout
            ? itemTableColumns({ ...tableColumns, titleMin: narrowTable ? NARROW_TABLE_TITLE_MIN : TABLE_TITLE_MIN })
            : undefined
        }
      >
        {#if tableLayout}
          <ItemTableHeaders {...tableColumns} />
        {/if}
        {@render listRows()}
      </div>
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
    {#if !hasUnmountedRows && pulls.isListCapped()}
      <ListEndItem
        rows={pulls.getMoreRows()}
        more={true}
        idle={!pulls.isLoading()}
        label="pull requests"
        onmore={pulls.loadMorePulls}
      />
    {/if}
  </ScrollBox>
  {#if needsFallbackFileList}
    <div class="diff-files-wrap" {@attach overlayScrollbars({ axis: "y" })}>
      <DiffSidebar showCommits={false} />
    </div>
  {/if}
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
  selectionActive={pullSelection.active}
  onClearSelection={() => pullSelection.clear()}
/>

<style>
  /* The grid every table row shares. The header padding matches a row's 3px
     selection border and side padding so the headers sit over the columns.
     Repo and Author take the caps of Activity's sidebar table, so one long
     name, such as a bot's, cannot widen its column for every row. */
  .pull-table {
    display: grid;
    column-gap: 6px;
    align-content: start;
    --item-table-repo-max: 140px;
    --item-table-author-max: 96px;
    --item-table-header-padding: 6px 10px 4px 13px;
    --item-table-header-bg: var(--bg-surface);
  }

  /* Repository headings stick instead, so the column headers scroll away. */
  .pull-table--grouped {
    --item-table-header-position: static;
  }

  /* A narrow table has no When track, so its cells leave the grid. */
  .pull-table--narrow :global(.col-when) {
    display: none;
  }

  /* Sections pass the table's tracks through to their rows. */
  .pull-table :global(.sidebar-list-group) {
    display: grid;
    grid-template-columns: subgrid;
    grid-column: 1 / -1;
  }

  .pull-table :global(.sidebar-group-heading) {
    grid-column: 1 / -1;
  }

  .pull-list {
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

  /* Diff focus: combine typographic mute on siblings + a continuous
     accent rail that extends from the selected card through the inline
     file list, binding them as one visual unit. */
  .pull-list :global(.list-body--diff-focus .pull-item:not(.selected) .title) {
    color: var(--text-muted);
    font-weight: 400;
    transition: color 0.15s ease;
  }

  .pull-list :global(.list-body--diff-focus .pull-item:not(.selected) .state-dot) {
    opacity: 0.45;
  }

  .pull-list :global(.list-body--diff-focus .pull-item:not(.selected):hover .title) {
    color: var(--text-secondary);
  }

  .pull-list :global(.list-body--diff-focus .diff-files-wrap) {
    border-start-start-radius: 0;
    border-end-start-radius: 0;
    border-left: 3px solid var(--accent-blue);
  }

  .pull-list :global(.list-body--diff-focus-worktree .diff-files-wrap) {
    border-left-color: var(--accent-teal, var(--accent-green));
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
    gap: var(--space-1);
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

  .local-filter-menu {
    flex-shrink: 0;
  }

  .local-filter-menu--icon-only :global(.kit-filter-dropdown__btn) {
    width: 34px;
    justify-content: center;
    gap: 0;
    padding-inline: 0;
  }

  .local-filter-menu--icon-only :global(.kit-filter-dropdown__trigger-label) {
    display: none;
  }

  .local-filter-menu--icon-only :global(.kit-filter-dropdown__badge) {
    position: absolute;
    top: -5px;
    right: -5px;
  }

  .compact-filter-menu :global(.kit-filter-dropdown__btn) {
    width: 34px;
    justify-content: center;
    gap: 0;
    padding-inline: 0;
  }

  .compact-filter-menu :global(.kit-filter-dropdown__trigger-label),
  .compact-filter-menu :global(.kit-filter-dropdown__trigger-detail) {
    display: none;
  }

  .compact-filter-menu :global(.kit-filter-dropdown__badge) {
    position: absolute;
    top: -5px;
    right: -5px;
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
    gap: var(--space-1);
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

  .filter-bar--compact .local-filter-menu {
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

  .render-sentinel {
    min-height: 1px;
    overflow-anchor: none;
  }

  .diff-files-wrap {
    grid-column: 1 / -1;
    max-height: 40vh;
    overflow-y: auto;
  }
</style>
