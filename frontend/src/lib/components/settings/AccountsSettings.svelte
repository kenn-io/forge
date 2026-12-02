<script lang="ts">
  import { Button, SelectDropdown, type SelectDropdownOption } from "@kenn-io/kit-ui";
  import { onMount } from "svelte";
  import { listAccounts } from "../../api/generated/accounts/accounts.js";
  import type { Account } from "../../api/generated/models/account.js";
  import ProviderConnect from "../accounts/ProviderConnect.svelte";
  import { repoImportProvider, repoImportProviders } from "./repoImportProviders.js";

  let accounts = $state<Account[]>([]);
  let githubSignIn = $state(false);
  let selected = $state("github");
  let adding = $state(false);
  let updating = $state<Account | undefined>();
  let pending = $state<{ kind: string; host: string; restartRequired: boolean } | undefined>();
  let error = $state("");
  const options: SelectDropdownOption[] = repoImportProviders.filter((p) => p.id !== "bitbucket").map((p) => ({ value: p.id, label: p.label }));
  async function refresh(): Promise<void> {
    try { const result = await listAccounts(); accounts = result.accounts; githubSignIn = result.githubSignIn; error = ""; }
    catch (err) { error = err instanceof Error ? err.message : "Could not load accounts"; }
  }
  onMount(() => { void refresh(); });
</script>

<div class="accounts">
  {#each accounts as account (`${account.kind}/${account.host}`)}
    {@const isPending = pending?.kind === account.kind && pending.host === account.host}
    {@const isUpdating = updating?.kind === account.kind && updating.host === account.host}
    <div class="account"><strong>{repoImportProvider(account.kind).label}</strong><span class="host">{account.host}</span><span class:ready={account.ready} class="status">{isPending && !pending?.restartRequired ? "" : account.ready ? "Ready" : account.reason || "Needs attention"}</span>
      {#if !isPending && !isUpdating && !account.ready && !account.restartRequired && (["gitlab", "forgejo", "gitea"].includes(account.kind) || (account.kind === "github" && account.host === "github.com"))}
        <div class="account-action"><Button onclick={() => { adding = false; updating = account; }}>Connect</Button></div>
      {/if}
    </div>
  {/each}
  {#if error}<p role="alert">{error}</p>{/if}
  {#if updating}
    {#key `${updating.kind}/${updating.host}`}
      <ProviderConnect provider={updating.kind} initialHost={updating.host} fixedHost {githubSignIn} onCancel={() => { updating = undefined; pending = undefined; }} onSaved={(host, restartRequired) => { pending = { kind: updating!.kind, host, restartRequired }; if (restartRequired) updating = undefined; void refresh(); }} onConnected={() => { updating = undefined; pending = undefined; void refresh(); }} />
    {/key}
  {:else if adding}
    <SelectDropdown options={options} value={selected} onchange={(value) => { selected = value; pending = undefined; }} />
    {#key selected}<ProviderConnect provider={selected} {githubSignIn} onCancel={() => { adding = false; pending = undefined; }} onSaved={(host, restartRequired) => { pending = { kind: selected, host, restartRequired }; if (restartRequired) adding = false; void refresh(); }} onConnected={() => { adding = false; pending = undefined; void refresh(); }} />{/key}
  {:else}
    <Button onclick={() => { adding = true; }}>Add account</Button>
  {/if}
</div>

<style>
  .accounts { display: grid; justify-items: start; width: 100%; gap: var(--space-4); }
  .account { display: grid; width: 100%; grid-template-columns: minmax(6rem, 1fr) minmax(0, 2fr) minmax(0, 1fr) 6rem; gap: var(--space-3); align-items: center; padding-block: var(--space-3); border-bottom: 1px solid var(--border-muted); }
  .account span { color: var(--text-muted); }
  .account .status { color: var(--accent-yellow); }
  .account .ready { color: var(--accent-green); }
  .host, .status { min-width: 0; overflow-wrap: anywhere; }
  .account-action { grid-column: 4; }
  @media (max-width: 640px) {
    .account { grid-template-columns: minmax(0, 1fr) 6rem; }
    .host { grid-column: 1; }
    .status { grid-column: 1; }
    .account-action { grid-column: 2; grid-row: 1 / 4; }
  }
</style>
