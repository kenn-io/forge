<script lang="ts">
  import { untrack, type ComponentProps } from "svelte";
  import type { AppRuntime } from "../../app/runtime.js";
  import { setAppRuntime } from "../../app/runtime-context.js";
  import MergeQueueChip from "./MergeQueueChip.svelte";

  const {
    runtime,
    chipProps,
  }: {
    runtime: AppRuntime;
    chipProps: ComponentProps<typeof MergeQueueChip>;
  } = $props();

  setAppRuntime(untrack(() => runtime));
</script>

<MergeQueueChip {...chipProps} />
