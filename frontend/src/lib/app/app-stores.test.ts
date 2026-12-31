import { Effect } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { makeAppRuntime, type AppServices, type OwnedAppRuntime } from "./runtime.js";
import { createAppStores } from "../app-stores.svelte.js";
import type { Issue, IssueDetail, PullDetail, PullRequest } from "../api/types.js";
import { createMockApiFetch, mockLaunchTargets, mockSettings } from "../../test/mockApiFetch.js";
import { repositoryIdKey } from "../api/repository-key.js";

let runtime: OwnedAppRuntime;
let eventSources: EventSourceStub[];

class EventSourceStub {
  readonly handlers = new Map<string, Set<(event: Event) => void>>();

  constructor(readonly url: string) {
    eventSources.push(this);
  }

  addEventListener(name: string, handler: (event: Event) => void): void {
    const handlers = this.handlers.get(name) ?? new Set();
    handlers.add(handler);
    this.handlers.set(name, handlers);
  }

  removeEventListener(name: string, handler: (event: Event) => void): void {
    this.handlers.get(name)?.delete(handler);
  }

  close(): void {}
}

function emit(source: EventSourceStub, name: string, payload: unknown): void {
  const event = new MessageEvent(name, { data: JSON.stringify(payload) });
  for (const handler of source.handlers.get(name) ?? []) handler(event);
}

beforeEach(() => {
  eventSources = [];
  vi.stubGlobal("EventSource", EventSourceStub);
  runtime = makeAppRuntime();
});

afterEach(async () => {
  vi.useRealTimers();
  await Effect.runPromise(runtime.disposeEffect);
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("app store composition", () => {
  it("keeps newer saved targets and refreshes while a page read stalls", async () => {
    const api = createMockApiFetch();
    const releasePulls = Promise.withResolvers<void>();
    const releaseLocal = Promise.withResolvers<Response>();
    const agent = { key: "saved", label: "Saved agent", command: ["worker"] };
    const saved = { ...agent, kind: "agent", source: "config", available: true };
    let pullReads = 0;
    let localReads = 0;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(input instanceof Request ? input.url : String(input), window.location.href);
      if (url.pathname === "/api/v1/pulls") {
        pullReads += 1;
        await releasePulls.promise;
      }
      if (url.pathname === "/api/v1/settings/local") {
        localReads += 1;
        return localReads === 1
          ? releaseLocal.promise
          : Response.json({
              ...mockSettings,
              launch_targets: [saved, ...mockLaunchTargets(true)],
            });
      }
      return api.fetch(input, init);
    });
    const { stores, listAgentStatusPolling } = createAppStores({ runtime, getPage: () => "pulls" });
    stores.settings.setWorkspaceSettings({
      ...stores.settings.getWorkspaceSettings(),
      show_agent_status_in_lists: true,
    });
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const polling = runtime.runCommand(listAgentStatusPolling, {
      operation: "test launch refresh",
      safeContext: {},
      onFailure: () => {},
    });
    try {
      await vi.advanceTimersByTimeAsync(0);
      expect([pullReads, localReads]).toEqual([1, 1]);
      stores.settings.setLaunchTargets([saved, ...mockLaunchTargets(false)]);
      releaseLocal.resolve(Response.json({ ...mockSettings, launch_targets: mockLaunchTargets(false) }));
      await vi.advanceTimersByTimeAsync(0);
      expect(stores.settings.getLaunchTargets()).toMatchObject([saved, ...mockLaunchTargets(false)]);
      await vi.advanceTimersByTimeAsync(5_000);
      expect([pullReads, localReads]).toEqual([1, 2]);
      expect(stores.settings.getLaunchTargets()).toMatchObject([saved, ...mockLaunchTargets(true)]);
    } finally {
      releasePulls.resolve();
      polling.interrupt();
      await polling.exit;
    }
  });

  it.each(["activity", "mobile-activity"])(
    "refreshes existing agent badges on %s every five seconds without events or feed reads",
    async (page) => {
      const workspace = { id: "workspace-a", status: "ready", agent_state: "working" };
      const subject = {
        activity_at: new Date().toISOString(),
        item_number: 42,
        item_state: "open",
        item_title: "Example pull request",
        item_type: "pr",
        repo_owner: "acme",
        repo_name: "widgets",
        workspace,
      };
      let agentState: string | undefined = "working";
      let failWorkspaceRead = false;
      const api = createMockApiFetch([
        ({ url }) => {
          if (url.pathname === "/api/v1/workspaces") {
            return failWorkspaceRead
              ? Response.json({ detail: "Workspace read failed" }, { status: 503 })
              : Response.json({ workspaces: [{ ...workspace, agent_state: agentState }] });
          }
          if (url.pathname === "/api/v1/activity") {
            return Response.json({
              items: [{ ...subject, id: 1, activity_type: "comment", created_at: subject.activity_at }],
              item_activity: [subject],
              workspace_activity: [subject],
              capped: false,
              event_cursor: "cursor",
            });
          }
          return undefined;
        },
      ]);
      vi.stubGlobal("fetch", api.fetch);
      const { stores, listAgentStatusPolling } = createAppStores({ runtime, getPage: () => page });
      stores.settings.setWorkspaceSettings({
        ...stores.settings.getWorkspaceSettings(),
        show_agent_status_in_lists: true,
      });
      const run = <A, E>(effect: Effect.Effect<A, E, AppServices>) =>
        runtime.runCommand(effect, { operation: "test Activity polling", safeContext: {}, onFailure: () => {} });
      await run(stores.activity.reconcileActivityEffect()).exit;
      const activityReads = () => api.requests.filter(({ url }) => url.pathname === "/api/v1/activity").length;
      const initialReads = activityReads();
      const states = () => [
        stores.activity.getActivityItems()[0]?.workspace?.agent_state,
        stores.activity.getItemActivity()[0]?.workspace?.agent_state,
        stores.activity.getWorkspaceActivity()[0]?.workspace?.agent_state,
      ];
      expect(states()).toEqual(["working", "working", "working"]);

      vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
      const polling = run(listAgentStatusPolling);
      await vi.advanceTimersByTimeAsync(0);
      for (const state of ["input", "approval", "done"]) {
        agentState = state;
        await vi.advanceTimersByTimeAsync(5_000);
        expect(states()).toEqual([state, state, state]);
      }
      failWorkspaceRead = true;
      await vi.advanceTimersByTimeAsync(5_000);
      expect(states()).toEqual(["done", "done", "done"]);
      failWorkspaceRead = false;
      agentState = "input";
      await vi.advanceTimersByTimeAsync(5_000);
      expect(states()).toEqual(["input", "input", "input"]);
      agentState = undefined;
      await vi.advanceTimersByTimeAsync(5_000);
      expect(states()).toEqual([undefined, undefined, undefined]);
      expect(activityReads()).toBe(initialReads);
      expect(eventSources).toHaveLength(0);
      polling.interrupt();
      await polling.exit;
    },
  );

  it("reloads the search cache marked stale while its first load is in flight", async () => {
    const fixture = createMockApiFetch();
    const firstRead = Promise.withResolvers<void>();
    const releaseFirstRead = Promise.withResolvers<void>();
    let pullReads = 0;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const response = await fixture.fetch(input, init);
      const url = new URL(input instanceof Request ? input.url : String(input), window.location.href);
      if (url.pathname !== "/api/v1/pulls") return response;
      if (++pullReads > 1) return Response.json([]);
      firstRead.resolve();
      await releaseFirstRead.promise;
      return response;
    });
    const { stores } = createAppStores({ runtime, getPage: () => "terminal" });
    stores.workspaceItemSearch.ensureLoaded();
    await firstRead.promise;
    stores.workspaceItemSearch.markStale();
    releaseFirstRead.resolve();
    await vi.waitFor(() => expect(stores.workspaceItemSearch.search("#55").pulls).toHaveLength(1));
    expect(pullReads).toBe(1);

    stores.workspaceItemSearch.ensureLoaded();
    await vi.waitFor(() => expect(stores.workspaceItemSearch.search("#55").pulls).toEqual([]));
    expect(pullReads).toBe(2);
  });

  it.each([
    ["data_changed", {}],
    ["reconnect.stale", { hub_connected: true }],
    ["hub_connection_changed", { connected: true }],
  ])("reads the search cache on %s off workspace pages only once the picker is used", async (event, payload) => {
    const fixture = createMockApiFetch();
    let pulls: PullRequest[] = await (await fixture.fetch("/api/v1/pulls?state=open")).json();
    let issues: Issue[] = await (await fixture.fetch("/api/v1/issues?state=open")).json();
    const api = createMockApiFetch([
      ({ url }) => (url.pathname === "/api/v1/pulls" ? Response.json(pulls) : undefined),
      ({ url }) => (url.pathname === "/api/v1/issues" ? Response.json(issues) : undefined),
    ]);
    vi.stubGlobal("fetch", api.fetch);
    const listReads = () =>
      api.requests.filter(({ url }) => url.pathname === "/api/v1/pulls" || url.pathname === "/api/v1/issues").length;
    const worklistReads = () => api.requests.filter(({ url }) => url.pathname === "/api/v1/worklists").length;
    const { stores } = createAppStores({ runtime, getPage: () => "settings" });
    stores.workspaceItemSearch.ensureLoaded();
    await vi.waitFor(() => expect(stores.workspaceItemSearch.isLoading()).toBe(false));
    expect(listReads()).toBe(2);
    runtime.runCommand(stores.events.streamEffect, {
      operation: "test search refresh events",
      safeContext: {},
      onFailure: () => {},
    });
    await vi.waitFor(() => expect(eventSources).toHaveLength(1));
    pulls = pulls.filter((pull) => pull.Number !== 55);
    issues = [{ ...issues[0]!, Title: "Updated issue title" }];
    emit(eventSources[0]!, event, payload);
    // The event's other consequences read worklist summaries; once they have,
    // the event has been handled without reading the search lists.
    await vi.waitFor(() => expect(worklistReads()).toBeGreaterThan(0));
    expect(listReads()).toBe(2);
    expect(stores.workspaceItemSearch.search("#55").pulls[0]?.Title).toBe("Refactor theme system");

    stores.workspaceItemSearch.ensureLoaded();
    await vi.waitFor(() => expect(stores.workspaceItemSearch.search("Updated issue").issues[0]?.Number).toBe(7));
    expect(stores.workspaceItemSearch.search("#55").pulls).toEqual([]);
    expect(listReads()).toBe(4);
    expect(stores.pulls.getPulls()).toEqual([]);
    expect(stores.issues.getIssues()).toEqual([]);
  });

  it.each(["terminal", "mobile-workspace-item"])(
    "refreshes an open workspace PR on %s provider events while airplane mode pauses polling",
    async (page) => {
      const initialResponse = await createMockApiFetch().fetch("/api/v1/pulls/github/acme/widgets/42");
      let updatedDetail: PullDetail = await initialResponse.json();
      const api = createMockApiFetch([
        ({ method, url }) =>
          method === "GET" && url.pathname.endsWith("/pulls/github/acme/widgets/42")
            ? Response.json(updatedDetail)
            : undefined,
      ]);
      vi.stubGlobal("fetch", api.fetch);
      const { stores } = createAppStores({ runtime, getPage: () => page });
      stores.settings.setAirplaneMode(true);
      const ref = { provider: "github", platformHost: "github.com", repoPath: "acme/widgets" };
      stores.detail.loadDetail("acme", "widgets", 42, { ...ref, sync: false });
      await vi.waitFor(() => expect(stores.detail.getDetail()?.merge_request.Number).toBe(42));
      stores.detail.startDetailPolling("acme", "widgets", 42, ref);
      runtime.runCommand(stores.events.streamEffect, {
        operation: "test workspace PR events",
        safeContext: {},
        onFailure: () => {},
      });
      await vi.waitFor(() => expect(eventSources).toHaveLength(1));
      updatedDetail = {
        ...updatedDetail,
        merge_request: { ...updatedDetail.merge_request, Body: "Updated workspace PR body" },
      };
      emit(eventSources[0]!, "data_changed", {});
      await vi.waitFor(() => expect(stores.detail.getDetail()?.merge_request.Body).toBe("Updated workspace PR body"));

      stores.detail.stopDetailPolling();
      api.requests.length = 0;
      await runtime.runCommand(stores.detail.refreshActiveDetailEffect(), {
        operation: "test closed workspace PR",
        safeContext: {},
        onFailure: () => {},
      }).exit;
      expect(api.requests.filter(({ url }) => url.pathname.includes("/pulls/"))).toHaveLength(0);
    },
  );

  it("shows the new comment without live updates when the opening refresh finishes before Sync's pull read", async () => {
    vi.useFakeTimers();
    const path = "/api/v1/pulls/github/acme/widgets/42";
    const initial: PullDetail = await (await createMockApiFetch().fetch(path)).json();
    const manual = Promise.withResolvers<Response>();
    let posts = 0;
    let saved: unknown = initial;
    const api = createMockApiFetch([
      ({ method, url }) => {
        if (url.pathname === "/api/v1/sync/status") return Response.json({ running: true, progress: "Syncing" });
        if (method === "POST" && url.pathname === path + "/sync/async") {
          posts++;
          return new Response(null, { status: 202 });
        }
        if (method === "POST" && url.pathname === path + "/sync") {
          posts++;
          return manual.promise;
        }
        return method === "GET" && url.pathname === path ? Response.json(saved) : undefined;
      },
    ]);
    vi.stubGlobal("fetch", api.fetch);
    const { stores } = createAppStores({ runtime, getPage: () => "pulls" });
    stores.settings.setAirplaneMode(true);
    stores.sync.setSyncStatus({ running: false, last_run_at: "", last_error: "" });
    const ref = { provider: "github", platformHost: "github.com", repoPath: "acme/widgets" };
    stores.detail.loadDetail("acme", "widgets", 42, { ...ref, sync: "background" });
    await vi.waitFor(() => expect(posts).toBe(1));
    stores.detail.startDetailPolling("acme", "widgets", 42, ref);

    stores.sync.triggerSync();
    await vi.waitFor(() => expect(stores.sync.getSyncState()?.progress).toBe("Syncing"));
    expect(posts).toBe(1);
    stores.sync.setSyncStatus({ running: false, last_run_at: "2026-03-30T14:01:00Z", last_error: "" });
    await vi.waitFor(() => expect(posts).toBe(2));
    saved = { ...initial, detail_fetched_at: "2026-03-30T14:01:00Z" };
    await vi.advanceTimersByTimeAsync(1_500);
    expect(stores.detail.isDetailLoading()).toBe(false);
    expect(stores.detail.isDetailSyncing()).toBe(true);
    saved = {
      ...initial,
      detail_fetched_at: "2026-03-30T14:02:00Z",
      events: [{ ID: 1, EventType: "issue_comment", Body: "New comment" }],
    };
    manual.resolve(Response.json(saved));
    await vi.advanceTimersByTimeAsync(11_000);
    expect(stores.detail.isDetailSyncing()).toBe(false);
    expect(stores.detail.isDetailLoading()).toBe(false);
    expect(stores.detail.getDetail()?.events?.[0]?.Body).toBe("New comment");
    stores.detail.stopDetailPolling();
  });

  it("finishes the list refresh when the open pull disappears during catch-up", async () => {
    const api = createMockApiFetch();
    let missing = false;
    let pullGone = () => {};
    const pullRead = new Promise<void>((resolve) => (pullGone = resolve));
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(input instanceof Request ? input.url : String(input), "http://localhost");
      if (missing && url.pathname.endsWith("/pulls/github/acme/widgets/42")) {
        const headers = { "content-type": "application/problem+json" };
        setTimeout(pullGone, 50);
        return Response.json({ code: "notFound", title: "Not Found", status: 404 }, { status: 404, headers });
      }
      if (missing && url.pathname === "/api/v1/pulls") {
        await pullRead;
        return Response.json([]);
      }
      return api.fetch(input, init);
    });
    const ref = { provider: "github", platformHost: "github.com", repoPath: "acme/widgets" };
    const { stores } = createAppStores({ runtime, getPage: () => "pulls" });
    stores.settings.setAirplaneMode(true);
    stores.detail.loadDetail("acme", "widgets", 42, { ...ref, sync: false });
    await vi.waitFor(() => expect(stores.detail.getDetail()?.merge_request.Number).toBe(42));
    stores.detail.startDetailPolling("acme", "widgets", 42, ref);
    runtime.runCommand(stores.events.streamEffect, {
      operation: "test stale reconnect events",
      safeContext: {},
      onFailure: () => {},
    });
    await vi.waitFor(() => expect(eventSources).toHaveLength(1));
    stores.pulls.loadPulls();
    await vi.waitFor(() => expect(stores.pulls.getPulls().length).toBeGreaterThan(0));
    missing = true;
    emit(eventSources[0]!, "reconnect.stale", {});
    await vi.waitFor(() => expect(stores.pulls.getPulls()).toEqual([]));
    stores.detail.stopDetailPolling();
  });

  it("loads the diff when data_changed arrives before the downloading response", async () => {
    const pending = Promise.withResolvers<Response>();
    let reads = 0;
    const api = createMockApiFetch([
      ({ url }) => {
        if (!url.pathname.endsWith("/pulls/github/acme/widgets/42/diff")) return undefined;
        if (++reads === 1) return pending.promise;
        return Response.json({ stale: false, whitespace_only_count: 0, files: [] });
      },
    ]);
    vi.stubGlobal("fetch", api.fetch);
    const { stores } = createAppStores({ runtime, getPage: () => "pulls" });
    runtime.runCommand(stores.events.streamEffect, {
      operation: "test early download completion",
      safeContext: {},
      onFailure: () => {},
    });
    await vi.waitFor(() => expect(eventSources).toHaveLength(1));
    stores.diff.loadDiff("acme", "widgets", 42, {
      owner: "acme",
      name: "widgets",
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widgets",
    });
    await vi.waitFor(() => expect(reads).toBe(1));
    emit(eventSources[0]!, "data_changed", {});
    await vi.waitFor(() => expect(stores.pulls.getPulls().length).toBeGreaterThan(0));
    pending.resolve(
      Response.json({ code: "serviceUnavailable", details: { reason: "repositoryDownloading" } }, { status: 503 }),
    );
    await vi.waitFor(() => expect(stores.diff.getDiff()?.files).toEqual([]));
    expect(stores.diff.getDiffError()).toBeNull();
  });

  it("loads a failed diff on the next data_changed", async () => {
    let cloning = true;
    const api = createMockApiFetch([
      ({ method, url }) => {
        if (method !== "GET" || !/\/pulls\/github\/acme\/widgets\/42\/(diff|files)$/.test(url.pathname))
          return undefined;
        return cloning
          ? Response.json({ code: "notFound", detail: "diff not available" }, { status: 404 })
          : Response.json({ stale: false, whitespace_only_count: 0, files: [] });
      },
    ]);
    vi.stubGlobal("fetch", api.fetch);
    const { stores } = createAppStores({ runtime, getPage: () => "pulls" });
    stores.diff.loadDiff("acme", "widgets", 42, {
      owner: "acme",
      name: "widgets",
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widgets",
    });
    await vi.waitFor(() => expect(stores.diff.getDiffError()).toBe("diff not available"));
    runtime.runCommand(stores.events.streamEffect, {
      operation: "test diff retry events",
      safeContext: {},
      onFailure: () => {},
    });
    await vi.waitFor(() => expect(eventSources).toHaveLength(1));
    cloning = false;
    emit(eventSources[0]!, "data_changed", {});
    await vi.waitFor(() => expect(stores.diff.getDiff()?.files).toEqual([]));
    expect(stores.diff.getDiffError()).toBeNull();
  });

  it("retries a commit list that hit the repository download after the diff has loaded", async () => {
    let downloading = true;
    const api = createMockApiFetch([
      ({ method, url }) => {
        if (method !== "GET") return undefined;
        if (/\/pulls\/github\/acme\/widgets\/42\/(diff|files)$/.test(url.pathname))
          return Response.json({ stale: false, whitespace_only_count: 0, files: [] });
        if (!url.pathname.endsWith("/pulls/github/acme/widgets/42/commits")) return undefined;
        return downloading
          ? Response.json({ code: "notFound", details: { reason: "repositoryDownloading" } }, { status: 404 })
          : Response.json({ commits: [{ sha: "abc123" }] });
      },
    ]);
    vi.stubGlobal("fetch", api.fetch);
    const { stores } = createAppStores({ runtime, getPage: () => "pulls" });
    stores.diff.loadDiff("acme", "widgets", 42, {
      owner: "acme",
      name: "widgets",
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widgets",
    });
    stores.diff.loadCommits();
    await vi.waitFor(() => expect(stores.diff.getCommitsError()).toBe("Repository is still downloading"));
    await vi.waitFor(() => expect(stores.diff.getDiff()?.files).toEqual([]));
    expect(stores.diff.getDiffError()).toBeNull();
    runtime.runCommand(stores.events.streamEffect, {
      operation: "test commit retry events",
      safeContext: {},
      onFailure: () => {},
    });
    await vi.waitFor(() => expect(eventSources).toHaveLength(1));
    downloading = false;
    emit(eventSources[0]!, "data_changed", {});
    await vi.waitFor(() => expect(stores.diff.getCommits()?.map((commit) => commit.sha)).toEqual(["abc123"]));
  });

  it.each(["issues", "activity", "focus", "workspaces"])(
    "refreshes an open issue after data_changed on %s without waiting for the detail poll",
    async (page) => {
      const initialResponse = await createMockApiFetch().fetch("/api/v1/issues/github/acme/widgets/7");
      let updatedDetail: IssueDetail = await initialResponse.json();
      updatedDetail.repo.platform_repo_id = 1018;
      const api = createMockApiFetch([
        ({ method, url }) =>
          method === "GET" && url.pathname === "/api/v1/activity/authors"
            ? Response.json({ authors: [], use_workspace_activity_for_recency: false })
            : undefined,
        ({ method, url }) =>
          method === "GET" && url.pathname === "/api/v1/activity"
            ? Response.json({
                items: [],
                item_activity: [],
                workspace_activity: [],
                capped: false,
                item_activity_capped: false,
                event_cursor: "",
                use_workspace_activity_for_recency: false,
              })
            : undefined,
        ({ method, url }) =>
          method === "GET" && url.pathname.endsWith("/issues/github/acme/widgets/7") && updatedDetail
            ? Response.json(updatedDetail)
            : undefined,
      ]);
      vi.stubGlobal("fetch", api.fetch);
      const { stores } = createAppStores({ runtime, getPage: () => page });
      const ref = { provider: "github", platformHost: "github.com", repoPath: "acme/widgets" };
      stores.issues.loadIssueDetail("acme", "widgets", 7, { ...ref, sync: false });
      await vi.waitFor(() => expect(stores.issues.getIssueDetail()?.issue.Number).toBe(7));
      stores.issues.startIssueDetailPolling("acme", "widgets", 7, ref);
      runtime.runCommand(stores.events.streamEffect, {
        operation: "test provider events",
        safeContext: {},
        onFailure: () => {},
      });
      await vi.waitFor(() => expect(eventSources).toHaveLength(1));
      const original = stores.issues.getIssueDetail()!;
      updatedDetail = {
        ...original,
        issue: { ...original.issue, Body: "Updated upstream body" },
        events: [
          {
            ID: 1,
            IssueID: original.issue.ID,
            EventType: "issue_comment",
            Author: "user-a",
            Body: "New upstream comment",
            CreatedAt: "2026-09-17T10:00:00Z",
            DedupeKey: "comment:1",
            DirectURL: "",
            MetadataJSON: "{}",
            PlatformExternalID: "1",
            PlatformID: 1,
            Summary: "",
            ThreadID: null,
          },
        ],
      };

      emit(eventSources[0]!, "data_changed", {});

      await vi.waitFor(() =>
        expect(stores.issues.getIssueDetail()).toMatchObject({
          issue: { Body: "Updated upstream body" },
          events: [{ Body: "New upstream comment" }],
        }),
      );

      stores.issues.setLocalIssueBody("github", "github.com", "acme", "widgets", 7, "Draft still being edited");
      updatedDetail = { ...updatedDetail, events: [{ ...updatedDetail.events[0]!, Body: "Edited upstream comment" }] };
      // A second hint inside the coalescing interval refreshes once it elapses.
      vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
      emit(eventSources[0]!, "data_changed", {});
      await vi.waitFor(() => expect(vi.getTimerCount()).toBeGreaterThan(0));
      await vi.advanceTimersByTimeAsync(5_000);

      await vi.waitFor(() =>
        expect(stores.issues.getIssueDetail()).toMatchObject({
          issue: { Body: "Draft still being edited" },
          events: [{ Body: "Edited upstream comment" }],
        }),
      );
      expect(
        api.requests.filter(
          ({ method, url }) =>
            method !== "GET" && !(method === "POST" && url.pathname === "/api/v1/repos/untracked-opens"),
        ),
      ).toEqual([]);
    },
  );

  it("builds the provider store graph directly from the application runtime", () => {
    const composition = createAppStores({
      runtime,
      getPage: () => "pulls",
      hostState: {
        getGlobalRepo: () => "github/github.com/acme/widgets",
        getGroupByRepo: () => false,
      },
    });

    expect(composition.stores.pulls.getPulls()).toEqual([]);
    expect(composition.stores.issues.getIssues()).toEqual([]);
    expect(composition.stores.activity.getActivityItems()).toEqual([]);
    expect(composition.stores.grouping.getGroupByRepo()).toBe(true);
    expect(
      composition.stores.workflowActions.getRuns({
        repositoryKey: repositoryIdKey(1001)!,
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "widgets",
        repoPath: "acme/widgets",
      }),
    ).toEqual([]);
  });

  it("does not read a hidden Activity feed on data_changed", async () => {
    const api = createMockApiFetch();
    vi.stubGlobal("fetch", api.fetch);
    let page = "activity";
    const { stores } = createAppStores({ runtime, getPage: () => page });
    const reads = (path: string) => api.requests.filter(({ url }) => url.pathname === path).length;
    stores.activity.initializeFromMount();
    stores.activity.ensureActivityLoaded();
    await vi.waitFor(() => expect(reads("/api/v1/activity")).toBe(1));

    page = "pulls";
    runtime.runCommand(stores.events.streamEffect, {
      operation: "test hidden activity events",
      safeContext: {},
      onFailure: () => {},
    });
    await vi.waitFor(() => expect(eventSources).toHaveLength(1));
    emit(eventSources[0]!, "data_changed", {});
    await vi.waitFor(() => expect(reads("/api/v1/pulls")).toBe(1));
    expect(reads("/api/v1/activity")).toBe(1);
  });

  it("reconciles the visible list without populating hidden views or the search cache after reconnect", async () => {
    const api = createMockApiFetch();
    vi.stubGlobal("fetch", api.fetch);
    const { stores } = createAppStores({ runtime, getPage: () => "pulls" });
    runtime.runCommand(stores.events.streamEffect, {
      operation: "test provider reconnect",
      safeContext: {},
      onFailure: () => {},
    });
    await vi.waitFor(() => expect(eventSources).toHaveLength(1));
    emit(eventSources[0]!, "reconnect.stale", { hub_connected: true });
    await vi.waitFor(() => expect(api.requests.some(({ url }) => url.pathname === "/api/v1/pulls")).toBe(true));
    await vi.waitFor(() => expect(stores.sync.getProviderAvailable()).toBe(true));
    expect(stores.issues.getIssues()).toEqual([]);
    expect(stores.workspaceItemSearch.search("").issues).toEqual([]);
    expect(api.requests.some(({ url }) => url.pathname === "/api/v1/issues")).toBe(false);
    expect(api.requests.some(({ url }) => url.pathname === "/api/v1/activity")).toBe(false);
  });

  it.each([
    ["reconnect.stale", { hub_connected: true }],
    ["hub_connection_changed", { connected: true }],
  ])("keeps a connected hub available while %s reconciles the visible list", async (event, payload) => {
    const api = createMockApiFetch();
    let releasePulls = (): void => {};
    const pullsReleased = new Promise<void>((resolve) => {
      releasePulls = resolve;
    });
    let pullsRequested = false;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(input instanceof Request ? input.url : String(input), "http://localhost");
      if (url.pathname === "/api/v1/pulls") {
        pullsRequested = true;
        await pullsReleased;
      }
      return api.fetch(input, init);
    });
    const { stores } = createAppStores({ runtime, getPage: () => "pulls" });
    runtime.runCommand(stores.events.streamEffect, {
      operation: "test provider reconnect",
      safeContext: {},
      onFailure: () => {},
    });
    await vi.waitFor(() => expect(eventSources).toHaveLength(1));
    expect(stores.sync.getProviderAvailable()).toBe(true);

    emit(eventSources[0]!, event, payload);

    await vi.waitFor(() => expect(pullsRequested).toBe(true));
    expect(stores.sync.getProviderAvailable()).toBe(true);
    releasePulls();
    await vi.waitFor(() => expect(stores.pulls.getPulls().length).toBeGreaterThan(0));
    expect(stores.sync.getProviderAvailable()).toBe(true);
  });

  it("keeps provider data unavailable when reconnect reconciliation fails", async () => {
    const failures: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation(
        async () =>
          new Response(
            JSON.stringify({
              type: "about:blank",
              title: "Not Found",
              status: 404,
              detail: "provider snapshot unavailable",
              code: "notFound",
            }),
            { status: 404, headers: { "content-type": "application/problem+json" } },
          ),
      ),
    );
    const composition = createAppStores({
      runtime,
      getPage: () => "pulls",
      onError: (message) => failures.push(message),
    });
    runtime.runCommand(composition.stores.events.streamEffect, {
      operation: "test provider events",
      safeContext: {},
      onFailure: () => {},
    });
    await vi.waitFor(() => expect(eventSources).toHaveLength(1));
    emit(eventSources[0]!, "hub_connection_changed", { connected: false });
    await vi.waitFor(() => expect(composition.stores.sync.getProviderAvailable()).toBe(false));

    emit(eventSources[0]!, "hub_connection_changed", { connected: true });

    await vi.waitFor(() => expect(failures).toHaveLength(1));
    expect(composition.stores.sync.getProviderAvailable()).toBe(false);
  });

  it("restores provider availability when the hub probe succeeds after a projection failure", async () => {
    const failures: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: RequestInfo | URL) => {
        const url = input instanceof Request ? input.url : String(input);
        if (url.endsWith("/api/v1/sync/status")) {
          return Promise.resolve(
            new Response(JSON.stringify({ running: false, last_run_at: "", last_error: "" }), {
              status: 200,
              headers: { "content-type": "application/json" },
            }),
          );
        }
        return Promise.resolve(
          new Response(
            JSON.stringify({
              type: "about:blank",
              title: "Not Found",
              status: 404,
              detail: "provider projection unavailable",
              code: "notFound",
            }),
            { status: 404, headers: { "content-type": "application/problem+json" } },
          ),
        );
      }),
    );
    const composition = createAppStores({
      runtime,
      getPage: () => "pulls",
      onError: (message) => failures.push(message),
    });
    runtime.runCommand(composition.stores.events.streamEffect, {
      operation: "test provider events",
      safeContext: {},
      onFailure: () => {},
    });
    await vi.waitFor(() => expect(eventSources).toHaveLength(1));

    emit(eventSources[0]!, "hub_connection_changed", { connected: true });

    await vi.waitFor(() => expect(failures).toHaveLength(1));
    expect(composition.stores.sync.getProviderAvailable()).toBe(true);
  });

  it("marks provider data unavailable when a live refresh cannot reach the hub", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation(
        async () =>
          new Response(
            JSON.stringify({
              type: "about:blank",
              title: "Hub unavailable",
              status: 503,
              detail: "provider data is unavailable because the federation hub cannot be reached",
              code: "hubUnavailable",
            }),
            { status: 503, headers: { "content-type": "application/problem+json" } },
          ),
      ),
    );
    const composition = createAppStores({ runtime, getPage: () => "pulls" });
    runtime.runCommand(composition.stores.events.streamEffect, {
      operation: "test provider events",
      safeContext: {},
      onFailure: () => {},
    });
    await vi.waitFor(() => expect(eventSources).toHaveLength(1));

    emit(eventSources[0]!, "data_changed", {});

    await vi.waitFor(() => expect(composition.stores.sync.getProviderAvailable()).toBe(false));
  });

  describe("after a read times out while the hub stream stays connected", () => {
    const hubUnavailable = () =>
      new Response(JSON.stringify({ title: "Hub unavailable", status: 503, code: "hubUnavailable" }), {
        status: 503,
        headers: { "content-type": "application/problem+json" },
      });

    function stubHub(hubAnswers: () => boolean) {
      const reads: string[] = [];
      const api = createMockApiFetch();
      vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = new URL(input instanceof Request ? input.url : String(input), window.location.href);
        reads.push(url.pathname);
        return hubAnswers() ? api.fetch(input, init) : hubUnavailable();
      });
      return reads;
    }

    async function raiseBannerFromTimedOutRead(composition: ReturnType<typeof createAppStores>) {
      runtime.runCommand(composition.stores.events.streamEffect, {
        operation: "test provider events",
        safeContext: {},
        onFailure: () => {},
      });
      await vi.waitFor(() => expect(eventSources).toHaveLength(1));
      emit(eventSources[0]!, "data_changed", {});
      await vi.waitFor(() => expect(composition.stores.sync.getProviderAvailable()).toBe(false));
    }

    it("refreshes the list and clears the banner once the sync status poll reaches the hub", async () => {
      let hubAnswers = false;
      const reads = stubHub(() => hubAnswers);
      const composition = createAppStores({ runtime, getPage: () => "pulls" });
      await raiseBannerFromTimedOutRead(composition);

      hubAnswers = true;
      const readsBeforePoll = reads.length;
      runtime.runCommand(composition.stores.sync.pollingEffect, {
        operation: "test sync polling",
        safeContext: {},
        onFailure: () => {},
      });

      await vi.waitFor(() => expect(composition.stores.sync.getProviderAvailable()).toBe(true));
      expect(reads.slice(readsBeforePoll)).toContain("/api/v1/pulls");
    });

    it("keeps the banner while the sync status poll still cannot reach the hub", async () => {
      const reads = stubHub(() => false);
      const composition = createAppStores({ runtime, getPage: () => "pulls" });
      await raiseBannerFromTimedOutRead(composition);

      const statusReadsBeforePoll = reads.filter((path) => path === "/api/v1/sync/status").length;
      runtime.runCommand(composition.stores.sync.pollingEffect, {
        operation: "test sync polling",
        safeContext: {},
        onFailure: () => {},
      });

      await vi.waitFor(() =>
        expect(reads.filter((path) => path === "/api/v1/sync/status").length).toBeGreaterThan(statusReadsBeforePoll),
      );
      await new Promise((resolve) => setTimeout(resolve, 100));
      expect(composition.stores.sync.getProviderAvailable()).toBe(false);
    });
  });

  it("keeps a data change successful when only the worklist summaries read fails", async () => {
    const failures: string[] = [];
    vi.stubGlobal(
      "fetch",
      createMockApiFetch([
        (request) =>
          request.url.pathname === "/api/v1/worklists"
            ? new Response(JSON.stringify({ title: "Not Found", status: 404, code: "notFound" }), {
                status: 404,
                headers: { "content-type": "application/problem+json" },
              })
            : null,
      ]).fetch,
    );
    const composition = createAppStores({
      runtime,
      getPage: () => "pulls",
      onError: (message) => failures.push(message),
    });
    runtime.runCommand(composition.stores.events.streamEffect, {
      operation: "test provider events",
      safeContext: {},
      onFailure: () => {},
    });
    await vi.waitFor(() => expect(eventSources).toHaveLength(1));

    emit(eventSources[0]!, "data_changed", {});

    await vi.waitFor(() => expect(composition.stores.worklists.getSummariesError()).not.toBeNull());
    await new Promise((resolve) => setTimeout(resolve, 200));
    expect(failures).toEqual([]);
  });

  it("raises the hub banner when opening a worklist cannot reach the hub", async () => {
    vi.stubGlobal(
      "fetch",
      createMockApiFetch([
        (request) =>
          request.url.pathname === "/api/v1/worklists/7"
            ? new Response(JSON.stringify({ title: "Hub unavailable", status: 503, code: "hubUnavailable" }), {
                status: 503,
                headers: { "content-type": "application/problem+json" },
              })
            : null,
      ]).fetch,
    );
    const composition = createAppStores({ runtime, getPage: () => "worklists" });

    await runtime.runCommand(composition.stores.worklists.openEffect(7), {
      operation: "test open worklist",
      safeContext: {},
      onFailure: () => {},
    }).exit;

    expect(composition.stores.sync.getProviderAvailable()).toBe(false);
    expect(composition.stores.worklists.getDetailError()?.kind).toBe("failed");
  });

  it("composes active and excluded pinned filters with typed search across pulls, issues, activity, and activity thread reads", async () => {
    localStorage.clear();
    const repo = {
      provider: "github",
      platform_host: "github.com",
      platform_repo_id: 1001,
      owner: "acme",
      name: "widgets",
      repo_path: "acme/widgets",
    };
    const subject = {
      activity_at: new Date().toISOString(),
      item_number: 42,
      item_state: "open",
      item_title: "Example pull request",
      item_type: "pr",
      repo,
      repo_owner: "acme",
      repo_name: "widgets",
    };
    const api = createMockApiFetch([
      ({ url }) => {
        if (url.pathname === "/api/v1/activity") {
          return Response.json({
            items: [],
            item_activity: [subject],
            workspace_activity: [],
            capped: false,
            event_cursor: "cursor-1",
          });
        }
        if (url.pathname === "/api/v1/activity/thread-events") {
          return Response.json({ items: [], next_cursor: "" });
        }
        return undefined;
      },
    ]);
    vi.stubGlobal("fetch", api.fetch);
    const { stores } = createAppStores({ runtime, getPage: () => "pulls" });
    const pinnedFilters = stores.pinnedFilters;
    if (!pinnedFilters) throw new Error("expected pinnedFilters store");
    stores.settings.setPinnedFilters([{ query: "@acme" }, { query: "!@dependabot[bot]" }], true);

    const lastParam = (pathname: string, param: string) =>
      api.requests
        .filter(({ url }) => url.pathname === pathname)
        .at(-1)
        ?.url.searchParams.get(param);

    stores.pulls.setSearchQuery("sqlite");
    stores.issues.setIssueSearchQuery("crash");
    stores.activity.setActivitySearch("review");

    // Activate include + exclude pins on pulls, include on issues, exclude on activity.
    pinnedFilters.setState("pulls", "@acme", "require");
    pinnedFilters.setState("pulls", "!@dependabot[bot]", "require");
    pinnedFilters.setState("issues", "@acme", "exclude");
    pinnedFilters.setState("activity", "@acme", "exclude");

    stores.activity.setViewMode("threaded");
    stores.activity.collapseAllThreads();
    stores.pulls.loadPulls();
    stores.issues.loadIssues();
    stores.activity.loadActivity();
    await vi.waitFor(() => {
      expect(lastParam("/api/v1/pulls", "q")).toBe("@acme !@dependabot[bot] sqlite");
      expect(lastParam("/api/v1/issues", "q")).toBe("!@acme crash");
      expect(lastParam("/api/v1/activity", "search")).toBe("!@acme review");
    });

    // Activity thread reads also carry the composed pinned + typed search.
    const threadKey = "github|github.com|id|1001:pr:42";
    stores.activity.toggleThreadItem(threadKey);
    await vi.waitFor(() => expect(lastParam("/api/v1/activity/thread-events", "search")).toBe("!@acme review"));

    // Deactivating pins restores typed-only search across every list and thread request.
    pinnedFilters.setState("pulls", "@acme", undefined);
    pinnedFilters.setState("pulls", "!@dependabot[bot]", undefined);
    pinnedFilters.setState("issues", "@acme", undefined);
    pinnedFilters.setState("activity", "@acme", undefined);

    stores.pulls.loadPulls();
    stores.issues.loadIssues();
    stores.activity.loadActivity();
    await vi.waitFor(() => {
      expect(lastParam("/api/v1/pulls", "q")).toBe("sqlite");
      expect(lastParam("/api/v1/issues", "q")).toBe("crash");
      expect(lastParam("/api/v1/activity", "search")).toBe("review");
      expect(lastParam("/api/v1/activity/thread-events", "search")).toBe("review");
    });
    localStorage.clear();
  });
});
