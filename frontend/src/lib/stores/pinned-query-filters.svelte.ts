import type { PinnedFilter } from "../api/types.js";
import { sharedStoredText } from "../utils/stored-text.js";
import type { TriFilter } from "../utils/tri-filter.js";

export type PinnedQuerySurface = "pulls" | "issues" | "activity" | "workspaces" | "worklists";
type ActiveMode = Exclude<TriFilter, undefined>;

const ALL_SURFACES: readonly PinnedQuerySurface[] = ["pulls", "issues", "activity", "workspaces", "worklists"];

const STORAGE_KEYS: Record<PinnedQuerySurface, string> = {
  pulls: "kenn-forge:filters:pulls:pinned-queries",
  issues: "kenn-forge:filters:issues:pinned-queries",
  activity: "kenn-forge:filters:activity:pinned-queries",
  workspaces: "kenn-forge:filters:workspaces:pinned-queries",
  worklists: "kenn-forge:filters:worklists:pinned-queries",
};

export function pinnedQueryStorageKey(surface: PinnedQuerySurface): string {
  return STORAGE_KEYS[surface];
}

export function pinnedQueryKey(query: string): string {
  return query.trim().toLowerCase();
}

/**
 * Single non-negated tokens (such as `@kenn-io` or `sqlite`) support tri-state
 * toggling (off -> require -> exclude). Negated or multi-term expressions
 * toggle between off and require.
 */
export function pinnedQuerySupportsExclude(query: string): boolean {
  const trimmed = query.trim();
  if (trimmed === "" || trimmed.startsWith("!") || /^NOT\s/i.test(trimmed)) return false;
  return !/\s/.test(trimmed);
}

export function cyclePinnedQueryState(query: string, current: TriFilter): TriFilter {
  if (current === undefined) return "require";
  if (current === "require" && pinnedQuerySupportsExclude(query)) return "exclude";
  return undefined;
}

export function combineSearchQueries(
  pinnedTokens: string | undefined,
  typedSearch: string | undefined,
): string | undefined {
  const pinned = (pinnedTokens ?? "").trim();
  const typed = (typedSearch ?? "").trim();
  if (pinned !== "" && typed !== "") return `${pinned} ${typed}`;
  if (pinned !== "") return pinned;
  if (typed !== "") return typed;
  return undefined;
}

function readSurfaceStates(surface: PinnedQuerySurface): ReadonlyMap<string, ActiveMode> {
  const raw = sharedStoredText(STORAGE_KEYS[surface]).read();
  if (!raw) return new Map();
  try {
    const parsed: unknown = JSON.parse(raw);
    if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) return new Map();
    const result = new Map<string, ActiveMode>();
    for (const [key, value] of Object.entries(parsed as Record<string, unknown>)) {
      const normalized = pinnedQueryKey(key);
      if (normalized !== "" && (value === "require" || value === "exclude")) {
        result.set(normalized, value);
      }
    }
    return result;
  } catch {
    return new Map();
  }
}

function writeSurfaceStates(surface: PinnedQuerySurface, states: ReadonlyMap<string, ActiveMode>): void {
  const storage = sharedStoredText(STORAGE_KEYS[surface]);
  if (states.size === 0) {
    storage.write(null);
    return;
  }
  storage.write(JSON.stringify(Object.fromEntries(states)));
}

export function createPinnedQueryFiltersStore() {
  const statesBySurface = $state<Record<PinnedQuerySurface, ReadonlyMap<string, ActiveMode>>>({
    pulls: readSurfaceStates("pulls"),
    issues: readSurfaceStates("issues"),
    activity: readSurfaceStates("activity"),
    workspaces: readSurfaceStates("workspaces"),
    worklists: readSurfaceStates("worklists"),
  });

  function updateSurface(surface: PinnedQuerySurface, next: Map<string, ActiveMode>): void {
    statesBySurface[surface] = next;
    writeSurfaceStates(surface, next);
  }

  function getState(surface: PinnedQuerySurface, query: string): TriFilter {
    const key = pinnedQueryKey(query);
    if (key === "") return undefined;
    const mode = statesBySurface[surface].get(key);
    if (mode === "exclude" && !pinnedQuerySupportsExclude(query)) return "require";
    return mode;
  }

  function setState(surface: PinnedQuerySurface, query: string, next: TriFilter): void {
    const key = pinnedQueryKey(query);
    if (key === "") return;
    const normalized: TriFilter = next === "exclude" && !pinnedQuerySupportsExclude(query) ? "require" : next;
    const current = statesBySurface[surface];
    if (current.get(key) === normalized) return;
    const updated = new Map(current);
    if (normalized === undefined) updated.delete(key);
    else updated.set(key, normalized);
    updateSurface(surface, updated);
  }

  function cycle(surface: PinnedQuerySurface, query: string): void {
    setState(surface, query, cyclePinnedQueryState(query, getState(surface, query)));
  }

  function activeQueryTokens(surface: PinnedQuerySurface, pinnedFilters: readonly PinnedFilter[]): string | undefined {
    const active = statesBySurface[surface];
    if (active.size === 0 || pinnedFilters.length === 0) return undefined;
    const parts: string[] = [];
    for (const filter of pinnedFilters) {
      const trimmed = filter.query.trim();
      const mode = active.get(pinnedQueryKey(trimmed));
      if (mode === "require") {
        parts.push(trimmed);
      } else if (mode === "exclude") {
        parts.push(pinnedQuerySupportsExclude(trimmed) ? `!${trimmed}` : trimmed);
      }
    }
    return parts.length > 0 ? parts.join(" ") : undefined;
  }

  function activeCount(surface: PinnedQuerySurface, pinnedFilters: readonly PinnedFilter[]): number {
    const active = statesBySurface[surface];
    if (active.size === 0 || pinnedFilters.length === 0) return 0;
    let count = 0;
    for (const filter of pinnedFilters) {
      if (active.has(pinnedQueryKey(filter.query))) count += 1;
    }
    return count;
  }

  function migrateQuery(oldQuery: string, newQuery: string): void {
    const oldKey = pinnedQueryKey(oldQuery);
    const newKey = pinnedQueryKey(newQuery);
    if (oldKey === "" || newKey === "" || oldKey === newKey) return;
    const allowsExclude = pinnedQuerySupportsExclude(newQuery);
    for (const surface of ALL_SURFACES) {
      const current = statesBySurface[surface];
      const mode = current.get(oldKey);
      if (mode === undefined) continue;
      const updated = new Map(current);
      updated.delete(oldKey);
      updated.set(newKey, mode === "exclude" && !allowsExclude ? "require" : mode);
      updateSurface(surface, updated);
    }
  }

  function removeQuery(query: string): void {
    const key = pinnedQueryKey(query);
    if (key === "") return;
    for (const surface of ALL_SURFACES) {
      const current = statesBySurface[surface];
      if (!current.has(key)) continue;
      const updated = new Map(current);
      updated.delete(key);
      updateSurface(surface, updated);
    }
  }

  function clearSurface(surface: PinnedQuerySurface): void {
    if (statesBySurface[surface].size === 0) return;
    updateSurface(surface, new Map());
  }

  return {
    getState,
    setState,
    cycle,
    activeQueryTokens,
    activeCount,
    migrateQuery,
    removeQuery,
    clearSurface,
  };
}

export type PinnedQueryFiltersStore = ReturnType<typeof createPinnedQueryFiltersStore>;
