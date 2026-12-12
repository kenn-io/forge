import { Setting } from "@kenn-io/kit-ui";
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

let unsavedSetting: Setting<RepoSummaryFilters> | undefined;

function repoSummaryFiltersSetting(): Setting<RepoSummaryFilters> {
  return new Setting(
    storageKey,
    { ...defaultRepoSummaryFilters, severities: [] },
    {
      parse(text) {
        try {
          return normalizeFilters(JSON.parse(text));
        } catch {
          return undefined;
        }
      },
      format: (value) => JSON.stringify(normalizeFilters(value)),
    },
  );
}

export function loadRepoSummaryFilters(): RepoSummaryFilters {
  return (unsavedSetting ?? repoSummaryFiltersSetting()).value;
}

export function saveRepoSummaryFilters(filters: RepoSummaryFilters): void {
  const setting = repoSummaryFiltersSetting();
  unsavedSetting = setting.set(filters) ? undefined : setting;
}
