<script lang="ts">
  import { untrack, type Snippet } from "svelte";
  import { Effect } from "effect";
  import { Button, copyToClipboard, EmptyState, IconButton, Spinner } from "@kenn-io/kit-ui";
  import ListChecksIcon from "@lucide/svelte/icons/list-checks";
  import XIcon from "@lucide/svelte/icons/x";
  import { providerItemKey } from "../stores/provider-key.js";
  import { ApiProblemError } from "../api/effect-errors.js";
  import { getWorklistLink, worklistFailureMessage, type Worklist, type WorklistItem } from "../api/worklists.js";
  import { getAppRuntime } from "../app/runtime-context.js";
  import { kennLinksEnabled } from "../browser/kenn-links.js";
  import IssueDetail from "../components/detail/IssueDetail.svelte";
  import PullDetailPane from "../components/detail/PullDetailPane.svelte";
  import SidebarLayout from "../components/shared/SidebarLayout.svelte";
  import { issueDetailMatchesRef, pullDetailMatchesRef } from "../components/detail/detail-match.js";
  import DetailPaneLayout from "../components/shared/DetailPaneLayout.svelte";
  import type { TabbedPanelLeaf } from "../components/shared/tabbed-panel-layout.js";
  import WorklistContextStrip from "../components/worklists/WorklistContextStrip.svelte";
  import {
    getCachedGitHubTeamMembers,
    hasPendingGitHubTeamLookup,
    syncSearchTeamMembers,
  } from "../stores/github-team-members.svelte.js";
  import { parseSearchQuery, searchQueryTeams } from "../utils/search-query.js";
  import WorklistRail from "../components/worklists/WorklistRail.svelte";
  import { WorklistDismissal } from "../components/worklists/worklist-dismissal.svelte.js";
  import { lastWorklistId, lastWorklistItemKey, rememberWorklist } from "../components/worklists/worklist-memory.js";
  import {
    emptyWorklistFilters,
    worklistItemKey,
    worklistItemMatchesRoute,
    worklistItemMatchesSelection,
    worklistItemSelection,
    worklistStoredRows,
  } from "../components/worklists/worklist-items.js";
  import { getSidebar, getStores } from "../context.js";
  import { useItemWorkspaceClaim } from "../item-workspace-claim.svelte.js";
  import {
    buildWorklistRoute,
    buildWorklistsRoute,
    type PullRequestRouteRef,
    type WorklistDetailTab,
    type WorklistItemSelection,
  } from "../routes.js";
  import { getGlobalRepo } from "../stores/filter.svelte.js";
  import { readSearchFilter } from "../stores/search-filter.js";
  import { showFlash } from "../stores/flash.svelte.js";
  import { registerScopedActions } from "../stores/keyboard/registry.svelte.js";
  import { getPaneLayoutStore, type PaneTabSpec } from "../stores/paneLayout.svelte.js";
  import { buildItemRoute, getRoute, navigate, replaceUrl, type RoutableItemRef } from "../stores/router.svelte.js";
  import { isSessionPaneKey } from "../stores/session-pane-key.js";
  import { initItemRefHandler } from "../utils/itemRefHandler.js";
  import { offerAddRepository } from "../components/detail/AddRepositoryDialog.svelte";
  import type { InlineWorkspaceController, WorkspaceItemIdentity } from "../workspace-inline.js";

  interface Props {
    worklistId: number | null;
    onTitleChange?: (
      title: {
        id: number | null;
        selected: WorklistItemSelection | undefined;
        target: WorklistItemSelection | undefined;
        hideSelection: boolean;
      } | null,
    ) => void;
    selected?: WorklistItemSelection | undefined;
    isSidebarCollapsed?: boolean;
    sidebarWidth?: number;
    sidebarOverlay?: boolean;
    onSidebarResize?: (width: number) => void;
    inlineWorkspace?: InlineWorkspaceController | null;
    workspacePaneControls?: Snippet<[TabbedPanelLeaf]> | undefined;
  }

  let {
    worklistId,
    onTitleChange,
    selected = undefined,
    isSidebarCollapsed = false,
    sidebarWidth = 340,
    sidebarOverlay = false,
    onSidebarResize,
    inlineWorkspace = null,
    workspacePaneControls = undefined,
  }: Props = $props();

  const runtime = getAppRuntime();
  const kennLinks = kennLinksEnabled();
  const { worklists, detail: detailStore, issues: issuesStore, settings, pinnedFilters } = getStores();
  const { toggleSidebar } = getSidebar();
  const paneLayout = getPaneLayoutStore("worklists");

  const summaries = $derived(worklists.getSummaries());
  const loadedWorklist = $derived(worklists.getDetail());
  const detailError = $derived(worklists.getDetailError());
  // The rail unmounts while another list loads or while collapsed, so the view
  // keeps its search and filters for every list.
  let filters = $state({ ...emptyWorklistFilters(), search: readSearchFilter("worklists") ?? "" });
  const effectiveFilters = $derived({
    ...filters,
    search:
      pinnedFilters?.activeQueryTokens("worklists", settings.getPinnedFilters?.() ?? [], filters.search) ??
      filters.search,
  });
  // Keep team/org roster syncing in the view so collapsing the rail never
  // cancels an in-flight lookup needed for keyboard navigation.
  const searchTeams = $derived(searchQueryTeams(parseSearchQuery(effectiveFilters.search)));
  $effect(() => syncSearchTeamMembers(runtime, searchTeams, { refreshTrigger: loadedWorklist }));
  // Either direction needs the server to mark the items that involve the viewer.
  const involvesMe = $derived(filters.items.includes("involves_me") || filters.items.includes("not_involves_me"));

  const dismissal = new WorklistDismissal({
    runtime,
    worklists,
    shownListId: () => worklistId,
    onDismissed: () => {
      const next = worklists.getSummaries()[0];
      if (next) openList(next.id, "replace");
      else replaceUrl(buildWorklistsRoute());
    },
    onRestored: (id) => openList(id, "replace"),
  });
  $effect(() => () => dismissal.dispose());

  // Another tab or an agent can dismiss the open list. A dismissed list stays
  // readable by ID, so treat it as missing unless this view is dismissing it
  // or offering its undo.
  const worklist = $derived(
    loadedWorklist !== null && loadedWorklist.dismissed_at !== null && !dismissal.keepsShowing(loadedWorklist.id)
      ? null
      : loadedWorklist,
  );
  const routedListMissing = $derived(
    worklistId === null ||
      (worklists.getOpenId() === worklistId &&
        (detailError?.kind === "notFound" || (loadedWorklist !== null && worklist === null))),
  );
  const showDetailError = $derived(!worklist && detailError?.kind === "failed");
  const showSummariesError = $derived(
    !worklist && !showDetailError && routedListMissing && worklists.getSummariesError() !== null,
  );
  const showNoWorklists = $derived(
    !worklist &&
      !showDetailError &&
      !showSummariesError &&
      routedListMissing &&
      worklists.summariesLoaded() &&
      summaries.length === 0,
  );
  const selectedItem = $derived(worklist?.items.find((item) => worklistItemMatchesSelection(item, selected)) ?? null);
  const selectedKey = $derived(selectedItem ? worklistItemKey(selectedItem) : null);
  const detailTab = $derived<WorklistDetailTab>(selected?.detailTab ?? "conversation");

  let selectFirstItemOnArrival: number | null = untrack(() => (selected ? null : worklistId));

  function openList(id: number, mode: "push" | "replace"): void {
    selectFirstItemOnArrival = id;
    const route = buildWorklistRoute(id);
    if (mode === "push") navigate(route);
    else replaceUrl(route);
  }

  $effect(() => {
    untrack(() =>
      runtime.runCommand(worklists.refreshSummariesEffect(), {
        operation: "refresh worklists on open",
        safeContext: {},
        onFailure: () => {},
      }),
    );
    return () =>
      untrack(() =>
        runtime.runCommand(worklists.openEffect(null), {
          operation: "close worklist",
          safeContext: {},
          onFailure: () => {},
        }),
      );
  });

  $effect(() => {
    const id = worklistId;
    const includeViewer = involvesMe;
    untrack(() =>
      runtime.runCommand(worklists.openEffect(id, includeViewer), {
        operation: "open worklist",
        safeContext: { routed: id !== null },
        onFailure: () => {},
      }),
    );
  });

  // Without a usable routed list, reopen the last list shown here, else the newest.
  $effect(() => {
    if (!routedListMissing || !worklists.summariesLoaded()) return;
    const candidates = summaries.filter((summary) => summary.id !== worklistId);
    const remembered = untrack(lastWorklistId);
    const next = candidates.find((summary) => summary.id === remembered) ?? candidates[0];
    if (next) untrack(() => openList(next.id, "replace"));
  });

  // Arriving without an item reopens the list's last open item while it is
  // still a shown row, else its first row. Wait while an active @org/team or
  // @org mention still awaits its first lookup so arrival selection runs once
  // membership resolves instead of stopping on an empty list.
  $effect(() => {
    if (!worklist || worklist.id !== selectFirstItemOnArrival) return;
    if (selected) {
      selectFirstItemOnArrival = null;
      return;
    }
    if (hasPendingGitHubTeamLookup(searchTeams)) return;
    selectFirstItemOnArrival = null;
    const rows = untrack(() =>
      worklistStoredRows(worklist.items, effectiveFilters, getGlobalRepo(), getCachedGitHubTeamMembers),
    );
    const rememberedKey = untrack(() => lastWorklistItemKey(worklist.id));
    const first = rows.find((item) => worklistItemKey(item) === rememberedKey) ?? rows[0];
    if (first) untrack(() => replaceUrl(buildWorklistRoute(worklist.id, worklistItemSelection(first))));
  });

  $effect(() => {
    const list = worklist;
    const key = selectedKey;
    if (!list || list.id !== worklistId) return;
    untrack(() =>
      rememberWorklist(list.id, key, worklists.summariesLoaded() ? summaries.map((summary) => summary.id) : null),
    );
  });

  // The rail reports its visible order for each list it shows, keyed by the
  // list object, so the order before an agent rewrite is still known after it.
  const visibleOrders = new WeakMap<Worklist, readonly string[]>();
  let previousWorklist: Worklist | null = null;

  // The last reported order that showed each item of the open list. Once an
  // item merges or closes it leaves the rail; j, k, and a rewrite that drops
  // it still find where it was.
  let lastOrderOf = new Map<string, readonly string[]>();
  let lastOrderListId: number | null = null;

  function recordVisibleOrder(list: Worklist, keys: readonly string[]): void {
    visibleOrders.set(list, keys);
    if (list.id !== lastOrderListId) {
      lastOrderOf = new Map();
      lastOrderListId = list.id;
    }
    for (const key of keys) lastOrderOf.set(key, keys);
  }

  // A collapsed rail is unmounted and reopens with its sections expanded, so
  // its keys follow the stored row order until it is back.
  function visibleKeys(list: Worklist): readonly string[] {
    const reported = isSidebarCollapsed ? undefined : visibleOrders.get(list);
    if (reported) return reported;
    return worklistStoredRows(list.items, effectiveFilters, getGlobalRepo(), getCachedGitHubTeamMembers).map(
      worklistItemKey,
    );
  }

  // An agent rewrite can drop the open item. Of the rows shown afterward, move
  // to the one that now takes its place in the old visible order, else the one
  // before it, else the first; with none shown, close it. The rail's effects
  // run before the view's, so it has already reported the new list's order.
  function replacementFor(previous: Worklist, next: Worklist, removedKey: string): WorklistItem | null {
    const visible = visibleKeys(previous);
    const order = visible.includes(removedKey) ? visible : (lastOrderOf.get(removedKey) ?? visible);
    const nextVisible = visibleKeys(next);
    const shown = new Set(nextVisible);
    const at = order.indexOf(removedKey);
    const after = order.slice(at + 1).find((key) => shown.has(key));
    const before = order
      .slice(0, Math.max(at, 0))
      .reverse()
      .find((key) => shown.has(key));
    const key = after ?? before ?? nextVisible[0];
    return next.items.find((item) => worklistItemKey(item) === key) ?? null;
  }

  $effect(() => {
    const list = worklist;
    const selection = selected;
    const previous = previousWorklist;
    previousWorklist = list;
    if (!list || !previous || previous === list || previous.id !== list.id || !selection) return;
    if (list.items.some((item) => worklistItemMatchesSelection(item, selection))) return;
    const removed = previous.items.find((item) => worklistItemMatchesSelection(item, selection));
    if (!removed) return;
    const next = replacementFor(previous, list, worklistItemKey(removed));
    untrack(() =>
      replaceUrl(
        next ? buildWorklistRoute(list.id, worklistItemSelection(next, detailTab)) : buildWorklistRoute(list.id),
      ),
    );
  });

  function openItem(item: WorklistItem): void {
    if (!worklist) return;
    replaceUrl(buildWorklistRoute(worklist.id, worklistItemSelection(item, detailTab)));
  }

  function closeItem(): void {
    if (worklistId !== null) replaceUrl(buildWorklistRoute(worklistId));
  }

  // A link to another item on this list selects it here; any other item opens
  // on its own page, as everywhere else.
  function openReference(item: RoutableItemRef): void {
    const list = worklist;
    const member = list?.items.find((candidate) => worklistItemMatchesRoute(candidate, item));
    navigate(list && member ? buildWorklistRoute(list.id, worklistItemSelection(member)) : buildItemRoute(item));
  }

  function attachItemReferences(node: HTMLElement): () => void {
    return untrack(() =>
      initItemRefHandler(
        runtime,
        openReference,
        node,
        () =>
          settings.getConfiguredRepos().map((repo) => ({ provider: repo.provider, platformHost: repo.platform_host })),
        (ref) => offerAddRepository(ref, openReference),
      ),
    );
  }

  function handleDetailTabChange(tab: WorklistDetailTab): void {
    if (!selected || worklistId === null || tab === detailTab) return;
    replaceUrl(buildWorklistRoute(worklistId, { ...selected, detailTab: tab }));
  }

  // Stack members share the open item's repository, so they keep its identity.
  function handleStackMemberNavigate(ref: PullRequestRouteRef): boolean {
    if (worklistId === null) return false;
    const repositoryKey = ref.repositoryKey ?? selected?.repositoryKey;
    replaceUrl(buildWorklistRoute(worklistId, { ...ref, repositoryKey, itemType: "pr", detailTab }));
    return true;
  }

  function setHandled(items: readonly WorklistItem[], handled: boolean, onApplied?: () => void): void {
    const list = worklist;
    if (!list || items.length === 0) return;
    const fallback = handled ? "Could not mark the item handled." : "Could not mark the item unhandled.";
    runtime.runCommand(
      worklists.setHandledEffect(list.id, items, handled).pipe(Effect.tap(() => Effect.sync(() => onApplied?.()))),
      {
        operation: "set worklist items handled",
        safeContext: { handled, count: items.length },
        onFailure: (failure) =>
          showFlash(failure instanceof ApiProblemError ? worklistFailureMessage(failure, fallback) : fallback, {
            tone: "danger",
          }),
      },
    );
  }

  function copyLink(list: Worklist): void {
    const fallback = "Could not copy the worklist link.";
    runtime.runCommand(
      getWorklistLink(list.id).pipe(
        Effect.flatMap((link) => Effect.promise(() => copyToClipboard(link))),
        Effect.tap((copied) =>
          Effect.sync(() => {
            if (copied) showFlash("Copied worklist link.", { tone: "success" });
            else showFlash("Could not copy to the clipboard.", { tone: "danger" });
          }),
        ),
      ),
      {
        operation: "copy worklist link",
        safeContext: { worklistId: list.id },
        onFailure: (failure) => showFlash(worklistFailureMessage(failure, fallback), { tone: "danger" }),
      },
    );
  }

  function step(delta: 1 | -1, keys: readonly string[]): void {
    const list = worklist;
    if (!list || keys.length === 0) return;
    const current = selectedKey === null ? -1 : keys.indexOf(selectedKey);
    const key =
      current === -1
        ? (stepFromHidden(delta, keys) ?? (delta === 1 ? keys[0] : keys[keys.length - 1]))
        : keys[Math.max(0, Math.min(keys.length - 1, current + delta))];
    const item = list.items.find((candidate) => worklistItemKey(candidate) === key);
    if (!item) return;
    openItem(item);
    queueMicrotask(() => {
      document.querySelector(`[data-worklist-key="${CSS.escape(worklistItemKey(item))}"]`)?.scrollIntoView({
        block: "nearest",
      });
    });
  }

  // The open item is no longer shown, so step to the nearest shown row on
  // the given side of where it last was.
  function stepFromHidden(delta: 1 | -1, keys: readonly string[]): string | undefined {
    if (selectedKey === null) return undefined;
    const order = lastOrderOf.get(selectedKey);
    if (!order) return undefined;
    const at = order.indexOf(selectedKey);
    const shown = new Set(keys);
    const side = delta === 1 ? order.slice(at + 1) : order.slice(0, at).reverse();
    return side.find((key) => shown.has(key));
  }

  function stepVisible(delta: 1 | -1): void {
    if (worklist) step(delta, visibleKeys(worklist));
  }

  function markCurrentAndAdvance(): void {
    const list = worklist;
    const current = selectedItem;
    if (!list || !current || current.handled_at !== null) {
      stepVisible(1);
      return;
    }
    // Move on only once the mark lands, so a failed mark keeps its item open,
    // and only while the same list and item are still open here.
    const keys = visibleKeys(list);
    setHandled([current], true, () => {
      const route = getRoute();
      const stillOpen =
        route.page === "worklists" &&
        route.worklistId === list.id &&
        worklistItemMatchesSelection(current, route.selected);
      if (stillOpen) step(1, keys);
    });
  }

  // Registered here rather than in the rail so they keep working while the
  // rail is collapsed, as the pull request list's do.
  $effect(() => {
    return registerScopedActions("worklist-view", [
      {
        id: "worklists.close-item",
        label: "Close worklist item",
        scope: "view-worklists",
        binding: { key: "Escape" },
        priority: 0,
        when: (ctx) => ctx.page === "worklists" && selected !== undefined,
        handler: closeItem,
      },
      {
        id: "worklists.next",
        label: "Next worklist item",
        scope: "view-worklists",
        binding: { key: "j" },
        priority: 0,
        navigation: true,
        when: (ctx) => ctx.page === "worklists",
        handler: () => stepVisible(1),
      },
      {
        id: "worklists.prev",
        label: "Previous worklist item",
        scope: "view-worklists",
        binding: { key: "k" },
        priority: 0,
        navigation: true,
        when: (ctx) => ctx.page === "worklists",
        handler: () => stepVisible(-1),
      },
      {
        id: "worklists.handled-next",
        label: "Mark handled and go to next",
        scope: "view-worklists",
        binding: { key: "d" },
        priority: 0,
        when: (ctx) => ctx.page === "worklists",
        handler: markCurrentAndAdvance,
      },
    ]);
  });

  function reloadAfterItemAction(): void {
    runtime.runCommand(worklists.refreshAllEffect(), {
      operation: "refresh worklist after item action",
      safeContext: {},
      onFailure: () => {},
    });
    refreshSelectionDetail();
  }

  // The URL route can be stale after a rename; the matched item carries the
  // repository's current route.
  const target = $derived(selectedItem ? worklistItemSelection(selectedItem) : selected);
  $effect(() => {
    onTitleChange?.({
      id: worklistId,
      selected,
      target,
      hideSelection: showDetailError || showSummariesError || showNoWorklists,
    });
    return () => onTitleChange?.(null);
  });
  const prSelection = $derived(
    target?.itemType === "pr"
      ? {
          owner: target.owner,
          name: target.name,
          number: target.number,
          provider: target.provider,
          platformHost: target.platformHost,
          repositoryKey: target.repositoryKey,
          repoPath: target.repoPath,
        }
      : null,
  );
  const issueSelection = $derived(
    target?.itemType === "issue"
      ? {
          owner: target.owner,
          name: target.name,
          number: target.number,
          provider: target.provider,
          platformHost: target.platformHost,
          repositoryKey: target.repositoryKey,
          repoPath: target.repoPath,
        }
      : null,
  );
  const isPRSelection = $derived(prSelection !== null);
  const visitKey = $derived(
    prSelection ? providerItemKey({ ...prSelection, platformHost: prSelection.platformHost ?? "" }) : null,
  );
  $effect(() => {
    if (visitKey === null) return;
    untrack(() => {
      const ref = prSelection!;
      detailStore.beginDetailVisit(ref.owner, ref.name, ref.number, ref);
    });
    return () => detailStore.endDetailVisit();
  });

  const claimIdentity = $derived<WorkspaceItemIdentity | null>(
    target
      ? {
          provider: target.provider,
          platformHost: target.platformHost,
          owner: target.owner,
          name: target.name,
          repoPath: target.repoPath,
          number: target.number,
          itemType: target.itemType,
        }
      : null,
  );

  const selectedPullDetail = $derived.by(() => {
    const detail = detailStore.getDetail();
    return pullDetailMatchesRef(detail, prSelection) ? detail : null;
  });

  function loadedDetailMatchesSelection(): boolean {
    if (prSelection) return pullDetailMatchesRef(detailStore.getDetail(), prSelection);
    if (issueSelection) return issueDetailMatchesRef(issuesStore.getIssueDetail(), issueSelection);
    return false;
  }

  function selectionEnvelopeRef() {
    if (prSelection) return detailStore.getDetail()?.workspace ?? null;
    if (issueSelection) return issuesStore.getIssueDetail()?.workspace ?? null;
    return null;
  }

  function refreshSelectionDetail(): void {
    const ref = prSelection ?? issueSelection;
    if (!ref) return;
    const options = {
      sync: false,
      provider: ref.provider,
      platformHost: ref.platformHost,
      repositoryKey: ref.repositoryKey,
      repoPath: ref.repoPath,
    };
    if (prSelection) detailStore.loadDetail(ref.owner, ref.name, ref.number, options);
    else issuesStore.loadIssueDetail(ref.owner, ref.name, ref.number, options);
  }

  const workspaceClaim = useItemWorkspaceClaim({
    controller: () => inlineWorkspace,
    identity: () => claimIdentity,
    detailMatches: loadedDetailMatchesSelection,
    envelopeRef: selectionEnvelopeRef,
    refresh: refreshSelectionDetail,
  });

  const sessionTabs = $derived<PaneTabSpec[]>(
    (inlineWorkspace?.promotableSessions() ?? []).map((session) => ({
      key: session.paneKey,
      label: session.label,
      available: paneLayout.hasTab(session.paneKey),
      hideable: true,
    })),
  );

  const paneTabs = $derived<PaneTabSpec[]>([
    { key: "conversation", label: "Conversation", available: selected !== undefined },
    { key: "files", label: "Files changed", available: isPRSelection },
    {
      key: "workspace",
      label: inlineWorkspace?.workspacePaneLabel() ?? "Workspace",
      available:
        workspaceClaim.ref() !== null &&
        inlineWorkspace?.workspacePaneEmpty() !== true &&
        inlineWorkspace?.workspacePaneRowOnly() !== true,
      hideable: true,
    },
    ...sessionTabs,
  ]);

  const routePanesSplitApart = $derived.by(() => {
    const render = paneLayout.paneRender();
    if (render === null || render.flattened) return false;
    return render.onScreenTabs.includes("conversation") && render.onScreenTabs.includes("files");
  });

  function handlePaneSelect(tabKey: string): void {
    if (tabKey === "conversation" || tabKey === "files") handleDetailTabChange(tabKey);
  }

  function handlePaneFocus(tabKey: string): void {
    inlineWorkspace?.notePaneFocused(tabKey);
    if (tabKey !== "conversation" && tabKey !== "files") return;
    if (!isPRSelection || tabKey === detailTab || !routePanesSplitApart) return;
    handleDetailTabChange(tabKey);
  }

  const hasDetail = $derived(selected !== undefined && worklist !== null);
</script>

<div class="worklist-shell" {@attach attachItemReferences}>
  {#if dismissal.state.kind === "undo" || dismissal.state.kind === "restoring"}
    {@const restoring = dismissal.state.kind === "restoring"}
    <div class="worklist-undo-row" role="status">
      <span>Dismissed {dismissal.state.title}.</span>
      <Button
        size="sm"
        label={restoring ? "Restoring" : "Undo"}
        disabled={restoring}
        onclick={() => dismissal.undo()}
      />
    </div>
  {/if}

  {#if worklist}
    <SidebarLayout
      isCollapsed={isSidebarCollapsed}
      {sidebarWidth}
      {onSidebarResize}
      overlay={sidebarOverlay}
      showCollapsedStrip={true}
      onExpand={toggleSidebar}
      mainEmpty={!hasDetail}
    >
      {#snippet sidebar()}
        <WorklistRail
          {worklist}
          {summaries}
          {selectedKey}
          dismissing={dismissal.state.kind === "dismissing"}
          onOpen={openItem}
          onStep={stepVisible}
          onPick={(id) => openList(id, "push")}
          onDismiss={() => dismissal.dismiss(worklist)}
          onItemsChanged={reloadAfterItemAction}
          onSetHandled={setHandled}
          bind:filters
          {effectiveFilters}
          onCopyLink={kennLinks && worklist.items.length > 0 ? () => copyLink(worklist) : undefined}
          onVisibleOrder={recordVisibleOrder}
        />
      {/snippet}

      {#if hasDetail && selected}
        <section class="worklist-detail">
          {#if selectedItem}
            <WorklistContextStrip
              item={selectedItem}
              createdBy={worklist.created_by}
              onToggleHandled={() => setHandled([selectedItem], selectedItem.handled_at === null)}
              onClose={closeItem}
            />
          {:else}
            <div class="worklist-detail-header">
              <span>{selected.owner}/{selected.name}#{selected.number}</span>
              <IconButton size="sm" ariaLabel="Close worklist item" onclick={closeItem}>
                <XIcon size={14} aria-hidden="true" />
              </IconButton>
            </div>
          {/if}

          <DetailPaneLayout
            layout={paneLayout}
            tabs={paneTabs}
            tablistLabel="Worklist detail panes"
            leafLabel="Worklist detail pane group"
            routeTabKey={isPRSelection ? detailTab : undefined}
            onSelectTab={handlePaneSelect}
            onFocusPane={handlePaneFocus}
            paneLeafExtras={workspacePaneControls ? workspaceLeafExtras : undefined}
          >
            {#snippet renderPane(tabKey, visible, inputActive)}
              {#if tabKey === "workspace" && inlineWorkspace && visible}
                <div class="detail-pane-workspace-slot" {@attach inlineWorkspace.slotAttachment}></div>
              {:else if isSessionPaneKey(tabKey)}
                {@const sessionPane = inlineWorkspace?.sessionPane() ?? null}
                {#if sessionPane}
                  {@render sessionPane({ paneKey: tabKey, visible })}
                {/if}
              {:else if prSelection}
                <PullDetailPane
                  {tabKey}
                  {visible}
                  keyboardActive={inputActive}
                  pr={prSelection}
                  detail={selectedPullDetail}
                  autoSync="background"
                  hideStaleWhileLoading={true}
                  workflowApprovalSync={false}
                  onStackMemberNavigate={handleStackMemberNavigate}
                  onDetailTabChange={handleDetailTabChange}
                  {inlineWorkspace}
                />
              {:else if tabKey === "conversation" && issueSelection}
                <IssueDetail
                  owner={issueSelection.owner}
                  name={issueSelection.name}
                  number={issueSelection.number}
                  provider={issueSelection.provider}
                  platformHost={issueSelection.platformHost}
                  repositoryKey={issueSelection.repositoryKey}
                  repoPath={issueSelection.repoPath}
                  autoSync="background"
                  hideStaleWhileLoading={true}
                  {inlineWorkspace}
                />
              {/if}
            {/snippet}
          </DetailPaneLayout>
          {@render inlineWorkspace?.dockRow()?.()}
        </section>
      {/if}
    </SidebarLayout>
  {:else if detailError?.kind === "failed"}
    <div class="worklist-status" role="alert">
      <span>{detailError.message}</span>
      <Button
        size="sm"
        label="Retry"
        onclick={() =>
          runtime.runCommand(worklists.refreshOpenDetailEffect(), {
            operation: "retry worklist",
            safeContext: {},
            onFailure: () => {},
          })
        }
      />
    </div>
  {:else if showSummariesError}
    <div class="worklist-status" role="alert">
      <span>{worklists.getSummariesError()}</span>
      <Button
        size="sm"
        label="Retry"
        onclick={() =>
          runtime.runCommand(worklists.refreshSummariesEffect(), {
            operation: "retry worklists",
            safeContext: {},
            onFailure: () => {},
          })
        }
      />
    </div>
  {:else if showNoWorklists}
    <div class="worklist-empty">
      <EmptyState title="No worklists" description="Ask an agent connected to Forge to create one.">
        {#snippet icon()}<ListChecksIcon size={24} aria-hidden="true" />{/snippet}
      </EmptyState>
    </div>
  {:else}
    <div class="worklist-status" role="status"><Spinner size={16} />Loading worklist</div>
  {/if}
</div>

{#snippet workspaceLeafExtras(leaf: TabbedPanelLeaf)}
  {#if leaf.tabs.some((tabKey) => tabKey === "workspace" || isSessionPaneKey(tabKey))}
    {@render workspacePaneControls?.(leaf)}
  {/if}
{/snippet}

<style>
  .worklist-shell {
    flex: 1;
    min-height: 0;
    overflow: hidden;
    display: flex;
    flex-direction: column;
  }

  .worklist-undo-row {
    flex-shrink: 0;
    display: flex;
    align-items: center;
    gap: var(--space-4);
    padding: var(--space-3) var(--space-5);
    border-bottom: 1px solid var(--border-default);
    background: var(--bg-surface);
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
  }

  .worklist-detail {
    flex: 1;
    min-width: 0;
    min-height: 0;
    overflow: hidden;
    display: flex;
    flex-direction: column;
  }

  .worklist-detail-header {
    flex-shrink: 0;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-4);
    padding: var(--space-3) var(--space-5);
    border-bottom: 1px solid var(--border-default);
    background: var(--bg-surface);
    font-size: var(--font-size-sm);
    font-weight: 600;
  }

  .detail-pane-workspace-slot {
    display: flex;
    flex: 1;
    min-width: 0;
    min-height: 0;
    height: 100%;
  }

  .worklist-status {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: var(--space-4);
    flex: 1;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }

  .worklist-empty {
    flex: 1;
    display: flex;
    align-items: center;
    justify-content: center;
  }
</style>
