import { describe, expect, it } from "vite-plus/test";

import type { DiffResult, PREvent } from "../../api/types.js";
import { reviewComment } from "../../testing/api-fixtures.js";
import {
  reviewThreadContext,
  reviewThreadSnapshotState,
  reviewThreadStartSide,
  reviewThreadsFromEvents,
  type ReviewThread,
} from "./review-thread-context.js";

function makeThread(overrides: Partial<ReviewThread> = {}): ReviewThread {
  return {
    id: "thread-1",
    provider_comment_id: "comment-1",
    path: "src/new-other.ts",
    old_path: "",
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

function makeDiff(): DiffResult {
  return {
    stale: false,
    whitespace_only_count: 0,
    files: [
      {
        path: "src/new.ts",
        old_path: "",
        status: "added",
        is_binary: false,
        is_generated: false,
        is_whitespace_only: false,
        additions: 1,
        deletions: 0,
        patch: "",
        hunks: [
          {
            old_start: 0,
            old_count: 0,
            new_start: 1,
            new_count: 1,
            lines: [{ type: "add", content: "new line", new_num: 2 }],
          },
        ],
      },
    ],
  };
}

describe("reviewThreadContext", () => {
  it.each([
    ["fresh", "thread-head", "thread-head"],
    ["stale", "thread-head", "other-head"],
    ["head-unknown", undefined, "thread-head"],
    ["head-unknown", "thread-head", undefined],
    ["head-unknown", "", "thread-head"],
    ["head-unknown", "thread-head", ""],
  ] as const)("classifies %s thread and diff heads", (expected, threadHead, diffHead) => {
    expect(
      reviewThreadSnapshotState(makeThread(threadHead === undefined ? {} : { diff_head_sha: threadHead }), diffHead),
    ).toBe(expected);
  });

  it("marks provider_outdated threads stale even when head matches or is missing", () => {
    const outdatedMeta = JSON.stringify({ provider_outdated: true });
    expect(reviewThreadSnapshotState(makeThread({ diff_head_sha: "head", metadata_json: outdatedMeta }), "head")).toBe(
      "stale",
    );
    expect(reviewThreadSnapshotState(makeThread({ diff_head_sha: "", metadata_json: outdatedMeta }), "head")).toBe(
      "stale",
    );
  });

  it("extracts review threads from generated client event casing", () => {
    const thread = makeThread({ id: "thread-pascal" });
    const event = { DiffThread: thread } as unknown as PREvent;

    expect(reviewThreadsFromEvents([event])).toEqual([thread]);
  });

  it("collects a thread's replies oldest first, without repeating its first comment", () => {
    const thread = makeThread();
    const comment = (ID: number, EventType: string, minute: number, extra: Partial<PREvent> = {}): PREvent =>
      reviewComment(ID, {
        EventType,
        ThreadID: "discussion-1",
        CreatedAt: `2026-03-30T14:0${minute}:00Z`,
        ...extra,
      });
    // The API lists events newest first; only GitHub and Bitbucket replies carry the thread.
    const later = comment(3, "issue_comment", 3);
    const earlier = comment(2, "review_comment", 2, { diff_thread: thread });
    const root = comment(1, "review_comment", 1, { PlatformExternalID: "comment-1", diff_thread: thread });
    const elsewhere = comment(4, "issue_comment", 4, { ThreadID: "discussion-2" });

    expect(reviewThreadsFromEvents([elsewhere, later, earlier, root])).toEqual([
      { ...thread, replies: [earlier, later] },
    ]);
  });

  it("keeps threads in the same order when a reply moves one to the front of the events", () => {
    const older = makeThread();
    const newer = makeThread({ id: "thread-2", created_at: "2026-03-30T14:02:00Z" });
    const roots = [newer, older].map((thread, index) => reviewComment(2 - index, { diff_thread: thread }));
    const reply = reviewComment(3, { diff_thread: older });
    const ids = (events: PREvent[]) => reviewThreadsFromEvents(events).map((thread) => thread.id);

    expect(ids([reply, ...roots])).toEqual(ids(roots));
  });

  it("does not match added files only because old paths are empty", () => {
    const context = reviewThreadContext(makeDiff(), makeThread());

    expect(context.outdated).toBe(true);
    expect(context.lines).toHaveLength(0);
  });

  it.each([
    ["shows the code for the reviewed head", "reviewed-head", "reviewed-head", false],
    ["hides newer code from an older comment", "reviewed-head", "newer-head", true],
    ["keeps the code when the comment has no head", undefined, "newer-head", false],
  ] as const)("%s", (_name, threadHead, diffHead, outdated) => {
    const diff = { ...makeDiff(), diff_head_sha: diffHead };
    const thread = makeThread({
      path: "src/new.ts",
      ...(threadHead !== undefined && { diff_head_sha: threadHead }),
    });

    const context = reviewThreadContext(diff, thread);

    expect(context.outdated).toBe(outdated);
    expect(context.lines.map((line) => line.content)).toEqual(outdated ? [] : ["new line"]);
  });

  it.each([
    ["its own file when a copy comes first", "source.txt", ["alpha.txt", "source.txt"], "source.txt"],
    ["its own file when a copy comes last", "source.txt", ["source.txt", "zulu.txt"], "source.txt"],
    ["the renamed file when its own path is gone", "source.txt", ["renamed.txt"], "renamed.txt"],
  ] as const)("shows code from %s", (_name, path, files, expected) => {
    const diff = makeDiff();
    const [template] = diff.files;
    diff.files = files.map((file) => ({
      ...template!,
      path: file,
      old_path: "source.txt",
      hunks: [{ ...template!.hunks[0]!, lines: [{ type: "add", content: `line of ${file}`, new_num: 2 }] }],
    }));

    const context = reviewThreadContext(diff, makeThread({ path }));

    expect(context.path).toBe(expected);
    expect(context.lines.map((line) => line.content)).toEqual([`line of ${expected}`]);
  });

  it("includes removed start lines through added end lines for cross-side ranges", () => {
    const diff: DiffResult = {
      stale: false,
      whitespace_only_count: 0,
      diff_head_sha: "head-sha",
      files: [
        {
          path: "src/app.ts",
          old_path: "src/app.ts",
          status: "modified",
          is_binary: false,
          is_generated: false,
          is_whitespace_only: false,
          additions: 2,
          deletions: 2,
          patch: "",
          hunks: [
            {
              old_start: 47,
              old_count: 4,
              new_start: 49,
              new_count: 4,
              lines: [
                { type: "context", content: "before", old_num: 47, new_num: 49 },
                { type: "delete", content: "old 48", old_num: 48 },
                { type: "delete", content: "old 49", old_num: 49 },
                { type: "add", content: "new 50", new_num: 50 },
                { type: "add", content: "new 51", new_num: 51 },
                { type: "context", content: "after", old_num: 50, new_num: 52 },
              ],
            },
          ],
        },
      ],
    };
    const thread = makeThread({
      path: "src/app.ts",
      side: "right",
      start_side: "left",
      start_line: 48,
      line: 51,
      new_line: 51,
      diff_head_sha: "head-sha",
    });

    expect(reviewThreadStartSide(thread)).toBe("left");
    expect(reviewThreadStartSide(makeThread({ side: "left", start_side: "right" }))).toBe("right");

    const context = reviewThreadContext(diff, thread);
    expect(context.outdated).toBe(false);
    expect(context.lines.filter((line) => line.target).map((line) => line.content)).toEqual([
      "old 48",
      "old 49",
      "new 50",
      "new 51",
    ]);
  });

  it("expands target lines for GitLab suggestion range offsets and marks incomplete ranges outdated", () => {
    const diff: DiffResult = {
      stale: false,
      whitespace_only_count: 0,
      diff_head_sha: "head-sha",
      files: [
        {
          path: "src/app.ts",
          old_path: "src/app.ts",
          status: "modified",
          is_binary: false,
          is_generated: false,
          is_whitespace_only: false,
          additions: 1,
          deletions: 0,
          patch: "",
          hunks: [
            {
              old_start: 7,
              old_count: 7,
              new_start: 7,
              new_count: 7,
              lines: [
                { type: "context", content: "line 7", old_num: 7, new_num: 7 },
                { type: "context", content: "line 8", old_num: 8, new_num: 8 },
                { type: "context", content: "line 9", old_num: 9, new_num: 9 },
                { type: "add", content: "line 10", new_num: 10 },
                { type: "context", content: "line 11", old_num: 10, new_num: 11 },
                { type: "context", content: "line 12", old_num: 11, new_num: 12 },
                { type: "context", content: "line 13", old_num: 12, new_num: 13 },
              ],
            },
          ],
        },
      ],
    };
    const thread = makeThread({
      path: "src/app.ts",
      side: "right",
      line: 10,
      new_line: 10,
      diff_head_sha: "head-sha",
    });

    const expanded = reviewThreadContext(diff, thread, { linesAbove: 2, linesBelow: 2 });
    expect(expanded.outdated).toBe(false);
    expect(expanded.lineLabel).toBe("src/app.ts:8-12");
    expect(expanded.lines.filter((line) => line.target).map((line) => line.content)).toEqual([
      "line 8",
      "line 9",
      "line 10",
      "line 11",
      "line 12",
    ]);

    const outOfHunk = reviewThreadContext(diff, thread, { linesAbove: 5, linesBelow: 0 });
    expect(outOfHunk.outdated).toBe(true);
    expect(outOfHunk.lines).toEqual([]);

    const belowLineOne = reviewThreadContext(diff, thread, { linesAbove: 10, linesBelow: 0 });
    expect(belowLineOne.outdated).toBe(true);
    expect(belowLineOne.lines).toEqual([]);
  });
});
