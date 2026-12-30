<script lang="ts">
  import RepoPrivateIcon from "./shared/RepoPrivateIcon.svelte";
  import { EmptyState } from "@kenn-io/kit-ui";
  import { ScrollBox } from "@kenn-io/kit-ui";
  import { untrack } from "svelte";
  import type { Snippet } from "svelte";
  import type { ActivityItem, ActivitySubject, WorkspaceActivitySubject } from "../api/types.js";
  import { getStores } from "../context.js";
  import {
    collapseActivityRuns,
    activityAuthor,
    isCollapsedActivityRow,
    activityItemKey,
    activityRepoKey,
    isDefaultBranchActivity,
    isDefaultBranchCommitActivity,
    isDefaultBranchForcePushActivity,
    notificationReasonLabel,
    isKeyboardActivityItem,
    opensInDetailPane,
    shortSha,
    type ActivityKeyboardRow,
    type ActivityRow,
  } from "./activityRows.js";
  import { localDateLabel, parseAPITimestamp } from "../utils/time.js";
  import { latestActivityAt } from "../utils/effective-activity.js";
  import { createRepoLabelFormatter, repoColorKey, type RepoLabelIdentity } from "../utils/repo-label.js";
  import ItemKindChip from "./shared/ItemKindChip.svelte";
  import ItemTableCells from "./shared/ItemTableCells.svelte";
  import ItemTableHeaders, { itemTableColumns } from "./shared/ItemTableHeaders.svelte";
  import {
    INITIAL_RENDER_BUDGET,
    RENDER_BUDGET_STEP,
    effectiveRenderBudget,
    observeElementHeight,
    revealWhenNear,
    targetBudgetForScroll,
  } from "../utils/render-budget.js";

  const { grouping, activity } = getStores();
  import CheckIcon from "@lucide/svelte/icons/check";
  import ChevronDownIcon from "@lucide/svelte/icons/chevron-down";
  import ChevronRightIcon from "@lucide/svelte/icons/chevron-right";
  import { repositoryKeyFromWire, type RepositoryKey } from "../api/repository-key.js";

  interface Props {
    viewport?: HTMLDivElement | undefined;
    mountedCount?: number;
    totalEntryCount?: number;
    /** Rows to build at once when returning to a saved scroll position. */
    restoreCount?: number;
    children?: Snippet;
    items: ActivityItem[];
    itemActivity?: ActivitySubject[];
    workspaceActivity?: WorkspaceActivitySubject[];
    onSelectItem: ((item: ActivityItem) => void) | undefined;
    onSelectBranchCommit?: ((item: ActivityItem) => void) | undefined;
    compact?: boolean;
    selectedItem?: SelectedActivityRef | null;
    selectedBranchCommit?: SelectedBranchCommitRef | null;
    emptyText?: { title: string; description?: string };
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
    viewport = $bindable(),
    mountedCount = $bindable(0),
    totalEntryCount = $bindable(0),
    restoreCount = 0,
    children,
    items,
    itemActivity = [],
    workspaceActivity = [],
    onSelectItem,
    onSelectBranchCommit,
    compact = false,
    selectedItem = null,
    selectedBranchCommit = null,
    emptyText = { title: "No activity found" },
  }: Props = $props();

  interface ItemGroup {
    kind: "item";
    itemType: string;
    itemNumber: number;
    itemTitle: string;
    itemUrl: string;
    itemState: string;
    branchName: string;
    provider: string;
    repoOwner: string;
    repoName: string;
    repoPath: string;
    platformHost: string;
    latestTime: string;
    itemAuthor: string;
    workspace: ActivityItem["workspace"];
    repo: ActivityItem["repo"];
    workspaceActivityAt?: string;
    loadable: boolean;
    events: ActivityItem[];
    displayEvents: ReturnType<typeof collapseActivityRuns>;
  }

  interface ItemEntry {
    kind: "item";
    group: ItemGroup;
  }

  interface BranchEntry {
    kind: "branch";
    row: ActivityRow;
    provider: string;
    repositoryKey?: RepositoryKey | undefined;
    repoPrivate: boolean | undefined;
    repoOwner: string;
    repoName: string;
    repoPath: string;
    platformHost: string;
    latestTime: string;
    eventCount: number;
  }

  type ThreadedEntry = ItemEntry | BranchEntry;

  interface RepoGroup {
    key: string;
    repo: string;
    itemCount: number;
    eventCount: number;
    latestTime: string;
    items: ThreadedEntry[];
  }

  const repoLabelFormatter = $derived.by(() =>
    createRepoLabelFormatter(
      [
        ...items.map(activityRepoIdentity),
        ...itemActivity.map(activitySubjectRepoIdentity),
        ...workspaceActivity.map(workspaceRepoIdentity),
      ],
      { showOrgNames: !grouping.getHideOrgName() },
    ),
  );

  const grouped = $derived.by(() => {
    const byRepo = grouping.getGroupByRepo();

    // Phase 1: group events by item, using a composite key that
    // includes repo to prevent cross-repo collisions.
    const itemMap = new Map<string, ActivityItem[]>();
    const branchItems: ActivityItem[] = [];

    for (const item of items) {
      if (isDefaultBranchActivity(item)) {
        branchItems.push(item);
        continue;
      }

      const itemKey = activityItemKey({
        provider: item.repo?.provider ?? "",
        platformHost: item.platform_host ?? "",
        repositoryKey: repositoryKeyFromWire(item.repo),
        owner: item.repo_owner,
        name: item.repo_name,
        itemType: item.item_type,
        itemNumber: item.item_number,
      });

      let events = itemMap.get(itemKey);
      if (!events) {
        events = [];
        itemMap.set(itemKey, events);
      }
      events.push(item);
    }

    // Phase 2: build threaded entries from item groups and branch rows.
    const itemGroups = new Map<string, ItemGroup>();

    for (const [itemKey, events] of itemMap) {
      events.sort((a, b) => parseAPITimestamp(b.created_at).getTime() - parseAPITimestamp(a.created_at).getTime());

      const first = events[0]!;
      if (!first.repo) {
        throw new Error("activity group missing provider repo identity");
      }
      const branch = first.branch_name || "default branch";
      itemGroups.set(itemKey, {
        kind: "item",
        itemType: first.item_type,
        itemNumber: first.item_number,
        itemTitle: first.item_title,
        itemUrl: first.activity_url || first.item_url,
        itemState: first.item_state,
        branchName: branch,
        provider: first.repo.provider,
        repoOwner: first.repo.owner,
        repoName: first.repo.name,
        repoPath: first.repo.repo_path,
        platformHost: first.repo.platform_host,
        latestTime: latestActivityAt(first.created_at, first.item_last_activity_at),
        itemAuthor: itemAuthor(first),
        workspace: first.workspace,
        repo: first.repo,
        loadable: true,
        events,
        displayEvents: collapseActivityRuns(events, {
          rollUpCommits: activity.getRollUpCommits(),
        }),
      });
    }

    for (const subject of itemActivity) {
      const itemKey = activityItemKey({
        provider: subject.repo.provider,
        platformHost: subject.repo.platform_host,
        repositoryKey: repositoryKeyFromWire(subject.repo),
        owner: subject.repo.owner,
        name: subject.repo.name,
        repoPath: subject.repo.repo_path,
        itemType: subject.item_type,
        itemNumber: subject.item_number,
      });
      const existing = itemGroups.get(itemKey);
      if (existing) {
        existing.loadable = true;
        existing.itemTitle = subject.item_title;
        existing.itemUrl = subject.item_url;
        existing.itemState = subject.item_state;
        existing.itemAuthor = subject.item_author || existing.itemAuthor;
        existing.workspace = subject.workspace ?? existing.workspace;
        existing.repo = subject.repo;
        existing.provider = subject.repo.provider;
        existing.platformHost = subject.repo.platform_host;
        existing.repoOwner = subject.repo.owner;
        existing.repoName = subject.repo.name;
        existing.repoPath = subject.repo.repo_path;
        if (parseAPITimestamp(subject.activity_at).getTime() > parseAPITimestamp(existing.latestTime).getTime()) {
          existing.latestTime = subject.activity_at;
        }
        continue;
      }
      itemGroups.set(itemKey, {
        kind: "item",
        itemType: subject.item_type,
        itemNumber: subject.item_number,
        itemTitle: subject.item_title,
        itemUrl: subject.item_url,
        itemState: subject.item_state,
        branchName: "",
        provider: subject.repo.provider,
        repoOwner: subject.repo.owner,
        repoName: subject.repo.name,
        repoPath: subject.repo.repo_path,
        platformHost: subject.repo.platform_host,
        latestTime: subject.activity_at,
        itemAuthor: subject.item_author ?? "",
        workspace: subject.workspace,
        repo: subject.repo,
        loadable: true,
        events: [],
        displayEvents: [],
      });
    }

    for (const subject of workspaceActivity) {
      const itemKey = activityItemKey({
        provider: subject.repo.provider,
        platformHost: subject.repo.platform_host,
        repositoryKey: repositoryKeyFromWire(subject.repo),
        owner: subject.repo.owner,
        name: subject.repo.name,
        repoPath: subject.repo.repo_path,
        itemType: subject.item_type,
        itemNumber: subject.item_number,
      });
      const existing = itemGroups.get(itemKey);
      if (existing) {
        if (parseAPITimestamp(subject.activity_at).getTime() > parseAPITimestamp(existing.latestTime).getTime()) {
          existing.latestTime = subject.activity_at;
        }
        existing.itemTitle ||= subject.item_title;
        existing.itemUrl ||= subject.item_url;
        existing.itemState ||= subject.item_state;
        existing.itemAuthor ||= subject.item_author ?? "";
        existing.workspace ??= subject.workspace;
        existing.workspaceActivityAt = subject.activity_at;
        continue;
      }
      itemGroups.set(itemKey, {
        kind: "item",
        itemType: subject.item_type,
        itemNumber: subject.item_number,
        itemTitle: subject.item_title,
        itemUrl: subject.item_url,
        itemState: subject.item_state,
        branchName: "",
        provider: subject.repo.provider,
        repoOwner: subject.repo.owner,
        repoName: subject.repo.name,
        repoPath: subject.repo.repo_path,
        platformHost: subject.repo.platform_host,
        latestTime: subject.activity_at,
        itemAuthor: subject.item_author ?? "",
        workspace: subject.workspace,
        repo: subject.repo,
        loadable: false,
        workspaceActivityAt: subject.activity_at,
        events: [],
        displayEvents: [],
      });
    }

    const threadedEntries: ThreadedEntry[] = [...itemGroups.values()].map((group) => ({
      kind: "item",
      group,
    }));

    for (const item of branchItems) {
      threadedEntries.push(branchEntryFromRow(item));
    }

    threadedEntries.sort(
      (a, b) => parseAPITimestamp(entryLatestTime(b)).getTime() - parseAPITimestamp(entryLatestTime(a)).getTime(),
    );

    const allEntries = activity.getRollUpCommits() ? collapseTopLevelBranchRuns(threadedEntries) : threadedEntries;

    if (!byRepo) {
      if (allEntries.length === 0) return [];
      return [
        {
          key: "",
          repo: "",
          itemCount: allEntries.length,
          eventCount: allEntries.reduce((n, entry) => n + entryEventCount(entry), 0),
          latestTime: entryLatestTime(allEntries[0]!),
          items: allEntries,
        },
      ];
    }

    // Grouped: bucket threaded entries by repo.
    const repoMap = new Map<string, ThreadedEntry[]>();
    const repoLabels = new Map<string, string>();
    for (const entry of allEntries) {
      const repoKey = activityRepoKey(entryRepoIdentity(entry));
      repoLabels.set(repoKey, repoLabel(entryRepoIdentity(entry)));
      let bucket = repoMap.get(repoKey);
      if (!bucket) {
        bucket = [];
        repoMap.set(repoKey, bucket);
      }
      bucket.push(entry);
    }

    const repoGroups: RepoGroup[] = [];
    for (const [repoKey, entries] of repoMap) {
      repoGroups.push({
        key: repoKey,
        repo: repoLabels.get(repoKey) ?? "",
        itemCount: entries.length,
        eventCount: entries.reduce((n, entry) => n + entryEventCount(entry), 0),
        latestTime: entryLatestTime(entries[0]!),
        items: entries,
      });
    }

    repoGroups.sort((a, b) => parseAPITimestamp(b.latestTime).getTime() - parseAPITimestamp(a.latestTime).getTime());

    return repoGroups;
  });

  const entryCount = $derived(grouped.reduce((count, group) => count + group.items.length, 0));
  const selectedIndex = $derived.by(() => {
    if (!selectedItem && !selectedBranchCommit) return -1;
    return grouped
      .flatMap((group) => group.items)
      .findIndex((entry) =>
        entry.kind === "item" ? isSelectedItemGroup(entry.group) : isSelectedBranchRow(entry.row),
      );
  });
  // Build rows only as the user scrolls: thousands of them block the main
  // thread for seconds. The budget resets with the range, filters, and repository.
  let renderBudget = $derived.by(() => {
    void activity.getActivityScopeKey();
    return INITIAL_RENDER_BUDGET;
  });
  const mountBudget = $derived(Math.max(effectiveRenderBudget(renderBudget, selectedIndex), restoreCount));
  // Keep rows built for a selection or restore once it changes or closes. While
  // loading, the rows shown may belong to the previous scope, so none are kept.
  $effect.pre(() => {
    if (!activity.isActivityLoading() && mountBudget > untrack(() => renderBudget)) {
      renderBudget = mountBudget;
    }
    totalEntryCount = entryCount;
    mountedCount = Math.min(mountBudget, entryCount);
  });
  const visibleGrouped = $derived.by(() => {
    let remaining = mountBudget;
    const visible: RepoGroup[] = [];
    for (const group of grouped) {
      if (remaining <= 0) break;
      const items = group.items.slice(0, remaining);
      if (items.length > 0) visible.push({ ...group, items });
      remaining -= items.length;
    }
    return visible;
  });

  const DEFAULT_ROW_HEIGHT_PX = 34;
  const DEFAULT_EVENT_HEIGHT_PX = 26;
  const DEFAULT_HEADER_HEIGHT_PX = 30;
  let measuredRowHeight = $state(DEFAULT_ROW_HEIGHT_PX);
  let measuredEventHeight = $state(DEFAULT_EVENT_HEIGHT_PX);
  let measuredHeaderHeight = $state(DEFAULT_HEADER_HEIGHT_PX);
  const unmountedStats = $derived.by(() => {
    let remaining = mountBudget;
    let entries = 0;
    let events = 0;
    let groups = 0;
    for (const group of grouped) {
      if (remaining >= group.items.length) {
        remaining -= group.items.length;
        continue;
      }
      if (remaining === 0) groups++;
      for (let i = remaining; i < group.items.length; i++) {
        entries++;
        const entry = group.items[i]!;
        if (
          entry.kind === "item" &&
          entry.group.displayEvents.length > 0 &&
          activity.isThreadItemExpanded(itemKeyOf(entry.group))
        ) {
          events += entry.group.displayEvents.length;
        }
      }
      remaining = 0;
    }
    return { entries, events, groups };
  });
  const unmountedSpacerHeight = $derived(
    Math.round(
      unmountedStats.entries * measuredRowHeight +
        unmountedStats.events * measuredEventHeight +
        (grouping.getGroupByRepo() ? unmountedStats.groups * measuredHeaderHeight : 0),
    ),
  );

  const hasMountedEvents = $derived.by(() => {
    for (const group of visibleGrouped) {
      for (const entry of group.items) {
        if (
          entry.kind === "item" &&
          entry.group.displayEvents.length > 0 &&
          activity.isThreadItemExpanded(itemKeyOf(entry.group))
        ) {
          return true;
        }
      }
    }
    return false;
  });

  $effect(() => {
    void [compact, mountedCount, hasMountedEvents, grouping.getGroupByRepo()];
    if (!viewport || mountedCount === 0) return;
    const stopRow = observeElementHeight(viewport, ".item-row", DEFAULT_ROW_HEIGHT_PX, (next) => {
      if (next !== untrack(() => measuredRowHeight)) measuredRowHeight = next;
    });
    const stopEvent = observeElementHeight(viewport, ".event-row", DEFAULT_EVENT_HEIGHT_PX, (next) => {
      if (next !== untrack(() => measuredEventHeight)) measuredEventHeight = next;
    });
    const stopHeader = observeElementHeight(viewport, ".repo-header", DEFAULT_HEADER_HEIGHT_PX, (next) => {
      if (next !== untrack(() => measuredHeaderHeight)) measuredHeaderHeight = next;
    });
    return () => {
      stopRow?.();
      stopEvent?.();
      stopHeader?.();
    };
  });

  function revealMoreRows(): void {
    renderBudget = targetBudgetForScroll({
      viewport,
      currentBudget: mountBudget,
      unmountedRows: unmountedStats.entries,
      spacerHeightPx: unmountedSpacerHeight,
      step: RENDER_BUDGET_STEP,
    });
  }

  function branchEntryFromRow(row: ActivityRow): BranchEntry {
    const item = branchRowRepresentative(row);
    if (!item.repo) {
      throw new Error("branch activity row missing provider repo identity");
    }
    return {
      kind: "branch",
      row,
      provider: item.repo.provider,
      repositoryKey: repositoryKeyFromWire(item.repo),
      repoPrivate: item.repo.private,
      repoOwner: item.repo.owner,
      repoName: item.repo.name,
      repoPath: item.repo.repo_path,
      platformHost: item.repo.platform_host,
      latestTime: isCollapsedActivityRow(row) ? row.latest : row.created_at,
      eventCount: isCollapsedActivityRow(row) ? row.count : 1,
    };
  }

  function collapseTopLevelBranchRuns(entries: ThreadedEntry[]): ThreadedEntry[] {
    const result: ThreadedEntry[] = [];
    let i = 0;
    while (i < entries.length) {
      const entry = entries[i]!;
      if (entry.kind !== "branch") {
        result.push(entry);
        i++;
        continue;
      }

      const branchItems: ActivityItem[] = [];
      let j = i;
      while (j < entries.length) {
        const branchEntry = entries[j]!;
        if (branchEntry.kind !== "branch") break;
        branchItems.push(branchRowRepresentative(branchEntry.row));
        j++;
      }
      for (const row of collapseActivityRuns(branchItems, {
        rollUpCommits: activity.getRollUpCommits(),
      })) {
        result.push(branchEntryFromRow(row));
      }
      i = j;
    }
    return result;
  }

  function entryLatestTime(entry: ThreadedEntry): string {
    return entry.kind === "item" ? entry.group.latestTime : entry.latestTime;
  }

  function entryEventCount(entry: ThreadedEntry): number {
    return entry.kind === "item" ? entry.group.events.length : entry.eventCount;
  }

  function entryProvider(entry: ThreadedEntry): string {
    return entry.kind === "item" ? entry.group.provider : entry.provider;
  }

  function entryPlatformHost(entry: ThreadedEntry): string {
    return entry.kind === "item" ? entry.group.platformHost : entry.platformHost;
  }

  function entryRepoOwner(entry: ThreadedEntry): string {
    return entry.kind === "item" ? entry.group.repoOwner : entry.repoOwner;
  }

  function entryRepoName(entry: ThreadedEntry): string {
    return entry.kind === "item" ? entry.group.repoName : entry.repoName;
  }

  function itemKeyOf(g: ItemGroup): string {
    return activityItemKey({
      provider: g.provider,
      platformHost: g.platformHost,
      repositoryKey: repositoryKeyFromWire(g.repo),
      owner: g.repoOwner,
      name: g.repoName,
      itemType: g.itemType,
      itemNumber: g.itemNumber,
    });
  }

  function entryKeyOf(entry: ThreadedEntry): string {
    if (entry.kind === "item") return itemKeyOf(entry.group);
    if (isCollapsedActivityRow(entry.row)) return entry.row.id;
    return `${activityRepoKey({
      provider: entry.provider,
      platformHost: entry.platformHost,
      repositoryKey: entry.repositoryKey,
      owner: entry.repoOwner,
      name: entry.repoName,
    })}:branch-activity:${entry.row.id}`;
  }

  function eventLabel(type: string): string {
    switch (type) {
      case "new_pr":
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
      default:
        return type;
    }
  }

  // Notification rows carry their reason in body_preview; everything
  // else labels purely by activity type.
  function eventRowLabel(row: ActivityItem): string {
    if (row.activity_type === "notification") {
      return notificationReasonLabel(row.body_preview);
    }
    return eventLabel(row.activity_type);
  }

  function isUnreadNotification(row: ActivityItem): boolean {
    return row.activity_type === "notification" && row.item_state === "unread";
  }

  function handleMarkSeen(e: Event, row: ActivityItem): void {
    e.stopPropagation();
    activity.markNotificationSeen(row);
  }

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

  function handleItemClick(group: ItemGroup): void {
    if (group.events.length > 0) {
      // Route through handleEventClick so a top-level notification group
      // whose subject has no in-app detail (release, discussion,
      // item_number 0) follows its provider URL instead of opening an
      // invalid #0 detail drawer, matching the expanded event rows.
      handleEventClick(group.events[0]!);
      return;
    }
    onSelectItem?.(subjectSelectionItem(group));
  }

  function subjectSelectionItem(group: ItemGroup): ActivityItem {
    const id = `workspace:${itemKeyOf(group)}`;
    return {
      id,
      cursor: id,
      activity_type: "workspace",
      author: group.itemAuthor,
      body_preview: "",
      created_at: group.latestTime,
      item_number: group.itemNumber,
      item_state: group.itemState,
      item_title: group.itemTitle,
      item_type: group.itemType,
      item_url: group.itemUrl,
      platform_host: group.platformHost,
      repo_owner: group.repoOwner,
      repo_name: group.repoName,
      repo: group.repo,
      ...(group.workspace ? { workspace: group.workspace } : {}),
    };
  }

  function handleBranchRowClick(row: ActivityRow): void {
    const item = branchRowRepresentative(row);
    if (isDefaultBranchCommitActivity(item)) {
      onSelectBranchCommit?.(item);
      return;
    }
    handleEventClick(item);
  }

  function handleEventClick(event: ActivityItem): void {
    if (isDefaultBranchActivity(event)) {
      if (isDefaultBranchCommitActivity(event)) {
        onSelectBranchCommit?.(event);
      } else if (event.activity_url) {
        window.open(event.activity_url, "_blank", "noopener");
      }
      return;
    }
    // Notifications without a tracked PR/issue subject (releases,
    // discussions, item_number 0) have no in-app detail; follow their
    // web URL instead of opening a #0 detail drawer.
    if (event.activity_type === "notification" && !opensInDetailPane(event)) {
      const url = event.activity_url || event.item_url;
      if (url) window.open(url, "_blank", "noopener");
      return;
    }
    onSelectItem?.(event);
  }

  const keyboardRows = $derived.by(() => {
    const rows: ActivityKeyboardRow[] = [];
    for (const entry of grouped.flatMap((group) => group.items)) {
      if (entry.kind === "branch") {
        if (!isKeyboardActivityItem(branchRowRepresentative(entry.row))) continue;
        rows.push({
          key: entryKeyOf(entry),
          selected: isSelectedBranchRow(entry.row),
          open: () => handleBranchRowClick(entry.row),
        });
        continue;
      }
      const { group } = entry;
      if (!opensInDetailPane({ item_type: group.itemType, item_number: group.itemNumber })) continue;
      rows.push({ key: entryKeyOf(entry), selected: isSelectedItemGroup(group), open: () => handleItemClick(group) });
    }
    return rows;
  });

  export function getKeyboardRows(): ActivityKeyboardRow[] {
    return keyboardRows;
  }

  function isSelectedItemGroup(group: ItemGroup): boolean {
    return (
      selectedItem?.itemType === group.itemType &&
      selectedItem.owner === group.repoOwner &&
      selectedItem.name === group.repoName &&
      selectedItem.number === group.itemNumber &&
      (!selectedItem.provider || selectedItem.provider === group.provider) &&
      (!selectedItem.repoPath || selectedItem.repoPath === group.repoPath) &&
      (!selectedItem.platformHost || group.platformHost === selectedItem.platformHost)
    );
  }

  function isSelectedBranchRow(row: ActivityRow): boolean {
    const selected = selectedBranchCommit;
    if (!selected) return false;
    const item = branchRowRepresentative(row);
    if (!isDefaultBranchCommitActivity(item)) return false;
    return (
      selected.commitSha === item.commit_sha &&
      selected.owner === item.repo_owner &&
      selected.name === item.repo_name &&
      (!selected.provider || selected.provider === item.repo?.provider) &&
      (!selected.repoPath || selected.repoPath === item.repo?.repo_path) &&
      (!selected.platformHost || selected.platformHost === item.platform_host)
    );
  }

  // Attribute the thread to its PR/issue author once that identity is known.
  function itemAuthor(event: ActivityItem): string {
    return event.item_author ?? "";
  }

  function activityRepoIdentity(item: ActivityItem): RepoLabelIdentity {
    return {
      provider: item.repo?.provider ?? "",
      platformHost: item.repo?.platform_host ?? item.platform_host,
      repositoryKey: repositoryKeyFromWire(item.repo),
      owner: item.repo?.owner ?? item.repo_owner,
      name: item.repo?.name ?? item.repo_name,
      repoPath: item.repo?.repo_path,
    };
  }

  function workspaceRepoIdentity(subject: WorkspaceActivitySubject): RepoLabelIdentity {
    return {
      provider: subject.repo.provider,
      platformHost: subject.repo.platform_host,
      repositoryKey: repositoryKeyFromWire(subject.repo),
      owner: subject.repo.owner,
      name: subject.repo.name,
      repoPath: subject.repo.repo_path,
    };
  }

  function activitySubjectRepoIdentity(subject: ActivitySubject): RepoLabelIdentity {
    return {
      provider: subject.repo.provider,
      platformHost: subject.repo.platform_host,
      repositoryKey: repositoryKeyFromWire(subject.repo),
      owner: subject.repo.owner,
      name: subject.repo.name,
      repoPath: subject.repo.repo_path,
    };
  }

  function entryRepoPrivate(entry: ThreadedEntry): boolean | undefined {
    return entry.kind === "item" ? entry.group.repo.private : entry.repoPrivate;
  }

  function entryRepoIdentity(entry: ThreadedEntry): RepoLabelIdentity {
    return {
      provider: entry.kind === "item" ? entry.group.provider : entry.provider,
      platformHost: entryPlatformHost(entry),
      repositoryKey: entry.kind === "item" ? repositoryKeyFromWire(entry.group.repo) : entry.repositoryKey,
      owner: entryRepoOwner(entry),
      name: entryRepoName(entry),
      repoPath: entryRepoPath(entry),
    };
  }

  function entryRepoPath(entry: ThreadedEntry): string {
    return entry.kind === "item" ? entry.group.repoPath : entry.repoPath;
  }

  function repoLabel(repo: RepoLabelIdentity): string {
    return repoLabelFormatter.format(repo);
  }

  function branchRowAuthor(row: ActivityRow): string {
    return isCollapsedActivityRow(row) ? row.author : activityAuthor(row);
  }

  function eventSummary(event: ActivityItem): string {
    if (!isDefaultBranchActivity(event)) return "";
    if (isDefaultBranchForcePushActivity(event)) {
      const before = shortSha(event.before_sha);
      const after = shortSha(event.after_sha);
      return before && after ? `${before} -> ${after}` : event.body_preview;
    }
    return event.body_preview || shortSha(event.commit_sha);
  }

  function branchName(item: ActivityItem): string {
    return item.branch_name || "default branch";
  }

  function branchRowRepresentative(row: ActivityRow): ActivityItem {
    return isCollapsedActivityRow(row) ? row.representative : row;
  }

  function branchRowTitle(row: ActivityRow): string {
    if (isCollapsedActivityRow(row)) return collapsedRunLabel(row);
    return eventSummary(row) || eventLabel(row.activity_type);
  }

  function collapsedRunLabel(row: { count: number; representative: ActivityItem }): string {
    const noun = collapsedRunNoun(row.representative.activity_type);
    return `${row.count} ${noun}`;
  }

  function collapsedRunNoun(type: string): string {
    switch (type) {
      case "commit":
      case "default_branch_commit":
        return "commits";
      case "comment":
        return "comments";
      case "review":
        return "reviews";
      default:
        return type;
    }
  }

  function rowLinkUrl(item: ActivityItem): string {
    return item.activity_url || item.item_url;
  }
</script>

<ScrollBox label="Threaded activity" class="threaded-scrollbox" bind:viewport>
  <div
    class="threaded-view"
    class:threaded-view--compact={compact}
    class:threaded-view--grouped={grouping.getGroupByRepo()}
    style:grid-template-columns={itemTableColumns({
      leading: ["var(--threaded-col-caret)", "fit-content(120px)"],
      repo: !grouping.getGroupByRepo(),
      titleMin: "min(9rem, 40%)",
    })}
    aria-label="Activity items"
  >
    <ItemTableHeaders
      class="activity-column-headers"
      leading={[
        { label: "", class: "cell--caret" },
        { label: "Type", class: "cell--type" },
      ]}
      repo={!grouping.getGroupByRepo()}
    />

    {#each visibleGrouped as repoGroup (repoGroup.key)}
      <div class="repo-section">
        {#if grouping.getGroupByRepo()}
          {@const firstEntry = repoGroup.items[0]}
          <div class="repo-header">
            <span class="repo-name">
              {repoGroup.repo}<RepoPrivateIcon isPrivate={firstEntry ? entryRepoPrivate(firstEntry) : undefined} />
            </span>
            <span class="repo-stats">{repoGroup.itemCount} items, {repoGroup.eventCount} events</span>
          </div>
        {/if}

        {#each repoGroup.items as entry (entryKeyOf(entry))}
          {#if entry.kind === "branch"}
            {@const row = entry.row}
            {@const item = branchRowRepresentative(row)}
            <!-- svelte-ignore a11y_click_events_have_key_events -->
            <!-- svelte-ignore a11y_no_static_element_interactions -->
            <div
              class="item-row branch-activity-row"
              data-activity-key={entryKeyOf(entry)}
              class:selected={isSelectedBranchRow(row)}
              onclick={() => handleBranchRowClick(row)}
            >
              <span class="thread-caret-spacer cell cell--caret" aria-hidden="true"></span>
              <span class="branch-event-type cell cell--type {eventClass(item.activity_type)}">
                {isDefaultBranchCommitActivity(item) ? "Commit" : eventLabel(item.activity_type)}
              </span>
              <ItemTableCells
                repo={
                  grouping.getGroupByRepo()
                    ? undefined
                    : {
                        label: repoLabel(entryRepoIdentity(entry)),
                        colorKey: repoColorKey(entryRepoIdentity(entry)),
                        isPrivate: entryRepoPrivate(entry),
                      }
                }
                author={branchRowAuthor(row)}
                reference={branchName(item)}
                title={branchRowTitle(row)}
                time={relativeTime(entry.latestTime)}
                linkUrl={rowLinkUrl(item)}
                linkLabel="Open activity in provider"
                linkTitle="Open activity"
              />
            </div>
          {:else}
            {@const itemGroup = entry.group}
            {@const key = itemKeyOf(itemGroup)}
            <!-- svelte-ignore a11y_click_events_have_key_events -->
            <!-- svelte-ignore a11y_no_static_element_interactions -->
            <div
              class="item-row"
              data-activity-key={key}
              class:selected={isSelectedItemGroup(itemGroup)}
              onclick={() => handleItemClick(itemGroup)}
            >
              {#if itemGroup.loadable}
                <button
                  class="thread-caret cell cell--caret"
                  type="button"
                  aria-label={activity.isThreadItemExpanded(key) ? "Collapse item activity" : "Expand item activity"}
                  aria-expanded={activity.isThreadItemExpanded(key)}
                  onclick={(e) => {
                    e.stopPropagation();
                    activity.toggleThreadItem(key);
                  }}
                >
                  {#if activity.isThreadItemExpanded(key)}
                    <ChevronDownIcon size="14" strokeWidth="2" aria-hidden="true" />
                  {:else}
                    <ChevronRightIcon size="14" strokeWidth="2" aria-hidden="true" />
                  {/if}
                </button>
              {:else}
                <span class="thread-caret-spacer cell cell--caret" aria-hidden="true"></span>
              {/if}
              <span class="cell cell--type">
                <ItemKindChip kind={itemGroup.itemType === "pr" ? "pr" : "issue"} />
              </span>
              <ItemTableCells
                repo={
                  grouping.getGroupByRepo()
                    ? undefined
                    : {
                        label: repoLabel(entryRepoIdentity(entry)),
                        colorKey: repoColorKey(entryRepoIdentity(entry)),
                        isPrivate: entryRepoPrivate(entry),
                      }
                }
                author={itemGroup.itemAuthor}
                state={
                  itemGroup.itemState === "merged" || itemGroup.itemState === "closed" ? itemGroup.itemState : undefined
                }
                reference={`#${itemGroup.itemNumber}`}
                workspaceStatus={itemGroup.workspace ? itemGroup.workspace.status : undefined}
                title={itemGroup.itemTitle}
                agentState={itemGroup.workspace?.agent_state}
                time={relativeTime(itemGroup.latestTime)}
                timeTitle={
                  itemGroup.workspaceActivityAt === itemGroup.latestTime ? "Recent workspace activity" : undefined
                }
                linkUrl={itemGroup.itemUrl}
                linkLabel="Open item in provider"
                linkTitle="Open item"
              />
            </div>

            {#if itemGroup.events.length > 0 && activity.isThreadItemExpanded(key)}
              {#each itemGroup.displayEvents as row (row.id)}
                <!-- svelte-ignore a11y_click_events_have_key_events -->
                <!-- svelte-ignore a11y_no_static_element_interactions -->
                {#if isCollapsedActivityRow(row)}
                  <div class="event-row collapsed-event" onclick={() => handleEventClick(row.representative)}>
                    <span class="event-type {eventClass(row.representative.activity_type)}">
                      {collapsedRunLabel(row)}
                    </span>
                    <span class="event-author">{row.author}</span>
                    <span class="event-time">{relativeTime(row.earliest)} - {relativeTime(row.latest)}</span>
                  </div>
                {:else}
                  <div class="event-row" onclick={() => handleEventClick(row)}>
                    <span class="event-type {eventClass(row.activity_type)}">{eventRowLabel(row)}</span>
                    {#if eventSummary(row)}
                      <span class="event-summary">{eventSummary(row)}</span>
                    {/if}
                    <span class="event-author">{activityAuthor(row)}</span>
                    <span class="event-time">{relativeTime(row.created_at)}</span>
                    {#if isUnreadNotification(row)}
                      <button
                        class="event-mark-seen"
                        type="button"
                        aria-label="Mark notification seen"
                        title="Mark seen"
                        onclick={(e) => handleMarkSeen(e, row)}
                      >
                        <CheckIcon size="13" strokeWidth="2" aria-hidden="true" />
                      </button>
                    {/if}
                  </div>
                {/if}
              {/each}
            {/if}
          {/if}
        {/each}
      </div>
    {/each}

    {#if grouped.length === 0}
      <EmptyState align="top" {...emptyText} />
    {/if}
  </div>
  {#if entryCount > mountBudget}
    <!-- Re-created per budget so a sentinel that stays visible fires again.
       Reserves estimated height for unmounted rows so the scrollbar thumb
       stays proportional and never jumps as rows mount. -->
    {#key mountBudget}
      <div
        class="render-sentinel"
        style:height={unmountedSpacerHeight > 0 ? `${unmountedSpacerHeight}px` : undefined}
        aria-hidden="true"
        {@attach revealWhenNear(revealMoreRows)}
      ></div>
    {/key}
  {:else}
    {@render children?.()}
  {/if}
</ScrollBox>

<style>
  /* The threaded view is one grid so every row — column headers, item
   * rows, and event rows alike — shares the same column widths. Each
   * .repo-section is a subgrid that spans 1 / -1 (see its rule below),
   * so its rows inherit the view's tracks while the section's box
   * still bounds its sticky repo header. The tracks come from
   * itemTableColumns, the grid the pull request table shares. */
  .threaded-view {
    padding: 0 16px;
    --threaded-col-caret: 18px;
    display: grid;
    column-gap: 6px;
    align-content: start;
  }

  /* The empty state is a direct grid child; without a spanning rule it
     would sit in the first (caret) column instead of the full width. */
  .threaded-view > :global(.kit-empty-state) {
    grid-column: 1 / -1;
  }

  .threaded-view--compact {
    --threaded-col-caret: 30px;
    --item-table-repo-max: 140px;
    --item-table-author-max: 96px;
  }

  /* Sections are subgrids of the view so all sections share one column
   * track set (so the column headers' widths line up with every section),
   * and each section is a real box so its sticky repo header is bounded
   * by section contents instead of competing with other sections' sticky
   * headers for the same top: 26px slot. */
  .repo-section {
    display: grid;
    grid-template-columns: subgrid;
    grid-column: 1 / -1;
  }

  .repo-header {
    grid-column: 1 / -1;
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 8px 0 4px;
    margin-top: 4px;
    position: sticky;
    top: 26px;
    background: var(--bg-primary);
    z-index: 1;
    border-bottom: 1px solid var(--border-default);
  }

  .repo-name {
    font-size: var(--font-size-sm);
    font-weight: 600;
    color: var(--text-primary);
  }

  .repo-stats {
    font-size: var(--font-size-2xs);
    color: var(--text-muted);
  }

  .item-row {
    display: grid;
    grid-template-columns: subgrid;
    grid-column: 1 / -1;
    align-items: center;
    padding: 5px 0;
    cursor: pointer;
    border-bottom: 1px solid var(--border-muted);
    transition: background 0.1s;
    /* Clears the sticky column and repository headers when stepped to from below. */
    scroll-margin-top: 60px;
  }

  .item-row:hover {
    background: var(--bg-surface-hover);
  }

  .item-row.selected {
    background: color-mix(in srgb, var(--accent-blue) 10%, transparent);
    border-start-start-radius: 0;
    border-end-start-radius: 0;
    box-shadow: inset 3px 0 0 var(--accent-blue);
  }

  .cell {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .cell--caret,
  .thread-caret {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 18px;
    height: 18px;
    flex-shrink: 0;
    overflow: visible;
  }

  .thread-caret {
    box-sizing: border-box;
    appearance: none;
    border: 0;
    padding: 0;
    color: var(--text-muted);
    background: none;
    border-radius: var(--radius-sm);
    transition:
      color 0.1s,
      background 0.1s;
  }

  .thread-caret:hover {
    color: var(--text-primary);
    background: var(--bg-surface-hover);
  }

  .thread-caret:focus-visible {
    outline: 2px solid var(--accent-blue);
    outline-offset: 1px;
  }

  .cell--type {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    overflow: visible;
  }

  .event-row {
    grid-column: 1 / -1;
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 3px 0 3px 48px;
    cursor: pointer;
    border-bottom: 1px solid var(--border-muted);
    border-start-start-radius: 0;
    border-end-start-radius: 0;
    border-left: 2px solid var(--border-muted);
    margin-left: 24px;
    transition: background 0.1s;
  }

  .event-row:hover {
    background: var(--bg-surface-hover);
  }

  .collapsed-event {
    background: var(--bg-inset);
  }

  .event-type {
    font-size: var(--font-size-xs);
    font-weight: 500;
    flex-shrink: 0;
    color: var(--text-secondary);
  }

  .event-type.evt-comment {
    color: var(--accent-amber);
  }
  .event-type.evt-review {
    color: var(--accent-green);
  }
  .event-type.evt-commit {
    color: var(--accent-teal);
  }
  .event-type.evt-force-push {
    color: var(--accent-red);
  }
  .event-type.evt-notification {
    color: var(--accent-blue);
  }

  .branch-event-type {
    font-size: var(--font-size-xs);
    font-weight: 500;
    flex-shrink: 0;
    color: var(--text-secondary);
  }

  .branch-event-type.evt-commit {
    color: var(--accent-teal);
  }
  .branch-event-type.evt-force-push {
    color: var(--accent-red);
  }

  .event-author {
    font-size: var(--font-size-xs);
    color: var(--text-secondary);
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .event-summary {
    min-width: 0;
    overflow: hidden;
    color: var(--text-primary);
    font-size: var(--font-size-xs);
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .event-time {
    font-size: var(--font-size-xs);
    color: var(--text-muted);
    margin-left: auto;
    flex-shrink: 0;
  }

  .event-mark-seen {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex-shrink: 0;
    padding: 2px;
    border: none;
    border-radius: 4px;
    background: transparent;
    color: var(--text-muted);
    cursor: pointer;
  }

  .event-mark-seen:hover {
    background: var(--bg-hover, rgba(127, 127, 127, 0.15));
    color: var(--accent-blue);
  }

  .render-sentinel {
    min-height: 1px;
    overflow-anchor: none;
  }

  :global(.threaded-scrollbox) {
    container-type: inline-size;
  }

  .threaded-view--compact {
    padding: 0;
  }

  .threaded-view--compact .repo-header {
    padding: 6px 10px 4px;
  }

  .threaded-view--compact .item-row {
    padding: 7px 10px;
  }

  .threaded-view--compact .event-row {
    margin-left: 10px;
    padding: 3px 10px 3px 18px;
  }

  /* Below 480px a seven-column row leaves too little room for the title, so each
     row splits into two lines: caret, title, and time on line 1; type, repository,
     author, and external link under it. Keeping the same DOM preserves focus and
     scroll position when resizing across the threshold. */
  @container (max-width: 479px) {
    .threaded-view {
      display: block;
      padding: 0;
    }

    .threaded-view > :global(.item-table-headers) {
      display: none;
    }

    .repo-section {
      display: block;
    }

    /* No sticky column headers above the section heading when stacked. */
    .repo-header {
      top: 0;
      padding: 6px 10px 4px;
    }

    .item-row {
      grid-template-columns:
        20px
        auto
        fit-content(var(--item-table-repo-max, 140px))
        minmax(min(4rem, 30%), 1fr)
        auto;
      column-gap: 6px;
      row-gap: var(--space-1);
      padding: 7px 10px;
    }

    .threaded-view--grouped .item-row {
      grid-template-columns:
        20px
        auto
        minmax(0, 1fr)
        auto;
    }

    .item-row > .cell--caret {
      grid-row: 1;
      grid-column: 1;
    }

    .item-row > :global(.cell--title) {
      grid-row: 1;
      grid-column: 2 / -2;
    }

    .item-row > :global(.cell--time) {
      grid-row: 1;
      grid-column: -2 / -1;
      justify-self: end;
    }

    .item-row > .cell--type {
      grid-row: 2;
      grid-column: 2;
    }

    .item-row > :global(.cell--repo) {
      grid-row: 2;
      grid-column: 3;
    }

    .item-row > :global(.cell--author) {
      grid-row: 2;
      grid-column: -3 / -2;
    }

    .item-row > :global(.cell--link) {
      grid-row: 2;
      grid-column: -2 / -1;
      justify-self: end;
    }

    .event-row {
      margin-left: 10px;
      padding: 3px 10px 3px 18px;
    }
  }
</style>
