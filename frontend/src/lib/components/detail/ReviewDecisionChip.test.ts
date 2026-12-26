import { cleanup, fireEvent, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it } from "vite-plus/test";
import type { PREvent } from "../../api/types.js";
import { prEvent } from "../../testing/api-fixtures.js";
import { renderWithAppRuntime } from "../../../test/renderWithAppRuntime.js";
import ReviewDecisionChip from "./ReviewDecisionChip.svelte";

let nextReviewEventID = 1;

function reviewEvent(author: string, summary = "APPROVED", createdAt = "2026-05-01T12:00:00Z"): PREvent {
  return prEvent({
    ID: nextReviewEventID++,
    MergeRequestID: 1,
    PlatformID: 1,
    PlatformExternalID: "",
    EventType: "review",
    Author: author,
    Summary: summary,
    Body: "",
    MetadataJSON: "",
    CreatedAt: createdAt,
    DedupeKey: `review-${author}-${summary}-${createdAt}`,
  });
}

describe("ReviewDecisionChip", () => {
  afterEach(() => {
    cleanup();
  });

  it("counts Bitbucket accounts separately when their names match", async () => {
    renderWithAppRuntime(ReviewDecisionChip, {
      decision: "APPROVED",
      repo: { provider: "bitbucket", platform_host: "bitbucket.org" },
      events: ["{one}", "{two}"].map((id) => ({ ...reviewEvent(id), AuthorDisplayName: "Alex" })),
    });

    await fireEvent.click(screen.getByRole("button", { name: "Approved (2)" }));
    expect(screen.getAllByText("Alex")).toHaveLength(2);
  });

  it("shows approval count and expands approver names", async () => {
    renderWithAppRuntime(ReviewDecisionChip, {
      decision: "APPROVED",
      events: [
        reviewEvent("alice", "APPROVED", "2026-05-01T12:00:00Z"),
        reviewEvent("bob", "APPROVED", "2026-05-01T11:59:00Z"),
      ],
    });

    const trigger = screen.getByRole("button", {
      name: "Approved (2)",
    });
    await fireEvent.click(trigger);

    const popup = document.querySelector(".approval-popup");
    expect(popup?.textContent).toContain("alice");
    expect(popup?.textContent).toContain("bob");

    await fireEvent.mouseDown(document.body);

    expect(document.querySelector(".approval-popup")).toBeNull();
  });

  it("leaves out approvers whose approval was reset", () => {
    renderWithAppRuntime(ReviewDecisionChip, {
      decision: "APPROVED",
      events: [
        reviewEvent("alice", "APPROVED", "2026-05-01T12:00:00Z"),
        reviewEvent("bob", "APPROVED", "2026-05-01T12:00:00Z"),
        { ...reviewEvent("alice", "", "2026-05-01T13:00:00Z"), EventType: "approval_reset" },
      ],
    });

    expect(screen.queryByText("Approved (2)")).toBeNull();
    expect(screen.getByText("Approved")).toBeTruthy();
  });

  it("labels provider review decisions in sentence case", () => {
    renderWithAppRuntime(ReviewDecisionChip, {
      decision: "CHANGES_REQUESTED",
      events: [reviewEvent("alice", "CHANGES_REQUESTED")],
    });

    expect(screen.getByText("Changes requested")).toBeTruthy();
  });
});
