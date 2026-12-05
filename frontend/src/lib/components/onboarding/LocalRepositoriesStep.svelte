<script lang="ts">
  import { Button, Checkbox, Spinner, TextInput } from "@kenn-io/kit-ui";
  import type { LocalRepositories } from "../../onboarding/local-repositories.svelte.js";
  let { local }: { local: LocalRepositories } = $props();
  function addDraft() {
    local.add(local.draft);
    local.draft = "";
  }
</script>

<h2>On this computer</h2>
<div class="local-list">
  {#if local.loading}<p role="status"><Spinner size={16} /> Looking in your code folders…</p>{/if}
  {#if !local.loading && local.rows.length === 0}<p>No repositories found.</p>{/if}
  {#if local.error}<p role="alert">{local.error}</p>{/if}
  {#each local.rows as row (row.path)}
    <div class="row">
      <Checkbox checked={row.checked} disabled={local.busy || row.added} onchange={(checked) => { row.checked = checked; }}>
        <span class="copy">{#if row.name}<strong>{row.name}{row.added ? " · Added" : ""}</strong>{/if}<span>{row.path}{!row.name && row.added ? " · Added" : ""}</span></span>
      </Checkbox>
      {#if row.error}<p role="alert">{row.path}: {row.error}</p>{/if}
    </div>
  {/each}
  <div class="path">
    <TextInput ariaLabel="Absolute repository path" placeholder="/path/to/repository" bind:value={local.draft} disabled={local.busy} onkeydown={(event) => { if (event.key === "Enter") addDraft(); }} />
    <Button disabled={local.busy || !local.draft.trim()} onclick={addDraft}>Add</Button>
  </div>
</div>

<style>
  h2 { margin: var(--space-5) 0 var(--space-3); font-size: var(--font-size-sm); }
  .local-list { border: 1px solid var(--border-default); border-radius: var(--radius-lg); background: var(--bg-surface); }
  .local-list > p, .row, .path { padding: var(--space-4) var(--space-5); margin: 0; }
  .row { border-bottom: 1px solid var(--border-muted); }
  .row p { color: var(--text-danger); overflow-wrap: anywhere; }
  .copy { display: grid; gap: var(--space-1); overflow-wrap: anywhere; }
  .copy span { color: var(--text-muted); }
  .path { display: flex; gap: var(--space-3); }
</style>
