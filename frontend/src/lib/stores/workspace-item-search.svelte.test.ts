import { Effect } from "effect";
import { describe, expect, it } from "vite-plus/test";

import type { GeneratedClient } from "../api/generated-api.js";
import { makeAppRuntime } from "../app/runtime.js";
import { createWorkspaceItemSearchStore } from "./workspace-item-search.svelte.js";

const pull = {
  Number: 1,
  Title: "Port the parser",
  Author: "mona",
  repo: { provider: "github", platform_host: "github.com", owner: "acme", name: "widgets", repo_path: "acme/widgets" },
};

describe("workspace item search", () => {
  it("finds a pull request across accented spellings and by its number in full-width digits", async () => {
    const client = {
      PullRequestsService: { listPulls: async () => [{ ...pull, Title: "Port the Müller parser", Author: "rene" }] },
      IssuesService: { listIssues: async () => [] },
    } as unknown as GeneratedClient;
    const runtime = makeAppRuntime(client);
    const store = createWorkspaceItemSearchStore(runtime);

    await runtime.runCommand(store.refreshEffect, { operation: "test", safeContext: {}, onFailure: () => {} }).exit;

    for (const query of ["muller", "René", "#０１"]) {
      expect(store.search(query).pulls.map((item) => item.Number)).toEqual([1]);
    }
    await Effect.runPromise(runtime.disposeEffect);
  });
});
