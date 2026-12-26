import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import type { PullRequest } from "../../api/types.js";
import { HOST_STATE_KEY, STORES_KEY } from "../../context.js";
import { __resetCIWarnings } from "../../utils/ci-buckets-warn.js";
import { hashColor } from "@kenn-io/kit-ui";
import { repositoryKeyFromWire } from "../../api/repository-key.js";
import { finishPullMerge, pullMergeKey, startPullMerge } from "../../stores/pull-merges.svelte.js";
import { navigate } from "../../stores/router.svelte.js";
import PullItem from "./PullItem.svelte";

const mkPR = (overrides: Record<string, unknown>): PullRequest =>
  ({
    Number: 1,
    Title: "title",
    Author: "x",
    State: "open",
    IsDraft: false,
    CIStatus: "",
    CIChecksJSON: "",
    MergeableState: "clean",
    ReviewDecision: "",
    LastActivityAt: new Date().toISOString(),
    PlatformExternalID: "ext-1",
    repo_owner: "o",
    repo_name: "n",
    repo: {
      provider: "github",
      platform_host: "github.com",
      owner: "o",
      name: "n",
      repo_path: "o/n",
    },
    worktree_links: [],
    Starred: false,
    ...overrides,
  }) as unknown as PullRequest;

// jsdom reports zero layout widths, so tests choose whether the title is
// ellipsis-truncated by stubbing the measurements the popover gate reads.
function setElementWidths(el: Element, widths: { scrollWidth: number; clientWidth: number }): void {
  Object.defineProperty(el, "scrollWidth", { configurable: true, value: widths.scrollWidth });
  Object.defineProperty(el, "clientWidth", { configurable: true, value: widths.clientWidth });
}

function renderItem(pr: PullRequest, useWorkspaceActivityForRecency = false, table = false): void {
  render(PullItem, {
    props: {
      pr,
      selected: false,
      showRepo: false,
      repoLabel: "o/n",
      table,
      onclick: () => {},
    },
    context: new Map<symbol, unknown>([
      [
        STORES_KEY,
        {
          pulls: { togglePRStar: vi.fn(), isTablePartShown: () => true },
          settings: { getWorkspaceSettings: () => ({ show_agent_status_in_lists: false }) },
          activity: { getUseWorkspaceActivityForRecency: () => useWorkspaceActivityForRecency },
        },
      ],
      [HOST_STATE_KEY, {}],
    ]),
  });
}

describe("PullItem CI cluster", () => {
  beforeEach(() => {
    __resetCIWarnings();
  });
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("labels a newer workspace timestamp as the row's effective activity", () => {
    renderItem(
      mkPR({
        LastActivityAt: "2026-05-01T12:00:00Z",
        last_workspace_activity_at: "2026-05-02T12:00:00Z",
      }),
      true,
    );

    const time = document.querySelector('.time[title="Recent workspace activity"]');
    expect(time).not.toBeNull();
    expect(time?.getAttribute("aria-label")).toContain("Recent workspace activity");
  });
  it.each([
    { provider: "bitbucket", platform_host: "bitbucket.org", shown: "Cat Ruiz" },
    { provider: "github", platform_host: "github.com", shown: "cruiz" },
  ])("names a $provider author as $shown", ({ provider, platform_host, shown }) => {
    renderItem(mkPR({ Author: "cruiz", AuthorDisplayName: "Cat Ruiz", repo: { provider, platform_host } }));

    expect(screen.getByText(shown)).toBeTruthy();
  });

  it("renders compact tokens for a mixed-state PR", () => {
    const checks = [
      {
        status: "completed",
        conclusion: "failure",
        name: "f",
        url: "",
        app: "",
      },
      {
        status: "completed",
        conclusion: "success",
        name: "p1",
        url: "",
        app: "",
      },
      {
        status: "in_progress",
        conclusion: "",
        name: "pe",
        url: "",
        app: "",
      },
    ];
    renderItem(mkPR({ CIChecksJSON: JSON.stringify(checks) }));
    expect(document.querySelector("[data-testid='ci-token-failed']")).not.toBeNull();
    expect(document.querySelector("[data-testid='ci-token-pending']")).not.toBeNull();
    expect(document.querySelector("[data-testid='ci-token-passed']")).not.toBeNull();
  });

  it("Pending token is static (no spin animation) in sidebar", () => {
    renderItem(
      mkPR({
        CIChecksJSON: JSON.stringify([{ status: "in_progress", conclusion: "" }]),
      }),
    );
    const pendingTok = document.querySelector("[data-testid='ci-token-pending']")!;
    expect(pendingTok.querySelector(".spin")).toBeNull();
  });

  it("hides cluster when PR has no CI", () => {
    renderItem(mkPR({}));
    expect(document.querySelector("[data-testid^='ci-token-']")).toBeNull();
  });

  it.each([
    {
      name: "every check passed",
      checks: [{ name: "build", status: "completed", conclusion: "success" }],
      passed: "1",
      label: "CI: pending, 1 passed check",
    },
    { name: "no check reported", checks: [], passed: undefined, label: "CI: pending" },
  ])("shows CI as pending when its status is pending and $name", ({ checks, passed, label }) => {
    renderItem(mkPR({ CIStatus: "pending", CIChecksJSON: JSON.stringify(checks) }));
    expect(document.querySelector("[data-testid='ci-token-pending']")?.textContent.trim()).toBe("");
    expect(document.querySelector("[data-testid='ci-token-passed']")?.textContent.trim()).toBe(passed);
    expect(document.body.textContent).toContain(label);
  });

  it("hides cluster when CIStatus is set but CIChecksJSON is empty", () => {
    renderItem(mkPR({ CIStatus: "success", CIChecksJSON: "" }));
    expect(document.querySelector("[data-testid^='ci-token-']")).toBeNull();
  });

  it("renders unavailable token when CIChecksJSON is malformed without leaking the raw payload via title or accessible name", () => {
    const sentinel = "supersecret_sentinel_xyz";
    renderItem(mkPR({ CIChecksJSON: `{"x":"${sentinel}",`, Title: "Sample PR" }));
    expect(document.querySelector("[data-testid='ci-token-unavailable']")).not.toBeNull();
    const titleAttr = document.querySelector("[data-testid='ci-token-unavailable']")?.getAttribute("title") ?? "";
    expect(titleAttr).not.toContain(sentinel);
    expect(titleAttr).toMatch(/CI unavailable:/i);
    const button = screen.getByRole("button", { name: /Sample PR/i });
    const ciNameMatch = screen.queryByRole("button", {
      name: new RegExp(sentinel),
    });
    expect(ciNameMatch).toBeNull();
    expect(screen.getByRole("button", { name: /CI unavailable:/i })).toBe(button);
  });

  it("row button exposes 'CI unavailable:' through its accessible name for malformed CI", () => {
    renderItem(mkPR({ CIChecksJSON: "{not json", Title: "Sample PR" }));
    const titleMatch = screen.getByRole("button", {
      name: /Sample PR/i,
    });
    const ciMatch = screen.getByRole("button", {
      name: /CI unavailable:/i,
    });
    expect(ciMatch).toBe(titleMatch);
  });

  it("row button exposes the CI cluster summary through its accessible name for normal CI", () => {
    const checks = [
      {
        status: "completed",
        conclusion: "failure",
        name: "f",
        url: "",
        app: "",
      },
      {
        status: "completed",
        conclusion: "success",
        name: "p1",
        url: "",
        app: "",
      },
      {
        status: "completed",
        conclusion: "success",
        name: "p2",
        url: "",
        app: "",
      },
      {
        status: "in_progress",
        conclusion: "",
        name: "pe",
        url: "",
        app: "",
      },
    ];
    renderItem(
      mkPR({
        CIChecksJSON: JSON.stringify(checks),
        Title: "Sample PR",
      }),
    );
    const titleMatch = screen.getByRole("button", {
      name: /Sample PR/i,
    });
    expect(screen.getByRole("button", { name: /1 failed/i })).toBe(titleMatch);
    expect(screen.getByRole("button", { name: /1 pending/i })).toBe(titleMatch);
    expect(screen.getByRole("button", { name: /2 passed/i })).toBe(titleMatch);
  });

  it("dedupes console.warn across many rows with identical malformed payloads", async () => {
    const spy = vi.spyOn(console, "warn").mockImplementation(() => {});
    renderItem(mkPR({ CIChecksJSON: "{not json", Number: 1 }));
    cleanup();
    renderItem(mkPR({ CIChecksJSON: "{not json", Number: 1 }));
    cleanup();
    renderItem(mkPR({ CIChecksJSON: "{not json", Number: 1 }));
    expect(spy.mock.calls.filter((c) => typeof c[0] === "string" && c[0].includes("Malformed"))).toHaveLength(1);
    spy.mockRestore();
  });

  it("renders a single Unknown token for an unknown-only payload (acceptance-matrix Unknown-only row)", () => {
    renderItem(
      mkPR({
        CIChecksJSON: JSON.stringify([
          {
            status: "completed",
            conclusion: "mystery_state",
            name: "",
            url: "",
            app: "",
          },
        ]),
      }),
    );
    expect(document.querySelector("[data-testid='ci-token-unknown']")).not.toBeNull();
    expect(document.querySelector("[data-testid='ci-token-failed']")).toBeNull();
    expect(document.querySelector("[data-testid='ci-token-pending']")).toBeNull();
    expect(document.querySelector("[data-testid='ci-token-passed']")).toBeNull();
    expect(document.querySelector("[data-testid='ci-token-skipped']")).toBeNull();
  });
});

describe("PullItem repository label", () => {
  it.each([
    ["private", true, 1],
    ["public", false, 0],
    ["unknown", undefined, 0],
  ])("marks a %s repository only when the provider reported it private", (_label, reported, locks) => {
    const pr = mkPR({
      repo: {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "widgets",
        repo_path: "acme/widgets",
        private: reported,
      },
    });
    render(PullItem, {
      props: { pr, selected: false, showRepo: true, repoLabel: "acme/widgets", onclick: () => {} },
      context: new Map<symbol, unknown>([
        [
          STORES_KEY,
          {
            pulls: { togglePRStar: vi.fn(), isTablePartShown: () => true },
            settings: { getWorkspaceSettings: () => ({ show_agent_status_in_lists: false }) },
            activity: { getUseWorkspaceActivityForRecency: () => false },
          },
        ],
        [HOST_STATE_KEY, {}],
      ]),
    });

    expect(screen.queryAllByRole("img", { name: "Private repository" })).toHaveLength(locks);
  });

  it("keeps repo name color tied to repository identity when the display label changes", () => {
    const pr = mkPR({
      repo: {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "widgets",
        repo_path: "acme/widgets",
      },
    });
    render(PullItem, {
      props: {
        pr,
        selected: false,
        showRepo: true,
        repoLabel: "widgets",
        onclick: () => {},
      },
      context: new Map<symbol, unknown>([
        [
          STORES_KEY,
          {
            pulls: { togglePRStar: vi.fn(), isTablePartShown: () => true },
            settings: { getWorkspaceSettings: () => ({ show_agent_status_in_lists: false }) },
            activity: { getUseWorkspaceActivityForRecency: () => false },
          },
        ],
        [HOST_STATE_KEY, {}],
      ]),
    });

    expect(document.querySelector(".meta-left .repo-name")?.getAttribute("style")).toContain(
      hashColor("github|github.com|acme/widgets"),
    );
  });

  it("colors the table repo chip from the same provider-qualified key even when platform_repo_id is present", () => {
    const pr = mkPR({
      repo: {
        provider: "github",
        platform_host: "github.com",
        platform_repo_id: 42,
        owner: "acme",
        name: "widgets",
        repo_path: "acme/widgets",
      },
    });
    render(PullItem, {
      props: {
        pr,
        selected: false,
        showRepo: true,
        repoLabel: "widgets",
        table: true,
        onclick: () => {},
      },
      context: new Map<symbol, unknown>([
        [
          STORES_KEY,
          {
            pulls: { togglePRStar: vi.fn(), isTablePartShown: () => true },
            settings: { getWorkspaceSettings: () => ({ show_agent_status_in_lists: false }) },
            activity: { getUseWorkspaceActivityForRecency: () => false },
          },
        ],
        [HOST_STATE_KEY, {}],
      ]),
    });

    const chipStyle = document.querySelector(".repo-chip.repo-tag")?.getAttribute("style") ?? "";
    expect(chipStyle).toContain("var(--accent-coral, #f34e3f)");
  });
});

describe("PullItem status indicators", () => {
  afterEach(() => {
    cleanup();
  });

  it("shows a workspace indicator when the PR has an attached workspace", () => {
    renderItem(
      mkPR({
        Title: "Cache widget details",
        workspace: { id: "ws-pr-1", status: "ready" },
      }),
    );

    expect(screen.getByLabelText("Workspace attached (ready)")).toBeTruthy();
  });

  it("shows the stack position and size when the PR belongs to a stack", () => {
    renderItem(mkPR({ stack: { stack_id: 1, position: 4, size: 7 } }));

    const indicator = screen.getByLabelText("Stacked: 4/7");
    expect(indicator.textContent?.trim()).toBe("4/7");
    expect(indicator.querySelector("svg")).toBeTruthy();
  });

  it("hides the stack indicator when the PR is not stacked", () => {
    renderItem(mkPR({}));

    expect(screen.queryByLabelText(/^Stacked:/)).toBeNull();
  });

  it("shows an approved indicator when the PR is approved", () => {
    renderItem(
      mkPR({
        Title: "Cache widget details",
        ReviewDecision: "APPROVED",
      }),
    );

    expect(screen.getByLabelText("PR approved")).toBeTruthy();
  });

  it("shows a changes requested indicator when the PR explicitly requests changes", () => {
    renderItem(
      mkPR({
        Title: "Cache widget details",
        ReviewDecision: "CHANGES_REQUESTED",
      }),
    );

    expect(screen.getByLabelText("Changes requested")).toBeTruthy();
  });

  it("hides the review indicator when the PR has no terminal review decision", () => {
    renderItem(
      mkPR({
        Title: "Cache widget details",
        ReviewDecision: "REVIEW_REQUIRED",
      }),
    );

    expect(screen.queryByLabelText("PR approved")).toBeNull();
    expect(screen.queryByLabelText("Changes requested")).toBeNull();
  });

  it("shows the merge queue position while the PR is queued", () => {
    renderItem(
      mkPR({
        merge_queue: {
          position: 2,
          state: "awaiting_checks",
          enqueued_at: "2026-05-01T12:00:00Z",
          observed_at: "2026-05-01T12:01:00Z",
        },
      }),
    );

    const indicator = screen.getByLabelText("In merge queue, position 2");
    expect(indicator.classList.contains("merge-queue-indicator--queued")).toBe(true);
    expect(screen.queryByLabelText(/^Removed from merge queue/)).toBeNull();
  });

  it("shows the humanized removal reason when the merge queue removed the PR", () => {
    renderItem(
      mkPR({
        merge_queue_removal: { removed_at: "2026-05-01T12:00:00Z", reason: "branch_protection_failure" },
      }),
    );

    const indicator = screen.getByLabelText("Removed from merge queue: Branch protection failure");
    expect(indicator.classList.contains("merge-queue-indicator--removed")).toBe(true);
  });

  it("hides the merge queue indicator when the PR has no queue state", () => {
    renderItem(mkPR({}));

    expect(screen.queryByLabelText(/merge queue/)).toBeNull();
  });
});

describe("PullItem compact layout", () => {
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("caps label pills at two plus an overflow count on the title line", () => {
    renderItem(
      mkPR({
        labels: [
          { name: "bug", color: "d73a4a" },
          { name: "sync", color: "0075ca" },
          { name: "docs", color: "008672" },
        ],
      }),
    );

    expect(document.querySelectorAll(".title .kit-color-label")).toHaveLength(2);
    expect(screen.getByText("+1")).toBeTruthy();
    expect(document.querySelector(".label-dots")).toBeNull();
  });

  it("keeps title text, top-right number, and plain author in the two-line structure", () => {
    renderItem(mkPR({ Title: "Cache widget details", Author: "alice", Number: 7 }));

    expect(document.querySelector(".title .title-text")?.textContent).toBe("Cache widget details");
    expect(document.querySelector(".title .item-number")?.textContent).toBe("#7");
    expect(document.querySelector(".meta-left .meta-text")?.textContent).toBe("alice");
  });

  it("shows the full title after sustained row hover when the title is truncated", async () => {
    vi.useFakeTimers();
    try {
      renderItem(
        mkPR({
          Title: "A pull request title too long for the sidebar",
          HeadBranch: "feature/full-sidebar-popover-details",
        }),
      );
      const row = screen.getByRole("button", { name: /A pull request title too long for the sidebar/i });
      setElementWidths(row.querySelector(".title-text")!, { scrollWidth: 320, clientWidth: 160 });

      await fireEvent.mouseEnter(row);
      await vi.advanceTimersByTimeAsync(249);
      expect(screen.queryByRole("tooltip")).toBeNull();

      await vi.advanceTimersByTimeAsync(1);
      const tooltip = screen.getByRole("tooltip");
      expect(Array.from(tooltip.children, (line) => line.textContent)).toEqual([
        "A pull request title too long for the sidebar",
        "o/n",
        "feature/full-sidebar-popover-details",
      ]);
      expect(row.contains(tooltip)).toBe(false);

      await fireEvent.mouseLeave(row);
      expect(screen.queryByRole("tooltip")).toBeNull();
      await vi.advanceTimersByTimeAsync(1000);
    } finally {
      vi.useRealTimers();
    }
  });

  it("opens the next row's popover at once within 300ms of leaving an open one, and waits again after that", async () => {
    vi.useFakeTimers();
    try {
      renderItem(mkPR({ Number: 1, Title: "First pull request title too long for the sidebar" }));
      renderItem(mkPR({ Number: 2, Title: "Second pull request title too long for the sidebar" }));
      const first = screen.getByRole("button", { name: /First pull request title/i });
      const second = screen.getByRole("button", { name: /Second pull request title/i });
      for (const row of [first, second]) {
        setElementWidths(row.querySelector(".title-text")!, { scrollWidth: 320, clientWidth: 160 });
      }

      await fireEvent.mouseEnter(first);
      await vi.advanceTimersByTimeAsync(250);
      expect(screen.getByRole("tooltip").firstElementChild?.textContent).toBe(
        "First pull request title too long for the sidebar",
      );

      await fireEvent.mouseLeave(first);
      await fireEvent.mouseEnter(second);
      expect(screen.getByRole("tooltip").firstElementChild?.textContent).toBe(
        "Second pull request title too long for the sidebar",
      );

      // A gap just inside the 300ms handoff window keeps the next card instant.
      await fireEvent.mouseLeave(second);
      await vi.advanceTimersByTimeAsync(299);
      await fireEvent.mouseEnter(first);
      expect(screen.getByRole("tooltip").firstElementChild?.textContent).toBe(
        "First pull request title too long for the sidebar",
      );

      // At the end of the window the next hover waits again.
      await fireEvent.mouseLeave(first);
      await vi.advanceTimersByTimeAsync(300);
      await fireEvent.mouseEnter(second);
      expect(screen.queryByRole("tooltip")).toBeNull();
      await vi.advanceTimersByTimeAsync(249);
      expect(screen.queryByRole("tooltip")).toBeNull();
      await vi.advanceTimersByTimeAsync(1);
      expect(screen.getByRole("tooltip")).toBeTruthy();

      // After a long rest off the rows, the next hover waits again too.
      await fireEvent.mouseLeave(second);
      await vi.advanceTimersByTimeAsync(1000);
      await fireEvent.mouseEnter(first);
      expect(screen.queryByRole("tooltip")).toBeNull();
      await vi.advanceTimersByTimeAsync(250);
      expect(screen.getByRole("tooltip")).toBeTruthy();
      await fireEvent.mouseLeave(first);
      await vi.advanceTimersByTimeAsync(1000);
    } finally {
      vi.useRealTimers();
    }
  });

  it.each([249, 250])("dismisses a hover after %i ms when navigating without mouseleave", async (elapsed) => {
    vi.useFakeTimers();
    try {
      navigate("/pulls/github/o/n/1");
      renderItem(mkPR({ Number: 1, Title: "Truncated title" }));
      const row = screen.getByRole("button", { name: /Truncated title/ });
      setElementWidths(row.querySelector(".title-text")!, { scrollWidth: 320, clientWidth: 160 });

      await fireEvent.mouseEnter(row);
      await vi.advanceTimersByTimeAsync(elapsed);
      expect(Boolean(screen.queryByRole("tooltip"))).toBe(elapsed === 250);

      navigate("/pulls/github/o/n/2");
      await vi.advanceTimersByTimeAsync(600);
      expect(screen.queryByRole("tooltip")).toBeNull();
      expect(row.hasAttribute("aria-describedby")).toBe(false);
    } finally {
      vi.useRealTimers();
    }
  });

  it("shows no hover popover when the title fits the row", async () => {
    vi.useFakeTimers();
    try {
      renderItem(mkPR({ Title: "Short title" }));
      const row = screen.getByRole("button", { name: /Short title/i });
      setElementWidths(row.querySelector(".title-text")!, { scrollWidth: 160, clientWidth: 160 });

      await fireEvent.mouseEnter(row);
      await vi.advanceTimersByTimeAsync(1000);
      expect(screen.queryByRole("tooltip")).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });
});

describe("PullItem table row", () => {
  afterEach(() => cleanup());

  it("identifies an open draft", () => {
    renderItem(mkPR({ IsDraft: true }), false, true);
    expect(screen.getByText("Draft")).toBeTruthy();
  });

  it("does not mark a ready PR as a draft", () => {
    renderItem(mkPR({ IsDraft: false }), false, true);
    expect(screen.queryByText("Draft")).toBeNull();
  });

  it.each(["merged", "closed"])("preserves the %s state when the draft flag is set", (state) => {
    renderItem(mkPR({ State: state, IsDraft: true }), false, true);
    expect(screen.getByText(state === "merged" ? "Merged" : "Closed")).toBeTruthy();
    expect(screen.queryByText("Draft")).toBeNull();
  });

  it("shows a merge that is still pending", () => {
    const pr = mkPR({
      repo: {
        provider: "github",
        platform_host: "github.com",
        platform_repo_id: 42,
        owner: "o",
        name: "n",
        repo_path: "o/n",
      },
    });
    const key = pullMergeKey(
      { provider: "github", platformHost: "github.com", repositoryKey: repositoryKeyFromWire(pr.repo) },
      pr.Number,
    )!;
    startPullMerge(key);
    try {
      renderItem(pr, false, true);
      expect(screen.getByText("Merging")).toBeTruthy();
    } finally {
      finishPullMerge(key);
    }
  });
});
