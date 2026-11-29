<script lang="ts">
  import { untrack, type ComponentProps } from "svelte";
  import type { AppRuntime } from "../../app/runtime.js";
  import { setAppRuntime } from "../../app/runtime-context.js";
  import XtermTerminalPane from "./XtermTerminalPane.svelte";
  import type { TerminalKey } from "./terminal-key.js";

  type Props = ComponentProps<typeof XtermTerminalPane> & { runtime: AppRuntime };

  const { runtime, ...props }: Props = $props();
  setAppRuntime(untrack(() => runtime));
  let pane = $state<XtermTerminalPane | null>(null);

  export function focus(opts?: { soft?: boolean }): boolean {
    if (!pane) return false;
    pane.focus(opts);
    return true;
  }

  export function sendKey(key: TerminalKey): boolean {
    return pane?.sendKey(key) ?? false;
  }

  export function appearanceOptions() {
    return pane?.appearanceOptions() ?? null;
  }
</script>

<XtermTerminalPane bind:this={pane} {...props} />
