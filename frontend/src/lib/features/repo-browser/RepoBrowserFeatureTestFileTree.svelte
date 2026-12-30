<script lang="ts">
  import type { FileTreeEntry, FileTreeRowTextDecoration } from "../../components/diff/file-tree-entry.js";

  interface Props {
    entries: FileTreeEntry[];
    decorationKey?: unknown;
    selectedPathRevealKey?: number;
    getRowDecoration?: ((path: string) => FileTreeRowTextDecoration | null) | undefined;
    onSelect?: ((path: string) => void) | undefined;
    onVisiblePathsChange?: ((paths: readonly string[]) => void) | undefined;
  }

  let { entries, decorationKey, selectedPathRevealKey, getRowDecoration, onSelect, onVisiblePathsChange }: Props =
    $props();

  $effect(() => {
    onVisiblePathsChange?.(entries.map((entry) => entry.path));
  });

  function decorationFor(path: string): FileTreeRowTextDecoration | null {
    void decorationKey;
    return getRowDecoration?.(path) ?? null;
  }
</script>

<span data-testid="tree-reveal-key">{selectedPathRevealKey}</span>

{#each entries as entry (entry.path)}
  {@const decoration = decorationFor(entry.path)}
  <button type="button" onclick={() => onSelect?.(entry.path)}>
    <span>{entry.path}</span>
    {#if decoration}
      <span data-testid="tree-decoration" title={decoration.title}>{decoration.text}</span>
    {/if}
  </button>
{/each}
