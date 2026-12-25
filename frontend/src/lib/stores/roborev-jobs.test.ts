import { sharedStoredText } from "../utils/stored-text.js";
import { makeRouteMockFetch, type RouteMockClient } from "../testing/test/route-mock-client.js";
import { Effect } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { OwnedAppRuntime } from "../app/runtime.js";
import { makeTestAppRuntime } from "../testing/effect-layers.js";
import {
  createJobsStore as createRuntimeJobsStore,
  type JobsStore,
  type JobsStoreOptions,
} from "./roborev/jobs.svelte.js";
import type * as RoborevModels from "../api/roborev/generated/models/index.js";

type ReviewJob = RoborevModels.ReviewJob;

const originalFetch = globalThis.fetch;
const runtimes = new Set<OwnedAppRuntime>();
const stores = new Set<JobsStore>();
const storeRuntimes = new WeakMap<JobsStore, OwnedAppRuntime>();
let ownerSequence = 0;

function fetchSignal(input: RequestInfo | URL, init?: RequestInit): AbortSignal | undefined {
  return input instanceof Request ? input.signal : (init?.signal ?? undefined);
}

function createJobsStore(
  options: Omit<JobsStoreOptions, "runtime" | "owner" | "client"> & { client: RouteMockClient },
) {
  const runtime = makeTestAppRuntime({} as never);
  runtimes.add(runtime);
  ownerSequence += 1;
  const store = createRuntimeJobsStore({
    ...options,
    client: makeRouteMockFetch(options.client, [{ repo: [], branch: [] }]),
    runtime,
    owner: `jobs-test:${ownerSequence}`,
  });
  stores.add(store);
  storeRuntimes.set(store, runtime);
  return store;
}

async function loadJobs(store: JobsStore): Promise<void> {
  const runtime = storeRuntimes.get(store);
  if (runtime === undefined) throw new Error("test jobs store has no runtime");
  const execution = runtime.runCommand(store.loadJobsEffect(), {
    operation: "test load Roborev jobs",
    safeContext: {},
    onFailure: () => {},
  });
  const exit = await Effect.runPromise(execution.await);
  expect(exit._tag).toBe("Success");
}

beforeEach(() => {
  localStorage.clear();
});

afterEach(async () => {
  for (const store of stores) store.dispose();
  stores.clear();
  await Promise.all(Array.from(runtimes, (runtime) => Effect.runPromise(runtime.disposeEffect)));
  runtimes.clear();
  localStorage.clear();
});

function makeJob(id: number, startedAt?: string, finishedAt?: string): ReviewJob {
  return {
    id,
    agent: "codex",
    agentic: false,
    enqueued_at: "2026-04-11T11:00:00Z",
    git_ref: `deadbeef${id}`,
    job_type: "review",
    prompt_prebuilt: false,
    repo_id: 1,
    retry_count: 0,
    status: "done",
    ...(startedAt ? { started_at: startedAt } : {}),
    ...(finishedAt ? { finished_at: finishedAt } : {}),
  };
}

it("keeps rows and selection on a failed branch refresh only for the same branch", async () => {
  const GET = vi.fn().mockResolvedValue({ data: { jobs: [makeJob(7)], has_more: false } });
  const store = createJobsStore({ client: { GET } });
  store.setRepoBranchFilter("repo", "a");
  await loadJobs(store);
  store.selectJob(7);

  GET.mockResolvedValue({ error: { message: "unavailable" } });
  store.setRepoBranchFilter("repo", "a");
  await loadJobs(store);
  expect(store.getError()).toBeTruthy();
  expect(store.getJobs().map((job) => job.id)).toEqual([7]);
  expect(store.getSelectedJobId()).toBe(7);

  store.setRepoBranchFilter("repo", "b");
  await loadJobs(store);
  expect(store.getJobs()).toEqual([]);
  expect(store.getSelectedJobId()).toBeUndefined();
});

describe("createJobsStore filter preferences", () => {
  it("restores filter choices in a new store and applies them to the jobs query", async () => {
    const client = {
      GET: vi.fn().mockResolvedValue({
        data: { jobs: [], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
        error: undefined,
      }),
    };
    const firstStore = createJobsStore({ client: client as never });

    firstStore.setFilter("hideClosed", true);
    firstStore.setFilter("showAutoDesign", true);
    firstStore.dispose();

    const restoredStore = createJobsStore({ client: client as never });
    await loadJobs(restoredStore);

    expect(restoredStore.getFilterHideClosed()).toBe(true);
    expect(restoredStore.getFilterShowAutoDesign()).toBe(true);
    expect(client.GET).toHaveBeenCalledWith(
      "/api/jobs",
      expect.objectContaining({ params: { query: { closed: false, limit: 50 } } }),
    );
  });

  it("synchronizes filter changes across live jobs stores", async () => {
    const firstClient = {
      GET: vi.fn().mockResolvedValue({
        data: { jobs: [], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
        error: undefined,
      }),
    };
    const secondClient = {
      GET: vi.fn().mockResolvedValue({
        data: { jobs: [], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
        error: undefined,
      }),
    };
    const firstStore = createJobsStore({ client: firstClient as never });
    const secondStore = createJobsStore({ client: secondClient as never });

    firstStore.setFilter("hideClosed", true);
    firstStore.setFilter("showAutoDesign", true);

    expect(secondStore.getFilterHideClosed()).toBe(true);
    expect(secondStore.getFilterShowAutoDesign()).toBe(true);
    await vi.waitFor(() =>
      expect(secondClient.GET).toHaveBeenCalledWith(
        "/api/jobs",
        expect.objectContaining({ params: { query: { closed: false, limit: 50 } } }),
      ),
    );
  });

  it("keeps filtering when browser storage is unavailable", async () => {
    const getItem = vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new Error("storage unavailable");
    });
    const firstClient = {
      GET: vi.fn().mockResolvedValue({
        data: { jobs: [], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
        error: undefined,
      }),
    };
    const secondClient = {
      GET: vi.fn().mockResolvedValue({
        data: { jobs: [], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
        error: undefined,
      }),
    };
    const setItem = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("storage unavailable");
    });

    try {
      const firstStore = createJobsStore({ client: firstClient as never });
      expect(firstStore.getFilterHideClosed()).toBe(false);
      expect(firstStore.getFilterShowAutoDesign()).toBe(false);

      firstStore.setFilter("hideClosed", true);
      firstStore.setFilter("showAutoDesign", true);
      const secondStore = createJobsStore({ client: secondClient as never });
      await loadJobs(secondStore);

      expect(secondStore.getFilterHideClosed()).toBe(true);
      expect(secondStore.getFilterShowAutoDesign()).toBe(true);
      expect(secondClient.GET).toHaveBeenCalledWith(
        "/api/jobs",
        expect.objectContaining({ params: { query: { closed: false, limit: 50 } } }),
      );
    } finally {
      getItem.mockRestore();
      setItem.mockRestore();
      sharedStoredText("kenn-forge:roborev:hideClosed").write(null);
      sharedStoredText("kenn-forge:roborev:showAutoDesign").write(null);
    }
  });
});

describe("createJobsStore cost sorting", () => {
  function makeCostJob(id: number, tokenUsage?: string): ReviewJob {
    return {
      ...makeJob(id),
      ...(tokenUsage !== undefined ? { token_usage: tokenUsage } : {}),
    };
  }

  it("sorts missing cost before zero-dollar jobs", async () => {
    const jobs: ReviewJob[] = [
      makeCostJob(8),
      makeCostJob(2, JSON.stringify({ has_cost: true, cost_usd: 0.5 })),
      makeCostJob(6, JSON.stringify({ has_cost: true, cost_usd: 0 })),
      makeCostJob(5, "not json"),
    ];
    const client = {
      GET: vi.fn().mockResolvedValue({
        data: {
          jobs,
          has_more: false,
          stats: { done: 1, closed: 0, open: 0 },
        },
        error: undefined,
      }),
    };

    const store = createJobsStore({
      client: client as never,
    });

    await loadJobs(store);
    store.setSortColumn("cost");

    expect(store.getSortColumn()).toBe("cost");
    expect(store.getSortDirection()).toBe("asc");
    expect(store.getJobs().map((job) => job.id)).toEqual([8, 5, 6, 2]);

    store.setSortColumn("cost");

    expect(store.getSortDirection()).toBe("desc");
    expect(store.getJobs().map((job) => job.id)).toEqual([2, 6, 8, 5]);
  });
});

describe("createJobsStore repo sorting", () => {
  it("sorts by repo, then branch, then ref, comparing each field whole", async () => {
    const jobs: ReviewJob[] = [
      { ...makeJob(1), repo_name: "app-web", branch: "alpha" },
      { ...makeJob(2), repo_name: "app", branch: "zeta" },
      { ...makeJob(3), repo_name: "app", branch: "beta", git_ref: "bbb" },
      { ...makeJob(4), repo_name: "app", branch: "beta", git_ref: "aaa" },
      makeJob(5),
    ];
    const client = {
      GET: vi.fn().mockResolvedValue({
        data: { jobs, has_more: false, stats: { done: 1, closed: 0, open: 0 } },
        error: undefined,
      }),
    };
    const store = createJobsStore({ client: client as never });

    await loadJobs(store);
    store.setSortColumn("repo");

    expect(store.getSortDirection()).toBe("asc");
    expect(store.getJobs().map((job) => job.id)).toEqual([5, 4, 3, 2, 1]);
  });
});

describe("createJobsStore elapsed sorting", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-04-11T12:00:00Z"));
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.useRealTimers();
  });

  it("sorts missing elapsed before zero-second durations", async () => {
    const jobs: ReviewJob[] = [
      makeJob(8, "2026-04-11T11:45:00Z"),
      makeJob(2, "2026-04-11T11:00:00Z", "2026-04-11T11:05:00Z"),
      makeJob(6, "2026-04-11T11:30:00Z", "2026-04-11T11:30:00Z"),
      makeJob(5),
    ];
    const client = {
      GET: vi.fn().mockResolvedValue({
        data: {
          jobs,
          has_more: false,
          stats: { done: 1, closed: 0, open: 0 },
        },
        error: undefined,
      }),
    };

    const store = createJobsStore({
      client: client as never,
    });

    await loadJobs(store);
    store.setSortColumn("elapsed");

    expect(store.getSortColumn()).toBe("elapsed");
    expect(store.getSortDirection()).toBe("asc");
    expect(store.getJobs().map((job) => job.id)).toEqual([5, 6, 2, 8]);

    store.setSortColumn("elapsed");

    expect(store.getSortDirection()).toBe("desc");
    expect(store.getJobs().map((job) => job.id)).toEqual([8, 2, 6, 5]);
  });
});

describe("createJobsStore event stream", () => {
  afterEach(() => {
    globalThis.fetch = originalFetch;
    vi.restoreAllMocks();
    vi.useRealTimers();
  });

  it("aborts a connection that is still waiting for response headers", async () => {
    let signal: AbortSignal | undefined;
    const fetchMock = vi.fn(
      (_input: RequestInfo | URL, init?: RequestInit) =>
        new Promise<Response>((_resolve, reject) => {
          signal = fetchSignal(_input, init);
          signal?.addEventListener("abort", () => {
            reject(new DOMException("Aborted", "AbortError"));
          });
        }),
    );
    globalThis.fetch = fetchMock;
    const client = {
      GET: vi.fn().mockResolvedValue({
        data: { jobs: [], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
        error: undefined,
      }),
    };
    const store = createJobsStore({ client: client as never });

    const eventOwner = store.connectEventStream("/api/roborev");
    await vi.waitFor(() => expect(signal).toBeDefined());

    store.disconnectEventStream(eventOwner);

    expect(signal?.aborted).toBe(true);
    await vi.waitFor(() => expect(store.isEventStreamConnected()).toBe(false));
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("does not let stale event teardown disconnect a successor lease", async () => {
    const signals: AbortSignal[] = [];
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const signal = fetchSignal(input, init);
      if (signal !== undefined) signals.push(signal);
      return new Response(new ReadableStream<Uint8Array>(), { status: 200 });
    });
    const client = {
      GET: vi.fn().mockResolvedValue({
        data: { jobs: [], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
        error: undefined,
      }),
    };
    const store = createJobsStore({ client: client as never });

    const firstLease = store.connectEventStream("/api/roborev");
    await vi.waitFor(() => expect(signals).toHaveLength(1));
    const secondLease = store.connectEventStream("/api/roborev");
    await vi.waitFor(() => expect(signals).toHaveLength(2));

    const testRuntime = storeRuntimes.get(store);
    if (testRuntime === undefined) throw new Error("test jobs store has no runtime");
    const staleTeardown = testRuntime.runCommand(store.disconnectEventStreamEffect(firstLease), {
      operation: "disconnect stale Roborev event lease",
      safeContext: {},
      onFailure: () => {},
    });
    await Effect.runPromise(staleTeardown.await);

    expect(signals[0]?.aborted).toBe(true);
    expect(signals[1]?.aborted).toBe(false);
    expect(store.isEventStreamConnected()).toBe(true);
    store.disconnectEventStream(secondLease);
  });

  it("parses split NDJSON events and cancels an active response body", async () => {
    const encoder = new TextEncoder();
    let bodyController: ReadableStreamDefaultController<Uint8Array> | undefined;
    let bodyCancelled = false;
    let signal: AbortSignal | undefined;
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        bodyController = controller;
      },
      cancel() {
        bodyCancelled = true;
      },
    });
    globalThis.fetch = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      signal = fetchSignal(_input, init);
      return new Response(body, {
        status: 200,
        headers: { "Content-Type": "application/x-ndjson" },
      });
    });
    const client = {
      GET: vi.fn().mockResolvedValue({
        data: { jobs: [], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
        error: undefined,
      }),
    };
    const store = createJobsStore({ client: client as never });

    const eventOwner = store.connectEventStream("/api/roborev");
    await vi.waitFor(() => expect(store.isEventStreamConnected()).toBe(true));
    bodyController?.enqueue(encoder.encode('{"type":"review.com'));
    bodyController?.enqueue(
      encoder.encode(
        'pleted","ts":"2026-08-04T13:00:00Z","job_id":42,"repo":"/workspace/repo","repo_name":"repo","sha":"abc123"}\n',
      ),
    );

    await vi.waitFor(() => expect(client.GET).toHaveBeenCalledTimes(4)); // list and count, on open and on event
    store.disconnectEventStream(eventOwner);

    await vi.waitFor(() => expect(bodyCancelled).toBe(true));
    await vi.waitFor(() => expect(signal?.aborted).toBe(true));
    expect(store.isEventStreamConnected()).toBe(false);
  });

  it("keeps listening when a newer load supersedes an event reload", async () => {
    let body: ReadableStreamDefaultController<Uint8Array> | undefined;
    globalThis.fetch = vi.fn(
      async () => new Response(new ReadableStream<Uint8Array>({ start: (controller) => void (body = controller) })),
    );
    const listed = {
      data: { jobs: [], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
      error: undefined,
    };
    const client = { GET: vi.fn().mockResolvedValue(listed) };
    const store = createJobsStore({ client: client as never });
    const eventOwner = store.connectEventStream("/api/roborev");
    await vi.waitFor(() => expect(store.isEventStreamConnected()).toBe(true));
    const event = new TextEncoder().encode(
      '{"type":"review.started","ts":"2026-08-04T13:00:00Z","job_id":42,"repo":"/workspace/repo","repo_name":"repo","sha":"abc123"}\n',
    );
    await vi.waitFor(() => expect(client.GET).toHaveBeenCalledTimes(2)); // list and count on open
    client.GET.mockImplementationOnce(() => new Promise(() => {}));
    body?.enqueue(event);
    await vi.waitFor(() => expect(client.GET).toHaveBeenCalledTimes(4));

    await loadJobs(store);
    body?.enqueue(event);

    await vi.waitFor(() => expect(client.GET).toHaveBeenCalledTimes(8));
    expect(store.isEventStreamConnected()).toBe(true);
    store.disconnectEventStream(eventOwner);
  });

  it("adds the rows Load more asked for when an event arrives before they do", async () => {
    let body: ReadableStreamDefaultController<Uint8Array> | undefined;
    globalThis.fetch = vi.fn(
      async () => new Response(new ReadableStream<Uint8Array>({ start: (controller) => void (body = controller) })),
    );
    const all = Array.from({ length: 60 }, (_, index) => makeJob(60 - index));
    all[0]!.status = "running";
    let answerLoadMore: (() => void) | undefined;
    let lists = 0;
    const client = {
      GET: vi.fn(async (_path: string, init: { params: { query: { limit: number; before?: number } } }) => {
        const { limit, before } = init.params.query;
        const rows = all.filter((job) => before === undefined || job.id < before);
        const jobs = (limit === 0 ? rows : rows.slice(0, limit)).map((job) => ({ ...job }));
        const answer = { data: { jobs, has_more: jobs.length < rows.length, stats: { done: 0, closed: 0, open: 0 } } };
        if (limit !== 0) lists += 1;
        if (before !== undefined) await new Promise<void>((resolve) => (answerLoadMore = resolve));
        return answer;
      }),
    };
    const store = createJobsStore({ client: client as never });
    const eventOwner = store.connectEventStream("/api/roborev");
    await vi.waitFor(() => expect(store.getJobs()).toHaveLength(50));
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));

    store.loadMore();
    await vi.waitFor(() => expect(answerLoadMore).toBeDefined());
    all[0]!.status = "done";
    body?.enqueue(
      new TextEncoder().encode(
        '{"type":"review.completed","ts":"2026-08-04T13:00:00Z","job_id":60,"repo":"/workspace/repo","repo_name":"repo","sha":"abc123"}\n',
      ),
    );
    await new Promise((resolve) => setTimeout(resolve, 100));
    answerLoadMore?.();

    await vi.waitFor(() => expect(store.getJobs()[0]?.status).toBe("done"));
    expect(store.getJobs()).toHaveLength(60);
    expect(lists).toBe(3); // first page, the added rows, then the event's reload
    store.disconnectEventStream(eventOwner);
  });

  it("reloads once per open and keeps the rows Load more added", async () => {
    vi.useFakeTimers();
    const bodies: ReadableStreamDefaultController<Uint8Array>[] = [];
    globalThis.fetch = vi.fn(
      async () => new Response(new ReadableStream<Uint8Array>({ start: (controller) => void bodies.push(controller) })),
    );
    const all = Array.from({ length: 60 }, (_, index) => makeJob(60 - index));
    const limits: number[] = [];
    const client = {
      GET: vi.fn(async (_path: string, init: { params: { query: { limit: number; before?: number } } }) => {
        const { limit, before } = init.params.query;
        const rows = all.filter((job) => before === undefined || job.id < before);
        if (limit !== 0) limits.push(limit);
        const jobs = limit === 0 ? rows : rows.slice(0, limit);
        return { data: { jobs, has_more: jobs.length < rows.length, stats: { done: 0, closed: 0, open: 0 } } };
      }),
    };
    const store = createJobsStore({ client: client as never });
    await loadJobs(store);
    store.loadMore();
    await vi.waitFor(() => expect(store.getJobs()).toHaveLength(60));
    limits.length = 0;

    const eventOwner = store.connectEventStream("/api/roborev");
    await vi.waitFor(() => expect(limits).toEqual([60]));
    bodies[0]?.close();
    await vi.advanceTimersByTimeAsync(500);
    await vi.waitFor(() => expect(bodies).toHaveLength(2));
    await vi.waitFor(() => expect(limits).toEqual([60, 60]));

    expect(store.getJobs()).toHaveLength(60);
    store.disconnectEventStream(eventOwner);
  });

  it("treats malformed event records as a reconnectable stream failure", async () => {
    vi.useFakeTimers();
    const encoder = new TextEncoder();
    const bodies: ReadableStreamDefaultController<Uint8Array>[] = [];
    globalThis.fetch = vi.fn(
      async () =>
        new Response(
          new ReadableStream<Uint8Array>({
            start(controller) {
              bodies.push(controller);
            },
          }),
          { status: 200 },
        ),
    );
    const client = {
      GET: vi.fn().mockResolvedValue({
        data: { jobs: [], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
        error: undefined,
      }),
    };
    const store = createJobsStore({ client: client as never });

    const eventOwner = store.connectEventStream("/api/roborev");
    await vi.waitFor(() => expect(bodies).toHaveLength(1));
    bodies[0]?.enqueue(encoder.encode("not-json\n"));
    await vi.waitFor(() => expect(store.isEventStreamConnected()).toBe(false));
    await vi.advanceTimersByTimeAsync(500);

    await vi.waitFor(() => expect(bodies).toHaveLength(2));
    expect(client.GET).toHaveBeenCalled();
    store.disconnectEventStream(eventOwner);
  });

  it("cancels an open response body when the stream returns an error status", async () => {
    let bodyCancelled = false;
    let signal: AbortSignal | undefined;
    const body = new ReadableStream<Uint8Array>({
      cancel() {
        bodyCancelled = true;
      },
    });
    globalThis.fetch = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      signal = fetchSignal(_input, init);
      return new Response(body, { status: 503 });
    });
    const store = createJobsStore({ client: {} as never });

    const eventOwner = store.connectEventStream("/api/roborev");

    try {
      await vi.waitFor(() => expect(bodyCancelled).toBe(true));
    } finally {
      store.disconnectEventStream(eventOwner);
    }
    expect(signal?.aborted).toBe(true);
  });

  it("reconnects with backoff and stops retrying after disconnect", async () => {
    vi.useFakeTimers();
    const bodies: ReadableStreamDefaultController<Uint8Array>[] = [];
    globalThis.fetch = vi.fn(async () => {
      const body = new ReadableStream<Uint8Array>({
        start(controller) {
          bodies.push(controller);
        },
      });
      return new Response(body, { status: 200 });
    });
    const client = {
      GET: vi.fn().mockResolvedValue({
        data: { jobs: [], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
        error: undefined,
      }),
    };
    const store = createJobsStore({ client: client as never });

    const eventOwner = store.connectEventStream("/api/roborev");
    await vi.waitFor(() => expect(bodies).toHaveLength(1));
    bodies[0]?.close();
    await vi.advanceTimersByTimeAsync(499);
    expect(globalThis.fetch).toHaveBeenCalledTimes(1);

    await vi.advanceTimersByTimeAsync(1);
    await vi.waitFor(() => expect(globalThis.fetch).toHaveBeenCalledTimes(2));
    store.disconnectEventStream(eventOwner);
    await vi.advanceTimersByTimeAsync(60_000);

    expect(globalThis.fetch).toHaveBeenCalledTimes(2);
  });

  it("reconnects the event stream when the reload on open fails", async () => {
    vi.useFakeTimers();
    const bodies: ReadableStreamDefaultController<Uint8Array>[] = [];
    globalThis.fetch = vi.fn(
      async () =>
        new Response(
          new ReadableStream<Uint8Array>({
            start(controller) {
              bodies.push(controller);
            },
          }),
          { status: 200 },
        ),
    );
    let reconciliationRound = 0;
    const client = {
      GET: vi.fn().mockImplementation(async () => {
        reconciliationRound += 1;
        if (reconciliationRound <= 2) {
          return { data: undefined, error: { message: "authority unavailable" } };
        }
        return {
          data: { jobs: [], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
          error: undefined,
        };
      }),
    };
    const store = createJobsStore({ client: client as never });

    const eventOwner = store.connectEventStream("/api/roborev");
    await vi.waitFor(() => expect(client.GET).toHaveBeenCalledTimes(2)); // the failed list and count
    await vi.waitFor(() => expect(store.isEventStreamConnected()).toBe(false));
    await vi.advanceTimersByTimeAsync(500);

    await vi.waitFor(() => expect(bodies).toHaveLength(2));
    await vi.waitFor(() => expect(client.GET).toHaveBeenCalledTimes(4));
    expect(store.isEventStreamConnected()).toBe(true);
    store.disconnectEventStream(eventOwner);
  });

  it("publishes a finished job from an event even when the count request fails", async () => {
    let body: ReadableStreamDefaultController<Uint8Array> | undefined;
    globalThis.fetch = vi.fn(
      async () => new Response(new ReadableStream<Uint8Array>({ start: (controller) => void (body = controller) })),
    );
    let status: "running" | "done" = "running";
    const client = {
      GET: vi.fn(async (_path: string, init: { params: { query: { limit: number } } }) => {
        if (init.params.query.limit === 0 && status === "done")
          return { data: undefined, error: { message: "count failed" } };
        return { data: { jobs: [{ ...makeJob(7), status }], has_more: false }, error: undefined };
      }),
    };
    const store = createJobsStore({ client: client as never });
    const eventOwner = store.connectEventStream("/api/roborev");
    await vi.waitFor(() => expect(client.GET).toHaveBeenCalledTimes(2)); // list and count on open
    await vi.waitFor(() => expect(store.isLoading()).toBe(false));
    status = "done";
    body?.enqueue(
      new TextEncoder().encode(
        '{"type":"review.completed","ts":"2026-08-04T13:00:00Z","job_id":7,"repo":"/workspace/repo","repo_name":"repo","sha":"abc123"}\n',
      ),
    );

    await vi.waitFor(() => expect(store.getJobs()[0]?.status).toBe("done"));
    expect(store.isEventStreamConnected()).toBe(true);
    store.disconnectEventStream(eventOwner);
  });

  it("reloads only for events from the filtered repository", async () => {
    let body: ReadableStreamDefaultController<Uint8Array> | undefined;
    globalThis.fetch = vi.fn(
      async () => new Response(new ReadableStream<Uint8Array>({ start: (controller) => void (body = controller) })),
    );
    let lists = 0;
    const client = {
      GET: vi.fn(async (_path: string, init: { params: { query: { limit: number } } }) => {
        if (init.params.query.limit !== 0) lists += 1;
        return { data: { jobs: [], has_more: false }, error: undefined };
      }),
    };
    const store = createJobsStore({ client: client as never });
    store.setRepoBranchFilter("/workspace/repo", undefined);
    const eventOwner = store.connectEventStream("/api/roborev");
    await vi.waitFor(() => expect(lists).toBe(1));
    const event = (repo: string) =>
      new TextEncoder().encode(
        `{"type":"review.started","ts":"2026-08-04T13:00:00Z","job_id":42,"repo":"${repo}","repo_name":"repo","sha":"abc123"}\n`,
      );

    body?.enqueue(event("/workspace/other"));
    await new Promise((resolve) => setTimeout(resolve, 100));
    expect(lists).toBe(1);

    body?.enqueue(event("/workspace/repo"));
    await vi.waitFor(() => expect(lists).toBe(2));
    store.disconnectEventStream(eventOwner);
  });
});

describe("createJobsStore auto-design filter", () => {
  function makeClient() {
    return {
      GET: vi.fn().mockResolvedValue({
        data: { jobs: [], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
        error: undefined,
      }),
    };
  }

  it("sends hide_classify_jobs by default and drops it when showAutoDesign is on", async () => {
    const client = makeClient();
    const store = createJobsStore({ client: client as never });

    await loadJobs(store);

    expect(store.getFilterShowAutoDesign()).toBe(false);
    expect(client.GET).toHaveBeenLastCalledWith(
      "/api/jobs",
      expect.objectContaining({
        params: { query: expect.objectContaining({ hide_classify_jobs: true }) },
      }),
    );

    store.setFilter("showAutoDesign", true);
    await vi.waitFor(() => {
      expect(client.GET.mock.calls.length).toBeGreaterThan(1);
    });

    const lastQuery = client.GET.mock.calls.at(-1)?.[1]?.params?.query as Record<string, unknown>;
    expect(lastQuery).not.toHaveProperty("hide_classify_jobs");
  });
});

describe("createJobsStore filtered status counts", () => {
  it("uses filtered counts while auto-design classifier jobs are hidden by default", async () => {
    const client = {
      GET: vi.fn().mockResolvedValue({
        data: { jobs: [makeJob(1)], has_more: false },
        error: undefined,
      }),
    };
    const store = createJobsStore({ client: client as never });

    await loadJobs(store);

    expect(store.getFilteredStatusCounts()).toEqual({
      queued: 0,
      running: 0,
      done: 1,
      failed: 0,
    });
    expect(client.GET).toHaveBeenCalledWith(
      "/api/jobs",
      expect.objectContaining({
        params: {
          query: expect.objectContaining({
            hide_classify_jobs: true,
            limit: 0,
            omit_prompt: true,
          }),
        },
      }),
    );
  });

  it("counts the complete filtered result instead of the paginated rows", async () => {
    const client = {
      GET: vi.fn().mockImplementation((_path: string, opts: { params: { query: Record<string, unknown> } }) => {
        if (opts.params.query.limit === 0) {
          return Promise.resolve({
            data: {
              jobs: [
                { ...makeJob(1), status: "queued" },
                { ...makeJob(2), status: "running" },
                makeJob(3),
                makeJob(4),
                { ...makeJob(5), status: "failed" },
              ],
              has_more: false,
            },
            error: undefined,
          });
        }
        return Promise.resolve({
          data: { jobs: [makeJob(4)], has_more: true },
          error: undefined,
        });
      }),
    };
    const store = createJobsStore({ client: client as never });

    store.setFilter("repo", "/workspace/repo");
    await vi.waitFor(() => {
      expect(store.getFilteredStatusCounts()).toEqual({
        queued: 1,
        running: 1,
        done: 2,
        failed: 1,
      });
    });

    expect(client.GET).toHaveBeenCalledWith(
      "/api/jobs",
      expect.objectContaining({
        params: {
          query: expect.objectContaining({
            repo: ["/workspace/repo"],
            limit: 0,
            omit_prompt: true,
          }),
        },
      }),
    );
  });

  it("preserves the previous scoped counts while a filtered reload is pending", async () => {
    let resolveReloadCounts!: (result: { data: { jobs: ReviewJob[]; has_more: boolean }; error: undefined }) => void;
    const reloadCounts = new Promise<{
      data: { jobs: ReviewJob[]; has_more: boolean };
      error: undefined;
    }>((resolve) => {
      resolveReloadCounts = resolve;
    });
    let countRequests = 0;
    const client = {
      GET: vi.fn().mockImplementation((_path: string, opts: { params: { query: Record<string, unknown> } }) => {
        if (opts.params.query.limit === 0 && ++countRequests === 2) return reloadCounts;
        return Promise.resolve({
          data: { jobs: [makeJob(1)], has_more: false },
          error: undefined,
        });
      }),
    };
    const store = createJobsStore({ client: client as never });
    await loadJobs(store);
    expect(store.getFilteredStatusCounts()?.done).toBe(1);

    const reload = loadJobs(store);
    try {
      expect(store.getFilteredStatusCounts()?.done).toBe(1);
    } finally {
      resolveReloadCounts({
        data: { jobs: [makeJob(2), makeJob(3)], has_more: false },
        error: undefined,
      });
    }
    await reload;
    expect(store.getFilteredStatusCounts()?.done).toBe(2);
  });

  it("does not reuse scoped counts after the filters change", async () => {
    let resolveNextCounts!: (result: { data: { jobs: ReviewJob[]; has_more: boolean }; error: undefined }) => void;
    const nextCounts = new Promise<{
      data: { jobs: ReviewJob[]; has_more: boolean };
      error: undefined;
    }>((resolve) => {
      resolveNextCounts = resolve;
    });
    const client = {
      GET: vi.fn().mockImplementation((_path: string, opts: { params: { query: Record<string, unknown> } }) => {
        if (opts.params.query.limit === 0 && opts.params.query.git_ref === "next") return nextCounts;
        return Promise.resolve({
          data: { jobs: [makeJob(1)], has_more: false },
          error: undefined,
        });
      }),
    };
    const store = createJobsStore({ client: client as never });
    await loadJobs(store);

    store.setFilter("search", "next");
    try {
      expect(store.getFilteredStatusCounts()).toBeUndefined();
    } finally {
      resolveNextCounts({
        data: { jobs: [makeJob(2)], has_more: false },
        error: undefined,
      });
    }
  });

  it("keeps successful rows when the scoped count request rejects", async () => {
    const client = {
      GET: vi.fn().mockImplementation((_path: string, opts: { params: { query: Record<string, unknown> } }) => {
        if (opts.params.query.limit === 0) return Promise.reject(new Error("count unavailable"));
        return Promise.resolve({
          data: { jobs: [makeJob(7)], has_more: false },
          error: undefined,
        });
      }),
    };
    const store = createJobsStore({ client: client as never });

    await loadJobs(store);

    expect(store.getJobs().map((job) => job.id)).toEqual([7]);
    expect(store.getError()).toBeNull();
  });
});

describe("createJobsStore panel expansion", () => {
  function deferred<T>() {
    let resolve!: (value: T) => void;
    const promise = new Promise<T>((res) => {
      resolve = res;
    });
    return { promise, resolve };
  }

  function makePanelParent(id: number): ReviewJob {
    return {
      ...makeJob(id),
      job_type: "synthesis",
      panel_role: "synthesis",
      panel_run_uuid: `run-${id}`,
      panel_summary: {
        panel_run_uuid: `run-${id}`,
        members_total: 2,
        members_terminal: 2,
        members_succeeded: 2,
        members_failed: 0,
        members_canceled: 0,
        members_skipped: 0,
      },
    };
  }

  function makeMember(id: number, runUuid: string, index: number): ReviewJob {
    return {
      ...makeJob(id),
      panel_role: "member",
      panel_run_uuid: runUuid,
      panel_member_index: index,
      panel_member_name: index === 0 ? "default" : "security",
    };
  }

  it("lazily fetches members sorted by panel_member_index on first expand", async () => {
    const parent = makePanelParent(10);
    const members = [makeMember(12, "run-10", 1), makeMember(11, "run-10", 0)];
    const client = {
      GET: vi.fn().mockImplementation((_path: string, opts: { params: { query: Record<string, unknown> } }) => {
        if (opts.params.query.panel_run === "run-10") {
          return Promise.resolve({
            data: { jobs: [parent, ...members], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
            error: undefined,
          });
        }
        return Promise.resolve({
          data: { jobs: [parent], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
          error: undefined,
        });
      }),
    };
    const store = createJobsStore({ client: client as never });
    await loadJobs(store);

    expect(store.isPanelExpanded("run-10")).toBe(false);
    store.togglePanel(parent);
    expect(store.isPanelExpanded("run-10")).toBe(true);
    await vi.waitFor(() => {
      expect(store.getPanelMembers("run-10")).toBeDefined();
    });
    expect(store.getPanelMembers("run-10")?.map((j) => j.id)).toEqual([11, 12]);
    expect(client.GET).toHaveBeenCalledWith(
      "/api/jobs",
      expect.objectContaining({
        params: { query: { panel_run: "run-10", limit: 0, omit_prompt: true } },
      }),
    );

    const calls = client.GET.mock.calls.length;
    store.togglePanel(parent);
    store.togglePanel(parent);
    expect(store.isPanelExpanded("run-10")).toBe(true);
    expect(client.GET.mock.calls.length).toBe(calls);
  });

  it("refreshes members of expanded panels when the listing reloads", async () => {
    const parent = makePanelParent(10);
    const client = {
      GET: vi.fn().mockResolvedValue({
        data: { jobs: [parent], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
        error: undefined,
      }),
    };
    const store = createJobsStore({ client: client as never });
    await loadJobs(store);
    store.togglePanel(parent);
    await vi.waitFor(() => expect(store.getPanelMembers("run-10")).toBeDefined());

    const before = client.GET.mock.calls.filter(
      (c) => (c[1] as { params: { query: Record<string, unknown> } }).params.query.panel_run === "run-10",
    ).length;
    await loadJobs(store);
    await vi.waitFor(() => {
      const after = client.GET.mock.calls.filter(
        (c) => (c[1] as { params: { query: Record<string, unknown> } }).params.query.panel_run === "run-10",
      ).length;
      expect(after).toBe(before + 1);
    });
  });

  it("includes expanded panel members in highlight navigation", async () => {
    const parent = makePanelParent(10);
    const members = [makeMember(12, "run-10", 1), makeMember(11, "run-10", 0)];
    const client = {
      GET: vi.fn().mockImplementation((_path: string, opts: { params: { query: Record<string, unknown> } }) => {
        if (opts.params.query.panel_run === "run-10") {
          return Promise.resolve({
            data: { jobs: [parent, ...members], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
            error: undefined,
          });
        }
        return Promise.resolve({
          data: { jobs: [parent], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
          error: undefined,
        });
      }),
    };
    const store = createJobsStore({ client: client as never });
    await loadJobs(store);
    store.togglePanel(parent);
    await vi.waitFor(() => {
      expect(store.getVisibleJobs().map((j) => j.id)).toEqual([10, 11, 12]);
    });

    store.highlightJob(10);
    store.highlightNextJob();
    expect(store.getHighlightedJobId()).toBe(11);
    store.highlightNextJob();
    expect(store.getHighlightedJobId()).toBe(12);
    store.highlightPrevJob();
    expect(store.getHighlightedJobId()).toBe(11);
    await loadJobs(store);
    expect(store.getHighlightedJobId()).toBe(11);
  });

  it("keeps cached members visible in navigation while a refresh is loading", async () => {
    const parent = makePanelParent(10);
    const slowRefresh = deferred<{
      data: { jobs: ReviewJob[]; has_more: boolean; stats: { done: number; closed: number; open: number } };
      error: undefined;
    }>();
    let panelCalls = 0;
    const client = {
      GET: vi.fn().mockImplementation((_path: string, opts: { params: { query: Record<string, unknown> } }) => {
        if (opts.params.query.panel_run === "run-10") {
          panelCalls++;
          if (panelCalls === 1) {
            return Promise.resolve({
              data: {
                jobs: [parent, makeMember(11, "run-10", 0)],
                has_more: false,
                stats: { done: 0, closed: 0, open: 0 },
              },
              error: undefined,
            });
          }
          return slowRefresh.promise;
        }
        return Promise.resolve({
          data: { jobs: [parent], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
          error: undefined,
        });
      }),
    };
    const store = createJobsStore({ client: client as never });
    await loadJobs(store);
    store.togglePanel(parent);
    await vi.waitFor(() => {
      expect(store.getVisibleJobs().map((j) => j.id)).toEqual([10, 11]);
    });

    store.highlightJob(11);
    await loadJobs(store);
    await vi.waitFor(() => expect(panelCalls).toBe(2));

    expect(store.getVisibleJobs().map((j) => j.id)).toEqual([10, 11]);
    expect(store.getHighlightedJobId()).toBe(11);

    slowRefresh.resolve({
      data: {
        jobs: [parent, makeMember(12, "run-10", 0)],
        has_more: false,
        stats: { done: 0, closed: 0, open: 0 },
      },
      error: undefined,
    });
    await vi.waitFor(() => {
      expect(store.getVisibleJobs().map((j) => j.id)).toEqual([10, 12]);
    });
    expect(store.getHighlightedJobId()).toBe(10);
  });

  it("moves highlight to the parent when closing a panel from a member row", async () => {
    const parent = makePanelParent(10);
    const client = {
      GET: vi.fn().mockImplementation((_path: string, opts: { params: { query: Record<string, unknown> } }) => {
        if (opts.params.query.panel_run === "run-10") {
          return Promise.resolve({
            data: {
              jobs: [parent, makeMember(11, "run-10", 0)],
              has_more: false,
              stats: { done: 0, closed: 0, open: 0 },
            },
            error: undefined,
          });
        }
        return Promise.resolve({
          data: { jobs: [parent], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
          error: undefined,
        });
      }),
    };
    const store = createJobsStore({ client: client as never });
    await loadJobs(store);
    store.togglePanel(parent);
    await vi.waitFor(() => {
      expect(store.getVisibleJobs().map((j) => j.id)).toEqual([10, 11]);
    });

    store.highlightJob(11);
    store.togglePanel(parent);

    expect(store.isPanelExpanded("run-10")).toBe(false);
    expect(store.getVisibleJobs().map((j) => j.id)).toEqual([10]);
    expect(store.getHighlightedJobId()).toBe(10);
  });

  it("refreshes interested panel members on listing reload while the table panel is collapsed", async () => {
    const parent = makePanelParent(10);
    let panelCalls = 0;
    const client = {
      GET: vi.fn().mockImplementation((_path: string, opts: { params: { query: Record<string, unknown> } }) => {
        if (opts.params.query.panel_run === "run-10") {
          panelCalls++;
          return Promise.resolve({
            data: {
              jobs: [parent, makeMember(panelCalls === 1 ? 11 : 12, "run-10", 0)],
              has_more: false,
              stats: { done: 0, closed: 0, open: 0 },
            },
            error: undefined,
          });
        }
        return Promise.resolve({
          data: { jobs: [parent], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
          error: undefined,
        });
      }),
    };
    const store = createJobsStore({ client: client as never });
    await loadJobs(store);

    store.setPanelMemberInterest("run-10");
    await vi.waitFor(() => {
      expect(store.getPanelMembers("run-10")?.map((j) => j.id)).toEqual([11]);
    });

    await loadJobs(store);
    await vi.waitFor(() => {
      expect(panelCalls).toBe(2);
      expect(store.getPanelMembers("run-10")?.map((j) => j.id)).toEqual([12]);
    });
  });

  it("drains queued interested refreshes while the table panel is collapsed", async () => {
    const parent = makePanelParent(10);
    const initialFetch = deferred<{
      data: { jobs: ReviewJob[]; has_more: boolean; stats: { done: number; closed: number; open: number } };
      error: undefined;
    }>();
    let panelCalls = 0;
    const client = {
      GET: vi.fn().mockImplementation((_path: string, opts: { params: { query: Record<string, unknown> } }) => {
        if (opts.params.query.panel_run === "run-10") {
          panelCalls++;
          if (panelCalls === 1) return initialFetch.promise;
          return Promise.resolve({
            data: {
              jobs: [parent, makeMember(12, "run-10", 0)],
              has_more: false,
              stats: { done: 0, closed: 0, open: 0 },
            },
            error: undefined,
          });
        }
        return Promise.resolve({
          data: { jobs: [parent], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
          error: undefined,
        });
      }),
    };
    const store = createJobsStore({ client: client as never });
    await loadJobs(store);

    store.setPanelMemberInterest("run-10");
    await vi.waitFor(() => expect(panelCalls).toBe(1));
    await loadJobs(store);
    expect(panelCalls).toBe(1);

    initialFetch.resolve({
      data: {
        jobs: [parent, makeMember(11, "run-10", 0)],
        has_more: false,
        stats: { done: 0, closed: 0, open: 0 },
      },
      error: undefined,
    });

    await vi.waitFor(() => {
      expect(panelCalls).toBe(2);
      expect(store.getPanelMembers("run-10")?.map((j) => j.id)).toEqual([12]);
    });
  });

  it("sorts panel parents by their displayed aggregate cost", async () => {
    const expensive = {
      ...makePanelParent(10),
      token_usage: JSON.stringify({ has_cost: true, cost_usd: 0.01 }),
      panel_summary: {
        ...makePanelParent(10).panel_summary!,
        members_with_cost: 2,
        members_cost_usd: 1,
        members_cost_complete: true,
      },
    };
    const cheaper = {
      ...makePanelParent(20),
      token_usage: JSON.stringify({ has_cost: true, cost_usd: 0.5 }),
      panel_summary: {
        ...makePanelParent(20).panel_summary!,
        members_with_cost: 2,
        members_cost_usd: 0,
        members_cost_complete: true,
      },
    };
    const client = {
      GET: vi.fn().mockResolvedValue({
        data: { jobs: [expensive, cheaper], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
        error: undefined,
      }),
    };
    const store = createJobsStore({ client: client as never });
    await loadJobs(store);

    store.setSortColumn("cost");

    expect(store.getJobs().map((j) => j.id)).toEqual([20, 10]);
  });

  it("coalesces panel refreshes while a member request is in flight", async () => {
    const parent = makePanelParent(10);
    const duplicateVisibleMember = makeMember(99, "run-10", 1);
    const slowRefresh = deferred<{
      data: { jobs: ReviewJob[]; has_more: boolean; stats: { done: number; closed: number; open: number } };
      error: undefined;
    }>();
    let panelCalls = 0;
    const client = {
      GET: vi.fn().mockImplementation((_path: string, opts: { params: { query: Record<string, unknown> } }) => {
        if (opts.params.query.panel_run === "run-10") {
          panelCalls++;
          if (panelCalls === 1) {
            return Promise.resolve({
              data: {
                jobs: [parent, makeMember(11, "run-10", 0)],
                has_more: false,
                stats: { done: 0, closed: 0, open: 0 },
              },
              error: undefined,
            });
          }
          if (panelCalls === 2) return slowRefresh.promise;
          return Promise.resolve({
            data: {
              jobs: [parent, makeMember(13, "run-10", 0)],
              has_more: false,
              stats: { done: 0, closed: 0, open: 0 },
            },
            error: undefined,
          });
        }
        return Promise.resolve({
          data: {
            jobs: [parent, duplicateVisibleMember],
            has_more: false,
            stats: { done: 0, closed: 0, open: 0 },
          },
          error: undefined,
        });
      }),
    };
    const store = createJobsStore({ client: client as never });
    await loadJobs(store);
    store.togglePanel(parent);
    await vi.waitFor(() => {
      expect(store.getPanelMembers("run-10")?.map((j) => j.id)).toEqual([11]);
    });

    await loadJobs(store);
    await vi.waitFor(() => expect(panelCalls).toBe(2));
    await loadJobs(store);
    expect(panelCalls).toBe(2);

    slowRefresh.resolve({
      data: {
        jobs: [parent, makeMember(12, "run-10", 0)],
        has_more: false,
        stats: { done: 0, closed: 0, open: 0 },
      },
      error: undefined,
    });

    await vi.waitFor(() => {
      expect(panelCalls).toBe(3);
      expect(store.getPanelMembers("run-10")?.map((j) => j.id)).toEqual([13]);
    });
  });

  it("keeps accepted members when a stale in-flight refresh is followed by a failed latest refresh", async () => {
    const parent = makePanelParent(10);
    const staleRefresh = deferred<{
      data: { jobs: ReviewJob[]; has_more: boolean; stats: { done: number; closed: number; open: number } };
      error: undefined;
    }>();
    const onError = vi.fn();
    let panelCalls = 0;
    const client = {
      GET: vi.fn().mockImplementation((_path: string, opts: { params: { query: Record<string, unknown> } }) => {
        if (opts.params.query.panel_run === "run-10") {
          panelCalls++;
          if (panelCalls === 1) {
            return Promise.resolve({
              data: {
                jobs: [parent, makeMember(11, "run-10", 0)],
                has_more: false,
                stats: { done: 0, closed: 0, open: 0 },
              },
              error: undefined,
            });
          }
          if (panelCalls === 2) return staleRefresh.promise;
          return Promise.resolve({
            data: undefined,
            error: { message: "newest refresh failed" },
          });
        }
        return Promise.resolve({
          data: { jobs: [parent], has_more: false, stats: { done: 0, closed: 0, open: 0 } },
          error: undefined,
        });
      }),
    };
    const store = createJobsStore({ client: client as never, onError });
    await loadJobs(store);
    store.togglePanel(parent);
    await vi.waitFor(() => {
      expect(store.getPanelMembers("run-10")?.map((j) => j.id)).toEqual([11]);
    });

    await loadJobs(store);
    await vi.waitFor(() => expect(panelCalls).toBe(2));
    await loadJobs(store);
    expect(panelCalls).toBe(2);

    staleRefresh.resolve({
      data: {
        jobs: [parent, makeMember(12, "run-10", 0)],
        has_more: false,
        stats: { done: 0, closed: 0, open: 0 },
      },
      error: undefined,
    });

    await vi.waitFor(() => {
      expect(panelCalls).toBe(3);
      expect(onError).toHaveBeenCalledWith("Failed to load panel members");
    });
    expect(store.getPanelMembers("run-10")?.map((j) => j.id)).toEqual([11]);
    expect(store.getPanelMemberError("run-10")).toBe("Failed to load panel members");
  });
});
