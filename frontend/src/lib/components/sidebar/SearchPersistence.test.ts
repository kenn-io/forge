import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Effect } from "effect";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { makeAppRuntime } from "../../app/runtime.js";
import { createAppStores } from "../../app-stores.svelte.js";
import { HOST_STATE_KEY, NAVIGATE_KEY, SIDEBAR_KEY, STORES_KEY } from "../../context.js";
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
  "flushes pending search on pagehide, restores it on reload, and clears it immediately, issues=%s, presentation=%s",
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
      return runtime;
    };

    const first = mountFresh();
    try {
      await waitFor(() => expect(queries).toEqual([null]));
      const input = screen.getByRole("searchbox", {
        name: issues ? "Search issues" : "Search PRs",
      }) as HTMLInputElement;
      await fireEvent.input(input, { target: { value: "@acme" } });
      // Simulate immediate browser reload before the 300ms debounce timer fires.
      window.dispatchEvent(new Event("pagehide"));
    } finally {
      cleanup();
      await Effect.runPromise(first.disposeEffect);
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
      await Effect.runPromise(reloaded.disposeEffect);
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
      await Effect.runPromise(afterClear.disposeEffect);
    }
  },
);
