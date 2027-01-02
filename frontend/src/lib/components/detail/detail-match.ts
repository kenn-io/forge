import type { IssueDetail, PullDetail } from "../../api/types.js";
import { canonicalProvider, resolvedPlatformHost } from "../../api/provider-routes.js";
import { repositoryKeyAllows, repositoryKeyFromWire, type RepositoryKey } from "../../api/repository-key.js";

/** The repo-scoped identity every detail response has to agree with. */
export interface DetailRefLike {
  provider: string;
  platformHost?: string | undefined;
  repositoryKey?: RepositoryKey | undefined;
  owner: string;
  name: string;
  repoPath: string;
  number: number;
}

/**
 * Whether a loaded detail belongs to the given selection.
 *
 * A stale detail must never be treated as the selection's: it would claim
 * another item's inline workspace and render another item's diff. Provider
 * aliases and an omitted default host are the same identity, so both sides are
 * canonicalized before comparison.
 */
export function repoIdentityMatches(
  detail: {
    repo_owner?: string;
    repo_name?: string;
    repo?: {
      provider?: string;
      platform_host?: string;
      platform_repo_id?: number;
      bitbucket_repository_uuid?: string;
      owner?: string;
      name?: string;
      repo_path?: string;
    };
  },
  ref: DetailRefLike,
): boolean {
  const detailOwner = detail.repo_owner ?? detail.repo?.owner ?? "";
  const detailName = detail.repo_name ?? detail.repo?.name ?? "";
  return (
    detailOwner.toLowerCase() === (ref.owner ?? "").toLowerCase() &&
    detailName.toLowerCase() === (ref.name ?? "").toLowerCase() &&
    canonicalProvider(detail.repo?.provider ?? "") === canonicalProvider(ref.provider) &&
    resolvedPlatformHost(ref.provider, detail.repo?.platform_host).toLowerCase() ===
      resolvedPlatformHost(ref.provider, ref.platformHost).toLowerCase() &&
    (detail.repo?.repo_path ?? "").toLowerCase() === (ref.repoPath ?? "").toLowerCase() &&
    repositoryKeyAllows(ref.repositoryKey, repositoryKeyFromWire(detail.repo))
  );
}

export function pullDetailMatchesRef(detail: PullDetail | null | undefined, ref: DetailRefLike | null): boolean {
  if (!detail || !ref) return false;
  return detail.merge_request.Number === ref.number && repoIdentityMatches(detail, ref);
}

export function issueDetailMatchesRef(detail: IssueDetail | null | undefined, ref: DetailRefLike | null): boolean {
  if (!detail || !ref) return false;
  return detail.issue.Number === ref.number && repoIdentityMatches(detail, ref);
}
