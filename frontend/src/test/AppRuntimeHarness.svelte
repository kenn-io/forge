<script lang="ts" generics="ChildProps extends object">
  import { Effect } from "effect";
  import { onDestroy, untrack, type Component } from "svelte";
  import type { GeneratedClient } from "../lib/api/generated-api.js";
  import { makeAppRuntime } from "../lib/app/runtime.js";
  import { setAppRuntime } from "../lib/app/runtime-context.js";

  interface Props {
    component: Component<ChildProps>;
    componentProps: ChildProps;
    client?: GeneratedClient | undefined;
  }

  let { component: Child, componentProps, client }: Props = $props();
  const runtime = makeAppRuntime(untrack(() => client));
  setAppRuntime(untrack(() => runtime));
  onDestroy(() => {
    Effect.runFork(runtime.disposeEffect);
  });
</script>

<Child {...componentProps} />
