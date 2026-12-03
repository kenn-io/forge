import { Effect } from "effect";
import { untrack } from "svelte";
import { SvelteMap, SvelteSet } from "svelte/reactivity";
import { executeGeneratedApiRequest } from "../api/generated-api.js";
import type { AppRuntime } from "../app/runtime.js";
import { searchTeamKey, type SearchTeam, type SearchTeamMember } from "../utils/search-query.js";

const GITHUB_TEAM_CACHE_TTL_MS = 15 * 60 * 1000;
const GITHUB_TEAM_FETCH_DEBOUNCE = "150 millis";

interface TeamMembersCacheEntry {
  readonly members: readonly SearchTeamMember[];
  readonly fetchedAt: number;
}

const cache = new SvelteMap<string, TeamMembersCacheEntry>();
const inFlight = new SvelteSet<string>();

/** Reads the cached members for a GitHub team, subscribing Svelte derivations to updates. */
export function getCachedGitHubTeamMembers(team: SearchTeam): readonly SearchTeamMember[] | undefined {
  return cache.get(searchTeamKey(team))?.members;
}

/** Resets module cache state (for tests). */
export function clearGitHubTeamMembersCache(): void {
  cache.clear();
  inFlight.clear();
}

function needsRefresh(team: SearchTeam, nowMs: number): boolean {
  const key = searchTeamKey(team);
  if (inFlight.has(key)) return false;
  const entry = cache.get(key);
  return !entry || nowMs - entry.fetchedAt >= GITHUB_TEAM_CACHE_TTL_MS;
}

/**
 * Fetches any uncached or stale @org/team rosters referenced by a client-side
 * search query (Workspaces, Worklists) through the hub's cached team-members
 * endpoint. Returns a teardown callback suitable for a Svelte `$effect`.
 */
export function syncSearchTeamMembers(
  runtime: AppRuntime,
  teams: readonly SearchTeam[],
  options?: { readonly debounce?: boolean; readonly now?: () => number },
): (() => void) | undefined {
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
              Effect.tap((members) =>
                Effect.sync(() => {
                  cache.set(key, { members, fetchedAt: now() });
                }),
              ),
              Effect.catch(() => Effect.void),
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
