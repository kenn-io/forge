<script lang="ts">
  import {
    autoReposition,
    Button,
    HarnessIcon,
    Menu,
    MenuContent,
    MenuItem,
    MenuTrigger,
    dismissable,
    floatingPopoverStyle,
  } from "@kenn-io/kit-ui";
  import ChevronDownIcon from "@lucide/svelte/icons/chevron-down";
  import PackagePlusIcon from "@lucide/svelte/icons/package-plus";
  import ZapIcon from "@lucide/svelte/icons/zap";
  import { launchTargetHarness } from "../terminal/agentHarness";
  import { launchTargetWorksOnRemoteHost } from "../terminal/launchTargets";
  import LaunchTargetName from "../terminal/LaunchTargetName.svelte";
  import { Effect } from "effect";
  import { tick, type Snippet } from "svelte";
  import type { LaunchTarget, QuickAction } from "../../api/types.js";
  import type { AppExecution } from "../../app/runtime.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import {
    quickActionDetail,
    quickActionDisabledReason as quickActionUnavailableReason,
    quickActionKey,
    quickActionTarget as findQuickActionTarget,
    sortQuickActionsByLabel,
  } from "../../stores/workspace-quick-actions.js";

  interface Props {
    label: string;
    busyLabel?: string;
    launchTargets: LaunchTarget[];
    /**
     * This Forge's launch targets, which decide what quick actions can run
     * here. Defaults to launchTargets. For a workspace on another machine,
     * pass them once launchTargets hold that machine's own list, which then
     * decides; leave them out while it is unknown.
     */
    quickActionTargets?: LaunchTarget[] | undefined;
    busy?: boolean;
    disabled?: boolean;
    disabledReason?: string;
    descriptionId?: string;
    surface?: "soft" | "solid";
    size?: "sm" | "md";
    primaryType?: "button" | "submit";
    /** Create the workspace, launching `targetKey` when given; the launch menu renders only with this. */
    onCreate?: (targetKey?: string) => void;
    /** Configured quick actions; the lightning segment renders only when non-empty. */
    quickActions?: QuickAction[];
    /** Create the workspace, launch the action's agent, and deliver its prompt. */
    onQuickAction?: (action: QuickAction) => void;
    /**
     * The caller's control for a workspace that already exists, in place of
     * Create. Give it the `create-primary` class so it joins the menu segments.
     * The menus then launch into that workspace and say so.
     */
    primary?: Snippet;
    /** A session launch is starting: the launch menu waits for it, quick actions do not. */
    launchBusy?: boolean;
    /** The workspace runs on another machine, which checks its own agents. */
    remoteHost?: boolean;
  }

  let {
    label,
    busyLabel = "Creating…",
    launchTargets,
    quickActionTargets,
    busy = false,
    disabled = false,
    disabledReason = "",
    descriptionId = "",
    surface = "soft",
    size = "md",
    primaryType = "button",
    onCreate,
    quickActions = [],
    onQuickAction,
    primary,
    launchBusy = false,
    remoteHost = false,
  }: Props = $props();
  const runtime = getAppRuntime();

  let open = $state(false);
  let agentMenuOpen = $state(false);
  let root = $state<HTMLDivElement>();
  let trigger = $state<HTMLButtonElement>();
  let menu = $state<HTMLUListElement>();
  let menuStyle = $state("");
  let openExecution: AppExecution<void, never> | null = null;
  const agentTargets = $derived(
    launchTargets
      .filter(
        (target) =>
          (target.kind === "agent" || target.kind === "acp" || target.kind === "t3code") &&
          target.available &&
          (!remoteHost || launchTargetWorksOnRemoteHost(target)),
      )
      .sort((a, b) => a.label.localeCompare(b.label, undefined, { sensitivity: "accent" })),
  );
  const blocked = $derived(disabled || busy);
  const showQuickActions = $derived(quickActions.length > 0 && onQuickAction !== undefined);
  const sortedQuickActions = $derived(sortQuickActionsByLabel(quickActions, launchTargets));
  const quickActionsTitle = $derived(
    primary ? "Launch an agent and send a preset prompt" : "Create, launch an agent, and send a preset prompt",
  );
  const launchMenuLabel = $derived(primary ? "Launch an agent" : `${label} options`);
  const launchMenuTitle = $derived(primary ? "Launch an agent" : "Create and launch an agent");

  // The workspace's own targets decide when they name the action's agent.
  // quickActionTargets covers agents the launch list leaves out, such as T3
  // Code on another machine.
  function quickActionTargetsFor(action: QuickAction): LaunchTarget[] {
    if (!quickActionTargets || findQuickActionTarget(action, launchTargets)) return launchTargets;
    return quickActionTargets;
  }

  // For a workspace on another machine, launchTargets are that machine's own
  // when quickActionTargets come along, and they decide, including T3 Code it
  // marks unavailable there. Without them, this Forge's agents say nothing
  // about the other machine's, which may give a key another agent, so that
  // machine checks its own.
  function quickActionDisabledReason(action: QuickAction): string {
    if (!remoteHost) return quickActionUnavailableReason(action, quickActionTargetsFor(action));
    if (quickActionTargets === undefined) return "";
    return quickActionUnavailableReason(action, launchTargets);
  }

  function enabledItems(): HTMLButtonElement[] {
    return Array.from(menu?.querySelectorAll<HTMLButtonElement>('[role="menuitem"]:not(:disabled)') ?? []);
  }

  function position(): void {
    if (!trigger || !menu) return;
    menuStyle = floatingPopoverStyle({
      trigger: trigger.getBoundingClientRect(),
      viewportWidth: window.innerWidth,
      viewportHeight: window.innerHeight,
      popoverWidth: menu.offsetWidth,
      popoverHeight: menu.offsetHeight,
      align: "start",
      triggerGap: 2,
    });
  }

  function openMenu(): void {
    if (blocked || !showQuickActions) return;
    agentMenuOpen = false;
    trigger = root?.querySelector<HTMLButtonElement>(".create-quick-actions-button") ?? undefined;
    openExecution?.interrupt();
    open = true;
    openExecution = runtime.runCommand(
      Effect.promise(() => tick()).pipe(
        Effect.andThen(
          Effect.sync(() => {
            position();
            enabledItems()[0]?.focus();
          }),
        ),
      ),
      {
        operation: "open workspace launch menu",
        safeContext: {},
        onFailure: () => {},
      },
    );
  }

  function closeMenu(): void {
    openExecution?.interrupt();
    openExecution = null;
    open = false;
  }

  function portalMenu(node: HTMLElement): () => void {
    const host = root?.closest<HTMLElement>(".kit-modal-panel") ?? document.body;
    host.appendChild(node);
    return () => node.remove();
  }

  function optionsButton(node: HTMLElement): () => void {
    const button = node.querySelector<HTMLButtonElement>(".create-quick-actions-button");
    if (!button) return () => {};
    button.setAttribute("aria-haspopup", "menu");
    function handle(event: KeyboardEvent): void {
      if (event.key === "ArrowDown") {
        event.preventDefault();
        void openMenu();
      } else if (event.key === "Tab" && open) {
        closeMenu();
      }
    }
    button.addEventListener("keydown", handle);
    return () => button.removeEventListener("keydown", handle);
  }

  function selectQuickAction(action: QuickAction): void {
    closeMenu();
    onQuickAction?.(action);
  }

  function handleItemKeydown(event: KeyboardEvent): void {
    const items = enabledItems();
    const current = items.indexOf(event.currentTarget as HTMLButtonElement);
    let next = current;
    if (event.key === "Enter" || event.key === " ") {
      event.preventDefault();
      (event.currentTarget as HTMLButtonElement).click();
      return;
    }
    if (event.key === "ArrowDown") next = (current + 1) % items.length;
    else if (event.key === "ArrowUp") next = (current - 1 + items.length) % items.length;
    else if (event.key === "Home") next = 0;
    else if (event.key === "End") next = items.length - 1;
    else if (event.key === "Tab") {
      closeMenu();
      return;
    } else {
      return;
    }
    event.preventDefault();
    items[next]?.focus();
  }

  $effect(() => {
    if (!open) return;

    function dismissPointerDown(event: PointerEvent): void {
      const target = event.target;
      if (!(target instanceof Node)) return;
      if (root?.contains(target) || menu?.contains(target)) return;
      closeMenu();
    }

    const cleanups = [
      dismissable({
        owners: () => [root, menu],
        dismiss: closeMenu,
        escapeFocus: () => trigger,
      }),
      autoReposition(() => [menu], position),
    ];
    document.addEventListener("pointerdown", dismissPointerDown);
    return () => {
      cleanups.forEach((cleanup) => cleanup());
      document.removeEventListener("pointerdown", dismissPointerDown);
    };
  });

  $effect(() => {
    if (blocked) {
      open = false;
      agentMenuOpen = false;
    }
  });
</script>

<div class="workspace-create-split workspace-create-split--{size}" bind:this={root}>
  {#if primary}
    {@render primary()}
  {:else}
    <Button
      type={primaryType}
      class="create-primary"
      tone="info"
      {surface}
      {size}
      ariaLabel={busy ? busyLabel : label}
      ariaDescribedby={descriptionId || undefined}
      title={disabledReason || label}
      disabled={blocked}
      onclick={() => {
        if (primaryType === "button") onCreate?.(undefined);
      }}
      label={busy ? busyLabel : label}
    >
      <PackagePlusIcon size="14" strokeWidth="2.2" aria-hidden="true" />
    </Button>
  {/if}
  {#if showQuickActions}
    <span class="create-options create-quick-actions" {@attach optionsButton}>
      <Button
        surface={surface === "solid" ? "solid" : "soft"}
        tone="info"
        {size}
        class="create-options-button create-quick-actions-button"
        ariaLabel="Quick actions"
        title={disabledReason || quickActionsTitle}
        ariaExpanded={open}
        disabled={blocked}
        onclick={() => {
          if (open) closeMenu();
          else void openMenu();
        }}
      >
        <ZapIcon size="12" strokeWidth="2.2" aria-hidden="true" />
      </Button>
    </span>
  {/if}
  {#if onCreate}
    <Menu
      bind:open={agentMenuOpen}
      align="end"
      class="agent-create-menu"
      onopenchange={(next) => {
        if (next) closeMenu();
      }}
    >
      <MenuTrigger
        ariaLabel={launchMenuLabel}
        title={disabledReason || launchMenuTitle}
        disabled={blocked || launchBusy || agentTargets.length === 0}
      >
        {#snippet child({ attachment })}
          <span
            class="create-options"
            {@attach (node) => {
              const button = node.querySelector("button");
              if (button) return attachment(button);
            }}
          >
            <Button
              surface={surface === "solid" ? "solid" : "soft"}
              tone="info"
              {size}
              class="create-options-button create-agent-options-button"
              ariaLabel={launchMenuLabel}
              ariaExpanded={agentMenuOpen}
              disabled={blocked || launchBusy || agentTargets.length === 0}
            >
              <ChevronDownIcon size="12" strokeWidth="2" aria-hidden="true" />
            </Button>
          </span>
        {/snippet}
      </MenuTrigger>
      {#if agentMenuOpen}
        <div
          {@attach (node) => {
            const content = node.querySelector<HTMLElement>('[role="menu"]');
            return content ? portalMenu(content) : undefined;
          }}
        >
          <MenuContent ariaLabel={primary ? "Launch an agent" : "Create and launch"}>
            {#each agentTargets as target (target.key)}
              <MenuItem onselect={() => onCreate?.(target.key)} textValue={target.label}>
                {#snippet icon()}
                  {@const harness = launchTargetHarness(target)}
                  {#if harness}<HarnessIcon {harness} size={12} decorative />{/if}
                {/snippet}
                {target.label}
              </MenuItem>
            {/each}
          </MenuContent>
        </div>
      {/if}
    </Menu>
  {/if}
  {#if open}
    <ul
      bind:this={menu}
      class="create-menu create-menu--quick kit-popover-card"
      role="menu"
      aria-label="Quick actions"
      style={menuStyle}
      {@attach portalMenu}
    >
      {#each sortedQuickActions as action (quickActionKey(action))}
        {@const reason = quickActionDisabledReason(action)}
        {@const detail = quickActionDetail(action, quickActionTargetsFor(action), reason)}
        <li role="none">
          <button
            type="button"
            role="menuitem"
            disabled={reason !== ""}
            title={reason ? detail : action.prompt}
            onclick={() => selectQuickAction(action)}
            onkeydown={handleItemKeydown}
          >
            <LaunchTargetName
              target={{ kind: "agent", key: action.agent }}
              label={action.label}
              iconSize={12}
              fallbackIcon
            />
            <span class={["quick-action-agent", reason !== "" && "quick-action-agent--unavailable"]}>
              {detail}
            </span>
          </button>
        </li>
      {/each}
    </ul>
  {/if}
</div>

<style>
  /* The chevron segment is a square cap on the primary control, so its width
   * tracks the kit control height for the requested size. Heights themselves
   * come from kit: hardcoding one here made the split button taller than the
   * `sm` siblings it sits beside in the detail action rows. */
  .workspace-create-split {
    --create-options-width: var(--kit-control-height, 28px);

    display: inline-flex;
    min-width: 0;
    max-width: 100%;
  }

  .workspace-create-split--sm {
    --create-options-width: 24px;
  }

  .workspace-create-split :global(.create-primary) {
    flex: 1 1 auto;
    min-width: 0;
    overflow: hidden;
    padding-inline: var(--space-4);
    border-radius: var(--kit-control-radius, var(--radius-sm)) 0 0 var(--kit-control-radius, var(--radius-sm));
  }

  /* A caller's control with no menu segment beside it keeps all its corners. */
  .workspace-create-split :global(.create-primary:last-child) {
    border-radius: var(--kit-control-radius, var(--radius-sm));
  }

  /* Sized by its button: phone hit-target rules widen the button beyond the
   * square cap, and a fixed wrapper width would let it overflow the control. */
  .workspace-create-split :global(.agent-create-menu) {
    display: flex;
  }

  .create-options {
    display: inline-flex;
    flex: 0 0 auto;
  }

  .create-options :global(.create-options-button) {
    flex-shrink: 0;
    width: var(--create-options-width);
    padding: 0;
    border-left: 0;
    border-radius: 0 var(--kit-control-radius, var(--radius-sm)) var(--kit-control-radius, var(--radius-sm)) 0;
  }

  /* The quick-actions segment sits between the primary control and the
   * chevron, so it is square on both sides. */
  .create-quick-actions :global(.create-quick-actions-button) {
    border-radius: 0;
  }

  /* Without the launch menu the quick-actions segment ends the control. */
  .create-quick-actions:last-child :global(.create-quick-actions-button) {
    border-radius: 0 var(--kit-control-radius, var(--radius-sm)) var(--kit-control-radius, var(--radius-sm)) 0;
  }

  /* A trigger stays visibly down while its menu is open. The kit's soft
   * info surface has no expanded state of its own (its solid info and soft
   * success surfaces do), so this mirrors that recipe: a deeper tint and a
   * firmer border, plus an inset edge so the segment reads as pressed. */
  .create-options :global(.create-options-button.kit-button--soft[aria-expanded="true"]) {
    background: color-mix(in srgb, var(--accent-blue) 26%, transparent);
    border-color: color-mix(in srgb, var(--accent-blue) 48%, transparent);
    box-shadow: inset 0 1px 2px color-mix(in srgb, var(--accent-blue) 35%, transparent);
  }

  .create-options :global(.create-options-button.kit-button--solid[aria-expanded="true"]) {
    box-shadow: inset 0 1px 2px color-mix(in srgb, #000 30%, transparent);
  }

  .create-menu--quick button {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-4);
  }

  .quick-action-agent {
    flex: 0 0 auto;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }

  .quick-action-agent--unavailable {
    flex: 0 1 auto;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    color: var(--text-faint);
  }

  .create-menu {
    position: fixed;
    z-index: var(--z-popover, 1001);
    min-width: 180px;
    max-width: calc(100vw - 16px);
    margin: 0;
    padding: var(--space-2);
    list-style: none;
  }

  .create-menu button {
    width: 100%;
    min-height: 30px;
    padding: 0 var(--space-3);
    border: 0;
    border-radius: var(--radius-sm);
    background: transparent;
    color: var(--text-primary);
    font: inherit;
    font-size: var(--font-size-xs);
    text-align: left;
    cursor: pointer;
  }

  .create-menu button:hover:not(:disabled),
  .create-menu button:focus-visible {
    background: var(--bg-surface-hover);
  }

  .create-menu button:focus-visible {
    outline: 2px solid var(--accent-blue);
    outline-offset: -1px;
  }

  .create-menu button:disabled {
    color: var(--text-faint);
    cursor: default;
  }
</style>
