import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { createMockApiFetch, jsonResponse, type MockRouteOverride } from "../../test/mockApiFetch.js";
import { worklistResponse, worklistRoutes, type WorklistServer } from "../../test/worklistFixtures.js";
import { readWorklistStateFilter } from "../components/worklists/worklist-items.js";
import { NAVIGATE_KEY, STORES_KEY } from "../context.js";
import { resetModalStack } from "../stores/keyboard/modal-stack.svelte.js";
import { readMobileListOrigin } from "../stores/mobile-list-return.js";
import { readSearchFilter, writeSearchFilter } from "../stores/search-filter.js";
import { navigate, replaceUrl } from "../stores/router.svelte.js";
import { createGroupingStore } from "../stores/grouping.svelte.js";
import { createPinnedQueryFiltersStore } from "../stores/pinned-query-filters.svelte.js";
import { createSettingsStore } from "../stores/settings.svelte.js";
import { createWorklistsStore } from "../stores/worklists.svelte.js";
import type { NavigateCallback } from "../types.js";
import MobileWorklistView from "./MobileWorklistViewTestHarness.svelte";

const originalFetch = globalThis.fetch;

const appNavigate: NavigateCallback = (event, options) => {
  const path = typeof event === "string" ? event : event.path;
  if (options?.replace) replaceUrl(path, options.state);
  else navigate(path, options?.state);
};

function currentPath(): string {
  return window.location.pathname + window.location.search;
}

function rowTitles(): string[] {
  const region = screen.queryByRole("region", { name: /items$/ });
  if (!region) return [];
  return within(region)
    .queryAllByRole("listitem")
    .map((item) => item.querySelector(".worklist-row")?.getAttribute("aria-labelledby") ?? "")
    .map((id) => document.getElementById(id)?.textContent?.trim() ?? "");
}

function renderView(path: string, server: WorklistServer, overrides: MockRouteOverride[] = []) {
  globalThis.fetch = createMockApiFetch([...overrides, worklistRoutes(server)]).fetch;
  navigate(path);
  const stores = {
    worklists: createWorklistsStore(),
    settings: createSettingsStore(),
    pinnedFilters: createPinnedQueryFiltersStore(),
    grouping: createGroupingStore(),
  };
  render(MobileWorklistView, {
    context: new Map<symbol, unknown>([
      [STORES_KEY, stores],
      [NAVIGATE_KEY, appNavigate],
    ]),
  });
  return stores;
}

describe("MobileWorklistView", () => {
  let server: WorklistServer;

  beforeEach(() => {
    localStorage.clear();
    resetModalStack();
    server = {
      lists: [worklistResponse(5, "Review queue"), worklistResponse(4, "Stale issues", [])],
      requests: [],
    };
  });

  afterEach(() => {
    cleanup();
    globalThis.fetch = originalFetch;
    navigate("/");
    resetModalStack();
    localStorage.clear();
  });

  it("opens the newest list and shows its open items by section", async () => {
    renderView("/m/worklists", server);

    await waitFor(() => expect(currentPath()).toBe("/m/worklists/5"));
    await waitFor(() =>
      expect(rowTitles()).toEqual([
        "Add browser regression coverage",
        "Mirror host stub PR",
        "Theme toggle does not stick",
      ]),
    );
    expect(screen.getByRole("list", { name: "Ready to merge" })).toBeTruthy();
    expect(screen.getByRole("list", { name: "Needs a decision" })).toBeTruthy();
    expect(screen.getByText("1 of 4 done")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Worklist: Review queue" })).toBeTruthy();
  });

  it("shows closed items under All and keeps that choice for the desktop rail", async () => {
    renderView("/m/worklists/5", server);
    await waitFor(() => expect(rowTitles()).toHaveLength(3));

    await fireEvent.click(screen.getByRole("combobox", { name: "Show: Open" }));
    await fireEvent.click(screen.getByRole("option", { name: "All" }));

    await waitFor(() => expect(rowTitles()).toContain("Retire the legacy exporter"));
    expect(readWorklistStateFilter()).toBe("all");
  });

  it("filters rows by search and keeps the search after Back remounts the list", async () => {
    renderView("/m/worklists/5", server);
    await waitFor(() => expect(rowTitles()).toHaveLength(3));

    const input = screen.getByRole("searchbox", { name: "Filter worklist items" });
    await fireEvent.input(input, { target: { value: "theme" } });
    expect(readSearchFilter("worklists")).toBe("theme");
    expect(rowTitles()).toEqual(["Theme toggle does not stick"]);

    cleanup();
    renderView("/m/worklists/5", server);
    await waitFor(() => expect(rowTitles()).toEqual(["Theme toggle does not stick"]));

    cleanup();
    // Seed a different saved query than the retained module state so mount must
    // restore from browser storage rather than reusing in-memory filters.
    writeSearchFilter("worklists", "Mirror host");
    renderView("/m/worklists/5", server);
    await waitFor(() => expect(rowTitles()).toEqual(["Mirror host stub PR"]));
    expect(screen.getByRole<HTMLInputElement>("searchbox", { name: "Filter worklist items" }).value).toBe(
      "Mirror host",
    );

    await fireEvent.input(screen.getByRole("searchbox", { name: "Filter worklist items" }), {
      target: { value: "no such item" },
    });
    expect(screen.getByText("No items match this search.")).toBeTruthy();

    // The search lives for the page; clear it for later tests.
    await fireEvent.input(screen.getByRole("searchbox", { name: "Filter worklist items" }), { target: { value: "" } });
    expect(rowTitles()).toHaveLength(3);
  });

  it("clears persisted worklist search after pinning the typed query so remount stays empty", async () => {
    const settingsOverride: MockRouteOverride = ({ method, url, bodyText }) => {
      if (method !== "PUT" || url.pathname !== "/api/v1/settings") return undefined;
      const body = JSON.parse(bodyText || "{}") as { pinned_filters?: unknown[] };
      return jsonResponse({
        pinned_filters: body.pinned_filters ?? [],
        provider_settings_loaded: true,
      });
    };
    const stores = renderView("/m/worklists/5", server, [settingsOverride]);
    stores.settings.setPinnedFilters([], true);
    await waitFor(() => expect(rowTitles()).toHaveLength(3));

    const input = screen.getByRole<HTMLInputElement>("searchbox", { name: "Filter worklist items" });
    await fireEvent.input(input, { target: { value: "theme" } });
    expect(readSearchFilter("worklists")).toBe("theme");

    await fireEvent.click(screen.getByRole("button", { name: "Pin filter" }));
    await fireEvent.click(screen.getByRole("button", { name: "Pin" }));

    await waitFor(() => expect(input.value).toBe(""));
    expect(readSearchFilter("worklists")).toBeUndefined();

    cleanup();
    const remounted = renderView("/m/worklists/5", server, [settingsOverride]);
    remounted.settings.setPinnedFilters([{ query: "theme" }], true);
    await waitFor(() => expect(rowTitles()).toEqual(["Theme toggle does not stick"]));
    expect(screen.getByRole<HTMLInputElement>("searchbox", { name: "Filter worklist items" }).value).toBe("");
    expect(readSearchFilter("worklists")).toBeUndefined();
  });

  it("filters rows from the Filters panel and keeps the filters after Back remounts the list", async () => {
    renderView("/m/worklists/5", server);
    await waitFor(() => expect(rowTitles()).toHaveLength(3));

    const toggle = screen.getByRole("button", { name: "Filter" });
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    await fireEvent.click(toggle);
    const panel = screen.getByLabelText("Worklist filters");
    await fireEvent.click(within(panel).getByRole("combobox", { name: "Conflicts: Any" }));
    await fireEvent.click(screen.getByRole("option", { name: "Merge conflicts" }));

    expect(rowTitles()).toEqual(["Mirror host stub PR"]);
    expect(screen.getByRole("button", { name: "Filter (1 on)" }).getAttribute("aria-pressed")).toBe("true");

    cleanup();
    renderView("/m/worklists/5", server);
    await waitFor(() => expect(rowTitles()).toEqual(["Mirror host stub PR"]));

    // The filters live for the page; clear them for later tests.
    await fireEvent.click(screen.getByRole("button", { name: "Filter (1 on)" }));
    await fireEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    expect(rowTitles()).toHaveLength(3);
  });

  it("asks the server which items involve the viewer when Involves me is set either way", async () => {
    const items = server.lists[0]!.items;
    items.find((item) => item.number === 7)!.involves_viewer = true;
    const reads: boolean[] = [];
    renderView("/m/worklists/5", server, [
      (request) => {
        if (request.method !== "GET" || request.url.pathname !== "/api/v1/worklists/5") return null;
        const involvesMe = request.url.searchParams.get("involves_me") === "true";
        reads.push(involvesMe);
        return jsonResponse({
          ...server.lists[0]!,
          items: items.map((item) => ({ ...item, involves_viewer: involvesMe && item.involves_viewer })),
        });
      },
    ]);
    await waitFor(() => expect(rowTitles()).toHaveLength(3));
    await fireEvent.click(screen.getByRole("button", { name: "Filter" }));
    const panel = screen.getByLabelText("Worklist filters");
    const pick = async (from: string, to: string) => {
      await fireEvent.click(within(panel).getByRole("combobox", { name: `Involves me: ${from}` }));
      await fireEvent.click(screen.getByRole("option", { name: to }));
    };

    await pick("Any", "Yes");
    await waitFor(() => expect(rowTitles()).toEqual(["Theme toggle does not stick"]));
    expect(reads).toEqual([false, true]);

    await pick("Yes", "No");
    await waitFor(() => expect(rowTitles()).toEqual(["Add browser regression coverage", "Mirror host stub PR"]));
    expect(reads.slice(1).every(Boolean)).toBe(true);

    // The filters live for the page; clear them for later tests.
    await fireEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    await waitFor(() => expect(reads.at(-1)).toBe(false));
    expect(rowTitles()).toHaveLength(3);
  });

  it("opens an item in phone detail that returns to this list", async () => {
    renderView("/m/worklists/5", server);
    await waitFor(() => expect(rowTitles()).toHaveLength(3));

    await fireEvent.click(screen.getByRole("button", { name: "Theme toggle does not stick" }));

    expect(currentPath()).toBe("/focus/issues/github/acme/widgets/7?platform_repo_id=1001");
    expect(readMobileListOrigin(history.state)).toBe("worklists");
  });

  it("collapses a section and keeps it collapsed after Back remounts the list", async () => {
    renderView("/m/worklists/5", server);
    await waitFor(() => expect(rowTitles()).toHaveLength(3));

    const header = screen.getByRole("button", { name: /^Ready to merge/ });
    await fireEvent.click(header);

    expect(header.getAttribute("aria-expanded")).toBe("false");
    expect(rowTitles()).toEqual(["Theme toggle does not stick"]);

    cleanup();
    renderView("/m/worklists/5", server);
    await waitFor(() => expect(rowTitles()).toEqual(["Theme toggle does not stick"]));

    // The collapsed set lives for the page; reopen the section for later tests.
    await fireEvent.click(screen.getByRole("button", { name: /^Ready to merge/ }));
    expect(rowTitles()).toHaveLength(3);
  });

  it("warns beside a note that new commits may postdate the review it describes", async () => {
    renderView("/m/worklists/5", server);
    await waitFor(() => expect(rowTitles()).toHaveLength(3));

    const asides = screen.getAllByText("Review notes may cover an older head");
    expect(asides).toHaveLength(1);
    expect(asides[0]!.closest("li")?.textContent).toContain("Mirror host stub PR");
  });

  it("switches lists from the picker", async () => {
    renderView("/m/worklists/5", server);
    await waitFor(() => expect(rowTitles()).toHaveLength(3));

    await fireEvent.click(screen.getByRole("button", { name: "Worklist: Review queue" }));
    await fireEvent.mouseDown(screen.getByRole("option", { name: /^Stale issues/ }));

    await waitFor(() => expect(currentPath()).toBe("/m/worklists/4"));
    expect(await screen.findByText("No items remain on this list.")).toBeTruthy();
  });

  it("says when no worklists exist", async () => {
    server.lists = [];
    renderView("/m/worklists", server);

    expect(await screen.findByText("No worklists")).toBeTruthy();
    expect(currentPath()).toBe("/m/worklists");
  });

  it("treats a list dismissed elsewhere as missing", async () => {
    server.lists[0]!.dismissed_at = "2026-10-20T09:00:00Z";
    renderView("/m/worklists/5", server);

    await waitFor(() => expect(currentPath()).toBe("/m/worklists/4"));
  });
});
