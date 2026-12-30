<script lang="ts">
  import { ConfirmDialog } from "@kenn-io/kit-ui";
  import { untrack, type Snippet } from "svelte";
  import { pushModalFrame } from "../../stores/keyboard/modal-stack.svelte.js";
  import { modalHostShown } from "./Modal.svelte";

  // kit-ui's ConfirmDialog on this app's keyboard modal stack. It leaves with a
  // hidden page, as the shared Modal does.
  interface Props {
    open: boolean;
    title: string;
    message: string;
    hint?: string | undefined;
    /** Why the last attempt failed. */
    error?: string | undefined;
    confirmLabel: string;
    pendingLabel?: string | undefined;
    busy?: boolean;
    /** Holds the confirm button until the choices in `children` are complete. */
    confirmDisabled?: boolean;
    tone?: "primary" | "danger";
    width?: number;
    frameId?: string | undefined;
    onCancel: () => void;
    onConfirm: (event: MouseEvent) => void;
    /** Choices the confirmation needs, shown between the message and hint. */
    children?: Snippet | undefined;
  }

  let {
    open: requestedOpen,
    title,
    message,
    hint = undefined,
    error = undefined,
    confirmLabel,
    pendingLabel = undefined,
    busy = false,
    confirmDisabled = false,
    tone = "primary",
    width = 420,
    frameId = undefined,
    onCancel,
    onConfirm,
    children = undefined,
  }: Props = $props();

  const hostShown = modalHostShown();
  const open = $derived(requestedOpen && hostShown());

  $effect(() => {
    if (!open) return;
    return untrack(() => pushModalFrame(frameId ?? "confirm-dialog", []));
  });
</script>

<ConfirmDialog
  {open}
  {title}
  {message}
  {hint}
  {error}
  {confirmLabel}
  busyLabel={pendingLabel}
  {busy}
  {confirmDisabled}
  tone={tone === "danger" ? "danger" : "info"}
  maxWidth={`min(${width}px, calc(100vw - 40px))`}
  onconfirm={onConfirm}
  oncancel={onCancel}
  {...children ? { children } : {}}
/>
