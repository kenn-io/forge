import type { ProblemBody } from "../api/problems.js";
import { GeneratedProblemResponse } from "../api/runtime.js";
import { makeGeneratedClient } from "../testing/generated-client.js";
import {
  makeGeneratedClientFromRouteMocks,
  routeBodyString,
  type RouteMethod,
  type RouteMockClient,
} from "../testing/test/route-mock-client.js";
import { startTestTelemetry } from "../testing/telemetry.js";
import { Effect } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { OwnedAppRuntime } from "../app/runtime.js";
import type { Issue, IssueDetail, IssuesParams } from "../api/types.js";
import type { GeneratedClient } from "../api/generated-api.js";
import * as appClient from "../api/generated/index.js";
import { mockSettings } from "../../test/mockApiFetch.js";
import { makeTestAppRuntime } from "../testing/effect-layers.js";
import { dismissFlash, getFlash, getFlashes } from "./flash.svelte.js";
import { createIssuesStore as createRuntimeIssuesStore, type IssuesStoreOptions } from "./issues.svelte.js";
import { involvesMeFilterStorageKey } from "./involves-me-filter.js";
import { issuePRReferenceFilterStorageKey } from "./issue-pr-reference-filter.js";
import { unassignedFilterStorageKey } from "./unassigned-filter.js";

let runtime: OwnedAppRuntime | undefined;

type TestIssuesStoreOptions = Omit<IssuesStoreOptions, "runtime"> & { readonly client: GeneratedClient };

function createIssuesStore(options: TestIssuesStoreOptions) {
  const { client, ...storeOptions } = options;
  runtime = makeTestAppRuntime(client);
  return createRuntimeIssuesStore({ ...storeOptions, runtime });
}

async function loadIssues(store: ReturnType<typeof createIssuesStore>): Promise<void> {
  store.loadIssues();
  await vi.waitFor(() => expect(store.isIssuesLoading()).toBe(false));
}

async function loadIssueDetail(
  store: ReturnType<typeof createIssuesStore>,
  ...args: Parameters<ReturnType<typeof createIssuesStore>["loadIssueDetail"]>
): Promise<void> {
  const result = store.loadIssueDetail(...args);
  expect(result).toBeUndefined();
  await vi.waitFor(() => expect(store.isIssueDetailLoading()).toBe(false));
}

beforeEach(() => {
  runtime = undefined;
  localStorage.clear();
});

afterEach(async () => {
  for (const item of getFlashes()) dismissFlash(item.id);
  vi.unstubAllGlobals();
  if (runtime !== undefined) await Effect.runPromise(runtime.disposeEffect);
});

function settingsResponse(hideBots: boolean): Response {
  return Response.json({ ...mockSettings, issues: { hide_bots: hideBots } });
}

function stubSettingsWrites(write: (body: unknown, index: number) => Response | Promise<Response>): {
  readonly bodies: unknown[];
} {
  const bodies: unknown[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(input, init);
      if (request.method === "GET") return settingsResponse(false);
      const body: unknown = await request.clone().json();
      bodies.push(body);
      return await write(body, bodies.length - 1);
    }),
  );
  return { bodies };
}

function issue(id: number, author: string, provider = "github"): Issue {
  return {
    ID: id,
    Number: id,
    Title: `Issue ${id}`,
    Author: author,
    State: "open",
    repo_owner: "acme",
    repo_name: "widgets",
    platform_host: "github.com",
    repo: {
      provider,
      platform_host: "github.com",
      owner: "acme",
      name: "widgets",
      repo_path: "acme/widgets",
    },
  } as Issue;
}

describe("issues store paging", () => {
  it.each(["closed", "open"])("bounds the %s list unless it is open", async (state) => {
    const get = vi.fn(async () => []);
    const store = createIssuesStore({ client: makeGeneratedClient({ IssuesService: { listIssues: get } }) });
    store.setIssueFilterState(state);
    await loadIssues(store);
    expect(get).toHaveBeenLastCalledWith(
      state === "open" ? { state: "open" } : { state, limit: 200 },
      expect.anything(),
    );
  });

  it("uses the grown issue page for list reads and reconciliation", async () => {
    const rows = Array.from({ length: 400 }, (_, index) => issue(index + 1, "alice"));
    const get = vi.fn(async (query?: IssuesParams) => rows.slice(0, query?.limit));
    const store = createIssuesStore({ client: makeGeneratedClient({ IssuesService: { listIssues: get } }) });
    store.setIssueFilterState("closed");
    await loadIssues(store);

    store.loadMoreIssues();
    expect(store.isIssueListLoadingMore()).toBe(true);
    await vi.waitFor(() => expect(store.getIssues()).toHaveLength(400));
    expect(store.isIssueListLoadingMore()).toBe(false);
    expect(get).toHaveBeenLastCalledWith({ state: "closed", limit: 400 }, expect.anything());

    await runtime!.runCommand(store.reconcileIssuesEffect(), {
      operation: "reconcile paged issues",
      safeContext: {},
      onFailure: () => {},
    }).exit;
    expect(get).toHaveBeenLastCalledWith({ state: "closed", limit: 400 }, expect.anything());
  });

  it.each(["starred", "repo", "involves me", "unassigned", "referenced by PR"])(
    "resets the grown page after changing %s",
    async (filter) => {
      const get = vi.fn(async (query?: IssuesParams) =>
        Array.from({ length: query?.limit ?? 0 }, (_, index) => issue(index + 1, "alice")),
      );
      let repo: string | undefined;
      const store = createIssuesStore({
        client: makeGeneratedClient({ IssuesService: { listIssues: get } }),
        getGlobalRepo: () => repo,
        supportsIssuePRReferences: () => true,
      });
      store.setIssueFilterState("closed");
      await loadIssues(store);
      store.loadMoreIssues();
      await vi.waitFor(() => expect(store.getIssues()).toHaveLength(400));

      if (filter === "starred") store.setIssueFilterStarred(true);
      if (filter === "repo") repo = "acme/widgets";
      if (filter === "involves me") store.setInvolvesMe("require");
      if (filter === "unassigned") store.setUnassigned("require");
      if (filter === "referenced by PR") store.setReferencedByPR("require");
      await loadIssues(store);
      expect(get).toHaveBeenLastCalledWith(expect.objectContaining({ limit: 200 }), expect.anything());
      expect(store.getIssues()).toHaveLength(200);
    },
  );

  it("reloads from the first page with Hide bots applied on the server", async () => {
    const rows = Array.from({ length: 400 }, (_, index) => issue(index + 1, "alice"));
    const get = vi.fn(async (query?: IssuesParams) => rows.slice(0, query?.limit));
    const store = createIssuesStore({ client: makeGeneratedClient({ IssuesService: { listIssues: get } }) });
    store.setIssueFilterState("closed");
    await loadIssues(store);
    store.loadMoreIssues();
    await vi.waitFor(() => expect(store.getIssues()).toHaveLength(400));
    get.mockClear();
    // A saved Hide bots that arrives after the first page reloads it; a new filter starts from the first page.
    store.hydrateDefaults({ hide_bots: true });
    await vi.waitFor(() => expect(store.isIssuesLoading()).toBe(false));
    expect(get).toHaveBeenLastCalledWith({ state: "closed", limit: 200, hide_bots: true }, expect.anything());
  });

  it("retains issues and offers retry after a failed load more", async () => {
    const rows = Array.from({ length: 400 }, (_, index) => issue(index + 1, "alice"));
    const get = vi.fn(async (query?: IssuesParams) => rows.slice(0, query?.limit));
    const store = createIssuesStore({ client: makeGeneratedClient({ IssuesService: { listIssues: get } }) });
    store.setIssueFilterState("closed");
    await loadIssues(store);
    get.mockRejectedValueOnce(
      new GeneratedProblemResponse(
        { code: "badRequest", status: 400, title: "Bad request" },
        Response.json({}, { status: 400 }),
      ),
    );
    store.loadMoreIssues();
    await vi.waitFor(() => expect(store.isIssueListLoadingMore()).toBe(false));
    expect(store.getMoreRows().problem).toMatchObject({ retryable: true });
    expect(getFlash()).toBeNull();
    expect(store.getIssues()).toHaveLength(200);
  });

  it("sends required and excluded labels to the server and reloads on each change", async () => {
    const get = vi.fn(async () => [issue(1, "alice")]);
    const store = createIssuesStore({ client: makeGeneratedClient({ IssuesService: { listIssues: get } }) });
    await loadIssues(store);
    const lastQuery = () => (get.mock.calls.at(-1) as unknown as [Record<string, unknown>])[0];

    store.cycleLabelFilter("Bug");
    await vi.waitFor(() => expect(store.isIssuesLoading()).toBe(false));
    expect(lastQuery()).toMatchObject({ labels: ["Bug"] });
    store.cycleLabelFilter("Bug");
    await vi.waitFor(() => expect(store.isIssuesLoading()).toBe(false));
    expect(lastQuery()).toMatchObject({ exclude_labels: ["Bug"] });
    expect(lastQuery()).not.toHaveProperty("labels");
  });
});

describe("issues store bot visibility", () => {
  it("hydrates the persisted preference and hides bot-authored issues", async () => {
    const client = {
      GET: vi.fn(async () => ({
        data: [
          issue(1, "alice"),
          issue(2, "renovate[bot]", "github"),
          issue(3, "project_123_bot_4ffca233d8298ea1", "gitlab"),
          issue(4, "group_456_bot_8ea14ffca233d829", "gitlab"),
          issue(5, "release-bot", "forgejo"),
          issue(6, "renovate-bot", "gitea"),
          issue(7, "Talbot", "github"),
          issue(8, "Abbot", "gitea"),
          issue(9, "project_alpha_bot_build", "gitlab"),
        ],
        error: undefined,
      })),
    } as unknown as GeneratedClient;
    const store = createIssuesStore({ client });

    store.loadIssues();
    await vi.waitFor(() => expect(store.isIssuesLoading()).toBe(false));
    store.hydrateDefaults({ hide_bots: true });

    expect(store.getHideBots()).toBe(true);
    expect(store.getIssues().map((item) => item.Author)).toEqual([
      "alice",
      "Talbot",
      "Abbot",
      "project_alpha_bot_build",
    ]);
  });

  it("launches visibility persistence synchronously and adopts the saved response", async () => {
    const requests = stubSettingsWrites(() => settingsResponse(true));
    const store = createIssuesStore({ client: appClient });

    const result = store.setHideBots(true);

    expect(result).toBeUndefined();
    await vi.waitFor(() => expect(requests.bodies).toHaveLength(1));
    expect(requests.bodies[0]).toEqual({ issues: { hide_bots: true } });
    expect(store.getHideBots()).toBe(true);
  });

  it("prevents out-of-order responses by serializing rapid visibility changes", async () => {
    const firstResponse = Promise.withResolvers<Response>();
    const requests = stubSettingsWrites((_body, index) =>
      index === 0 ? firstResponse.promise : settingsResponse(false),
    );
    const store = createIssuesStore({ client: appClient });

    store.setHideBots(true);
    store.setHideBots(false);

    expect(store.getHideBots()).toBe(false);
    await vi.waitFor(() => expect(requests.bodies).toHaveLength(1));

    firstResponse.resolve(settingsResponse(true));
    await vi.waitFor(() => expect(requests.bodies).toHaveLength(2));
    expect(store.getHideBots()).toBe(false);

    expect(requests.bodies).toEqual([{ issues: { hide_bots: true } }, { issues: { hide_bots: false } }]);
    expect(store.getHideBots()).toBe(false);
  });

  it("restores the previous preference when persistence fails", async () => {
    stubSettingsWrites(() =>
      Response.json(
        {
          type: "about:blank",
          title: "Settings unavailable",
          status: 500,
          detail: "settings unavailable",
          code: "settingsUnavailable",
        },
        { status: 500 },
      ),
    );
    const store = createIssuesStore({ client: appClient });

    store.setHideBots(true);

    await vi.waitFor(() => expect(store.getHideBots()).toBe(false));
    expect(getFlash()).toMatchObject({ message: "settings unavailable", tone: "danger" });
  });

  it("restores the previous preference when the settings request throws", async () => {
    stubSettingsWrites(() => {
      throw new Error("network unavailable");
    });
    const store = createIssuesStore({ client: appClient });

    store.setHideBots(true);

    await vi.waitFor(() => expect(store.getHideBots()).toBe(false));
    expect(getFlash()).toMatchObject({ message: "Could not reach Kenn Forge", tone: "danger" });
  });
});

function issueDetail(): IssueDetail {
  return {
    issue: {
      Number: 7,
      State: "open",
      Body: "- [ ] done",
    },
    repo: {
      provider: "github",
      platform_host: "github.com",
      repo_path: "acme/widget",
      platform_repo_id: 1001,
    },
    events: [],
    detail_loaded: true,
    repo_owner: "acme",
    repo_name: "widget",
  } as unknown as IssueDetail;
}

function mockClient(overrides: RouteMockClient = {}): GeneratedClient {
  const client = {
    GET: vi.fn(),
    POST: vi.fn(),
    PUT: vi.fn(),
    PATCH: vi.fn(),
    DELETE: vi.fn(),
    OPTIONS: vi.fn(),
    HEAD: vi.fn(),
    TRACE: vi.fn(),
    ...overrides,
  };
  const generated = makeGeneratedClientFromRouteMocks(client);
  return {
    ...generated,
    RepositoriesService: { ...generated.RepositoriesService, recordUntrackedRepoOpen: vi.fn(async () => undefined) },
  };
}

describe("createIssuesStore", () => {
  it("records the initial detail selection once across refreshes", async () => {
    const record = vi.fn(async () => undefined);
    const get = vi.fn(async () => issueDetail());
    const store = createIssuesStore({
      client: makeGeneratedClient({
        IssuesService: { getIssue: get },
        RepositoriesService: { recordUntrackedRepoOpen: record },
      }),
    });
    const ref = { provider: "github", platformHost: "github.com", repoPath: "acme/widget", sync: false } as const;
    await loadIssueDetail(store, "acme", "widget", 7, ref);
    await vi.waitFor(() => expect(record).toHaveBeenCalledTimes(1));
    await loadIssueDetail(store, "acme", "widget", 7, ref);
    expect(record).toHaveBeenCalledTimes(1);
    await loadIssueDetail(store, "acme", "widget", 7, { ...ref, repositoryKey: { kind: "id", id: 1002 } });
    expect(record).toHaveBeenCalledTimes(1);
    store.endIssueVisit();
    await loadIssueDetail(store, "acme", "widget", 7, ref);
    await vi.waitFor(() => expect(record).toHaveBeenCalledTimes(2));
    expect(record).toHaveBeenCalledWith(
      { provider: "github", host: "github.com", owner: "acme", name: "widget", item_type: "issue", number: 7 },
      expect.anything(),
    );
  });

  it("records a visit even when the detail read fails", async () => {
    const record = vi.fn(async () => undefined);
    const problem: ProblemBody = { code: "repoNotFound", status: 404, title: "Not found" };
    const get = vi
      .fn()
      .mockRejectedValue(new GeneratedProblemResponse(problem, Response.json(problem, { status: 404 })));
    const store = createIssuesStore({
      client: makeGeneratedClient({
        IssuesService: { getIssue: get },
        RepositoriesService: { recordUntrackedRepoOpen: record },
      }),
    });
    await loadIssueDetail(store, "acme", "widget", 7, { provider: "github", repoPath: "acme/widget", sync: false });
    await vi.waitFor(() => expect(record).toHaveBeenCalledTimes(1));
  });

  it("clears the not-tracked error when a provider event installs the issue", async () => {
    const problem: ProblemBody = { code: "repoNotFound", status: 404, title: "Not found", detail: "repo not found" };
    const get = vi.fn().mockResolvedValue(issueDetail());
    const store = createIssuesStore({
      client: makeGeneratedClient({
        IssuesService: { getIssue: get },
        RepositoriesService: { recordUntrackedRepoOpen: vi.fn(async () => undefined) },
      }),
    });
    await loadIssueDetail(store, "acme", "widget", 7, { provider: "github", repoPath: "acme/widget", sync: false });
    get.mockReset().mockRejectedValue(new GeneratedProblemResponse(problem, Response.json(problem, { status: 404 })));
    await loadIssueDetail(store, "acme", "widget", 7, { provider: "github", repoPath: "acme/widget", sync: false });
    await vi.waitFor(() => expect(store.isIssueDetailNotTracked()).toBe(true));
    expect(store.getIssueDetailError()).toBe("acme/widget isn't in Forge yet.");

    get.mockReset().mockResolvedValue({ ...issueDetail(), issue: { ...issueDetail().issue, State: "closed" } });
    store.startIssueDetailPolling("acme", "widget", 7, { provider: "github", repoPath: "acme/widget" });
    expect(store.isIssueDetailNotTracked()).toBe(true);
    await Effect.runPromise(
      runtime!
        .runCommand(store.refreshActiveIssueDetailEffect(), {
          operation: "test provider refresh after add",
          safeContext: {},
          onFailure: () => {},
        })
        .await.pipe(Effect.flatMap((exit) => exit)),
    );

    expect(store.getIssueDetail()?.issue.State).toBe("closed");
    expect(store.getIssueDetailError()).toBeNull();
    expect(store.isIssueDetailNotTracked()).toBe(false);
    store.stopIssueDetailPolling();
  });

  it("does not install a response from a different repository", async () => {
    const store = createIssuesStore({
      client: mockClient({ GET: vi.fn().mockResolvedValue({ data: issueDetail() }) }),
    });
    await loadIssueDetail(store, "acme", "widget", 7, {
      provider: "github",
      repoPath: "acme/widget",
      repositoryKey: { kind: "id", id: 1002 },
      sync: false,
    });
    expect(store.getIssueDetail()).toBeNull();
  });

  it.each([1002, undefined])("does not restore an issue snapshot for repository %s", async (platformRepoId) => {
    const repositoryKey = platformRepoId === undefined ? undefined : { kind: "id" as const, id: platformRepoId };
    const failedRead = Promise.withResolvers<{ error: { code: "forbidden"; detail: string } }>();
    const original = issueDetail();
    original.repo.platform_repo_id = 1001;
    const get = vi.fn().mockResolvedValueOnce({ data: original }).mockReturnValueOnce(failedRead.promise);
    const store = createIssuesStore({ client: mockClient({ GET: get }) });
    const options = {
      provider: "github",
      repoPath: "acme/widget",
      repositoryKey: { kind: "id", id: 1001 },
      sync: false,
    } as const;
    await loadIssueDetail(store, "acme", "widget", 7, options);
    store.clearIssueDetail();
    store.loadIssueDetail("acme", "widget", 7, { ...options, repositoryKey });
    expect(store.getIssueDetail()).toBeNull();
    failedRead.resolve({ error: { code: "forbidden", detail: "Cannot refresh" } });
    await vi.waitFor(() => expect(store.isIssueDetailLoading()).toBe(false));
    expect(store.getIssueDetail()).toBeNull();
  });

  it("does not join an old repository read when the selected repository changes", async () => {
    const oldRead = Promise.withResolvers<{ data: IssueDetail }>();
    const original = issueDetail();
    original.repo.platform_repo_id = 1001;
    const replacement = { ...original, repo: { ...original.repo, platform_repo_id: 1002 } };
    const get = vi.fn().mockReturnValueOnce(oldRead.promise).mockResolvedValue({ data: replacement });
    const store = createIssuesStore({ client: mockClient({ GET: get }) });
    const options = {
      provider: "github",
      repoPath: "acme/widget",
      repositoryKey: { kind: "id", id: 1001 },
      sync: false,
    } as const;
    store.loadIssueDetail("acme", "widget", 7, options);
    await vi.waitFor(() => expect(get).toHaveBeenCalledTimes(1));
    store.loadIssueDetail("acme", "widget", 7, { ...options, repositoryKey: { kind: "id", id: 1002 } });
    oldRead.resolve({ data: original });
    await vi.waitFor(() => expect(store.isIssueDetailLoading()).toBe(false));
    expect(store.getIssueDetail()?.repo.platform_repo_id).toBe(1002);
  });

  it("restores an issue after twenty other visits before its fresh read and retains its original workspace tick", async () => {
    const freshRead = Promise.withResolvers<{ data: IssueDetail }>();
    const initial = issueDetail();
    const get = vi.fn().mockResolvedValueOnce({ data: initial });
    for (let number = 8; number < 28; number++) {
      get.mockResolvedValueOnce({ data: { ...initial, issue: { ...initial.issue, Number: number } } });
    }
    get.mockReturnValueOnce(freshRead.promise);
    const store = createIssuesStore({ client: mockClient({ GET: get }) });
    const options = {
      provider: "github",
      repoPath: "acme/widget",
      repositoryKey: { kind: "id", id: 1001 },
      sync: false,
    } as const;
    await loadIssueDetail(store, "acme", "widget", 7, options);
    const originalTick = store.getIssueDetailEnvelopeTick();
    store.clearIssueDetail();
    for (let number = 8; number < 28; number++) {
      await loadIssueDetail(store, "acme", "widget", number, options);
    }

    store.loadIssueDetail("acme", "widget", 7, options);

    expect(store.getIssueDetail()?.issue.Number).toBe(7);
    expect(store.getIssueDetailEnvelopeTick()).toBe(originalTick);
    expect(store.getIssueDetailLoaded()).toBe(true);
    expect(store.isIssueDetailLoading()).toBe(true);
    freshRead.resolve({ data: { ...initial, issue: { ...initial.issue, Body: "fresh content" } } });
    await vi.waitFor(() => expect(store.isIssueDetailLoading()).toBe(false));
    expect(store.getIssueDetail()?.issue.Body).toBe("fresh content");
    expect(store.getIssueDetailEnvelopeTick()).toBeGreaterThan(originalTick);
  });

  it("keeps a restored issue read-only when an earlier body save finishes", async () => {
    const initial = issueDetail();
    const other = { ...issueDetail(), issue: { ...initial.issue, Number: 8 } };
    const updated = { ...issueDetail(), issue: { ...initial.issue, Body: "local edit" } };
    const mutation = Promise.withResolvers<{ data: IssueDetail; error: undefined }>();
    const freshRead = Promise.withResolvers<{ data: IssueDetail }>();
    const get = vi
      .fn()
      .mockResolvedValueOnce({ data: initial })
      .mockResolvedValueOnce({ data: other })
      .mockReturnValueOnce(freshRead.promise);
    const patch = vi.fn(() => mutation.promise);
    const store = createIssuesStore({ client: mockClient({ GET: get, PATCH: patch }) });
    const ref = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
      repositoryKey: { kind: "id" as const, id: 1001 },
    };
    await loadIssueDetail(store, "acme", "widget", 7, { ...ref, sync: false });
    store.setLocalIssueBody("github", "github.com", "acme", "widget", 7, "local edit");
    store.saveIssueBodyInBackground("acme", "widget", 7, "local edit", ref);
    await vi.waitFor(() => expect(patch).toHaveBeenCalledOnce());
    await loadIssueDetail(store, "acme", "widget", 8, { ...ref, sync: false });
    store.loadIssueDetail("acme", "widget", 7, { ...ref, sync: false });
    await vi.waitFor(() => expect(get).toHaveBeenCalledTimes(3));
    expect(store.isIssueDetailFromCache()).toBe(true);

    mutation.resolve({ data: updated, error: undefined });
    await vi.waitFor(() => expect(store.hasUnsavedLocalBody()).toBe(false));

    expect(store.isIssueDetailLoading()).toBe(true);
    expect(store.isIssueDetailFromCache()).toBe(true);
    freshRead.resolve({ data: updated });
    await vi.waitFor(() => expect(store.isIssueDetailLoading()).toBe(false));
    expect(store.isIssueDetailFromCache()).toBe(false);
  });

  it("discards a saved optimistic snapshot when its mutation fails while another issue is visible", async () => {
    const mutation = Promise.withResolvers<{ error: { code: "forbidden"; detail: string } }>();
    const initial = issueDetail();
    const get = vi
      .fn()
      .mockResolvedValueOnce({ data: initial })
      .mockResolvedValueOnce({ data: { ...initial, issue: { ...initial.issue, Number: 8 } } })
      .mockImplementation(() => new Promise(() => {}));
    const store = createIssuesStore({
      client: mockClient({ GET: get, PUT: vi.fn().mockReturnValue(mutation.promise) }),
    });
    const ref = { provider: "github", owner: "acme", name: "widget", repoPath: "acme/widget" };
    await loadIssueDetail(store, "acme", "widget", 7, { ...ref, sync: false });
    store.toggleIssueStar(ref, 7, false);
    await vi.waitFor(() => expect(store.getIssueDetail()?.issue.Starred).toBe(true));
    await loadIssueDetail(store, "acme", "widget", 8, { ...ref, sync: false });
    mutation.resolve({ error: { code: "forbidden", detail: "Star rejected" } });
    await vi.waitFor(() => expect(getFlash()?.message).toBe("Star rejected"));

    store.loadIssueDetail("acme", "widget", 7, { ...ref, sync: false });
    expect(store.getIssueDetail()?.issue.Number).toBe(8);
  });

  it("reports a capped closed list and keeps its explicit limit during reconciliation", async () => {
    const get = vi.fn(async () => ({
      data: Array.from({ length: 30 }, (_, index) => issue(index + 1, "alice")),
      error: undefined,
    }));
    const store = createIssuesStore({
      client: mockClient({ GET: get }),
    });

    store.setIssueFilterState("closed");
    store.loadIssues({ limit: 30 });
    await vi.waitFor(() => expect(store.isIssuesLoading()).toBe(false));

    expect(store.isIssueListCapped()).toBe(true);

    get.mockClear();
    const refresh = runtime!.runCommand(store.reconcileIssuesEffect(), {
      operation: "reconcile bounded issues",
      safeContext: {},
      onFailure: () => {},
    });
    await refresh.exit;

    expect(get).toHaveBeenCalledWith(
      "/issues",
      expect.objectContaining({ params: { query: expect.objectContaining({ limit: 30 }) } }),
    );
  });

  it("preserves the bounded list request after starring an issue", async () => {
    const listed = issue(7, "alice");
    const get = vi.fn(async () => ({ data: [listed], error: undefined }));
    const store = createIssuesStore({
      client: mockClient({
        GET: get,
        PUT: vi.fn(async () => ({ data: undefined, error: undefined })),
      }),
    });
    const ref = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
    };
    store.loadIssues({ limit: 30 });
    await vi.waitFor(() => expect(store.isIssuesLoading()).toBe(false));
    get.mockClear();

    store.toggleIssueStar(ref, 7, false);

    await vi.waitFor(() => expect(get).toHaveBeenCalledTimes(1));
    expect(get).toHaveBeenCalledWith(
      "/issues",
      expect.objectContaining({ params: { query: expect.objectContaining({ limit: 30 }) } }),
    );
  });

  it("preserves the bounded list request after changing issue state", async () => {
    const listed = issue(7, "alice");
    const detail = issueDetail();
    const get = vi.fn<RouteMethod>(async (path) =>
      path === "/issues" ? { data: [listed], error: undefined } : { data: detail, error: undefined },
    );
    const store = createIssuesStore({
      client: mockClient({
        GET: get,
        POST: vi.fn(async () => ({ data: undefined, error: undefined })),
      }),
    });
    const ref = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
    };
    store.loadIssues({ limit: 30 });
    await vi.waitFor(() => expect(store.isIssuesLoading()).toBe(false));
    await loadIssueDetail(store, "acme", "widget", 7, { ...ref, sync: false });
    get.mockClear();

    store.setIssueState(ref, 7, "closed");

    await vi.waitFor(() => expect(get.mock.calls.some(([path]) => path === "/issues")).toBe(true));
    const listCall = get.mock.calls.find(([path]) => path === "/issues");
    expect(listCall?.[1]).toEqual(
      expect.objectContaining({ params: { query: expect.objectContaining({ limit: 30 }) } }),
    );
  });

  it("persists and sends the Involves me filter", async () => {
    const get = vi.fn(async () => ({ data: [], error: undefined }));
    const store = createIssuesStore({ client: { GET: get } as unknown as GeneratedClient });

    store.setInvolvesMe("require");
    store.loadIssues();
    await vi.waitFor(() => expect(store.isIssuesLoading()).toBe(false));

    expect(localStorage.getItem(involvesMeFilterStorageKey("issues"))).toBe("1");
    expect(get).toHaveBeenCalledWith(
      "/issues",
      expect.objectContaining({
        params: { query: expect.objectContaining({ involves_me: true }) },
      }),
    );
  });

  it("persists and sends the Unassigned filter", async () => {
    const get = vi.fn(async () => ({ data: [], error: undefined }));
    const store = createIssuesStore({ client: { GET: get } as unknown as GeneratedClient });

    store.setUnassigned("require");
    store.loadIssues();
    await vi.waitFor(() => expect(store.isIssuesLoading()).toBe(false));

    expect(localStorage.getItem(unassignedFilterStorageKey("issues"))).toBe("1");
    expect(get).toHaveBeenCalledWith(
      "/issues",
      expect.objectContaining({
        params: { query: expect.objectContaining({ unassigned: true }) },
      }),
    );
  });

  it("persists and sends the Referenced by PR filter when the scope supports it", async () => {
    const get = vi.fn(async () => ({ data: [], error: undefined }));
    const store = createIssuesStore({
      client: { GET: get } as unknown as GeneratedClient,
      supportsIssuePRReferences: () => true,
    });

    store.setReferencedByPR("require");
    store.loadIssues();
    await vi.waitFor(() => expect(store.isIssuesLoading()).toBe(false));

    expect(localStorage.getItem(issuePRReferenceFilterStorageKey())).toBe("1");
    expect(get).toHaveBeenCalledWith(
      "/issues",
      expect.objectContaining({
        params: { query: expect.objectContaining({ referenced_by_pr: true }) },
      }),
    );
  });

  it("persists and sends the opposite of each issue filter", async () => {
    const get = vi.fn(async () => ({ data: [], error: undefined }));
    const options = { client: { GET: get } as unknown as GeneratedClient, supportsIssuePRReferences: () => true };
    const store = createIssuesStore(options);

    store.setInvolvesMe("exclude");
    store.setUnassigned("exclude");
    store.setReferencedByPR("exclude");
    store.setWorkspace("exclude");
    store.loadIssues();
    await vi.waitFor(() => expect(store.isIssuesLoading()).toBe(false));

    expect(localStorage.getItem(involvesMeFilterStorageKey("issues"))).toBe("0");
    expect(localStorage.getItem(unassignedFilterStorageKey("issues"))).toBe("0");
    expect(localStorage.getItem(issuePRReferenceFilterStorageKey())).toBe("0");
    const query = (get.mock.calls.at(-1) as unknown as [string, { params: { query: Record<string, unknown> } }])[1]
      .params.query;
    expect(query).toMatchObject({
      not_involves_me: true,
      assigned: true,
      not_referenced_by_pr: true,
      no_workspace: true,
    });
    expect(query).not.toHaveProperty("involves_me");
    expect(query).not.toHaveProperty("unassigned");
    expect(query).not.toHaveProperty("referenced_by_pr");
    expect(query).not.toHaveProperty("has_workspace");

    const reloaded = createIssuesStore(options);
    expect(reloaded.getInvolvesMe()).toBe("exclude");
    expect(reloaded.getUnassigned()).toBe("exclude");
    expect(reloaded.getReferencedByPR()).toBe("exclude");
    expect(reloaded.getWorkspace()).toBe("exclude");
  });

  it("persists and sends the Has workspace filter", async () => {
    const get = vi.fn(async () => ({ data: [], error: undefined }));
    const options = { client: { GET: get } as unknown as GeneratedClient };
    const store = createIssuesStore(options);

    store.setWorkspace("require");
    store.loadIssues();
    await vi.waitFor(() => expect(store.isIssuesLoading()).toBe(false));

    const query = (get.mock.calls.at(-1) as unknown as [string, { params: { query: Record<string, unknown> } }])[1]
      .params.query;
    expect(query).toMatchObject({ has_workspace: true });
    expect(query).not.toHaveProperty("no_workspace");
    expect(createIssuesStore(options).getWorkspace()).toBe("require");
  });

  it("keeps the preference dormant in an unsupported provider scope", async () => {
    localStorage.setItem(issuePRReferenceFilterStorageKey(), "1");
    const get = vi.fn(async () => ({ data: [], error: undefined }));
    const store = createIssuesStore({
      client: { GET: get } as unknown as GeneratedClient,
      supportsIssuePRReferences: () => false,
    });

    store.loadIssues();
    await vi.waitFor(() => expect(store.isIssuesLoading()).toBe(false));

    expect(store.getReferencedByPR()).toBe("require");
    expect(store.canFilterReferencedByPR()).toBe(false);
    expect(get).toHaveBeenCalledWith(
      "/issues",
      expect.objectContaining({
        params: { query: expect.not.objectContaining({ referenced_by_pr: true }) },
      }),
    );
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it("reconciles visible lists after the initial detail read exposes persisted activity", async () => {
    const get = vi.fn(async (path: string) =>
      path === "/issues" ? { data: [], error: undefined } : { data: issueDetail(), error: undefined },
    );
    const onDetailSynchronized = vi.fn();
    const store = createIssuesStore({
      client: mockClient({ GET: get }),
      getPage: () => "issues",
      onDetailSynchronized,
    });

    await loadIssueDetail(store, "acme", "widget", 7, {
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
      sync: false,
    });

    expect(get.mock.calls.filter(([path]) => path === "/issues")).toHaveLength(1);
    expect(onDetailSynchronized).toHaveBeenCalledOnce();
  });

  it("reconciles visible lists when selection closes as the initial detail read succeeds", async () => {
    const detailRead = Promise.withResolvers<{ data: IssueDetail; error: undefined }>();
    const get = vi.fn((path: string) =>
      path === "/issues" ? Promise.resolve({ data: [], error: undefined }) : detailRead.promise,
    );
    const onDetailSynchronized = vi.fn();
    const store = createIssuesStore({
      client: mockClient({ GET: get }),
      getPage: () => "issues",
      onDetailSynchronized,
    });

    store.loadIssueDetail("acme", "widget", 7, {
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
      sync: false,
    });
    await vi.waitFor(() => expect(get).toHaveBeenCalledOnce());

    detailRead.resolve({ data: issueDetail(), error: undefined });
    store.clearIssueDetail();

    await vi.waitFor(() => expect(onDetailSynchronized).toHaveBeenCalledOnce());
    expect(get.mock.calls.filter(([path]) => path === "/issues")).toHaveLength(1);
    expect(store.getIssueDetail()).toBeNull();
  });

  it("reconciles visible activity and issue lists after a background detail sync converges", async () => {
    vi.useFakeTimers();
    const cached = issueDetail();
    cached.detail_fetched_at = "2026-08-12T21:00:00Z";
    const fresh = issueDetail();
    fresh.detail_fetched_at = "2026-08-12T21:03:00Z";
    fresh.issue.Title = "Fresh issue detail";
    const detailResponses = [cached, fresh];
    const get = vi.fn(async (path: string) =>
      path === "/issues"
        ? { data: [], error: undefined }
        : { data: detailResponses.shift() ?? fresh, error: undefined },
    );
    const onDetailSynchronized = vi.fn();
    const store = createIssuesStore({
      client: mockClient({
        GET: get,
        POST: vi.fn().mockResolvedValue({ data: undefined, error: undefined }),
      }),
      getPage: () => "issues",
      onDetailSynchronized,
    });

    await loadIssueDetail(store, "acme", "widget", 7, {
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
      sync: "background",
    });
    await vi.advanceTimersByTimeAsync(300);

    await vi.waitFor(() => expect(store.getIssueDetail()?.issue.Title).toBe("Fresh issue detail"));
    expect(get.mock.calls.filter(([path]) => path === "/issues")).toHaveLength(2);
    expect(onDetailSynchronized).toHaveBeenCalledTimes(2);
  });

  it("reconciles visible lists when selection closes during a synchronous detail sync", async () => {
    const syncPost = Promise.withResolvers<{ data: IssueDetail; error: undefined }>();
    const post = vi.fn(() => syncPost.promise);
    const get = vi.fn(async (path: string) =>
      path === "/issues" ? { data: [], error: undefined } : { data: issueDetail(), error: undefined },
    );
    const onDetailSynchronized = vi.fn();
    const store = createIssuesStore({
      client: mockClient({ GET: get, POST: post }),
      getPage: () => "issues",
      onDetailSynchronized,
    });

    await loadIssueDetail(store, "acme", "widget", 7, {
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
      sync: true,
    });
    await vi.waitFor(() => expect(post).toHaveBeenCalledOnce());
    store.clearIssueDetail();

    syncPost.resolve({ data: issueDetail(), error: undefined });

    await vi.waitFor(() => expect(onDetailSynchronized).toHaveBeenCalledTimes(2));
    expect(get.mock.calls.filter(([path]) => path === "/issues")).toHaveLength(2);
    expect(store.getIssueDetail()).toBeNull();
  });

  it("reconciles visible lists when selection closes during a background detail sync", async () => {
    vi.useFakeTimers();
    const cached = issueDetail();
    cached.detail_fetched_at = "2026-08-12T21:00:00Z";
    const fresh = issueDetail();
    fresh.detail_fetched_at = "2026-08-12T21:03:00Z";
    const detailResponses = [cached, fresh];
    const syncPost = Promise.withResolvers<{ data: undefined; error: undefined }>();
    const get = vi.fn(async (path: string) =>
      path === "/issues"
        ? { data: [], error: undefined }
        : { data: detailResponses.shift() ?? fresh, error: undefined },
    );
    const onDetailSynchronized = vi.fn();
    const store = createIssuesStore({
      client: mockClient({ GET: get, POST: vi.fn(() => syncPost.promise) }),
      getPage: () => "issues",
      onDetailSynchronized,
    });

    await loadIssueDetail(store, "acme", "widget", 7, {
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
      sync: "background",
    });
    store.clearIssueDetail();

    syncPost.resolve({ data: undefined, error: undefined });
    await vi.advanceTimersByTimeAsync(300);

    await vi.waitFor(() => expect(onDetailSynchronized).toHaveBeenCalledTimes(2));
    expect(get.mock.calls.filter(([path]) => path === "/issues")).toHaveLength(2);
    expect(store.getIssueDetail()).toBeNull();
  });

  it("synchronizes the selected issue on demand while preserving local body edits", async () => {
    const cached = issueDetail();
    cached.issue.Title = "Cached issue detail";
    const fresh = issueDetail();
    fresh.issue.Title = "Fresh issue detail";
    fresh.issue.Body = "provider body";
    const syncResponse = Promise.withResolvers<{ data: IssueDetail; error: undefined }>();
    const get = vi.fn(async (path: string) =>
      path === "/issues" ? { data: [], error: undefined } : { data: cached, error: undefined },
    );
    const onDetailSynchronized = vi.fn();
    let page = "";
    const store = createIssuesStore({
      client: mockClient({ GET: get, POST: vi.fn(() => syncResponse.promise) }),
      getPage: () => page,
      onDetailSynchronized,
    });
    await loadIssueDetail(store, "acme", "widget", 7, {
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
      sync: false,
    });
    onDetailSynchronized.mockClear();
    page = "issues";
    store.setLocalIssueBody("github", "github.com", "acme", "widget", 7, "local body");
    const onSuccess = vi.fn();
    const onSettled = vi.fn();

    const result = store.syncIssueDetailNow(
      "acme",
      "widget",
      7,
      { provider: "github", platformHost: "github.com", repoPath: "acme/widget" },
      { onSuccess, onSettled },
    );

    expect(result).toBeUndefined();
    await vi.waitFor(() => expect(store.isIssueDetailSyncing()).toBe(true));
    syncResponse.resolve({ data: fresh, error: undefined });
    await vi.waitFor(() => expect(store.isIssueDetailSyncing()).toBe(false));
    expect(store.getIssueDetail()?.issue).toMatchObject({
      Title: "Fresh issue detail",
      Body: "local body",
    });
    expect(get.mock.calls.filter(([path]) => path === "/issues")).toHaveLength(1);
    expect(onDetailSynchronized).toHaveBeenCalledOnce();
    expect(onSuccess).toHaveBeenCalledOnce();
    expect(onSettled).toHaveBeenCalledOnce();
  });

  it("keeps reading the cache while a provider poll is pending and re-reads it when the poll lands", async () => {
    vi.useFakeTimers();
    const comment = (id: number, body: string): IssueDetail["events"][number] => ({
      ID: id,
      IssueID: 7,
      EventType: "issue_comment",
      Author: "alice",
      Body: body,
      CreatedAt: "2026-01-01T00:00:00Z",
      DedupeKey: `comment:${id}`,
      DirectURL: "",
      MetadataJSON: "",
      PlatformExternalID: String(id),
      PlatformID: 1,
      Summary: "",
      ThreadID: null,
    });
    const first = issueDetail();
    first.events = [comment(1, "Older comment in the provider response")];
    const third = issueDetail();
    third.events = [comment(5, "Comment only in the provider response")];
    const firstResponse = Promise.withResolvers<{ data: IssueDetail; error: undefined }>();
    const thirdResponse = Promise.withResolvers<{ data: IssueDetail; error: undefined }>();
    let cached = issueDetail();
    const get = vi.fn(async (path: string) =>
      path === "/issues" ? { data: [], error: undefined } : { data: cached, error: undefined },
    );
    const onDetailSynchronized = vi.fn();
    const post = vi
      .fn()
      .mockReturnValueOnce(firstResponse.promise)
      .mockRejectedValueOnce(new Error("provider unavailable"))
      .mockReturnValueOnce(thirdResponse.promise);
    const store = createIssuesStore({
      client: mockClient({ GET: get, POST: post }),
      getPage: () => "issues",
      onDetailSynchronized,
    });
    await loadIssueDetail(store, "acme", "widget", 7, {
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
      sync: false,
    });
    store.startIssueDetailPolling("acme", "widget", 7, {
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
    });
    const bodies = () => store.getIssueDetail()?.events.map((event) => event.Body);
    const detailReads = () => get.mock.calls.filter(([path]) => path !== "/issues").length;
    const listReads = () => get.mock.calls.filter(([path]) => path === "/issues").length;
    get.mockClear();
    onDetailSynchronized.mockClear();

    await vi.advanceTimersByTimeAsync(60_000);
    expect(post).toHaveBeenCalledOnce();
    expect(post).toHaveBeenLastCalledWith(
      "/issues/{provider}/{owner}/{name}/{number}/sync",
      expect.objectContaining({ params: expect.objectContaining({ query: { if_changed: true } }) }),
    );
    expect(detailReads()).toBe(1);
    expect(listReads()).toBe(0);
    expect(onDetailSynchronized).not.toHaveBeenCalled();

    await vi.advanceTimersByTimeAsync(60_000);
    expect(post).toHaveBeenCalledOnce();
    expect(detailReads()).toBe(2);
    expect(bodies()).toEqual([]);

    cached = issueDetail();
    cached.events = [comment(2, "Newer comment from a background sync")];
    await vi.advanceTimersByTimeAsync(60_000);
    expect(post).toHaveBeenCalledOnce();
    expect(bodies()).toEqual(["Newer comment from a background sync"]);

    cached = issueDetail();
    cached.events = [comment(2, "Newer comment from a background sync"), comment(3, "Comment committed by the poll")];
    firstResponse.resolve({ data: first, error: undefined });
    await vi.advanceTimersByTimeAsync(0);
    expect(detailReads()).toBe(4);
    expect(bodies()).toEqual(["Newer comment from a background sync", "Comment committed by the poll"]);
    expect(onDetailSynchronized).toHaveBeenCalledOnce();
    expect(listReads()).toBe(1);

    await vi.advanceTimersByTimeAsync(60_000);
    expect(post).toHaveBeenCalledTimes(2);
    expect(detailReads()).toBe(5);
    expect(onDetailSynchronized).toHaveBeenCalledOnce();
    expect(listReads()).toBe(1);

    const shown = ["Newer comment from a background sync", "Comment committed by the poll"];
    get.mockRejectedValueOnce(new Error("cache unavailable"));
    await vi.advanceTimersByTimeAsync(60_000);
    expect(post).toHaveBeenCalledTimes(3);
    expect(bodies()).toEqual(shown);
    get.mockRejectedValueOnce(new Error("cache unavailable"));
    thirdResponse.resolve({ data: third, error: undefined });
    await vi.advanceTimersByTimeAsync(0);
    expect(detailReads()).toBe(7);
    expect(bodies()).toEqual(shown);
    expect(onDetailSynchronized).toHaveBeenCalledOnce();
    expect(listReads()).toBe(1);
    store.stopIssueDetailPolling();
  });

  it("refreshes lists only when a provider poll brings in a change", async () => {
    vi.useFakeTimers();
    let cached = issueDetail();
    cached.issue.UpdatedAt = "2026-01-01T00:00:00Z";
    const onDetailSynchronized = vi.fn();
    const post = vi.fn(async () => ({ data: cached, error: undefined }));
    const store = createIssuesStore({
      client: mockClient({ GET: vi.fn(async () => ({ data: cached, error: undefined })), POST: post }),
      onDetailSynchronized,
    });
    const ref = { provider: "github", platformHost: "github.com", repoPath: "acme/widget" };
    await loadIssueDetail(store, "acme", "widget", 7, { ...ref, sync: false });
    store.startIssueDetailPolling("acme", "widget", 7, ref);
    onDetailSynchronized.mockClear();

    await vi.advanceTimersByTimeAsync(60_000);
    expect(post).toHaveBeenCalledOnce();
    expect(onDetailSynchronized).not.toHaveBeenCalled();

    cached = issueDetail();
    cached.issue.UpdatedAt = "2026-01-01T00:01:00Z";
    await vi.advanceTimersByTimeAsync(60_000);
    expect(post).toHaveBeenCalledTimes(2);
    expect(onDetailSynchronized).toHaveBeenCalledOnce();
    store.stopIssueDetailPolling();
  });

  it("does not send provider polls for issues outside GitHub", async () => {
    vi.useFakeTimers();
    const cached = issueDetail();
    cached.repo.provider = "gitlab";
    cached.repo.platform_host = "gitlab.com";
    const get = vi.fn(async () => ({ data: cached, error: undefined }));
    const post = vi.fn();
    const store = createIssuesStore({ client: mockClient({ GET: get, POST: post }) });
    const ref = { provider: "gitlab", platformHost: "gitlab.com", repoPath: "acme/widget" };
    await loadIssueDetail(store, "acme", "widget", 7, { ...ref, sync: false });
    store.startIssueDetailPolling("acme", "widget", 7, ref);
    get.mockClear();

    await vi.advanceTimersByTimeAsync(60_000);
    expect(get).toHaveBeenCalledOnce();
    expect(post).not.toHaveBeenCalled();
    store.stopIssueDetailPolling();
  });

  it("keeps the comment deletion sync when a provider poll lands during it", async () => {
    vi.useFakeTimers();
    const cached = issueDetail();
    cached.issue.Title = "Cached issue detail";
    cached.events = [
      { ID: 42, PlatformID: 42, EventType: "issue_comment", Body: "to delete" },
    ] as IssueDetail["events"];
    const fresh = issueDetail();
    fresh.issue.Title = "Fresh issue detail";
    const pollResponse = Promise.withResolvers<{ data: IssueDetail; error: undefined }>();
    const syncResponse = Promise.withResolvers<{ data: IssueDetail; error: undefined }>();
    const post = vi.fn<RouteMethod>((_path, options) =>
      options?.params?.query?.if_changed ? pollResponse.promise : syncResponse.promise,
    );
    const store = createIssuesStore({
      client: mockClient({
        GET: vi.fn(async () => ({ data: cached, error: undefined })),
        POST: post,
        DELETE: vi.fn(async () => ({ data: undefined, error: undefined })),
      }),
    });
    const ref = { provider: "github", platformHost: "github.com", repoPath: "acme/widget" };
    await loadIssueDetail(store, "acme", "widget", 7, { ...ref, sync: false });
    store.startIssueDetailPolling("acme", "widget", 7, ref);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(post).toHaveBeenCalledOnce();

    const settled = Promise.withResolvers<void>();
    store.deleteIssueComment("acme", "widget", 7, 42, { onSettled: settled.resolve });
    await vi.waitFor(() => expect(post).toHaveBeenCalledTimes(2));
    pollResponse.resolve({ data: cached, error: undefined });
    await vi.advanceTimersByTimeAsync(0);
    syncResponse.resolve({ data: fresh, error: undefined });
    await settled.promise;
    await vi.waitFor(() => expect(store.isIssueDetailSyncing()).toBe(false));
    await vi.advanceTimersByTimeAsync(0);

    expect(store.getIssueDetail()?.issue.Title).toBe("Fresh issue detail");
    expect(getFlash()).toBeNull();
    store.stopIssueDetailPolling();
  });

  it.each(["scheduled poll", "provider event"])(
    "skips a %s while an on-demand issue sync is pending",
    async (source) => {
      vi.useFakeTimers();
      const cached = issueDetail();
      cached.issue.Title = "Cached issue detail";
      const fresh = issueDetail();
      fresh.issue.Title = "Fresh issue detail";
      const syncResponse = Promise.withResolvers<{ data: IssueDetail; error: undefined }>();
      let cachedResponse = cached;
      const get = vi.fn(async () => ({ data: cachedResponse, error: undefined }));
      const store = createIssuesStore({
        client: mockClient({
          GET: get,
          POST: vi
            .fn()
            .mockReturnValueOnce(syncResponse.promise)
            .mockReturnValue(new Promise(() => {})),
        }),
      });
      await loadIssueDetail(store, "acme", "widget", 7, {
        provider: "github",
        platformHost: "github.com",
        repoPath: "acme/widget",
        sync: false,
      });
      store.startIssueDetailPolling("acme", "widget", 7, {
        provider: "github",
        platformHost: "github.com",
        repoPath: "acme/widget",
      });
      const settled = Promise.withResolvers<void>();
      const refresh = () =>
        source === "scheduled poll"
          ? vi.advanceTimersByTimeAsync(60_000)
          : Effect.runPromise(
              runtime!
                .runCommand(store.refreshActiveIssueDetailEffect(), {
                  operation: "test provider refresh during issue sync",
                  safeContext: {},
                  onFailure: () => {},
                })
                .await.pipe(Effect.flatMap((exit) => exit)),
            );

      store.syncIssueDetailNow(
        "acme",
        "widget",
        7,
        { provider: "github", platformHost: "github.com", repoPath: "acme/widget" },
        { onSettled: settled.resolve },
      );
      await vi.waitFor(() => expect(store.isIssueDetailSyncing()).toBe(true));
      await refresh();

      cachedResponse = fresh;
      syncResponse.resolve({ data: fresh, error: undefined });
      await settled.promise;
      expect(store.getIssueDetail()?.issue.Title).toBe("Fresh issue detail");
      expect(get).toHaveBeenCalledTimes(1);
      await refresh();
      expect(get).toHaveBeenCalledTimes(2);
      store.stopIssueDetailPolling();
    },
  );

  it("keeps cached issue detail and reports an on-demand synchronization failure", async () => {
    const cached = issueDetail();
    cached.issue.Title = "Cached issue detail";
    const store = createIssuesStore({
      client: mockClient({
        GET: vi.fn(async () => ({ data: cached, error: undefined })),
        POST: vi.fn(async () => ({
          error: {
            type: "about:blank",
            title: "Provider unavailable",
            status: 503,
            detail: "provider unavailable",
          },
          response: new Response(null, { status: 503 }),
        })),
      }),
    });
    await loadIssueDetail(store, "acme", "widget", 7, {
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
      sync: false,
    });
    const onFailure = vi.fn();
    const onSettled = vi.fn();

    store.syncIssueDetailNow(
      "acme",
      "widget",
      7,
      { provider: "github", platformHost: "github.com", repoPath: "acme/widget" },
      { onFailure, onSettled },
    );

    await vi.waitFor(() => expect(onSettled).toHaveBeenCalledOnce());
    expect(store.isIssueDetailSyncing()).toBe(false);
    expect(store.getIssueDetail()?.issue.Title).toBe("Cached issue detail");
    expect(onFailure).toHaveBeenCalledWith("provider unavailable");
  });

  it("applies a local body edit addressed through a provider alias and omitted host", async () => {
    const get = vi.fn().mockResolvedValueOnce({ data: issueDetail() });
    const store = createIssuesStore({ client: mockClient({ GET: get }) });
    await loadIssueDetail(store, "acme", "widget", 7, {
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
      sync: false,
    });

    store.setLocalIssueBody("gh", undefined, "acme", "widget", 7, "- [x] done");

    expect(store.getIssueDetail()?.issue.Body).toBe("- [x] done");
    expect(store.hasUnsavedLocalBody()).toBe(true);
  });

  it.each([
    { repository: "same", saveState: "failed" },
    { repository: "replacement", saveState: "failed" },
    { repository: "replacement", saveState: "pending" },
  ])(
    "scopes a $saveState local body save to its repository on a $repository refresh",
    async ({ repository, saveState }) => {
      const initial = issueDetail();
      const refreshed = issueDetail();
      refreshed.issue.Body = "provider body";
      if (repository === "replacement") refreshed.repo.platform_repo_id = 1002;
      const saving = Promise.withResolvers<{ error: { detail: string } }>();
      const patch = vi.fn(() => saving.promise);
      const get = vi.fn().mockResolvedValueOnce({ data: initial }).mockResolvedValue({ data: refreshed });
      const store = createIssuesStore({ client: mockClient({ GET: get, PATCH: patch }) });
      const routeRef = {
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "widget",
        repoPath: "acme/widget",
      };
      await loadIssueDetail(store, "acme", "widget", 7, { ...routeRef, sync: false });
      store.setLocalIssueBody("github", "github.com", "acme", "widget", 7, "local edit");
      store.saveIssueBodyInBackground("acme", "widget", 7, "local edit", routeRef);
      await vi.waitFor(() => expect(patch).toHaveBeenCalledOnce());
      if (saveState === "failed") {
        saving.resolve({ error: { detail: "save rejected" } });
        await vi.waitFor(() => expect(getFlash()?.message).toBe("save rejected"));
      }

      store.startIssueDetailPolling("acme", "widget", 7, routeRef);
      await Effect.runPromise(
        runtime!
          .runCommand(store.refreshActiveIssueDetailEffect(), {
            operation: "test repository replacement refresh",
            safeContext: {},
            onFailure: () => {},
          })
          .await.pipe(Effect.flatMap((exit) => exit)),
      );

      expect(store.getIssueDetail()?.repo.platform_repo_id).toBe(refreshed.repo.platform_repo_id);
      expect(store.getIssueDetail()?.issue.Body).toBe(repository === "same" ? "local edit" : "provider body");
      expect(store.hasUnsavedLocalBody()).toBe(repository === "same");
      if (saveState === "pending") {
        saving.resolve({ error: { detail: "save rejected" } });
        await vi.waitFor(() => expect(getFlash()?.message).toBe("save rejected"));
        expect(store.getIssueDetail()?.issue.Body).toBe("provider body");
        expect(store.hasUnsavedLocalBody()).toBe(false);
      }
    },
  );

  it("coalesces pending issue body saves to the latest captured edit", async () => {
    const initial = issueDetail();
    initial.issue.Body = "initial";
    const firstResponse = Promise.withResolvers<{ data: IssueDetail; error: undefined }>();
    const patch = vi.fn<RouteMethod>((_path, options): Promise<{ data: IssueDetail; error: undefined }> => {
      const response = issueDetail();
      response.issue.Body = routeBodyString(options, "body") ?? "";
      return routeBodyString(options, "body") === "first"
        ? firstResponse.promise
        : Promise.resolve({ data: response, error: undefined });
    });
    const store = createIssuesStore({
      client: mockClient({ GET: vi.fn().mockResolvedValue({ data: initial }), PATCH: patch }),
    });
    const routeRef = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
    };
    await loadIssueDetail(store, "acme", "widget", 7, { ...routeRef, sync: false });

    const firstBase = store.setLocalIssueBody("github", "github.com", "acme", "widget", 7, "first");
    const first = store.saveIssueBodyInBackground("acme", "widget", 7, "first", routeRef, firstBase);
    expect(first).toBeUndefined();
    await vi.waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
    const secondBase = store.setLocalIssueBody("github", "github.com", "acme", "widget", 7, "second");
    store.saveIssueBodyInBackground("acme", "widget", 7, "second", routeRef, secondBase);
    const thirdBase = store.setLocalIssueBody("github", "github.com", "acme", "widget", 7, "third");
    const latest = store.saveIssueBodyInBackground("acme", "widget", 7, "third", routeRef, thirdBase);

    expect(latest).toBeUndefined();
    const confirmedFirst = issueDetail();
    confirmedFirst.issue.Body = "first";
    firstResponse.resolve({ data: confirmedFirst, error: undefined });
    await vi.waitFor(() => expect(patch).toHaveBeenCalledTimes(2));
    await vi.waitFor(() => expect(store.hasUnsavedLocalBody()).toBe(false));
    expect(patch.mock.calls.map(([, options]) => routeBodyString(options, "body"))).toEqual(["first", "third"]);
    expect(patch.mock.calls.map(([, options]) => routeBodyString(options, "expected_body"))).toEqual([
      "initial",
      "first",
    ]);
    expect(store.getIssueDetail()?.issue.Body).toBe("third");
  });

  it("drops a refused tick even when the follow-up sync fails", async () => {
    for (const item of getFlashes()) dismissFlash(item.id);
    const initial = issueDetail();
    initial.issue.Body = "initial";
    const failed = { error: { code: "upstreamError", title: "Sync failed" } };
    const patch = vi.fn().mockResolvedValue({
      error: { code: "conflict", title: "Conflict", details: { reason: "stale_state" } },
    });
    const post = vi.fn().mockResolvedValue(failed);
    const store = createIssuesStore({
      client: mockClient({ GET: vi.fn().mockResolvedValue({ data: initial }), PATCH: patch, POST: post }),
    });
    const routeRef = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
    };
    await loadIssueDetail(store, "acme", "widget", 7, { ...routeRef, sync: false });

    const base = store.setLocalIssueBody("github", "github.com", "acme", "widget", 7, "ticked");
    store.saveIssueBodyInBackground("acme", "widget", 7, "ticked", routeRef, base);

    await vi.waitFor(() => expect(getFlash()).toMatchObject({ tone: "danger" }));
    expect(post).toHaveBeenCalled();
    expect(store.getIssueDetail()?.issue.Body).toBe("initial");
    expect(store.hasUnsavedLocalBody()).toBe(false);
  });

  it("shows the provider's description when a task-list save is refused", async () => {
    for (const item of getFlashes()) dismissFlash(item.id);
    const initial = issueDetail();
    initial.issue.Body = "initial";
    const theirs = issueDetail();
    theirs.issue.Body = "their edit";
    const patch = vi.fn().mockResolvedValue({
      error: { code: "conflict", title: "Conflict", detail: "description changed", details: { reason: "stale_state" } },
    });
    const post = vi.fn().mockResolvedValue({ data: theirs, error: undefined });
    const store = createIssuesStore({
      client: mockClient({ GET: vi.fn().mockResolvedValue({ data: initial }), PATCH: patch, POST: post }),
    });
    const routeRef = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
    };
    await loadIssueDetail(store, "acme", "widget", 7, { ...routeRef, sync: false });

    const base = store.setLocalIssueBody("github", "github.com", "acme", "widget", 7, "ticked");
    store.saveIssueBodyInBackground("acme", "widget", 7, "ticked", routeRef, base);

    await vi.waitFor(() => expect(getFlash()).toMatchObject({ tone: "danger" }));
    expect(store.getIssueDetail()?.issue.Body).toBe("their edit");
    expect(store.hasUnsavedLocalBody()).toBe(false);
  });

  it("orders opposite issue star requests for the same provider item", async () => {
    const first = Promise.withResolvers<{ data: undefined; error: undefined }>();
    const remove = vi.fn(() => first.promise);
    const add = vi.fn().mockResolvedValue({ data: undefined, error: undefined });
    const listed = issue(7, "alice");
    listed.Starred = true;
    listed.repo_name = "widget";
    listed.repo = { ...listed.repo, name: "widget", repo_path: "acme/widget" };
    const store = createIssuesStore({
      client: mockClient({
        DELETE: remove,
        PUT: add,
        GET: vi.fn().mockResolvedValue({ data: [listed], error: undefined }),
      }),
    });
    const ref = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
    };

    store.loadIssues();
    await vi.waitFor(() => expect(store.isIssuesLoading()).toBe(false));
    const unstar = store.toggleIssueStar(ref, 7, Boolean(store.getIssues()[0]?.Starred));
    await vi.waitFor(() => expect(remove).toHaveBeenCalledTimes(1));
    expect(store.getIssues()[0]?.Starred).toBe(false);
    const star = store.toggleIssueStar(ref, 7, Boolean(store.getIssues()[0]?.Starred));

    expect(unstar).toBeUndefined();
    expect(star).toBeUndefined();
    expect(store.getIssues()[0]?.Starred).toBe(true);
    expect(add).not.toHaveBeenCalled();
    first.resolve({ data: undefined, error: undefined });
    await vi.waitFor(() => expect(add).toHaveBeenCalledTimes(1));
  });

  it("advances detail authority when an issue star is projected", async () => {
    const initial = issueDetail();
    initial.issue.Starred = false;
    const store = createIssuesStore({
      client: mockClient({
        GET: vi.fn().mockResolvedValue({ data: initial, error: undefined }),
        PUT: vi.fn().mockResolvedValue({ data: undefined, error: undefined }),
      }),
    });
    const ref = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
    };
    await loadIssueDetail(store, "acme", "widget", 7, { ...ref, sync: false });
    const before = store.getIssueDetailEnvelopeTick();

    store.toggleIssueStar(ref, 7, false);

    await vi.waitFor(() => expect(store.getIssueDetail()?.issue.Starred).toBe(true));
    expect(store.getIssueDetailEnvelopeTick()).toBeGreaterThan(before);
  });

  it("launches issue state changes synchronously and reports provider failures", async () => {
    const store = createIssuesStore({
      client: mockClient({
        GET: vi.fn().mockResolvedValue({ data: issueDetail(), error: undefined }),
        POST: vi.fn().mockResolvedValue({ error: { detail: "could not close issue" } }),
      }),
    });
    const ref = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
    };
    await loadIssueDetail(store, "acme", "widget", 7, { ...ref, sync: false });

    const result = store.setIssueState(ref, 7, "closed");

    expect(result).toBeUndefined();
    await vi.waitFor(() => expect(getFlash()?.message).toBe("could not close issue"));
    expect(store.getIssueDetail()?.issue.State).toBe("open");
  });

  it("keeps a successful issue state action pending through authoritative reconciliation", async () => {
    const refreshed = Promise.withResolvers<{ data: IssueDetail; error: undefined }>();
    const get = vi
      .fn()
      .mockResolvedValueOnce({ data: issueDetail(), error: undefined })
      .mockResolvedValueOnce({ data: [], error: undefined })
      .mockReturnValueOnce(refreshed.promise);
    const store = createIssuesStore({
      client: mockClient({ GET: get, POST: vi.fn().mockResolvedValue({ data: undefined, error: undefined }) }),
    });
    const ref = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
    };
    await loadIssueDetail(store, "acme", "widget", 7, { ...ref, sync: false });
    const settled = vi.fn();

    store.setIssueState(ref, 7, "closed", { onSettled: settled });

    await vi.waitFor(() => expect(store.getIssueDetail()?.issue.State).toBe("closed"));
    expect(settled).not.toHaveBeenCalled();
    const authoritative = issueDetail();
    authoritative.issue.State = "closed";
    refreshed.resolve({ data: authoritative, error: undefined });
    await vi.waitFor(() => expect(settled).toHaveBeenCalledTimes(1));
  });

  it("finishes the issue list reload when the detail refresh after a state change fails", async () => {
    const list = Promise.withResolvers<{ data: Issue[]; error: undefined }>();
    let detailReads = 0;
    const get = vi.fn((path: string) => {
      if (!path.endsWith("{number}")) return list.promise;
      detailReads += 1;
      return Promise.resolve(
        detailReads === 1
          ? { data: issueDetail(), error: undefined }
          : { error: { detail: "detail refresh failed" }, response: new Response(null, { status: 400 }) },
      );
    });
    const store = createIssuesStore({
      client: mockClient({ GET: get, POST: vi.fn().mockResolvedValue({ data: undefined, error: undefined }) }),
    });
    const ref = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
    };
    await loadIssueDetail(store, "acme", "widget", 7, { ...ref, sync: false });
    const settled = Promise.withResolvers<void>();

    store.setIssueState(ref, 7, "closed", { onSettled: settled.resolve });

    await vi.waitFor(() => expect(detailReads).toBe(2));
    expect(store.isIssuesLoading()).toBe(true);
    list.resolve({ data: [issue(7, "author")], error: undefined });
    await settled.promise;

    expect(store.isIssuesLoading()).toBe(false);
    expect(store.getIssues().map((row) => row.Number)).toEqual([7]);
  });

  it("installs authoritative issue detail when a state mutation needs review", async () => {
    const authoritative = issueDetail();
    authoritative.issue.State = "open";
    const post = vi.fn((path: string) =>
      path.endsWith("/github-state")
        ? Promise.resolve({
            error: {
              code: "conflict",
              type: "about:blank",
              title: "Conflict",
              detail: "issue state changed",
              details: { reason: "stale_state" },
            },
            response: new Response(null, { status: 409 }),
          })
        : Promise.resolve({ data: authoritative, error: undefined }),
    );
    const store = createIssuesStore({
      client: mockClient({ GET: vi.fn().mockResolvedValue({ data: issueDetail() }), POST: post }),
    });
    const ref = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widget",
      repoPath: "acme/widget",
    };
    await loadIssueDetail(store, "acme", "widget", 7, { ...ref, sync: false });
    const settled = Promise.withResolvers<void>();
    const onFailure = vi.fn();

    store.setIssueState(ref, 7, "closed", { onFailure, onSettled: settled.resolve });
    await settled.promise;

    expect(store.getIssueDetail()?.issue.State).toBe("open");
    expect(onFailure).toHaveBeenCalledWith(expect.stringContaining("review"));
  });
});

it("counts submitted empty issue searches while excluding previews and hidden bots", async () => {
  const get = vi.fn().mockResolvedValue([]);
  const store = createIssuesStore({ client: makeGeneratedClient({ IssuesService: { listIssues: get } }) });
  const sent = vi.fn();
  await startTestTelemetry(runtime!, sent).ready;
  const search = async (query: string, submitted = true) => {
    store.setIssueSearchQuery(query);
    store.loadIssues(undefined, { submitted });
    await vi.waitFor(() => expect(store.isIssuesLoading()).toBe(false));
  };
  await search("preview", false);
  expect(sent).not.toHaveBeenCalled();
  await search("missing");
  expect(sent).toHaveBeenCalledExactlyOnceWith({ event: "search_empty", properties: { surface: "web" } }, {});
  store.hydrateDefaults({ hide_bots: true });
  get.mockResolvedValueOnce([issue(2, "automation[bot]")]);
  await search("only bots");
  expect(store.getIssues()).toEqual([]);
  expect(sent).toHaveBeenCalledTimes(1);
});
