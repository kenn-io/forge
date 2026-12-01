<script lang="ts">
  import { Effect } from "effect";
  import { onDestroy, untrack } from "svelte";
  import { makeAppRuntime } from "../../app/runtime.js";
  import { setAppRuntime } from "../../app/runtime-context.js";
  import ProviderConnect from "./ProviderConnect.svelte";
  interface Props { provider: string; initialHost?: string; fixedHost?: boolean; githubSignIn?: boolean; onConnected: (host: string, login: string) => void; onCancel?: () => void }
  let props: Props = $props();
  const runtime = makeAppRuntime();
  setAppRuntime(untrack(() => runtime));
  onDestroy(() => { Effect.runFork(runtime.disposeEffect); });
</script>
<ProviderConnect {...props} />
