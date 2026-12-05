<script lang="ts">
  import { Effect } from "effect";
  import { onDestroy, setContext, untrack } from "svelte";
  import type { RuntimeSession } from "../../api/types.js";
  import { makeAppRuntime } from "../../app/runtime.js";
  import { setAppRuntime } from "../../app/runtime-context.js";
  import { STORES_KEY } from "../../context.js";
  import SessionTerminalPool from "../terminal/SessionTerminalPool.svelte";
  import TerminalSplitTree from "../terminal/TerminalSplitTree.svelte";
  import type { PaneNode } from "../terminal/terminal-layout";

  // A terminal split holding pooled sessions, selecting the one the user
  // works in the way the workspace view does (T3CodeFrameHost.browser.svelte.ts).
  interface Props {
    settings: unknown;
    node: PaneNode;
    sessions: RuntimeSession[];
    initialSelected: string | null;
    onSelect: (sessionKey: string) => void;
  }

  let { settings, node, sessions, initialSelected, onSelect }: Props = $props();
  const runtime = makeAppRuntime();
  setAppRuntime(untrack(() => runtime));
  setContext(STORES_KEY, { settings: untrack(() => settings) });
  onDestroy(() => {
    Effect.runFork(runtime.disposeEffect);
  });

  let selected = $state(untrack(() => initialSelected));
</script>

<div class="split-host">
  <TerminalSplitTree
    workspaceId="ws-1"
    {node}
    {sessions}
    displayLabels={{}}
    activeSessionKey={selected}
    onSelect={(key) => {
      selected = key;
      onSelect(key);
    }}
  />
</div>
<SessionTerminalPool />

<style>
  .split-host {
    position: absolute;
    left: 0;
    top: 0;
    width: 800px;
    height: 400px;
    display: flex;
  }
</style>
