<script lang="ts">
  import { Checkbox, SegmentedControl } from "@kenn-io/kit-ui";
  import type { MergeMethod } from "../../stores/repo-operations.svelte.js";
  import ConfirmDialog from "../shared/ConfirmDialog.svelte";

  // Confirms merging several pull requests. Each one merges with its own
  // title and description; the method applies to all of them.
  interface Props {
    title: string;
    message: string;
    /** How many wait for pending CI before merging. */
    deferredCount: number;
    /** Methods every selected repository allows; undefined while loading. */
    methods: readonly MergeMethod[] | undefined;
    /** Repositories whose merge settings failed to load. */
    loadFailedRepos: readonly string[];
    /** Offer to delete the selected pull requests' workspaces. */
    hasWorkspaces: boolean;
    /** At least one workspace is known to hold nothing its pull request lacks. */
    canDeleteWorkspaces: boolean;
    /** Which workspaces the merge keeps whatever the choice, and why. */
    keptWorkspaceNotes: readonly string[];
    confirmLabel: string;
    onCancel: () => void;
    onConfirm: (choice: { method: MergeMethod; deleteWorkspaces: boolean }) => void;
  }

  let {
    title,
    message,
    deferredCount,
    methods,
    loadFailedRepos,
    hasWorkspaces,
    canDeleteWorkspaces,
    keptWorkspaceNotes,
    confirmLabel,
    onCancel,
    onConfirm,
  }: Props = $props();

  const methodLabels: Record<MergeMethod, string> = {
    squash: "Squash and merge",
    merge: "Create a merge commit",
    rebase: "Rebase and merge",
  };

  let chosen = $state<MergeMethod | undefined>(undefined);
  // Follow the repositories' methods as they load, keeping a still-valid choice.
  const method = $derived(chosen !== undefined && methods?.includes(chosen) ? chosen : methods?.[0]);
  // An untick outlasts late counts, as in the single merge dialog.
  let deleteWanted = $state(true);
  const deleteWorkspaces = $derived(canDeleteWorkspaces && deleteWanted);

  const hint = $derived(
    [
      loadFailedRepos.length > 0
        ? `Could not load merge settings for ${loadFailedRepos.join(", ")}. Close and reopen this dialog to try again.`
        : methods === undefined
          ? "Loading merge methods..."
          : "",
      methods?.length === 0 ? "These repositories share no merge method. Merge them separately." : "",
      deferredCount === 1
        ? "1 has checks that are pending or not read yet, and merges once pending checks pass. If none are pending, it does not merge and you can try again."
        : "",
      deferredCount > 1
        ? `${deferredCount} have checks that are pending or not read yet, and merge once pending checks pass. If a pull request has none pending, it does not merge and you can try again.`
        : "",
    ]
      .filter(Boolean)
      .join(" "),
  );

  function confirm(): void {
    if (method) onConfirm({ method, deleteWorkspaces });
  }
</script>

<ConfirmDialog
  open
  {title}
  {message}
  hint={hint || undefined}
  {confirmLabel}
  confirmDisabled={!method}
  width={460}
  frameId="item-merge-confirm"
  {onCancel}
  onConfirm={confirm}
>
  {#if methods && methods.length > 1}
    <SegmentedControl
      block
      options={methods.map((option) => ({ value: option, label: methodLabels[option] }))}
      value={method ?? ""}
      onchange={(value) => {
        chosen = value as MergeMethod;
      }}
      ariaLabel="Merge method"
    />
  {/if}
  {#if hasWorkspaces}
    <Checkbox
      checked={deleteWorkspaces}
      disabled={!canDeleteWorkspaces}
      label="Delete workspaces after merge"
      onchange={(checked) => {
        deleteWanted = checked;
      }}
    />
    {#each keptWorkspaceNotes as note (note)}
      <p class="kept-workspaces-note" role="status">{note}</p>
    {/each}
  {/if}
</ConfirmDialog>

<style>
  .kept-workspaces-note {
    margin: 0;
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
    text-wrap: balance;
  }
</style>
