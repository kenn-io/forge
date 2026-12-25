import { foldText } from "@kenn-io/kit-ui";
import { Effect, Semaphore } from "effect";
import { authorName } from "../utils/author-name.js";
import { executeGeneratedApiRequest } from "../api/generated-api.js";
import { isTransientPickerReadFailure, retryIdempotentRead } from "../api/retry-policy.js";
import type { Issue, PullRequest } from "../api/types.js";
import type { AppRuntime } from "../app/runtime.js";

// Match the list API's terms, quoted phrases, and SQL LIKE wildcards.
function searchTerms(query: string): RegExp[] {
  const terms: string[] = [];
  let term = "";
  let quote = "";
  for (const char of query.trim()) {
    if (quote) {
      if (char === quote) quote = "";
      else term += char;
    } else if ((char === '"' || char === "'") && !term) {
      quote = char;
    } else if (/\s/.test(char)) {
      if (term.trim()) terms.push(term.trim());
      term = "";
    } else {
      term += char;
    }
  }
  if (term.trim()) terms.push(term.trim());
  return terms.map(
    (value) =>
      new RegExp(
        foldText(value)
          .replace(/[.*+?^${}()|[\]\\]/g, "\\$&")
          .replaceAll("%", ".*")
          .replaceAll("_", "."),
        "is",
      ),
  );
}

// Loads open PRs and issues on demand: the picker and the workspace pages'
// status bar read it. Provider events refresh it only while a workspace page
// shows those counts and otherwise just mark it stale, so the next use
// refetches and other pages make no background reads for it.
export function createWorkspaceItemSearchStore(runtime: AppRuntime) {
  let items = $state.raw<{ pulls: PullRequest[]; issues: Issue[] }>();
  let error = $state("");
  let stale = true;
  const refreshLock = Semaphore.makeUnsafe(1);

  const loadEffect = Effect.gen(function* () {
    yield* Effect.sync(() => {
      error = "";
      stale = false;
    });
    const result = yield* Effect.all(
      {
        pulls: executeGeneratedApiRequest("load open workspace pull requests", (client, signal) =>
          client.PullRequestsService.listPulls({ state: "open" }, { signal }),
        ).pipe((read) => retryIdempotentRead(read, isTransientPickerReadFailure)),
        issues: executeGeneratedApiRequest("load open workspace issues", (client, signal) =>
          client.IssuesService.listIssues({ state: "open" }, { signal }),
        ).pipe((read) => retryIdempotentRead(read, isTransientPickerReadFailure)),
      },
      { concurrency: "unbounded" },
    );
    yield* Effect.sync(() => {
      items = result;
    });
  }).pipe(
    Effect.tapError(() =>
      Effect.sync(() => {
        error = "Could not refresh PRs and issues.";
      }),
    ),
  );
  const refreshEffect = loadEffect.pipe(refreshLock.withPermits(1));

  function ensureLoaded(): void {
    if (items !== undefined && !error && !stale) return;
    runtime.runCommand(loadEffect.pipe(refreshLock.withPermitsIfAvailable(1), Effect.asVoid), {
      operation: "load workspace search items",
      safeContext: {},
      onFailure: () => {},
    });
  }

  function markStale(): void {
    stale = true;
  }

  function search(query: string): { pulls: PullRequest[]; issues: Issue[] } {
    const terms = searchTerms(query);
    const matches = (item: PullRequest | Issue) => {
      const fields = [
        `#${item.Number} ${item.Title}`,
        `${item.Author} ${authorName(item, item.repo)}`,
        "AuthorAccountID" in item ? (item.AuthorAccountID ?? "") : "",
        item.repo.repo_path,
        item.repo.owner,
        item.repo.name,
        ...(item.labels ?? []).map((label) => label.name),
      ].map(foldText);
      return terms.every((term) => fields.some((field) => term.test(field)));
    };
    const exactPRNumber = /^#?0\d+$/.test(query.trim()) ? Number(query.trim().replace(/^#/, "")) : undefined;
    return {
      pulls: (items?.pulls ?? [])
        .filter((item) => (exactPRNumber === undefined ? matches(item) : item.Number === exactPRNumber))
        .slice(0, 30),
      issues: (items?.issues ?? []).filter(matches).slice(0, 30),
    };
  }

  return {
    ensureLoaded,
    markStale,
    refreshEffect,
    search,
    getPulls: () => items?.pulls ?? [],
    getIssues: () => items?.issues ?? [],
    isLoading: () => items === undefined && !error,
    getError: () => error,
  };
}

export type WorkspaceItemSearchStore = ReturnType<typeof createWorkspaceItemSearchStore>;
