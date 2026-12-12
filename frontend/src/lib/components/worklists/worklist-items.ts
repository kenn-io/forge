import { storedText } from "../../utils/stored-text.js";
import { canonicalProvider, resolvedPlatformHost } from "../../api/provider-routes.js";
import { repositoryKeyFromWire, repositoryKeyString, sameRepositoryKey } from "../../api/repository-key.js";
import type { WorklistItem, WorklistItemMark, WorklistSummary } from "../../api/worklists.js";
import type { ListItemTarget } from "../../stores/item-actions.js";
import type { RoutedItemRef, WorklistItemSelection } from "../../routes.js";
import { matchesLabelFilters, type LabelFilters } from "../../utils/label-filter.js";
import type { RepoLabelIdentity } from "../../utils/repo-label.js";
import { parseRepoFilterSelection, providerQualifiedRepoFilterValue } from "../../utils/repo-filter-values.js";
import { matchesFilterSections, pullMatchesAttribute, type PullAttributeFilter } from "../../utils/pull-attributes.js";
import {
  isEmptySearchQuery,
  matchesSearchQuery,
  parseSearchQuery,
  type SearchQuery,
  type SearchTeamRosterLookup,
} from "../../utils/search-query.js";

export interface WorklistChangeMarker {
  readonly label: string;
  readonly tone: "muted" | "info";
}

const TERMINAL_STATES = new Set(["merged", "closed"]);

function ciWord(status: string | undefined): string {
  const normalized = (status ?? "").trim().toLowerCase();
  if (normalized === "success" || normalized === "passed") return "passing";
  if (normalized === "failure" || normalized === "failed" || normalized === "error") return "failing";
  if (normalized === "pending" || normalized === "running" || normalized === "queued") return "running";
  return normalized === "" ? "none" : normalized;
}

function reviewWords(decision: string): string {
  const words = decision.trim().replace(/_/g, " ").toLowerCase();
  return words.charAt(0).toUpperCase() + words.slice(1);
}

export function worklistChangeMarkers(item: WorklistItem): WorklistChangeMarker[] {
  if (item.live === null) return [{ label: "No longer synced", tone: "muted" }];
  const changes = item.changes;
  const markers: WorklistChangeMarker[] = [];
  const stateTo = changes.state_to?.trim().toLowerCase();
  const stateFrom = changes.state_from?.trim().toLowerCase();
  if (item.live.merge_queued) markers.push({ label: "In merge queue", tone: "muted" });
  else if (stateTo === "merged") markers.push({ label: "Merged", tone: "muted" });
  else if (stateTo === "closed") markers.push({ label: "Closed", tone: "muted" });
  else if (stateTo && stateFrom && TERMINAL_STATES.has(stateFrom)) markers.push({ label: "Reopened", tone: "info" });
  if (changes.new_commits) markers.push({ label: "New commits", tone: "info" });
  if (changes.new_comments > 0) {
    markers.push({
      label: `${changes.new_comments} new ${changes.new_comments === 1 ? "comment" : "comments"}`,
      tone: "info",
    });
  }
  if (changes.ci_from !== undefined || changes.ci_to !== undefined) {
    markers.push({ label: `CI ${ciWord(changes.ci_from)} → ${ciWord(changes.ci_to)}`, tone: "info" });
  }
  if (changes.review_to !== undefined || changes.review_from !== undefined) {
    const to = changes.review_to?.trim() ?? "";
    markers.push({ label: to === "" ? "Review cleared" : reviewWords(to), tone: "info" });
  }
  return markers;
}

/**
 * Whether the item is merged, in a merge queue, closed, or no longer synced,
 * whatever its state when the agent wrote it. A queued pull request counts as
 * merged until the queue removes it without merging.
 */
export function worklistItemClosed(item: WorklistItem): boolean {
  return item.live === null || item.live.merge_queued || TERMINAL_STATES.has(item.live.state.trim().toLowerCase());
}

/** Whether the maintainer has nothing left to do: the item is handled or closed. */
export function worklistItemDone(item: WorklistItem): boolean {
  return item.handled_at !== null || worklistItemClosed(item);
}

/** Whether the item changed or is gone since the agent wrote it. */
export function worklistItemNotFresh(item: WorklistItem): boolean {
  return item.freshness !== "fresh";
}

/** Row identity by provider-verified repository identity; owner/name is a mutable route. */
export function worklistItemKey(item: WorklistItem): string {
  const { provider, platform_host } = item.repo;
  const repositoryKey = repositoryKeyFromWire(item.repo);
  const repository = repositoryKey ? repositoryKeyString(repositoryKey) : "";
  return `${item.item_type}:${canonicalProvider(provider)}:${resolvedPlatformHost(provider, platform_host)}:${repository}#${item.number}`;
}

/** Whether a mark names the item, by provider-verified repository identity. */
export function worklistMarkMatchesItem(mark: WorklistItemMark, item: WorklistItem): boolean {
  return (
    mark.item_type === item.item_type &&
    mark.number === item.number &&
    canonicalProvider(mark.repo.provider) === canonicalProvider(item.repo.provider) &&
    resolvedPlatformHost(mark.repo.provider, mark.repo.platform_host) ===
      resolvedPlatformHost(item.repo.provider, item.repo.platform_host) &&
    sameRepositoryKey(repositoryKeyFromWire(mark.repo), repositoryKeyFromWire(item.repo))
  );
}

export function worklistItemSelection(
  item: WorklistItem,
  detailTab: WorklistItemSelection["detailTab"] = "conversation",
): WorklistItemSelection {
  return {
    itemType: item.item_type,
    provider: item.repo.provider,
    platformHost: item.repo.platform_host,
    repositoryKey: repositoryKeyFromWire(item.repo),
    repoPath: item.repo.repo_path,
    owner: item.repo.owner,
    name: item.repo.name,
    number: item.number,
    detailTab: item.item_type === "pr" ? detailTab : "conversation",
  };
}

export function worklistItemMatchesSelection(
  item: WorklistItem,
  selection: WorklistItemSelection | null | undefined,
): boolean {
  if (!selection) return false;
  return (
    item.item_type === selection.itemType &&
    item.number === selection.number &&
    canonicalProvider(item.repo.provider) === canonicalProvider(selection.provider) &&
    resolvedPlatformHost(item.repo.provider, item.repo.platform_host) ===
      resolvedPlatformHost(selection.provider, selection.platformHost) &&
    selection.repositoryKey !== undefined &&
    sameRepositoryKey(repositoryKeyFromWire(item.repo), selection.repositoryKey)
  );
}

/**
 * Whether an item reference, resolved through its current owner/name route,
 * names the item. A reference carries no stable repository identity, so this
 * compares the item's current route.
 */
export function worklistItemMatchesRoute(item: WorklistItem, ref: RoutedItemRef): boolean {
  return (
    item.item_type === ref.itemType &&
    item.number === ref.number &&
    canonicalProvider(item.repo.provider) === canonicalProvider(ref.provider) &&
    resolvedPlatformHost(item.repo.provider, item.repo.platform_host).toLowerCase() ===
      resolvedPlatformHost(ref.provider, ref.platformHost).toLowerCase() &&
    item.repo.repo_path.toLowerCase() === ref.repoPath.toLowerCase()
  );
}

export function worklistItemTarget(item: WorklistItem): ListItemTarget | null {
  if (item.item_type === "pr" && item.pull) return { kind: "pull", item: item.pull };
  if (item.item_type === "issue" && item.issue) return { kind: "issue", item: item.issue };
  return null;
}

export function worklistSections(items: readonly WorklistItem[]): { section: string; items: WorklistItem[] }[] {
  const groups = new Map<string, WorklistItem[]>();
  for (const item of [...items].sort((a, b) => a.position - b.position)) {
    const group = groups.get(item.section);
    if (group) group.push(item);
    else groups.set(item.section, [item]);
  }
  return [...groups].map(([section, sectionItems]) => ({ section, items: sectionItems }));
}

/** Rail row order: the agent's rank grouped by section, or a flat list by score. */
export type WorklistOrder = "agent" | "score";


const ORDER_STORAGE_KEY = "kenn-forge:worklists:order";
let unsavedOrder: WorklistOrder | undefined;

export function readWorklistOrder(): WorklistOrder {
  try {
    return unsavedOrder ?? (storedText(ORDER_STORAGE_KEY).value === "score" ? "score" : "agent");
  } catch {
    return "agent";
  }
}

export function writeWorklistOrder(order: WorklistOrder): void {
  try {
    if (order === "score") {
      unsavedOrder = storedText(ORDER_STORAGE_KEY).set("score") ? undefined : order;
    } else {
      if (!globalThis.localStorage) throw new Error("Storage unavailable");
      globalThis.localStorage.removeItem(ORDER_STORAGE_KEY);
      unsavedOrder = undefined;
    }
  } catch {
    unsavedOrder = order;
  }
}

const NOTES_COLLAPSED_STORAGE_KEY = "kenn-forge:worklists:notes-collapsed";

/** Whether the open item's context strip shows only its header line. */
export function readWorklistNotesCollapsed(): boolean {
  try {
    return storedText(NOTES_COLLAPSED_STORAGE_KEY).value === "1";
  } catch {
    return false;
  }
}

export function writeWorklistNotesCollapsed(collapsed: boolean): void {
  try {
    if (collapsed) storedText(NOTES_COLLAPSED_STORAGE_KEY).set("1");
    else storedText(NOTES_COLLAPSED_STORAGE_KEY).reset();
  } catch {
    // localStorage can be unavailable in restricted browser contexts.
  }
}

/** Highest score first, ties by agent rank, unscored items last. */
export function worklistItemsByScore(items: readonly WorklistItem[]): WorklistItem[] {
  return [...items].sort((a, b) => {
    if (a.score !== b.score) {
      if (a.score === null) return 1;
      if (b.score === null) return -1;
      return b.score - a.score;
    }
    return a.position - b.position;
  });
}

export interface WorklistPickerOption {
  readonly name: string;
  readonly label: string;
  readonly meta: string;
}

/** Worklist picker options, sorted by title so a list is easy to find. */
export function worklistPickerOptions(summaries: readonly WorklistSummary[]): WorklistPickerOption[] {
  return summaries
    .map((summary) => ({
      name: String(summary.id),
      label: summary.title,
      meta: summary.remaining_count === 0 ? "done" : `${summary.remaining_count} left`,
    }))
    .sort((a, b) => a.label.localeCompare(b.label, undefined, { sensitivity: "base", numeric: true }));
}

/** Which rows the rail shows: open items, closed items, or both. */
export type WorklistStateFilter = "open" | "closed" | "all";

const STATE_FILTER_STORAGE_KEY = "kenn-forge:worklists:state";

export function readWorklistStateFilter(): WorklistStateFilter {
  try {
    const stored = storedText(STATE_FILTER_STORAGE_KEY).value;
    return stored === "closed" || stored === "all" ? stored : "open";
  } catch {
    return "open";
  }
}

export function writeWorklistStateFilter(filter: WorklistStateFilter): void {
  try {
    if (filter === "open") storedText(STATE_FILTER_STORAGE_KEY).reset();
    else storedText(STATE_FILTER_STORAGE_KEY).set(filter);
  } catch {
    // localStorage can be unavailable in restricted browser contexts.
  }
}

export function worklistItemsInState(items: readonly WorklistItem[], filter: WorklistStateFilter): WorklistItem[] {
  if (filter === "all") return [...items];
  const closed = filter === "closed";
  return items.filter((item) => worklistItemClosed(item) === closed);
}

/** A rail filter: the PR list's Involves me or Unassigned, their opposites, or a pull request attribute. */
export type WorklistItemFilter = "involves_me" | "not_involves_me" | "unassigned" | "assigned" | PullAttributeFilter;

/** The rail's mutually exclusive filter sections, combined as in the PR list. */
export const WORKLIST_FILTER_SECTIONS: readonly (readonly WorklistItemFilter[])[] = [
  ["involves_me", "not_involves_me"],
  ["unassigned", "assigned"],
  ["draft", "ready"],
  ["approved", "not_approved"],
  ["passed_ci", "failed_ci"],
  ["roborev_clean", "roborev_findings"],
  ["merge_conflicts", "no_merge_conflicts"],
  ["has_workspace", "no_workspace"],
];

/**
 * Whether the item passes the rail filters, combined as in the PR list: every
 * selected filter must match, and mutually exclusive ones match either. Pull
 * request attributes never match an issue.
 */
export function worklistItemMatchesFilters(item: WorklistItem, filters: readonly WorklistItemFilter[]): boolean {
  return matchesFilterSections(WORKLIST_FILTER_SECTIONS, filters, (filter) => {
    if (filter === "involves_me") return item.involves_viewer;
    if (filter === "not_involves_me") return !item.involves_viewer;
    const row = item.pull ?? item.issue;
    // As in the PR and issue lists, an item whose assignees never synced counts as assigned.
    if (filter === "unassigned") return row?.assignees?.length === 0;
    if (filter === "assigned") return row !== null && row.assignees?.length !== 0;
    const hasWorkspace = row?.workspace !== undefined;
    if (filter === "has_workspace") return hasWorkspace;
    if (filter === "no_workspace") return !hasWorkspace;
    if (item.pull === null) return false;
    return pullMatchesAttribute(item.pull, filter);
  });
}

/** The rail's search and filters. They apply to every list until the maintainer changes them. */
export interface WorklistFilters {
  search: string;
  items: WorklistItemFilter[];
  labels: LabelFilters;
  changedOnly: boolean;
}

export function emptyWorklistFilters(): WorklistFilters {
  return { search: "", items: [], labels: new Map(), changedOnly: false };
}

/** The item's repository, for the list's shared repository labels. */
export function worklistRepoIdentity(item: WorklistItem): RepoLabelIdentity {
  return {
    provider: item.repo.provider,
    platformHost: item.repo.platform_host,
    repositoryKey: repositoryKeyFromWire(item.repo),
    owner: item.repo.owner,
    name: item.repo.name,
    repoPath: item.repo.repo_path,
  };
}

/** Items in the header's repository filter; every item when it selects no repository. */
export function worklistItemsInRepos(
  items: readonly WorklistItem[],
  repoFilter: string | undefined,
): readonly WorklistItem[] {
  const selected = new Set(parseRepoFilterSelection(repoFilter));
  if (selected.size === 0) return items;
  return items.filter((item) => {
    const value = providerQualifiedRepoFilterValue({
      provider: item.repo.provider,
      platformHost: item.repo.platform_host,
      repoPath: item.repo.repo_path,
    });
    return value !== null && selected.has(value);
  });
}

export function worklistItemLabels(item: WorklistItem) {
  return (item.pull ?? item.issue)?.labels;
}

/** Items in the state filter that pass the search, item filters, and labels; the changed filter is not applied. */
export function worklistItemsMatching(
  items: readonly WorklistItem[],
  stateFilter: WorklistStateFilter,
  filters: WorklistFilters,
  teamMembers?: SearchTeamRosterLookup,
): WorklistItem[] {
  const query = parseSearchQuery(filters.search);
  const searching = !isEmptySearchQuery(query);
  return worklistItemsInState(items, stateFilter).filter(
    (item) =>
      (!searching || worklistItemMatchesSearch(item, query, teamMembers)) &&
      worklistItemMatchesFilters(item, filters.items) &&
      matchesLabelFilters(worklistItemLabels(item), filters.labels),
  );
}

/**
 * Whether the changed filter narrows the rows. It stays on while a search or
 * state filter leaves no changed rows; only a list with nothing changed at all
 * turns it off.
 */
export function worklistChangedFilterActive(items: readonly WorklistItem[], filters: WorklistFilters): boolean {
  return filters.changedOnly && items.some(worklistItemNotFresh);
}

/**
 * The rail's rows in the stored order, state filter, filters, and header
 * repository filter, as shown with every section expanded. The repository
 * filter applies before grouping, since a section sits where its first shown
 * item ranks, but the changed filter stays on while any item on the list changed.
 */
export function worklistStoredRows(
  items: readonly WorklistItem[],
  filters: WorklistFilters,
  repoFilter: string | undefined,
  teamMembers?: SearchTeamRosterLookup,
): WorklistItem[] {
  const matching = worklistItemsMatching(
    worklistItemsInRepos(items, repoFilter),
    readWorklistStateFilter(),
    filters,
    teamMembers,
  );
  const shown = worklistChangedFilterActive(items, filters) ? matching.filter(worklistItemNotFresh) : matching;
  return readWorklistOrder() === "score"
    ? worklistItemsByScore(shown)
    : worklistSections(shown).flatMap((section) => section.items);
}

/** Whether the item matches a rail search, by its title, repository, number, author, labels, or the agent's words. */
export function worklistItemMatchesSearch(
  item: WorklistItem,
  query: SearchQuery,
  teamMembers?: SearchTeamRosterLookup,
): boolean {
  const row = item.pull ?? item.issue;
  const repository = `${item.repo.owner}/${item.repo.name}`;
  return matchesSearchQuery(
    query,
    [
      item.title,
      repository,
      `${repository}#${item.number}`,
      `#${item.number}`,
      item.section,
      item.note,
      item.caveat,
      row?.Author,
      item.pull?.AuthorDisplayName,
      ...(row?.labels ?? []).map((label) => label.name),
    ],
    teamMembers
      ? {
          target: {
            provider: item.repo.provider,
            platformHost: resolvedPlatformHost(item.repo.provider, item.repo.platform_host),
            author: row?.Author,
          },
          membersFor: teamMembers,
        }
      : undefined,
  );
}
