import { repoIdentityKey, type RepoLabelIdentity } from "../../utils/repo-label.js";
import type { WorkspaceListItem } from "./workspace-list-schema.js";

export function workspaceRepoIdentity(workspace: WorkspaceListItem): RepoLabelIdentity {
  return {
    provider: workspace.repo?.provider ?? "",
    platformHost: workspace.platform_host,
    owner: workspace.repo_owner,
    name: workspace.repo_name,
    repoPath: workspace.repo?.repo_path,
  };
}

/** Groups workspaces by repository. A local repository belongs to one machine. */
export function workspaceGroupKey(workspace: WorkspaceListItem): string {
  return workspace.project_id
    ? `project:${workspace.fleet_host_key ?? "self"}:${workspace.project_id}`
    : repoIdentityKey(workspaceRepoIdentity(workspace));
}
