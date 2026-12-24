import { caseFold } from "unicode-case-folding";

import { authorName } from "../../utils/author-name.js";
import type { Action } from "./types.js";
import type { ActivityItem, ActivitySubject, Issue, PullRequest, WorkspaceActivitySubject } from "../../api/types.js";
import type { RepositoryKey } from "../../api/repository-key.js";

export type ParsedQuery =
  | { scope: "command"; query: string }
  | { scope: "items"; query: string }
  | { scope: "pr"; query: string }
  | { scope: "issue"; query: string }
  | { scope: "repo"; query: string }
  | { scope: "workspace"; query: string }
  | { scope: "all"; query: string };

export interface ParsedItemNumberQuery {
  number: number;
  explicitHash: boolean;
  repoHint: string;
}

export interface PaletteRepoEntry {
  /** Canonical filter value for `setGlobalRepo` (`provider|host/repo_path`), or `""` for "All repositories". */
  filterValue: string;
  provider: string;
  platformHost?: string | undefined;
  repositoryKey?: RepositoryKey | undefined;
  owner: string;
  name: string;
  repoPath: string;
  label: string;
  isPrivate?: boolean | undefined;
  isAll?: boolean | undefined;
}

export interface PaletteWorkspaceEntry {
  id: string;
  repoPath: string;
  itemType?: string | undefined;
  itemNumber?: number | undefined;
  title: string;
  branch?: string | undefined;
  status: string;
  agentState?: string | undefined;
  updatedAt?: string | undefined;
}

export interface GroupResultsInput {
  commands: Action[];
  pulls: PullRequest[];
  issues: Issue[];
  repos?: readonly PaletteRepoEntry[];
  workspaces?: readonly PaletteWorkspaceEntry[];
  activeRepoFilter?: string | undefined;
  parsed: ParsedQuery;
}

export interface GroupedResults {
  commands: Action[];
  pulls: PullRequest[];
  issues: Issue[];
  repos: PaletteRepoEntry[];
  workspaces: PaletteWorkspaceEntry[];
}

export const PALETTE_GROUP_CAP = 10;

export function parsePaletteQuery(input: string): ParsedQuery {
  if (input.startsWith(">")) {
    return { scope: "command", query: input.slice(1).trim() };
  }
  if (input.startsWith("pr:")) {
    return { scope: "pr", query: input.slice(3).trim() };
  }
  if (input.startsWith("issue:")) {
    return { scope: "issue", query: input.slice(6).trim() };
  }
  if (input.startsWith("repo:")) {
    return { scope: "repo", query: input.slice(5).trim() };
  }
  if (input.startsWith("@")) {
    return { scope: "repo", query: input.slice(1).trim() };
  }
  if (input.startsWith("ws:")) {
    return { scope: "workspace", query: input.slice(3).trim() };
  }
  if (input.startsWith("#")) {
    const rest = input.slice(1).trim();
    // Preserve `#1234` so exact number lookups stay marked `explicitHash: true`.
    const num = parsePositiveInt(rest);
    return { scope: "items", query: num !== null ? `#${num}` : rest };
  }
  return { scope: "all", query: input.trim() };
}

function parsePositiveInt(digits: string): number | null {
  if (digits.length === 0) return null;
  for (let i = 0; i < digits.length; i++) {
    const code = digits.charCodeAt(i);
    if (code < 48 || code > 57) return null;
  }
  const value = Number(digits);
  if (!Number.isSafeInteger(value) || value <= 0) return null;
  return value;
}

/**
 * Recognizes direct item-number lookups: `1234`, `#1234`, `repo#1234`, or
 * `owner/repo#1234`. Returns null for free-text queries.
 */
export function parseItemNumberQuery(raw: string): ParsedItemNumberQuery | null {
  const query = raw.trim();
  if (query.length === 0) return null;

  const hashIdx = query.indexOf("#");
  if (hashIdx >= 0) {
    // Reject extra whitespace or second `#` so prose containing a hash falls back to text search.
    if (query.indexOf("#", hashIdx + 1) >= 0) return null;
    for (let i = 0; i < query.length; i++) {
      if (query.charCodeAt(i) <= 32) return null;
    }
    const number = parsePositiveInt(query.slice(hashIdx + 1));
    if (number === null) return null;
    return {
      number,
      explicitHash: true,
      repoHint: query.slice(0, hashIdx).toLowerCase(),
    };
  }

  const number = parsePositiveInt(query);
  if (number === null) return null;
  return { number, explicitHash: false, repoHint: "" };
}

export function paletteItemKey(item: PullRequest | Issue): string {
  const provider = item.repo?.provider ?? "";
  const platformHost = item.repo?.platform_host ?? "";
  const repoPath = item.repo?.repo_path ?? `${item.repo_owner ?? ""}/${item.repo_name ?? ""}`;
  return `${provider}|${platformHost}|${repoPath}#${item.Number}`;
}

export function itemRepoSearchText(item: PullRequest | Issue): string {
  const parts: string[] = [];
  if (item.repo?.repo_path) parts.push(item.repo.repo_path);
  if (item.repo_owner || item.repo_name) parts.push(`${item.repo_owner ?? ""}/${item.repo_name ?? ""}`);
  if (item.repo?.owner || item.repo?.name) parts.push(`${item.repo.owner}/${item.repo.name}`);
  return parts.join(" ").toLowerCase();
}

export function repoHintMatchRank(item: PullRequest | Issue, repoHint: string): number {
  const hint = repoHint.trim().toLowerCase();
  if (!hint) return 3;
  const fullPaths = new Set<string>();
  const repoNames = new Set<string>();
  const addPath = (path: string | undefined) => {
    const clean = path?.trim().toLowerCase();
    if (!clean) return;
    fullPaths.add(clean);
    const last = clean.split("/").pop();
    if (last) repoNames.add(last);
  };
  addPath(item.repo?.repo_path);
  if (item.repo_owner || item.repo_name) addPath(`${item.repo_owner ?? ""}/${item.repo_name ?? ""}`);
  if (item.repo?.owner || item.repo?.name) addPath(`${item.repo.owner}/${item.repo.name}`);
  if (item.repo?.name) repoNames.add(item.repo.name.trim().toLowerCase());
  if (item.repo_name) repoNames.add(item.repo_name.trim().toLowerCase());

  if (fullPaths.has(hint)) return 3;
  if (!hint.includes("/") && repoNames.has(hint)) return 2;
  if (itemRepoSearchText(item).includes(hint)) return 1;
  return 0;
}

export function itemMatchesRepoHint(item: PullRequest | Issue, repoHint: string): boolean {
  if (!repoHint) return true;
  return repoHintMatchRank(item, repoHint) > 0;
}

function isWordBoundaryChar(code: number): boolean {
  // space, '/', '-', '_', '.', ':', '#'
  return code === 32 || code === 47 || code === 45 || code === 95 || code === 46 || code === 58 || code === 35;
}

/**
 * Word-boundary fuzzy scorer inspired by cmdk's `commandScore`:
 * - Exact match: 1.0
 * - Prefix match: 0.96
 * - Word-boundary contiguous substring: 0.88..0.93
 * - Mid-word contiguous substring: 0.72
 * - Ordered character subsequence with word-start & consecutive bonuses: 0.25..0.68
 * Returns 0 when the needle does not match.
 */
export function scorePaletteText(rawText: string, rawNeedle: string, options?: { allowFuzzy?: boolean }): number {
  const allowFuzzy = options?.allowFuzzy ?? true;
  const needle = caseFold(rawNeedle.trim());
  if (needle.length === 0) return 1;
  const text = caseFold(rawText);
  if (text.length === 0 || needle.length > text.length) return 0;

  if (text === needle) return 1;
  if (text.startsWith(needle)) return 0.96;

  const subIdx = text.indexOf(needle);
  if (subIdx >= 0) {
    const atBoundary = subIdx === 0 || isWordBoundaryChar(text.charCodeAt(subIdx - 1));
    if (atBoundary) {
      // Favor earlier boundary matches slightly.
      return Math.max(0.84, 0.93 - Math.min(subIdx, 30) * 0.002);
    }
    return 0.72;
  }

  // Fuzzy subsequence matching: require >= 2 chars to avoid noisy single-char jumps
  // (single-char queries already matched via substring above if present).
  if (!allowFuzzy || needle.length < 2) return 0;

  let textIdx = 0;
  let score = 0;
  let consecutive = 0;
  let boundariesHit = 0;
  let lastMatchIdx = -1;

  for (let ni = 0; ni < needle.length; ni++) {
    const ch = needle[ni]!;
    // Prefer a word-boundary match for this character when one exists.
    let found = -1;
    let firstFound = -1;
    for (let ti = textIdx; ti < text.length; ti++) {
      if (text[ti] !== ch) continue;
      if (firstFound === -1) firstFound = ti;
      if (ti === 0 || ti === lastMatchIdx + 1 || isWordBoundaryChar(text.charCodeAt(ti - 1))) {
        found = ti;
        break;
      }
    }
    if (found === -1) found = firstFound;
    if (found === -1) return 0;

    const isBoundary = found === 0 || isWordBoundaryChar(text.charCodeAt(found - 1));
    if (found === lastMatchIdx + 1) {
      consecutive++;
      score += 0.8 + Math.min(consecutive, 4) * 0.05;
    } else if (isBoundary) {
      consecutive = 0;
      boundariesHit++;
      score += 0.9;
    } else {
      consecutive = 0;
      const gap = lastMatchIdx === -1 ? found : found - lastMatchIdx - 1;
      score += Math.max(0.1, 0.45 - gap * 0.04);
    }
    lastMatchIdx = found;
    textIdx = found + 1;
  }

  // Reject scattered mid-word noise: at least one boundary or consecutive run must hit.
  if (boundariesHit === 0 && consecutive === 0 && needle.length >= 3) return 0;

  const normalized = score / needle.length;
  return Math.max(0.2, Math.min(0.68, normalized * 0.68));
}

function scoreMultiField(fields: readonly string[], query: string, allowFuzzy = true): number {
  const tokens = query.trim().split(/\s+/).filter(Boolean);
  if (tokens.length === 0) return 1;

  // Full query against best single field first.
  let fullBest = 0;
  for (let i = 0; i < fields.length; i++) {
    const field = fields[i];
    if (!field) continue;
    const weight = i === 0 ? 1 : 0.92;
    const s = scorePaletteText(field, query, { allowFuzzy }) * weight;
    if (s > fullBest) fullBest = s;
  }
  if (tokens.length === 1) return fullBest;

  // Multi-token AND match: every token must match at least one field.
  let tokenSum = 0;
  for (const token of tokens) {
    let best = 0;
    for (let i = 0; i < fields.length; i++) {
      const field = fields[i];
      if (!field) continue;
      const weight = i === 0 ? 1 : 0.92;
      const s = scorePaletteText(field, token, { allowFuzzy }) * weight;
      if (s > best) best = s;
    }
    if (best === 0) return 0;
    tokenSum += best;
  }
  return Math.max(fullBest, (tokenSum / tokens.length) * 0.95);
}

function rankByScore<T>(items: readonly T[], scoreOf: (item: T) => number, limit = PALETTE_GROUP_CAP): T[] {
  const scored: Array<{ item: T; score: number; index: number }> = [];
  for (let i = 0; i < items.length; i++) {
    const item = items[i]!;
    const score = scoreOf(item);
    if (score <= 0) continue;
    scored.push({ item, score, index: i });
  }
  scored.sort((a, b) => b.score - a.score || a.index - b.index);
  return scored.slice(0, limit).map((entry) => entry.item);
}

function matchItem(item: PullRequest | Issue, query: string, parsedNum: ParsedItemNumberQuery | null): boolean {
  if (parsedNum !== null && parsedNum.explicitHash) {
    return item.Number === parsedNum.number && itemMatchesRepoHint(item, parsedNum.repoHint);
  }
  const tokens = query.split(/\s+/).filter(Boolean);
  if (tokens.length === 0) return true;
  const numberTag = `#${item.Number}`;
  const titleFolded = caseFold(item.Title ?? "");
  const repoText = itemRepoSearchText(item);
  const authorLower = [item.Author, authorName(item, item.repo)].join(" ").toLowerCase();

  return tokens.every((token) => {
    const lower = token.toLowerCase();
    const folded = caseFold(token);
    return (
      numberTag.includes(lower) ||
      titleFolded.includes(folded) ||
      repoText.includes(lower) ||
      authorLower.includes(lower)
    );
  });
}

function isItemOpen(item: PullRequest | Issue): boolean {
  return (item.State ?? "").toLowerCase() === "open";
}

function itemMatchesActiveRepo(item: PullRequest | Issue, activeRepoFilter: string | undefined): boolean {
  if (!activeRepoFilter) return false;
  const provider = (item.repo?.provider ?? "").toLowerCase();
  const host = (item.repo?.platform_host ?? "").toLowerCase();
  const repoPath = (item.repo?.repo_path ?? `${item.repo_owner ?? ""}/${item.repo_name ?? ""}`).toLowerCase();
  const hostPath = host ? `${host}/${repoPath}` : repoPath;
  const canonical = `${provider}|${hostPath}`;
  const selected = activeRepoFilter
    .split(",")
    .map((part) => part.trim().toLowerCase())
    .filter(Boolean);
  return selected.some((entry) => {
    // Provider-qualified selections (`provider|host/owner/repo`) must match
    // provider, host, and path exactly so identical paths on other providers
    // or hosts never borrow the active-repo boost.
    if (entry.includes("|")) return entry === canonical;
    // Host-qualified selections without provider (`host/owner/repo`) match host + path;
    // bare `owner/repo` matches repoPath only.
    return entry === hostPath || entry === repoPath;
  });
}

function numericItemTier(
  item: PullRequest | Issue,
  parsedNum: ParsedItemNumberQuery,
  activeRepoFilter: string | undefined,
): number {
  const exactNumber = item.Number === parsedNum.number;
  const open = isItemOpen(item);
  const activeBoost = itemMatchesActiveRepo(item, activeRepoFilter) ? 0 : 1;
  const stateTier = (open ? 0 : 2) + activeBoost;
  if (parsedNum.repoHint !== "") {
    // Exact full path (3) > exact repo name (2) > substring (1) > none (0),
    // ranked ahead of open/closed state so `acme/forge#12` beats `acme/forge-docs#12`.
    const hintRank = repoHintMatchRank(item, parsedNum.repoHint);
    return (exactNumber ? 0 : 16) + (3 - hintRank) * 4 + stateTier;
  }
  return (exactNumber ? 0 : 4) + stateTier;
}

function titleMatchesQuery(item: PullRequest | Issue, query: string): boolean {
  const tokens = query.trim().split(/\s+/).filter(Boolean);
  if (tokens.length === 0) return false;
  const titleFolded = caseFold(item.Title ?? "");
  return tokens.every((token) => titleFolded.includes(caseFold(token)));
}

/**
 * Deduplicates PR/issue candidates and lifts exact item-number matches (exact
 * repo hint precision first, then open items, then active repo filter) or
 * Unicode case-folded title matches above metadata-only matches, preserving
 * source order within tiers.
 */
export function rankPaletteItems<T extends PullRequest | Issue>(
  items: readonly T[],
  query: string,
  limit = PALETTE_GROUP_CAP,
  activeRepoFilter?: string,
): T[] {
  const deduped: T[] = [];
  const seen = new Set<string>();
  for (const item of items) {
    const key = paletteItemKey(item);
    if (seen.has(key)) continue;
    seen.add(key);
    deduped.push(item);
  }

  const parsedNum = parseItemNumberQuery(query);
  if (parsedNum === null) {
    return deduped
      .sort((a, b) => {
        const titleDiff = Number(titleMatchesQuery(b, query)) - Number(titleMatchesQuery(a, query));
        if (titleDiff !== 0) return titleDiff;
        if (!activeRepoFilter) return 0;
        return Number(itemMatchesActiveRepo(b, activeRepoFilter)) - Number(itemMatchesActiveRepo(a, activeRepoFilter));
      })
      .slice(0, limit);
  }

  // Array.prototype.sort is stable in ES2019+, preserving server recency within each tier.
  return deduped
    .sort((a, b) => numericItemTier(a, parsedNum, activeRepoFilter) - numericItemTier(b, parsedNum, activeRepoFilter))
    .slice(0, limit);
}

export type MixedPaletteItem = { kind: "pull"; item: PullRequest } | { kind: "issue"; item: Issue };

/**
 * Ranks PRs and issues together for numeric queries so an open exact-number
 * issue is promoted above a closed/merged PR or title-only substring PR match.
 */
export function rankMixedPaletteItems(
  pulls: readonly PullRequest[],
  issues: readonly Issue[],
  query: string,
  limit = PALETTE_GROUP_CAP * 2,
  activeRepoFilter?: string,
): MixedPaletteItem[] {
  const combined: MixedPaletteItem[] = [
    ...pulls.map<MixedPaletteItem>((item) => ({ kind: "pull", item })),
    ...issues.map<MixedPaletteItem>((item) => ({ kind: "issue", item })),
  ];
  const parsedNum = parseItemNumberQuery(query);
  if (parsedNum === null) return combined.slice(0, limit);
  return combined
    .sort(
      (a, b) =>
        numericItemTier(a.item, parsedNum, activeRepoFilter) - numericItemTier(b.item, parsedNum, activeRepoFilter),
    )
    .slice(0, limit);
}

/**
 * Resolves a `repo#number` hint against known repository catalog entries into
 * canonical `provider|host/repo_path` filter values so server queries filter
 * before `LIMIT`. Returns `undefined` when no hint is present or when no known
 * repository matches (caller still applies strict client-side hint filtering).
 */
export function matchingRepoFilterValues(repos: readonly PaletteRepoEntry[], repoHint: string): string | undefined {
  const hint = repoHint.trim().toLowerCase();
  if (!hint) return undefined;
  const exactPaths: string[] = [];
  const exactNames: string[] = [];
  const substrings: string[] = [];
  for (const repo of repos) {
    if (repo.isAll || !repo.filterValue) continue;
    const repoPath = repo.repoPath.trim().toLowerCase();
    const ownerName = `${repo.owner}/${repo.name}`.trim().toLowerCase();
    const name = repo.name.trim().toLowerCase();
    if (repoPath === hint || ownerName === hint) {
      exactPaths.push(repo.filterValue);
    } else if (!hint.includes("/") && name === hint) {
      exactNames.push(repo.filterValue);
    } else if (`${repoPath} ${ownerName} ${name}`.includes(hint)) {
      substrings.push(repo.filterValue);
    }
  }
  const preferred = exactPaths.length > 0 ? exactPaths : exactNames.length > 0 ? exactNames : substrings;
  if (preferred.length === 0) return undefined;
  return Array.from(new Set(preferred)).join(",");
}

/**
 * Builds lightweight local PR and issue candidates from already-loaded Activity
 * rows so `Cmd-K` returns 0ms matches on Activity even before `/pulls` or
 * `/issues` have been visited. Deduplicated behind any richer objects already
 * in `loadedPulls` / `loadedIssues`.
 */
export function collectLocalPaletteItems(input: {
  loadedPulls: readonly PullRequest[];
  loadedIssues: readonly Issue[];
  activityItems?: readonly ActivityItem[];
  itemActivity?: readonly ActivitySubject[];
  workspaceActivity?: readonly WorkspaceActivitySubject[];
}): { pulls: PullRequest[]; issues: Issue[] } {
  const pulls: PullRequest[] = [...input.loadedPulls];
  const issues: Issue[] = [...input.loadedIssues];
  const seenPulls = new Set<string>(pulls.map(paletteItemKey));
  const seenIssues = new Set<string>(issues.map(paletteItemKey));

  const addCandidate = (candidate: {
    itemType: string;
    number: number;
    title: string;
    state: string;
    author: string;
    url: string;
    updatedAt: string;
    repo: ActivitySubject["repo"] | PullRequest["repo"] | undefined;
    owner: string;
    name: string;
    platformHost?: string | undefined;
  }): void => {
    if (candidate.number <= 0 || !candidate.repo) return;
    if (candidate.itemType !== "pr" && candidate.itemType !== "issue") return;
    const base = {
      ID: candidate.number,
      RepoID: 0,
      Number: candidate.number,
      URL: candidate.url,
      Title: candidate.title,
      Author: candidate.author,
      State: candidate.state || "open",
      CreatedAt: candidate.updatedAt,
      UpdatedAt: candidate.updatedAt,
      LastActivityAt: candidate.updatedAt,
      repo_owner: candidate.repo.owner || candidate.owner,
      repo_name: candidate.repo.name || candidate.name,
      platform_host: candidate.repo.platform_host || candidate.platformHost || "",
      repo: candidate.repo,
    };
    if (candidate.itemType === "pr") {
      const pr = { ...base, IsDraft: false } as unknown as PullRequest;
      const key = paletteItemKey(pr);
      if (seenPulls.has(key)) return;
      seenPulls.add(key);
      pulls.push(pr);
    } else {
      const issue = base as unknown as Issue;
      const key = paletteItemKey(issue);
      if (seenIssues.has(key)) return;
      seenIssues.add(key);
      issues.push(issue);
    }
  };

  for (const subject of input.itemActivity ?? []) {
    addCandidate({
      itemType: subject.item_type,
      number: subject.item_number,
      title: subject.item_title,
      state: subject.item_state,
      author: subject.item_author ?? "",
      url: subject.item_url,
      updatedAt: subject.activity_at,
      repo: subject.repo,
      owner: subject.repo_owner,
      name: subject.repo_name,
      platformHost: subject.platform_host,
    });
  }

  for (const subject of input.workspaceActivity ?? []) {
    addCandidate({
      itemType: subject.item_type,
      number: subject.item_number,
      title: subject.item_title,
      state: subject.item_state,
      author: subject.item_author ?? "",
      url: subject.item_url,
      updatedAt: subject.activity_at,
      repo: subject.repo,
      owner: subject.repo_owner,
      name: subject.repo_name,
      platformHost: subject.platform_host,
    });
  }

  for (const item of input.activityItems ?? []) {
    addCandidate({
      itemType: item.item_type,
      number: item.item_number,
      title: item.item_title,
      state: item.item_state,
      author: item.item_author ?? item.author ?? "",
      url: item.item_url || item.activity_url || "",
      updatedAt: item.item_last_activity_at || item.created_at,
      repo: item.repo,
      owner: item.repo_owner,
      name: item.repo_name,
      platformHost: item.platform_host,
    });
  }

  return { pulls, issues };
}

export function groupResults(input: GroupResultsInput): GroupedResults {
  const { commands, pulls, issues, repos = [], workspaces = [], activeRepoFilter, parsed } = input;
  const query = parsed.query.trim();
  const allMatch = query.length === 0;
  const parsedNum = allMatch ? null : parseItemNumberQuery(query);

  const allowFuzzyCommands = parsed.scope === "command";
  const filteredCommands = allMatch
    ? commands.slice(0, PALETTE_GROUP_CAP)
    : rankByScore(
        commands,
        (action) => scoreMultiField([action.label, action.id], query, allowFuzzyCommands),
        PALETTE_GROUP_CAP,
      );

  const filteredPulls = allMatch
    ? pulls.slice(0, PALETTE_GROUP_CAP)
    : rankPaletteItems(
        pulls.filter((p) => matchItem(p, query, parsedNum)),
        query,
        PALETTE_GROUP_CAP,
        activeRepoFilter,
      );

  const filteredIssues = allMatch
    ? issues.slice(0, PALETTE_GROUP_CAP)
    : rankPaletteItems(
        issues.filter((i) => matchItem(i, query, parsedNum)),
        query,
        PALETTE_GROUP_CAP,
        activeRepoFilter,
      );

  const filteredRepos = allMatch
    ? repos.slice(0, PALETTE_GROUP_CAP)
    : rankByScore(
        repos,
        (repo) => scoreMultiField([repo.label, repo.repoPath, repo.name, repo.owner, repo.platformHost ?? ""], query),
        PALETTE_GROUP_CAP,
      );

  const filteredWorkspaces = allMatch
    ? workspaces.slice(0, PALETTE_GROUP_CAP)
    : rankByScore(
        workspaces,
        (ws) =>
          scoreMultiField(
            [ws.title, ws.branch ?? "", ws.itemNumber ? `#${ws.itemNumber}` : "", ws.repoPath, ws.id],
            query,
          ),
        PALETTE_GROUP_CAP,
      );

  switch (parsed.scope) {
    case "command":
      return { commands: filteredCommands, pulls: [], issues: [], repos: [], workspaces: [] };
    case "items":
      return { commands: [], pulls: filteredPulls, issues: filteredIssues, repos: [], workspaces: [] };
    case "pr":
      return { commands: [], pulls: filteredPulls, issues: [], repos: [], workspaces: [] };
    case "issue":
      return { commands: [], pulls: [], issues: filteredIssues, repos: [], workspaces: [] };
    case "repo":
      return { commands: [], pulls: [], issues: [], repos: filteredRepos, workspaces: [] };
    case "workspace":
      return { commands: [], pulls: [], issues: [], repos: [], workspaces: filteredWorkspaces };
    case "all":
      // Empty default view keeps repos and workspaces behind `@` / `ws:` (or a
      // typed query) so Recents, PRs/Issues, and top Commands stay clean.
      return {
        commands: filteredCommands,
        pulls: filteredPulls,
        issues: filteredIssues,
        repos: allMatch ? [] : filteredRepos,
        workspaces: allMatch ? [] : filteredWorkspaces,
      };
  }
}
