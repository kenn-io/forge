import { Effect } from "effect";
import { untrack } from "svelte";
import { SvelteMap, SvelteSet } from "svelte/reactivity";
import { ApiProblemError } from "../api/effect-errors.js";
import { executeGeneratedApiRequest } from "../api/generated-api.js";
import { apiErrorMessage } from "../api/runtime.js";
import type { AppRuntime } from "../app/runtime.js";
import { searchTeamKey, type SearchTeam, type SearchTeamMember, type SearchTeamRoster } from "../utils/search-query.js";

const GITHUB_TEAM_CACHE_TTL_MS = 15 * 60 * 1000;
const GITHUB_TEAM_FETCH_DEBOUNCE = "150 millis";

interface TeamMembersCacheEntry {
  readonly members: readonly SearchTeamMember[];
  readonly fetchedAt: number;
  readonly incomplete: boolean;
  readonly warning: string | null;
}

export interface SearchTeamLookupStatus {
  readonly loading: boolean;
  readonly loadingLabels: readonly string[];
  readonly error: string | null;
}

const cache = new SvelteMap<string, TeamMembersCacheEntry>();
const errors = new SvelteMap<string, string>();
const inFlight = new SvelteSet<string>();

/** Reads the cached roster and completeness for a GitHub team or org, subscribing Svelte derivations to updates. */
export function getCachedGitHubTeamMembers(team: SearchTeam): SearchTeamRoster | undefined {
  const entry = cache.get(searchTeamKey(team));
  if (!entry) return undefined;
  return { members: entry.members, incomplete: entry.incomplete };
}

export interface SearchTeamLookupStatusOptions {
  readonly excludedTeams?: readonly SearchTeam[];
  readonly warningOnly?: boolean;
}

/** Reports loading and error state for the active @org/team and @org mentions. */
export function getSearchTeamLookupStatus(
  teams: readonly SearchTeam[],
  options?: SearchTeamLookupStatusOptions,
): SearchTeamLookupStatus {
  const warningOnly = options?.warningOnly === true;
  const excludedKeys = new Set((options?.excludedTeams ?? []).map(searchTeamKey));
  const loadingLabels: string[] = [];
  let excludedWarning: string | null = null;
  let error: string | null = null;
  for (const team of teams) {
    const key = searchTeamKey(team);
    // Keep showing an existing error while a background retry runs instead of flickering to Loading.
    if (!warningOnly && inFlight.has(key) && !cache.has(key) && !errors.has(key)) {
      loadingLabels.push(`@${key}`);
    }
    const entryWarning = cache.get(key)?.warning ?? null;
    if (entryWarning !== null && excludedKeys.has(key) && excludedWarning === null) {
      excludedWarning = `Can't apply !@${key} until all members load, so no items are shown. Remove it to see the list. ${entryWarning}`;
    }
    if (error === null) {
      const lookupError = warningOnly ? null : (errors.get(key) ?? null);
      error = lookupError ?? (entryWarning !== null ? `Some members of @${key} are missing. ${entryWarning}` : null);
    }
  }
  return { loading: loadingLabels.length > 0, loadingLabels, error: excludedWarning ?? error };
}

/** Resets module cache state (for tests). */
export function clearGitHubTeamMembersCache(): void {
  cache.clear();
  errors.clear();
  inFlight.clear();
}

function needsRefresh(team: SearchTeam, nowMs: number): boolean {
  const key = searchTeamKey(team);
  if (inFlight.has(key)) return false;
  const entry = cache.get(key);
  return !entry || entry.incomplete || nowMs - entry.fetchedAt >= GITHUB_TEAM_CACHE_TTL_MS;
}

function lookupErrorMessage(team: SearchTeam, cause: unknown): string {
  const label = `@${searchTeamKey(team)}`;
  if (cause instanceof ApiProblemError) {
    return apiErrorMessage(cause.problem, `Couldn't load members of ${label}. Check your GitHub access.`);
  }
  return `Couldn't load members of ${label}. Check that Forge is running, then try again.`;
}

/**
 * Fetches any uncached, incomplete, or expired @org/team and @org rosters
 * referenced by a client-side search query (Workspaces, Worklists) through the
 * hub's cached membership endpoints. Pass `refreshTrigger` (such as the list's
 * reactive items reference) to re-check expired or failed lookups when lists
 * refresh or reconnect. Returns a teardown callback suitable for a Svelte `$effect`.
 */
export function syncSearchTeamMembers(
  runtime: AppRuntime,
  teams: readonly SearchTeam[],
  options?: {
    readonly debounce?: boolean;
    readonly now?: () => number;
    readonly refreshTrigger?: unknown;
  },
): (() => void) | undefined {
  // Read refreshTrigger before untrack so list refreshes re-check TTL and retry failures.
  void options?.refreshTrigger;
  const now = options?.now ?? Date.now;
  const missing = untrack(() => teams.filter((team) => needsRefresh(team, now())));
  if (missing.length === 0) return undefined;

  const execution = untrack(() =>
    runtime.runCommand(
      Effect.gen(function* () {
        if (options?.debounce !== false) {
          yield* Effect.sleep(GITHUB_TEAM_FETCH_DEBOUNCE);
        }
        yield* Effect.forEach(
          missing,
          (team) => {
            const key = searchTeamKey(team);
            if (!needsRefresh(team, now())) return Effect.void;
            inFlight.add(key);
            const request =
              team.slug === ""
                ? executeGeneratedApiRequest("GET /repos/github-org-members", (client, signal) =>
                    client.RepositoriesService.listGithubOrgMembers({ org: team.org }, { signal }),
                  )
                : executeGeneratedApiRequest("GET /repos/github-teams/{slug}/members", (client, signal) =>
                    client.RepositoriesService.listGithubTeamMembers(
                      { slug: team.slug },
                      { org: team.org },
                      { signal },
                    ),
                  );
            return request.pipe(
              Effect.tap((response) =>
                Effect.sync(() => {
                  cache.set(key, {
                    members: response.members,
                    fetchedAt: now(),
                    incomplete: Boolean(response.incomplete),
                    warning: response.error ?? null,
                  });
                  errors.delete(key);
                }),
              ),
              Effect.catch((cause) =>
                Effect.sync(() => {
                  errors.set(key, lookupErrorMessage(team, cause));
                }),
              ),
              Effect.ensuring(
                Effect.sync(() => {
                  inFlight.delete(key);
                }),
              ),
            );
          },
          { concurrency: 4 },
        );
      }),
      {
        operation: "list GitHub team members",
        safeContext: { count: missing.length },
        onFailure: () => {},
      },
    ),
  );
  return () => execution.interrupt();
}
