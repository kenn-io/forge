import { cleanup, fireEvent, render } from "@testing-library/svelte";
import { tick } from "svelte";
import { SvelteMap } from "svelte/reactivity";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import type { ActivityItem, ActivitySubject, WorkspaceActivitySubject } from "../api/types.js";
import ActivityThreaded from "./ActivityThreaded.svelte";

function activityItem(id: string, overrides: Partial<ActivityItem> = {}): ActivityItem {
  return {
    id,
    cursor: id,
    activity_type: "comment",
    author: "alice",
    body_preview: "",
    created_at: "2026-04-27T12:00:00Z",
    item_number: 1,
    item_state: "open",
    item_title: "Add widget caching layer",
    item_type: "pr",
    item_url: "https://github.com/acme/widgets/pull/1",
    platform_host: "github.com",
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
  };
}

function branchActivityItem(id: string, overrides: Partial<ActivityItem> = {}): ActivityItem {
  return activityItem(id, {
    activity_type: "default_branch_commit",
    author: "Alice Example",
    commit_author: "alice",
    author_name: "Alice Example",
    body_preview: "Refresh cache warmer",
    branch_name: "main",
    commit_sha: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
    committed_at: "2026-04-27T12:00:00Z",
    item_number: 0,
    item_state: "",
    item_title: "",
    item_type: "",
    item_url: "",
    activity_url: "https://github.com/acme/widgets/commit/a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
    ...overrides,
  });
}

function workspaceSubject(overrides: Partial<WorkspaceActivitySubject> = {}): WorkspaceActivitySubject {
  return {
    activity_at: "2026-04-27T14:00:00Z",
    item_author: "workspace-author",
    item_number: 7,
    item_state: "open",
    item_title: "Keep the agent's work visible",
    item_type: "pr",
    item_url: "https://github.com/acme/widgets/pull/7",
    platform_host: "github.com",
    repo: activityItem("repo-source").repo!,
    repo_name: "widgets",
    repo_owner: "acme",
    workspace: { id: "ws-pr-7", status: "ready" },
    ...overrides,
  };
}

/** An item subject with the given fields, leaving out the optional fields named in `omitted`. */
function itemSubject(overrides: Partial<ActivitySubject> = {}, ...omitted: Array<"item_author">): ActivitySubject {
  const { workspace: _workspace, ...subject } = workspaceSubject();
  const value: ActivitySubject = {
    ...subject,
    event_ledger_revision: "",
    item_number: 8,
    item_title: "Old pull with recent hidden activity",
    item_url: "https://github.com/acme/widgets/pull/8",
    ...overrides,
  };
  for (const key of omitted) delete value[key];
  return value;
}

const expanded = vi.hoisted(() => ({ value: true }));
const groupByRepo = vi.hoisted(() => ({ value: false }));
const hideOrgName = vi.hoisted(() => ({ value: false }));
const rollUpCommits = vi.hoisted(() => ({ value: false }));
const toggleThreadItem = vi.hoisted(() => vi.fn());
const markNotificationSeen = vi.hoisted(() => vi.fn(async (_item: ActivityItem) => undefined));

const scopeKey = new SvelteMap<"key", string>();
const loading = new SvelteMap<"loading", boolean>();
const expandedState = new SvelteMap<"expanded", boolean>();

// Only the row-budget tests use small limits; the other tests need all their rows built.
const smallBudget = vi.hoisted(() => ({ value: false }));

vi.mock("../utils/render-budget.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../utils/render-budget.js")>();
  return {
    ...actual,
    get INITIAL_RENDER_BUDGET() {
      return smallBudget.value ? 2 : actual.INITIAL_RENDER_BUDGET;
    },
    get RENDER_BUDGET_STEP() {
      return smallBudget.value ? 4 : actual.RENDER_BUDGET_STEP;
    },
  };
});

vi.mock("../context.js", () => ({
  getStores: () => ({
    settings: { getWorkspaceSettings: () => ({ show_agent_status_in_lists: false }) },
    grouping: {
      getGroupByRepo: () => groupByRepo.value,
      getHideOrgName: () => hideOrgName.value,
    },
    activity: {
      isThreadItemExpanded: () => expandedState.get("expanded") ?? expanded.value,
      toggleThreadItem,
      getActivityScopeKey: () => scopeKey.get("key") ?? "scope",
      isActivityLoading: () => loading.get("loading") ?? false,
      getRollUpCommits: () => rollUpCommits.value,
      markNotificationSeen,
    },
  }),
}));

describe("ActivityThreaded collapse", () => {
  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    expanded.value = true;
    groupByRepo.value = false;
    hideOrgName.value = false;
    rollUpCommits.value = false;
    smallBudget.value = false;
    toggleThreadItem.mockClear();
    scopeKey.clear();
    loading.clear();
    expandedState.clear();
  });

  it("shows events when the item is expanded", () => {
    const { container } = render(ActivityThreaded, {
      props: { items: [activityItem("c1")], onSelectItem: undefined },
    });
    expect(container.querySelectorAll(".event-row").length).toBeGreaterThan(0);
  });

  // Returns a call that tells the sentinel it came near the viewport.
  const stubReachEnd = () => {
    let callback: IntersectionObserverCallback | undefined;
    vi.stubGlobal(
      "IntersectionObserver",
      class {
        constructor(cb: IntersectionObserverCallback) {
          callback = cb;
        }
        observe() {}
        disconnect() {}
      },
    );
    return () => callback!([{ isIntersecting: true } as IntersectionObserverEntry], {} as IntersectionObserver);
  };
  const projection = (count: number) =>
    Array.from({ length: count }, (_, index) =>
      itemSubject({ item_number: index + 1, item_title: `Projection item ${index + 1}` }),
    );

  it("builds more rows only when the end of the built rows comes near", async () => {
    smallBudget.value = true;
    const reachEnd = stubReachEnd();
    vi.useFakeTimers();
    groupByRepo.value = true;
    const { container } = render(ActivityThreaded, {
      props: { items: [], itemActivity: projection(7), onSelectItem: undefined },
    });
    await vi.runAllTimersAsync();

    expect(container.querySelectorAll(".item-row")).toHaveLength(2);
    expect(container.querySelector(".repo-stats")?.textContent).toBe("7 items, 0 events");

    reachEnd();
    await vi.runAllTimersAsync();
    expect(container.querySelectorAll(".item-row")).toHaveLength(6);

    reachEnd();
    await vi.runAllTimersAsync();
    expect(container.querySelectorAll(".item-row")).toHaveLength(7);
  });

  it("reserves proportional spacer height for unmounted rows and still reveals loaded rows during background loads", async () => {
    smallBudget.value = true;
    const reachEnd = stubReachEnd();
    loading.set("loading", true);
    const { container } = render(ActivityThreaded, {
      props: { items: [], itemActivity: projection(12), onSelectItem: undefined },
    });
    await tick();

    // 12 total entries - 2 mounted = 10 unmounted * 34px fallback row height = 340px.
    const sentinel = container.querySelector<HTMLElement>(".render-sentinel");
    expect(sentinel).not.toBeNull();
    expect(sentinel?.style.height).toBe("340px");
    expect(container.querySelectorAll(".item-row")).toHaveLength(2);

    // Even while loading is true (e.g. bulk activity fetch), scrolling reveals
    // already-loaded rows so the user never stares at blank spacer space.
    reachEnd();
    await tick();
    expect(container.querySelectorAll(".item-row")).toHaveLength(6);
    expect(container.querySelector<HTMLElement>(".render-sentinel")?.style.height).toBe("204px");
  });

  it("re-measures event row height as soon as a collapsed thread expands", async () => {
    smallBudget.value = true;
    expandedState.set("expanded", false);
    const origGetBoundingClientRect = HTMLElement.prototype.getBoundingClientRect;
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (this.classList.contains("event-row")) return { height: 40 } as DOMRect;
      return origGetBoundingClientRect.call(this);
    });
    const items = [
      activityItem("e1", { item_number: 1, item_title: "PR 1" }),
      activityItem("e2", { item_number: 2, item_title: "PR 2" }),
      activityItem("e3", { item_number: 3, item_title: "PR 3" }),
      activityItem("e4", { item_number: 4, item_title: "PR 4" }),
    ];
    const { container } = render(ActivityThreaded, {
      props: { items, onSelectItem: undefined },
    });
    await tick();
    // Collapsed: 2 unmounted entries * 34px = 68px.
    expect(container.querySelector<HTMLElement>(".render-sentinel")?.style.height).toBe("68px");

    // Expand all: .event-row mounts and is measured at 40px -> 2*34 + 2*40 = 148px.
    expandedState.set("expanded", true);
    await tick();
    expect(container.querySelector<HTMLElement>(".render-sentinel")?.style.height).toBe("148px");
  });

  it("includes unmounted expanded event rows and unmounted repo headers in reserved spacer height", async () => {
    smallBudget.value = true;
    groupByRepo.value = true;
    expanded.value = true;
    const makeRepoEvent = (repoName: string, itemNum: number, suffix: string) =>
      activityItem(`${repoName}-${itemNum}-${suffix}`, {
        item_number: itemNum,
        item_title: `${repoName} PR ${itemNum}`,
        repo_name: repoName,
        repo: {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: repoName,
          repo_path: `acme/${repoName}`,
        },
      });
    // 4 single-item repos, each with 2 events. Initial budget=2 mounts repos 1 & 2,
    // leaving 2 unmounted entries, 4 unmounted expanded events, and 2 unmounted repo headers:
    // 2*34 + 4*26 + 2*30 = 68 + 104 + 60 = 232px.
    const items = [
      makeRepoEvent("r1", 1, "a"),
      makeRepoEvent("r1", 1, "b"),
      makeRepoEvent("r2", 2, "a"),
      makeRepoEvent("r2", 2, "b"),
      makeRepoEvent("r3", 3, "a"),
      makeRepoEvent("r3", 3, "b"),
      makeRepoEvent("r4", 4, "a"),
      makeRepoEvent("r4", 4, "b"),
    ];
    const { container } = render(ActivityThreaded, {
      props: { items, onSelectItem: undefined },
    });
    await tick();
    expect(container.querySelector<HTMLElement>(".render-sentinel")?.style.height).toBe("232px");
  });

  const selectedRow = { itemType: "pr" as const, owner: "acme", name: "widgets", number: 1 };
  const builtRows = (container: HTMLElement) => [...container.querySelectorAll(".item-row")];
  const removedCount = (rows: Element[]) => rows.filter((row) => !row.isConnected).length;

  it("keeps the rows built through a selection when it moves to the top and closes", async () => {
    smallBudget.value = true;
    const items = projection(52);
    const selectedItem = { ...selectedRow, number: 2 };
    const props = { items: [], itemActivity: items, onSelectItem: undefined, selectedItem };
    const { container, rerender } = render(ActivityThreaded, { props });
    await tick();

    expect(container.querySelector(".item-row.selected")?.textContent).toContain("Projection item 2");
    const built = builtRows(container);
    expect(built).toHaveLength(52);

    const moved = items.map((item) =>
      item.item_number === 2 ? { ...item, activity_at: "2026-04-28T12:00:00Z" } : item,
    );
    await rerender({ ...props, itemActivity: moved });
    expect(builtRows(container)[0]?.textContent).toContain("Projection item 2");
    expect(removedCount(built)).toBe(0);
    expect(builtRows(container)).toHaveLength(52);

    await rerender({ ...props, itemActivity: moved, selectedItem: null });
    expect(removedCount(built)).toBe(0);
    expect(builtRows(container)).toHaveLength(52);
  });

  it("forgets a selected row's position in the previous scope's rows", async () => {
    smallBudget.value = true;
    const props = { items: [], itemActivity: projection(51), onSelectItem: undefined, selectedItem: selectedRow };
    const { container, rerender } = render(ActivityThreaded, { props });
    await tick();
    expect(container.querySelectorAll(".item-row")).toHaveLength(51);

    // The range changes while the old rows still show, then new rows arrive.
    scopeKey.set("key", "next range");
    loading.set("loading", true);
    await tick();
    await rerender({ ...props, itemActivity: projection(4).slice(1) });
    loading.set("loading", false);
    await tick();

    expect(container.querySelectorAll(".item-row")).toHaveLength(2);
  });

  it("renders a workspace-active subject with no provider events as an unexpandable group", async () => {
    const onSelectItem = vi.fn();
    const { container, getByLabelText } = render(ActivityThreaded, {
      props: {
        items: [],
        workspaceActivity: [workspaceSubject()],
        onSelectItem,
      },
    });

    const row = container.querySelector(".item-row");
    expect(row?.textContent).toContain("Keep the agent's work visible");
    expect(row?.textContent).toContain("workspace-author");
    expect(container.querySelector(".thread-caret")).toBeNull();
    expect(container.querySelector(".event-row")).toBeNull();
    expect(getByLabelText("Workspace attached (ready)")).toBeTruthy();

    await fireEvent.click(row!);
    expect(onSelectItem).toHaveBeenCalledWith(expect.objectContaining({ item_number: 7, item_type: "pr" }));
  });

  it("renders a recently active parent as a lazily expandable row without inventing a visible event", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-04-27T14:05:00Z"));
    const { container } = render(ActivityThreaded, {
      props: {
        items: [],
        itemActivity: [itemSubject()],
        onSelectItem: undefined,
      },
    });

    const row = container.querySelector(".item-row");
    expect(row?.textContent).toContain("Old pull with recent hidden activity");
    expect(row?.querySelector(".cell--time")?.textContent).toBe("5m ago");
    expect(container.querySelector(".thread-caret")).not.toBeNull();
    expect(container.querySelector(".event-row")).toBeNull();
  });

  it("leaves an unknown parent author blank while showing the event actor", () => {
    const items = [activityItem("authorless-parent-event", { item_number: 8, item_author: "", author: "alice" })];
    const { container } = render(ActivityThreaded, {
      props: {
        items,
        itemActivity: [itemSubject({}, "item_author")],
        onSelectItem: undefined,
      },
    });

    expect(container.querySelector(".item-row .cell--author")?.textContent).toBe("");
    expect(container.querySelector(".event-row .event-author")?.textContent).toBe("alice");
  });

  it("sorts existing threads by workspace activity without adding an event", () => {
    const { container } = render(ActivityThreaded, {
      props: {
        items: [
          activityItem("provider-newer", {
            item_number: 2,
            item_title: "Provider-only thread",
            created_at: "2026-04-27T13:00:00Z",
          }),
          activityItem("workspace-older-event", {
            item_number: 7,
            item_title: "Workspace-active thread",
            created_at: "2026-04-27T12:00:00Z",
          }),
        ],
        workspaceActivity: [workspaceSubject()],
        onSelectItem: undefined,
      },
    });

    const rows = Array.from(container.querySelectorAll(".item-row:not(.branch-activity-row)"));
    expect(rows[0]?.textContent).toContain("Workspace-active thread");
    expect(container.querySelectorAll(".event-row")).toHaveLength(2);
  });

  it("sorts and timestamps threads by parent recency when newer events are filtered", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-04-27T14:05:00Z"));
    const { container } = render(ActivityThreaded, {
      props: {
        items: [
          activityItem("older-visible-event", {
            item_number: 1,
            item_title: "Recently committed pull",
            created_at: "2026-04-27T12:00:00Z",
            item_last_activity_at: "2026-04-27T14:00:00Z",
          }),
          activityItem("newer-visible-event", {
            item_number: 2,
            item_title: "Recently commented pull",
            created_at: "2026-04-27T13:00:00Z",
            item_last_activity_at: "2026-04-27T13:00:00Z",
          }),
        ],
        onSelectItem: undefined,
      },
    });

    const rows = Array.from(container.querySelectorAll(".item-row:not(.branch-activity-row)"));
    expect(rows[0]?.textContent).toContain("Recently committed pull");
    expect(rows[0]?.querySelector(".cell--time")?.textContent).toBe("5m ago");
    expect(container.querySelector(".event-row .event-time")?.textContent).toBe("2h ago");
  });

  it("hides events but keeps the item row when collapsed", () => {
    expanded.value = false;
    const { container } = render(ActivityThreaded, {
      props: { items: [activityItem("c1")], onSelectItem: undefined },
    });
    expect(container.querySelectorAll(".event-row")).toHaveLength(0);
    expect(container.querySelectorAll(".item-row")).toHaveLength(1);
  });

  it("toggles the item on caret click without selecting the row", async () => {
    const onSelectItem = vi.fn();
    const { container } = render(ActivityThreaded, {
      props: { items: [activityItem("c1")], onSelectItem },
    });
    const caret = container.querySelector(".thread-caret");
    expect(caret).not.toBeNull();
    await fireEvent.click(caret!);
    expect(toggleThreadItem).toHaveBeenCalledTimes(1);
    expect(toggleThreadItem).toHaveBeenCalledWith("github|github.com|acme/widgets:pr:1");
    expect(onSelectItem).not.toHaveBeenCalled();
  });

  it("renders the repo chip label in non-grouped mode", () => {
    const { container } = render(ActivityThreaded, {
      props: { items: [activityItem("c1")], onSelectItem: undefined },
    });
    const label = container.querySelector(".repo-chip.repo-tag .repo-chip__label");
    expect(label?.textContent).toBe("acme/widgets");
  });

  it("uses the provider-qualified repo chip color for item and branch rows even with platform_repo_id", () => {
    const repoWithId = {
      ...activityItem("repo-src").repo,
      platform_repo_id: 42,
    };
    const { container } = render(ActivityThreaded, {
      props: {
        items: [activityItem("pr-1", { repo: repoWithId }), branchActivityItem("br-1", { repo: repoWithId })],
        onSelectItem: undefined,
      },
    });

    const chips = Array.from(container.querySelectorAll(".repo-chip.repo-tag"));
    expect(chips).toHaveLength(2);
    for (const chip of chips) {
      expect(chip.getAttribute("style")).toContain("var(--accent-coral, #f34e3f)");
    }
  });

  it("renders branch activity as top-level rows interleaved with item threads", async () => {
    rollUpCommits.value = true;

    const { container } = render(ActivityThreaded, {
      props: {
        items: [
          branchActivityItem("c4", {
            created_at: "2026-04-27T12:04:00Z",
            commit_sha: "d1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
          }),
          branchActivityItem("c3", {
            created_at: "2026-04-27T12:03:00Z",
            commit_sha: "c1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
          }),
          branchActivityItem("c2", {
            created_at: "2026-04-27T12:02:00Z",
            commit_sha: "b1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
          }),
          activityItem("pr-comment", {
            created_at: "2026-04-27T12:01:30Z",
          }),
          branchActivityItem("c1", {
            created_at: "2026-04-27T12:01:00Z",
          }),
        ],
        onSelectItem: undefined,
      },
    });

    const rows = Array.from(container.querySelectorAll(".item-row"));
    expect(rows).toHaveLength(3);
    expect(rows[0]?.textContent).toContain("3 commits");
    expect(rows[1]?.textContent).toContain("Add widget caching layer");
    expect(rows[2]?.textContent).toContain("Refresh cache warmer");
    expect(container.textContent).not.toContain("main updates on acme/widgets");
    expect(container.textContent).not.toContain("#0");
    expect(container.querySelector(".branch-activity-row .thread-caret")).toBeNull();
  });

  it("shows default-branch commits as individual rows when commit roll-up is off", () => {
    const { container } = render(ActivityThreaded, {
      props: {
        items: [
          branchActivityItem("c3", {
            created_at: "2026-04-27T12:03:00Z",
            body_preview: "Ship direct main commit 3",
            commit_sha: "3333333333333333333333333333333333333333",
          }),
          branchActivityItem("c2", {
            created_at: "2026-04-27T12:02:00Z",
            body_preview: "Ship direct main commit 2",
            commit_sha: "2222222222222222222222222222222222222222",
          }),
          branchActivityItem("c1", {
            created_at: "2026-04-27T12:01:00Z",
            body_preview: "Ship direct main commit 1",
            commit_sha: "1111111111111111111111111111111111111111",
          }),
        ],
        onSelectItem: undefined,
      },
    });

    const rows = Array.from(container.querySelectorAll(".branch-activity-row"));
    expect(rows).toHaveLength(3);
    expect(rows[0]?.textContent).toContain("Ship direct main commit 3");
    expect(rows[1]?.textContent).toContain("Ship direct main commit 2");
    expect(rows[2]?.textContent).toContain("Ship direct main commit 1");
    expect(container.textContent).not.toContain("3 commits");
  });

  it("labels commit rows without the branch type or duplicated commit text", () => {
    const { container } = render(ActivityThreaded, {
      props: {
        items: [branchActivityItem("c1")],
        onSelectItem: undefined,
      },
    });

    const row = container.querySelector(".branch-activity-row");
    expect(row).not.toBeNull();
    expect(row?.textContent).toContain("Commit");
    expect(row?.textContent).toContain("acme/widgets");
    expect(row?.textContent).toContain("main");
    expect(row?.textContent).toContain("Refresh cache warmer");
    expect(row?.textContent).not.toContain("Branch");
    expect(row?.textContent).not.toContain("Commit Commit");
    expect(row?.textContent).not.toContain("a1b2c3d");
  });

  it("selects default branch commit rows for an in-app diff", async () => {
    const onSelectItem = vi.fn();
    const onSelectBranchCommit = vi.fn();
    const open = vi.spyOn(window, "open").mockImplementation(() => null);

    const { container } = render(ActivityThreaded, {
      props: {
        items: [branchActivityItem("c1")],
        onSelectItem,
        onSelectBranchCommit,
      },
    });

    const row = container.querySelector(".branch-activity-row");
    expect(row).not.toBeNull();
    await fireEvent.click(row!);

    expect(onSelectItem).not.toHaveBeenCalled();
    expect(onSelectBranchCommit).toHaveBeenCalledWith(
      expect.objectContaining({
        activity_type: "default_branch_commit",
        commit_sha: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
      }),
    );
    expect(open).not.toHaveBeenCalled();
    open.mockRestore();
  });

  it("highlights the selected default branch commit row", () => {
    const { container } = render(ActivityThreaded, {
      props: {
        items: [branchActivityItem("c1")],
        onSelectItem: undefined,
        selectedBranchCommit: {
          provider: "github",
          platformHost: "github.com",
          repoPath: "acme/widgets",
          owner: "acme",
          name: "widgets",
          commitSha: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
        },
      },
    });

    expect(container.querySelector(".branch-activity-row.selected")).not.toBeNull();
  });

  it("shows the PR author on the item row, not the latest actor", () => {
    const { container } = render(ActivityThreaded, {
      props: {
        items: [
          activityItem("c-late", {
            created_at: "2026-04-27T13:00:00Z",
            author: "bob",
            author_name: "Bob Example",
            item_author: "prauthor",
          }),
          activityItem("c-early", {
            created_at: "2026-04-27T12:00:00Z",
            author: "alice",
            author_name: "Alice Example",
            item_author: "prauthor",
          }),
        ],
        onSelectItem: undefined,
      },
    });

    const row = container.querySelector(".item-row:not(.branch-activity-row)");
    expect(row).not.toBeNull();
    const authorCell = row?.querySelector(".cell--author");
    expect(authorCell?.textContent?.trim()).toBe("prauthor");

    // Expanded event rows still attribute each event to its own actor.
    const eventAuthors = Array.from(container.querySelectorAll(".event-row .event-author")).map((el) =>
      el.textContent?.trim(),
    );
    expect(eventAuthors).toEqual(["Bob Example", "Alice Example"]);
  });

  it("shows a workspace indicator on item threads with attached workspaces", () => {
    const { getByLabelText } = render(ActivityThreaded, {
      props: {
        items: [
          activityItem("c1", {
            workspace: { id: "ws-pr-1", status: "ready" },
          }),
        ],
        onSelectItem: undefined,
      },
    });

    expect(getByLabelText("Workspace attached (ready)")).toBeTruthy();
  });

  it("shows the commit author on branch rows", () => {
    const { container } = render(ActivityThreaded, {
      props: {
        items: [branchActivityItem("c1")],
        onSelectItem: undefined,
      },
    });

    const row = container.querySelector(".branch-activity-row");
    const authorCell = row?.querySelector(".cell--author");
    expect(authorCell?.textContent?.trim()).toBe("alice");
  });

  it("shows just the repo name when hideOrgName is on", () => {
    hideOrgName.value = true;
    const { container } = render(ActivityThreaded, {
      props: { items: [activityItem("c1")], onSelectItem: undefined },
    });
    const label = container.querySelector(".repo-chip.repo-tag .repo-chip__label");
    expect(label?.textContent).toBe("widgets");
  });

  it("shows just the repo name in grouped headers when hideOrgName is on", () => {
    groupByRepo.value = true;
    hideOrgName.value = true;

    const { container } = render(ActivityThreaded, {
      props: { items: [activityItem("c1")], onSelectItem: undefined },
    });

    const repoName = container.querySelector(".repo-header .repo-name");
    expect(repoName?.textContent).toBe("widgets");
    expect(container.textContent).not.toContain("acme/widgets");
  });

  it("keeps hidden-org grouped activity headers distinguishable", () => {
    groupByRepo.value = true;
    hideOrgName.value = true;

    const { container } = render(ActivityThreaded, {
      props: {
        items: [
          activityItem("acme-widgets"),
          activityItem("platform-widgets", {
            id: "platform-widgets",
            item_number: 2,
            repo_owner: "platform",
            repo_name: "widgets",
            repo: {
              provider: "gitlab",
              platform_host: "gitlab.example.com",
              owner: "platform",
              name: "widgets",
              repo_path: "platform/widgets",
            },
          }),
        ],
        onSelectItem: undefined,
      },
    });

    const repoNames = Array.from(container.querySelectorAll(".repo-header .repo-name")).map((el) =>
      el.textContent?.trim(),
    );
    expect(repoNames).toEqual(["acme/widgets", "platform/widgets"]);
  });

  it("marks only private repositories in grouped activity headers", () => {
    groupByRepo.value = true;
    const repoItem = (name: string, itemNumber: number, isPrivate: boolean | undefined) =>
      activityItem(name, {
        item_number: itemNumber,
        repo_name: name,
        repo: {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name,
          repo_path: `acme/${name}`,
          ...(isPrivate === undefined ? {} : { private: isPrivate }),
        },
      });

    const { container } = render(ActivityThreaded, {
      props: {
        items: [repoItem("tools", 1, true), repoItem("widgets", 2, false), repoItem("docs", 3, undefined)],
        onSelectItem: undefined,
      },
    });

    const headers = Array.from(container.querySelectorAll(".repo-header .repo-name")).map((el) => ({
      name: el.textContent?.trim(),
      locked: el.querySelector('[aria-label="Private repository"]') !== null,
    }));
    expect(headers).toEqual(
      expect.arrayContaining([
        { name: "acme/tools", locked: true },
        { name: "acme/widgets", locked: false },
        { name: "acme/docs", locked: false },
      ]),
    );
    expect(headers).toHaveLength(3);
  });

  it("keeps force-push rows as provider compare links", async () => {
    const onSelectBranchCommit = vi.fn();
    const open = vi.spyOn(window, "open").mockImplementation(() => null);

    const { container } = render(ActivityThreaded, {
      props: {
        items: [
          branchActivityItem("force-1", {
            activity_type: "default_branch_force_push",
            activity_url: "https://github.com/acme/widgets/compare/aaaaaaaa...bbbbbbbb",
            before_sha: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
            after_sha: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
            body_preview: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa -> bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
            commit_sha: "",
          }),
        ],
        onSelectItem: undefined,
        onSelectBranchCommit,
      },
    });

    const row = container.querySelector(".branch-activity-row");
    expect(row).not.toBeNull();
    await fireEvent.click(row!);

    expect(onSelectBranchCommit).not.toHaveBeenCalled();
    expect(open).toHaveBeenCalledWith(
      "https://github.com/acme/widgets/compare/aaaaaaaa...bbbbbbbb",
      "_blank",
      "noopener",
    );
    open.mockRestore();
  });
});

describe("ActivityThreaded notification events", () => {
  afterEach(() => {
    cleanup();
    expanded.value = true;
    markNotificationSeen.mockClear();
  });

  it("labels a notification event by its reason and marks it seen", async () => {
    const notif = activityItem("ntf:42", {
      activity_type: "notification",
      item_state: "unread",
      body_preview: "review_requested",
    });
    const { container, getByRole } = render(ActivityThreaded, {
      props: { items: [notif], onSelectItem: undefined },
    });

    expect(container.textContent).toContain("Review requested");
    const btn = getByRole("button", { name: "Mark notification seen" });
    await fireEvent.click(btn);
    expect(markNotificationSeen).toHaveBeenCalledTimes(1);
    expect(markNotificationSeen.mock.calls[0]![0]).toMatchObject({ id: "ntf:42" });
  });

  it("omits the seen control once a notification is read", () => {
    const notif = activityItem("ntf:43", {
      activity_type: "notification",
      item_state: "read",
      body_preview: "mention",
    });
    const { container, queryByRole } = render(ActivityThreaded, {
      props: { items: [notif], onSelectItem: undefined },
    });

    expect(container.textContent).toContain("Mentioned");
    expect(queryByRole("button", { name: "Mark notification seen" })).toBeNull();
  });

  it("opens the web URL for a notification without a PR/issue subject", async () => {
    const onSelectItem = vi.fn();
    const open = vi.spyOn(window, "open").mockImplementation(() => null);
    const notif = activityItem("ntf:44", {
      activity_type: "notification",
      item_state: "read",
      item_type: "release",
      item_number: 0,
      body_preview: "subscribed",
      activity_url: "https://github.com/acme/widgets/releases/tag/v1.2.3",
    });

    const { container } = render(ActivityThreaded, {
      props: { items: [notif], onSelectItem },
    });
    const row = container.querySelector(".event-row");
    expect(row).not.toBeNull();
    await fireEvent.click(row!);

    expect(onSelectItem).not.toHaveBeenCalled();
    expect(open).toHaveBeenCalledWith("https://github.com/acme/widgets/releases/tag/v1.2.3", "_blank", "noopener");
    open.mockRestore();
  });

  it("opens the web URL when the top-level notification group row is clicked", async () => {
    const onSelectItem = vi.fn();
    const open = vi.spyOn(window, "open").mockImplementation(() => null);
    const notif = activityItem("ntf:45", {
      activity_type: "notification",
      item_state: "read",
      item_type: "release",
      item_number: 0,
      body_preview: "subscribed",
      activity_url: "https://github.com/acme/widgets/releases/tag/v2.0.0",
    });

    const { container } = render(ActivityThreaded, {
      props: { items: [notif], onSelectItem },
    });
    const row = container.querySelector(".item-row");
    expect(row).not.toBeNull();
    await fireEvent.click(row!);

    // The top-level group row must not reopen the invalid #0 detail
    // drawer; it follows the provider URL like the expanded event row.
    expect(onSelectItem).not.toHaveBeenCalled();
    expect(open).toHaveBeenCalledWith("https://github.com/acme/widgets/releases/tag/v2.0.0", "_blank", "noopener");
    open.mockRestore();
  });
});
