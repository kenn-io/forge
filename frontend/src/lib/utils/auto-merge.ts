export interface DeferredMergeIndicatorInput {
  readonly autoMergeEnabled?: boolean | undefined;
  readonly autoMergeEnabledBy?: string | undefined;
  readonly conflict?: boolean | undefined;
  readonly ciFailed?: boolean | undefined;
  readonly ciPending?: boolean | undefined;
}

/**
 * Tooltip / aria-label for the compact clock badge shown when a pull request
 * has either Forge's CI-wait worker or provider auto-merge active.
 */
export function deferredMergeIndicatorLabel(input: DeferredMergeIndicatorInput): string {
  if (!input.autoMergeEnabled) {
    return "Merges after CI";
  }
  const by = (input.autoMergeEnabledBy ?? "").trim();
  const base = by ? `Auto-merge enabled by @${by}` : "Auto-merge enabled";
  const notes: string[] = [];
  if (input.conflict) notes.push("blocked by merge conflicts");
  if (input.ciFailed) notes.push("CI failing");
  else if (input.ciPending) notes.push("waiting for CI");
  if (notes.length > 0) {
    return `${base} — ${notes.join("; ")}`;
  }
  return base;
}

/** Label for the Merge status line in workspace hover cards. */
export function autoMergeMergeLineLabel(autoMergeEnabled: boolean, autoMergeEnabledBy?: string): string {
  if (!autoMergeEnabled) {
    return "After CI";
  }
  const by = (autoMergeEnabledBy ?? "").trim();
  return by ? `Auto-merge (@${by})` : "Auto-merge";
}

/** Tooltip for the clickable merge button while a deferred merge or auto-merge is active. */
export function autoMergeCancelTitle(autoMergeEnabled: boolean, autoMergeEnabledBy?: string): string {
  if (!autoMergeEnabled) {
    return "Cancel queued merge";
  }
  const by = (autoMergeEnabledBy ?? "").trim();
  return by ? `Cancel auto-merge (enabled by @${by})` : "Cancel auto-merge";
}

export interface AutoMergeDetailNoticeInput {
  readonly providerName: string;
  readonly providerKind: string;
  readonly autoMergeEnabledBy?: string | undefined;
  readonly hasConflicts: boolean;
  readonly ciState: "passed" | "pending" | "failed";
  readonly ciConfirmedPassed: boolean;
  readonly blockedByRules: boolean;
  readonly branchBehind: boolean;
  readonly reviewBlocked: boolean;
}

export interface AutoMergeDetailNotice {
  readonly message: string;
  readonly linkKind?: "github_rules" | "provider";
}

/**
 * Status notice explaining who enabled provider auto-merge and why the provider
 * has not merged the pull request yet. Confirmed blockers (merge conflicts and
 * blocking rules) are stated as blocking; failing CI is reported as a fact
 * without claiming optional checks block merging.
 */
export function autoMergeDetailNotice(input: AutoMergeDetailNoticeInput): AutoMergeDetailNotice | null {
  const by = (input.autoMergeEnabledBy ?? "").trim();
  const subject = by ? `Auto-merge is enabled by @${by}` : "Auto-merge is enabled";

  if (input.hasConflicts) {
    const suffix = input.ciState === "failed" ? "; CI checks are also failing." : ".";
    return {
      message: `${subject}, but merge conflicts block merging${suffix}`,
      linkKind: "provider",
    };
  }
  if (input.ciState === "failed") {
    if (input.blockedByRules && !input.branchBehind && !input.reviewBlocked) {
      return {
        message: `${subject}, but branch protection or repository rules block merging; CI checks are also failing.`,
        linkKind: input.providerKind === "github" ? "github_rules" : "provider",
      };
    }
    return {
      message: `${subject} on ${input.providerName}; CI checks are failing.`,
      linkKind: "provider",
    };
  }
  if (input.branchBehind || input.reviewBlocked) {
    if (!by) {
      return null;
    }
    return {
      message: `${subject} on ${input.providerName}.`,
    };
  }
  if (input.ciState === "pending") {
    if (!by) {
      return null;
    }
    return {
      message: `${subject} on ${input.providerName}; waiting for CI checks.`,
      linkKind: "provider",
    };
  }
  if (input.blockedByRules) {
    return {
      message: `${subject}, but branch protection or repository rules block merging.`,
      linkKind: input.providerKind === "github" ? "github_rules" : "provider",
    };
  }
  if (input.ciConfirmedPassed) {
    return {
      message: `${subject} on ${input.providerName}; CI has passed, so it is waiting on other merge requirements.`,
      linkKind: "provider",
    };
  }
  return {
    message: `${subject} on ${input.providerName} and waiting on its merge requirements.`,
    linkKind: "provider",
  };
}
