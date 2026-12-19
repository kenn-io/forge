<script lang="ts">
  import { untrack } from "svelte";
  import { Button, Disclosure, Spinner } from "@kenn-io/kit-ui";
  import type { SessionHostKey } from "../../stores/session-host.svelte.ts";
  import {
    claimT3CodeFrame,
    focusT3CodeFrame,
    releaseT3CodeFrame,
    retryT3CodeFrame,
    t3CodeFrameOwner,
    t3CodeFrameStatus,
  } from "../../stores/t3code-frame.svelte.ts";

  interface Props {
    hostKey: SessionHostKey;
    environmentId?: string | undefined;
    threadId?: string | undefined;
    label: string;
    active: boolean;
    disabled?: boolean;
    /** Set when the workspace runs on another fleet host or devbox. */
    fleetHostKey?: string | undefined;
    onConnectionChange?: (connected: boolean) => void;
  }

  let {
    hostKey,
    environmentId = "",
    threadId = "",
    label,
    active,
    disabled = false,
    fleetHostKey = undefined,
    onConnectionChange,
  }: Props = $props();

  // The chat itself is the page's shared frame (T3CodeFrameHost), laid over
  // this slot while this session owns it. This component is the slot's
  // stand-in: it claims the frame and shows the frame's load state.
  const remote = $derived(fleetHostKey !== undefined);
  const hasThread = $derived(environmentId.trim() !== "" && threadId.trim() !== "");
  const usesFrame = $derived(!remote && hasThread);
  const status = $derived(t3CodeFrameStatus());
  const ownsFrame = $derived(t3CodeFrameOwner() === hostKey);

  function claim(): void {
    if (usesFrame) claimT3CodeFrame(hostKey);
  }

  function claimOnPress(event: PointerEvent): void {
    // A press on "Show chat here" claims and focuses from its own click.
    // Claiming on the press would remove the button before that click.
    if (event.target instanceof Element && event.target.closest(".t3code-show-here")) return;
    claim();
  }

  $effect(() => {
    if (!usesFrame || !active) return;
    const key = hostKey;
    untrack(() => claimT3CodeFrame(key));
    return () => releaseT3CodeFrame(key);
  });

  // Every local session shares the frame, so they share its connection.
  $effect(() => {
    if (usesFrame && status === "loading") return;
    const connected = usesFrame && status === "loaded";
    untrack(() => onConnectionChange?.(connected));
  });

  /** Focus the chat; false when there is no frame to take focus. */
  export function focus(): boolean {
    if (!usesFrame) return false;
    claim();
    return focusT3CodeFrame(hostKey);
  }
</script>

<!-- With two T3 Code panes on screen, the frame shows in the latest one; a
     click on the other, or its button, moves it there. -->
<div
  class={["t3code-workspace", disabled && "disabled", !active && "inactive"]}
  role="presentation"
  inert={disabled}
  onpointerdown={claimOnPress}
>
  {#if remote}
    <div class="t3code-empty" role="status">
      <p>The T3 Code chat opens on the host that runs this workspace.</p>
    </div>
  {:else if !hasThread}
    <div class="t3code-empty" role="status">
      <p>T3 Code thread metadata is missing for {label}.</p>
    </div>
  {:else if typeof status === "object"}
    <div class="t3code-empty" role="alert">
      <p><strong>Could not load the T3 Code chat</strong></p>
      <p>{status.error}</p>
      <p>The agent may still be running. Open the thread in T3 Code or retry here without starting another agent.</p>
      <Button onclick={retryT3CodeFrame}>Retry</Button>
      <Disclosure title="Diagnostics" variant="plain">
        <p>Check the thread on the Forge host with <code>t3 thread show</code> followed by its ID <code>{threadId}</code>.</p>
        <p>Search the Forge logs and browser console for <code>T3 Code panel failed</code>.</p>
        <p>For a background service, run <code>t3 service status</code> to see its health and log path.</p>
      </Disclosure>
    </div>
  {:else if status === "loading"}
    <div class="t3code-loading" role="status">
      <Spinner size={18} label="" />
      <span>Connecting to T3 Code…</span>
    </div>
  {:else if !ownsFrame}
    <div class="t3code-empty">
      <Button class="t3code-show-here" onclick={() => focus()}>Show chat here</Button>
    </div>
  {/if}
</div>

<style>
  .t3code-workspace {
    position: relative;
    display: flex;
    flex-direction: column;
    flex: 1 1 auto;
    width: 100%;
    height: 100%;
    min-width: 0;
    min-height: 0;
    background: var(--bg-primary, var(--bg-surface, transparent));
  }

  .t3code-workspace.disabled {
    pointer-events: none;
    opacity: 0.7;
  }

  .t3code-loading,
  .t3code-empty {
    position: absolute;
    inset: 0;
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: var(--space-3, 12px);
    padding: var(--space-4, 16px);
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
    text-align: center;
  }

  .t3code-empty[role="alert"] {
    justify-content: safe center;
    overflow: auto;
    overflow-wrap: anywhere;
  }

  .t3code-empty p + p {
    padding-top: var(--space-2);
  }

  .t3code-empty p {
    margin: 0;
    max-width: 420px;
  }
</style>
