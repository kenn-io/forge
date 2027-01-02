import { describe, expect, it } from "vite-plus/test";
import type { RepoSummary } from "../../api/types.js";

import {
  compareRepoSecurity,
  defaultProviderCapabilities,
  formatRepoSecurityBreakdown,
  matchesSecurityFilters,
  normalizeSummaries,
  portfolioSecurityDetail,
  portfolioSecurityTooltip,
  providerRepoStateKey,
  repoKey,
  repoWebURL,
  shouldShowPlatformHost,
  summarizePortfolioSecurity,
  type RepoSummaryCard,
} from "./repoSummary.js";

describe("repo summary labels", () => {
  it("canonicalizes provider aliases while preserving case-sensitive repository paths", () => {
    const stored = {
      provider: "fj",
      platform_host: "CODEBERG.org",
      repo_path: "MixedCase/Service",
    };

    expect(providerRepoStateKey(stored)).toBe("forgejo|codeberg.org/MixedCase/Service");
    expect(
      providerRepoStateKey({
        provider: "forgejo",
        platform_host: "codeberg.org",
        repo_path: "MixedCase/Service",
      }),
    ).toBe(providerRepoStateKey(stored));
    expect(stored.repo_path).toBe("MixedCase/Service");
  });

  it("case-folds GitHub repository paths for identity comparison", () => {
    expect(
      providerRepoStateKey({
        provider: "gh",
        platform_host: "GITHUB.COM",
        repo_path: "Acme/Widgets",
      }),
    ).toBe("github|github.com/acme/widgets");
  });

  it("hides github.com when it is the default platform host", () => {
    const summary = {
      platform_host: "github.com",
      default_platform_host: "github.com",
      owner: "acme",
      name: "widgets",
    };

    expect(shouldShowPlatformHost(summary)).toBe(false);
    expect(repoKey(summary)).toBe("acme/widgets");
  });

  it("hides a configured non-github default platform host", () => {
    const summary = {
      platform_host: "ghe.example.com",
      default_platform_host: "ghe.example.com",
      owner: "acme",
      name: "widgets",
    };

    expect(shouldShowPlatformHost(summary)).toBe(false);
    expect(repoKey(summary)).toBe("acme/widgets");
  });

  it("includes a non-default platform host in repository labels", () => {
    const summary = {
      platform_host: "ghe.example.com",
      default_platform_host: "github.com",
      owner: "acme",
      name: "widgets",
    };

    expect(shouldShowPlatformHost(summary)).toBe(true);
    expect(repoKey(summary)).toBe("ghe.example.com/acme/widgets");
  });

  it("uses stored repository web URLs for Bitbucket Data Center and plain-HTTP Gitea", () => {
    expect(
      repoWebURL({
        platform_host: "bitbucket.example.com",
        owner: "ACME",
        name: "widgets",
        web_url: "https://bitbucket.example.com/projects/ACME/repos/widgets/browse",
        repo: {
          provider: "bitbucket",
          platform_host: "bitbucket.example.com",
          repo_path: "ACME/widgets",
        },
      }),
    ).toBe("https://bitbucket.example.com/projects/ACME/repos/widgets/browse");

    expect(
      repoWebURL({
        platform_host: "bitbucket.example.com",
        owner: "ACME",
        name: "widgets",
        web_url: "",
        repo: {
          provider: "bitbucket",
          platform_host: "bitbucket.example.com",
          repo_path: "ACME/widgets",
        },
      }),
    ).toBe("https://bitbucket.example.com/projects/ACME/repos/widgets/browse");

    expect(
      repoWebURL({
        platform_host: "gitea.example.test:3000",
        owner: "acme",
        name: "widgets",
        web_url: "http://gitea.example.test:3000/acme/widgets",
        repo: {
          provider: "gitea",
          platform_host: "gitea.example.test:3000",
          repo_path: "acme/widgets",
        },
      }),
    ).toBe("http://gitea.example.test:3000/acme/widgets");

    expect(
      repoWebURL({
        platform_host: "github.com",
        owner: "acme",
        name: "widgets",
        web_url: "javascript:alert(1)",
        repo: {
          provider: "github",
          platform_host: "github.com",
          repo_path: "acme/widgets",
        },
      }),
    ).toBe("https://github.com/acme/widgets");
  });

  it("defaults missing repo capabilities when provider identity is present", () => {
    const [summary] = normalizeSummaries([
      {
        owner: "acme",
        name: "widgets",
        platform_host: "github.com",
        repo: {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "widgets",
          repo_path: "acme/widgets",
        },
        default_platform_host: "github.com",
        cached_pr_count: 0,
        open_pr_count: 0,
        draft_pr_count: 0,
        cached_issue_count: 0,
        open_issue_count: 0,
        active_authors: null,
        recent_issues: null,
        commit_timeline: null,
        releases: null,
      } as unknown as RepoSummary,
    ]);

    expect(summary).toBeDefined();
    if (!summary) throw new Error("summary missing");
    expect(summary.repo.capabilities).toEqual(defaultProviderCapabilities);
    expect(summary.repo.repo_path).toBe("acme/widgets");
  });

  it("preserves provider capability flags from the API", () => {
    const [summary] = normalizeSummaries([
      {
        owner: "group",
        name: "project",
        platform_host: "gitlab.com",
        default_platform_host: "github.com",
        cached_pr_count: 0,
        open_pr_count: 0,
        draft_pr_count: 0,
        cached_issue_count: 0,
        open_issue_count: 0,
        active_authors: null,
        recent_issues: null,
        commit_timeline: null,
        releases: null,
        repo: {
          provider: "gitlab",
          platform_host: "gitlab.com",
          repo_path: "group/project",
          owner: "group",
          name: "project",
          capabilities: {
            ...defaultProviderCapabilities,
            issue_mutation: false,
          },
        },
      } as unknown as RepoSummary,
    ]);

    expect(summary).toBeDefined();
    if (!summary) throw new Error("summary missing");
    expect(summary.repo.capabilities.issue_mutation).toBe(false);
  });
});

function summaryWithSecurity(name: string, security: RepoSummaryCard["security"]): RepoSummaryCard {
  return {
    owner: "acme",
    name,
    platform_host: "github.com",
    default_platform_host: "github.com",
    cached_pr_count: 0,
    open_pr_count: 0,
    draft_pr_count: 0,
    cached_issue_count: 0,
    open_issue_count: 0,
    active_authors: [],
    recent_issues: [],
    commit_timeline: [],
    releases: [],
    operations: {} as RepoSummaryCard["operations"],
    repo: {
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      name,
      repo_path: `acme/${name}`,
      capabilities: defaultProviderCapabilities,
    },
    ...(security !== undefined && { security }),
  };
}

describe("repo security summaries", () => {
  it("formats breakdowns and sorts by highest severity then open alert count", () => {
    const critical = summaryWithSecurity("alpha", {
      status: "available",
      stale: false,
      partial: false,
      open_count: 2,
      critical_count: 1,
      high_count: 1,
      medium_count: 0,
      low_count: 0,
      unknown_count: 0,
      highest_severity: "critical",
      distinct_cve_count: 1,
      fix_available_count: 1,
      scanners: [],
    });
    const manyHigh = summaryWithSecurity("gamma", {
      status: "available",
      stale: false,
      partial: false,
      open_count: 5,
      critical_count: 0,
      high_count: 5,
      medium_count: 0,
      low_count: 0,
      unknown_count: 0,
      highest_severity: "high",
      distinct_cve_count: 3,
      fix_available_count: 2,
      scanners: [],
    });
    const fewHigh = summaryWithSecurity("beta", {
      status: "available",
      stale: false,
      partial: false,
      open_count: 2,
      critical_count: 0,
      high_count: 2,
      medium_count: 0,
      low_count: 0,
      unknown_count: 0,
      highest_severity: "high",
      distinct_cve_count: 0,
      fix_available_count: 0,
      scanners: [],
    });
    const clean = summaryWithSecurity("delta", {
      status: "available",
      stale: false,
      partial: false,
      open_count: 0,
      critical_count: 0,
      high_count: 0,
      medium_count: 0,
      low_count: 0,
      unknown_count: 0,
      distinct_cve_count: 0,
      fix_available_count: 0,
      scanners: [],
    });
    const denied = summaryWithSecurity("epsilon", {
      status: "permission_denied",
      stale: false,
      partial: false,
      open_count: 0,
      critical_count: 0,
      high_count: 0,
      medium_count: 0,
      low_count: 0,
      unknown_count: 0,
      distinct_cve_count: 0,
      fix_available_count: 0,
      scanners: [],
    });

    expect(formatRepoSecurityBreakdown(critical.security!)).toBe("2 vulnerabilities · 1 critical · 1 high");
    const sorted = [denied, clean, fewHigh, manyHigh, critical].sort(compareRepoSecurity);
    expect(sorted.map((s) => s.name)).toEqual(["alpha", "gamma", "beta", "delta", "epsilon"]);
  });

  it("filters by vulnerabilities, CVE, fix availability, and multi-select severities", () => {
    const withCVEAndFix = summaryWithSecurity("alpha", {
      status: "available",
      stale: false,
      partial: false,
      open_count: 2,
      critical_count: 1,
      high_count: 0,
      medium_count: 1,
      low_count: 0,
      unknown_count: 0,
      highest_severity: "critical",
      distinct_cve_count: 1,
      fix_available_count: 1,
      scanners: [],
    });
    const noCVE = summaryWithSecurity("beta", {
      status: "available",
      stale: false,
      partial: false,
      open_count: 1,
      critical_count: 0,
      high_count: 1,
      medium_count: 0,
      low_count: 0,
      unknown_count: 0,
      highest_severity: "high",
      distinct_cve_count: 0,
      fix_available_count: 0,
      scanners: [],
    });
    const unsupported = summaryWithSecurity("gamma", {
      status: "unsupported",
      stale: false,
      partial: false,
      open_count: 0,
      critical_count: 0,
      high_count: 0,
      medium_count: 0,
      low_count: 0,
      unknown_count: 0,
      distinct_cve_count: 0,
      fix_available_count: 0,
      scanners: [],
    });

    expect(
      matchesSecurityFilters(withCVEAndFix, {
        hasVulnerabilities: true,
        hasCVE: true,
        fixAvailable: true,
        severities: ["critical", "low"],
      }),
    ).toBe(true);
    expect(
      matchesSecurityFilters(noCVE, {
        hasVulnerabilities: true,
        hasCVE: true,
        fixAvailable: false,
        severities: [],
      }),
    ).toBe(false);
    expect(
      matchesSecurityFilters(noCVE, {
        hasVulnerabilities: false,
        hasCVE: false,
        fixAvailable: false,
        severities: ["high", "critical"],
      }),
    ).toBe(true);
    expect(
      matchesSecurityFilters(unsupported, {
        hasVulnerabilities: true,
        hasCVE: false,
        fixAvailable: false,
        severities: [],
      }),
    ).toBe(false);
  });

  it("distinguishes partial coverage and unavailable states in portfolio aggregation", () => {
    const synced = summaryWithSecurity("alpha", {
      status: "available",
      stale: false,
      partial: false,
      open_count: 3,
      critical_count: 1,
      high_count: 2,
      medium_count: 0,
      low_count: 0,
      unknown_count: 0,
      highest_severity: "critical",
      distinct_cve_count: 2,
      fix_available_count: 1,
      scanners: [],
    });
    const denied = summaryWithSecurity("beta", {
      status: "permission_denied",
      stale: false,
      partial: false,
      open_count: 0,
      critical_count: 0,
      high_count: 0,
      medium_count: 0,
      low_count: 0,
      unknown_count: 0,
      distinct_cve_count: 0,
      fix_available_count: 0,
      scanners: [],
    });

    const partialAgg = summarizePortfolioSecurity([synced, denied]);
    expect(partialAgg.hasAnyData).toBe(true);
    expect(partialAgg.isPartial).toBe(true);
    expect(partialAgg.openVulnerabilities).toBe(3);
    expect(partialAgg.affectedRepos).toBe(1);
    expect(portfolioSecurityDetail(partialAgg, 2)).toBe("partial");
    expect(portfolioSecurityTooltip(partialAgg, 2)).toContain("1 no access");

    const unavailableAgg = summarizePortfolioSecurity([denied]);
    expect(unavailableAgg.hasAnyData).toBe(false);
    expect(portfolioSecurityDetail(unavailableAgg, 1)).toBe("no access");
  });
});
