import { Effect } from "effect";
import { describe, expect, it } from "vite-plus/test";

import type { GeneratedClient } from "../api/generated-api.js";
import { textMatchExamples } from "../../test/textMatchExamples.js";
import { makeAppRuntime } from "../app/runtime.js";
import { createWorkspaceItemSearchStore } from "./workspace-item-search.svelte.js";

const pull = {
  Number: 1,
  Title: "Port the parser",
  Author: "mona",
  repo: { provider: "github", platform_host: "github.com", owner: "acme", name: "widgets", repo_path: "acme/widgets" },
};

describe("workspace item search", () => {
  it.each(textMatchExamples)("finds $query in $text: $match", async ({ query, text, match }) => {
    const client = {
      PullRequestsService: { listPulls: async () => [{ ...pull, Title: text }] },
      IssuesService: { listIssues: async () => [] },
    } as unknown as GeneratedClient;
    const runtime = makeAppRuntime(client);
    const store = createWorkspaceItemSearchStore(runtime);

    await runtime.runCommand(store.refreshEffect, { operation: "test", safeContext: {}, onFailure: () => {} }).exit;

    expect(store.search(query).pulls.map((item) => item.Number)).toEqual(match ? [1] : []);
    await Effect.runPromise(runtime.disposeEffect);
  });

  it("finds a pull request by its zero-padded number typed in full-width digits", async () => {
    const client = {
      PullRequestsService: { listPulls: async () => [pull] },
      IssuesService: { listIssues: async () => [] },
    } as unknown as GeneratedClient;
    const runtime = makeAppRuntime(client);
    const store = createWorkspaceItemSearchStore(runtime);

    await runtime.runCommand(store.refreshEffect, { operation: "test", safeContext: {}, onFailure: () => {} }).exit;

    expect(store.search("#０１").pulls.map((item) => item.Number)).toEqual([1]);
    await Effect.runPromise(runtime.disposeEffect);
  });
});
