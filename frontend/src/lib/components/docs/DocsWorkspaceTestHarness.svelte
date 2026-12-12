<script lang="ts">
  import { Effect } from "effect";
  import { onDestroy, setContext, untrack } from "svelte";
  import type { DocsAPI } from "../../api/docs/api.js";
  import type { DocsRoute } from "../../api/docs/route.js";
  import type { KataReferenceSearch } from "../../api/kata/integration.js";
  import { makeAppRuntime, type AppRuntime } from "../../app/runtime.js";
  import { setAppRuntime } from "../../app/runtime-context.js";
  import { STORES_KEY } from "../../context.js";
  import type { StoreInstances } from "../../types.js";
  import DocsWorkspace from "./DocsWorkspace.svelte";

  interface Props {
    route: DocsRoute;
    onRouteChange: (route: DocsRoute, options?: { replace?: boolean }) => void;
    api: DocsAPI;
    runtime?: AppRuntime;
  }

  const { route, onRouteChange, api, runtime: suppliedRuntime }: Props = $props();
  const runtimeOwner = untrack(() => {
    if (suppliedRuntime !== undefined) return { runtime: suppliedRuntime };
    const runtime = makeAppRuntime();
    return { runtime, dispose: runtime.disposeEffect };
  });
  const runtime = runtimeOwner.runtime;
  const searchReferences: KataReferenceSearch = async () => [];
  setAppRuntime(untrack(() => runtime));
  setContext(STORES_KEY, { settings: { getConfiguredRepos: () => [] } } as unknown as StoreInstances);
  onDestroy(() => {
    if (runtimeOwner.dispose !== undefined) Effect.runFork(runtimeOwner.dispose);
  });
</script>

<DocsWorkspace {route} {onRouteChange} {api} {searchReferences} />
