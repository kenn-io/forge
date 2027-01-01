import type { StackContextResponse } from "../../api/generated/models/stackContextResponse.js";
import { canonicalProvider } from "../../api/provider-routes.js";
import { nativeStackMembersBelow } from "./stack-merge.js";

/** One reason a pull request cannot merge yet, as the merge warnings chip lists it. */
export type MergeWarningEntry = {
  kind: "conflict" | "blocked" | "behind" | "required-checks" | "server";
  text: string;
};

export function ciChecksHavePending(checksJSON: string): boolean {
  if (!checksJSON) return false;
  try {
    const checks = JSON.parse(checksJSON) as Array<{ status?: string }>;
    return checks.some((check) => check.status !== "completed");
  } catch {
    return false;
  }
}

export function ciStatusIsPending(status: string): boolean {
  return ["pending", "in_progress", "queued"].includes(status.toLowerCase());
}

export function ciStatusHasFailed(status: string): boolean {
  return ["failure", "failed", "error", "cancelled", "canceled", "timed_out"].includes(status.toLowerCase());
}

export function shouldDeferMergeForCI(status: string, checksJSON: string): boolean {
  // The backend rejects a deferred merge once aggregate CI has failed, so a
  // failed pipeline with a check still running must use the normal merge path
  // rather than route to the deferred endpoint that would 409.
  if (ciStatusHasFailed(status)) return false;
  return ciStatusIsPending(status) || ciChecksHavePending(checksJSON);
}

/**
 * Whether the provider refuses to merge the pull request right now. GitHub and
 * GitLab report "blocked" when branch protection or repository rules stop the
 * merge, including required checks that are pending or have not reported at
 * all. A check that has not reported has a row in the synced checks only when
 * the credential could read the rules requiring it, so this state stays the
 * signal for the rest. Providers without the signal never report "blocked".
 */
export function providerBlocksMerge(pr: { State: string; MergeableState: string }): boolean {
  return pr.State === "open" && pr.MergeableState === "blocked";
}

/**
 * Whether the pull request must catch up with its base before it can merge.
 * GitHub reports "behind" when a required check demands an up-to-date branch,
 * and GitLab when the merge request must be rebased. Other providers never
 * report it. A queue target is tested against the latest base by the queue.
 */
export function behindBlocksMerge(pr: { State: string; MergeableState: string }, queueTarget: boolean): boolean {
  return pr.State === "open" && pr.MergeableState === "behind" && !queueTarget;
}

/** Whether GitHub requires a review, the only provider that reports this. */
export function reviewIsRequired(pr: { ReviewDecision: string }): boolean {
  return pr.ReviewDecision.trim().toUpperCase() === "REVIEW_REQUIRED";
}

/** How branch protection and repository rules treat the merge credential's merge. */
export type MergeRules = "clear" | "blocked_bypassable" | "blocked";
export type MergeCI = "pending" | "passed" | "failed";

/**
 * The rules as the credential that merges sees them, which can be clear where
 * the sync credential sees blocked. They are read, and so apply, only while
 * the synced provider state is blocked. Until the merge credential's answer
 * arrives (""), providers with the merge_credential_rules capability offer the
 * merge without a bypass: the sync credential cannot speak for the merge
 * credential, and the provider refuses a merge its rules block. Elsewhere the
 * synced blocked state decides.
 */
export function mergeRules(
  pr: { State: string; MergeableState: string; merge_rules: string },
  mergeCredentialRules: boolean,
): MergeRules {
  if (!providerBlocksMerge(pr)) return "clear";
  return (pr.merge_rules || (mergeCredentialRules ? "clear" : "blocked")) as MergeRules;
}

export function mergeCI(pr: { CIStatus: string; CIChecksJSON: string }): MergeCI {
  if (ciStatusHasFailed(pr.CIStatus)) return "failed";
  return shouldDeferMergeForCI(pr.CIStatus, pr.CIChecksJSON) ? "pending" : "passed";
}

export interface MergeActionState {
  /** "Merge after CI" queues a merge that needs no bypass tick. */
  mergeAfterCI: boolean;
  /** An immediate merge is allowed, needs the bypass tick, or is unavailable. */
  immediate: "allowed" | "needs_bypass" | "unavailable";
  /** Why the merge button is disabled, or undefined while it is enabled. */
  disabledReason: string | undefined;
  /** Why the list menu, which has no bypass checkbox, cannot merge. */
  menuDisabledReason: string | undefined;
}

/**
 * The merge button and window states (context/deferred-merge.md). Pending CI
 * offers "Merge after CI" whatever the rules, because GitHub reports running
 * required checks as blocked. Callers keep their own handling of failed CI.
 */
export function mergeActionState(ci: MergeCI, rules: MergeRules, queueTarget: boolean): MergeActionState {
  const immediate =
    queueTarget || rules === "clear" ? "allowed" : rules === "blocked_bypassable" ? "needs_bypass" : "unavailable";
  const mergeAfterCI = ci === "pending";
  const disabledReason =
    !mergeAfterCI && immediate === "unavailable" ? "Blocked by branch protection or repository rules" : undefined;
  const menuDisabledReason =
    disabledReason ??
    (!mergeAfterCI && immediate === "needs_bypass"
      ? "Needs a bypass of branch protection or repository rules; merge it from the pull request page"
      : undefined);
  return { mergeAfterCI, immediate, disabledReason, menuDisabledReason };
}

/**
 * Whether the required review stops the merge credential now. A credential that
 * the rules do not block, and a queue target, can still merge.
 */
export function reviewBlocksMerge(
  pr: { State: string; ReviewDecision: string },
  merge: MergeActionState | undefined,
): boolean {
  return pr.State === "open" && reviewIsRequired(pr) && merge !== undefined && merge.immediate !== "allowed";
}

const GIT_TRAILER_LINE = /^[A-Za-z0-9-]+[ \t]*:[ \t]*(?!\/\/)/;
// Git's trailer.c matches git-generated prefixes case-sensitively.
const GIT_SIGNED_OFF_BY = /^Signed-off-by: /;
const GIT_CHERRY_PICK_LINE = /^\(cherry picked from commit /;

/**
 * Whether the final paragraph of a commit message is a Git trailer block, so
 * appending another trailer must follow on the next line instead of starting a
 * new paragraph that hides the earlier trailers from `git interpret-trailers`.
 * Matches Git's trailer.c rules: either every line is a trailer/continuation,
 * or the paragraph contains a Git-generated trailer (Signed-off-by / cherry
 * pick) with at least 25% trailer lines.
 */
function endsWithGitTrailerBlock(message: string): boolean {
  const trimmed = message.trimEnd();
  if (trimmed === "") return false;
  const lines = trimmed.split("\n");
  let start = lines.length - 1;
  while (start > 0 && lines[start - 1]!.trim() !== "") {
    start -= 1;
  }
  let trailerLines = 0;
  let nonTrailerLines = 0;
  let hasGitGenerated = false;
  let inTrailer = false;
  for (let i = start; i < lines.length; i += 1) {
    const line = lines[i]!;
    if (line.startsWith("#")) {
      inTrailer = false;
      continue;
    }
    if (GIT_CHERRY_PICK_LINE.test(line)) {
      trailerLines += 1;
      hasGitGenerated = true;
      inTrailer = false;
      continue;
    }
    if (GIT_TRAILER_LINE.test(line)) {
      trailerLines += 1;
      if (GIT_SIGNED_OFF_BY.test(line)) hasGitGenerated = true;
      inTrailer = true;
      continue;
    }
    if (inTrailer && /^[ \t]+\S/.test(line)) {
      trailerLines += 1;
      continue;
    }
    inTrailer = false;
    nonTrailerLines += 1;
  }
  if (trailerLines === 0) return false;
  if (nonTrailerLines === 0) return true;
  return hasGitGenerated && trailerLines * 3 >= nonTrailerLines;
}

/**
 * The commit title and message a merge starts from, before the user edits them.
 * Only GitHub gives an author an address that follows from the login. On another
 * provider that address would credit whoever owns the login on GitHub, so the
 * message names no co-author there.
 */
export function defaultMergeCommit(pr: {
  provider: string;
  number: number;
  title: string;
  body?: string | undefined;
  author: string;
  authorDisplayName: string;
}): { title: string; message: string } {
  const title = `${pr.title} (#${pr.number})`;
  if (canonicalProvider(pr.provider) !== "github") return { title, message: pr.body ?? "" };
  const coAuthor = `Co-authored-by: ${pr.authorDisplayName || pr.author} <${pr.author}@users.noreply.github.com>`;
  const body = (pr.body ?? "").replace(/\r\n/g, "\n").trimEnd();
  if (!body) return { title, message: coAuthor };
  const separator = endsWithGitTrailerBlock(body) ? "\n" : "\n\n";
  return { title, message: `${body}${separator}${coAuthor}` };
}

/** The merge dialog props that add a note, a warning, a choice, or a second action. */
export interface MergeDialogContent {
  deferUntilChecksPass: boolean;
  ciFailed: boolean;
  isDraft: boolean;
  alreadyQueued: boolean;
  immediateMergeBlocked: boolean;
  canBypassRules: boolean;
  workspaceId: string | undefined;
  stackNote: string | undefined;
  /** The stack, when the provider owns it: a merge lands every unmerged member below its target. */
  nativeStack: StackContextResponse | undefined;
}

/**
 * Whether the merge dialog for a merge queue target has no choice or warning,
 * so the merge button can enqueue without it. Stack context never needs the
 * dialog: the provider reports the queue only for a pull request whose base
 * branch has one, and decides what its queue entry lands.
 */
export function mergeQueueDialogAsksNothing(content: MergeDialogContent): boolean {
  return (
    !content.deferUntilChecksPass &&
    !content.ciFailed &&
    !content.isDraft &&
    !content.alreadyQueued &&
    !(content.immediateMergeBlocked && content.canBypassRules) &&
    !content.workspaceId
  );
}

/**
 * CI across the members below a native stack merge's target, which land with
 * it: the members whose CI failed and those whose CI still runs.
 */
export function nativeStackBelowCI(
  stack: StackContextResponse | undefined,
  number: number,
): { failed: number[]; pending: number[] } {
  const below = nativeStackMembersBelow(stack, number);
  return {
    failed: below.filter((member) => ciStatusHasFailed(member.ci_status)).map((member) => member.number),
    pending: below.filter((member) => ciStatusIsPending(member.ci_status)).map((member) => member.number),
  };
}
