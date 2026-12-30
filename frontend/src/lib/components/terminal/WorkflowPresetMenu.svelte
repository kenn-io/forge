<script lang="ts">
  import { mountTerminalPopover } from "./terminal-popover.js";
  import { escapeLayer } from "@kenn-io/kit-ui";
  import ChevronDownIcon from "@lucide/svelte/icons/chevron-down";
  import PlayIcon from "@lucide/svelte/icons/play";
  import SaveIcon from "@lucide/svelte/icons/save";
  import TrashIcon from "@lucide/svelte/icons/trash-2";
  import type { WorkflowPreset } from "./workflow-presets";

  interface Props {
    presets: WorkflowPreset[];
    selectedPresetId?: string | null;
    applying?: boolean;
    disabled?: boolean;
    /** False while the workspace host is parked/hidden: closes the popover
     *  so its window listeners don't outlive the visible surface. */
    hostVisible?: boolean;
    onSaveNew?: (() => void) | undefined;
    onUpdate?: ((presetId: string) => void) | undefined;
    onApply?: ((presetId: string) => void) | undefined;
    onDelete?: ((presetId: string) => void) | undefined;
  }

  const {
    presets,
    selectedPresetId = null,
    applying = false,
    disabled = false,
    hostVisible = true,
    onSaveNew,
    onUpdate,
    onApply,
    onDelete,
  }: Props = $props();

  let open = $state(false);
  let rootEl = $state<HTMLDivElement | null>(null);
  let panelEl = $state<HTMLDivElement | null>(null);

  const selectedPreset = $derived(
    presets.find((preset) => preset.id === selectedPresetId) ?? null,
  );

  $effect(() => {
    if (disabled || !hostVisible) open = false;
  });

  $effect(() => {
    if (!open) return;

    function onPointerDown(ev: PointerEvent): void {
      if (rootEl && ev.target instanceof Node && (rootEl.contains(ev.target) || panelEl?.contains(ev.target))) {
        return;
      }
      open = false;
    }

    const removeLayer = escapeLayer(() => {
      open = false;
      rootEl?.querySelector("button")?.focus();
    }, panelEl);

    // Captured on pointerdown: xterm stops some mousedown events, such as a
    // Shift-press in a terminal that tracks the mouse.
    window.addEventListener("pointerdown", onPointerDown, true);
    return () => {
      removeLayer();
      window.removeEventListener("pointerdown", onPointerDown, true);
    };
  });
</script>

<div class="preset-menu" bind:this={rootEl}>
  <button
    class="preset-trigger"
    type="button"
    title="Workflow presets"
    aria-label="Workflow presets"
    aria-haspopup="true"
    aria-expanded={open}
    disabled={disabled || applying}
    onclick={() => {
      if (disabled) return;
      open = !open;
    }}
  >
    <SaveIcon size="12" strokeWidth="2" aria-hidden="true" />
    <ChevronDownIcon size="12" strokeWidth="2" aria-hidden="true" />
  </button>
  {#if open}
    <div
      class="preset-popover"
      bind:this={panelEl}
      {@attach (node) => mountTerminalPopover(node, rootEl!)}
      role="dialog"
      aria-label="Workflow presets"
    >
      <div class="popover-heading">Workflow presets</div>
      <button
        class="preset-command"
        type="button"
        disabled={disabled}
        onclick={() => {
          if (disabled) return;
          open = false;
          onSaveNew?.();
        }}
      >
        <SaveIcon size="13" strokeWidth="2" aria-hidden="true" />
        <span>Save as preset</span>
      </button>
      <button
        class="preset-command"
        type="button"
        disabled={disabled || !selectedPreset}
        onclick={() => {
          if (disabled) return;
          if (!selectedPreset) return;
          open = false;
          onUpdate?.(selectedPreset.id);
        }}
      >
        <SaveIcon size="13" strokeWidth="2" aria-hidden="true" />
        <span>Update selected</span>
      </button>
      <div class="preset-list">
        {#if presets.length === 0}
          <div class="empty-presets">No presets saved</div>
        {:else}
          {#each presets as preset (preset.id)}
            <div class={["preset-row", { selected: preset.id === selectedPresetId }]}>
              <button
                class="preset-apply"
                type="button"
                disabled={disabled || applying}
                onclick={() => {
                  if (disabled) return;
                  open = false;
                  onApply?.(preset.id);
                }}
              >
                <PlayIcon size="12" strokeWidth="2.2" aria-hidden="true" />
                <span>{preset.name}</span>
              </button>
              <button
                class="preset-delete"
                type="button"
                aria-label={`Delete ${preset.name}`}
                disabled={disabled}
                onclick={() => {
                  if (disabled) return;
                  onDelete?.(preset.id);
                }}
              >
                <TrashIcon size="12" strokeWidth="2.2" aria-hidden="true" />
              </button>
            </div>
          {/each}
        {/if}
      </div>
    </div>
  {/if}
</div>

<style>
  .preset-menu {
    position: relative;
  }

  .preset-trigger {
    display: inline-flex;
    align-items: center;
    gap: var(--space-2);
    height: 22px;
    padding: 0 7px;
    border: 1px solid var(--border-default);
    border-radius: 3px;
    background: var(--bg-surface);
    color: var(--text-secondary);
    font: inherit;
    font-size: var(--font-size-sm);
    font-weight: 600;
    cursor: pointer;
  }

  .preset-trigger:hover:not(:disabled),
  .preset-trigger[aria-expanded="true"] {
    background: var(--bg-surface-hover);
    color: var(--text-primary);
    border-color: var(--accent-blue);
  }

  .preset-trigger:disabled {
    opacity: var(--opacity-disabled);
    cursor: wait;
  }

  .preset-popover {
    position: fixed;
    z-index: calc(var(--z-overlay) - 1);
    width: 260px;
    padding: 4px;
    border: 1px solid var(--border-default);
    border-radius: 4px;
    background: var(--bg-surface);
    box-shadow: var(--shadow-lg);
  }

  .popover-heading {
    padding: 4px 8px 6px;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
    font-weight: 700;
    text-transform: var(--label-transform, uppercase);
    letter-spacing: var(--letter-spacing-label, 0.06em);
    border-bottom: 1px solid var(--border-muted);
    margin-bottom: 3px;
  }

  .preset-command,
  .preset-apply,
  .preset-delete {
    border: 0;
    border-radius: 3px;
    background: transparent;
    color: var(--text-primary);
    font: inherit;
    font-size: var(--font-size-sm);
    cursor: pointer;
  }

  .preset-command {
    display: grid;
    grid-template-columns: 16px 1fr;
    align-items: center;
    gap: 8px;
    width: 100%;
    height: 26px;
    padding: 0 8px;
    text-align: left;
  }

  .preset-command:hover:not(:disabled),
  .preset-command:focus-visible,
  .preset-apply:hover:not(:disabled),
  .preset-apply:focus-visible,
  .preset-delete:hover,
  .preset-delete:focus-visible {
    background: color-mix(in srgb, var(--accent-blue) 10%, transparent);
    color: var(--accent-blue);
    outline: none;
  }

  .preset-command:disabled,
  .preset-apply:disabled {
    opacity: var(--opacity-disabled);
    cursor: not-allowed;
  }

  .preset-list {
    margin-top: 4px;
    padding-top: 4px;
    border-top: 1px solid var(--border-muted);
  }

  .empty-presets {
    padding: 8px;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }

  .preset-row {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 24px;
    align-items: center;
    gap: 2px;
  }

  .preset-row.selected {
    background: color-mix(in srgb, var(--accent-blue) 8%, transparent);
  }

  .preset-apply {
    display: grid;
    grid-template-columns: 16px minmax(0, 1fr);
    align-items: center;
    gap: 8px;
    height: 26px;
    padding: 0 8px;
    text-align: left;
  }

  .preset-apply span {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .preset-delete {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 24px;
    height: 24px;
    color: var(--text-muted);
  }
</style>
