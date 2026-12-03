import { startTestTelemetry } from "../testing/telemetry.js";
import { Effect } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { PullRequest, PullsParams } from "../api/types.js";
import type { GeneratedClient } from "../api/generated-api.js";
import type { OwnedAppRuntime } from "../app/runtime.js";
import { makeTestAppRuntime } from "../testing/effect-layers.js";
import { makeGeneratedClient } from "../testing/generated-client.js";
import { GeneratedProblemResponse } from "../api/runtime.js";
import {
  createPullsStore as createRuntimePullsStore,
  PULL_FILTERS_STORAGE_KEY,
  type PullsStore,
  type PullsStoreOptions,
} from "./pulls.svelte.js";
import { dismissFlash, getFlash, getFlashes } from "./flash.svelte.js";
import { involvesMeFilterStorageKey } from "./involves-me-filter.js";
import { unassignedFilterStorageKey } from "./unassigned-filter.js";

let runtime: OwnedAppRuntime | undefined;

type TestPullsStoreOptions = Omit<PullsStoreOptions, "runtime"> & { readonly client: GeneratedClient };

function createPullsStore(options: TestPullsStoreOptions) {
  const { client, ...storeOptions } = options;
  runtime = makeTestAppRuntime(client);
  return createRuntimePullsStore({ ...storeOptions, runtime });
}

async function loadPulls(store: PullsStore): Promise<void> {
  store.loadPulls();
  await vi.waitFor(() => expect(store.isLoading()).toBe(false));
}

beforeEach(() => {
  runtime = undefined;
  localStorage.clear();
});

afterEach(async () => {
  for (const item of getFlashes()) dismissFlash(item.id);
  if (runtime !== undefined) await Effect.runPromise(runtime.disposeEffect);
});

function pull(id: number, repoName: string, lastActivityAt: string, overrides: Partial<PullRequest> = {}): PullRequest {
  const provider = overrides.repo?.provider ?? "github";
  const platformHost = overrides.repo?.platform_host ?? "github.com";
  const owner = overrides.repo?.owner ?? overrides.repo_owner ?? "acme";
  const name = overrides.repo?.name ?? overrides.repo_name ?? repoName;
  const repoPath = overrides.repo?.repo_path ?? `${owner}/${name}`;
  return {
    ID: id,
    Number: id,
    Title: `PR ${id}`,
    LastActivityAt: lastActivityAt,
    repo_owner: owner,
    repo_name: name,
    platform_host: platformHost,
    repo: {
      provider,
      platform_host: platformHost,
      owner,
      name,
      repo_path: repoPath,
    },
    State: "open",
    IsDraft: false,
    ReviewDecision: "",
    CIStatus: "success",
    CIChecksJSON: "[]",
    MergeableState: "clean",
    ...overrides,
  } as PullRequest;
}

function clientWithPulls(data: PullRequest[]): GeneratedClient {
  return makeGeneratedClient({ PullRequestsService: { listPulls: vi.fn(async () => data) } });
}

describe("pulls store display order", () => {
  it("keeps list filters while searching titles from the first page", async () => {
    const get = vi.fn(async () => []);
    const store = createPullsStore({
      client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }),
      getGlobalRepo: () => "acme/api",
    });
    store.setFilterState("closed");
    store.setAttributeFilters(["has_workspace"]);
    store.loadPulls({ q: "author:alice", limit: 30, offset: 60 });
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    await runtime!.runCommand(store.searchTitlesEffect("repair"), {
      operation: "search pull titles",
      safeContext: {},
      onFailure: () => {},
    }).exit;
    expect(get).toHaveBeenLastCalledWith(
      {
        state: "closed",
        repo: "acme/api",
        q: "author:alice",
        attributes: "has_workspace",
        title_contains: "repair",
        limit: 10,
      },
      expect.anything(),
    );
  });

  it.each([
    { state: "closed", attribute: undefined, expected: { state: "closed", limit: 200 } },
    { state: "all", attribute: undefined, expected: { state: "all", limit: 200 } },
    { state: "open", attribute: undefined, expected: { state: "open", limit: 200 } },
    { state: "open", attribute: "has_workspace", expected: { state: "open", attributes: "has_workspace" } },
    { state: "open", attribute: "no_workspace", expected: { state: "open", attributes: "no_workspace" } },
  ] as const)("requests the expected page for $state $attribute", async ({ state, attribute, expected }) => {
    const get = vi.fn(async () => []);
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    store.setFilterState(state);
    if (attribute !== undefined) store.setAttributeFilters([attribute]);
    await loadPulls(store);
    expect(get).toHaveBeenLastCalledWith(expected, expect.anything());
  });

  it.each([
    { state: "closed", attribute: "no_workspace", expected: true },
    { state: "all", attribute: "has_workspace", expected: true },
    { state: "open", attribute: "has_workspace", expected: false },
    { state: "closed", attribute: "draft", expected: false },
  ] as const)("detects when $state $attribute needs title search", async ({ state, attribute, expected }) => {
    const store = createPullsStore({ client: clientWithPulls([]) });
    store.setFilterState(state);
    store.setAttributeFilters([attribute]);
    await loadPulls(store);
    expect(store.isListCapped()).toBe(false);
    expect(store.needsTitleSearch()).toBe(expected);
  });

  it.each([
    { state: "closed", attribute: "has_workspace" },
    { state: "closed", attribute: "no_workspace" },
    { state: "all", attribute: "has_workspace" },
    { state: "all", attribute: "no_workspace" },
  ] as const)("navigates past the hub page under $state $attribute", async ({ state, attribute }) => {
    const matchingWorkspace = attribute === "has_workspace";
    const rows = Array.from({ length: 201 }, (_, index) =>
      pull(index + 1, "api", "2026-05-20T15:00:00Z", {
        workspace: (index === 0 || index === 200) === matchingWorkspace ? ({} as PullRequest["workspace"]) : undefined,
      }),
    );
    const get = vi.fn(async (query?: PullsParams) =>
      rows.slice(0, query?.limit).filter((row) => Boolean(row.workspace) === matchingWorkspace),
    );
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    store.setFilterState(state);
    store.setAttributeFilters([attribute]);
    await loadPulls(store);
    store.selectPR("acme", "api", 1, "github", "github.com", "acme/api");
    store.selectNextPR();
    expect(store.getSelectedPR()?.number).toBe(201);
  });

  it.each(["unloaded", "filtered", "removed"])("navigates from a %s selection in a capped list", async (scenario) => {
    const rows = Array.from({ length: 202 }, (_, index) =>
      pull(index + 1, "api", "2026-05-20T15:00:00Z", { IsDraft: index === 1 }),
    );
    const reply = Promise.withResolvers<PullRequest[]>();
    const get = vi.fn(async (query?: PullsParams) =>
      rows.filter((row) => !query?.numbers || query.numbers.includes(row.Number)).slice(0, query?.limit),
    );
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    if (scenario === "removed") store.selectPR("acme", "api", 1, "github", "github.com", "acme/api");
    await loadPulls(store);
    if (scenario === "unloaded") store.selectPR("acme", "api", 201, "github", "github.com", "acme/api");
    if (scenario === "filtered") {
      store.selectPR("acme", "api", 1, "github", "github.com", "acme/api");
      get.mockImplementationOnce(() => reply.promise);
      store.setAttributeFilters(["draft"]);
    }
    if (scenario === "removed") {
      get.mockResolvedValueOnce(rows.slice(1, 201));
      await loadPulls(store);
      expect(store.isListCapped()).toBe(true);
      get.mockImplementation(async (query?: PullsParams) =>
        rows
          .slice(1)
          .filter((row) => !query?.numbers || query.numbers.includes(row.Number))
          .slice(0, query?.limit),
      );
    }
    store.selectNextPR();
    await vi.waitFor(() => expect(store.getSelectedPR()?.number).toBe(scenario === "unloaded" ? 202 : 2));
    if (scenario === "filtered") {
      reply.resolve([rows[1]!]);
      await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    }
  });

  it.each(["next", "prev"] as const)("loads an unloaded selection before moving %s", async (direction) => {
    const rows = Array.from({ length: 450 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z"));
    const get = vi.fn(async (query?: PullsParams) => rows.slice(0, query?.limit));
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    if (direction === "prev") store.setSearchQuery("PR");
    await loadPulls(store);
    store.selectPR("acme", "api", direction === "next" ? 400 : 201, "github", "github.com", "acme/api");
    const done = vi.fn(() => store.getSelectedPR()?.number);
    if (direction === "next") store.selectNextPR(done);
    else store.selectPrevPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledOnce());
    expect(store.getSelectedPR()?.number).toBe(direction === "next" ? 401 : 200);
    expect(done).toHaveReturnedWith(direction === "next" ? 401 : 200);
  });

  it("finds a selection again after clearing search", async () => {
    const rows = Array.from({ length: 350 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z"));
    const get = vi.fn(async (query?: PullsParams) => (query?.q ? [rows[299]!] : rows.slice(0, query?.limit)));
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    store.setSearchQuery("PR 300");
    await loadPulls(store);
    store.selectPR("acme", "api", 300, "github", "github.com", "acme/api");
    store.setSearchQuery(undefined);
    await loadPulls(store);
    const done = vi.fn();
    store.selectNextPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledOnce());
    expect(store.getSelectedPR()?.number).toBe(301);
  });

  it("keeps the selection when search changes during a navigation lookup", async () => {
    const rows = Array.from({ length: 450 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z"));
    const get = vi.fn(async (query?: PullsParams) => (query?.q ? [rows[0]!] : rows.slice(0, query?.limit)));
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    await loadPulls(store);
    store.selectPR("acme", "api", 400, "github", "github.com", "acme/api");
    const reply = Promise.withResolvers<PullRequest[]>();
    get.mockImplementationOnce(() => reply.promise);
    const done = vi.fn();
    store.selectNextPR(done);
    await vi.waitFor(() => expect(get).toHaveBeenCalledTimes(2));
    store.setSearchQuery("PR 1");
    await loadPulls(store);
    reply.resolve([rows[399]!]);
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(store.getSelectedPR()?.number).toBe(400);
    expect(done).not.toHaveBeenCalled();
  });

  it("navigates under new search filters while an old lookup is pending", async () => {
    const rows = Array.from({ length: 450 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z"));
    const get = vi.fn(async (query?: PullsParams) =>
      query?.q ? [rows[399]!, rows[400]!] : rows.slice(0, query?.limit),
    );
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    await loadPulls(store);
    store.selectPR("acme", "api", 400, "github", "github.com", "acme/api");
    const reply = Promise.withResolvers<PullRequest[]>();
    get.mockImplementationOnce(() => reply.promise);
    store.selectNextPR();
    await vi.waitFor(() => expect(get).toHaveBeenCalledTimes(2));
    store.setSearchQuery("PR 400");
    await loadPulls(store);
    const done = vi.fn();
    store.selectNextPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledOnce());
    expect(store.getSelectedPR()?.number).toBe(401);
    reply.resolve([rows[399]!]);
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(store.getSelectedPR()?.number).toBe(401);
  });

  it("stops searching when the selected pull does not match the list", async () => {
    const rows = Array.from({ length: 1000 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z"));
    const get = vi.fn(async (query?: PullsParams) => (query?.numbers ? [] : rows.slice(0, query?.limit)));
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    await loadPulls(store);
    store.selectPR("acme", "api", 2000, "github", "github.com", "acme/api");
    const done = vi.fn();
    store.selectNextPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledOnce());
    expect(store.getSelectedPR()?.number).toBe(2000);
    expect(get).toHaveBeenCalledTimes(2);
  });

  it("checks an unloaded pull against the active search before navigating", async () => {
    const rows = Array.from({ length: 250 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z"));
    const get = vi.fn(async (query?: PullsParams) =>
      query?.numbers ? rows.filter((row) => query.numbers!.includes(row.Number)) : rows.slice(0, query?.limit),
    );
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    store.setSearchQuery("api");
    await loadPulls(store);
    store.selectPR("acme", "api", 225, "github", "github.com", "acme/api");
    const done = vi.fn();
    store.selectNextPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledOnce());
    expect(store.getSelectedPR()?.number).toBe(226);
    expect(get).toHaveBeenCalledWith(expect.objectContaining({ q: "api", numbers: [225] }), expect.anything());
  });

  it("moves twice when next is pressed twice while loading", async () => {
    const rows = Array.from({ length: 450 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z"));
    const get = vi.fn(async (query?: PullsParams) => rows.slice(0, query?.limit));
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    await loadPulls(store);
    store.selectPR("acme", "api", 400, "github", "github.com", "acme/api");
    const reply = Promise.withResolvers<PullRequest[]>();
    get.mockImplementationOnce(() => reply.promise);
    store.selectNextPR();
    store.selectNextPR();
    await vi.waitFor(() => expect(get).toHaveBeenCalledTimes(2));
    reply.resolve(rows.slice(0, 400));
    await vi.waitFor(() => expect(store.getSelectedPR()?.number).toBe(402));
  });

  it("keeps mixed navigation keys in order while loading", async () => {
    const rows = Array.from({ length: 450 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z"));
    const get = vi.fn(async (query?: PullsParams) => rows.slice(0, query?.limit));
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    await loadPulls(store);
    store.selectPR("acme", "api", 400, "github", "github.com", "acme/api");
    const reply = Promise.withResolvers<PullRequest[]>();
    get.mockImplementationOnce(() => reply.promise);
    const seen: number[] = [];
    const done = () => seen.push(store.getSelectedPR()!.number);
    store.selectNextPR(done);
    store.selectPrevPR(done);
    await vi.waitFor(() => expect(get).toHaveBeenCalledTimes(2));
    reply.resolve(rows.slice(0, 400));
    await vi.waitFor(() => expect(seen).toEqual([401, 400]));
  });

  it("expands a fixed list for navigation and keeps its repository filter on refresh", async () => {
    const rows = Array.from({ length: 450 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z"));
    const get = vi.fn(async (query?: PullsParams) => rows.slice(0, query?.limit));
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    store.loadPulls({ repo: "acme/api", limit: 30 });
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    store.selectPR("acme", "api", 31, "github", "github.com", "acme/api");
    const done = vi.fn();
    store.selectNextPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledOnce());
    expect(store.getSelectedPR()?.number).toBe(32);
    expect(get).toHaveBeenLastCalledWith(expect.objectContaining({ repo: "acme/api", limit: 200 }), expect.anything());
    await runtime!.runCommand(store.loadPullsEffect(), { operation: "refresh pulls", safeContext: {} });
    expect(get).toHaveBeenLastCalledWith(expect.objectContaining({ repo: "acme/api", limit: 200 }), expect.anything());
    store.loadPulls({ repo: "acme/api", limit: 30 });
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    expect(get).toHaveBeenLastCalledWith(expect.objectContaining({ repo: "acme/api", limit: 30 }), expect.anything());
  });

  it.each(["next", "prev"] as const)("loads the rest of a group before moving %s", async (direction) => {
    const api = Array.from({ length: 200 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z"));
    const web = pull(500, "web", "2026-05-20T15:00:00Z");
    const rows = [api[0]!, web, ...api.slice(1)];
    const get = vi.fn(async (query?: PullsParams) => rows.slice(0, query?.limit));
    const store = createPullsStore({
      client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }),
      getGroupByRepo: () => true,
    });
    await loadPulls(store);
    if (direction === "next") store.selectPR("acme", "api", 199, "github", "github.com", "acme/api");
    else store.selectPR("acme", "web", 500, "github", "github.com", "acme/web");
    const done = vi.fn();
    if (direction === "next") store.selectNextPR(done);
    else store.selectPrevPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledOnce());
    expect(store.getSelectedPR()?.number).toBe(200);
  });

  it("keeps the selected group row on refresh and reloads the group on navigation", async () => {
    const api = [pull(1, "api", "2026-05-20T15:00:00Z"), pull(200, "api", "2026-05-20T15:00:00Z")];
    const web = Array.from({ length: 200 }, (_, index) => pull(index + 500, "web", "2026-05-20T15:00:00Z"));
    let rows = [api[0]!, ...web, api[1]!];
    const get = vi.fn(async (query?: PullsParams) => {
      const matching = query?.repo
        ? rows.filter((row) => query.repo!.includes(`${row.repo_owner}/${row.repo_name}`))
        : rows;
      return matching.slice(0, query?.limit);
    });
    const store = createPullsStore({
      client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }),
      getGroupByRepo: () => true,
    });
    await loadPulls(store);
    store.selectPR("acme", "api", 1, "github", "github.com", "acme/api");
    const done = vi.fn();
    store.selectNextPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledOnce());
    expect(store.getSelectedPR()?.number).toBe(200);
    rows = [...rows, pull(201, "api", "2026-05-20T15:00:00Z")];
    await runtime!.runCommand(store.reconcilePullsEffect(), { operation: "refresh pulls", safeContext: {} }).exit;
    expect(store.getPulls().some((row) => row.ID === 200)).toBe(true);
    get.mockClear();
    store.selectNextPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledTimes(2));
    expect(get).toHaveBeenCalledWith(
      expect.objectContaining({ repo: "github|github.com/acme/api" }),
      expect.anything(),
    );
    expect(store.getSelectedPR()?.number).toBe(201);
  });

  it.each(["next", "prev"] as const)(
    "loads the gap when moving %s to a retained group row after refresh",
    async (direction) => {
      const api = [1, 200, 201].map((id) => pull(id, "api", "2026-05-20T15:00:00Z"));
      const web = Array.from({ length: 200 }, (_, index) => pull(index + 500, "web", "2026-05-20T15:00:00Z"));
      const rows = [api[0]!, ...web, api[1]!, api[2]!];
      const get = vi.fn(async (query?: PullsParams) => {
        const matching = query?.repo
          ? rows.filter((row) => query.repo!.includes(`${row.repo_owner}/${row.repo_name}`))
          : rows;
        return matching.slice(0, query?.limit);
      });
      const store = createPullsStore({
        client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }),
        getGroupByRepo: () => true,
      });
      await loadPulls(store);
      store.selectPR("acme", "api", 1, "github", "github.com", "acme/api");
      const done = vi.fn();
      store.selectNextPR(done);
      await vi.waitFor(() => expect(done).toHaveBeenCalledTimes(1));
      store.selectNextPR(done);
      await vi.waitFor(() => expect(done).toHaveBeenCalledTimes(2));
      expect(store.getSelectedPR()?.number).toBe(201);
      await runtime!.runCommand(store.reconcilePullsEffect(), { operation: "refresh pulls", safeContext: {} }).exit;
      if (direction === "next") store.selectPR("acme", "api", 1, "github", "github.com", "acme/api");
      if (direction === "next") store.selectNextPR(done);
      else store.selectPrevPR(done);
      await vi.waitFor(() => expect(done).toHaveBeenCalledTimes(3));
      expect(store.getSelectedPR()?.number).toBe(200);
    },
  );

  it("bounds repeated prefix reads for a deep flat link", async () => {
    const rows = Array.from({ length: 10000 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z"));
    let received = 0;
    const get = vi.fn(async (query?: PullsParams) => {
      const result = rows.filter((row) => !query?.numbers || query.numbers.includes(row.Number)).slice(0, query?.limit);
      received += result.length;
      return result;
    });
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    await loadPulls(store);
    store.selectPR("acme", "api", 9999, "github", "github.com", "acme/api");
    const done = vi.fn();
    store.selectNextPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledOnce(), { timeout: 10000 });
    expect(store.getSelectedPR()?.number).toBe(10000);
    expect(received).toBeLessThanOrEqual(40000);
  });

  it.each(["existing", "appended"] as const)(
    "keeps navigation-loaded rows in an %s group after a poll",
    async (group) => {
      const api = [901, 902, 903].map((id) => pull(id, "api", "2026-05-20T15:00:00Z"));
      const web = Array.from({ length: 200 }, (_, index) => pull(index + 1, "web", "2026-05-20T15:00:00Z"));
      const rows = group === "existing" ? [api[0]!, ...web, ...api.slice(1)] : [...web, ...api];
      const get = vi.fn(async (query?: PullsParams) =>
        rows
          .filter(
            (row) =>
              (!query?.repo || query.repo.endsWith(`/${row.repo.repo_path}`)) &&
              (!query?.numbers || query.numbers.includes(row.Number)),
          )
          .slice(0, query?.limit),
      );
      const store = createPullsStore({
        client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }),
        getGroupByRepo: () => true,
      });
      await loadPulls(store);
      store.selectPR("acme", "api", 901, "github", "github.com", "acme/api");
      const done = vi.fn();
      store.selectNextPR(done);
      await vi.waitFor(() => expect(done).toHaveBeenCalledOnce());
      expect(store.getSelectedPR()?.number).toBe(902);
      expect(
        store
          .getPulls()
          .filter((row) => row.repo_name === "api")
          .map((row) => row.Number),
      ).toEqual([901, 902, 903]);
      await runtime!.runCommand(store.reconcilePullsEffect(), { operation: "refresh pulls", safeContext: {} }).exit;
      expect(
        store
          .getPulls()
          .filter((row) => row.repo_name === "api")
          .map((row) => row.Number),
      ).toEqual([901, 902, 903]);
    },
  );

  it("keeps a selected group row when new matches push it beyond the refreshed group", async () => {
    const api = [901, 902, 903].map((id) => pull(id, "api", "2026-05-20T15:00:00Z"));
    const web = Array.from({ length: 200 }, (_, index) => pull(index + 1, "web", "2026-05-20T15:00:00Z"));
    let rows = [api[0]!, ...web, ...api.slice(1)];
    const get = vi.fn(async (query?: PullsParams) =>
      rows
        .filter(
          (row) =>
            (!query?.repo || query.repo.endsWith(`/${row.repo.repo_path}`)) &&
            (!query?.numbers || query.numbers.includes(row.Number)),
        )
        .slice(0, query?.limit),
    );
    const store = createPullsStore({
      client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }),
      getGroupByRepo: () => true,
    });
    await loadPulls(store);
    store.selectPR("acme", "api", 901, "github", "github.com", "acme/api");
    const done = vi.fn();
    store.selectNextPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledOnce());
    expect(store.getSelectedPR()?.number).toBe(902);
    store.selectNextPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledTimes(2));
    expect(store.getSelectedPR()?.number).toBe(903);
    expect(get).toHaveBeenCalledWith(
      expect.objectContaining({ repo: "github|github.com/acme/api" }),
      expect.anything(),
    );
    rows = [api[0]!, ...web, pull(900, "api", "2026-05-20T15:00:00Z"), ...api.slice(1)];
    await runtime!.runCommand(store.reconcilePullsEffect(), { operation: "refresh pulls", safeContext: {} }).exit;
    expect(store.getPulls().map((row) => row.Number)).toContain(903);
    store.selectPrevPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledTimes(3));
    expect(store.getSelectedPR()?.number).toBe(902);
  });

  it("avoids reading unrelated repositories to find a group neighbor", async () => {
    const rows = [
      pull(1, "api", "2026-05-20T15:00:00Z"),
      ...Array.from({ length: 800 }, (_, index) => pull(index + 2, "web", "2026-05-20T15:00:00Z")),
      pull(1000, "api", "2026-05-20T15:00:00Z"),
    ];
    let received = 0;
    const get = vi.fn(async (query?: PullsParams) => {
      const matching = query?.repo
        ? rows.filter((row) => query.repo!.includes(`${row.repo_owner}/${row.repo_name}`))
        : rows;
      const result = matching.slice(0, query?.limit);
      received += result.length;
      return result;
    });
    const store = createPullsStore({
      client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }),
      getGroupByRepo: () => true,
    });
    await loadPulls(store);
    store.selectPR("acme", "api", 1, "github", "github.com", "acme/api");
    const done = vi.fn();
    store.selectNextPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledOnce());
    expect(store.getSelectedPR()?.number).toBe(1000);
    expect(received).toBeLessThanOrEqual(400);
  });

  it("finds a linked pull in an unloaded repository group under search", async () => {
    const rows = [
      ...Array.from({ length: 800 }, (_, index) => pull(index + 1, "web", "2026-05-20T15:00:00Z")),
      pull(901, "api", "2026-05-20T15:00:00Z"),
      pull(902, "api", "2026-05-20T15:00:00Z"),
    ];
    let received = 0;
    const get = vi.fn(async (query?: PullsParams) => {
      const result = rows
        .filter(
          (row) =>
            (!query?.repo || query.repo.endsWith(`/${row.repo.repo_path}`)) &&
            (!query?.numbers || query.numbers.includes(row.Number)),
        )
        .slice(0, query?.limit);
      received += result.length;
      return result;
    });
    const store = createPullsStore({
      client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }),
      getGroupByRepo: () => true,
    });
    store.setSearchQuery("PR");
    await loadPulls(store);
    store.selectPR("acme", "api", 901, "github", "github.com", "acme/api");
    const done = vi.fn();
    store.selectNextPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledOnce());
    expect(store.getSelectedPR()?.number).toBe(902);
    expect(received).toBeLessThanOrEqual(400);
    expect(get).toHaveBeenCalledWith(
      expect.objectContaining({ q: "PR", repo: "github|github.com/acme/api" }),
      expect.anything(),
    );
  });

  it("continues reading the selected repository until a deeper linked pull is loaded", async () => {
    const rows = [
      ...Array.from({ length: 800 }, (_, index) => pull(index + 1, "web", "2026-05-20T15:00:00Z")),
      ...Array.from({ length: 450 }, (_, index) => pull(index + 1000, "api", "2026-05-20T15:00:00Z")),
    ];
    const get = vi.fn(async (query?: PullsParams) =>
      rows
        .filter(
          (row) =>
            (!query?.repo || query.repo.endsWith(`/${row.repo.repo_path}`)) &&
            (!query?.numbers || query.numbers.includes(row.Number)),
        )
        .slice(0, query?.limit),
    );
    const store = createPullsStore({
      client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }),
      getGroupByRepo: () => true,
    });
    await loadPulls(store);
    store.selectPR("acme", "api", 1300, "github", "github.com", "acme/api");
    const done = vi.fn();
    store.selectNextPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledOnce());
    expect(store.getSelectedPR()?.number).toBe(1301);
    expect(
      get.mock.calls
        .slice(1)
        .every(([query]) => query?.repo === "github|github.com/acme/api" || query?.numbers?.includes(1300)),
    ).toBe(true);
    expect(get.mock.calls.filter(([query]) => query?.repo).map(([query]) => query?.limit)).toEqual([200, 400]);
  });

  it("finds a group neighbor when a spoke filters workspaces after the hub limit", async () => {
    const rows = [
      pull(1, "api", "2026-05-20T15:00:00Z"),
      ...Array.from({ length: 199 }, (_, index) => pull(index + 2, "web", "2026-05-20T15:00:00Z")),
      ...Array.from({ length: 200 }, (_, index) =>
        pull(index + 201, "api", "2026-05-20T15:00:00Z", { workspace: {} as PullRequest["workspace"] }),
      ),
      pull(401, "api", "2026-05-20T15:00:00Z"),
    ];
    const get = vi.fn(async (query?: PullsParams) =>
      rows
        .filter((row) => !query?.repo || query.repo.endsWith(`/${row.repo.repo_path}`))
        .slice(0, query?.limit)
        .filter((row) => query?.attributes !== "no_workspace" || !row.workspace),
    );
    const store = createPullsStore({
      client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }),
      getGroupByRepo: () => true,
    });
    store.setFilterState("closed");
    store.setAttributeFilters(["no_workspace"]);
    await loadPulls(store);
    store.selectPR("acme", "api", 1, "github", "github.com", "acme/api");
    const done = vi.fn();
    store.selectNextPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledOnce());
    expect(store.getSelectedPR()?.number).toBe(401);
  });

  it("finds the preceding group before moving up from a linked pull", async () => {
    const rows = [
      ...Array.from({ length: 200 }, (_, index) => pull(index + 1, "web", "2026-05-20T15:00:00Z")),
      pull(900, "other", "2026-05-20T15:00:00Z"),
      ...Array.from({ length: 250 }, (_, index) => pull(index + 901, "api", "2026-05-20T15:00:00Z")),
    ];
    const get = vi.fn(async (query?: PullsParams) =>
      rows
        .filter(
          (row) =>
            (!query?.repo || query.repo.endsWith(`/${row.repo.repo_path}`)) &&
            (!query?.numbers || query.numbers.includes(row.Number)),
        )
        .slice(0, query?.limit),
    );
    const store = createPullsStore({
      client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }),
      getGroupByRepo: () => true,
    });
    await loadPulls(store);
    store.selectPR("acme", "api", 901, "github", "github.com", "acme/api");
    const done = vi.fn();
    store.selectPrevPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledOnce());
    expect(store.getSelectedPR()?.number).toBe(900);
  });

  it.each(["next", "prev"] as const)("reads the rest of a repository group before moving %s", async (direction) => {
    const rows = [
      pull(1, "api", "2026-05-20T15:00:00Z"),
      ...Array.from({ length: 199 }, (_, index) => pull(index + 2, "web", "2026-05-20T15:00:00Z")),
      ...Array.from({ length: 450 }, (_, index) => pull(index + 201, "api", "2026-05-20T15:00:00Z")),
    ];
    const get = vi.fn(async (query?: PullsParams) =>
      rows.filter((row) => !query?.repo || query.repo.endsWith(`/${row.repo.repo_path}`)).slice(0, query?.limit),
    );
    const store = createPullsStore({
      client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }),
      getGroupByRepo: () => true,
    });
    store.setSearchQuery("PR");
    await loadPulls(store);
    if (direction === "next") store.selectPR("acme", "api", 1, "github", "github.com", "acme/api");
    else store.selectPR("acme", "web", 2, "github", "github.com", "acme/web");
    const done = vi.fn();
    if (direction === "next") store.selectNextPR(done);
    else store.selectPrevPR(done);
    await vi.waitFor(() => expect(done).toHaveBeenCalledOnce());
    expect(store.getSelectedPR()?.number).toBe(direction === "next" ? 201 : 650);
    expect(get).toHaveBeenLastCalledWith(
      expect.objectContaining({ repo: "github|github.com/acme/api", q: "PR", state: "open" }),
      expect.anything(),
    );
    expect(get.mock.calls.slice(1).every(([query]) => query?.repo !== undefined)).toBe(true);
  });

  it("moves to a loaded stack member without fetching more rows", async () => {
    const rows = Array.from({ length: 200 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z"));
    rows[1] = pull(2, "api", "2026-05-20T15:00:00Z", { stack: { stack_id: 7, position: 1, size: 2 } });
    const get = vi.fn(async () => rows);
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    await loadPulls(store);
    store.setStackTree(true);
    store.selectPR("acme", "api", 1, "github", "github.com", "acme/api");
    store.selectNextPR();
    expect(store.getSelectedPR()?.number).toBe(2);
    expect(get).toHaveBeenCalledTimes(1);
  });

  it("keeps the selection when a navigation page fails", async () => {
    const rows = Array.from({ length: 201 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z"));
    const get = vi.fn(async (query?: PullsParams) => rows.slice(0, query?.limit));
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    await loadPulls(store);
    store.selectPR("acme", "api", 201, "github", "github.com", "acme/api");
    get.mockRejectedValueOnce(
      new GeneratedProblemResponse({ status: 400, title: "Bad request" }, Response.json({}, { status: 400 })),
    );
    const done = vi.fn();
    store.selectNextPR(done);
    await vi.waitFor(() => expect(getFlash()).not.toBeNull());
    expect(store.getSelectedPR()?.number).toBe(201);
    expect(done).not.toHaveBeenCalled();
  });

  it.each(["changes", "clears"])("cancels a navigation when the selection %s during loading", async (change) => {
    const rows = Array.from({ length: 450 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z"));
    const get = vi.fn(async (query?: PullsParams) => rows.slice(0, query?.limit));
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    await loadPulls(store);
    store.selectPR("acme", "api", 400, "github", "github.com", "acme/api");
    const reply = Promise.withResolvers<PullRequest[]>();
    get.mockImplementationOnce(() => reply.promise);
    const done = vi.fn();
    store.selectNextPR(done);
    await vi.waitFor(() => expect(get).toHaveBeenCalledTimes(2));
    if (change === "clears") store.clearSelection();
    else store.selectPR("acme", "api", 1, "github", "github.com", "acme/api");
    reply.resolve(rows.slice(0, 400));
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    expect(store.getSelectedPR()?.number).toBe(change === "clears" ? undefined : 1);
    expect(done).not.toHaveBeenCalled();
    expect(get).toHaveBeenCalledTimes(2);
  });

  it("keeps the grown page during polls and reconciliation", async () => {
    const rows = Array.from({ length: 450 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z"));
    const get = vi.fn(async (query?: PullsParams) => rows.slice(0, query?.limit));
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    store.setFilterState("closed");
    await loadPulls(store);

    const reply = Promise.withResolvers<PullRequest[]>();
    get.mockImplementationOnce(() => reply.promise);
    store.loadMorePulls();
    expect(store.isLoadingMore()).toBe(true);
    await vi.waitFor(() => expect(get).toHaveBeenCalledTimes(2));
    store.loadPulls();
    expect(store.isLoadingMore()).toBe(true);
    reply.resolve(rows.slice(0, 400));
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    expect(get).toHaveBeenCalledTimes(2);
    expect(get).toHaveBeenLastCalledWith({ state: "closed", limit: 400 }, expect.anything());
    expect(store.getPulls()).toHaveLength(400);

    await runtime!.runCommand(store.reconcilePullsEffect(), {
      operation: "reconcile paged pulls",
      safeContext: {},
      onFailure: () => {},
    }).exit;
    expect(get).toHaveBeenLastCalledWith({ state: "closed", limit: 400 }, expect.anything());

    store.loadMorePulls();
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    expect(store.getPulls()).toHaveLength(450);
    expect(store.isListCapped()).toBe(false);
    get.mockClear();
    store.loadMorePulls();
    expect(get).not.toHaveBeenCalled();
  });

  it.each(["search", "state"])("resets the grown page after changing %s", async (filter) => {
    const get = vi.fn(async (query?: PullsParams) =>
      Array.from({ length: query?.limit ?? 0 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z")),
    );
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    store.setFilterState("closed");
    await loadPulls(store);
    store.loadMorePulls();
    await vi.waitFor(() => expect(store.getPulls()).toHaveLength(400));

    if (filter === "search") store.setSearchQuery("parser");
    if (filter === "state") store.setFilterState("all");
    await loadPulls(store);
    expect(get).toHaveBeenLastCalledWith(expect.objectContaining({ limit: 200 }), expect.anything());
    expect(store.getPulls()).toHaveLength(200);
  });

  it("reloads from the first page with an attribute filter applied on the server", async () => {
    const rows = Array.from({ length: 600 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z"));
    const get = vi.fn(async (query?: PullsParams) => rows.slice(0, query?.limit));
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    store.setFilterState("closed");
    await loadPulls(store);
    store.loadMorePulls();
    await vi.waitFor(() => expect(store.getPulls()).toHaveLength(400));
    get.mockClear();
    // A filter change is a new query, so it starts again from the first page.
    store.toggleAttributeFilter("draft");
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    expect(get).toHaveBeenLastCalledWith({ state: "closed", limit: 200, attributes: "draft" }, expect.anything());
  });

  it("rolls back the page after a failed load more and allows retry", async () => {
    const rows = Array.from({ length: 400 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z"));
    const get = vi.fn(async (query?: PullsParams) => rows.slice(0, query?.limit));
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    store.setFilterState("closed");
    await loadPulls(store);
    get.mockRejectedValueOnce(
      new GeneratedProblemResponse({ status: 400, title: "Bad request" }, Response.json({}, { status: 400 })),
    );
    store.loadMorePulls();
    await vi.waitFor(() => expect(store.isLoadingMore()).toBe(false));
    expect(store.getError()).not.toBeNull();
    expect(store.getMoreRows().problem).toMatchObject({ retryable: true });
    expect(getFlash()).toBeNull();
    expect(store.getPulls()).toHaveLength(200);
    await loadPulls(store);
    expect(get).toHaveBeenLastCalledWith({ state: "closed", limit: 200 }, expect.anything());
    expect(store.getMoreRows().problem).toBeNull();
    store.getMoreRows().retry(store.loadMorePulls);
    expect(store.isLoadingMore()).toBe(true);
    await vi.waitFor(() => expect(store.getPulls()).toHaveLength(400));
    expect(store.isLoadingMore()).toBe(false);
    expect(get).toHaveBeenLastCalledWith({ state: "closed", limit: 400 }, expect.anything());
    get.mockRejectedValueOnce(
      new GeneratedProblemResponse({ status: 400, title: "Bad request" }, Response.json({}, { status: 400 })),
    );
    store.loadMorePulls();
    await vi.waitFor(() => expect(store.isLoadingMore()).toBe(false));
    expect(store.getMoreRows().problem).toMatchObject({ retryable: true });
    store.setFilterState("all");
    store.loadPulls();
    expect(store.getMoreRows().problem).toBeNull();
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
  });

  it("reports when a bounded list filled the requested chunk", async () => {
    const get = vi.fn(async () =>
      Array.from({ length: 30 }, (_, index) => pull(index + 1, "api", "2026-05-20T15:00:00Z")),
    );
    const store = createPullsStore({
      client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }),
    });

    store.loadPulls({ limit: 30 });
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));

    expect(store.isListCapped()).toBe(true);

    get.mockClear();
    const refresh = runtime!.runCommand(store.reconcilePullsEffect(), {
      operation: "reconcile bounded pulls",
      safeContext: {},
      onFailure: () => {},
    });
    await refresh.exit;

    expect(get).toHaveBeenCalledWith(expect.objectContaining({ limit: 30 }), expect.anything());
  });

  it("preserves the bounded list request after starring a pull request", async () => {
    const listed = pull(7, "api", "2026-05-20T15:00:00Z");
    const get = vi.fn(async () => [listed]);
    const store = createPullsStore({
      client: makeGeneratedClient({
        PullRequestsService: { listPulls: get },
        SettingsService: { setStarred: vi.fn(async () => undefined) },
      }),
    });
    const ref = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "api",
      repoPath: "acme/api",
    };
    store.loadPulls({ limit: 30 });
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    get.mockClear();

    store.togglePRStar(ref, 7, false);

    await vi.waitFor(() => expect(get).toHaveBeenCalledTimes(1));
    expect(get).toHaveBeenCalledWith(expect.objectContaining({ limit: 30 }), expect.anything());
  });

  it("persists and sends the Involves me filter", async () => {
    const get = vi.fn(async () => []);
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });

    store.setInvolvesMe("require");
    await loadPulls(store);

    expect(localStorage.getItem(involvesMeFilterStorageKey("pulls"))).toBe("1");
    expect(get).toHaveBeenCalledWith(expect.objectContaining({ involves_me: true }), expect.anything());
  });

  it("persists and sends the Unassigned filter", async () => {
    const get = vi.fn(async () => []);
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });

    store.setUnassigned("require");
    await loadPulls(store);

    expect(localStorage.getItem(unassignedFilterStorageKey("pulls"))).toBe("1");
    expect(get).toHaveBeenCalledWith(expect.objectContaining({ unassigned: true }), expect.anything());
  });

  it("persists and sends the opposite of Involves me and Unassigned", async () => {
    const get = vi.fn(async () => []);
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });

    store.setInvolvesMe("exclude");
    store.setUnassigned("exclude");
    await loadPulls(store);

    expect(localStorage.getItem(involvesMeFilterStorageKey("pulls"))).toBe("0");
    expect(localStorage.getItem(unassignedFilterStorageKey("pulls"))).toBe("0");
    const query = get.mock.calls.at(-1)![0] as Record<string, unknown>;
    expect(query).toMatchObject({ not_involves_me: true, assigned: true });
    expect(query).not.toHaveProperty("involves_me");
    expect(query).not.toHaveProperty("unassigned");

    const reloaded = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    expect(reloaded.getInvolvesMe()).toBe("exclude");
    expect(reloaded.getUnassigned()).toBe("exclude");

    store.setInvolvesMe(undefined);
    expect(store.getInvolvesMe()).toBeUndefined();
    expect(localStorage.getItem(involvesMeFilterStorageKey("pulls"))).toBeNull();
  });

  it("persists state, starred, attribute, and label filters across reload and clears storage at defaults", async () => {
    const get = vi.fn(async () => []);
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });

    store.setFilterState("closed");
    store.setFilterStarred(true);
    store.cycleAttributeFilter("draft", "not_draft");
    store.cycleAttributeFilter("draft", "not_draft");
    store.toggleAttributeFilter("passed_ci");
    store.cycleLabelFilter("Bug");
    store.cycleLabelFilter("Docs");
    store.cycleLabelFilter("Docs");
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));

    get.mockClear();
    const reloaded = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    expect(reloaded.getFilterState()).toBe("closed");
    expect(reloaded.getFilterStarred()).toBe(true);
    expect(reloaded.getAttributeFilters()).toEqual(["not_draft", "passed_ci"]);
    expect([...reloaded.getLabelFilters().values()]).toEqual([
      { name: "Bug", mode: "require" },
      { name: "Docs", mode: "exclude" },
    ]);

    await loadPulls(reloaded);
    expect(get).toHaveBeenLastCalledWith(
      expect.objectContaining({
        state: "closed",
        starred: true,
        attributes: "not_draft,passed_ci",
        labels: ["Bug"],
        exclude_labels: ["Docs"],
      }),
      expect.anything(),
    );

    reloaded.setFilterState("open");
    reloaded.setFilterStarred(false);
    reloaded.clearAttributeFilters();
    reloaded.clearLabelFilters();
    await vi.waitFor(() => expect(reloaded.isLoading()).toBe(false));
    expect(localStorage.getItem(PULL_FILTERS_STORAGE_KEY)).toBeNull();
  });

  it("normalizes corrupt or conflicting stored pull filters", () => {
    const get = vi.fn(async () => []);

    localStorage.setItem(PULL_FILTERS_STORAGE_KEY, "{not valid json");
    const fromCorrupt = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    expect(fromCorrupt.getFilterState()).toBe("open");
    expect(fromCorrupt.getFilterStarred()).toBe(false);
    expect(fromCorrupt.getAttributeFilters()).toEqual([]);
    expect(fromCorrupt.getLabelFilters().size).toBe(0);

    localStorage.setItem(
      PULL_FILTERS_STORAGE_KEY,
      JSON.stringify({
        state: "bogus",
        starred: "yes",
        attributes: ["ready", "draft", "not_draft", "unknown_attr", "passed_ci", "failed_ci", "approved", "approved"],
        labels: [
          { name: "Bug", mode: "require" },
          { name: "bug", mode: "exclude" },
          { name: "   ", mode: "require" },
          { name: "docs", mode: "invalid" },
          null,
        ],
      }),
    );
    const normalized = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    expect(normalized.getFilterState()).toBe("open");
    expect(normalized.getFilterStarred()).toBe(false);
    expect(normalized.getAttributeFilters()).toEqual(["not_draft", "failed_ci", "approved"]);
    expect([...normalized.getLabelFilters().values()]).toEqual([{ name: "bug", mode: "exclude" }]);
  });

  it("drops stored attribute filters the PR menu cannot display or clear", async () => {
    const draftPR = pull(1, "api", "2026-05-20T15:00:00Z", { IsDraft: true });
    const readyPR = pull(2, "api", "2026-05-20T14:00:00Z", { IsDraft: false });
    const get = vi.fn(async () => [draftPR, readyPR]);

    localStorage.setItem(PULL_FILTERS_STORAGE_KEY, JSON.stringify({ attributes: ["ready"] }));
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });

    expect(store.getAttributeFilters()).toEqual([]);
    await loadPulls(store);
    expect(get).toHaveBeenLastCalledWith({ state: "open", limit: 200 }, expect.anything());
    expect(store.getFilteredPulls().map((pr) => pr.ID)).toEqual([1, 2]);
  });

  it("aborts a list request when its query changes", async () => {
    let firstSignal: AbortSignal | undefined;
    const get = vi
      .fn()
      .mockImplementationOnce((_query: unknown, options?: { signal?: AbortSignal }) => {
        firstSignal = options?.signal;
        return new Promise((_resolve, reject) => {
          firstSignal?.addEventListener("abort", () => {
            reject(new DOMException("aborted", "AbortError"));
          });
        });
      })
      .mockResolvedValueOnce([]);
    const store = createPullsStore({
      client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }),
    });

    store.loadPulls({ q: "old" });
    await vi.waitFor(() => expect(get).toHaveBeenCalledTimes(1));
    store.loadPulls({ q: "new" });
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));

    expect(firstSignal?.aborted).toBe(true);
  });

  it("flashes star failures without replacing list load errors", async () => {
    const store = createPullsStore({
      client: makeGeneratedClient({
        SettingsService: {
          unsetStarred: vi.fn(async () => {
            throw new GeneratedProblemResponse(
              { status: 403, title: "Forbidden", detail: "permission denied" },
              Response.json({}, { status: 403 }),
            );
          }),
        },
      }),
    });

    const result = store.togglePRStar(
      { provider: "github", platformHost: "github.com", owner: "acme", name: "api", repoPath: "acme/api" },
      7,
      true,
    );

    expect(result).toBeUndefined();
    await vi.waitFor(() => expect(getFlash()?.message).toBe("permission denied"));
    expect(getFlash()).toMatchObject({ message: "permission denied", tone: "danger" });
    expect(store.getError()).toBeNull();
  });

  it("sends unstar identity without a DELETE request body", async () => {
    const listed = pull(7, "api", "2026-05-20T15:00:00Z", { Starred: true });
    const remove = vi.fn().mockResolvedValue(undefined);
    const get = vi
      .fn()
      .mockResolvedValueOnce([listed])
      .mockResolvedValue([{ ...listed, Starred: false }]);
    const store = createPullsStore({
      client: makeGeneratedClient({
        PullRequestsService: { listPulls: get },
        SettingsService: { unsetStarred: remove },
      }),
    });
    const ref = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "api",
      repoPath: "acme/api",
    };

    await loadPulls(store);
    store.togglePRStar(ref, 7, true);

    await vi.waitFor(() => expect(remove).toHaveBeenCalledTimes(1));
    expect(remove).toHaveBeenCalledWith(
      {
        item_type: "pr",
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        number: 7,
      },
      { signal: expect.any(AbortSignal) },
    );
  });

  it("orders opposite star requests for the same provider item", async () => {
    const first = Promise.withResolvers<void>();
    const remove = vi.fn(() => first.promise);
    const add = vi.fn().mockResolvedValue(undefined);
    const listed = pull(7, "api", "2026-05-20T15:00:00Z", { Starred: true });
    const projectDetailStar = vi.fn();
    const store = createPullsStore({
      client: makeGeneratedClient({
        PullRequestsService: { listPulls: vi.fn().mockResolvedValue([listed]) },
        SettingsService: { unsetStarred: remove, setStarred: add },
      }),
      optimisticDetailStarUpdate: projectDetailStar,
    });
    const ref = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "api",
      repoPath: "acme/api",
    };

    await loadPulls(store);
    const unstar = store.togglePRStar(ref, 7, Boolean(store.getPulls()[0]?.Starred));
    await vi.waitFor(() => expect(remove).toHaveBeenCalledTimes(1));
    expect(store.getPulls()[0]?.Starred).toBe(false);
    expect(projectDetailStar).toHaveBeenCalledWith(ref, 7, false, expect.any(Number));
    expect(projectDetailStar.mock.calls[0]?.[3]).toBeGreaterThan(0);
    const star = store.togglePRStar(ref, 7, Boolean(store.getPulls()[0]?.Starred));

    expect(unstar).toBeUndefined();
    expect(star).toBeUndefined();
    expect(store.getPulls()[0]?.Starred).toBe(true);
    expect(add).not.toHaveBeenCalled();
    first.resolve();
    await vi.waitFor(() => expect(add).toHaveBeenCalledTimes(1));
  });

  it("preserves the API order for flat display", async () => {
    const store = createPullsStore({
      client: clientWithPulls([
        pull(1, "api", "2026-05-20T15:00:00Z"),
        pull(2, "web", "2026-05-20T14:00:00Z"),
        pull(3, "api", "2026-05-20T13:00:00Z"),
      ]),
      getGroupByRepo: () => false,
    });

    await loadPulls(store);

    expect(store.getDisplayOrderPRs().map((pr) => pr.ID)).toEqual([1, 2, 3]);
  });

  it("groups by repo in first-seen order rather than global activity order", async () => {
    const store = createPullsStore({
      client: clientWithPulls([
        pull(1, "api", "2026-05-20T15:00:00Z"),
        pull(2, "web", "2026-05-20T14:00:00Z"),
        pull(3, "api", "2026-05-20T13:00:00Z"),
      ]),
      getGroupByRepo: () => true,
    });

    await loadPulls(store);

    expect(store.getDisplayOrderPRs().map((pr) => pr.ID)).toEqual([1, 3, 2]);
  });

  it("collapses stacks to their root and navigates only rendered rows", async () => {
    const store = createPullsStore({
      client: clientWithPulls([
        pull(3, "api", "2026-05-20T15:00:00Z", { stack: { stack_id: 7, position: 3, size: 3 } }),
        pull(4, "api", "2026-05-20T14:00:00Z"),
        pull(1, "api", "2026-05-20T13:00:00Z", { stack: { stack_id: 7, position: 1, size: 3 } }),
        pull(2, "api", "2026-05-20T12:00:00Z", { stack: { stack_id: 7, position: 2, size: 3 } }),
      ]),
    });
    await loadPulls(store);
    expect(store.getStackTree()).toBe(false);
    store.setStackTree(true);
    expect(localStorage.getItem("kenn-forge:pullStackTree")).toBe("1");
    expect(store.getDisplayOrderPRs().map((pr) => pr.ID)).toEqual([1, 4]);
    store.selectNextPR();
    expect(store.getSelectedPR()?.number).toBe(1);
    store.selectNextPR();
    expect(store.getSelectedPR()?.number).toBe(4);

    const root = store.getSidebarRows(store.getFilteredPulls())[0]!;
    store.toggleStack(root.stackKey, false);
    expect(store.getDisplayOrderPRs().map((pr) => pr.ID)).toEqual([1, 2, 3, 4]);
    store.selectPrevPR();
    expect(store.getSelectedPR()?.number).toBe(3);
    store.toggleStack(root.stackKey, true);
    expect(store.getDisplayOrderPRs().map((pr) => pr.ID)).toEqual([1, 4]);
    // A new selection inside the stack reveals it without changing the view preference.
    store.selectPR("acme", "api", 2, "github", "github.com", "acme/api");
    expect(store.getDisplayOrderPRs().map((pr) => pr.ID)).toEqual([1, 2, 3, 4]);
    store.toggleStack(root.stackKey, true);
    store.selectPR("acme", "api", 4, "github", "github.com", "acme/api");
    store.selectPR("acme", "api", 2, "github", "github.com", "acme/api");
    expect(store.getDisplayOrderPRs().map((pr) => pr.ID)).toEqual([1, 2, 3, 4]);
    store.setStackTree(false);
    expect(store.getDisplayOrderPRs().map((pr) => pr.ID)).toEqual([3, 4, 1, 2]);
  });

  it("uses the collapsed root as the keyboard cursor while a child detail stays selected", async () => {
    const store = createPullsStore({
      client: clientWithPulls([
        pull(9, "api", "2026-05-20T16:00:00Z"),
        pull(1, "api", "2026-05-20T15:00:00Z", { stack: { stack_id: 7, position: 1, size: 2 } }),
        pull(2, "api", "2026-05-20T14:00:00Z", { stack: { stack_id: 7, position: 2, size: 2 } }),
        pull(8, "api", "2026-05-20T13:00:00Z"),
      ]),
    });
    await loadPulls(store);
    store.setStackTree(true);
    for (const direction of ["next", "previous"]) {
      store.selectPR("acme", "api", 2, "github", "github.com", "acme/api");
      const root = store.getSidebarRows(store.getFilteredPulls()).find((row) => row.pr.ID === 1)!;
      store.toggleStack(root.stackKey, true);
      expect(store.getSelectedPR()?.number).toBe(2);
      if (direction === "next") store.selectNextPR();
      else store.selectPrevPR();
      expect(store.getSelectedPR()?.number).toBe(direction === "next" ? 8 : 9);
    }
  });

  it("keeps filtered stack members within their view", async () => {
    const store = createPullsStore({
      client: clientWithPulls([
        pull(3, "api", "2026-05-20T15:00:00Z", { stack: { stack_id: 7, position: 3, size: 3 }, IsDraft: true }),
        pull(1, "api", "2026-05-20T13:00:00Z", {
          stack: { stack_id: 7, position: 1, size: 3 },
        }),
        pull(2, "api", "2026-05-20T12:00:00Z", { stack: { stack_id: 7, position: 2, size: 3 }, IsDraft: true }),
      ]),
    });
    await loadPulls(store);
    store.setStackTree(true);
    expect(store.getDisplayOrderPRs().map((pr) => pr.ID)).toEqual([1]);
    store.toggleAttributeFilter("draft");
    const rows = store.getSidebarRows(store.getFilteredPulls());
    expect(rows.map((row) => [row.pr.ID, row.memberCount])).toEqual([[2, 2]]);
    store.toggleStack(rows[0]!.stackKey, false);
    expect(store.getDisplayOrderPRs().map((pr) => pr.ID)).toEqual([2, 3]);
  });

  it("does not join stacks from different repository identities", async () => {
    const store = createPullsStore({
      client: clientWithPulls([
        pull(1, "api", "2026-05-20T15:00:00Z", { RepoID: 1, stack: { stack_id: 7, position: 1, size: 2 } }),
        pull(2, "api", "2026-05-20T14:00:00Z", { RepoID: 2, stack: { stack_id: 8, position: 1, size: 2 } }),
        pull(3, "api", "2026-05-20T13:00:00Z", { RepoID: 1, stack: { stack_id: 7, position: 2, size: 2 } }),
      ]),
    });
    await loadPulls(store);
    store.setStackTree(true);
    expect(store.getDisplayOrderPRs().map((pr) => pr.ID)).toEqual([1, 2]);
  });

  it("filters pull requests by review state, readiness, CI, and merge conflicts", async () => {
    const store = createPullsStore({
      client: clientWithPulls([
        pull(1, "api", "2026-05-20T15:00:00Z", {
          ReviewDecision: "APPROVED",
        }),
        pull(2, "web", "2026-05-20T14:00:00Z", {
          IsDraft: true,
        }),
        pull(3, "worker", "2026-05-20T13:00:00Z", {
          CIStatus: "failure",
        }),
        pull(4, "api", "2026-05-20T12:00:00Z", {
          MergeableState: "dirty",
        }),
      ]),
    });

    await loadPulls(store);

    store.toggleAttributeFilter("ready");

    expect(store.getDisplayOrderPRs().map((pr) => pr.ID)).toEqual([1, 3, 4]);

    store.toggleAttributeFilter("failed_ci");

    expect(store.getDisplayOrderPRs().map((pr) => pr.ID)).toEqual([3]);

    store.toggleAttributeFilter("ready");
    store.toggleAttributeFilter("failed_ci");
    store.toggleAttributeFilter("merge_conflicts");

    expect(store.getDisplayOrderPRs().map((pr) => pr.ID)).toEqual([4]);
  });

  it("filters pull requests to green CI, excluding failed, running, and unreported CI", async () => {
    const store = createPullsStore({
      client: clientWithPulls([
        pull(1, "api", "2026-05-20T15:00:00Z", {
          CIChecksJSON: JSON.stringify([
            { name: "test", status: "completed", conclusion: "success" },
            { name: "docs", status: "completed", conclusion: "skipped" },
          ]),
        }),
        pull(2, "web", "2026-05-20T14:00:00Z", { CIStatus: "failure" }),
        pull(3, "worker", "2026-05-20T13:00:00Z", {
          CIStatus: "pending",
          CIChecksJSON: JSON.stringify([{ name: "test", status: "in_progress", conclusion: "" }]),
        }),
        pull(4, "api", "2026-05-20T12:00:00Z", { CIStatus: "", CIChecksJSON: "[]" }),
        pull(5, "web", "2026-05-20T11:00:00Z", {
          CIStatus: "",
          CIChecksJSON: JSON.stringify([{ name: "build", status: "completed", conclusion: "success" }]),
        }),
      ]),
    });

    await loadPulls(store);
    store.toggleAttributeFilter("passed_ci");

    expect(store.getDisplayOrderPRs().map((pr) => pr.ID)).toEqual([1, 5]);
  });

  it("requires every selected filter and picks one of each pair of opposites", async () => {
    const passing = JSON.stringify([{ name: "test", status: "completed", conclusion: "success" }]);
    const store = createPullsStore({
      client: clientWithPulls([
        pull(1, "api", "2026-05-20T15:00:00Z", { CIChecksJSON: passing }),
        pull(2, "api", "2026-05-20T14:00:00Z", { IsDraft: true, CIChecksJSON: passing }),
        pull(3, "api", "2026-05-20T13:00:00Z", { CIStatus: "failure" }),
        pull(4, "api", "2026-05-20T12:00:00Z", { ReviewDecision: "APPROVED", CIChecksJSON: passing }),
      ]),
    });
    await loadPulls(store);

    store.toggleAttributeFilter("ready");
    store.toggleAttributeFilter("passed_ci");
    expect(store.getFilteredPulls().map((pr) => pr.ID)).toEqual([1, 4]);

    store.toggleAttributeFilter("approved");
    expect(store.getFilteredPulls().map((pr) => pr.ID)).toEqual([4]);

    store.toggleAttributeFilter("approved");
    store.toggleAttributeFilter("draft");
    expect(store.getAttributeFilters()).toEqual(["passed_ci", "draft"]);
    expect(store.getFilteredPulls().map((pr) => pr.ID)).toEqual([2]);

    store.toggleAttributeFilter("failed_ci");
    expect(store.getAttributeFilters()).toEqual(["draft", "failed_ci"]);
    expect(store.getFilteredPulls().map((pr) => pr.ID)).toEqual([]);
  });

  it("filters pull requests by the roborev verdict of the current head, picking one verdict", async () => {
    const store = createPullsStore({
      client: clientWithPulls([
        pull(1, "api", "2026-05-20T15:00:00Z", { roborev_verdict: "findings" }),
        pull(2, "api", "2026-05-20T14:00:00Z", { roborev_verdict: "clean" }),
        pull(3, "api", "2026-05-20T13:00:00Z"),
      ]),
    });
    await loadPulls(store);

    store.toggleAttributeFilter("roborev_findings");
    expect(store.getFilteredPulls().map((pr) => pr.ID)).toEqual([1]);

    store.toggleAttributeFilter("roborev_clean");
    expect(store.getAttributeFilters()).toEqual(["roborev_clean"]);
    expect(store.getFilteredPulls().map((pr) => pr.ID)).toEqual([2]);
  });

  it("refetches attribute matches from the server when it applies them with involvement", async () => {
    const get = vi
      .fn()
      .mockResolvedValueOnce([pull(1, "api", "2026-05-20T15:00:00Z")])
      .mockResolvedValue([pull(2, "api", "2026-05-20T14:00:00Z", { MergeableState: "dirty" })]);
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    store.setInvolvesMe("require");
    await loadPulls(store);
    expect(store.getFilteredPulls().map((pr) => pr.ID)).toEqual([1]);
    store.toggleAttributeFilter("merge_conflicts");
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    expect(get).toHaveBeenLastCalledWith(
      expect.objectContaining({ involves_me: true, attributes: "merge_conflicts" }),
      expect.anything(),
    );
    expect(store.getFilteredPulls().map((pr) => pr.ID)).toEqual([2]);
  });

  it("hides loaded rows that no longer match when the server refresh fails", async () => {
    const ready = pull(1, "api", "2026-05-20T15:00:00Z");
    const get = vi
      .fn()
      .mockResolvedValueOnce([ready, pull(2, "api", "2026-05-20T14:00:00Z", { IsDraft: true })])
      .mockResolvedValueOnce([ready])
      .mockRejectedValueOnce(
        new GeneratedProblemResponse({ status: 400, title: "Bad request" }, Response.json({}, { status: 400 })),
      );
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    store.setInvolvesMe("require");
    await loadPulls(store);
    store.toggleAttributeFilter("ready");
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    expect(store.getFilteredPulls().map((pr) => pr.ID)).toEqual([1]);

    store.toggleAttributeFilter("draft");
    await vi.waitFor(() => expect(store.getError()).not.toBeNull());
    expect(store.getAttributeFilters()).toEqual(["draft"]);
    expect(store.getFilteredPulls()).toEqual([]);
  });

  it("cycles a condition through required, its opposite, and off", async () => {
    const store = createPullsStore({
      client: clientWithPulls([
        pull(1, "api", "2026-05-20T15:00:00Z", {
          workspace: { id: "ws-1", status: "ready" },
          ReviewDecision: "APPROVED",
          MergeableState: "dirty",
        }),
        pull(2, "web", "2026-05-20T14:00:00Z", { ReviewDecision: "", MergeableState: "clean" }),
      ]),
    });
    await loadPulls(store);
    const shown = () => store.getDisplayOrderPRs().map((pr) => pr.ID);

    for (const [filter, opposite] of [
      ["has_workspace", "no_workspace"],
      ["approved", "not_approved"],
      ["merge_conflicts", "no_merge_conflicts"],
    ] as const) {
      store.cycleAttributeFilter(filter, opposite);
      expect(store.getAttributeFilters()).toEqual([filter]);
      expect(shown()).toEqual([1]);

      store.cycleAttributeFilter(filter, opposite);
      expect(store.getAttributeFilters()).toEqual([opposite]);
      expect(shown()).toEqual([2]);

      store.cycleAttributeFilter(filter, opposite);
      expect(store.getAttributeFilters()).toEqual([]);
      expect(shown()).toEqual([1, 2]);
    }
  });

  it("matches merge queued for a merge queue entry or a pending merge after CI", async () => {
    const enqueuedAt = "2026-05-20T13:00:00Z";
    const store = createPullsStore({
      client: clientWithPulls([
        pull(1, "api", "2026-05-20T15:00:00Z", {
          merge_queue: { position: 1, state: "queued", enqueued_at: enqueuedAt, observed_at: enqueuedAt },
        }),
        pull(2, "api", "2026-05-20T14:00:00Z", { deferred_merge_pending: true }),
        pull(3, "web", "2026-05-20T13:00:00Z"),
      ]),
    });
    await loadPulls(store);
    const shown = () => store.getDisplayOrderPRs().map((pr) => pr.ID);

    store.cycleAttributeFilter("merge_queued", "not_merge_queued");
    expect(shown()).toEqual([1, 2]);
    store.cycleAttributeFilter("merge_queued", "not_merge_queued");
    expect(shown()).toEqual([3]);
  });

  it("sends every attribute, workspace included, to the server and reloads", async () => {
    const get = vi.fn().mockResolvedValue([]);
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    await loadPulls(store);
    const reads = () => get.mock.calls.length;

    let before = reads();
    store.cycleAttributeFilter("approved", "not_approved");
    store.cycleAttributeFilter("approved", "not_approved");
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    expect(reads()).toBeGreaterThan(before);
    expect(get).toHaveBeenLastCalledWith(expect.objectContaining({ attributes: "not_approved" }), expect.anything());

    before = reads();
    store.cycleAttributeFilter("has_workspace", "no_workspace");
    store.cycleAttributeFilter("has_workspace", "no_workspace");
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    expect(store.getAttributeFilters()).toEqual(["not_approved", "no_workspace"]);
    // A page of 30 phone rows must already match, so the server applies Has workspace too.
    expect(reads()).toBeGreaterThan(before);
    expect(get).toHaveBeenLastCalledWith(
      expect.objectContaining({ attributes: "not_approved,no_workspace" }),
      expect.anything(),
    );
  });

  it("sends required and excluded labels to the server and reloads on each change", async () => {
    const get = vi.fn().mockResolvedValue([]);
    const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
    await loadPulls(store);
    const lastQuery = () => get.mock.calls.at(-1)![0] as Record<string, unknown>;

    store.cycleLabelFilter("Bug");
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    expect(lastQuery()).toMatchObject({ labels: ["Bug"] });

    store.cycleLabelFilter("Docs");
    store.cycleLabelFilter("Docs");
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    expect(lastQuery()).toMatchObject({ labels: ["Bug"], exclude_labels: ["Docs"] });

    store.clearLabelFilters();
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    expect(lastQuery()).not.toHaveProperty("labels");
    expect(lastQuery()).not.toHaveProperty("exclude_labels");
  });

  it("filters pull requests to entries with a workspace", async () => {
    const store = createPullsStore({
      client: clientWithPulls([
        pull(1, "api", "2026-05-20T15:00:00Z", { workspace: { id: "ws-1", status: "ready" } }),
        pull(2, "web", "2026-05-20T14:00:00Z"),
      ]),
    });

    await loadPulls(store);
    store.toggleAttributeFilter("has_workspace");

    expect(store.getDisplayOrderPRs().map((pr) => pr.ID)).toEqual([1]);
  });
});

it("counts settled empty submissions while excluding previews and failures", async () => {
  const get = vi.fn().mockResolvedValue([]);
  const store = createPullsStore({ client: makeGeneratedClient({ PullRequestsService: { listPulls: get } }) });
  const sent = vi.fn();
  await startTestTelemetry(runtime!, sent).ready;
  const search = async (query: string, submitted = true) => {
    store.setSearchQuery(query);
    store.loadPulls(undefined, { submitted });
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
  };
  await search("preview", false);
  expect(sent).not.toHaveBeenCalled();
  for (const query of ["A", "A", "B", "A"]) await search(query);
  expect(sent).toHaveBeenCalledTimes(3);
  expect(sent).toHaveBeenLastCalledWith({ event: "search_empty", properties: { surface: "web" } }, {});
  get.mockResolvedValueOnce([pull(1, "widgets", "2026-10-01T00:00:00Z")]);
  await search("found");
  get.mockRejectedValueOnce(
    new GeneratedProblemResponse({ detail: "unavailable" }, new Response(null, { status: 403 })),
  );
  await search("failed");
  expect(sent).toHaveBeenCalledTimes(3);

  get.mockResolvedValue([pull(1, "widgets", "2026-10-01T00:00:00Z")]);
  store.toggleAttributeFilter("draft");
  store.setSearchQuery("widgets");
  store.loadPulls(undefined, { submitted: true });
  await vi.waitFor(() => expect(store.isLoading()).toBe(false));
  expect(store.getFilteredPulls()).toEqual([]);
  expect(sent).toHaveBeenCalledTimes(3);
});

describe("pulls store visible refresh", () => {
  it("asks the server to refresh the opened pull request and the rows around it", async () => {
    const refreshVisiblePulls = vi.fn(async () => undefined);
    const data = [
      pull(1, "api", "2024-06-01T12:03:00Z"),
      pull(2, "api", "2024-06-01T12:02:00Z"),
      pull(3, "web", "2024-06-01T12:01:00Z", {
        repo: {
          provider: "gitlab",
          platform_host: "gitlab.example.com",
          owner: "acme",
          name: "web",
          repo_path: "acme/web",
        },
      }),
    ];
    const store = createPullsStore({
      client: makeGeneratedClient({
        PullRequestsService: { listPulls: vi.fn(async () => data), refreshVisiblePulls },
      }),
    });
    await loadPulls(store);

    store.selectPR("acme", "api", 2, "github", "github.com", "acme/api");
    await vi.waitFor(() => expect(refreshVisiblePulls).toHaveBeenCalledTimes(1));
    expect(refreshVisiblePulls.mock.calls[0]?.[0]).toEqual({
      focus: { provider: "github", platform_host: "github.com", owner: "acme", name: "api", number: 2 },
      visible: [
        { provider: "github", platform_host: "github.com", owner: "acme", name: "api", number: 1 },
        { provider: "github", platform_host: "github.com", owner: "acme", name: "api", number: 2 },
        { provider: "gitlab", platform_host: "gitlab.example.com", owner: "acme", name: "web", number: 3 },
      ],
    });

    // Reselecting the open pull request is not a new visit.
    store.selectPR("acme", "api", 2, "github", "github.com", "acme/api");
    store.selectPR("acme", "api", 1, "github", "github.com", "acme/api");
    await vi.waitFor(() => expect(refreshVisiblePulls).toHaveBeenCalledTimes(2));
  });
});

describe("pulls store visible refresh around a collapsed stack", () => {
  it("covers the rows around a stacked pull request opened from a collapsed stack", async () => {
    const refreshVisiblePulls = vi.fn(async () => undefined);
    // 60 unstacked rows come first, so the stack sits beyond the first window.
    const data = Array.from({ length: 60 }, (_, i) =>
      pull(100 + i, "api", `2026-05-20T15:${String(59 - i).padStart(2, "0")}:00Z`),
    );
    data.push(
      pull(1, "api", "2026-05-20T13:00:00Z", { stack: { stack_id: 7, position: 1, size: 2 } }),
      pull(2, "api", "2026-05-20T12:00:00Z", { stack: { stack_id: 7, position: 2, size: 2 } }),
    );
    const store = createPullsStore({
      client: makeGeneratedClient({
        PullRequestsService: { listPulls: vi.fn(async () => data), refreshVisiblePulls },
      }),
    });
    await loadPulls(store);
    store.setStackTree(true);
    expect(store.getDisplayOrderPRs().map((pr) => pr.ID)).not.toContain(2);

    store.selectPR("acme", "api", 2, "github", "github.com", "acme/api");
    await vi.waitFor(() => expect(refreshVisiblePulls).toHaveBeenCalledTimes(1));
    const visible = (refreshVisiblePulls.mock.calls[0]?.[0] as { visible: { number: number }[] }).visible.map(
      (ref) => ref.number,
    );
    expect(visible).toContain(2);
    expect(visible).toContain(1);
    expect(visible).not.toContain(100);
  });
});

describe("pulls store visible refresh before the list loads", () => {
  it("refreshes the opened pull request's neighbors once the list arrives", async () => {
    const refreshVisiblePulls = vi.fn(async () => undefined);
    const data = [pull(1, "api", "2024-06-01T12:03:00Z"), pull(2, "api", "2024-06-01T12:02:00Z")];
    const store = createPullsStore({
      client: makeGeneratedClient({
        PullRequestsService: { listPulls: vi.fn(async () => data), refreshVisiblePulls },
      }),
    });

    store.selectPR("acme", "api", 2, "github", "github.com", "acme/api");
    await vi.waitFor(() => expect(refreshVisiblePulls).toHaveBeenCalledTimes(1));
    expect((refreshVisiblePulls.mock.calls[0]?.[0] as { visible: unknown[] }).visible).toEqual([]);

    await loadPulls(store);
    await vi.waitFor(() => expect(refreshVisiblePulls).toHaveBeenCalledTimes(2));
    const visible = (refreshVisiblePulls.mock.calls[1]?.[0] as { visible: { number: number }[] }).visible;
    expect(visible.map((ref) => ref.number)).toEqual([1, 2]);

    // Later loads do not repeat it.
    await loadPulls(store);
    expect(refreshVisiblePulls).toHaveBeenCalledTimes(2);
  });
});
