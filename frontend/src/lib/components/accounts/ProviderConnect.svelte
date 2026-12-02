<script lang="ts">
  import { Button, Spinner, TextInput, copyToClipboard } from "@kenn-io/kit-ui";
  import { Effect } from "effect";
  import { onDestroy, untrack } from "svelte";
  import { connectAccount, exchangeGithubDevice, retryAccounts, startGithubDevice } from "../../api/generated/accounts/accounts.js";
  import type { AppExecution } from "../../app/runtime.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { pollWhileVisible } from "../../effect/poll-while-visible.js";
  import { repoImportProvider } from "../settings/repoImportProviders.js";

  interface Props {
    provider: string;
    initialHost?: string;
    fixedHost?: boolean;
    githubSignIn?: boolean;
    onConnected: (host: string, login: string) => void;
    onSaved?: (host: string, restartRequired: boolean) => void;
    onCancel?: () => void;
  }
  let { provider, initialHost, fixedHost = false, githubSignIn = false, onConnected, onSaved, onCancel }: Props = $props();
  const runtime = getAppRuntime();
  let host = $state(untrack(() => initialHost || repoImportProvider(provider).defaultHost));
  let token = $state("");
  let busy = $state(false);
  let error = $state("");
  let code = $state("");
  let url = $state("");
  let tokenForm = $state(false);
  let savedAccount = $state<{ host: string; login: string; reason: string | undefined } | undefined>();
  let controller: AbortController | undefined;
  let poll: AppExecution<void, never> | undefined;
  let destroyed = false;
  const showBrowser = $derived(provider === "github" && githubSignIn && !tokenForm);

  function stop(): void {
    controller?.abort();
    controller = undefined;
    poll?.interrupt();
    poll = undefined;
    code = "";
    busy = false;
  }
  onDestroy(() => { destroyed = true; stop(); });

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
      if (current.signal.aborted || destroyed) return;
      if (result.ready) onConnected(result.host, result.login);
      else { savedAccount = { host: result.host, login: result.login, reason: result.reason }; onSaved?.(result.host, !!result.restartRequired); }
    } catch (err) {
      if (!current.signal.aborted && !destroyed) error = err instanceof Error ? err.message : "Could not connect account";
    } finally { if (controller === current) { controller = undefined; busy = false; } }
  }

  async function checkAccount(): Promise<void> {
    if (!savedAccount || busy) return;
    const current = new AbortController();
    controller = current;
    busy = true;
    error = "";
    try {
      const { accounts } = await retryAccounts({ signal: current.signal });
      if (current.signal.aborted || destroyed) return;
      const account = accounts.find((account) => account.kind === provider && account.host === savedAccount?.host);
      if (account?.ready) onConnected(savedAccount.host, savedAccount.login);
      else { savedAccount.reason = account?.reason; onSaved?.(savedAccount.host, !!account?.restartRequired); }
    } catch (err) {
      if (!current.signal.aborted && !destroyed) error = err instanceof Error ? err.message : "Could not check the account";
    } finally { if (controller === current) { controller = undefined; busy = false; } }
  }

  function startPolling(deviceCode: string, initialInterval: number, expiresIn: number): void {
    let interval = initialInterval > 0 ? initialInterval : 5;
    const expires = Date.now() + expiresIn * 1000;
    const done = Symbol("device poll complete");
    const pollOnce = Effect.suspend(() => {
      if (Date.now() >= expires) {
        return Effect.sync(() => { code = ""; busy = false; error = "GitHub sign-in expired"; }).pipe(Effect.andThen(Effect.fail(done)));
      }
      return Effect.tryPromise({ try: (signal) => exchangeGithubDevice({ device_code: deviceCode }, { signal }), catch: (cause) => cause }).pipe(
        Effect.flatMap((result) => {
          if (result.state === "pending") return Effect.void;
          if (result.state === "slowDown") return Effect.sync(() => { interval = result.interval || interval + 5; });
          if (result.state === "connected" && result.access_token) {
            return Effect.tryPromise({ try: (signal) => connectAccount({ kind: "github", host: "github.com", token: result.access_token! }, { signal }), catch: (cause) => cause }).pipe(
              Effect.tap((account) => Effect.sync(() => {
                code = "";
                busy = false;
                if (account.ready) onConnected(account.host, account.login);
                else { savedAccount = { host: account.host, login: account.login, reason: account.reason }; onSaved?.(account.host, !!account.restartRequired); }
              })),
              Effect.andThen(Effect.fail(done)),
            );
          }
          return Effect.sync(() => { code = ""; busy = false; error = result.state === "denied" ? "GitHub sign-in was denied" : "GitHub sign-in expired"; }).pipe(Effect.andThen(Effect.fail(done)));
        }),
      );
    });
    const program = pollWhileVisible(pollOnce, Effect.suspend(() => Effect.sleep(`${interval} seconds`))).pipe(
      Effect.catch((cause) => cause === done ? Effect.void : Effect.sync(() => {
        code = "";
        busy = false;
        error = cause instanceof Error ? cause.message : "Could not check GitHub sign-in";
      })),
    );
    poll = runtime.runCommand(program, { operation: "poll GitHub device sign in", safeContext: {}, onFailure: () => {} });
  }

  async function signIn(): Promise<void> {
    if (busy) return;
    busy = true;
    error = "";
    const current = new AbortController();
    controller = current;
    try {
      const result = await startGithubDevice({ signal: current.signal });
      if (current.signal.aborted || destroyed) return;
      controller = undefined;
      code = result.user_code;
      url = result.verification_uri;
      startPolling(result.device_code, result.interval, result.expires_in);
    } catch (err) {
      if (!current.signal.aborted && !destroyed) { busy = false; error = err instanceof Error ? err.message : "Could not start GitHub sign-in"; }
    }
  }

  function cancel(): void { stop(); error = ""; onCancel?.(); }
  function useToken(): void { stop(); error = ""; tokenForm = true; }
</script>

<div class="connect">
  {#if !savedAccount && showBrowser}
    {#if code}
      <div>Enter this code at github.com/login/device</div>
      <div class="code"><code>{code}</code><Button onclick={() => void copyToClipboard(code)}>Copy</Button><a href={url} target="_blank" rel="noopener noreferrer">Open GitHub</a></div>
      <span><Spinner size={13} /> Waiting for approval</span>
    {:else}
      <Button tone="info" surface="solid" disabled={busy} onclick={signIn}>{error ? "Try again" : "Sign in with GitHub"}</Button>
    {/if}
    <div class="actions"><Button onclick={cancel}>Cancel</Button><Button onclick={useToken}>Use a token instead</Button></div>
  {:else if !savedAccount}
    <div class="fields">
      <label>Host <TextInput block bind:value={host} disabled={busy || fixedHost || provider === "github"} placeholder={repoImportProvider(provider).defaultHost} /></label>
      <label>Token <TextInput block type="password" bind:value={token} disabled={busy} /></label>
      <Button disabled={busy || !host || !token} onclick={connect}>{#if busy}<Spinner size={13} />{/if} Connect</Button>
      {#if onCancel}<Button onclick={cancel}>Cancel</Button>{/if}
    </div>
  {/if}
  {#if error}<p role="alert" class="error">{error}</p>{/if}
  {#if savedAccount}<p role="status" class="status">{savedAccount.reason || "Token saved, but the host isn’t ready yet."}</p><div class="actions"><Button disabled={busy} onclick={checkAccount}>Check host</Button>{#if onCancel}<Button onclick={cancel}>Cancel</Button>{/if}</div>{/if}
</div>

<style>
  .connect { display: grid; justify-items: start; gap: var(--space-3); }
  .fields, .code, .actions { display: flex; gap: var(--space-3); }
  .fields { align-items: end; }
  .code { align-items: center; }
  label { display: grid; gap: var(--space-1); flex: 1; }
  code { font-size: var(--font-size-lg); }
  .error { color: var(--accent-red); margin: 0; }
  .status { margin: 0; }
  @media (max-width: 640px) { .fields { align-items: stretch; flex-direction: column; } }
</style>
