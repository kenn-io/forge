import type { DiffReviewThreadResponse } from "../api/generated/models/index.js";
import type { IssueEvent, PREvent } from "../api/types.js";

// How timeline comments group into threads, shared by the Conversation and Files changed views.

export function shouldRenderMarkdown(eventType: string): boolean {
  return eventType === "issue_comment" || eventType === "review" || eventType === "review_comment";
}

export function eventDiffThread(event: PREvent | IssueEvent): DiffReviewThreadResponse | null {
  if (!("diff_thread" in event)) return null;
  return (event.diff_thread as DiffReviewThreadResponse | undefined) ?? null;
}

export function timelineThreadID(event: PREvent | IssueEvent): string | null {
  if (typeof event.ThreadID === "string" && event.ThreadID.length > 0) return event.ThreadID;
  return eventDiffThread(event)?.id ?? null;
}

export function isThreadedComment(event: PREvent | IssueEvent): boolean {
  return shouldRenderMarkdown(event.EventType) && timelineThreadID(event) !== null;
}

export function eventSortValue(event: PREvent | IssueEvent): number {
  const timestamp = Date.parse(event.CreatedAt);
  return Number.isFinite(timestamp) ? timestamp : 0;
}

export function compareEventsAscending(a: PREvent | IssueEvent, b: PREvent | IssueEvent): number {
  return eventSortValue(a) - eventSortValue(b) || a.ID - b.ID;
}
