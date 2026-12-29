import { Effect } from "effect";
import { executeGeneratedApiRequest } from "../../api/generated-api.js";
import { retryIdempotentRead } from "../../api/retry-policy.js";
import type { AppRuntime } from "../../app/runtime.js";

/**
 * Counts the commits deleting a workspace could take with it that `headSha`
 * lacks. `onCount` gets undefined when the server could not count them and is
 * never called when the request fails; both leave the count unknown. Returns a
 * function that stops the request.
 */
export function countCommitsNotInPR(
  runtime: AppRuntime,
  workspaceId: string,
  headSha: string,
  onCount: (count: number | undefined) => void,
): () => void {
  return runtime.runCommand(
    executeGeneratedApiRequest("GET workspace commits not in pull request", (client, signal) =>
      client.WorkspacesService.getWorkspace({ id: workspaceId }, { pr_head: headSha }, { signal }),
    ).pipe(
      retryIdempotentRead,
      Effect.tap((found) => Effect.sync(() => onCount(found.commits_not_in_pr_head))),
    ),
    {
      operation: "count workspace commits before merge",
      safeContext: { workspaceId },
      // The count stays unknown, which leaves the workspace kept.
      onFailure: () => {},
    },
  ).interrupt;
}

/** Says what deleting `workspaces` workspaces holding `count` such commits would lose. */
export function commitsNotInPRNote(count: number, workspaces = 1): string {
  const place = workspaces === 1 ? "this workspace" : "these workspaces";
  const commits = count === 1 ? `1 commit in ${place} isn't` : `${count} commits in ${place} aren't`;
  return `${commits} in the pull request${workspaces === 1 ? "" : "s"}`;
}
