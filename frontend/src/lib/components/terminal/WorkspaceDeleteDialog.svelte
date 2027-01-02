<script lang="ts">
  import type { ComponentProps } from "svelte";
  import { untrack } from "svelte";
  import { Effect } from "effect";
  import { executeGeneratedApiRequest } from "../../api/generated-api.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import ConfirmDialog from "../shared/ConfirmDialog.svelte";

  // Delete-workspace confirmation that warns about commits the delete would
  // lose, and asks a second time before losing them.
  type Props = Omit<ComponentProps<typeof ConfirmDialog>, "onConfirm"> & {
    /** Workspaces on this computer that confirming deletes. */
    workspaceIds: string[];
    /** A delete of several workspaces, which keeps any with uncommitted changes. */
    bulk?: boolean;
    /** Confirming also deletes remote workspaces, which are not checked. */
    uncheckedRemote?: boolean;
    /** Local-only commit count already reported by a refused delete response. */
    serverCommitCount?: number | undefined;
    /** Confirmation token reported by a refused delete response. */
    serverDiscardToken?: string | undefined;
    onConfirm: (
      event: MouseEvent,
      confirmation: {
        discardCommits: boolean;
        discardCommitIds?: readonly string[];
        discardToken?: string | undefined;
      },
    ) => void;
  };

  let {
    workspaceIds,
    bulk = false,
    uncheckedRemote = false,
    serverCommitCount = undefined,
    serverDiscardToken = undefined,
    open,
    title,
    message,
    hint = undefined,
    confirmLabel,
    onConfirm,
    ...dialog
  }: Props = $props();

  const runtime = getAppRuntime();
  // A string, so a rebuilt array of the same IDs does not start a new check.
  const idsKey = $derived(JSON.stringify(workspaceIds));
  type Check = { count: number; checkedIds: string[]; discardToken?: string | undefined } | "checking" | "failed";
  let check = $state.raw<Check>("checking");
  // Stops the running check, so a closed dialog ignores its answer.
  let interruptCheck: (() => void) | undefined;
  let secondAsk = $state(false);

  $effect(() => {
    if (!open) return;
    const ids = JSON.parse(idsKey) as string[];
    const reportedCount = serverCommitCount;
    const reportedToken = serverDiscardToken;
    return untrack(() => {
      if (reportedCount !== undefined && reportedCount > 0) {
        check = {
          count: reportedCount,
          checkedIds: ids,
          ...(reportedToken ? { discardToken: reportedToken } : {}),
        };
        secondAsk = true;
        return;
      }
      secondAsk = false;
      if (ids.length === 0) {
        check = { count: 0, checkedIds: [] };
        return;
      }
      startCheck(ids, (result) => {
        check = result;
      });
      return () => interruptCheck?.();
    });
  });

  function startCheck(ids: string[], settle: (result: Check) => void): void {
    check = "checking";
    interruptCheck = runtime.runCommand(
      executeGeneratedApiRequest("count local-only commits", (client, signal) =>
        client.WorkspacesService.getWorkspaceLocalOnlyCommits(bulk ? { id: ids, skip_dirty: true } : { id: ids }, {
          signal,
        }),
      ).pipe(
        Effect.tap(({ count, checked_ids, discard_token }) =>
          Effect.sync(() =>
            settle({
              count,
              checkedIds: checked_ids ?? ids,
              ...(discard_token ? { discardToken: discard_token } : {}),
            }),
          ),
        ),
      ),
      {
        operation: "count local-only commits",
        safeContext: { workspaces: ids.length },
        onFailure: () => settle("failed"),
      },
    ).interrupt;
  }

  const count = $derived(typeof check === "string" ? 0 : check.count);
  const atRisk = $derived(check === "failed" || count > 0);
  const commits = $derived(count === 1 ? "1 commit" : `${count} commits`);
  const holder = $derived(bulk ? "these workspaces" : "this workspace");
  const warning = $derived.by(() => {
    if (check === "checking") return "Checking for commits that exist only here…";
    if (check === "failed") return "Forge couldn't check for commits that exist only here.";
    if (count === 0) return undefined;
    const exist = count === 1 ? "exists" : "exist";
    return `${commits} ${exist} only in ${holder}.`;
  });
  const remoteNote = $derived(
    uncheckedRemote && workspaceIds.length > 0
      ? "The commit check covers only workspaces on this computer; remote workspaces were not checked."
      : undefined,
  );
  const firstHint = $derived(
    check === "checking" ? warning : [warning, remoteNote, hint].filter(Boolean).join(" ") || undefined,
  );
  const secondMessage = $derived.by(() => {
    const after = `can't be recovered after ${bulk ? "they're" : "it's"} deleted.`;
    if (check === "failed") return `Any commits that exist only in ${holder} ${after}`;
    return count === 1 ? `It exists only in ${holder} and ${after}` : `They exist only in ${holder} and ${after}`;
  });

  function askAgain(): void {
    secondAsk = true;
  }

  function confirm(event: MouseEvent): void {
    if (atRisk && !secondAsk) {
      askAgain();
      return;
    }
    // A double-click on the first button lands here and must not answer the second ask.
    if (secondAsk && event.detail > 1) return;
    if (secondAsk) {
      const discardCommitIds = typeof check === "object" ? check.checkedIds : workspaceIds;
      const discardToken = typeof check === "object" ? check.discardToken : undefined;
      onConfirm(event, {
        discardCommits: true,
        discardCommitIds,
        ...(discardToken ? { discardToken } : {}),
      });
      return;
    }
    if (workspaceIds.length === 0) {
      onConfirm(event, { discardCommits: false });
      return;
    }
    // An agent may have committed since the dialog opened.
    startCheck(workspaceIds, (result) => {
      check = result;
      if (atRisk) askAgain();
      else onConfirm(event, { discardCommits: false });
    });
  }
</script>

<!-- The second question is a new dialog, so focus starts on its safe answer. -->
{#key secondAsk}
  <ConfirmDialog
    {...dialog}
    {open}
    title={secondAsk ? (check === "failed" ? "Delete without checking?" : `Delete ${commits}?`) : title}
    message={secondAsk ? [secondMessage, remoteNote].filter(Boolean).join(" ") : message}
    hint={secondAsk ? undefined : firstHint}
    confirmLabel={secondAsk ? `Delete ${bulk ? "workspaces" : "workspace"} and commits` : confirmLabel}
    confirmDisabled={check === "checking"}
    onConfirm={confirm}
  />
{/key}
