<script lang="ts">
  import { Button, Checkbox, Spinner, TextInput, isComposingKey } from "@kenn-io/kit-ui";
  import LaptopIcon from "@lucide/svelte/icons/laptop";
  import { normalizeRepositoryPath, type LocalRepositories } from "../../onboarding/local-repositories.svelte.js";
  let { local }: { local: LocalRepositories } = $props();
  function addDraft() {
    local.add(local.draft);
    local.draft = "";
  }
  function displayPath(path: string): string {
    const home = local.homeDir.replace(/[\\/]+$/, "");
    return home && (path === home || path.startsWith(`${home}/`) || path.startsWith(`${home}\\`))
      ? `~${path.slice(home.length)}`
      : path;
  }
</script>

<div class="local-list">
  <div class="heading">
    <LaptopIcon size={18} />
    <div>
      <h2>On this computer</h2>
      <span>Works without an account.</span>
    </div>
  </div>
  {#if local.loading}
    <p role="status"><Spinner size={16} /> Looking in your code folders…</p>
  {/if}
  {#if !local.loading && local.rows.length === 0}
    <div class="empty">
      <p>No repositories found.</p>
      {#if local.searchedDirs.length}
        <p class="searched">Looked in {local.searchedDirs.map(displayPath).join(", ")}.</p>
        <p>Add one under Other&nbsp;location.</p>
      {/if}
    </div>
  {/if}
  {#if local.error}<p role="alert">{local.error}</p>{/if}
  {#each local.rows as row (row.path)}
    <div class="row">
      <Checkbox
        checked={row.checked}
        disabled={local.busy || row.added}
        onchange={(checked) => {
          row.checked = checked;
        }}
      >
        <span class="copy">
          {#if row.name}<strong>{row.name}{row.added ? " · Added" : ""}</strong>{/if}<span>
            {displayPath(row.path)}{!row.name && row.added ? " · Added" : ""}
          </span>
        </span>
      </Checkbox>
      {#if row.error}<p role="alert">{row.path}: {row.error}</p>{/if}
    </div>
  {/each}
  <div class="path">
    <span>Other location</span>
    <div class="path-input">
      <TextInput
        block
        ariaLabel="Other location"
        placeholder="/path/to/repository"
        bind:value={local.draft}
        disabled={local.busy}
        onkeydown={(event) => {
          if (event.key === "Enter" && !isComposingKey(event)) addDraft();
        }}
      />
    </div>
    <Button disabled={local.busy || !normalizeRepositoryPath(local.draft)} onclick={addDraft}>Add</Button>
  </div>
</div>

<style>
  h2 {
    margin: 0;
    font-size: var(--font-size-sm);
  }
  .local-list {
    border: 1px solid var(--border-default);
    border-radius: var(--radius-lg);
    background: var(--bg-surface);
  }
  .heading {
    display: flex;
    align-items: center;
    gap: var(--space-4);
    padding: var(--space-4) var(--space-5);
    background: var(--bg-inset);
    border-bottom: 1px solid var(--border-muted);
  }
  .heading :global(svg),
  .heading span {
    color: var(--text-muted);
  }
  .heading span {
    font-size: var(--font-size-sm);
  }
  .local-list > p,
  .empty,
  .row,
  .path {
    padding: var(--space-4) var(--space-5);
    margin: 0;
  }
  .empty {
    display: grid;
    gap: var(--space-2);
  }
  .empty p {
    margin: 0;
  }
  .empty .searched {
    font-size: var(--font-size-sm);
    color: var(--text-muted);
    overflow-wrap: anywhere;
  }
  .row {
    border-bottom: 1px solid var(--border-muted);
  }
  .row p {
    color: var(--text-danger);
    overflow-wrap: anywhere;
  }
  .row :global(.kit-checkbox) {
    align-items: flex-start;
  }
  .copy {
    display: grid;
    grid-template-columns: minmax(100px, 140px) minmax(0, 1fr);
    gap: var(--space-3);
    overflow-wrap: anywhere;
  }
  .copy span {
    color: var(--text-muted);
    font-family: var(--font-mono);
  }
  .path {
    display: flex;
    align-items: center;
    gap: var(--space-3);
  }
  .path > span {
    flex: none;
  }
  .path-input {
    flex: 1;
    min-width: 0;
  }
  @media (max-width: 640px) {
    .copy {
      grid-template-columns: minmax(0, 1fr);
      gap: var(--space-1);
    }
  }
</style>
