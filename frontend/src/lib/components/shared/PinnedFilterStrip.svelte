<script lang="ts">
  import {
    autoReposition,
    Button,
    Chip,
    dismissable,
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
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { getStores } from "../../context.js";
  import { showFlash } from "../../stores/flash.svelte.js";
  import { pushModalFrame } from "../../stores/keyboard/modal-stack.svelte.js";
  import {
    pinnedQueryKey,
    pinnedQuerySupportsExclude,
    validatePinnedQueryInput,
    type PinnedQuerySurface,
  } from "../../stores/pinned-query-filters.svelte.js";
  import { settingsErrorMessage, SettingsWorkflow } from "../../stores/settings-workflow.js";
  import type { TriFilter } from "../../utils/tri-filter.js";
  import PhoneModal from "./PhoneModal.svelte";

  interface Props {
    surface: PinnedQuerySurface;
    searchText?: string;
    phone?: boolean;
    onchange?: (() => void) | undefined;
    onclearsearch?: (() => void) | undefined;
  }

  let { surface, searchText = "", phone = false, onchange, onclearsearch }: Props = $props();

  const runtime = getAppRuntime();
  const stores = getStores();
  const filters = $derived(stores.settings?.getPinnedFilters?.() ?? []);
  const canEdit = $derived(stores.settings?.isPinnedFiltersReady?.() ?? false);
  const activeStore = stores.pinnedFilters;
  const popoverFrameId = $props.id();
  let mounted = true;
  onDestroy(() => {
    mounted = false;
  });

  let triggerEl = $state<HTMLElement | null>(null);
  let queryInputEl = $state<HTMLInputElement | undefined>(undefined);
  let popover = $state<{ query: string; label: string; editing: string | null } | null>(null);
  let localSaving = $state(false);
  const saving = $derived(activeStore ? activeStore.isSaving() : localSaving);
  const setSaving = (value: boolean) => {
    if (activeStore) activeStore.setSaving(value);
    else localSaving = value;
  };
  let formError = $state<string | null>(null);
  let contextMenu = $state.raw<{ filter: PinnedFilter; anchor: MenuAnchorPoint; returnFocus?: HTMLElement } | null>(
    null,
  );
  let contextMenuOpen = $state(false);

  function focusQueryInput(): void {
    void tick().then(() => queryInputEl?.focus());
  }

  function resetForm(focus = false): void {
    formError = null;
    popover = { query: "", label: "", editing: null };
    if (focus) focusQueryInput();
  }

  function openPopover(edit?: PinnedFilter): void {
    if (!canEdit || saving) return;
    const wasOpen = popover !== null;
    formError = null;
    if (edit) {
      popover = { query: edit.query, label: edit.label ?? "", editing: edit.query };
      if (wasOpen) focusQueryInput();
      return;
    }
    const typed = searchText.trim();
    const prefill = typed && !filters.some((item) => pinnedQueryKey(item.query) === pinnedQueryKey(typed)) ? typed : "";
    popover = { query: prefill, label: "", editing: null };
    if (wasOpen) focusQueryInput();
  }

  function closePopover(): void {
    if (saving) return;
    popover = null;
    formError = null;
  }

  function mountPopover(node: HTMLElement): () => void {
    document.body.appendChild(node);
    const position = () => {
      if (!triggerEl) return;
      node.style.cssText = floatingPopoverStyle({
        trigger: triggerEl.getBoundingClientRect(),
        viewportWidth: window.innerWidth,
        viewportHeight: window.innerHeight,
        popoverWidth: node.offsetWidth,
        popoverHeight: node.offsetHeight,
        align: "end",
      });
    };
    position();
    const cleanups = [
      autoReposition(() => [triggerEl, node], position),
      dismissable({
        owners: () => [triggerEl, node],
        dismiss: closePopover,
        escapeFocus: () => triggerEl?.querySelector<HTMLElement>("button") ?? triggerEl,
      }),
      untrack(() => pushModalFrame(popoverFrameId, [])),
      () => node.remove(),
    ];
    return () => cleanups.forEach((cleanup) => cleanup());
  }

  function persist(next: PinnedFilter[], onCommitted: () => void): void {
    setSaving(true);
    formError = null;
    runtime.runCommand(
      SettingsWorkflow.pipe(
        Effect.flatMap((workflow) => workflow.persist(() => ({ pinned_filters: next }))),
        Effect.match({
          onFailure: (failure) => {
            const message = settingsErrorMessage(failure);
            if (mounted) formError = message;
            else showFlash(message, { tone: "danger" });
          },
          onSuccess: (snapshot) => {
            stores.settings?.setPinnedFilters?.(snapshot.pinned_filters, snapshot.provider_settings_loaded);
            onCommitted();
          },
        }),
        Effect.ensuring(
          Effect.sync(() => {
            setSaving(false);
          }),
        ),
      ),
      { operation: "save pinned filters", safeContext: { surface }, onFailure: () => {} },
    );
  }

  function handleSubmit(event: SubmitEvent): void {
    event.preventDefault();
    if (saving || !canEdit || !popover) return;
    const query = popover.query.trim();
    const label = popover.label.trim();
    const validationError = validatePinnedQueryInput(query);
    if (validationError) {
      formError = validationError;
      return;
    }
    const key = pinnedQueryKey(query);
    const prevKey = popover.editing ? pinnedQueryKey(popover.editing) : null;
    if (filters.some((item) => pinnedQueryKey(item.query) === key && pinnedQueryKey(item.query) !== prevKey)) {
      formError = `Already pinned: ${query}`;
      return;
    }
    const entry: PinnedFilter = label ? { query, label } : { query };
    const oldQuery = popover.editing;
    const targetSurface = surface;
    const next = prevKey
      ? filters.map((item) => (pinnedQueryKey(item.query) === prevKey ? entry : item))
      : [...filters, entry];
    const matchedTyped = oldQuery === null && searchText.trim() !== "" && pinnedQueryKey(searchText) === key;
    persist(next, () => {
      if (oldQuery !== null) activeStore?.migrateQuery(oldQuery, query);
      else {
        activeStore?.setState(targetSurface, query, "require");
        if (mounted && matchedTyped && pinnedQueryKey(searchText) === key) onclearsearch?.();
      }
      if (!mounted) return;
      if (popover) resetForm(true);
      onchange?.();
    });
  }

  function handleUnpin(filter: PinnedFilter): void {
    if (saving || !canEdit) return;
    const key = pinnedQueryKey(filter.query);
    persist(
      filters.filter((item) => pinnedQueryKey(item.query) !== key),
      () => {
        activeStore?.removeQuery(filter.query);
        if (!mounted) return;
        if (popover?.editing && pinnedQueryKey(popover.editing) === key) resetForm(true);
        else if (popover) focusQueryInput();
        onchange?.();
      },
    );
  }

  function openContextMenu(event: MouseEvent, filter: PinnedFilter): void {
    event.preventDefault();
    formError = null;
    const target = event.currentTarget instanceof HTMLElement ? event.currentTarget : undefined;
    const returnFocus = target?.querySelector<HTMLElement>("button") ?? target;
    contextMenu = {
      filter,
      anchor: { x: event.clientX, y: event.clientY },
      ...(returnFocus ? { returnFocus } : {}),
    };
    contextMenuOpen = true;
  }

  function formatChip(filter: PinnedFilter, mode: TriFilter) {
    const label = (filter.label ?? "").trim();
    const name = label || filter.query;
    const text = mode === "exclude" ? (label ? `Not ${label}` : `!${filter.query}`) : name;
    const state = mode === "require" ? "active" : mode === "exclude" ? "excluded" : "inactive";
    const tone = (mode === "require" ? "info" : mode === "exclude" ? "danger" : "neutral") as
      | "info"
      | "danger"
      | "neutral";
    return { text, aria: `${name}: ${state}`, tone, mono: !label };
  }
</script>

<div class="pinned-strip" class:pinned-strip--phone={phone} data-testid={`pinned-filter-strip-${surface}`}>
  <div class="pinned-strip__main">
    <div class="pinned-strip__chips">
      {#if filters.length === 0}
        <span class="pinned-muted">No pinned filters</span>
      {:else}
        {#each filters as filter (pinnedQueryKey(filter.query))}
          {@const mode = activeStore?.getState(surface, filter.query)}
          {@const chip = formatChip(filter, mode)}
          <!-- svelte-ignore a11y_no_static_element_interactions -->
          <span class="pinned-strip__slot" oncontextmenu={(event) => openContextMenu(event, filter)}>
            <Chip
              size={phone ? "md" : "sm"}
              tone={chip.tone}
              dot={mode !== undefined}
              interactive
              uppercase={false}
              title={filter.query}
              ariaLabel={chip.aria}
              class={chip.mono ? "pinned-mono" : ""}
              onclick={() => {
                formError = null;
                activeStore?.cycle(surface, filter.query);
                onchange?.();
              }}
            >
              <span class:pinned-excluded={mode === "exclude"}>{chip.text}</span>
            </Chip>
          </span>
        {/each}
      {/if}
    </div>
    {#if formError && !popover}
      <p class="pinned-popover__error" role="alert">{formError}</p>
    {/if}
  </div>

  <div class="pinned-strip__rail" bind:this={triggerEl}>
    <IconButton
      size={phone ? "md" : "sm"}
      ariaLabel="Pin filter"
      title={canEdit ? "Pin filter" : "Settings are unavailable"}
      ariaExpanded={popover !== null}
      disabled={!canEdit || saving}
      onclick={() => (popover ? closePopover() : openPopover())}
    >
      <PlusIcon size={phone ? 16 : 13} strokeWidth={2.2} aria-hidden="true" />
    </IconButton>
  </div>
</div>

{#snippet managerBody()}
  {#if popover}
    <div class="pinned-col" class:pinned-manager--phone={phone}>
      {#if !phone}
        <strong class="pinned-muted">{popover.editing !== null ? "Edit pin" : "Pin query"}</strong>
      {/if}
      <form class="pinned-col" onsubmit={handleSubmit}>
        <TextInput
          bind:value={popover.query}
          bind:inputEl={queryInputEl}
          size={phone ? "md" : "sm"}
          block
          autofocus
          placeholder="e.g. @acme or !@dependabot[bot]"
          ariaLabel="Filter query"
          disabled={saving}
        />
        <div class="pinned-row">
          <TextInput
            bind:value={popover.label}
            size={phone ? "md" : "sm"}
            block
            placeholder="Label (optional)"
            ariaLabel="Filter label"
            disabled={saving}
          />
          <Button
            size={phone ? "md" : "sm"}
            tone="info"
            surface="solid"
            type="submit"
            label={popover.editing !== null ? "Save" : "Pin"}
            disabled={saving || popover.query.trim() === ""}
          />
          {#if popover.editing !== null}
            <Button
              size={phone ? "md" : "sm"}
              type="button"
              label="Cancel"
              disabled={saving}
              onclick={() => resetForm(true)}
            />
          {/if}
        </div>
        {#if formError}
          <p class="pinned-popover__error" role="alert">{formError}</p>
        {/if}
      </form>

      {#if filters.length > 0}
        <div class="pinned-col pinned-popover__section">
          <strong class="pinned-muted">Pinned ({filters.length})</strong>
          <div class="pinned-col pinned-popover__list">
            {#each filters as filter (pinnedQueryKey(filter.query))}
              {@const display = (filter.label ?? "").trim()}
              <div class="pinned-row pinned-popover__item">
                <div class="pinned-col pinned-popover__text">
                  <span class={["pinned-popover__name", !display && "pinned-mono"]}>{display || filter.query}</span>
                  {#if display}
                    <span class="pinned-mono pinned-muted pinned-popover__query">{filter.query}</span>
                  {/if}
                </div>
                <IconButton
                  size={phone ? "md" : "sm"}
                  ariaLabel={`Edit ${display || filter.query}`}
                  title="Edit"
                  disabled={saving || !canEdit}
                  onclick={() => openPopover(filter)}
                >
                  <PencilIcon size={phone ? 15 : 12} aria-hidden="true" />
                </IconButton>
                <IconButton
                  size={phone ? "md" : "sm"}
                  tone="danger"
                  ariaLabel={`Unpin ${display || filter.query}`}
                  title="Unpin"
                  disabled={saving || !canEdit}
                  onclick={() => handleUnpin(filter)}
                >
                  <Trash2Icon size={phone ? 15 : 12} aria-hidden="true" />
                </IconButton>
              </div>
            {/each}
          </div>
        </div>
      {/if}
    </div>
  {/if}
{/snippet}

{#if popover}
  {#if phone}
    <PhoneModal
      title={popover.editing !== null ? "Edit pin" : "Pinned filters"}
      ariaLabel="Pinned filters"
      frameId={popoverFrameId}
      showClose
      onClose={closePopover}
      onRouteChange={() => {
        popover = null;
        formError = null;
      }}
    >
      {@render managerBody()}
    </PhoneModal>
  {:else}
    <!-- kit-ui-check-ignore: several controls open it, and phones show the same form in a dialog -->
    <div class="pinned-popover kit-popover-card" role="dialog"
      aria-label="Pinned filters"
      {@attach mountPopover}
    >
      {@render managerBody()}
    </div>
  {/if}
{/if}

<Menu bind:open={contextMenuOpen} anchor={contextMenu?.anchor} returnFocus={contextMenu?.returnFocus}>
  <MenuContent
    ariaLabel={contextMenu
      ? `Pinned filter actions for ${contextMenu.filter.label || contextMenu.filter.query}`
      : "Pinned filter actions"}
  >
    {#if contextMenu}
      {@const target = contextMenu.filter}
      {@const excluded = activeStore?.getState(surface, target.query) === "exclude"}
      <MenuItem disabled={saving || !canEdit} onselect={() => openPopover(target)}>
        {#snippet icon()}<PencilIcon size={14} />{/snippet}
        Edit pin…
      </MenuItem>
      {#if pinnedQuerySupportsExclude(target.query)}
        <MenuItem
          onselect={() => {
            activeStore?.setState(surface, target.query, excluded ? "require" : "exclude");
            onchange?.();
          }}
        >
          {#snippet icon()}
            {#if excluded}
              <CheckIcon size={14} />
            {:else}
              <BanIcon size={14} />
            {/if}
          {/snippet}
          {excluded ? `Require ${target.query}` : `Exclude !${target.query}`}
        </MenuItem>
      {/if}
      <MenuSeparator />
      <MenuItem tone="danger" disabled={saving || !canEdit} onselect={() => handleUnpin(target)}>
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

  .pinned-strip__main {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: var(--space-1);
  }

  .pinned-strip__chips {
    display: flex;
    align-items: center;
    align-content: flex-start;
    gap: var(--space-1);
    flex-wrap: wrap;
    min-height: 22px;
    max-height: min(6rem, 25vh);
    overflow-y: auto;
  }

  .pinned-strip__slot {
    display: inline-flex;
    max-width: 100%;
  }

  .pinned-strip__slot :global(.kit-chip) {
    max-width: 100%;
    min-width: 0;
  }

  .pinned-strip--phone {
    align-items: center;
    padding: var(--space-2) var(--space-3);
  }

  .pinned-strip--phone .pinned-strip__chips {
    min-height: 32px;
    gap: var(--space-2);
  }

  .pinned-strip--phone .pinned-strip__slot :global(.kit-chip) {
    min-height: 32px;
  }

  .pinned-strip--phone .pinned-strip__rail :global(.kit-icon-button) {
    min-width: var(--mobile-chrome-hit-target);
    min-height: var(--mobile-chrome-hit-target);
  }

  .pinned-manager--phone {
    --kit-control-height: var(--mobile-chrome-hit-target);
  }

  .pinned-manager--phone :global(.kit-text-input) {
    font-size: var(--font-size-touch-field);
  }

  .pinned-manager--phone :global(.kit-button),
  .pinned-manager--phone :global(.kit-icon-button) {
    min-width: var(--mobile-chrome-hit-target);
    min-height: var(--mobile-chrome-hit-target);
  }

  .pinned-strip__rail {
    display: flex;
    align-items: center;
    flex-shrink: 0;
    padding-left: var(--space-2);
    border-left: 1px solid var(--border-muted);
    align-self: stretch;
  }

  .pinned-muted {
    font-size: var(--font-size-xs);
    color: var(--text-muted);
  }

  .pinned-strip__slot :global(.pinned-mono),
  .pinned-mono {
    font-family: var(--font-mono);
  }

  .pinned-excluded {
    text-decoration: line-through;
  }

  .pinned-col {
    display: flex;
    flex-direction: column;
    gap: var(--space-2);
  }

  .pinned-row {
    display: flex;
    align-items: center;
    gap: var(--space-2);
  }

  .pinned-popover {
    position: fixed;
    z-index: var(--z-popover, 1000);
    width: 280px;
    max-width: calc(100vw - 16px);
    padding: var(--space-3);
  }

  .pinned-popover__section {
    padding-top: var(--space-2);
    border-top: 1px solid var(--border-muted);
  }

  .pinned-popover__error {
    font-size: var(--font-size-xs);
    color: var(--accent-red);
  }

  .pinned-popover__list {
    gap: var(--space-1);
    max-height: 220px;
    overflow-y: auto;
  }

  .pinned-popover__item {
    padding: var(--space-1);
    border-radius: var(--radius-sm, 4px);
    &:hover {
      background: var(--bg-surface-hover);
    }
  }

  .pinned-popover__text {
    flex: 1;
    min-width: 0;
    gap: 2px;
    & > span {
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
    }
  }

  .pinned-popover__name {
    font-size: var(--font-size-xs);
    color: var(--text-primary);
  }

  .pinned-popover__query {
    font-size: var(--font-size-2xs);
  }
</style>
