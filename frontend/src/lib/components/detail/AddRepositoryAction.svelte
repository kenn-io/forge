<script lang="ts">
  import { Effect, Result } from "effect";
  import { onDestroy } from "svelte";
  import { Button } from "@kenn-io/kit-ui";
  import { resolvedPlatformHost } from "../../api/provider-routes.js";
  import type { ConfigRepo } from "../../api/types.js";
  import { RepositoryReads } from "../../api/repository-reads.js";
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
  }

  let { ref, message, label, onResolved, showButton = true, centered = false }: Props = $props();

  const runtime = getAppRuntime();
  const { settings, sync } = getStores();

  let phase = $state<"adding" | "resolving" | null>(null);
  // Set once the repository is in Forge, so Retry only opens the item. It carries the owner
  // and name the provider reports now, which differ from the link's when the repository was renamed.
  let added = $state<ResolvableItemReference | null>(null);
  let error = $state<string | null>(null);
  // Error text from other layers can end without a period.
  const errorSentence = $derived(error && !/[.!?]$/.test(error) ? `${error}.` : error);
  let destroyed = false;
  onDestroy(() => {
    destroyed = true;
  });

  function addedReference(target: ResolvableItemReference, before: ConfigRepo[], after: ConfigRepo[]): ResolvableItemReference {
    const key = (repo: { owner: string; name: string }) => `${repo.owner}/${repo.name}`.toLowerCase();
    const known = new Set(before.map(key));
    const repo =
      after.find((candidate) => key(candidate) === key(target)) ??
      after.find((candidate) => candidate.provider === target.provider && !known.has(key(candidate)));
    if (!repo) return target;
    return { ...target, owner: repo.owner, name: repo.name, repoPath: repo.repo_path || `${repo.owner}/${repo.name}` };
  }

  export function getPhase(): "adding" | "resolving" | null {
    return phase;
  }

  export function failed(): boolean {
    return error !== null;
  }

  export function run(): void {
    if (phase) return;
    const target = ref;
    error = null;
    phase = added ? "resolving" : "adding";
    runtime.runCommand(
      Effect.gen(function* () {
        if (!added) {
          const workflow = yield* SettingsWorkflow;
          const before = settings.getConfiguredRepos?.() ?? [];
          const saved = yield* Effect.result(workflow.bulkAddRepos([
            {
              provider: target.provider,
              host: resolvedPlatformHost(target.provider, target.platformHost),
              owner: target.owner,
              name: target.name,
              repo_path: target.repoPath,
            },
          ]));
          if (Result.isFailure(saved)) {
            if (!destroyed) {
              phase = null;
              error = settingsErrorMessage(saved.failure);
            }
            return;
          }
          settings.setConfiguredRepos(saved.success.repos);
          sync.refreshSyncStatus();
          // Links to the repository go to Forge again once the catalog has it.
          yield* (yield* RepositoryReads).refresh.pipe(Effect.ignore);
          added = addedReference(target, before, saved.success.repos);
          if (destroyed) return;
          phase = "resolving";
        }
        const resolution = yield* resolveItemReferenceEffect(added);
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
  <p class="add-repository-message">{message}</p>
  {#if error}
    <p class="add-repository-error" role="alert">{errorSentence}</p>
  {/if}
  {#if showButton}
    <!-- Matches the dialog's busy style: the label changes and no spinner covers it. run ignores clicks while busy. -->
    <Button size="sm" tone="info" surface="solid" onclick={run}>
      <!-- The hidden widest label keeps the button's width, so the layout doesn't shift. -->
      <span class="stable-label">
        <span aria-hidden="true">{label}</span>
        <span>{#if phase === "adding"}Adding…{:else if phase === "resolving"}Opening…{:else if error}Retry{:else}{label}{/if}</span>
      </span>
    </Button>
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

  .centered {
    align-items: center;
    text-align: center;
  }

  .add-repository-message {
    margin: 0;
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

  .stable-label {
    display: inline-grid;
  }

  .stable-label > * {
    grid-area: 1 / 1;
  }

  .stable-label > [aria-hidden="true"] {
    visibility: hidden;
  }
</style>
