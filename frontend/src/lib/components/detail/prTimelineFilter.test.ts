import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { PREvent } from "../../api/types.js";
import DetailActivityViewMenu from "./DetailActivityViewMenu.svelte";
import {
  activePRTimelineFilterCount,
  DEFAULT_PR_TIMELINE_FILTER,
  filterPREvents,
  loadPRTimelineFilter,
  savePRTimelineFilter,
  timelineEventBucket,
} from "./prTimelineFilter.js";

function event(overrides: Partial<PREvent>): PREvent {
  return {
    ID: 1,
    MergeRequestID: 1,
    PlatformID: null,
    EventType: "issue_comment",
    Author: "alice",
    Summary: "",
    Body: "body",
    MetadataJSON: "",
    CreatedAt: "2024-06-01T12:00:00Z",
    DedupeKey: "event-1",
    ThreadID: null,
    Resolvable: false,
    Resolved: false,
    ...overrides,
  } as PREvent;
}

describe("prTimelineFilter", () => {
  beforeEach(() => {
    localStorage.clear();
  });

  it("defaults to showing every bucket and bot activity", () => {
    expect(loadPRTimelineFilter()).toEqual(DEFAULT_PR_TIMELINE_FILTER);
  });

  it("persists valid filter state to localStorage", () => {
    savePRTimelineFilter({
      showMessages: false,
      showReplies: true,
      showCommitDetails: true,
      showEvents: true,
      showForcePushes: false,
      hideBots: true,
    });

    expect(loadPRTimelineFilter()).toEqual({
      showMessages: false,
      showReplies: true,
      showCommitDetails: true,
      showEvents: true,
      showForcePushes: false,
      hideBots: true,
    });
  });

  it("returns defaults for corrupt persisted JSON", () => {
    localStorage.setItem("kenn-forge-pr-timeline-filter", "{");

    expect(loadPRTimelineFilter()).toEqual(DEFAULT_PR_TIMELINE_FILTER);
  });

  it("uses all defaults when a persisted field has an invalid type", () => {
    localStorage.setItem(
      "kenn-forge-pr-timeline-filter",
      JSON.stringify({
        showMessages: "false",
        showReplies: false,
        showCommitDetails: false,
        showEvents: 0,
        showForcePushes: true,
        hideBots: "true",
      }),
    );

    expect(loadPRTimelineFilter()).toEqual(DEFAULT_PR_TIMELINE_FILTER);
  });

  it("preserves older filters with missing fields", () => {
    localStorage.setItem("kenn-forge-pr-timeline-filter", JSON.stringify({ showMessages: false }));
    expect(loadPRTimelineFilter()).toEqual({ ...DEFAULT_PR_TIMELINE_FILTER, showMessages: false });
  });

  it("returns defaults when persisted JSON is not an object", () => {
    localStorage.setItem("kenn-forge-pr-timeline-filter", JSON.stringify([]));
    expect(loadPRTimelineFilter()).toEqual(DEFAULT_PR_TIMELINE_FILTER);

    localStorage.setItem("kenn-forge-pr-timeline-filter", JSON.stringify("filter"));
    expect(loadPRTimelineFilter()).toEqual(DEFAULT_PR_TIMELINE_FILTER);
  });

  it("returns defaults when localStorage reads throw", () => {
    const getItem = vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new Error("storage unavailable");
    });

    try {
      expect(loadPRTimelineFilter()).toEqual(DEFAULT_PR_TIMELINE_FILTER);
    } finally {
      getItem.mockRestore();
    }
  });

  it("does not throw when localStorage writes throw", () => {
    const setItem = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("storage full");
    });

    try {
      expect(() => savePRTimelineFilter(DEFAULT_PR_TIMELINE_FILTER)).not.toThrow();
    } finally {
      setItem.mockRestore();
    }
  });

  it("classifies event buckets", () => {
    expect(timelineEventBucket(event({ EventType: "issue_comment" }))).toBe("messages");
    expect(timelineEventBucket(event({ EventType: "review" }))).toBe("messages");
    expect(timelineEventBucket(event({ EventType: "commit" }))).toBe("commitDetails");
    expect(timelineEventBucket(event({ EventType: "force_push" }))).toBe("forcePushes");
    expect(timelineEventBucket(event({ EventType: "comment_deleted" }))).toBe("events");
    expect(timelineEventBucket(event({ EventType: "cross_referenced" }))).toBe("events");
    expect(timelineEventBucket(event({ EventType: "renamed_title" }))).toBe("events");
    expect(timelineEventBucket(event({ EventType: "base_ref_changed" }))).toBe("events");
    expect(timelineEventBucket(event({ EventType: "assigned" }))).toBe("events");
    expect(timelineEventBucket(event({ EventType: "unassigned" }))).toBe("events");
  });

  it("keeps commit title rows when commit details are disabled", () => {
    const events = [
      event({ ID: 1, EventType: "commit", Author: "alice" }),
      event({ ID: 2, EventType: "issue_comment", Author: "alice" }),
    ];

    expect(
      filterPREvents(events, {
        showMessages: true,
        showReplies: true,
        showCommitDetails: false,
        showEvents: true,
        showForcePushes: true,
        hideBots: false,
      }).map((item) => item.ID),
    ).toEqual([1, 2]);
  });

  it("keeps Bitbucket names ending in bot", () => {
    const events = [event({ EventType: "issue_comment", Author: "Jane Talbot" })];
    expect(
      filterPREvents(events, { ...DEFAULT_PR_TIMELINE_FILTER, hideBots: true }, "bitbucket", "bitbucket.org"),
    ).toEqual(events);
  });

  it("hides Bitbucket Data Center bot comments", () => {
    const events = [event({ EventType: "issue_comment", Author: "build-bot" })];
    expect(
      filterPREvents(events, { ...DEFAULT_PR_TIMELINE_FILTER, hideBots: true }, "bitbucket", "code.example.com"),
    ).toEqual([]);
  });

  it("filters by disabled buckets and bots", () => {
    const events = [
      event({ ID: 1, EventType: "issue_comment", Author: "alice" }),
      event({ ID: 2, EventType: "review", Author: "renovate[bot]" }),
      event({ ID: 3, EventType: "commit", Author: "alice" }),
      event({ ID: 4, EventType: "force_push", Author: "alice" }),
      event({ ID: 5, EventType: "base_ref_changed", Author: "alice" }),
      event({ ID: 6, EventType: "assigned", Author: "alice" }),
    ];

    expect(
      filterPREvents(
        events,
        {
          showMessages: true,
          showReplies: true,
          showCommitDetails: false,
          showEvents: true,
          showForcePushes: false,
          hideBots: true,
        },
        "github",
      ).map((item) => item.ID),
    ).toEqual([1, 3, 5, 6]);
  });

  it("keeps human usernames ending in bot and hides GitLab resource access-token bots", () => {
    const githubEvents = [
      event({ ID: 1, Author: "Talbot" }),
      event({ ID: 2, Author: "renovate[bot]" }),
      event({ ID: 3, Author: "build-bot" }),
    ];
    expect(
      filterPREvents(githubEvents, { ...DEFAULT_PR_TIMELINE_FILTER, hideBots: true }, "github").map((item) => item.ID),
    ).toEqual([1]);
    expect(
      filterPREvents(githubEvents, { ...DEFAULT_PR_TIMELINE_FILTER, hideBots: true }, "gh").map((item) => item.ID),
    ).toEqual([1]);

    const gitlabEvents = [
      event({ ID: 1, Author: "Talbot" }),
      event({ ID: 2, Author: "project_123_bot_4ffca233d8298ea1" }),
      event({ ID: 3, Author: "group_9_bot_abc123" }),
      event({ ID: 4, Author: "ci-bot" }),
    ];
    expect(
      filterPREvents(gitlabEvents, { ...DEFAULT_PR_TIMELINE_FILTER, hideBots: true }, "gitlab").map((item) => item.ID),
    ).toEqual([1]);
    expect(
      filterPREvents(gitlabEvents, { ...DEFAULT_PR_TIMELINE_FILTER, hideBots: true }, "gl").map((item) => item.ID),
    ).toEqual([1]);
  });

  it("filters threaded replies while keeping the root comment", () => {
    const events = [
      event({
        ID: 3,
        EventType: "issue_comment",
        Body: "new reply",
        ThreadID: "disc-1",
      }),
      event({
        ID: 2,
        EventType: "issue_comment",
        Body: "old reply",
        ThreadID: "disc-1",
      }),
      event({
        ID: 1,
        EventType: "issue_comment",
        Body: "root",
        ThreadID: "disc-1",
      }),
      event({
        ID: 4,
        EventType: "issue_comment",
        Body: "standalone",
      }),
    ];

    expect(
      filterPREvents(events, {
        showMessages: true,
        showReplies: false,
        showCommitDetails: true,
        showEvents: true,
        showForcePushes: true,
        hideBots: false,
      }).map((item) => item.ID),
    ).toEqual([1, 4]);
  });

  it("filters review-thread replies using the neutral thread id", () => {
    const events = [
      event({
        ID: 2,
        EventType: "review_comment",
        Body: "reply",
        CreatedAt: "2024-06-01T12:01:00Z",
        diff_thread: { id: "review-thread-1" },
      } as Partial<PREvent>),
      event({
        ID: 1,
        EventType: "review_comment",
        Body: "root",
        CreatedAt: "2024-06-01T12:00:00Z",
        diff_thread: { id: "review-thread-1" },
      } as Partial<PREvent>),
    ];

    expect(
      filterPREvents(events, {
        showMessages: true,
        showReplies: false,
        showCommitDetails: true,
        showEvents: true,
        showForcePushes: true,
        hideBots: false,
      }).map((item) => item.ID),
    ).toEqual([1]);
  });

  it("counts active timeline filters", () => {
    expect(activePRTimelineFilterCount(DEFAULT_PR_TIMELINE_FILTER)).toBe(0);
    expect(
      activePRTimelineFilterCount({
        showMessages: false,
        showReplies: false,
        showCommitDetails: true,
        showEvents: false,
        showForcePushes: true,
        hideBots: true,
      }),
    ).toBe(4);
  });
});

describe("DetailActivityViewMenu", () => {
  afterEach(() => {
    cleanup();
  });

  it("shows layout options in the shared View dropdown", async () => {
    const onViewChange = vi.fn();
    render(DetailActivityViewMenu, {
      props: {
        viewMode: "normal",
        onViewChange,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: /view/i }));

    expect(screen.getByRole("button", { name: /normal/i })).toBeTruthy();
    expect(screen.getByRole("button", { name: /compact/i })).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: /compact/i }));
    expect(onViewChange).toHaveBeenCalledWith("compact");
    expect(document.querySelector(".kit-filter-dropdown__panel")).toBeNull();
  });

  it("adds PR filter controls when filter state is provided", async () => {
    const onFilterChange = vi.fn();
    render(DetailActivityViewMenu, {
      props: {
        viewMode: "normal",
        onViewChange: vi.fn(),
        filter: DEFAULT_PR_TIMELINE_FILTER,
        onFilterChange,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: /view/i }));
    await fireEvent.click(screen.getByRole("button", { name: /messages/i }));

    expect(onFilterChange).toHaveBeenCalledWith({
      ...DEFAULT_PR_TIMELINE_FILTER,
      showMessages: false,
    });
    expect(document.querySelector(".kit-filter-dropdown__panel")).toBeTruthy();
  });

  it("shows active PR filter count and reset without counting layout mode", async () => {
    const onFilterChange = vi.fn();
    render(DetailActivityViewMenu, {
      props: {
        viewMode: "compact",
        onViewChange: vi.fn(),
        filter: {
          ...DEFAULT_PR_TIMELINE_FILTER,
          showCommitDetails: false,
          hideBots: true,
        },
        onFilterChange,
      },
    });

    expect(screen.getByText("2")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: /view/i }));
    await fireEvent.click(screen.getByRole("button", { name: /show all/i }));

    expect(onFilterChange).toHaveBeenCalledWith(DEFAULT_PR_TIMELINE_FILTER);
  });

  it("omits PR-only filters for issue detail usage", async () => {
    render(DetailActivityViewMenu, {
      props: {
        viewMode: "normal",
        onViewChange: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: /view/i }));

    expect(screen.getByRole("button", { name: /normal/i })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /messages/i })).toBeNull();
    expect(screen.queryByRole("button", { name: /hide bot activity/i })).toBeNull();
  });

  it("offers timeline filter labels when used by PR detail", async () => {
    render(DetailActivityViewMenu, {
      props: {
        viewMode: "normal",
        onViewChange: vi.fn(),
        filter: DEFAULT_PR_TIMELINE_FILTER,
        onFilterChange: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: /view/i }));

    expect(screen.getByRole("button", { name: /messages/i })).toBeTruthy();
    expect(screen.getByRole("button", { name: /replies/i })).toBeTruthy();
    expect(screen.getByRole("button", { name: /commit details/i })).toBeTruthy();
    expect(screen.getByRole("button", { name: /events/i })).toBeTruthy();
    expect(screen.getByRole("button", { name: /force pushes/i })).toBeTruthy();
    expect(screen.getByRole("button", { name: /hide bot activity/i })).toBeTruthy();
  });

  it("toggles strict date order on from a single order row", async () => {
    const onOrderChange = vi.fn();
    render(DetailActivityViewMenu, {
      props: {
        viewMode: "normal",
        onViewChange: vi.fn(),
        filter: DEFAULT_PR_TIMELINE_FILTER,
        onFilterChange: vi.fn(),
        timelineOrder: "grouped",
        onOrderChange,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: /view/i }));
    await fireEvent.click(screen.getByRole("button", { name: /strict date order/i }));

    expect(onOrderChange).toHaveBeenCalledWith("chronological");
    expect(document.querySelector(".kit-filter-dropdown__panel")).toBeTruthy();
  });

  it("toggles strict date order back off from the same row", async () => {
    const onOrderChange = vi.fn();
    render(DetailActivityViewMenu, {
      props: {
        viewMode: "normal",
        onViewChange: vi.fn(),
        filter: DEFAULT_PR_TIMELINE_FILTER,
        onFilterChange: vi.fn(),
        timelineOrder: "chronological",
        onOrderChange,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: /view/i }));

    const orderButtons = screen.getAllByRole("button", { name: /strict date order/i });
    expect(orderButtons.length).toBe(1);
    await fireEvent.click(orderButtons[0]!);

    expect(onOrderChange).toHaveBeenCalledWith("grouped");
  });

  it("omits the timeline order toggle when order state is not provided", async () => {
    render(DetailActivityViewMenu, {
      props: {
        viewMode: "normal",
        onViewChange: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: /view/i }));

    expect(screen.queryByRole("button", { name: /strict date order/i })).toBeNull();
  });
});
