<script lang="ts">
  import { Button } from "@kenn-io/kit-ui";
  import { Effect } from "effect";
  import type { Snippet } from "svelte";
  import type { Settings } from "../../api/types.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { showFlash } from "../../stores/flash.svelte.js";
  import { SettingsWorkflow, settingsErrorMessage } from "../../stores/settings-workflow.js";
  import type { SettingsOwner } from "./settingsOwnership.js";

  interface Props {
    owner?: SettingsOwner;
    onRestarted: (settings: Settings) => void;
    restarting?: boolean;
    disabled?: boolean;
    /** Wrap the banner at any width, with tighter padding. */
    wrap?: boolean;
    /** Panel-specific restart wording, shown as a banner. */
    children?: Snippet;
  }

  let {
    owner = "local",
    onRestarted,
    restarting = $bindable(false),
    disabled = false,
    wrap = false,
    children,
  }: Props = $props();
  const runtime = getAppRuntime();

  function restart(): void {
    restarting = true;
    runtime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* SettingsWorkflow;
        return yield* workflow.restart;
      }).pipe(
        Effect.matchEffect({
          onFailure: (failure) => Effect.sync(() => showFlash(settingsErrorMessage(failure), { tone: "danger" })),
          onSuccess: (settings) => Effect.sync(() => onRestarted(settings)),
        }),
        Effect.ensuring(Effect.sync(() => (restarting = false))),
      ),
      { operation: "restart Forge", safeContext: {}, onFailure: () => {} },
    );
  }
</script>

<div class="restart-setting" class:banner={children} class:wrap role="status">
  {#if owner === "hub"}
    <span class="restart-note">Applies after the hub restarts.</span>
  {:else}
    <div class="restart-note">
      {#if restarting}
        Waiting for Forge to restart. This page reconnects by itself.
      {:else if children}
        {@render children()}
      {:else}
        Applies after a restart.
      {/if}
    </div>
    <Button size="sm" type="button" onclick={restart} disabled={restarting || disabled}>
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
  }

  .restart-note {
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }

  .banner {
    justify-content: space-between;
    padding: 9px 11px;
    border: 1px solid var(--diff-stale-border);
    border-radius: var(--radius-sm);
    background: var(--diff-stale-bg);
  }

  .banner .restart-note {
    color: var(--diff-stale-text);
    line-height: 1.45;
  }

  @media (max-width: 640px) {
    .banner {
      flex-wrap: wrap;
      justify-content: flex-end;
    }

    .banner .restart-note {
      width: 100%;
    }
  }

  .banner.wrap {
    flex-wrap: wrap;
    justify-content: space-between;
    padding: 8px 10px;
  }

  .banner.wrap .restart-note {
    width: auto;
    line-height: normal;
  }
</style>
