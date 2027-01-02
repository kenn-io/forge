import {
  isEmptySearchQuery,
  matchesSearchQuery,
  type SearchQuery,
  type SearchTeamRosterLookup,
} from "../../utils/search-query.js";
import type { WorkspaceListItem } from "./workspace-list-schema.js";

// The PR a workspace produced outranks the issue it was created from, so the
// badge, search, provider link, and item tab all point at the same item on
// both desktop and phone.
export function workspaceLinkedItem(
  workspace: Pick<WorkspaceListItem, "item_type" | "item_number" | "source_item_visible" | "associated_pr_number">,
): { itemType: "pr" | "issue"; number: number } | null {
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

export function workspaceSearchFields(workspace: WorkspaceListItem): Array<string | null | undefined> {
  const displayName =
    !workspace.platform_host && workspace.item_type === "adhoc"
      ? workspace.repo_name
      : workspace.item_type === "kata_task"
        ? workspace.kata?.title?.trim() || workspace.git_head_ref
        : workspace.mr_title?.trim() || workspace.git_head_ref;

  const haystack: Array<string | null | undefined> = [
    displayName,
    workspace.git_head_ref,
    workspace.git_head_ref.replace(/^refs\/heads\//, ""),
    workspace.platform_host,
    workspace.repo_owner,
    workspace.repo_name,
    workspace.repo?.repo_path,
    workspace.project_path,
    `${workspace.repo_owner}/${workspace.repo_name}`,
    workspace.platform_host ? `${workspace.platform_host}/${workspace.repo_owner}/${workspace.repo_name}` : undefined,
    workspace.fleet_host_key,
  ];

  if (workspace.item_type === "kata_task") {
    haystack.push(
      "kata",
      workspace.kata?.short_id,
      workspace.kata?.qualified_id,
      workspace.kata?.title,
      workspace.kata?.project_name,
      // Durable identifiers so a Kata workspace stays findable by its task
      // key even when it has no short/qualified ID to display.
      workspace.kata?.daemon_id,
      workspace.kata?.project_uid,
      workspace.kata?.issue_uid,
      workspace.item_key,
    );
  } else {
    if (workspace.item_type === "adhoc") {
      // Without a detected PR there is no number or item title to match on:
      // the branch (already in the haystack) plus the kind keywords are what
      // a user would type.
      haystack.push("adhoc", "new work");
    }
    const linked = workspaceLinkedItem(workspace);
    if (linked !== null) {
      const num = String(linked.number);
      haystack.push(num, `#${num}`, `${linked.itemType} ${num}`, `${linked.itemType} #${num}`);
    }
  }

  return haystack;
}

export function workspaceMatchesSearchQuery(
  workspace: WorkspaceListItem,
  query: SearchQuery,
  teamMembers?: SearchTeamRosterLookup,
): boolean {
  if (isEmptySearchQuery(query)) return true;
  return matchesSearchQuery(
    query,
    workspaceSearchFields(workspace),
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
