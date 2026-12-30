<script lang="ts">
  import { Button, Spinner, TextInput } from "@kenn-io/kit-ui";
  import { onDestroy, untrack } from "svelte";
  import { connectAccount } from "../../api/generated/accounts/accounts.js";
  import type { ConnectOutputBody } from "../../api/generated/models/connectOutputBody.js";
  import { repoImportProvider } from "../settings/repoImportProviders.js";

  interface Props {
    provider: string;
    initialHost?: string;
    fixedHost?: boolean;
    existingHosts?: string[];
    submitLabel?: string;
    /** Set to save a token for one github.com organization, starting with this name. */
    organization?: string | undefined;
    onConnected: (host: string, login: string, restartRequired: boolean) => void;
    onCancel?: () => void;
  }
  let {
    provider,
    initialHost,
    fixedHost = false,
    existingHosts = [],
    submitLabel = "Connect",
    organization: initialOrganization,
    onConnected,
    onCancel,
  }: Props = $props();
  const organizationForm = untrack(() => initialOrganization !== undefined);
  let host = $state(untrack(() => initialHost ?? repoImportProvider(provider).defaultHost));
  let organization = $state(untrack(() => initialOrganization ?? ""));
  let token = $state("");
  let busy = $state(false);
  let error = $state("");
  let controller: AbortController | undefined;
  const defaultHost = $derived(repoImportProvider(provider).defaultHost);
  const hostHint = $derived(
    existingHosts.some((h) => h.toLowerCase() === defaultHost.toLowerCase()) ? "git.example.com" : defaultHost,
  );
  const hostLabelId = $props.id();

  function stop(): void {
    controller?.abort();
    controller = undefined;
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
      const owner = organizationForm ? { owner: organization.trim() } : {};
      const result = await connectAccount(
        { kind: provider, host, ...owner, token: submittedToken },
        { signal: current.signal },
      );
      if (current.signal.aborted) return;
      finish(result);
    } catch (err) {
      if (!current.signal.aborted) error = err instanceof Error ? err.message : "Could not connect account";
    } finally {
      if (controller === current) {
        controller = undefined;
        busy = false;
      }
    }
  }

  function cancel(): void {
    stop();
    error = "";
    onCancel?.();
  }
</script>

<div class="connect">
  {#if organizationForm}<div>Add a token for one organization. Saving replaces any token it already has.</div>{/if}
  <div class="fields" class:organization={organizationForm}>
    {#if fixedHost}
      <div class="field" role="group" aria-labelledby={hostLabelId}>
        <span id={hostLabelId}>Host</span><span class="host">{host}</span>
      </div>
    {:else}
      <label>
        Host <TextInput block bind:value={host} disabled={busy || provider === "github"} placeholder={hostHint} />
      </label>
    {/if}
    {#if organizationForm}
      <label>Organization <TextInput block bind:value={organization} disabled={busy} placeholder="org-a" /></label>
    {/if}
    <label>Token <TextInput block type="password" bind:value={token} disabled={busy} /></label>
    {#if provider === "github"}
      <p class="hint">
        Use a classic token with the <code>repo</code> and <code>read:org</code> scopes.
        <a href="https://github.com/settings/tokens/new?scopes=repo,read:org" target="_blank" rel="noopener noreferrer">
          Create one on GitHub
        </a>
      </p>
    {/if}
    <Button
      disabled={busy || !host || !token || (organizationForm && !organization.trim())}
      onclick={connect}
      label={submitLabel}
    >
      {#if busy}<Spinner size={13} />{/if}
    </Button>
    {#if onCancel}<Button onclick={cancel}>Cancel</Button>{/if}
  </div>
  {#if error}<p role="alert" class="error">{error}</p>{/if}
</div>

<style>
  .connect {
    display: grid;
    justify-items: start;
    gap: var(--space-3);
  }
  .fields {
    display: grid;
    grid-template-columns: auto minmax(0, max-content) auto auto;
    gap: var(--space-3);
    align-items: end;
  }
  .fields > .hint {
    grid-column: 2 / -1;
    grid-row: 2;
  }
  .fields.organization {
    grid-template-columns: auto minmax(0, max-content) minmax(0, max-content) auto auto;
  }
  .fields.organization > .hint {
    grid-column: 3;
  }
  .fields:has(> .hint) {
    margin-bottom: var(--space-4);
  }
  label,
  .field {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--space-1);
    min-width: 0;
  }
  .host {
    display: flex;
    align-items: center;
    min-height: 28px;
    color: var(--text-muted);
    white-space: nowrap;
  }
  .error {
    color: var(--accent-red);
    margin: 0;
  }
  .hint {
    contain: inline-size;
    justify-self: stretch;
    margin: 0;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }
  .hint code {
    font-size: inherit;
  }
  @media (max-width: 640px) {
    .fields,
    .fields.organization {
      grid-template-columns: minmax(0, 1fr);
      align-items: stretch;
      justify-self: stretch;
    }
    .host {
      white-space: normal;
      overflow-wrap: anywhere;
    }
    .fields > .hint,
    .fields.organization > .hint {
      grid-column: auto;
      grid-row: auto;
    }
  }
</style>
