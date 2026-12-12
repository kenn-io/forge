import { Setting } from "@kenn-io/kit-ui";
import { repositoryKeyFromWire } from "../../api/repository-key.js";
import type { PullRequest } from "../../api/types.js";
import { labelFilterKey, matchesLabelFilters, type LabelFilters } from "../../utils/label-filter.js";
import { repoIdentityKey } from "../../utils/repo-label.js";

/** One provider merge queue: a repository's base branch and the pull requests Forge last read in or out of it. */
export interface MergeQueueGroup {
  readonly key: string;
  readonly repo: PullRequest["repo"];
  readonly branch: string;
  /** Queued pull requests in queue order; entries whose position is not reported yet come last. */
  readonly entries: readonly PullRequest[];
  /** Pull requests the queue removed without merging, most recent first. */
  readonly removals: readonly PullRequest[];
  /** The provider's page for this queue, when the pull request URLs reveal it. */
  readonly providerURL: string | undefined;
}

interface MutableGroup {
  key: string;
  repo: PullRequest["repo"];
  branch: string;
  entries: PullRequest[];
  removals: PullRequest[];
}

function entryOrder(a: PullRequest, b: PullRequest): number {
  const positionA = a.merge_queue?.position ?? 0;
  const positionB = b.merge_queue?.position ?? 0;
  if (positionA > 0 && positionB > 0 && positionA !== positionB) return positionA - positionB;
  if (positionA > 0 !== positionB > 0) return positionA > 0 ? -1 : 1;
  return (a.merge_queue?.enqueued_at ?? "").localeCompare(b.merge_queue?.enqueued_at ?? "") || a.Number - b.Number;
}

function removalOrder(a: PullRequest, b: PullRequest): number {
  return (
    (b.merge_queue_removal?.removed_at ?? "").localeCompare(a.merge_queue_removal?.removed_at ?? "") ||
    a.Number - b.Number
  );
}

// GitHub serves a branch's queue at /<owner>/<repo>/queue/<branch>, beside /pull/<n>.
function providerQueueURL(group: MutableGroup): string | undefined {
  const sample = group.entries[0] ?? group.removals[0];
  const match = sample?.URL.match(/^(https?:\/\/.+)\/pull\/\d+\/?$/);
  return match ? `${match[1]}/queue/${encodeURIComponent(group.branch)}` : undefined;
}

/**
 * Groups pull requests by the merge queue they are in or were removed from:
 * one group per repository and base branch, ordered by repository path and
 * branch. Pull requests with no queue entry or removal are left out.
 */
export function groupMergeQueues(pulls: readonly PullRequest[]): MergeQueueGroup[] {
  const groups = new Map<string, MutableGroup>();
  for (const pr of pulls) {
    if (!pr.merge_queue && !pr.merge_queue_removal) continue;
    const repoKey = repoIdentityKey({
      provider: pr.repo.provider,
      platformHost: pr.repo.platform_host,
      owner: pr.repo.owner,
      name: pr.repo.name,
      repoPath: pr.repo.repo_path,
      repositoryKey: repositoryKeyFromWire(pr.repo),
    });
    const key = JSON.stringify([repoKey, pr.BaseBranch]);
    let group = groups.get(key);
    if (!group) {
      group = { key, repo: pr.repo, branch: pr.BaseBranch, entries: [], removals: [] };
      groups.set(key, group);
    }
    if (pr.merge_queue) group.entries.push(pr);
    else group.removals.push(pr);
  }
  return [...groups.values()]
    .map((group) => ({
      key: group.key,
      repo: group.repo,
      branch: group.branch,
      entries: group.entries.sort(entryOrder),
      removals: group.removals.sort(removalOrder),
      providerURL: providerQueueURL(group),
    }))
    .sort(
      (a, b) =>
        a.repo.repo_path.localeCompare(b.repo.repo_path) ||
        a.repo.platform_host.localeCompare(b.repo.platform_host) ||
        a.branch.localeCompare(b.branch),
    );
}

/** The status a pull request shows on the Queues page: its queue entry's state, or `removed`. */
export function mergeQueueStatusKey(pr: PullRequest): string {
  if (pr.merge_queue) return pr.merge_queue.state.trim().toLowerCase() || "queued";
  return "removed";
}

export interface MergeQueueFilters {
  readonly query: string;
  /** Status keys to keep; empty keeps every status. */
  readonly statuses: readonly string[];
  /** Author logins to keep; empty keeps every author. */
  readonly authors: readonly string[];
  readonly labels: LabelFilters;
}

export const emptyMergeQueueFilters: MergeQueueFilters = { query: "", statuses: [], authors: [], labels: new Map() };

export function mergeQueueFiltersActive(filters: MergeQueueFilters): boolean {
  return (
    filters.query.trim() !== "" || filters.statuses.length > 0 || filters.authors.length > 0 || filters.labels.size > 0
  );
}

function searchText(pr: PullRequest): string {
  return [pr.Title, `#${pr.Number}`, pr.Author, pr.AuthorDisplayName, pr.repo.repo_path, pr.BaseBranch]
    .join("\n")
    .toLowerCase();
}

/**
 * Keeps the pull requests matching every filter. Each search word must match
 * the title, `#number`, author, repository path, or branch.
 */
export function filterMergeQueuePulls(pulls: readonly PullRequest[], filters: MergeQueueFilters): PullRequest[] {
  const words = filters.query.toLowerCase().split(/\s+/).filter(Boolean);
  const statuses = new Set(filters.statuses);
  const authors = new Set(filters.authors);
  return pulls.filter((pr) => {
    if (!pr.merge_queue && !pr.merge_queue_removal) return false;
    if (statuses.size > 0 && !statuses.has(mergeQueueStatusKey(pr))) return false;
    if (authors.size > 0 && !authors.has(pr.Author)) return false;
    if (!matchesLabelFilters(pr.labels, filters.labels)) return false;
    if (words.length === 0) return true;
    const text = searchText(pr);
    return words.every((word) => text.includes(word));
  });
}

const storageKey = "kenn-forge:mergeQueueFilters";

function stringList(value: unknown): string[] {
  return Array.isArray(value) ? value.filter((item): item is string => typeof item === "string") : [];
}

function labelFilters(value: unknown): LabelFilters {
  const filters = new Map<string, { name: string; mode: "require" | "exclude" }>();
  if (!Array.isArray(value)) return filters;
  for (const item of value as unknown[]) {
    if (typeof item !== "object" || item === null) continue;
    const { name, mode } = item as Record<string, unknown>;
    if (typeof name === "string" && (mode === "require" || mode === "exclude")) {
      filters.set(labelFilterKey(name), { name, mode });
    }
  }
  return filters;
}

let unsavedSetting: Setting<MergeQueueFilters> | undefined;

function mergeQueueFiltersSetting(): Setting<MergeQueueFilters> {
  return new Setting(storageKey, emptyMergeQueueFilters, {
    parse(text) {
      try {
        const value: unknown = JSON.parse(text);
        if (typeof value !== "object" || value === null) return undefined;
        const candidate = value as Record<string, unknown>;
        return {
          query: typeof candidate.query === "string" ? candidate.query : "",
          statuses: stringList(candidate.statuses),
          authors: stringList(candidate.authors),
          labels: labelFilters(candidate.labels),
        };
      } catch {
        return undefined;
      }
    },
    format: (filters) => JSON.stringify({ ...filters, labels: [...filters.labels.values()] }),
  });
}

/** The filters the Queues page last used, or none. */
export function loadMergeQueueFilters(): MergeQueueFilters {
  return (unsavedSetting ?? mergeQueueFiltersSetting()).value;
}
export function saveMergeQueueFilters(filters: MergeQueueFilters): void {
  const setting = mergeQueueFiltersSetting();
  unsavedSetting = setting.set(filters) ? undefined : setting;
}
