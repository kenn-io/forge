<script lang="ts">
  import { Button } from "@kenn-io/kit-ui";
  import { Effect } from "effect";
  import { onMount } from "svelte";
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
  // Stays unset until the load succeeds, so a failed read never offers a local sign-in.
  let loaded = $state<{ hub?: FleetHub | undefined } | undefined>();
  let failed = $state(false);
  let connecting = $state(false);
  let restartRequired = $state(false);
  let execution: { interrupt: () => void } | undefined;

  function load(): void {
    failed = false;
    execution?.interrupt();
    execution = runtime.runCommand(
      Effect.gen(function* () {
        const settings = yield* (yield* SettingsWorkflow).readLocal;
        const fleet = settings.fleet;
        loaded = { hub: fleet?.role === "spoke" ? fleet.hub : undefined };
      }),
      {
        operation: "read credential notice fleet",
        safeContext: {},
        onFailure: () => {
          failed = true;
        },
      },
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
  <RestartSetting
    onRestarted={() => {
      restartRequired = false;
      onReady();
    }}
  >
    Restart Forge to use this token.
  </RestartSetting>
{:else}
  <div class="credential-notice" role="status">
    <div class="row">
      <span class="message">{message}</span>
      {#if failed}
        <Button size="sm" onclick={load}>Retry</Button>
      {:else if loaded?.hub}
        <HubAccountsLink hub={loaded.hub} />
      {:else if loaded && !connecting}
        <Button
          size="sm"
          onclick={() => {
            connecting = true;
          }}
        >
          Add a GitHub token
        </Button>
      {/if}
    </div>
    {#if loaded && !loaded.hub && connecting}
      <ProviderConnect
        provider="github"
        initialHost={host}
        fixedHost
        onCancel={() => {
          connecting = false;
        }}
        onConnected={connected}
      />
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
