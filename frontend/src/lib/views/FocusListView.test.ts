import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import { SvelteMap } from "svelte/reactivity";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import FocusListView from "./FocusListViewRuntimeHarness.svelte";
import {
  getIssueInvolvesMe,
  getIssueReferencedByPR,
  getIssueSearch,
  getIssueUnassigned,
  getIssueWorkspace,
  getPullInvolvesMe,
  getPullSearch,
  getPullUnassigned,
  resetFocusListViewState,
  setIssueInvolvesMe,
  setIssueReferencedByPR,
  setIssueSearch,
  setIssueUnassigned,
  setIssueWorkspace,
  setPullInvolvesMe,
  setPullSearch,
  setPullUnassigned,
} from "../../test/focusListViewState.svelte.js";
import { getGlobalRepo, setGlobalRepo } from "../stores/filter.svelte.js";
import type { TriFilter } from "../utils/tri-filter.js";

const pullSearch = vi.hoisted(() => vi.fn());
const issueSearch = vi.hoisted(() => vi.fn());
const loadPulls = vi.hoisted(() => vi.fn());
const loadMorePulls = vi.hoisted(() => vi.fn());
const loadIssues = vi.hoisted(() => vi.fn());
const loadMoreIssues = vi.hoisted(() => vi.fn());
const setPullsInvolvesMe = vi.hoisted(() => vi.fn());
const setIssuesInvolvesMe = vi.hoisted(() => vi.fn());
const setPullsUnassigned = vi.hoisted(() => vi.fn());
const setIssuesUnassigned = vi.hoisted(() => vi.fn());
const setIssuesReferencedByPR = vi.hoisted(() => vi.fn());
const setIssuesWorkspace = vi.hoisted(() => vi.fn());
const unsubscribeSync = vi.hoisted(() => vi.fn());
const subscribeSyncComplete = vi.hoisted(() => vi.fn(() => unsubscribeSync));
const pullListCapped = vi.hoisted(() => ({ state: undefined as SvelteMap<string, boolean> | undefined }));
const issueListCapped = vi.hoisted(() => ({ state: undefined as SvelteMap<string, boolean> | undefined }));
const listStatus = vi.hoisted(() => ({
  pullError: null as string | null,
  issueError: null as string | null,
  hasPulls: false,
  hasIssues: false,
  issueRows: [] as object[],
}));
const navigate = vi.hoisted(() => vi.fn());
const hasConfiguredRepos = vi.hoisted(() => ({ value: true }));
vi.mock("../context.js", () => ({
  getActions: () => ({ importItem: vi.fn() }),
  getNavigate: () => navigate,
  getStores: () => ({
    activity: { getUseWorkspaceActivityForRecency: () => false },
    collapsedRepos: { isCollapsed: () => false, toggle: vi.fn() },
    grouping: {
      getGroupingMode: () => "flat",
      getGroupByRepo: () => false,
      getHideOrgName: () => false,
      setGroupingMode: vi.fn(),
      setGroupByRepo: vi.fn(),
      setHideOrgName: vi.fn(),
    },
    issues: {
      getInvolvesMe: getIssueInvolvesMe,
      getUnassigned: getIssueUnassigned,
      getReferencedByPR: getIssueReferencedByPR,
      getWorkspace: getIssueWorkspace,
      canFilterReferencedByPR: () => true,
      getIssueSearchQuery: getIssueSearch,
      getHideBots: () => false,
      getIssueFilterState: () => "open",
      getIssues: () => (listStatus.hasIssues ? [{ ID: 1 }] : listStatus.issueRows),
      getFilteredIssues: () => listStatus.issueRows,
      issuesByRepo: () => new Map(),
      getLabelFilters: () => new Map(),
      clearLabelFilters: vi.fn(),
      cycleLabelFilter: vi.fn(),
      getIssueFilterStarred: () => false,
      setIssueFilterStarred: vi.fn(),
      getIssuesError: () => listStatus.issueError,
      getRefreshRevision: () => 0,
      isIssuesLoading: () => false,
      isIssueListCapped: () => issueListCapped.state?.get("capped") ?? false,
      loadIssues,
      loadMoreIssues,
      searchTextChanged: vi.fn(),
      setHideBots: vi.fn(),
      setInvolvesMe: (value: TriFilter) => {
        setIssuesInvolvesMe(value);
        setIssueInvolvesMe(value);
      },
      setUnassigned: (value: TriFilter) => {
        setIssuesUnassigned(value);
        setIssueUnassigned(value);
      },
      setReferencedByPR: (value: TriFilter) => {
        setIssuesReferencedByPR(value);
        setIssueReferencedByPR(value);
      },
      setWorkspace: (value: TriFilter) => {
        setIssuesWorkspace(value);
        setIssueWorkspace(value);
      },
      setIssueFilterState: vi.fn(),
      setIssueSearchQuery: (value: string | undefined) => {
        issueSearch(value);
        setIssueSearch(value);
      },
    },
    pulls: {
      getInvolvesMe: getPullInvolvesMe,
      getUnassigned: getPullUnassigned,
      getSearchQuery: getPullSearch,
      getError: () => listStatus.pullError,
      getRefreshRevision: () => 0,
      getFilterState: () => "open",
      getPulls: () => (listStatus.hasPulls ? [{ ID: 1 }] : []),
      getFilteredPulls: () => [],
      pullsByRepo: () => new Map(),
      getSidebarRows: () => [],
      getAttributeFilters: () => [],
      getLabelFilters: () => new Map(),
      getFilterStarred: () => false,
      setFilterStarred: vi.fn(),
      getStackTree: () => false,
      setStackTree: vi.fn(),
      cycleLabelFilter: vi.fn(),
      cycleAttributeFilter: vi.fn(),
      toggleAttributeFilter: vi.fn(),
      isLoading: () => false,
      isListCapped: () => pullListCapped.state?.get("capped") ?? false,
      loadPulls,
      loadMorePulls,
      searchTextChanged: vi.fn(),
      setFilterState: vi.fn(),
      setInvolvesMe: (value: TriFilter) => {
        setPullsInvolvesMe(value);
        setPullInvolvesMe(value);
      },
      setUnassigned: (value: TriFilter) => {
        setPullsUnassigned(value);
        setPullUnassigned(value);
      },
      setSearchQuery: (value: string | undefined) => {
        pullSearch(value);
        setPullSearch(value);
      },
    },
    settings: {
      getWorkspaceSettings: () => ({ show_agent_status_in_lists: false }),
      getConfiguredRepos: () => [
        {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "api",
          repo_path: "acme/api",
          platform_repo_id: 1101,
          is_glob: false,
          matched_repo_count: 1,
          hidden_from_ui: false,
        },
      ],
      getRepoPresets: () => [
        {
          name: "Backend",
          repos: [
            {
              provider: "github",
              platform_host: "github.com",
              platform_repo_id: 1101,
              repo_path: "acme/api",
            },
          ],
        },
      ],
      hasConfiguredRepos: () => hasConfiguredRepos.value,
      isSettingsLoaded: () => true,
    },
    sync: {
      getSyncState: () => ({ last_run_at: "2026-08-04T00:00:00Z", running: false }),
      subscribeSyncCompleteWithoutLiveUpdates: subscribeSyncComplete,
    },
  }),
}));

describe("FocusListView search", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    pullSearch.mockClear();
    issueSearch.mockClear();
    loadPulls.mockClear();
    loadMorePulls.mockClear();
    loadIssues.mockClear();
    loadMoreIssues.mockClear();
    setPullsInvolvesMe.mockClear();
    setIssuesInvolvesMe.mockClear();
    setPullsUnassigned.mockClear();
    setIssuesUnassigned.mockClear();
    setIssuesReferencedByPR.mockClear();
    setIssuesWorkspace.mockClear();
    unsubscribeSync.mockClear();
    subscribeSyncComplete.mockClear();
    resetFocusListViewState();
    hasConfiguredRepos.value = true;
    navigate.mockClear();
    pullListCapped.state = new SvelteMap([["capped", false]]);
    issueListCapped.state = new SvelteMap([["capped", false]]);
    listStatus.pullError = null;
    listStatus.issueError = null;
    listStatus.hasPulls = false;
    listStatus.hasIssues = false;
    listStatus.issueRows = [];
    setGlobalRepo(undefined);
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it.each([
    [false, "/workspaces"],
    [true, "/m/workspaces"],
  ])(
    "links a local-only user to Workspaces without a Settings link, phonePresentation=%s",
    async (phonePresentation, path) => {
      hasConfiguredRepos.value = false;

      render(FocusListView, { props: { listType: "mrs", phonePresentation } });

      expect(screen.getByText(/No code-host repositories tracked\./)).toBeTruthy();
      await fireEvent.click(screen.getByRole("button", { name: "Open Workspaces" }));
      expect(navigate).toHaveBeenCalledWith(path);
      expect(screen.queryByRole("button", { name: "Add one in Settings" })).toBeNull();
    },
  );

  it("commits a pending search to the previous list without leaking or double-loading when identity changes", async () => {
    const view = render(FocusListView, { props: { listType: "mrs", repo: "acme/one" } });
    loadPulls.mockClear();
    loadIssues.mockClear();
    await fireEvent.input(screen.getByLabelText("Search PRs"), { target: { value: "stale" } });

    await view.rerender({ listType: "issues", repo: "acme/two" });
    await vi.advanceTimersByTimeAsync(300);

    expect(screen.getByLabelText<HTMLInputElement>("Search issues").value).toBe("");
    expect(pullSearch).toHaveBeenCalledWith("stale");
    expect(issueSearch).not.toHaveBeenCalled();
    expect(loadPulls).not.toHaveBeenCalled();
    expect(loadIssues).toHaveBeenCalledTimes(1);
    expect(unsubscribeSync).toHaveBeenCalledTimes(1);

    view.unmount();
    expect(unsubscribeSync).toHaveBeenCalledTimes(2);
  });

  it("retains each list type's stored query and commits pending search when repository identity changes", async () => {
    setPullSearch("owned by me");
    const view = render(FocusListView, { props: { listType: "mrs", repo: "acme/one" } });

    expect(screen.getByLabelText<HTMLInputElement>("Search PRs").value).toBe("owned by me");
    loadPulls.mockClear();
    await fireEvent.input(screen.getByLabelText("Search PRs"), { target: { value: "@acme" } });
    await view.rerender({ listType: "mrs", repo: "acme/two" });

    expect(pullSearch).toHaveBeenCalledWith("@acme");
    expect(pullSearch.mock.invocationCallOrder[0]).toBeLessThan(loadPulls.mock.invocationCallOrder[0]!);
    expect(loadPulls).toHaveBeenCalledWith({ repo: "acme/two" });
    expect(screen.getByLabelText<HTMLInputElement>("Search PRs").value).toBe("@acme");
  });

  it("stops polling while the document is hidden and refreshes at once when it is shown", async () => {
    let visibilityState: DocumentVisibilityState = "visible";
    Object.defineProperty(document, "visibilityState", {
      configurable: true,
      get: () => visibilityState,
    });
    const setVisibility = (state: DocumentVisibilityState) => {
      visibilityState = state;
      document.dispatchEvent(new Event("visibilitychange"));
    };
    try {
      const view = render(FocusListView, { props: { listType: "mrs", repo: "acme/one" } });
      expect(loadPulls).toHaveBeenCalledTimes(1);

      await vi.advanceTimersByTimeAsync(15_000);
      expect(loadPulls).toHaveBeenCalledTimes(2);

      setVisibility("hidden");
      await vi.advanceTimersByTimeAsync(60_000);
      expect(loadPulls).toHaveBeenCalledTimes(2);

      setVisibility("visible");
      await vi.advanceTimersByTimeAsync(0);
      expect(loadPulls).toHaveBeenCalledTimes(3);

      await vi.advanceTimersByTimeAsync(15_000);
      expect(loadPulls).toHaveBeenCalledTimes(4);
      view.unmount();
    } finally {
      visibilityState = "visible";
    }
  });

  it("publishes one debounced search without restarting polling ownership", async () => {
    const view = render(FocusListView, { props: { listType: "mrs", repo: "acme/one" } });
    expect(loadPulls).toHaveBeenCalledTimes(1);
    expect(subscribeSyncComplete).toHaveBeenCalledTimes(1);

    await fireEvent.input(screen.getByLabelText("Search PRs"), { target: { value: "owned" } });
    await vi.advanceTimersByTimeAsync(300);

    expect(pullSearch).toHaveBeenCalledWith("owned");
    expect(loadPulls).toHaveBeenCalledTimes(2);
    expect(subscribeSyncComplete).toHaveBeenCalledTimes(1);
    expect(unsubscribeSync).not.toHaveBeenCalled();
    view.unmount();
  });

  it.each([
    ["mrs" as const, loadPulls],
    ["issues" as const, loadIssues],
  ])("loads mobile %s results in bounded chunks and autoloads the next chunk", async (listType, loadList) => {
    const observed = new Map<Element, IntersectionObserverCallback>();
    class IntersectionObserverStub {
      constructor(private readonly callback: IntersectionObserverCallback) {}
      observe(target: Element): void {
        observed.set(target, this.callback);
      }
      disconnect(): void {}
      unobserve(): void {}
      takeRecords(): IntersectionObserverEntry[] {
        return [];
      }
      readonly root = null;
      readonly rootMargin = "0px";
      readonly thresholds = [0];
    }
    vi.stubGlobal("IntersectionObserver", IntersectionObserverStub);
    if (listType === "mrs") pullListCapped.state!.set("capped", true);
    else issueListCapped.state!.set("capped", true);

    const { container } = render(FocusListView, {
      props: { listType, repo: "acme/one", chunked: true },
    });

    expect(loadList).toHaveBeenCalledWith({ repo: "acme/one", limit: 30 });
    const sentinel = container.querySelector(".focus-list-loading-sentinel");
    expect(sentinel).toBeTruthy();
    const notify = observed.get(sentinel!);
    expect(notify).toBeTruthy();

    notify!([{ isIntersecting: true } as IntersectionObserverEntry], {} as IntersectionObserver);

    expect(loadList).toHaveBeenLastCalledWith({ repo: "acme/one", limit: 60 });
  });

  it.each([
    ["mrs" as const, pullListCapped, loadMorePulls, loadMoreIssues],
    ["issues" as const, issueListCapped, loadMoreIssues, loadMorePulls],
  ])(
    "loads more non-chunked %s and removes the sentinel at the end",
    async (listType, capped, loadMore, otherLoadMore) => {
      let notify: IntersectionObserverCallback | undefined;
      class IntersectionObserverStub {
        constructor(callback: IntersectionObserverCallback) {
          notify = callback;
        }
        observe(): void {}
        disconnect(): void {}
        unobserve(): void {}
      }
      vi.stubGlobal("IntersectionObserver", IntersectionObserverStub);
      capped.state!.set("capped", true);
      const { container } = render(FocusListView, { props: { listType, chunked: false } });

      expect(container.querySelector(".focus-list-loading-sentinel")).toBeTruthy();
      expect(notify).toBeTruthy();
      notify!([{ isIntersecting: true } as IntersectionObserverEntry], {} as IntersectionObserver);
      expect(loadMore).toHaveBeenCalledTimes(1);
      expect(otherLoadMore).not.toHaveBeenCalled();

      capped.state!.set("capped", false);
      await vi.advanceTimersByTimeAsync(0);
      expect(container.querySelector(".focus-list-loading-sentinel")).toBeNull();
    },
  );

  it.each([
    ["mrs" as const, pullListCapped, "PRs"],
    ["issues" as const, issueListCapped, "issues"],
  ])("marks the %s count with + while the list is capped", async (listType, capped, label) => {
    vi.stubGlobal(
      "IntersectionObserver",
      class {
        observe(): void {}
        disconnect(): void {}
        unobserve(): void {}
      },
    );
    capped.state!.set("capped", true);
    const { container } = render(FocusListView, { props: { listType, repo: "acme/one" } });
    const badge = container.querySelector(".count-badge");

    expect(badge?.textContent).toBe(`0+ ${label}`);

    capped.state!.set("capped", false);
    await vi.advanceTimersByTimeAsync(0);
    expect(badge?.textContent).toBe(`0 ${label}`);
  });

  it("withholds No issues found while a capped page has no visible issues", async () => {
    vi.stubGlobal(
      "IntersectionObserver",
      class {
        observe(): void {}
        disconnect(): void {}
        unobserve(): void {}
      },
    );
    issueListCapped.state!.set("capped", true);
    const { container } = render(FocusListView, { props: { listType: "issues", repo: "acme/one" } });

    expect(screen.queryByText("No issues found.")).toBeNull();
    expect(container.querySelector(".focus-list-loading-sentinel")).toBeTruthy();

    issueListCapped.state!.set("capped", false);
    await vi.advanceTimersByTimeAsync(0);
    expect(screen.getByText("No issues found.")).toBeTruthy();
  });

  it.each(["mrs", "issues"] as const)("discloses %s filters from an icon-only control", async (listType) => {
    const { container } = render(FocusListView, { props: { listType, repo: "acme/one", phonePresentation: true } });

    const filters = screen.getByRole("button", { name: "Filter" });
    expect(filters.textContent?.trim()).toBe("");
    expect(filters.getAttribute("aria-expanded")).toBe("false");
    expect(container.querySelector(".filter-bar")?.classList.contains("filter-bar--expanded")).toBe(false);

    await fireEvent.click(filters);

    expect(filters.getAttribute("aria-expanded")).toBe("true");
    expect(container.querySelector(".filter-bar")?.classList.contains("filter-bar--expanded")).toBe(true);
  });

  it.each([
    ["mrs" as const, loadPulls],
    ["issues" as const, loadIssues],
  ])("applies saved repository presets to the mobile %s query", async (listType, loadList) => {
    render(FocusListView, { props: { listType, showRepoSelector: true, phonePresentation: true } });

    expect(screen.queryByRole("button", { name: "Select repository: Global" })).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Filter" }));
    await fireEvent.click(screen.getByRole("button", { name: "Select repository: Global" }));
    await fireEvent.mouseDown(screen.getByRole("option", { name: "Backend" }));

    expect(getGlobalRepo()).toBe("github|github.com/acme/api");
    expect(loadList).toHaveBeenLastCalledWith({ repo: "github|github.com/acme/api" });
    expect(screen.queryByRole("button", { name: "Save preset" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Delete preset Backend" })).toBeNull();
  });

  it.each([
    ["mrs" as const, "Involves me", setPullsInvolvesMe, loadPulls],
    ["issues" as const, "Involves me", setIssuesInvolvesMe, loadIssues],
    ["mrs" as const, "Unassigned", setPullsUnassigned, loadPulls],
    ["issues" as const, "Unassigned", setIssuesUnassigned, loadIssues],
  ])("uses the shared %s %s control on the phone", async (listType, label, setFilter, loadList) => {
    render(FocusListView, { props: { listType, repo: "acme/one", phonePresentation: true } });
    await fireEvent.click(screen.getByRole("button", { name: "Filter" }));
    loadList.mockClear();

    // A switch has no third state, so a filter with an opposite is an Any/Yes/No choice.
    expect(screen.queryByRole("switch", { name: label })).toBeNull();
    for (const [option, value, reads] of [
      ["Yes", "require", 1],
      ["No", "exclude", 2],
      ["Any", undefined, 3],
    ] as const) {
      await fireEvent.click(screen.getByRole("combobox", { name: new RegExp(label) }));
      await fireEvent.click(screen.getByRole("option", { name: option }));
      expect(setFilter).toHaveBeenLastCalledWith(value);
      expect(loadList).toHaveBeenCalledTimes(reads);
    }
  });

  it("filters issues by pull request references", async () => {
    render(FocusListView, { props: { listType: "issues", repo: "acme/one", phonePresentation: true } });
    await fireEvent.click(screen.getByRole("button", { name: "Filter" }));
    loadIssues.mockClear();

    await fireEvent.click(screen.getByRole("combobox", { name: /Referenced by PR/ }));
    await fireEvent.click(screen.getByRole("option", { name: "Yes" }));
    expect(setIssuesReferencedByPR).toHaveBeenLastCalledWith("require");
    expect(loadIssues).toHaveBeenCalledTimes(1);

    await fireEvent.click(screen.getByRole("combobox", { name: /Referenced by PR/ }));
    await fireEvent.click(screen.getByRole("option", { name: "No" }));
    expect(setIssuesReferencedByPR).toHaveBeenLastCalledWith("exclude");
    expect(loadIssues).toHaveBeenCalledTimes(2);
  });

  it("filters issues by workspace", async () => {
    render(FocusListView, { props: { listType: "issues", repo: "acme/one", phonePresentation: true } });
    await fireEvent.click(screen.getByRole("button", { name: "Filter" }));
    loadIssues.mockClear();

    await fireEvent.click(screen.getByRole("combobox", { name: /Has workspace/ }));
    await fireEvent.click(screen.getByRole("option", { name: "Yes" }));
    expect(setIssuesWorkspace).toHaveBeenLastCalledWith("require");
    expect(loadIssues).toHaveBeenCalledTimes(1);

    await fireEvent.click(screen.getByRole("combobox", { name: /Has workspace/ }));
    await fireEvent.click(screen.getByRole("option", { name: "No" }));
    expect(setIssuesWorkspace).toHaveBeenLastCalledWith("exclude");
    expect(loadIssues).toHaveBeenCalledTimes(2);
  });

  it.each(["mrs", "issues"] as const)(
    "Retry on a failed %s list reloads it with and without rows",
    async (listType) => {
      const load = listType === "mrs" ? loadPulls : loadIssues;
      if (listType === "mrs") listStatus.pullError = "GitHub unavailable";
      else listStatus.issueError = "GitHub unavailable";
      const view = render(FocusListView, { props: { listType, repo: "acme/one", phonePresentation: true } });
      load.mockClear();

      await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
      expect(load).toHaveBeenCalledExactlyOnceWith({ repo: "acme/one" });

      view.unmount();
      if (listType === "mrs") listStatus.hasPulls = true;
      else listStatus.hasIssues = true;
      render(FocusListView, { props: { listType, repo: "acme/one", phonePresentation: true } });
      load.mockClear();

      await fireEvent.click(within(screen.getByRole("alert")).getByRole("button", { name: "Retry" }));
      expect(load).toHaveBeenCalledExactlyOnceWith({ repo: "acme/one" });
    },
  );

  it.each(["mrs", "issues"] as const)(
    "shows pinned load error alert on %s when rows are already loaded",
    (listType) => {
      if (listType === "mrs") {
        listStatus.hasPulls = true;
        listStatus.pullError = "GitHub denied access to org teams";
      } else {
        listStatus.hasIssues = true;
        listStatus.issueError = "GitHub denied access to org teams";
      }
      render(FocusListView, { props: { listType, repo: "acme/one", phonePresentation: true } });

      const alert = screen.getByRole("alert");
      expect(alert.textContent).toContain("Couldn't update the list: GitHub denied access to org teams");
      expect(alert.textContent).toContain("The items below may be out of date or not match your search.");
    },
  );

  it("keeps the multi-selection when Escape is used in the phone repository picker", async () => {
    listStatus.issueRows = [
      {
        ID: 1,
        Number: 7,
        Title: "Fix the widget",
        Author: "alice",
        State: "open",
        LastActivityAt: "2026-08-04T00:00:00Z",
        repo: {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "one",
          repo_path: "acme/one",
        },
      },
    ];
    render(FocusListView, { props: { listType: "issues", showRepoSelector: true, phonePresentation: true } });
    const row = screen.getByRole("button", { name: /Fix the widget/ });
    await fireEvent.click(row, { ctrlKey: true });
    await fireEvent.click(screen.getByRole("button", { name: "Filter" }));
    await fireEvent.click(screen.getByRole("button", { name: "Select repository: Global" }));
    const filter = screen.getByRole("textbox", { name: "Filter repos" });

    await fireEvent.keyDown(filter, { key: "Escape", keyCode: 229 });
    expect(row.classList.contains("multi-selected")).toBe(true);

    await fireEvent.keyDown(filter, { key: "Escape" });
    expect(screen.queryByRole("textbox", { name: "Filter repos" })).toBeNull();
    expect(row.classList.contains("multi-selected")).toBe(true);
  });
});
