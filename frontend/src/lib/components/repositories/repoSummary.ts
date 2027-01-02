import type {
  ProviderCapabilities,
  RepoSecuritySummary,
  RepoSummary,
  RepoSummaryAuthor,
  RepoSummaryCommitPointResponse,
  RepoSummaryIssue,
  RepoSummaryReleaseResponse,
} from "../../api/types.js";
import { canonicalProvider } from "../../api/provider-routes.js";
import { isSafeExternalHTTPURL } from "../../utils/safe-external-url.js";

export type RepoSummaryCard = Omit<RepoSummary, "active_authors" | "recent_issues" | "commit_timeline" | "releases"> & {
  active_authors: RepoSummaryAuthor[];
  recent_issues: RepoSummaryIssue[];
  commit_timeline: RepoSummaryCommitPointResponse[];
  releases: RepoSummaryReleaseResponse[];
};

export interface RepoMetric {
  label: string;
  value: number | string;
  detail?: string | undefined;
  title?: string | undefined;
  tone?: "neutral" | "blue" | "amber" | "green" | "red";
  active?: boolean | undefined;
  onclick?: (() => void) | undefined;
}

export type RepoFilter = "all" | "prs" | "issues" | "stale";
export type RepoSort = "name" | "open-prs" | "open-issues" | "activity" | "stale" | "security";
export type SecuritySeverity = "critical" | "high" | "medium" | "low";

export const ALL_SECURITY_SEVERITIES: readonly SecuritySeverity[] = ["critical", "high", "medium", "low"];

export interface RepoSecurityFilterCriteria {
  hasVulnerabilities: boolean;
  hasCVE: boolean;
  fixAvailable: boolean;
  severities: readonly SecuritySeverity[];
}

export interface PortfolioSecurityAggregate {
  openVulnerabilities: number;
  affectedRepos: number;
  criticalCount: number;
  highCount: number;
  mediumCount: number;
  lowCount: number;
  unknownCount: number;
  cveCount: number;
  fixAvailableCount: number;
  syncedRepos: number;
  partialRepos: number;
  staleRepos: number;
  permissionDeniedRepos: number;
  disabledRepos: number;
  unsupportedRepos: number;
  notSyncedRepos: number;
  errorRepos: number;
  hasAnyData: boolean;
  isPartial: boolean;
  isStale: boolean;
}

export const staleReleaseCommitThreshold = 50;

export const defaultProviderCapabilities: ProviderCapabilities = {
  read_repositories: true,
  read_merge_requests: true,
  read_issues: true,
  read_issue_pr_references: false,
  read_comments: true,
  read_releases: true,
  read_ci: true,
  read_workflows: false,
  read_workflow_runs: false,
  workflow_dispatch: false,
  read_labels: false,
  read_markdown_images: false,
  read_markdown_media: false,
  read_authenticated_user: false,
  comment_reaction: false,
  comment_mutation: true,
  state_mutation: true,
  merge_mutation: true,
  merge_queue_mutation: false,
  merge_credential_rules: false,
  review_mutation: true,
  workflow_approval: true,
  update_branch: false,
  ready_for_review: true,
  draft_mutation: true,
  issue_mutation: true,
  label_mutation: false,
  assignee_mutation: false,
  reviewer_mutation: false,
  thread_reply: false,
  thread_resolve: false,
  review_draft_mutation: false,
  review_thread_resolution: false,
  review_suggestion_application: false,
  read_review_threads: false,
  native_multiline_ranges: false,
  mutation_head_binding: false,
  supported_review_actions: [],
};

export function repoKey(summary: {
  platform_host?: string;
  default_platform_host?: string | undefined;
  owner: string;
  name: string;
}): string {
  if (
    summary.platform_host &&
    shouldShowPlatformHost({
      platform_host: summary.platform_host,
      default_platform_host: summary.default_platform_host,
    })
  ) {
    return `${summary.platform_host}/${summary.owner}/${summary.name}`;
  }
  return `${summary.owner}/${summary.name}`;
}

export function repoStateKey(summary: {
  repo: { provider: string; platform_host: string; repo_path: string };
}): string {
  return providerRepoStateKey(summary.repo);
}

export function providerRepoStateKey(repo: { provider: string; platform_host: string; repo_path: string }): string {
  const provider = canonicalProvider(repo.provider.trim());
  const host = repo.platform_host.trim().toLowerCase();
  const rawPath = repo.repo_path.trim().replace(/^\/+|\/+$/g, "");
  const path = provider === "github" ? rawPath.toLowerCase() : rawPath;
  return `${provider}|${host}/${path}`;
}

export function shouldShowPlatformHost(summary: {
  platform_host: string;
  default_platform_host?: string | undefined;
}): boolean {
  const host = summary.platform_host.toLowerCase();
  const defaultHost = summary.default_platform_host?.toLowerCase();
  if (!defaultHost) return true;
  return host !== defaultHost;
}

export function repoWebURL(
  summary: Pick<RepoSummary, "platform_host" | "owner" | "name" | "web_url"> & {
    repo: Pick<RepoSummary["repo"], "provider" | "platform_host" | "repo_path" | "web_url">;
  },
): string {
  const stored = summary.web_url?.trim() || summary.repo.web_url?.trim();
  if (stored && isSafeExternalHTTPURL(stored)) {
    return stored;
  }
  const provider = canonicalProvider(summary.repo.provider.trim());
  const host = summary.repo.platform_host || summary.platform_host;
  if (provider === "bitbucket" && host.toLowerCase() !== "bitbucket.org") {
    return `https://${host}/projects/${encodeURIComponent(summary.owner)}/repos/${encodeURIComponent(summary.name)}/browse`;
  }
  const repoPath = (summary.repo.repo_path || `${summary.owner}/${summary.name}`)
    .split("/")
    .filter(Boolean)
    .map((part) => encodeURIComponent(part))
    .join("/");
  return `https://${host}/${repoPath}`;
}

export function localDateTimeLabel(dateStr: string): string {
  return new Date(dateStr).toLocaleString();
}

export function displayReleaseName(release: RepoSummaryReleaseResponse | undefined): string {
  if (!release) return "No release";
  return release.tag_name || release.name || "Release";
}

export function isStaleRelease(summary: RepoSummaryCard): boolean {
  return summary.latest_release !== undefined && (summary.commits_since_release ?? 0) >= staleReleaseCommitThreshold;
}

export function staleReleaseReason(summary: RepoSummaryCard): string | undefined {
  if (!isStaleRelease(summary)) return undefined;
  return `${summary.commits_since_release} commits since ${displayReleaseName(summary.latest_release)}. Marked stale at ${staleReleaseCommitThreshold} or more.`;
}

export function securityHasData(security: RepoSecuritySummary | undefined): boolean {
  if (!security) return false;
  return security.status === "available" || security.status === "partial" || security.status === "stale";
}

export function securitySeverityRank(severity: string | undefined): number {
  switch ((severity ?? "").toLowerCase()) {
    case "critical":
      return 4;
    case "high":
      return 3;
    case "medium":
    case "moderate":
      return 2;
    case "low":
      return 1;
    default:
      return 0;
  }
}

export function securitySeverityLabel(severity: string | undefined): string {
  switch ((severity ?? "").toLowerCase()) {
    case "critical":
      return "Critical";
    case "high":
      return "High";
    case "medium":
    case "moderate":
      return "Medium";
    case "low":
      return "Low";
    default:
      return "Unknown";
  }
}

export function securityAlertKindLabel(kind: string | undefined): string {
  switch ((kind ?? "").toLowerCase()) {
    case "dependency":
      return "Dependency";
    case "code_scanning":
      return "Code scanning";
    case "secret_scanning":
      return "Secret scanning";
    default:
      return "Security";
  }
}

export function securityStatusLabel(security: RepoSecuritySummary | undefined): string {
  if (!security) return "Not synced";
  switch (security.status) {
    case "available":
      return security.open_count === 0 ? "0 vulnerabilities" : formatRepoSecurityCount(security.open_count);
    case "partial":
      return `${formatRepoSecurityCount(security.open_count)} · partial`;
    case "stale":
      return `${formatRepoSecurityCount(security.open_count)} · stale`;
    case "permission_denied":
      return "No access";
    case "disabled":
      return "Disabled";
    case "unsupported":
      return "Unsupported";
    case "error":
      return "Sync error";
    case "not_synced":
    default:
      return "Not synced";
  }
}

export function formatRepoSecurityCount(count: number): string {
  return `${count} ${count === 1 ? "vulnerability" : "vulnerabilities"}`;
}

export function formatRepoSecurityBreakdown(security: RepoSecuritySummary): string {
  const parts: string[] = [formatRepoSecurityCount(security.open_count)];
  if (security.critical_count > 0) parts.push(`${security.critical_count} critical`);
  if (security.high_count > 0) parts.push(`${security.high_count} high`);
  if (security.medium_count > 0) parts.push(`${security.medium_count} medium`);
  if (security.low_count > 0) parts.push(`${security.low_count} low`);
  if (security.unknown_count > 0) parts.push(`${security.unknown_count} unknown`);
  return parts.join(" · ");
}

export function matchesSecurityFilters(summary: RepoSummaryCard, criteria: RepoSecurityFilterCriteria): boolean {
  const anyActive =
    criteria.hasVulnerabilities || criteria.hasCVE || criteria.fixAvailable || criteria.severities.length > 0;
  if (!anyActive) return true;

  const sec = summary.security;
  if (!sec || !securityHasData(sec)) return false;

  if (criteria.hasVulnerabilities && sec.open_count === 0) return false;
  if (criteria.hasCVE && sec.distinct_cve_count === 0) return false;
  if (criteria.fixAvailable && sec.fix_available_count === 0) return false;
  if (criteria.severities.length > 0) {
    const matchesSeverity = criteria.severities.some((severity) => {
      switch (severity) {
        case "critical":
          return sec.critical_count > 0;
        case "high":
          return sec.high_count > 0;
        case "medium":
          return sec.medium_count > 0;
        case "low":
          return sec.low_count > 0;
      }
    });
    if (!matchesSeverity) return false;
  }
  return true;
}

export function compareRepoSecurity(a: RepoSummaryCard, b: RepoSummaryCard): number {
  const aSec = a.security;
  const bSec = b.security;
  const aHasData = aSec !== undefined && securityHasData(aSec);
  const bHasData = bSec !== undefined && securityHasData(bSec);
  if (aHasData !== bHasData) return aHasData ? -1 : 1;

  if (aHasData && bHasData && aSec && bSec) {
    const aOpen = aSec.open_count;
    const bOpen = bSec.open_count;
    const aHasAlerts = aOpen > 0;
    const bHasAlerts = bOpen > 0;
    if (aHasAlerts !== bHasAlerts) return aHasAlerts ? -1 : 1;

    const sevDiff = securitySeverityRank(bSec.highest_severity) - securitySeverityRank(aSec.highest_severity);
    if (sevDiff !== 0) return sevDiff;

    if (bOpen !== aOpen) return bOpen - aOpen;
    if (bSec.critical_count !== aSec.critical_count) {
      return bSec.critical_count - aSec.critical_count;
    }
    if (bSec.high_count !== aSec.high_count) {
      return bSec.high_count - aSec.high_count;
    }
    if (bSec.medium_count !== aSec.medium_count) {
      return bSec.medium_count - aSec.medium_count;
    }
    if (bSec.low_count !== aSec.low_count) {
      return bSec.low_count - aSec.low_count;
    }
  }

  return repoKey(a).localeCompare(repoKey(b));
}

export function summarizePortfolioSecurity(summaries: readonly RepoSummaryCard[]): PortfolioSecurityAggregate {
  const agg: PortfolioSecurityAggregate = {
    openVulnerabilities: 0,
    affectedRepos: 0,
    criticalCount: 0,
    highCount: 0,
    mediumCount: 0,
    lowCount: 0,
    unknownCount: 0,
    cveCount: 0,
    fixAvailableCount: 0,
    syncedRepos: 0,
    partialRepos: 0,
    staleRepos: 0,
    permissionDeniedRepos: 0,
    disabledRepos: 0,
    unsupportedRepos: 0,
    notSyncedRepos: 0,
    errorRepos: 0,
    hasAnyData: false,
    isPartial: false,
    isStale: false,
  };

  for (const summary of summaries) {
    const sec = summary.security;
    if (!sec) {
      agg.notSyncedRepos += 1;
      continue;
    }
    if (securityHasData(sec)) {
      agg.hasAnyData = true;
      agg.syncedRepos += 1;
      agg.openVulnerabilities += sec.open_count;
      if (sec.open_count > 0) agg.affectedRepos += 1;
      agg.criticalCount += sec.critical_count;
      agg.highCount += sec.high_count;
      agg.mediumCount += sec.medium_count;
      agg.lowCount += sec.low_count;
      agg.unknownCount += sec.unknown_count;
      agg.cveCount += sec.distinct_cve_count;
      agg.fixAvailableCount += sec.fix_available_count;
      if (sec.partial) agg.partialRepos += 1;
      if (sec.stale) agg.staleRepos += 1;
      continue;
    }

    switch (sec.status) {
      case "permission_denied":
        agg.permissionDeniedRepos += 1;
        break;
      case "disabled":
        agg.disabledRepos += 1;
        break;
      case "unsupported":
        agg.unsupportedRepos += 1;
        break;
      case "error":
        agg.errorRepos += 1;
        break;
      case "not_synced":
      default:
        agg.notSyncedRepos += 1;
        break;
    }
  }

  const unavailableRepos =
    agg.permissionDeniedRepos + agg.disabledRepos + agg.unsupportedRepos + agg.notSyncedRepos + agg.errorRepos;
  agg.isPartial = agg.hasAnyData && (unavailableRepos > 0 || agg.partialRepos > 0);
  agg.isStale = agg.staleRepos > 0;
  return agg;
}

export function portfolioSecurityTooltip(agg: PortfolioSecurityAggregate, totalRepos: number): string {
  if (totalRepos === 0) return "No repositories in scope.";
  const lines: string[] = [];
  if (agg.hasAnyData) {
    const sevParts: string[] = [];
    if (agg.criticalCount > 0) sevParts.push(`${agg.criticalCount} critical`);
    if (agg.highCount > 0) sevParts.push(`${agg.highCount} high`);
    if (agg.mediumCount > 0) sevParts.push(`${agg.mediumCount} medium`);
    if (agg.lowCount > 0) sevParts.push(`${agg.lowCount} low`);
    if (agg.unknownCount > 0) sevParts.push(`${agg.unknownCount} unknown`);
    const breakdown = sevParts.length > 0 ? ` (${sevParts.join(", ")})` : "";
    lines.push(
      `${agg.openVulnerabilities} open ${agg.openVulnerabilities === 1 ? "vulnerability" : "vulnerabilities"} across ${agg.affectedRepos} of ${agg.syncedRepos} synced ${agg.syncedRepos === 1 ? "repo" : "repos"}${breakdown}.`,
    );
    if (agg.fixAvailableCount > 0) {
      lines.push(`${agg.fixAvailableCount} with patched version available.`);
    }
  } else {
    lines.push("Open vulnerabilities unavailable for the repositories in scope.");
  }

  const gapParts: string[] = [];
  if (agg.permissionDeniedRepos > 0) gapParts.push(`${agg.permissionDeniedRepos} no access`);
  if (agg.disabledRepos > 0) gapParts.push(`${agg.disabledRepos} disabled`);
  if (agg.unsupportedRepos > 0) gapParts.push(`${agg.unsupportedRepos} unsupported`);
  if (agg.errorRepos > 0) gapParts.push(`${agg.errorRepos} sync error`);
  if (agg.notSyncedRepos > 0) gapParts.push(`${agg.notSyncedRepos} not synced`);
  if (agg.staleRepos > 0) gapParts.push(`${agg.staleRepos} stale`);
  if (agg.partialRepos > 0) gapParts.push(`${agg.partialRepos} partial scanner coverage`);
  if (gapParts.length > 0) {
    lines.push(`${agg.hasAnyData ? "Partial data: " : ""}${gapParts.join(", ")}.`);
  }
  if (agg.hasAnyData) {
    lines.push("Click to filter to affected repositories.");
  }
  return lines.join(" ");
}

export function portfolioSecurityDetail(agg: PortfolioSecurityAggregate, totalRepos: number): string | undefined {
  if (totalRepos === 0) return undefined;
  if (agg.hasAnyData) {
    if (agg.isPartial) return "partial";
    if (agg.isStale) return "stale";
    return undefined;
  }
  if (agg.permissionDeniedRepos > 0) return "no access";
  if (agg.errorRepos > 0) return "sync error";
  if (agg.unsupportedRepos === totalRepos) return "unsupported";
  if (agg.disabledRepos === totalRepos) return "disabled";
  if (agg.notSyncedRepos > 0) return "not synced";
  return "unavailable";
}

export function repoSecurityWebURL(summary: RepoSummaryCard): string | undefined {
  const provider = canonicalProvider(summary.repo.provider.trim());
  if (provider !== "github") return undefined;
  const base = (summary.web_url || `https://${summary.platform_host}/${summary.owner}/${summary.name}`).replace(
    /\/+$/,
    "",
  );
  return `${base}/security/dependabot`;
}

export function normalizeSummaries(data: RepoSummary[] | null | undefined): RepoSummaryCard[] {
  return (data ?? []).map((summary) => {
    if (!summary.repo) {
      throw new Error("repo summary missing provider repo identity");
    }
    return {
      ...summary,
      repo: {
        ...summary.repo,
        capabilities: summary.repo.capabilities ?? defaultProviderCapabilities,
      },
      default_platform_host: summary.default_platform_host,
      active_authors: summary.active_authors ?? [],
      recent_issues: summary.recent_issues ?? [],
      commit_timeline: summary.commit_timeline ?? [],
      releases: summary.releases ?? [],
    };
  });
}
