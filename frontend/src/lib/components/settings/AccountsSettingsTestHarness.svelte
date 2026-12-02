<script lang="ts">
  import { Effect } from "effect";
  import { onDestroy, untrack } from "svelte";
  import { makeAppRuntime } from "../../app/runtime.js";
  import { setAppRuntime } from "../../app/runtime-context.js";
  import type { FleetHub } from "../../api/generated/models/fleetHub.js";
  import AccountsSettings from "./AccountsSettings.svelte";
  let { hub }: { hub?: FleetHub | undefined } = $props();
  const runtime = makeAppRuntime();
  setAppRuntime(untrack(() => runtime));
  onDestroy(() => { Effect.runFork(runtime.disposeEffect); });
</script>
<AccountsSettings {hub} />
