<script lang="ts">
  import type { WorkspaceTab } from "../../app/tab-title.svelte.js";
  import { Effect } from "effect";
  import { flushSync, tick, untrack } from "svelte";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { nextAnimationFrame } from "../../browser/animation-frame.js";
  import type { InlineDockMode } from "../../workspace-inline.js";
  import SessionTerminalPool from "./SessionTerminalPool.svelte";
  import SessionTerminalSlot from "./SessionTerminalSlot.svelte";
  import WorkspaceTerminalView from "./WorkspaceTerminalView.svelte";
  import { getGlobalRepo } from "../../stores/filter.svelte.js";
  import { getRoute } from "../../stores/router.svelte.ts";
  import {
    clearPendingHostFocus,
    consumePendingHostFocus,
    desiredKey,
    desiredSlot,
    getInlineWorkspaceController,
    getSlotElement,
    isHostVisible,
    notifyWorkspaceDeleted,
    registerHostElement,
    registerParkingElement,
    hostedSessionRegistryKey,
    registerSessionPaneSnippet,
    rememberTerminalRouteKey,
    type HostSlot,
  } from "../../stores/workspace-host.svelte.ts";

  interface Props {
    onWorkspaceTabChange?: (workspace: WorkspaceTab | null) => void;
    isSidebarCollapsed?: boolean;
    sidebarWidth?: number;
    onSidebarResize?: (width: number) => void;
    isSidebarToggleEnabled?: boolean;
    onToggleSidebar?: () => void;
  }

  let {
    isSidebarCollapsed = false,
    sidebarWidth = undefined,
    onSidebarResize = undefined,
    isSidebarToggleEnabled = false,
    onToggleSidebar = undefined,
    onWorkspaceTabChange,
  }: Props = $props();
  const appRuntime = getAppRuntime();

  let hostWrapper = $state<HTMLElement | null>(null);
  let parkingNode = $state<HTMLElement | null>(null);
  // Revealed only after the wrapper sits in its destination with non-zero
  // geometry; combined with the store's visibility (dock collapse, parked).
  let attachedVisible = $state(false);

  const slot = $derived(desiredSlot());
  const key = $derived(desiredKey());
  const embedded = $derived(slot !== null && slot !== "tab");
  const visible = $derived(attachedVisible && isHostVisible());

  function inlineDockForSlot(
    current: HostSlot | null,
  ): { getMode(): InlineDockMode; setMode(mode: InlineDockMode): void } | null {
    if (current === null || current === "tab") return null;
    const controller = getInlineWorkspaceController(current);
    return {
      getMode: () => controller.getDockMode(),
      setMode: (mode) => controller.setDockMode(mode),
    };
  }

  // Backs the toolbar's expand/show-details/collapse controls in WTV; only
  // set while this host sits in an inline dock slot (activity/prs/issues),
  // never for the Workspaces tab or the parked (slot === null) case.
  const inlineDock = $derived(inlineDockForSlot(slot));

  // The surface whose pane layout records which of this workspace's sessions the
  // user promoted out of the workspace pane. Same slots as `inlineDock`: the
  // Workspaces tab has no detail panes, and a parked host is claimed by nobody,
  // so no promotion applies to what it renders.
  const paneSurface = $derived(slot === null || slot === "tab" ? undefined : slot);

  // Registered for the lifetime of the host, which the app shell always mounts.
  $effect(() => {
    registerSessionPaneSnippet(sessionPane);
    return () => registerSessionPaneSnippet(null);
  });

  $effect(() => {
    registerHostElement(hostWrapper);
    registerParkingElement(parkingNode);
    return () => {
      registerHostElement(null);
      registerParkingElement(null);
    };
  });

  // Keep the inline-fallback key fresh while /terminal/{id} is the active
  // route. desiredKey() falls back to this value once the route leaves
  // "terminal", so it must already hold the terminal's key by the time that
  // happens — otherwise it briefly resolves to the stale initial empty key
  // during the async gap before a surface's own claim effect resolves,
  // which drops workspaceId to "" and tears down the live terminal for a
  // moment (a spurious reconnect on the very first inline claim of a
  // workspace already open in the tab).
  $effect(() => {
    const route = getRoute();
    if (route.page === "terminal") {
      rememberTerminalRouteKey({ workspaceId: route.workspaceId, hostKey: route.hostKey });
    }
  });

  // Placement: hide first, park, attach to the destination, then reveal once
  // geometry is non-zero (terminal panes resize themselves on activation).
  $effect(() => {
    const destination = slot === null ? parkingNode : getSlotElement(slot);
    const wrapper = hostWrapper;
    const parking = parkingNode;
    if (!wrapper || !parking) return;
    attachedVisible = false;
    parking.appendChild(wrapper);
    if (!destination || destination === parking) {
      // Parking: a focus request queued before this park (e.g. a dock
      // collapsed again before its expand ever revealed) must not fire on
      // some later, unrelated reveal.
      clearPendingHostFocus();
      return;
    }
    const execution = untrack(() =>
      appRuntime.runCommand(
        Effect.gen(function* () {
          yield* Effect.promise(() => tick());
          destination.appendChild(wrapper);
          while (wrapper.getBoundingClientRect().height <= 0) {
            yield* nextAnimationFrame;
          }
          const shouldFocus = consumePendingHostFocus();
          // flushSync (safe here: this callback runs outside any active
          // Svelte effect) forces the `inert` attribute removal to land in
          // the DOM before focus() is attempted — a real browser silently
          // ignores focus() on a still-inert element, and the plain
          // assignment below only schedules that DOM update for the next
          // microtask.
          flushSync(() => {
            attachedVisible = true;
          });
          if (shouldFocus) wrapper.focus();
        }),
        {
          operation: "attach hosted workspace terminal",
          safeContext: {},
          onFailure: () => {},
        },
      ),
    );
    return execution.interrupt;
  });
</script>

<div class="workspace-host-parking" bind:this={parkingNode} aria-hidden="true"></div>

<!-- A SIBLING of the wrapper below, never a child. The wrapper is what gets
     parked when the workspace pane closes or the host moves, and a session
     promoted to its own detail pane has to outlive that: as a child, every
     promoted terminal would be dragged into the parking node along with its
     container and go blank. -->
<SessionTerminalPool />

<div class="workspace-host-wrapper" bind:this={hostWrapper} inert={!visible} tabindex="-1">
  <!-- hideWorkspaceList and hideRightSidebar also cover the parked case
       (slot === null), not only embedded: both unmount their subtree
       rather than merely hiding it, so a parked host (sitting in the
       display:none parking node, possibly for the rest of the session)
       doesn't keep WorkspaceListSidebar's 5s poll, fleet-status poll, and
       EventSource — or the right sidebar's diff panel and its listeners —
       running forever on every unrelated page. Sidebar open state and
       width persist in the store/localStorage, so re-revealing restores
       them. The terminal main subtree this wrapper hosts is unaffected by
       those toggles, so the workspace's own sockets stay warm. -->
  <WorkspaceTerminalView
    {onWorkspaceTabChange}
    workspaceId={key.workspaceId}
    workspaceHostKey={key.hostKey}
    selectedRepos={getGlobalRepo()}
    hideWorkspaceList={embedded || slot === null}
    hideRightSidebar={embedded || slot === null}
    hostVisible={visible}
    onWorkspaceDeleted={notifyWorkspaceDeleted}
    isSidebarCollapsed={embedded ? false : isSidebarCollapsed}
    sidebarWidth={embedded ? undefined : sidebarWidth}
    onSidebarResize={embedded ? undefined : onSidebarResize}
    isSidebarToggleEnabled={embedded ? false : isSidebarToggleEnabled}
    onToggleSidebar={embedded ? undefined : onToggleSidebar}
    {inlineDock}
    {paneSurface}
  />
</div>

<!-- The pane body a detail surface renders for a promoted session. It lives here,
     not in the view: the views cannot reach the session registry, and this is the
     component that already owns the terminal side. The slot owns both halves of
     registration, so a superseded pane cannot hide the live one. -->
{#snippet sessionPane({ paneKey, visible }: { paneKey: string; visible: boolean })}
  {@const registryKey = hostedSessionRegistryKey(paneKey)}
  {#if registryKey !== null}
    <SessionTerminalSlot hostKey={registryKey} {visible} />
  {/if}
{/snippet}

<style>
  .workspace-host-parking {
    display: none;
  }
  .workspace-host-wrapper {
    display: flex;
    flex-direction: column;
    width: 100%;
    height: 100%;
    min-height: 0;
    outline: none;
  }
</style>
