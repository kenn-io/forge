<script lang="ts">
  import { onDestroy } from "svelte";
  import DiffScopePicker from "../diff/DiffScopePicker.svelte";
  import DiffToolbar from "../diff/DiffToolbar.svelte";
  import DiffView from "../diff/DiffView.svelte";
  import { getStores } from "../../context.js";
  import type { WorkspaceDiffBase } from "../../stores/diff.svelte.js";

  interface Props {
    workspaceID: string;
    workspaceHostKey?: string | undefined;
    provider: string;
    platformHost?: string | undefined;
    repoOwner: string;
    repoName: string;
    repoPath: string;
    itemNumber: number;
    active?: boolean;
    refreshToken?: number;
    diffRefreshToken?: number;
    disabled?: boolean;
    showMergeTarget?: boolean;
    defaultBase?: WorkspaceDiffBase | null;
    branchStart?: boolean;
  }

  const {
    workspaceID,
    workspaceHostKey = undefined,
    provider,
    platformHost,
    repoOwner,
    repoName,
    repoPath,
    itemNumber,
    active = false,
    refreshToken = 0,
    diffRefreshToken = 0,
    disabled = false,
    showMergeTarget = true,
    defaultBase = null,
    branchStart = false,
  }: Props = $props();
  const { diff } = getStores();

  // The default follows the workspace's git state until the user picks a base.
  let chosenBase = $state<WorkspaceDiffBase | null>(null);
  const selectedBase = $derived(chosenBase ?? defaultBase ?? "head");
  const base = $derived(
    !showMergeTarget && selectedBase === "merge-target" ? "head" : selectedBase
  );
  let loadedKey = "";
  let loadedIdentity = "";
  let loadedDiffRefreshToken = 0;
  let activeLoad: {
    workspaceID: string;
    workspaceHostKey?: string | undefined;
    token: object;
  } | null = null;

  function cancelActiveLoad(): void {
    if (!activeLoad) return;
    diff.cancelWorkspaceDiff(activeLoad.workspaceID, activeLoad.workspaceHostKey, activeLoad.token);
    activeLoad = null;
  }

  onDestroy(cancelActiveLoad);

  $effect(() => {
    if (!active) {
      cancelActiveLoad();
      loadedKey = "";
      return;
    }
    const identity = `${workspaceHostKey ?? "self"}:${workspaceID}:${base}`;
    const key = `${identity}:${refreshToken}:${diffRefreshToken}`;
    if (loadedKey === key) return;
    const preserveVisible = loadedIdentity === identity && diffRefreshToken !== loadedDiffRefreshToken;
    cancelActiveLoad();
    const loadToken = {};
    activeLoad = { workspaceID, workspaceHostKey, token: loadToken };
    loadedKey = key;
    loadedIdentity = identity;
    loadedDiffRefreshToken = diffRefreshToken;
    void diff.loadWorkspaceDiff(workspaceID, base, false, {
      refreshCommits: refreshToken > 0 && !preserveVisible,
      workspaceHostKey,
      preserveVisible,
      loadToken,
    });
  });

  function selectBase(nextBase: WorkspaceDiffBase): void {
    if (disabled) return;
    chosenBase = nextBase;
  }
</script>

<section class="workspace-diff" aria-label="Workspace Diff">
  <div class="workspace-diff-scope">
    <span class="scope-label">Compare</span>
    <div
      class="scope-toggle"
      class:scope-toggle--two={!showMergeTarget}
      role="group"
      aria-label="Workspace diff base"
    >
      <button
        class="scope-btn"
        class:scope-btn--active={base === "head"}
        aria-pressed={base === "head"}
        aria-label="Compare with HEAD"
        title="HEAD"
        disabled={disabled}
        onclick={() => selectBase("head")}
      >
        HEAD
      </button>
      <button
        class="scope-btn scope-btn--wide"
        class:scope-btn--active={base === "pushed"}
        aria-pressed={base === "pushed"}
        aria-label={branchStart ? "Compare with branch start" : "Compare with pushed branch"}
        title={branchStart ? "Branch start" : "Pushed branch"}
        disabled={disabled}
        onclick={() => selectBase("pushed")}
      >
        Branch
      </button>
      {#if showMergeTarget}
        <button
          class="scope-btn scope-btn--wide"
          class:scope-btn--active={base === "merge-target"}
          aria-pressed={base === "merge-target"}
          aria-label="Compare with merge target"
          title="Merge target"
          disabled={disabled}
          onclick={() => selectBase("merge-target")}
        >
          Target
        </button>
      {/if}
    </div>
    {#if showMergeTarget}
      <DiffScopePicker compact {disabled} />
    {/if}
  </div>
  <DiffToolbar
    compact
    showRichPreview={false}
    showFileJump
    showScopePicker={false}
    {disabled}
  />
  <div class="workspace-diff-layout">
    <div class="workspace-diff-main">
      <DiffView
        {provider}
        {platformHost}
        owner={repoOwner}
        name={repoName}
        {repoPath}
        number={itemNumber}
        loadOnMount={false}
        keyboardActive={false}
        pageKeyboardActive={active}
        richPreviewEnabled={false}
        contextExpansionEnabled
        reviewMode="disabled"
      />
    </div>
  </div>
</section>

<style>
  .workspace-diff {
    display: flex;
    flex-direction: column;
    container-type: inline-size;
    height: 100%;
    min-width: 0;
    overflow: hidden;
    background: var(--diff-bg);
  }

  .workspace-diff-scope {
    position: relative;
    z-index: 70;
    display: flex;
    align-items: center;
    gap: 8px;
    min-height: 32px;
    padding: 5px 12px;
    border-bottom: 1px solid var(--diff-border);
    background: var(--bg-surface);
    flex-shrink: 0;
  }

  .workspace-diff-scope :global(.diff-scope-picker) {
    margin-left: auto;
  }

  .scope-label {
    color: var(--text-secondary);
    font-size: var(--font-size-xs);
    font-weight: 600;
    text-transform: var(--label-transform, uppercase);
    letter-spacing: var(--letter-spacing-label, 0.08em);
  }

  .scope-toggle {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    width: 184px;
    flex: 0 1 184px;
    min-width: 164px;
    padding: 2px;
    border: 1px solid var(--border-muted);
    border-radius: 4px;
    background: var(--bg-inset);
  }

  .scope-toggle--two {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    width: 128px;
    flex-basis: 128px;
    min-width: 116px;
  }

  .scope-btn {
    min-width: 0;
    height: 22px;
    padding: 0 6px;
    border: 0;
    border-radius: 3px;
    background: transparent;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
    font-weight: 600;
    cursor: pointer;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .scope-btn:hover:not(:disabled) {
    color: var(--text-primary);
  }

  .scope-btn--active:not(:disabled) {
    background: var(--accent-blue);
    color: var(--text-on-accent);
  }

  .scope-btn--active:hover:not(:disabled) {
    color: var(--text-on-accent);
  }

  .scope-btn:disabled {
    cursor: not-allowed;
    color: color-mix(in srgb, var(--text-muted) 75%, var(--bg-surface));
    background: var(--bg-surface);
    opacity: unset;
  }

  .scope-btn--active:disabled {
    background: color-mix(in srgb, var(--text-muted) 28%, var(--bg-surface));
    color: color-mix(in srgb, var(--text-muted) 80%, var(--text-primary));
    box-shadow: inset 0 0 0 1px
      color-mix(in srgb, var(--text-muted) 35%, var(--border-muted));
  }

  .workspace-diff-layout {
    display: flex;
    flex: 1;
    min-height: 0;
    overflow: hidden;
  }

  .workspace-diff-main {
    display: flex;
    flex: 1;
    min-width: 0;
    overflow: hidden;
  }

</style>
