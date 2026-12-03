import { Effect } from "effect";
import { flushSync } from "svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { makeAppRuntime } from "../app/runtime.js";
import * as generatedClient from "../api/generated/index.js";
import type { GeneratedClient } from "../api/generated-api.js";
import { matchesSearchQuery, parseSearchQuery } from "../utils/search-query.js";
import {
  clearGitHubTeamMembersCache,
  getCachedGitHubTeamMembers,
  getSearchTeamLookupStatus,
  hasPendingGitHubTeamLookup,
  syncSearchTeamMembers,
} from "./github-team-members.svelte.js";

afterEach(() => {
  clearGitHubTeamMembersCache();
});

function makeTestRuntime(
  listGithubTeamMembers: GeneratedClient["RepositoriesService"]["listGithubTeamMembers"],
  listGithubOrgMembers?: GeneratedClient["RepositoriesService"]["listGithubOrgMembers"],
) {
  const client: GeneratedClient = {
    ...generatedClient,
    RepositoriesService: {
      ...generatedClient.RepositoriesService,
      listGithubTeamMembers,
      ...(listGithubOrgMembers ? { listGithubOrgMembers } : {}),
    },
  };
  return makeAppRuntime(client);
}

describe("github-team-members store", () => {
  it("fetches and caches team members, reusing cache until TTL expires", async () => {
    let nowMs = 1_000_000;
    const listGithubTeamMembers = vi.fn(async ({ slug }: { slug: string }, params: { org: string }) => ({
      members: [{ platform_host: "github.com", login: `${params.org}-${slug}-alice` }],
    }));
    const runtime = makeTestRuntime(listGithubTeamMembers);
    try {
      const team = { org: "acme", slug: "payments" };
      expect(getCachedGitHubTeamMembers(team)).toBeUndefined();

      syncSearchTeamMembers(runtime, [team], { debounce: false, now: () => nowMs });
      await vi.waitFor(() => {
        expect(getCachedGitHubTeamMembers(team)).toEqual({
          members: [{ platform_host: "github.com", login: "acme-payments-alice" }],
          incomplete: false,
        });
      });
      expect(listGithubTeamMembers).toHaveBeenCalledTimes(1);

      nowMs += 5 * 60 * 1000;
      expect(syncSearchTeamMembers(runtime, [team], { debounce: false, now: () => nowMs })).toBeUndefined();
      expect(listGithubTeamMembers).toHaveBeenCalledTimes(1);

      nowMs += 15 * 60 * 1000;
      syncSearchTeamMembers(runtime, [team], { debounce: false, now: () => nowMs });
      await vi.waitFor(() => {
        expect(listGithubTeamMembers).toHaveBeenCalledTimes(2);
      });
    } finally {
      await Effect.runPromise(runtime.disposeEffect);
    }
  });

  it("revalidates cached entries against the server when refreshTrigger changes without refetching on unchanged triggers", async () => {
    let nowMs = 1_000_000;
    let call = 0;
    const listGithubTeamMembers = vi.fn(async () => {
      call += 1;
      return {
        members: [{ platform_host: "github.com", login: call === 1 ? "alice" : "bob" }],
      };
    });
    const runtime = makeTestRuntime(listGithubTeamMembers);
    const team = { org: "acme", slug: "payments" };
    let teams = $state([team]);
    let trigger = $state(0);
    const cleanup = $effect.root(() => {
      $effect(() =>
        syncSearchTeamMembers(runtime, teams, { debounce: false, now: () => nowMs, refreshTrigger: trigger }),
      );
    });
    try {
      flushSync();
      expect(hasPendingGitHubTeamLookup([team])).toBe(true);
      await vi.waitFor(() => {
        expect(listGithubTeamMembers).toHaveBeenCalledTimes(1);
      });
      expect(hasPendingGitHubTeamLookup([team])).toBe(false);
      expect(getCachedGitHubTeamMembers(team)).toEqual({
        members: [{ platform_host: "github.com", login: "alice" }],
        incomplete: false,
      });

      // Re-running with the same refreshTrigger (e.g. typing extra terms) does not re-fetch.
      nowMs += 5 * 60 * 1000;
      flushSync(() => {
        teams = [team];
      });
      expect(listGithubTeamMembers).toHaveBeenCalledTimes(1);

      // A view refresh revalidates immediately through the server's cached endpoint
      // instead of waiting another 15-minute browser TTL.
      flushSync(() => {
        trigger += 1;
      });
      await vi.waitFor(() => {
        expect(listGithubTeamMembers).toHaveBeenCalledTimes(2);
      });
      expect(getCachedGitHubTeamMembers(team)).toEqual({
        members: [{ platform_host: "github.com", login: "bob" }],
        incomplete: false,
      });
    } finally {
      cleanup();
      await Effect.runPromise(runtime.disposeEffect);
    }
  });

  it("fetches and caches organization members for bare @org handles", async () => {
    const listGithubTeamMembers = vi.fn(async () => ({ members: [] }));
    const listGithubOrgMembers = vi.fn(async (params: { org: string }) => ({
      members: [{ platform_host: "github.com", login: `${params.org}-member` }],
    }));
    const runtime = makeTestRuntime(listGithubTeamMembers, listGithubOrgMembers);
    try {
      const orgHandle = { org: "acme", slug: "" };
      syncSearchTeamMembers(runtime, [orgHandle], { debounce: false });
      await vi.waitFor(() => {
        expect(getCachedGitHubTeamMembers(orgHandle)).toEqual({
          members: [{ platform_host: "github.com", login: "acme-member" }],
          incomplete: false,
        });
      });
      expect(listGithubOrgMembers).toHaveBeenCalledTimes(1);
      expect(listGithubTeamMembers).not.toHaveBeenCalled();
    } finally {
      await Effect.runPromise(runtime.disposeEffect);
    }
  });

  it("preserves partial completeness into search matching and keeps errors steady during retries", async () => {
    let resolveRetry: (() => void) | undefined;
    let attempt = 0;
    const listGithubTeamMembers = vi.fn(async () => {
      attempt += 1;
      if (attempt === 1) {
        throw new Error("network down");
      }
      if (attempt === 2) {
        await new Promise<void>((resolve) => {
          resolveRetry = resolve;
        });
      }
      return {
        members: [{ platform_host: "github.com", login: "alice" }],
        incomplete: true,
        error: "ghe.example.com: upstream error",
      };
    });
    const runtime = makeTestRuntime(listGithubTeamMembers);
    try {
      const team = { org: "acme", slug: "payments" };
      syncSearchTeamMembers(runtime, [team], { debounce: false });
      await vi.waitFor(() => {
        expect(getSearchTeamLookupStatus([team]).error).toContain("Check that Forge is running, then try again.");
      });
      expect(getCachedGitHubTeamMembers(team)).toBeUndefined();

      // Starting a retry while an error is already recorded must not flicker back to loading.
      syncSearchTeamMembers(runtime, [team], { debounce: false });
      await vi.waitFor(() => {
        expect(listGithubTeamMembers).toHaveBeenCalledTimes(2);
      });
      expect(getSearchTeamLookupStatus([team]).loading).toBe(false);
      expect(getSearchTeamLookupStatus([team]).error).toContain("Couldn't load members of @acme/payments.");
      expect(getSearchTeamLookupStatus([team], { excludedTeams: [team] }).error).toContain(
        "Can't apply !@acme/payments until all members load, so no items are shown. Remove it to see the list.",
      );
      expect(hasPendingGitHubTeamLookup([team])).toBe(false);
      // warningOnly suppresses full lookup errors and loading labels for server-filtered lists.
      expect(getSearchTeamLookupStatus([team], { warningOnly: true })).toEqual({
        loading: false,
        loadingLabels: [],
        error: null,
      });

      resolveRetry?.();
      await vi.waitFor(() => {
        expect(getCachedGitHubTeamMembers(team)).toEqual({
          members: [{ platform_host: "github.com", login: "alice" }],
          incomplete: true,
        });
      });
      expect(getSearchTeamLookupStatus([team]).error).toBe(
        "Some members of @acme/payments are missing. ghe.example.com: upstream error",
      );
      expect(getSearchTeamLookupStatus([team], { warningOnly: true }).error).toBe(
        "Some members of @acme/payments are missing. ghe.example.com: upstream error",
      );
      expect(getSearchTeamLookupStatus([team], { excludedTeams: [team] }).error).toBe(
        "Can't apply !@acme/payments until all members load, so no items are shown. Remove it to see the list. ghe.example.com: upstream error",
      );

      // Healthy github.com inclusions match, while incomplete exclusions stay pending.
      expect(
        matchesSearchQuery(parseSearchQuery("@acme/payments"), ["PR"], {
          target: { provider: "github", platformHost: "github.com", author: "alice" },
          membersFor: getCachedGitHubTeamMembers,
        }),
      ).toBe(true);
      expect(
        matchesSearchQuery(parseSearchQuery("!@acme/payments"), ["PR"], {
          target: { provider: "github", platformHost: "ghe.example.com", author: "carol" },
          membersFor: getCachedGitHubTeamMembers,
        }),
      ).toBe(false);

      // Because the roster is marked incomplete, the next sync retries even within TTL.
      syncSearchTeamMembers(runtime, [team], { debounce: false });
      await vi.waitFor(() => {
        expect(listGithubTeamMembers).toHaveBeenCalledTimes(3);
      });
    } finally {
      await Effect.runPromise(runtime.disposeEffect);
    }
  });

  it("preserves in-flight lookups across refreshes, retries interrupted debounces, and keeps complete caches out of held-exclusion alerts", async () => {
    let resolveFirst: (() => void) | undefined;
    let attempt = 0;
    const listGithubTeamMembers = vi.fn(
      async (_path: { slug: string }, _query: { org: string }, opts?: RequestInit) => {
        attempt += 1;
        if (attempt === 1) {
          await new Promise<void>((resolve, reject) => {
            resolveFirst = resolve;
            opts?.signal?.addEventListener("abort", () => reject(new Error("aborted")));
          });
          return { members: [{ platform_host: "github.com", login: "alice" }] };
        }
        throw new Error("temporary outage");
      },
    );
    const runtime = makeTestRuntime(listGithubTeamMembers);
    const team = { org: "acme", slug: "payments" };
    let teams = $state([team]);
    let trigger = $state(0);
    const cleanup = $effect.root(() => {
      $effect(() => syncSearchTeamMembers(runtime, teams, { refreshTrigger: trigger }));
    });
    try {
      flushSync();
      await vi.waitFor(() => {
        expect(listGithubTeamMembers).toHaveBeenCalledTimes(1);
      });

      // A list poll during the slow lookup must not abort it or drop its result.
      flushSync(() => {
        trigger = 1;
      });
      resolveFirst?.();
      await vi.waitFor(() => {
        expect(getCachedGitHubTeamMembers(team)).toEqual({
          members: [{ platform_host: "github.com", login: "alice" }],
          incomplete: false,
        });
      });

      // Interrupting a debounced revalidation (e.g. typing extra search text) must not suppress
      // the replacement effect from revalidating once the debounce settles.
      flushSync(() => {
        trigger = 2;
      });
      flushSync(() => {
        teams = [team];
      });
      await vi.waitFor(() => {
        expect(listGithubTeamMembers).toHaveBeenCalledTimes(2);
      });

      // The failed revalidation keeps the complete cached roster active, so an excluded mention
      // shows the ordinary lookup error rather than claiming no items are shown.
      await vi.waitFor(() => {
        expect(getSearchTeamLookupStatus([team], { excludedTeams: [team] }).error).toContain(
          "Couldn't load members of @acme/payments.",
        );
      });
      expect(getSearchTeamLookupStatus([team], { excludedTeams: [team] }).error).not.toContain("so no items are shown");
    } finally {
      cleanup();
      await Effect.runPromise(runtime.disposeEffect);
    }
  });

  it("keeps a newer retry inFlight when an earlier multi-team batch finishes", async () => {
    let resolveB: (() => void) | undefined;
    let resolveARetry: (() => void) | undefined;
    let aCalls = 0;
    const listGithubTeamMembers = vi.fn(async ({ slug }: { slug: string }) => {
      if (slug === "alpha") {
        aCalls += 1;
        if (aCalls === 1) throw new Error("first alpha failure");
        await new Promise<void>((resolve) => {
          resolveARetry = resolve;
        });
        return { members: [{ platform_host: "github.com", login: "alice" }] };
      }
      await new Promise<void>((resolve) => {
        resolveB = resolve;
      });
      return { members: [{ platform_host: "github.com", login: "bob" }] };
    });
    const runtime = makeTestRuntime(listGithubTeamMembers);
    const teamA = { org: "acme", slug: "alpha" };
    const teamB = { org: "acme", slug: "beta" };
    try {
      // Batch 1 starts A and B; A fails immediately while B stays pending.
      syncSearchTeamMembers(runtime, [teamA, teamB], { debounce: false });
      await vi.waitFor(() => {
        expect(aCalls).toBe(1);
        expect(getSearchTeamLookupStatus([teamA]).error).not.toBeNull();
      });

      // Batch 2 starts a retry for A while B from batch 1 is still pending.
      syncSearchTeamMembers(runtime, [teamA, teamB], { debounce: false });
      await vi.waitFor(() => {
        expect(aCalls).toBe(2);
      });

      // Finishing B ends batch 1; its cleanup must not clear A's active retry marker.
      resolveB?.();
      await vi.waitFor(() => {
        expect(getCachedGitHubTeamMembers(teamB)).toEqual({
          members: [{ platform_host: "github.com", login: "bob" }],
          incomplete: false,
        });
      });

      // Syncing again while A's retry is still pending must not start a duplicate 3rd call for A.
      syncSearchTeamMembers(runtime, [teamA, teamB], { debounce: false });
      expect(aCalls).toBe(2);

      resolveARetry?.();
      await vi.waitFor(() => {
        expect(getCachedGitHubTeamMembers(teamA)).toEqual({
          members: [{ platform_host: "github.com", login: "alice" }],
          incomplete: false,
        });
      });
    } finally {
      await Effect.runPromise(runtime.disposeEffect);
    }
  });
});
