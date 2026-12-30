<script lang="ts">
  import { Effect } from "effect";
  import type { FleetHub } from "../../api/generated/models/fleetHub.js";
  import { fleetBrowserLoginFailureMessage, resolveFleetHostDestination } from "../../api/fleet-browser-login.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { showFlash } from "../../stores/flash.svelte.js";
  import { isPlainPrimaryClick } from "../../stores/router.svelte.js";
  import { navigateToURL } from "../../utils/pageNavigation.js";
  import { accountsPath } from "./organizationToken.js";

  // Provider credentials live on the hub and change only through a local
  // browser session there, so a spoke signs the browser in to the hub.
  let { hub, organization }: { hub: FleetHub; organization?: string | undefined } = $props();
  const runtime = getAppRuntime();
  const path = $derived(accountsPath(organization));
  const href = $derived(new URL(path, hub.base_url).href);
  let busy = $state(false);

  function open(event: MouseEvent): void {
    if (!isPlainPrimaryClick(event)) return;
    event.preventDefault();
    if (busy) return;
    busy = true;
    runtime.runCommand(
      resolveFleetHostDestination({ nodeID: hub.node_id, baseURL: href }, path).pipe(
        Effect.matchEffect({
          onFailure: (failure) =>
            Effect.sync(() => {
              busy = false;
              showFlash(fleetBrowserLoginFailureMessage(failure), { tone: "danger" });
            }),
          onSuccess: (url) =>
            Effect.sync(() => {
              busy = false;
              navigateToURL(url);
            }),
        }),
      ),
      { operation: "open hub accounts", safeContext: {}, onFailure: () => {} },
    );
  }
</script>

<a {href} aria-busy={busy} onclick={open}>Connect on hub</a>
