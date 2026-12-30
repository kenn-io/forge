import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";

import {
  mountBrowserApp,
  pressKey,
  resetKeyboardModuleState,
  type MountedBrowserApp,
} from "./test/browserAppHarness.js";
import {
  jsonResponse,
  mockIssueFixture,
  mockPullFixture,
  mockSettings,
  type MockFetchOverride,
  type MockRouteOverride,
} from "./test/mockApiFetch.js";

const WAIT = 10_000;

const repo = {
  provider: "github",
  platform_host: "github.com",
  owner: "acme",
  name: "widgets",
  repo_path: "acme/widgets",
  capabilities: {},
};

function event(id: string, itemType: string, number: number, minute: number, overrides: object = {}): unknown {
  return {
    id,
    cursor: id,
    activity_type: "comment",
    author: "user-a",
    body_preview: "",
    created_at: `2026-03-30T14:${String(minute).padStart(2, "0")}:00Z`,
    item_number: number,
    item_state: "open",
    item_title: `${itemType} ${number}`,
    item_type: itemType,
    item_url: `https://github.com/acme/widgets/${itemType}/${number}`,
    platform_host: "github.com",
    repo_owner: "acme",
    repo_name: "widgets",
    repo,
    ...overrides,
  };
}

const release = event("release", "release", 0, 40, { activity_type: "notification", item_state: "read" });

const diff = {
  stale: false,
  whitespace_only_count: 0,
  files: ["src/first.ts", "src/second.ts"].map((path) => ({
    path,
    old_path: path,
    status: "modified",
    is_binary: false,
    is_generated: false,
    is_whitespace_only: false,
    additions: 1,
    deletions: 1,
    patch: "@@ -1,1 +1,1 @@\n-old\n+new\n",
    hunks: [
      {
        old_start: 1,
        old_count: 1,
        new_start: 1,
        new_count: 1,
        lines: [
          { type: "delete", content: "old", old_num: 1 },
          { type: "add", content: "new", new_num: 1 },
        ],
      },
    ],
  })),
};

function overrides(viewMode: "flat" | "threaded", items: unknown[]): MockRouteOverride[] {
  return [
    (req) => {
      if (req.method !== "GET" || req.url.pathname !== "/api/v1/settings") return null;
      return jsonResponse({
        ...mockSettings,
        activity: { ...mockSettings.activity, view_mode: viewMode, collapse_threads: true },
      });
    },
    (req) => {
      if (req.method !== "GET" || req.url.pathname !== "/api/v1/activity") return null;
      return jsonResponse({ capped: false, items });
    },
    (req) => (/\/pulls\/.*\/(diff|files)$/.test(req.url.pathname) ? jsonResponse(diff) : null),
  ];
}

/** Details with this many long comments, the second replying to the first, and a commit below the newest. */
function discussion(count: number): MockRouteOverride {
  const entry = (id: number, type: string, body: string, minute: number) => ({
    ID: id,
    PlatformID: 100 + id,
    EventType: type,
    Author: "user-a",
    Body: body,
    Summary: type === "commit" ? "abcdef1234567890abcdef1234567890abcdef12" : "",
    MetadataJSON: "",
    DedupeKey: `event-${id}`,
    ...(id <= 2 ? { ThreadID: "thread-1" } : {}),
    CreatedAt: new Date(Date.UTC(2026, 0, 1, 12, minute)).toISOString(),
  });
  const events = Array.from({ length: count }, (_, i) =>
    entry(i + 1, "issue_comment", `Discussion ${i + 1}\n\n${"Example text. ".repeat(80)}`, i * 2),
  );
  events.push(entry(900, "commit", "Tidy up", count * 2 - 3));
  // Served newest first.
  events.sort((a, b) => b.CreatedAt.localeCompare(a.CreatedAt));
  return (req) => {
    const pull = /\/pulls\/github\/acme\/widgets\/42(\/sync(\/async)?)?$/.test(req.url.pathname);
    const issue = /\/issues\/github\/acme\/widgets\/7(\/sync(\/async)?)?$/.test(req.url.pathname);
    if (!pull && !issue) return null;
    const item = pull ? mockPullFixture(42) : mockIssueFixture(7);
    return jsonResponse({
      ...(pull ? { merge_request: item } : { issue: item }),
      repo: item.repo,
      repo_owner: "acme",
      repo_name: "widgets",
      platform_host: "github.com",
      events: events.map((row) => ({ ...row, ...(pull ? { MergeRequestID: item.ID } : { IssueID: item.ID }) })),
      detail_loaded: true,
      detail_fetched_at: "2026-01-01T13:00:00Z",
      worktree_links: [],
    });
  };
}

function selected(): string | null {
  return new URLSearchParams(window.location.search).get("selected");
}

function listHasFocus(): boolean {
  return document.activeElement?.matches(".activity-feed [role='region']") ?? false;
}

function focusedComment(): string | null {
  return document.activeElement?.getAttribute("data-comment-id") ?? null;
}

function focusedLabel(): string | null {
  return document.activeElement?.getAttribute("aria-label") ?? null;
}

describe("activity keyboard navigation", () => {
  vi.setConfig({ testTimeout: 30_000 });

  let mounted: MountedBrowserApp | null = null;

  beforeEach(async () => {
    await page.viewport(1400, 900);
  });

  afterEach(async () => {
    mounted?.unmount();
    mounted = null;
    vi.restoreAllMocks();
    localStorage.clear();
    await resetKeyboardModuleState();
  });

  const mixed = [event("a", "pr", 42, 50), release, event("b", "issue", 7, 30), event("c", "pr", 55, 20)];

  async function open(
    viewMode: "flat" | "threaded",
    items: unknown[],
    path = "/",
    extra: MockFetchOverride[] = [],
  ): Promise<void> {
    mounted = await mountBrowserApp(path, { overrides: [...extra, ...overrides(viewMode, items)] });
    await vi.waitFor(
      () => expect(document.querySelector(".activity-row, .item-row, .activity-compact-row")).not.toBeNull(),
      WAIT,
    );
  }

  it("steps threads with letters and arrows, skipping a row that would leave Forge", async () => {
    const openSpy = vi.spyOn(window, "open").mockReturnValue(null);
    await open("threaded", mixed);

    pressKey("j");
    await vi.waitFor(() => expect(selected()).toBe("pr:42"));
    expect(listHasFocus()).toBe(true);
    pressKey("ArrowDown");
    await vi.waitFor(() => expect(selected()).toBe("issue:7"));
    await vi.waitFor(() => expect(document.querySelector('[aria-label="Issue conversation"]')).not.toBeNull(), WAIT);
    expect(listHasFocus()).toBe(true);
    pressKey("j");
    await vi.waitFor(() => expect(selected()).toBe("pr:55"));
    pressKey("ArrowUp");
    await vi.waitFor(() => expect(selected()).toBe("issue:7"));
    pressKey("k");
    await vi.waitFor(() => expect(selected()).toBe("pr:42"));
    expect(openSpy).not.toHaveBeenCalled();
  });

  it("moves through a flat feed that repeats an item instead of looping on it", async () => {
    await open("flat", [
      event("a1", "pr", 42, 50),
      event("b1", "issue", 7, 40),
      event("a2", "pr", 42, 30),
      event("c1", "pr", 55, 20),
    ]);

    for (const item of ["pr:42", "issue:7", "pr:42", "pr:55"]) {
      pressKey("j");
      await vi.waitFor(() => expect(selected()).toBe(item));
    }
  });

  it("keeps the current row in view", async () => {
    // Real numbers so each step has a detail to load; the rows between are filler.
    const filler = Array.from({ length: 58 }, (_, i) => event(`f${i}`, "pr", 1000 + i, 58 - i));
    await open("threaded", [event("a", "pr", 42, 59), ...filler]);

    for (let i = 0; i < 40; i++) pressKey("j");
    await vi.waitFor(() => expect(selected()).toBe("pr:1038"));
    await vi.waitFor(() => {
      const list = document.querySelector(".activity-feed [role='region']")!.getBoundingClientRect();
      const row = document.querySelector(".item-row.selected")!.getBoundingClientRect();
      expect(row.top).toBeGreaterThanOrEqual(list.top);
      expect(row.bottom).toBeLessThanOrEqual(list.bottom);
    });
  });

  it("moves focus into the detail and back, and leaves the arrows to the detail while it has focus", async () => {
    await open("threaded", mixed);
    pressKey("j");
    await vi.waitFor(
      () => expect(document.querySelector('[aria-label="Pull request conversation"]')).not.toBeNull(),
      WAIT,
    );

    pressKey("l");
    await vi.waitFor(() => expect(focusedLabel()).toBe("Pull request conversation"));
    expect(pressKey("ArrowDown").defaultPrevented).toBe(false);
    expect(selected()).toBe("pr:42");

    pressKey("h");
    await vi.waitFor(() => expect(listHasFocus()).toBe(true));
    pressKey("Enter");
    await vi.waitFor(() => expect(focusedLabel()).toBe("Pull request conversation"));
  });

  it.each([
    ["pull request", "pr:42", 1, "Pull request conversation"],
    ["issue", "issue:7", 2, "Issue conversation"],
  ])("walks a %s's comments and replies while the detail has focus", async (_kind, item, steps, label) => {
    await open("threaded", mixed, "/", [discussion(3)]);
    for (let i = 0; i < steps; i++) await userEvent.keyboard("j");
    await vi.waitFor(() => expect(document.querySelectorAll("[data-comment]").length).toBe(3), WAIT);
    await userEvent.keyboard("l");
    await vi.waitFor(() => expect(focusedLabel()).toBe(label));

    // Newest first, passing the commit in between. Comment 2 is a reply to comment 1.
    await userEvent.keyboard("j");
    expect(focusedComment()).toBe("3");
    expect(getComputedStyle(document.activeElement!).outlineStyle).toBe("solid");
    await userEvent.keyboard("j");
    expect(focusedComment()).toBe("1");
    await userEvent.keyboard("j");
    expect(focusedComment()).toBe("2");
    await userEvent.keyboard("j");
    expect(focusedComment()).toBe("2");
    await userEvent.keyboard("k");
    expect(focusedComment()).toBe("1");

    await userEvent.keyboard("h");
    await vi.waitFor(() => expect(listHasFocus()).toBe(true));
    await userEvent.keyboard("l");
    expect(focusedComment()).toBe("1");

    // Above the first comment is the description.
    await userEvent.keyboard("k");
    await userEvent.keyboard("k");
    expect(focusedLabel()).toBe(label);
    expect(document.activeElement!.scrollTop).toBe(0);
    expect(selected()).toBe(item);
  });

  it("reaches comments a long discussion has not shown yet", async () => {
    const limited: MockRouteOverride = (req) => {
      if (req.method !== "GET" || req.url.pathname !== "/api/v1/settings") return null;
      return jsonResponse({ ...mockSettings, detail: { ...mockSettings.detail, initial_timeline_entry_limit: 10 } });
    };
    await open("threaded", mixed, "/", [limited, discussion(12)]);
    pressKey("j");
    // The ten entries shown at first include the commit.
    await vi.waitFor(() => expect(document.querySelectorAll("[data-comment]").length).toBe(9), WAIT);
    pressKey("l");
    await vi.waitFor(() => expect(focusedLabel()).toBe("Pull request conversation"));
    for (let i = 0; i < 9; i++) pressKey("j");
    expect(focusedComment()).toBe("4");
    await vi.waitFor(() => expect(document.querySelectorAll("[data-comment]").length).toBe(12), WAIT);
    pressKey("j");
    expect(focusedComment()).toBe("3");
  });

  it("closes the detail to reach a list that has no room beside it", async () => {
    await page.viewport(700, 900);
    await open("threaded", mixed, "/", [discussion(3)]);
    await userEvent.keyboard("j");
    await vi.waitFor(() => expect(document.querySelectorAll("[data-comment]").length).toBe(3), WAIT);
    await userEvent.keyboard("l");
    await vi.waitFor(() => expect(focusedLabel()).toBe("Pull request conversation"));
    await userEvent.keyboard("j");
    expect(focusedComment()).not.toBeNull();

    await userEvent.keyboard("h");
    await vi.waitFor(() => expect(listHasFocus()).toBe(true));
    expect(selected()).toBeNull();
    // Each item covers the list, but j still moves on to the next one.
    await userEvent.keyboard("j");
    await vi.waitFor(() => expect(selected()).toBe("issue:7"));
    await userEvent.keyboard("j");
    await vi.waitFor(() => expect(selected()).toBe("pr:55"));
  });

  it("steps files, not items, while the diff has focus", async () => {
    const path = "/?selected=pr:42&selected_tab=files&provider=github&platform_host=github.com&repo_path=acme/widgets";
    await open("threaded", mixed, path);
    await vi.waitFor(() => expect(document.querySelector('[aria-label="Changed file diffs"]')).not.toBeNull(), WAIT);

    pressKey("l");
    await vi.waitFor(() => expect(focusedLabel()).toBe("Changed file diffs"));
    pressKey("j");
    expect(selected()).toBe("pr:42");

    pressKey("h");
    await vi.waitFor(() => expect(listHasFocus()).toBe(true));
    pressKey("j");
    await vi.waitFor(() => expect(selected()).toBe("issue:7"));
  });

  it("resumes from the closed item", async () => {
    await open("threaded", mixed);
    pressKey("j");
    pressKey("j");
    await vi.waitFor(() => expect(selected()).toBe("issue:7"));
    pressKey("Escape");
    await vi.waitFor(() => expect(selected()).toBeNull());

    pressKey("j");
    await vi.waitFor(() => expect(selected()).toBe("pr:55"));
  });

  it("opens a collapsed rail when the list is focused", async () => {
    await open("threaded", mixed);
    pressKey("j");
    await vi.waitFor(() => expect(document.querySelector(".activity-rail-header button")).not.toBeNull(), WAIT);
    await page.elementLocator(document.querySelector(".activity-rail-header button")!).click();
    await vi.waitFor(() => expect(document.querySelector(".activity-pane--collapsed")).not.toBeNull());

    pressKey("h");
    await vi.waitFor(() => expect(listHasFocus()).toBe(true));
    expect(document.querySelector(".activity-pane--collapsed")).toBeNull();
  });

  it("loads older events when only rows it skips are left", async () => {
    const releases = Array.from({ length: 80 }, (_, i) =>
      event(`release-${i}`, "release", 0, 40, { activity_type: "notification", item_state: "read" }),
    );
    let firstLimit = 0;
    const paged: MockRouteOverride = (req) => {
      if (req.method !== "GET" || req.url.pathname !== "/api/v1/activity") return null;
      const limit = Number(req.url.searchParams.get("limit"));
      firstLimit ||= limit;
      const first = [event("a", "pr", 42, 50), ...releases];
      return limit > firstLimit
        ? jsonResponse({ capped: false, items: [...first, event("z", "issue", 7, 1)] })
        : jsonResponse({ capped: true, items: first });
    };
    await open("flat", [], "/", [paged]);
    await userEvent.keyboard("j");
    await vi.waitFor(() => expect(selected()).toBe("pr:42"));

    await userEvent.keyboard("j");
    await vi.waitFor(() => expect(document.querySelector(".activity-feed")!.textContent).toContain("issue 7"), WAIT);
    expect(selected()).toBe("pr:42");
    await userEvent.keyboard("j");
    await vi.waitFor(() => expect(selected()).toBe("issue:7"));
  });

  it("hands the keyboard to a detail that was still loading, unless it has moved on", async () => {
    let respond = (): void => {};
    let blocked = new Promise<void>((resolve) => (respond = resolve));
    const slow: MockFetchOverride = async (req) => {
      if (!/\/(pulls|issues)\/github\/acme\/widgets\/(42|7)$/.test(req.url.pathname)) return null;
      await blocked;
      return discussion(3)(req) ?? null;
    };
    await open("threaded", mixed, "/", [slow]);

    await userEvent.keyboard("jl");
    await vi.waitFor(() => expect(document.activeElement?.getAttribute("role")).toBe("tab"));
    respond();
    await vi.waitFor(() => expect(focusedLabel()).toBe("Pull request conversation"), WAIT);
    await userEvent.keyboard("j");
    expect(focusedComment()).not.toBeNull();
    expect(selected()).toBe("pr:42");

    blocked = new Promise<void>((resolve) => (respond = resolve));
    await userEvent.keyboard("h");
    await vi.waitFor(() => expect(listHasFocus()).toBe(true));
    await userEvent.keyboard("jl");
    await vi.waitFor(() => expect(document.activeElement?.getAttribute("role")).toBe("tab"));
    await userEvent.keyboard("h");
    await vi.waitFor(() => expect(listHasFocus()).toBe(true));
    respond();
    await vi.waitFor(() => expect(document.querySelector('[aria-label="Issue conversation"]')).not.toBeNull(), WAIT);
    expect(listHasFocus()).toBe(true);
  });

  it("returns to the list from the command palette, the way out of a focused terminal", async () => {
    await open("threaded", mixed);
    pressKey("j");
    await vi.waitFor(
      () => expect(document.querySelector('[aria-label="Pull request conversation"]')).not.toBeNull(),
      WAIT,
    );
    pressKey("l");
    await vi.waitFor(() => expect(focusedLabel()).toBe("Pull request conversation"));

    pressKey("k", { ctrl: true, shift: true });
    await vi.waitFor(() => expect(document.activeElement?.tagName).toBe("INPUT"));
    await userEvent.keyboard(">focus activity list{Enter}");
    await vi.waitFor(() => expect(listHasFocus()).toBe(true));
    expect(selected()).toBe("pr:42");
  });

  it("types letters into search instead of stepping", async () => {
    await open("threaded", mixed);
    const search = document.querySelector<HTMLElement>('[aria-label="Search activity"]')!;
    search.focus();
    expect(document.activeElement).toBe(search);
    for (const key of ["j", "l", "h", "ArrowDown"]) expect(pressKey(key).defaultPrevented).toBe(false);
    expect(selected()).toBeNull();
  });
});

describe.each([
  {
    page: "pulls",
    numbers: [42, 55],
    fixture: mockPullFixture,
    conversation: "Pull request conversation",
    list: ".pull-list",
    row: ".pull-item",
  },
  {
    page: "issues",
    numbers: [7, 8],
    fixture: (number: number) => ({ ...mockIssueFixture(7), ID: number, Number: number, Title: `Issue ${number}` }),
    conversation: "Issue conversation",
    list: ".issue-list",
    row: ".issue-item",
  },
])("$page keyboard navigation", ({ page: path, numbers, fixture, conversation, list, row }) => {
  vi.setConfig({ testTimeout: 30_000 });

  let mounted: MountedBrowserApp | null = null;

  beforeEach(async () => {
    await page.viewport(1400, 900);
  });

  afterEach(async () => {
    mounted?.unmount();
    mounted = null;
    localStorage.clear();
    await resetKeyboardModuleState();
  });

  async function open(): Promise<void> {
    const items: MockRouteOverride = (req) =>
      req.method === "GET" && req.url.pathname === `/api/v1/${path}`
        ? jsonResponse(numbers.map((number) => fixture(number)))
        : null;
    mounted = await mountBrowserApp(`/${path}`, { overrides: [items, discussion(3)] });
    await vi.waitFor(() => expect(document.querySelectorAll(row).length).toBe(2), WAIT);
  }

  const sideListHasFocus = () => document.activeElement?.matches(`${list} [role='region']`) ?? false;
  const selectedRow = () => [...document.querySelectorAll(row)].findIndex((item) => item.matches(".selected"));

  it("steps the list, reads the comments, and comes back", async () => {
    await open();
    await userEvent.keyboard("j");
    await vi.waitFor(() => expect(selectedRow()).toBe(0));
    expect(sideListHasFocus()).toBe(true);
    await userEvent.keyboard("{ArrowDown}");
    await vi.waitFor(() => expect(selectedRow()).toBe(1));
    expect(window.location.pathname).toBe(`/${path}/github/acme/widgets/${numbers[1]}`);
    await userEvent.keyboard("{ArrowUp}");
    await vi.waitFor(() => expect(selectedRow()).toBe(0));
    await vi.waitFor(() => expect(document.querySelectorAll("[data-comment]").length).toBe(3), WAIT);

    await userEvent.keyboard("l");
    await vi.waitFor(() => expect(focusedLabel()).toBe(conversation));
    await userEvent.keyboard("j");
    const comment = focusedComment();
    expect(comment).not.toBeNull();
    expect(selectedRow()).toBe(0);

    await userEvent.keyboard("h");
    await vi.waitFor(() => expect(sideListHasFocus()).toBe(true));
    await userEvent.keyboard("{Enter}");
    expect(focusedComment()).toBe(comment);

    await userEvent.keyboard("hj");
    await vi.waitFor(() => expect(selectedRow()).toBe(1));
  });

  it("copies the comment the keyboard is on, or the reply inside it", async () => {
    const copied = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
    await open();
    await userEvent.keyboard("j");
    await vi.waitFor(() => expect(document.querySelectorAll("[data-comment]").length).toBe(3), WAIT);
    await userEvent.keyboard("l");
    await vi.waitFor(() => expect(focusedLabel()).toBe(conversation));
    expect(pressKey("c").defaultPrevented).toBe(false);

    for (let i = 0; i < 3; i++) {
      await userEvent.keyboard("jc");
      const id = focusedComment();
      await vi.waitFor(() => expect(copied).toHaveBeenCalledTimes(i + 1));
      expect(copied.mock.lastCall?.[0]).toMatch(new RegExp(`^Discussion ${id}\\n`));
      const button = document.activeElement!.querySelector(".copy-comment")!;
      await vi.waitFor(() => expect(button.getAttribute("aria-label")).toBe("Copied"));
      expect(getComputedStyle(button.closest(".kit-card__actions, .thread-reply-actions")!).pointerEvents).toBe("auto");
    }
    copied.mockRestore();
  });

  it("continues from the item Escape closed", async () => {
    await open();
    await userEvent.keyboard("j");
    await vi.waitFor(() => expect(selectedRow()).toBe(0));
    await userEvent.keyboard("{Escape}");
    await vi.waitFor(() => expect(selectedRow()).toBe(-1));
    await userEvent.keyboard("j");
    await vi.waitFor(() => expect(selectedRow()).toBe(1));
  });

  it("clears selected rows with Escape before closing the open item, wherever focus is", async () => {
    await open();
    await userEvent.keyboard("j");
    await vi.waitFor(() => expect(selectedRow()).toBe(0));
    const opened = location.pathname;
    const multiSelected = () => document.querySelectorAll(`${row}.multi-selected`).length;

    for (const focus of ["list", "detail", "nothing"]) {
      await page.elementLocator(document.querySelectorAll(row)[1]!).click({ modifiers: ["ControlOrMeta"] });
      await vi.waitFor(() => expect(multiSelected()).toBe(2));
      if (focus === "detail") {
        await userEvent.keyboard("l");
        await vi.waitFor(() => expect(focusedLabel()).toBe(conversation));
      } else if (focus === "nothing") {
        (document.activeElement as HTMLElement).blur();
      }
      await userEvent.keyboard("{Escape}");
      await vi.waitFor(() => expect(multiSelected(), focus).toBe(0));
      expect(location.pathname, focus).toBe(opened);
    }

    await userEvent.keyboard("{Escape}");
    await vi.waitFor(() => expect(location.pathname).toBe(`/${path}`));
    // Stepping forgets the closed item, which would otherwise carry into the next test.
    await userEvent.keyboard("j");
  });

  it("closes the row menu with Escape and keeps the rows selected", async () => {
    await open();
    await page.elementLocator(document.querySelectorAll(row)[0]!).click();
    await vi.waitFor(() => expect(selectedRow()).toBe(0));
    const second = page.elementLocator(document.querySelectorAll(row)[1]!);
    await second.click({ modifiers: ["ControlOrMeta"] });
    await second.click({ button: "right" });
    await expect.element(page.getByRole("menu")).toBeVisible();
    await userEvent.keyboard("{Escape}");
    await expect.element(page.getByRole("menu")).not.toBeInTheDocument();
    expect(document.querySelectorAll(`${row}.multi-selected`).length).toBe(2);
  });

  it("opens a collapsed sidebar when the list is focused", async () => {
    localStorage.setItem("kenn-forge-sidebar", "collapsed");
    const { initSidebar } = await import("./lib/stores/sidebar.svelte.js");
    initSidebar();
    mounted = await mountBrowserApp(`/${path}`, { overrides: [discussion(3)] });
    await expect.element(page.getByRole("button", { name: "Expand sidebar" })).toBeVisible();
    await userEvent.keyboard("h");
    await vi.waitFor(() => expect(sideListHasFocus()).toBe(true), WAIT);
  });

  it("does nothing with the keys turned off in Settings", async () => {
    mounted = await mountBrowserApp("/settings?section=settings-keyboard");
    const toggle = page.getByRole("switch", { name: "Browse, copy, and merge with j, k, h, l, c, m, and arrow keys" });
    await expect.element(toggle).toBeChecked();
    await toggle.click();
    await expect.element(toggle).not.toBeChecked();
    mounted.unmount();
    await resetKeyboardModuleState();

    await open();
    for (const key of ["j", "k", "h", "l", "ArrowDown"]) expect(pressKey(key).defaultPrevented).toBe(false);
    expect(selectedRow()).toBe(-1);
    // The commands themselves stay in the palette.
    await userEvent.keyboard("{Control>}k{/Control}");
    await vi.waitFor(() => expect(document.activeElement?.tagName).toBe("INPUT"));
    await userEvent.keyboard(path === "pulls" ? ">next pull request{Enter}" : ">next issue{Enter}");
    await vi.waitFor(() => expect(selectedRow()).toBe(0));
  });
});

describe("pull request files keyboard navigation", () => {
  let mounted: MountedBrowserApp | null = null;

  afterEach(async () => {
    mounted?.unmount();
    mounted = null;
    localStorage.clear();
    await resetKeyboardModuleState();
  });

  it("steps files until the list has focus, then pull requests on their files", async () => {
    await page.viewport(1400, 900);
    const pulls: MockRouteOverride = (req) =>
      req.method === "GET" && req.url.pathname === "/api/v1/pulls" ? jsonResponse([42, 55].map(mockPullFixture)) : null;
    mounted = await mountBrowserApp("/pulls/github/acme/widgets/42/files", {
      overrides: [pulls, ...overrides("flat", [])],
    });
    await vi.waitFor(() => expect(document.querySelector('[aria-label="Changed file diffs"]')).not.toBeNull(), WAIT);

    await userEvent.keyboard("j");
    expect(window.location.pathname).toContain("/42/files");
    await expect.element(page.getByRole("treeitem", { name: "second.ts" })).toHaveAttribute("aria-selected", "true");

    await userEvent.keyboard("h");
    await vi.waitFor(() => expect(document.activeElement?.matches(".pull-list [role='region']")).toBe(true));
    await userEvent.keyboard("j");
    await vi.waitFor(() => expect(window.location.pathname).toContain("/55/files"));
  });
});

describe("merging from the keyboard", () => {
  vi.setConfig({ testTimeout: 30_000 });

  let mounted: MountedBrowserApp | null = null;

  beforeEach(async () => {
    await page.viewport(1400, 900);
  });

  afterEach(async () => {
    mounted?.unmount();
    mounted = null;
    localStorage.clear();
    await resetKeyboardModuleState();
  });

  let ciStatus = "";

  /** Opens pull request 42 with 55 below it. */
  async function open(path: string, initialCI: string, detail: object = {}): Promise<void> {
    ciStatus = initialCI;
    const routes: MockRouteOverride = ({ method, url }) => {
      if (method === "GET" && url.pathname === "/api/v1/pulls") {
        return jsonResponse([42, 55].map((number) => mockPullFixture(number)));
      }
      if (method === "POST" && url.pathname === "/api/v1/pulls/github/acme/widgets/42/merge") {
        return jsonResponse({ merged: false, queued: true });
      }
      if (!/\/pulls\/github\/acme\/widgets\/42(\/sync(\/async)?)?$/.test(url.pathname)) return null;
      const pull = { ...mockPullFixture(42), CIStatus: ciStatus, CIChecksJSON: "[]" };
      return jsonResponse({
        merge_request: pull,
        repo: { ...pull.repo, platform_repo_id: 1001 },
        repo_owner: "acme",
        repo_name: "widgets",
        platform_host: "github.com",
        platform_head_sha: pull.platform_head_sha,
        reviewed_head_sha: pull.platform_head_sha,
        events: [],
        detail_loaded: true,
        detail_fetched_at: "2026-01-01T13:00:00Z",
        deferred_merge_pending: false,
        worktree_links: [],
        ...detail,
      });
    };
    mounted = await mountBrowserApp(path, { overrides: [routes, ...overrides("flat", [])] });
    await vi.waitFor(() => expect(document.querySelectorAll(".pull-item").length).toBe(2), WAIT);
    // The key works once the merge button does.
    await vi.waitFor(() => expect(document.querySelector(".btn--merge")).not.toBeNull(), WAIT);
  }

  const merges = () =>
    mounted!.api.requests.filter((req) => req.method === "POST" && req.url.pathname.includes("/merge"));
  const pullListHasFocus = () => document.activeElement?.matches(".pull-list [role='region']") ?? false;
  const mergeQueue = { merge_queue_target: { branch: "main", merge_method: "squash" } };

  it("asks before adding to the merge queue, then goes on to the next pull request", async () => {
    await open("/pulls/github/acme/widgets/42", "success", mergeQueue);
    await userEvent.keyboard("h");
    await vi.waitFor(() => expect(pullListHasFocus()).toBe(true));

    await userEvent.keyboard("m");
    const dialog = page.getByRole("dialog", { name: "Add to merge queue" });
    await expect.element(dialog.getByText("#42 Add browser regression coverage")).toBeVisible();
    expect(document.activeElement?.textContent?.trim()).toBe("Add to merge queue");
    expect(merges()).toEqual([]);

    await userEvent.keyboard("{Enter}");
    await vi.waitFor(() => expect(merges().length).toBe(1));
    await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
    expect(pullListHasFocus()).toBe(true);
    await userEvent.keyboard("j");
    await vi.waitFor(() => expect(window.location.pathname).toContain("/55"));
  });

  it("merges from the files, and Escape returns to them", async () => {
    await open("/pulls/github/acme/widgets/42/files", "success");
    await userEvent.keyboard("m");
    const dialog = page.getByRole("dialog", { name: "Merge Pull Request" });
    await expect.element(dialog).toBeVisible();
    expect(document.activeElement?.textContent?.trim()).toBe("Squash and merge");

    await userEvent.keyboard("{Escape}");
    await expect.element(dialog).not.toBeInTheDocument();
    expect(window.location.pathname).toContain("/42/files");
    expect(merges()).toEqual([]);
  });

  it("opens the merge dialog from the Activity list", async () => {
    mounted = await mountBrowserApp("/", {
      overrides: overrides("threaded", [event("a", "pr", 42, 50)]),
    });
    await vi.waitFor(() => expect(document.querySelector(".item-row")).not.toBeNull(), WAIT);
    await userEvent.keyboard("j");
    await vi.waitFor(() => expect(document.querySelector(".btn--merge:not(:disabled)")).not.toBeNull(), WAIT);
    await userEvent.keyboard("m");
    await expect.element(page.getByRole("dialog", { name: "Merge Pull Request" })).toBeVisible();
    await userEvent.keyboard("{Escape}");
    await vi.waitFor(() => expect(listHasFocus()).toBe(true));
    expect(selected()).toBe("pr:42");
  });

  it("does not let Enter merge over failing CI", async () => {
    await open("/pulls/github/acme/widgets/42", "failure");
    await userEvent.keyboard("m");
    await expect.element(page.getByRole("button", { name: "Merge Anyway" })).toBeVisible();
    await userEvent.keyboard("{Enter}");
    await expect.element(page.getByRole("button", { name: "Merge Anyway" })).toBeVisible();
    expect(merges()).toEqual([]);
  });

  it("gives up the merge button when CI fails behind the open dialog", async () => {
    await open("/pulls/github/acme/widgets/42", "pending");
    await userEvent.keyboard("m");
    await expect.element(page.getByRole("button", { name: "Merge after CI" }).last()).toHaveFocus();

    ciStatus = "failure";
    document.querySelector<HTMLElement>('[aria-label="Refresh detail"]')!.click();
    const mergeAnyway = page.getByRole("button", { name: "Merge Anyway" });
    await expect.element(mergeAnyway).toBeVisible();
    await userEvent.keyboard("{Enter}");
    await expect.element(mergeAnyway).toBeVisible();
    expect(merges()).toEqual([]);

    // Going back to the button confirms the merge.
    await userEvent.keyboard("{Shift>}{Tab}{/Shift}{Enter}");
    await vi.waitFor(() => expect(merges().length).toBe(1));
  });

  it("does nothing to a pull request already waiting to merge", async () => {
    await open("/pulls/github/acme/widgets/42", "pending", { deferred_merge_pending: true });
    expect(pressKey("m").defaultPrevented).toBe(false);
    expect(mounted!.api.requests.filter((req) => req.method === "DELETE")).toEqual([]);
  });

  it("turns off with the other keys and stays in the command palette", async () => {
    localStorage.setItem("kenn-forge:navigationKeys", "0");
    await open("/pulls/github/acme/widgets/42", "success", mergeQueue);
    expect(pressKey("m").defaultPrevented).toBe(false);

    await userEvent.keyboard("{Control>}k{/Control}");
    await vi.waitFor(() => expect(document.activeElement?.tagName).toBe("INPUT"));
    await userEvent.keyboard(">add to merge queue{Enter}");
    await expect.element(page.getByRole("dialog", { name: "Add to merge queue" })).toBeVisible();
    await vi.waitFor(() => expect(document.activeElement?.textContent?.trim()).toBe("Add to merge queue"));
  });
});
