import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";

import {
  mountBrowserApp,
  pressKey,
  resetKeyboardModuleState,
  type MountedBrowserApp,
} from "./test/browserAppHarness.js";
import { jsonResponse, mockSettings, type MockRouteOverride } from "./test/mockApiFetch.js";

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

function selected(): string | null {
  return new URLSearchParams(window.location.search).get("selected");
}

function listHasFocus(): boolean {
  return document.activeElement?.matches(".activity-feed [role='region']") ?? false;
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

  async function open(viewMode: "flat" | "threaded", items: unknown[], path = "/"): Promise<void> {
    mounted = await mountBrowserApp(path, { overrides: overrides(viewMode, items) });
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

    pressKey("j");
    await vi.waitFor(() => expect(selected()).toBe("issue:7"));
    expect(listHasFocus()).toBe(true);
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
