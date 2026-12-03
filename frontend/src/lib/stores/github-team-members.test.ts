import { Effect } from "effect";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { makeAppRuntime } from "../app/runtime.js";
import * as generatedClient from "../api/generated/index.js";
import type { GeneratedClient } from "../api/generated-api.js";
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
  it("fetches and caches team members, reusing cache until TTL expires or refreshTrigger fires", async () => {
    let nowMs = 1_000_000;
    const listGithubTeamMembers = vi.fn(async ({ slug }: { slug: string }, params: { org: string }) => ({
      members: [{ platform_host: "github.com", login: `${params.org}-${slug}-alice` }],
    }));
    const runtime = makeTestRuntime(listGithubTeamMembers);
    try {
      const team = { org: "acme", slug: "payments" };
      expect(getCachedGitHubTeamMembers(team)).toBeUndefined();

      syncSearchTeamMembers(runtime, [team], { debounce: false, now: () => nowMs, refreshTrigger: 1 });
      await vi.waitFor(() => {
        expect(getCachedGitHubTeamMembers(team)).toEqual([
          { platform_host: "github.com", login: "acme-payments-alice" },
        ]);
      });
      expect(listGithubTeamMembers).toHaveBeenCalledTimes(1);

      // Within TTL, list refresh does not re-fetch a complete roster.
      nowMs += 5 * 60 * 1000;
      const noop = syncSearchTeamMembers(runtime, [team], { debounce: false, now: () => nowMs, refreshTrigger: 2 });
      expect(noop).toBeUndefined();
      expect(listGithubTeamMembers).toHaveBeenCalledTimes(1);

      // After TTL, a list refresh re-fetches even with the same team query.
      nowMs += 15 * 60 * 1000;
      syncSearchTeamMembers(runtime, [team], { debounce: false, now: () => nowMs, refreshTrigger: 3 });
      await vi.waitFor(() => {
        expect(listGithubTeamMembers).toHaveBeenCalledTimes(2);
      });
    } finally {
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
        expect(getCachedGitHubTeamMembers(orgHandle)).toEqual([{ platform_host: "github.com", login: "acme-member" }]);
      });
      expect(listGithubOrgMembers).toHaveBeenCalledTimes(1);
      expect(listGithubTeamMembers).not.toHaveBeenCalled();
    } finally {
      await Effect.runPromise(runtime.disposeEffect);
    }
  });

  it("surfaces lookup errors without caching empty and retries incomplete or failed lookups on refresh", async () => {
    let failNext = true;
    const listGithubTeamMembers = vi.fn(async () => {
      if (failNext) {
        throw new Error("network down");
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
      syncSearchTeamMembers(runtime, [team], { debounce: false, refreshTrigger: 1 });
      await vi.waitFor(() => {
        expect(getSearchTeamLookupStatus([team]).error).toContain("Couldn't load members for @acme/payments");
      });
      expect(getCachedGitHubTeamMembers(team)).toBeUndefined();

      // Next refresh retries the failed lookup and keeps healthy-host members while surfacing the warning.
      failNext = false;
      syncSearchTeamMembers(runtime, [team], { debounce: false, refreshTrigger: 2 });
      await vi.waitFor(() => {
        expect(getCachedGitHubTeamMembers(team)).toEqual([{ platform_host: "github.com", login: "alice" }]);
      });
      expect(getSearchTeamLookupStatus([team]).error).toBe("ghe.example.com: upstream error");

      // Because the roster is marked incomplete, the next refresh retries it even within TTL.
      syncSearchTeamMembers(runtime, [team], { debounce: false, refreshTrigger: 3 });
      await vi.waitFor(() => {
        expect(listGithubTeamMembers).toHaveBeenCalledTimes(3);
      });
    } finally {
      await Effect.runPromise(runtime.disposeEffect);
    }
  });
});
