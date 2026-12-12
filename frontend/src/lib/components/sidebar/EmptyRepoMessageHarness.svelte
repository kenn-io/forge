<script lang="ts">
  import { Effect } from "effect";
  import { onDestroy, untrack } from "svelte";
  import { setAppRuntime } from "../../app/runtime-context.js";
  import { makeAppRuntime } from "../../app/runtime.js";
  import IssueList from "./IssueList.svelte";
  import PullList from "./PullList.svelte";

  const { kind }: { kind: "pulls" | "issues" } = $props();

  const runtime = makeAppRuntime();
  setAppRuntime(untrack(() => runtime));
  onDestroy(() => {
    Effect.runFork(runtime.disposeEffect);
  });
</script>

{#if kind === "pulls"}
  <PullList />
{:else}
  <IssueList />
{/if}
