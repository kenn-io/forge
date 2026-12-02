import { Effect } from "effect";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { makeAppRuntime } from "../app/runtime.js";
import * as generatedClient from "../api/generated/index.js";
import type { GeneratedClient } from "../api/generated-api.js";
import {
  clearGitHubTeamMembersCache,
  getCachedGitHubTeamMembers,
  syncSearchTeamMembers,
} from "./github-team-members.svelte.js";

afterEach(() => {
  clearGitHubTeamMembersCache();
});

function makeTestRuntime(listGithubTeamMembers: GeneratedClient["RepositoriesService"]["listGithubTeamMembers"]) {
  const client: GeneratedClient = {
    ...generatedClient,
    RepositoriesService: {
      ...generatedClient.RepositoriesService,
      listGithubTeamMembers,
    },
  };
  return makeAppRuntime(client);
}

describe("github-team-members store", () => {
  it("fetches and caches team members, reusing cache until TTL expires", async () => {
    let nowMs = 1_000_000;
    const listGithubTeamMembers = vi.fn(async ({ slug }: { slug: string }, params: { org: string }) => [
      { platform_host: "github.com", login: `${params.org}-${slug}-alice` },
    ]);
    const runtime = makeTestRuntime(listGithubTeamMembers);
    try {
      const team = { org: "acme", slug: "payments" };
      expect(getCachedGitHubTeamMembers(team)).toBeUndefined();

      syncSearchTeamMembers(runtime, [team], { debounce: false, now: () => nowMs });
      await vi.waitFor(() => {
        expect(getCachedGitHubTeamMembers(team)).toEqual([
          { platform_host: "github.com", login: "acme-payments-alice" },
        ]);
      });
      expect(listGithubTeamMembers).toHaveBeenCalledTimes(1);

      // Within TTL, syncSearchTeamMembers does not trigger another request.
      nowMs += 5 * 60 * 1000;
      const noop = syncSearchTeamMembers(runtime, [team], { debounce: false, now: () => nowMs });
      expect(noop).toBeUndefined();
      expect(listGithubTeamMembers).toHaveBeenCalledTimes(1);

      // After TTL, it refreshes.
      nowMs += 15 * 60 * 1000;
      syncSearchTeamMembers(runtime, [team], { debounce: false, now: () => nowMs });
      await vi.waitFor(() => {
        expect(listGithubTeamMembers).toHaveBeenCalledTimes(2);
      });
    } finally {
      await Effect.runPromise(runtime.disposeEffect);
    }
  });
});
