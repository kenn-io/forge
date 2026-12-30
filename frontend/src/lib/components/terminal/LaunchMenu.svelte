<script lang="ts">
  import { mountTerminalPopover } from "./terminal-popover.js";
  import { escapeLayer } from "@kenn-io/kit-ui";
  import type { LaunchTarget, QuickAction } from "../../api/types.js";
  import PlayIcon from "@lucide/svelte/icons/play";
  import ChevronDownIcon from "@lucide/svelte/icons/chevron-down";
  import ZapIcon from "@lucide/svelte/icons/zap";
  import SendIcon from "@lucide/svelte/icons/send";
  import PencilIcon from "@lucide/svelte/icons/pencil";
  import LaunchTargetName from "./LaunchTargetName.svelte";
  import { visibleLaunchTargets } from "./launchTargets";
  import {
    quickActionAgentLabel,
    quickActionKey,
    quickActionTarget,
    sharedQuickActionLabels,
    sortQuickActionsByLabel,
  } from "../../stores/workspace-quick-actions.js";

  interface LaunchMenuProps {
    launchTargets: LaunchTarget[];
    launchingKey?: string | null;
    disabled?: boolean;
    /** False while the workspace host is parked/hidden: closes the popover
     *  so its window listeners don't outlive the visible surface. */
    hostVisible?: boolean;
    onLaunch?: (targetKey: string) => void;
    /** False renders only the quick-actions trigger, beside a launch control the host already has. */
    showLaunch?: boolean;
    quickActions?: QuickAction[];
    quickActionBusy?: boolean;
    onQuickAction?: (action: QuickAction) => void;
    /** The agent session showing beside this menu. Each quick action can then send its prompt there instead of launching. */
    currentSession?: { label: string } | null;
    onQuickActionInSession?: (action: QuickAction) => void;
    /** Set when the session's composer can take the prompt as a draft to edit before sending. */
    onQuickActionDraftInSession?: ((action: QuickAction) => void) | undefined;
  }

  const {
    launchTargets,
    launchingKey = null,
    disabled = false,
    hostVisible = true,
    onLaunch,
    showLaunch = true,
    quickActions = [],
    quickActionBusy = false,
    onQuickAction,
    currentSession = null,
    onQuickActionInSession,
    onQuickActionDraftInSession,
  }: LaunchMenuProps = $props();

  let open = $state<"launch" | "quick" | null>(null);
  let rootEl = $state<HTMLDivElement | null>(null);
  let panelEl = $state<HTMLDivElement | null>(null);

  const visibleTargets = $derived(visibleLaunchTargets(launchTargets));
  const sortedQuickActions = $derived(sortQuickActionsByLabel(quickActions, launchTargets));
  const sharedLabels = $derived(sharedQuickActionLabels(sortedQuickActions));
  const canSendToSession = $derived(currentSession !== null && onQuickActionInSession !== undefined);

  $effect(() => {
    if (disabled || !hostVisible) open = null;
  });

  function launch(targetKey: string): void {
    if (disabled) return;
    open = null;
    onLaunch?.(targetKey);
  }

  function targetLabel(target: LaunchTarget): string {
    return target.kind === "plain_shell" ? "Shell" : target.label;
  }

  $effect(() => {
    if (!open) return;

    function onPointerDown(ev: PointerEvent): void {
      if (rootEl && ev.target instanceof Node && (rootEl.contains(ev.target) || panelEl?.contains(ev.target))) {
        return;
      }
      open = null;
    }
    const removeLayer = escapeLayer(() => {
      rootEl?.querySelector<HTMLButtonElement>('[aria-expanded="true"]')?.focus();
      open = null;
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

<div class="launch-menu" bind:this={rootEl}>
  {#if showLaunch}
    <button
      class="launch-trigger"
      type="button"
      title="Launch in this pane"
      aria-label="Launch"
      aria-haspopup="true"
      aria-expanded={open === "launch"}
      {disabled}
      onclick={() => {
        if (disabled) return;
        open = open === "launch" ? null : "launch";
      }}
    >
      <PlayIcon class="launch-trigger-icon" size="11" strokeWidth="2.5" aria-hidden="true" />
      <ChevronDownIcon class="launch-trigger-chevron" size="12" strokeWidth="2" aria-hidden="true" />
    </button>
  {/if}
  {#if sortedQuickActions.length > 0 && onQuickAction}
    <button
      class="launch-trigger quick-actions-trigger"
      type="button"
      title="Quick actions"
      aria-label="Quick actions"
      aria-haspopup="dialog"
      aria-expanded={open === "quick"}
      disabled={disabled || (quickActionBusy && !canSendToSession)}
      onclick={() => {
        open = open === "quick" ? null : "quick";
      }}
    >
      <ZapIcon size="13" strokeWidth="2.2" aria-hidden="true" />
    </button>
  {/if}
  {#if open}
    <div
      class="launch-popover"
      role="dialog"
      aria-label={open === "quick" ? "Quick actions" : "Run configurations"}
      bind:this={panelEl}
      {@attach (node) => {
        const cleanup = mountTerminalPopover(node, rootEl!);
        node.querySelector<HTMLButtonElement>("button:enabled")?.focus();
        return cleanup;
      }}
    >
      <div class="popover-heading">{open === "quick" ? "Quick actions" : "Run configurations"}</div>
      {#if open === "quick"}
        {#each sortedQuickActions as action (quickActionKey(action))}
          {@const target = quickActionTarget(action, launchTargets)}
          {@const agentLabel = quickActionAgentLabel(action, launchTargets)}
          {@const shared = sharedLabels.has(action.label.trim().toLowerCase())}
          <div class="quick-action-row">
            <button
              class="launch-option"
              disabled={disabled || quickActionBusy || !target?.available || launchingKey === action.agent}
              title={
                !target
                  ? `Agent "${action.agent}" is not configured`
                  : !target.available
                    ? target.disabled_reason || `Agent "${action.agent}" is not available`
                    : action.prompt
              }
              onclick={() => {
                open = null;
                onQuickAction?.(action);
              }}
            >
              <LaunchTargetName
                target={{ kind: "agent", key: action.agent }}
                label={action.label}
                iconSize={13}
                fallbackIcon
              />
              <span class="quick-action-agent">{agentLabel}</span>
            </button>
            {#if canSendToSession && currentSession && onQuickActionInSession}
              <!-- The session is already running, so the action's own agent
                   being unavailable does not block this. -->
              <div class="session-actions">
                {#if onQuickActionDraftInSession}
                  <button
                    class="send-to-session draft-in-session"
                    type="button"
                    {disabled}
                    aria-label={
                      shared
                        ? `Edit ${action.label} (${agentLabel}) in ${currentSession.label}`
                        : `Edit ${action.label} in ${currentSession.label}`
                    }
                    title={`Put in ${currentSession.label}'s message box to edit before sending`}
                    onclick={() => {
                      open = null;
                      onQuickActionDraftInSession(action);
                    }}
                  >
                    <PencilIcon size="12" strokeWidth="2.2" aria-hidden="true" />
                  </button>
                {/if}
                <button
                  class="send-to-session"
                  type="button"
                  {disabled}
                  aria-label={
                    shared
                      ? `Send ${action.label} (${agentLabel}) to ${currentSession.label}`
                      : `Send ${action.label} to ${currentSession.label}`
                  }
                  title={`Send to ${currentSession.label}, open in this pane`}
                  onclick={() => {
                    open = null;
                    onQuickActionInSession(action);
                  }}
                >
                  <SendIcon size="12" strokeWidth="2.2" aria-hidden="true" />
                </button>
              </div>
            {/if}
          </div>
        {/each}
      {:else}
        {#each visibleTargets as target (target.key)}
          <button
            class="launch-option"
            disabled={disabled || !target.available || launchingKey === target.key}
            title={target.disabled_reason ?? targetLabel(target)}
            onclick={() => launch(target.key)}
          >
            <LaunchTargetName {target} label={targetLabel(target)} iconSize={13} fallbackIcon />
          </button>
        {/each}
      {/if}
    </div>
  {/if}
</div>

<style>
  .launch-menu {
    position: relative;
    display: flex;
    align-items: center;
    gap: var(--space-1);
  }

  .quick-actions-trigger {
    width: 24px;
    justify-content: center;
  }

  .launch-trigger {
    display: inline-flex;
    align-items: center;
    gap: var(--space-2);
    height: 24px;
    padding: 0 4px;
    border: 1px solid transparent;
    border-radius: 3px;
    background: transparent;
    color: var(--text-primary);
    font: inherit;
    font-size: var(--font-size-sm);
    font-weight: 600;
    letter-spacing: 0.01em;
    cursor: pointer;
    transition:
      background-color 80ms ease,
      border-color 80ms ease;
  }

  .launch-trigger:hover {
    background: var(--bg-surface-hover);
    border-color: color-mix(in srgb, var(--text-muted) 40%, var(--border-default));
  }

  .launch-trigger[aria-expanded="true"] {
    background: var(--bg-surface-hover);
    border-color: var(--accent-blue);
  }

  :global(.launch-trigger-icon) {
    color: var(--accent-green);
    flex-shrink: 0;
  }

  :global(.launch-trigger-chevron) {
    color: var(--text-muted);
    flex-shrink: 0;
    margin-left: 1px;
  }

  .launch-popover {
    position: fixed;
    z-index: calc(var(--z-overlay) - 1);
    min-width: 220px;
    max-width: calc(100vw - 16px);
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
    font-weight: 600;
    text-transform: var(--label-transform, uppercase);
    letter-spacing: var(--letter-spacing-label, 0.06em);
    border-bottom: 1px solid var(--border-muted);
    margin-bottom: 3px;
  }

  .launch-option {
    --launch-target-gap: 8px;
    --launch-target-icon-color: var(--text-muted);

    display: flex;
    align-items: center;
    width: 100%;
    height: 26px;
    padding: 0 8px;
    border: 0;
    border-radius: 3px;
    background: transparent;
    color: var(--text-primary);
    font: inherit;
    font-size: var(--font-size-sm);
    text-align: left;
    cursor: pointer;
  }

  .launch-option + .launch-option,
  .quick-action-row + .quick-action-row {
    margin-top: 1px;
  }

  /* The send button floats over the row's trailing end, so the row highlight
     runs the full width behind it. */
  .quick-action-row {
    position: relative;
  }

  .quick-action-row .launch-option {
    justify-content: space-between;
    gap: var(--space-4);
  }

  .quick-action-agent {
    flex: 0 0 auto;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
    white-space: nowrap;
  }

  .quick-action-row:has(.send-to-session) .launch-option {
    padding-right: 32px;
  }

  .quick-action-row:has(.draft-in-session) .launch-option {
    padding-right: 56px;
  }

  .session-actions {
    position: absolute;
    top: 2px;
    right: 2px;
    display: flex;
    gap: 2px;
  }

  .send-to-session {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 22px;
    height: 22px;
    padding: 0;
    border: 1px solid transparent;
    border-radius: 3px;
    background: transparent;
    color: var(--text-muted);
    cursor: pointer;
    opacity: 0;
    transition:
      opacity 80ms ease,
      background-color 80ms ease,
      border-color 80ms ease,
      color 80ms ease;
  }

  /* Not :focus-within: opening the menu focuses its first row, which would
     show that row's button alone. */
  .quick-action-row:hover .send-to-session,
  .quick-action-row:has(:focus-visible) .send-to-session {
    opacity: 1;
  }

  /* Nothing hovers on touch, so the button is always there. */
  @media (hover: none) {
    .send-to-session {
      opacity: 1;
    }
  }

  .send-to-session:hover:not(:disabled),
  .send-to-session:focus-visible {
    background: var(--bg-surface);
    border-color: color-mix(in srgb, var(--accent-blue) 55%, transparent);
    color: var(--accent-blue);
    outline: none;
  }

  .send-to-session:disabled {
    cursor: not-allowed;
  }

  .launch-option:hover:not(:disabled),
  .launch-option:focus-visible {
    background: color-mix(in srgb, var(--accent-blue) 10%, transparent);
    color: var(--accent-blue);
    outline: none;
  }

  .launch-option:hover:not(:disabled),
  .launch-option:focus-visible {
    --launch-target-icon-color: var(--accent-blue);
  }

  .launch-option:disabled {
    cursor: not-allowed;
    color: var(--text-muted);
    opacity: var(--opacity-disabled);
  }

  .launch-option :global(.launch-target-label) {
    font-weight: 500;
  }
</style>
