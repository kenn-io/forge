<script lang="ts">
  import { Effect, Result } from "effect";
  import { onDestroy, type Snippet } from "svelte";
  import { Button } from "@kenn-io/kit-ui";
  import { resolvedPlatformHost } from "../../api/provider-routes.js";
  import type { AddedRepo } from "../../api/generated/models/index.js";
  import { GeneratedApi } from "../../api/generated-api.js";
  import { RepositoryReads } from "../../api/repository-reads.js";
  import { retryIdempotentRead } from "../../api/retry-policy.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { getStores } from "../../context.js";
  import type { RoutableItemRef } from "../../stores/router.svelte.js";
  import { SettingsWorkflow, settingsErrorMessage } from "../../stores/settings-workflow.js";
  import type { ResolvableItemReference } from "../../utils/item-reference.js";
  import { resolveItemReferenceEffect } from "../../utils/itemRefHandler.js";

  interface Props {
    ref: ResolvableItemReference;
    message: string;
    label: string;
    onResolved: (item: RoutableItemRef) => void;
    /** False when the caller draws the button, such as in a dialog footer, and calls run. */
    showButton?: boolean;
    centered?: boolean;
    /** Buttons drawn beside the add button. */
    otherActions?: Snippet;
  }

  let { ref, message, label, onResolved, showButton = true, centered = false, otherActions }: Props = $props();

  const runtime = getAppRuntime();
  const { settings, sync } = getStores();

  let phase = $state<"adding" | "resolving" | null>(null);
  // The owner and name the provider reports now, which differ from the link's when the repository was renamed.
  // Stays null when the response names no single repository, and the link's own name is used.
  let added = $state<ResolvableItemReference | null>(null);
  // Set once the add succeeds, even when the response names no single repository, so running again only opens the item.
  let saved = $state(false);
  let error = $state<string | null>(null);
  let destroyed = false;
  onDestroy(() => {
    destroyed = true;
  });

  // One repository was requested, so the server reports one.
  function addedReference(target: ResolvableItemReference, added: readonly AddedRepo[]): ResolvableItemReference | null {
    const repo = added.length === 1 ? added[0] : undefined;
    if (!repo) return null;
    return { ...target, owner: repo.owner, name: repo.name, repoPath: repo.repo_path };
  }

  const refreshAfterAdd = Effect.gen(function* () {
    sync.refreshSyncStatus();
    // Links to the repository go to Forge again once the catalog has it. Opening doesn't wait for that.
    yield* Effect.forkDetach((yield* RepositoryReads).refresh.pipe(Effect.ignore));
  });

  // A failed add returns no repository list, so it has to be read. Opening doesn't wait for that either.
  const refreshAfterFailedAdd = Effect.gen(function* () {
    const api = yield* GeneratedApi;
    const read = api.execute("GET /settings after failed add", (signal) =>
      api.client.SettingsService.getSettings({ signal }),
    );
    yield* Effect.forkDetach(
      retryIdempotentRead(read).pipe(
        Effect.tap((snapshot) => Effect.sync(() => settings.setConfiguredRepos(snapshot.repos))),
        Effect.ignore,
      ),
    );
    yield* refreshAfterAdd;
  });

  // The server can fail after it has saved and tracked the repository.
  const openIfTracked = (target: ResolvableItemReference, addError: string) =>
    Effect.gen(function* () {
      const lookup = yield* Effect.result(resolveItemReferenceEffect(target));
      const item = Result.isSuccess(lookup) && lookup.success.kind === "item" ? lookup.success.item : null;
      if (item) yield* refreshAfterFailedAdd;
      if (destroyed) return;
      phase = null;
      if (item) onResolved(item);
      else error = addError;
    });

  export function getPhase(): "adding" | "resolving" | null {
    return phase;
  }

  export function wasAdded(): boolean {
    return saved;
  }

  export function failed(): boolean {
    return error !== null;
  }

  export function run(): void {
    if (phase) return;
    const target = ref;
    error = null;
    phase = saved ? "resolving" : "adding";
    runtime.runCommand(
      Effect.gen(function* () {
        if (!saved) {
          const workflow = yield* SettingsWorkflow;
          const result = yield* Effect.result(workflow.bulkAddRepos([
            {
              provider: target.provider,
              host: resolvedPlatformHost(target.provider, target.platformHost),
              owner: target.owner,
              name: target.name,
              repo_path: target.repoPath,
            },
          ]));
          if (Result.isFailure(result)) return yield* openIfTracked(target, settingsErrorMessage(result.failure));
          settings.setConfiguredRepos(result.success.repos);
          saved = true;
          yield* refreshAfterAdd;
          added = addedReference(target, result.success.added);
          if (destroyed) return;
          phase = "resolving";
        }
        const resolution = yield* resolveItemReferenceEffect(added ?? target);
        if (destroyed) return;
        phase = null;
        if (resolution.kind === "item") onResolved(resolution.item);
        else error = resolution.kind === "unresolved" ? resolution.message : `Couldn't open ${target.repoPath}#${target.number}.`;
      }),
      {
        operation: "add repository from item",
        safeContext: { provider: target.provider, platformHost: target.platformHost ?? "", number: target.number.toString() },
        onFailure: () => {
          if (destroyed) return;
          phase = null;
          error = `Couldn't open ${target.repoPath}#${target.number}.`;
        },
      },
    );
  }
</script>

<div class="add-repository-action" class:centered class:banner={showButton && !centered}>
  <p class="add-repository-message">{saved ? `${(added ?? ref).repoPath} was added.` : message}</p>
  {#if error}
    <p class="add-repository-error" role="alert">{error}</p>
  {/if}
  {#if showButton}
    <div class="add-repository-buttons">
      <!-- Matches the dialog's busy style: the label changes and no spinner covers it. run ignores clicks while busy. -->
      <Button size="sm" tone="info" surface="solid" onclick={run}>
        {#if phase === "adding"}Adding…{:else if phase === "resolving"}Opening…{:else if saved}Open{:else}{label}{/if}
      </Button>
      {@render otherActions?.()}
    </div>
  {/if}
</div>

<style>
  .add-repository-action {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: var(--space-4);
  }

  /* A banner's tight padding would crowd the button against its edge. */
  .banner {
    padding-block: var(--space-3);
  }

  .add-repository-buttons {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-3);
  }

  .centered .add-repository-buttons {
    justify-content: center;
  }

  .centered {
    align-items: center;
    text-align: center;
  }

  .add-repository-message {
    margin: 0;
  }

  /* Drops the line spacing above the text, which the button at the bottom lacks, so the banner looks evenly padded. */
  .banner .add-repository-message {
    text-box: trim-start cap alphabetic;
  }

  .add-repository-error {
    margin: 0;
    color: var(--accent-red);
    font-size: var(--font-size-sm);
  }

  /* On the full page the failure matches the message's size. */
  .centered .add-repository-error {
    font-size: inherit;
  }
</style>
