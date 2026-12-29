import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { Effect } from "effect";
import type { ComponentProps } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { PullRequest } from "../../api/types.js";
import type { OwnedAppRuntime } from "../../app/runtime.js";
import { NAVIGATE_KEY, STORES_KEY } from "../../context.js";
import { providerCapabilities } from "../../testing/api-fixtures.js";
import { makeTestAppRuntime } from "../../testing/effect-layers.js";
import { makeGeneratedClientFromRouteMocks, type RouteMethod } from "../../testing/test/route-mock-client.js";
import MergeQueueChip from "./MergeQueueChip.svelte";
import MergeQueueChipTestHarness from "./MergeQueueChipTestHarness.svelte";

const runtimes = new Set<OwnedAppRuntime>();

const repoContext = {
  provider: "github",
  platformHost: "github.com",
  repoPath: "acme/widgets",
  number: 12,
  baseBranch: "main",
  pullURL: "https://github.com/acme/widgets/pull/12",
};

function mkPR(number: number, overrides: Partial<PullRequest> = {}): PullRequest {
  return {
    ID: number,
    Number: number,
    Title: `Change ${number}`,
    Author: "octocat",
    AuthorDisplayName: "",
    BaseBranch: "main",
    ReviewDecision: "",
    CIStatus: "",
    CIChecksJSON: "",
    MergeableState: "clean",
    URL: `https://github.com/acme/widgets/pull/${number}`,
    repo_owner: "acme",
    repo_name: "widgets",
    repo: {
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      name: "widgets",
      repo_path: "acme/widgets",
    },
    ...overrides,
  } as PullRequest;
}

function renderChip(
  chipProps: ComponentProps<typeof MergeQueueChip>,
  options: {
    readonly get?: RouteMethod;
    readonly navigate?: ReturnType<typeof vi.fn>;
    readonly eventSubscribers?: Set<(event: { type: string }) => void>;
    readonly syncSubscribers?: Set<() => void>;
  } = {},
) {
  const get = options.get ?? vi.fn(async () => ({ data: [] }));
  const navigate = options.navigate ?? vi.fn();
  const client = makeGeneratedClientFromRouteMocks({ GET: get });
  const runtime = makeTestAppRuntime(client);
  runtimes.add(runtime);

  const stores: Record<string, unknown> = {};
  if (options.eventSubscribers) {
    const subscribers = options.eventSubscribers;
    stores.events = {
      subscribeWorkspaceEvents: (subscriber: (event: { type: string }) => void) => {
        subscribers.add(subscriber);
        return () => subscribers.delete(subscriber);
      },
    };
  }
  if (options.syncSubscribers) {
    const subscribers = options.syncSubscribers;
    stores.sync = {
      subscribeSyncComplete: (subscriber: () => void) => {
        subscribers.add(subscriber);
        return () => subscribers.delete(subscriber);
      },
    };
  }

  const rendered = render(MergeQueueChipTestHarness, {
    props: { runtime, chipProps },
    context: new Map<symbol, unknown>([
      [STORES_KEY, stores],
      [NAVIGATE_KEY, navigate],
    ]),
  });

  return { ...rendered, get, navigate, runtime };
}

describe("MergeQueueChip", () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-07-10T15:10:00Z"));
  });

  afterEach(async () => {
    cleanup();
    await Promise.all(Array.from(runtimes, (runtime) => Effect.runPromise(runtime.disposeEffect)));
    runtimes.clear();
    vi.useRealTimers();
  });

  it("shows only the queue position, with the queue state, enqueue time, and ETA in the tooltip", () => {
    renderChip({
      entry: {
        branch: "main",
        position: 2,
        state: "awaiting_checks",
        enqueued_at: "2026-07-10T15:05:00Z",
        estimated_time_to_merge_seconds: 720,
        observed_at: "2026-07-10T15:09:00Z",
      },
    });

    const chip = screen.getByText("#2 in queue").closest(".kit-chip");
    expect(chip?.classList.contains("kit-chip--tone-muted")).toBe(true);
    const title = chip?.getAttribute("title") ?? "";
    expect(title).toContain("Queue state: Awaiting checks.");
    expect(title).toContain("Added 5m ago");
    expect(title).toContain("Estimated to merge in about 12 min.");
  });

  it("names the branch an unmergeable entry cannot merge into", () => {
    renderChip({
      entry: {
        branch: "main",
        position: 2,
        state: "unmergeable",
        enqueued_at: "2026-07-10T15:05:00Z",
        observed_at: "2026-07-10T15:09:00Z",
      },
    });

    const chip = screen.getByText("#2 in queue").closest(".kit-chip");
    expect(chip?.getAttribute("title")).toMatch(/^Queue state: Unmergeable\. Can't merge into main\. Added 5m ago/);
  });

  it.each(["queued", "awaiting_checks", "mergeable", "unmergeable", "locked", "waiting_for_capacity"])(
    "keeps the %s queue state calm, as the provider's own header does",
    (state) => {
      renderChip({
        entry: {
          branch: "main",
          position: 2,
          state,
          enqueued_at: "2026-07-10T15:05:00Z",
          observed_at: "2026-07-10T15:09:00Z",
        },
      });

      const chip = screen.getByText("#2 in queue").closest(".kit-chip");
      expect(chip?.classList.contains("kit-chip--tone-muted")).toBe(true);
      expect(chip?.getAttribute("title")).not.toContain("Estimated");
    },
  );

  it("does not repeat a plain queued state in the tooltip", () => {
    renderChip({
      entry: {
        branch: "main",
        position: 3,
        state: "queued",
        enqueued_at: "2026-07-10T15:05:00Z",
        observed_at: "2026-07-10T15:09:00Z",
      },
    });

    expect(screen.getByText("#3 in queue").closest(".kit-chip")?.getAttribute("title")).not.toContain("Queue state");
  });

  it("humanizes an unrecognized provider state in the tooltip", () => {
    renderChip({
      entry: {
        branch: "main",
        position: 4,
        state: "waiting_for_capacity",
        enqueued_at: "2026-07-10T15:05:00Z",
        observed_at: "2026-07-10T15:09:00Z",
      },
    });

    expect(screen.getByText("#4 in queue").closest(".kit-chip")?.getAttribute("title")).toContain(
      "Queue state: Waiting for capacity.",
    );
  });

  it("renders nothing for an entry Forge just enqueued before sync observes its position", () => {
    const { container } = renderChip({
      entry: {
        branch: "main",
        position: 0,
        state: "queued",
        enqueued_at: "2026-07-10T15:09:00Z",
        observed_at: "2026-07-10T15:09:00Z",
      },
    });

    expect(container.querySelector(".kit-chip")).toBeNull();
  });

  it("shows a danger chip with the humanized reason when the queue removed the pull request", () => {
    renderChip({
      removal: { branch: "main", removed_at: "2026-07-10T14:10:00Z", reason: "branch_protection_failure" },
    });

    const chip = screen.getByText("Removed from queue").closest(".kit-chip");
    expect(chip?.classList.contains("kit-chip--tone-danger")).toBe(true);
    expect(chip?.getAttribute("title")).toContain("1h ago");
    expect(chip?.getAttribute("title")).toContain("Branch protection failure");
  });

  it("names the failed merge group checks in the removal tooltip", () => {
    renderChip({
      removal: {
        branch: "main",
        removed_at: "2026-07-10T14:10:00Z",
        reason: "failed_checks",
        failed_checks: [{ name: "unit tests", url: "https://ci.example.com/3" }, { name: "ci/external" }],
      },
    });

    const chip = screen.getByText("Removed from queue").closest(".kit-chip");
    expect(chip?.getAttribute("title")).toContain("Failed checks. Failed in the merge group: unit tests, ci/external.");
  });

  it("renders nothing without queue state", () => {
    const { container } = renderChip({});

    expect(container.querySelector(".kit-chip")).toBeNull();
  });

  it("expands on click to load and show the branch's merge queue in queue order, and collapses on a second click", async () => {
    const get = vi.fn(async () => ({
      data: [
        mkPR(12, {
          Title: "Second in line",
          merge_queue: {
            branch: "main",
            position: 2,
            state: "awaiting_checks",
            enqueued_at: "2026-07-10T15:05:00Z",
            observed_at: "2026-07-10T15:09:00Z",
          },
        }),
        mkPR(11, {
          Title: "Front of queue",
          Author: "mona",
          AuthorDisplayName: "Mona",
          merge_queue: {
            branch: "main",
            position: 1,
            state: "mergeable",
            enqueued_at: "2026-07-10T15:00:00Z",
            observed_at: "2026-07-10T15:09:00Z",
            estimated_time_to_merge_seconds: 300,
          },
        }),
        mkPR(99, {
          Title: "Other branch queue",
          BaseBranch: "release/1.x",
          merge_queue: {
            branch: "release/1.x",
            position: 1,
            state: "queued",
            enqueued_at: "2026-07-10T15:01:00Z",
            observed_at: "2026-07-10T15:09:00Z",
          },
        }),
      ],
    }));

    renderChip(
      {
        ...repoContext,
        entry: {
          branch: "main",
          position: 2,
          state: "awaiting_checks",
          enqueued_at: "2026-07-10T15:05:00Z",
          observed_at: "2026-07-10T15:09:00Z",
        },
      },
      { get },
    );

    expect(get).not.toHaveBeenCalled();

    const trigger = screen.getByTestId("merge-queue-chip");
    await fireEvent.click(trigger);

    const panel = await screen.findByRole("region", { name: "main merge queue" });
    const list = await within(panel).findByRole("list", { name: "Queued pull requests" });
    expect(get).toHaveBeenCalledWith(
      "/pulls",
      expect.objectContaining({
        params: { query: { state: "open", attributes: "merge_queue", repo: "github|github.com/acme/widgets" } },
      }),
    );

    const rows = within(list).getAllByRole("link");
    expect(rows.map((row) => row.textContent?.replace(/\s+/g, " ").trim())).toEqual([
      "1 #11 Front of queue Ready to merge Mona · 10m ago · merges in about 5 min",
      "2 #12 Second in line Awaiting checks octocat · 5m ago",
    ]);
    expect(rows[0]?.getAttribute("aria-current")).toBeNull();
    expect(rows[1]?.getAttribute("aria-current")).toBe("true");
    expect(within(panel).queryByText("Other branch queue")).toBeNull();
    expect(within(panel).getByText("2 queued")).toBeTruthy();
    expect(within(panel).getByRole("link", { name: "Open this merge queue on GitHub" }).getAttribute("href")).toBe(
      "https://github.com/acme/widgets/queue/main",
    );

    await fireEvent.click(trigger);
    expect(screen.queryByRole("region", { name: "main merge queue" })).toBeNull();
  });

  it("navigates when clicking another queued PR, ignores clicks on the current PR, and opens All queues", async () => {
    const onmembernavigate = vi.fn(() => true);
    const get = vi.fn(async () => ({
      data: [
        mkPR(11, {
          Title: "Front of queue",
          merge_queue: {
            branch: "main",
            position: 1,
            state: "mergeable",
            enqueued_at: "2026-07-10T15:00:00Z",
            observed_at: "2026-07-10T15:09:00Z",
          },
        }),
        mkPR(12, {
          Title: "Current PR",
          merge_queue: {
            branch: "main",
            position: 2,
            state: "queued",
            enqueued_at: "2026-07-10T15:05:00Z",
            observed_at: "2026-07-10T15:09:00Z",
          },
        }),
      ],
    }));

    const { navigate } = renderChip(
      {
        ...repoContext,
        entry: {
          branch: "main",
          position: 2,
          state: "queued",
          enqueued_at: "2026-07-10T15:05:00Z",
          observed_at: "2026-07-10T15:09:00Z",
        },
        onmembernavigate,
      },
      { get },
    );

    await fireEvent.click(screen.getByTestId("merge-queue-chip"));
    const panel = await screen.findByRole("region", { name: "main merge queue" });

    await fireEvent.click(await within(panel).findByRole("link", { name: /Current PR/ }));
    expect(onmembernavigate).not.toHaveBeenCalled();
    expect(navigate).not.toHaveBeenCalled();

    await fireEvent.click(within(panel).getByRole("link", { name: /Front of queue/ }));
    expect(onmembernavigate).toHaveBeenCalledWith(
      expect.objectContaining({
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "widgets",
        repoPath: "acme/widgets",
        number: 11,
      }),
    );

    await fireEvent.click(within(panel).getByRole("link", { name: "All queues" }));
    expect(navigate).toHaveBeenCalledWith("/queues");
  });

  it("expands the Removed from queue chip to show queued and removed pull requests", async () => {
    const get = vi.fn(async () => ({
      data: [
        mkPR(11, {
          Title: "Still queued",
          merge_queue: {
            branch: "main",
            position: 1,
            state: "awaiting_checks",
            enqueued_at: "2026-07-10T15:00:00Z",
            observed_at: "2026-07-10T15:09:00Z",
          },
        }),
        mkPR(12, {
          Title: "Kicked out",
          merge_queue_removal: {
            branch: "main",
            reason: "failed_checks",
            removed_at: "2026-07-10T14:40:00Z",
            failed_checks: [{ name: "e2e (chromium)", url: "https://ci.example/run/1" }],
          },
        }),
      ],
    }));

    renderChip(
      {
        ...repoContext,
        removal: {
          branch: "main",
          reason: "failed_checks",
          removed_at: "2026-07-10T14:40:00Z",
          failed_checks: [{ name: "e2e (chromium)", url: "https://ci.example/run/1" }],
        },
      },
      { get },
    );

    await fireEvent.click(screen.getByTestId("merge-queue-chip"));
    const panel = await screen.findByRole("region", { name: "main merge queue" });
    expect(await within(panel).findByText("1 queued · 1 removed")).toBeTruthy();
    expect(within(panel).getByRole("link", { name: /Still queued/ })).toBeTruthy();
    const removedLink = within(panel).getByRole("link", { name: /Kicked out/ });
    expect(removedLink.getAttribute("aria-current")).toBe("true");
    expect(removedLink.textContent).toContain("Failed checks");
    expect(removedLink.textContent).toContain("e2e (chromium)");
  });

  it("shows an empty state for a known branch when only another branch has queue entries", async () => {
    const get = vi.fn(async () => ({
      data: [
        mkPR(99, {
          Title: "Release branch change",
          BaseBranch: "release",
          URL: "https://github.com/acme/widgets/pull/99",
          merge_queue: {
            branch: "release",
            position: 1,
            state: "queued",
            enqueued_at: "2026-07-10T15:00:00Z",
            observed_at: "2026-07-10T15:09:00Z",
          },
        }),
      ],
    }));

    renderChip(
      {
        ...repoContext,
        removal: {
          branch: "main",
          reason: "failed_checks",
          removed_at: "2026-07-10T14:40:00Z",
        },
      },
      { get },
    );

    await fireEvent.click(screen.getByTestId("merge-queue-chip"));
    const panel = await screen.findByRole("region", { name: "main merge queue" });
    expect(await within(panel).findByText("No pull requests in this merge queue")).toBeTruthy();
    expect(within(panel).queryByText("Release branch change")).toBeNull();
    expect(within(panel).getByText("main")).toBeTruthy();
    expect(within(panel).queryByText("release")).toBeNull();
    expect(within(panel).getByRole("link", { name: "Open this merge queue on GitHub" }).getAttribute("href")).toBe(
      "https://github.com/acme/widgets/queue/main",
    );
  });

  it("shows an error with retry when loading fails and recovers on retry", async () => {
    const get = vi
      .fn<RouteMethod>()
      .mockResolvedValueOnce({
        error: { status: 500, detail: "Queue query failed" },
        response: new Response(null, { status: 500 }),
      })
      .mockResolvedValueOnce({
        data: [
          mkPR(12, {
            Title: "Recovered entry",
            merge_queue: {
              branch: "main",
              position: 1,
              state: "queued",
              enqueued_at: "2026-07-10T15:05:00Z",
              observed_at: "2026-07-10T15:09:00Z",
            },
          }),
        ],
      });

    renderChip(
      {
        ...repoContext,
        entry: {
          branch: "main",
          position: 1,
          state: "queued",
          enqueued_at: "2026-07-10T15:05:00Z",
          observed_at: "2026-07-10T15:09:00Z",
        },
      },
      { get },
    );

    await fireEvent.click(screen.getByTestId("merge-queue-chip"));
    expect(await screen.findByText("Queue query failed")).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("link", { name: /Recovered entry/ })).toBeTruthy();
  });

  it("refreshes the open panel on data_changed events and skips fetches while collapsed", async () => {
    const eventSubscribers = new Set<(event: { type: string }) => void>();
    const get = vi
      .fn<RouteMethod>()
      .mockResolvedValueOnce({
        data: [
          mkPR(12, {
            Title: "Initial title",
            merge_queue: {
              branch: "main",
              position: 2,
              state: "queued",
              enqueued_at: "2026-07-10T15:05:00Z",
              observed_at: "2026-07-10T15:09:00Z",
            },
          }),
        ],
      })
      .mockResolvedValueOnce({
        data: [
          mkPR(12, {
            Title: "Updated title",
            merge_queue: {
              branch: "main",
              position: 1,
              state: "mergeable",
              enqueued_at: "2026-07-10T15:05:00Z",
              observed_at: "2026-07-10T15:10:00Z",
            },
          }),
        ],
      });

    renderChip(
      {
        ...repoContext,
        entry: {
          branch: "main",
          position: 2,
          state: "queued",
          enqueued_at: "2026-07-10T15:05:00Z",
          observed_at: "2026-07-10T15:09:00Z",
        },
      },
      { get, eventSubscribers },
    );

    for (const subscriber of eventSubscribers) subscriber({ type: "data_changed" });
    expect(get).not.toHaveBeenCalled();

    await fireEvent.click(screen.getByTestId("merge-queue-chip"));
    expect(await screen.findByRole("link", { name: /Initial title/ })).toBeTruthy();

    for (const subscriber of eventSubscribers) subscriber({ type: "data_changed" });
    await waitFor(() => expect(screen.getByRole("link", { name: /Updated title/ })).toBeTruthy());
  });

  it("shares an in-flight read across repeated update events, refreshes after completion, and aborts on close", async () => {
    const eventSubscribers = new Set<(event: { type: string }) => void>();
    const syncSubscribers = new Set<() => void>();
    const first = Promise.withResolvers<{ data: PullRequest[] }>();
    const signals: AbortSignal[] = [];
    const get = vi
      .fn<RouteMethod>()
      .mockImplementationOnce((_path: string, opts?: { signal?: AbortSignal }) => {
        if (opts?.signal) signals.push(opts.signal);
        return first.promise;
      })
      .mockImplementationOnce((_path: string, opts?: { signal?: AbortSignal }) => {
        if (opts?.signal) signals.push(opts.signal);
        return Promise.resolve({
          data: [
            mkPR(12, {
              Title: "Refreshed after completion",
              merge_queue: {
                branch: "main",
                position: 1,
                state: "mergeable",
                enqueued_at: "2026-07-10T15:05:00Z",
                observed_at: "2026-07-10T15:10:00Z",
              },
            }),
          ],
        });
      })
      .mockImplementationOnce((_path: string, opts?: { signal?: AbortSignal }) => {
        if (opts?.signal) signals.push(opts.signal);
        return new Promise(() => undefined);
      });

    renderChip(
      {
        ...repoContext,
        entry: {
          branch: "main",
          position: 2,
          state: "queued",
          enqueued_at: "2026-07-10T15:05:00Z",
          observed_at: "2026-07-10T15:09:00Z",
        },
      },
      { get, eventSubscribers, syncSubscribers },
    );

    const trigger = screen.getByTestId("merge-queue-chip");
    await fireEvent.click(trigger);
    await waitFor(() => expect(get).toHaveBeenCalledTimes(1));

    for (const subscriber of eventSubscribers) subscriber({ type: "data_changed" });
    for (const subscriber of syncSubscribers) subscriber();
    for (const subscriber of eventSubscribers) subscriber({ type: "open" });

    expect(get).toHaveBeenCalledTimes(1);
    expect(signals[0]?.aborted).toBe(false);

    first.resolve({
      data: [
        mkPR(12, {
          Title: "Delayed initial load",
          merge_queue: {
            branch: "main",
            position: 2,
            state: "queued",
            enqueued_at: "2026-07-10T15:05:00Z",
            observed_at: "2026-07-10T15:09:00Z",
          },
        }),
      ],
    });
    expect(await screen.findByRole("link", { name: /Delayed initial load/ })).toBeTruthy();

    for (const subscriber of eventSubscribers) subscriber({ type: "data_changed" });
    expect(await screen.findByRole("link", { name: /Refreshed after completion/ })).toBeTruthy();
    expect(get).toHaveBeenCalledTimes(2);

    for (const subscriber of syncSubscribers) subscriber();
    await waitFor(() => expect(get).toHaveBeenCalledTimes(3));
    expect(signals[2]?.aborted).toBe(false);

    await fireEvent.click(trigger);
    await waitFor(() => expect(signals[2]?.aborted).toBe(true));
  });

  it("aborts the previous repository read when switching to another repository while expanded", async () => {
    const signals: AbortSignal[] = [];
    const get = vi
      .fn<RouteMethod>()
      .mockImplementationOnce((_path: string, opts?: { signal?: AbortSignal }) => {
        if (opts?.signal) signals.push(opts.signal);
        return new Promise(() => undefined);
      })
      .mockImplementationOnce((_path: string, opts?: { signal?: AbortSignal }) => {
        if (opts?.signal) signals.push(opts.signal);
        return Promise.resolve({
          data: [
            mkPR(20, {
              Title: "Other repo queue entry",
              URL: "https://github.com/acme/gadgets/pull/20",
              repo_owner: "acme",
              repo_name: "gadgets",
              repo: {
                provider: "github",
                platform_host: "github.com",
                owner: "acme",
                name: "gadgets",
                repo_path: "acme/gadgets",
                capabilities: providerCapabilities(),
              },
              merge_queue: {
                branch: "main",
                position: 1,
                state: "queued",
                enqueued_at: "2026-07-10T15:05:00Z",
                observed_at: "2026-07-10T15:09:00Z",
              },
            }),
          ],
        });
      });

    const entry = {
      branch: "main",
      position: 1,
      state: "queued",
      enqueued_at: "2026-07-10T15:05:00Z",
      observed_at: "2026-07-10T15:09:00Z",
    };
    const { rerender, runtime } = renderChip({ ...repoContext, entry, expanded: true }, { get });

    await waitFor(() => expect(get).toHaveBeenCalledTimes(1));
    expect(signals[0]?.aborted).toBe(false);

    await rerender({
      runtime,
      chipProps: {
        ...repoContext,
        repoPath: "acme/gadgets",
        number: 20,
        pullURL: "https://github.com/acme/gadgets/pull/20",
        entry,
        expanded: true,
      },
    });

    await waitFor(() => expect(signals[0]?.aborted).toBe(true));
    expect(await screen.findByRole("link", { name: /Other repo queue entry/ })).toBeTruthy();
  });

  it("reports toggle callback values and leaves expansion to the parent when controlled", async () => {
    const ontoggle = vi.fn();
    renderChip({
      ...repoContext,
      entry: {
        branch: "main",
        position: 2,
        state: "queued",
        enqueued_at: "2026-07-10T15:05:00Z",
        observed_at: "2026-07-10T15:09:00Z",
      },
      ontoggle,
    });

    await fireEvent.click(screen.getByTestId("merge-queue-chip"));
    expect(ontoggle).toHaveBeenCalledWith(true);
    expect(screen.queryByRole("region", { name: "main merge queue" })).toBeNull();
  });
});
