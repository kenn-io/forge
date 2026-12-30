<script lang="ts">
  import { untrack } from "svelte";
  import { Button, Disclosure, Spinner } from "@kenn-io/kit-ui";
  import CircleAlertIcon from "@lucide/svelte/icons/circle-alert";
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
    <div class="t3code-error" role="alert">
      <h3><CircleAlertIcon size={16} color="var(--accent-red)" />Could not load the T3 Code chat</h3>
      <p>{status.error}</p>
      <p>The agent may still be running. Retry here or open the same thread in T3 Code.</p>
      <Button onclick={retryT3CodeFrame}>Retry</Button>
      <Disclosure class="t3code-diagnostics" title="Diagnostics" variant="plain">
        {#if status.frameNavigation}
          <p>
            Forge retried the chat through <span>/api/t3code/</span>. In Developer Tools, check the Network tab for a
            blocked document request.
          </p>
          <p>
            In Kenn’s <span>desktop.log</span>, look for <span>ERR_BLOCKED_BY_RESPONSE</span>. A thread URL without
            <span>/api/t3code/</span> loads Forge itself, which blocks embedding.
          </p>
        {:else}
          {#if status.runtime}
            <p><strong>Runtime file</strong> · Check the PID, port and loopback address.</p>
            <code>{status.runtime}</code>
          {:else}
            <p>Forge looks for userdata/server-runtime.json in T3CODE_HOME (default ~/.t3) on the Forge host.</p>
          {/if}
          {#if status.origin}
            <p>
              <strong>Server check</strong> · Open on the Forge host. Expect HTTP 200 with a nonempty
              <span>environmentId</span> and <span>orchestrationProtocolVersion</span> 2.
            </p>
            <code>{status.origin}/.well-known/t3/environment</code>
          {:else}
            <p>Forge needs a live process and a local address before it can check the server.</p>
          {/if}
          {#if status.cli}
            <p><strong>Pairing</strong> · Forge runs <span>t3 pair</span> with this launcher.</p>
            <code>{status.cli}</code>
          {:else if status.searched}
            <p><strong>Pairing</strong> · Forge couldn’t find t3 on PATH or at these locations.</p>
            <code>{status.searched}</code>
          {/if}
          <p>
            Search Forge logs for <span>T3 Code panel failed</span>. For service logs, run
            <span>t3 service status</span>.
          </p>
        {/if}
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

  .t3code-error {
    max-width: 34rem;
    padding: var(--space-7);
    overflow: auto;
    overflow-wrap: anywhere;
    text-align: left;
    color: var(--text-secondary);
    font-size: var(--font-size-md);
    line-height: 1.5;
  }

  .t3code-error h3 {
    display: flex;
    align-items: center;
    gap: var(--space-4);
    margin: 0;
    font-size: var(--font-size-lg);
    font-weight: var(--font-weight-semibold);
    color: var(--text-primary);
  }

  .t3code-error p {
    margin: var(--space-4) 0;
  }

  .t3code-error > p:last-of-type {
    margin-bottom: var(--space-6);
  }

  .t3code-error :global(.t3code-diagnostics) {
    margin-top: var(--space-6);
    padding-top: var(--space-4);
    border-top: 1px solid var(--border-muted);
  }

  .t3code-error strong {
    color: var(--text-primary);
    font-weight: var(--font-weight-semibold);
  }

  .t3code-error span {
    display: inline-block;
    max-width: 100%;
    font-family: var(--font-mono);
    color: var(--text-primary);
  }

  .t3code-error code {
    display: block;
    padding: var(--space-3) var(--space-4);
    background: var(--bg-inset);
    color: var(--text-primary);
    border-radius: var(--radius-sm);
    font-family: var(--font-mono);
    white-space: pre-wrap;
    user-select: all;
  }

  .t3code-empty p {
    margin: 0;
    max-width: 420px;
  }
</style>
