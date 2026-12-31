import { Effect } from "effect";

import type { RecentsState } from "./types.js";
import { executeGeneratedApiRequest } from "../../api/generated-api.js";
import type { Issue, IssuesParams, PullRequest, PullsParams } from "../../api/types.js";
import {
  itemMatchesRepoHint,
  PALETTE_GROUP_CAP,
  parseItemNumberQuery,
  rankPaletteItems,
  type PaletteWorkspaceEntry,
  type ParsedQuery,
} from "./palette-search.svelte.js";

export type PaletteItemSearchQuery = {
  scope: "all" | "items" | "pr" | "issue";
  query: string;
  activeRepoFilter?: string | undefined;
  /** Canonical repo filter(s) resolved from a `repo#number` hint before server pagination. */
  repoFilters?: string | undefined;
};

export interface PaletteItemMatches {
  pulls: PullRequest[];
  issues: Issue[];
}

/**
 * Fetch enough exact-number rows across repos before ranking so open/active
 * repository hits are not dropped by server pagination when many repos share
 * the same PR or issue number.
 */
export const NUMBER_SEARCH_FETCH_LIMIT = 50;

export function itemSearchQueryFor(
  semanticActive: boolean,
  parsed: ParsedQuery,
  activeRepoFilter?: string,
  repoFilters?: string,
): PaletteItemSearchQuery | null {
  if (semanticActive) return null;
  if (parsed.scope !== "all" && parsed.scope !== "items" && parsed.scope !== "pr" && parsed.scope !== "issue") {
    return null;
  }
  if (parsed.query === "") return null;
  return {
    scope: parsed.scope,
    query: parsed.query,
    ...(activeRepoFilter ? { activeRepoFilter } : {}),
    ...(repoFilters ? { repoFilters } : {}),
  };
}

function filterByRepoHint<T extends PullRequest | Issue>(rows: T[], repoHint: string): T[] {
  if (!repoHint) return rows;
  return rows.filter((row) => itemMatchesRepoHint(row, repoHint));
}

const listPulls = (params: PullsParams) =>
  executeGeneratedApiRequest("search command palette pull requests", (client, signal) =>
    client.PullRequestsService.listPulls(params, { signal }),
  ).pipe(Effect.map((rows) => rows ?? []));

const listIssues = (params: IssuesParams) =>
  executeGeneratedApiRequest("search command palette issues", (client, signal) =>
    client.IssuesService.listIssues(params, { signal }),
  ).pipe(Effect.map((rows) => rows ?? []));

export function loadRecentItems(items: RecentsState["items"]) {
  function load<A, E, R>(
    kind: "pr" | "issue",
    list: (params: { numbers: number[]; state: string }) => Effect.Effect<A[], E, R>,
  ) {
    const numbers = items.filter((item) => item.kind === kind).map((item) => item.ref.number);
    if (!numbers.length) return Effect.succeed([]);
    return list({ numbers, state: "all" }).pipe(Effect.catch(() => Effect.succeed([])));
  }
  return Effect.all({ pulls: load("pr", listPulls), issues: load("issue", listIssues) }, { concurrency: "unbounded" });
}

/**
 * Searches PRs and issues on the server across all states (`state: "all"`),
 * using exact number lookups (`numbers=[n]`) for `#n`, `repo#n`, and bare `n`
 * queries so jumping directly to any PR or issue stays fast even from Activity
 * when the Pulls and Issues lists have not been loaded.
 *
 * A bare number also scans titles, which takes far longer than the exact
 * lookup, so `onExactMatches` receives the exact rows before the scans finish.
 */
export const searchPaletteItems = Effect.fn("Palette.searchItems")(function* (
  query: PaletteItemSearchQuery,
  onExactMatches: (matches: PaletteItemMatches) => void,
) {
  const parsedNum = parseItemNumberQuery(query.query);
  const wantPulls = query.scope === "all" || query.scope === "items" || query.scope === "pr";
  const wantIssues = query.scope === "all" || query.scope === "items" || query.scope === "issue";

  const fetchNumberPulls = (number: number, repoFilter: string | undefined) => {
    const base = { numbers: [number], ...(repoFilter ? { repo: repoFilter } : {}), limit: NUMBER_SEARCH_FETCH_LIMIT };
    // Query open matches and active-repo matches before pagination so >50 repos
    // sharing the same item number never crowd out open or selected-repo hits.
    const activeRepo = !repoFilter && query.activeRepoFilter ? query.activeRepoFilter : undefined;
    return Effect.all(
      [
        activeRepo ? listPulls({ ...base, repo: activeRepo, state: "all" }) : Effect.succeed<PullRequest[]>([]),
        listPulls({ ...base, state: "open" }),
        listPulls({ ...base, state: "all" }),
      ],
      { concurrency: "unbounded" },
    ).pipe(Effect.map(([activeRows, openRows, allRows]) => [...activeRows, ...openRows, ...allRows]));
  };

  const fetchNumberIssues = (number: number, repoFilter: string | undefined) => {
    const base = { numbers: [number], ...(repoFilter ? { repo: repoFilter } : {}), limit: NUMBER_SEARCH_FETCH_LIMIT };
    const activeRepo = !repoFilter && query.activeRepoFilter ? query.activeRepoFilter : undefined;
    return Effect.all(
      [
        activeRepo ? listIssues({ ...base, repo: activeRepo, state: "all" }) : Effect.succeed<Issue[]>([]),
        listIssues({ ...base, state: "open" }),
        listIssues({ ...base, state: "all" }),
      ],
      { concurrency: "unbounded" },
    ).pipe(Effect.map(([activeRows, openRows, allRows]) => [...activeRows, ...openRows, ...allRows]));
  };

  if (parsedNum !== null && parsedNum.explicitHash) {
    const [pulls, issues] = yield* Effect.all(
      [
        wantPulls ? fetchNumberPulls(parsedNum.number, query.repoFilters) : Effect.succeed<PullRequest[]>([]),
        wantIssues ? fetchNumberIssues(parsedNum.number, query.repoFilters) : Effect.succeed<Issue[]>([]),
      ],
      { concurrency: "unbounded" },
    );
    return {
      pulls: rankPaletteItems(
        filterByRepoHint(pulls, parsedNum.repoHint),
        query.query,
        PALETTE_GROUP_CAP,
        query.activeRepoFilter,
      ),
      issues: rankPaletteItems(
        filterByRepoHint(issues, parsedNum.repoHint),
        query.query,
        PALETTE_GROUP_CAP,
        query.activeRepoFilter,
      ),
    } satisfies PaletteItemMatches;
  }

  if (parsedNum !== null) {
    const titleParams = { title_contains: query.query, state: "all", limit: PALETTE_GROUP_CAP };
    const textParams = { q: query.query, state: "all", limit: PALETTE_GROUP_CAP };
    const exactMatches = Effect.all(
      {
        pulls: wantPulls ? fetchNumberPulls(parsedNum.number, undefined) : Effect.succeed<PullRequest[]>([]),
        issues: wantIssues ? fetchNumberIssues(parsedNum.number, undefined) : Effect.succeed<Issue[]>([]),
      },
      { concurrency: "unbounded" },
    ).pipe(Effect.tap((matches) => Effect.sync(() => onExactMatches(matches))));
    // The exact lookups go first: browsers queue requests past six per HTTP/1.1 host.
    const [exact, titlePulls, textPulls, titleIssues, textIssues] = yield* Effect.all(
      [
        exactMatches,
        wantPulls ? listPulls(titleParams) : Effect.succeed<PullRequest[]>([]),
        wantPulls ? listPulls(textParams) : Effect.succeed<PullRequest[]>([]),
        wantIssues ? listIssues(titleParams) : Effect.succeed<Issue[]>([]),
        wantIssues ? listIssues(textParams) : Effect.succeed<Issue[]>([]),
      ],
      { concurrency: "unbounded" },
    );
    return {
      pulls: rankPaletteItems(
        [...exact.pulls, ...titlePulls, ...textPulls],
        query.query,
        PALETTE_GROUP_CAP,
        query.activeRepoFilter,
      ),
      issues: rankPaletteItems(
        [...exact.issues, ...titleIssues, ...textIssues],
        query.query,
        PALETTE_GROUP_CAP,
        query.activeRepoFilter,
      ),
    } satisfies PaletteItemMatches;
  }

  // Request `title_contains` alongside `q` for both pulls and issues so
  // Unicode case-folded title matches are never dropped or buried behind newer
  // repo/author hits.
  const titleParams = { title_contains: query.query, state: "all", limit: PALETTE_GROUP_CAP };
  const textParams = { q: query.query, state: "all", limit: PALETTE_GROUP_CAP };
  const [titlePulls, textPulls, titleIssues, textIssues] = yield* Effect.all(
    [
      wantPulls ? listPulls(titleParams) : Effect.succeed<PullRequest[]>([]),
      wantPulls ? listPulls(textParams) : Effect.succeed<PullRequest[]>([]),
      wantIssues ? listIssues(titleParams) : Effect.succeed<Issue[]>([]),
      wantIssues ? listIssues(textParams) : Effect.succeed<Issue[]>([]),
    ],
    { concurrency: "unbounded" },
  );
  return {
    pulls: rankPaletteItems([...titlePulls, ...textPulls], query.query, PALETTE_GROUP_CAP, query.activeRepoFilter),
    issues: rankPaletteItems([...titleIssues, ...textIssues], query.query, PALETTE_GROUP_CAP, query.activeRepoFilter),
  } satisfies PaletteItemMatches;
});

/**
 * Fetches active workspaces for palette quick-jump (`ws:` and unified search).
 */
export const loadPaletteWorkspaces = Effect.fn("Palette.loadWorkspaces")(function* () {
  const response = yield* executeGeneratedApiRequest("list command palette workspaces", (client, signal) =>
    client.WorkspacesService.listWorkspaces({ signal }),
  );
  const raw = response?.workspaces ?? [];
  return raw
    .filter((ws) => ws && typeof ws.id === "string" && ws.id !== "")
    .map<PaletteWorkspaceEntry>((ws) => {
      const repoPath = ws.repo?.repo_path || (ws.repo_owner && ws.repo_name ? `${ws.repo_owner}/${ws.repo_name}` : "");
      const title =
        ws.mr_title?.trim() ||
        ws.tmux_pane_title?.trim() ||
        ws.git_head_ref?.trim() ||
        (ws.item_number ? `#${ws.item_number}` : ws.id);
      return {
        id: ws.id,
        repoPath,
        ...(ws.item_type ? { itemType: ws.item_type } : {}),
        ...(ws.item_number && ws.item_number > 0 ? { itemNumber: ws.item_number } : {}),
        title,
        ...(ws.git_head_ref ? { branch: ws.git_head_ref } : {}),
        status: ws.status || "ready",
        ...(ws.agent_state ? { agentState: ws.agent_state } : {}),
        ...(ws.tmux_last_output_at || ws.item_last_activity_at || ws.created_at
          ? { updatedAt: ws.tmux_last_output_at || ws.item_last_activity_at || ws.created_at }
          : {}),
      };
    });
});
