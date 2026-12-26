import { describe, expect, it } from "vite-plus/test";
import type { PREvent } from "../../api/types.js";
import type * as RoborevModels from "../../api/roborev/generated/models/index.js";
import {
  buildRoborevTimeline,
  hasProviderReviews,
  localReviewEntry,
  providerReviewEntry,
} from "./pr-review-timeline.js";

const HEAD = "96027d7aa1b2c3d4e5f60718293a4b5c6d7e8f90";

function comment(id: number, body: string, createdAt = "2026-11-10T18:22:52Z"): PREvent {
  return {
    Author: "roborev-ci[bot]",
    Body: body,
    CreatedAt: createdAt,
    DedupeKey: `comment-${id}`,
    DirectURL: `https://github.com/acme/widgets/pull/7#issuecomment-${id}`,
    EventType: "issue_comment",
    ID: id,
    MergeRequestID: 1,
    MetadataJSON: "",
    PlatformExternalID: String(id),
    PlatformID: id,
    Resolvable: false,
    Resolved: false,
    Summary: "",
    ThreadID: null,
  };
}

function job(overrides: Partial<RoborevModels.ReviewJob>): RoborevModels.ReviewJob {
  return {
    id: 1,
    agent: "codex",
    agentic: false,
    enqueued_at: "2026-11-10T17:00:00Z",
    finished_at: "2026-11-10T17:05:00Z",
    git_ref: HEAD,
    job_type: "review",
    prompt_prebuilt: false,
    repo_id: 1,
    retry_count: 0,
    status: "done",
    ...overrides,
  };
}

describe("providerReviewEntry", () => {
  it.each([
    ["Changes require fixes before merge.", "findings", null],
    ["No fixes needed before merge.", "clean", 0],
  ])("reads the 0.79 verdict: %s", (line, verdict, findings) => {
    const body = "<!-- roborev-pr-comment -->\n## roborev: Combined Review (`96027d7`)\n\n**Verdict:** " + line;
    expect(providerReviewEntry(comment(11, body), HEAD)).toMatchObject({ verdict, findings, verdictStated: true });
  });

  it.each([
    [
      "warning before verdict",
      "**Not fully reviewed:** part of this change was too large for a reviewer to read.\n\n**Verdict:** No fixes needed before merge.",
      "clean",
    ],
    [
      "reviewers before verdict",
      "**Reviewers:** reviewer completed.\n\n**Verdict:** Changes require fixes before merge.",
      "findings",
    ],
    [
      "mixed individual reviews",
      "> Synthesis unavailable. Showing individual review outputs.\n\n### Review 1 (done)\n\n**Verdict:** No fixes needed before merge.\n\n---\n\n### Review 2 (done)\n\n**Verdict:** Changes require fixes before merge.",
      "unknown",
    ],
    [
      "failed individual review",
      "> Synthesis unavailable. Showing individual review outputs.\n\n### Review 1 (done)\n\n**Verdict:** No fixes needed before merge.\n\n---\n\n### Review 2 (failed)\n\nReview failed.",
      "unknown",
    ],
    [
      "plain individual finding",
      "> Synthesis unavailable. Showing individual review outputs.\n\n### Review 1 (done)\n\n**Verdict:** No fixes needed before merge.\n\n---\n\n### Review 2 (done)\n\nMissing input validation.",
      "unknown",
    ],
    [
      "code block in passing review",
      "**Verdict:** No fixes needed before merge.\n\n### Low\n\n- Example:\n\n```\n**Verdict:** Changes require fixes before merge.\n```",
      "clean",
    ],
    ["mid-line quote", "- The parser reads **Verdict:** Changes require fixes before merge.", "unknown"],
  ])("handles %s", (_, review, verdict) => {
    const body = "<!-- roborev-pr-comment -->\n## roborev: Combined Review (`96027d7`)\n\n" + review;
    expect(providerReviewEntry(comment(11, body), HEAD)?.verdict).toBe(verdict);
  });

  it("ignores a failing verdict quoted in a folded nit", () => {
    const body =
      "<!-- roborev-pr-comment -->\n## roborev: Combined Review (`96027d7`)\n\n**Verdict:** No fixes needed before merge.\n\n<details><summary>Nits</summary>\n\n> **Verdict:** Changes require fixes before merge.\n\n</details>";
    expect(providerReviewEntry(comment(11, body), HEAD)).toMatchObject({
      verdict: "clean",
      findings: 0,
      verdictStated: true,
    });
  });

  it("reads a clean combined review", () => {
    const entry = providerReviewEntry(
      comment(
        11,
        "<!-- roborev-pr-comment -->\n## roborev: Combined Review (`180f8e3`)\n\n**Verdict:** No findings at or above medium severity.\n\n---\n*Reviewers: 3x codex | Total: 9m4s*\n",
      ),
      HEAD,
    );
    expect(entry).toMatchObject({
      commit: "180f8e3",
      verdict: "clean",
      findings: 0,
      state: "superseded",
      verdictStated: true,
    });
  });

  it("counts shown and omitted findings", () => {
    const entry = providerReviewEntry(
      comment(
        12,
        "<!-- roborev-pr-comment -->\n## roborev: Combined Review (`96027d7`)\n\n**Verdict:** Changes require fixes for 2 findings.\n\n### High\n\n- `a.go:1`: bad\n\n### Medium\n\n- `b.go:2`: worse\n\n3 more findings in the full review\n",
      ),
      HEAD,
    );
    // The verdict line says 2, so it does not state the total of 5.
    expect(entry).toMatchObject({ verdict: "findings", findings: 5, state: "current", verdictStated: false });
  });

  it("reads a failed review without a finding count", () => {
    const entry = providerReviewEntry(
      comment(13, "<!-- roborev-pr-comment -->\n## roborev: Review Failed (`96027d7`)\n\nAll reviewers failed.\n"),
      HEAD,
    );
    expect(entry).toMatchObject({ verdict: "failed", findings: null, verdictStated: false });
  });

  it("states the verdict when every finding is shown", () => {
    const entry = providerReviewEntry(
      comment(
        17,
        "<!-- roborev-pr-comment -->\n## roborev: Combined Review (`96027d7`)\n\n**Verdict:** Changes require fixes for 1 finding.\n\n### High\n\n- `a.go:1`: bad\n",
      ),
      HEAD,
    );
    expect(entry).toMatchObject({ verdict: "findings", findings: 1, verdictStated: true });
  });

  it("ignores comments without the roborev marker", () => {
    expect(
      providerReviewEntry(
        comment(14, "## roborev: Combined Review (`96027d7`)\n\n**Verdict:** No issues found.\n"),
        HEAD,
      ),
    ).toBeNull();
  });

  const CLEAN_REVIEW =
    "<!-- roborev-pr-comment -->\n## roborev: Combined Review (`96027d7`)\n\n**Verdict:** No issues found.\n";

  it.each([
    ["another account", "mallory", ""],
    ["another bot", "other-ci[bot]", '{"actor_account_type":"bot"}'],
    ["a user who owns the bare login", "roborev-ci", '{"actor_account_type":"user"}'],
    ["the bare login without an account type", "roborev-ci", ""],
    ["the bare login with unreadable metadata", "roborev-ci", "{"],
  ])("ignores a copied review from %s", (_, author, metadata) => {
    const event = { ...comment(16, CLEAN_REVIEW), Author: author, MetadataJSON: metadata };
    expect(providerReviewEntry(event, HEAD)).toBeNull();
    expect(hasProviderReviews([event])).toBe(false);
  });

  it.each([
    ["Roborev-CI[bot]", ""],
    ["roborev-ci", '{"actor_account_type":"bot"}'],
  ])("reads a review published by %s with metadata %s", (author, metadata) => {
    const event = { ...comment(16, CLEAN_REVIEW), Author: author, MetadataJSON: metadata };
    expect(providerReviewEntry(event, HEAD)).toMatchObject({ verdict: "clean", state: "current" });
    expect(hasProviderReviews([event])).toBe(true);
  });

  it("drops the marker from the rendered body", () => {
    const entry = providerReviewEntry(
      comment(
        15,
        "<!-- roborev-pr-comment -->\n## roborev: Combined Review (`96027d7`)\n\n**Verdict:** No issues found.\n",
      ),
      HEAD,
    );
    expect(entry?.body).toBe("## roborev: Combined Review (`96027d7`)\n\n**Verdict:** No issues found.");
  });
});

describe("localReviewEntry", () => {
  it("marks a closed review addressed and sums its finding counts", () => {
    const entry = localReviewEntry(
      job({
        git_ref: "1111111aaaa",
        verdict: "F",
        closed: true,
        finding_counts: { critical: 0, high: 1, medium: 2, low: 0 },
      }),
      HEAD,
    );
    expect(entry).toMatchObject({ verdict: "findings", findings: 3, state: "addressed" });
  });

  it("uses the end of a range as the reviewed commit", () => {
    const entry = localReviewEntry(job({ job_type: "range", git_ref: "1111111..96027d7aa1b2", verdict: "P" }), HEAD);
    expect(entry).toMatchObject({ commit: "96027d7aa1b2", verdict: "clean", findings: null, state: "current" });
  });

  it("leaves uncommitted reviews without a commit or state", () => {
    const entry = localReviewEntry(job({ job_type: "dirty", git_ref: "dirty", status: "running" }), HEAD);
    expect(entry).toMatchObject({ commit: null, verdict: "running", state: null });
  });

  it("skips jobs that are not reviews", () => {
    expect(localReviewEntry(job({ job_type: "fix" }), HEAD)).toBeNull();
  });
});

describe("buildRoborevTimeline", () => {
  it("orders reviews from both sources oldest first", () => {
    const entries = buildRoborevTimeline(
      [
        comment(
          21,
          "<!-- roborev-pr-comment -->\n## roborev: Combined Review (`96027d7`)\n\n**Verdict:** No issues found.\n",
          "2026-11-10T18:00:00Z",
        ),
        { ...comment(22, "LGTM"), EventType: "issue_comment" },
      ],
      [
        job({ id: 7, finished_at: "2026-11-10T19:00:00Z", verdict: "P" }),
        job({ id: 8, finished_at: "2026-11-10T17:00:00Z", verdict: "F" }),
      ],
      HEAD,
    );
    expect(entries.map((entry) => entry.key)).toEqual(["local:8", "provider:21", "local:7"]);
  });
});
