// Free-text list search, mirroring internal/db/search_query.go so client-side
// filters (workspaces, worklists) and server-side filters (pulls, issues,
// activity) read a query the same way.
import { foldText } from "@kenn-io/kit-ui";
import { canonicalProvider, providerDefaultHost } from "../api/provider-routes.js";

export interface SearchTeam {
  readonly org: string;
  readonly slug: string;
}

export interface SearchQuery {
  include: string[];
  exclude: string[];
  includeTeams: SearchTeam[];
  excludeTeams: SearchTeam[];
}

export interface SearchTeamMember {
  readonly platform_host: string;
  readonly login: string;
}

export interface SearchTeamRoster {
  readonly members: readonly SearchTeamMember[];
  readonly incomplete?: boolean;
}

export type SearchTeamRosterLookup = (team: SearchTeam) => SearchTeamRoster | undefined;

export interface SearchTeamAuthorTarget {
  readonly provider?: string | null | undefined;
  readonly platformHost?: string | null | undefined;
  readonly author?: string | null | undefined;
}

export interface SearchTeamMatchContext {
  readonly target: SearchTeamAuthorTarget;
  readonly membersFor: SearchTeamRosterLookup;
}

// A half-open [start, end) range of UTF-16 offsets into the raw query.
export interface SearchQueryRange {
  start: number;
  end: number;
}

export interface SearchQueryHighlight extends SearchQueryRange {
  kind: "operator" | "team";
}

interface SearchToken extends SearchQueryRange {
  text: string;
  quoted: boolean;
  bang: boolean;
}

const TEAM_SEGMENT_PATTERN = /^[A-Za-z0-9_-]+$/;
const AUTHOR_SEGMENT_PATTERN = /^[A-Za-z0-9_-](?:[A-Za-z0-9._-]*[A-Za-z0-9_-])?(?:\[bot\])?$/i;

export function searchTeamKey(team: SearchTeam): string {
  return team.slug === "" ? team.org : `${team.org}/${team.slug}`;
}

export function searchQueryTeams(query: SearchQuery): SearchTeam[] {
  const seen = new Set<string>();
  const out: SearchTeam[] = [];
  for (const team of [...query.includeTeams, ...query.excludeTeams]) {
    const key = searchTeamKey(team);
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(team);
  }
  return out;
}

function parseSearchTeam(text: string): SearchTeam | null {
  if (!text.startsWith("@")) return null;
  const slash = text.indexOf("/", 1);
  if (slash === -1) {
    const org = text.slice(1);
    if (!AUTHOR_SEGMENT_PATTERN.test(org)) return null;
    return { org: org.toLowerCase(), slug: "" };
  }
  if (text.indexOf("/", slash + 1) !== -1) return null;
  const org = text.slice(1, slash);
  const slug = text.slice(slash + 1);
  if (!TEAM_SEGMENT_PATTERN.test(org) || !TEAM_SEGMENT_PATTERN.test(slug)) return null;
  return { org: org.toLowerCase(), slug: slug.toLowerCase() };
}

// Splits on unquoted whitespace. A quote opens a phrase only at the start of a
// token (after an optional "!"), so apostrophes inside words stay literal.
export function tokenizeSearchQuery(search: string): { tokens: SearchToken[]; unclosedQuote: boolean } {
  const tokens: SearchToken[] = [];
  let text = "";
  let quoted = false;
  let bang = false;
  let quote = "";
  let start = 0;
  let offset = 0;

  const flush = (end: number) => {
    if (text !== "" || quoted || bang) tokens.push({ text, quoted, bang, start, end });
    text = "";
    quoted = false;
    bang = false;
  };

  for (const ch of search) {
    const atStart = text === "" && !quoted;
    if (atStart && !bang && quote === "") start = offset;
    if (quote !== "") {
      if (ch === quote) quote = "";
      else text += ch;
    } else if (ch === "!" && atStart && !bang) {
      bang = true;
    } else if ((ch === '"' || ch === "'") && atStart) {
      quote = ch;
      quoted = true;
    } else if (/\s/.test(ch)) {
      flush(offset);
    } else {
      text += ch;
    }
    offset += ch.length;
  }
  const unclosedQuote = quote !== "";
  flush(offset);
  return { tokens, unclosedQuote };
}

interface AnalyzedSearchQuery {
  query: SearchQuery;
  highlights: SearchQueryHighlight[];
}

// A term is negated by a leading "!" or a preceding standalone uppercase "NOT"
// or "!" token. Quoted "NOT" and quoted "@org/team" are literal text, and a
// trailing operator with no term is ignored so partially typed queries keep
// matching. Highlight ranges come from the same pass so highlighting cannot
// disagree with filtering.
function analyzeSearchQuery(search: string): AnalyzedSearchQuery {
  const query: SearchQuery = { include: [], exclude: [], includeTeams: [], excludeTeams: [] };
  const highlights: SearchQueryHighlight[] = [];
  let negateNext = false;
  for (const tok of tokenizeSearchQuery(search).tokens) {
    if (!tok.quoted && tok.text === "NOT" && !tok.bang) {
      highlights.push({ start: tok.start, end: tok.end, kind: "operator" });
      negateNext = true;
      continue;
    }
    if (!tok.quoted && tok.text === "" && tok.bang) {
      highlights.push({ start: tok.start, end: tok.start + 1, kind: "operator" });
      negateNext = true;
      continue;
    }
    if (tok.text === "") continue;
    if (tok.bang) {
      highlights.push({ start: tok.start, end: tok.start + 1, kind: "operator" });
    }
    const negated = tok.bang || negateNext;
    const team = tok.quoted ? null : parseSearchTeam(tok.text);
    if (team !== null) {
      const teamStart = tok.bang ? tok.start + 1 : tok.start;
      highlights.push({ start: teamStart, end: tok.end, kind: "team" });
      (negated ? query.excludeTeams : query.includeTeams).push(team);
      negateNext = false;
      continue;
    }
    (negated ? query.exclude : query.include).push(tok.text.toLowerCase());
    negateNext = false;
  }
  return { query, highlights };
}

export function parseSearchQuery(search: string): SearchQuery {
  return analyzeSearchQuery(search).query;
}

// Ranges of the raw query that act as operators or @org/team filters, in order.
export function searchQueryHighlights(search: string): SearchQueryHighlight[] {
  return analyzeSearchQuery(search).highlights;
}

export function isEmptySearchQuery(query: SearchQuery): boolean {
  return (
    query.include.length === 0 &&
    query.exclude.length === 0 &&
    query.includeTeams.length === 0 &&
    query.excludeTeams.length === 0
  );
}

const DEFAULT_GITHUB_HOST = providerDefaultHost("github") ?? "github.com";

function isGitHubProvider(provider: string | null | undefined): boolean {
  return canonicalProvider((provider ?? "").trim()) === "github";
}

function targetMatchesTeam(
  team: SearchTeam,
  target: SearchTeamAuthorTarget,
  roster: SearchTeamRoster | undefined,
): boolean {
  const author = (target.author ?? "").trim().toLowerCase();
  if (author === "" || roster === undefined) return false;
  // Fall back to literal author-login matching only after a complete org lookup
  // resolved with an empty roster, never while loading, failed, or incomplete.
  if (team.slug === "" && !roster.incomplete && roster.members.length === 0) {
    return author === team.org;
  }
  if (roster.members.length === 0 || !isGitHubProvider(target.provider)) return false;
  const host = (target.platformHost ?? "").trim().toLowerCase() || DEFAULT_GITHUB_HOST;
  return roster.members.some(
    (member) => member.platform_host.toLowerCase() === host && member.login.toLowerCase() === author,
  );
}

// Every included term and team must match, and no excluded term or team may match.
export function matchesSearchQuery(
  query: SearchQuery,
  fields: ReadonlyArray<string | null | undefined>,
  teamMatch?: SearchTeamMatchContext,
): boolean {
  const folded = fields.map((field) => foldText(field ?? ""));
  const contains = (term: string) => {
    const needle = foldText(term);
    return folded.some((field) => field.includes(needle));
  };
  if (!query.include.every(contains) || query.exclude.some(contains)) return false;
  if (!teamMatch) return query.includeTeams.length === 0;
  return (
    query.includeTeams.every((team) => targetMatchesTeam(team, teamMatch.target, teamMatch.membersFor(team))) &&
    !query.excludeTeams.some((team) => {
      const roster = teamMatch.membersFor(team);
      // Hold exclusions pending while a lookup is unresolved or incomplete so
      // members from a failing host never leak through negated mentions.
      if (roster === undefined || roster.incomplete) return true;
      return targetMatchesTeam(team, teamMatch.target, roster);
    })
  );
}
