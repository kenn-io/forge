<script lang="ts">
  import { Effect } from "effect";
  import { onDestroy, setContext, untrack, type ComponentProps } from "svelte";
  import type { GeneratedClient } from "../../api/generated-api.js";
  import { makeAppRuntime } from "../../app/runtime.js";
  import { setAppRuntime } from "../../app/runtime-context.js";
  import { STORES_KEY } from "../../context.js";
  import { createPinnedQueryFiltersStore } from "../../stores/pinned-query-filters.svelte.js";
  import { createSettingsStore } from "../../stores/settings.svelte.js";
  import PinnedFilterStrip from "./PinnedFilterStrip.svelte";

  type Props = {
    client: GeneratedClient;
    settings?: ReturnType<typeof createSettingsStore>;
    pinnedFilters?: ReturnType<typeof createPinnedQueryFiltersStore>;
  } & ComponentProps<typeof PinnedFilterStrip>;

  let { client, settings, pinnedFilters, ...props }: Props = $props();

  const runtime = makeAppRuntime(untrack(() => client));
  setAppRuntime(runtime);
  setContext(STORES_KEY, {
    settings: untrack(() => settings) ?? createSettingsStore(),
    pinnedFilters: untrack(() => pinnedFilters) ?? createPinnedQueryFiltersStore(),
  });
  onDestroy(() => {
    Effect.runFork(runtime.disposeEffect);
  });
</script>

<PinnedFilterStrip {...props} />
