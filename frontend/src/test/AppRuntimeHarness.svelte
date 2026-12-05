<script lang="ts" generics="ChildProps extends object">
  import { Effect } from "effect";
  import { onDestroy, untrack, type Component } from "svelte";
  import { makeAppRuntime } from "../lib/app/runtime.js";
  import { setAppRuntime } from "../lib/app/runtime-context.js";

  interface Props {
    component: Component<ChildProps>;
    componentProps: ChildProps;
  }

  let { component: Child, componentProps }: Props = $props();
  const runtime = makeAppRuntime();
  setAppRuntime(untrack(() => runtime));
  onDestroy(() => {
    Effect.runFork(runtime.disposeEffect);
  });
</script>

<Child {...componentProps} />
