<script lang="ts">
  import { Button, SearchByMeaningRow, type SearchByMeaningState } from "@kenn-io/kit-ui";
  import { Effect } from "effect";
  import type { SearchByMeaningStatus } from "../../api/generated/models/index.js";
  import { executeGeneratedApiRequest, type GeneratedApi } from "../../api/generated-api.js";
  import { retryIdempotentRead } from "../../api/retry-policy.js";
  import type { Settings } from "../../api/types.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { pollWhileVisible } from "../../effect/poll-while-visible.js";
  import { showFlash } from "../../stores/flash.svelte.js";
  import { settingsErrorMessage } from "../../stores/settings-workflow.js";
  import RestartSetting from "./RestartSetting.svelte";
  import SettingsOwnerNotice from "./SettingsOwnerNotice.svelte";

  interface Props {
    onRestarted: (settings: Settings) => void;
    restarting?: boolean;
    // The settings' search by meaning restart flag; a change reloads the status.
    restartRequired?: boolean;
  }

  let { onRestarted, restarting = $bindable(false), restartRequired = false }: Props = $props();
  const runtime = getAppRuntime();
  let status = $state<SearchByMeaningStatus | null>(null);
  let loadFailed = $state(false);

  // Turn on can start from off, failed, and an unavailable model it can download again.
  const canTurnOn = $derived(
    status !== null && (status.state === "off" || status.state === "failed" || status.repairable),
  );
  const ollama = $derived(canTurnOn && status?.ollama_available === true);
  // The size the row shows.
  const shownBytes = $derived(status === null || ollama ? 0 : status.download_bytes);
  const rowState: SearchByMeaningState | null = $derived.by(() => {
    if (status === null) return null;
    if (canTurnOn) return shownBytes > 0 ? { kind: "off", downloadBytes: shownBytes } : { kind: "downloaded" };
    switch (status.state) {
      case "downloading":
        return { kind: "downloading", doneBytes: status.downloaded, totalBytes: status.total };
      case "on":
        return { kind: "on" };
      default:
        return null;
    }
  });
  const labels = $derived({
    name: "Status",
    download: "Downloads {size} once, shared with other apps that search by meaning",
    meanwhile: "",
    // A model Forge already has can be another server's, so don't say where it is.
    downloaded: "No download needed",
    ...(ollama ? { downloaded: "Uses Ollama on this computer" } : {}),
    // A repairable model is turned on but not working, so Turn on only retries.
    ...(status?.repairable ? { off: "Unavailable", turnOn: "Try again" } : {}),
    // A missing model has its reason below, and Forge may still download it.
    ...(status?.state === "unavailable" ? { downloaded: "" } : {}),
    ...(status?.state === "failed" ? { turnOn: "Try again" } : {}),
  });

  // A missing model Forge is already getting back, where Try again would do nothing.
  const gettingModel = $derived(status?.state === "unavailable" && !!status.error);

  function withStatus<E, R>(request: Effect.Effect<SearchByMeaningStatus, E, R>): Effect.Effect<void, E, R> {
    return request.pipe(
      Effect.tap((next) =>
        Effect.sync(() => {
          status = next;
          loadFailed = false;
        }),
      ),
      Effect.asVoid,
    );
  }

  const readStatus = withStatus(
    retryIdempotentRead(
      executeGeneratedApiRequest("GET /settings/search-by-meaning", (client, signal) =>
        client.SettingsService.getSearchByMeaning({ signal }),
      ),
    ),
  );

  function load(): void {
    runtime.runCommand(readStatus, {
      operation: "read search by meaning status",
      safeContext: {},
      // The page shows this only while no status has loaded.
      onFailure: () => (loadFailed = true),
    });
  }

  function turnOn(): void {
    const shown = shownBytes;
    runtime.runCommand(
      withStatus(
        executeGeneratedApiRequest("POST /settings/search-by-meaning", (client, signal) =>
          client.SettingsService.turnOnSearchByMeaning({ shown_bytes: shown }, { signal }),
        ),
      ),
      {
        operation: "turn on search by meaning",
        safeContext: {},
        onFailure: (failure) => showFlash(settingsErrorMessage(failure), { tone: "danger" }),
      },
    );
  }

  function turnOff(): void {
    runtime.runCommand(
      withStatus(
        executeGeneratedApiRequest("DELETE /settings/search-by-meaning", (client, signal) =>
          client.SettingsService.turnOffSearchByMeaning({ signal }),
        ),
      ),
      {
        operation: "turn off search by meaning",
        safeContext: {},
        onFailure: (failure) => showFlash(settingsErrorMessage(failure), { tone: "danger" }),
      },
    );
  }

  $effect(() => {
    void restartRequired;
    if (!restarting) load();
  });

  // States Forge leaves on its own: a download, its own restart, and a missing
  // model it keeps trying to get back, which comes with a reason.
  const waiting = $derived(
    status !== null &&
      (status.state === "downloading" ||
        (status.state === "restart" && !status.error) ||
        gettingModel),
  );

  $effect(() => {
    if (!waiting) return;
    // One read at a time, stopped when the wait ends or Settings closes.
    const execution = runtime.runCommand(
      pollWhileVisible(readStatus.pipe(Effect.catch(() => Effect.void)), "1 second"),
      { operation: "poll search by meaning status", safeContext: {}, onFailure: () => {} },
    );
    return () => execution.interrupt();
  });
</script>

{#snippet turnOffButton()}
  <Button size="sm" tone="neutral" surface="outline" onclick={turnOff}>Turn off</Button>
{/snippet}

<div class="search-by-meaning">
  {#if loadFailed && status === null}
    <p class="note">Couldn't load search by meaning.</p>
  {:else if status?.state === "hub"}
    <SettingsOwnerNotice owner="hub" subject="Search by meaning" />
    <p class="note">To turn it on, pick the hub from the machine menu next to the logo. This setting opens there.</p>
  {:else if status?.state === "unavailable" && !status.repairable}
    <div class="status-row">
      <p class="note failure">
        {status.error ?? "Search by meaning couldn't start. Restart Forge to try again, or check Forge's log."}
      </p>
      {@render turnOffButton()}
    </div>
  {:else if status?.state === "restart" && !status.error}
    <p class="note" role="status">Restarting Forge to apply this. Running workspaces keep running.</p>
  {:else if status?.state === "restart"}
    <p class="note failure" role="alert">{status.error}</p>
    <RestartSetting bind:restarting {onRestarted}>
      Restart Forge to apply search by meaning changes.
    </RestartSetting>
  {:else}
    {#snippet row(shown: SearchByMeaningState)}
      <SearchByMeaningRow
        state={shown}
        itemNoun="pull requests and issues"
        {labels}
        readonly={gettingModel}
        onturnon={turnOn}
        onusebuiltin={() => {}}
      />
    {/snippet}
    {#if rowState && (rowState.kind === "on" || status?.repairable)}
      <div
        class="status-row"
        class:repairable={status?.repairable}
        class:beside-turn-on={canTurnOn && (shownBytes > 0 || status?.state !== "unavailable")}
      >
        {@render row(rowState)}
        {@render turnOffButton()}
      </div>
    {:else if rowState}
      {@render row(rowState)}
    {/if}
    {#if status?.state === "unavailable"}
      <p class="note">{status.error ?? "Search by meaning's model is missing or damaged."}</p>
    {:else if status?.state === "failed" && status.error}
      <p class="error" role="alert">{status.error}</p>
    {/if}
  {/if}
</div>

<style>
  .search-by-meaning {
    display: flex;
    flex-direction: column;
    gap: var(--space-3);
  }

  .status-row {
    display: grid;
    grid-template-columns: minmax(0, 1fr) max-content;
    gap: var(--space-3) var(--space-5);
    align-items: center;
  }

  /* kit-ui draws the row's Unavailable chip as faintly as Off; this is its warning tone. */
  .repairable :global(.kit-chip--tone-muted) {
    background: color-mix(in srgb, var(--accent-amber) 15%, transparent);
    color: color-mix(in srgb, var(--accent-amber) 65%, var(--text-primary));
  }

  /* Level with the row's Turn on, above its description. */
  .beside-turn-on {
    align-items: start;
  }

  @media (max-width: 640px) {
    .status-row {
      grid-template-columns: minmax(0, 1fr);
    }

    /* Only the button: the row stays full width so its chip stays right. */
    .status-row > :global(button) {
      justify-self: start;
    }

    /* So the explanation doesn't read as Turn off's caption. */
    .status-row + .note {
      margin-top: var(--space-5);
    }
  }

  .note {
    margin: 0;
    font-size: var(--font-size-sm);
    color: var(--text-muted);
  }

  .failure {
    color: var(--accent-red);
  }

  .error {
    margin: var(--space-3) 0 0;
    font-size: var(--font-size-xs);
    line-height: 1.45;
    color: var(--accent-red);
  }
</style>
