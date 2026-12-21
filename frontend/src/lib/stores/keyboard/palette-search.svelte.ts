import { caseFold } from "unicode-case-folding";

import type { Action } from "./types.js";
import type { Issue, PullRequest } from "../../api/types.js";

export type ParsedQuery =
  | { scope: "command"; query: string }
  | { scope: "pr"; query: string }
  | { scope: "issue"; query: string }
  | { scope: "all"; query: string }
  | { scope: "reserved"; query: "" };

export interface ParsedItemNumberQuery {
  number: number;
  explicitHash: boolean;
  repoHint: string;
}

export interface GroupResultsInput {
  commands: Action[];
  pulls: PullRequest[];
  issues: Issue[];
  parsed: ParsedQuery;
}

export interface GroupedResults {
  commands: Action[];
  pulls: PullRequest[];
  issues: Issue[];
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
  if (input.startsWith("repo:") || input.startsWith("ws:")) {
    return { scope: "reserved", query: "" };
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

export function itemMatchesRepoHint(item: PullRequest | Issue, repoHint: string): boolean {
  if (!repoHint) return true;
  return itemRepoSearchText(item).includes(repoHint.toLowerCase());
}

function matchAction(action: Action, needle: string): boolean {
  return action.id.toLowerCase().includes(needle) || action.label.toLowerCase().includes(needle);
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
  const authorLower = (item.Author ?? "").toLowerCase();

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

/**
 * Deduplicates PR/issue candidates and lifts exact item-number matches (open
 * items first) above substring matches, preserving source order within tiers.
 */
export function rankPaletteItems<T extends PullRequest | Issue>(
  items: readonly T[],
  query: string,
  limit = PALETTE_GROUP_CAP,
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
    return deduped.slice(0, limit);
  }

  const tierOf = (item: T): number => {
    const exactNumber = item.Number === parsedNum.number;
    const repoMatch = parsedNum.repoHint === "" || itemMatchesRepoHint(item, parsedNum.repoHint);
    const open = isItemOpen(item);
    if (exactNumber && repoMatch) return open ? 0 : 1;
    if (exactNumber) return open ? 2 : 3;
    return open ? 4 : 5;
  };

  // Array.prototype.sort is stable in ES2019+, preserving server recency within each tier.
  return deduped.sort((a, b) => tierOf(a) - tierOf(b)).slice(0, limit);
}

function filterCap<T>(items: T[], predicate: (item: T) => boolean): T[] {
  const out: T[] = [];
  for (const item of items) {
    if (!predicate(item)) continue;
    out.push(item);
    if (out.length >= PALETTE_GROUP_CAP) break;
  }
  return out;
}

export function groupResults(input: GroupResultsInput): GroupedResults {
  const { commands, pulls, issues, parsed } = input;
  if (parsed.scope === "reserved") {
    return { commands: [], pulls: [], issues: [] };
  }

  const needle = parsed.query.toLowerCase();
  const allMatch = needle.length === 0;
  const parsedNum = allMatch ? null : parseItemNumberQuery(parsed.query);

  const filteredCommands = allMatch
    ? commands.slice(0, PALETTE_GROUP_CAP)
    : filterCap(commands, (a) => matchAction(a, needle));
  const filteredPulls = allMatch
    ? pulls.slice(0, PALETTE_GROUP_CAP)
    : rankPaletteItems(
        pulls.filter((p) => matchItem(p, parsed.query, parsedNum)),
        parsed.query,
        PALETTE_GROUP_CAP,
      );
  const filteredIssues = allMatch
    ? issues.slice(0, PALETTE_GROUP_CAP)
    : rankPaletteItems(
        issues.filter((i) => matchItem(i, parsed.query, parsedNum)),
        parsed.query,
        PALETTE_GROUP_CAP,
      );

  switch (parsed.scope) {
    case "command":
      return { commands: filteredCommands, pulls: [], issues: [] };
    case "pr":
      return { commands: [], pulls: filteredPulls, issues: [] };
    case "issue":
      return { commands: [], pulls: [], issues: filteredIssues };
    case "all":
      return {
        commands: filteredCommands,
        pulls: filteredPulls,
        issues: filteredIssues,
      };
  }
}
