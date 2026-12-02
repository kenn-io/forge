<script lang="ts">
  import { Button } from "@kenn-io/kit-ui";
  import type { Settings } from "../../api/types.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { restartSettings } from "./restart-settings.js";
  import type { SettingsOwner } from "./settingsOwnership.js";

  interface Props {
    owner: SettingsOwner;
    onRestarted: (settings: Settings) => void;
  }

  let { owner, onRestarted }: Props = $props();
  const runtime = getAppRuntime();
  let restarting = $state(false);

  function restart(): void {
    restarting = true;
    restartSettings(runtime, onRestarted, () => {
      restarting = false;
    });
  }
</script>

<div class="restart-setting" role="status">
  {#if owner === "hub"}
    <span class="restart-note">Applies after the hub restarts.</span>
  {:else}
    <span class="restart-note">Applies after a restart.</span>
    <Button size="sm" type="button" onclick={restart} disabled={restarting}>
      {restarting ? "Restarting…" : "Restart now"}
    </Button>
  {/if}
</div>

<style>
  .restart-setting {
    display: flex;
    align-items: center;
    justify-content: flex-end;
    gap: var(--space-3);
    min-height: 32px;
  }

  .restart-note {
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }
</style>
