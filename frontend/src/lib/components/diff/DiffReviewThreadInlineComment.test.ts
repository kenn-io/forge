import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import DiffReviewThreadInlineComment from "./DiffReviewThreadInlineCommentRuntimeHarness.svelte";
import { reviewComment } from "../../testing/api-fixtures.js";
import type { ReviewThread } from "./review-thread-context.js";

type GlobalWithResizeObserver = { ResizeObserver?: unknown };

const originalResizeObserver = (globalThis as GlobalWithResizeObserver).ResizeObserver;

class ResizeObserverStub {
  observe(): void {}
  unobserve(): void {}
  disconnect(): void {}
}

function makeReviewThread(overrides: Partial<ReviewThread> = {}): ReviewThread {
  return {
    id: "thread-1",
    provider_comment_id: "comment-1",
    path: "README.md",
    side: "right",
    line: 2,
    new_line: 2,
    line_type: "add",
    body: "Published review note",
    author_login: "reviewer",
    resolved: false,
    can_resolve: false,
    created_at: "2026-03-30T14:01:00Z",
    updated_at: "2026-03-30T14:01:00Z",
    ...overrides,
  };
}

describe("DiffReviewThreadInlineComment", () => {
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
    if (originalResizeObserver === undefined) {
      delete (globalThis as GlobalWithResizeObserver).ResizeObserver;
    } else {
      (globalThis as GlobalWithResizeObserver).ResizeObserver = originalResizeObserver;
    }
  });

  it("sizes rich preview cards to the preview column instead of the whole file content", async () => {
    (globalThis as GlobalWithResizeObserver).ResizeObserver = ResizeObserverStub;
    document.body.innerHTML = `
      <div class="file-content">
        <div class="kit-markdown-diff__surface kit-markdown-diff__surface--unified"></div>
      </div>
    `;
    const preview = document.querySelector<HTMLElement>(".kit-markdown-diff__surface");
    expect(preview).toBeTruthy();

    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function getBoundingClientRect(
      this: HTMLElement,
    ) {
      if (this.classList.contains("file-content")) {
        return { left: 0, right: 1000, width: 1000 } as DOMRect;
      }
      if (this.classList.contains("kit-markdown-diff__surface")) {
        return { left: 100, right: 500, width: 400 } as DOMRect;
      }
      if (this.classList.contains("inline-review-thread")) {
        return { left: 112, right: 500, width: 388 } as DOMRect;
      }
      return { left: 0, right: 0, width: 0 } as DOMRect;
    });

    render(DiffReviewThreadInlineComment, {
      target: preview!,
      props: {
        thread: makeReviewThread(),
      },
    });

    const card = document.querySelector<HTMLElement>(".inline-review-thread");
    await waitFor(() => {
      expect(card?.style.getPropertyValue("--inline-review-thread-width")).toBe("376px");
    });
  });

  it("shows each reply under the first comment with its author", () => {
    render(DiffReviewThreadInlineComment, {
      props: {
        thread: makeReviewThread({
          metadata_json: '{"provider_hidden":true}',
          replies: [
            reviewComment(2, { Body: "Not yet, this blocks the release" }),
            reviewComment(3, { Author: "hidden-author", Body: "Spam", MetadataJSON: '{"provider_hidden":true}' }),
          ],
        }),
      },
    });

    expect(screen.getByText("colleague")).toBeTruthy();
    expect(screen.getByText("Not yet, this blocks the release")).toBeTruthy();
    // The first comment and the second reply are hidden on the provider; the other reply still shows.
    expect(screen.getAllByRole("button", { name: "Show comment" })).toHaveLength(2);
    expect(screen.queryByText("Published review note")).toBeNull();
    expect(screen.queryByText("Spam")).toBeNull();
  });

  it("shows a reply added to the thread and keeps the open draft", async () => {
    const first = reviewComment(2, { Body: "First answer" });
    const view = render(DiffReviewThreadInlineComment, {
      props: { thread: makeReviewThread({ replies: [first] }), canReply: true },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Reply" }));
    await fireEvent.input(screen.getByPlaceholderText("Reply to thread"), { target: { value: "My draft" } });
    await view.rerender({
      thread: makeReviewThread({ replies: [first, reviewComment(3, { Body: "Second answer" })] }),
      canReply: true,
    });

    expect(await screen.findByText("Second answer")).toBeTruthy();
    expect((screen.getByRole("textbox") as HTMLTextAreaElement).value).toBe("My draft");
  });

  it("keeps a failed reply open without adding a duplicate inline action error", async () => {
    const onreply = vi.fn((_thread, _body, callbacks) => callbacks.onSettled?.());
    render(DiffReviewThreadInlineComment, {
      props: {
        thread: makeReviewThread(),
        canReply: true,
        onreply,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Reply" }));
    await fireEvent.input(screen.getByPlaceholderText("Reply to thread"), {
      target: { value: "    # Enable tracing\n    trace = true" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Reply" }));

    await waitFor(() => {
      expect(onreply).toHaveBeenCalledWith(
        expect.objectContaining({ id: "thread-1" }),
        "    # Enable tracing\n    trace = true",
        expect.objectContaining({ onSettled: expect.any(Function), onSuccess: expect.any(Function) }),
      );
    });
    expect((screen.getByRole("textbox") as HTMLTextAreaElement).value).toBe("    # Enable tracing\n    trace = true");
    expect(screen.queryByText("Could not reply to thread")).toBeNull();
  });

  it("collapses provider-hidden review comments until requested", async () => {
    render(DiffReviewThreadInlineComment, {
      props: {
        thread: makeReviewThread({
          metadata_json: JSON.stringify({
            provider_hidden: true,
            provider_hidden_reason: "OFF_TOPIC",
          }),
        }),
      },
    });

    expect(screen.getByText("Hidden on GitHub: Off-topic")).toBeTruthy();
    expect(screen.queryByText("Published review note")).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "Show comment" }));

    expect(screen.getByText("Published review note")).toBeTruthy();
  });

  it.each([
    ["inline", null],
    ["file", "File"],
    ["outdated", "Outdated"],
    ["unavailable", "Line unavailable"],
  ] as const)("presents the %s review placement", (placement, label) => {
    render(DiffReviewThreadInlineComment, {
      props: {
        thread: makeReviewThread(),
        placement,
      },
    });

    if (label) {
      expect(screen.getByText(label)).toBeTruthy();
    } else {
      expect(screen.queryByText("File")).toBeNull();
      expect(screen.queryByText("Outdated")).toBeNull();
      expect(screen.queryByText("Line unavailable")).toBeNull();
    }
  });

  it("renders the review comment as markdown", async () => {
    render(DiffReviewThreadInlineComment, {
      props: { thread: makeReviewThread({ body: "**bold** and [link](https://example.com)" }) },
    });

    await waitFor(() => expect(screen.getByText("bold").tagName).toBe("STRONG"));
    expect(screen.getByRole("link", { name: "link" }).getAttribute("href")).toBe("https://example.com");
  });

  it("plays a GitHub attachment video in the review comment", async () => {
    const source = "https://github.com/user-attachments/assets/a1";
    render(DiffReviewThreadInlineComment, {
      props: {
        thread: makeReviewThread({ body: `<video src="${source}"></video>` }),
        repo: {
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "widgets",
          repoPath: "acme/widgets",
        },
      },
    });

    await waitFor(() => {
      const video = document.querySelector("video.markdown-video");
      expect(video?.getAttribute("src")).toBe(
        `/api/v1/repo/github/acme/widgets/markdown-media?source=${encodeURIComponent(source)}`,
      );
    });
  });
});
