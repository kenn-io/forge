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
  import { buildCanonicalProviderItemURL } from "../../utils/item-reference.js";
  import AddRepositoryAction from "./AddRepositoryAction.svelte";
  import DialogButton from "../shared/DialogButton.svelte";
  import Modal from "../shared/Modal.svelte";

  let action = $state<ReturnType<typeof AddRepositoryAction> | undefined>();
  const phase = $derived(action?.getPhase() ?? null);
  const canonicalURL = $derived(offer?.ref.itemType ? buildCanonicalProviderItemURL(offer.ref) : undefined);
  // Open the clicked link itself, keeping a fragment such as a comment anchor,
  // only when it is the item's canonical URL, so a crafted link can't open elsewhere.
  const providerURL = $derived(offer?.ref.externalUrl?.split("#")[0] === canonicalURL ? offer?.ref.externalUrl : canonicalURL);

  function close(): void {
    offer = null;
  }

  function open(item: RoutableItemRef): void {
    const navigateTo = offer?.onNavigate;
    close();
    navigateTo?.(item);
  }

  function openOnProvider(): void {
    if (providerURL) window.open(providerURL, "_blank", "noopener,noreferrer");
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
    <div class="add-repository-footer">
      <DialogButton onclick={close}>Cancel</DialogButton>
      {#if providerURL && offer}
        <DialogButton onclick={openOnProvider}>Open on {providerDisplayLabel(offer.ref.provider)}</DialogButton>
      {/if}
      <!-- Left enabled while busy so "Adding…" keeps full contrast; run ignores clicks until it finishes. -->
      <DialogButton tone="primary" onclick={() => action?.run()}>
        <!-- The hidden widest label keeps the button's width, so the footer doesn't shift. -->
        <span class="stable-label">
          <span aria-hidden="true">Add and open</span>
          <span>{#if phase === "adding"}Adding…{:else if phase === "resolving"}Opening…{:else if action?.failed()}Retry{:else}Add and open{/if}</span>
        </span>
      </DialogButton>
    </div>
  {/snippet}
</Modal>

<style>
  .add-repository-footer {
    display: flex;
    flex: 1;
    flex-wrap: wrap;
    justify-content: flex-end;
    gap: var(--row-gap);
  }

  /* On a phone the buttons fill each row, so a wrapped main button spans the width instead of sitting alone at the right. */
  @media (max-width: 640px) {
    .add-repository-footer > :global(*) {
      flex: 1 1 auto;
    }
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
