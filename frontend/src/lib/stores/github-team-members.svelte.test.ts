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

  it("re-checks expired entries inside a Svelte $effect when refreshTrigger changes", async () => {
    let nowMs = 1_000_000;
    const listGithubTeamMembers = vi.fn(async () => ({
      members: [{ platform_host: "github.com", login: "alice" }],
    }));
    const runtime = makeTestRuntime(listGithubTeamMembers);
    const teams = [{ org: "acme", slug: "payments" }];
    let trigger = $state(0);
    const cleanup = $effect.root(() => {
      $effect(() =>
        syncSearchTeamMembers(runtime, teams, { debounce: false, now: () => nowMs, refreshTrigger: trigger }),
      );
    });
    try {
      flushSync();
      await vi.waitFor(() => {
        expect(listGithubTeamMembers).toHaveBeenCalledTimes(1);
      });

      // Triggering before TTL expires does not re-fetch.
      nowMs += 5 * 60 * 1000;
      flushSync(() => {
        trigger += 1;
      });
      expect(listGithubTeamMembers).toHaveBeenCalledTimes(1);

      // Triggering after TTL expires re-fetches even though teams never changed.
      nowMs += 15 * 60 * 1000;
      flushSync(() => {
        trigger += 1;
      });
      await vi.waitFor(() => {
        expect(listGithubTeamMembers).toHaveBeenCalledTimes(2);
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
});
