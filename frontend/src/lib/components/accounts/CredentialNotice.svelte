<script lang="ts">
  import { Button } from "@kenn-io/kit-ui";
  import { Effect } from "effect";
  import { onMount } from "svelte";
  import { listAccounts } from "../../api/generated/accounts/accounts.js";
  import type { FleetHub } from "../../api/generated/models/fleetHub.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { SettingsWorkflow } from "../../stores/settings-workflow.js";
  import RestartSetting from "../settings/RestartSetting.svelte";
  import HubAccountsLink from "./HubAccountsLink.svelte";
  import ProviderConnect from "./ProviderConnect.svelte";

  interface Props {
    host: string;
    message: string;
    onReady: () => void;
  }
  let { host, message, onReady }: Props = $props();
  const runtime = getAppRuntime();
  // Both stay unset until the load succeeds, so a failed read never offers a local sign-in.
  let loaded = $state<{ githubSignIn: boolean; hub?: FleetHub | undefined } | undefined>();
  let loadFailed = $state(false);
  let connecting = $state(false);
  let restartRequired = $state(false);
  let execution: { interrupt: () => void } | undefined;

  function load(): void {
    loadFailed = false;
    execution?.interrupt();
    execution = runtime.runCommand(
      Effect.gen(function* () {
        const accounts = yield* Effect.tryPromise(() => listAccounts());
        const settings = yield* (yield* SettingsWorkflow).readLocal;
        const fleet = settings.fleet;
        loaded = { githubSignIn: accounts.githubSignIn, hub: fleet?.role === "spoke" ? fleet.hub : undefined };
      }),
      { operation: "read credential notice accounts and fleet", safeContext: {}, onFailure: () => { loadFailed = true; } },
    );
  }

  onMount(() => {
    load();
    return () => execution?.interrupt();
  });

  function connected(_host: string, _login: string, restart: boolean): void {
    connecting = false;
    if (restart) restartRequired = true;
    else onReady();
  }
</script>

{#if restartRequired}
  <RestartSetting onRestarted={() => { restartRequired = false; onReady(); }}>Restart Forge to use this token.</RestartSetting>
{:else}
  <div class="credential-notice" role="status">
    <div class="row">
      <span class="message">{message}{loadFailed ? " Couldn't load settings." : ""}</span>
      {#if loaded?.hub}
        <HubAccountsLink hub={loaded.hub} />
      {:else if loaded && !connecting}
        <Button size="sm" onclick={() => { connecting = true; }}>{loaded.githubSignIn ? "Sign in with GitHub" : "Add a GitHub token"}</Button>
      {:else if loadFailed}
        <Button size="sm" onclick={load}>Check again</Button>
      {/if}
    </div>
    {#if loaded && !loaded.hub && connecting}
      <ProviderConnect provider="github" initialHost={host} fixedHost githubSignIn={loaded.githubSignIn} cancelLabel="Cancel sign-in" onCancel={() => { connecting = false; }} onConnected={connected} />
    {/if}
  </div>
{/if}

<style>
  .credential-notice {
    display: grid;
    gap: var(--space-3);
    padding: 10px 12px;
    border: 1px solid var(--diff-stale-border);
    border-radius: var(--radius-sm);
    background: var(--diff-stale-bg);
    color: var(--diff-stale-text);
    /* A sunken field's edge vanishes against the tinted banner without this. */
    --edge-field: var(--text-muted);
  }

  .row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-3);
  }

  .message {
    font-size: var(--font-size-sm);
    line-height: 1.45;
  }

  @media (max-width: 640px) {
    .row {
      flex-wrap: wrap;
    }
  }
</style>
