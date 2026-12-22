import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Effect } from "effect";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { makeAppRuntime, type OwnedAppRuntime } from "../../app/runtime.js";
import { createAppStores } from "../../app-stores.svelte.js";
import { HOST_STATE_KEY, NAVIGATE_KEY, SIDEBAR_KEY, STORES_KEY } from "../../context.js";
import { readSearchFilter } from "../../stores/search-filter.js";
import { createMockApiFetch } from "../../../test/mockApiFetch.js";
import Harness from "./SearchTelemetryTestHarness.svelte";

let runtime: OwnedAppRuntime | undefined;

async function resetRuntime() {
  cleanup();
  if (runtime) await Effect.runPromise(runtime.disposeEffect);
  runtime = undefined;
}

afterEach(async () => {
  vi.useRealTimers();
  await resetRuntime();
  localStorage.clear();
  vi.unstubAllGlobals();
});

it.each([
  [false, "sidebar"],
  [true, "sidebar"],
  [false, "focus"],
  [true, "focus"],
] as const)(
  "persists search before debounce settles, flushes on unmount, restores across reload, and clears immediately, issues=%s, presentation=%s",
  async (issues, presentation) => {
    const endpoint = issues ? "/api/v1/issues" : "/api/v1/pulls";
    const queries: (string | null)[] = [];
    vi.stubGlobal(
      "fetch",
      createMockApiFetch([
        ({ url }) => {
          if (url.pathname !== endpoint) return undefined;
          queries.push(url.searchParams.get("q"));
          return Response.json([]);
        },
      ]).fetch,
    );
    let stores!: ReturnType<typeof createAppStores>["stores"];
    const mountFresh = async () => {
      await resetRuntime();
      queries.length = 0;
      runtime = makeAppRuntime();
      ({ stores } = createAppStores({ runtime }));
      return render(Harness, {
        props: { runtime, issues, presentation },
        context: new Map<symbol, unknown>([
          [STORES_KEY, stores],
          [NAVIGATE_KEY, vi.fn()],
          [SIDEBAR_KEY, { toggleSidebar: vi.fn() }],
          [HOST_STATE_KEY, {}],
        ]),
      });
    };
    const searchbox = () =>
      screen.getByRole<HTMLInputElement>("searchbox", { name: issues ? "Search issues" : "Search PRs" });
    const storeQuery = () => (issues ? stores.issues.getIssueSearchQuery() : stores.pulls.getSearchQuery());

    const view = await mountFresh();
    await waitFor(() => expect(queries).toEqual([null]));

    // Typing saves immediately while keeping store updates and fetches debounced.
    await fireEvent.input(searchbox(), { target: { value: "@acme" } });
    expect(readSearchFilter(issues ? "issues" : "pulls")).toBe("@acme");
    expect(storeQuery()).toBeUndefined();
    expect(queries).toEqual([null]);

    // Switching views before debounce commits pending search and keeps the incoming field in sync.
    queries.length = 0;
    await view.rerender({ runtime: runtime!, issues, presentation: presentation === "focus" ? "sidebar" : "focus" });
    expect(storeQuery()).toBe("@acme");
    expect(searchbox().value).toBe("@acme");
    await waitFor(() => expect(queries).toEqual(["@acme"]));

    // Reloading with a fresh store restores the saved query from browser storage.
    await mountFresh();
    expect(searchbox().value).toBe("@acme");
    await waitFor(() => expect(queries).toEqual(["@acme"]));

    await fireEvent.click(screen.getByRole("button", { name: "Clear search" }));
    expect(storeQuery()).toBeUndefined();
    await waitFor(() => expect(queries).toEqual(["@acme", null]));

    await mountFresh();
    expect(searchbox().value).toBe("");
    await waitFor(() => expect(queries).toEqual([null]));
  },
);

it.each([
  [false, "sidebar"],
  [true, "sidebar"],
  [false, "focus"],
  [true, "focus"],
] as const)(
  "cancels pending debounced search and clears persisted query when pinning typed search, issues=%s, presentation=%s",
  async (issues, presentation) => {
    const surface = issues ? "issues" : "pulls";
    const endpoint = issues ? "/api/v1/issues" : "/api/v1/pulls";
    vi.stubGlobal(
      "fetch",
      createMockApiFetch([
        ({ method, url, bodyText }) => {
          if (method === "PUT" && url.pathname === "/api/v1/settings") {
            const body = JSON.parse(bodyText || "{}") as { pinned_filters?: unknown[] };
            return Response.json({
              pinned_filters: body.pinned_filters ?? [],
              provider_settings_loaded: true,
            });
          }
          if (url.pathname === endpoint) return Response.json([]);
          return undefined;
        },
      ]).fetch,
    );
    let stores!: ReturnType<typeof createAppStores>["stores"];
    const mountFresh = async () => {
      await resetRuntime();
      runtime = makeAppRuntime();
      ({ stores } = createAppStores({ runtime }));
      stores.settings.setPinnedFilters([], true);
      return render(Harness, {
        props: { runtime, issues, presentation },
        context: new Map<symbol, unknown>([
          [STORES_KEY, stores],
          [NAVIGATE_KEY, vi.fn()],
          [SIDEBAR_KEY, { toggleSidebar: vi.fn() }],
          [HOST_STATE_KEY, {}],
        ]),
      });
    };
    const searchbox = () =>
      screen.getByRole<HTMLInputElement>("searchbox", { name: issues ? "Search issues" : "Search PRs" });
    const storeQuery = () => (issues ? stores.issues.getIssueSearchQuery() : stores.pulls.getSearchQuery());

    await mountFresh();
    vi.useFakeTimers();

    await fireEvent.input(searchbox(), { target: { value: "@acme" } });
    expect(readSearchFilter(surface)).toBe("@acme");
    expect(storeQuery()).toBeUndefined();

    await fireEvent.click(screen.getByRole("button", { name: "Pin filter" }));
    await fireEvent.click(screen.getByRole("button", { name: "Pin" }));
    await vi.advanceTimersByTimeAsync(0);

    expect(searchbox().value).toBe("");
    expect(storeQuery()).toBeUndefined();
    expect(readSearchFilter(surface)).toBeUndefined();

    // Advance past the 300ms debounce so an uncancelled timer would restore "@acme".
    await vi.advanceTimersByTimeAsync(350);
    expect(storeQuery()).toBeUndefined();
    expect(readSearchFilter(surface)).toBeUndefined();

    vi.useRealTimers();
    await mountFresh();
    expect(searchbox().value).toBe("");
  },
);
