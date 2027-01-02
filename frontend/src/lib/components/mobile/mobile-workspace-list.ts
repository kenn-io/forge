import { createRepoLabelFormatter } from "../../utils/repo-label.js";
import { parseSearchQuery, type SearchTeamRosterLookup } from "../../utils/search-query.js";
import type { WorkspaceListItem } from "../terminal/workspace-list-schema.js";
import { workspaceGroupKey, workspaceRepoIdentity } from "../terminal/workspace-repository.js";
import { workspaceLinkedItem, workspaceMatchesSearchQuery } from "../terminal/workspace-search.js";
import {
  workspaceAgentStatePriority,
  workspaceAgentStateSortTime,
  type WorkspaceListSort,
} from "../terminal/workspaceListSort.js";

export interface MobileWorkspaceGroup {
  key: string;
  label: string;
  items: WorkspaceListItem[];
}

function timeValue(value: string | null | undefined): number {
  if (!value) return 0;
  const milliseconds = Date.parse(value);
  return Number.isNaN(milliseconds) ? 0 : milliseconds;
}

export function mobileWorkspaceDisplayName(
  workspace: Pick<WorkspaceListItem, "git_head_ref" | "item_type" | "kata" | "mr_title">,
): string {
  if (workspace.item_type === "kata_task") {
    return workspace.kata?.title?.trim() || workspace.git_head_ref;
  }
  return workspace.mr_title?.trim() || workspace.git_head_ref;
}

export const mobileWorkspaceLinkedItem = workspaceLinkedItem;

export function mobileWorkspaceItemNumber(workspace: WorkspaceListItem): number | null {
  return mobileWorkspaceLinkedItem(workspace)?.number ?? null;
}

export function workspaceMatchesMobileSearch(
  workspace: WorkspaceListItem,
  rawQuery: string,
  teamMembers?: SearchTeamRosterLookup,
): boolean {
  return workspaceMatchesSearchQuery(workspace, parseSearchQuery(rawQuery), teamMembers);
}

export function sortMobileWorkspaces(
  workspaces: readonly WorkspaceListItem[],
  sort: Exclude<WorkspaceListSort, "repo">,
): WorkspaceListItem[] {
  if (sort === "agent-status") {
    return [...workspaces].sort(
      (left, right) =>
        workspaceAgentStatePriority(right.agent_state) - workspaceAgentStatePriority(left.agent_state) ||
        timeValue(workspaceAgentStateSortTime(right)) - timeValue(workspaceAgentStateSortTime(left)) ||
        left.id.localeCompare(right.id),
    );
  }
  const stamp =
    sort === "activity"
      ? (workspace: WorkspaceListItem) => timeValue(workspace.tmux_last_output_at) || timeValue(workspace.created_at)
      : sort === "item-activity"
        ? (workspace: WorkspaceListItem) =>
            timeValue(workspace.item_last_activity_at) || timeValue(workspace.created_at)
        : (workspace: WorkspaceListItem) => timeValue(workspace.created_at);
  return [...workspaces].sort((left, right) => stamp(right) - stamp(left) || left.id.localeCompare(right.id));
}

/**
 * Names local repositories, with the path when another repository has the same
 * name, and the machine when that one also has the same path. Pass every
 * workspace, not only the filtered ones, so a search does not shorten a name.
 * Repositories from a provider get null.
 */
export function createLocalRepositoryLabel(
  workspaces: readonly WorkspaceListItem[],
): (workspace: WorkspaceListItem) => string | null {
  const withPath = (workspace: WorkspaceListItem) => `${workspace.repo_name} · ${workspace.project_path}`;
  const keysByLabel = new Map<string, Set<string>>();
  for (const workspace of workspaces) {
    for (const label of [workspace.repo_name, withPath(workspace)]) {
      const keys = keysByLabel.get(label) ?? new Set();
      keysByLabel.set(label, keys.add(workspaceGroupKey(workspace)));
    }
  }
  const shared = (label: string) => (keysByLabel.get(label)?.size ?? 0) > 1;
  return (workspace) => {
    if (!workspace.project_id) return null;
    if (!workspace.project_path || !shared(workspace.repo_name)) return workspace.repo_name;
    const label = withPath(workspace);
    if (!shared(label)) return label;
    return `${label} · ${workspace.fleet_host_name?.trim() || workspace.fleet_host_key || "This machine"}`;
  };
}

export function groupMobileWorkspaces(
  workspaces: readonly WorkspaceListItem[],
  showOrgNames: boolean,
  localLabel = createLocalRepositoryLabel(workspaces),
): MobileWorkspaceGroup[] {
  const formatter = createRepoLabelFormatter(workspaces.map(workspaceRepoIdentity), { showOrgNames });
  const groups = new Map<string, MobileWorkspaceGroup>();
  for (const workspace of workspaces) {
    const key = workspaceGroupKey(workspace);
    const existing = groups.get(key);
    if (existing) {
      existing.items.push(workspace);
    } else {
      const label = localLabel(workspace) ?? formatter.format(workspaceRepoIdentity(workspace));
      groups.set(key, { key, label, items: [workspace] });
    }
  }
  return Array.from(groups.values());
}
