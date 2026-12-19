import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Effect } from "effect";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { makeAppRuntime } from "../../app/runtime.js";
import { createAppStores } from "../../app-stores.svelte.js";
import { HOST_STATE_KEY, NAVIGATE_KEY, SIDEBAR_KEY, STORES_KEY } from "../../context.js";
import { readSearchFilter } from "../../stores/search-filter.js";
import { createMockApiFetch } from "../../../test/mockApiFetch.js";
import Harness from "./SearchTelemetryTestHarness.svelte";

beforeEach(() => {
  localStorage.clear();
});

afterEach(() => {
  cleanup();
  localStorage.clear();
  vi.unstubAllGlobals();
});

it.each([
  [false, "sidebar"],
  [true, "sidebar"],
  [false, "focus"],
  [true, "focus"],
] as const)(
  "persists search on keystroke before debounce settles, restores it on reload, and clears it immediately, issues=%s, presentation=%s",
  async (issues, presentation) => {
    const endpoint = issues ? "/api/v1/issues" : "/api/v1/pulls";
    const queries: (string | null)[] = [];
    const api = createMockApiFetch([
      ({ url }) => {
        if (url.pathname !== endpoint) return undefined;
        queries.push(url.searchParams.get("q"));
        return Response.json([]);
      },
    ]);
    vi.stubGlobal("fetch", api.fetch);

    const mountFresh = () => {
      const runtime = makeAppRuntime();
      const { stores } = createAppStores({ runtime });
      render(Harness, {
        props: { runtime, issues, presentation },
        context: new Map<symbol, unknown>([
          [STORES_KEY, stores],
          [NAVIGATE_KEY, vi.fn()],
          [SIDEBAR_KEY, { toggleSidebar: vi.fn() }],
          [HOST_STATE_KEY, {}],
        ]),
      });
      return { runtime, stores };
    };

    const first = mountFresh();
    try {
      await waitFor(() => expect(queries).toEqual([null]));
      const input = screen.getByRole("searchbox", {
        name: issues ? "Search issues" : "Search PRs",
      }) as HTMLInputElement;
      // Typing saves immediately while keeping store updates and fetches debounced.
      await fireEvent.input(input, { target: { value: "@acme" } });
      expect(readSearchFilter(issues ? "issues" : "pulls")).toBe("@acme");
      expect(issues ? first.stores.issues.getIssueSearchQuery() : first.stores.pulls.getSearchQuery()).toBeUndefined();
      expect(queries).toEqual([null]);
    } finally {
      cleanup();
      await Effect.runPromise(first.runtime.disposeEffect);
    }

    queries.length = 0;
    const reloaded = mountFresh();
    try {
      const input = screen.getByRole("searchbox", {
        name: issues ? "Search issues" : "Search PRs",
      }) as HTMLInputElement;
      expect(input.value).toBe("@acme");
      await waitFor(() => expect(queries).toEqual(["@acme"]));

      await fireEvent.click(screen.getByRole("button", { name: "Clear search" }));
      await waitFor(() => expect(queries).toEqual(["@acme", null]));
    } finally {
      cleanup();
      await Effect.runPromise(reloaded.runtime.disposeEffect);
    }

    queries.length = 0;
    const afterClear = mountFresh();
    try {
      const input = screen.getByRole("searchbox", {
        name: issues ? "Search issues" : "Search PRs",
      }) as HTMLInputElement;
      expect(input.value).toBe("");
      await waitFor(() => expect(queries).toEqual([null]));
    } finally {
      cleanup();
      await Effect.runPromise(afterClear.runtime.disposeEffect);
    }
  },
);

it.each([
  [false, "sidebar"],
  [true, "sidebar"],
  [false, "focus"],
  [true, "focus"],
] as const)(
  "commits pending search to the live store when unmounting before debounce settles, issues=%s, presentation=%s",
  async (issues, presentation) => {
    const endpoint = issues ? "/api/v1/issues" : "/api/v1/pulls";
    const queries: (string | null)[] = [];
    const api = createMockApiFetch([
      ({ url }) => {
        if (url.pathname !== endpoint) return undefined;
        queries.push(url.searchParams.get("q"));
        return Response.json([]);
      },
    ]);
    vi.stubGlobal("fetch", api.fetch);

    const runtime = makeAppRuntime();
    const { stores } = createAppStores({ runtime });
    const context = new Map<symbol, unknown>([
      [STORES_KEY, stores],
      [NAVIGATE_KEY, vi.fn()],
      [SIDEBAR_KEY, { toggleSidebar: vi.fn() }],
      [HOST_STATE_KEY, {}],
    ]);

    try {
      const first = render(Harness, {
        props: { runtime, issues, presentation },
        context,
      });
      await waitFor(() => expect(queries).toEqual([null]));

      const input = screen.getByRole("searchbox", {
        name: issues ? "Search issues" : "Search PRs",
      }) as HTMLInputElement;
      await fireEvent.input(input, { target: { value: "@acme" } });
      first.unmount();

      expect(readSearchFilter(issues ? "issues" : "pulls")).toBe("@acme");
      expect(issues ? stores.issues.getIssueSearchQuery() : stores.pulls.getSearchQuery()).toBe("@acme");

      queries.length = 0;
      render(Harness, {
        props: { runtime, issues, presentation },
        context,
      });
      const reopened = screen.getByRole("searchbox", {
        name: issues ? "Search issues" : "Search PRs",
      }) as HTMLInputElement;
      expect(reopened.value).toBe("@acme");
      await waitFor(() => expect(queries).toEqual(["@acme"]));
    } finally {
      cleanup();
      await Effect.runPromise(runtime.disposeEffect);
    }
  },
);

it("commits pending Focus search to the store on repo switch within 300ms", async () => {
  const pullQueries: { repo: string | null; q: string | null }[] = [];
  const api = createMockApiFetch([
    ({ url }) => {
      if (url.pathname === "/api/v1/pulls") {
        pullQueries.push({ repo: url.searchParams.get("repo"), q: url.searchParams.get("q") });
        return Response.json([]);
      }
      return undefined;
    },
  ]);
  vi.stubGlobal("fetch", api.fetch);

  const runtime = makeAppRuntime();
  const { stores } = createAppStores({ runtime });
  const context = new Map<symbol, unknown>([
    [STORES_KEY, stores],
    [NAVIGATE_KEY, vi.fn()],
    [SIDEBAR_KEY, { toggleSidebar: vi.fn() }],
    [HOST_STATE_KEY, {}],
  ]);

  try {
    const view = render(Harness, {
      props: { runtime, issues: false, presentation: "focus" },
      context,
    });
    await waitFor(() => expect(pullQueries).toEqual([{ repo: null, q: null }]));

    const prInput = screen.getByRole("searchbox", { name: "Search PRs" }) as HTMLInputElement;
    await fireEvent.input(prInput, { target: { value: "@acme" } });
    // Switch repo before debounce settles: pending PR search commits and applies to new repo load.
    await view.rerender({ runtime, issues: false, presentation: "focus", repo: "acme/widgets" });

    await waitFor(() => expect(pullQueries).toContainEqual({ repo: "acme/widgets", q: "@acme" }));
    expect(stores.pulls.getSearchQuery()).toBe("@acme");
    expect(prInput.value).toBe("@acme");
  } finally {
    cleanup();
    await Effect.runPromise(runtime.disposeEffect);
  }
});
