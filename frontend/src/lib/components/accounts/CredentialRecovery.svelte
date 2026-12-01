<script lang="ts">
  import { Button } from "@kenn-io/kit-ui";
  import type { RepoOperations } from "../../api/types.js";
  import { repoImportProvider } from "../settings/repoImportProviders.js";
  import ProviderConnect from "./ProviderConnect.svelte";

  interface Props {
    provider: string;
    host: string;
    operations: RepoOperations | undefined;
    onConnected: () => void;
  }
  let { provider, host, operations, onConnected }: Props = $props();
  let connecting = $state(false);
  const missing = $derived(Object.values(operations ?? {}).some((operation) => operation?.code === "missingCredential"));
</script>

{#if missing}
  <div class="recovery">
    {#if connecting}
      <ProviderConnect {provider} initialHost={host} fixedHost onCancel={() => { connecting = false; }} onConnected={() => { connecting = false; onConnected(); }} />
    {:else}
      <span>No credential for {repoImportProvider(provider).label} on {host}</span>
      <Button onclick={() => { connecting = true; }}>Connect {repoImportProvider(provider).label}</Button>
    {/if}
  </div>
{/if}

<style>
  .recovery { display: flex; align-items: center; flex-wrap: wrap; gap: var(--space-3); padding: var(--space-3); }
</style>
