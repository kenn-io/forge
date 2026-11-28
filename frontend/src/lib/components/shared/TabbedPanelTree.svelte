<script lang="ts">
  import { tablistKeyTarget } from "./tablist-keyboard.js";
  import { overlayScrollbars, SplitResizeHandle, StatusDot, type SplitResizeEvent } from "@kenn-io/kit-ui";
  import { Effect } from "effect";
  import { onDestroy, untrack, type Snippet } from "svelte";
  import type { AppExecution } from "../../app/runtime.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { nextAnimationFrame } from "../../browser/animation-frame.js";
  import { observeResize } from "../../browser/observers.js";
  import {
    beginTerminalGeometryIntent,
    extendTerminalGeometryIntent,
  } from "../terminal/terminalGeometryIntent.js";
  import Self from "./TabbedPanelTree.svelte";
  import {
    assertNamespacedDragScope,
    clearActiveTabbedPanelDrag,
    onTabbedPanelDragEnd,
    readTabbedPanelTabDrag,
    startTabbedPanelTabDrag,
  } from "./tabbed-panel-drag.js";
  import type {
    TabbedPanelDescriptor,
    TabbedPanelDirection,
    TabbedPanelLeaf,
    TabbedPanelNode,
    TabbedPanelSplitEdge,
  } from "./tabbed-panel-layout.js";
  import {
    clampTabbedPanelRatio,
    collectTabbedPanelLeafIDs,
    tabbedPanelNodeHasTabs,
    tabbedPanelSplitEdgeFromPoint,
    tabbedPanelSplitPlacementForEdge,
  } from "./tabbed-panel-layout.js";

  interface Props {
    dragScope: string;
    /**
     * Undefined only transiently, and only for the recursive children below: they
     * read `node.first`/`node.second` off their parent, so an ancestor that stops
     * being a split hands them nothing for the rest of that flush while they are
     * still mounted. See the guards on every read.
     */
    node: TabbedPanelNode | undefined;
    tabs: TabbedPanelDescriptor[];
    activeTabKey: string;
    /** Whether this tree owns input within a larger, nested pane surface. */
    inputActive?: boolean;
    renderTab: Snippet<[string, boolean]>;
    tabIcon?: Snippet<[TabbedPanelDescriptor]> | undefined;
    tabActions?: Snippet<[TabbedPanelDescriptor]> | undefined;
    /**
     * Rendered once per leaf, right-aligned in its tab strip. Receives the leaf
     * so callers can act on its id (split, maximize) rather than on a tab.
     */
    leafActions?: Snippet<[TabbedPanelLeaf]> | undefined;
    /**
     * Tabs that draw their own tab strip inside the pane body.
     *
     * A leaf holding one of these and nothing else renders no strip of its own: the
     * pane below already has one, and two rows stacked to name the same thing is
     * chrome. Its leaf actions float at the top-right of the body instead, which is
     * where the pane's own strip ends, so the two read as one bar. A second tab
     * landing in the leaf brings the strip back - there are two things to name then.
     */
    soloChromeTabKeys?: readonly string[];
    /** Leaf rendered at full size; every other subtree is hidden but stays mounted. */
    zoomedLeafID?: string | null;
    /**
     * Set only by this component's own recursive calls. A leaf's active tab is
     * still invisible when an ancestor's other branch holds the zoom, so
     * visibility has to descend rather than be recomputed per leaf.
     */
    ancestorHidden?: boolean;
    scrollPanels?: boolean;
    disabled?: boolean;
    tablistLabel?: string;
    leafLabel?: string;
    resizeLabel?: string;
    dropTargetsLabel?: string;
    onSelectTab?: ((tabKey: string) => void) | undefined;
    /**
     * Focus landed inside a pane body. Surfaces that bind a pane to the URL use
     * this to follow the user between two simultaneously visible panes, where
     * there is no tab to click.
     */
    onFocusPane?: ((tabKey: string, leafID: string) => void) | undefined;
    onMoveTabBefore?: ((sourceTabKey: string, targetTabKey: string) => void) | undefined;
    onAppendTabToLeaf?: ((sourceTabKey: string, leafID: string) => void) | undefined;
    onSplitTab?:
      | ((
          sourceTabKey: string,
          leafID: string,
          direction: TabbedPanelDirection,
          placement: "before" | "after",
        ) => void)
      | undefined;
    onTabDoubleClick?: ((tabKey: string) => void) | undefined;
    onRatioChange?: ((splitID: string, ratio: number) => void) | undefined;
    onStartTabDrag?: ((event: DragEvent, tab: TabbedPanelDescriptor) => void) | undefined;
    onReadDraggedTab?: ((event: DragEvent) => string | null) | undefined;
    onClearDrag?: (() => void) | undefined;
  }

  const {
    dragScope,
    node,
    tabs,
    activeTabKey,
    inputActive = true,
    renderTab,
    tabIcon = undefined,
    tabActions = undefined,
    leafActions = undefined,
    soloChromeTabKeys = [],
    zoomedLeafID = null,
    ancestorHidden = false,
    scrollPanels = false,
    disabled = false,
    tablistLabel = "Panel group tabs",
    leafLabel = "Panel group",
    resizeLabel = "Resize panel split",
    dropTargetsLabel = "Panel group drop targets",
    onSelectTab,
    onFocusPane = undefined,
    onMoveTabBefore,
    onAppendTabToLeaf,
    onSplitTab,
    onTabDoubleClick,
    onRatioChange,
    onStartTabDrag = undefined,
    onReadDraggedTab = undefined,
    onClearDrag = undefined,
  }: Props = $props();
  const runtime = getAppRuntime();
  let dragGhostExecution: AppExecution<void, never> | null = null;

  onDestroy(() => {
    dragGhostExecution?.interrupt();
  });

  const MIN_RATIO = 0.12;
  const MAX_RATIO = 0.88;

  let soloActionsWidth = $state(0);
  let splitEl = $state<HTMLDivElement | null>(null);
  let splitSize = $state(0);
  let resizeStartRatio = 0.5;
  let resizeStartSize = 0;
  let resizeIntentStarted = false;
  let dropTargetsVisible = $state(false);
  let activeSplitEdge = $state<TabbedPanelSplitEdge | null>(null);
  let draggedTabKey = $state<string | null>(null);
  let draggedTabWidth = $state(112);
  let tabSortPreview = $state<{
    targetTabKey: string;
    placement: "before" | "after";
  } | null>(null);

  // Checked here rather than trusted at each call site: this primitive is what
  // makes two scopes exchange tabs, so it is the only place that can guarantee a
  // caller cannot hand it an un-namespaced one.
  $effect(() => {
    assertNamespacedDragScope(dragScope);
  });

  function tabForKey(tabKey: string): TabbedPanelDescriptor | null {
    return tabs.find((tab) => tab.key === tabKey) ?? null;
  }

  function startTabDrag(event: DragEvent, tab: TabbedPanelDescriptor): void {
    if (disabled) return;
    if (!tabDragEnabled()) return;
    if (onStartTabDrag) {
      onStartTabDrag(event, tab);
    } else {
      startTabbedPanelTabDrag(event, { scope: dragScope, tabKey: tab.key }, "Kenn Forge panel tab");
    }
    draggedTabKey = tab.key;
    const sourceEl =
      event.currentTarget instanceof HTMLElement
        ? (event.currentTarget.closest(".tabbed-panel-tab") ?? event.currentTarget)
        : null;
    draggedTabWidth = sourceEl ? Math.round(sourceEl.getBoundingClientRect().width) : 112;
    setTabDragImage(event, tab, draggedTabWidth);
  }

  function readDraggedTab(event: DragEvent): string | null {
    if (disabled) return null;
    return onReadDraggedTab ? onReadDraggedTab(event) : readTabbedPanelTabDrag(event, dragScope);
  }

  function splitEdgeFromEvent(event: DragEvent): TabbedPanelSplitEdge | null {
    const target = event.currentTarget;
    if (!(target instanceof HTMLElement)) return null;
    const rect = target.getBoundingClientRect();
    return tabbedPanelSplitEdgeFromPoint(rect, event.clientX, event.clientY);
  }

  function tabSortPlacementFromEvent(event: DragEvent): "before" | "after" {
    const target = event.currentTarget;
    if (!(target instanceof HTMLElement)) return "before";
    const rect = target.getBoundingClientRect();
    return event.clientX < rect.left + rect.width / 2 ? "before" : "after";
  }

  function handleTabDragOver(event: DragEvent, targetTabKey: string): void {
    if (disabled) return;
    if (!canSortTabs()) return;
    const sourceTabKey = readDraggedTab(event);
    if (sourceTabKey === null) return;
    adoptDraggedTab(sourceTabKey);
    event.preventDefault();
    event.stopPropagation();
    if (event.dataTransfer) {
      event.dataTransfer.dropEffect = "move";
    }
    if (sourceTabKey === targetTabKey) {
      tabSortPreview = null;
      return;
    }
    tabSortPreview = {
      targetTabKey,
      placement: tabSortPlacementFromEvent(event),
    };
  }

  function handleTabStripDragOver(event: DragEvent): void {
    if (disabled) return;
    const sourceTabKey = readDraggedTab(event);
    if (sourceTabKey === null) return;
    const target = event.target;
    const overTab = target instanceof HTMLElement && target.closest(".tabbed-panel-tab");
    if (overTab && !canSortTabs()) return;
    if (!overTab && !onAppendTabToLeaf) return;
    adoptDraggedTab(sourceTabKey);
    event.preventDefault();
    if (event.dataTransfer) {
      event.dataTransfer.dropEffect = "move";
    }
    if (overTab) {
      return;
    }
    const tablist = event.currentTarget;
    tabSortPreview =
      canSortTabs() && tablist instanceof HTMLElement
        ? sortPreviewFromPoint(tablist, sourceTabKey, event.clientX)
        : null;
  }

  function handleSplitDragOver(event: DragEvent): void {
    if (disabled) return;
    const sourceTabKey = readDraggedTab(event);
    if (sourceTabKey === null) return;
    const edge = splitEdgeFromEvent(event);
    if ((edge === null && !onAppendTabToLeaf) || (edge !== null && !onSplitTab)) {
      return;
    }
    event.preventDefault();
    if (event.dataTransfer) {
      event.dataTransfer.dropEffect = "move";
    }
    dropTargetsVisible = true;
    activeSplitEdge = onSplitTab ? edge : null;
  }

  function hideDropTargets(): void {
    dropTargetsVisible = false;
    activeSplitEdge = null;
  }

  function clearTabSortPreview(): void {
    tabSortPreview = null;
  }

  function adoptDraggedTab(sourceTabKey: string): void {
    if (draggedTabKey !== sourceTabKey) {
      draggedTabKey = sourceTabKey;
    }
  }

  function clearExternalTabDragState(): void {
    if (draggedTabKey !== null && node?.type === "leaf" && !node.tabs.includes(draggedTabKey)) {
      clearTabDragState();
      return;
    }
    clearTabSortPreview();
  }

  function clearTabDragState(): void {
    draggedTabKey = null;
    draggedTabWidth = 112;
    clearTabSortPreview();
  }

  // Every strip drops its drag state when the drag ends, not only the one whose
  // dragged tab element survived to receive `dragend`. A drop that moves a tab into
  // another leaf destroys that element first, and the strip it left behind kept
  // rendering the gap and the dragging styling - a shadow of a tab that now lives
  // somewhere else.
  //
  // The body overlay hides here too, not only in the instance that took the drop.
  // Trees nest (the workflow tree lives inside a detail pane's leaf) and a dragover
  // bubbles through both, so both paint a split preview for the same drag - but the
  // drop is consumed by the inner one, whose finish clears the shared payload, and
  // the outer instance's own drop handler then reads null and leaves its preview
  // painted over a drag that is already over.
  $effect(() =>
    onTabbedPanelDragEnd(() =>
      untrack(() => {
        hideDropTargets();
        clearTabDragState();
      }),
    ),
  );

  function finishTabDrag(): void {
    hideDropTargets();
    clearTabDragState();
    if (onClearDrag) {
      onClearDrag();
    } else {
      clearActiveTabbedPanelDrag();
    }
  }

  function handleDragLeave(event: DragEvent): void {
    const current = event.currentTarget;
    const next = event.relatedTarget;
    if (current instanceof HTMLElement && next instanceof Node && current.contains(next)) {
      return;
    }
    hideDropTargets();
  }

  function handleTabStripDragLeave(event: DragEvent): void {
    const current = event.currentTarget;
    const next = event.relatedTarget;
    if (current instanceof HTMLElement && next instanceof Node && current.contains(next)) {
      return;
    }
    clearExternalTabDragState();
  }

  // One tab stop per strip: arrows move focus and selection between the tabs
  // this leaf renders, so Tab from the active tab continues into the panel.
  function handleTabKeydown(event: KeyboardEvent, leafTabs: string[], tabKey: string): void {
    const keys = leafTabs.filter((key) => tabForKey(key) !== undefined);
    const target = tablistKeyTarget(event.key, keys.indexOf(tabKey), keys.length);
    if (target === null) return;
    event.preventDefault();
    const nextKey = keys[target];
    if (nextKey === undefined || nextKey === tabKey) return;
    onSelectTab?.(nextKey);
    const strip = (event.currentTarget as HTMLElement).closest<HTMLElement>("[role='tablist']");
    for (const tabEl of strip?.querySelectorAll<HTMLElement>("[data-tabbed-panel-tab-key]") ?? []) {
      if (tabEl.dataset.tabbedPanelTabKey === nextKey) {
        tabEl.querySelector<HTMLElement>("[role='tab']")?.focus();
        return;
      }
    }
  }

  function sortPreviewFromPoint(
    tablist: HTMLElement,
    sourceTabKey: string,
    clientX: number,
  ): {
    targetTabKey: string;
    placement: "before" | "after";
  } | null {
    if (node?.type !== "leaf") return null;
    let lastTargetKey: string | null = null;
    const tabEls = Array.from(tablist.querySelectorAll<HTMLElement>("[data-tabbed-panel-tab-key]"));
    for (const tabEl of tabEls) {
      const tabKey = tabEl.dataset.tabbedPanelTabKey;
      if (!tabKey || !node.tabs.includes(tabKey) || tabKey === sourceTabKey) {
        continue;
      }
      const rect = tabEl.getBoundingClientRect();
      if (clientX < rect.left + rect.width / 2) {
        return { targetTabKey: tabKey, placement: "before" };
      }
      lastTargetKey = tabKey;
    }
    return lastTargetKey ? { targetTabKey: lastTargetKey, placement: "after" } : null;
  }

  function moveTabToSortPlacement(
    sourceTabKey: string,
    targetTabKey: string,
    placement: "before" | "after",
  ): void {
    if (!canSortTabs()) return;
    if (sourceTabKey === targetTabKey) return;
    if (node?.type !== "leaf") return;
    if (placement === "before") {
      onMoveTabBefore?.(sourceTabKey, targetTabKey);
      return;
    }
    const targetIndex = node.tabs.indexOf(targetTabKey);
    if (targetIndex < 0) return;
    const nextTabKey = node.tabs[targetIndex + 1];
    if (!nextTabKey) {
      onAppendTabToLeaf?.(sourceTabKey, node.id);
      return;
    }
    if (nextTabKey === sourceTabKey) return;
    onMoveTabBefore?.(sourceTabKey, nextTabKey);
  }

  function dropOnTab(event: DragEvent, targetTabKey: string): void {
    if (disabled) return;
    if (!canSortTabs()) return;
    const sourceTabKey = readDraggedTab(event);
    if (sourceTabKey === null || sourceTabKey === targetTabKey) return;
    event.preventDefault();
    event.stopPropagation();
    const placement =
      tabSortPreview?.targetTabKey === targetTabKey
        ? tabSortPreview.placement
        : tabSortPlacementFromEvent(event);
    moveTabToSortPlacement(sourceTabKey, targetTabKey, placement);
    finishTabDrag();
  }

  function dropIntoLeaf(event: DragEvent, leafID: string): void {
    if (disabled) return;
    const sourceTabKey = readDraggedTab(event);
    if (sourceTabKey === null) return;
    if (tabSortPreview && canSortTabs()) {
      event.preventDefault();
      moveTabToSortPlacement(sourceTabKey, tabSortPreview.targetTabKey, tabSortPreview.placement);
    } else {
      if (!onAppendTabToLeaf) return;
      event.preventDefault();
      onAppendTabToLeaf?.(sourceTabKey, leafID);
    }
    finishTabDrag();
  }

  function dropSplit(event: DragEvent, leafID: string): void {
    if (disabled) return;
    const sourceTabKey = readDraggedTab(event);
    const edge = splitEdgeFromEvent(event);
    if (sourceTabKey === null) return;
    if ((edge === null && !onAppendTabToLeaf) || (edge !== null && !onSplitTab)) {
      finishTabDrag();
      return;
    }
    event.preventDefault();
    if (edge === null) {
      onAppendTabToLeaf?.(sourceTabKey, leafID);
      finishTabDrag();
      return;
    }
    const { direction, placement } = tabbedPanelSplitPlacementForEdge(edge);
    onSplitTab?.(sourceTabKey, leafID, direction, placement);
    finishTabDrag();
  }

  function setTabDragImage(event: DragEvent, tab: TabbedPanelDescriptor, width: number): void {
    if (!event.dataTransfer) return;
    const ghost = document.createElement("div");
    ghost.textContent = tab.label;
    const ghostWidth = Math.max(90, Math.min(220, width));
    Object.assign(ghost.style, {
      position: "fixed",
      top: "-1000px",
      left: "-1000px",
      zIndex: "9999",
      width: `${ghostWidth}px`,
      height: "30px",
      display: "flex",
      alignItems: "center",
      padding: "0 10px",
      border:
        "var(--chrome-border-width) solid color-mix(in srgb, var(--accent-blue) 72%, transparent)",
      borderRadius: "4px",
      background: "var(--bg-surface)",
      color: "var(--text-primary)",
      boxShadow: "0 12px 32px rgb(0 0 0 / 38%)",
      fontFamily: "inherit",
      fontSize: "var(--font-size-sm)",
      fontWeight: "650",
      pointerEvents: "none",
    });
    document.body.appendChild(ghost);
    event.dataTransfer.setDragImage(ghost, ghostWidth / 2, 15);
    dragGhostExecution?.interrupt();
    dragGhostExecution = runtime.runCommand(
      nextAnimationFrame.pipe(
        Effect.ensuring(Effect.sync(() => ghost.remove())),
        Effect.asVoid,
      ),
      {
        operation: "release tab drag preview",
        safeContext: { tabKey: tab.key },
        onFailure: () => {},
      },
    );
  }

  function showTabPlaceholder(targetTabKey: string, placement: "before" | "after"): boolean {
    return (
      draggedTabKey !== null &&
      draggedTabKey !== targetTabKey &&
      tabSortPreview?.targetTabKey === targetTabKey &&
      tabSortPreview.placement === placement
    );
  }

  function tabPlaceholderStyle(): string {
    const width = Math.max(72, Math.min(240, draggedTabWidth));
    return `--dragged-tab-width: ${width}px;`;
  }

  // A focused tab button reports its own tab: after an arrow-key switch the
  // selection has already moved there, and the report must not lag one tab
  // behind the strip's next render. Everything else in the leaf reports the
  // active tab. Inactive panels are visibility-hidden and cannot take focus,
  // so panel focus always means the active one; and a strip tool such as a
  // tab's "Hide" button reached by Tab must not activate the pane it belongs
  // to. Only this leaf's own strip counts, not a nested tree's.
  function handleLeafFocusIn(event: FocusEvent, leaf: TabbedPanelLeaf): void {
    const target = event.target;
    const tabEl = target instanceof Element
      ? target.closest<HTMLElement>("[role='tab']")?.closest<HTMLElement>("[data-tabbed-panel-tab-key]") ?? null
      : null;
    const ownTabKey = tabEl?.closest(".tabbed-panel-leaf") === event.currentTarget ? tabEl.dataset.tabbedPanelTabKey : undefined;
    onFocusPane?.(ownTabKey ?? leaf.activeTabKey, leaf.id);
  }

  function measureSplit(): number {
    // Reached from a ResizeObserver batch, which can be delivered after the
    // parent stopped being a split.
    if (node?.type !== "split" || !splitEl) return 0;
    const rect = splitEl.getBoundingClientRect();
    return node.direction === "horizontal" ? rect.width : rect.height;
  }

  $effect(() => {
    if (node?.type !== "split" || !splitEl) return;
    const splitTarget = splitEl;
    splitSize = measureSplit();
    if (typeof ResizeObserver === "undefined") return;
    const execution = untrack(() =>
      runtime.runCommand(
        Effect.scoped(
          observeResize(splitTarget, () => {
            splitSize = measureSplit();
          }).pipe(Effect.andThen(Effect.never)),
        ),
        { operation: "observe tabbed panel split", safeContext: { dragScope }, onFailure: () => {} },
      ),
    );
    return execution.interrupt;
  });

  function startResize(): void {
    if (node?.type !== "split") return;
    resizeIntentStarted = false;
    resizeStartRatio = node.ratio;
    splitSize = measureSplit();
    resizeStartSize = splitSize;
  }

  function handleResize(event: SplitResizeEvent): void {
    if (node?.type !== "split") return;
    const ratio = resizeStartRatio + event.delta / Math.max(1, resizeStartSize);
    const nextRatio = clampTabbedPanelRatio(ratio);
    if (nextRatio !== node.ratio) {
      if (resizeIntentStarted) {
        extendTerminalGeometryIntent();
      } else {
        beginTerminalGeometryIntent();
        resizeIntentStarted = true;
      }
    }
    onRatioChange?.(node.id, nextRatio);
  }

  function tabDragEnabled(): boolean {
    return !disabled && Boolean(onStartTabDrag || onMoveTabBefore || onAppendTabToLeaf || onSplitTab);
  }

  /**
   * Which branch of this split contains the zoomed leaf, if either.
   */
  const zoomSide = $derived.by<"first" | "second" | null>(() => {
    if (node?.type !== "split" || zoomedLeafID === null) return null;
    if (collectTabbedPanelLeafIDs(node.first).includes(zoomedLeafID)) return "first";
    if (collectTabbedPanelLeafIDs(node.second).includes(zoomedLeafID)) return "second";
    return null;
  });

  /**
   * Which branch of this split fills it, if either: the only one with any tab
   * left, else the zoomed one.
   *
   * Drives three things at once: that branch grows to fill, the other is
   * hidden, and the divider between them is dropped. Leaving the divider
   * rendered would put a draggable handle on top of a supposedly full-size pane,
   * silently changing ratios the user cannot see. A branch emptied by
   * availability stays in the tree, hidden, so its sibling keeps its place and
   * its panes are not remounted.
   */
  const fillSide = $derived.by<"first" | "second" | null>(() => {
    if (node?.type !== "split") return null;
    if (!tabbedPanelNodeHasTabs(node.first)) return "second";
    if (!tabbedPanelNodeHasTabs(node.second)) return "first";
    return zoomSide;
  });

  function paneVisible(tabKey: string): boolean {
    return !ancestorHidden && node?.type === "leaf" && node.activeTabKey === tabKey;
  }

  function canSortTabs(): boolean {
    return !disabled && Boolean(onMoveTabBefore);
  }
</script>

{#if node === undefined}
  <!-- A branch removed mid-flush: its children are still mounted for the rest of
       the tick, with nothing left to render. -->
{:else if node.type === "leaf" && node.tabs.length === 0}
  <!-- Every pane in this leaf is unavailable. The split above keeps its place
       hidden so the sibling does not move; there is nothing to draw here. -->
{:else if node.type === "leaf"}
  {@const soloChrome = node.tabs.length === 1 && soloChromeTabKeys.includes(node.tabs[0]!)}
  <section
    class={[
      "tabbed-panel-leaf",
      {
        "solo-chrome": soloChrome,
        "input-active": inputActive && node.activeTabKey === activeTabKey,
      },
    ]}
    aria-label={leafLabel}
    style:--tabbed-panel-solo-actions-width={soloChrome ? `${soloActionsWidth + 6}px` : undefined}
    onfocusin={onFocusPane ? (event) => handleLeafFocusIn(event, node) : undefined}
  >
    {#if !soloChrome}
    <!-- kit-ui-check-ignore: panel tabs reorder and move between split leaves by drag and drop, which Tabs cannot -->
    <div role="tablist"
      class={["tabbed-panel-tabs", { "drag-sorting": draggedTabKey !== null }]}
      tabindex="-1"
      aria-label={tablistLabel}
      {@attach overlayScrollbars({ axis: "x", visibility: "never" })}
      ondragover={handleTabStripDragOver}
      ondragleave={handleTabStripDragLeave}
      ondrop={(event) => dropIntoLeaf(event, node.id)}
    >
      {#each node.tabs as tabKey (tabKey)}
        {@const tab = tabForKey(tabKey)}
        {#if tab}
          {#if showTabPlaceholder(tab.key, "before")}
            <div
              class="tab-drop-placeholder tabbed-panel-tab-drop-placeholder before"
              style={tabPlaceholderStyle()}
              data-testid="tabbed-panel-tab-drop-placeholder"
              aria-hidden="true"
            ></div>
          {/if}
          <!-- aria-selected below reads this leaf's own activeTabKey, not the
               tree-wide one: a split renders one tablist per leaf, so a single
               shared value leaves every other tablist reporting nothing
               selected — and under a zoom can leave the only visible tablist
               with no selected tab while the selected one sits hidden. -->
          <div
            class={[
              "tabbed-panel-tab",
              {
                active: node.activeTabKey === tab.key,
                dragging: draggedTabKey === tab.key,
                "sort-target":
                  tabSortPreview?.targetTabKey === tab.key && draggedTabKey !== tab.key,
              },
            ]}
            role="presentation"
            data-tabbed-panel-tab-key={tab.key}
            ondragover={(event) => handleTabDragOver(event, tab.key)}
            ondrop={(event) => dropOnTab(event, tab.key)}
          >
            <button
              class="tabbed-panel-tab-button"
              draggable={tabDragEnabled()}
              disabled={disabled}
              ondragstart={(event) => startTabDrag(event, tab)}
              ondragend={finishTabDrag}
              ondblclick={() => onTabDoubleClick?.(tab.key)}
              aria-selected={node.activeTabKey === tab.key}
              aria-label={tab.status ? `${tab.label}, ${tab.status.label}` : tab.label}
              role="tab"
              tabindex={node.activeTabKey === tab.key ? 0 : -1}
              onclick={() => onSelectTab?.(tab.key)}
              onkeydown={(event) => handleTabKeydown(event, node.tabs, tab.key)}
            >
              {#if tabIcon}
                <span class="tabbed-panel-tab-icon" aria-hidden="true">
                  {@render tabIcon(tab)}
                </span>
              {/if}
              <span class="tabbed-panel-tab-label">{tab.label}</span>
              {#if tab.status}
                <StatusDot
                  animated
                  status={tab.status.value}
                  label={tab.status.label}
                  size={6}
                />
              {/if}
            </button>
            {#if tabActions}
              {@render tabActions(tab)}
            {/if}
          </div>
          {#if showTabPlaceholder(tab.key, "after")}
            <div
              class="tab-drop-placeholder tabbed-panel-tab-drop-placeholder after"
              style={tabPlaceholderStyle()}
              data-testid="tabbed-panel-tab-drop-placeholder"
              aria-hidden="true"
            ></div>
          {/if}
        {/if}
      {/each}
      {#if leafActions}
        <div class="tabbed-panel-leaf-actions" data-testid="tabbed-panel-leaf-actions">
          {@render leafActions(node)}
        </div>
      {/if}
    </div>
    {/if}
    <div
      class={["tabbed-panel-body", { "show-drop-targets": dropTargetsVisible }]}
      role="group"
      aria-label={dropTargetsLabel}
      ondragover={handleSplitDragOver}
      ondragleave={handleDragLeave}
      ondrop={(event) => dropSplit(event, node.id)}
    >
      {#each node.tabs as tabKey (tabKey)}
        <div
          class={[
            "tabbed-panel-tab-panel",
            {
              active: node.activeTabKey === tabKey,
              scrollable: scrollPanels,
            },
          ]}
          data-pane-key={tabKey}
          role="presentation"
          {@attach scrollPanels ? overlayScrollbars({ axis: "y" }) : undefined}
        >
          {@render renderTab(tabKey, paneVisible(tabKey))}
        </div>
      {/each}
      <div
        class={[
          "tabbed-panel-split-preview",
          activeSplitEdge,
          { active: dropTargetsVisible && activeSplitEdge !== null },
        ]}
        aria-hidden="true"
      ></div>
    </div>
    {#if soloChrome}
      {@const soloTab = tabForKey(node.tabs[0]!)}
      {#if soloTab}
        <!-- The strip's remaining actions with the strip taken away: they float at
             the top right of the body, which is where the pane's own strip ends, so
             the two read as one bar. -->
        <div class="tabbed-panel-solo-actions" data-testid="tabbed-panel-solo-actions" bind:clientWidth={soloActionsWidth}>
          {@render tabActions?.(soloTab)}
          {@render leafActions?.(node)}
        </div>
    {/if}
    {/if}
  </section>
{:else}
  <div
    bind:this={splitEl}
    class={["tabbed-panel-split", node.direction]}
    style={`--first-ratio: ${node.ratio}; --second-ratio: ${1 - node.ratio};`}
  >
    <div
      class={[
        "tabbed-panel-split-child",
        "first",
        { fills: fillSide === "first", zoomed: zoomSide === "first" },
      ]}
      hidden={fillSide === "second"}
      inert={fillSide === "second"}
    >
      <Self
        {dragScope}
        node={node.first}
        {tabs}
        {activeTabKey}
        {inputActive}
        {renderTab}
        {tabIcon}
        {tabActions}
        {leafActions}
        {soloChromeTabKeys}
        {zoomedLeafID}
        ancestorHidden={ancestorHidden || fillSide === "second"}
        {scrollPanels}
        {disabled}
        {tablistLabel}
        {leafLabel}
        {resizeLabel}
        {dropTargetsLabel}
        {onSelectTab}
        {onFocusPane}
        {onMoveTabBefore}
        {onAppendTabToLeaf}
        {onSplitTab}
        {onTabDoubleClick}
        {onRatioChange}
        {onStartTabDrag}
        {onReadDraggedTab}
        {onClearDrag}
      />
    </div>
    {#if fillSide === null}
      <SplitResizeHandle
        ariaLabel={resizeLabel}
        orientation={node.direction}
        ariaValueMin={Math.round(MIN_RATIO * splitSize)}
        ariaValueMax={Math.round(MAX_RATIO * splitSize)}
        ariaValueNow={Math.round(node.ratio * splitSize)}
        {disabled}
        onResizeStart={startResize}
        onResize={handleResize}
      />
    {/if}
    <div
      class={[
        "tabbed-panel-split-child",
        "second",
        { fills: fillSide === "second", zoomed: zoomSide === "second" },
      ]}
      hidden={fillSide === "first"}
      inert={fillSide === "first"}
    >
      <Self
        {dragScope}
        node={node.second}
        {tabs}
        {activeTabKey}
        {inputActive}
        {renderTab}
        {tabIcon}
        {tabActions}
        {leafActions}
        {soloChromeTabKeys}
        {zoomedLeafID}
        ancestorHidden={ancestorHidden || fillSide === "first"}
        {scrollPanels}
        {disabled}
        {tablistLabel}
        {leafLabel}
        {resizeLabel}
        {dropTargetsLabel}
        {onSelectTab}
        {onFocusPane}
        {onMoveTabBefore}
        {onAppendTabToLeaf}
        {onSplitTab}
        {onTabDoubleClick}
        {onRatioChange}
        {onStartTabDrag}
        {onReadDraggedTab}
        {onClearDrag}
      />
    </div>
  </div>
{/if}

<style>
  .tabbed-panel-split,
  .tabbed-panel-leaf {
    position: relative;
    min-width: 0;
    min-height: 0;
    height: 100%;
  }

  .tabbed-panel-split {
    display: flex;
    overflow: hidden;
  }

  .tabbed-panel-split.horizontal {
    flex-direction: row;
  }

  .tabbed-panel-split.vertical {
    flex-direction: column;
  }

  .tabbed-panel-split-child {
    min-width: 0;
    min-height: 0;
    overflow: hidden;
  }

  .tabbed-panel-split-child.first {
    flex: var(--first-ratio) 1 0;
  }

  .tabbed-panel-split-child.second {
    flex: var(--second-ratio) 1 0;
  }

  /* A zoomed branch, or one whose sibling has no pane left, takes the whole
     split, overriding its stored ratio. Its sibling keeps its subtree mounted so
     scroll offsets and any reparented singleton pane survive, but contributes no
     layout space. */
  .tabbed-panel-split-child.fills {
    flex: 1 1 100%;
  }

  .tabbed-panel-split-child[hidden] {
    display: none;
  }

  .tabbed-panel-leaf-actions {
    display: inline-flex;
    align-items: center;
    gap: 1px;
    margin-left: auto;
    padding-right: 4px;
    /* Sits above the tab strip's bottom-border pseudo-element. */
    position: relative;
    z-index: 2;
    flex-shrink: 0;
  }

  :global(.tabbed-panel-split.horizontal
      > .tabbed-panel-split-child.first
      .tabbed-panel-leaf) {
    border-right: 0;
  }

  :global(.tabbed-panel-split.horizontal
      > .tabbed-panel-split-child.second
      .tabbed-panel-leaf) {
    border-left: 0;
  }

  :global(.tabbed-panel-split.vertical
      > .tabbed-panel-split-child.first
      .tabbed-panel-leaf) {
    border-bottom: 0;
  }

  :global(.tabbed-panel-split.vertical
      > .tabbed-panel-split-child.second
      .tabbed-panel-leaf) {
    border-top: 0;
  }

  .tabbed-panel-leaf {
    display: flex;
    flex-direction: column;
    overflow: hidden;
    border: var(--chrome-border-width) solid var(--border-default);
    border-top: 0;
    /* The focus ring below is an inset shadow, which clips to the padding box.
       This constant padding reserves that ring as pixels no descendant can
       reach: children lay out in the content box, so the opaque tab strip,
       scrolled diff surfaces, and terminal canvases cannot cover the ring,
       while the shadow itself stays in the leaf's background layer, under
       every popover, with no z-index involved. */
    padding: var(--chrome-border-width);
    background: var(--bg-surface);
  }

  /* A tree placed right after a split handle, such as a list sidebar's, meets
     the handle with its left edge; the handle is the divider there. Leaves off
     that edge already drop their left border as second split children. */
  :global(.kit-split-resize-handle--horizontal + *) .tabbed-panel-leaf {
    border-left: 0;
  }

  /* Paint focus as part of the leaf instead of as a high-z overlay. Descendant
     popovers may be trapped in their own stacking context, so a generated layer
     here would draw over them regardless of the popover's local z-index. */
  .tabbed-panel-leaf.input-active {
    box-shadow: inset 0 0 0 var(--chrome-border-width)
      color-mix(in srgb, var(--accent-blue) 48%, var(--border-default));
  }

  /* Nested workspace surfaces are the actual keyboard owner. Keep the outer
     detail leaf structural so only the deepest active pane is highlighted. */
  .tabbed-panel-leaf.input-active:has(
      .tabbed-panel-leaf.input-active,
      :global(.terminal-panel.input-active),
      :global(.right-sidebar.input-active)
    ) {
    box-shadow: none;
  }

  /*
   * Over the pane, not beside it: a strip-less leaf gives its whole height to the
   * pane, so these have nowhere to sit in flow. The z-index is the same fight the
   * controls popover had -- a terminal's canvas layers compete inside this body, and
   * without it the cluster paints under them and every click lands on the terminal.
   */
  .tabbed-panel-solo-actions {
    position: absolute;
    top: 4px;
    right: 6px;
    /*
     * Above every layer a hosted terminal paints. xterm's internal z-indexes run
     * to 11 (its overlay scrollbar's slider), the body between us is not a
     * stacking context, and this cluster hugs the same right edge that scrollbar
     * does - at 5 the scrollbar sat over the rightmost button and swallowed its
     * clicks while everything LOOKED fine, because the buttons further left were
     * clear of it.
     */
    z-index: 20;
    display: inline-flex;
    align-items: center;
    gap: 2px;
    padding: 1px 2px;
    border-radius: 4px;
    background: var(--bg-surface);
  }

  /*
   * The shared tool geometry and states, restated for this container: the rules
   * above are scoped under the strip and the leaf-actions wrapper, and a leaf that
   * renders neither leaves these buttons on the browser reset - shrunk to their
   * icons, with no hover, focus, or disabled treatment. No hover-reveal here: this
   * cluster is the ONLY chrome a strip-less pane has, and chrome that cannot be
   * seen cannot be found.
   */
  .tabbed-panel-solo-actions :global(.tabbed-panel-tab-tool) {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    /* kit IconButton sm is 24x24 with a 13px glyph, and the Delete beside these IS
       one - matching it is what makes the cluster read as one control row instead
       of five buttons from five sources. */
    width: 24px;
    height: 24px;
    border: 0;
    border-radius: 3px;
    background: transparent;
    color: var(--text-muted);
    cursor: pointer;
  }

  .tabbed-panel-solo-actions :global(.tabbed-panel-tab-tool svg) {
    width: 13px;
    height: 13px;
  }

  .tabbed-panel-solo-actions :global(.tabbed-panel-tab-tool:hover:not(:disabled)),
  .tabbed-panel-solo-actions :global(.tabbed-panel-tab-tool:focus-visible) {
    background: var(--bg-surface-hover);
    color: var(--text-primary);
    outline: none;
  }

  .tabbed-panel-solo-actions :global(.tabbed-panel-tab-tool:disabled) {
    cursor: default;
    opacity: var(--opacity-disabled);
  }

  .tabbed-panel-tabs {
    position: relative;
    display: flex;
    align-items: stretch;
    min-height: 30px;
    background: var(--bg-inset);
    overflow-x: auto;
  }

  .tabbed-panel-tabs::after {
    content: "";
    position: absolute;
    inset: auto 0 0 0;
    z-index: 1;
    height: var(--chrome-border-width);
    background: var(--border-muted);
    pointer-events: none;
  }

  .tabbed-panel-tabs.drag-sorting {
    cursor: grabbing;
  }

  .tabbed-panel-tab {
    position: relative;
    z-index: 0;
    display: inline-flex;
    align-items: center;
    flex-shrink: 0;
    min-width: 0;
    max-width: 220px;
    border-right: var(--chrome-border-width) solid var(--border-muted);
    color: var(--text-muted);
    transition:
      transform 150ms cubic-bezier(0.16, 1, 0.3, 1),
      opacity 120ms ease,
      background-color 120ms ease,
    color 120ms ease;
  }

  .tabbed-panel-tab.active {
    z-index: 2;
    background: var(--bg-surface);
    color: var(--text-primary);
    margin-bottom: calc(-1 * var(--chrome-border-width));
  }

  .tabbed-panel-tab.active::before {
    content: "";
    position: absolute;
    inset: 0 0 auto 0;
    height: var(--chrome-active-accent-width);
    background: var(--accent-blue);
    pointer-events: none;
  }

  .tabbed-panel-tab.dragging {
    opacity: 0.34;
    transform: translateY(-4px) scale(0.96);
    background: color-mix(in srgb, var(--accent-blue) 10%, var(--bg-surface));
    box-shadow: var(--shadow-lg);
  }

  .tabbed-panel-tab.sort-target:not(.dragging) {
    color: var(--text-primary);
    background: color-mix(in srgb, var(--accent-blue) 9%, transparent);
  }

  .tabbed-panel-tab-button {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    min-width: 0;
    height: 100%;
    padding: 0 8px;
    border: 0;
    background: transparent;
    color: inherit;
    font: inherit;
    font-size: var(--font-size-sm);
    font-weight: 600;
    cursor: grab;
  }

  .tabbed-panel-tab-button:disabled {
    cursor: default;
    color: inherit;
  }

  .tabbed-panel-tabs.drag-sorting .tabbed-panel-tab-button {
    cursor: grabbing;
  }

  .tabbed-panel-tab-button:hover:not(:disabled),
  .tabbed-panel-tab-button:focus-visible:not(:disabled) {
    color: var(--text-primary);
    outline: none;
  }

  .tabbed-panel-tab-icon {
    display: inline-flex;
    color: var(--text-muted);
    flex-shrink: 0;
  }

  .tabbed-panel-tab.active .tabbed-panel-tab-icon {
    color: var(--accent-blue);
  }

  .tabbed-panel-tab-label {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .tabbed-panel-tab :global(.tabbed-panel-tab-tool) {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 20px;
    height: 22px;
    border: 0;
    border-radius: 3px;
    background: transparent;
    color: var(--text-muted);
    cursor: pointer;
    opacity: 0;
  }

  .tabbed-panel-tab:hover :global(.tabbed-panel-tab-tool),
  .tabbed-panel-tab :global(.tabbed-panel-tab-tool:focus-visible) {
    opacity: 1;
  }

  /* Leaf-level controls borrow the per-tab tool styling, but reveal on hover of
     the whole leaf rather than of a single tab: they act on the leaf, not on the
     tab the pointer happens to be over. */
  .tabbed-panel-leaf-actions :global(.tabbed-panel-tab-tool) {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    /* Same 24x24/13px geometry as kit IconButton sm; the workspace leaf renders
       one of those (Delete) in this same row. */
    width: 24px;
    height: 24px;
    border: 0;
    border-radius: 3px;
    background: transparent;
    color: var(--text-muted);
    cursor: pointer;
    opacity: 0;
  }

  .tabbed-panel-leaf-actions :global(.tabbed-panel-tab-tool svg) {
    width: 13px;
    height: 13px;
  }

  .tabbed-panel-leaf:hover .tabbed-panel-leaf-actions :global(.tabbed-panel-tab-tool),
  .tabbed-panel-leaf-actions :global(.tabbed-panel-tab-tool:focus-visible) {
    opacity: 1;
  }

  .tabbed-panel-leaf-actions :global(.tabbed-panel-tab-tool:hover:not(:disabled)),
  .tabbed-panel-leaf-actions :global(.tabbed-panel-tab-tool:focus-visible) {
    background: var(--bg-surface-hover);
    color: var(--text-primary);
    outline: none;
  }

  .tabbed-panel-leaf-actions :global(.tabbed-panel-tab-tool:disabled) {
    cursor: default;
    opacity: var(--opacity-disabled);
  }

  .tabbed-panel-tab :global(.tabbed-panel-tab-tool:hover),
  .tabbed-panel-tab :global(.tabbed-panel-tab-tool:focus-visible) {
    background: var(--bg-surface-hover);
    color: var(--text-primary);
    outline: none;
  }

  .tab-drop-placeholder {
    position: relative;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex: 0 0 var(--dragged-tab-width, 112px);
    width: var(--dragged-tab-width, 112px);
    min-width: 72px;
    height: 30px;
    border-right: var(--chrome-border-width) solid var(--border-muted);
    background: color-mix(in srgb, var(--accent-blue) 7%, transparent);
    animation: tab-placeholder-in 140ms cubic-bezier(0.16, 1, 0.3, 1);
    pointer-events: none;
  }

  .tab-drop-placeholder::before {
    content: "";
    position: absolute;
    inset: 4px 5px;
    border: var(--chrome-border-width) dashed
      color-mix(in srgb, var(--accent-blue) 62%, transparent);
    border-radius: 4px;
    background: color-mix(in srgb, var(--accent-blue) 13%, transparent);
    box-shadow: inset 0 0 0 var(--chrome-border-width)
      color-mix(in srgb, var(--accent-blue) 10%, transparent);
  }

  .tab-drop-placeholder::after {
    content: "";
    position: absolute;
    top: 4px;
    bottom: 4px;
    width: var(--chrome-active-accent-width);
    border-radius: 999px;
    background: var(--accent-blue);
    box-shadow: 0 0 0 var(--chrome-border-width)
      color-mix(in srgb, var(--accent-blue) 24%, transparent);
  }

  .tab-drop-placeholder.before::after {
    left: var(--space-1);
  }

  .tab-drop-placeholder.after::after {
    right: var(--space-1);
  }

  .tabbed-panel-body {
    position: relative;
    flex: 1;
    min-height: 0;
    overflow: hidden;
  }

  /* Flex so a pane body inherits the panel's height rather than growing to its
     own content height. As a block container it left any child that expects to
     fill a flex parent — the detail views' scroll regions — unconstrained, so
     their internal scrolling silently turned into outer overflow. */
  .tabbed-panel-tab-panel {
    position: absolute;
    inset: 0;
    display: flex;
    visibility: hidden;
    overflow: hidden;
  }

  .tabbed-panel-tab-panel > :global(*) {
    flex: 1 1 auto;
    min-width: 0;
    min-height: 0;
  }

  .tabbed-panel-tab-panel.scrollable {
    overflow-x: hidden;
    overflow-y: auto;
  }

  .tabbed-panel-tab-panel.active {
    visibility: visible;
  }

  .tabbed-panel-split-preview {
    position: absolute;
    z-index: 4;
    inset: 0;
    border: var(--chrome-border-width) solid
      color-mix(in srgb, var(--accent-blue) 44%, transparent);
    opacity: 0;
    pointer-events: none;
    background: color-mix(in srgb, var(--accent-blue) 14%, transparent);
    -webkit-backdrop-filter: blur(3px) saturate(1.05);
    backdrop-filter: blur(3px) saturate(1.05);
    box-shadow: inset 0 0 0 var(--chrome-border-width)
      color-mix(in srgb, var(--accent-blue) 18%, transparent);
    transition:
      opacity 90ms ease,
      inset 90ms ease;
  }

  .tabbed-panel-body.show-drop-targets .tabbed-panel-split-preview.active {
    opacity: 1;
  }

  .tabbed-panel-split-preview.top {
    top: 0;
    right: 0;
    bottom: 50%;
    left: 0;
    border-width: 0 0 var(--chrome-active-accent-width);
    border-bottom-color: var(--accent-blue);
  }

  .tabbed-panel-split-preview.right {
    top: 0;
    right: 0;
    bottom: 0;
    left: 50%;
    border-width: 0 0 0 var(--chrome-active-accent-width);
    border-left-color: var(--accent-blue);
  }

  .tabbed-panel-split-preview.bottom {
    top: 50%;
    right: 0;
    bottom: 0;
    left: 0;
    border-width: var(--chrome-active-accent-width) 0 0;
    border-top-color: var(--accent-blue);
  }

  .tabbed-panel-split-preview.left {
    top: 0;
    right: 50%;
    bottom: 0;
    left: 0;
    border-width: 0 var(--chrome-active-accent-width) 0 0;
    border-right-color: var(--accent-blue);
  }

  @keyframes tab-placeholder-in {
    from {
      flex-basis: 0;
      width: 0;
      opacity: 0;
      transform: scaleX(0.82);
    }
    to {
      flex-basis: var(--dragged-tab-width, 112px);
      width: var(--dragged-tab-width, 112px);
      opacity: 1;
      transform: scaleX(1);
    }
  }
</style>
