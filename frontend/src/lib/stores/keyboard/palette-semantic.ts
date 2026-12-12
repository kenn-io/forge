import { Effect } from "effect";
import { Setting } from "@kenn-io/kit-ui";

import type { ApiProblemError, TransientTransportError } from "../../api/effect-errors.js";
import { executeGeneratedApiRequest } from "../../api/generated-api.js";
import type { Issue, PullRequest } from "../../api/types.js";
import type { ParsedQuery } from "./palette-search.svelte.js";

// "text" matches loaded titles locally and searches the server when the pull
// list is partial; "meaning" ranks pull requests and issues by how closely
// their titles, descriptions, and comments match the query.
export type PaletteSearchMode = "text" | "meaning";

export const SEARCH_MODE_KEY = "kenn-forge-palette-search-mode";
let unsavedMode: Setting<PaletteSearchMode> | undefined;

// Shorter queries carry too little meaning to rank; they keep title matching.
export const SEMANTIC_MIN_QUERY_LENGTH = 3;
export const SEMANTIC_RESULT_LIMIT = 10;

export type SemanticQuery = { scope: "all" | "pr" | "issue"; query: string };

export interface SemanticMatches {
  pulls: PullRequest[];
  issues: Issue[];
}

function searchModeSetting(): Setting<PaletteSearchMode> {
  return new Setting<PaletteSearchMode>(SEARCH_MODE_KEY, "text", {
    parse: (text) => (text === "meaning" ? "meaning" : "text"),
    format: (value) => value,
  });
}

export function readSearchMode(): PaletteSearchMode {
  return (unsavedMode ?? searchModeSetting()).value;
}
export function writeSearchMode(mode: PaletteSearchMode): void {
  const setting = searchModeSetting();
  unsavedMode = setting.set(mode) ? undefined : setting;
}

// semanticQueryFor returns the query to rank by meaning, or null when the
// palette should match titles instead.
export function semanticQueryFor(mode: PaletteSearchMode, parsed: ParsedQuery): SemanticQuery | null {
  if (mode !== "meaning") return null;
  if (parsed.scope !== "all" && parsed.scope !== "pr" && parsed.scope !== "issue") return null;
  if (parsed.query.length < SEMANTIC_MIN_QUERY_LENGTH) return null;
  return { scope: parsed.scope, query: parsed.query };
}

// rankByMeaning reads the best matches in every state, since related or
// duplicate work is often already closed.
export const rankByMeaning = Effect.fn("Palette.rankByMeaning")(function* (query: SemanticQuery) {
  const params = { q: query.query, semantic: true, state: "all", limit: SEMANTIC_RESULT_LIMIT };
  const [pulls, issues] = yield* Effect.all(
    [
      query.scope === "issue"
        ? Effect.succeed<PullRequest[]>([])
        : executeGeneratedApiRequest("rank pull requests by meaning", (client, signal) =>
            client.PullRequestsService.listPulls(params, { signal }),
          ),
      query.scope === "pr"
        ? Effect.succeed<Issue[]>([])
        : executeGeneratedApiRequest("rank issues by meaning", (client, signal) =>
            client.IssuesService.listIssues(params, { signal }),
          ),
    ],
    { concurrency: "unbounded" },
  );
  return { pulls, issues } satisfies SemanticMatches;
});

// SEARCH_BY_MEANING_SETTINGS opens the Settings section that turns it on.
export const SEARCH_BY_MEANING_SETTINGS = "/settings?section=settings-search-by-meaning";

// semanticSearchOff reports that search by meaning is off on the Forge that
// syncs providers, as opposed to failing.
export function semanticSearchOff(failure: ApiProblemError | TransientTransportError): boolean {
  return failure._tag === "ApiProblemError" && failure.problem.details?.["reason"] === "semanticSearchOff";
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
