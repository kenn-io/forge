<script module lang="ts">
  import { getURLChangeCount, type RoutableItemRef } from "../../stores/router.svelte.js";
  import type { ResolvableItemReference } from "../../utils/item-reference.js";

  interface Offer {
    readonly ref: ResolvableItemReference;
    readonly onNavigate: (item: RoutableItemRef) => void;
    readonly urlChangesAtOffer: number;
  }

  let offer = $state<Offer | null>(null);

  // Offers to add the repository of a reference Forge doesn't track, then
  // opens the item through onNavigate, the opener of the link that was clicked,
  // unless the user has navigated elsewhere in the meantime.
  export function offerAddRepository(ref: ResolvableItemReference, onNavigate: (item: RoutableItemRef) => void): void {
    offer = { ref, onNavigate, urlChangesAtOffer: getURLChangeCount() };
  }
</script>

<script lang="ts">
  import { providerDisplayLabel } from "../../api/provider-labels.js";
  import { canonicalProvider } from "../../api/provider-routes.js";
  import { buildCanonicalProviderItemURL } from "../../utils/item-reference.js";
  import AddRepositoryAction from "./AddRepositoryAction.svelte";
  import DialogButton from "../shared/DialogButton.svelte";
  import Modal from "../shared/Modal.svelte";

  let action = $state<ReturnType<typeof AddRepositoryAction> | undefined>();
  const phase = $derived(action?.getPhase() ?? null);
  // A bare #N has no item type; /issues/N redirects to the PR on GitHub and Gitea/Forgejo,
  // but Bitbucket numbers PRs and issues separately, so it could open the wrong item.
  const canonicalURL = $derived(
    offer && (offer.ref.itemType || canonicalProvider(offer.ref.provider) !== "bitbucket")
      ? buildCanonicalProviderItemURL(offer.ref)
      : undefined,
  );
  // Open the clicked link itself, keeping a fragment such as a comment anchor,
  // only when it is the item's canonical URL, so a crafted link can't open elsewhere.
  const providerURL = $derived(
    offer?.ref.externalUrl && /^https?:\/\//.test(offer.ref.externalUrl) &&
      offer.ref.externalUrl.split("#")[0]?.replace(/^https?:\/\//, "") === canonicalURL?.replace(/^https?:\/\//, "")
      ? offer.ref.externalUrl
      : canonicalURL,
  );

  function close(): void {
    offer = null;
  }

  function open(item: RoutableItemRef): void {
    const current = offer;
    close();
    if (current && getURLChangeCount() === current.urlChangesAtOffer) current.onNavigate(item);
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
      <DialogButton onclick={close}>{phase || action?.wasAdded() ? "Close" : "Cancel"}</DialogButton>
      {#if providerURL && offer}
        <DialogButton onclick={openOnProvider}>Open on {providerDisplayLabel(offer.ref.provider)}</DialogButton>
      {/if}
      <!-- Left enabled while busy so "Adding…" keeps full contrast; run ignores clicks until it finishes. -->
      <DialogButton tone="primary" onclick={() => action?.run()}>
        {#if phase === "adding"}Adding…{:else if phase === "resolving"}Opening…{:else if action?.failed()}Retry{:else}Add and open{/if}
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

  /* On a phone the buttons fill each row and the main button always takes its own row, so the footer keeps its shape as its label changes. */
  @media (max-width: 640px) {
    .add-repository-footer > :global(*) {
      flex: 1 1 auto;
    }

    .add-repository-footer > :global(:last-child) {
      flex-basis: 100%;
    }
  }
</style>
