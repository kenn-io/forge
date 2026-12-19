import type { PinnedFilter } from "../api/types.js";
import { tokenizeSearchQuery } from "../utils/search-query.js";
import { cycleTriFilter, readTriFilter, writeTriFilter, type TriFilter } from "../utils/tri-filter.js";

export type PinnedQuerySurface = "pulls" | "issues" | "activity" | "workspaces" | "worklists";

const SURFACES: readonly PinnedQuerySurface[] = ["pulls", "issues", "activity", "workspaces", "worklists"];

export const pinnedQueryKey = (query: string) => query.trim().toLowerCase();
const storageKey = (surface: PinnedQuerySurface, query: string) =>
  `kenn-forge:filters:pinned-query:${surface}:${pinnedQueryKey(query)}`;

/** Validates a pinned query before saving, mirroring the server's quote and trailing-negation checks. */
export function validatePinnedQueryInput(query: string): string | null {
  const trimmed = query.trim();
  if (!trimmed) return "Query is required";
  const { tokens, unclosedQuote } = tokenizeSearchQuery(trimmed);
  if (unclosedQuote) return "Close the quote in this filter query.";
  let negateNext = false;
  for (const tok of tokens) {
    if (!tok.quoted && ((tok.text === "NOT" && !tok.bang) || (tok.text === "" && tok.bang))) {
      negateNext = true;
    } else if (tok.text !== "") {
      negateNext = false;
    }
  }
  if (negateNext) return "Finish or remove the trailing negation.";
  return null;
}

/** Single non-negated tokens cycle off -> require -> exclude; negated or multi-term queries toggle off <-> require. */
export function pinnedQuerySupportsExclude(query: string): boolean {
  const trimmed = query.trim();
  return trimmed !== "" && !trimmed.startsWith("!") && !/^NOT\s/i.test(trimmed) && !/\s/.test(trimmed);
}

const clampMode = (query: string, mode: TriFilter): TriFilter =>
  mode === "exclude" && !pinnedQuerySupportsExclude(query) ? "require" : mode;

export function createPinnedQueryFiltersStore() {
  let version = $state(0);
  let saving = $state(false);

  function getState(surface: PinnedQuerySurface, query: string): TriFilter {
    void version;
    return pinnedQueryKey(query) ? clampMode(query, readTriFilter(storageKey(surface, query))) : undefined;
  }

  function setState(surface: PinnedQuerySurface, query: string, next: TriFilter): void {
    if (!pinnedQueryKey(query)) return;
    const normalized = clampMode(query, next);
    if (getState(surface, query) === normalized) return;
    writeTriFilter(storageKey(surface, query), normalized);
    version += 1;
  }

  function cycle(surface: PinnedQuerySurface, query: string): void {
    const next = cycleTriFilter(getState(surface, query));
    setState(surface, query, next === "exclude" && !pinnedQuerySupportsExclude(query) ? undefined : next);
  }

  function activeQueryTokens(
    surface: PinnedQuerySurface,
    pinnedFilters: readonly PinnedFilter[],
    typed?: string,
  ): string | undefined {
    const parts = pinnedFilters.flatMap(({ query }) => {
      const trimmed = query.trim();
      const mode = getState(surface, trimmed);
      return mode === "require" ? [trimmed] : mode === "exclude" ? [`!${trimmed}`] : [];
    });
    const suffix = (typed ?? "").trim();
    if (suffix) parts.push(suffix);
    return parts.join(" ") || undefined;
  }

  function rewriteQuery(oldQuery: string, newQuery?: string): void {
    const oldKey = pinnedQueryKey(oldQuery);
    const newKey = newQuery ? pinnedQueryKey(newQuery) : "";
    if (!oldKey || oldKey === newKey) return;
    for (const surface of SURFACES) {
      const prev = readTriFilter(storageKey(surface, oldQuery));
      writeTriFilter(storageKey(surface, oldQuery), undefined);
      if (newKey && newQuery) {
        writeTriFilter(storageKey(surface, newQuery), clampMode(newQuery, prev));
      }
    }
    version += 1;
  }

  return {
    getState,
    setState,
    cycle,
    activeQueryTokens,
    migrateQuery: (oldQuery: string, newQuery: string) => rewriteQuery(oldQuery, newQuery),
    removeQuery: (query: string) => rewriteQuery(query),
    isSaving: () => saving,
    setSaving: (value: boolean) => {
      saving = value;
    },
  };
}

export type PinnedQueryFiltersStore = ReturnType<typeof createPinnedQueryFiltersStore>;
