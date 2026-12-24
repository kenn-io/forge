import { createRepoLabelFormatter, repoIdentityKey, type RepoLabelIdentity } from "../../utils/repo-label.js";
import {
  isEmptySearchQuery,
  matchesSearchQuery,
  parseSearchQuery,
  type SearchTeamRosterLookup,
} from "../../utils/search-query.js";
import type { WorkspaceListItem } from "../terminal/workspace-list-schema.js";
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

// Mirrors mobileWorkspaceLinkedItem for list rows: the PR a workspace produced
// outranks the issue it was created from, so the badge, search, and provider
// link all point at the same item the detail route opens.
export function mobileWorkspaceLinkedItem(workspace: WorkspaceListItem): {
  itemType: "pr" | "issue";
  number: number;
} | null {
  if (workspace.item_type === "kata_task") return null;
  if (workspace.item_type === "pull_request") {
    return workspace.source_item_visible && workspace.item_number > 0
      ? { itemType: "pr", number: workspace.item_number }
      : null;
  }
  const associated = workspace.associated_pr_number;
  if (associated !== null && associated !== undefined && associated > 0) {
    return { itemType: "pr", number: associated };
  }
  if (workspace.item_type === "issue" && workspace.source_item_visible && workspace.item_number > 0) {
    return { itemType: "issue", number: workspace.item_number };
  }
  return null;
}

export function mobileWorkspaceItemNumber(workspace: WorkspaceListItem): number | null {
  return mobileWorkspaceLinkedItem(workspace)?.number ?? null;
}

export function workspaceMatchesMobileSearch(
  workspace: WorkspaceListItem,
  rawQuery: string,
  teamMembers?: SearchTeamRosterLookup,
): boolean {
  const query = parseSearchQuery(rawQuery);
  if (isEmptySearchQuery(query)) return true;
  const number = mobileWorkspaceItemNumber(workspace);
  const values = [
    mobileWorkspaceDisplayName(workspace),
    workspace.git_head_ref,
    workspace.git_head_ref.replace(/^refs\/heads\//, ""),
    workspace.platform_host,
    workspace.repo_owner,
    workspace.repo_name,
    workspace.repo?.repo_path,
    workspace.project_path,
    `${workspace.repo_owner}/${workspace.repo_name}`,
    workspace.fleet_host_key,
    workspace.kata?.short_id,
    workspace.kata?.qualified_id,
    workspace.kata?.title,
    workspace.item_type === "adhoc" ? "new work" : undefined,
    number === null ? undefined : String(number),
    number === null ? undefined : `#${number}`,
  ];
  return matchesSearchQuery(
    query,
    values,
    teamMembers
      ? {
          target: {
            provider: workspace.repo?.provider,
            platformHost: workspace.platform_host,
            author: workspace.item_author,
          },
          membersFor: teamMembers,
        }
      : undefined,
  );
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

function repositoryIdentity(workspace: WorkspaceListItem): RepoLabelIdentity {
  return {
    provider: workspace.repo?.provider ?? "",
    platformHost: workspace.platform_host,
    owner: workspace.repo_owner,
    name: workspace.repo_name,
    repoPath: workspace.repo?.repo_path,
  };
}

function repositoryGroupKey(workspace: WorkspaceListItem): string {
  return workspace.project_id
    ? `project:${workspace.fleet_host_key ?? "self"}:${workspace.project_id}`
    : repoIdentityKey(repositoryIdentity(workspace));
}

/**
 * Names local repositories, with the path when another repository has the same
 * name. Pass every workspace, not only the filtered ones, so a search does not
 * drop the path. Repositories from a provider get null.
 */
export function createLocalRepositoryLabel(
  workspaces: readonly WorkspaceListItem[],
): (workspace: WorkspaceListItem) => string | null {
  const keysByName = new Map<string, Set<string>>();
  for (const workspace of workspaces) {
    const keys = keysByName.get(workspace.repo_name) ?? new Set();
    keysByName.set(workspace.repo_name, keys.add(repositoryGroupKey(workspace)));
  }
  return (workspace) => {
    if (!workspace.project_id) return null;
    const shared = (keysByName.get(workspace.repo_name)?.size ?? 0) > 1;
    return shared && workspace.project_path
      ? `${workspace.repo_name} · ${workspace.project_path}`
      : workspace.repo_name;
  };
}

export function groupMobileWorkspaces(
  workspaces: readonly WorkspaceListItem[],
  showOrgNames: boolean,
  localLabel = createLocalRepositoryLabel(workspaces),
): MobileWorkspaceGroup[] {
  const formatter = createRepoLabelFormatter(workspaces.map(repositoryIdentity), { showOrgNames });
  const groups = new Map<string, MobileWorkspaceGroup>();
  for (const workspace of workspaces) {
    const key = repositoryGroupKey(workspace);
    const existing = groups.get(key);
    if (existing) {
      existing.items.push(workspace);
    } else {
      const label = localLabel(workspace) ?? formatter.format(repositoryIdentity(workspace));
      groups.set(key, { key, label, items: [workspace] });
    }
  }
  return Array.from(groups.values());
}
