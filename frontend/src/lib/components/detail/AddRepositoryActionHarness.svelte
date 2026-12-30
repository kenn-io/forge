<script lang="ts">
  import { Effect } from "effect";
  import { onDestroy, setContext, untrack, type ComponentProps } from "svelte";
  import type { GeneratedClient } from "../../api/generated-api.js";
  import { makeAppRuntime } from "../../app/runtime.js";
  import { setAppRuntime } from "../../app/runtime-context.js";
  import { STORES_KEY } from "../../context.js";
  import AddRepositoryAction from "./AddRepositoryAction.svelte";
  import AddRepositoryDialog, { offerAddRepository } from "./AddRepositoryDialog.svelte";
  import type { RoutableItemRef } from "../../stores/router.svelte.js";
  import type { ResolvableItemReference } from "../../utils/item-reference.js";

  type Props = Partial<ComponentProps<typeof AddRepositoryAction>> & {
    client: GeneratedClient;
    stores: { settings: { setConfiguredRepos: (repos: unknown) => void }; sync: { refreshSyncStatus: () => void } };
    /** Renders the dialog offering this reference instead of the action. */
    offer?: ResolvableItemReference;
    onNavigate?: (item: RoutableItemRef) => void;
  };

  let { client, stores, offer, onNavigate = () => {}, ...props }: Props = $props();
  const runtime = untrack(() => makeAppRuntime(client));
  setAppRuntime(runtime);
  setContext(
    STORES_KEY,
    untrack(() => stores),
  );
  onDestroy(() => {
    Effect.runFork(runtime.disposeEffect);
  });
  $effect(() => {
    if (offer) offerAddRepository(offer, onNavigate);
  });
</script>

{#if offer}
  <AddRepositoryDialog />
{:else}
  <AddRepositoryAction {...props as ComponentProps<typeof AddRepositoryAction>} />
{/if}
