<script lang="ts">
  import { Button, Spinner, TextInput, copyToClipboard } from "@kenn-io/kit-ui";
  import { onDestroy, untrack } from "svelte";
  import { connectAccount, exchangeGithubDevice, startGithubDevice } from "../../api/generated/accounts/accounts.js";
  import type { ConnectOutputBody } from "../../api/generated/models/connectOutputBody.js";
  import { repoImportProvider } from "../settings/repoImportProviders.js";

  interface Props {
    provider: string;
    initialHost?: string;
    fixedHost?: boolean;
    existingHosts?: string[];
    submitLabel?: string;
    githubSignIn?: boolean;
    onConnected: (host: string, login: string, restartRequired: boolean) => void;
    onCancel?: () => void;
  }
  let { provider, initialHost, fixedHost = false, existingHosts = [], submitLabel = "Connect", githubSignIn = false, onConnected, onCancel }: Props = $props();
  let host = $state(untrack(() => initialHost ?? repoImportProvider(provider).defaultHost));
  let token = $state("");
  let busy = $state(false);
  let error = $state("");
  let code = $state("");
  let url = $state("");
  // An open token form stays put if browser sign-in support arrives later.
  let tokenForm = $state(untrack(() => provider === "github" && !githubSignIn));
  let controller: AbortController | undefined;
  const defaultHost = $derived(repoImportProvider(provider).defaultHost);
  const hostHint = $derived(existingHosts.some((h) => h.toLowerCase() === defaultHost.toLowerCase()) ? "git.example.com" : defaultHost);
  const hostLabelId = $props.id();
  const showBrowser = $derived(provider === "github" && githubSignIn && !tokenForm);

  function stop(): void {
    controller?.abort();
    controller = undefined;
    code = "";
    busy = false;
  }
  onDestroy(stop);

  function finish(account: ConnectOutputBody): void {
    if (account.ready || account.restartRequired) onConnected(account.host, account.login, account.restartRequired);
    else error = account.reason || "Could not start the host";
  }

  async function connect(): Promise<void> {
    if (busy) return;
    busy = true;
    error = "";
    const submittedToken = token;
    token = "";
    const current = new AbortController();
    controller = current;
    try {
      const result = await connectAccount({ kind: provider, host, token: submittedToken }, { signal: current.signal });
      if (current.signal.aborted) return;
      finish(result);
    } catch (err) {
      if (!current.signal.aborted) error = err instanceof Error ? err.message : "Could not connect account";
    } finally { if (controller === current) { controller = undefined; busy = false; } }
  }

  async function signIn(): Promise<void> {
    if (busy) return;
    busy = true;
    error = "";
    const current = new AbortController();
    controller = current;
    try {
      const device = await startGithubDevice({ signal: current.signal });
      if (current.signal.aborted) return;
      code = device.user_code;
      url = device.verification_uri;
      const result = await exchangeGithubDevice(
        { device_code: device.device_code, interval: device.interval, expires_in: device.expires_in },
        { signal: current.signal },
      );
      if (current.signal.aborted) return;
      if (result.state === "connected") finish(result);
      else error = result.state === "denied" ? "GitHub sign-in was denied" : "GitHub sign-in expired";
    } catch (err) {
      if (!current.signal.aborted) error = err instanceof Error ? err.message : "Could not sign in with GitHub";
    } finally { if (controller === current) { controller = undefined; code = ""; busy = false; } }
  }

  function cancel(): void { stop(); error = ""; onCancel?.(); }
  function useToken(): void { stop(); error = ""; tokenForm = true; }
</script>

<div class="connect">
  {#if showBrowser}
    {#if code}
      <div>Enter this code at github.com/login/device</div>
      <!-- kit-ui-check-ignore: preserves the existing inline copy action outside this command-copy change -->
      <div class="code"><code>{code}</code><Button onclick={() => void copyToClipboard(code)}>Copy</Button><a href={url} target="_blank" rel="noopener noreferrer">Open GitHub</a></div>
      <span><Spinner size={13} /> Waiting for approval</span>
    {:else}
      <Button tone="info" surface="solid" disabled={busy} onclick={signIn}>{error ? "Try again" : "Sign in with GitHub"}</Button>
    {/if}
    <div class="actions"><Button onclick={cancel}>Cancel</Button><Button onclick={useToken}>Use a token instead</Button></div>
  {:else}
    <div class="fields">
      {#if fixedHost}
        <div class="field" role="group" aria-labelledby={hostLabelId}><span id={hostLabelId}>Host</span><span class="host">{host}</span></div>
      {:else}
        <label>Host <TextInput block bind:value={host} disabled={busy || provider === "github"} placeholder={hostHint} /></label>
      {/if}
      <label>Token <TextInput block type="password" bind:value={token} disabled={busy} /></label>
      {#if provider === "github"}<p class="hint">Use a classic token with the <code>repo</code> and <code>read:org</code> scopes. <a href="https://github.com/settings/tokens/new?scopes=repo,read:org" target="_blank" rel="noopener noreferrer">Create one on GitHub</a></p>{/if}
      <Button disabled={busy || !host || !token} onclick={connect} label={submitLabel}>{#if busy}<Spinner size={13} />{/if}</Button>
      {#if onCancel}<Button onclick={cancel}>Cancel</Button>{/if}
    </div>
  {/if}
  {#if error}<p role="alert" class="error">{error}</p>{/if}
</div>

<style>
  .connect { display: grid; justify-items: start; gap: var(--space-3); }
  .code, .actions { display: flex; gap: var(--space-3); }
  .fields { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) auto auto; gap: var(--space-3); align-items: end; }
  .fields > .hint { grid-column: 2; grid-row: 2; }
  .code { align-items: center; }
  label, .field { display: grid; gap: var(--space-1); }
  .host { display: flex; align-items: center; min-height: 28px; color: var(--text-muted); overflow-wrap: anywhere; }
  code { font-size: var(--font-size-lg); }
  .error { color: var(--accent-red); margin: 0; }
  .hint { contain: inline-size; justify-self: stretch; margin: 0; color: var(--text-muted); font-size: var(--font-size-sm); }
  .hint code { font-size: inherit; }
  @media (max-width: 640px) { .fields { grid-template-columns: minmax(0, 1fr); align-items: stretch; } .fields > .hint { grid-column: auto; grid-row: auto; } }
</style>
