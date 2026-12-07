import { describe, expect, it } from "vite-plus/test";
import {
  autoMergeCancelTitle,
  autoMergeDetailNotice,
  autoMergeMergeLineLabel,
  deferredMergeIndicatorLabel,
} from "./auto-merge.js";

describe("deferredMergeIndicatorLabel", () => {
  it("labels Forge's worker as Merges after CI", () => {
    expect(deferredMergeIndicatorLabel({ autoMergeEnabled: false, conflict: true, ciFailed: true })).toBe(
      "Merges after CI",
    );
  });

  it("names who enabled provider auto-merge and reports confirmed blockers and CI state", () => {
    expect(
      deferredMergeIndicatorLabel({
        autoMergeEnabled: true,
        autoMergeEnabledBy: "alice",
        conflict: true,
        ciFailed: true,
      }),
    ).toBe("Auto-merge enabled by @alice — blocked by merge conflicts; CI failing");

    expect(
      deferredMergeIndicatorLabel({
        autoMergeEnabled: true,
        autoMergeEnabledBy: "alice",
        conflict: true,
      }),
    ).toBe("Auto-merge enabled by @alice — blocked by merge conflicts");

    expect(
      deferredMergeIndicatorLabel({
        autoMergeEnabled: true,
        autoMergeEnabledBy: "alice",
        ciFailed: true,
      }),
    ).toBe("Auto-merge enabled by @alice — CI failing");

    expect(
      deferredMergeIndicatorLabel({
        autoMergeEnabled: true,
        autoMergeEnabledBy: "bob",
        ciPending: true,
      }),
    ).toBe("Auto-merge enabled by @bob — waiting for CI");

    expect(deferredMergeIndicatorLabel({ autoMergeEnabled: true })).toBe("Auto-merge enabled");
  });
});

describe("autoMergeMergeLineLabel & autoMergeCancelTitle", () => {
  it("distinguishes Forge worker from provider auto-merge and includes login", () => {
    expect(autoMergeMergeLineLabel(false)).toBe("After CI");
    expect(autoMergeMergeLineLabel(true)).toBe("Auto-merge");
    expect(autoMergeMergeLineLabel(true, "alice")).toBe("Auto-merge (@alice)");

    expect(autoMergeCancelTitle(false)).toBe("Cancel queued merge");
    expect(autoMergeCancelTitle(true)).toBe("Cancel auto-merge");
    expect(autoMergeCancelTitle(true, "alice")).toBe("Cancel auto-merge (enabled by @alice)");
  });
});

describe("autoMergeDetailNotice", () => {
  const base = {
    providerName: "GitHub",
    providerKind: "github",
    hasConflicts: false,
    ciState: "passed" as const,
    ciConfirmedPassed: true,
    blockedByRules: false,
    branchBehind: false,
    reviewBlocked: false,
  };

  it("reports confirmed conflicts and failing CI without claiming optional CI blocks merging", () => {
    expect(
      autoMergeDetailNotice({
        ...base,
        autoMergeEnabledBy: "alice",
        hasConflicts: true,
        ciState: "failed",
        ciConfirmedPassed: false,
      }),
    ).toEqual({
      message: "Auto-merge is enabled by @alice, but merge conflicts block merging; CI checks are also failing.",
      linkKind: "provider",
    });

    expect(
      autoMergeDetailNotice({
        ...base,
        autoMergeEnabledBy: "alice",
        hasConflicts: true,
      }),
    ).toEqual({
      message: "Auto-merge is enabled by @alice, but merge conflicts block merging.",
      linkKind: "provider",
    });

    expect(
      autoMergeDetailNotice({
        ...base,
        autoMergeEnabledBy: "alice",
        ciState: "failed",
        ciConfirmedPassed: false,
        reviewBlocked: true,
      }),
    ).toEqual({
      message: "Auto-merge is enabled by @alice on GitHub; CI checks are failing.",
      linkKind: "provider",
    });

    expect(
      autoMergeDetailNotice({
        ...base,
        autoMergeEnabledBy: "alice",
        ciState: "failed",
        ciConfirmedPassed: false,
        blockedByRules: true,
      }),
    ).toEqual({
      message:
        "Auto-merge is enabled by @alice, but branch protection or repository rules block merging; CI checks are also failing.",
      linkKind: "github_rules",
    });
  });

  it("shows who enabled auto-merge while CI is pending or when branch/review notices exist", () => {
    expect(autoMergeDetailNotice({ ...base, ciState: "pending", ciConfirmedPassed: false })).toBeNull();
    expect(
      autoMergeDetailNotice({
        ...base,
        autoMergeEnabledBy: "bob",
        ciState: "pending",
        ciConfirmedPassed: false,
      }),
    ).toEqual({
      message: "Auto-merge is enabled by @bob on GitHub; waiting for CI checks.",
      linkKind: "provider",
    });
    expect(autoMergeDetailNotice({ ...base, branchBehind: true })).toBeNull();
    expect(autoMergeDetailNotice({ ...base, autoMergeEnabledBy: "alice", branchBehind: true })).toEqual({
      message: "Auto-merge is enabled by @alice on GitHub.",
    });
  });

  it("preserves blocking-rules and waiting-on-requirements wording", () => {
    expect(autoMergeDetailNotice({ ...base, blockedByRules: true })).toEqual({
      message: "Auto-merge is enabled, but branch protection or repository rules block merging.",
      linkKind: "github_rules",
    });
    expect(autoMergeDetailNotice({ ...base, autoMergeEnabledBy: "alice" })).toEqual({
      message:
        "Auto-merge is enabled by @alice on GitHub; CI has passed, so it is waiting on other merge requirements.",
      linkKind: "provider",
    });
    expect(autoMergeDetailNotice({ ...base, ciConfirmedPassed: false })).toEqual({
      message: "Auto-merge is enabled on GitHub and waiting on its merge requirements.",
      linkKind: "provider",
    });
  });
});
