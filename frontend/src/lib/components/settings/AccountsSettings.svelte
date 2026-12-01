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
    <div class="account"><strong>{repoImportProvider(account.kind).label}</strong><span>{account.host}</span><span>{account.ready ? "Ready" : account.reason || "Needs attention"}</span>
      {#if account.ready && account.source}<span class="source">{account.source}</span>{/if}
      {#if !account.ready && (["gitlab", "forgejo", "gitea"].includes(account.kind) || (account.kind === "github" && account.host === "github.com"))}
        <Button onclick={() => { adding = false; updating = account; }}>Connect</Button>
      {/if}
    </div>
  {/each}
  {#if error}<p role="alert">{error}</p>{/if}
  {#if updating}
    {#key `${updating.kind}/${updating.host}`}
      <ProviderConnect provider={updating.kind} initialHost={updating.host} fixedHost {githubSignIn} onCancel={() => { updating = undefined; }} onConnected={() => { updating = undefined; void refresh(); }} />
    {/key}
  {:else if adding}
    <SelectDropdown options={options} value={selected} onchange={(value) => { selected = value; }} />
    {#key selected}<ProviderConnect provider={selected} {githubSignIn} onCancel={() => { adding = false; }} onConnected={() => { adding = false; void refresh(); }} />{/key}
  {:else}
    <Button onclick={() => { adding = true; }}>Add account</Button>
  {/if}
</div>

<style>
  .accounts { display: grid; justify-items: start; gap: var(--space-4); }
  .account { display: flex; width: 100%; flex-wrap: wrap; gap: var(--space-3); align-items: baseline; padding: var(--space-3); border-bottom: 1px solid var(--border-muted); }
  .account span { color: var(--text-muted); }
  .source { flex-basis: 100%; font-size: var(--font-size-sm); }
</style>
