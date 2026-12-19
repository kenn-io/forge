<script lang="ts">
  import {
    autoReposition,
    Button,
    Chip,
    floatingPopoverStyle,
    IconButton,
    Menu,
    MenuContent,
    MenuItem,
    MenuSeparator,
    TextInput,
    type MenuAnchorPoint,
  } from "@kenn-io/kit-ui";
  import BanIcon from "@lucide/svelte/icons/ban";
  import CheckIcon from "@lucide/svelte/icons/check";
  import PencilIcon from "@lucide/svelte/icons/pencil";
  import PlusIcon from "@lucide/svelte/icons/plus";
  import Trash2Icon from "@lucide/svelte/icons/trash-2";
  import { Effect } from "effect";
  import { onDestroy, tick, untrack } from "svelte";
  import type { PinnedFilter } from "../../api/types.js";
  import type { AppExecution } from "../../app/runtime.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { getStores } from "../../context.js";
  import { pushModalFrame } from "../../stores/keyboard/modal-stack.svelte.js";
  import {
    pinnedQueryKey,
    pinnedQuerySupportsExclude,
    type PinnedQuerySurface,
  } from "../../stores/pinned-query-filters.svelte.js";
  import { settingsErrorMessage, SettingsWorkflow } from "../../stores/settings-workflow.js";
  import type { TriFilter } from "../../utils/tri-filter.js";

  interface Props {
    surface: PinnedQuerySurface;
    /** Current search input text; pre-fills the Pin query input when unsaved. */
    searchText?: string;
    /** Called after a pin is toggled, added, edited, or unpinned so the list reloads. */
    onchange?: (() => void) | undefined;
    /** Called when pinning the exact text currently in the search box so it is not duplicated. */
    onclearsearch?: (() => void) | undefined;
  }

  let {
    surface,
    searchText = "",
    onchange = undefined,
    onclearsearch = undefined,
  }: Props = $props();

  const runtime = getAppRuntime();
  const stores = getStores();
  const filters = $derived(stores.settings.getPinnedFilters?.() ?? []);
  const activeStore = stores.pinnedFilters;

  let popoverOpen = $state(false);
  let triggerEl = $state<HTMLElement | null>(null);
  let panelEl = $state<HTMLDivElement | null>(null);
  let queryInputEl = $state<HTMLInputElement | undefined>(undefined);
  let panelStyle = $state("");
  let queryDraft = $state("");
  let labelDraft = $state("");
  let editingQuery = $state<string | null>(null);
  let saving = $state(false);
  let formError = $state<string | null>(null);

  let contextMenu = $state.raw<{
    filter: PinnedFilter;
    anchor: MenuAnchorPoint;
    returnFocus: HTMLElement | undefined;
  } | null>(null);
  let contextMenuOpen = $state(false);

  const popoverFrameId = $props.id();
  let popModalFrame: (() => void) | undefined;
  let placementExecution: AppExecution<void, never> | null = null;

  onDestroy(() => {
    placementExecution?.interrupt();
    popModalFrame?.();
  });

  function chipMode(filter: PinnedFilter): TriFilter {
    return activeStore?.getState(surface, filter.query);
  }

  function chipLabel(filter: PinnedFilter, mode: TriFilter): string {
    const label = (filter.label ?? "").trim();
    if (mode === "exclude") {
      return label !== "" ? `Not ${label}` : `!${filter.query}`;
    }
    return label !== "" ? label : filter.query;
  }

  function chipTone(mode: TriFilter): "info" | "danger" | "muted" {
    if (mode === "require") return "info";
    if (mode === "exclude") return "danger";
    return "muted";
  }

  function chipAriaLabel(filter: PinnedFilter, mode: TriFilter): string {
    const name = (filter.label ?? "").trim() || filter.query;
    if (mode === "require") return `${name}: active`;
    if (mode === "exclude") return `${name}: excluded`;
    return `${name}: inactive`;
  }

  function toggleChip(filter: PinnedFilter): void {
    activeStore?.cycle(surface, filter.query);
    onchange?.();
  }

  function setChipMode(filter: PinnedFilter, mode: TriFilter): void {
    activeStore?.setState(surface, filter.query, mode);
    onchange?.();
  }

  function openContextMenu(event: MouseEvent, filter: PinnedFilter): void {
    event.preventDefault();
    const target = event.currentTarget instanceof HTMLElement
      ? (event.currentTarget.querySelector("button") ?? event.currentTarget)
      : undefined;
    contextMenu = {
      filter,
      anchor: { x: event.clientX, y: event.clientY },
      returnFocus: target ?? undefined,
    };
    contextMenuOpen = true;
  }

  function positionPopover(): void {
    if (!triggerEl || !panelEl) return;
    panelStyle = floatingPopoverStyle({
      trigger: triggerEl.getBoundingClientRect(),
      viewportWidth: window.innerWidth,
      viewportHeight: window.innerHeight,
      popoverWidth: panelEl.offsetWidth,
      popoverHeight: panelEl.offsetHeight,
      align: "end",
    });
  }

  function schedulePositionAndFocus(): void {
    placementExecution?.interrupt();
    placementExecution = runtime.runCommand(
      Effect.gen(function* () {
        yield* Effect.promise(() => tick());
        positionPopover();
        yield* Effect.promise(() => tick());
        positionPopover();
        queryInputEl?.focus();
      }),
      {
        operation: "position pinned filter popover",
        safeContext: { surface },
        onFailure: () => {},
      },
    );
  }

  function syncPopoverModalFrame(open: boolean): void {
    popModalFrame?.();
    popModalFrame = open ? pushModalFrame(popoverFrameId, []) : undefined;
  }

  function openPopoverForAdd(): void {
    editingQuery = null;
    formError = null;
    const typed = searchText.trim();
    const alreadyPinned = typed !== "" && filters.some((item) => pinnedQueryKey(item.query) === pinnedQueryKey(typed));
    queryDraft = alreadyPinned ? "" : typed;
    labelDraft = "";
    popoverOpen = true;
    syncPopoverModalFrame(true);
    schedulePositionAndFocus();
  }

  function openPopoverForEdit(filter: PinnedFilter): void {
    editingQuery = filter.query;
    formError = null;
    queryDraft = filter.query;
    labelDraft = filter.label ?? "";
    popoverOpen = true;
    syncPopoverModalFrame(true);
    schedulePositionAndFocus();
  }

  function closePopover(): void {
    if (saving) return;
    placementExecution?.interrupt();
    placementExecution = null;
    popoverOpen = false;
    syncPopoverModalFrame(false);
    editingQuery = null;
    formError = null;
  }

  function togglePopover(): void {
    if (popoverOpen) closePopover();
    else openPopoverForAdd();
  }

  function cancelEdit(): void {
    editingQuery = null;
    queryDraft = "";
    labelDraft = "";
    formError = null;
    queryInputEl?.focus();
  }

  function portalToBody(node: HTMLElement): () => void {
    document.body.appendChild(node);
    return () => node.remove();
  }

  $effect(() => {
    if (!popoverOpen) return;

    function onPointerDown(event: PointerEvent): void {
      const target = event.target as Node | null;
      if (triggerEl?.contains(target) || panelEl?.contains(target)) return;
      if (saving) return;
      closePopover();
    }
    function onKeydown(event: KeyboardEvent): void {
      if (event.key !== "Escape" || saving) return;
      event.preventDefault();
      event.stopPropagation();
      closePopover();
      triggerEl?.focus();
    }
    window.addEventListener("pointerdown", onPointerDown, true);
    window.addEventListener("keydown", onKeydown, true);
    const stopRepositioning = autoReposition(() => [panelEl], positionPopover);
    return () => {
      window.removeEventListener("pointerdown", onPointerDown, true);
      window.removeEventListener("keydown", onKeydown, true);
      stopRepositioning();
    };
  });

  function persistPinnedFilters(
    next: PinnedFilter[],
    onCommitted: (saved: PinnedFilter[]) => void,
  ): void {
    saving = true;
    formError = null;
    untrack(() => {
      runtime.runCommand(
        Effect.gen(function* () {
          const workflow = yield* SettingsWorkflow;
          const result = yield* workflow.persist(() => ({ pinned_filters: next })).pipe(
            Effect.match({
              onFailure: (failure) => ({ saved: null, message: settingsErrorMessage(failure) }),
              onSuccess: (snapshot) => ({ saved: snapshot.pinned_filters, message: null }),
            }),
          );
          yield* Effect.sync(() => {
            saving = false;
            if (result.saved === null) {
              formError = result.message ?? "Could not save pinned filters";
              return;
            }
            stores.settings.setPinnedFilters?.(result.saved);
            onCommitted(result.saved);
          });
        }),
        {
          operation: "save pinned filters",
          safeContext: { surface },
          onFailure: () => {
            saving = false;
          },
        },
      );
    });
  }

  function handleSubmit(event: SubmitEvent): void {
    event.preventDefault();
    if (saving) return;
    const query = queryDraft.trim();
    const label = labelDraft.trim();
    if (query === "") {
      formError = "Query is required";
      return;
    }

    const key = pinnedQueryKey(query);
    const previousKey = editingQuery === null ? null : pinnedQueryKey(editingQuery);
    const duplicate = filters.some(
      (item) => pinnedQueryKey(item.query) === key && (previousKey === null || pinnedQueryKey(item.query) !== previousKey),
    );
    if (duplicate) {
      formError = `Already pinned: ${query}`;
      return;
    }

    const entry: PinnedFilter = label !== "" ? { query, label } : { query };
    if (editingQuery !== null) {
      const oldQuery = editingQuery;
      const next = filters.map((item) => (pinnedQueryKey(item.query) === previousKey ? entry : item));
      persistPinnedFilters(next, () => {
        activeStore?.migrateQuery(oldQuery, query);
        editingQuery = null;
        queryDraft = "";
        labelDraft = "";
        onchange?.();
      });
      return;
    }

    const next = [...filters, entry];
    const matchedTypedSearch = searchText.trim() !== "" && pinnedQueryKey(searchText) === key;
    persistPinnedFilters(next, () => {
      activeStore?.setState(surface, query, "require");
      if (matchedTypedSearch) onclearsearch?.();
      queryDraft = "";
      labelDraft = "";
      onchange?.();
    });
  }

  function handleUnpin(filter: PinnedFilter): void {
    if (saving) return;
    const targetKey = pinnedQueryKey(filter.query);
    const next = filters.filter((item) => pinnedQueryKey(item.query) !== targetKey);
    persistPinnedFilters(next, () => {
      activeStore?.removeQuery(filter.query);
      if (editingQuery !== null && pinnedQueryKey(editingQuery) === targetKey) {
        editingQuery = null;
        queryDraft = "";
        labelDraft = "";
      }
      onchange?.();
    });
  }
</script>

<div class="pinned-strip" data-testid={`pinned-filter-strip-${surface}`}>
  <div class="pinned-strip__chips">
    {#if filters.length === 0}
      <span class="pinned-strip__empty">No pinned filters</span>
    {:else}
      {#each filters as filter (pinnedQueryKey(filter.query))}
        {@const mode = chipMode(filter)}
        {@const label = chipLabel(filter, mode)}
        {@const isRawQuery = (filter.label ?? "").trim() === ""}
        <!-- svelte-ignore a11y_no_static_element_interactions -->
        <span
          class="pinned-strip__chip-slot"
          oncontextmenu={(event) => openContextMenu(event, filter)}
        >
          <Chip
            size="sm"
            tone={chipTone(mode)}
            dot={mode !== undefined}
            interactive
            uppercase={false}
            title={filter.query}
            ariaLabel={chipAriaLabel(filter, mode)}
            class={[
              "pinned-strip__chip",
              isRawQuery && "pinned-strip__chip--mono",
            ].filter(Boolean).join(" ")}
            onclick={() => toggleChip(filter)}
          >
            {#if mode === "exclude"}
              <span class="pinned-strip__excluded-label">{label}</span>
            {:else}
              {label}
            {/if}
          </Chip>
        </span>
      {/each}
    {/if}
  </div>

  <div class="pinned-strip__rail" bind:this={triggerEl}>
    <IconButton
      size="sm"
      ariaLabel="Pin filter"
      title="Pin filter"
      ariaExpanded={popoverOpen}
      onclick={togglePopover}
    >
      <PlusIcon size={13} strokeWidth={2.2} aria-hidden="true" />
    </IconButton>
  </div>
</div>

{#if popoverOpen}
  <div
    bind:this={panelEl}
    class="pinned-popover kit-popover-card"
    style={panelStyle}
    role="dialog"
    aria-label="Pinned filters"
    {@attach portalToBody}
  >
    <div class="pinned-popover__heading">{editingQuery !== null ? "Edit pin" : "Pin query"}</div>
    <form class="pinned-popover__form" onsubmit={handleSubmit}>
      <TextInput
        bind:value={queryDraft}
        bind:inputEl={queryInputEl}
        size="sm"
        block
        placeholder="e.g. @acme or !@dependabot[bot]"
        ariaLabel="Filter query"
        disabled={saving}
      />
      <div class="pinned-popover__row">
        <TextInput
          bind:value={labelDraft}
          size="sm"
          block
          placeholder="Label (optional)"
          ariaLabel="Filter label"
          disabled={saving}
        />
        <Button
          size="sm"
          tone="info"
          surface="solid"
          type="submit"
          label={editingQuery !== null ? "Save" : "Pin"}
          disabled={saving || queryDraft.trim() === ""}
        />
        {#if editingQuery !== null}
          <Button size="sm" type="button" label="Cancel" disabled={saving} onclick={cancelEdit} />
        {/if}
      </div>
      {#if formError}
        <p class="pinned-popover__error" role="alert">{formError}</p>
      {/if}
    </form>

    {#if filters.length > 0}
      <div class="pinned-popover__divider"></div>
      <div class="pinned-popover__heading">Pinned ({filters.length})</div>
      <div class="pinned-popover__list">
        {#each filters as filter (pinnedQueryKey(filter.query))}
          {@const displayLabel = (filter.label ?? "").trim()}
          <div class="pinned-popover__item">
            <div class="pinned-popover__item-text">
              <span class={["pinned-popover__item-name", displayLabel === "" && "pinned-popover__item-name--mono"]}>
                {displayLabel !== "" ? displayLabel : filter.query}
              </span>
              {#if displayLabel !== ""}
                <span class="pinned-popover__item-query">{filter.query}</span>
              {/if}
            </div>
            <div class="pinned-popover__item-actions">
              <IconButton
                size="sm"
                ariaLabel={`Edit ${displayLabel || filter.query}`}
                title="Edit"
                disabled={saving}
                onclick={() => openPopoverForEdit(filter)}
              >
                <PencilIcon size={12} aria-hidden="true" />
              </IconButton>
              <IconButton
                size="sm"
                tone="danger"
                ariaLabel={`Unpin ${displayLabel || filter.query}`}
                title="Unpin"
                disabled={saving}
                onclick={() => handleUnpin(filter)}
              >
                <Trash2Icon size={12} aria-hidden="true" />
              </IconButton>
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </div>
{/if}

<Menu
  bind:open={contextMenuOpen}
  anchor={contextMenu?.anchor}
  returnFocus={contextMenu?.returnFocus}
>
  <MenuContent
    ariaLabel={contextMenu ? `Pinned filter actions for ${contextMenu.filter.label || contextMenu.filter.query}` : "Pinned filter actions"}
  >
    {#if contextMenu}
      {@const target = contextMenu.filter}
      {@const mode = chipMode(target)}
      <MenuItem onselect={() => openPopoverForEdit(target)}>
        {#snippet icon()}<PencilIcon size={14} />{/snippet}
        Edit pin…
      </MenuItem>
      {#if pinnedQuerySupportsExclude(target.query)}
        {#if mode === "exclude"}
          <MenuItem onselect={() => setChipMode(target, "require")}>
            {#snippet icon()}<CheckIcon size={14} />{/snippet}
            Require {target.query}
          </MenuItem>
        {:else}
          <MenuItem onselect={() => setChipMode(target, "exclude")}>
            {#snippet icon()}<BanIcon size={14} />{/snippet}
            Exclude !{target.query}
          </MenuItem>
        {/if}
      {/if}
      <MenuSeparator />
      <MenuItem tone="danger" disabled={saving} onselect={() => handleUnpin(target)}>
        {#snippet icon()}<Trash2Icon size={14} />{/snippet}
        Unpin
      </MenuItem>
    {/if}
  </MenuContent>
</Menu>

<style>
  .pinned-strip {
    display: flex;
    align-items: flex-start;
    gap: var(--space-2);
    padding: var(--space-1) var(--space-3);
    border-bottom: 1px solid var(--border-muted);
    background: var(--bg-surface);
    flex-shrink: 0;
  }

  .pinned-strip__chips {
    flex: 1;
    min-width: 0;
    display: flex;
    align-items: center;
    gap: var(--space-1);
    flex-wrap: wrap;
    min-height: 22px;
  }

  .pinned-strip__empty {
    font-size: var(--font-size-xs);
    color: var(--text-muted);
  }

  .pinned-strip__chip-slot {
    display: inline-flex;
    max-width: 100%;
  }

  .pinned-strip__chip-slot :global(.pinned-strip__chip--mono) {
    font-family: var(--font-mono);
  }

  .pinned-strip__excluded-label {
    text-decoration: line-through;
  }

  .pinned-strip__rail {
    display: flex;
    align-items: center;
    flex-shrink: 0;
    padding-left: var(--space-2);
    border-left: 1px solid var(--border-muted);
    align-self: stretch;
  }

  .pinned-popover {
    position: fixed;
    z-index: var(--z-popover, 1000);
    width: 280px;
    max-width: calc(100vw - 16px);
    padding: var(--space-3);
    display: flex;
    flex-direction: column;
    gap: var(--space-2);
  }

  .pinned-popover__heading {
    font-size: var(--font-size-xs);
    font-weight: 600;
    color: var(--text-muted);
  }

  .pinned-popover__form {
    display: flex;
    flex-direction: column;
    gap: var(--space-2);
  }

  .pinned-popover__row {
    display: flex;
    align-items: center;
    gap: var(--space-2);
  }

  .pinned-popover__error {
    font-size: var(--font-size-xs);
    color: var(--accent-red);
  }

  .pinned-popover__divider {
    height: 1px;
    background: var(--border-muted);
  }

  .pinned-popover__list {
    display: flex;
    flex-direction: column;
    gap: var(--space-1);
    max-height: 220px;
    overflow-y: auto;
  }

  .pinned-popover__item {
    display: flex;
    align-items: center;
    gap: var(--space-2);
    padding: var(--space-1);
    border-radius: var(--radius-sm, 4px);
  }

  .pinned-popover__item:hover {
    background: var(--bg-surface-hover);
  }

  .pinned-popover__item-text {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 2px;
  }

  .pinned-popover__item-name {
    font-size: var(--font-size-xs);
    color: var(--text-primary);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .pinned-popover__item-name--mono {
    font-family: var(--font-mono);
  }

  .pinned-popover__item-query {
    font-family: var(--font-mono);
    font-size: var(--font-size-2xs);
    color: var(--text-muted);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .pinned-popover__item-actions {
    display: flex;
    align-items: center;
    gap: var(--space-1);
    flex-shrink: 0;
  }
</style>
