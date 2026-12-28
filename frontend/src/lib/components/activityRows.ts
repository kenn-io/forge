import type { ActivityItem } from "../api/types.js";
import { repoIdentityKey } from "../utils/repo-label.js";
import type { RepoLabelIdentity } from "../utils/repo-label.js";
import { repositoryKeyFromWire } from "../api/repository-key.js";

export interface CollapsedActivityRun {
  kind: "collapsed";
  id: string;
  author: string;
  count: number;
  earliest: string;
  latest: string;
  representative: ActivityItem;
}

export type ActivityRow = ActivityItem | CollapsedActivityRun;

export interface CollapseActivityRunsOptions {
  rollUpCommits?: boolean;
  rollUpNonCommitActivity?: boolean;
}

export function isCollapsedActivityRow(row: ActivityRow): row is CollapsedActivityRun {
  return "kind" in row && row.kind === "collapsed";
}

export function isDefaultBranchCommitActivity(item: ActivityItem): boolean {
  return item.activity_type === "default_branch_commit";
}

export function isDefaultBranchForcePushActivity(item: ActivityItem): boolean {
  return item.activity_type === "default_branch_force_push";
}

export function isDefaultBranchActivity(item: ActivityItem): boolean {
  return isDefaultBranchCommitActivity(item) || isDefaultBranchForcePushActivity(item);
}

// Resolve the open/closed/merged lifecycle state that the "Hide closed/merged"
// filter should test for a row. Notification rows carry unread/read in
// item_state; their linked PR/issue's lifecycle state rides in subject_state
// (an empty string when the row is unanchored or the subject is unknown), so
// the filter must read subject_state for notifications and fall back to
// item_state only when no subject link is present. Every other row uses
// item_state directly. Allowed values: "open" | "closed" | "merged" | "".
export function activitySubjectState(item: ActivityItem): string {
  if (item.activity_type === "notification") {
    return item.subject_state || item.item_state;
  }
  return item.item_state;
}

// Shared predicate for the "Hide closed/merged" filter so desktop, threaded,
// and mobile activity surfaces all hide the same rows, including notifications
// whose linked PR/issue is closed/merged even when no sibling PR row is loaded.
export function isClosedOrMergedActivity(item: ActivityItem): boolean {
  const state = activitySubjectState(item);
  return state === "merged" || state === "closed";
}

// Rows for other subjects (discussions, releases, CI) have no in-app detail.
export function opensInDetailPane(item: Pick<ActivityItem, "item_type" | "item_number">): boolean {
  return (item.item_type === "pr" || item.item_type === "issue") && item.item_number > 0;
}

/** A feed row the keyboard can open beside the list. */
export interface ActivityKeyboardRow {
  key: string;
  selected: boolean;
  open: () => void;
}

/** The row the keyboard was last on, with its place in case it leaves the list. */
export interface ActivityKeyboardCursor {
  key: string;
  index: number;
}

/** Whether stepping may open the row; the rest leave Forge for the provider's site. */
export function isKeyboardActivityItem(item: ActivityItem): boolean {
  if (isDefaultBranchActivity(item)) return isDefaultBranchCommitActivity(item) && Boolean(item.commit_sha);
  return opensInDetailPane(item);
}

/** The open row, or the cursor's row when nothing listed is open. The flat feed
 *  repeats an item once per event, so the cursor says which repeat is current. */
export function currentActivityRowIndex(
  rows: ActivityKeyboardRow[],
  cursor: ActivityKeyboardCursor | undefined,
): number {
  const at = rows.findIndex((row) => row.key === cursor?.key);
  if (rows[at]?.selected) return at;
  const selectedAt = rows.findIndex((row) => row.selected);
  return selectedAt === -1 ? at : selectedAt;
}

/** The index one step from the current row, passing repeats of the open item, or -1 at the end. */
export function stepActivityRow(
  rows: ActivityKeyboardRow[],
  cursor: ActivityKeyboardCursor | undefined,
  delta: 1 | -1,
): number {
  const at = currentActivityRowIndex(rows, cursor);
  let next = 0;
  if (at !== -1) {
    next = at + delta;
  } else if (cursor) {
    // The current row left the list, as when its item was closed, and the row after it took its place.
    next = Math.min(delta === 1 ? cursor.index : cursor.index - 1, rows.length - 1);
  }
  while (rows[next]?.selected) next += delta;
  return rows[next] ? next : -1;
}

export function shortSha(sha: string | undefined): string {
  return sha ? sha.slice(0, 7) : "";
}

// A notification's reason rides in body_preview from the backend union; turn
// the raw GitHub reason token into a human label. Shared so the desktop,
// threaded, and mobile activity surfaces render the same notification labels
// instead of drifting apart.
export function notificationReasonLabel(reason: string): string {
  switch (reason) {
    case "review_requested":
      return "Review requested";
    case "mention":
      return "Mentioned";
    case "team_mention":
      return "Team mentioned";
    case "assign":
      return "Assigned";
    case "author":
      return "Your thread";
    case "comment":
      return "New comment";
    case "state_change":
      return "State changed";
    case "subscribed":
      return "Subscribed";
    case "ci_activity":
      return "CI activity";
    default:
      return "Notification";
  }
}

function repoKeyForItem(item: ActivityItem): string {
  return activityRepoKey({
    provider: item.repo?.provider ?? "",
    platformHost: item.platform_host ?? item.repo?.platform_host ?? "",
    repositoryKey: repositoryKeyFromWire(item.repo),
    owner: item.repo_owner,
    name: item.repo_name,
  });
}

export function activityAuthor(item: ActivityItem): string {
  return item.commit_author || item.author_name || item.author;
}

function activityRunGroupKey(item: ActivityItem, options: Required<CollapseActivityRunsOptions>): string | null {
  const author = activityAuthor(item);
  if (item.activity_type === "commit") {
    if (!options.rollUpCommits) return null;
    return ["item", item.activity_type, repoKeyForItem(item), item.item_type, item.item_number, author].join("|");
  }

  if (item.activity_type === "comment" || item.activity_type === "review") {
    if (!options.rollUpNonCommitActivity) return null;
    return ["item", item.activity_type, repoKeyForItem(item), item.item_type, item.item_number, author].join("|");
  }

  if (isDefaultBranchCommitActivity(item)) {
    if (!options.rollUpCommits) return null;
    return ["branch", repoKeyForItem(item), item.branch_name ?? "", author].join("|");
  }

  return null;
}

export function collapseActivityRuns(items: ActivityItem[], options: CollapseActivityRunsOptions = {}): ActivityRow[] {
  const resolvedOptions = {
    rollUpCommits: options.rollUpCommits ?? false,
    rollUpNonCommitActivity: options.rollUpNonCommitActivity ?? true,
  };
  const result: ActivityRow[] = [];
  let i = 0;

  while (i < items.length) {
    const item = items[i]!;
    const groupKey = activityRunGroupKey(item, resolvedOptions);
    if (groupKey === null) {
      result.push(item);
      i++;
      continue;
    }

    let j = i + 1;
    while (j < items.length) {
      const next = items[j]!;
      if (activityRunGroupKey(next, resolvedOptions) !== groupKey) break;
      j++;
    }

    const count = j - i;
    if (count < 3) {
      for (let k = i; k < j; k++) {
        result.push(items[k]!);
      }
    } else {
      const latest = items[i]!;
      const earliest = items[j - 1]!;
      result.push({
        kind: "collapsed",
        id: `collapsed-${latest.id}-${count}`,
        author: activityAuthor(item),
        count,
        earliest: earliest.created_at,
        latest: latest.created_at,
        representative: latest,
      });
    }

    i = j;
  }

  return result;
}

export type ActivityRepoKeyRef = RepoLabelIdentity;

export function activityRepoKey(ref: ActivityRepoKeyRef): string {
  return repoIdentityKey(ref);
}

export function activityItemKey(ref: ActivityRepoKeyRef & { itemType: string; itemNumber: number }): string {
  return `${activityRepoKey(ref)}:${ref.itemType}:${ref.itemNumber}`;
}

export function activityBranchKey(ref: ActivityRepoKeyRef & { branchName: string }): string {
  return `${activityRepoKey(ref)}:branch:${ref.branchName}`;
}
