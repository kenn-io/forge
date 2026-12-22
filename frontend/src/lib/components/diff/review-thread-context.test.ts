import { describe, expect, it } from "vite-plus/test";

import type { DiffResult, PREvent } from "../../api/types.js";
import {
  reviewThreadContext,
  reviewThreadSnapshotState,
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

  it("extracts review threads from generated client event casing", () => {
    const thread = makeThread({ id: "thread-pascal" });
    const event = { DiffThread: thread } as unknown as PREvent;

    expect(reviewThreadsFromEvents([event])).toEqual([thread]);
  });

  it("does not match added files only because old paths are empty", () => {
    const context = reviewThreadContext(makeDiff(), makeThread());

    expect(context.outdated).toBe(true);
    expect(context.lines).toHaveLength(0);
  });

  it.each([
    ["shows the code for the reviewed head", "reviewed-head", "reviewed-head", undefined, false],
    ["hides newer code from an older comment", "reviewed-head", "newer-head", undefined, true],
    ["keeps the code when the comment has no head", undefined, "newer-head", undefined, false],
    ["keeps the code when no diff head is known", "reviewed-head", undefined, undefined, false],
    ["uses the pull request head when the diff has none", "reviewed-head", undefined, "newer-head", true],
    ["prefers the head of the shown diff", "reviewed-head", "reviewed-head", "newer-head", false],
  ] as const)("%s", (_name, threadHead, diffHead, currentHead, outdated) => {
    const diff = makeDiff();
    if (diffHead !== undefined) diff.diff_head_sha = diffHead;
    const thread = makeThread({
      path: "src/new.ts",
      ...(threadHead !== undefined && { diff_head_sha: threadHead }),
    });

    const context = reviewThreadContext(diff, thread, currentHead);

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
});
