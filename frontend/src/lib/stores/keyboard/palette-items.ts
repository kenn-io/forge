import { Effect } from "effect";

import { executeGeneratedApiRequest } from "../../api/generated-api.js";
import type { Issue, PullRequest } from "../../api/types.js";
import {
  itemMatchesRepoHint,
  PALETTE_GROUP_CAP,
  parseItemNumberQuery,
  rankPaletteItems,
  type ParsedQuery,
} from "./palette-search.svelte.js";

export type PaletteItemSearchQuery = { scope: "all" | "pr" | "issue"; query: string };

export interface PaletteItemMatches {
  pulls: PullRequest[];
  issues: Issue[];
}

export function itemSearchQueryFor(semanticActive: boolean, parsed: ParsedQuery): PaletteItemSearchQuery | null {
  if (semanticActive) return null;
  if (parsed.scope !== "all" && parsed.scope !== "pr" && parsed.scope !== "issue") return null;
  if (parsed.query === "") return null;
  return { scope: parsed.scope, query: parsed.query };
}

function filterByRepoHint<T extends PullRequest | Issue>(rows: T[], repoHint: string): T[] {
  if (!repoHint) return rows;
  const matched = rows.filter((row) => itemMatchesRepoHint(row, repoHint));
  return matched.length > 0 ? matched : rows;
}

/**
 * Searches PRs and issues on the server across all states (`state: "all"`),
 * using exact number lookups (`numbers=[n]`) for `#n`, `repo#n`, and bare `n`
 * queries so jumping directly to any PR or issue stays fast even from Activity
 * when the Pulls and Issues lists have not been loaded.
 */
export const searchPaletteItems = Effect.fn("Palette.searchItems")(function* (query: PaletteItemSearchQuery) {
  const parsedNum = parseItemNumberQuery(query.query);
  const wantPulls = query.scope === "all" || query.scope === "pr";
  const wantIssues = query.scope === "all" || query.scope === "issue";

  const listPulls = (params: { numbers?: number[]; q?: string; state: string; limit: number }) =>
    executeGeneratedApiRequest("search command palette pull requests", (client, signal) =>
      client.PullRequestsService.listPulls(params, { signal }),
    ).pipe(Effect.map((rows) => rows ?? []));

  const listIssues = (params: { numbers?: number[]; q?: string; state: string; limit: number }) =>
    executeGeneratedApiRequest("search command palette issues", (client, signal) =>
      client.IssuesService.listIssues(params, { signal }),
    ).pipe(Effect.map((rows) => rows ?? []));

  if (parsedNum !== null && parsedNum.explicitHash) {
    const params = { numbers: [parsedNum.number], state: "all", limit: PALETTE_GROUP_CAP };
    const [pulls, issues] = yield* Effect.all(
      [
        wantPulls ? listPulls(params) : Effect.succeed<PullRequest[]>([]),
        wantIssues ? listIssues(params) : Effect.succeed<Issue[]>([]),
      ],
      { concurrency: "unbounded" },
    );
    return {
      pulls: rankPaletteItems(filterByRepoHint(pulls, parsedNum.repoHint), query.query, PALETTE_GROUP_CAP),
      issues: rankPaletteItems(filterByRepoHint(issues, parsedNum.repoHint), query.query, PALETTE_GROUP_CAP),
    } satisfies PaletteItemMatches;
  }

  if (parsedNum !== null) {
    const numberParams = { numbers: [parsedNum.number], state: "all", limit: PALETTE_GROUP_CAP };
    const textParams = { q: query.query, state: "all", limit: PALETTE_GROUP_CAP };
    const [exactPulls, textPulls, exactIssues, textIssues] = yield* Effect.all(
      [
        wantPulls ? listPulls(numberParams) : Effect.succeed<PullRequest[]>([]),
        wantPulls ? listPulls(textParams) : Effect.succeed<PullRequest[]>([]),
        wantIssues ? listIssues(numberParams) : Effect.succeed<Issue[]>([]),
        wantIssues ? listIssues(textParams) : Effect.succeed<Issue[]>([]),
      ],
      { concurrency: "unbounded" },
    );
    return {
      pulls: rankPaletteItems([...exactPulls, ...textPulls], query.query, PALETTE_GROUP_CAP),
      issues: rankPaletteItems([...exactIssues, ...textIssues], query.query, PALETTE_GROUP_CAP),
    } satisfies PaletteItemMatches;
  }

  const textParams = { q: query.query, state: "all", limit: PALETTE_GROUP_CAP };
  const [pulls, issues] = yield* Effect.all(
    [
      wantPulls ? listPulls(textParams) : Effect.succeed<PullRequest[]>([]),
      wantIssues ? listIssues(textParams) : Effect.succeed<Issue[]>([]),
    ],
    { concurrency: "unbounded" },
  );
  return {
    pulls: rankPaletteItems(pulls, query.query, PALETTE_GROUP_CAP),
    issues: rankPaletteItems(issues, query.query, PALETTE_GROUP_CAP),
  } satisfies PaletteItemMatches;
});
