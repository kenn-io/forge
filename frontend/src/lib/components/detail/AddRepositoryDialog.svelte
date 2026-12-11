<script module lang="ts">
  import type { RoutableItemRef } from "../../stores/router.svelte.js";
  import type { ResolvableItemReference } from "../../utils/item-reference.js";

  interface Offer {
    readonly ref: ResolvableItemReference;
    readonly onNavigate: (item: RoutableItemRef) => void;
  }

  let offer = $state<Offer | null>(null);

  // Offers to add the repository of a reference Forge doesn't track, then
  // opens the item through onNavigate, the opener of the link that was clicked.
  export function offerAddRepository(ref: ResolvableItemReference, onNavigate: (item: RoutableItemRef) => void): void {
    offer = { ref, onNavigate };
  }
</script>

<script lang="ts">
  import { providerDisplayLabel } from "../../api/provider-labels.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { buildCanonicalProviderItemURL } from "../../utils/item-reference.js";
  import { recordUntrackedItemOpen } from "../../utils/itemRefHandler.js";
  import AddRepositoryAction from "./AddRepositoryAction.svelte";
  import DialogButton from "../shared/DialogButton.svelte";
  import Modal from "../shared/Modal.svelte";

  const runtime = getAppRuntime();
  let action = $state<ReturnType<typeof AddRepositoryAction> | undefined>();
  const phase = $derived(action?.getPhase() ?? null);
  const providerURL = $derived(offer?.ref.itemType ? buildCanonicalProviderItemURL(offer.ref) : undefined);

  function close(): void {
    offer = null;
  }

  function open(item: RoutableItemRef): void {
    const navigateTo = offer?.onNavigate;
    close();
    navigateTo?.(item);
  }

  function openOnProvider(): void {
    if (providerURL && offer) {
      window.open(providerURL, "_blank", "noopener,noreferrer");
      recordUntrackedItemOpen(runtime, offer.ref);
    }
    close();
  }
</script>

<Modal open={offer !== null} title="Add repository" width={420} frameId="add-repository" onClose={close}>
  {#if offer}
    {#key offer}
      <AddRepositoryAction
        bind:this={action}
        ref={offer.ref}
        message={`${offer.ref.repoPath} isn't in Forge yet.`}
        label="Add and open"
        showButton={false}
        onResolved={open}
      />
    {/key}
  {/if}

  {#snippet footer()}
    <DialogButton onclick={close}>Cancel</DialogButton>
    {#if providerURL && offer}
      <DialogButton onclick={openOnProvider}>Open on {providerDisplayLabel(offer.ref.provider)}</DialogButton>
    {/if}
    <DialogButton tone="primary" disabled={phase !== null} onclick={() => action?.run()}>
      {#if phase === "adding"}Adding…{:else if phase === "resolving"}Opening…{:else if action?.failed()}Retry{:else}Add and open{/if}
    </DialogButton>
  {/snippet}
</Modal>
