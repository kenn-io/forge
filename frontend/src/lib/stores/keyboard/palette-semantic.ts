import { Effect } from "effect";

import { ApiProblemError, type TransientTransportError } from "../../api/effect-errors.js";
import { executeGeneratedApiRequest } from "../../api/generated-api.js";
import type { Issue, PullRequest } from "../../api/types.js";
import { parseItemNumberQuery, type ParsedQuery } from "./palette-search.svelte.js";
import { visitSetting } from "../visit-setting.js";

// "text" matches loaded titles locally and searches the server when the pull
// list is partial; "meaning" ranks pull requests and issues by how closely
// their titles, descriptions, and comments match the query.
export type PaletteSearchMode = "text" | "meaning";

export const SEARCH_MODE_KEY = "kenn-forge-palette-search-mode";
const searchMode = visitSetting<PaletteSearchMode>(SEARCH_MODE_KEY, "text", {
  parse: (text) => (text === "meaning" ? "meaning" : "text"),
  format: (value) => value,
});

// Shorter queries carry too little meaning to rank; they keep title matching.
export const SEMANTIC_MIN_QUERY_LENGTH = 3;
export const SEMANTIC_RESULT_LIMIT = 10;

export type SemanticQuery = { scope: "all" | "pr" | "issue"; query: string };

export interface SemanticMatches {
  pulls: PullRequest[];
  issues: Issue[];
  // Why these are keyword matches instead of a ranking by meaning.
  notice?: string;
  // Search by meaning is off, so the palette offers to set it up.
  off?: boolean;
}

type ListParams = { q: string; state: string; limit: number; semantic?: boolean };

export function readSearchMode(): PaletteSearchMode {
  return searchMode.value;
}
export function writeSearchMode(mode: PaletteSearchMode): void {
  searchMode.set(mode);
}

// semanticQueryFor returns the query to rank by meaning, or null when the
// palette should match titles/numbers instead. Direct item-number queries
// (`1234`, `#1234`, `repo#1234`) always use indexed number lookup even when
// Meaning mode is active.
export function semanticQueryFor(mode: PaletteSearchMode, parsed: ParsedQuery): SemanticQuery | null {
  if (mode !== "meaning") return null;
  if (parsed.scope !== "all" && parsed.scope !== "items" && parsed.scope !== "pr" && parsed.scope !== "issue") {
    return null;
  }
  if (parseItemNumberQuery(parsed.query) !== null) return null;
  const query = parsed.query.startsWith("#") ? parsed.query.slice(1).trim() : parsed.query;
  if (query.length < SEMANTIC_MIN_QUERY_LENGTH) return null;
  return { scope: parsed.scope === "items" ? "all" : parsed.scope, query };
}

const listMatches = Effect.fn("Palette.listMatches")(function* (scope: SemanticQuery["scope"], params: ListParams) {
  const verb = params.semantic ? "rank" : "search";
  const by = params.semantic ? "meaning" : "keyword";
  const [pulls, issues] = yield* Effect.all(
    [
      scope === "issue"
        ? Effect.succeed<PullRequest[]>([])
        : executeGeneratedApiRequest(`${verb} pull requests by ${by}`, (client, signal) =>
            client.PullRequestsService.listPulls(params, { signal }),
          ),
      scope === "pr"
        ? Effect.succeed<Issue[]>([])
        : executeGeneratedApiRequest(`${verb} issues by ${by}`, (client, signal) =>
            client.IssuesService.listIssues(params, { signal }),
          ),
    ],
    { concurrency: "unbounded" },
  );
  return { pulls, issues } satisfies SemanticMatches;
});

// rankByMeaning reads the best matches in every state, since related or
// duplicate work is often already closed. While search by meaning is off or its
// model is missing, it returns keyword matches and says why.
export const rankByMeaning = Effect.fn("Palette.rankByMeaning")(function* (query: SemanticQuery) {
  const params = { q: query.query, state: "all", limit: SEMANTIC_RESULT_LIMIT };
  return yield* listMatches(query.scope, { ...params, semantic: true }).pipe(
    Effect.catchIf(semanticSearchNotRanking, (failure) =>
      listMatches(query.scope, params).pipe(
        Effect.map((matches): SemanticMatches => {
          if (failure.problem.details?.["reason"] === "semanticSearchOff") {
            return { ...matches, notice: "Search by meaning is off.", off: true };
          }
          return { ...matches, notice: semanticFailureMessage(failure) };
        }),
      ),
    ),
  );
});

// SEARCH_BY_MEANING_SETTINGS opens the Settings section that turns it on.
export const SEARCH_BY_MEANING_SETTINGS = "/settings?section=settings-search-by-meaning";

function semanticSearchNotRanking(failure: unknown): failure is ApiProblemError {
  if (!(failure instanceof ApiProblemError)) return false;
  const reason = failure.problem.details?.["reason"];
  return reason === "semanticSearchOff" || reason === "semanticSearchUnavailable";
}

// semanticFailureMessage shows the server's explanation.
export function semanticFailureMessage(
  failure: ApiProblemError | TransientTransportError,
  fallback = "Semantic search failed",
): string {
  if (failure._tag === "ApiProblemError") {
    return failure.problem.detail ?? failure.problem.title ?? fallback;
  }
  return "Could not reach Forge";
}
