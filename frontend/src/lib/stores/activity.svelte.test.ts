import { Effect } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { GeneratedClient } from "../api/generated-api.js";
import { GeneratedProblemResponse, InvalidGeneratedErrorResponse } from "../api/runtime.js";
import type { OwnedAppRuntime } from "../app/runtime.js";
import type { ActivityItem, ActivitySettings, ActivitySubject, WorkspaceActivitySubject } from "../api/types.js";
import { makeTestAppRuntime } from "../testing/effect-layers.js";
import { itemAt } from "../testing/arrays.js";
import { makeGeneratedClient } from "../testing/generated-client.js";
import type { RouteMethod, RouteMockClient } from "../testing/test/route-mock-client.js";
import {
  buildActivityItemTypeFilter,
  buildActivityFilterTypes,
  createActivityStore as createRuntimeActivityStore,
  type ActivityStoreOptions,
  DEFAULT_ACTIVITY_ITEM_TYPES,
  DEFAULT_EVENT_TYPES,
  isActivityItemTypeEnabled,
  notificationDbId,
} from "./activity.svelte.js";
import type { Snippet } from "svelte";
import { activityFilterMenu, activitySubjectVisible } from "../components/activityFilters.js";
import { dismissFlash, getFlash, getFlashes } from "./flash.svelte.js";
import type { GroupingStore } from "./grouping.svelte.js";
import type { IssuesStore } from "./issues.svelte.js";
import { involvesMeFilterStorageKey } from "./involves-me-filter.js";
import { unassignedFilterStorageKey } from "./unassigned-filter.js";

let runtime: OwnedAppRuntime | undefined;

const fakeClient = {
  GET: async () => ({
    data: { items: [], capped: false },
    error: null,
  }),
} as unknown as GeneratedClient;

type TestActivityStoreOptions = Omit<ActivityStoreOptions, "runtime"> & {
  readonly client: GeneratedClient | RouteMockClient;
};

function createActivityStore(options: TestActivityStoreOptions) {
  const { client, ...storeOptions } = options;
  runtime = makeTestAppRuntime(client);
  return createRuntimeActivityStore({ ...storeOptions, runtime });
}

function settings(collapse: boolean, useWorkspaceActivityForRecency = false): ActivitySettings {
  return {
    view_mode: "threaded",
    time_range: "7d",
    hide_closed: false,
    hide_bots: false,
    hide_drafts: false,
    hide_merge_queued: false,
    collapse_threads: collapse,
    item_types: ["pr", "issue"],
    event_types: ["comment", "review", "commit", "force_push"],
    hide_notifications: false,
    hide_default_branch: false,
    roll_up_commits: false,
    default_branch_retention_days: 90,
    default_branch_max_commits: 5000,
    use_workspace_activity_for_recency: useWorkspaceActivityForRecency,
  };
}

function makeStore() {
  return createActivityStore({ client: fakeClient });
}

describe("Activity load failures", () => {
  it.each([
    [
      "a problem response",
      new GeneratedProblemResponse(
        { status: 500, title: "Internal Server Error", detail: "database is locked" } as never,
        new Response(null, { status: 500 }),
      ),
      500,
      "database is locked",
    ],
    [
      "a plain-text error",
      new InvalidGeneratedErrorResponse("upstream database failed", 502),
      502,
      "upstream database failed",
    ],
    ["a JSON error", new InvalidGeneratedErrorResponse({ error: "denied" }, 403), 403, '{"error":"denied"}'],
    ["an empty error", new InvalidGeneratedErrorResponse(undefined, 502), 502, undefined],
    ["no answer", new TypeError("Failed to fetch"), undefined, "Could not reach Kenn Forge"],
  ])("reports the code and server text for %s", async (_name, rejection, code, serverText) => {
    const store = createActivityStore({
      client: makeGeneratedClient({
        ActivityService: { listActivity: () => Promise.reject(rejection) },
      }),
    });

    store.loadActivity();

    await vi.waitFor(() => expect(store.getActivityLoadError()).not.toBeNull(), { timeout: 5000 });
    expect(store.getActivityLoadError()).toMatchObject({ unreachable: code === undefined });
    expect(store.getActivityLoadError()?.code).toBe(code);
    expect(store.getActivityLoadError()?.serverText).toBe(serverText);
  });
});

describe("configured Activity filters", () => {
  const defaults = () => ({
    ...settings(false),
    item_types: ["issue"],
    event_types: ["comment"],
    hide_notifications: true,
    hide_default_branch: true,
    roll_up_commits: true,
    hide_drafts: true,
    hide_merge_queued: false,
  });

  it.each([false, true])("uses configured filters on opening Activity (late settings: %s)", (late) => {
    const store = makeStore();
    if (!late) store.hydrateDefaults(defaults());
    store.initializeFromMount();
    if (late) store.hydrateDefaults(defaults());
    expect([...store.getEnabledItemTypes()]).toEqual(["issue"]);
    expect([...store.getEnabledEvents()]).toEqual(["comment"]);
    expect(store.getActivityFilterTypes()).toEqual(["new_issue", "comment"]);
    expect(store.getShowNotifications()).toBe(false);
    expect(store.getHideDefaultBranchActivity()).toBe(true);
    expect(store.getRollUpCommits()).toBe(true);
    expect(store.getHideDrafts()).toBe(true);
    store.syncToURL();
    expect(window.location.search).toBe("");
  });

  it.each([false, true])("keeps explicit all/on/off URL overrides (late settings: %s)", (late) => {
    window.history.replaceState(
      null,
      "",
      "/?item_types=pr,issue&event_types=comment,review,commit,force_push&notif=1&hide_branch=0&rollup_commits=0",
    );
    const store = makeStore();
    if (!late) store.hydrateDefaults(defaults());
    store.initializeFromMount();
    if (late) store.hydrateDefaults(defaults());
    store.syncToURL();
    store.hydrateDefaults(defaults());
    expect([...store.getEnabledItemTypes()]).toEqual(["pr", "issue"]);
    expect([...store.getEnabledEvents()]).toEqual(["comment", "review", "commit", "force_push"]);
    expect(store.getShowNotifications()).toBe(true);
    expect(store.getHideDefaultBranchActivity()).toBe(false);
    expect(store.getRollUpCommits()).toBe(false);
  });

  it("preserves choices made before settings arrive", () => {
    const store = makeStore();
    store.initializeFromMount();
    store.setEnabledItemTypes(new Set(["pr", "issue"]));
    store.setEnabledEvents(new Set(["comment", "review", "commit", "force_push"]));
    store.setShowNotifications(true);
    store.setHideDefaultBranchActivity(false);
    store.setRollUpCommits(false);
    store.setHideDrafts(false);
    store.syncToURL();
    store.hydrateDefaults(defaults());
    expect([...store.getEnabledItemTypes()]).toEqual(["pr", "issue"]);
    expect([...store.getEnabledEvents()]).toEqual(["comment", "review", "commit", "force_push"]);
    expect(store.getShowNotifications()).toBe(true);
    expect(store.getHideDefaultBranchActivity()).toBe(false);
    expect(store.getRollUpCommits()).toBe(false);
    expect(store.getHideDrafts()).toBe(false);
  });

  it("keeps a required Bots choice when settings with Hide bots reload", () => {
    const store = makeStore();
    store.hydrateDefaults({ ...defaults(), hide_bots: true });
    store.initializeFromMount();
    expect(store.getBots()).toBe("exclude");
    store.setBots("require");
    store.hydrateDefaults({ ...defaults(), hide_bots: true });
    expect(store.getBots()).toBe("require");
  });

  it("preserves the session draft choice when settings reload", () => {
    const store = makeStore();
    store.hydrateDefaults(defaults());
    store.initializeFromMount();
    store.setHideDrafts(false);
    store.hydrateDefaults(defaults());
    expect(store.getHideDrafts()).toBe(false);
  });

  it("keeps a legacy all-items bookmark while settings are loading", () => {
    window.history.replaceState(null, "", "/?types=new_pr,new_issue,comment,review,commit,force_push");
    const store = makeStore();
    store.initializeFromMount();
    store.hydrateDefaults(defaults());
    expect([...store.getEnabledItemTypes()]).toEqual(["pr", "issue"]);
    expect([...store.getEnabledEvents()]).toEqual(["comment", "review", "commit", "force_push"]);
  });

  it("honors empty selections and restores defaults when overrides are removed", () => {
    const store = makeStore();
    store.hydrateDefaults({ ...defaults(), item_types: [], event_types: [] });
    store.initializeFromMount();
    expect(store.getActivityFilterTypes()).toEqual(["none"]);
    store.setEnabledItemTypes(new Set(["pr"]));
    store.setEnabledEvents(new Set(["review"]));
    store.syncToURL();
    window.history.replaceState(null, "", "/");
    store.syncFromURL();
    expect(store.getActivityFilterTypes()).toEqual(["none"]);
  });
});

function workspaceActivity(itemNumber: number): WorkspaceActivitySubject {
  return {
    activity_at: `2026-08-09T12:00:0${itemNumber}Z`,
    item_number: itemNumber,
    item_state: "open",
    item_title: `PR ${itemNumber}`,
    item_type: "pr",
    item_url: `https://github.com/acme/widgets/pull/${itemNumber}`,
    platform_host: "github.com",
    repo: {
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      name: "widgets",
      repo_path: "acme/widgets",
    },
    repo_name: "widgets",
    repo_owner: "acme",
    workspace: { id: `workspace-${itemNumber}`, status: "ready" },
  };
}

function itemActivity(itemNumber: number): ActivitySubject {
  return {
    event_ledger_revision: "",
    activity_at: `2026-08-09T12:00:0${itemNumber}Z`,
    item_number: itemNumber,
    item_state: "open",
    item_title: `PR ${itemNumber}`,
    item_type: "pr",
    item_url: `https://github.com/acme/widgets/pull/${itemNumber}`,
    platform_host: "github.com",
    repo: {
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      name: "widgets",
      repo_path: "acme/widgets",
    },
    repo_name: "widgets",
    repo_owner: "acme",
  };
}

beforeEach(() => {
  runtime = undefined;
  localStorage.clear();
  window.history.replaceState(null, "", "/");
});

afterEach(async () => {
  for (const item of getFlashes()) dismissFlash(item.id);
  if (runtime !== undefined) await Effect.runPromise(runtime.disposeEffect);
  vi.useRealTimers();
});

describe("activity subject paging", () => {
  const repo = {
    provider: "github",
    platform_host: "github.com",
    platform_repo_id: 1007,
    repo_path: "acme/widgets",
    owner: "acme",
    name: "widgets",
  };
  const threadEvent = (id: string, item_number: number, activity_type = "comment") =>
    ({ ...notificationItem(id, "read"), activity_type, item_number, repo }) as ActivityItem;
  const reconcile = (store: ReturnType<typeof createActivityStore>, operation: string) =>
    runtime!.runCommand(store.reconcileActivityEffect(), { operation, safeContext: {}, onFailure: () => {} });
  const subjectPage = (numbers: number[], next = "", data: Record<string, unknown> = {}) => ({
    data: {
      items: [],
      capped: false,
      item_activity: numbers.map((number) => ({ ...itemActivity(number), repo })),
      item_activity_capped: next !== "",
      next_subject_cursor: next,
      ...data,
    },
    error: null,
  });
  it.each(["a parent refresh omits its thread", "its thread reloads"])(
    "keeps a notification marked read when %s during expansion",
    async (scenario) => {
      const reloadThread = scenario === "its thread reloads";
      const pending = Promise.withResolvers<unknown>();
      const notification = { ...notificationItem("ntf:42", "unread"), item_number: 2, repo };
      const post = vi.fn(async () => ({ data: { queued: [42], succeeded: [], failed: [] }, error: null }));
      const get = vi.fn(async (path: string, options?: { params?: { query?: Record<string, unknown> } }) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        if (path === "/activity/thread-events") {
          return {
            data: { items: [{ ...notification, item_state: "read", body_preview: "reloaded" }], capped: false },
            error: null,
          };
        }
        const query = options?.params?.query;
        if (query?.projection === "events") {
          if (query.before === "page-2") return pending.promise;
          return {
            data: { items: [notification], capped: true, event_cursor: "snapshot", next_cursor: "page-2" },
            error: null,
          };
        }
        return subjectPage(reloadThread ? [2] : [1], "older", { event_cursor: "snapshot" });
      });
      const store = createActivityStore({ client: { GET: get, POST: post } as unknown as GeneratedClient });
      store.hydrateDefaults(settings(true));
      store.loadActivity();
      await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
      store.expandAllThreads();
      await vi.waitFor(() => expect(store.getActivityItems()[0]?.item_state).toBe("unread"));

      store.markNotificationSeen(store.getActivityItems()[0]!);
      await vi.waitFor(() => expect(post).toHaveBeenCalledOnce());
      if (reloadThread) {
        const key = "github|github.com|id|1007:pr:2";
        store.toggleThreadItem(key);
        store.toggleThreadItem(key);
        await vi.waitFor(() => expect(store.getActivityItems()[0]?.body_preview).toBe("reloaded"));
      } else {
        await reconcile(store, "refresh capped parents during expansion").exit;
      }
      expect(store.getActivityItems()[0]?.item_state).toBe("read");
      expect(store.isActivityLoading()).toBe(true);

      pending.resolve({ data: { items: [], capped: false, event_cursor: "snapshot" }, error: null });
      await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
      expect(store.getActivityItems()[0]?.item_state).toBe("read");
    },
  );

  it("clears off-page discussion when a filtered refresh has no events", async () => {
    const pending = Promise.withResolvers<unknown>();
    const commit = threadEvent("commit:2", 2, "commit");
    let bulkReads = 0;
    let snapshotReads = 0;
    const client = {
      GET: vi.fn(async (path: string, options?: { params?: { query?: { projection?: string } } }) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        if (options?.params?.query?.projection === "events") {
          bulkReads++;
          return pending.promise;
        }
        snapshotReads++;
        return {
          data: {
            items: snapshotReads === 1 ? [commit] : [],
            capped: false,
            event_cursor: snapshotReads === 1 ? "old" : "",
            item_activity: [
              {
                ...itemActivity(1),
                repo,
                activity_at: snapshotReads === 1 ? "2026-08-09T12:00:01Z" : "2026-08-09T12:01:01Z",
              },
            ],
            item_activity_capped: true,
            next_subject_cursor: "older",
          },
          error: null,
        };
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(false));
    store.setUnassigned("require");
    store.setEnabledEvents(new Set(["commit"]));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual([commit.id]));
    store.expandAllThreads();
    await vi.waitFor(() => expect(bulkReads).toBe(1));
    await reconcile(store, "refresh without matching commits").exit;
    const afterRefresh = store.getActivityItems().map((item) => item.id);
    expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1]);
    pending.resolve({ data: { items: [commit], capped: false }, error: null });
    await new Promise<void>((resolve) => setTimeout(resolve, 0));
    expect(afterRefresh).toEqual([]);
    expect(store.getActivityItems()).toEqual([]);
    expect(snapshotReads).toBe(2);
  });
  it("keeps an unchanged filtered discussion load through refreshes", async () => {
    const pending = Promise.withResolvers<unknown>();
    const event = threadEvent("comment:2", 2);
    let bulkReads = 0;
    const client = {
      GET: vi.fn(async (path: string, options?: { params?: { query?: { projection?: string } } }) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        if (options?.params?.query?.projection === "events") {
          bulkReads++;
          return pending.promise;
        }
        return subjectPage([1], "older", { event_cursor: "snapshot" });
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(false));
    store.setActivitySearch("needle");
    store.loadActivity();
    await vi.waitFor(() => expect(store.canLoadOlderItems()).toBe(true));
    store.expandAllThreads();
    await vi.waitFor(() => expect(bulkReads).toBe(1));
    await reconcile(store, "refresh").exit;
    await reconcile(store, "refresh again").exit;
    expect(store.isActivityLoading()).toBe(true);
    pending.resolve({ data: { items: [event], capped: false }, error: null });
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual([event.id]));
    expect(bulkReads).toBe(1);
  });

  it("loads the subject after the first 5000", async () => {
    const get = vi.fn(async (path: string, options?: { params?: { query?: { subject_before?: string } } }) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      return options?.params?.query?.subject_before === "older"
        ? subjectPage([5001], "")
        : subjectPage(
            Array.from({ length: 5000 }, (_, i) => i + 1),
            "older",
          );
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(false));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toHaveLength(5000));
    store.loadOlderItems();
    await vi.waitFor(() => expect(store.getItemActivity()).toHaveLength(5001));
    expect(store.getItemActivity().at(-1)?.item_number).toBe(5001);
    expect(store.canLoadOlderItems()).toBe(false);
  });

  it("refreshes cached event labels when an older parent arrives", async () => {
    const label = { name: "bug", color: "d73a4a", is_default: false };
    const event = { ...threadEvent("comment:2", 2), labels: [label] };
    const client = {
      GET: vi.fn(async (path: string, options?: { params?: { query?: { subject_before?: string } } }) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        const older = Boolean(options?.params?.query?.subject_before);
        return subjectPage([older ? 2 : 1], older ? "" : "older", { items: older ? [] : [event] });
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(false));
    store.cycleLabelFilter("bug");
    store.loadActivity();
    await vi.waitFor(() => expect(store.canLoadOlderItems()).toBe(true));
    expect(store.getActivityItems().find((item) => item.id === event.id)?.labels).toEqual([label]);
    store.loadOlderItems();
    await vi.waitFor(() => expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 2]));
    expect(store.getActivityItems().find((item) => item.id === event.id)?.labels).toBeUndefined();
  });
  it.each([false, true])("keeps an older page through a poll (capped: %s)", async (capped) => {
    vi.useFakeTimers();
    const page = Promise.withResolvers<unknown>();
    let pageRequested = false;
    let polls = 0;
    let pageReads = 0;
    let snapshots = 0;
    const client = {
      GET: vi.fn(
        async (
          path: string,
          options?: { params?: { query?: { after?: string; subject_before?: string; projection?: string } } },
        ) => {
          if (path === "/activity/authors") return { data: { authors: [] }, error: null };
          const query = options?.params?.query;
          if (query?.subject_before) {
            pageRequested = true;
            if (++pageReads > 1)
              return {
                data: { items: [], capped: false, item_activity: [{ ...itemActivity(2), repo }] },
                error: null,
              };
            return page.promise;
          }
          if (query?.after) {
            polls++;
            return { data: { items: [], capped: capped && polls === 1, event_cursor: "polled" }, error: null };
          }
          if (query?.projection === "events") return { data: { items: [], capped: false }, error: null };
          snapshots++;
          return subjectPage([1], "older", { event_cursor: snapshots === 1 ? "snapshot" : "polled" });
        },
      ),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(false));
    store.loadActivity();
    await vi.waitFor(() => expect(store.canLoadOlderItems()).toBe(true));
    store.loadOlderItems();
    await vi.waitFor(() => expect(pageRequested).toBe(true));
    store.startActivityPolling();
    await vi.waitFor(() => expect(store.getActivityEventCursor()).toBe("polled"));
    page.resolve(subjectPage([2]));
    await vi.waitFor(() => expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 2]));
    expect(store.isLoadingOlderItems()).toBe(false);
    await vi.advanceTimersByTimeAsync(15_000);
    expect(polls).toBe(2);
    expect(snapshots).toBe(capped ? 2 : 1);
    expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 2]);
  });
  it("refreshes edits and deletions through a page loaded during the refresh", async () => {
    vi.useFakeTimers();
    const pending = Promise.withResolvers<unknown>();
    let snapshots = 0;
    const client = {
      GET: vi.fn(
        async (
          path: string,
          options?: { params?: { query?: { projection?: string; after?: string; subject_before?: string } } },
        ) => {
          if (path === "/activity/authors") return { data: { authors: [] }, error: null };
          const query = options?.params?.query;
          if (query?.after) return { data: { items: [], capped: false, event_cursor: "snapshot" }, error: null };
          if (query?.subject_before) {
            const number = query.subject_before === "displaced" ? 3 : 2;
            return subjectPage([number], number === 2 ? "displaced" : "");
          }
          snapshots++;
          if (snapshots === 2) return pending.promise;
          return subjectPage([1, 4], "older", { event_cursor: "snapshot" });
        },
      ),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(false));
    store.loadActivity();
    await vi.waitFor(() => expect(store.canLoadOlderItems()).toBe(true));
    store.startActivityPolling();
    await vi.advanceTimersByTimeAsync(45_000);
    expect(snapshots).toBe(2);
    store.loadOlderItems();
    await vi.waitFor(() => expect(store.getItemActivity()).toHaveLength(3));
    pending.resolve({
      data: {
        items: [],
        capped: false,
        event_cursor: "snapshot",
        item_activity: [{ ...itemActivity(1), repo, item_title: "Updated title" }],
        item_activity_capped: true,
        next_subject_cursor: "fresh",
      },
      error: null,
    });
    await vi.waitFor(() => expect(store.getItemActivity()[0]?.item_title).toBe("Updated title"));
    expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 2]);
    store.loadOlderItems();
    await vi.waitFor(() => expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 2, 3]));
  });

  it.each(["success", "failure"])("settles an older page after Expand all on %s", async (outcome) => {
    const pendingPage = Promise.withResolvers<unknown>();
    const pendingBulk = Promise.withResolvers<unknown>();
    let pageReads = 0;
    let bulkRequested = false;
    const client = {
      GET: vi.fn(
        async (path: string, options?: { params?: { query?: { projection?: string; subject_before?: string } } }) => {
          if (path === "/activity/authors") return { data: { authors: [] }, error: null };
          if (options?.params?.query?.projection === "events") {
            bulkRequested = true;
            return pendingBulk.promise;
          }
          if (options?.params?.query?.subject_before) {
            pageReads++;
            if (pageReads === 1) return pendingPage.promise;
            return subjectPage([2]);
          }
          return subjectPage([1], "older", { event_cursor: "snapshot" });
        },
      ),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.canLoadOlderItems()).toBe(true));
    store.loadOlderItems();
    await vi.waitFor(() => expect(pageReads).toBe(1));
    store.expandAllThreads();
    await vi.waitFor(() => expect(bulkRequested).toBe(true));
    pendingPage.resolve(
      outcome === "success"
        ? subjectPage([2])
        : { error: { detail: "unavailable" }, response: new Response(null, { status: 422 }) },
    );
    await vi.waitFor(() => expect(store.isLoadingOlderItems()).toBe(false));
    expect(store.isActivityLoading()).toBe(true);
    pendingBulk.resolve({ data: { items: [], capped: false }, error: null });
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    store.loadOlderItems();
    await vi.waitFor(() => expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 2]));
  });

  it.each(["search", "assignment"])("refreshes off-page filtered discussion by %s", async (filter) => {
    const stale = threadEvent("comment:2", 2);
    const matching = { ...stale, id: "comment:3", item_number: 3 };
    const lastPage = Promise.withResolvers<unknown>();
    let bulkReads = 0;
    const client = {
      GET: vi.fn(async (path: string, options?: { params?: { query?: { projection?: string; before?: string } } }) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        const query = options?.params?.query;
        if (query?.projection === "events") {
          bulkReads++;
          if (bulkReads === 1) return { data: { items: [stale, matching], capped: false }, error: null };
          if (bulkReads === 2)
            return { error: { detail: "bulk unavailable" }, response: new Response(null, { status: 422 }) };
          if (!query.before) return { data: { items: [matching], capped: true, next_cursor: "last" }, error: null };
          return lastPage.promise;
        }
        return subjectPage([1], "older", { event_cursor: "snapshot" });
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(false));
    if (filter === "search") store.setActivitySearch("needle");
    else store.setUnassigned("require");
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toHaveLength(1));
    store.expandAllThreads();
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual([stale.id, matching.id]));
    await reconcile(store, "reconcile").exit;
    await vi.waitFor(() => expect(store.getActivityError()).toBe("bulk unavailable"));
    expect(store.getActivityItems().map((item) => item.id)).toEqual([stale.id, matching.id]);
    await reconcile(store, "recover").exit;
    await vi.waitFor(() => expect(bulkReads).toBe(4));
    expect(store.getActivityItems().map((item) => item.id)).toEqual([stale.id, matching.id]);
    lastPage.resolve({ data: { items: [], capped: false }, error: null });
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual([matching.id]));
    expect(bulkReads).toBe(4);
  });

  it("loads discussion for new expanded subjects when more subjects remain", async () => {
    const oldEvent = threadEvent("comment:old", 1);
    const newEvent = threadEvent("comment:new", 2);
    let snapshots = 0;
    let bulkReads = 0;
    const client = {
      GET: vi.fn(async (path: string, options?: { params?: { query?: { projection?: string } } }) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        if (options?.params?.query?.projection === "events") {
          bulkReads++;
          return { data: { items: bulkReads === 1 ? [oldEvent] : [oldEvent, newEvent], capped: false }, error: null };
        }
        snapshots++;
        return subjectPage(snapshots === 1 ? [1] : [1, 2], "older", { event_cursor: "snapshot" });
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(false));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toHaveLength(1));
    store.expandAllThreads();
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toContain(oldEvent.id));
    await reconcile(store, "reconcile").exit;
    expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 2]);
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toContain(newEvent.id));
  });

  it("removes cached expanded discussion when a parent no longer matches search", async () => {
    const oldEvent = threadEvent("comment:excluded", 2);
    let snapshots = 0;
    let bulkReads = 0;
    const client = {
      GET: vi.fn(async (path: string, options?: { params?: { query?: { projection?: string } } }) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        if (options?.params?.query?.projection === "events")
          return { data: { items: ++bulkReads === 1 ? [oldEvent] : [], capped: false }, error: null };
        snapshots++;
        return subjectPage(snapshots === 1 ? [1, 2] : [1], "older", { event_cursor: "snapshot" });
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(false));
    store.setActivitySearch("needle");
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toHaveLength(2));
    store.expandAllThreads();
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toContain(oldEvent.id));
    await reconcile(store, "reconcile").exit;
    expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1]);
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).not.toContain(oldEvent.id));
  });

  it.each([false, true])("loads new expanded threads only for collapsed projection: %s", async (collapsed) => {
    let threadReads = 0;
    const get = vi.fn((path: string, options?: { params?: { query?: { subject_before?: string } } }) => {
      if (path === "/activity/authors") return Promise.resolve({ data: { authors: [] }, error: null });
      if (path === "/activity/thread-events") {
        threadReads++;
        return Promise.resolve({ data: { items: [], capped: false }, error: null });
      }
      const page = Boolean(options?.params?.query?.subject_before);
      return Promise.resolve(subjectPage([page ? 8 : 7], page ? "" : "older"));
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(collapsed));
    store.loadActivity();
    await vi.waitFor(() => expect(store.canLoadOlderItems()).toBe(true));
    if (collapsed) store.toggleThreadItem("github|github.com|id|1007:pr:8");
    store.loadOlderItems();
    await vi.waitFor(() => expect(store.isLoadingOlderItems()).toBe(false));
    if (collapsed) await vi.waitFor(() => expect(threadReads).toBe(1));
    else expect(threadReads).toBe(0);
  });
  it.each([
    { pending: false, search: false },
    { pending: true, search: false },
    { pending: false, search: true },
  ])(
    "keeps expanded history through older pages and refresh (pending: $pending, search: $search)",
    async ({ pending, search }) => {
      const events = [1, 2, 3].map((number) => threadEvent(`comment:${number}`, number));
      const firstBulk = Promise.withResolvers<unknown>();
      let eventReads = 0;
      const client = {
        GET: vi.fn(
          async (
            path: string,
            options?: { params?: { query?: { projection?: string; before?: string; subject_before?: string } } },
          ) => {
            if (path === "/activity/authors") return { data: { authors: [] }, error: null };
            const query = options?.params?.query;
            if (query?.projection === "events") {
              eventReads++;
              if (!query.before && pending) return firstBulk.promise;
              return {
                data: {
                  items: query.before ? [events[2]] : [events[0], events[1]],
                  capped: true,
                  next_cursor: query.before ? "" : "events-2",
                },
                error: null,
              };
            }
            const number = query?.subject_before === "page-2" ? 2 : query?.subject_before === "page-3" ? 3 : 1;
            return subjectPage([number], `page-${number + 1}`, {
              items: query?.projection === "collapsed" ? [] : [events[0]],
              capped: true,
              event_cursor: "snapshot",
            });
          },
        ),
      } as unknown as GeneratedClient;
      const store = createActivityStore({ client });
      store.hydrateDefaults(settings(false));
      if (search) store.setActivitySearch("needle");
      store.loadActivity();
      await vi.waitFor(() => expect(eventReads).toBe(pending ? 1 : 2));
      if (!pending) await vi.waitFor(() => expect(store.getActivityItems()).toHaveLength(3));
      if (search) {
        await reconcile(store, "refresh before loading older subjects").exit;
        expect(store.getActivityItems().map((item) => item.id)).toEqual(events.map((item) => item.id));
      }
      store.loadOlderItems();
      await vi.waitFor(() => expect(store.getItemActivity()).toHaveLength(2));
      store.loadOlderItems();
      await vi.waitFor(() => expect(store.getItemActivity()).toHaveLength(3));
      if (pending)
        firstBulk.resolve({
          data: { items: [events[0], events[1]], capped: true, next_cursor: "events-2" },
          error: null,
        });
      await vi.waitFor(() =>
        expect(store.getActivityItems().map((item) => item.id)).toEqual(events.map((item) => item.id)),
      );
      expect(eventReads).toBe(search ? 4 : 2);
      await reconcile(store, "refresh activity").exit;
      expect(store.getActivityItems().map((item) => item.id)).toEqual(events.map((item) => item.id));
      await vi.waitFor(() => expect(eventReads).toBe(search ? 6 : 2));
    },
  );
  it("keeps the current page and permits retry when the next page fails", async () => {
    let fail = true;
    const pendingFailure = Promise.withResolvers<{ error: { detail: string }; response: Response }>();
    const client = {
      GET: vi.fn(async (path: string, options?: { params?: { query?: { subject_before?: string } } }) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        if (path !== "/activity") return { data: { items: [], capped: false }, error: null };
        if (options?.params?.query?.subject_before && fail) return pendingFailure.promise;
        const number = options?.params?.query?.subject_before ? 2 : 1;
        return subjectPage([number], number === 1 ? "older" : "");
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.setViewMode("threaded");
    store.loadActivity();
    await vi.waitFor(() => expect(store.canLoadOlderItems()).toBe(true));
    store.loadOlderItems();
    await vi.waitFor(() => expect(store.isLoadingOlderItems()).toBe(true));
    expect(store.getItemActivity().map((subject) => subject.item_number)).toEqual([1]);
    pendingFailure.resolve({ error: { detail: "unavailable" }, response: new Response(null, { status: 422 }) });
    await vi.waitFor(() => expect(store.getOlderItems().problem?.detail).toBe("unavailable"));
    expect(store.getActivityError()).toBeNull();
    expect(store.getItemActivity().map((subject) => subject.item_number)).toEqual([1]);
    expect(store.isLoadingOlderItems()).toBe(false);
    fail = false;
    store.getOlderItems().retry(store.loadOlderItems);
    await vi.waitFor(() => expect(store.getItemActivity().map((subject) => subject.item_number)).toEqual([1, 2]));
  });
  it("keeps a requested older page when reload overlaps it", async () => {
    let release: ((value: unknown) => void) | undefined;
    const deferred = new Promise((resolve) => {
      release = resolve;
    });
    let pageReads = 0;
    const client = {
      GET: vi.fn(async (path: string, options?: { params?: { query?: { subject_before?: string } } }) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        if (path !== "/activity") return { data: { items: [], capped: false }, error: null };
        if (options?.params?.query?.subject_before) {
          pageReads++;
          if (pageReads === 1) return deferred;
          return subjectPage([2]);
        }
        return subjectPage([1], "older");
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.setViewMode("threaded");
    store.loadActivity();
    await vi.waitFor(() => expect(store.canLoadOlderItems()).toBe(true));
    store.loadOlderItems();
    await vi.waitFor(() => expect(pageReads).toBe(1));
    store.loadActivity();
    release?.(subjectPage([2]));
    await vi.waitFor(() => expect(store.getItemActivity().map((subject) => subject.item_number)).toEqual([1, 2]));
  });
  it("fetches one subject page per click and deduplicates overlapping parents", async () => {
    const cursors: string[] = [];
    const client = {
      GET: vi.fn(async (path: string, options?: { params?: { query?: { subject_before?: string } } }) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        const cursor = options?.params?.query?.subject_before ?? "";
        cursors.push(cursor);
        const numbers = cursor === "" ? [1] : cursor === "page-2" ? [1, 2] : [2, 3];
        return subjectPage(numbers, cursor === "" ? "page-2" : cursor === "page-2" ? "page-3" : "");
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.canLoadOlderItems()).toBe(true));
    store.loadOlderItems();
    await vi.waitFor(() => expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 2]));
    store.loadOlderItems();
    await vi.waitFor(() => expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 2, 3]));
    expect(cursors).toEqual(["", "page-2", "page-3"]);
    expect(store.canLoadOlderItems()).toBe(false);
  });

  it("keeps a successful page after its refresh fails", async () => {
    const pendingPage = Promise.withResolvers<unknown>();
    let pageReads = 0;
    const client = {
      GET: vi.fn(async (path: string, options?: { params?: { query?: { subject_before?: string } } }) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        if (options?.params?.query?.subject_before) {
          pageReads++;
          if (pageReads === 1) return pendingPage.promise;
          return { error: { detail: "older refresh unavailable" }, response: new Response(null, { status: 422 }) };
        }
        return subjectPage([1], "older");
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.canLoadOlderItems()).toBe(true));
    store.loadOlderItems();
    await vi.waitFor(() => expect(pageReads).toBe(1));
    await reconcile(store, "refresh while page is pending").exit;
    expect(pageReads).toBe(2);
    expect(store.getActivityError()).toBe("older refresh unavailable");
    pendingPage.resolve({
      data: { items: [], capped: false, item_activity: [{ ...itemActivity(2), repo }] },
      error: null,
    });
    await vi.waitFor(() => expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 2]));
    expect(store.isLoadingOlderItems()).toBe(false);
    expect(store.getActivityError()).toBe("older refresh unavailable");
  });

  it("keeps depth when a page fails", async () => {
    const failedPage = Promise.withResolvers<unknown>();
    const refreshedPage = Promise.withResolvers<unknown>();
    let pageReads = 0;
    const client = {
      GET: vi.fn(async (path: string, options?: { params?: { query?: { subject_before?: string } } }) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        if (options?.params?.query?.subject_before) {
          pageReads++;
          if (pageReads === 1) return failedPage.promise;
          if (pageReads === 2) return refreshedPage.promise;
          return subjectPage([2]);
        }
        return subjectPage([1], "older");
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.canLoadOlderItems()).toBe(true));
    store.loadOlderItems();
    await vi.waitFor(() => expect(pageReads).toBe(1));
    const refresh = reconcile(store, "refresh");
    await vi.waitFor(() => expect(pageReads).toBe(2));
    failedPage.resolve({ error: { detail: "unavailable" }, response: new Response(null, { status: 422 }) });
    await vi.waitFor(() => expect(store.getOlderItems().problem?.detail).toBe("unavailable"));
    refreshedPage.resolve({
      data: { items: [], capped: false, item_activity: [{ ...itemActivity(2), repo }] },
      error: null,
    });
    await refresh.exit;
    expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 2]);
    await reconcile(store, "refresh again").exit;
    expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 2]);
  });

  it("ignores a superseded page", async () => {
    const pending = Promise.withResolvers<unknown>();
    let pageReads = 0;
    const client = {
      GET: vi.fn(async (path: string, options?: { params?: { query?: { subject_before?: string } } }) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        const cursor = options?.params?.query?.subject_before;
        if (cursor && ++pageReads === 1) return pending.promise;
        const number = cursor ? 3 : 1;
        return subjectPage([number], cursor ? "" : "older");
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.canLoadOlderItems()).toBe(true));
    store.loadOlderItems();
    await vi.waitFor(() => expect(pageReads).toBe(1));
    await reconcile(store, "refresh activity").exit;
    expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 3]);
    pending.resolve(subjectPage([2], "stale"));
    await new Promise<void>((resolve) => setTimeout(resolve, 0));
    expect(store.isLoadingOlderItems()).toBe(false);
    expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 3]);
    expect(store.canLoadOlderItems()).toBe(false);
  });

  it("discards a pending older page when the search changes", async () => {
    const pending = Promise.withResolvers<unknown>();
    let signal: AbortSignal | undefined;
    const client = {
      GET: vi.fn(
        async (
          path: string,
          options?: { signal?: AbortSignal; params?: { query?: { subject_before?: string; search?: string } } },
        ) => {
          if (path === "/activity/authors") return { data: { authors: [] }, error: null };
          const query = options?.params?.query;
          if (query?.subject_before) {
            signal = options?.signal;
            return pending.promise;
          }
          const number = query?.search ? 3 : 1;
          return subjectPage([number], query?.search ? "" : "older");
        },
      ),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.canLoadOlderItems()).toBe(true));
    store.loadOlderItems();
    await vi.waitFor(() => expect(signal).toBeDefined());
    store.setActivitySearch("new");
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity().map((item) => item.item_number)).toEqual([3]));
    expect(signal?.aborted).toBe(true);
    pending.resolve(subjectPage([2]));
    await new Promise<void>((resolve) => setTimeout(resolve, 0));
    expect(store.getItemActivity().map((item) => item.item_number)).toEqual([3]);
    expect(store.isLoadingOlderItems()).toBe(false);
  });

  it.each(["success", "failure"])(
    "continues a requested page after a cursor-changing refresh and stale %s",
    async (outcome) => {
      const refresh = Promise.withResolvers<unknown>();
      const stalePage = Promise.withResolvers<unknown>();
      const cursors: string[] = [];
      let firstReads = 0;
      const client = {
        GET: vi.fn(async (path: string, options?: { params?: { query?: { subject_before?: string } } }) => {
          if (path === "/activity/authors") return { data: { authors: [] }, error: null };
          const cursor = options?.params?.query?.subject_before;
          if (cursor) {
            cursors.push(cursor);
            if (cursor === "old") return stalePage.promise;
            return subjectPage([3]);
          }
          if (++firstReads === 2) return refresh.promise;
          return subjectPage([1], "old");
        }),
      } as unknown as GeneratedClient;
      const store = createActivityStore({ client });
      store.hydrateDefaults(settings(true));
      store.loadActivity();
      await vi.waitFor(() => expect(store.canLoadOlderItems()).toBe(true));
      const reconciliation = reconcile(store, "refresh activity");
      await vi.waitFor(() => expect(firstReads).toBe(2));
      store.loadOlderItems();
      await vi.waitFor(() => expect(cursors).toEqual(["old"]));
      refresh.resolve(subjectPage([1], "new"));
      await reconciliation.exit;
      if (outcome === "failure") {
        stalePage.resolve({ error: { detail: "unavailable" }, response: new Response(null, { status: 422 }) });
        await vi.waitFor(() => expect(store.isLoadingOlderItems()).toBe(false));
        store.loadOlderItems();
      } else {
        stalePage.resolve({
          data: { items: [], capped: false, item_activity: [{ ...itemActivity(2), repo }] },
          error: null,
        });
      }
      await vi.waitFor(() => expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 3]));
      expect(cursors).toEqual(["old", "new"]);
      expect(store.isLoadingOlderItems()).toBe(false);
    },
  );

  it.each(["foreground", "provider", "scheduled"])(
    "preserves refreshed prefix after a later-page failure (%s)",
    async (source) => {
      vi.useFakeTimers();
      const event = threadEvent("comment:2", 2);
      let phase: "initial" | "failure" | "recovery" = "initial";
      const client = {
        GET: vi.fn(
          async (
            path: string,
            options?: { params?: { query?: { subject_before?: string; after?: string; projection?: string } } },
          ) => {
            if (path === "/activity/authors") return { data: { authors: [] }, error: null };
            const query = options?.params?.query;
            if (query?.after) return { data: { items: [], capped: false, event_cursor: "event" }, error: null };
            if (phase === "failure" && query?.subject_before)
              return { error: { detail: "older page unavailable" }, response: new Response(null, { status: 422 }) };
            const subjects = query?.subject_before
              ? phase === "initial"
                ? [2]
                : []
              : phase === "initial"
                ? [1]
                : [3, 1];
            return {
              data: {
                items: query?.projection === "collapsed" ? [] : [event],
                capped: false,
                event_cursor: "event",
                item_activity: subjects.map((n) => ({
                  ...itemActivity(n),
                  repo,
                  item_title: n === 1 && phase !== "initial" ? "Fresh title" : `PR ${n}`,
                })),
                workspace_activity: subjects.map((n) => ({ ...workspaceActivity(n), repo })),
                item_activity_capped: !query?.subject_before,
                next_subject_cursor: query?.subject_before ? "" : "page-2",
              },
              error: null,
            };
          },
        ),
      } as unknown as GeneratedClient;
      const store = createActivityStore({ client });
      store.hydrateDefaults(settings(false));
      store.loadActivity();
      await vi.waitFor(() => expect(store.canLoadOlderItems()).toBe(true));
      store.loadOlderItems();
      await vi.waitFor(() => expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 2]));
      phase = "failure";
      if (source === "foreground") store.loadActivity();
      else if (source === "provider") await reconcile(store, "refresh").exit;
      else {
        store.startActivityPolling();
        await vi.advanceTimersByTimeAsync(45_000);
      }
      await vi.waitFor(() => expect(store.getActivityError()).toBe("older page unavailable"));
      expect(store.getItemActivity().map((item) => item.item_number)).toEqual([3, 1, 2]);
      expect(store.getItemActivity()[1]?.item_title).toBe("Fresh title");
      expect(store.getWorkspaceActivity().map((item) => item.item_number)).toEqual([3, 1, 2]);
      expect(store.canLoadOlderItems()).toBe(true);
      expect(store.getActivityItems().map((item) => item.id)).toContain(event.id);
      await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
      phase = "recovery";
      await reconcile(store, "recover").exit;
      expect(store.getItemActivity().map((item) => item.item_number)).toEqual([3, 1]);
      expect(store.getWorkspaceActivity().map((item) => item.item_number)).toEqual([3, 1]);
      expect(store.getActivityItems().map((item) => item.id)).not.toContain(event.id);
      expect(store.getActivityError()).toBeNull();
    },
  );

  it("ignores a superseded partial refresh and its error", async () => {
    const failedPage = Promise.withResolvers<unknown>();
    let phase: "initial" | "stale" | "fresh" = "initial";
    let pending = false;
    const client = {
      GET: vi.fn(async (path: string, options?: { params?: { query?: { subject_before?: string } } }) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        const older = Boolean(options?.params?.query?.subject_before);
        if (older && phase === "stale") {
          pending = true;
          return failedPage.promise;
        }
        const number = older ? 2 : phase === "fresh" ? 3 : 1;
        return subjectPage([number], older ? "" : "page-2");
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.canLoadOlderItems()).toBe(true));
    store.loadOlderItems();
    await vi.waitFor(() => expect(store.getItemActivity()).toHaveLength(2));
    phase = "stale";
    const olderRefresh = reconcile(store, "older refresh");
    await vi.waitFor(() => expect(pending).toBe(true));
    phase = "fresh";
    await reconcile(store, "newer refresh").exit;
    failedPage.resolve({ error: { detail: "stale failure" }, response: new Response(null, { status: 422 }) });
    await olderRefresh.exit;
    expect(store.getItemActivity().map((item) => item.item_number)).toEqual([3, 2]);
    expect(store.getActivityError()).toBeNull();
  });

  it.each([
    { name: "loaded", workspace: false, deleted: false },
    { name: "loaded with workspace activity", workspace: true, deleted: false },
    { name: "deleted", workspace: false, deleted: true },
  ])("refreshes $name subjects after a page boundary shifts", async ({ workspace, deleted }) => {
    let refreshed = false;
    let failRequested = false;
    let allowOlder = false;
    const cursors: string[] = [];
    const queries: Array<{ since?: string; search?: string; subject_before?: string }> = [];
    const client = {
      GET: vi.fn(
        async (
          path: string,
          options?: { params?: { query?: { since?: string; search?: string; subject_before?: string } } },
        ) => {
          if (path === "/activity/authors") return { data: { authors: [] }, error: null };
          const query = options?.params?.query ?? {};
          queries.push(query);
          const cursor = query.subject_before;
          if (refreshed) cursors.push(cursor ?? "");
          if (failRequested && cursor === "page-2")
            return { error: { detail: "unavailable" }, response: new Response(null, { status: 422 }) };
          if (refreshed && cursor === "page-3" && !allowOlder)
            return { error: { detail: "unexpected third page" }, response: new Response(null, { status: 422 }) };
          const numbers = refreshed
            ? cursor === "page-3"
              ? [deleted ? 6 : 4]
              : cursor
                ? [2, 3]
                : [5, 1]
            : cursor
              ? [3, 4]
              : [1, 2];
          const next = !cursor ? "page-2" : (refreshed || deleted) && cursor === "page-2" ? "page-3" : "";
          return {
            data: {
              items: [],
              capped: false,
              item_activity: numbers.map((number) => ({ ...itemActivity(number), repo })),
              workspace_activity: workspace
                ? (cursor === "page-3" ? [4] : cursor ? (refreshed ? [1, 3] : [1, 2, 4]) : [1]).map((number) => ({
                    ...workspaceActivity(number),
                    repo,
                  }))
                : [],
              item_activity_capped: Boolean(next),
              next_subject_cursor: next,
            },
            error: null,
          };
        },
      ),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(true, workspace));
    store.setActivitySearch("cache");
    store.loadActivity();
    await vi.waitFor(() => expect(store.canLoadOlderItems()).toBe(true));
    store.loadOlderItems();
    await vi.waitFor(() => expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 2, 3, 4]));
    expect(store.getWorkspaceActivity().map((item) => item.item_number)).toEqual(workspace ? [1, 2, 4] : []);
    refreshed = true;
    await reconcile(store, "refresh activity").exit;
    expect(store.getItemActivity().map((item) => item.item_number)).toEqual([5, 1, 2, 3]);
    expect(store.getWorkspaceActivity().map((item) => item.item_number)).toEqual(workspace ? [1, 3] : []);
    expect(queries.every((query) => query.search === "cache")).toBe(true);
    expect(cursors).toEqual(["", "page-2"]);
    failRequested = true;
    await reconcile(store, "refresh activity").exit;
    expect(store.getItemActivity().map((item) => item.item_number)).toEqual([5, 1, 2, 3]);
    failRequested = false;
    allowOlder = true;
    store.loadOlderItems();
    await vi.waitFor(() =>
      expect(store.getItemActivity().map((item) => item.item_number)).toEqual([5, 1, 2, 3, deleted ? 6 : 4]),
    );
    expect(store.getWorkspaceActivity().map((item) => item.item_number)).toEqual(workspace ? [1, 3, 4] : []);
  });

  it("advances the time window on a same-scope reload", async () => {
    const since: string[] = [];
    const now = Date.now();
    const clock = vi.spyOn(Date, "now").mockReturnValue(now);
    const expiration = now - 7 * 24 * 60 * 60 * 1000 + 30_000;
    const client = {
      GET: vi.fn(
        async (path: string, options?: { params?: { query?: { since?: string; subject_before?: string } } }) => {
          if (path === "/activity/authors") return { data: { authors: [] }, error: null };
          if (path === "/activity") since.push(options?.params?.query?.since ?? "");
          return {
            data: {
              items: [],
              item_activity:
                Date.parse(options?.params?.query?.since ?? "") < expiration
                  ? [{ ...itemActivity(options?.params?.query?.subject_before ? 2 : 1), repo }]
                  : [],
              item_activity_capped: !options?.params?.query?.subject_before,
              next_subject_cursor: options?.params?.query?.subject_before ? "" : "page-2",
              capped: false,
            },
            error: null,
          };
        },
      ),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toHaveLength(1));
    store.loadOlderItems();
    await vi.waitFor(() => expect(store.getItemActivity()).toHaveLength(2));
    store.expandAllThreads();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    expect(store.getItemActivity().map((item) => item.item_number)).toEqual([1, 2]);
    const firstSince = since[0]!;
    expect(since.every((value) => value === firstSince)).toBe(true);
    since.length = 0;
    clock.mockReturnValue(now + 60_000);
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toHaveLength(0));
    expect(since.length).toBeGreaterThan(0);
    const reloadSince = since[0]!;
    expect(Date.parse(reloadSince) - Date.parse(firstSince)).toBeGreaterThan(59_000);
    expect(since.every((value) => value === reloadSince)).toBe(true);
    since.length = 0;
    clock.mockReturnValue(now + 120_000);
    await reconcile(store, "reconcile activity").exit;
    expect(since.length).toBeGreaterThan(0);
    expect(since.every((value) => Date.parse(value) - Date.parse(reloadSince) === 60_000)).toBe(true);
    clock.mockRestore();
  });
});

describe("flat activity paging", () => {
  const pageItem: ActivityItem = {
    ...itemActivity(7),
    id: "comment:7",
    cursor: "comment:7",
    activity_type: "comment",
    author: "alice",
    body_preview: "cache",
    created_at: new Date().toISOString(),
  };

  function pageResponse(limit: number) {
    return {
      data: {
        items: Array.from({ length: limit }, (_, index) => ({
          ...pageItem,
          id: `comment:${index}`,
          cursor: `comment:${index}`,
        })),
        capped: true,
      },
      error: null,
    };
  }

  it.each(["provider", "empty provider", "scheduled"])("replaces the flat page on %s refresh", async (source) => {
    vi.useFakeTimers();
    const repo = {
      provider: "github",
      platform_host: "github.com",
      platform_repo_id: 1011,
      owner: "acme",
      name: "widgets",
      repo_path: "acme/widgets",
    };
    const initial = pageResponse(200).data.items.map((item) => ({ ...item, repo }));
    const replacement = source === "empty provider" ? [] : initial.map((item) => ({ ...item, id: `fresh:${item.id}` }));
    let snapshots = 0;
    const get = vi.fn(async (path: string, options?: { params?: { query?: { projection?: string } } }) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      if (options?.params?.query?.projection === "events") {
        return {
          data: { items: [], capped: false, event_cursor: itemAt(initial, 0).cursor },
          error: null,
        };
      }
      snapshots += 1;
      return {
        data: {
          items: snapshots === 1 ? initial : replacement,
          item_activity: [{ ...itemActivity(7), repo, activity_at: pageItem.created_at }],
          capped: source !== "empty provider" || snapshots === 1,
          ...(source !== "empty provider" || snapshots === 1 ? { event_cursor: itemAt(initial, 0).cursor } : {}),
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.loadActivity();
    await vi.waitFor(() => expect(store.getActivityItems()).toHaveLength(200));
    if (source !== "scheduled") {
      await runtime!.runCommand(store.reconcileActivityEffect(), {
        operation: "reconcile flat activity in test",
        safeContext: {},
        onFailure: () => {},
      }).exit;
    } else {
      store.startActivityPolling();
      await vi.advanceTimersByTimeAsync(45_000);
    }
    expect(snapshots).toBe(2);
    expect(store.getActivityItems().map((item) => item.id)).toEqual(replacement.map((item) => item.id));
    expect(store.getActivityEventCursor()).toBe(itemAt(initial, 0).cursor);
  });

  it("keeps live events within the loaded page and exposes overflow", async () => {
    const recent = Array.from({ length: 500 }, (_, index) => ({
      ...pageItem,
      id: `recent:${index}`,
      cursor: `recent:${index}`,
      created_at: new Date(Date.now() - index * 1000).toISOString(),
    }));
    const initial = recent.slice(300, 500);
    let polled = false;
    const get = vi.fn(async (path: string, options?: { params?: { query?: { after?: string; limit?: number } } }) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      if (options?.params?.query?.after) {
        polled = true;
        return {
          data: { items: recent.slice(0, 300), capped: false, event_cursor: itemAt(recent, 0).cursor },
          error: null,
        };
      }
      const limit = options?.params?.query?.limit ?? 5000;
      return {
        data: {
          items: polled ? recent.slice(0, limit) : initial,
          capped: polled && recent.length > limit,
          event_cursor: polled ? itemAt(recent, 0).cursor : itemAt(initial, 0).cursor,
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    store.startActivityPolling();
    await vi.waitFor(() => expect(store.getActivityItems()[0]?.id).toBe("recent:0"));
    expect(store.getActivityItems()).toHaveLength(200);
    expect(store.canLoadMoreActivity()).toBe(true);
    store.loadMoreActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    expect(store.getActivityItems()).toEqual(recent.slice(0, 400));
  });

  it.each([false, true])("adopts a reconciled page after load more (failed: %s)", async (failed) => {
    let requests = 0;
    const response = pageResponse(400);
    const page = Promise.withResolvers<typeof response | { error: { detail: string }; response: Response }>();
    const reconciliation = Promise.withResolvers<typeof response>();
    const get = vi.fn(
      async (path: string, options?: { signal?: AbortSignal; params?: { query?: { limit?: number } } }) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        requests += 1;
        if (requests === 2) {
          options?.signal?.addEventListener("abort", () => page.reject(new DOMException("Aborted", "AbortError")), {
            once: true,
          });
          return page.promise;
        }
        if (requests === 3) return reconciliation.promise;
        return pageResponse(options?.params?.query?.limit ?? 5000);
      },
    );
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    store.loadMoreActivity();
    await vi.waitFor(() => expect(requests).toBe(2));
    expect(store.isLoadingMoreActivity()).toBe(true);
    if (runtime === undefined) throw new Error("test runtime was not created");
    const reconciled = runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile activity in test",
      safeContext: {},
      onFailure: () => {},
    }).exit;
    await vi.waitFor(() => expect(requests).toBe(3));
    if (failed) {
      page.resolve({ error: { detail: "unavailable" }, response: new Response(null, { status: 422 }) });
      await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
      expect(store.getMoreActivity().problem?.detail).toBe("unavailable");
    }
    reconciliation.resolve(response);
    await reconciled;
    expect(store.isLoadingMoreActivity()).toBe(false);
    store.loadMoreActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    expect(get).toHaveBeenCalledWith(
      "/activity",
      expect.objectContaining({ params: { query: expect.objectContaining({ limit: 600 }) } }),
    );
  });

  it.each(["range", "search"])("resets the flat page after changing the %s", async (filter) => {
    const get = vi.fn(async (path: string, options?: { params?: { query?: { limit?: number } } }) =>
      path === "/activity/authors"
        ? { data: { authors: [] }, error: null }
        : pageResponse(options?.params?.query?.limit ?? 5000),
    );
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    store.loadMoreActivity();
    await vi.waitFor(() => expect(store.getActivityItems()).toHaveLength(400));
    if (filter === "range") store.setTimeRange("30d");
    else store.setActivitySearch("cache");
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    expect(get).toHaveBeenLastCalledWith(
      "/activity",
      expect.objectContaining({
        params: { query: expect.objectContaining({ limit: 200, ...(filter === "search" ? { search: "cache" } : {}) }) },
      }),
    );
  });

  it("refuses load more when only parent summaries overflow", async () => {
    const get = vi.fn(async (path: string) =>
      path === "/activity/authors"
        ? { data: { authors: [] }, error: null }
        : {
            data: {
              ...pageResponse(200).data,
              capped: false,
              item_activity: Array.from({ length: 200 }, (_, index) => ({
                ...itemActivity(index + 1),
                activity_at: pageItem.created_at,
              })),
              item_activity_capped: true,
            },
            error: null,
          },
    );
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    expect(store.canLoadMoreActivity()).toBe(false);
    const requests = get.mock.calls.filter(([path]) => path === "/activity").length;
    store.loadMoreActivity();
    await new Promise<void>((resolve) => setTimeout(resolve, 0));
    expect(get.mock.calls.filter(([path]) => path === "/activity")).toHaveLength(requests);
  });

  it("keeps the final page pending until received and stops at 5000", async () => {
    const finalPage = Promise.withResolvers<ReturnType<typeof pageResponse>>();
    const get = vi.fn(async (path: string, options?: { params?: { query?: { limit?: number } } }) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      const limit = options?.params?.query?.limit ?? 5000;
      return limit === 5000 ? finalPage.promise : pageResponse(limit);
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    for (let limit = 400; limit < 5000; limit += 200) {
      store.loadMoreActivity();
      await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    }
    store.loadMoreActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(true));
    expect(store.isLoadingMoreActivity()).toBe(true);
    expect(store.canLoadMoreActivity()).toBe(true);
    finalPage.resolve(pageResponse(5000));
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    expect(store.canLoadMoreActivity()).toBe(false);
    expect(get).toHaveBeenLastCalledWith(
      "/activity",
      expect.objectContaining({ params: { query: expect.objectContaining({ limit: 5000 }) } }),
    );
  });

  it.each(["threaded", "flat"])("keeps the flat page size through a view toggle ending in %s", async (view) => {
    const get = vi.fn(async (path: string, options?: { params?: { query?: { limit?: number } } }) =>
      path === "/activity/authors"
        ? { data: { authors: [] }, error: null }
        : pageResponse(options?.params?.query?.limit ?? 5000),
    );
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    store.loadMoreActivity();
    await vi.waitFor(() => expect(store.getActivityItems()).toHaveLength(400));
    store.setViewMode("threaded");
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    if (view === "flat") {
      store.setViewMode("flat");
      store.loadActivity();
      await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    }
    expect(get).toHaveBeenLastCalledWith(
      "/activity",
      expect.objectContaining({
        params: {
          query:
            view === "flat"
              ? expect.objectContaining({ limit: 400 })
              : expect.not.objectContaining({ limit: expect.any(Number) }),
        },
      }),
    );
  });

  it("keeps the loaded page and allows retry after load more fails", async () => {
    let fail = false;
    const get = vi.fn(async (path: string, options?: { params?: { query?: { limit?: number } } }) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      if (fail) return { error: { detail: "unavailable" }, response: new Response(null, { status: 422 }) };
      const response = pageResponse(options?.params?.query?.limit ?? 5000);
      return { ...response, data: { ...response.data, item_activity: [itemActivity(7)] } };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    expect(get).toHaveBeenCalledWith(
      "/activity",
      expect.objectContaining({ params: { query: expect.objectContaining({ projection: "full", limit: 200 }) } }),
    );
    fail = true;
    store.loadMoreActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    expect(store.getItemActivity()).toHaveLength(1);
    expect(store.isLoadingMoreActivity()).toBe(false);
    expect(store.getMoreActivity().problem).toMatchObject({ detail: "unavailable", retryable: true });
    expect(getFlash()).toBeNull();
    const requestsBeforeRetry = get.mock.calls.filter(([path]) => path === "/activity").length;
    fail = false;
    store.loadMoreActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    expect(get.mock.calls.filter(([path]) => path === "/activity")).toHaveLength(requestsBeforeRetry + 1);
    expect(get).toHaveBeenLastCalledWith(
      "/activity",
      expect.objectContaining({
        params: { query: expect.objectContaining({ limit: 400 }) },
      }),
    );
  });
});

describe("activity store workspace activity", () => {
  it.each(["layout", "URL filters"])("resumes polling when cached %s supersede a pending load", async (change) => {
    vi.useFakeTimers();
    const mobile = Promise.withResolvers<{ data: { items: []; capped: false }; error: null }>();
    let title = "Desktop activity";
    const get = vi.fn(async (path: string, options: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      if (options.params?.query?.limit === 30 || options.params?.query?.search === "beta") return mobile.promise;
      return {
        data: { items: [], item_activity: [{ ...itemActivity(7), item_title: title }], capped: false },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    window.history.replaceState(null, "", "/?search=alpha");
    store.initializeFromMount();
    store.ensureActivityLoaded();
    await vi.waitFor(() => expect(store.getItemActivity()[0]?.item_title).toBe("Desktop activity"));
    if (change === "layout") store.setActivityPageLimit(30);
    else store.setActivitySearch("beta");
    store.ensureActivityLoaded();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(true));

    store.setActivityPageLimit(undefined);
    store.initializeFromMount();
    store.ensureActivityLoaded();
    mobile.resolve({ data: { items: [], capped: false }, error: null });
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    title = "Updated desktop activity";
    await vi.advanceTimersByTimeAsync(60_000);
    await vi.waitFor(() => expect(store.getItemActivity()[0]?.item_title).toBe("Updated desktop activity"));
  });

  it("reuses an empty snapshot on return but loads a changed query", async () => {
    const get = vi.fn(async (path: string, options: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      return {
        data: {
          items: [],
          item_activity: options.params?.query?.search === "PR 7" ? [itemActivity(7)] : [],
          capped: false,
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.ensureActivityLoaded();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    const reads = get.mock.calls.filter(([path]) => path === "/activity").length;

    store.ensureActivityLoaded();
    expect(store.isActivityLoading()).toBe(false);
    expect(get.mock.calls.filter(([path]) => path === "/activity")).toHaveLength(reads);

    store.setActivitySearch("PR 7");
    store.ensureActivityLoaded();
    await vi.waitFor(() => expect(store.getItemActivity().map((item) => item.item_title)).toEqual(["PR 7"]));
  });

  it("reconciles a returned snapshot marked stale while hidden, keeping its rows visible", async () => {
    let title = "Cached activity";
    const get = vi.fn(async (path: string) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      return {
        data: { items: [], item_activity: [{ ...itemActivity(7), item_title: title }], capped: false },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    const feedReads = () => get.mock.calls.filter(([path]) => path === "/activity").length;
    store.initializeFromMount();
    store.ensureActivityLoaded();
    await vi.waitFor(() => expect(store.getItemActivity()[0]?.item_title).toBe("Cached activity"));
    expect(feedReads()).toBe(1);

    title = "Updated activity";
    store.markActivityStale();
    expect(feedReads()).toBe(1);
    store.ensureActivityLoaded();
    expect(store.isActivityLoading()).toBe(false);
    expect(store.getItemActivity()[0]?.item_title).toBe("Cached activity");
    await vi.waitFor(() => expect(store.getItemActivity()[0]?.item_title).toBe("Updated activity"));
    expect(feedReads()).toBe(2);

    store.ensureActivityLoaded();
    expect(feedReads()).toBe(2);
  });

  it.each(["range", "view", "neither"])(
    "keeps an explicit %s choice made before defaults arrive without pinning untouched controls",
    (selected) => {
      const store = makeStore();
      store.initializeFromMount();
      if (selected === "range") store.setTimeRange("7d");
      if (selected === "view") store.setViewMode("flat");
      store.syncToURL();
      store.hydrateDefaults({ ...settings(false), time_range: "30d", view_mode: "threaded" });
      expect(store.getTimeRange()).toBe(selected === "range" ? "7d" : "30d");
      expect(store.getViewMode()).toBe(selected === "view" ? "flat" : "threaded");
    },
  );

  it.each([false, true])(
    "restores explicit builtin choices over changed defaults (late hydration: %s)",
    async (lateHydration) => {
      const defaults: ActivitySettings = { ...settings(false), time_range: "30d", view_mode: "threaded" };
      const first = makeStore();
      first.hydrateDefaults(defaults);
      first.initializeFromMount();
      first.setTimeRange("7d");
      first.setViewMode("flat");
      first.syncToURL();
      await Effect.runPromise(runtime!.disposeEffect);

      const refreshed = makeStore();
      if (!lateHydration) refreshed.hydrateDefaults(defaults);
      refreshed.initializeFromMount();
      if (lateHydration) refreshed.hydrateDefaults(defaults);
      expect(refreshed.getTimeRange()).toBe("7d");
      expect(refreshed.getViewMode()).toBe("flat");
    },
  );

  it("keeps the selected time window when settings hydrate after mounting", () => {
    window.history.replaceState(null, "", "/?range=90d");
    const store = makeStore();
    store.initializeFromMount();
    store.hydrateDefaults(settings(false));
    expect(store.getTimeRange()).toBe("90d");
  });

  it.each([false, true])("restores a hide-closed override of the %s default on refresh", async (defaultValue) => {
    const defaults = { ...settings(false), hide_closed: defaultValue };
    const store = makeStore();
    store.hydrateDefaults(defaults);
    store.initializeFromMount();
    store.setHideClosedMerged(!defaultValue);
    await Effect.runPromise(runtime!.disposeEffect);

    const refreshed = makeStore();
    refreshed.hydrateDefaults(defaults);
    refreshed.initializeFromMount();
    refreshed.hydrateDefaults(defaults);
    expect(refreshed.getHideClosedMerged()).toBe(!defaultValue);
  });

  it.each([false, true])(
    "restores a queued filter override of the %s default after refresh and late hydration",
    async (defaultValue) => {
      const defaults = { ...settings(false), hide_merge_queued: defaultValue };
      const store = makeStore();
      store.hydrateDefaults(defaults);
      store.initializeFromMount();
      expect(store.getHideMergeQueued()).toBe(defaultValue);
      store.setHideMergeQueued(!defaultValue);
      store.syncToURL();
      await Effect.runPromise(runtime!.disposeEffect);

      const refreshed = makeStore();
      refreshed.initializeFromMount();
      refreshed.hydrateDefaults(defaults);
      expect(refreshed.getHideMergeQueued()).toBe(!defaultValue);
    },
  );

  it("keeps saved defaults for invalid Activity link filters", () => {
    window.history.replaceState(null, "", "/?hide_closed=typo&hide_merge_queued=2&hide_bots=&hide_drafts=true");
    const store = makeStore();
    store.initializeFromMount();
    store.hydrateDefaults({
      ...settings(false),
      hide_closed: true,
      hide_merge_queued: true,
      hide_bots: true,
      hide_drafts: true,
    });
    expect(store.getHideClosedMerged()).toBe(true);
    expect(store.getHideMergeQueued()).toBe(true);
    expect(store.getHideBots()).toBe(true);
    expect(store.getHideDrafts()).toBe(true);
  });

  it("leaves saved Draft and Merge queued defaults alone when another PR condition changes", () => {
    const defaults = { ...settings(false), hide_drafts: true, hide_merge_queued: true };
    const store = makeStore();
    store.hydrateDefaults(defaults);
    store.initializeFromMount();
    const menu = activityFilterMenu({
      activity: store,
      grouping: {
        getHideOrgName: () => false,
        setHideOrgName: vi.fn(),
        getGroupByRepo: () => true,
        setGroupByRepo: vi.fn(),
      } as unknown as GroupingStore,
      issues: { canFilterReferencedByPR: () => true } as unknown as IssuesStore,
      labelMenu: (() => {}) as unknown as Snippet,
      authorMenu: (() => {}) as unknown as Snippet,
    });
    menu.sections
      .flatMap((section) => section.items)
      .find((item) => item.label === "Approved")!
      .onSelect();
    expect(new URLSearchParams(window.location.search).has("hide_merge_queued")).toBe(false);

    // Saved defaults still apply to the conditions the user did not touch.
    store.hydrateDefaults({ ...defaults, hide_drafts: false, hide_merge_queued: false });
    expect(store.getHideDrafts()).toBe(false);
    expect(store.getHideMergeQueued()).toBe(false);
  });

  it("persists and sends the Involves me filter", async () => {
    const get = vi.fn(async () => ({ data: { items: [], capped: false }, error: null }));
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });

    store.setInvolvesMe("require");
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    expect(localStorage.getItem(involvesMeFilterStorageKey("activity"))).toBe("1");
    expect(get).toHaveBeenCalledWith(
      "/activity",
      expect.objectContaining({
        params: { query: expect.objectContaining({ involves_me: true }) },
      }),
    );
  });

  it("persists and sends the opposite of Involves me and Unassigned", async () => {
    const get = vi.fn(async () => ({ data: { items: [], capped: false }, error: null }));
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });

    store.setInvolvesMe("exclude");
    store.setUnassigned("exclude");
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    expect(localStorage.getItem(involvesMeFilterStorageKey("activity"))).toBe("0");
    expect(localStorage.getItem(unassignedFilterStorageKey("activity"))).toBe("0");
    const query = (get.mock.calls.at(-1) as unknown as [string, { params: { query: Record<string, unknown> } }])[1]
      .params.query;
    expect(query).toMatchObject({ not_involves_me: true, assigned: true });
    expect(query).not.toHaveProperty("involves_me");
    expect(query).not.toHaveProperty("unassigned");

    const reloaded = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    expect(reloaded.getInvolvesMe()).toBe("exclude");
    expect(reloaded.getUnassigned()).toBe("exclude");
  });

  it("persists and sends the Unassigned filter", async () => {
    const get = vi.fn(async () => ({ data: { items: [], capped: false }, error: null }));
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });

    store.setUnassigned("require");
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    expect(localStorage.getItem(unassignedFilterStorageKey("activity"))).toBe("1");
    expect(get).toHaveBeenCalledWith(
      "/activity",
      expect.objectContaining({
        params: { query: expect.objectContaining({ unassigned: true }) },
      }),
    );
  });

  it("sends the Hide drafts filter", async () => {
    const get = vi.fn(async () => ({ data: { items: [], capped: false }, error: null }));
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });

    store.setHideDrafts(true);
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    expect(get).toHaveBeenLastCalledWith(
      "/activity",
      expect.objectContaining({
        params: { query: expect.objectContaining({ hide_drafts: true }) },
      }),
    );

    store.setHideDrafts(false);
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    expect(get).toHaveBeenLastCalledWith(
      "/activity",
      expect.objectContaining({
        params: { query: expect.not.objectContaining({ hide_drafts: true }) },
      }),
    );
  });

  it("sends the Merge queued filter as required, excluded, or off", async () => {
    const get = vi.fn(async () => ({ data: { items: [], capped: false }, error: null }));
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    const lastQuery = () =>
      (get.mock.lastCall as unknown as [string, { params: { query: Record<string, unknown> } }])[1].params.query;

    for (const [value, required, hidden] of [
      ["require", true, undefined],
      ["exclude", undefined, true],
      [undefined, undefined, undefined],
    ] as const) {
      store.setMergeQueued(value);
      store.loadActivity();
      await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
      expect(store.getMergeQueued()).toBe(value);
      expect(lastQuery().merge_queued).toBe(required);
      expect(lastQuery().hide_merge_queued).toBe(hidden);
    }
  });

  it("sends the issue list's filters, Starred, and labels the way the lists do", async () => {
    const get = vi.fn(async () => ({ data: { items: [], capped: false }, error: null }));
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    const lastQuery = () =>
      (get.mock.lastCall as unknown as [string, { params: { query: Record<string, unknown> } }])[1].params.query;

    store.setStarred(true);
    store.setReferencedByPR("exclude");
    store.setHideBotAuthoredIssues(true);
    store.cycleLabelFilter("Bug");
    store.cycleLabelFilter("Docs");
    store.cycleLabelFilter("Docs");
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    expect(lastQuery()).toMatchObject({
      starred: true,
      not_referenced_by_pr: true,
      hide_bot_authored_issues: true,
      labels: ["Bug"],
      exclude_labels: ["Docs"],
    });
    expect(lastQuery()).not.toHaveProperty("referenced_by_pr");

    store.setStarred(false);
    store.setReferencedByPR(undefined);
    store.setHideBotAuthoredIssues(false);
    store.clearLabelFilters();
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    for (const key of [
      "starred",
      "referenced_by_pr",
      "not_referenced_by_pr",
      "hide_bot_authored_issues",
      "labels",
      "exclude_labels",
    ]) {
      expect(lastQuery(), key).not.toHaveProperty(key);
    }
  });

  it("keeps filters omitted from a partial Activity link", () => {
    const store = makeStore();
    window.history.replaceState(null, "", "/?hide_bots=only&labels=docs&attributes=approved&starred=1");
    store.syncFromURL();
    window.history.replaceState(null, "", "/?hide_drafts=1");
    store.syncFromURL();
    expect(store.getDraft()).toBe("exclude");
    expect(store.getBots()).toBe("require");
    expect(store.getStarred()).toBe(true);
    expect(store.getLabelFilters().get("docs")?.mode).toBe("require");
    expect(store.getPullAttributeFilters()).toEqual(["approved"]);
  });

  it("reopens a bookmarked Activity queue with the same filters", async () => {
    const get = vi.fn(async () => ({ data: { items: [], capped: false }, error: null }));
    const client = { GET: get } as unknown as GeneratedClient;
    const first = createActivityStore({ client });
    first.setViewMode("flat");
    first.setTimeRange("30d");
    first.setActivityState("closed");
    first.setStarred(true);
    first.cycleLabelFilter("docs");
    first.cyclePullAttributeFilter("approved", "not_approved");
    first.syncToURL();
    await Effect.runPromise(runtime!.disposeEffect);
    get.mockClear();

    const restored = createActivityStore({ client });
    restored.initializeFromMount();
    restored.loadActivity();
    await vi.waitFor(() => expect(restored.isActivityLoading()).toBe(false));
    expect(restored.getViewMode()).toBe("flat");
    expect(restored.getTimeRange()).toBe("30d");
    expect(get).toHaveBeenCalledWith(
      "/activity",
      expect.objectContaining({
        params: {
          query: expect.objectContaining({
            closed_merged: true,
            starred: true,
            labels: ["docs"],
            attributes: "approved",
          }),
        },
      }),
    );
    window.history.replaceState(null, "", "/");
  });

  it("omits cleared Bots and Drafts from shared links", () => {
    const store = makeStore();
    store.setBots("require");
    store.setDraft("exclude");
    store.syncToURL();
    store.setBots(undefined);
    store.setDraft(undefined);
    store.syncToURL();

    const params = new URLSearchParams(window.location.search);
    expect(params.has("hide_bots")).toBe(false);
    expect(params.has("hide_drafts")).toBe(false);
  });

  it("restores required and excluded filters over late defaults and clears labels in the link", async () => {
    const first = makeStore();
    first.setBots("require");
    first.setDraft("require");
    first.setMergeQueued("require");
    first.setReferencedByPR("exclude");
    first.setHideBotAuthoredIssues(true);
    first.setInvolvesMe("exclude");
    first.setUnassigned("require");
    first.setPullAttributeFilters(["failed_ci", "no_workspace"]);
    first.syncToURL();
    first.cycleLabelFilter("UI, UX");
    first.cycleLabelFilter("bug");
    first.cycleLabelFilter("bug");
    first.cycleLabelFilter("docs");
    await Effect.runPromise(runtime!.disposeEffect);
    localStorage.clear();

    const restored = makeStore();
    restored.initializeFromMount();
    restored.hydrateDefaults({ ...settings(false), hide_bots: true, hide_drafts: true, hide_merge_queued: true });
    expect(restored.getBots()).toBe("require");
    expect(restored.getDraft()).toBe("require");
    expect(restored.getMergeQueued()).toBe("require");
    expect(restored.getReferencedByPR()).toBe("exclude");
    expect(restored.getHideBotAuthoredIssues()).toBe(true);
    expect(restored.getInvolvesMe()).toBe("exclude");
    expect(restored.getUnassigned()).toBe("require");
    expect(restored.getPullAttributeFilters()).toEqual(["failed_ci", "no_workspace"]);
    expect([...restored.getLabelFilters().values()]).toEqual([
      { name: "UI, UX", mode: "require" },
      { name: "docs", mode: "require" },
      { name: "bug", mode: "exclude" },
    ]);
    restored.clearLabelFilters();
    restored.syncFromURL();
    expect(restored.getLabelFilters().size).toBe(0);
  });

  it("sends State, Bots, Draft, and the pull request conditions in their required and hidden forms", async () => {
    const get = vi.fn(async () => ({ data: { items: [], capped: false }, error: null }));
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    const lastQuery = async () => {
      store.loadActivity();
      await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
      return (get.mock.lastCall as unknown as [string, { params: { query: Record<string, unknown> } }])[1].params.query;
    };

    store.setActivityState("closed");
    store.setBots("require");
    store.setDraft("require");
    store.cyclePullAttributeFilter("approved", "not_approved");
    store.togglePullAttributeFilter("failed_ci");
    store.cyclePullAttributeFilter("fork", "not_fork");
    let query = await lastQuery();
    // From fork is a server filter like the rest, so it reaches the query too.
    expect(query).toMatchObject({ closed_merged: true, bots: true, attributes: "draft,approved,failed_ci,fork" });
    expect(query.hide_closed_merged).toBeUndefined();
    expect(query.hide_bots).toBeUndefined();
    expect(query.hide_drafts).toBeUndefined();

    store.setActivityState("open");
    store.setBots("exclude");
    store.setDraft("exclude");
    store.cyclePullAttributeFilter("approved", "not_approved");
    store.togglePullAttributeFilter("failed_ci");
    query = await lastQuery();
    expect(query).toMatchObject({
      hide_closed_merged: true,
      hide_bots: true,
      hide_drafts: true,
      attributes: "fork,not_approved",
    });
    expect(query.closed_merged).toBeUndefined();
    expect(query.bots).toBeUndefined();
    expect(store.getActivityState()).toBe("open");
    expect(store.getBots()).toBe("exclude");
    expect(store.getDraft()).toBe("exclude");
    expect(store.getPullAttributeFilters()).toContain("fork");

    store.setActivityState("all");
    store.setBots(undefined);
    store.setDraft(undefined);
    store.setPullAttributeFilters([]);
    query = await lastQuery();
    for (const key of ["closed_merged", "hide_closed_merged", "bots", "hide_bots", "hide_drafts", "attributes"]) {
      expect(query[key], key).toBeUndefined();
    }
  });

  it("lets a restored Merge queued exclusion win over an earlier requirement", async () => {
    const get = vi.fn(async () => ({ data: { items: [], capped: false }, error: null }));
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.setMergeQueued("require");

    // History restores an Activity URL from before the requirement.
    window.history.replaceState(null, "", "/?hide_merge_queued=1");
    store.syncFromURL();
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    expect(store.getMergeQueued()).toBe("exclude");
    const query = (get.mock.lastCall as unknown as [string, { params: { query: Record<string, unknown> } }])[1].params
      .query;
    expect(query.hide_merge_queued).toBe(true);
    expect(query.merge_queued).toBeUndefined();
    window.history.replaceState(null, "", "/");
  });

  it("sends the Hide queued for merge filter", async () => {
    const get = vi.fn(async () => ({ data: { items: [], capped: false }, error: null }));
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });

    store.setHideMergeQueued(true);
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    expect(get).toHaveBeenLastCalledWith(
      "/activity",
      expect.objectContaining({
        params: { query: expect.objectContaining({ hide_merge_queued: true }) },
      }),
    );

    store.setHideMergeQueued(false);
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    expect(get).toHaveBeenLastCalledWith(
      "/activity",
      expect.objectContaining({
        params: { query: expect.not.objectContaining({ hide_merge_queued: true }) },
      }),
    );
  });

  it("retains the complete workspace snapshot returned with an activity read", async () => {
    const snapshot = [workspaceActivity(7)];
    const client = {
      GET: async () => ({ data: { items: [], capped: false, workspace_activity: snapshot }, error: null }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });

    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    expect(store.getWorkspaceActivity()).toEqual(snapshot);
  });

  it("retains the authoritative item snapshot returned with an activity read", async () => {
    const snapshot = [itemActivity(7)];
    const client = {
      GET: async () => ({ data: { items: [], capped: false, item_activity: snapshot }, error: null }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });

    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    expect(store.getItemActivity()).toEqual(snapshot);
  });

  it("retains parent-snapshot truncation independently from event truncation", async () => {
    const get = vi.fn(async (path: string) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      return {
        data: {
          items: [],
          capped: false,
          item_activity: [itemActivity(7)],
          item_activity_capped: true,
          next_subject_cursor: "next",
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    expect(store.isActivityCapped()).toBe(false);
    expect(store.isItemActivityCapped()).toBe(true);
  });
});

describe("activity store collapse state", () => {
  async function expectInitialExpandedFeedToPage(
    initialize: (store: ReturnType<typeof createActivityStore>) => void,
  ): Promise<void> {
    const newest = notificationItem("ntf:initial-expanded-newest", "unread");
    const older = notificationItem("ntf:initial-expanded-older", "read");
    const projections: Array<string | undefined> = [];
    const get = vi.fn(async (path: string, options?: { params?: { query?: { projection?: string } } }) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      const projection = options?.params?.query?.projection;
      projections.push(projection);
      if (projection === "events") {
        return {
          data: {
            items: [newest, older],
            item_activity: [],
            workspace_activity: [],
            capped: false,
            event_cursor: "snapshot",
          },
          error: null,
        };
      }
      return {
        data: {
          items: [newest],
          item_activity: [],
          workspace_activity: [],
          capped: true,
          event_cursor: "snapshot",
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    initialize(store);

    store.loadActivity();

    await vi.waitFor(() => expect(projections).toEqual(["full", "events"]));
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    expect(store.getActivityItems().map((item) => item.id)).toEqual([newest.id, older.id]);
  }

  it("requests the collapsed projection for the default collapsed threaded view", async () => {
    const get = vi.fn(async () => ({
      data: { items: [], item_activity: [], workspace_activity: [], capped: false, event_cursor: "hidden:9" },
      error: null,
    }));
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));

    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    expect(get).toHaveBeenCalledWith(
      "/activity",
      expect.objectContaining({
        params: { query: expect.objectContaining({ projection: "collapsed" }) },
      }),
    );
    expect(store.getActivityEventCursor()).toBe("hidden:9");
  });

  it("requests a bounded collapsed projection for mobile", async () => {
    const get = vi.fn(async () => ({
      data: { items: [], item_activity: [], workspace_activity: [], capped: false, event_cursor: "hidden:9" },
      error: null,
    }));
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));

    store.setActivityPageLimit(30);
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    expect(get).toHaveBeenCalledWith(
      "/activity",
      expect.objectContaining({
        params: { query: expect.objectContaining({ projection: "collapsed", limit: 30 }) },
      }),
    );
  });

  it("loads one bounded event-preview page for a visible mobile card", async () => {
    const subject = {
      ...itemActivity(7),
      repo: {
        provider: "github",
        platform_host: "github.com",
        platform_repo_id: 1007,
        repo_path: "acme/widgets",
        owner: "acme",
        name: "widgets",
      },
    } satisfies ActivitySubject;
    const threadQueries: Array<Record<string, unknown>> = [];
    const get = vi.fn(async (path: string, options: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/activity/thread-events") {
        threadQueries.push(options.params?.query ?? {});
        return {
          data: {
            items: [],
            item_activity: [],
            workspace_activity: [],
            capped: true,
            next_cursor: "another-page",
          },
          error: null,
        };
      }
      return {
        data: { items: [], item_activity: [subject], workspace_activity: [], capped: false, event_cursor: "hidden:9" },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(false));
    store.setActivityPageLimit(30);
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toEqual([subject]));
    expect(threadQueries).toHaveLength(0);

    store.loadThreadPreview("github|github.com|id|1007:pr:7");
    await vi.waitFor(() => expect(threadQueries).toHaveLength(1));

    expect(threadQueries[0]).toEqual(expect.objectContaining({ limit: 10, at_or_before: "hidden:9" }));
    expect(threadQueries[0]).not.toHaveProperty("before");
  });

  it("pages a capped feed when persisted settings initialize threaded mode expanded", async () => {
    await expectInitialExpandedFeedToPage((store) => {
      store.hydrateDefaults(settings(false));
      store.initializeFromMount();
    });
  });

  it("pages a capped feed when the URL initializes threaded mode expanded", async () => {
    window.history.replaceState(null, "", "/?collapsed=0");
    await expectInitialExpandedFeedToPage((store) => {
      store.hydrateDefaults(settings(true));
      store.initializeFromMount();
    });
  });

  it("requests full events while a mobile activity consumer is mounted", async () => {
    const get = vi.fn(async () => ({
      data: { items: [], item_activity: [], workspace_activity: [], capped: false, event_cursor: "hidden:9" },
      error: null,
    }));
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));

    store.setFullEventProjectionRequired(true);
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    expect(get).toHaveBeenCalledWith(
      "/activity",
      expect.objectContaining({
        params: { query: expect.objectContaining({ projection: "full" }) },
      }),
    );
  });

  it("keeps authoritative mobile reconciliation on the full projection", async () => {
    const projections: Array<string | undefined> = [];
    const get = vi.fn(async (path: string, options?: { params?: { query?: { projection?: string } } }) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      projections.push(options?.params?.query?.projection);
      return {
        data: { items: [], item_activity: [], workspace_activity: [], capped: false, event_cursor: "hidden:9" },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.setFullEventProjectionRequired(true);

    if (runtime === undefined) throw new Error("test runtime was not created");
    await runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile mobile activity in test",
      safeContext: {},
      onFailure: () => {},
    }).exit;

    expect(projections).toEqual(["full"]);
  });

  it("loads every frozen page of a collapsed thread once by stable provider repository identity", async () => {
    const subject = {
      ...itemActivity(7),
      repo: {
        provider: "github",
        platform_host: "github.com",
        platform_repo_id: 1007,
        repo_path: "acme/widgets",
        owner: "acme",
        name: "widgets",
      },
    } satisfies ActivitySubject;
    const threadQueries: Array<Record<string, unknown>> = [];
    const get = vi.fn(async (path: string, options: { params?: { query?: Record<string, unknown> } }) => {
      if (path !== "/activity/thread-events") {
        return {
          data: {
            items: [],
            item_activity: [subject],
            workspace_activity: [],
            capped: false,
            event_cursor: "hidden:9",
          },
          error: null,
        };
      }
      const query = options.params?.query ?? {};
      threadQueries.push(query);
      const firstPage = query.before === undefined;
      return {
        data: {
          items: firstPage ? threadPage("a", Number(query.limit)) : threadPage("b", 3),
          item_activity: [],
          workspace_activity: [],
          capped: false,
          event_cursor: "hidden:9",
          ...(firstPage ? { next_cursor: "thread-page-2" } : {}),
        },
        error: null,
      };
    });
    const threadPage = (prefix: string, count: number): ActivityItem[] =>
      Array.from(
        { length: count },
        (_, index) =>
          ({
            id: `pre:${prefix}${index}`,
            cursor: `${prefix}${index}`,
            activity_type: "comment",
            repo: subject.repo,
            item_type: "pr",
            item_number: 7,
            item_title: subject.item_title,
            created_at: "2026-04-27T12:00:00Z",
          }) as unknown as ActivityItem,
      );
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.setUnassigned("require");
    store.setHideDrafts(true);
    store.setHideMergeQueued(true);
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    const key = "github|github.com|id|1007:pr:7";
    store.toggleThreadItem(key);
    await vi.waitFor(() => expect(threadQueries).toHaveLength(2));
    store.toggleThreadItem(key);
    store.toggleThreadItem(key);

    expect(threadQueries).toEqual([
      expect.objectContaining({
        provider: "github",
        platform_host: "github.com",
        platform_repo_id: 1007,
        item_type: "pr",
        item_number: 7,
        unassigned: true,
        hide_drafts: true,
        hide_merge_queued: true,
        at_or_before: "hidden:9",
      }),
      expect.objectContaining({ before: "thread-page-2", at_or_before: "hidden:9", unassigned: true }),
    ]);
    await vi.waitFor(() =>
      expect(store.getActivityItems().filter((item) => item.id.startsWith("pre:"))).toHaveLength(103),
    );
  });

  it("loads a Bitbucket Cloud thread by repository UUID", async () => {
    const uuid = "0f5d2a4e-3b1c-4d7e-9a8b-1c2d3e4f5a6b";
    const subject = {
      ...itemActivity(7),
      repo: {
        provider: "bitbucket",
        platform_host: "bitbucket.org",
        platform_repo_id: 0,
        bitbucket_repository_uuid: uuid,
        repo_path: "team/cloud-app",
        owner: "team",
        name: "cloud-app",
      },
    } satisfies ActivitySubject;
    const threadQueries: Array<Record<string, unknown>> = [];
    const get = vi.fn(async (path: string, options: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/activity/thread-events") threadQueries.push(options.params?.query ?? {});
      return {
        data: {
          items: [],
          item_activity: path === "/activity/thread-events" ? [] : [subject],
          workspace_activity: [],
          capped: false,
          event_cursor: "hidden:9",
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    store.toggleThreadItem(`bitbucket|bitbucket.org|uuid|${uuid}:pr:7`);
    await vi.waitFor(() => expect(threadQueries).toHaveLength(1));

    expect(threadQueries[0]).toMatchObject({
      provider: "bitbucket",
      platform_host: "bitbucket.org",
      bitbucket_repository_uuid: uuid,
      item_type: "pr",
      item_number: 7,
    });
    expect(threadQueries[0]).not.toHaveProperty("platform_repo_id");
  });

  it("leaves workspace attributes off thread requests, whose parent the feed already matched", async () => {
    const subject = {
      ...itemActivity(7),
      repo: {
        provider: "github",
        platform_host: "github.com",
        platform_repo_id: 1007,
        repo_path: "acme/widgets",
        owner: "acme",
        name: "widgets",
      },
    } satisfies ActivitySubject;
    const queries: Array<{ path: string; query: Record<string, unknown> }> = [];
    const get = vi.fn(async (path: string, options: { params?: { query?: Record<string, unknown> } }) => {
      queries.push({ path, query: options.params?.query ?? {} });
      return {
        data: {
          items: [],
          item_activity: path === "/activity/thread-events" ? [] : [subject],
          workspace_activity: [],
          capped: false,
          event_cursor: "hidden:9",
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.setPullAttributeFilters(["has_workspace", "fork"]);
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    store.toggleThreadItem("github|github.com|id|1007:pr:7");
    await vi.waitFor(() => expect(queries.some(({ path }) => path === "/activity/thread-events")).toBe(true));

    expect(queries.find(({ path }) => path === "/activity")?.query).toMatchObject({ attributes: "has_workspace,fork" });
    // A spoke forwards thread requests to the hub, which does not know the spoke's workspaces.
    expect(queries.find(({ path }) => path === "/activity/thread-events")?.query).toMatchObject({ attributes: "fork" });
  });

  it("reloads expanded threads after a foreground collapsed-scope reload", async () => {
    const repo = {
      provider: "github",
      platform_host: "github.com",
      platform_repo_id: 1007,
      repo_path: "acme/widgets",
      owner: "acme",
      name: "widgets",
      host: "github.com",
    };
    const subject = { ...itemActivity(7), repo } satisfies ActivitySubject;
    const firstEvent = {
      ...notificationItem("ntf:before-scope-reload", "read"),
      item_number: 7,
      body_preview: "before scope reload",
      repo,
    } as ActivityItem;
    const reloadedEvent = {
      ...notificationItem("ntf:after-scope-reload", "read"),
      item_number: 7,
      body_preview: "after scope reload",
      repo,
    } as ActivityItem;
    let activityReads = 0;
    let threadReads = 0;
    const get = vi.fn(async (path: string) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      if (path === "/activity/thread-events") {
        threadReads += 1;
        return {
          data: {
            items: [threadReads === 1 ? firstEvent : reloadedEvent],
            capped: false,
            event_cursor: `thread-snapshot-${threadReads}`,
          },
          error: null,
        };
      }
      activityReads += 1;
      return {
        data: {
          items: [],
          item_activity: [subject],
          workspace_activity: [],
          capped: false,
          event_cursor: `activity-snapshot-${activityReads}`,
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toEqual([subject]));

    const key = "github|github.com|id|1007:pr:7";
    store.toggleThreadItem(key);
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual([firstEvent.id]));

    store.setTimeRange("30d");
    store.loadActivity();

    await vi.waitFor(() => expect(threadReads).toBe(2));
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual([reloadedEvent.id]));
    expect(store.isThreadItemExpanded(key)).toBe(true);
  });

  it("reloads expanded child projections when filtered reconciliation supersedes a foreground load", async () => {
    const repo = {
      provider: "github",
      platform_host: "github.com",
      platform_repo_id: 1007,
      repo_path: "acme/widgets",
      owner: "acme",
      name: "widgets",
      host: "github.com",
    };
    const subject = { ...itemActivity(7), event_ledger_revision: "unchanged", repo } satisfies ActivitySubject;
    const staleComment = {
      ...notificationItem("pre:stale-comment", "read"),
      activity_type: "comment",
      item_number: 7,
      repo,
    } as ActivityItem;
    const filteredReview = {
      ...notificationItem("pre:filtered-review", "read"),
      activity_type: "review",
      item_number: 7,
      repo,
    } as ActivityItem;
    const pendingForeground = Promise.withResolvers<{
      data: {
        items: ActivityItem[];
        item_activity: ActivitySubject[];
        workspace_activity: never[];
        capped: false;
        event_cursor: string;
      };
      error: null;
    }>();
    let activityReads = 0;
    const threadQueries: Array<Record<string, unknown>> = [];
    const get = vi.fn((path: string, options?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/activity/authors") return Promise.resolve({ data: { authors: [] }, error: null });
      if (path === "/activity/thread-events") {
        threadQueries.push(options?.params?.query ?? {});
        return Promise.resolve({
          data: {
            items: [threadQueries.length === 1 ? staleComment : filteredReview],
            capped: false,
            event_cursor: "thread-snapshot",
          },
          error: null,
        });
      }
      activityReads += 1;
      if (activityReads === 2) return pendingForeground.promise;
      return Promise.resolve({
        data: {
          items: [],
          item_activity: [subject],
          workspace_activity: [],
          capped: false as const,
          event_cursor: `activity-snapshot-${activityReads}`,
        },
        error: null,
      });
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toEqual([subject]));

    const key = "github|github.com|id|1007:pr:7";
    store.toggleThreadItem(key);
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual([staleComment.id]));

    store.setActivityFilterTypes(["review"]);
    store.loadActivity();
    await vi.waitFor(() => expect(activityReads).toBe(2));
    if (runtime === undefined) throw new Error("test runtime was not created");
    await runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile filtered activity in test",
      safeContext: {},
      onFailure: () => {},
    }).exit;

    await vi.waitFor(() => expect(threadQueries).toHaveLength(2));
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual([filteredReview.id]));
    expect(threadQueries[1]).toEqual(expect.objectContaining({ types: ["review"] }));

    pendingForeground.resolve({
      data: {
        items: [],
        item_activity: [subject],
        workspace_activity: [],
        capped: false,
        event_cursor: "stale-foreground",
      },
      error: null,
    });
  });

  it("forwards active event and search filters when loading a collapsed thread", async () => {
    const subject = {
      ...itemActivity(7),
      repo: {
        provider: "github",
        platform_host: "github.com",
        platform_repo_id: 1007,
        repo_path: "acme/widgets",
        owner: "acme",
        name: "widgets",
      },
    } satisfies ActivitySubject;
    let threadQuery: Record<string, unknown> | undefined;
    const store = createActivityStore({
      client: makeGeneratedClient({
        ActivityService: {
          listActivityThreadEvents: async (params) => {
            threadQuery = params;
            return {
              items: [],
              capped: false,
              event_cursor: "snapshot",
              item_activity: [],
              item_activity_capped: false,
              workspace_activity: [],
              use_workspace_activity_for_recency: false,
            };
          },
          listActivity: async () => ({
            items: [],
            item_activity: [subject],
            workspace_activity: [],
            capped: false,
            item_activity_capped: false,
            use_workspace_activity_for_recency: true,
            event_cursor: "snapshot",
          }),
        },
      }),
    });
    store.hydrateDefaults(settings(true));
    store.setActivityFilterTypes(["comment", "notification"]);
    store.setActivitySearch("reviewer");
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    store.toggleThreadItem("github|github.com|id|1007:pr:7");
    await vi.waitFor(() => expect(threadQuery).toBeDefined());

    expect(threadQuery).toEqual(
      expect.objectContaining({
        types: ["comment", "notification"],
        search: "reviewer",
      }),
    );
  });

  it("loads complete history for a parent discovered while Expand all is active", async () => {
    const repo = {
      provider: "github",
      platform_host: "github.com",
      platform_repo_id: 1007,
      repo_path: "acme/widgets",
      owner: "acme",
      name: "widgets",
      host: "github.com",
    };
    const firstSubject = { ...itemActivity(7), repo } satisfies ActivitySubject;
    const newSubject = { ...itemActivity(8), repo } satisfies ActivitySubject;
    const newEvent = {
      ...notificationItem("ntf:new-thread", "unread"),
      item_number: 8,
      repo,
    } as ActivityItem;
    let snapshotReads = 0;
    const threadQueries: Array<Record<string, unknown>> = [];
    const bulkQueries: Array<Record<string, unknown>> = [];
    const get = vi.fn(async (path: string, options: { params?: { query?: Record<string, unknown> } }) => {
      const query = options.params?.query ?? {};
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      if (path === "/activity/thread-events") {
        threadQueries.push(query);
        return { data: { items: [newEvent], capped: false, event_cursor: "snapshot" }, error: null };
      }
      if (query.projection === "events") {
        bulkQueries.push(query);
        return {
          data: { items: bulkQueries.length === 1 ? [] : [newEvent], capped: false, event_cursor: "snapshot" },
          error: null,
        };
      }
      snapshotReads += 1;
      return {
        data: {
          items: [],
          item_activity: snapshotReads === 1 ? [firstSubject] : [firstSubject, newSubject],
          workspace_activity: [],
          capped: false,
          event_cursor: "snapshot",
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toEqual([firstSubject]));
    store.expandAllThreads();
    await vi.waitFor(() => expect(bulkQueries).toHaveLength(1));

    if (runtime === undefined) throw new Error("test runtime was not created");
    await runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile expanded activity in test",
      safeContext: {},
      onFailure: () => {},
    }).exit;

    await vi.waitFor(() => expect(bulkQueries).toHaveLength(2));
    expect(threadQueries).toHaveLength(0);
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toContain(newEvent.id));
  });

  it("restarts an in-flight thread load when authoritative recency advances", async () => {
    const repo = {
      provider: "github",
      platform_host: "github.com",
      platform_repo_id: 1007,
      repo_path: "acme/widgets",
      owner: "acme",
      name: "widgets",
      host: "github.com",
    };
    const originalSubject = { ...itemActivity(7), repo } satisfies ActivitySubject;
    const advancedSubject = {
      ...originalSubject,
      activity_at: "2026-08-09T13:00:07Z",
    } satisfies ActivitySubject;
    const staleEvent = {
      ...notificationItem("ntf:stale-thread-page", "unread"),
      item_number: 7,
      repo,
    } as ActivityItem;
    const freshEvent = {
      ...notificationItem("ntf:fresh-thread-page", "unread"),
      item_number: 7,
      repo,
    } as ActivityItem;
    const pendingOldThread = Promise.withResolvers<{
      data: { items: ActivityItem[]; capped: false; event_cursor: string };
      error: null;
    }>();
    const threadQueries: Array<Record<string, unknown>> = [];
    let activityReads = 0;
    const get = vi.fn((path: string, options: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/activity/authors") return Promise.resolve({ data: { authors: [] }, error: null });
      if (path === "/activity/thread-events") {
        const query = options.params?.query ?? {};
        threadQueries.push(query);
        if (threadQueries.length === 1) return pendingOldThread.promise;
        return Promise.resolve({
          data: { items: [freshEvent], capped: false, event_cursor: "new-snapshot" },
          error: null,
        });
      }
      activityReads += 1;
      return Promise.resolve({
        data: {
          items: [],
          item_activity: [activityReads === 1 ? originalSubject : advancedSubject],
          workspace_activity: [],
          capped: false,
          event_cursor: activityReads === 1 ? "old-snapshot" : "new-snapshot",
        },
        error: null,
      });
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toEqual([originalSubject]));

    store.toggleThreadItem("github|github.com|id|1007:pr:7");
    await vi.waitFor(() => expect(threadQueries).toHaveLength(1));

    if (runtime === undefined) throw new Error("test runtime was not created");
    await runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile activity during thread load in test",
      safeContext: {},
      onFailure: () => {},
    }).exit;
    pendingOldThread.resolve({
      data: { items: [staleEvent], capped: false, event_cursor: "old-snapshot" },
      error: null,
    });

    await vi.waitFor(() => expect(threadQueries).toHaveLength(2));
    expect(threadQueries.map((query) => query.at_or_before)).toEqual(["old-snapshot", "new-snapshot"]);
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual([freshEvent.id]));
  });

  it("discards a superseded thread failure after its replacement succeeds", async () => {
    const repo = {
      provider: "github",
      platform_host: "github.com",
      platform_repo_id: 1007,
      repo_path: "acme/widgets",
      owner: "acme",
      name: "widgets",
      host: "github.com",
    };
    const originalSubject = { ...itemActivity(7), repo } satisfies ActivitySubject;
    const advancedSubject = {
      ...originalSubject,
      activity_at: "2026-08-09T13:00:07Z",
    } satisfies ActivitySubject;
    const freshEvent = {
      ...notificationItem("ntf:fresh-thread-page", "unread"),
      item_number: 7,
      repo,
    } as ActivityItem;
    const pendingOldThread = Promise.withResolvers<{
      error: {
        code: string;
        detail: string;
        title: string;
        type: string;
      };
      response: Response;
    }>();
    let activityReads = 0;
    let threadReads = 0;
    const get = vi.fn((path: string) => {
      if (path === "/activity/authors") return Promise.resolve({ data: { authors: [] }, error: null });
      if (path === "/activity/thread-events") {
        threadReads += 1;
        if (threadReads === 1) return pendingOldThread.promise;
        return Promise.resolve({
          data: { items: [freshEvent], capped: false, event_cursor: "new-snapshot" },
          error: null,
        });
      }
      activityReads += 1;
      return Promise.resolve({
        data: {
          items: [],
          item_activity: [activityReads === 1 ? originalSubject : advancedSubject],
          workspace_activity: [],
          capped: false,
          event_cursor: activityReads === 1 ? "old-snapshot" : "new-snapshot",
        },
        error: null,
      });
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toEqual([originalSubject]));

    store.toggleThreadItem("github|github.com|id|1007:pr:7");
    await vi.waitFor(() => expect(threadReads).toBe(1));

    if (runtime === undefined) throw new Error("test runtime was not created");
    await runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile activity during superseded thread failure test",
      safeContext: {},
      onFailure: () => {},
    }).exit;
    await vi.waitFor(() => expect(threadReads).toBe(2));
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual([freshEvent.id]));

    pendingOldThread.resolve({
      error: {
        code: "serviceUnavailable",
        detail: "stale thread failure",
        title: "Service unavailable",
        type: "about:blank",
      },
      response: new Response(null, { status: 503 }),
    });

    await vi.waitFor(() => expect(pendingOldThread.promise).resolves.toBeDefined());
    expect(store.getThreadLoadError()).toBeNull();
  });

  it("reloads a loaded thread when an older event changes its ledger revision", async () => {
    const repo = {
      provider: "github",
      platform_host: "github.com",
      platform_repo_id: 1007,
      repo_path: "acme/widgets",
      owner: "acme",
      name: "widgets",
      host: "github.com",
    };
    const originalSubject = {
      ...itemActivity(7),
      repo,
      event_ledger_revision: "pre:1",
    } as ActivitySubject;
    const backfilledSubject = {
      ...originalSubject,
      event_ledger_revision: "pre:2",
    } as ActivitySubject;
    const recentEvent = {
      ...notificationItem("ntf:recent-thread-event", "unread"),
      item_number: 7,
      repo,
    } as ActivityItem;
    const olderEvent = {
      ...notificationItem("ntf:older-backfilled-event", "unread"),
      item_number: 7,
      repo,
      created_at: "2026-08-08T12:00:00Z",
    } as ActivityItem;
    let activityReads = 0;
    let threadReads = 0;
    const get = vi.fn(async (path: string) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      if (path === "/activity/thread-events") {
        threadReads += 1;
        return {
          data: {
            items: threadReads === 1 ? [recentEvent] : [recentEvent, olderEvent],
            capped: false,
            event_cursor: "snapshot",
          },
          error: null,
        };
      }
      activityReads += 1;
      return {
        data: {
          items: [],
          item_activity: [activityReads === 1 ? originalSubject : backfilledSubject],
          workspace_activity: [],
          capped: false,
          event_cursor: "snapshot",
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toEqual([originalSubject]));

    store.toggleThreadItem("github|github.com|id|1007:pr:7");
    await vi.waitFor(() => expect(threadReads).toBe(1));

    if (runtime === undefined) throw new Error("test runtime was not created");
    await runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile backfilled activity in test",
      safeContext: {},
      onFailure: () => {},
    }).exit;

    await vi.waitFor(() => expect(threadReads).toBe(2));
    await vi.waitFor(() =>
      expect(store.getActivityItems().map((item) => item.id)).toEqual([recentEvent.id, olderEvent.id]),
    );
  });

  it("reloads an expanded thread after its parent disappears and reappears", async () => {
    const repo = {
      provider: "github",
      platform_host: "github.com",
      platform_repo_id: 1007,
      repo_path: "acme/widgets",
      owner: "acme",
      name: "widgets",
      host: "github.com",
    };
    const originalSubject = {
      ...itemActivity(7),
      repo,
      event_ledger_revision: "pre:1",
    } as ActivitySubject;
    const reappearedSubject = {
      ...originalSubject,
      event_ledger_revision: "pre:2",
    } as ActivitySubject;
    const originalEvent = {
      ...notificationItem("ntf:original-thread-event", "unread"),
      item_number: 7,
      repo,
    } as ActivityItem;
    const reappearedEvent = {
      ...notificationItem("ntf:reappeared-thread-event", "unread"),
      item_number: 7,
      repo,
    } as ActivityItem;
    let activityReads = 0;
    let threadReads = 0;
    const get = vi.fn(async (path: string) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      if (path === "/activity/thread-events") {
        threadReads += 1;
        return {
          data: {
            items: threadReads === 1 ? [originalEvent] : [reappearedEvent],
            capped: false,
            event_cursor: "snapshot",
          },
          error: null,
        };
      }
      activityReads += 1;
      return {
        data: {
          items: [],
          item_activity: activityReads === 1 ? [originalSubject] : activityReads === 2 ? [] : [reappearedSubject],
          item_activity_capped: false,
          workspace_activity: [],
          capped: false,
          event_cursor: "snapshot",
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toEqual([originalSubject]));

    store.toggleThreadItem("github|github.com|id|1007:pr:7");
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual([originalEvent.id]));

    if (runtime === undefined) throw new Error("test runtime was not created");
    await runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile disappeared activity parent in test",
      safeContext: {},
      onFailure: () => {},
    }).exit;
    await vi.waitFor(() => expect(store.getItemActivity()).toEqual([]));

    store.toggleThreadItem("github|github.com|id|1007:pr:7");

    await runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile reappeared activity parent in test",
      safeContext: {},
      onFailure: () => {},
    }).exit;

    expect(threadReads).toBe(1);
    store.toggleThreadItem("github|github.com|id|1007:pr:7");

    await vi.waitFor(() => expect(threadReads).toBe(2));
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual([reappearedEvent.id]));
  });

  it("uses bulk paging when collapsed reconciliation discovers globally expanded parents", async () => {
    const repo = {
      provider: "github",
      platform_host: "github.com",
      platform_repo_id: 1007,
      repo_path: "acme/widgets",
      owner: "acme",
      name: "widgets",
      host: "github.com",
    };
    const subjects = [7, 8, 9].map((number) => ({ ...itemActivity(number), repo }));
    let snapshotReads = 0;
    let bulkReads = 0;
    let threadReads = 0;
    const get = vi.fn(async (path: string, options?: { params?: { query?: { projection?: string } } }) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      if (path === "/activity/thread-events") {
        threadReads += 1;
        return { data: { items: [], capped: false, event_cursor: "snapshot" }, error: null };
      }
      if (options?.params?.query?.projection === "events") {
        bulkReads += 1;
        return { data: { items: [], capped: false, event_cursor: "snapshot" }, error: null };
      }
      snapshotReads += 1;
      return {
        data: {
          items: [],
          item_activity: snapshotReads === 1 ? [] : subjects,
          item_activity_capped: false,
          workspace_activity: [],
          capped: false,
          event_cursor: "snapshot",
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(false));
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    if (runtime === undefined) throw new Error("test runtime was not created");
    await runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile new globally expanded parents in test",
      safeContext: {},
      onFailure: () => {},
    }).exit;

    await vi.waitFor(() => expect(bulkReads).toBe(1));
    expect(threadReads).toBe(0);
  });

  it("replaces edited and deleted cached events after a capped ledger revision change", async () => {
    const repo = {
      provider: "github",
      platform_host: "github.com",
      platform_repo_id: 1007,
      repo_path: "acme/widgets",
      owner: "acme",
      name: "widgets",
      host: "github.com",
    };
    const originalSubject = {
      ...itemActivity(7),
      repo,
      event_ledger_revision: "pre:1",
    } as ActivitySubject;
    const changedSubject = {
      ...originalSubject,
      event_ledger_revision: "pre:2",
    } as ActivitySubject;
    const cachedEditedEvent = {
      ...notificationItem("ntf:edited-event", "read"),
      item_number: 7,
      body_preview: "old comment body",
      repo,
    } as ActivityItem;
    const cachedDeletedEvent = {
      ...notificationItem("ntf:deleted-event", "read"),
      item_number: 7,
      body_preview: "deleted comment body",
      repo,
    } as ActivityItem;
    const refreshedEditedEvent = {
      ...cachedEditedEvent,
      body_preview: "new comment body",
    } as ActivityItem;
    let activityReads = 0;
    let threadReads = 0;
    const get = vi.fn(async (path: string) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      if (path === "/activity/thread-events") {
        threadReads += 1;
        return {
          data: {
            items: threadReads === 1 ? [cachedEditedEvent, cachedDeletedEvent] : [refreshedEditedEvent],
            capped: false,
            event_cursor: "snapshot",
          },
          error: null,
        };
      }
      activityReads += 1;
      return {
        data: {
          items: [],
          item_activity: [activityReads === 1 ? originalSubject : changedSubject],
          item_activity_capped: activityReads > 1,
          workspace_activity: [],
          capped: false,
          event_cursor: "snapshot",
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toEqual([originalSubject]));

    store.toggleThreadItem("github|github.com|id|1007:pr:7");
    await vi.waitFor(() => expect(threadReads).toBe(1));

    if (runtime === undefined) throw new Error("test runtime was not created");
    await runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile capped edited activity in test",
      safeContext: {},
      onFailure: () => {},
    }).exit;

    await vi.waitFor(() => expect(threadReads).toBe(2));
    await vi.waitFor(() =>
      expect(store.getActivityItems().map((item) => [item.id, item.body_preview])).toEqual([
        [refreshedEditedEvent.id, refreshedEditedEvent.body_preview],
      ]),
    );
  });

  it("keeps thread pages atomic across a later failure and retry", async () => {
    const subject = {
      ...itemActivity(7),
      repo: {
        provider: "github",
        platform_host: "github.com",
        platform_repo_id: 1007,
        repo_path: "acme/widgets",
        owner: "acme",
        name: "widgets",
      },
    } satisfies ActivitySubject;
    const staleEditedEvent = {
      ...notificationItem("ntf:edited-thread-event", "unread"),
      item_number: 7,
      body_preview: "stale body",
      repo: subject.repo,
    } as ActivityItem;
    const staleDeletedEvent = {
      ...notificationItem("ntf:deleted-thread-event", "unread"),
      item_number: 7,
      body_preview: "deleted body",
      repo: subject.repo,
    } as ActivityItem;
    const refreshedEditedEvent = { ...staleEditedEvent, body_preview: "refreshed body" };
    let threadReads = 0;
    const get = vi.fn(async (path: string) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      if (path === "/activity/thread-events") {
        threadReads += 1;
        if (threadReads === 1) {
          return {
            data: {
              items: [staleEditedEvent, staleDeletedEvent],
              capped: true,
              event_cursor: "snapshot",
              next_cursor: "page-2",
            },
            error: null,
          };
        }
        if (threadReads === 2) {
          return {
            error: {
              code: "serviceUnavailable",
              detail: "thread history unavailable",
              title: "Service unavailable",
              type: "about:blank",
            },
            response: new Response(null, { status: 503 }),
          };
        }
        return {
          data: { items: [refreshedEditedEvent], capped: false, event_cursor: "snapshot" },
          error: null,
        };
      }
      return {
        data: {
          items: [],
          item_activity: [subject],
          workspace_activity: [],
          capped: false,
          event_cursor: "snapshot",
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toEqual([subject]));

    store.toggleThreadItem("github|github.com|id|1007:pr:7");
    await vi.waitFor(() => expect(store.getThreadLoadError()).toBe("thread history unavailable"));
    expect(store.getActivityItems()).toEqual([]);

    store.retryFailedThreadLoads();

    await vi.waitFor(() => expect(threadReads).toBe(3));
    await vi.waitFor(() => expect(store.getThreadLoadError()).toBeNull());
    expect(store.getActivityItems().map((item) => [item.id, item.body_preview])).toEqual([
      [refreshedEditedEvent.id, refreshedEditedEvent.body_preview],
    ]);
  });

  it("discards a thread page that resolves after the activity scope changes", async () => {
    const subject = {
      ...itemActivity(7),
      repo: {
        provider: "github",
        platform_host: "github.com",
        platform_repo_id: 1007,
        repo_path: "acme/widgets",
        owner: "acme",
        name: "widgets",
      },
    } satisfies ActivitySubject;
    const staleEvent = {
      ...notificationItem("ntf:stale-thread", "unread"),
      item_number: 7,
      repo: subject.repo,
    } as ActivityItem;
    const pendingThread = Promise.withResolvers<{
      data: { items: ActivityItem[]; capped: false; event_cursor: string };
      error: null;
    }>();
    let activityReads = 0;
    const get = vi.fn((path: string) => {
      if (path === "/activity/authors") return Promise.resolve({ data: { authors: [] }, error: null });
      if (path === "/activity/thread-events") return pendingThread.promise;
      activityReads += 1;
      return Promise.resolve({
        data: {
          items: [],
          item_activity: activityReads === 1 ? [subject] : [],
          workspace_activity: [],
          capped: false,
          event_cursor: "snapshot",
        },
        error: null,
      });
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toEqual([subject]));

    store.toggleThreadItem("github|github.com|id|1007:pr:7");
    await vi.waitFor(() =>
      expect(get.mock.calls.filter(([path]) => path === "/activity/thread-events")).toHaveLength(1),
    );
    store.setTimeRange("30d");
    store.loadActivity();
    await vi.waitFor(() => expect(activityReads).toBe(2));

    pendingThread.resolve({ data: { items: [staleEvent], capped: false, event_cursor: "snapshot" }, error: null });
    await new Promise<void>((resolve) => setTimeout(resolve, 0));

    expect(store.getActivityItems()).toEqual([]);
  });

  it("expands all through sequential frozen event pages", async () => {
    const first = notificationItem("ntf:71", "unread");
    const second = notificationItem("ntf:70", "unread");
    const eventQueries: Array<Record<string, unknown>> = [];
    const pendingReconciliation = Promise.withResolvers<unknown>();
    let activityReads = 0;
    const get = vi.fn(async (path: string, options: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      const query = options.params?.query ?? {};
      if (query.projection === "events") {
        eventQueries.push(query);
        if (query.before === undefined) {
          return {
            data: {
              items: [first],
              item_activity: [],
              workspace_activity: [],
              capped: true,
              event_cursor: "snapshot",
              next_cursor: "page-2",
            },
            error: null,
          };
        }
        return {
          data: { items: [second], item_activity: [], workspace_activity: [], capped: false, event_cursor: "snapshot" },
          error: null,
        };
      }
      if (++activityReads === 2) return pendingReconciliation.promise;
      return {
        data: {
          items: [],
          item_activity: [itemActivity(7)],
          workspace_activity: [],
          capped: false,
          event_cursor: "snapshot",
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    const reconciliation = runtime!.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile while expanding",
      safeContext: {},
      onFailure: () => {},
    });
    await vi.waitFor(() => expect(activityReads).toBe(2));

    store.expandAllThreads();

    await vi.waitFor(() => expect(eventQueries).toHaveLength(2));
    expect(eventQueries[0]).toEqual(
      expect.objectContaining({
        projection: "events",
        limit: 5000,
        at_or_before: "snapshot",
      }),
    );
    expect(eventQueries[1]).toEqual(expect.objectContaining({ before: "page-2", limit: 5000 }));
    expect(store.getActivityItems().map((item) => item.id)).toEqual(["ntf:71", "ntf:70"]);
    pendingReconciliation.resolve({
      data: {
        items: [],
        item_activity: [{ ...itemActivity(7), item_title: "Updated title" }],
        workspace_activity: [],
        capped: false,
        event_cursor: "snapshot",
      },
      error: null,
    });
    await reconciliation.exit;
    expect(store.getItemActivity()[0]?.item_title).toBe("Updated title");
  });

  it("keeps bulk expansion when an older collapsed foreground load resolves later", async () => {
    const repo = {
      provider: "github",
      platform_host: "github.com",
      platform_repo_id: 1007,
      repo_path: "acme/widgets",
      owner: "acme",
      name: "widgets",
      host: "github.com",
    };
    const firstSubject = { ...itemActivity(7), repo } satisfies ActivitySubject;
    const staleSubject = { ...itemActivity(8), repo } satisfies ActivitySubject;
    const bulkEvent = {
      ...notificationItem("ntf:bulk-after-expand", "unread"),
      item_number: 7,
      repo,
    } as ActivityItem;
    const pendingCollapsed = Promise.withResolvers<{
      data: {
        items: never[];
        item_activity: ActivitySubject[];
        workspace_activity: never[];
        capped: false;
        event_cursor: string;
      };
      error: null;
    }>();
    let snapshotReads = 0;
    let bulkReads = 0;
    let threadReads = 0;
    const get = vi.fn((path: string, options?: { params?: { query?: { projection?: string } } }) => {
      if (path === "/activity/authors") return Promise.resolve({ data: { authors: [] }, error: null });
      if (path === "/activity/thread-events") {
        threadReads += 1;
        return Promise.resolve({ data: { items: [], capped: false, event_cursor: "stale-snapshot" }, error: null });
      }
      if (options?.params?.query?.projection === "events") {
        bulkReads += 1;
        return Promise.resolve({
          data: { items: [bulkEvent], capped: false, event_cursor: "initial-snapshot" },
          error: null,
        });
      }
      snapshotReads += 1;
      if (snapshotReads === 2) return pendingCollapsed.promise;
      return Promise.resolve({
        data: {
          items: [],
          item_activity: [firstSubject],
          workspace_activity: [],
          capped: false,
          event_cursor: "initial-snapshot",
        },
        error: null,
      });
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toEqual([firstSubject]));

    store.loadActivity();
    await vi.waitFor(() => expect(snapshotReads).toBe(2));
    store.expandAllThreads();
    await vi.waitFor(() => expect(bulkReads).toBe(1));
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual([bulkEvent.id]));

    pendingCollapsed.resolve({
      data: {
        items: [],
        item_activity: [firstSubject, staleSubject],
        workspace_activity: [],
        capped: false,
        event_cursor: "stale-snapshot",
      },
      error: null,
    });
    await new Promise<void>((resolve) => setTimeout(resolve, 0));

    expect(store.getActivityItems().map((item) => item.id)).toEqual([bulkEvent.id]);
    expect(threadReads).toBe(0);
    expect(store.isActivityLoading()).toBe(false);
  });

  it("restarts bulk expansion when reconciliation advances a parent ledger revision", async () => {
    const repo = {
      provider: "github",
      platform_host: "github.com",
      platform_repo_id: 1007,
      repo_path: "acme/widgets",
      owner: "acme",
      name: "widgets",
      host: "github.com",
    };
    const originalSubject = {
      ...itemActivity(7),
      repo,
      event_ledger_revision: "pre:1",
    } satisfies ActivitySubject;
    const advancedSubject = {
      ...originalSubject,
      event_ledger_revision: "pre:2",
    } satisfies ActivitySubject;
    const staleEvent = {
      ...notificationItem("ntf:bulk-sync-race", "unread"),
      body_preview: "stale body",
      item_number: 7,
      repo,
    } as ActivityItem;
    const freshEvent = { ...staleEvent, body_preview: "fresh body" };
    const pendingOldBulk = Promise.withResolvers<{
      data: { items: ActivityItem[]; capped: false; event_cursor: string };
      error: null;
    }>();
    let snapshotReads = 0;
    let bulkReads = 0;
    const get = vi.fn((path: string, options?: { params?: { query?: { projection?: string } } }) => {
      if (path === "/activity/authors") return Promise.resolve({ data: { authors: [] }, error: null });
      if (options?.params?.query?.projection === "events") {
        bulkReads += 1;
        if (bulkReads === 1) return pendingOldBulk.promise;
        return Promise.resolve({
          data: { items: [freshEvent], capped: false, event_cursor: "new-snapshot" },
          error: null,
        });
      }
      snapshotReads += 1;
      return Promise.resolve({
        data: {
          items: [],
          item_activity: [snapshotReads === 1 ? originalSubject : advancedSubject],
          workspace_activity: [],
          capped: false,
          event_cursor: snapshotReads === 1 ? "old-snapshot" : "new-snapshot",
        },
        error: null,
      });
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getItemActivity()).toEqual([originalSubject]));

    store.expandAllThreads();
    await vi.waitFor(() => expect(bulkReads).toBe(1));

    if (runtime === undefined) throw new Error("test runtime was not created");
    await runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile activity during bulk expansion in test",
      safeContext: {},
      onFailure: () => {},
    }).exit;

    await vi.waitFor(() => expect(bulkReads).toBe(2));
    await vi.waitFor(() =>
      expect(store.getActivityItems().map((item) => [item.id, item.body_preview])).toEqual([
        [freshEvent.id, freshEvent.body_preview],
      ]),
    );

    pendingOldBulk.resolve({
      data: { items: [staleEvent], capped: false, event_cursor: "old-snapshot" },
      error: null,
    });
    await new Promise<void>((resolve) => setTimeout(resolve, 0));

    expect(store.getActivityItems().map((item) => [item.id, item.body_preview])).toEqual([
      [freshEvent.id, freshEvent.body_preview],
    ]);
  });

  it("shows the first page of an expansion while later pages load", async () => {
    const existing = notificationItem("ntf:existing", "read");
    const first = notificationItem("ntf:first", "unread");
    const second = notificationItem("ntf:second", "unread");
    const pending = Promise.withResolvers<unknown>();
    const secondPage = vi.fn(() => pending.promise);
    const get = vi.fn(async (path: string, options?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      const query = options?.params?.query;
      if (query?.projection === "events") {
        if (query.before === "page-2") return secondPage();
        return {
          data: { items: [first], capped: true, event_cursor: "snapshot", next_cursor: "page-2" },
          error: null,
        };
      }
      return {
        data: {
          items: [existing],
          item_activity: [itemActivity(1)],
          workspace_activity: [],
          capped: false,
          event_cursor: "snapshot",
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    store.expandAllThreads();
    await vi.waitFor(() => expect(secondPage).toHaveBeenCalledOnce());
    expect(store.isActivityLoading()).toBe(true);
    expect(store.getActivityItems().map((item) => item.id)).toEqual([existing.id, first.id]);

    pending.resolve({ data: { items: [second], capped: false, event_cursor: "snapshot" }, error: null });
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    expect(store.getActivityItems().map((item) => item.id)).toEqual([first.id, second.id]);
  });

  it("keeps the first page of an expansion when a later page fails", async () => {
    const parent = itemActivity(1);
    const repo = { ...parent.repo!, platform_repo_id: 1007 };
    const subject = { ...parent, repo };
    const first = { ...notificationItem("ntf:first", "unread"), repo };
    const second = { ...notificationItem("ntf:second", "read"), repo };
    let unavailable = true;
    const get = vi.fn(async (path: string, options?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      const query = options?.params?.query;
      if (query?.projection === "events") {
        if (query.before === undefined) {
          return {
            data: { items: [first], capped: true, event_cursor: "snapshot", next_cursor: "page-2" },
            error: null,
          };
        }
        if (unavailable) {
          return {
            error: {
              code: "serviceUnavailable",
              detail: "bulk history unavailable",
              title: "Service unavailable",
              type: "about:blank",
            },
            response: new Response(null, { status: 503 }),
          };
        }
        return { data: { items: [second], capped: false, event_cursor: "snapshot" }, error: null };
      }
      const full = query?.projection === "full";
      return {
        data: {
          items: full ? [first] : [],
          item_activity: [subject],
          workspace_activity: [],
          capped: full,
          event_cursor: "snapshot",
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    store.expandAllThreads();
    await vi.waitFor(() => expect(store.getActivityError()).toBe("bulk history unavailable"));
    expect(store.isActivityLoading()).toBe(false);
    expect(store.getActivityItems().map((item) => item.id)).toEqual([first.id]);

    await runtime!.runCommand(store.reconcileActivityEffect(), {
      operation: "refresh after incomplete expansion",
      safeContext: {},
      onFailure: () => {},
    }).exit;
    expect(store.getActivityItems().map((item) => item.id)).toEqual([first.id]);
    expect(store.getActivityError()).toBe("bulk history unavailable");

    unavailable = false;
    store.loadActivity();
    expect(store.getActivityError()).toBeNull();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    expect(store.getActivityItems().map((item) => item.id)).toEqual([first.id, second.id]);
    expect(store.getActivityError()).toBeNull();
  });

  it("clears the expansion error when a refresh finds no matching events", async () => {
    let empty = false;
    const get = vi.fn(async (path: string, options?: { params?: { query?: { projection?: string } } }) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      if (options?.params?.query?.projection === "events") {
        return {
          error: {
            code: "serviceUnavailable",
            detail: "history unavailable",
            title: "Unavailable",
            type: "about:blank",
          },
          response: new Response(null, { status: 503 }),
        };
      }
      return {
        data: {
          items: [],
          item_activity: empty ? [] : [itemActivity(1)],
          workspace_activity: [],
          capped: false,
          event_cursor: empty ? "" : "snapshot",
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    store.expandAllThreads();
    await vi.waitFor(() => expect(store.getActivityError()).toBe("history unavailable"));

    empty = true;
    await runtime!.runCommand(store.reconcileActivityEffect(), {
      operation: "refresh after last matching parent disappears",
      safeContext: {},
      onFailure: () => {},
    }).exit;
    expect(store.getItemActivity()).toEqual([]);
    expect(store.getActivityLoadError()).toBeNull();
  });

  it("atomically replaces edited and deleted events after a failed bulk retry", async () => {
    const staleEditedEvent = notificationItem("ntf:edited-bulk-event", "unread");
    const staleDeletedEvent = notificationItem("ntf:deleted-bulk-event", "unread");
    const refreshedEditedEvent = { ...staleEditedEvent, body_preview: "refreshed body" };
    let bulkReads = 0;
    const get = vi.fn(async (path: string, options?: { params?: { query?: { projection?: string } } }) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      if (options?.params?.query?.projection === "events") {
        bulkReads += 1;
        if (bulkReads === 1) {
          return {
            data: {
              items: [refreshedEditedEvent],
              capped: true,
              event_cursor: "snapshot",
              next_cursor: "page-2",
            },
            error: null,
          };
        }
        if (bulkReads === 2) {
          return {
            error: {
              code: "serviceUnavailable",
              detail: "bulk history unavailable",
              title: "Service unavailable",
              type: "about:blank",
            },
            response: new Response(null, { status: 503 }),
          };
        }
        return {
          data: { items: [refreshedEditedEvent], capped: false, event_cursor: "snapshot" },
          error: null,
        };
      }
      return {
        data: {
          items: [staleEditedEvent, staleDeletedEvent],
          item_activity: [itemActivity(1)],
          workspace_activity: [],
          capped: false,
          event_cursor: "snapshot",
        },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    store.expandAllThreads();
    await vi.waitFor(() => expect(store.getActivityError()).toBe("bulk history unavailable"));
    expect(store.getActivityItems().map((item) => item.id)).toEqual([staleEditedEvent.id, staleDeletedEvent.id]);

    store.expandAllThreads();
    expect(store.getActivityError()).toBeNull();
    await vi.waitFor(() => expect(bulkReads).toBe(3));
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    expect(store.getActivityItems().map((item) => [item.id, item.body_preview])).toEqual([
      [refreshedEditedEvent.id, refreshedEditedEvent.body_preview],
    ]);
  });

  it("discards bulk pages that resolve after the activity scope changes", async () => {
    const staleEvent = { ...notificationItem("ntf:stale-bulk", "unread"), created_at: new Date().toISOString() };
    const freshEvent = { ...notificationItem("ntf:fresh-scope", "unread"), created_at: new Date().toISOString() };
    const pendingBulk = Promise.withResolvers<{
      data: { items: ActivityItem[]; capped: false; event_cursor: string };
      error: null;
    }>();
    const pendingForeground = Promise.withResolvers<{
      data: {
        items: ActivityItem[];
        item_activity: never[];
        workspace_activity: never[];
        capped: false;
        event_cursor: string;
      };
      error: null;
    }>();
    let snapshotReads = 0;
    const get = vi.fn((path: string, options?: { params?: { query?: { projection?: string } } }) => {
      if (path === "/activity/authors") return Promise.resolve({ data: { authors: [] }, error: null });
      if (options?.params?.query?.projection === "events") return pendingBulk.promise;
      snapshotReads += 1;
      if (snapshotReads === 2) return pendingForeground.promise;
      return Promise.resolve({
        data: {
          items: [],
          item_activity: [],
          workspace_activity: [],
          capped: false,
          event_cursor: "snapshot",
        },
        error: null,
      });
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(snapshotReads).toBe(1));

    store.expandAllThreads();
    await vi.waitFor(() =>
      expect(get.mock.calls.some(([, options]) => options?.params?.query?.projection === "events")).toBe(true),
    );
    store.setTimeRange("30d");
    store.loadActivity();
    await vi.waitFor(() => expect(snapshotReads).toBe(2));

    pendingBulk.resolve({ data: { items: [staleEvent], capped: false, event_cursor: "snapshot" }, error: null });
    await new Promise<void>((resolve) => setTimeout(resolve, 0));
    expect(store.isActivityLoading()).toBe(true);
    expect(store.getActivityItems()).toEqual([]);

    pendingForeground.resolve({
      data: {
        items: [freshEvent],
        item_activity: [],
        workspace_activity: [],
        capped: false,
        event_cursor: "snapshot",
      },
      error: null,
    });
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual([freshEvent.id]));

    expect(store.getActivityItems().map((item) => item.id)).toEqual([freshEvent.id]);
  });

  it("reports a failure from the current bulk expansion", async () => {
    const get = vi.fn(async (path: string, options?: { params?: { query?: { projection?: string } } }) => {
      if (path === "/activity/authors") return { data: { authors: [] }, error: null };
      if (options?.params?.query?.projection === "events") {
        return {
          error: {
            code: "serviceUnavailable",
            detail: "bulk activity unavailable",
            title: "Service unavailable",
            type: "about:blank",
          },
          response: new Response(null, { status: 503 }),
        };
      }
      return {
        data: { items: [], item_activity: [], workspace_activity: [], capped: false, event_cursor: "snapshot" },
        error: null,
      };
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    store.expandAllThreads();

    await vi.waitFor(() => expect(store.getActivityError()).toBe("bulk activity unavailable"));
    expect(store.isActivityLoading()).toBe(false);
  });

  it("treats threads as expanded when the collapse default is false", () => {
    const s = makeStore();
    s.hydrateDefaults(settings(false));
    expect(s.getCollapseThreads()).toBe(false);
    expect(s.isThreadItemExpanded("k1")).toBe(true);
  });

  it("collapseAllThreads collapses everything and clears overrides", () => {
    const s = makeStore();
    s.hydrateDefaults(settings(false));
    s.toggleThreadItem("k1");
    expect(s.isThreadItemExpanded("k1")).toBe(false);
    s.collapseAllThreads();
    expect(s.getCollapseThreads()).toBe(true);
    expect(s.isThreadItemExpanded("k1")).toBe(false);
    expect(s.isThreadItemExpanded("k2")).toBe(false);
  });

  it("toggleThreadItem expands a single item when globally collapsed", () => {
    const s = makeStore();
    s.hydrateDefaults(settings(true));
    expect(s.isThreadItemExpanded("k1")).toBe(false);
    s.toggleThreadItem("k1");
    expect(s.isThreadItemExpanded("k1")).toBe(true);
    expect(s.isThreadItemExpanded("k2")).toBe(false);
  });

  it("toggleThreadItem twice returns an item to the global state", () => {
    const s = makeStore();
    s.hydrateDefaults(settings(false));
    s.toggleThreadItem("k1");
    expect(s.isThreadItemExpanded("k1")).toBe(false);
    s.toggleThreadItem("k1");
    expect(s.isThreadItemExpanded("k1")).toBe(true);
  });

  it("writes collapsed to the URL only when it differs from the server default", () => {
    const s = makeStore();
    s.hydrateDefaults(settings(false));
    s.collapseAllThreads();
    expect(new URLSearchParams(window.location.search).get("collapsed")).toBe("1");
    s.expandAllThreads();
    expect(new URLSearchParams(window.location.search).has("collapsed")).toBe(false);
  });

  it("writes collapsed=0 when expanding against a collapsed server default", () => {
    const s = makeStore();
    s.hydrateDefaults(settings(true));
    s.expandAllThreads();
    expect(new URLSearchParams(window.location.search).get("collapsed")).toBe("0");
    s.collapseAllThreads();
    expect(new URLSearchParams(window.location.search).has("collapsed")).toBe(false);
  });

  it("applies collapsed=0 from the URL over a collapsed server default", () => {
    window.history.replaceState(null, "", "/?collapsed=0");
    const s = makeStore();
    s.hydrateDefaults(settings(true));
    s.initializeFromMount();
    expect(s.getCollapseThreads()).toBe(false);
  });

  it("preserves a live collapsed override when settings reload after init", () => {
    window.history.replaceState(null, "", "/?collapsed=0");
    const s = makeStore();
    s.hydrateDefaults(settings(true));
    s.initializeFromMount();
    expect(s.getCollapseThreads()).toBe(false);
    s.hydrateDefaults(settings(true));
    expect(s.getCollapseThreads()).toBe(false);
  });

  it("clears a redundant collapsed param when the default catches up to it", () => {
    window.history.replaceState(null, "", "/?collapsed=1");
    const s = makeStore();
    s.hydrateDefaults(settings(false));
    s.initializeFromMount();
    expect(s.getCollapseThreads()).toBe(true);
    expect(new URLSearchParams(window.location.search).get("collapsed")).toBe("1");

    // The server default changes to match the live override; the now-redundant
    // param is dropped so a later default change is not shadowed by it.
    s.hydrateDefaults(settings(true));
    expect(s.getCollapseThreads()).toBe(true);
    expect(new URLSearchParams(window.location.search).has("collapsed")).toBe(false);

    s.hydrateDefaults(settings(false));
    expect(s.getCollapseThreads()).toBe(false);
  });
});

describe("buildActivityFilterTypes", () => {
  const allItemTypes = new Set(DEFAULT_ACTIVITY_ITEM_TYPES);
  const allEvents = new Set<string>(DEFAULT_EVENT_TYPES);

  it("returns no filter when everything is selected", () => {
    expect(buildActivityFilterTypes(allItemTypes, allEvents, false)).toEqual([]);
  });

  it("drops default-branch and PR commits when Commits is deselected", () => {
    const enabled = new Set(["comment", "review", "force_push"]);
    expect(buildActivityFilterTypes(allItemTypes, enabled, false)).toEqual([
      "new_pr",
      "new_issue",
      "default_branch_force_push",
      "comment",
      "review",
      "force_push",
      "notification",
    ]);
  });

  it("drops default-branch force pushes when the force-push event is deselected", () => {
    const enabled = new Set(["comment", "review", "commit"]);
    expect(buildActivityFilterTypes(allItemTypes, enabled, false)).toEqual([
      "new_pr",
      "new_issue",
      "default_branch_commit",
      "comment",
      "review",
      "commit",
      "notification",
    ]);
  });

  it("excludes all default-branch activity when it is hidden", () => {
    expect(buildActivityFilterTypes(allItemTypes, allEvents, true)).toEqual([
      "new_pr",
      "new_issue",
      "comment",
      "review",
      "commit",
      "force_push",
      "notification",
    ]);
  });

  it("independently controls PR and issue opening events", () => {
    expect(buildActivityFilterTypes(new Set(["issue"]), allEvents, false)).toEqual([
      "new_issue",
      "default_branch_commit",
      "default_branch_force_push",
      "comment",
      "review",
      "force_push",
      "notification",
    ]);
  });

  it("keeps the all-selected shortcut only while notifications stay on", () => {
    expect(buildActivityFilterTypes(allItemTypes, allEvents, false, true)).toEqual([]);
  });

  it("builds an explicit list omitting notifications when they are hidden", () => {
    expect(buildActivityFilterTypes(allItemTypes, allEvents, false, false)).toEqual([
      "new_pr",
      "new_issue",
      "default_branch_commit",
      "default_branch_force_push",
      "comment",
      "review",
      "commit",
      "force_push",
    ]);
  });

  it("gates issue opening rows on comments, the only issue timeline event", () => {
    expect(buildActivityFilterTypes(allItemTypes, new Set(["review"]), true, false)).toEqual(["new_pr", "review"]);
    expect(buildActivityFilterTypes(allItemTypes, new Set(["force_push"]), true, false)).toEqual([
      "new_pr",
      "force_push",
    ]);
    expect(buildActivityFilterTypes(allItemTypes, new Set(["comment"]), true, false)).toEqual([
      "new_pr",
      "new_issue",
      "comment",
    ]);
  });

  it("keeps only notifications when every event filter is deselected", () => {
    expect(buildActivityFilterTypes(allItemTypes, new Set(), false, true)).toEqual(["notification"]);
  });

  it("does not include opening events when only default-branch commits are selected", () => {
    expect(buildActivityFilterTypes(allItemTypes, new Set(["commit"]), false, true)).toEqual([
      "default_branch_commit",
      "commit",
      "notification",
    ]);
  });

  it.each([
    {
      name: "notifications off",
      itemTypes: allItemTypes,
      showNotifications: false,
      expected: ["none"],
    },
    {
      name: "pull requests only",
      itemTypes: new Set<"pr" | "issue">(["pr"]),
      showNotifications: true,
      expected: ["notification"],
    },
    {
      name: "issues only with notifications",
      itemTypes: new Set<"pr" | "issue">(["issue"]),
      showNotifications: true,
      expected: ["notification"],
    },
    {
      name: "issues only without notifications",
      itemTypes: new Set<"pr" | "issue">(["issue"]),
      showNotifications: false,
      expected: ["none"],
    },
  ])("keeps opening events hidden with no event toggles when $name", ({ itemTypes, showNotifications, expected }) => {
    expect(buildActivityFilterTypes(itemTypes, new Set(), false, showNotifications)).toEqual(expected);
  });

  it("supports repository-level commits with both item types hidden", () => {
    expect(buildActivityFilterTypes(new Set(), new Set(["commit"]), false, false)).toEqual([
      "none",
      "default_branch_commit",
    ]);
  });

  it("marks an empty item scope when notifications remain enabled", () => {
    expect(buildActivityFilterTypes(new Set(), new Set(), true, true)).toEqual(["none", "notification"]);
  });

  it("encodes a fully empty selection as an explicit nonmatching filter", () => {
    expect(buildActivityFilterTypes(new Set(), new Set(), true, false)).toEqual(["none"]);
  });
});

describe("buildActivityItemTypeFilter", () => {
  it("keeps repository activity eligible while filtering item-scoped rows before the cap", () => {
    expect(buildActivityItemTypeFilter(new Set(["issue"]))).toEqual(["issue", "repo"]);
    expect(buildActivityItemTypeFilter(new Set())).toEqual(["repo"]);
  });
});

describe("isActivityItemTypeEnabled", () => {
  it("filters PR and issue rows without filtering repository-level rows", () => {
    const issuesOnly = new Set<"pr" | "issue">(["issue"]);
    expect(isActivityItemTypeEnabled("pr", issuesOnly)).toBe(false);
    expect(isActivityItemTypeEnabled("issue", issuesOnly)).toBe(true);
    expect(isActivityItemTypeEnabled("", new Set())).toBe(true);
  });
});

describe("activity store URL hydration", () => {
  it("round trips the selected author", () => {
    window.history.replaceState(null, "", "/?author=Alice");
    const s = makeStore();
    s.initializeFromMount();

    expect(s.getActivityAuthor()).toBe("Alice");
    s.setActivityAuthor(undefined);
    s.syncToURL();
    expect(new URLSearchParams(window.location.search).has("author")).toBe(false);
  });

  it("restores deselected Commits without re-enabling default-branch or PR commits", () => {
    window.history.replaceState(null, "", "/?event_types=comment,review,force_push");
    const s = makeStore();
    s.initializeFromMount();
    expect(s.getActivityFilterTypes()).toEqual([
      "new_pr",
      "new_issue",
      "default_branch_force_push",
      "comment",
      "review",
      "force_push",
      "notification",
    ]);
    expect(new URLSearchParams(window.location.search).get("event_types")).toBe("comment,review,force_push");
    expect(new URLSearchParams(window.location.search).has("types")).toBe(false);
    expect(s.getEnabledEvents().has("commit")).toBe(false);
  });

  it.each([
    {
      name: "the all-items empty-event encoding",
      legacyTypes: "notification",
      expectedItems: ["pr", "issue"],
      expectedEvents: [],
      expectedItemParam: null,
      expectedEventParam: "none",
    },
    {
      name: "a notified commit-only filter",
      legacyTypes: "commit,notification",
      expectedItems: [],
      expectedEvents: ["commit"],
      expectedItemParam: "none",
      expectedEventParam: "commit",
    },
    {
      name: "a manually bookmarked commit-only filter",
      legacyTypes: "commit",
      expectedItems: [],
      expectedEvents: ["commit"],
      expectedItemParam: "none",
      expectedEventParam: "commit",
    },
    {
      name: "an issue-only comment filter",
      legacyTypes: "new_issue,comment,notification",
      expectedItems: ["issue"],
      expectedEvents: ["comment"],
      expectedItemParam: "issue",
      expectedEventParam: "comment",
    },
    {
      name: "a pull-request filter with default-branch commits enabled",
      legacyTypes: "new_pr,default_branch_commit,comment,commit",
      expectedItems: ["pr"],
      expectedEvents: ["comment", "commit"],
      expectedItemParam: "pr",
      expectedEventParam: "comment,commit",
    },
  ])(
    "migrates bookmarked legacy types for $name",
    ({ legacyTypes, expectedItems, expectedEvents, expectedItemParam, expectedEventParam }) => {
      window.history.replaceState(null, "", `/?types=${legacyTypes}`);
      const first = makeStore();
      first.hydrateDefaults(settings(false));
      first.initializeFromMount();

      expect([...first.getEnabledItemTypes()]).toEqual(expectedItems);
      expect([...first.getEnabledEvents()]).toEqual(expectedEvents);
      const normalized = new URLSearchParams(window.location.search);
      expect(normalized.has("types")).toBe(false);
      expect(normalized.get("item_types")).toBe(expectedItemParam);
      expect(normalized.get("event_types")).toBe(expectedEventParam);

      const fresh = makeStore();
      fresh.initializeFromMount();
      expect([...fresh.getEnabledItemTypes()]).toEqual(expectedItems);
      expect([...fresh.getEnabledEvents()]).toEqual(expectedEvents);
    },
  );

  it("normalizes explicit default item and event selections out of the URL", () => {
    window.history.replaceState(null, "", "/?item_types=pr,issue&event_types=comment,review,commit,force_push");
    const s = makeStore();
    s.hydrateDefaults(settings(false));
    s.initializeFromMount();
    expect(s.getActivityFilterTypes()).toEqual([]);
    const normalized = new URLSearchParams(window.location.search);
    expect(normalized.has("item_types")).toBe(false);
    expect(normalized.has("event_types")).toBe(false);
  });

  it.each([
    {
      name: "PRs only",
      itemTypes: "pr",
      eventTypes: "comment",
      expected: ["pr"],
      filterTypes: ["new_pr", "comment", "notification"],
    },
    {
      name: "issues only",
      itemTypes: "issue",
      eventTypes: "comment",
      expected: ["issue"],
      filterTypes: ["new_issue", "comment", "notification"],
    },
    {
      name: "neither item type",
      itemTypes: "none",
      eventTypes: "commit",
      expected: [],
      filterTypes: ["none", "default_branch_commit", "notification"],
    },
  ])("hydrates $name independently from event selections", ({ itemTypes, eventTypes, expected, filterTypes }) => {
    window.history.replaceState(null, "", `/?item_types=${itemTypes}&event_types=${eventTypes}`);
    const s = makeStore();
    s.initializeFromMount();
    expect([...s.getEnabledItemTypes()]).toEqual(expected);
    expect(s.getActivityFilterTypes()).toEqual(filterTypes);
    const normalized = new URLSearchParams(window.location.search);
    expect(normalized.get("item_types")).toBe(itemTypes);
    expect(normalized.get("event_types")).toBe(eventTypes);
    expect(normalized.has("types")).toBe(false);
  });

  it("round trips default item scope with every event toggle disabled after URL normalization", () => {
    window.history.replaceState(null, "", "/?item_types=pr,issue&event_types=none");
    const first = makeStore();
    first.hydrateDefaults(settings(false));
    first.initializeFromMount();

    expect([...first.getEnabledItemTypes()]).toEqual(DEFAULT_ACTIVITY_ITEM_TYPES);
    expect([...first.getEnabledEvents()]).toEqual([]);
    expect(first.getActivityFilterTypes()).toEqual(["notification"]);
    const normalized = new URLSearchParams(window.location.search);
    expect(normalized.has("item_types")).toBe(false);
    expect(normalized.get("event_types")).toBe("none");
    expect(normalized.has("types")).toBe(false);

    const fresh = makeStore();
    fresh.initializeFromMount();
    expect([...fresh.getEnabledItemTypes()]).toEqual(DEFAULT_ACTIVITY_ITEM_TYPES);
    expect([...fresh.getEnabledEvents()]).toEqual([]);
    expect(fresh.getActivityFilterTypes()).toEqual(["notification"]);
  });

  it("round trips item scope independently from the default-branch commit toggle", () => {
    window.history.replaceState(null, "", "/?item_types=issue&event_types=comment,review,force_push");
    const first = makeStore();
    first.initializeFromMount();

    expect([...first.getEnabledItemTypes()]).toEqual(["issue"]);
    expect([...first.getEnabledEvents()]).toEqual(["comment", "review", "force_push"]);
    expect(first.getActivityFilterTypes()).toEqual([
      "new_issue",
      "default_branch_force_push",
      "comment",
      "review",
      "force_push",
      "notification",
    ]);

    const fresh = makeStore();
    fresh.initializeFromMount();
    expect([...fresh.getEnabledItemTypes()]).toEqual(["issue"]);
    expect([...fresh.getEnabledEvents()]).toEqual(["comment", "review", "force_push"]);
  });

  it("round trips a fully empty selection without restoring defaults", () => {
    window.history.replaceState(null, "", "/?item_types=none&event_types=none&notif=0&hide_branch=1");
    const s = makeStore();
    s.initializeFromMount();

    expect([...s.getEnabledItemTypes()]).toEqual([]);
    expect([...s.getEnabledEvents()]).toEqual([]);
    expect(s.getShowNotifications()).toBe(false);
    expect(s.getHideDefaultBranchActivity()).toBe(true);
    expect(s.getActivityFilterTypes()).toEqual(["none"]);
    const normalized = new URLSearchParams(window.location.search);
    expect(normalized.get("item_types")).toBe("none");
    expect(normalized.get("event_types")).toBe("none");
    expect(normalized.has("types")).toBe(false);
  });
});

describe("activity store author candidates", () => {
  it("keeps Bitbucket names ending in bot", () => {
    const s = makeStore();
    s.setBots("exclude");
    const subject = itemActivity(1);
    subject.repo.provider = "bitbucket";
    subject.repo.platform_host = "bitbucket.org";
    subject.item_author = "Jane Talbot";
    expect(activitySubjectVisible(s, subject)).toBe(true);
  });
  it("includes Bitbucket Data Center logins when requiring bots", () => {
    const s = makeStore();
    s.setBots("require");
    const subject = itemActivity(1);
    subject.repo.provider = "bitbucket";
    subject.repo.platform_host = "code.example.com";
    subject.item_author = "build-bot";
    expect(activitySubjectVisible(s, subject)).toBe(true);
  });

  it("shows a restored author name before opening the picker", async () => {
    window.history.replaceState(null, "", "/?author=%7Bone%7D");
    const get = vi.fn<RouteMethod>(async (path) => {
      if (path === "/activity/authors")
        return { data: { authors: ["{one}"], display_names: { "{one}": "Cat Ruiz" } }, error: null };
      return { data: { items: [], capped: false }, error: null };
    });
    const s = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    s.initializeFromMount();
    s.loadActivity();
    await vi.waitFor(() => expect(s.authorLabel("{one}")).toBe("Cat Ruiz"));
  });

  it.each([{ authors: ["Alice"] }, { authors: [] }])(
    "keeps loaded candidates available during same-scope refreshes: $authors",
    async ({ authors }) => {
      const pending = Promise.withResolvers<{ data: { authors: string[] }; error: null }>();
      let refresh = false;
      const get = vi.fn(async (path: string) => {
        if (path === "/activity/authors") {
          return refresh ? pending.promise : { data: { authors }, error: null };
        }
        return { data: { items: [], capped: false }, error: null };
      });
      const s = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });

      s.loadActivityAuthors();
      await vi.waitFor(() => expect(s.isActivityAuthorsLoading()).toBe(false));
      refresh = true;
      s.loadActivityAuthors(true);
      await vi.waitFor(() => expect(get.mock.calls.filter(([path]) => path === "/activity/authors")).toHaveLength(2));

      expect(s.isActivityAuthorsLoading()).toBe(false);
      expect(s.getActivityAuthors()).toEqual(authors);
      pending.resolve({ data: { authors: ["Bob"] }, error: null });
      await vi.waitFor(() => expect(s.getActivityAuthors()).toEqual(["Bob"]));
    },
  );

  it("reads no authors while loading and polling until a picker asks", async () => {
    vi.useFakeTimers();
    const get = vi.fn(async (path: string) => {
      if (path === "/activity/authors") return { data: { authors: ["Alice"] }, error: null };
      return { data: { items: [], capped: false }, error: null };
    });
    const s = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    const authorReads = () => get.mock.calls.filter(([path]) => path === "/activity/authors").length;
    const feedReads = () => get.mock.calls.filter(([path]) => path === "/activity").length;

    s.loadActivity(true);
    await vi.advanceTimersByTimeAsync(0);
    const loadReads = feedReads();
    s.startActivityPolling();
    await vi.advanceTimersByTimeAsync(60_000);
    s.stopActivityPolling();
    expect(feedReads()).toBeGreaterThan(loadReads);
    expect(authorReads()).toBe(0);

    s.loadActivityAuthors();
    await vi.advanceTimersByTimeAsync(0);
    expect(authorReads()).toBe(1);

    s.setTimeRange("30d");
    s.loadActivity();
    await vi.advanceTimersByTimeAsync(0);
    expect(authorReads()).toBe(2);
    vi.useRealTimers();
  });

  it("retains candidates while retrying a failed same-scope refresh", async () => {
    const pending = Promise.withResolvers<{ data: { authors: string[] }; error: null }>();
    const get = vi
      .fn()
      .mockResolvedValueOnce({ data: { authors: ["Alice"] }, error: null })
      .mockResolvedValueOnce({
        error: { detail: "authors unavailable" },
        response: new Response(null, { status: 500 }),
      })
      .mockImplementationOnce(() => pending.promise);
    const s = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    s.loadActivityAuthors();
    await vi.waitFor(() => expect(s.getActivityAuthors()).toEqual(["Alice"]));

    s.loadActivityAuthors(true);
    await vi.waitFor(() => expect(s.getActivityAuthorsError()).toBe("authors unavailable"));
    s.loadActivityAuthors();
    await vi.waitFor(() => expect(get).toHaveBeenCalledTimes(3));
    expect(s.getActivityAuthors()).toEqual(["Alice"]);
    expect(s.isActivityAuthorsLoading()).toBe(false);

    pending.resolve({ data: { authors: ["Alice", "Bob"] }, error: null });
    await vi.waitFor(() => expect(s.getActivityAuthors()).toEqual(["Alice", "Bob"]));
    expect(s.getActivityAuthorsError()).toBeNull();
  });

  it.each(["repo", "range"])("loads fresh candidates when the %s changes", async (scope) => {
    let repo = "github|github.com/acme/widgets";
    const pending = Promise.withResolvers<{ data: { authors: string[] }; error: null }>();
    const get = vi
      .fn()
      .mockResolvedValueOnce({ data: { authors: ["Alice"] }, error: null })
      .mockImplementationOnce(() => pending.promise);
    const s = createActivityStore({ client: { GET: get } as unknown as GeneratedClient, getGlobalRepo: () => repo });
    s.loadActivityAuthors();
    await vi.waitFor(() => expect(s.getActivityAuthors()).toEqual(["Alice"]));

    if (scope === "repo") repo = "github|github.com/acme/tools";
    else s.setTimeRange("30d");
    s.loadActivityAuthors();
    await vi.waitFor(() => expect(get).toHaveBeenCalledTimes(2));
    expect(s.isActivityAuthorsLoading()).toBe(true);
    expect(s.getActivityAuthors()).toEqual([]);

    pending.resolve({ data: { authors: ["Bob"] }, error: null });
    await vi.waitFor(() => expect(s.getActivityAuthors()).toEqual(["Bob"]));
    expect(s.isActivityAuthorsLoading()).toBe(false);
  });

  it("keeps a URL-selected author available when it is absent from the current candidates", () => {
    window.history.replaceState(null, "", "/?author=FormerUser");
    const s = makeStore();
    s.initializeFromMount();

    expect(s.getActivityAuthors()).toEqual(["FormerUser"]);
  });

  it("preserves the selected spelling when a candidate differs only by case", async () => {
    window.history.replaceState(null, "", "/?author=Alice");
    const get = vi.fn<RouteMethod>(async (path) => {
      if (path === "/activity/authors") {
        return { data: { authors: ["ALICE", "Bob"] }, error: null };
      }
      return { data: { items: [], capped: false }, error: null };
    });
    const s = createActivityStore({
      client: { GET: get } as unknown as Parameters<typeof createActivityStore>[0]["client"],
    });
    s.initializeFromMount();

    s.loadActivityAuthors();

    await vi.waitFor(() => expect(s.getActivityAuthors()).toEqual(["Alice", "Bob"]));
    expect(s.getActivityAuthor()).toBe("Alice");
  });

  it("filters the feed by author while candidate requests only use repo and time range", async () => {
    const get = vi.fn<RouteMethod>(async (path) => {
      if (path === "/activity/authors") return { data: { authors: ["Alice"] }, error: null };
      return { data: { items: [], capped: false }, error: null };
    });
    const s = createActivityStore({
      client: { GET: get } as unknown as Parameters<typeof createActivityStore>[0]["client"],
      getGlobalRepo: () => "github|github.com/acme/widget",
    });
    s.setActivityAuthor("Alice");
    s.setActivitySearch("cache");
    s.setActivityFilterTypes(["comment"]);

    s.loadActivityAuthors();
    s.loadActivity();
    await vi.waitFor(() => expect(get.mock.calls.some(([path]) => path === "/activity/authors")).toBe(true));
    await vi.waitFor(() => expect(get.mock.calls.some(([path]) => path === "/activity")).toBe(true));

    const authorCall = get.mock.calls.find(([path]) => path === "/activity/authors");
    expect(authorCall?.[1]).toEqual({
      params: {
        query: {
          repo: "github|github.com/acme/widget",
          since: expect.any(String),
        },
      },
      signal: expect.any(AbortSignal),
    });
    const feedCall = get.mock.calls.find(([path]) => path === "/activity");
    expect(feedCall?.[1]).toEqual({
      params: {
        query: expect.objectContaining({
          author: "Alice",
          search: "cache",
          types: ["comment"],
        }),
      },
      signal: expect.any(AbortSignal),
    });
  });

  it("reports candidate errors independently from feed errors", async () => {
    const get = vi.fn(async (path: string) => {
      if (path === "/activity/authors") {
        return { error: { detail: "authors unavailable" }, response: new Response(null, { status: 500 }) };
      }
      return { data: { items: [], capped: false }, error: null };
    });
    const s = createActivityStore({
      client: { GET: get } as unknown as Parameters<typeof createActivityStore>[0]["client"],
    });

    s.loadActivityAuthors();
    await vi.waitFor(() => expect(s.getActivityAuthorsError()).toBe("authors unavailable"));

    expect(s.getActivityAuthorsError()).toBe("authors unavailable");
    expect(s.getActivityError()).toBeNull();
  });

  it("clears candidates for a new scope and retries that scope after failure", async () => {
    let repo = "github|github.com/acme/widgets";
    let secondScopeFails = true;
    const get = vi.fn(async (path: string) => {
      if (path !== "/activity/authors") {
        return { data: { items: [], capped: false }, error: null };
      }
      if (repo.endsWith("widgets")) {
        return { data: { authors: ["Alice"] }, error: null };
      }
      if (secondScopeFails) {
        return { error: { detail: "authors unavailable" }, response: new Response(null, { status: 500 }) };
      }
      return { data: { authors: ["Bob"] }, error: null };
    });
    const s = createActivityStore({
      client: { GET: get } as unknown as Parameters<typeof createActivityStore>[0]["client"],
      getGlobalRepo: () => repo,
    });

    s.loadActivityAuthors();
    await vi.waitFor(() => expect(s.getActivityAuthors()).toEqual(["Alice"]));

    repo = "github|github.com/acme/tools";
    s.setTimeRange("30d");
    s.loadActivityAuthors();
    await vi.waitFor(() => expect(s.getActivityAuthorsError()).toBe("authors unavailable"));
    expect(s.getActivityAuthors()).toEqual([]);

    secondScopeFails = false;
    s.loadActivityAuthors();
    await vi.waitFor(() => expect(s.getActivityAuthors()).toEqual(["Bob"]));
    expect(s.getActivityAuthorsError()).toBeNull();
    expect(get.mock.calls.filter(([path]) => path === "/activity/authors")).toHaveLength(3);
  });

  it("keeps same-scope candidates through reconciliation without rereading them", async () => {
    let authors = ["Alice"];
    let rows: ActivityItem[] = [];
    const get = vi.fn(async (path: string) => {
      if (path === "/activity/authors") return { data: { authors }, error: null };
      return { data: { items: rows, capped: false }, error: null };
    });
    const s = createActivityStore({
      client: { GET: get } as unknown as Parameters<typeof createActivityStore>[0]["client"],
    });

    s.loadActivityAuthors();
    await vi.waitFor(() => expect(s.getActivityAuthors()).toEqual(["Alice"]));

    authors = ["Alice", "FreshActor"];
    rows = [
      { ...notificationItem("ntf:1", "unread"), item_author: "FreshActor", created_at: new Date().toISOString() },
    ];
    if (runtime === undefined) throw new Error("test runtime was not created");
    await runtime.runCommand(s.reconcileActivityEffect(), {
      operation: "reconcile activity in test",
      safeContext: {},
      onFailure: () => {},
    }).exit;

    expect(s.getActivityItems().map((item) => item.id)).toEqual(["ntf:1"]);
    expect(s.getActivityAuthors()).toEqual(["Alice"]);
    expect(get.mock.calls.filter(([path]) => path === "/activity/authors")).toHaveLength(1);
  });

  it("force-refreshes same-scope candidates with an Activity load", async () => {
    let authors = ["Alice"];
    let feedReads = 0;
    const get = vi.fn(async (path: string) => {
      if (path === "/activity/authors") return { data: { authors }, error: null };
      feedReads += 1;
      return { data: { items: [], capped: false }, error: null };
    });
    const s = createActivityStore({
      client: { GET: get } as unknown as Parameters<typeof createActivityStore>[0]["client"],
    });

    s.loadActivityAuthors();
    await vi.waitFor(() => expect(s.getActivityAuthors()).toEqual(["Alice"]));
    s.loadActivity();
    await vi.waitFor(() => expect(feedReads).toBe(1));

    authors = ["Bob"];
    s.loadActivity(true);
    await vi.waitFor(() => expect(feedReads).toBe(2));
    await vi.waitFor(() => expect(s.getActivityAuthors()).toEqual(["Bob"]));
    expect(get.mock.calls.filter(([path]) => path === "/activity/authors")).toHaveLength(2);
  });

  it("replaces an in-flight same-scope author refresh during a foreground activity load", async () => {
    type ActivityResponse = { data: { items: never[]; capped: false }; error: null };

    let activityRequests = 0;
    let authorRequests = 0;
    let resolveReconciliation!: (response: ActivityResponse) => void;
    const pendingReconciliation = new Promise<ActivityResponse>((resolve) => {
      resolveReconciliation = resolve;
    });
    const get = vi.fn((path: string, options?: { signal?: AbortSignal }) => {
      if (path === "/activity/authors") {
        authorRequests += 1;
        if (authorRequests === 1) return Promise.resolve({ data: { authors: ["Alice"] }, error: null });
        if (authorRequests > 2) {
          return Promise.resolve({ data: { authors: ["Bob"] }, error: null });
        }
        return new Promise((_, reject) => {
          options?.signal?.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")), {
            once: true,
          });
        });
      }

      activityRequests += 1;
      if (activityRequests === 1) return pendingReconciliation;
      return Promise.resolve({ data: { items: [], capped: false }, error: null });
    });
    const s = createActivityStore({
      client: { GET: get } as unknown as Parameters<typeof createActivityStore>[0]["client"],
    });

    if (runtime === undefined) throw new Error("test runtime was not created");
    // A picker has asked, so the reconcile rereads authors for the new range.
    s.loadActivityAuthors();
    await vi.waitFor(() => expect(s.getActivityAuthors()).toEqual(["Alice"]));
    s.setTimeRange("30d");
    const reconciliation = runtime.runCommand(s.reconcileActivityEffect(), {
      operation: "reconcile activity in test",
      safeContext: {},
      onFailure: () => {},
    });
    await vi.waitFor(() => {
      expect(activityRequests).toBe(1);
      expect(authorRequests).toBe(2);
      expect(s.isActivityAuthorsLoading()).toBe(true);
    });

    s.loadActivity();
    await vi.waitFor(() => {
      expect(activityRequests).toBe(2);
      expect(authorRequests).toBe(3);
    });
    resolveReconciliation({ data: { items: [], capped: false }, error: null });
    await reconciliation.exit;

    await vi.waitFor(() => expect(s.isActivityAuthorsLoading()).toBe(false));
    await vi.waitFor(() => expect(s.getActivityAuthors()).toEqual(["Bob"]));
    expect(authorRequests).toBe(3);
  });
});

describe("activity store projection scope", () => {
  it("keeps the scroll scope when page depth grows and changes it for filters", () => {
    const store = createActivityStore({ client: fakeClient });
    store.setActivityPageLimit(30);
    const scope = store.getActivityScopeKey();
    store.setActivityPageLimit(60);
    expect(store.getActivityScopeKey()).toBe(scope);
    store.setActivitySearch("review");
    expect(store.getActivityScopeKey()).not.toBe(scope);
  });

  it("clears a foreground error when same-scope reconciliation succeeds", async () => {
    const pendingReconciliation = Promise.withResolvers<{
      data: { items: ActivityItem[]; capped: boolean };
      error: null;
    }>();
    const freshItem = notificationItem("ntf:fresh", "unread");
    let feedReads = 0;
    const get = vi.fn((path: string) => {
      if (path === "/activity/authors") return Promise.resolve({ data: { authors: [] }, error: null });
      feedReads += 1;
      if (feedReads === 1) return pendingReconciliation.promise;
      return Promise.resolve({
        error: {
          code: "serviceUnavailable",
          detail: "activity temporarily unavailable",
          title: "Service unavailable",
          type: "about:blank",
        },
        response: new Response(null, { status: 503 }),
      });
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });

    if (runtime === undefined) throw new Error("test runtime was not created");
    const reconciliation = runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile activity in test",
      safeContext: {},
      onFailure: () => {},
    });
    await vi.waitFor(() => expect(feedReads).toBe(1));

    store.loadActivity();
    await vi.waitFor(() => expect(store.getActivityError()).toBe("activity temporarily unavailable"));

    pendingReconciliation.resolve({ data: { items: [freshItem], capped: false }, error: null });
    await reconciliation.exit;

    expect(store.getActivityItems()).toEqual([freshItem]);
    expect(store.getActivityError()).toBeNull();
  });

  it("rejects an older unfiltered reconciliation after an Involves me load fails", async () => {
    const pendingReconciliation = Promise.withResolvers<{
      data: { items: ActivityItem[]; capped: boolean };
      error: null;
    }>();
    const staleItem = notificationItem("ntf:stale", "unread");
    let feedReads = 0;
    const get = vi.fn((path: string, options?: { params?: { query?: { involves_me?: boolean } } }) => {
      if (path === "/activity/authors") return Promise.resolve({ data: { authors: [] }, error: null });
      feedReads += 1;
      if (feedReads === 1) {
        expect(options?.params?.query?.involves_me).toBeUndefined();
        return pendingReconciliation.promise;
      }
      expect(options?.params?.query?.involves_me).toBe(true);
      return Promise.resolve({
        error: {
          code: "validationError",
          detail: "filtered activity unavailable",
          title: "Invalid request",
          type: "about:blank",
        },
        response: new Response(null, { status: 400 }),
      });
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });

    if (runtime === undefined) throw new Error("test runtime was not created");
    const reconciliation = runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile activity in test",
      safeContext: {},
      onFailure: () => {},
    });
    await vi.waitFor(() => expect(feedReads).toBe(1));

    store.setInvolvesMe("require");
    store.loadActivity();
    await vi.waitFor(() => expect(store.getActivityError()).toBe("filtered activity unavailable"));

    pendingReconciliation.resolve({ data: { items: [staleItem], capped: false }, error: null });
    await reconciliation.exit;

    expect(store.getActivityItems()).toEqual([]);
  });

  it("rejects an older collapsed reconciliation after a full projection load fails", async () => {
    const pendingReconciliation = Promise.withResolvers<{
      data: { items: ActivityItem[]; capped: boolean };
      error: null;
    }>();
    const staleItem = notificationItem("ntf:stale-collapsed", "unread");
    let feedReads = 0;
    const get = vi.fn((path: string, options?: { params?: { query?: { projection?: string } } }) => {
      if (path === "/activity/authors") return Promise.resolve({ data: { authors: [] }, error: null });
      feedReads += 1;
      if (feedReads === 1) {
        expect(options?.params?.query?.projection).toBe("collapsed");
        return pendingReconciliation.promise;
      }
      expect(options?.params?.query?.projection).toBe("full");
      return Promise.resolve({
        error: {
          code: "serviceUnavailable",
          detail: "full activity unavailable",
          title: "Service unavailable",
          type: "about:blank",
        },
        response: new Response(null, { status: 503 }),
      });
    });
    const store = createActivityStore({ client: { GET: get } as unknown as GeneratedClient });
    store.hydrateDefaults(settings(true));

    if (runtime === undefined) throw new Error("test runtime was not created");
    const reconciliation = runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile collapsed activity in test",
      safeContext: {},
      onFailure: () => {},
    });
    await vi.waitFor(() => expect(feedReads).toBe(1));

    store.setViewMode("flat");
    store.loadActivity();
    await vi.waitFor(() => expect(store.getActivityError()).toBe("full activity unavailable"));

    pendingReconciliation.resolve({ data: { items: [staleItem], capped: false }, error: null });
    await reconciliation.exit;

    expect(store.getActivityItems()).toEqual([]);
  });
});

describe("activity store notification visibility", () => {
  it("shows notifications by default and persists hiding them via the notif param", () => {
    const s = makeStore();
    s.initializeFromMount();
    expect(s.getShowNotifications()).toBe(true);
    // Default-on, all-selected: no explicit type filter at all.
    expect(s.getActivityFilterTypes()).toEqual([]);
    expect(new URLSearchParams(window.location.search).has("notif")).toBe(false);

    s.setShowNotifications(false);
    s.setActivityFilterTypes(
      buildActivityFilterTypes(s.getEnabledItemTypes(), s.getEnabledEvents(), s.getHideDefaultBranchActivity(), false),
    );
    s.syncToURL();
    expect(new URLSearchParams(window.location.search).get("notif")).toBe("0");
    // Hiding notifications sends the explicit non-notification list.
    expect(s.getActivityFilterTypes()).not.toContain("notification");

    const next = makeStore();
    next.initializeFromMount();
    expect(next.getShowNotifications()).toBe(false);
    expect(next.getActivityFilterTypes()).not.toContain("notification");
  });
});

describe("activity store default-branch visibility", () => {
  it("shows default-branch activity by default and persists the hide flag", () => {
    const s = makeStore();
    s.initializeFromMount();
    expect(s.getHideDefaultBranchActivity()).toBe(false);

    s.setHideDefaultBranchActivity(true);
    s.syncToURL();
    expect(new URLSearchParams(window.location.search).get("hide_branch")).toBe("1");

    const next = makeStore();
    next.hydrateDefaults(settings(false));
    next.initializeFromMount();
    expect(next.getHideDefaultBranchActivity()).toBe(true);

    next.setHideDefaultBranchActivity(false);
    next.syncToURL();
    expect(new URLSearchParams(window.location.search).has("hide_branch")).toBe(false);
  });

  it("keeps the Commits toggle enabled while default-branch activity is hidden", () => {
    window.history.replaceState(null, "", "/?hide_branch=1&notif=0");
    const first = makeStore();
    first.initializeFromMount();
    expect(first.getEnabledEvents().has("commit")).toBe(true);
    expect(first.getActivityFilterTypes()).not.toContain("default_branch_commit");

    const fresh = makeStore();
    fresh.initializeFromMount();
    expect(fresh.getEnabledEvents().has("commit")).toBe(true);
    fresh.setHideDefaultBranchActivity(false);
    fresh.syncToURL();
    expect(fresh.getActivityFilterTypes()).toContain("default_branch_commit");
  });

  it("migrates a legacy hidden-branch URL without disabling the Commits toggle", () => {
    window.history.replaceState(
      null,
      "",
      "/?types=new_pr,new_issue,comment,review,commit,force_push,notification&hide_branch=1",
    );
    const first = makeStore();
    first.hydrateDefaults(settings(false));
    first.initializeFromMount();

    expect(first.getHideDefaultBranchActivity()).toBe(true);
    expect(first.getEnabledEvents()).toEqual(new Set(DEFAULT_EVENT_TYPES));
    const normalized = new URLSearchParams(window.location.search);
    expect(normalized.has("types")).toBe(false);
    expect(normalized.has("event_types")).toBe(false);
    expect(normalized.get("hide_branch")).toBe("1");

    const fresh = makeStore();
    fresh.initializeFromMount();
    expect(fresh.getEnabledEvents()).toEqual(new Set(DEFAULT_EVENT_TYPES));
  });

  it("drops a stale default-branch token when the legacy Commits toggle is absent", () => {
    window.history.replaceState(
      null,
      "",
      "/?types=new_pr,new_issue,default_branch_commit,comment,review,force_push,notification&hide_branch=1",
    );
    const first = makeStore();
    first.initializeFromMount();

    expect(first.getHideDefaultBranchActivity()).toBe(true);
    expect(first.getEnabledEvents()).toEqual(new Set(["comment", "review", "force_push"]));
    const normalized = new URLSearchParams(window.location.search);
    expect(normalized.has("types")).toBe(false);
    expect(normalized.get("event_types")).toBe("comment,review,force_push");
    expect(normalized.get("hide_branch")).toBe("1");

    const fresh = makeStore();
    fresh.initializeFromMount();
    expect(fresh.getEnabledEvents()).toEqual(new Set(["comment", "review", "force_push"]));
  });
});

describe("activity store commit roll-up", () => {
  it("shows individual commits by default and persists the URL override for rolled-up commits", () => {
    const s = makeStore();
    s.initializeFromMount();
    expect(s.getRollUpCommits()).toBe(false);

    s.setRollUpCommits(true);
    s.syncToURL();
    expect(new URLSearchParams(window.location.search).get("rollup_commits")).toBe("1");

    const next = makeStore();
    next.hydrateDefaults(settings(false));
    next.initializeFromMount();
    expect(next.getRollUpCommits()).toBe(true);

    next.setRollUpCommits(false);
    next.syncToURL();
    expect(new URLSearchParams(window.location.search).has("rollup_commits")).toBe(false);
  });
});

function notificationItem(id: string, state: "unread" | "read"): ActivityItem {
  return {
    id,
    cursor: id,
    activity_type: "notification",
    item_type: "pr",
    item_number: 1,
    item_state: state,
    body_preview: "review_requested",
    repo_owner: "acme",
    repo_name: "widgets",
    platform_host: "github.com",
  } as unknown as ActivityItem;
}

describe("notificationDbId", () => {
  it("parses ntf-source ids and rejects everything else", () => {
    expect(notificationDbId("ntf:42")).toBe(42);
    expect(notificationDbId("pr:1")).toBeNull();
    expect(notificationDbId("ntf:0")).toBeNull();
    expect(notificationDbId("ntf:-3")).toBeNull();
    expect(notificationDbId("ntf:abc")).toBeNull();
    expect(notificationDbId("ntf:")).toBeNull();
  });
});

describe("activity store markNotificationSeen", () => {
  function storeWith(post: ReturnType<typeof vi.fn>) {
    const client = {
      GET: async () => ({ data: { items: [notificationItem("ntf:42", "unread")], capped: false }, error: null }),
      POST: post,
    } as unknown as GeneratedClient;
    return createActivityStore({ client });
  }

  it("flips the row to read and queues the upstream GitHub read", async () => {
    const post = vi.fn(async () => ({ data: { queued: [42], succeeded: [], failed: [] }, error: null }));
    const s = storeWith(post);
    s.loadActivity();
    await vi.waitFor(() => expect(s.isActivityLoading()).toBe(false));
    expect(s.getActivityItems()[0]!.item_state).toBe("unread");

    const result = s.markNotificationSeen(s.getActivityItems()[0]!);

    expect(result).toBeUndefined();
    await vi.waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    expect(post).toHaveBeenCalledWith("/notifications/read", {
      body: { ids: [42] },
      signal: expect.any(AbortSignal),
    });
    expect(s.getActivityItems()[0]!.item_state).toBe("read");
  });

  it("rolls back the optimistic flip when the request fails", async () => {
    const post = vi.fn(async () => ({ error: { detail: "boom" }, response: new Response(null, { status: 500 }) }));
    const s = storeWith(post);
    s.loadActivity();
    await vi.waitFor(() => expect(s.isActivityLoading()).toBe(false));

    const result = s.markNotificationSeen(s.getActivityItems()[0]!);

    expect(result).toBeUndefined();
    await vi.waitFor(() => expect(s.getActivityItems()[0]!.item_state).toBe("unread"));
    expect(s.getActivityItems()[0]!.item_state).toBe("unread");
    expect(getFlash()).toMatchObject({ message: "boom", tone: "danger" });
  });

  it("rolls back when the bulk response reports the id as failed despite a 200", async () => {
    const post = vi.fn(async () => ({
      data: { succeeded: [], queued: [], failed: [{ id: 42, error: "not found" }] },
      error: null,
    }));
    const s = storeWith(post);
    s.loadActivity();
    await vi.waitFor(() => expect(s.isActivityLoading()).toBe(false));

    const result = s.markNotificationSeen(s.getActivityItems()[0]!);

    expect(result).toBeUndefined();
    await vi.waitFor(() => expect(s.getActivityItems()[0]!.item_state).toBe("unread"));
    expect(s.getActivityItems()[0]!.item_state).toBe("unread");
    expect(getFlash()).toMatchObject({ message: "Failed to mark notification as read.", tone: "danger" });
  });

  it("does not let an older failed acknowledgement roll back a newer read", async () => {
    const first = Promise.withResolvers<{
      error: { detail: string };
      response: Response;
    }>();
    const post = vi
      .fn()
      .mockReturnValueOnce(first.promise)
      .mockResolvedValue({ data: { queued: [42], succeeded: [], failed: [] }, error: null });
    const s = storeWith(post);
    s.loadActivity();
    await vi.waitFor(() => expect(s.isActivityLoading()).toBe(false));

    s.markNotificationSeen(s.getActivityItems()[0]!);
    await vi.waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    s.markNotificationSeen(s.getActivityItems()[0]!);
    first.resolve({ error: { detail: "boom" }, response: new Response(null, { status: 500 }) });

    await vi.waitFor(() => expect(post).toHaveBeenCalledTimes(2));
    await vi.waitFor(() => expect(s.getActivityItems()[0]!.item_state).toBe("read"));
  });

  it("does not let an activity read started before acknowledgement restore unread state", async () => {
    const olderRead = Promise.withResolvers<{
      data: { items: ActivityItem[]; capped: boolean };
      error: null;
    }>();
    let feedReads = 0;
    const get = vi.fn((path: string) => {
      if (path === "/activity/authors") return Promise.resolve({ data: { authors: [] }, error: null });
      feedReads++;
      if (feedReads === 1) {
        return Promise.resolve({
          data: { items: [notificationItem("ntf:42", "unread")], capped: false },
          error: null,
        });
      }
      return olderRead.promise;
    });
    const post = vi.fn().mockResolvedValue({
      data: { queued: [42], succeeded: [], failed: [] },
      error: null,
    });
    const s = createActivityStore({ client: { GET: get, POST: post } as unknown as GeneratedClient });
    s.loadActivity();
    await vi.waitFor(() => expect(s.isActivityLoading()).toBe(false));

    s.loadActivity();
    await vi.waitFor(() => expect(feedReads).toBe(2));
    s.markNotificationSeen(s.getActivityItems()[0]!);
    await vi.waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    olderRead.resolve({ data: { items: [notificationItem("ntf:42", "unread")], capped: false }, error: null });

    await vi.waitFor(() => expect(s.isActivityLoading()).toBe(false));
    expect(s.getActivityItems()[0]!.item_state).toBe("read");
  });

  it("keeps the acknowledgement authoritative over a read started while the mutation is pending", async () => {
    const pendingRead = Promise.withResolvers<{
      data: { items: ActivityItem[]; capped: boolean };
      error: null;
    }>();
    const acknowledgement = Promise.withResolvers<{
      data: { queued: number[]; succeeded: number[]; failed: never[] };
      error: null;
    }>();
    let feedReads = 0;
    const get = vi.fn((path: string) => {
      if (path === "/activity/authors") return Promise.resolve({ data: { authors: [] }, error: null });
      feedReads++;
      if (feedReads === 1) {
        return Promise.resolve({
          data: { items: [notificationItem("ntf:42", "unread")], capped: false },
          error: null,
        });
      }
      return pendingRead.promise;
    });
    const post = vi.fn(() => acknowledgement.promise);
    const s = createActivityStore({ client: { GET: get, POST: post } as unknown as GeneratedClient });
    s.loadActivity();
    await vi.waitFor(() => expect(s.isActivityLoading()).toBe(false));

    s.markNotificationSeen(s.getActivityItems()[0]!);
    await vi.waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    s.loadActivity();
    await vi.waitFor(() => expect(feedReads).toBe(2));
    acknowledgement.resolve({ data: { queued: [42], succeeded: [], failed: [] }, error: null });
    await vi.waitFor(() => expect(s.getActivityItems()[0]!.item_state).toBe("read"));
    pendingRead.resolve({ data: { items: [notificationItem("ntf:42", "unread")], capped: false }, error: null });

    await vi.waitFor(() => expect(s.isActivityLoading()).toBe(false));
    expect(s.getActivityItems()[0]!.item_state).toBe("read");
  });

  it("ignores rows that are not notification feed rows", async () => {
    const post = vi.fn(async () => ({ data: { queued: [], succeeded: [], failed: [] }, error: null }));
    const s = storeWith(post);
    s.loadActivity();
    await vi.waitFor(() => expect(s.isActivityLoading()).toBe(false));

    const result = s.markNotificationSeen({ ...s.getActivityItems()[0]!, id: "pr:7" });

    expect(result).toBeUndefined();
    expect(post).not.toHaveBeenCalled();
  });
});

describe("activity polling recovery", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  const bug = { name: "bug", color: "d73a4a", is_default: false };
  const wontfix = { name: "wontfix", color: "ffffff", is_default: false };
  it.each([
    ["updated", "current-parent-author", "current-parent-author"],
    ["missing", undefined, "old-parent-author"],
  ])("reconciles retained item events with parent author %s", async (_label, parentAuthor, expectedAuthor) => {
    const now = new Date().toISOString();
    // A parent that has moved on keeps only "bug"; a parent with nothing new has no labels.
    const parentLabels = parentAuthor ? [bug] : undefined;
    const retained = {
      id: "pre:7",
      cursor: "pre:7",
      activity_type: "comment",
      activity_url: "https://github.com/acme/widgets/pull/7#issuecomment-42",
      author: "event-author",
      body_preview: "Existing comment",
      created_at: now,
      item_author: "old-parent-author",
      item_number: 7,
      item_state: "open",
      item_title: "Old title",
      item_type: "pr",
      item_url: "https://github.com/acme/widgets/pull/7",
      platform_host: "github.com",
      repo_owner: "acme",
      repo_name: "widgets",
      repo: {
        provider: "github",
        platform_host: "github.com",
        platform_repo_id: 1013,
        owner: "acme",
        name: "widgets",
        repo_path: "acme/widgets",
      },
      workspace: { id: "old-workspace", status: "ready" },
      labels: [bug, wontfix],
    } as ActivityItem;
    const retainedNotification = {
      ...retained,
      id: "ntf:7",
      cursor: "ntf:7",
      activity_type: "notification",
      activity_url: "https://github.com/acme/widgets/pull/7",
      item_state: "unread",
    } as ActivityItem;
    const renamed = {
      activity_at: now,
      item_author: parentAuthor,
      item_number: 7,
      item_state: "merged",
      item_title: "Current title",
      item_type: "pr",
      item_url: "https://github.com/acme/widgets-renamed/pull/7",
      platform_host: "github.com",
      repo_owner: "acme",
      repo_name: "widgets-renamed",
      repo: {
        provider: "github",
        platform_host: "github.com",
        platform_repo_id: 1013,
        owner: "acme",
        name: "widgets-renamed",
        repo_path: "acme/widgets-renamed",
      },
      workspace: { id: "current-workspace", status: "ready" },
      head_repo_kind: "fork",
      ...(parentLabels ? { labels: parentLabels } : {}),
    } as ActivitySubject;
    const replacement = {
      ...renamed,
      item_title: "Replacement title",
      item_url: "https://github.com/acme/widgets/pull/7",
      repo_name: "widgets",
      repo: {
        ...renamed.repo,
        platform_repo_id: 1012,
        name: "widgets",
        repo_path: "acme/widgets",
      },
    } as ActivitySubject;
    let feedReads = 0;
    const client = {
      GET: vi.fn(async (path: string) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        feedReads += 1;
        if (feedReads === 1) {
          return {
            data: { items: [retained, retainedNotification], capped: false, event_cursor: retained.cursor },
            error: null,
          };
        }
        return {
          data: { items: [], item_activity: [renamed, replacement], capped: false, event_cursor: retained.cursor },
          error: null,
        };
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.setViewMode("threaded");
    store.loadActivity();
    await vi.waitFor(() => expect(store.getActivityItems()).toEqual([retained, retainedNotification]));

    if (runtime === undefined) throw new Error("test runtime was not created");
    await runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile activity in test",
      safeContext: {},
      onFailure: () => {},
    }).exit;

    await vi.waitFor(() =>
      expect(store.getActivityItems().map((item) => item.repo.repo_path)).toEqual([
        "acme/widgets-renamed",
        "acme/widgets-renamed",
      ]),
    );
    const reconciledEvent = store.getActivityItems().find((item) => item.id === retained.id);
    const reconciledNotification = store.getActivityItems().find((item) => item.id === retainedNotification.id);
    expect(reconciledEvent).toEqual(
      expect.objectContaining({
        activity_url: retained.activity_url,
        author: "event-author",
        item_author: expectedAuthor,
        item_state: "merged",
        item_title: "Current title",
        item_url: "https://github.com/acme/widgets-renamed/pull/7",
        platform_host: "github.com",
        repo_owner: "acme",
        repo_name: "widgets-renamed",
        repo: renamed.repo,
        workspace: renamed.workspace,
      }),
    );
    // The parent's labels replace the event's old ones, and a parent with none clears them.
    expect(reconciledEvent?.labels).toEqual(parentLabels);
    // A parent classified as a fork after the event loaded passes that on, so From fork filters it.
    expect(reconciledEvent?.head_repo_kind).toBe("fork");
    expect(reconciledNotification).toEqual(
      expect.objectContaining({
        activity_url: renamed.item_url,
        item_url: renamed.item_url,
        repo: renamed.repo,
      }),
    );
  });

  it("replaces the feed on the scheduled full poll so cursor-behind activity becomes visible", async () => {
    vi.useFakeTimers();
    const now = new Date().toISOString();
    const stale = { ...notificationItem("ntf:stale", "unread"), created_at: now, item_type: "", item_number: 0 };
    const persistedBehindCursor = {
      ...notificationItem("ntf:persisted", "unread"),
      created_at: now,
      item_type: "",
      item_number: 0,
    };
    let feedReads = 0;
    const client = {
      GET: vi.fn(async (path: string) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        feedReads += 1;
        if (feedReads === 1)
          return { data: { items: [stale], capped: false, event_cursor: stale.cursor }, error: null };
        if (feedReads <= 4) return { data: { items: [], capped: false, event_cursor: stale.cursor }, error: null };
        if (feedReads === 5)
          return {
            data: { items: [persistedBehindCursor], capped: false, event_cursor: persistedBehindCursor.cursor },
            error: null,
          };
        throw new Error(`unexpected activity request ${feedReads}`);
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.loadActivity();
    await vi.waitFor(() => expect(store.getActivityItems()).toEqual([stale]));

    store.startActivityPolling();
    await vi.advanceTimersByTimeAsync(45_000);
    await vi.waitFor(() => expect(feedReads).toBe(5));

    expect(store.getActivityItems()).toEqual([persistedBehindCursor]);
  });

  it("clears a foreground error when a replacement poll succeeds afterward", async () => {
    const pendingPoll = Promise.withResolvers<{
      data: { items: ActivityItem[]; capped: boolean; event_cursor?: string };
      error: null;
    }>();
    const initial = notificationItem("ntf:initial", "unread");
    const replacement = notificationItem("ntf:replacement", "unread");
    let feedReads = 0;
    const client = {
      GET: vi.fn((path: string) => {
        if (path === "/activity/authors") return Promise.resolve({ data: { authors: [] }, error: null });
        feedReads += 1;
        if (feedReads === 1)
          return Promise.resolve({
            data: { items: [initial], capped: false, event_cursor: initial.cursor },
            error: null,
          });
        if (feedReads === 2) return pendingPoll.promise;
        if (feedReads === 3) {
          return Promise.resolve({
            error: {
              code: "serviceUnavailable",
              detail: "activity temporarily unavailable",
              title: "Service unavailable",
              type: "about:blank",
            },
            response: new Response(null, { status: 503 }),
          });
        }
        if (feedReads === 4) {
          return Promise.resolve({
            data: { items: [replacement], capped: false, event_cursor: replacement.cursor },
            error: null,
          });
        }
        throw new Error(`unexpected activity request ${feedReads}`);
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.hydrateDefaults(settings(false));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual([initial.id]));

    store.startActivityPolling();
    await vi.waitFor(() => expect(feedReads).toBe(2));
    store.loadActivity();
    await vi.waitFor(() => expect(store.getActivityError()).toBe("activity temporarily unavailable"));

    pendingPoll.resolve({ data: { items: [], capped: true, event_cursor: initial.cursor }, error: null });

    await vi.waitFor(() => expect(store.getActivityItems()).toEqual([replacement]));
    expect(store.getActivityError()).toBeNull();
  });

  it("does not reread same-scope author candidates while polling", async () => {
    vi.useFakeTimers();
    let feedReads = 0;
    const row = { ...notificationItem("ntf:1", "unread"), item_author: "Alice", created_at: new Date().toISOString() };
    const fresh = { ...notificationItem("ntf:2", "unread"), item_author: "Bob", created_at: new Date().toISOString() };
    const get = vi.fn<RouteMethod>(async (path) => {
      if (path === "/activity/authors") return { data: { authors: ["Alice"] }, error: null };
      feedReads += 1;
      const items = feedReads === 1 ? [row] : [fresh, row];
      return { data: { items, capped: false, event_cursor: fresh.cursor }, error: null };
    });
    const client = { GET: get };
    const authorReads = () => get.mock.calls.filter(([path]) => path === "/activity/authors").length;
    const store = createActivityStore({ client });
    store.loadActivityAuthors();
    await vi.waitFor(() => expect(store.getActivityAuthors()).toEqual(["Alice"]));
    store.loadActivity();
    await vi.waitFor(() => expect(feedReads).toBe(1));

    store.startActivityPolling();
    // Four polls include the authoritative refresh and an appended author.
    await vi.advanceTimersByTimeAsync(60_000);
    await vi.waitFor(() => expect(feedReads).toBeGreaterThanOrEqual(5));
    expect(store.getActivityItems().map((item) => item.id)).toEqual(["ntf:2", "ntf:1"]);
    expect(authorReads()).toBe(1);
  });

  it("does not project a poll started before a newer foreground search", async () => {
    const pendingPoll = Promise.withResolvers<{
      data: { items: ActivityItem[]; capped: boolean; event_cursor?: string };
      error: null;
    }>();
    const pollReturned = Promise.withResolvers<void>();
    const now = new Date().toISOString();
    const initial = { ...notificationItem("ntf:1", "unread"), created_at: now };
    const stalePollItem = { ...notificationItem("ntf:2", "unread"), created_at: now };
    const foregroundItem = { ...notificationItem("ntf:3", "unread"), created_at: now };
    let feedReads = 0;
    const client = {
      GET: vi.fn(async (path: string) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        feedReads += 1;
        if (feedReads === 1)
          return { data: { items: [initial], capped: false, event_cursor: initial.cursor }, error: null };
        if (feedReads === 2) {
          const response = await pendingPoll.promise;
          pollReturned.resolve();
          return response;
        }
        if (feedReads === 3)
          return { data: { items: [foregroundItem], capped: false, event_cursor: foregroundItem.cursor }, error: null };
        throw new Error(`unexpected activity request ${feedReads}`);
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.loadActivity();
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual(["ntf:1"]));

    store.startActivityPolling();
    await vi.waitFor(() => expect(feedReads).toBe(2));
    store.setActivitySearch("new selection");
    store.loadActivity();
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual(["ntf:3"]));

    pendingPoll.resolve({
      data: { items: [stalePollItem], capped: false, event_cursor: stalePollItem.cursor },
      error: null,
    });
    await pollReturned.promise;
    await new Promise<void>((resolve) => setTimeout(resolve, 0));

    expect(store.getActivityItems().map((item) => item.id)).toEqual(["ntf:3"]);
  });

  it("clears loading after an empty-feed poll reload fails", async () => {
    let feedReads = 0;
    const client = {
      GET: vi.fn(async (path: string) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        feedReads += 1;
        if (feedReads === 1) return { data: { items: [], capped: false } };
        return {
          error: {
            code: "validationError",
            detail: "activity unavailable",
            title: "Invalid request",
            type: "about:blank",
          },
          response: new Response(null, { status: 400 }),
        };
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    store.startActivityPolling();
    await vi.waitFor(() => expect(feedReads).toBe(2));

    expect(store.isActivityLoading()).toBe(false);
  });

  it("clears loading after a capped poll reload fails", async () => {
    let feedReads = 0;
    const client = {
      GET: vi.fn(async (path: string) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        feedReads += 1;
        if (feedReads === 1)
          return { data: { items: [notificationItem("ntf:42", "unread")], capped: false, event_cursor: "ntf:42" } };
        if (feedReads === 2) return { data: { items: [], capped: true, event_cursor: "ntf:42" } };
        return {
          error: {
            code: "validationError",
            detail: "activity unavailable",
            title: "Invalid request",
            type: "about:blank",
          },
          response: new Response(null, { status: 400 }),
        };
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));

    store.startActivityPolling();
    await vi.waitFor(() => expect(feedReads).toBe(3));

    expect(store.isActivityLoading()).toBe(false);
  });

  it("drops cached events whose parents are absent from an uncapped authoritative snapshot", async () => {
    const initial = {
      ...notificationItem("ntf:42", "unread"),
      created_at: new Date().toISOString(),
      repo: {
        provider: "github",
        platform_host: "github.com",
        platform_repo_id: 1011,
        owner: "acme",
        name: "widgets",
        repo_path: "acme/widgets",
      },
    } as ActivityItem;
    let feedReads = 0;
    const client = {
      GET: vi.fn(async (path: string) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        feedReads += 1;
        if (feedReads === 1) {
          return {
            data: {
              items: [initial],
              item_activity: [
                {
                  ...itemActivity(1),
                  repo: {
                    provider: "github",
                    platform_host: "github.com",
                    platform_repo_id: 1011,
                    owner: "acme",
                    name: "widgets",
                    repo_path: "acme/widgets",
                  },
                },
              ],
              item_activity_capped: false,
              capped: false,
              event_cursor: initial.cursor,
            },
            error: null,
          };
        }
        return {
          data: {
            items: [],
            item_activity: [],
            item_activity_capped: false,
            capped: false,
            event_cursor: initial.cursor,
          },
          error: null,
        };
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.loadActivity();
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual([initial.id]));

    if (runtime === undefined) throw new Error("test runtime was not created");
    await runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile activity in test",
      safeContext: {},
      onFailure: () => {},
    }).exit;

    expect(store.getActivityItems()).toEqual([]);
  });

  it("retains event rows when an authoritative parent snapshot is capped", async () => {
    const initial = { ...notificationItem("ntf:42", "unread"), created_at: new Date().toISOString() };
    let feedReads = 0;
    const client = {
      GET: vi.fn(async (path: string) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        feedReads += 1;
        if (feedReads === 1) {
          return {
            data: { items: [initial], capped: false, item_activity_capped: false, event_cursor: initial.cursor },
            error: null,
          };
        }
        if (feedReads === 2) {
          return {
            data: {
              items: [],
              capped: false,
              item_activity: [itemActivity(7)],
              item_activity_capped: true,
              next_subject_cursor: "next",
              event_cursor: initial.cursor,
            },
            error: null,
          };
        }
        throw new Error(`unexpected activity request ${feedReads}`);
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.setViewMode("threaded");
    store.loadActivity();
    await vi.waitFor(() => expect(store.getActivityItems()).toEqual([initial]));

    if (runtime === undefined) throw new Error("test runtime was not created");
    await runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile activity in test",
      safeContext: {},
      onFailure: () => {},
    }).exit;
    await vi.waitFor(() => expect(store.isItemActivityCapped()).toBe(true));

    expect(feedReads).toBe(2);
    expect(store.isActivityCapped()).toBe(false);
    expect(store.getActivityItems()).toEqual([initial]);
  });

  it("drops absent cached threads from a capped snapshot when a parent filter is active", async () => {
    const repo = {
      provider: "github",
      platform_host: "github.com",
      platform_repo_id: 1011,
      owner: "acme",
      name: "widgets",
      repo_path: "acme/widgets",
    };
    const initial = {
      ...notificationItem("ntf:filtered-thread", "unread"),
      created_at: new Date().toISOString(),
      repo,
    } as ActivityItem;
    const subject = { ...itemActivity(1), repo } as ActivitySubject;
    let feedReads = 0;
    const client = {
      GET: vi.fn(async (path: string) => {
        if (path === "/activity/authors") return { data: { authors: [] }, error: null };
        feedReads += 1;
        if (feedReads === 1) {
          return {
            data: {
              items: [initial],
              item_activity: [subject],
              item_activity_capped: false,
              capped: false,
              event_cursor: initial.cursor,
            },
            error: null,
          };
        }
        return {
          data: {
            items: [],
            item_activity: [],
            item_activity_capped: true,
            next_subject_cursor: "next",
            capped: false,
            event_cursor: initial.cursor,
          },
          error: null,
        };
      }),
    } as unknown as GeneratedClient;
    const store = createActivityStore({ client });
    store.loadActivity();
    await vi.waitFor(() => expect(store.getActivityItems().map((item) => item.id)).toEqual([initial.id]));

    store.setActivitySearch("current match");
    if (runtime === undefined) throw new Error("test runtime was not created");
    await runtime.runCommand(store.reconcileActivityEffect(), {
      operation: "reconcile capped filtered activity in test",
      safeContext: {},
      onFailure: () => {},
    }).exit;

    expect(store.isItemActivityCapped()).toBe(true);
    expect(store.getActivityItems()).toEqual([]);
  });

  const stubActivityClient = () => {
    const queries: unknown[] = [];
    const client = {
      GET: async (path: string, options?: { params?: { query?: unknown } }) => {
        if (path === "/activity") queries.push(options?.params?.query);
        return { data: { items: [], item_activity: [], authors: [], capped: false }, error: null };
      },
    } as unknown as GeneratedClient;
    const mountAt = (url?: string) => {
      if (url !== undefined) window.history.replaceState(null, "", url);
      const store = createActivityStore({ client });
      store.initializeFromMount();
      return store;
    };
    return { queries, mountAt };
  };

  it("persists activity search across reloads and lets an explicit URL search override it", async () => {
    const { queries, mountAt } = stubActivityClient();
    mountAt("/").setActivitySearch("@acme");

    const reloaded = mountAt("/");
    expect(reloaded.getActivitySearch()).toBe("@acme");
    expect(window.location.search).toBe("?search=%40acme");
    reloaded.loadActivity();
    await vi.waitFor(() => expect(reloaded.isActivityLoading()).toBe(false));
    expect(queries).toContainEqual(expect.objectContaining({ search: "@acme" }));

    // Non-empty URL links override temporarily without overwriting saved search.
    expect(mountAt("/?search=from-link").getActivitySearch()).toBe("from-link");
    expect(mountAt("/").getActivitySearch()).toBe("@acme");

    // An explicit empty ?search= clears saved search so reloading the resulting URL stays unfiltered.
    expect(mountAt("/?search=").getActivitySearch()).toBeUndefined();
    expect(window.location.search).toBe("");
    expect(mountAt().getActivitySearch()).toBeUndefined();

    reloaded.setActivitySearch("@acme");
    reloaded.setActivitySearch(undefined);
    expect(mountAt("/").getActivitySearch()).toBeUndefined();
  });

  it("strips stale URL search once per edit burst, preserves pending draft across filter URL syncs, and survives replaceState SecurityError", async () => {
    const { queries, mountAt } = stubActivityClient();
    const store = mountAt("/?search=%40acme&range=30d");
    expect(store.getActivitySearch()).toBe("@acme");

    const replaceSpy = vi.spyOn(window.history, "replaceState");
    store.setActivitySearchDraft("E");
    store.setActivitySearchDraft("Ex");
    store.setActivitySearchDraft("External");

    // Stale ?search= is stripped at most once across sustained keystrokes, preserving range=30d.
    expect(replaceSpy).toHaveBeenCalledTimes(1);
    expect(window.location.search).toBe("?range=30d");
    expect(store.getActivitySearch()).toBe("@acme");

    // Toggling another filter before debounce settles writes the pending draft, not stale "@acme", into ?search=.
    store.setHideDefaultBranchActivity(true);
    store.syncToURL();
    expect(window.location.search).toBe("?range=30d&search=External&hide_branch=1");
    expect(mountAt().getActivitySearch()).toBe("External");

    // Clearing via draft and toggling another filter keeps both URL and saved storage empty on reload.
    store.setActivitySearchDraft("");
    store.setHideDefaultBranchActivity(false);
    store.syncToURL();
    expect(window.location.search).toBe("?range=30d&hide_branch=0");
    expect(mountAt().getActivitySearch()).toBeUndefined();

    // WebKit SecurityError on history.replaceState never aborts draft input, Enter, Clear, or loadActivity.
    window.history.replaceState(null, "", "/?search=%40acme");
    replaceSpy.mockImplementation(() => {
      throw new DOMException("rate limit", "SecurityError");
    });
    store.setActivitySearchDraft("guarded");
    store.setActivitySearch("guarded");
    store.syncToURL();
    store.loadActivity();
    await vi.waitFor(() => expect(store.isActivityLoading()).toBe(false));
    expect(queries).toContainEqual(expect.objectContaining({ search: "guarded" }));
    replaceSpy.mockRestore();
  });
});
