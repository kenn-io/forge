<script lang="ts">
  import { Button, Spinner, TextInput, copyToClipboard } from "@kenn-io/kit-ui";
  import { onDestroy, untrack } from "svelte";
  import { connectAccount, getGithubDevice, startGithubDevice } from "../../api/generated/accounts/accounts.js";
  import { repoImportProvider } from "../settings/repoImportProviders.js";

  interface Props {
    provider: string;
    initialHost?: string;
    fixedHost?: boolean;
    onConnected: (host: string, login: string) => void;
    onCancel?: () => void;
  }
  let { provider, initialHost, fixedHost = false, onConnected, onCancel }: Props = $props();
  let host = $state(untrack(() => initialHost || repoImportProvider(provider).defaultHost));
  let token = $state("");
  let busy = $state(false);
  let error = $state("");
  let code = $state("");
  let url = $state("");
  let timer: ReturnType<typeof setTimeout> | undefined;
  let destroyed = false;
  onDestroy(() => { destroyed = true; clearTimeout(timer); });

  async function connect(): Promise<void> {
    if (busy) return;
    busy = true;
    error = "";
    const submittedToken = token;
    token = "";
    try {
      const result = await connectAccount({ kind: provider, host, token: submittedToken });
      onConnected(result.host, result.login);
    } catch (err) {
      error = err instanceof Error ? err.message : "Could not connect account";
    } finally { busy = false; }
  }

  async function poll(): Promise<void> {
    try {
      const result = await getGithubDevice();
      if (destroyed) return;
      if (result.state === "connected") { busy = false; code = ""; onConnected("github.com", result.login || ""); return; }
      if (result.state === "pending") { timer = setTimeout(poll, 2000); return; }
      code = "";
      busy = false;
      error = result.reason || (result.state === "denied" ? "GitHub sign in was denied" : "GitHub sign in expired");
    } catch (err) {
      busy = false;
      code = "";
      error = err instanceof Error ? err.message : "Could not check GitHub sign in";
    }
  }

  async function signIn(): Promise<void> {
    busy = true;
    error = "";
    try {
      const result = await startGithubDevice();
      code = result.user_code;
      url = result.verification_uri;
      timer = setTimeout(poll, 2000);
    } catch (err) {
      busy = false;
      error = err instanceof Error ? err.message : "Could not start GitHub sign in";
    }
  }
</script>

<div class="connect">
  {#if provider === "github"}
    {#if code}
      <div>Enter this code at github.com/login/device</div>
      <div class="code"><code>{code}</code><Button onclick={() => void copyToClipboard(code)}>Copy</Button><a href={url} target="_blank" rel="noopener noreferrer">Open GitHub</a></div>
      <span><Spinner size={13} /> Waiting for approval</span>
    {:else}
      <Button tone="info" surface="solid" disabled={busy} onclick={signIn}>{error ? "Try again" : "Sign in with GitHub"}</Button>
    {/if}
    {#if onCancel && fixedHost}<Button onclick={onCancel}>Cancel</Button>{/if}
  {:else}
    <div class="fields">
      <label>Host <TextInput block bind:value={host} disabled={busy || fixedHost} placeholder={repoImportProvider(provider).defaultHost} /></label>
      <label>Token <TextInput block type="password" bind:value={token} disabled={busy} /></label>
      <Button disabled={busy || !host || !token} onclick={connect}>{#if busy}<Spinner size={13} />{/if} Connect</Button>
      {#if onCancel}<Button disabled={busy} onclick={onCancel}>Cancel</Button>{/if}
    </div>
  {/if}
  {#if error}<p role="alert" class="error">{error}</p>{/if}
</div>

<style>
  .connect { display: grid; justify-items: start; gap: var(--space-3); }
  .fields, .code { display: flex; align-items: end; gap: var(--space-3); }
  label { display: grid; gap: var(--space-1); flex: 1; }
  code { font-size: var(--font-size-lg); }
  .error { color: var(--accent-yellow); margin: 0; }
  @media (max-width: 640px) { .fields { align-items: stretch; flex-direction: column; } }
</style>
