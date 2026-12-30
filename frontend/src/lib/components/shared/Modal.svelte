<script module lang="ts">
  import { getContext, setContext } from "svelte";

  const MODAL_HOST_SHOWN = Symbol("kenn-forge-modal-host-shown");

  // For a page that stays mounted while hidden. Its dialogs leave with it, so
  // they hold neither the keyboard nor focus, and come back when it is shown.
  export function setModalHostShown(shown: () => boolean): void {
    setContext(MODAL_HOST_SHOWN, shown);
  }

  /** Whether the page around a dialog is shown. Call it while the dialog's component starts. */
  export function modalHostShown(): () => boolean {
    const shown = getContext<(() => boolean) | undefined>(MODAL_HOST_SHOWN);
    return () => shown?.() ?? true;
  }
</script>

<script lang="ts">
  import { Modal as KitModal } from "@kenn-io/kit-ui";
  import { untrack, type ComponentProps } from "svelte";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { pushModalFrame } from "../../stores/keyboard/modal-stack.svelte.js";
  import type { ModalFrameAction } from "../../stores/keyboard/keyspec.js";
  import type { Snippet } from "svelte";

  type KitModalFooter = NonNullable<ComponentProps<typeof KitModal>["footer"]>;
  const runtime = getAppRuntime();

  // Shared in-app dialog shell: adapts kit-ui Modal (backdrop, frame, header,
  // focus trap, scroll lock, Escape/overlay close, focus restore) to this
  // app's contract — an `open` prop, pixel widths, and a keyboard modal-stack
  // frame so global shortcuts stay suppressed while any dialog is open.
  // Feature components own only their body content and domain actions.
  interface Props {
    open: boolean;
    title?: string | undefined;
    ariaLabel?: string | undefined;
    width?: number | undefined;
    frameId?: string | undefined;
    actions?: ModalFrameAction[] | undefined;
    // Header close (X) button, off by default. Dialogs here provide an explicit
    // Cancel/close in their footer, so an X would duplicate it and add a stop to
    // the focus trap. Opt in with showClose only for content-only dialogs that
    // have no other dismiss control. kit Modal's `closable` prop gates ONLY the
    // header X; Escape (escapeCloses) and backdrop click (closeOnOverlayClick,
    // left at its default true) are independent of it, so every dialog stays
    // dismissable regardless of showClose.
    showClose?: boolean;
    onClose: () => void;
    children: Snippet;
    footer?: Snippet | undefined;
  }

  let {
    open: requestedOpen,
    title = undefined,
    ariaLabel = undefined,
    width = 440,
    frameId = undefined,
    actions = [],
    showClose = false,
    onClose,
    children,
    footer = undefined,
  }: Props = $props();

  const hostShown = modalHostShown();
  const open = $derived(requestedOpen && hostShown());

  let bodyEl: HTMLElement | null = $state(null);
  let footEl: HTMLElement | null = $state(null);

  // Every dialog registers on the modal stack, not just those with an
  // explicit frameId: the keyboard dispatcher suppresses global single-key
  // shortcuts while the stack is non-empty, and leaves Escape for the kit
  // modal to consume — so Escape peels the dialog instead of triggering a
  // background action underneath it.
  $effect(() => {
    if (!open) return;
    return untrack(() => pushModalFrame(frameId ?? "shared-modal", actions));
  });

  $effect(() => {
    if (!open) return;
    const execution = untrack(() =>
      runtime.runMicrotask(
        () => {
          // Preserve focus claimed by a mounted child control first. Shared inputs
          // implement autofocus in their mount attachment rather than by retaining
          // an HTML autofocus attribute, so replacing it here would move focus back
          // to the first field in the dialog.
          const active = document.activeElement;
          if (active instanceof HTMLElement && (bodyEl?.contains(active) || footEl?.contains(active))) {
            return;
          }

          // Otherwise prefer an explicit [data-autofocus] control, then a body
          // input/textarea, then the first enabled body button, then the first
          // enabled footer button — so confirmation dialogs land on their first
          // action (Cancel) instead of the panel.
          const explicit =
            bodyEl?.querySelector<HTMLElement>("[data-autofocus]") ??
            footEl?.querySelector<HTMLElement>("[data-autofocus]");
          const primary = bodyEl?.querySelector<HTMLElement>(
            "input:not([type='hidden']):not([disabled]), textarea:not([disabled])",
          );
          const action =
            bodyEl?.querySelector<HTMLElement>("button:not([disabled])") ??
            footEl?.querySelector<HTMLElement>("button:not([disabled])");
          (explicit ?? primary ?? action)?.focus();
        },
        { operation: "focus opened modal", safeContext: { frameId: frameId ?? "shared-modal" } },
      ),
    );
    return execution.interrupt;
  });
</script>

{#snippet footerContent()}
  <div class="modal-scope" bind:this={footEl}>
    {@render footer?.()}
  </div>
{/snippet}

{#if open}
  <!-- Conditional spreads: kit Modal's optional props are declared without
       `| undefined`, so explicit undefined fails under
       exactOptionalPropertyTypes. Omit the props instead. -->
  <KitModal
    {...title !== undefined ? { title } : {}}
    {...ariaLabel !== undefined ? { ariaLabel } : {}}
    {...footer ? { footer: footerContent as KitModalFooter } : {}}
    width="100%"
    maxWidth={`min(${width}px, calc(100vw - 40px))`}
    closable={showClose}
    onclose={onClose}
  >
    <div class="modal-scope" bind:this={bodyEl}>
      {@render children()}
    </div>
  </KitModal>
{/if}

<style>
  /* Layout-transparent wrappers that exist only to scope the initial-focus
     query per dialog instance (stacked dialogs must not steal each other's
     focus target). */
  .modal-scope {
    display: contents;
  }
</style>
