import type { DiffReviewThreadResponse } from "../api/generated/models/index.js";
import type { IssueEvent, PREvent } from "../api/types.js";

// How timeline comments group into threads, shared by the Conversation and Files changed views.

export function shouldRenderMarkdown(eventType: string): boolean {
  return eventType === "issue_comment" || eventType === "review" || eventType === "review_comment";
}

export function eventDiffThread(event: PREvent | IssueEvent): DiffReviewThreadResponse | null {
  const { diff_thread, DiffThread } = event as {
    diff_thread?: DiffReviewThreadResponse;
    DiffThread?: DiffReviewThreadResponse;
  };
  return diff_thread ?? DiffThread ?? null;
}

export function timelineThreadID(event: PREvent | IssueEvent): string | null {
  if (typeof event.ThreadID === "string" && event.ThreadID.length > 0) return event.ThreadID;
  return eventDiffThread(event)?.id ?? null;
}

// Keep standalone events in display order alongside the first occurrence of each thread.
export function groupCommentThreads<T extends PREvent | IssueEvent>(events: T[]) {
  const groups = new Map<string | number, T[]>();
  for (const [index, event] of events.entries()) {
    const key = (shouldRenderMarkdown(event.EventType) && timelineThreadID(event)) || index;
    const group = groups.get(key);
    if (group) group.push(event);
    else groups.set(key, [event]);
  }
  return groups;
}

export function eventSortValue(event: PREvent | IssueEvent): number {
  const timestamp = Date.parse(event.CreatedAt);
  return Number.isFinite(timestamp) ? timestamp : 0;
}

export function compareEventsAscending(a: PREvent | IssueEvent, b: PREvent | IssueEvent): number {
  return eventSortValue(a) - eventSortValue(b) || a.ID - b.ID;
}
