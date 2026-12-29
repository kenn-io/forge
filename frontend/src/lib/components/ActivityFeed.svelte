<script lang="ts">
  import {
    NO_CODE_HOST_REPOS_TITLE,
    OPEN_WORKSPACES_LABEL,
    START_WORKSPACE_GUIDANCE,
  } from "../utils/workspace-guidance.js";
  import RepoPrivateIcon from "./shared/RepoPrivateIcon.svelte";
  import QuerySearchInput from "./shared/QuerySearchInput.svelte";
  import PinnedFilterStrip from "./shared/PinnedFilterStrip.svelte";
  import SearchTeamStatus from "./shared/SearchTeamStatus.svelte";
  import { syncSearchTeamMembers } from "../stores/github-team-members.svelte.js";
  import { parseSearchQuery } from "../utils/search-query.js";
  import { EmptyState, LoadError, Spinner, Toggle, type TypeaheadOption } from "@kenn-io/kit-ui";
  import { onMount, onDestroy, tick } from "svelte";
  import { pushModalFrame } from "../stores/keyboard/modal-stack.svelte.js";
  import type { ActivityItem } from "../api/types.js";
  import { getAppRuntime } from "../app/runtime-context.js";
  import { getStores, getNavigate } from "../context.js";
  import { createDebouncedSearch } from "../stores/search-filter.js";
  import ActivityThreaded from "./ActivityThreaded.svelte";
  import ListEndItem from "./sidebar/ListEndItem.svelte";
  import {
    activityFilterMenu,
    activityItemVisible,
    activityLabelIndex,
    activitySubjectVisible,
  } from "./activityFilters.js";
  import AuthorFilterMenu from "./shared/AuthorFilterMenu.svelte";
  import LabelFilterMenu from "./shared/LabelFilterMenu.svelte";
  import { getGlobalRepo } from "../stores/filter.svelte.js";
  import { rememberedLabelChoices } from "../utils/label-filter.js";
  import { FilterDropdown, ScrollBox, showListTop } from "@kenn-io/kit-ui";
  import {
    isDefaultBranchActivity,
    isDefaultBranchCommitActivity,
    isDefaultBranchForcePushActivity,
    isCollapsedActivityRow,
    collapseActivityRuns,
    activityAuthor,
    currentActivityRowIndex,
    isKeyboardActivityItem,
    notificationReasonLabel,
    opensInDetailPane,
    shortSha,
    stepActivityRow,
    type ActivityKeyboardCursor,
    type ActivityKeyboardRow,
  } from "./activityRows.js";
  import { localDateLabel, parseAPITimestamp } from "../utils/time.js";
  import { createRepoLabelFormatter, repoColorKey, type RepoLabelIdentity } from "../utils/repo-label.js";
  import { Chip, type ChipTone } from "@kenn-io/kit-ui";
  import ItemKindChip from "./shared/ItemKindChip.svelte";
  import ItemStateChip from "./shared/ItemStateChip.svelte";
  import WorkspaceIndicator from "./shared/WorkspaceIndicator.svelte";
  import AgentStatusIndicator from "./shared/AgentStatusIndicator.svelte";
  import ItemTableCells from "./shared/ItemTableCells.svelte";
  import ItemTableHeaders, { itemTableColumns } from "./shared/ItemTableHeaders.svelte";
  import CheckIcon from "@lucide/svelte/icons/check";
  import ChevronsDownUpIcon from "@lucide/svelte/icons/chevrons-down-up";
  import ChevronsUpDownIcon from "@lucide/svelte/icons/chevrons-up-down";

  const { activity, settings, sync, grouping, issues } = getStores();
  let flatViewport = $state<HTMLDivElement>();
  let threadedViewport = $state<HTMLDivElement>();
  let threaded = $state<ActivityThreaded>();
  let keyboardCursor: ActivityKeyboardCursor | undefined;
  let mountedCount = $state(0);
  let totalEntryCount = $state(0);
  let pendingPosition = $state<ReturnType<typeof activity.getScrollPosition>>();
  $effect(() => {
    const viewport = activity.getViewMode() === "threaded" ? threadedViewport : flatViewport;
    if (!viewport) return;
    const remember = () => {
      if (!pendingPosition) activity.setScrollPosition(viewport.scrollTop, mountedCount);
    };
    viewport.addEventListener("scroll", remember);
    return () => viewport.removeEventListener("scroll", remember);
  });
  $effect(() => {
    const saved = pendingPosition;
    if (saved && saved.scope !== activity.getActivityScopeKey()) {
      pendingPosition = undefined;
      return;
    }
    const viewport = activity.getViewMode() === "threaded" ? threadedViewport : flatViewport;
    if (
      !saved ||
      !viewport ||
      activity.isActivityLoading() ||
      (activity.getViewMode() === "threaded" && mountedCount < Math.min(saved.mounted, totalEntryCount))
    )
      return;
    pendingPosition = undefined;
    void tick().then(() => {
      viewport.scrollTop = saved.top;
    });
  });
  $effect(() => {
    void activity.getActivityScopeKey();
    keyboardCursor = undefined;
    const viewport = activity.getViewMode() === "threaded" ? threadedViewport : flatViewport;
    if (viewport) showListTop(viewport);
  });
  const runtime = getAppRuntime();
  const navigate = getNavigate();

  interface Props {
    onSelectItem?: (item: ActivityItem) => void;
    onSelectBranchCommit?: (item: ActivityItem) => void;
    compact?: boolean;
    selectedItem?: SelectedActivityRef | null;
    selectedBranchCommit?: SelectedBranchCommitRef | null;
  }

  type SelectedActivityRef = {
    itemType: "pr" | "issue";
    owner: string;
    name: string;
    number: number;
    provider?: string | undefined;
    platformHost?: string | undefined;
    repoPath?: string | undefined;
  };

  type SelectedBranchCommitRef = {
    owner: string;
    name: string;
    commitSha: string;
    provider?: string | undefined;
    platformHost?: string | undefined;
    repoPath?: string | undefined;
  };

  let {
    onSelectItem,
    onSelectBranchCommit,
    compact = false,
    selectedItem = null,
    selectedBranchCommit = null,
  }: Props = $props();

  let searchInput = $state(activity.getActivitySearch() ?? "");
  const searchDebounce = createDebouncedSearch(
    runtime,
    "debounce activity search",
    applySearch,
    activity.setActivitySearch,
  );

  const filterMenu = $derived(
    activityFilterMenu({ activity, grouping, issues, labelMenu: labelFilterMenu, authorMenu: authorFilterMenu }),
  );

  let unsubSync: (() => void) | undefined;

  onMount(() => {
    activity.initializeFromMount();
    pendingPosition = activity.getScrollPosition();
    searchInput = activity.getActivitySearch() ?? "";
    activity.setActivityPageLimit(undefined);
    activity.ensureActivityLoaded();
    unsubSync = sync.subscribeSyncCompleteWithoutLiveUpdates(() => {
      runtime.runCommand(activity.reconcileActivityEffect(), {
        operation: "reconcile activity after sync",
        safeContext: {},
        onFailure: () => {},
      });
    });
  });

  onDestroy(() => {
    unsubSync?.();
    searchDebounce.flush();
  });

  function applySearch(q: string | undefined): void {
    activity.setActivitySearch(q);
    activity.syncToURL();
    activity.loadActivity();
  }

  function handleSearchInput(val: string): void {
    searchInput = val;
    activity.setActivitySearchDraft(val);
    searchDebounce.schedule(val);
  }

  // Global shortcuts stay off while the filter panel is open, as in any
  // other popover that takes focus.
  const filterFrameId = $props.id();
  let popFilterFrame: (() => void) | undefined;
  function setFiltersOpen(open: boolean): void {
    popFilterFrame?.();
    popFilterFrame = open ? pushModalFrame(filterFrameId, []) : undefined;
    if (open) activity.loadActivityAuthors();
  }
  onDestroy(() => popFilterFrame?.());

  const authorOptions = $derived.by<TypeaheadOption[]>(() =>
    activity.getActivityAuthors().map((author) => ({
      name: author,
      label: activity.authorLabel(author),
      ...(activity.authorLabel(author) === author ? {} : { meta: author.slice(1, 9) }),
    })),
  );

  function handleAuthorSelect(author: string): void {
    activity.setActivityAuthor(author || undefined);
    activity.syncToURL();
    activity.loadActivity();
  }

  function eventLabel(item: ActivityItem): string {
    switch (item.activity_type) {
      case "new_pr":
        return "Opened";
      case "new_issue":
        return "Opened";
      case "comment":
        return "Comment";
      case "review":
        return "Review";
      case "commit":
        return "Commit";
      case "force_push":
        return "Force-pushed";
      case "default_branch_commit":
        return "Commit";
      case "default_branch_force_push":
        return "Force-pushed";
      case "notification":
        return notificationReasonLabel(item.body_preview);
      default:
        return item.activity_type;
    }
  }

  function hasStateChip(item: ActivityItem): boolean {
    if (isDefaultBranchActivity(item)) return false;
    return item.item_state === "merged" || item.item_state === "closed";
  }

  function branchName(item: ActivityItem): string {
    return item.branch_name || "default branch";
  }

  function branchActivityTitle(item: ActivityItem): string {
    if (isDefaultBranchForcePushActivity(item)) {
      const before = shortSha(item.before_sha);
      const after = shortSha(item.after_sha);
      if (before && after) return `${before} -> ${after}`;
    }
    return item.body_preview || shortSha(item.commit_sha) || "Commit";
  }

  function branchActivityDetail(item: ActivityItem): string {
    if (isDefaultBranchCommitActivity(item)) {
      return shortSha(item.commit_sha);
    }
    return branchActivityTitle(item);
  }

  function activityLink(item: ActivityItem): string {
    return item.activity_url || item.item_url;
  }

  const displayItems = $derived(activity.getActivityItems().filter((item) => activityItemVisible(activity, item)));
  const effectiveSearch = $derived(activity.getEffectiveActivitySearch?.() ?? activity.getActivitySearch() ?? "");
  const includedSearchTeams = $derived(parseSearchQuery(effectiveSearch).includeTeams);
  $effect(() => syncSearchTeamMembers(runtime, includedSearchTeams, { refreshTrigger: activity.getActivityItems() }));

  const labelIndex = $derived(activityLabelIndex(activity));

  const visibleWorkspaceActivity = $derived(
    activity.getUseWorkspaceActivityForRecency()
      ? activity.getWorkspaceActivity().filter((subject) => activitySubjectVisible(activity, subject))
      : [],
  );

  const visibleItemActivity = $derived(
    activity.getItemActivity().filter((subject) => activitySubjectVisible(activity, subject)),
  );
  const threadedEmpty = $derived(
    displayItems.length === 0 && visibleItemActivity.length === 0 && visibleWorkspaceActivity.length === 0,
  );

  const flatRows = $derived.by(() =>
    collapseActivityRuns(displayItems, {
      rollUpCommits: activity.getRollUpCommits(),
      rollUpNonCommitActivity: false,
    }),
  );

  const keyboardRows = $derived.by<ActivityKeyboardRow[]>(() => {
    if (activity.getViewMode() === "threaded") return threaded?.getKeyboardRows() ?? [];
    return flatRows.flatMap((row) => {
      const item = isCollapsedActivityRow(row) ? row.representative : row;
      if (!isKeyboardActivityItem(item)) return [];
      return [{ key: row.id, selected: isSelectedActivityItem(item), open: () => handleRowClick(item) }];
    });
  });

  // While loading, the rows shown may belong to the previous scope.
  $effect(() => {
    if (activity.isActivityLoading()) return;
    const index = currentActivityRowIndex(keyboardRows, keyboardCursor);
    const row = keyboardRows[index];
    if (row) keyboardCursor = { key: row.key, index };
  });

  export function listViewport(): HTMLDivElement | undefined {
    return activity.getViewMode() === "threaded" ? threadedViewport : flatViewport;
  }

  export function focusList(): void {
    listViewport()?.focus({ preventScroll: true });
  }

  /** Opens the next or previous row beside the list and gives the list the keyboard. */
  export function step(delta: 1 | -1): void {
    const index = stepActivityRow(keyboardRows, keyboardCursor, delta);
    const row = keyboardRows[index];
    if (!row) {
      // The end of the list loads older rows. Skipped rows can fill the space
      // before it, so go there rather than wait at the last row that opens.
      const viewport = listViewport();
      if (delta === 1 && viewport) viewport.scrollTop = viewport.scrollHeight;
      return;
    }
    keyboardCursor = { key: row.key, index };
    row.open();
    focusList();
    void tick().then(() => {
      listViewport()
        ?.querySelector(`[data-activity-key="${CSS.escape(row.key)}"]`)
        ?.scrollIntoView({ block: "nearest" });
    });
  }

  const viewEmpty = $derived(activity.getViewMode() === "threaded" ? threadedEmpty : flatRows.length === 0);

  // A failed load replaces the view only when there are no rows left to show.
  const failedLoad = $derived(viewEmpty ? activity.getActivityLoadError() : null);

  const repoLabelFormatter = $derived.by(() =>
    createRepoLabelFormatter(displayItems.map(activityRepoIdentity), { showOrgNames: !grouping.getHideOrgName() }),
  );

  function activityRepoIdentity(item: ActivityItem): RepoLabelIdentity {
    return {
      provider: item.repo?.provider ?? "",
      platformHost: item.repo?.platform_host ?? item.platform_host,
      owner: item.repo?.owner ?? item.repo_owner,
      name: item.repo?.name ?? item.repo_name,
      repoPath: item.repo?.repo_path,
    };
  }

  function repoLabel(item: ActivityItem): string {
    return repoLabelFormatter.format(activityRepoIdentity(item));
  }

  // One entry per pull request or issue, so a label's count is items, not events.
  const activityLabelChoices = rememberedLabelChoices(
    () => labelIndex.subjects,
    activity.getLabelFilters,
    () => JSON.stringify([activity.getTimeRange(), activity.getActivityState(), effectiveSearch, getGlobalRepo()]),
  );
  const labelChoices = $derived(activityLabelChoices());

  // Compact mode has no author chip, so the trigger names the author instead.
  const compactAuthor = $derived(compact ? activity.getActivityAuthor() : undefined);

  const currentViewDetail = $derived.by(() => {
    const mode = activity.getViewMode() === "flat" ? "Flat" : "Threaded";
    return `${mode} · ${activity.getTimeRange()}`;
  });

  const collapseThreads = $derived(activity.getCollapseThreads());

  const collapseAllLabel = $derived(collapseThreads ? "Expand all" : "Collapse all");

  function eventClass(type: string): string {
    switch (type) {
      case "comment":
        return "evt-comment";
      case "review":
        return "evt-review";
      case "commit":
        return "evt-commit";
      case "default_branch_commit":
        return "evt-commit";
      case "force_push":
        return "evt-force-push";
      case "default_branch_force_push":
        return "evt-force-push";
      case "notification":
        return "evt-notification";
      default:
        return "";
    }
  }

  function eventChipTone(type: string): ChipTone {
    return type === "comment"
      ? "warning"
      : type === "review"
        ? "success"
        : type === "commit" || type === "default_branch_commit"
          ? "workspace"
          : type === "force_push" || type === "default_branch_force_push"
            ? "danger"
            : type === "notification"
              ? "info"
              : "muted";
  }

  function eventChipClass(type: string): string {
    return `evt-label ${eventClass(type)}`;
  }

  function relativeTime(iso: string): string {
    const diff = Date.now() - parseAPITimestamp(iso).getTime();
    const mins = Math.floor(diff / 60000);
    if (mins < 1) return "just now";
    if (mins < 60) return `${mins}m ago`;
    const hours = Math.floor(mins / 60);
    if (hours < 24) return `${hours}h ago`;
    const days = Math.floor(hours / 24);
    if (days < 7) return `${days}d ago`;
    return localDateLabel(iso);
  }

  function handleRowClick(item: ActivityItem): void {
    if (isDefaultBranchActivity(item)) {
      if (isDefaultBranchCommitActivity(item)) {
        onSelectBranchCommit?.(item);
        return;
      }
      const url = activityLink(item);
      if (url) window.open(url, "_blank", "noopener");
      return;
    }
    // Notifications that point at a tracked PR/issue open in the detail
    // pane like any other row; those for other subjects (discussions,
    // releases, CI) have no in-app detail, so follow their web URL.
    if (item.activity_type === "notification" && !opensInDetailPane(item)) {
      const url = activityLink(item);
      if (url) window.open(url, "_blank", "noopener");
      return;
    }
    onSelectItem?.(item);
  }

  function handleFlatRowClick(key: string, item: ActivityItem): void {
    const index = keyboardRows.findIndex((row) => row.key === key);
    if (index !== -1) keyboardCursor = { key, index };
    handleRowClick(item);
  }

  function isUnreadNotification(item: ActivityItem): boolean {
    return item.activity_type === "notification" && item.item_state === "unread";
  }

  function handleMarkSeen(e: Event, item: ActivityItem): void {
    e.stopPropagation();
    activity.markNotificationSeen(item);
  }

  function isSelectedActivityItem(item: ActivityItem): boolean {
    if (isDefaultBranchActivity(item)) {
      if (!isDefaultBranchCommitActivity(item)) return false;
      const selected = selectedBranchCommit;
      if (!selected) return false;
      return (
        selected.commitSha === item.commit_sha &&
        selected.owner === item.repo_owner &&
        selected.name === item.repo_name &&
        (!selected.provider || selected.provider === item.repo?.provider) &&
        (!selected.repoPath || selected.repoPath === item.repo?.repo_path) &&
        (!selected.platformHost || selected.platformHost === item.platform_host)
      );
    }
    return (
      selectedItem?.itemType === item.item_type &&
      selectedItem.owner === item.repo_owner &&
      selectedItem.name === item.repo_name &&
      selectedItem.number === item.item_number &&
      (!selectedItem.provider || selectedItem.provider === item.repo?.provider) &&
      (!selectedItem.repoPath || selectedItem.repoPath === item.repo?.repo_path) &&
      (!selectedItem.platformHost || selectedItem.platformHost === item.platform_host)
    );
  }
</script>

{#snippet authorFilterMenu()}
  <AuthorFilterMenu
    options={authorOptions}
    value={activity.getActivityAuthor() ?? ""}
    loading={activity.isActivityAuthorsLoading()}
    error={activity.getActivityAuthorsError() ?? ""}
    onselect={handleAuthorSelect}
  />
{/snippet}

{#snippet labelFilterMenu()}
  <LabelFilterMenu
    choices={labelChoices}
    oncycle={(name) => activity.cycleLabelFilter(name)}
    emptyText="No labels on loaded activity"
  />
{/snippet}

<div
  class="activity-feed"
  class:activity-feed--compact={compact}
  data-selected-item={
    selectedItem
      ? `${selectedItem.itemType}:${selectedItem.owner}/${selectedItem.name}/${selectedItem.number}`
      : undefined
  }
>
  <div class="controls-bar">
    <div class="filter-group" aria-label="Item types">
      {#each filterMenu.itemTypes as item (item.id)}
        <Toggle checked={item.active} label={item.label} onchange={item.onSelect} />
      {/each}
    </div>

    <div class="filters-wrap">
      <FilterDropdown
        label={compactAuthor ? `Filter · ${activity.authorLabel(compactAuthor)}` : "Filter"}
        title="View and filter activity"
        detail={compactAuthor ? "" : currentViewDetail}
        badgeCount={filterMenu.filterCount}
        sections={filterMenu.desktopSections}
        resetLabel="Reset filters"
        onReset={filterMenu.reset}
        minWidth="240px"
        onOpenChange={setFiltersOpen}
      />
    </div>

    {#if !compact && activity.getActivityAuthor()}
      <div class="author-chip-wrap">
        <Chip
          size="sm"
          tone="info"
          uppercase={false}
          interactive
          ariaLabel={`Clear author filter ${activity.authorLabel(activity.getActivityAuthor() ?? "")}`}
          onclick={() => handleAuthorSelect("")}
        >
          {activity.authorLabel(activity.getActivityAuthor() ?? "")}
          {#snippet trailing()}<span aria-hidden="true">×</span>{/snippet}
        </Chip>
      </div>
    {/if}

    {#if activity.getViewMode() === "threaded"}
      <button
        class="collapse-all-btn"
        type="button"
        aria-label={collapseAllLabel}
        title={collapseAllLabel}
        onclick={() => (collapseThreads ? activity.expandAllThreads() : activity.collapseAllThreads())}
      >
        {#if collapseThreads}
          <ChevronsUpDownIcon size="14" strokeWidth="2" aria-hidden="true" />
        {:else}
          <ChevronsDownUpIcon size="14" strokeWidth="2" aria-hidden="true" />
        {/if}
        <span class="collapse-all-label">{collapseAllLabel}</span>
      </button>
    {/if}

    <div class="search-wrap">
      <QuerySearchInput
        bind:value={searchInput}
        size="sm"
        block
        placeholder="Search..."
        ariaLabel="Search activity"
        oninput={handleSearchInput}
        onsubmit={searchDebounce.submit}
      />
    </div>
  </div>
  <PinnedFilterStrip
    surface="activity"
    searchText={searchInput}
    onchange={() => activity.loadActivity()}
    onclearsearch={() => {
      searchDebounce.cancel();
      searchInput = "";
      activity.setActivitySearch(undefined);
      activity.syncToURL();
    }}
  />

  {#if activity.getActivityError()}
    {#if !failedLoad}
      <div class="error-banner error-banner--action" role="alert">
        <span>{activity.getActivityError()}</span>
        <button type="button" onclick={() => activity.loadActivity()}>Retry</button>
      </div>
    {/if}
  {:else if includedSearchTeams.length > 0}
    <SearchTeamStatus teams={includedSearchTeams} banner />
  {/if}
  {#if activity.getThreadLoadError()}
    <div class="error-banner error-banner--action" role="alert">
      <span>{activity.getThreadLoadError()}</span>
      <button type="button" onclick={activity.retryFailedThreadLoads}>Retry thread history</button>
    </div>
  {/if}

  {#if failedLoad}
    <LoadError
      title="Can't load activity"
      code={failedLoad.code}
      unreachable={failedLoad.unreachable}
      message={failedLoad.serverText}
      onretry={() => activity.loadActivity()}
    />
  {:else if settings.isSettingsLoaded() && !settings.hasConfiguredRepos()}
    <ScrollBox label="Activity feed">
      <div class="table-container">
        <EmptyState
          title="{NO_CODE_HOST_REPOS_TITLE}."
          description={!settings.workspacesDisabled ? START_WORKSPACE_GUIDANCE : ""}
        >
          <button class="settings-link" onclick={() => navigate("/settings?section=settings-repositories")}>
            Add one in Settings
          </button>
          {#if !settings.workspacesDisabled}
            <span class="settings-link-separator" aria-hidden="true">&middot;</span>
            <button class="settings-link" onclick={() => navigate("/workspaces")}>{OPEN_WORKSPACES_LABEL}</button>
          {/if}
        </EmptyState>
      </div>
    </ScrollBox>
  {:else if viewEmpty && activity.isActivityLoading()}
    <div class="loading-placeholder">
      <Spinner size={24} label="Loading activity" />
    </div>
  {:else if activity.getViewMode() === "threaded"}
    <ActivityThreaded
      bind:this={threaded}
      bind:viewport={threadedViewport}
      bind:mountedCount
      bind:totalEntryCount
      restoreCount={pendingPosition?.mounted ?? 0}
      items={displayItems}
      itemActivity={visibleItemActivity}
      workspaceActivity={visibleWorkspaceActivity}
      {onSelectItem}
      {onSelectBranchCommit}
      {compact}
      {selectedItem}
      {selectedBranchCommit}
      emptyText={filterMenu.emptyText}
    >
      {#if activity.canLoadOlderItems()}
        <ListEndItem
          rows={activity.getOlderItems()}
          more={activity.canLoadOlderItems()}
          idle={!activity.isActivityLoading()}
          label="older items"
          onmore={activity.loadOlderItems}
        />
      {/if}
    </ActivityThreaded>
  {:else}
    <ScrollBox label="Activity feed" bind:viewport={flatViewport}>
      <div class="table-container">
        {#if compact}
          <div class="activity-compact-list">
            {#each flatRows as row (row.id)}
              {#if isCollapsedActivityRow(row)}
                <button
                  class="activity-compact-row collapsed-row"
                  data-activity-key={row.id}
                  class:selected={isSelectedActivityItem(row.representative)}
                  onclick={() => handleFlatRowClick(row.id, row.representative)}
                  type="button"
                >
                  <span class="compact-row-top">
                    {#if isDefaultBranchActivity(row.representative)}
                      <Chip size="xs" tone="muted" uppercase={false} class="branch-chip">Branch</Chip>
                      <span class="branch-name">{branchName(row.representative)}</span>
                    {:else}
                      <ItemKindChip kind={row.representative.item_type} />
                      <span class="item-number">#{row.representative.item_number}</span>
                      {#if row.representative.workspace}
                        <WorkspaceIndicator status={row.representative.workspace.status} size={12} />
                      {/if}
                    {/if}
                    <span class="compact-status">
                      <AgentStatusIndicator state={row.representative.workspace?.agent_state} />
                      <span class="compact-time">{relativeTime(row.latest)}</span>
                    </span>
                  </span>
                  <span class="compact-title">
                    {#if isDefaultBranchActivity(row.representative)}
                      {row.count} commits on {branchName(row.representative)}
                    {:else}
                      {row.representative.item_title}
                    {/if}
                  </span>
                  <span class="compact-meta">
                    <span>
                      {repoLabel(row.representative)}<RepoPrivateIcon isPrivate={row.representative.repo.private} />
                    </span>
                    <Chip size="xs" uppercase={false} tone="workspace" class="evt-label evt-commit">
                      {row.count} commits
                    </Chip>
                    <span>{row.author}</span>
                  </span>
                </button>
              {:else}
                {@const unread = isUnreadNotification(row)}
                <div class="compact-row-slot">
                  <button
                    class="activity-compact-row"
                    data-activity-key={row.id}
                    class:selected={isSelectedActivityItem(row)}
                    class:has-seen-action={unread}
                    onclick={() => handleFlatRowClick(row.id, row)}
                    type="button"
                  >
                    <span class="compact-row-top">
                      {#if isDefaultBranchActivity(row)}
                        <Chip size="xs" tone="muted" uppercase={false} class="branch-chip">Branch</Chip>
                        <span class="branch-name">{branchName(row)}</span>
                      {:else}
                        <ItemKindChip kind={row.item_type} />
                        <span class="item-number">#{row.item_number}</span>
                        {#if row.workspace}
                          <WorkspaceIndicator status={row.workspace.status} size={12} />
                        {/if}
                        {#if hasStateChip(row)}
                          <ItemStateChip state={row.item_state} />
                        {/if}
                      {/if}
                      <span class="compact-status">
                        <AgentStatusIndicator state={row.workspace?.agent_state} />
                        <span class="compact-time">{relativeTime(row.created_at)}</span>
                      </span>
                    </span>
                    <span class="compact-title">
                      {isDefaultBranchActivity(row) ? branchActivityTitle(row) : row.item_title}
                    </span>
                    <span class="compact-meta">
                      <span>{repoLabel(row)}<RepoPrivateIcon isPrivate={row.repo.private} /></span>
                      {#if isDefaultBranchActivity(row) && branchActivityDetail(row)}
                        <span class="sha">{branchActivityDetail(row)}</span>
                      {/if}
                      <Chip
                        size="xs"
                        uppercase={false}
                        tone={eventChipTone(row.activity_type)}
                        class={eventChipClass(row.activity_type)}
                      >
                        {eventLabel(row)}
                      </Chip>
                      <span>{activityAuthor(row)}</span>
                    </span>
                  </button>
                  {#if unread}
                    <button
                      class="link-btn mark-seen-btn compact-mark-seen"
                      type="button"
                      aria-label="Mark notification seen"
                      title="Mark seen"
                      onclick={(e) => handleMarkSeen(e, row)}
                    >
                      <CheckIcon size="14" strokeWidth="2" aria-hidden="true" />
                    </button>
                  {/if}
                </div>
              {/if}
            {/each}
          </div>
        {:else}
          <div
            class="activity-table"
            style:grid-template-columns={itemTableColumns({ leading: ["18px", "fit-content(140px)"] })}
            aria-label="Activity events"
          >
            <ItemTableHeaders
              class="activity-column-headers"
              leading={[
                { label: "", class: "cell--caret-spacer" },
                { label: "Type", class: "cell--type" },
              ]}
            />
            {#each flatRows as row (row.id)}
              {@const rep = isCollapsedActivityRow(row) ? row.representative : row}
              {@const repo = {
                label: repoLabel(rep),
                colorKey: repoColorKey(activityRepoIdentity(rep)),
                isPrivate: rep.repo.private,
              }}
              <!-- svelte-ignore a11y_click_events_have_key_events -->
              <!-- svelte-ignore a11y_no_static_element_interactions -->
              <div
                class="activity-row"
                class:collapsed-row={isCollapsedActivityRow(row)}
                onclick={() => handleFlatRowClick(row.id, rep)}
              >
                <span class="cell cell--caret-spacer"></span>
                {#if isCollapsedActivityRow(row)}
                  <span class="cell cell--type">
                    {#if isDefaultBranchActivity(rep)}
                      <Chip size="sm" tone="muted" uppercase={false} class="branch-chip">Branch</Chip>
                    {:else}
                      <ItemKindChip kind={rep.item_type} />
                    {/if}
                    <Chip size="sm" uppercase={false} tone="workspace" class="evt-label evt-commit">
                      {row.count} commits
                    </Chip>
                  </span>
                  {#if isDefaultBranchActivity(rep)}
                    <ItemTableCells
                      {repo}
                      author={row.author}
                      reference={branchName(rep)}
                      title={`${row.count} commits`}
                      time={`${relativeTime(row.earliest)} – ${relativeTime(row.latest)}`}
                      linkUrl={activityLink(rep)}
                      linkLabel="Open activity in provider"
                      linkTitle="Open activity"
                    />
                  {:else}
                    <ItemTableCells
                      {repo}
                      author={row.author}
                      reference={`#${rep.item_number}`}
                      workspaceStatus={rep.workspace ? rep.workspace.status : undefined}
                      title={rep.item_title}
                      agentState={rep.workspace?.agent_state}
                      time={`${relativeTime(row.earliest)} – ${relativeTime(row.latest)}`}
                      linkUrl={activityLink(rep)}
                      linkLabel="Open activity in provider"
                      linkTitle="Open activity"
                    />
                  {/if}
                {:else}
                  <span class="cell cell--type">
                    {#if isDefaultBranchActivity(row)}
                      <Chip size="sm" tone="muted" uppercase={false} class="branch-chip">Branch</Chip>
                    {:else}
                      <ItemKindChip kind={row.item_type} />
                    {/if}
                    <Chip
                      size="sm"
                      uppercase={false}
                      tone={eventChipTone(row.activity_type)}
                      class={eventChipClass(row.activity_type)}
                    >
                      {eventLabel(row)}
                    </Chip>
                  </span>
                  {#if isDefaultBranchActivity(row)}
                    <ItemTableCells
                      {repo}
                      author={activityAuthor(row)}
                      reference={branchName(row)}
                      beforeTitle={branchActivityDetail(row) ? branchSha : undefined}
                      title={branchActivityTitle(row)}
                      time={relativeTime(row.created_at)}
                      linkUrl={activityLink(row)}
                      linkLabel="Open activity in provider"
                      linkTitle="Open activity"
                      actions={isUnreadNotification(row) ? markSeen : undefined}
                    />
                  {:else}
                    <ItemTableCells
                      {repo}
                      author={activityAuthor(row)}
                      state={hasStateChip(row) ? row.item_state : undefined}
                      reference={`#${row.item_number}`}
                      workspaceStatus={row.workspace ? row.workspace.status : undefined}
                      title={row.item_title}
                      agentState={row.workspace?.agent_state}
                      time={relativeTime(row.created_at)}
                      linkUrl={activityLink(row)}
                      linkLabel="Open activity in provider"
                      linkTitle="Open activity"
                      actions={isUnreadNotification(row) ? markSeen : undefined}
                    />
                  {/if}
                  {#snippet branchSha()}
                    <span class="sha">{branchActivityDetail(rep)}</span>
                  {/snippet}
                  {#snippet markSeen()}
                    <button
                      class="link-btn mark-seen-btn"
                      type="button"
                      aria-label="Mark notification seen"
                      title="Mark seen"
                      onclick={(e) => handleMarkSeen(e, rep)}
                    >
                      <CheckIcon size="14" strokeWidth="2" aria-hidden="true" />
                    </button>
                  {/snippet}
                {/if}
              </div>
            {/each}
          </div>
        {/if}

        {#if flatRows.length === 0}
          <EmptyState
            align="top"
            {...activity.canLoadMoreActivity() ? { title: "No matches in loaded activity" } : filterMenu.emptyText}
          >
            {#if activity.canLoadMoreActivity()}
              <ListEndItem
                rows={activity.getMoreActivity()}
                more={activity.canLoadMoreActivity()}
                idle={!activity.isActivityLoading()}
                label="events"
                onmore={activity.loadMoreActivity}
              />
            {/if}
          </EmptyState>
        {:else if activity.canLoadMoreActivity()}
          <ListEndItem
            rows={activity.getMoreActivity()}
            more={activity.canLoadMoreActivity()}
            idle={!activity.isActivityLoading()}
            label="events"
            onmore={activity.loadMoreActivity}
          />
        {/if}
      </div>
    </ScrollBox>
  {/if}

  {#if activity.isActivityCapped() && !activity.canLoadMoreActivity()}
    <div class="capped-notice event-capped-notice">
      Showing most recent 5,000 events. Narrow the time range or use filters to see more.
    </div>
  {/if}

  {#if activity.getViewMode() === "threaded" && activity.isItemActivityCapped()}
    <div class="capped-notice item-activity-capped-notice">
      Showing the most recently active pull requests and issues. Item totals cover loaded items only.
    </div>
  {/if}
</div>

<style>
  .activity-feed {
    display: flex;
    flex-direction: column;
    height: 100%;
    overflow: hidden;
    container-type: inline-size;
  }

  .loading-placeholder {
    display: flex;
    flex: 1;
    align-items: center;
    justify-content: center;
  }

  .controls-bar {
    display: flex;
    align-items: center;
    gap: 12px;
    padding: 8px 16px;
    border-bottom: 1px solid var(--border-default);
    background: var(--bg-surface);
    flex-shrink: 0;
  }

  .filter-group {
    display: flex;
    align-items: center;
    gap: 8px;
  }

  .search-wrap {
    margin-left: auto;
    width: 180px;
  }

  .author-chip-wrap {
    min-width: 0;
  }

  .collapse-all-btn {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 3px 8px;
    font-size: var(--font-size-xs);
    color: var(--text-secondary);
    border: 1px solid var(--border-muted);
    border-radius: var(--radius-sm);
    background: var(--bg-surface);
    cursor: pointer;
  }

  .collapse-all-btn:hover {
    color: var(--text-primary);
    border-color: var(--border-default);
    background: var(--bg-surface-hover);
  }

  .collapse-all-btn:focus-visible {
    outline: 2px solid var(--accent-blue);
    outline-offset: 1px;
  }

  .activity-feed--compact .controls-bar {
    align-items: stretch;
    flex-wrap: wrap;
    gap: 8px;
    padding: 8px;
  }

  .activity-feed--compact .filter-group {
    order: 2;
    flex: 0 0 auto;
  }

  .activity-feed--compact .search-wrap {
    order: 1;
    flex: 1 0 100%;
    width: 100%;
    margin-left: 0;
  }

  /* In the narrow side pane the labeled button wraps to its own row and
     stacks awkwardly, so collapse to an icon-only control there. The
     aria-label/title keep the accessible name intact. */
  .activity-feed--compact .collapse-all-label {
    display: none;
  }

  /* The trigger truncates its label inside the space the bar gives it and
     keeps its view summary on one line so narrow panes never double its height. */
  .filters-wrap :global(.kit-filter-dropdown__btn) {
    max-width: 100%;
  }

  .filters-wrap :global(.kit-filter-dropdown__trigger-detail) {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .activity-feed--compact .filters-wrap {
    order: 3;
    min-width: 0;
    max-width: min(320px, 100%);
    flex: 0 1 auto;
  }

  .activity-feed--compact .collapse-all-btn {
    order: 4;
    flex: 0 0 auto;
  }

  @container (max-width: 480px) {
    .activity-feed--compact .filters-wrap {
      flex: 1 1 0;
    }
  }

  /* Below 420px the view/time summary ("Threaded · 90d") crowds the Filters
     label alongside the PRs/Issues toggles and collapse button, so drop it
     first; below 330px collapse to icon + badge so the trigger stays inside
     the 280px rail minimum without colliding with the collapse button. */
  @container (max-width: 420px) {
    .activity-feed--compact .filters-wrap :global(.kit-filter-dropdown__trigger-detail) {
      display: none;
    }
  }

  @container (max-width: 329px) {
    .activity-feed--compact .filters-wrap :global(.kit-filter-dropdown__btn) {
      --kit-filter-dropdown-px: 8px;
      justify-content: center;
    }

    .activity-feed--compact .filters-wrap :global(.kit-filter-dropdown__trigger-label) {
      display: none;
    }
  }

  .table-container {
    padding: 0 16px;
  }

  .activity-feed--compact .table-container {
    padding: 0;
  }

  .activity-compact-list {
    display: flex;
    flex-direction: column;
  }

  /* The mark-seen action sits beside the row rather than inside it: a
     <button> cannot nest another button, so the row body stays a real
     <button> (keyboard focus + Enter/Space) and the action is an absolutely
     positioned sibling in this relative slot. The row reserves a right
     gutter via .has-seen-action so the control never overlaps content. */
  .compact-row-slot {
    position: relative;
    display: flex;
  }

  .compact-row-slot > .activity-compact-row {
    flex: 1;
    min-width: 0;
  }

  .compact-mark-seen {
    position: absolute;
    top: 50%;
    right: 8px;
    transform: translateY(-50%);
  }

  .activity-compact-row {
    display: flex;
    flex-direction: column;
    align-items: stretch;
    gap: var(--space-1);
    width: 100%;
    min-height: 62px;
    padding: 8px 10px;
    border-bottom: 1px solid var(--border-muted);
    text-align: left;
    color: inherit;
    background: transparent;
  }

  .activity-compact-row.has-seen-action {
    padding-right: 36px;
  }

  .activity-compact-row:hover {
    background: var(--bg-surface-hover);
  }

  .activity-compact-row.selected {
    background: color-mix(in srgb, var(--accent-blue) 10%, transparent);
    border-start-start-radius: 0;
    border-end-start-radius: 0;
    box-shadow: inset 3px 0 0 var(--accent-blue);
  }

  .compact-row-top,
  .compact-meta {
    display: flex;
    align-items: center;
    gap: 6px;
    min-width: 0;
  }

  .compact-title {
    color: var(--text-primary);
    font-size: var(--font-size-sm);
    font-weight: 500;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .compact-status {
    display: inline-flex;
    align-items: center;
    gap: var(--space-3);
    margin-left: auto;
  }

  .compact-time {
    margin-left: auto;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
    flex-shrink: 0;
  }

  .compact-meta {
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }

  .compact-meta > span {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  /* The flat view shares the threaded view's grid layout so toggling between
   * modes doesn't shift the columns. The first column is an 18px spacer that
   * lines up with the threaded view's chevron caret so the type chip starts
   * at the same x-coordinate in both layouts. The tracks come from
   * itemTableColumns. */
  .activity-table {
    display: grid;
    column-gap: 6px;
  }

  .cell--caret-spacer {
    width: 18px;
  }

  .activity-row {
    display: grid;
    grid-template-columns: subgrid;
    grid-column: 1 / -1;
    align-items: center;
    padding: 5px 0;
    cursor: pointer;
    border-bottom: 1px solid var(--border-muted);
    transition: background 0.1s;
  }

  .activity-row:hover {
    background: var(--bg-surface-hover);
  }

  .collapsed-row {
    background: var(--bg-inset);
  }

  .cell {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .cell--type {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    overflow: visible;
  }

  .link-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    color: var(--text-muted);
    background: none;
    border: 0;
    padding: 2px;
    border-radius: var(--radius-sm);
    cursor: pointer;
    transition:
      color 0.1s,
      background 0.1s;
  }

  .link-btn:hover {
    color: var(--accent-blue);
    background: var(--bg-surface-hover);
  }

  .link-btn:focus-visible {
    outline: 2px solid var(--accent-blue);
    outline-offset: 1px;
  }

  .mark-seen-btn {
    color: var(--accent-blue);
  }

  :global(.evt-label) {
    font-size: var(--font-size-xs);
    color: var(--text-secondary);
  }

  :global(.evt-label.evt-comment) {
    color: var(--accent-amber);
  }
  :global(.evt-label.evt-review) {
    color: var(--accent-green);
  }
  :global(.evt-label.evt-commit) {
    color: var(--accent-teal);
  }
  :global(.evt-label.evt-force-push) {
    color: var(--accent-red);
  }
  :global(.evt-label.evt-notification) {
    color: var(--accent-blue);
  }

  .sha {
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }

  /* Compact-list-only labels (rendered by the sidebar card layout). The
   * table layout uses .item-ref instead. */
  .branch-name,
  .item-number {
    color: var(--text-muted);
    margin-right: 4px;
  }

  :global(.branch-chip) {
    flex-shrink: 0;
  }

  .settings-link {
    color: var(--accent-blue);
    cursor: pointer;
    font-size: var(--font-size-md);
    margin-top: 4px;
    display: inline-block;
  }

  .settings-link:hover {
    text-decoration: underline;
  }

  .settings-link-separator {
    color: var(--text-muted);
    font-size: var(--font-size-md);
    margin: 4px 8px 0;
    display: inline-block;
  }

  .error-banner {
    padding: 8px 16px;
    background: color-mix(in srgb, var(--accent-red) 10%, transparent);
    color: var(--accent-red);
    font-size: var(--font-size-sm);
    border-bottom: 1px solid var(--border-default);
  }

  .error-banner--action {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
  }

  .error-banner--action button {
    border: 1px solid currentColor;
    border-radius: var(--radius-sm);
    background: transparent;
    color: inherit;
    cursor: pointer;
    font: inherit;
    padding: 2px 8px;
  }

  .error-banner--action button:hover {
    background: color-mix(in srgb, var(--accent-red) 12%, transparent);
  }

  .capped-notice {
    padding: 6px 16px;
    font-size: var(--font-size-xs);
    color: var(--accent-amber);
    background: color-mix(in srgb, var(--accent-amber) 8%, transparent);
    border-top: 1px solid var(--border-default);
    text-align: center;
    flex-shrink: 0;
  }
</style>
