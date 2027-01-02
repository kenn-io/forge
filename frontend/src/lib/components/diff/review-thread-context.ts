import type { DiffReviewThreadResponse } from "../../api/generated/models/index.js";
import type { DiffLine, DiffResult, PREvent } from "../../api/types.js";
import type { DiffScope } from "../../stores/diff.svelte.js";
import { compareEventsAscending, eventDiffThread, groupCommentThreads } from "../../utils/comment-threads.js";

// The thread record holds only the first comment; replies are separate events.
export type ReviewThread = DiffReviewThreadResponse & { replies?: PREvent[] };

export type ReviewThreadSnapshotState = "fresh" | "stale" | "head-unknown";

export type ReviewThreadCardPlacement = "inline" | "file" | "outdated" | "another-version" | "unavailable";

export function reviewThreadSnapshotState(
  thread: Pick<ReviewThread, "diff_head_sha"> & { metadata_json?: string | undefined },
  diffHeadSHA: string | undefined,
): ReviewThreadSnapshotState {
  if (reviewThreadProviderOutdated(thread)) return "stale";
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

export type ReviewSuggestionRangeOffset = {
  linesAbove: number;
  linesBelow: number;
};

export type ReviewThreadProviderHiddenState = {
  reason: string | null;
};

export function reviewThreadProviderOutdated(thread: { metadata_json?: string | undefined }): boolean {
  if (!thread.metadata_json) return false;
  try {
    const metadata = JSON.parse(thread.metadata_json) as unknown;
    if (metadata === null || typeof metadata !== "object" || Array.isArray(metadata)) return false;
    return (metadata as Record<string, unknown>).provider_outdated === true;
  } catch {
    return false;
  }
}

/**
 * Explains why a review suggestion cannot be applied or batched against the
 * current pull request head, or returns null when it is eligible.
 */
export function reviewSuggestionDisabledReason(
  thread: ReviewThread,
  context: Pick<ReviewThreadContext, "outdated">,
  currentHeadSHA: string,
): string | null {
  if (thread.line_type.toLowerCase() === "file") {
    return "Suggestions on file comments cannot be applied";
  }
  if (
    thread.side.toLowerCase() === "left" ||
    (thread.start_line != null && thread.start_side?.toLowerCase() === "left")
  ) {
    return "Suggestions on removed lines cannot be applied";
  }
  const reviewedHeadSHA = thread.diff_head_sha ?? "";
  if (reviewedHeadSHA === "") return "The suggestion is missing a reviewed head commit";
  if (currentHeadSHA === "") return "The current pull request head is not known yet";
  if (reviewedHeadSHA !== currentHeadSHA) {
    return "The suggestion was reviewed on an older head commit";
  }
  if (reviewThreadProviderOutdated(thread) || context.outdated) {
    return "The original diff context is not available";
  }
  return null;
}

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
  for (const event of events ?? []) {
    const record = eventDiffThread(event);
    if (record && !threads.has(record.id)) threads.set(record.id, { ...record });
  }

  // GitLab replies are ordinary comments with the same thread ID.
  for (const [id, comments] of groupCommentThreads(events ?? [])) {
    if (typeof id !== "string") continue;
    const record = comments.map(eventDiffThread).find((item) => item != null);
    if (!record) continue;
    const thread = threads.get(record.id)!;
    for (const comment of comments) {
      if (comment.PlatformExternalID !== thread.provider_comment_id) (thread.replies ??= []).push(comment);
    }
  }
  for (const thread of threads.values()) thread.replies?.sort(compareEventsAscending);

  return [...threads.values()].sort((a, b) => a.created_at.localeCompare(b.created_at) || a.id.localeCompare(b.id));
}

export function reviewSideFromValue(side: string): "left" | "right" {
  return side.toLowerCase() === "left" ? "left" : "right";
}

export function reviewThreadTargetSide(thread: ReviewThread): "left" | "right" {
  return reviewSideFromValue(thread.side);
}

export function reviewThreadStartSide(thread: ReviewThread): "left" | "right" {
  return thread.start_side ? reviewSideFromValue(thread.start_side) : reviewThreadTargetSide(thread);
}

export function reviewThreadVersionPlacement(
  thread: ReviewThread,
  diffHeadSHA: string | undefined,
  scope: DiffScope,
): "outdated" | "another-version" | null {
  // A stale thread can pair its original line with a newer commit.
  if (reviewThreadSnapshotState(thread, diffHeadSHA) === "stale") return "outdated";
  if (scope.kind === "head") return null;
  // Removed lines refer to the PR base, not the parent of the selected commits.
  const shownHead = scope.kind === "commit" ? scope.sha : scope.toSha;
  if (reviewThreadTargetSide(thread) === "right" && (thread.diff_head_sha || diffHeadSHA) === shownHead) return null;
  return "another-version";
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

export function reviewThreadContext(
  diff: DiffResult | null | undefined,
  thread: ReviewThread,
  rangeOffset?: ReviewSuggestionRangeOffset,
): ReviewThreadContext {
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

  const endSide = reviewThreadTargetSide(thread);
  const endLine = reviewThreadTargetLine(thread);

  if (rangeOffset) {
    const rangeStart = endLine - rangeOffset.linesAbove;
    const rangeEnd = endLine + rangeOffset.linesBelow;
    if (rangeStart < 1) return fallback;
    const expectedLineCount = rangeEnd - rangeStart + 1;
    const lineLabel = rangeStart !== rangeEnd ? `${file.path}:${rangeStart}-${rangeEnd}` : `${file.path}:${rangeEnd}`;

    for (const hunk of file.hunks ?? []) {
      const targetIndexes: number[] = [];
      const matchedLineNumbers = new Set<number>();
      for (let index = 0; index < hunk.lines.length; index++) {
        const lineNumber = lineNumberForSide(hunk.lines[index]!, endSide);
        if (lineNumber != null && lineNumber >= rangeStart && lineNumber <= rangeEnd) {
          targetIndexes.push(index);
          matchedLineNumbers.add(lineNumber);
        }
      }
      if (matchedLineNumbers.size !== expectedLineCount || targetIndexes.length === 0) continue;

      const targetSet = new Set(targetIndexes);
      const first = Math.max(0, targetIndexes[0]! - 1);
      const last = Math.min(hunk.lines.length - 1, targetIndexes.at(-1)! + 1);
      return {
        path: file.path,
        lineLabel,
        outdated: false,
        lines: hunk.lines.slice(first, last + 1).map((line, offset) => ({
          key: `${first + offset}:${line.old_num ?? ""}:${line.new_num ?? ""}`,
          type: line.type,
          oldNum: line.old_num,
          newNum: line.new_num,
          content: line.content,
          target: targetSet.has(first + offset),
        })),
      };
    }
    return fallback;
  }

  const startSide = reviewThreadStartSide(thread);
  const startLine = reviewThreadStartLine(thread);
  const minLine = Math.min(startLine, endLine);
  const maxLine = Math.max(startLine, endLine);

  for (const hunk of file.hunks ?? []) {
    const targetIndexes: number[] = [];
    if (startSide === endSide) {
      for (let index = 0; index < hunk.lines.length; index++) {
        const lineNumber = lineNumberForSide(hunk.lines[index]!, endSide);
        if (lineNumber != null && lineNumber >= minLine && lineNumber <= maxLine) {
          targetIndexes.push(index);
        }
      }
    } else {
      const startIndex = hunk.lines.findIndex((line) => lineNumberForSide(line, startSide) === startLine);
      const endIndex = hunk.lines.findIndex((line) => lineNumberForSide(line, endSide) === endLine);
      if (startIndex !== -1 && endIndex !== -1) {
        const lo = Math.min(startIndex, endIndex);
        const hi = Math.max(startIndex, endIndex);
        for (let index = lo; index <= hi; index++) {
          targetIndexes.push(index);
        }
      }
    }
    if (targetIndexes.length === 0) continue;

    const targetSet = new Set(targetIndexes);
    const first = Math.max(0, targetIndexes[0]! - 1);
    const last = Math.min(hunk.lines.length - 1, targetIndexes.at(-1)! + 1);
    return {
      path: file.path,
      lineLabel: reviewThreadLineLabel(thread),
      outdated: false,
      lines: hunk.lines.slice(first, last + 1).map((line, offset) => ({
        key: `${first + offset}:${line.old_num ?? ""}:${line.new_num ?? ""}`,
        type: line.type,
        oldNum: line.old_num,
        newNum: line.new_num,
        content: line.content,
        target: targetSet.has(first + offset),
      })),
    };
  }

  return fallback;
}
