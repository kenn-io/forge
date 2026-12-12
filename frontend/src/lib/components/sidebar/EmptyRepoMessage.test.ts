import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import Harness from "./EmptyRepoMessageHarness.svelte";

const navigate = vi.hoisted(() => vi.fn());

// Every store call answers with an empty list or no value; the lists only need
// settings to say no code-host repository is tracked.
const emptyStore = (overrides: Record<string, unknown> = {}) =>
  new Proxy(overrides, {
    get: (target, key) => (key in target ? target[key as string] : () => undefined),
  });

vi.mock("../../context.js", () => ({
  getNavigate: () => navigate,
  getSidebar: () => ({ toggleSidebar: vi.fn() }),
  getHostState: () => ({}),
  getStores: () => ({
    pulls: emptyStore({
      getPulls: () => [],
      getFilteredPulls: () => [],
      getSearchQuery: () => "",
      getFilterState: () => "open",
      getLabelFilters: () => new Map(),
      getAttributeFilters: () => [],
      getSidebarRows: () => [],
      pullsByRepo: () => new Map(),
      getListLayout: () => "list",
      getStackTree: () => false,
    }),
    issues: emptyStore({
      getIssues: () => [],
      getFilteredIssues: () => [],
      getSearchQuery: () => "",
      getIssueSearchQuery: () => "",
      getIssueFilterState: () => "open",
      getLabelFilters: () => new Map(),
      issuesByRepo: () => new Map(),
      canFilterReferencedByPR: () => true,
    }),
    sync: emptyStore({ subscribeSyncCompleteWithoutLiveUpdates: () => () => undefined }),
    grouping: emptyStore({ getGroupingMode: () => "flat", getGroupByRepo: () => false, getHideOrgName: () => false }),
    collapsedRepos: emptyStore({ isCollapsed: () => false }),
    detail: emptyStore(),
    settings: emptyStore({
      isSettingsLoaded: () => true,
      hasConfiguredRepos: () => false,
    }),
  }),
}));

afterEach(() => {
  cleanup();
  navigate.mockClear();
});

describe.each(["pulls", "issues"] as const)("%s list without code-host repositories", (kind) => {
  it("tells a local-only user to start from Workspaces", async () => {
    render(Harness, { props: { kind } });

    expect(screen.getByText(/No code-host repositories tracked\./)).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Open Workspaces" }));
    expect(navigate).toHaveBeenCalledWith("/workspaces");
    await fireEvent.click(screen.getByRole("button", { name: "Add one in Settings" }));
    expect(navigate).toHaveBeenCalledWith("/settings?section=settings-repositories");
  });
});
