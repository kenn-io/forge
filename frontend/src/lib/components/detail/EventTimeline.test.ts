import type { ApplySuggestionRequest } from "../../utils/markdown-suggestions.js";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { Effect } from "effect";
import { compile } from "svelte/compiler";
import type { ComponentProps } from "svelte";
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, onTestFinished, vi } from "vite-plus/test";
import { makeAppRuntime, type OwnedAppRuntime } from "../../app/runtime.js";
import componentSource from "./EventTimeline.svelte?raw";
import EventTimeline from "./EventTimeline.svelte";
import EventTimelineTestHarness from "./EventTimelineTestHarness.svelte";
import { STORES_KEY } from "../../context.js";
import { copyToClipboard } from "@kenn-io/kit-ui";
import type { DiffResult, IssueEvent, PREvent } from "../../api/types.js";
import type { DiffStore } from "../../stores/diff.svelte.js";
import { createDiffStore } from "../../stores/diff.svelte.js";
import { makeTestAppRuntime } from "../../testing/effect-layers.js";
import { makeGeneratedClient } from "../../testing/generated-client.js";
import { GeneratedProblemResponse } from "../../api/runtime.js";
import { getStackDepth, resetModalStack } from "../../stores/keyboard/modal-stack.svelte.js";
import type { MutationCallbacks } from "../../stores/ordered-mutations.js";
import type { CommentReactionContent } from "./comment-reactions.js";

vi.mock("@kenn-io/kit-ui", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@kenn-io/kit-ui")>()),
  copyToClipboard: vi.fn(() => Promise.resolve(true)),
}));

const compiledCss = compile(componentSource, { filename: "EventTimeline.svelte" }).css?.code ?? "";

type GlobalWithResizeObserver = { ResizeObserver?: unknown };
type GlobalWithCSSStyleSheet = {
  CSSStyleSheet?: {
    prototype: CSSStyleSheet & { replaceSync?: (text: string) => void };
  };
};
let originalResizeObserver: unknown;
let originalResizeObserverExisted = false;
let originalReplaceSync: ((text: string) => void) | undefined;
let runtime: OwnedAppRuntime;

type EventTimelineTestProps = ComponentProps<typeof EventTimeline> & { filterScope?: string };
type DeleteComment = (
  event: PREvent | IssueEvent,
  callbacks: {
    readonly onSuccess: () => void;
    readonly onFailure: (message: string) => void;
    readonly onSettled: () => void;
  },
) => void;
type ReactToComment = (
  event: PREvent | IssueEvent,
  content: CommentReactionContent,
  callbacks: MutationCallbacks,
) => void;

function renderTimeline(options: { props: EventTimelineTestProps; context?: Map<symbol, unknown> }) {
  let timelineProps = options.props;
  const rendered = render(EventTimelineTestHarness, {
    props: { runtime, timelineProps, context: options.context },
  });
  return {
    ...rendered,
    rerender: (next: EventTimelineTestProps) => {
      timelineProps = next;
      return rendered.rerender({ runtime, timelineProps, context: options.context });
    },
  };
}

beforeAll(() => {
  originalResizeObserverExisted = "ResizeObserver" in globalThis;
  originalResizeObserver = (globalThis as GlobalWithResizeObserver).ResizeObserver;
  class ResizeObserverStub {
    observe(): void {}
    unobserve(): void {}
    disconnect(): void {}
  }
  (globalThis as GlobalWithResizeObserver).ResizeObserver = ResizeObserverStub;

  const styleSheetPrototype = (globalThis as GlobalWithCSSStyleSheet).CSSStyleSheet?.prototype;
  originalReplaceSync = styleSheetPrototype?.replaceSync;
  if (styleSheetPrototype) {
    styleSheetPrototype.replaceSync ??= function replaceSync(): void {};
  }
});

afterAll(() => {
  if (originalResizeObserverExisted) {
    (globalThis as GlobalWithResizeObserver).ResizeObserver = originalResizeObserver;
  } else {
    delete (globalThis as GlobalWithResizeObserver).ResizeObserver;
  }
  const styleSheetPrototype = (globalThis as GlobalWithCSSStyleSheet).CSSStyleSheet?.prototype;
  if (styleSheetPrototype) {
    if (originalReplaceSync) {
      styleSheetPrototype.replaceSync = originalReplaceSync;
    } else {
      Reflect.deleteProperty(styleSheetPrototype, "replaceSync");
    }
  }
});

afterEach(() => {
  vi.mocked(copyToClipboard).mockClear();
  resetModalStack();
});

type SuggestionApplyResult = boolean | { readonly ok: boolean; readonly error?: string | undefined };
type SuggestionApplyCallbacks = {
  readonly onResult: (result: SuggestionApplyResult) => void;
  readonly onSettled: () => void;
};

function suggestionResult(result: SuggestionApplyResult) {
  return vi.fn((_input: ApplySuggestionRequest, callbacks: SuggestionApplyCallbacks) => {
    callbacks.onResult(result);
    callbacks.onSettled();
  });
}

function makeEvent(overrides: Partial<PREvent> = {}): PREvent {
  return {
    ID: 1,
    MergeRequestID: 42,
    PlatformID: null,
    EventType: "force_push",
    Author: "alice",
    Body: "",
    Summary: "aaaaaaa -> bbbbbbb",
    MetadataJSON: JSON.stringify({
      before_sha: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
      after_sha: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
    }),
    DedupeKey: "force-push-1",
    CreatedAt: "2024-06-01T12:00:00Z",
    ThreadID: null,
    Resolvable: false,
    Resolved: false,
    ...overrides,
  } as PREvent;
}

function makeReviewThreadEvent(overrides: Partial<PREvent> = {}): PREvent {
  return makeEvent({
    EventType: "review_comment",
    Body: "Please keep this setup explicit.",
    Summary: "",
    diff_thread: {
      id: "thread-1",
      path: "src/review.ts",
      side: "right",
      start_side: "right",
      start_line: 10,
      line: 11,
      new_line: 11,
      line_type: "add",
      body: "Please keep this setup explicit.",
      author_login: "alice",
      resolved: false,
      can_resolve: true,
      created_at: "2024-06-01T12:00:00Z",
      updated_at: "2024-06-01T12:00:00Z",
    },
    ...overrides,
  } as Partial<PREvent>);
}

function makeDiffStore(overrides: Partial<DiffStore> = {}): DiffStore {
  const diff: DiffResult = {
    stale: false,
    whitespace_only_count: 0,
    files: [
      {
        path: "src/review.ts",
        old_path: "src/review.ts",
        status: "modified",
        is_binary: false,
        is_whitespace_only: false,
        is_generated: false,
        patch: "",
        additions: 2,
        deletions: 0,
        hunks: [
          {
            old_start: 9,
            old_count: 1,
            new_start: 9,
            new_count: 3,
            lines: [
              {
                type: "context",
                old_num: 9,
                new_num: 9,
                content: "const client = setup();",
              },
              {
                type: "add",
                new_num: 10,
                content: "client.enableReviews();",
              },
              {
                type: "add",
                new_num: 11,
                content: "client.publishThreads();",
              },
              {
                type: "context",
                old_num: 10,
                new_num: 12,
                content: "return client;",
              },
            ],
          },
        ],
      },
    ],
  };

  return {
    getDiff: () => diff,
    isDiffLoading: () => false,
    getCurrentPR: () => ({ owner: "acme", name: "widget", number: 7 }),
    getTabWidth: () => 4,
    loadDiff: vi.fn(),
    requestScrollToLine: vi.fn(),
    ...overrides,
  } as unknown as DiffStore;
}

function findCompiledStyleRule(selector: string, exclude: string[] = []): CSSStyleDeclaration {
  const style = document.createElement("style");
  style.textContent = compiledCss;
  document.head.appendChild(style);
  const selectorParts = selector.split(/\s+/).filter(Boolean);

  for (const rule of Array.from(style.sheet?.cssRules ?? [])) {
    if (!("selectorText" in rule) || !("style" in rule)) continue;
    const selectorText = String(rule.selectorText);
    if (
      selectorParts.every((part) => selectorText.includes(part)) &&
      exclude.every((part) => !selectorText.includes(part))
    ) {
      return rule.style as CSSStyleDeclaration;
    }
  }
  throw new Error(`Could not find compiled style rule for ${selector}`);
}

async function expectPierreTimelineText(pattern: RegExp): Promise<void> {
  await waitFor(() => {
    const host = document.querySelector(".thread-code .kit-pierre-diff__container");
    expect(host?.shadowRoot?.textContent).toMatch(pattern);
  });
}

async function expectSuggestionPierreText(pattern: RegExp): Promise<void> {
  await waitFor(() => {
    const host = document.querySelector(".review-suggestion .kit-pierre-diff__container");
    expect(host?.shadowRoot?.textContent).toMatch(pattern);
  });
}

describe("EventTimeline", () => {
  beforeEach(() => {
    runtime = makeAppRuntime();
  });

  afterEach(async () => {
    cleanup();
    vi.restoreAllMocks();
    vi.useRealTimers();
    await Effect.runPromise(runtime.disposeEffect);
  });

  it("does not restart a failed review context read when loading settles", async () => {
    await Effect.runPromise(runtime.disposeEffect);
    const failure = new GeneratedProblemResponse(
      { code: "internalError", status: 404, title: "Not Found", detail: "Pull request diff unavailable" },
      new Response(null, { status: 404 }),
    );
    const getPullDiff = vi.fn(async () => {
      throw failure;
    });
    runtime = makeTestAppRuntime(
      makeGeneratedClient({
        PullRequestsService: {
          getPullDiff,
          getPullFiles: async () => ({ files: [], stale: false, whitespace_only_count: 0 }),
        },
      }),
    );
    const diff = createDiffStore({ runtime });
    const originalLoad = diff.loadDiff;
    const loadDiff = vi.spyOn(diff, "loadDiff");
    // Stop a regression after its first repeated command rather than letting
    // its reactive loop starve the test runner.
    loadDiff.mockImplementationOnce(originalLoad).mockImplementation(() => {});
    const props = {
      events: [makeReviewThreadEvent()],
      provider: "github",
      repoOwner: "acme",
      repoName: "widget",
      repoPath: "acme/widget",
      number: 7,
      currentHeadSHA: "abc123",
    };
    const view = renderTimeline({
      props,
      context: new Map([[STORES_KEY, { diff }]]),
    });
    await waitFor(() => expect(getPullDiff).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(diff.isDiffLoading()).toBe(false));
    expect(loadDiff).toHaveBeenCalledTimes(1);
    expect(screen.getByText("Please keep this setup explicit.")).toBeTruthy();

    // A new head and another PR must still be able to load context.
    loadDiff.mockImplementationOnce(originalLoad);
    await view.rerender({ ...props, currentHeadSHA: "def456" });
    await waitFor(() => expect(getPullDiff).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(diff.isDiffLoading()).toBe(false));
    expect(loadDiff).toHaveBeenCalledTimes(2);

    loadDiff.mockImplementationOnce(originalLoad);
    await view.rerender({ ...props, number: 8, currentHeadSHA: "def456" });
    await waitFor(() => expect(getPullDiff).toHaveBeenCalledTimes(3));
    await waitFor(() => expect(diff.isDiffLoading()).toBe(false));
    expect(loadDiff).toHaveBeenCalledTimes(3);
  });

  it.each(["clear", "replace"])("reloads review context after another pane %ss the shared diff", async (action) => {
    await Effect.runPromise(runtime.disposeEffect);
    const getPullDiff = vi.fn(async () => makeDiffStore().getDiff()!);
    runtime = makeTestAppRuntime(
      makeGeneratedClient({
        PullRequestsService: {
          getPullDiff,
          getPullFiles: async () => ({ files: [], stale: false, whitespace_only_count: 0 }),
        },
      }),
    );
    const diff = createDiffStore({ runtime });
    renderTimeline({
      props: {
        events: [makeReviewThreadEvent()],
        provider: "github",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        currentHeadSHA: "abc123",
      },
      context: new Map([[STORES_KEY, { diff }]]),
    });
    await waitFor(() => expect(diff.getDiff()).not.toBeNull());
    await waitFor(() => expect(diff.isDiffLoading()).toBe(false));

    if (action === "clear") {
      diff.clearDiff();
    } else {
      diff.loadDiff("acme", "widget", 8, {
        provider: "github",
        owner: "acme",
        name: "widget",
        repoPath: "acme/widget",
      });
    }

    await waitFor(() => expect(getPullDiff).toHaveBeenCalledTimes(action === "clear" ? 2 : 3));
    await waitFor(() => expect(diff.isDiffLoading()).toBe(false));
    expect(diff.getCurrentPR()?.number).toBe(7);
    expect(diff.getDiff()).not.toBeNull();
  });

  it("renders the configured initial entry limit and progressively loads the remainder", async () => {
    const events = Array.from({ length: 51 }, (_, index) =>
      makeEvent({
        ID: index + 1,
        EventType: "assigned",
        Summary: `assigned-${index + 1}`,
        DedupeKey: `assigned-${index + 1}`,
        CreatedAt: `2024-06-01T12:${String(index).padStart(2, "0")}:00Z`,
      }),
    );
    renderTimeline({
      props: { events, initialEntryLimit: 50, itemIdentity: "github:acme/widget#42" },
    });

    const mounted = () => document.querySelectorAll(".event-timeline .kit-timeline-item").length;
    expect(mounted()).toBe(10);
    const loadButton = screen.getByRole("button", { name: "Show 1 more" });
    await waitFor(() => expect(mounted()).toBe(50));

    await fireEvent.click(loadButton);

    await waitFor(() => {
      expect(document.querySelectorAll(".event-timeline .kit-timeline-item")).toHaveLength(51);
    });
    expect(screen.queryByRole("button", { name: /Show \d+ more/ })).toBeNull();
  });

  it("keeps the full timeline expanded when the same item receives another event", async () => {
    const events = Array.from({ length: 51 }, (_, index) =>
      makeEvent({
        ID: index + 1,
        EventType: "assigned",
        Summary: `assigned-${index + 1}`,
        DedupeKey: `assigned-${index + 1}`,
        CreatedAt: `2024-06-01T12:${String(index).padStart(2, "0")}:00Z`,
      }),
    );
    const timeline = renderTimeline({
      props: { events, initialEntryLimit: 50, itemIdentity: "github:acme/widget#42" },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Show 1 more" }));
    await waitFor(() => {
      expect(document.querySelectorAll(".event-timeline .kit-timeline-item")).toHaveLength(51);
    });

    const updatedEvents = [
      ...events,
      makeEvent({
        ID: 52,
        EventType: "assigned",
        Summary: "assigned-52",
        DedupeKey: "assigned-52",
        CreatedAt: "2024-06-01T12:52:00Z",
      }),
    ];
    await timeline.rerender({
      events: updatedEvents,
      initialEntryLimit: 50,
      itemIdentity: "github:acme/widget#42",
    });

    await waitFor(() => {
      expect(document.querySelectorAll(".event-timeline .kit-timeline-item")).toHaveLength(52);
    });
    expect(screen.queryByRole("button", { name: /Show \d+ more/ })).toBeNull();
  });

  it("resets full mounting when the active timeline filter scope changes", async () => {
    const messages = Array.from({ length: 51 }, (_, index) =>
      makeEvent({
        ID: index + 1,
        EventType: "issue_comment",
        Summary: `message-${index + 1}`,
        DedupeKey: `message-${index + 1}`,
        CreatedAt: `2024-06-01T12:${String(index).padStart(2, "0")}:00Z`,
      }),
    );
    const timeline = renderTimeline({
      props: {
        events: messages,
        filtered: true,
        filterScope: "messages",
        initialEntryLimit: 50,
        itemIdentity: "github:acme/widget#42",
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Show 1 more" }));
    await waitFor(() => {
      expect(document.querySelectorAll(".event-timeline .kit-timeline-item")).toHaveLength(51);
    });

    const lifecycleEvents = messages.map((event, index) => ({
      ...event,
      ID: event.ID + 100,
      EventType: "assigned",
      Summary: `assigned-${index + 1}`,
      DedupeKey: `assigned-${index + 1}`,
    }));
    await timeline.rerender({
      events: lifecycleEvents,
      filtered: true,
      filterScope: "events",
      initialEntryLimit: 50,
      itemIdentity: "github:acme/widget#42",
    });

    await waitFor(() => {
      expect(document.querySelectorAll(".event-timeline .kit-timeline-item")).toHaveLength(50);
    });
    expect(screen.getByRole("button", { name: "Show 1 more" })).toBeTruthy();
  });

  it("mounts every initial entry at once when the reader returns to a scrolled timeline", () => {
    const events = Array.from({ length: 30 }, (_, index) =>
      makeEvent({ ID: index + 1, EventType: "assigned", DedupeKey: `assigned-${index + 1}` }),
    );
    renderTimeline({ props: { events, mountInStages: false, itemIdentity: "github:acme/widget#42" } });

    expect(document.querySelectorAll(".event-timeline .kit-timeline-item")).toHaveLength(30);
  });

  it("renders force-push label, actor, and SHA transition", () => {
    renderTimeline({
      props: {
        events: [makeEvent()],
      },
    });

    const label = screen.getByText("Force-pushed");
    expect(label).toBeTruthy();
    expect(label.classList.contains("kit-card__eyebrow--tone-danger")).toBe(true);
    expect(label.closest(".kit-timeline-item")?.classList.contains("kit-timeline-item--tone-danger")).toBe(true);
    expect(screen.getByText("alice")).toBeTruthy();
    expect(screen.getByText("aaaaaaa -> bbbbbbb")).toBeTruthy();
  });

  it("renders lifecycle event labels with actor bylines", () => {
    renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 3,
            EventType: "merged",
            Author: "merge-admin",
            Summary: "merged this",
            CreatedAt: "2024-06-01T12:03:00Z",
          }),
          makeEvent({
            ID: 2,
            EventType: "closed",
            Author: "reviewer",
            Summary: "closed this",
            CreatedAt: "2024-06-01T12:02:00Z",
          }),
          makeEvent({
            ID: 1,
            EventType: "reopened",
            Author: "maintainer",
            Summary: "reopened this",
            CreatedAt: "2024-06-01T12:01:00Z",
          }),
          makeEvent({
            ID: 4,
            EventType: "added_to_merge_queue",
            Author: "queuer",
            Summary: "added this to the merge queue",
            CreatedAt: "2024-06-01T12:00:00Z",
          }),
        ],
      },
    });

    expect(screen.getByText("Merged")).toBeTruthy();
    expect(screen.getByText("Closed")).toBeTruthy();
    expect(screen.getByText("Reopened")).toBeTruthy();
    expect(screen.getByText("Added to merge queue")).toBeTruthy();
    const authors = Array.from(document.querySelectorAll(".kit-card__title")).map((element) =>
      element.textContent?.replace(/\s+/g, " ").trim(),
    );
    expect(authors).toContain("by merge-admin");
    expect(authors).toContain("by reviewer");
    expect(authors).toContain("by maintainer");
    expect(authors).toContain("by queuer");
    expect(screen.queryByText("merged this")).toBeNull();
    expect(screen.queryByText("closed this")).toBeNull();
    expect(screen.queryByText("reopened this")).toBeNull();
    expect(screen.queryByText("added this to the merge queue")).toBeNull();
    expect(document.querySelectorAll(".event--compact")).toHaveLength(4);
  });

  it("uses merged status styling for merged lifecycle events", () => {
    renderTimeline({
      props: {
        events: [
          makeEvent({
            EventType: "merged",
            Summary: "merged this",
          }),
        ],
      },
    });

    const label = screen.getByText("Merged");
    expect(label.classList.contains("kit-card__eyebrow--tone-merged")).toBe(true);
    expect(label.closest(".kit-timeline-item")?.classList.contains("kit-timeline-item--tone-merged")).toBe(true);
  });

  it("renders compact activity lifecycle rows with actor bylines", () => {
    const { container } = renderTimeline({
      props: {
        activityViewMode: "compact",
        events: [
          makeEvent({
            ID: 2,
            EventType: "merged",
            Author: "alice",
            Summary: "merged this",
            CreatedAt: "2024-06-01T12:01:00Z",
          }),
          makeEvent({
            ID: 1,
            EventType: "added_to_merge_queue",
            Author: "bob",
            Summary: "added this to the merge queue",
            CreatedAt: "2024-06-01T12:00:00Z",
          }),
        ],
      },
    });

    const rows = Array.from(container.querySelectorAll<HTMLElement>(".event-card--compact-row"));
    const rowTexts = rows.map((row) => row.textContent?.replace(/\s+/g, " ").trim() ?? "");
    expect(rowTexts).toHaveLength(2);
    expect(rowTexts[0]).toContain("Merged by alice");
    expect(rowTexts[0]).not.toContain("merged this");
    expect(rowTexts[1]).toContain("Added to merge queue by bob");
    expect(rowTexts[1]).not.toContain("added this to the merge queue");
    for (const row of rows) {
      expect(row.querySelector(".event-author-prefix")?.textContent).toBe("by");
      expect(row.querySelector(".compact-event-summary")?.textContent?.trim()).toBe("");
    }
  });

  it("collapses duplicate merge lifecycle rows into the single authored transition", () => {
    renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 3,
            EventType: "merged",
            Author: "mariusvniekerk",
            Summary: "merged this",
            CreatedAt: "2024-06-01T12:03:00Z",
            DedupeKey: "timeline-merge-provider",
          }),
          makeEvent({
            ID: 2,
            EventType: "closed",
            Author: "mariusvniekerk",
            Summary: "closed this",
            CreatedAt: "2024-06-01T12:03:00Z",
            DedupeKey: "timeline-close-provider",
          }),
          makeEvent({
            ID: 1,
            EventType: "merged",
            Author: "",
            Summary: "merged this",
            CreatedAt: "2024-06-01T12:03:00Z",
            DedupeKey: "timeline-merge-fallback",
          }),
        ],
      },
    });

    expect(screen.getAllByText("Merged")).toHaveLength(1);
    expect(screen.queryByText("Closed")).toBeNull();
    expect(screen.queryByText("closed this")).toBeNull();
    expect(document.querySelector(".event--compact")?.textContent).toContain("by mariusvniekerk");
    expect(document.querySelectorAll(".event--compact")).toHaveLength(1);
  });

  it("uses the authored close transition when an anonymous merged row is coalesced", () => {
    renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 1,
            EventType: "merged",
            Author: "",
            Summary: "merged this",
            CreatedAt: "2024-06-01T12:03:00Z",
            DedupeKey: "timeline-merge-fallback",
          }),
          makeEvent({
            ID: 2,
            EventType: "closed",
            Author: "merge-admin",
            Summary: "closed this",
            CreatedAt: "2024-06-01T12:03:00Z",
            DedupeKey: "timeline-close-provider",
          }),
        ],
      },
    });

    expect(screen.getAllByText("Merged")).toHaveLength(1);
    expect(screen.queryByText("Closed")).toBeNull();
    expect(document.querySelector(".event--compact")?.textContent).toContain("by merge-admin");
    expect(screen.queryByText("merged this")).toBeNull();
    expect(document.querySelectorAll(".event--compact")).toHaveLength(1);
  });

  it("keeps pre-merge close lifecycle rows when the PR was reopened before merging", () => {
    renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 3,
            EventType: "merged",
            Author: "mariusvniekerk",
            Summary: "merged this",
            CreatedAt: "2024-06-01T12:01:00Z",
          }),
          makeEvent({
            ID: 2,
            EventType: "reopened",
            Author: "mariusvniekerk",
            Summary: "reopened this",
            CreatedAt: "2024-06-01T12:00:45Z",
          }),
          makeEvent({
            ID: 1,
            EventType: "closed",
            Author: "mariusvniekerk",
            Summary: "closed this",
            CreatedAt: "2024-06-01T12:00:30Z",
          }),
        ],
      },
    });

    expect(screen.getByText("Merged")).toBeTruthy();
    expect(screen.getByText("Reopened")).toBeTruthy();
    expect(screen.getByText("Closed")).toBeTruthy();
    const authors = Array.from(document.querySelectorAll(".kit-card__title")).map((element) =>
      element.textContent?.replace(/\s+/g, " ").trim(),
    );
    expect(authors.filter((author) => author === "by mariusvniekerk")).toHaveLength(3);
    expect(screen.queryByText("closed this")).toBeNull();
    expect(document.querySelectorAll(".event--compact")).toHaveLength(3);
  });

  it("keeps the timeline entry card while rendering body content without a nested card surface", () => {
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            Body: "Timeline body text",
            EventType: "issue_comment",
          }),
        ],
      },
    });

    const cards = container.querySelectorAll(".kit-comment-card.kit-card--default");
    const wrapper = cards[0];
    const body = container.querySelector(".event-body");
    const bodyWrap = container.querySelector(".event-body-wrap");
    expect(cards).toHaveLength(1);
    expect(wrapper).toBeInstanceOf(HTMLElement);
    expect(body).toBeInstanceOf(HTMLElement);
    expect(bodyWrap).toBeInstanceOf(HTMLElement);
    expect(wrapper!.classList.contains("kit-comment-card--body-gap-none")).toBe(true);

    expect(wrapper!.contains(bodyWrap)).toBe(true);
    expect(bodyWrap!.contains(body)).toBe(true);
    expect(bodyWrap!.querySelector(".kit-card")).toBeNull();
  });

  it("defaults provider-hidden comments to a collapsed reason notice", async () => {
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            Body: "This comment stays available on demand.",
            EventType: "issue_comment",
            MetadataJSON: JSON.stringify({
              provider_hidden: true,
              provider_hidden_reason: "OFF_TOPIC",
            }),
          }),
        ],
      },
    });

    expect(screen.getByText("Hidden on GitHub: Off-topic")).toBeTruthy();
    expect(screen.queryByText("This comment stays available on demand.")).toBeNull();
    expect(container.querySelector(".provider-hidden-notice svg")).toBeTruthy();

    const toggle = screen.getByRole("button", { name: "Show comment" });
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    await fireEvent.click(toggle);

    expect(screen.getByText("This comment stays available on demand.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Collapse" }).getAttribute("aria-expanded")).toBe("true");
  });

  it("defaults provider-hidden review replies to a collapsed reason notice", async () => {
    renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 2,
            EventType: "review_comment",
            Body: "Hidden inline reply body.",
            ThreadID: "review-thread",
            MetadataJSON: JSON.stringify({
              provider_hidden: true,
              provider_hidden_reason: "ABUSE",
            }),
            CreatedAt: "2024-06-01T12:01:00Z",
          }),
          makeEvent({
            ID: 1,
            EventType: "review_comment",
            Body: "Visible inline root.",
            ThreadID: "review-thread",
            CreatedAt: "2024-06-01T12:00:00Z",
          }),
        ],
      },
    });

    expect(screen.getByText("Hidden on GitHub: Abuse")).toBeTruthy();
    expect(screen.queryByText("Hidden inline reply body.")).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "Show comment" }));

    expect(screen.getByText("Hidden inline reply body.")).toBeTruthy();
  });

  it("does not preview provider-hidden comment text in compact rows", async () => {
    const { container } = renderTimeline({
      props: {
        activityViewMode: "compact",
        events: [
          makeEvent({
            Body: "A compact hidden comment body.",
            EventType: "issue_comment",
            MetadataJSON: JSON.stringify({ provider_hidden: true }),
          }),
        ],
      },
    });

    expect(container.querySelector(".compact-hidden-summary")?.textContent).toContain("Hidden on GitHub");
    expect(container.textContent).not.toContain("A compact hidden comment body.");

    await fireEvent.click(screen.getByTitle("Expand activity"));
    expect(screen.getByText("A compact hidden comment body.")).toBeTruthy();
  });

  it("groups discussion comments with the root comment first and reverse-chronological replies", () => {
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 4,
            EventType: "issue_comment",
            Author: "root",
            Body: "Newest threaded reply",
            ThreadID: "disc-1",
            CreatedAt: "2024-06-01T12:03:00Z",
          }),
          makeEvent({
            ID: 3,
            EventType: "issue_comment",
            Author: "root",
            Body: "Middle threaded reply",
            ThreadID: "disc-1",
            CreatedAt: "2024-06-01T12:02:00Z",
          }),
          makeEvent({
            ID: 2,
            EventType: "issue_comment",
            Author: "root",
            Body: "Oldest threaded reply",
            ThreadID: "disc-1",
            CreatedAt: "2024-06-01T12:01:00Z",
          }),
          makeEvent({
            ID: 1,
            EventType: "issue_comment",
            Author: "root",
            Body: "Main threaded comment",
            ThreadID: "disc-1",
            CreatedAt: "2024-06-01T12:00:00Z",
          }),
          makeEvent({
            ID: 5,
            EventType: "commit",
            Summary: "abcdef1234567890",
            Body: "Add fixture",
            CreatedAt: "2024-06-01T11:59:00Z",
          }),
        ],
      },
    });

    const activity = screen.getByRole("list", { name: "Item activity" });
    expect(activity.querySelectorAll(":scope > .kit-timeline-item")).toHaveLength(2);
    expect(container.querySelectorAll(".thread-reply")).toHaveLength(3);
    expect(screen.getByRole("list", { name: "Threaded replies" })).toBeTruthy();

    const threadText = container.querySelector(".kit-comment-card")?.textContent ?? "";
    expect(threadText.indexOf("Main threaded comment")).toBeLessThan(threadText.indexOf("Newest threaded reply"));
    expect(threadText.indexOf("Newest threaded reply")).toBeLessThan(threadText.indexOf("Middle threaded reply"));
    expect(threadText.indexOf("Middle threaded reply")).toBeLessThan(threadText.indexOf("Oldest threaded reply"));
  });

  it("renders positioned discussion threads with the same root and reply ordering", async () => {
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 12,
            EventType: "issue_comment",
            Author: "author",
            Body: "Pushed an update",
            ThreadID: "disc-positioned",
            CreatedAt: "2024-06-01T12:02:00Z",
          }),
          makeEvent({
            ID: 10,
            EventType: "issue_comment",
            Author: "reviewer",
            Body: "This needs a named helper",
            ThreadID: "disc-positioned",
            diff_thread: {
              id: "disc-positioned",
              provider_comment_id: "10",
              path: "src/review.ts",
              old_path: "src/review.ts",
              side: "right",
              line: 11,
              new_line: 11,
              line_type: "add",
              diff_head_sha: "head-sha",
              commit_sha: "head-sha",
              body: "This needs a named helper",
              author_login: "reviewer",
              resolved: false,
              can_resolve: false,
              created_at: "2024-06-01T12:00:00Z",
              updated_at: "2024-06-01T12:00:00Z",
            },
            CreatedAt: "2024-06-01T12:00:00Z",
          }),
          makeEvent({
            ID: 11,
            EventType: "issue_comment",
            Author: "reviewer",
            Body: "The wrapper should stay close to the call site",
            ThreadID: "disc-positioned",
            CreatedAt: "2024-06-01T12:01:00Z",
          }),
        ],
        provider: "gitlab",
        platformHost: "gitlab.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            diff: makeDiffStore(),
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
          },
        ],
      ]),
    });

    expect(screen.getByText("src/review.ts:11")).toBeTruthy();
    await expectPierreTimelineText(/client\.publishThreads\(\);/);
    expect(container.querySelectorAll(".thread-reply")).toHaveLength(2);

    const threadText = container.querySelector(".kit-comment-card")?.textContent ?? "";
    expect(threadText.indexOf("This needs a named helper")).toBeLessThan(threadText.indexOf("Pushed an update"));
    expect(threadText.indexOf("Pushed an update")).toBeLessThan(
      threadText.indexOf("The wrapper should stay close to the call site"),
    );
  });

  it("renders GitHub suggestion fences as applicable diff blocks", async () => {
    const applySuggestion = suggestionResult(true);
    renderTimeline({
      props: {
        events: [
          makeReviewThreadEvent({
            Body: ["This can return directly.", "", "```suggestion", "return client.publishThreads();", "```"].join(
              "\r\n",
            ),
            diff_thread: {
              ...makeReviewThreadEvent().diff_thread!,
              diff_head_sha: "abc123",
            },
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        currentHeadSHA: "abc123",
        onApplySuggestion: applySuggestion,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            diff: makeDiffStore(),
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
          },
        ],
      ]),
    });

    expect(screen.getByText("This can return directly.")).toBeTruthy();
    expect(screen.queryByText("```suggestion")).toBeNull();
    await expectSuggestionPierreText(/return client\.publishThreads\(\);/);

    await fireEvent.click(screen.getByRole("button", { name: "Commit suggestion" }));
    expect(applySuggestion).toHaveBeenCalledWith(
      {
        suggestions: [
          {
            threadID: "thread-1",
            replacement: "return client.publishThreads();",
          },
        ],
      },
      expect.any(Object),
    );
  });

  it("blocks concurrent individual and batch suggestion submissions", async () => {
    let resolveApplication: ((value: boolean) => void) | undefined;
    const applySuggestion = vi.fn((_input: ApplySuggestionRequest, callbacks: SuggestionApplyCallbacks) => {
      resolveApplication = (value) => {
        callbacks.onResult(value);
        callbacks.onSettled();
      };
    });
    const baseThread = makeReviewThreadEvent().diff_thread!;
    const first = makeReviewThreadEvent({
      ID: 1,
      CreatedAt: "2024-06-01T12:01:00Z",
      Body: ["First suggestion.", "", "```suggestion", "return firstSuggestion();", "```"].join("\n"),
      diff_thread: { ...baseThread, id: "thread-1", diff_head_sha: "abc123" },
    });
    const second = makeReviewThreadEvent({
      ID: 2,
      CreatedAt: "2024-06-01T12:02:00Z",
      Body: ["Second suggestion.", "", "```suggestion", "return secondSuggestion();", "```"].join("\n"),
      diff_thread: { ...baseThread, id: "thread-2", diff_head_sha: "abc123" },
    });
    const { container } = renderTimeline({
      props: {
        events: [first, second],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        currentHeadSHA: "abc123",
        onApplySuggestion: applySuggestion,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            diff: makeDiffStore(),
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
          },
        ],
      ]),
    });

    await waitFor(() => {
      expect(screen.getAllByRole("button", { name: "Add suggestion to batch" })).toHaveLength(2);
    });
    await fireEvent.click(screen.getAllByRole("button", { name: "Add suggestion to batch" })[1]!);
    await fireEvent.click(screen.getAllByRole("button", { name: "Commit suggestion" })[0]!);
    await waitFor(() => expect(applySuggestion).toHaveBeenCalledTimes(1));

    const suggestionActions = Array.from(
      container.querySelectorAll<HTMLButtonElement>(".review-suggestion__actions button"),
    );
    expect(suggestionActions.every((button) => button.disabled)).toBe(true);
    expect((screen.getByRole("button", { name: "Commit batch" }) as HTMLButtonElement).disabled).toBe(true);

    await fireEvent.click(suggestionActions[2]!);
    await fireEvent.click(screen.getByRole("button", { name: "Commit batch" }));
    expect(applySuggestion).toHaveBeenCalledTimes(1);

    resolveApplication?.(true);
    await waitFor(() => {
      expect(
        Array.from(container.querySelectorAll<HTMLButtonElement>(".review-suggestion__actions button")).every(
          (button) => !button.disabled,
        ),
      ).toBe(true);
    });
  });

  it("shows an inline error only when suggestion application reports a durable conflict", async () => {
    const applySuggestion = suggestionResult({
      ok: false,
      error: "pull request state changed",
    });
    renderTimeline({
      props: {
        events: [
          makeReviewThreadEvent({
            Body: ["This can return directly.", "", "```suggestion", "return client.publishThreads();", "```"].join(
              "\n",
            ),
            diff_thread: {
              ...makeReviewThreadEvent().diff_thread!,
              diff_head_sha: "abc123",
            },
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        currentHeadSHA: "abc123",
        onApplySuggestion: applySuggestion,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            diff: makeDiffStore(),
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
          },
        ],
      ]),
    });

    expect(screen.queryByText("pull request state changed")).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Commit suggestion" }));

    await waitFor(() => {
      expect(screen.getByText("pull request state changed")).toBeTruthy();
    });
  });

  it("does not reuse a stale detail error for a generic suggestion failure", async () => {
    renderTimeline({
      props: {
        events: [
          makeReviewThreadEvent({
            Body: ["Try this.", "", "```suggestion", "return publish();", "```"].join("\n"),
            diff_thread: {
              ...makeReviewThreadEvent().diff_thread!,
              diff_head_sha: "abc123",
            },
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        currentHeadSHA: "abc123",
        onApplySuggestion: suggestionResult(false),
      },
      context: new Map([
        [
          STORES_KEY,
          {
            detail: { getDetailError: () => "unrelated previous error" },
            diff: makeDiffStore(),
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
          },
        ],
      ]),
    });

    await fireEvent.click(screen.getByRole("button", { name: "Commit suggestion" }));
    await waitFor(() => expect(screen.queryByText("unrelated previous error")).toBeNull());
  });

  it("keeps hidden selected suggestions in the batch apply request", async () => {
    const applySuggestion = suggestionResult(true);
    const baseThread = makeReviewThreadEvent().diff_thread!;
    const first = makeReviewThreadEvent({
      ID: 1,
      CreatedAt: "2024-06-01T12:01:00Z",
      Body: ["First suggestion.", "", "```suggestion", "return firstSuggestion();", "```"].join("\n"),
      diff_thread: {
        ...baseThread,
        id: "thread-1",
        diff_head_sha: "abc123",
      },
    });
    const second = makeReviewThreadEvent({
      ID: 2,
      CreatedAt: "2024-06-01T12:02:00Z",
      Body: ["Second suggestion.", "", "```suggestion", "return secondSuggestion();", "```"].join("\n"),
      diff_thread: {
        ...baseThread,
        id: "thread-2",
        diff_head_sha: "abc123",
      },
    });
    const props = {
      events: [first, second],
      provider: "github",
      platformHost: "github.com",
      repoOwner: "acme",
      repoName: "widget",
      repoPath: "acme/widget",
      number: 7,
      currentHeadSHA: "abc123",
      onApplySuggestion: applySuggestion,
    };
    const context = new Map([
      [
        STORES_KEY,
        {
          diff: makeDiffStore(),
          diffReviewDraft: {
            setRouteContext: vi.fn(),
            isSubmitting: () => false,
          },
        },
      ],
    ]);
    const { rerender } = renderTimeline({ props, context });

    await waitFor(() => {
      expect(screen.getAllByRole("button", { name: "Add suggestion to batch" })).toHaveLength(2);
    });
    for (const button of screen.getAllByRole("button", { name: "Add suggestion to batch" })) {
      await fireEvent.click(button);
    }
    expect(screen.getByText("2 suggestions in batch")).toBeTruthy();

    await rerender({ ...props, events: [first] });
    await fireEvent.click(screen.getByRole("button", { name: "Commit batch" }));

    expect(applySuggestion).toHaveBeenCalledTimes(1);
    const suggestions = [...applySuggestion.mock.calls[0]![0].suggestions].sort((a, b) =>
      a.threadID.localeCompare(b.threadID),
    );
    expect(suggestions).toEqual([
      {
        threadID: "thread-1",
        replacement: "return firstSuggestion();",
      },
      {
        threadID: "thread-2",
        replacement: "return secondSuggestion();",
      },
    ]);
  });

  it("clears a batch error before a successful retry", async () => {
    const suggestionResults: SuggestionApplyResult[] = [{ ok: false, error: "pull request state changed" }, true];
    const applySuggestion = vi.fn((_input: ApplySuggestionRequest, callbacks: SuggestionApplyCallbacks) => {
      callbacks.onResult(suggestionResults.shift() ?? false);
      callbacks.onSettled();
    });
    renderTimeline({
      props: {
        events: [
          makeReviewThreadEvent({
            Body: ["Batch this.", "", "```suggestion", "return publish();", "```"].join("\n"),
            diff_thread: {
              ...makeReviewThreadEvent().diff_thread!,
              diff_head_sha: "abc123",
            },
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        currentHeadSHA: "abc123",
        onApplySuggestion: applySuggestion,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            diff: makeDiffStore(),
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
          },
        ],
      ]),
    });

    await fireEvent.click(screen.getByRole("button", { name: "Add suggestion to batch" }));
    await fireEvent.click(screen.getByRole("button", { name: "Commit batch" }));
    await waitFor(() => expect(screen.getByText("pull request state changed")).toBeTruthy());

    await fireEvent.click(screen.getByRole("button", { name: "Commit batch" }));
    await waitFor(() => expect(screen.queryByText("pull request state changed")).toBeNull());
    expect(applySuggestion).toHaveBeenCalledTimes(2);
  });

  it("disables suggestion application when the reviewed head is missing", async () => {
    const applySuggestion = suggestionResult(true);
    renderTimeline({
      props: {
        events: [
          makeReviewThreadEvent({
            Body: ["This can return directly.", "", "```suggestion", "return client.publishThreads();", "```"].join(
              "\n",
            ),
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        onApplySuggestion: applySuggestion,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            diff: makeDiffStore(),
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
          },
        ],
      ]),
    });

    await expectSuggestionPierreText(/return client\.publishThreads\(\);/);
    const button = screen.getByRole("button", { name: "Commit suggestion" }) as HTMLButtonElement;
    expect(button.disabled).toBe(true);
    expect(button.title).toBe("The suggestion is missing a reviewed head commit");
  });

  it("disables suggestion application when the reviewed head is stale", async () => {
    const applySuggestion = suggestionResult(true);
    renderTimeline({
      props: {
        events: [
          makeReviewThreadEvent({
            Body: ["This can return directly.", "", "```suggestion", "return client.publishThreads();", "```"].join(
              "\n",
            ),
            diff_thread: {
              ...makeReviewThreadEvent().diff_thread!,
              diff_head_sha: "old-head",
            },
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        currentHeadSHA: "new-head",
        onApplySuggestion: applySuggestion,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            diff: makeDiffStore(),
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
          },
        ],
      ]),
    });

    await expectSuggestionPierreText(/return client\.publishThreads\(\);/);
    const commitButton = screen.getByRole("button", { name: "Commit suggestion" }) as HTMLButtonElement;
    const batchButton = screen.getByRole("button", { name: "Add suggestion to batch" }) as HTMLButtonElement;
    expect(commitButton.disabled).toBe(true);
    expect(commitButton.title).toBe("The suggestion was reviewed on an older head commit");
    expect(batchButton.disabled).toBe(true);
  });

  it("disables suggestion application when the current head is unknown", async () => {
    const applySuggestion = suggestionResult(true);
    renderTimeline({
      props: {
        events: [
          makeReviewThreadEvent({
            Body: ["This can return directly.", "", "```suggestion", "return client.publishThreads();", "```"].join(
              "\n",
            ),
            diff_thread: {
              ...makeReviewThreadEvent().diff_thread!,
              diff_head_sha: "abc123",
            },
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        onApplySuggestion: applySuggestion,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            diff: makeDiffStore(),
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
          },
        ],
      ]),
    });

    await expectSuggestionPierreText(/return client\.publishThreads\(\);/);
    const commitButton = screen.getByRole("button", { name: "Commit suggestion" }) as HTMLButtonElement;
    const batchButton = screen.getByRole("button", { name: "Add suggestion to batch" }) as HTMLButtonElement;
    expect(commitButton.disabled).toBe(true);
    expect(commitButton.title).toBe("The current pull request head is not known yet");
    expect(batchButton.disabled).toBe(true);
  });

  it("drops suggestions batched on an older head from batch submit and keeps them removable", async () => {
    const applySuggestion = suggestionResult(true);
    const baseThread = makeReviewThreadEvent().diff_thread!;
    const staleEvent = makeReviewThreadEvent({
      ID: 1,
      CreatedAt: "2024-06-01T12:01:00Z",
      Body: ["First suggestion.", "", "```suggestion", "return firstSuggestion();", "```"].join("\n"),
      diff_thread: {
        ...baseThread,
        id: "thread-1",
        diff_head_sha: "abc123",
      },
    });
    const freshEvent = makeReviewThreadEvent({
      ID: 2,
      CreatedAt: "2024-06-01T12:02:00Z",
      Body: ["Second suggestion.", "", "```suggestion", "return secondSuggestion();", "```"].join("\n"),
      diff_thread: {
        ...baseThread,
        id: "thread-2",
        diff_head_sha: "new-head",
      },
    });
    const props = {
      events: [staleEvent, freshEvent],
      provider: "github",
      platformHost: "github.com",
      repoOwner: "acme",
      repoName: "widget",
      repoPath: "acme/widget",
      number: 7,
      currentHeadSHA: "abc123",
      onApplySuggestion: applySuggestion,
    };
    const context = new Map([
      [
        STORES_KEY,
        {
          diff: makeDiffStore(),
          diffReviewDraft: {
            setRouteContext: vi.fn(),
            isSubmitting: () => false,
          },
        },
      ],
    ]);
    const { rerender } = renderTimeline({ props, context });

    const batchButtons = await waitFor(() => {
      const buttons = screen.getAllByRole("button", { name: "Add suggestion to batch" });
      expect(buttons).toHaveLength(2);
      return buttons as HTMLButtonElement[];
    });
    expect(batchButtons[0]!.disabled).toBe(false);
    await fireEvent.click(batchButtons[0]!);
    expect(screen.getByText("1 suggestion in batch")).toBeTruthy();

    // The PR head moves past the first suggestion's reviewed head.
    await rerender({ ...props, currentHeadSHA: "new-head" });
    expect(screen.queryByText("1 suggestion in batch")).toBeNull();

    // The now-fresh suggestion can still be batched and committed alone.
    await fireEvent.click(screen.getByRole("button", { name: "Add suggestion to batch" }));
    expect(screen.getByText("1 suggestion in batch")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Commit batch" }));
    expect(applySuggestion).toHaveBeenCalledTimes(1);
    expect(applySuggestion).toHaveBeenCalledWith(
      {
        suggestions: [
          {
            threadID: "thread-2",
            replacement: "return secondSuggestion();",
          },
        ],
      },
      expect.any(Object),
    );

    // The stale batched suggestion stays removable even though it cannot apply.
    const removeButton = screen.getByRole("button", { name: "Remove from batch" }) as HTMLButtonElement;
    expect(removeButton.disabled).toBe(false);
    await fireEvent.click(removeButton);
    expect(screen.queryByRole("button", { name: "Remove from batch" })).toBeNull();
  });

  it("drops a batched suggestion when a same-head refresh marks its thread outdated", async () => {
    const applySuggestion = suggestionResult(true);
    const baseThread = makeReviewThreadEvent().diff_thread!;
    const currentEvent = makeReviewThreadEvent({
      ID: 1,
      CreatedAt: "2024-06-01T12:01:00Z",
      Body: ["First suggestion.", "", "```suggestion", "return firstSuggestion();", "```"].join("\n"),
      diff_thread: {
        ...baseThread,
        id: "thread-1",
        diff_head_sha: "abc123",
      },
    });
    const props = {
      events: [currentEvent],
      provider: "github",
      platformHost: "github.com",
      repoOwner: "acme",
      repoName: "widget",
      repoPath: "acme/widget",
      number: 7,
      currentHeadSHA: "abc123",
      onApplySuggestion: applySuggestion,
    };
    const context = new Map([
      [
        STORES_KEY,
        {
          diff: makeDiffStore(),
          diffReviewDraft: {
            setRouteContext: vi.fn(),
            isSubmitting: () => false,
          },
        },
      ],
    ]);
    const { rerender } = renderTimeline({ props, context });

    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Add suggestion to batch" })).toBeTruthy();
    });
    await fireEvent.click(screen.getByRole("button", { name: "Add suggestion to batch" }));
    expect(screen.getByText("1 suggestion in batch")).toBeTruthy();

    // A same-head refresh marks the thread outdated (for example after the base branch moved).
    const outdatedEvent = makeReviewThreadEvent({
      ...currentEvent,
      diff_thread: {
        ...currentEvent.diff_thread!,
        metadata_json: JSON.stringify({ provider_outdated: true }),
      },
    });
    await rerender({ ...props, events: [outdatedEvent], orderingEvents: [outdatedEvent] });
    expect(screen.queryByText("1 suggestion in batch")).toBeNull();
    expect(screen.queryByRole("button", { name: "Commit batch" })).toBeNull();

    // Hiding the outdated thread behind a timeline filter must not restore it to the batch.
    await rerender({ ...props, events: [], orderingEvents: [outdatedEvent] });
    expect(screen.queryByText("1 suggestion in batch")).toBeNull();
    expect(screen.queryByRole("button", { name: "Commit batch" })).toBeNull();
    expect(applySuggestion).not.toHaveBeenCalled();
  });

  it.each([
    ["reloads", false],
    ["leaves the diff of an open review alone", true],
  ] as const)("marks the suggestion preview outdated and %s when the head moved", async (_name, reviewOpen) => {
    const applySuggestion = suggestionResult(true);
    const loadDiff = vi.fn();
    const diffStore = makeDiffStore({
      getDiff: () =>
        ({
          ...(makeDiffStore().getDiff() as DiffResult),
          diff_head_sha: "old-head",
        }) as DiffResult,
      getCurrentPR: () => ({
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "widget",
        repoPath: "acme/widget",
        number: 7,
      }),
      loadDiff,
    } as unknown as Partial<DiffStore>);
    renderTimeline({
      props: {
        events: [
          makeReviewThreadEvent({
            Body: ["This can return directly.", "", "```suggestion", "return client.publishThreads();", "```"].join(
              "\n",
            ),
            diff_thread: {
              ...makeReviewThreadEvent().diff_thread!,
              diff_head_sha: "new-head",
            },
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        currentHeadSHA: "new-head",
        onApplySuggestion: applySuggestion,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            diff: diffStore,
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
              isEnabled: () => reviewOpen,
            },
          },
        ],
      ]),
    });

    const commitButton = await waitFor(() => {
      const button = screen.getByRole("button", { name: "Commit suggestion" }) as HTMLButtonElement;
      expect(button).toBeTruthy();
      return button;
    });
    expect(commitButton.disabled).toBe(true);
    expect(commitButton.title).toBe("The original diff context is not available");
    const batchButton = screen.getByRole("button", { name: "Add suggestion to batch" }) as HTMLButtonElement;
    expect(batchButton.disabled).toBe(true);
    expect(screen.queryByRole("button", { name: "Commit batch" })).toBeNull();
    await waitFor(() => {
      expect(loadDiff).toHaveBeenCalledTimes(reviewOpen ? 0 : 1);
    });
  });

  it("keeps suggestion apply enabled when the cached diff matches the current head", async () => {
    const applySuggestion = suggestionResult(true);
    const diffStore = makeDiffStore({
      getDiff: () =>
        ({
          ...(makeDiffStore().getDiff() as DiffResult),
          diff_head_sha: "new-head",
        }) as DiffResult,
    } as unknown as Partial<DiffStore>);
    renderTimeline({
      props: {
        events: [
          makeReviewThreadEvent({
            Body: ["This can return directly.", "", "```suggestion", "return client.publishThreads();", "```"].join(
              "\n",
            ),
            diff_thread: {
              ...makeReviewThreadEvent().diff_thread!,
              diff_head_sha: "new-head",
            },
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        currentHeadSHA: "new-head",
        onApplySuggestion: applySuggestion,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            diff: diffStore,
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
          },
        ],
      ]),
    });

    await expectSuggestionPierreText(/return client\.publishThreads\(\);/);
    const commitButton = screen.getByRole("button", { name: "Commit suggestion" }) as HTMLButtonElement;
    expect(commitButton.disabled).toBe(false);
  });

  it("renders threaded comments as separate compact rows with one-line previews", async () => {
    const { container } = renderTimeline({
      props: {
        activityViewMode: "compact",
        events: [
          makeEvent({
            ID: 4,
            EventType: "issue_comment",
            Author: "reviewer",
            Body: "```ts\nreturn cache.get(key);\n```",
            ThreadID: "compact-discussion",
            CreatedAt: "2024-06-01T12:03:00Z",
          }),
          makeEvent({
            ID: 3,
            EventType: "issue_comment",
            Author: "reviewer",
            Body: "Reply with [a link](https://example.test)\n\nand details",
            ThreadID: "compact-discussion",
            CreatedAt: "2024-06-01T12:02:00Z",
          }),
          makeEvent({
            ID: 1,
            EventType: "issue_comment",
            Author: "author",
            Body: "Root **comment**\n\n```ts\nconst hidden = true;\n```",
            ThreadID: "compact-discussion",
            CreatedAt: "2024-06-01T12:00:00Z",
          }),
        ],
      },
    });

    expect(container.querySelectorAll(".event-card--compact-row")).toHaveLength(3);
    expect(container.querySelectorAll(".thread-reply")).toHaveLength(0);
    expect(container.textContent).toContain("Root comment");
    expect(container.textContent).toContain("Reply with a link");
    expect(container.textContent).toContain("return cache.get(key);");
    expect(container.textContent).not.toContain("const hidden = true");
    const copyButtons = screen.getAllByLabelText("Copy comment");
    expect(copyButtons).toHaveLength(3);
    await fireEvent.click(copyButtons[1]!);
    expect(copyToClipboard).toHaveBeenCalledWith("Reply with [a link](https://example.test)\n\nand details");

    expect(screen.queryByText("and details")).toBeNull();
    const expandableRows = container.querySelectorAll<HTMLButtonElement>(".compact-event-toggle");
    expect(expandableRows.length).toBe(3);
    await fireEvent.click(expandableRows[1]!);

    expect(screen.getByText("and details")).toBeTruthy();
    expect(expandableRows[1]?.getAttribute("aria-expanded")).toBe("true");
  });

  it("expands compact commit rows to show the full commit message", async () => {
    const { container } = renderTimeline({
      props: {
        activityViewMode: "compact",
        events: [
          makeEvent({
            EventType: "commit",
            Author: "alice",
            Summary: "abcdef1234567890",
            Body: "feat: add cache store\n\nCache entries now expire after refresh.",
          }),
        ],
      },
    });

    const row = container.querySelector<HTMLElement>(".event-card--compact-row");
    expect(row?.textContent).toContain("feat: add cache store");
    expect(row?.textContent).not.toContain("Cache entries now expire after refresh.");

    const toggle = row?.querySelector<HTMLButtonElement>(".compact-event-toggle");
    expect(toggle).toBeTruthy();
    await fireEvent.click(toggle!);

    expect(row?.textContent).toContain("Cache entries now expire after refresh.");
    expect(toggle?.getAttribute("aria-expanded")).toBe("true");
  });

  it.each([
    ["normal", "original-author", "rebase-committer", "original-author committed by rebase-committer"],
    ["compact", "original-author", "rebase-committer", "original-author committed by rebase-committer"],
  ] as const)(
    "shows commit attribution in %s view for author %s and committer %s",
    (activityViewMode, author, committer, attribution) => {
      const { container } = renderTimeline({
        props: {
          activityViewMode,
          events: [
            makeEvent({
              EventType: "commit",
              Author: committer,
              MetadataJSON: JSON.stringify({ commit_author: author }),
              Summary: "abcdef1234567890",
              Body: "feat: rewrite commit",
            }),
          ],
        },
      });

      expect(container.querySelector(".event-author")?.textContent?.trim()).toBe(attribution);
    },
  );

  it("keeps compact commit details collapsed when commit details are hidden", () => {
    const { container } = renderTimeline({
      props: {
        activityViewMode: "compact",
        showCommitDetails: false,
        events: [
          makeEvent({
            EventType: "commit",
            Author: "alice",
            Summary: "abcdef1234567890",
            Body: "feat: add cache store\n\nCache entries now expire after refresh.",
          }),
        ],
      },
    });

    const row = container.querySelector<HTMLElement>(".event-card--compact-row");
    expect(row?.textContent).toContain("feat: add cache store");
    expect(row?.textContent).not.toContain("Cache entries now expire after refresh.");
    expect(row?.querySelector(".compact-event-toggle")).toBeNull();
    expect(row?.querySelector(".commit-body-details")).toBeNull();
  });

  it("says whether a review without a body approved or withdrew approval", () => {
    renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 2,
            EventType: "review",
            Author: "cat",
            Body: "",
            Summary: "DISMISSED",
            CreatedAt: "2024-06-01T12:01:00Z",
          }),
          makeEvent({
            ID: 1,
            EventType: "review",
            Author: "cat",
            Body: "",
            Summary: "approved",
            CreatedAt: "2024-06-01T12:00:00Z",
          }),
        ],
      },
    });

    expect(screen.getByText("Approved")).toBeTruthy();
    expect(screen.getByText("Dismissed")).toBeTruthy();
  });

  it("shows a dismissed review's verdict above its text", () => {
    renderTimeline({
      props: {
        events: [
          makeEvent({ ID: 2, EventType: "review", Author: "cat", Body: "Looks good to me.", Summary: "DISMISSED" }),
          makeEvent({ ID: 1, EventType: "review", Author: "dana", Body: "One question.", Summary: "COMMENTED" }),
        ],
      },
    });

    expect(screen.getByText("Dismissed")).toBeTruthy();
    expect(screen.getByText("Looks good to me.")).toBeTruthy();
    expect(screen.queryByText("Commented")).toBeNull();
  });

  it("renders compact review verdicts and review comment context", () => {
    const { container } = renderTimeline({
      props: {
        activityViewMode: "compact",
        events: [
          makeEvent({
            ID: 2,
            EventType: "review_comment",
            Author: "reviewer",
            Body: "This branch needs a guard clause.",
            Summary: "",
            CreatedAt: "2024-06-01T12:01:00Z",
            diff_thread: {
              id: "compact-review-thread",
              provider_comment_id: "2",
              path: "src/review.ts",
              old_path: "src/review.ts",
              side: "right",
              line: 42,
              new_line: 42,
              line_type: "add",
              diff_head_sha: "head-sha",
              commit_sha: "head-sha",
              body: "This branch needs a guard clause.",
              author_login: "reviewer",
              resolved: false,
              can_resolve: false,
              created_at: "2024-06-01T12:01:00Z",
              updated_at: "2024-06-01T12:01:00Z",
            },
          } as Partial<PREvent>),
          makeEvent({
            ID: 1,
            EventType: "review",
            Author: "maintainer",
            Body: "Please handle the cache fallback before merge.",
            Summary: "CHANGES_REQUESTED",
            CreatedAt: "2024-06-01T12:00:00Z",
          }),
        ],
      },
    });

    expect(container.querySelectorAll(".event-card--compact-row")).toHaveLength(2);
    expect(screen.getByText("Changes requested - Please handle the cache fallback before merge.")).toBeTruthy();
    expect(container.textContent).not.toContain("CHANGES_REQUESTED");
    expect(screen.getByText("src/review.ts:42")).toBeTruthy();
    expect(screen.getByText("This branch needs a guard clause.")).toBeTruthy();
  });

  it("keeps review thread replies available when compact rows expand", async () => {
    const { container } = renderTimeline({
      props: {
        activityViewMode: "compact",
        events: [
          makeReviewThreadEvent({
            ID: 1,
            Body: "First compact review comment",
            CreatedAt: "2024-06-01T12:01:00Z",
            diff_thread: {
              ...makeReviewThreadEvent().diff_thread!,
              provider_comment_id: "1",
              body: "First compact review comment",
            },
          }),
          makeReviewThreadEvent({
            ID: 2,
            Body: "Second compact review comment",
            CreatedAt: "2024-06-01T12:02:00Z",
            diff_thread: {
              ...makeReviewThreadEvent().diff_thread!,
              provider_comment_id: "2",
              body: "Second compact review comment",
            },
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        canReplyToThreads: true,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            detail: {
              replyToDiscussion: vi.fn().mockResolvedValue(true),
              getDetailError: vi.fn(),
            },
            diff: makeDiffStore(),
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
          },
        ],
      ]),
    });

    const rows = Array.from(container.querySelectorAll<HTMLElement>(".event-card--compact-row"));
    expect(rows).toHaveLength(2);
    await fireEvent.click(rows[0]!.querySelector<HTMLButtonElement>(".compact-event-toggle")!);
    await fireEvent.click(rows[1]!.querySelector<HTMLButtonElement>(".compact-event-toggle")!);

    expect(container.querySelectorAll(".thread-reply-action--inline")).toHaveLength(2);
    await fireEvent.click(rows[1]!.querySelector<HTMLButtonElement>(".thread-reply-action--inline")!);

    expect(container.querySelectorAll(".thread-reply-panel")).toHaveLength(1);
    expect(rows[0]!.querySelector(".thread-reply-panel")).toBeNull();
    expect(rows[1]!.querySelector(".thread-reply-panel")).toBeTruthy();
    expect(screen.getByRole("button", { name: /cancel/i })).toBeTruthy();
  });

  it("keeps normal review thread reply composer visible when thread entries regroup", async () => {
    const rootComment = makeReviewThreadEvent({
      ID: 1,
      Body: "Root review thread comment",
      CreatedAt: "2024-06-01T12:01:00Z",
      diff_thread: {
        ...makeReviewThreadEvent().diff_thread!,
        id: "thread-regroup",
        provider_comment_id: "1",
        body: "Root review thread comment",
      },
    });
    const replyComment = makeReviewThreadEvent({
      ID: 2,
      Body: "Existing reply after regroup",
      CreatedAt: "2024-06-01T12:02:00Z",
      diff_thread: {
        ...makeReviewThreadEvent().diff_thread!,
        id: "thread-regroup",
        provider_comment_id: "2",
        body: "Existing reply after regroup",
      },
    });
    const props: EventTimelineTestProps = {
      events: [rootComment],
      provider: "github",
      platformHost: "github.com",
      repoOwner: "acme",
      repoName: "widget",
      repoPath: "acme/widget",
      number: 7,
      canReplyToThreads: true,
    };
    const { container, rerender } = renderTimeline({
      props,
      context: new Map([
        [
          STORES_KEY,
          {
            detail: {
              replyToDiscussion: vi.fn().mockResolvedValue(true),
              getDetailError: vi.fn(),
            },
            diff: makeDiffStore(),
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
          },
        ],
      ]),
    });

    await fireEvent.click(container.querySelector<HTMLButtonElement>(".thread-reply-action--inline")!);
    expect(container.querySelectorAll(".thread-reply-panel")).toHaveLength(1);
    const replyEditor = container.querySelector(".thread-reply-panel .comment-editor-input");
    expect(replyEditor?.getAttribute("data-placeholder")).toContain("Enter to submit");

    await rerender({ ...props, events: [rootComment, replyComment] });

    expect(container.querySelectorAll(".thread-reply-panel")).toHaveLength(1);
    expect(screen.getByText("Existing reply after regroup")).toBeTruthy();
  });

  it("can collapse and expand threaded replies", async () => {
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 2,
            EventType: "issue_comment",
            Author: "root",
            Body: "Threaded reply",
            ThreadID: "disc-1",
            CreatedAt: "2024-06-01T12:01:00Z",
          }),
          makeEvent({
            ID: 1,
            EventType: "issue_comment",
            Author: "root",
            Body: "Main threaded comment",
            ThreadID: "disc-1",
            CreatedAt: "2024-06-01T12:00:00Z",
          }),
        ],
      },
    });

    expect(container.querySelectorAll(".thread-reply")).toHaveLength(1);

    await fireEvent.click(screen.getByRole("button", { name: /hide 1 reply/i }));
    expect(container.querySelectorAll(".thread-reply")).toHaveLength(0);
    expect(screen.getByRole("button", { name: /show 1 reply/i })).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: /show 1 reply/i }));
    expect(container.querySelectorAll(".thread-reply")).toHaveLength(1);
  });

  it("renders commit events as expanded commit detail rows", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2024-06-01T16:00:00Z"));

    renderTimeline({
      props: {
        events: [
          makeEvent({
            EventType: "commit",
            Summary: "abcdef1234567890",
            Body: "feat: add timeline filters\n\nLong body",
          }),
        ],
      },
    });

    expect(screen.getByText("abcdef1")).toBeTruthy();
    expect(document.querySelector(".commit-body-details")?.textContent?.trim()).toBe(
      "feat: add timeline filters\n\nLong body",
    );
    expect(screen.getByText("4h ago")).toBeTruthy();
    expect(document.querySelector(".event--compact")).toBeTruthy();
    expect(document.querySelector(".commit-title")).toBeNull();
    expect(document.querySelector(".commit-body-details")?.classList.contains("event-body")).toBe(true);
    expect(document.querySelector(".event-card--commit .event-header")?.textContent).toContain("abcdef1");
    expect(document.querySelector(".event-card--commit .event-time")?.textContent).toBe("4h ago");
  });

  it.each([false, true])("replaces agent attribution with icons beside the author (markdown=%s)", async (markdown) => {
    const body =
      "fix: preserve selection\n\nKeep the selection.\n\nGenerated with Codex\nCo-authored-by: Codex <noreply@openai.com>\nCo-authored-by: Alex Morgan <alex@example.com>";
    renderTimeline({
      props: { events: [makeEvent({ EventType: "commit", Author: "alex", Summary: "abcdef1234567890", Body: body })] },
      context: new Map([
        [
          STORES_KEY,
          {
            settings: {
              getDetailSettings: () => ({
                initial_timeline_entry_limit: 50,
                collapse_single_line_breaks: false,
                render_commit_messages_as_markdown: markdown,
              }),
            },
          },
        ],
      ]),
    });
    const icon = screen.getByRole("img", { name: "Codex" });
    expect(icon.closest(".event-author")?.textContent).toContain("alex");
    expect(icon.parentElement?.title).toBe("Codex");
    await waitFor(() => {
      const details = document.querySelector(".commit-body-details");
      expect(details?.textContent).toContain("Keep the selection.");
      expect(details?.textContent).toContain("Co-authored-by: Alex Morgan");
      expect(details?.textContent).not.toContain("Generated with Codex");
      expect(details?.textContent).not.toContain("Co-authored-by: Codex");
    });
  });

  it.each(["compact", "normal"] as const)(
    "keeps agent icons visible with collapsed commit messages in %s mode",
    (mode) => {
      renderTimeline({
        props: {
          events: [
            makeEvent({ EventType: "commit", Body: "fix: preserve selection\n\nGenerated with Pi", Author: "alex" }),
          ],
          activityViewMode: mode,
          showCommitDetails: false,
        },
      });
      expect(screen.getByRole("img", { name: "Pi" }).closest(".event-author")?.textContent).toContain("alex");
      expect(document.querySelector(".commit-body-details")).toBeNull();
    },
  );

  it("renders commit bodies as markdown when the detail setting is on", async () => {
    renderTimeline({
      props: {
        events: [
          makeEvent({
            EventType: "commit",
            Summary: "abcdef1234567890",
            Body: "feat: add filters\n\nSee the **release notes**.",
          }),
        ],
      },
      context: new Map([
        [
          STORES_KEY,
          {
            settings: {
              getDetailSettings: () => ({
                initial_timeline_entry_limit: 50,
                collapse_single_line_breaks: false,
                render_commit_messages_as_markdown: true,
              }),
            },
          },
        ],
      ]),
    });

    const details = document.querySelector(".commit-body-details");
    expect(details?.classList.contains("markdown-body")).toBe(true);
    await waitFor(() => expect(details?.querySelector("strong")?.textContent).toBe("release notes"));
  });

  it("expands single-line commit messages when commit details are shown", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2024-06-01T16:00:00Z"));

    renderTimeline({
      props: {
        events: [
          makeEvent({
            EventType: "commit",
            Summary: "abcdef1234567890",
            Body: "refactor: simplify worktree mapping application",
          }),
        ],
      },
    });

    expect(screen.getByText("abcdef1")).toBeTruthy();
    expect(document.querySelector(".commit-body-details")?.textContent?.trim()).toBe(
      "refactor: simplify worktree mapping application",
    );
    expect(document.querySelector(".commit-title")).toBeNull();
  });

  it("can hide commit body details while keeping the title row", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2024-06-01T16:00:00Z"));

    renderTimeline({
      props: {
        events: [
          makeEvent({
            EventType: "commit",
            Summary: "abcdef1234567890",
            Body: "feat: add timeline filters\n\nLong body",
          }),
        ],
        showCommitDetails: false,
      },
    });

    expect(screen.getByText("abcdef1")).toBeTruthy();
    expect(screen.getByText("feat: add timeline filters")).toBeTruthy();
    expect(screen.getByText("4h ago")).toBeTruthy();
    expect(screen.queryByText("Long body")).toBeNull();
    expect(document.querySelector(".event-card--commit .event-time")?.textContent).toBe("4h ago");
  });

  it("renders force pushes as boundaries between commit generations", () => {
    const oldHead = "cccccccccccccccccccccccccccccccccccccccc";
    const newHead = "ffffffffffffffffffffffffffffffffffffffff";
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 7,
            EventType: "force_push",
            Author: "alice",
            Summary: "ccccccc -> fffffff",
            CreatedAt: "2024-06-01T12:00:00Z",
            MetadataJSON: JSON.stringify({
              before_sha: oldHead,
              after_sha: newHead,
            }),
          }),
          makeEvent({
            ID: 6,
            EventType: "commit",
            Summary: newHead,
            Body: "new C3 after rebase",
            CreatedAt: "2024-06-01T10:03:00Z",
          }),
          makeEvent({
            ID: 3,
            EventType: "commit",
            Summary: oldHead,
            Body: "old C3 before rebase",
            CreatedAt: "2024-06-01T10:03:00Z",
          }),
          makeEvent({
            ID: 5,
            EventType: "commit",
            Summary: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
            Body: "new C2 after rebase",
            CreatedAt: "2024-06-01T10:02:00Z",
          }),
          makeEvent({
            ID: 2,
            EventType: "commit",
            Summary: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
            Body: "old C2 before rebase",
            CreatedAt: "2024-06-01T10:02:00Z",
          }),
        ],
      },
    });

    const text = container.textContent ?? "";
    expect(text.indexOf("new C3 after rebase")).toBeLessThan(text.indexOf("ccccccc -> fffffff"));
    expect(text.indexOf("new C2 after rebase")).toBeLessThan(text.indexOf("ccccccc -> fffffff"));
    expect(text.indexOf("ccccccc -> fffffff")).toBeLessThan(text.indexOf("old C3 before rebase"));
    expect(text.indexOf("ccccccc -> fffffff")).toBeLessThan(text.indexOf("old C2 before rebase"));
  });

  it("keeps strictly chronological order when timelineOrder is chronological", () => {
    const oldHead = "cccccccccccccccccccccccccccccccccccccccc";
    const newHead = "ffffffffffffffffffffffffffffffffffffffff";
    const events = [
      makeEvent({
        ID: 7,
        EventType: "force_push",
        Author: "alice",
        Summary: "ccccccc -> fffffff",
        CreatedAt: "2024-06-01T12:00:00Z",
        MetadataJSON: JSON.stringify({
          before_sha: oldHead,
          after_sha: newHead,
        }),
      }),
      makeEvent({
        ID: 4,
        EventType: "issue_comment",
        Author: "bob",
        Body: "comment between commits and push",
        CreatedAt: "2024-06-01T11:00:00Z",
      }),
      makeEvent({
        ID: 6,
        EventType: "commit",
        Summary: newHead,
        Body: "new C3 after rebase",
        CreatedAt: "2024-06-01T10:03:00Z",
      }),
      makeEvent({
        ID: 3,
        EventType: "commit",
        Summary: oldHead,
        Body: "old C3 before rebase",
        CreatedAt: "2024-06-01T10:02:00Z",
        MetadataJSON: JSON.stringify({ obsolete: true }),
      }),
      makeEvent({
        ID: 2,
        EventType: "commit",
        Summary: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
        Body: "old C2 before rebase",
        CreatedAt: "2024-06-01T10:01:00Z",
        MetadataJSON: JSON.stringify({ obsolete: true }),
      }),
    ];

    const grouped = renderTimeline({ props: { events } });
    const groupedText = grouped.container.textContent ?? "";
    expect(groupedText.indexOf("new C3 after rebase")).toBeLessThan(
      groupedText.indexOf("comment between commits and push"),
    );
    expect(groupedText).toContain("2 commits replaced by a later force push");
    expect(groupedText).not.toContain("old C3 before rebase");
    cleanup();

    const chronological = renderTimeline({
      props: { events, timelineOrder: "chronological" },
    });
    const text = chronological.container.textContent ?? "";
    expect(text.indexOf("ccccccc -> fffffff")).toBeLessThan(text.indexOf("comment between commits and push"));
    expect(text.indexOf("comment between commits and push")).toBeLessThan(text.indexOf("new C3 after rebase"));
    expect(text).toContain("2 commits replaced by a later force push");
    expect(text).not.toContain("old C3 before rebase");
    expect(text).not.toContain("old C2 before rebase");
  });

  it("collapses commit events flagged obsolete in strict date order", () => {
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 3,
            EventType: "commit",
            Summary: "3333333333333333333333333333333333333333",
            Body: "commit three current",
            CreatedAt: "2024-06-01T10:03:00Z",
          }),
          makeEvent({
            ID: 2,
            EventType: "commit",
            Summary: "2222222222222222222222222222222222222222",
            Body: "commit two obsolete",
            CreatedAt: "2024-06-01T10:02:00Z",
            MetadataJSON: JSON.stringify({ commit_order_key: 2, obsolete: true }),
          }),
          makeEvent({
            ID: 1,
            EventType: "commit",
            Summary: "1111111111111111111111111111111111111111",
            Body: "commit one obsolete",
            CreatedAt: "2024-06-01T10:01:00Z",
            MetadataJSON: JSON.stringify({ commit_order_key: 1, obsolete: true }),
          }),
        ],
        timelineOrder: "chronological",
      },
    });

    const text = container.textContent ?? "";
    expect(text).toContain("commit three current");
    expect(text).not.toContain("commit two obsolete");
    expect(text).not.toContain("commit one obsolete");
    expect(text).toContain("2 commits replaced by a later force push");
  });

  it("collapses obsolete commits in grouped order so the load-more count covers only visible entries", () => {
    const oldHead = "5555555555555555555555555555555555555555";
    const newHead = "8888888888888888888888888888888888888888";
    const obsoleteCommits = [5, 4, 3, 2, 1].map((n) =>
      makeEvent({
        ID: n,
        EventType: "commit",
        Summary: String(n).repeat(40),
        Body: `old commit ${n} before rebase`,
        CreatedAt: `2024-06-01T10:0${n}:00Z`,
        MetadataJSON: JSON.stringify({ commit_order_key: n, obsolete: true }),
      }),
    );
    const events = [
      makeEvent({
        ID: 9,
        EventType: "force_push",
        Author: "alice",
        Summary: "5555555 -> 8888888",
        CreatedAt: "2024-06-01T12:00:00Z",
        MetadataJSON: JSON.stringify({ before_sha: oldHead, after_sha: newHead }),
      }),
      makeEvent({
        ID: 8,
        EventType: "commit",
        Summary: newHead,
        Body: "new commit 8 after rebase",
        CreatedAt: "2024-06-01T10:08:00Z",
        MetadataJSON: JSON.stringify({ commit_order_key: 8 }),
      }),
      makeEvent({
        ID: 7,
        EventType: "commit",
        Summary: "7777777777777777777777777777777777777777",
        Body: "new commit 7 after rebase",
        CreatedAt: "2024-06-01T10:07:00Z",
        MetadataJSON: JSON.stringify({ commit_order_key: 7 }),
      }),
      ...obsoleteCommits,
    ];

    for (const activityViewMode of ["normal", "compact"] as const) {
      renderTimeline({
        props: { events, activityViewMode, initialEntryLimit: 2, itemIdentity: "github:acme/widget#42" },
      });
      expect(screen.getByRole("button", { name: "Show 2 more" })).toBeTruthy();
      cleanup();

      const { container } = renderTimeline({ props: { events, activityViewMode } });
      const text = container.textContent ?? "";
      expect(text).toContain("new commit 8 after rebase");
      expect(text).toContain("5 commits replaced by a later force push");
      expect(text).not.toContain("old commit 3 before rebase");
      cleanup();
    }
  });

  it("ignores the obsolete flag outside commit events and non-boolean values", () => {
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 3,
            EventType: "commit",
            Summary: "3333333333333333333333333333333333333333",
            Body: "commit with boolean obsolete value",
            CreatedAt: "2024-06-01T10:03:00Z",
            MetadataJSON: JSON.stringify({ obsolete: true }),
          }),
          makeEvent({
            ID: 2,
            EventType: "issue_comment",
            Summary: "",
            Body: "a plain comment claiming to be obsolete",
            CreatedAt: "2024-06-01T10:02:00Z",
            MetadataJSON: JSON.stringify({ obsolete: true }),
          }),
          makeEvent({
            ID: 1,
            EventType: "commit",
            Summary: "1111111111111111111111111111111111111111",
            Body: "commit with non-boolean obsolete value",
            CreatedAt: "2024-06-01T10:01:00Z",
            MetadataJSON: JSON.stringify({ obsolete: "yes" }),
          }),
        ],
        timelineOrder: "chronological",
      },
    });

    const text = container.textContent ?? "";
    expect(text).not.toContain("commit with boolean obsolete value");
    expect(text).toContain("1 commit replaced by a later force push");
    expect(text).toContain("a plain comment claiming to be obsolete");
    expect(text).toContain("commit with non-boolean obsolete value");
  });

  it("expands collapsed obsolete commits on demand in strict date order", async () => {
    const oldHead = "cccccccccccccccccccccccccccccccccccccccc";
    const newHead = "ffffffffffffffffffffffffffffffffffffffff";
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 7,
            EventType: "force_push",
            Author: "alice",
            Summary: "ccccccc -> fffffff",
            CreatedAt: "2024-06-01T12:00:00Z",
            MetadataJSON: JSON.stringify({
              before_sha: oldHead,
              after_sha: newHead,
            }),
          }),
          makeEvent({
            ID: 6,
            EventType: "commit",
            Summary: newHead,
            Body: "new C3 after rebase",
            CreatedAt: "2024-06-01T10:03:00Z",
          }),
          makeEvent({
            ID: 3,
            EventType: "commit",
            Summary: oldHead,
            Body: "old C3 before rebase",
            CreatedAt: "2024-06-01T10:02:00Z",
            MetadataJSON: JSON.stringify({ obsolete: true }),
          }),
          makeEvent({
            ID: 2,
            EventType: "commit",
            Summary: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
            Body: "old C2 before rebase",
            CreatedAt: "2024-06-01T10:01:00Z",
            MetadataJSON: JSON.stringify({ obsolete: true }),
          }),
        ],
        timelineOrder: "chronological",
      },
    });

    const toggle = screen.getByRole("button", { name: /obsolete/i });
    expect(toggle.getAttribute("aria-expanded")).toBe("false");

    await fireEvent.click(toggle);

    const text = container.textContent ?? "";
    expect(text.indexOf("old C3 before rebase")).toBeLessThan(text.indexOf("old C2 before rebase"));
    expect(toggle.getAttribute("aria-expanded")).toBe("true");

    await fireEvent.click(toggle);
    expect(container.textContent ?? "").not.toContain("old C3 before rebase");
  });

  it("keeps strictly chronological order in compact view when timelineOrder is chronological", () => {
    const oldHead = "cccccccccccccccccccccccccccccccccccccccc";
    const newHead = "ffffffffffffffffffffffffffffffffffffffff";
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 7,
            EventType: "force_push",
            Author: "alice",
            Summary: "ccccccc -> fffffff",
            CreatedAt: "2024-06-01T12:00:00Z",
            MetadataJSON: JSON.stringify({
              before_sha: oldHead,
              after_sha: newHead,
            }),
          }),
          makeEvent({
            ID: 4,
            EventType: "issue_comment",
            Author: "bob",
            Body: "comment between commits and push",
            CreatedAt: "2024-06-01T11:00:00Z",
          }),
          makeEvent({
            ID: 6,
            EventType: "commit",
            Summary: newHead,
            Body: "new C3 after rebase",
            CreatedAt: "2024-06-01T10:03:00Z",
          }),
          makeEvent({
            ID: 3,
            EventType: "commit",
            Summary: oldHead,
            Body: "old C3 before rebase",
            CreatedAt: "2024-06-01T10:02:00Z",
            MetadataJSON: JSON.stringify({ obsolete: true }),
          }),
        ],
        activityViewMode: "compact",
        timelineOrder: "chronological",
      },
    });

    const text = container.textContent ?? "";
    expect(text.indexOf("ccccccc -> fffffff")).toBeLessThan(text.indexOf("comment between commits and push"));
    expect(text.indexOf("comment between commits and push")).toBeLessThan(text.indexOf("new C3 after rebase"));
    expect(text).toContain("1 commit replaced by a later force push");
    expect(text).not.toContain("old C3 before rebase");
  });

  it("orders force-push generations from commit ancestry even when database IDs are not generation order", () => {
    const oldHead = "cccccccccccccccccccccccccccccccccccccccc";
    const newHead = "ffffffffffffffffffffffffffffffffffffffff";
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 70,
            EventType: "force_push",
            Author: "alice",
            Summary: "ccccccc -> fffffff",
            CreatedAt: "2024-06-01T12:00:00Z",
            MetadataJSON: JSON.stringify({
              before_sha: oldHead,
              after_sha: newHead,
            }),
          }),
          makeEvent({
            ID: 20,
            EventType: "commit",
            Summary: newHead,
            Body: "new head after rebase despite lower database id",
            CreatedAt: "2024-06-01T10:03:00Z",
            MetadataJSON: JSON.stringify({ commit_order: 3 }),
          }),
          makeEvent({
            ID: 30,
            EventType: "commit",
            Summary: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
            Body: "new base after rebase despite lower database id",
            CreatedAt: "2024-06-01T10:02:00Z",
            MetadataJSON: JSON.stringify({ commit_order: 2 }),
          }),
          makeEvent({
            ID: 90,
            EventType: "commit",
            Summary: oldHead,
            Body: "old head before rebase with higher database id",
            CreatedAt: "2024-06-01T10:03:00Z",
            MetadataJSON: JSON.stringify({ commit_order: 1 }),
          }),
        ],
      },
    });

    const text = container.textContent ?? "";
    expect(text.indexOf("new head after rebase despite lower database id")).toBeLessThan(
      text.indexOf("ccccccc -> fffffff"),
    );
    expect(text.indexOf("new base after rebase despite lower database id")).toBeLessThan(
      text.indexOf("ccccccc -> fffffff"),
    );
    expect(text.indexOf("ccccccc -> fffffff")).toBeLessThan(
      text.indexOf("old head before rebase with higher database id"),
    );
  });

  it("orders force-push generations by stable commit keys when list positions collide", () => {
    const oldHead = "cccccccccccccccccccccccccccccccccccccccc";
    const newHead = "ffffffffffffffffffffffffffffffffffffffff";
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 70,
            EventType: "force_push",
            Author: "alice",
            Summary: "ccccccc -> fffffff",
            CreatedAt: "2024-06-01T12:00:00Z",
            MetadataJSON: JSON.stringify({
              before_sha: oldHead,
              after_sha: newHead,
            }),
          }),
          makeEvent({
            ID: 20,
            EventType: "commit",
            Summary: newHead,
            Body: "new head after same-length rebase",
            CreatedAt: "2024-06-01T10:03:00Z",
            MetadataJSON: JSON.stringify({ commit_order: 2, commit_order_key: 4 }),
          }),
          makeEvent({
            ID: 30,
            EventType: "commit",
            Summary: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
            Body: "new base after same-length rebase",
            CreatedAt: "2024-06-01T10:02:00Z",
            MetadataJSON: JSON.stringify({ commit_order: 1, commit_order_key: 3 }),
          }),
          makeEvent({
            ID: 90,
            EventType: "commit",
            Summary: oldHead,
            Body: "old head before same-length rebase",
            CreatedAt: "2024-06-01T10:03:00Z",
            MetadataJSON: JSON.stringify({ commit_order: 2, commit_order_key: 2 }),
          }),
        ],
      },
    });

    const text = container.textContent ?? "";
    expect(text.indexOf("new head after same-length rebase")).toBeLessThan(text.indexOf("ccccccc -> fffffff"));
    expect(text.indexOf("new base after same-length rebase")).toBeLessThan(text.indexOf("ccccccc -> fffffff"));
    expect(text.indexOf("ccccccc -> fffffff")).toBeLessThan(text.indexOf("old head before same-length rebase"));
  });

  it("keeps later commits in chronological order after force-push generations", () => {
    const oldHead = "cccccccccccccccccccccccccccccccccccccccc";
    const newHead = "ffffffffffffffffffffffffffffffffffffffff";
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 9,
            EventType: "commit",
            Summary: "9999999999999999999999999999999999999999",
            Body: "follow-up after force push",
            CreatedAt: "2024-06-01T14:00:00Z",
          }),
          makeEvent({
            ID: 8,
            EventType: "issue_comment",
            Summary: "",
            Body: "comment after force push",
            CreatedAt: "2024-06-01T13:00:00Z",
          }),
          makeEvent({
            ID: 7,
            EventType: "force_push",
            Author: "alice",
            Summary: "ccccccc -> fffffff",
            CreatedAt: "2024-06-01T12:00:00Z",
            MetadataJSON: JSON.stringify({
              before_sha: oldHead,
              after_sha: newHead,
            }),
          }),
          makeEvent({
            ID: 6,
            EventType: "commit",
            Summary: newHead,
            Body: "new head after rebase",
            CreatedAt: "2024-06-01T10:00:00Z",
          }),
          makeEvent({
            ID: 3,
            EventType: "commit",
            Summary: oldHead,
            Body: "old head before rebase",
            CreatedAt: "2024-06-01T10:00:00Z",
          }),
        ],
      },
    });

    const text = container.textContent ?? "";
    expect(text.indexOf("follow-up after force push")).toBeLessThan(text.indexOf("comment after force push"));
    expect(text.indexOf("comment after force push")).toBeLessThan(text.indexOf("new head after rebase"));
    expect(text.indexOf("new head after rebase")).toBeLessThan(text.indexOf("ccccccc -> fffffff"));
    expect(text.indexOf("ccccccc -> fffffff")).toBeLessThan(text.indexOf("old head before rebase"));
  });

  it("keeps consecutive force pushes between their commit generations", () => {
    const oldHead = "3333333333333333333333333333333333333333";
    const firstHead = "6666666666666666666666666666666666666666";
    const secondHead = "9999999999999999999999999999999999999999";
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 10,
            EventType: "force_push",
            Summary: "6666666 -> 9999999",
            CreatedAt: "2024-06-01T13:00:00Z",
            MetadataJSON: JSON.stringify({
              before_sha: firstHead,
              after_sha: secondHead,
            }),
          }),
          makeEvent({
            ID: 9,
            EventType: "commit",
            Summary: secondHead,
            Body: "second generation head",
            CreatedAt: "2024-06-01T10:03:00Z",
          }),
          makeEvent({
            ID: 7,
            EventType: "force_push",
            Summary: "3333333 -> 6666666",
            CreatedAt: "2024-06-01T12:00:00Z",
            MetadataJSON: JSON.stringify({
              before_sha: oldHead,
              after_sha: firstHead,
            }),
          }),
          makeEvent({
            ID: 6,
            EventType: "commit",
            Summary: firstHead,
            Body: "first generation head",
            CreatedAt: "2024-06-01T14:00:00Z",
          }),
          makeEvent({
            ID: 3,
            EventType: "commit",
            Summary: oldHead,
            Body: "original generation head",
            CreatedAt: "2024-06-01T10:03:00Z",
          }),
        ],
      },
    });

    const text = container.textContent ?? "";
    expect(text.indexOf("second generation head")).toBeLessThan(text.indexOf("6666666 -> 9999999"));
    expect(text.indexOf("6666666 -> 9999999")).toBeLessThan(text.indexOf("first generation head"));
    expect(text.indexOf("first generation head")).toBeLessThan(text.indexOf("3333333 -> 6666666"));
    expect(text.indexOf("3333333 -> 6666666")).toBeLessThan(text.indexOf("original generation head"));
  });

  it("keeps consecutive same-timestamp force pushes between their commit generations", () => {
    const oldHead = "3333333333333333333333333333333333333333";
    const firstHead = "6666666666666666666666666666666666666666";
    const secondHead = "9999999999999999999999999999999999999999";
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 10,
            EventType: "force_push",
            Summary: "6666666 -> 9999999",
            CreatedAt: "2024-06-01T12:00:00Z",
            MetadataJSON: JSON.stringify({
              before_sha: firstHead,
              after_sha: secondHead,
            }),
          }),
          makeEvent({
            ID: 9,
            EventType: "commit",
            Summary: secondHead,
            Body: "same timestamp second generation head",
            CreatedAt: "2024-06-01T10:03:00Z",
          }),
          makeEvent({
            ID: 7,
            EventType: "force_push",
            Summary: "3333333 -> 6666666",
            CreatedAt: "2024-06-01T12:00:00Z",
            MetadataJSON: JSON.stringify({
              before_sha: oldHead,
              after_sha: firstHead,
            }),
          }),
          makeEvent({
            ID: 6,
            EventType: "commit",
            Summary: firstHead,
            Body: "same timestamp first generation head",
            CreatedAt: "2024-06-01T14:00:00Z",
          }),
          makeEvent({
            ID: 3,
            EventType: "commit",
            Summary: oldHead,
            Body: "same timestamp original generation head",
            CreatedAt: "2024-06-01T10:03:00Z",
          }),
        ],
      },
    });

    const text = container.textContent ?? "";
    expect(text.indexOf("same timestamp second generation head")).toBeLessThan(text.indexOf("6666666 -> 9999999"));
    expect(text.indexOf("6666666 -> 9999999")).toBeLessThan(text.indexOf("same timestamp first generation head"));
    expect(text.indexOf("same timestamp first generation head")).toBeLessThan(text.indexOf("3333333 -> 6666666"));
    expect(text.indexOf("3333333 -> 6666666")).toBeLessThan(text.indexOf("same timestamp original generation head"));
  });

  it("preserves natural same-timestamp ordering for unrelated timeline events", () => {
    const oldHead = "3333333333333333333333333333333333333333";
    const firstHead = "6666666666666666666666666666666666666666";
    const secondHead = "9999999999999999999999999999999999999999";
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 10,
            EventType: "force_push",
            Summary: "6666666 -> 9999999",
            CreatedAt: "2024-06-01T12:00:00Z",
            MetadataJSON: JSON.stringify({
              before_sha: firstHead,
              after_sha: secondHead,
            }),
          }),
          makeEvent({
            ID: 9,
            EventType: "commit",
            Summary: secondHead,
            Body: "same timestamp natural second generation",
            CreatedAt: "2024-06-01T10:03:00Z",
          }),
          makeEvent({
            ID: 8,
            EventType: "issue_comment",
            Summary: "",
            Body: "same timestamp reviewer note",
            CreatedAt: "2024-06-01T12:00:00Z",
          }),
          makeEvent({
            ID: 7,
            EventType: "force_push",
            Summary: "3333333 -> 6666666",
            CreatedAt: "2024-06-01T12:00:00Z",
            MetadataJSON: JSON.stringify({
              before_sha: oldHead,
              after_sha: firstHead,
            }),
          }),
          makeEvent({
            ID: 6,
            EventType: "commit",
            Summary: firstHead,
            Body: "same timestamp natural first generation",
            CreatedAt: "2024-06-01T14:00:00Z",
          }),
          makeEvent({
            ID: 3,
            EventType: "commit",
            Summary: oldHead,
            Body: "same timestamp natural original generation",
            CreatedAt: "2024-06-01T10:03:00Z",
          }),
        ],
      },
    });

    const text = container.textContent ?? "";
    expect(text.indexOf("same timestamp natural second generation")).toBeLessThan(text.indexOf("6666666 -> 9999999"));
    expect(text.indexOf("6666666 -> 9999999")).toBeLessThan(text.indexOf("same timestamp reviewer note"));
    expect(text.indexOf("same timestamp reviewer note")).toBeLessThan(
      text.indexOf("same timestamp natural first generation"),
    );
    expect(text.indexOf("same timestamp natural first generation")).toBeLessThan(text.indexOf("3333333 -> 6666666"));
  });

  it("keeps same-timestamp unrelated events outside force-push boundary buckets", () => {
    const oldHead = "3333333333333333333333333333333333333333";
    const newHead = "6666666666666666666666666666666666666666";
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 15,
            EventType: "issue_comment",
            Summary: "",
            Body: "same timestamp reviewer note between IDs",
            CreatedAt: "2024-06-01T12:00:00Z",
          }),
          makeEvent({
            ID: 10,
            EventType: "commit",
            Summary: newHead,
            Body: "same timestamp generated commit below comment ID",
            CreatedAt: "2024-06-01T10:03:00Z",
          }),
          makeEvent({
            ID: 20,
            EventType: "force_push",
            Summary: "3333333 -> 6666666",
            CreatedAt: "2024-06-01T12:00:00Z",
            MetadataJSON: JSON.stringify({
              before_sha: oldHead,
              after_sha: newHead,
            }),
          }),
          makeEvent({
            ID: 5,
            EventType: "commit",
            Summary: oldHead,
            Body: "same timestamp original generation",
            CreatedAt: "2024-06-01T10:03:00Z",
          }),
        ],
      },
    });

    const text = container.textContent ?? "";
    expect(text.indexOf("same timestamp generated commit below comment ID")).toBeLessThan(
      text.indexOf("3333333 -> 6666666"),
    );
    expect(text.indexOf("3333333 -> 6666666")).toBeLessThan(text.indexOf("same timestamp reviewer note between IDs"));
    expect(text.indexOf("same timestamp reviewer note between IDs")).toBeLessThan(
      text.indexOf("same timestamp original generation"),
    );
  });

  it("uses hidden force-push events to order visible commit generations", () => {
    const oldHead = "3333333333333333333333333333333333333333";
    const newHead = "6666666666666666666666666666666666666666";
    const visibleEvents = [
      makeEvent({
        ID: 3,
        EventType: "commit",
        Summary: oldHead,
        Body: "visible old generation head",
        CreatedAt: "2024-06-01T11:00:00Z",
      }),
      makeEvent({
        ID: 6,
        EventType: "commit",
        Summary: newHead,
        Body: "visible new generation head",
        CreatedAt: "2024-06-01T10:00:00Z",
      }),
    ];
    const { container } = renderTimeline({
      props: {
        events: visibleEvents,
        orderingEvents: [
          ...visibleEvents,
          makeEvent({
            ID: 7,
            EventType: "force_push",
            Summary: "3333333 -> 6666666",
            CreatedAt: "2024-06-01T12:00:00Z",
            MetadataJSON: JSON.stringify({
              before_sha: oldHead,
              after_sha: newHead,
            }),
          }),
        ],
      },
    });

    const text = container.textContent ?? "";
    expect(text.indexOf("visible new generation head")).toBeLessThan(text.indexOf("visible old generation head"));
    expect(screen.queryByText("3333333 -> 6666666")).toBeNull();
  });

  it("falls back to after-sha when the old force-push anchor was never imported", () => {
    const missingOldHead = "3333333333333333333333333333333333333333";
    const newHead = "6666666666666666666666666666666666666666";
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 7,
            EventType: "force_push",
            Summary: "3333333 -> 6666666",
            CreatedAt: "2024-06-01T12:00:00Z",
            MetadataJSON: JSON.stringify({
              before_sha: missingOldHead,
              after_sha: newHead,
            }),
          }),
          makeEvent({
            ID: 6,
            EventType: "commit",
            Summary: newHead,
            Body: "fresh import new head",
            CreatedAt: "2024-06-01T10:02:00Z",
          }),
          makeEvent({
            ID: 5,
            EventType: "commit",
            Summary: "5555555555555555555555555555555555555555",
            Body: "fresh import earlier current commit",
            CreatedAt: "2024-06-01T10:01:00Z",
          }),
        ],
      },
    });

    const text = container.textContent ?? "";
    expect(text.indexOf("fresh import new head")).toBeLessThan(text.indexOf("3333333 -> 6666666"));
    expect(text.indexOf("fresh import earlier current commit")).toBeLessThan(text.indexOf("3333333 -> 6666666"));
  });

  it("orders fallback force-push boundaries after earlier anchored boundaries", () => {
    const originalHead = "3333333333333333333333333333333333333333";
    const firstHead = "6666666666666666666666666666666666666666";
    const missingSecondBefore = "8888888888888888888888888888888888888888";
    const secondHead = "9999999999999999999999999999999999999999";
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 10,
            EventType: "force_push",
            Summary: "8888888 -> 9999999",
            CreatedAt: "2024-06-01T13:00:00Z",
            MetadataJSON: JSON.stringify({
              before_sha: missingSecondBefore,
              after_sha: secondHead,
            }),
          }),
          makeEvent({
            ID: 9,
            EventType: "commit",
            Summary: secondHead,
            Body: "fallback second generation head",
            CreatedAt: "2024-06-01T10:03:00Z",
          }),
          makeEvent({
            ID: 7,
            EventType: "force_push",
            Summary: "3333333 -> 6666666",
            CreatedAt: "2024-06-01T12:00:00Z",
            MetadataJSON: JSON.stringify({
              before_sha: originalHead,
              after_sha: firstHead,
            }),
          }),
          makeEvent({
            ID: 6,
            EventType: "commit",
            Summary: firstHead,
            Body: "anchored first generation head",
            CreatedAt: "2024-06-01T14:00:00Z",
          }),
          makeEvent({
            ID: 3,
            EventType: "commit",
            Summary: originalHead,
            Body: "anchored original generation head",
            CreatedAt: "2024-06-01T10:03:00Z",
          }),
        ],
      },
    });

    const text = container.textContent ?? "";
    expect(text.indexOf("fallback second generation head")).toBeLessThan(text.indexOf("8888888 -> 9999999"));
    expect(text.indexOf("8888888 -> 9999999")).toBeLessThan(text.indexOf("anchored first generation head"));
    expect(text.indexOf("anchored first generation head")).toBeLessThan(text.indexOf("3333333 -> 6666666"));
    expect(text.indexOf("3333333 -> 6666666")).toBeLessThan(text.indexOf("anchored original generation head"));
  });

  it("renders system events as compact rows", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2024-06-01T16:00:00Z"));

    renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 1,
            EventType: "comment_deleted",
            Author: "maintainer",
            Summary: "deleted a comment from reviewer",
            MetadataJSON: JSON.stringify({
              deleted_comment_author: "reviewer",
            }),
          }),
          makeEvent({
            ID: 2,
            EventType: "renamed_title",
            Summary: `"Old" -> "New"`,
            MetadataJSON: JSON.stringify({
              previous_title: "Old",
              current_title: "New",
            }),
          }),
          makeEvent({
            ID: 3,
            EventType: "base_ref_changed",
            Summary: "main -> release",
            MetadataJSON: JSON.stringify({
              previous_ref_name: "main",
              current_ref_name: "release",
            }),
          }),
          makeEvent({
            ID: 4,
            EventType: "cross_referenced",
            Summary: "Referenced from other/repo#77",
            MetadataJSON: JSON.stringify({
              source_owner: "other",
              source_repo: "repo",
              source_number: 77,
              source_title: "Related bug",
              source_url: "https://github.com/other/repo/issues/77",
            }),
          }),
          makeEvent({
            ID: 5,
            EventType: "assigned",
            Author: "wesm",
            Summary: "self-assigned this",
            MetadataJSON: JSON.stringify({
              assignee: "wesm",
            }),
          }),
        ],
      },
    });

    expect(screen.queryByText("Comment deleted")).toBeNull();
    expect(screen.getByText("maintainer")).toBeTruthy();
    expect(screen.getByText("deleted a comment from reviewer")).toBeTruthy();
    const deletedSummary = screen.getByText("deleted a comment from reviewer");
    const deletedCard = deletedSummary.closest(".kit-comment-card");
    expect(deletedCard?.querySelector(".kit-card__eyebrow")).toBeNull();
    expect(deletedCard?.querySelector(".kit-card__title")?.textContent).toBe("maintainer");
    expect(deletedCard?.querySelector(".kit-card__meta")?.textContent).toBe("4h ago");
    expect(screen.getByText("Title changed")).toBeTruthy();
    expect(screen.getByText("Base changed")).toBeTruthy();
    expect(screen.getByText("Referenced")).toBeTruthy();
    expect(screen.getByText("Related bug other/repo#77")).toBeTruthy();
    expect(screen.queryByText("Assigned")).toBeNull();
    expect(screen.getByText("self-assigned this")).toBeTruthy();
    expect(document.querySelectorAll(".event--compact").length).toBe(5);
  });

  it("renders cross-repository events as internal item references when metadata identifies the source item", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2024-06-01T16:00:00Z"));

    renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 4,
            EventType: "cross_referenced",
            Summary: "Referenced from kenn-io/kit#1",
            CreatedAt: "2024-06-01T14:00:00Z",
            MetadataJSON: JSON.stringify({
              source_type: "PullRequest",
              source_owner: "kenn-io",
              source_repo: "kit",
              source_number: 1,
              source_title: "Add shared git tooling packages",
              source_url: "https://github.com/kenn-io/kit/pull/1",
            }),
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "kenn-io",
        repoName: "kenn-forge",
        repoPath: "kenn-io/kenn-forge",
      },
    });

    const link = screen.getByRole("link", {
      name: "Add shared git tooling packages kenn-io/kit#1",
    });
    const assert = expect.soft;
    assert(link.getAttribute("href")).toBe("/pulls/github/kenn-io/kit/1");
    assert(link.classList.contains("item-ref")).toBe(true);
    assert(link.getAttribute("target")).toBeNull();
    assert(link.getAttribute("rel")).toBeNull();
    assert(link.getAttribute("data-provider")).toBe("github");
    assert(link.getAttribute("data-platform-host")).toBe("github.com");
    assert(link.getAttribute("data-owner")).toBe("kenn-io");
    assert(link.getAttribute("data-name")).toBe("kit");
    assert(link.getAttribute("data-repo-path")).toBe("kenn-io/kit");
    assert(link.getAttribute("data-number")).toBe("1");
    assert(link.getAttribute("data-external-url")).toBe("https://github.com/kenn-io/kit/pull/1");
    assert(screen.getByText("2h ago")).toBeTruthy();
  });

  it.each([
    ["gitlab", "compact"],
    ["gitlab", "normal"],
    ["gl", "normal"],
  ] as const)("labels GitLab merge requests with ! for %s in %s mode", (provider, activityViewMode) => {
    renderTimeline({
      props: {
        provider,
        activityViewMode,
        events: [
          makeEvent({
            EventType: "cross_referenced",
            Summary: "Referenced from team/dev/tools#42",
            MetadataJSON: JSON.stringify({
              source_type: "PullRequest",
              source_owner: "team/dev",
              source_repo: "tools",
              source_number: 42,
              source_title: "Fix build",
            }),
          }),
        ],
      },
    });

    expect(screen.getByRole("link", { name: "Fix build team/dev/tools!42" })).toBeTruthy();
  });

  it("keeps compact cross-reference summaries navigable", () => {
    renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 4,
            EventType: "cross_referenced",
            Summary: "Referenced from kenn-io/kit#1",
            MetadataJSON: JSON.stringify({
              source_type: "PullRequest",
              source_owner: "kenn-io",
              source_repo: "kit",
              source_number: 1,
              source_title: "Add shared git tooling packages",
              source_url: "https://github.com/kenn-io/kit/pull/1",
            }),
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "kenn-io",
        repoName: "kenn-forge",
        repoPath: "kenn-io/kenn-forge",
        activityViewMode: "compact",
      },
    });

    const link = screen.getByRole("link", {
      name: "Add shared git tooling packages kenn-io/kit#1",
    });
    const assert = expect.soft;
    assert(link.closest(".event-card--compact-row")).toBeTruthy();
    assert(link.getAttribute("href")).toBe("/pulls/github/kenn-io/kit/1");
    assert(link.classList.contains("item-ref")).toBe(true);
    assert(link.getAttribute("target")).toBeNull();
    assert(link.getAttribute("rel")).toBeNull();
    assert(link.getAttribute("data-provider")).toBe("github");
    assert(link.getAttribute("data-platform-host")).toBe("github.com");
    assert(link.getAttribute("data-owner")).toBe("kenn-io");
    assert(link.getAttribute("data-name")).toBe("kit");
    assert(link.getAttribute("data-repo-path")).toBe("kenn-io/kit");
    assert(link.getAttribute("data-number")).toBe("1");
    assert(link.getAttribute("data-external-url")).toBe("https://github.com/kenn-io/kit/pull/1");
  });

  it("keeps external cross-reference links when item metadata is incomplete", () => {
    renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 4,
            EventType: "cross_referenced",
            Summary: "Referenced from kenn-io/kenn-forge#377",
            MetadataJSON: JSON.stringify({
              source_title: "external reference",
              source_url: "https://github.com/kenn-io/kenn-forge/pull/377",
            }),
          }),
        ],
        provider: "github",
        platformHost: "github.com",
      },
    });

    const link = screen.getByRole("link", {
      name: "external reference",
    });
    expect(link.getAttribute("href")).toBe("https://github.com/kenn-io/kenn-forge/pull/377");
    expect(link.classList.contains("item-ref")).toBe(false);
    expect(link.getAttribute("target")).toBe("_blank");
    expect(link.getAttribute("rel")).toBe("noopener noreferrer");
  });

  it("falls back to non-link cross-reference text when metadata is invalid", () => {
    renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 5,
            EventType: "cross_referenced",
            Summary: "Referenced from other/repo#77",
            MetadataJSON: "null",
          }),
          makeEvent({
            ID: 6,
            EventType: "cross_referenced",
            Summary: "Referenced from other/repo#78",
            MetadataJSON: JSON.stringify({
              source_title: "Related follow-up",
            }),
          }),
        ],
      },
    });

    expect(screen.getByText("Referenced from other/repo#77")).toBeTruthy();
    expect(screen.getByText("Related follow-up")).toBeTruthy();
    expect(document.querySelectorAll(".system-event-link").length).toBe(0);
  });

  it.each(["compact", "normal"] as const)(
    "links a transferred item to its destination in %s mode",
    (activityViewMode) => {
      renderTimeline({
        props: {
          activityViewMode,
          events: [
            makeEvent({
              EventType: "transferred",
              Author: "",
              Summary: "acme/other#3",
              MetadataJSON: JSON.stringify({
                source_type: "Issue",
                source_owner: "acme",
                source_repo: "other",
                source_number: 3,
                source_url: "https://github.com/acme/other/issues/3",
              }),
            }),
          ],
          provider: "github",
          platformHost: "github.com",
        },
      });

      expect(screen.getByText("Transferred to")).toBeTruthy();
      const link = screen.getByRole("link", { name: "acme/other#3" });
      expect(link.getAttribute("href")).toBe("/issues/github/acme/other/3");
      if (activityViewMode === "compact") {
        // The row is a fixed column grid; the fifth column is the flexible one.
        const summaryCell = link.closest(".compact-event-summary")!;
        expect([...summaryCell.parentElement!.children].indexOf(summaryCell)).toBe(4);
      }
      expect(screen.queryByText("Unknown")).toBeNull();
    },
  );

  it("shows filtered empty copy when filters hide all events", () => {
    renderTimeline({
      props: {
        events: [],
        filtered: true,
      },
    });

    expect(screen.getByText("No activity matches the current filters")).toBeTruthy();
  });

  it("keeps comment actions available in compact activity rows", () => {
    renderTimeline({
      props: {
        activityViewMode: "compact",
        events: [
          makeEvent({
            Body: "Compact comment",
            DirectURL: "https://github.com/acme/widget/pull/7#issuecomment-44",
            EventType: "issue_comment",
            PlatformID: 44,
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        onEditComment: vi.fn(),
        onDeleteComment: vi.fn(),
      },
    });

    expect(screen.getByRole("button", { name: "Edit comment" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Delete comment" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Copy direct link" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Copy comment" })).toBeTruthy();
  });

  it("adds a reaction from a conversation comment's action menu and stays busy until it settles", async () => {
    const onReactToComment = vi.fn<ReactToComment>();
    renderTimeline({
      props: {
        events: [
          makeEvent({ Body: "Looks good", EventType: "issue_comment", PlatformID: 44 }),
          makeEvent({ ID: 2, Body: "Another comment", EventType: "issue_comment", PlatformID: 45 }),
        ],
        onReactToComment,
      },
    });

    const triggers = screen.getAllByRole("button", { name: "Add reaction" });
    const trigger = triggers[0]!;
    const otherTrigger = triggers[1]!;
    await fireEvent.click(trigger);
    const menu = screen.getByRole("menu", { name: "Reactions" });
    const names = ["Thumbs up", "Thumbs down", "Laugh", "Hooray", "Confused", "Heart", "Rocket", "Eyes"];
    expect(within(menu).getAllByRole("menuitem")).toHaveLength(names.length);
    for (const name of names) expect(within(menu).getByRole("menuitem", { name })).toBeTruthy();

    await fireEvent.click(within(menu).getByRole("menuitem", { name: "Rocket" }));

    expect(onReactToComment).toHaveBeenCalledTimes(1);
    const [event, content, callbacks] = onReactToComment.mock.calls[0]!;
    expect(event).toMatchObject({ PlatformID: 44 });
    expect(content).toBe("rocket");
    expect(screen.queryByRole("menu", { name: "Reactions" })).toBeNull();
    await waitFor(() => expect(document.activeElement).toBe(trigger));
    await fireEvent.click(otherTrigger);
    await fireEvent.click(
      within(screen.getByRole("menu", { name: "Reactions" })).getByRole("menuitem", { name: "Eyes" }),
    );
    const [otherEvent, , otherCallbacks] = onReactToComment.mock.calls[1]!;
    expect(otherEvent).toMatchObject({ PlatformID: 45 });
    expect(trigger.getAttribute("aria-disabled")).toBe("true");
    await fireEvent.click(trigger);
    expect(screen.queryByRole("menu", { name: "Reactions" })).toBeNull();

    callbacks.onSettled?.();
    await waitFor(() => expect(trigger.getAttribute("aria-disabled")).not.toBe("true"));
    expect(otherTrigger.getAttribute("aria-disabled")).toBe("true");
    otherCallbacks.onSettled?.();
    await waitFor(() => expect(otherTrigger.getAttribute("aria-disabled")).not.toBe("true"));
  });

  it("offers reactions in compact rows but not for review comments or without a handler", () => {
    const { unmount } = renderTimeline({
      props: {
        activityViewMode: "compact",
        events: [
          makeEvent({ ID: 1, Body: "Compact comment", EventType: "issue_comment", PlatformID: 44 }),
          makeEvent({ ID: 2, Body: "Inline note", EventType: "review_comment", PlatformID: 45 }),
        ],
        onReactToComment: vi.fn(),
      },
    });
    expect(screen.getAllByRole("button", { name: "Add reaction" })).toHaveLength(1);
    unmount();

    renderTimeline({
      props: {
        events: [makeEvent({ Body: "No reactions here", EventType: "issue_comment", PlatformID: 44 })],
        onReactToComment: undefined,
      },
    });
    expect(screen.queryByRole("button", { name: "Add reaction" })).toBeNull();
  });

  it("reveals detail-card actions on hover, focus, and touch without hiding commit SHAs", () => {
    const hiddenActions = findCompiledStyleRule(
      ".event-timeline .kit-comment-card:not(.event-card--commit) .kit-card__actions",
      [":hover", ":focus-within"],
    );

    expect(hiddenActions.getPropertyValue("opacity")).toBe("0");
    expect(hiddenActions.getPropertyValue("pointer-events")).toBe("none");
    expect(findCompiledStyleRule(":hover .kit-card__actions").getPropertyValue("opacity")).toBe("1");
    expect(findCompiledStyleRule(":focus-within .kit-card__actions").getPropertyValue("opacity")).toBe("1");

    const style = document.createElement("style");
    style.textContent = compiledCss;
    document.head.appendChild(style);
    const touchMedia = Array.from(style.sheet?.cssRules ?? []).find(
      (rule): rule is CSSMediaRule =>
        "conditionText" in rule && rule.conditionText === "(hover: none), (pointer: coarse)",
    );
    const touchActions = Array.from(touchMedia?.cssRules ?? []).find(
      (rule): rule is CSSStyleRule =>
        "selectorText" in rule &&
        typeof rule.selectorText === "string" &&
        rule.selectorText.includes(".event-timeline") &&
        rule.selectorText.includes(":not(.event-card--commit)"),
    );

    expect(touchActions?.style.opacity).toBe("1");
    expect(touchActions?.style.pointerEvents).toBe("auto");
  });

  it("opens the editor when editing a collapsed compact comment", async () => {
    renderTimeline({
      props: {
        activityViewMode: "compact",
        events: [
          makeEvent({
            Body: "Compact comment",
            EventType: "issue_comment",
            PlatformID: 44,
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        onEditComment: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Edit comment" }));

    expect(screen.getByRole("button", { name: /save/i })).toBeTruthy();
    expect(screen.getByRole("button", { name: /cancel/i })).toBeTruthy();
    await waitFor(() => expect(document.activeElement?.classList.contains("comment-editor-input")).toBe(true));
  });

  // jsdom has no layout API for ProseMirror's selection scrolling.
  function stubRangeLayout(): void {
    for (const [name, value] of Object.entries({
      getClientRects: () => [],
      getBoundingClientRect: () => new DOMRect(),
    })) {
      const descriptor = Object.getOwnPropertyDescriptor(Range.prototype, name);
      Object.defineProperty(Range.prototype, name, { configurable: true, value });
      onTestFinished(() => {
        if (descriptor) Object.defineProperty(Range.prototype, name, descriptor);
        else Reflect.deleteProperty(Range.prototype, name);
      });
    }
  }

  async function typeComment(container: HTMLElement, text: string): Promise<HTMLElement> {
    const editor = container.querySelector<HTMLElement>(".comment-editor-input")!;
    editor.focus();
    editor.innerHTML = `<p>${text}</p>`;
    await fireEvent.input(editor);
    // Let ProseMirror's DOM observer publish the edited content before sending.
    await new Promise((resolve) => setTimeout(resolve, 0));
    return editor;
  }

  it.each(["Edit comment", "Reply"] as const)("sends indented code from %s as written", async (action) => {
    stubRangeLayout();
    const onEditComment = vi.fn();
    const replyToDiscussion = vi.fn();
    const { container } = renderTimeline({
      props: {
        events: [
          makeReviewThreadEvent({ ID: 1, Body: "Root comment" }),
          makeEvent({ ID: 2, Body: "Old text", EventType: "issue_comment", PlatformID: 44 }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        canReplyToThreads: true,
        onEditComment,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            detail: { replyToDiscussion, getDetailError: vi.fn() },
            diff: makeDiffStore(),
            diffReviewDraft: { setRouteContext: vi.fn(), isSubmitting: () => false },
          },
        ],
      ]),
    });

    const open =
      action === "Reply"
        ? container.querySelector<HTMLButtonElement>(".thread-reply-action--inline")!
        : screen.getByRole("button", { name: action });
    await fireEvent.click(open);
    const editor = await typeComment(container, "    trace = true");
    await fireEvent.keyDown(editor, { key: "Enter", ctrlKey: true, metaKey: true });

    const send = action === "Reply" ? replyToDiscussion : onEditComment;
    await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
    expect(send.mock.calls[0]).toContain("    trace = true");
  });

  describe.each(["Edit comment", "Reply"] as const)("unsent text from %s", (action) => {
    let sends: MutationCallbacks[];
    let props: EventTimelineTestProps;
    let view: ReturnType<typeof renderTimeline>;

    beforeEach(() => {
      localStorage.clear();
      sends = [];
      stubRangeLayout();
      mount();
    });
    afterEach(() => localStorage.clear());

    function mount(shown?: PREvent[]): void {
      const send = (...args: unknown[]) => void sends.push(args.at(-1) as MutationCallbacks);
      const thread = makeReviewThreadEvent({ ID: 1, Body: "Root comment" });
      const events =
        shown ??
        (action === "Reply"
          ? [thread, makeReviewThreadEvent({ ID: 2, diff_thread: { ...thread.diff_thread!, id: "thread-2" } })]
          : [44, 45].map((id) => makeEvent({ ID: id, Body: "Old text", EventType: "issue_comment", PlatformID: id })));
      props = {
        events,
        provider: "github",
        platformHost: "github.com",
        repositoryKey: { kind: "id", id: 2864 },
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        itemType: "pull",
        canReplyToThreads: true,
        onEditComment: send,
      };
      view = renderTimeline({
        props,
        context: new Map([
          [
            STORES_KEY,
            {
              detail: { replyToDiscussion: send, getDetailError: vi.fn() },
              diff: makeDiffStore(),
              diffReviewDraft: { setRouteContext: vi.fn(), isSubmitting: () => false },
            },
          ],
        ]),
      });
    }

    function remount(): void {
      view.unmount();
      mount();
    }

    const openers = () =>
      view.container.querySelectorAll<HTMLButtonElement>(
        action === "Reply" ? ".thread-reply-action--inline" : '[aria-label="Edit comment"]',
      );
    const editors = () =>
      Array.from(view.container.querySelectorAll(".comment-editor-input"), (editor) => editor.textContent);
    const submit = () => fireEvent.click(view.container.querySelector<HTMLButtonElement>(".edit-action--primary")!);

    it("comes back on its own thread or comment when the timeline is rebuilt", async () => {
      await fireEvent.click(openers()[0]!);
      await typeComment(view.container, "half a thought");

      remount();
      await waitFor(() => expect(editors()).toEqual(["half a thought"]));
      await fireEvent.click(openers()[1]!);
      await waitFor(() => expect(editors()).toEqual([action === "Reply" ? "" : "Old text"]));
      await fireEvent.click(openers()[0]!);
      await waitFor(() => expect(editors()).toEqual(["half a thought"]));
    });

    it("stays after a failed send and is gone after a successful one", async () => {
      await fireEvent.click(openers()[0]!);
      await typeComment(view.container, "half a thought");
      await submit();
      view.unmount();
      sends[0]!.onSettled?.();
      await waitFor(() => expect(Object.values(localStorage).join()).toContain("half a thought"));
      mount();
      await waitFor(() => expect(editors()).toEqual(["half a thought"]));

      await submit();
      sends[1]!.onSuccess?.();
      sends[1]!.onSettled?.();
      await waitFor(() => expect(editors()).toEqual([]));
      remount();
      expect(editors()).toEqual([]);
    });

    it.each(["sent", "cancelled"])("closes in a second pane once it is %s in the first", async (outcome) => {
      const first = view;
      await fireEvent.click(openers()[0]!);
      mount();
      await fireEvent.click(openers()[0]!);
      await typeComment(first.container, "half a thought");
      await waitFor(() => expect(editors()).toEqual(["half a thought"]));

      const [send, cancel] = first.container.querySelectorAll<HTMLButtonElement>(".edit-action");
      await fireEvent.click(outcome === "sent" ? send! : cancel!);
      sends[0]?.onSuccess?.();
      sends[0]?.onSettled?.();
      await waitFor(() => expect(editors()).toEqual([]));
    });

    it("does not come back when it was sent elsewhere while the filter hid it", async () => {
      await fireEvent.click(openers()[0]!);
      await typeComment(view.container, "half a thought");
      const filtered = view;
      const allProps = props;
      mount();
      await waitFor(() => expect(editors()).toEqual(["half a thought"]));
      await filtered.rerender({ ...allProps, events: [], orderingEvents: allProps.events });

      await submit();
      sends[0]!.onSuccess?.();
      sends[0]!.onSettled?.();
      await waitFor(() => expect(editors()).toEqual([]));
      await filtered.rerender(allProps);
      expect(filtered.container.querySelectorAll(".event-body").length).toBeGreaterThan(0);
      expect(filtered.container.querySelector(".comment-editor-input")).toBeNull();
    });

    if (action === "Edit comment") {
      it("reopens on the comment, not on a review with the same provider ID", async () => {
        await fireEvent.click(openers()[0]!);
        await typeComment(view.container, "half a thought");
        view.unmount();
        mount([
          makeEvent({ ID: 90, Body: "Review text", EventType: "review", PlatformID: 44 }),
          makeEvent({ ID: 44, Body: "Old text", EventType: "issue_comment", PlatformID: 44 }),
        ]);
        await waitFor(() => expect(editors()).toEqual(["half a thought"]));
        expect(view.container.textContent).toContain("Review text");
      });

      it("reopens only when comments can be edited", async () => {
        await fireEvent.click(openers()[0]!);
        await typeComment(view.container, "half a thought");
        view.unmount();
        const { onEditComment, ...readOnly } = props;
        view = renderTimeline({ props: readOnly });
        await waitFor(() => expect(view.container.textContent).toContain("Old text"));
        expect(view.container.querySelector(".edit-panel")).toBeNull();
        await view.rerender({ ...readOnly, onEditComment });
        await waitFor(() => expect(editors()).toEqual(["half a thought"]));
      });
    }
  });

  it.each([
    ["empty", ""],
    ["whitespace-only", "   "],
  ])("opens the editor for an %s compact comment", async (_label, body) => {
    renderTimeline({
      props: {
        activityViewMode: "compact",
        events: [
          makeEvent({
            Body: body,
            EventType: "issue_comment",
            PlatformID: 44,
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        onEditComment: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Edit comment" }));

    expect(document.querySelector(".compact-expanded-content .comment-editor-input")).toBeTruthy();
    expect(screen.getByRole("button", { name: /save/i })).toBeTruthy();
    expect(screen.getByRole("button", { name: /cancel/i })).toBeTruthy();
  });

  it("keeps comment actions available on threaded replies", () => {
    const { container } = renderTimeline({
      props: {
        events: [
          makeEvent({
            ID: 2,
            Body: "Reply body",
            DirectURL: "https://github.com/acme/widget/pull/7#issuecomment-45",
            EventType: "issue_comment",
            PlatformID: 45,
            ThreadID: "discussion-1",
            CreatedAt: "2024-06-01T12:01:00Z",
          }),
          makeEvent({
            ID: 1,
            Body: "Root body",
            DirectURL: "https://github.com/acme/widget/pull/7#issuecomment-44",
            EventType: "issue_comment",
            PlatformID: 44,
            ThreadID: "discussion-1",
            CreatedAt: "2024-06-01T12:00:00Z",
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        onEditComment: vi.fn(),
        onDeleteComment: vi.fn(),
      },
    });

    const reply = container.querySelector<HTMLElement>(".thread-reply-content");
    expect(reply).not.toBeNull();
    const replyActions = within(reply!);
    expect(replyActions.getByRole("button", { name: "Edit comment" })).toBeTruthy();
    expect(replyActions.getByRole("button", { name: "Delete comment" })).toBeTruthy();
    expect(replyActions.getByRole("button", { name: "Copy direct link" })).toBeTruthy();
    expect(replyActions.getByRole("button", { name: "Copy comment" })).toBeTruthy();
  });

  it("shows inline edit controls for editable issue comments", async () => {
    renderTimeline({
      props: {
        events: [
          makeEvent({
            Body: "Original comment",
            EventType: "issue_comment",
            PlatformID: 44,
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        onEditComment: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Edit comment" }));

    expect(screen.getByRole("button", { name: /save/i })).toBeTruthy();
    expect(screen.getByRole("button", { name: /cancel/i })).toBeTruthy();
  });

  it("hides inline edit controls when comment editing is unavailable", () => {
    renderTimeline({
      props: {
        events: [
          makeEvent({
            Body: "Original comment",
            EventType: "issue_comment",
            PlatformID: 44,
          }),
        ],
        repoOwner: "acme",
        repoName: "widget",
        onEditComment: undefined,
      },
    });

    expect(screen.queryByRole("button", { name: "Edit comment" })).toBeNull();
  });

  it.each([
    { platformHost: undefined, shown: "Cat Ruiz" },
    { platformHost: "bitbucket.example.com", shown: "cruiz" },
  ])(
    "shows the Bitbucket comment author for host $platformHost in the timeline and delete dialog",
    async ({ platformHost, shown }) => {
      renderTimeline({
        props: {
          provider: "bitbucket",
          platformHost,
          events: [
            makeEvent({
              Author: "cruiz",
              AuthorDisplayName: "Cat Ruiz",
              Body: "Looks good",
              EventType: "issue_comment",
              PlatformID: 44,
            }),
          ],
          onDeleteComment: vi.fn(),
        },
      });

      expect(screen.getByText(shown)).toBeTruthy();
      await fireEvent.click(screen.getByRole("button", { name: "Delete comment" }));
      expect(screen.getByRole("dialog", { name: "Delete comment?" }).textContent).toContain(shown);
    },
  );

  it("keeps the delete dialog's excerpt from splitting a character", async () => {
    renderTimeline({
      props: {
        events: [makeEvent({ Body: `${"a".repeat(158)}👩‍💻 and more`, EventType: "issue_comment", PlatformID: 44 })],
        onDeleteComment: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Delete comment" }));
    const dialog = screen.getByRole("dialog", { name: "Delete comment?" });
    expect(dialog.textContent).toContain(`${"a".repeat(158)}…`);
  });

  it("confirms comment deletion with author and excerpt before calling the provider", async () => {
    const onDeleteComment = vi.fn().mockResolvedValue(null);
    renderTimeline({
      props: {
        events: [
          makeEvent({
            Author: "alice",
            Body: "Remove this detailed comment after confirming the target.",
            EventType: "issue_comment",
            PlatformID: 44,
          }),
        ],
        onDeleteComment,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Delete comment" }));

    const dialog = screen.getByRole("dialog", { name: "Delete comment?" });
    expect(getStackDepth()).toBe(1);
    expect(dialog.textContent).toContain("alice");
    expect(dialog.textContent).toContain("Remove this detailed comment");
    expect(onDeleteComment).not.toHaveBeenCalled();

    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(onDeleteComment).not.toHaveBeenCalled();
    expect(screen.queryByRole("dialog", { name: "Delete comment?" })).toBeNull();
    expect(getStackDepth()).toBe(0);
  });

  it("submits comment deletion once and closes after success", async () => {
    let finishDelete: () => void = () => {};
    const onDeleteComment = vi.fn<DeleteComment>((_event, callbacks) => {
      finishDelete = () => {
        callbacks.onSuccess();
        callbacks.onSettled();
      };
    });
    const comment = makeEvent({ Body: "Delete me", EventType: "issue_comment", PlatformID: 44 });
    renderTimeline({ props: { events: [comment], onDeleteComment } });

    await fireEvent.click(screen.getByRole("button", { name: "Delete comment" }));
    await fireEvent.click(screen.getByRole("button", { name: "Delete" }));

    expect(onDeleteComment).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("button", { name: "Deleting..." }).getAttribute("aria-disabled")).toBe("true");

    finishDelete();
    await waitFor(() => {
      expect(screen.queryByRole("dialog", { name: "Delete comment?" })).toBeNull();
    });
  });

  it("keeps the confirmation open with the provider error after deletion fails", async () => {
    const onDeleteComment = vi.fn<DeleteComment>((_event, callbacks) => {
      callbacks.onFailure("provider denied deletion");
      callbacks.onSettled();
    });
    renderTimeline({
      props: {
        events: [makeEvent({ Body: "Keep me", EventType: "issue_comment", PlatformID: 44 })],
        onDeleteComment,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Delete comment" }));
    await fireEvent.click(screen.getByRole("button", { name: "Delete" }));

    await waitFor(() => {
      expect(screen.getByText("provider denied deletion")).toBeTruthy();
    });
    expect(screen.getByRole("dialog", { name: "Delete comment?" })).toBeTruthy();
  });

  it("keeps the confirmation open until the Effect command settles", async () => {
    const onDeleteComment = vi.fn<DeleteComment>(() => {});
    renderTimeline({
      props: {
        events: [makeEvent({ Body: "Keep me", EventType: "issue_comment", PlatformID: 44 })],
        onDeleteComment,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Delete comment" }));
    await fireEvent.click(screen.getByRole("button", { name: "Delete" }));

    expect(screen.getByRole("button", { name: "Deleting..." }).getAttribute("aria-disabled")).toBe("true");
    expect(screen.getByRole("dialog", { name: "Delete comment?" })).toBeTruthy();
  });

  it("hides comment deletion when the callback is unavailable", () => {
    renderTimeline({
      props: {
        events: [makeEvent({ Body: "Keep me", EventType: "issue_comment", PlatformID: 44 })],
        onDeleteComment: undefined,
      },
    });

    expect(screen.queryByRole("button", { name: "Delete comment" })).toBeNull();
  });

  it("copies a direct comment link when the event exposes one", async () => {
    renderTimeline({
      props: {
        events: [
          makeEvent({
            Body: "Original comment",
            DirectURL: "https://github.com/acme/widget/pull/7#issuecomment-44",
            EventType: "issue_comment",
            PlatformID: 44,
          }),
        ],
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Copy direct link" }));

    await waitFor(() => {
      expect(copyToClipboard).toHaveBeenCalledWith("https://github.com/acme/widget/pull/7#issuecomment-44");
    });
  });

  it("does not render a direct link action for comments without a direct URL", () => {
    renderTimeline({
      props: {
        events: [
          makeEvent({
            Body: "Original comment",
            EventType: "issue_comment",
            PlatformID: 44,
          }),
        ],
      },
    });

    expect(screen.queryByRole("button", { name: "Copy direct link" })).toBeNull();
  });

  it("shows review thread diff context and exposes a jump action", async () => {
    const jumpToReviewThread = vi.fn();
    const diff = makeDiffStore();

    const { container } = renderTimeline({
      props: {
        events: [makeReviewThreadEvent()],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        jumpToReviewThread,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            diff,
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
          },
        ],
      ]),
    });

    expect(screen.getByText("src/review.ts:10-11")).toBeTruthy();
    await expectPierreTimelineText(/client\.publishThreads\(\);/);
    expect(container.querySelector(".kit-card__actions")).toBeTruthy();
    expect(container.querySelector(".event-body-wrap--with-thread .event-actions")).toBeNull();

    const threadedActions = findCompiledStyleRule(".event-body-wrap--with-thread");
    expect(threadedActions.getPropertyValue("display")).toBe("flow-root");

    await fireEvent.click(screen.getByRole("button", { name: "Jump to diff" }));

    expect(jumpToReviewThread).toHaveBeenCalledWith(
      expect.objectContaining({
        id: "thread-1",
        path: "src/review.ts",
      }),
    );
  });

  it("quotes review thread snippet paths before building synthetic patch text", async () => {
    const path = "src/review.ts\n--- a/forged.ts\n+++ b/forged.ts";
    const diff = makeDiffStore({
      getDiff: () => ({
        stale: false,
        whitespace_only_count: 0,
        files: [
          {
            path,
            old_path: path,
            status: "modified",
            is_binary: false,
            is_whitespace_only: false,
            is_generated: false,
            patch: "",
            additions: 1,
            deletions: 0,
            hunks: [
              {
                old_start: 9,
                old_count: 1,
                new_start: 9,
                new_count: 2,
                lines: [
                  {
                    type: "context",
                    old_num: 9,
                    new_num: 9,
                    content: "const client = setup();",
                  },
                  {
                    type: "add",
                    new_num: 10,
                    content: "client.publishThreads();",
                  },
                ],
              },
            ],
          },
        ],
      }),
    });

    renderTimeline({
      props: {
        events: [
          makeReviewThreadEvent({
            diff_thread: {
              id: "thread-1",
              path,
              side: "right",
              start_side: "right",
              start_line: 10,
              line: 10,
              new_line: 10,
              line_type: "add",
              body: "Please keep this setup explicit.",
              author_login: "alice",
              resolved: false,
              can_resolve: true,
              created_at: "2024-06-01T12:00:00Z",
              updated_at: "2024-06-01T12:00:00Z",
            },
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            diff,
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
          },
        ],
      ]),
    });

    await expectPierreTimelineText(/client\.publishThreads\(\);/);
  });

  it("shows a reply composer for review threads when thread replies are available", async () => {
    const { container } = renderTimeline({
      props: {
        events: [makeReviewThreadEvent()],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        canReplyToThreads: true,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            detail: {
              replyToDiscussion: vi.fn().mockResolvedValue(true),
              getDetailError: vi.fn(),
            },
            diff: makeDiffStore(),
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
          },
        ],
      ]),
    });

    expect(container.querySelector(".event-card--reply-inline")).toBeTruthy();
    expect(container.querySelector(".thread-controls--reply-only")).toBeNull();
    expect(container.querySelector(".thread-reply-action--inline")).toBeTruthy();

    const inlineReplyCard = findCompiledStyleRule(".event-card--reply-inline");
    expect(inlineReplyCard.getPropertyValue("display")).toBe("flow-root");

    const inlineReplyBody = findCompiledStyleRule(".event-body--with-inline-reply");
    expect(inlineReplyBody.getPropertyValue("display")).toBe("block");

    const inlineReplyFloat = findCompiledStyleRule(".event-body--with-inline-reply .thread-reply-inline-float");
    expect(inlineReplyFloat.getPropertyValue("float")).toBe("right");
    expect(inlineReplyFloat.getPropertyValue("clear")).toBe("right");
    expect(inlineReplyFloat.getPropertyValue("margin-left")).toBe("var(--focus-detail-space-sm, 10px)");

    const inlineReplyAction = findCompiledStyleRule(".event-body--with-inline-reply .thread-reply-action--inline");
    expect(inlineReplyAction.getPropertyValue("display")).toBe("inline-flex");
    expect(inlineReplyAction.getPropertyValue("color")).toBe("var(--text-secondary)");

    await fireEvent.click(screen.getByRole("button", { name: "Reply" }));

    expect(screen.getByRole("button", { name: /cancel/i })).toBeTruthy();
    expect(screen.getAllByRole("button", { name: "Reply" })).toHaveLength(2);
  });

  it("does not expose replies when a timeline item lacks a local review thread", () => {
    renderTimeline({
      props: {
        events: [
          makeEvent({
            EventType: "review_comment",
            Body: "Provider thread without local diff metadata",
            ThreadID: "PRRT_provider_thread",
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        canReplyToThreads: true,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            detail: {
              replyToDiscussion: vi.fn().mockResolvedValue(true),
              getDetailError: vi.fn(),
            },
            diff: makeDiffStore(),
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
          },
        ],
      ]),
    });

    expect(screen.queryByRole("button", { name: "Reply" })).toBeNull();
  });

  it("does not show newer code under a comment on an older head", () => {
    const loaded = { ...(makeDiffStore().getDiff() as DiffResult), diff_head_sha: "newer-head" };
    const { container } = renderTimeline({
      props: {
        events: [
          makeReviewThreadEvent({
            diff_thread: { ...makeReviewThreadEvent().diff_thread!, diff_head_sha: "reviewed-head" },
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            diff: makeDiffStore({ getDiff: () => loaded }),
            diffReviewDraft: { setRouteContext: vi.fn(), isSubmitting: () => false },
          },
        ],
      ]),
    });

    expect(screen.getByText("Outdated")).toBeTruthy();
    expect(container.querySelector(".thread-code")).toBeNull();
  });

  it.each([
    ["the full diff", { kind: "head" }, true],
    ["one commit", { kind: "commit", sha: "earlier-commit" }, false],
    ["a commit range", { kind: "range", fromSha: "earlier-commit", toSha: "later-commit" }, false],
  ] as const)("uses the shown lines for a current comment only from %s", (_name, scope, shown) => {
    // A commit or range response has that scope's lines, but the pull request's head.
    const loaded = { ...(makeDiffStore().getDiff() as DiffResult), diff_head_sha: "current-head" };
    const { container } = renderTimeline({
      props: {
        events: [
          makeReviewThreadEvent({
            Body: "```suggestion\nreturn client.publishThreads();\n```",
            diff_thread: { ...makeReviewThreadEvent().diff_thread!, diff_head_sha: "current-head" },
          }),
        ],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
        currentHeadSHA: "current-head",
        onApplySuggestion: vi.fn(),
      },
      context: new Map([
        [
          STORES_KEY,
          {
            diff: makeDiffStore({ getDiff: () => loaded, getScope: () => scope }),
            diffReviewDraft: { setRouteContext: vi.fn(), isSubmitting: () => false },
          },
        ],
      ]),
    });

    expect(container.querySelectorAll(".thread-code")).toHaveLength(shown ? 1 : 0);
    expect(screen.queryByText("Outdated")).toBeNull();
    const commit = screen.getByRole("button", { name: "Commit suggestion" }) as HTMLButtonElement;
    expect(commit.disabled).toBe(!shown);
  });

  it("marks review thread context outdated when the line is absent from the loaded diff", () => {
    const diff = makeDiffStore({
      getDiff: () => ({
        stale: false,
        whitespace_only_count: 0,
        files: [],
      }),
    });

    renderTimeline({
      props: {
        events: [makeReviewThreadEvent()],
        provider: "github",
        platformHost: "github.com",
        repoOwner: "acme",
        repoName: "widget",
        repoPath: "acme/widget",
        number: 7,
      },
      context: new Map([
        [
          STORES_KEY,
          {
            diff,
            diffReviewDraft: {
              setRouteContext: vi.fn(),
              isSubmitting: () => false,
            },
          },
        ],
      ]),
    });

    expect(screen.getByText("Outdated")).toBeTruthy();
    expect(screen.getByText("Diff context is no longer present in the loaded diff.")).toBeTruthy();
  });
});
