<script lang="ts">
  import { Effect } from "effect";
  import { onDestroy, untrack } from "svelte";
  import { makeAppRuntime } from "../../app/runtime.js";
  import { setAppRuntime } from "../../app/runtime-context.js";
  import ProviderReadinessStep from "./ProviderReadinessStep.svelte";
  type Props = import("svelte").ComponentProps<typeof ProviderReadinessStep>;
  let props: Props = $props();
  const runtime = makeAppRuntime();
  setAppRuntime(untrack(() => runtime));
  onDestroy(() => { Effect.runFork(runtime.disposeEffect); });
</script>
<ProviderReadinessStep {...props} />
