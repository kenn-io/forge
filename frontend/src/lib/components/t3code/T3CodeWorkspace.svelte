<script lang="ts">
  import { Button, Spinner } from "@kenn-io/kit-ui";
  import { configuredT3CodeBasePath, t3CodeThreadEmbedPath } from "../../api/runtime-base.js";
  import { isDark } from "../../stores/theme.svelte.js";

  interface Props {
    environmentId?: string | undefined;
    threadId?: string | undefined;
    label: string;
    active: boolean;
    disabled?: boolean;
    onConnectionChange?: (connected: boolean) => void;
  }

  let {
    environmentId = "",
    threadId = "",
    label,
    active,
    disabled = false,
    onConnectionChange,
  }: Props = $props();

  let iframeEl = $state<HTMLIFrameElement | null>(null);
  let loaded = $state(false);
  let loadError = $state(false);
  let reloadNonce = $state(0);

  const hasThread = $derived(environmentId.trim() !== "" && threadId.trim() !== "");
  const embedSrc = $derived(
    hasThread ? t3CodeThreadEmbedPath(environmentId.trim(), threadId.trim()) : "",
  );
  const proxyPrefix = $derived(configuredT3CodeBasePath());

  function postThemeToFrame(): void {
    const win = iframeEl?.contentWindow;
    if (!win || typeof window === "undefined") return;
    const mode = isDark() ? "dark" : "light";
    try {
      win.postMessage({ type: "forge:t3-theme", mode }, window.location.origin);
    } catch {
      // Frame may not be ready yet.
    }
  }

  function handleLoad(): void {
    // Guard against the embedded SPA reloading onto a non-proxied Forge path.
    try {
      const framePath = iframeEl?.contentWindow?.location.pathname ?? "";
      if (
        framePath !== "" &&
        !framePath.startsWith(proxyPrefix) &&
        !framePath.startsWith(`/${encodeURIComponent(environmentId.trim())}/`)
      ) {
        if (iframeEl && embedSrc) {
          iframeEl.src = embedSrc;
          return;
        }
      }
    } catch {
      // Cross-origin access error; leave frame alone.
    }
    loaded = true;
    loadError = false;
    onConnectionChange?.(true);
    postThemeToFrame();
  }

  function handleError(): void {
    loaded = false;
    loadError = true;
    onConnectionChange?.(false);
  }

  function reloadFrame(): void {
    loaded = false;
    loadError = false;
    reloadNonce += 1;
  }

  $effect(() => {
    void isDark();
    if (loaded) postThemeToFrame();
  });

  $effect(() => {
    if (!hasThread) {
      onConnectionChange?.(false);
    }
  });

  export function focus(): void {
    iframeEl?.focus();
  }
</script>

<div class={["t3code-workspace", disabled && "disabled", !active && "inactive"]}>
  {#if !hasThread}
    <div class="t3code-empty" role="status">
      <p>T3 Code thread metadata is missing for {label}.</p>
    </div>
  {:else if loadError}
    <div class="t3code-empty" role="alert">
      <p>Could not load the T3 Code chat panel for {label}. Check that the T3 Code server is running on this host.</p>
      <Button onclick={reloadFrame}>Retry</Button>
    </div>
  {:else}
    {#if !loaded}
      <div class="t3code-loading" role="status">
        <Spinner size={18} label="" />
        <span>Connecting to T3 Code…</span>
      </div>
    {/if}
    {#key `${embedSrc}:${reloadNonce}`}
      <iframe
        bind:this={iframeEl}
        class={["t3code-frame", loaded && "loaded"]}
        src={embedSrc}
        title={`${label} chat`}
        allow="clipboard-read; clipboard-write"
        onload={handleLoad}
        onerror={handleError}
      ></iframe>
    {/key}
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

  .t3code-frame {
    flex: 1 1 auto;
    width: 100%;
    height: 100%;
    border: 0;
    display: block;
    background: transparent;
    opacity: 0;
    transition: opacity 120ms ease;
  }

  .t3code-frame.loaded {
    opacity: 1;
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

  .t3code-empty p {
    margin: 0;
    max-width: 420px;
  }
</style>
