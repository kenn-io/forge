import type { DiffReviewThreadResponse } from "../../api/generated/models/index.js";
import type { DiffLine, DiffResult, PREvent } from "../../api/types.js";
import { compareEventsAscending, isThreadedComment, timelineThreadID } from "../../utils/comment-threads.js";

// The thread record holds only the first comment; replies are separate events.
export type ReviewThread = DiffReviewThreadResponse & { replies?: PREvent[] };

export type ReviewThreadSnapshotState = "fresh" | "stale" | "head-unknown";

export type ReviewThreadCardPlacement = "inline" | "file" | "outdated" | "unavailable";

export function reviewThreadSnapshotState(
  thread: Pick<ReviewThread, "diff_head_sha">,
  diffHeadSHA: string | undefined,
): ReviewThreadSnapshotState {
  if (!thread.diff_head_sha || !diffHeadSHA) return "head-unknown";
  return thread.diff_head_sha === diffHeadSHA ? "fresh" : "stale";
}

export type ReviewThreadContextLine = {
  key: string;
  type: DiffLine["type"];
  oldNum?: number | undefined;
  newNum?: number | undefined;
  content: string;
  target: boolean;
};

export type ReviewThreadContext = {
  path: string;
  lineLabel: string;
  lines: ReviewThreadContextLine[];
  outdated: boolean;
};

export type ReviewThreadProviderHiddenState = {
  reason: string | null;
};

export function reviewThreadProviderHiddenState(thread: {
  metadata_json?: string | undefined;
}): ReviewThreadProviderHiddenState | null {
  if (!thread.metadata_json) return null;
  try {
    const metadata = JSON.parse(thread.metadata_json) as unknown;
    if (metadata === null || typeof metadata !== "object" || Array.isArray(metadata)) return null;
    const values = metadata as Record<string, unknown>;
    if (values.provider_hidden !== true) return null;
    return {
      reason:
        typeof values.provider_hidden_reason === "string" && values.provider_hidden_reason.length > 0
          ? values.provider_hidden_reason
          : null,
    };
  } catch {
    return null;
  }
}

export function reviewThreadsFromEvents(events: PREvent[] | null | undefined): ReviewThread[] {
  const threads = new Map<string, ReviewThread>();
  const byTimelineThreadID = new Map<string, ReviewThread>();

  for (const event of events ?? []) {
    const record = event.diff_thread ?? (event as PREvent & { DiffThread?: ReviewThread }).DiffThread;
    if (!record) continue;
    const thread = threads.get(record.id) ?? { ...record };
    threads.set(record.id, thread);
    const threadID = timelineThreadID(event);
    if (threadID) byTimelineThreadID.set(threadID, thread);
  }

  // GitLab stores a reply as an ordinary comment that shares the thread's ID.
  const replies = (events ?? []).flatMap((event) => {
    const thread = isThreadedComment(event) ? byTimelineThreadID.get(timelineThreadID(event) ?? "") : undefined;
    return thread && event.PlatformExternalID !== thread.provider_comment_id ? [{ thread, event }] : [];
  });
  for (const { thread, event } of replies.sort((a, b) => compareEventsAscending(a.event, b.event))) {
    (thread.replies ??= []).push(event);
  }

  return [...threads.values()];
}

export function reviewSideFromValue(side: string): "left" | "right" {
  return side.toLowerCase() === "left" ? "left" : "right";
}

export function reviewThreadTargetSide(thread: ReviewThread): "left" | "right" {
  return reviewSideFromValue(thread.side);
}

export function reviewThreadStartSide(thread: ReviewThread): "left" | "right" {
  return thread.start_side?.toLowerCase() === "left" ? "left" : reviewThreadTargetSide(thread);
}

export function reviewThreadTargetLine(thread: ReviewThread): number {
  return reviewThreadTargetSide(thread) === "left"
    ? (thread.old_line ?? thread.line)
    : (thread.new_line ?? thread.line);
}

export function reviewThreadStartLine(thread: ReviewThread): number {
  return thread.start_line ?? reviewThreadTargetLine(thread);
}

export function reviewThreadLineLabel(thread: ReviewThread): string {
  const start = reviewThreadStartLine(thread);
  const end = reviewThreadTargetLine(thread);
  return start !== end ? `${thread.path}:${start}-${end}` : `${thread.path}:${end}`;
}

function lineNumberForSide(line: DiffLine, side: "left" | "right"): number | undefined {
  return side === "left" ? line.old_num : line.new_num;
}

function oldPathMatches(thread: ReviewThread, oldPath: string): boolean {
  return thread.path === oldPath || (!!thread.old_path && !!oldPath && thread.old_path === oldPath);
}

export function reviewThreadContext(diff: DiffResult | null | undefined, thread: ReviewThread): ReviewThreadContext {
  const fallback: ReviewThreadContext = {
    path: thread.path,
    lineLabel: reviewThreadLineLabel(thread),
    lines: [],
    outdated: true,
  };
  if (!diff) return fallback;
  if (reviewThreadSnapshotState(thread, diff.diff_head_sha) === "stale") return fallback;

  // Git reports the source of a copy as its old path, so an old path can also
  // match the copy.
  const file =
    diff.files.find((item) => item.path === thread.path) ??
    diff.files.find((item) => oldPathMatches(thread, item.old_path));
  if (!file || file.is_binary) return fallback;

  const side = reviewThreadTargetSide(thread);
  const startLine = reviewThreadStartLine(thread);
  const endLine = reviewThreadTargetLine(thread);
  const minLine = Math.min(startLine, endLine);
  const maxLine = Math.max(startLine, endLine);

  for (const hunk of file.hunks ?? []) {
    const targetIndexes: number[] = [];
    for (let index = 0; index < hunk.lines.length; index++) {
      const lineNumber = lineNumberForSide(hunk.lines[index]!, side);
      if (lineNumber != null && lineNumber >= minLine && lineNumber <= maxLine) {
        targetIndexes.push(index);
      }
    }
    if (targetIndexes.length === 0) continue;

    const first = Math.max(0, targetIndexes[0]! - 1);
    const last = Math.min(hunk.lines.length - 1, targetIndexes.at(-1)! + 1);
    return {
      path: file.path,
      lineLabel: reviewThreadLineLabel(thread),
      outdated: false,
      lines: hunk.lines.slice(first, last + 1).map((line, offset) => {
        const lineNumber = lineNumberForSide(line, side);
        return {
          key: `${first + offset}:${line.old_num ?? ""}:${line.new_num ?? ""}`,
          type: line.type,
          oldNum: line.old_num,
          newNum: line.new_num,
          content: line.content,
          target: lineNumber != null && lineNumber >= minLine && lineNumber <= maxLine,
        };
      }),
    };
  }

  return fallback;
}
