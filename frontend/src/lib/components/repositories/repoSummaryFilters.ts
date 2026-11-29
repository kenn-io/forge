import { ALL_SECURITY_SEVERITIES, type RepoFilter, type RepoSort, type SecuritySeverity } from "./repoSummary.js";

const storageKey = "kenn-forge:repoSummaryFilters";

const validFilters = new Set<RepoFilter>(["all", "prs", "issues", "stale"]);
const validSorts = new Set<RepoSort>(["name", "open-prs", "open-issues", "activity", "stale", "security"]);
const validSeverities = new Set<SecuritySeverity>(ALL_SECURITY_SEVERITIES);

export interface RepoSummaryFilters {
  searchQuery: string;
  activeFilter: RepoFilter;
  sortMode: RepoSort;
  hasVulnerabilities: boolean;
  hasCVE: boolean;
  fixAvailable: boolean;
  severities: SecuritySeverity[];
}

export const defaultRepoSummaryFilters: RepoSummaryFilters = {
  searchQuery: "",
  activeFilter: "all",
  sortMode: "name",
  hasVulnerabilities: false,
  hasCVE: false,
  fixAvailable: false,
  severities: [],
};

function getStorage(): Storage | null {
  try {
    return typeof localStorage === "undefined" ? null : localStorage;
  } catch {
    return null;
  }
}

function normalizeSeverities(value: unknown): SecuritySeverity[] {
  if (!Array.isArray(value)) return [];
  const seen = new Set<SecuritySeverity>();
  for (const item of value) {
    if (typeof item === "string" && validSeverities.has(item as SecuritySeverity)) {
      seen.add(item as SecuritySeverity);
    }
  }
  return ALL_SECURITY_SEVERITIES.filter((severity) => seen.has(severity));
}

function normalizeFilters(value: unknown): RepoSummaryFilters {
  if (typeof value !== "object" || value === null) {
    return { ...defaultRepoSummaryFilters, severities: [] };
  }
  const candidate = value as Partial<RepoSummaryFilters>;
  return {
    searchQuery:
      typeof candidate.searchQuery === "string" ? candidate.searchQuery : defaultRepoSummaryFilters.searchQuery,
    activeFilter:
      candidate.activeFilter && validFilters.has(candidate.activeFilter)
        ? candidate.activeFilter
        : defaultRepoSummaryFilters.activeFilter,
    sortMode:
      candidate.sortMode && validSorts.has(candidate.sortMode)
        ? candidate.sortMode
        : defaultRepoSummaryFilters.sortMode,
    hasVulnerabilities: candidate.hasVulnerabilities === true,
    hasCVE: candidate.hasCVE === true,
    fixAvailable: candidate.fixAvailable === true,
    severities: normalizeSeverities(candidate.severities),
  };
}

export function loadRepoSummaryFilters(): RepoSummaryFilters {
  const storage = getStorage();
  if (!storage) return { ...defaultRepoSummaryFilters, severities: [] };

  try {
    return normalizeFilters(JSON.parse(storage.getItem(storageKey) ?? "null"));
  } catch {
    return { ...defaultRepoSummaryFilters, severities: [] };
  }
}

export function saveRepoSummaryFilters(filters: RepoSummaryFilters): void {
  const storage = getStorage();
  if (!storage) return;

  try {
    storage.setItem(storageKey, JSON.stringify(normalizeFilters(filters)));
  } catch {
    // Storage blocked - filters still work for the current page instance.
  }
}
