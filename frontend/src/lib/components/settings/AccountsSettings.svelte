<script lang="ts">
  import { Button, SelectDropdown, type SelectDropdownOption } from "@kenn-io/kit-ui";
  import { onMount } from "svelte";
  import { listAccounts } from "../../api/generated/accounts/accounts.js";
  import type { Account } from "../../api/generated/models/account.js";
  import type { FleetHub } from "../../api/generated/models/fleetHub.js";
  import HubAccountsLink from "../accounts/HubAccountsLink.svelte";
  import ProviderConnect from "../accounts/ProviderConnect.svelte";
  import RestartSetting from "./RestartSetting.svelte";
  import { repoImportProvider, repoImportProviders } from "./repoImportProviders.js";

  let { hub }: { hub?: FleetHub | undefined } = $props();
  let accounts = $state<Account[]>([]);
  let selected = $state("github");
  let adding = $state(false);
  let updating = $state<Account | undefined>();
  let restartRequired = $state(false);
  let error = $state("");
  let accountsVersion = 0;
  const options: SelectDropdownOption[] = repoImportProviders.filter((p) => p.id !== "bitbucket").map((p) => ({ value: p.id, label: p.label }));
  async function refresh(): Promise<void> {
    const version = ++accountsVersion;
    try { const result = await listAccounts(); if (version === accountsVersion) { accounts = result.accounts; error = ""; } }
    catch (err) { if (version === accountsVersion) error = err instanceof Error ? err.message : "Could not load accounts"; }
  }
  onMount(() => { void refresh(); });
</script>

<div class="accounts">
  <div class="account-list">
    {#each accounts as account (`${account.kind}/${account.host}`)}
      {@const isUpdating = updating?.kind === account.kind && updating.host === account.host}
      <div class="account"><strong>{repoImportProvider(account.kind).label}</strong><span class="host">{account.host}</span><span class:ready={account.ready} class="status">{account.ready ? "Ready" : account.reason || "Needs attention"}</span>
        {#if !hub && !isUpdating && (["gitlab", "forgejo", "gitea"].includes(account.kind) || (account.kind === "github" && account.host === "github.com"))}
          <div class="account-action"><Button onclick={() => { adding = false; updating = account; }}>{account.credential ? "Replace token" : "Connect"}</Button></div>
        {/if}
      </div>
    {/each}
  </div>
  {#if restartRequired}<RestartSetting onRestarted={() => { restartRequired = false; void refresh(); }}>Restart Forge to use this token.</RestartSetting>{/if}
  {#if error}<p role="alert">{error} <Button size="sm" onclick={() => void refresh()}>Retry</Button></p>{/if}
  {#if hub}
    <HubAccountsLink {hub} />
  {:else if updating}
    <div class="account-form">
      {#key `${updating.kind}/${updating.host}`}
        <ProviderConnect provider={updating.kind} initialHost={updating.host} fixedHost submitLabel={updating.credential ? "Save token" : "Connect"} onCancel={() => { updating = undefined; }} onConnected={(_host, _login, restart) => { restartRequired ||= restart; updating = undefined; void refresh(); }} />
      {/key}
    </div>
  {:else if adding}
    <div class="account-form">
      <div class="provider-field"><span>Provider</span><SelectDropdown title="Provider" options={options} value={selected} onchange={(value) => { selected = value; }} /></div>
      {#key selected}<ProviderConnect provider={selected} {...(selected !== "github" && accounts.some((account) => account.kind === selected && account.host === repoImportProvider(selected).defaultHost && account.credential) ? { initialHost: "" } : {})} existingHosts={accounts.filter((account) => account.kind === selected).map((account) => account.host)} onCancel={() => { adding = false; }} onConnected={(_host, _login, restart) => { restartRequired ||= restart; adding = false; void refresh(); }} />{/key}
    </div>
  {:else}
    <Button onclick={() => { adding = true; }}>Add account</Button>
  {/if}
</div>

<style>
  .accounts { display: grid; justify-items: start; width: 100%; gap: var(--space-4); }
  .account-list { width: 100%; }
  /* The grid starts items at the left; the notice spans the card like the other restart notices. */
  .accounts > :global(.restart-setting) { justify-self: stretch; }
  .account { display: grid; width: 100%; min-height: calc(28px + 2 * var(--space-3) + 1px); grid-template-columns: minmax(6rem, 1fr) minmax(0, 2fr) minmax(0, 1fr) 8rem; gap: var(--space-3); align-items: center; padding-block: var(--space-3); border-bottom: 1px solid var(--border-muted); }
  /* Cancel the section's top padding so the first row sits as evenly between its dividers as the rest. */
  .account:first-child { margin-top: calc(-1 * var(--space-6)); }
  .account span { color: var(--text-muted); }
  .account .status { color: var(--accent-amber); }
  .account .ready { color: var(--accent-green); }
  .host, .status { min-width: 0; overflow-wrap: anywhere; }
  .account-action { grid-column: 4; justify-self: end; }
  .account-form { display: grid; gap: var(--space-4); margin-top: var(--space-3); }
  .provider-field { display: grid; gap: var(--space-1); width: 187px; max-width: 100%; --kit-control-height: 28px; --kit-control-font-size: var(--font-size-sm); }
  @media (max-width: 640px) {
    .account { grid-template-columns: minmax(0, 1fr) 8rem; }
    .host { grid-column: 1; }
    .status { grid-column: 1; }
    .account-action { grid-column: 2; grid-row: 1 / 4; }
  }
</style>
