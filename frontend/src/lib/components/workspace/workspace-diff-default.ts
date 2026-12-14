import type { WorkspaceDiffBase } from "../../stores/diff.svelte.js";

export interface WorkspaceDiffGitState {
  readonly worktreeDirty?: boolean | undefined;
  readonly commitsAhead?: number | undefined;
  readonly commitsVsPRHead?: boolean | undefined;
  readonly branchUpstreamMissing?: boolean | undefined;
  readonly projectBacked?: boolean | undefined;
}

// A local repository's branch without an upstream has no ahead count. Its
// pushed base then diffs against where it forked from the repository.
export function comparesWithBranchStart(state: WorkspaceDiffGitState): boolean {
  return state.projectBacked === true && state.worktreeDirty !== undefined && state.commitsAhead === undefined;
}

// Open the diff on the narrowest base that still shows pending work:
// uncommitted edits against HEAD, unpushed commits against the pushed
// branch, and otherwise the whole change against the merge target.
// Returns null until git-state enrichment has reported the worktree.
export function defaultWorkspaceDiffBase(
  state: WorkspaceDiffGitState,
  hasMergeTarget: boolean,
): WorkspaceDiffBase | null {
  if (state.worktreeDirty === undefined) return null;
  if (state.worktreeDirty) return "head";
  if (comparesWithBranchStart(state)) return "pushed";
  // The pushed base diffs against @{upstream}. Counts measured against a fork
  // PR head, a missing tracking ref, or an omitted count (a never-pushed branch)
  // have no upstream to compare with, so all branch work shows on the target.
  const hasUpstream = state.commitsVsPRHead !== true && state.branchUpstreamMissing !== true;
  if (hasUpstream && (state.commitsAhead ?? 0) > 0) return "pushed";
  return hasMergeTarget ? "merge-target" : "head";
}
