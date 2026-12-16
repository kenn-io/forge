<script lang="ts">
  import { untrack } from "svelte";
  import type { Attachment } from "svelte/attachments";
  import { configuredT3CodeBasePath, t3CodeThreadEmbedPath } from "../../api/runtime-base.js";
  import { nextChatFocus, registerChatComposer } from "../../stores/chat-composer.svelte.js";
  import { isTerminalPaletteShortcut } from "../../stores/keyboard/dispatch.svelte.js";
  import { isDark } from "../../stores/theme.svelte.js";
  import {
    getSessionSlotElement,
    isSessionSlotVisible,
    mountedSessions,
    type MountedSession,
    type SessionHostKey,
  } from "../../stores/session-host.svelte.ts";
  import {
    draftT3CodeFramePrompt,
    registerT3CodeFrame,
    setT3CodeFrameStatus,
    t3CodeFrameOwner,
    t3CodeFrameStatus,
  } from "../../stores/t3code-frame.svelte.ts";

  // The single T3 Code frame for every local T3 Code session. It sits over the
  // owning session's slot and is never moved in the DOM, because moving an
  // iframe reloads it. A session on another fleet host has no frame here.
  const sessions = $derived(
    mountedSessions().filter(
      (session) =>
        session.kind === "t3code" &&
        session.fleetHostKey === undefined &&
        (session.t3codeEnvironmentId ?? "").trim() !== "" &&
        (session.t3codeThreadId ?? "").trim() !== "",
    ),
  );
  const ownerKey = $derived(t3CodeFrameOwner());
  const owner = $derived(sessions.find((session) => session.hostKey === ownerKey) ?? null);
  const slot = $derived(owner !== null && isSessionSlotVisible(owner.hostKey) ? getSessionSlotElement(owner.hostKey) : null);
  const status = $derived(t3CodeFrameStatus());
  const proxyPrefix = $derived(configuredT3CodeBasePath());

  let forgeDragging = $state(false);
  let iframeEl = $state<HTMLIFrameElement | null>(null);
  let rect = $state<DOMRectReadOnly | null>(null);
  let reloadNonce = $state(0);
  // A session that asked for focus before the frame could take it.
  let pendingFocus = $state<SessionHostKey | null>(null);
  // Set after one reset from an escaped frame so a frame that keeps escaping
  // falls through to the error state instead of looping.
  let escapeReset = false;
  // Removes the focus listeners on the frame's current document.
  let removeFrameFocusListeners: (() => void) | null = null;

  const shown = $derived(slot !== null && rect !== null && rect.width > 0 && rect.height > 0 && status === "loaded");

  function threadPath(session: MountedSession): string {
    return `/${encodeURIComponent((session.t3codeEnvironmentId ?? "").trim())}/${encodeURIComponent((session.t3codeThreadId ?? "").trim())}`;
  }

  // The thread the frame boots into: the visible session's, or any mounted one
  // so a hidden session keeps T3 Code warm for when it shows.
  function embedSrc(): string {
    const session = owner ?? sessions[0];
    if (!session) return "";
    return t3CodeThreadEmbedPath((session.t3codeEnvironmentId ?? "").trim(), (session.t3codeThreadId ?? "").trim());
  }

  // Read once per frame, so a thread switch posts a navigation instead of
  // changing `src`. Only Retry, which recreates the frame, loads a new URL.
  function initialSrc(): string {
    return untrack(embedSrc);
  }

  function post(message: unknown): void {
    const win = iframeEl?.contentWindow;
    if (!win) return;
    try {
      win.postMessage(message, window.location.origin);
    } catch {
      // Frame may not be ready yet.
    }
  }

  // Browsers fire `load`, not `error`, for HTTP error pages, so only a document
  // carrying the proxy's injected embed script counts as T3 Code. The script
  // strips the proxy prefix from the frame URL, so a reload inside the frame
  // requests `/<env>/<thread>` from Forge and gets Forge's own app back.
  function handleLoad(): void {
    // contentDocument is null for a cross-origin document, which is not T3 Code.
    const doc = iframeEl?.contentDocument ?? null;
    removeFrameFocusListeners?.();
    removeFrameFocusListeners = null;
    if (doc?.querySelector('script[data-forge-t3-embed="1"]')) {
      escapeReset = false;
      // The frame's own window sees focus enter and leave it every way,
      // including from or to another frame and out to content here that
      // takes no focus, none of which fires an event in this window.
      const win = doc.defaultView;
      if (win) {
        const relay = () => relayFrameFocus();
        // Keys typed in the chat stay in its window. The palette chord opens
        // Forge's palette from there too, as it does from a terminal. T3 Code
        // handles some chords in the capture phase and stops them there, so
        // this listens in the capture phase too.
        const forwardPalette = (event: KeyboardEvent) => {
          if (!isTerminalPaletteShortcut(event)) return;
          event.preventDefault();
          event.stopImmediatePropagation();
          window.dispatchEvent(
            new KeyboardEvent("keydown", {
              key: event.key,
              code: event.code,
              ctrlKey: event.ctrlKey,
              metaKey: event.metaKey,
              shiftKey: event.shiftKey,
              altKey: event.altKey,
              cancelable: true,
            }),
          );
        };
        win.addEventListener("focus", relay);
        win.addEventListener("blur", relay);
        win.addEventListener("keydown", forwardPalette, true);
        removeFrameFocusListeners = () => {
          // After the frame navigates to another origin its window denies
          // access. The old document's window is gone then, and its
          // listeners with it, so there is nothing left to remove.
          try {
            win.removeEventListener("focus", relay);
            win.removeEventListener("blur", relay);
            win.removeEventListener("keydown", forwardPalette, true);
          } catch {}
        };
      }
      setT3CodeFrameStatus("loaded");
      return;
    }
    const framePath = doc?.location?.pathname ?? "";
    const escaped = framePath !== "" && framePath !== proxyPrefix && !framePath.startsWith(`${proxyPrefix}/`);
    const src = embedSrc();
    if (escaped && !escapeReset && iframeEl && src) {
      escapeReset = true;
      setT3CodeFrameStatus("loading");
      iframeEl.src = src;
      return;
    }
    setT3CodeFrameStatus("error");
  }

  function handleError(): void {
    setT3CodeFrameStatus("error");
  }

  const frameAttachment: Attachment<HTMLIFrameElement> = (node) => {
    setT3CodeFrameStatus("loading");
    const unregister = registerT3CodeFrame({
      focus: (key) => {
        if (shown && owner?.hostKey === key && !owner.disabled) {
          node.focus();
          if (document.activeElement === node) {
            pendingFocus = null;
            relayFrameFocus();
            return true;
          }
        }
        pendingFocus = key;
        return false;
      },
      // T3 Code reads a thread link's `prompt` parameter into that thread's
      // composer, asks before replacing a draft already there, and then
      // drops the parameter from its URL.
      draft: (key, prompt) => {
        if (!shown || owner?.hostKey !== key || owner.disabled) return false;
        post({ type: "forge:t3-navigate", path: `${threadPath(owner)}?${new URLSearchParams({ prompt })}` });
        node.focus();
        relayFrameFocus();
        return true;
      },
      retry: () => {
        escapeReset = false;
        setT3CodeFrameStatus("loading");
        reloadNonce += 1;
      },
    });
    return () => {
      removeFrameFocusListeners?.();
      removeFrameFocusListeners = null;
      unregister();
      setT3CodeFrameStatus("loading");
    };
  };

  // Follow the owning slot. A move to another pane changes the slot itself. A
  // split resize can move the slot without resizing it, but it resizes one of
  // the slot's ancestors, so they are observed too.
  $effect(() => {
    const el = slot;
    if (el === null) {
      rect = null;
      return;
    }
    const measure = () => {
      rect = el.getBoundingClientRect();
    };
    measure();
    const observer = new ResizeObserver(measure);
    for (let node: Element | null = el; node !== null; node = node.parentElement) observer.observe(node);
    window.addEventListener("resize", measure);
    return () => {
      observer.disconnect();
      window.removeEventListener("resize", measure);
    };
  });

  // Deliver focus asked for before the frame showed: on a cold launch, or a
  // Focus Terminal while T3 Code loads. Until then the session's wrapper
  // holds it, so focus anywhere outside the slot means the user moved on.
  $effect(() => {
    const key = pendingFocus;
    if (key === null) return;
    if (status === "error" || owner?.hostKey !== key || owner.disabled) {
      pendingFocus = null;
      return;
    }
    const frame = iframeEl;
    const el = slot;
    if (!shown || frame === null || el === null) return;
    pendingFocus = null;
    const active = document.activeElement;
    if (active !== null && active !== document.body && !el.contains(active)) return;
    frame.focus();
    relayFrameFocus();
  });

  function dropFocusTakenElsewhere(event: FocusEvent): void {
    if (pendingFocus === null) return;
    const el = getSessionSlotElement(pendingFocus);
    if (!(event.target instanceof Node && el?.contains(event.target))) pendingFocus = null;
  }

  // The frame is shared, but each session keeps its own wrapper and focus order.
  const lastFocused = new WeakMap<Element, number>();
  $effect(() => {
    if (!shown || !owner || owner.disabled || owner.status !== "running") return;
    const key = owner.hostKey;
    const wrapper = slot?.firstElementChild;
    return registerChatComposer({
      insert: (text) => draftT3CodeFramePrompt(key, text),
      lastFocused: () => (wrapper && lastFocused.get(wrapper)) || 0,
    });
  });

  // The panes around a slot select its session and remember the focused pane
  // from focusin and focusout. Focus in the frame reaches none of them: the
  // frame sits outside their DOM, and focus inside a cross-document frame
  // fires no focusin in this document. So the owning session's wrapper
  // reports it as a focused terminal's would.
  let relayedTo: Element | null = null;

  function relayFrameFocus(owningSlot: HTMLElement | null = slot): void {
    const next = iframeEl !== null && document.activeElement === iframeEl ? (owningSlot?.firstElementChild ?? null) : null;
    if (next === relayedTo) return;
    const previous = relayedTo;
    relayedTo = next;
    if (next) lastFocused.set(next, nextChatFocus());
    previous?.dispatchEvent(new FocusEvent("focusout", { bubbles: true, relatedTarget: next ?? document.activeElement }));
    next?.dispatchEvent(new FocusEvent("focusin", { bubbles: true, relatedTarget: previous }));
  }

  // A focused frame that moves to another session moves its focus report too.
  $effect(() => {
    const el = slot;
    untrack(() => relayFrameFocus(el));
  });

  $effect(() => {
    if (status !== "loaded" || owner === null) return;
    const path = threadPath(owner);
    untrack(() => post({ type: "forge:t3-navigate", path }));
  });

  $effect(() => {
    const mode = isDark() ? "dark" : "light";
    if (status !== "loaded") return;
    untrack(() => post({ type: "forge:t3-theme", mode }));
  });
</script>

<!-- A drag that starts in Forge, such as a session or tab, goes to the pane's
     drop zones under the chat. A file dragged in from outside starts no drag
     here, so it still reaches the chat. The end is heard in the capture
     phase, because a pane's drop handler stops the drop there. A source
     removed mid-drag never sends dragend here, but the browser sends no
     pointer events during a drag, so the next one means it is over. -->
<svelte:document
  onfocusin={dropFocusTakenElsewhere}
  ondragstart={() => (forgeDragging = true)}
  ondragendcapture={() => (forgeDragging = false)}
  ondropcapture={() => (forgeDragging = false)}
  onpointermovecapture={() => (forgeDragging = false)}
/>

{#if sessions.length > 0}
  {#key reloadNonce}
    <iframe
      bind:this={iframeEl}
      {@attach frameAttachment}
      class={["t3code-shared-frame", shown && "shown", owner?.disabled && "disabled", forgeDragging && "forge-dragging"]}
      style:left={rect ? `${rect.left}px` : undefined}
      style:top={rect ? `${rect.top}px` : undefined}
      style:width={rect ? `${rect.width}px` : undefined}
      style:height={rect ? `${rect.height}px` : undefined}
      src={initialSrc()}
      title={`${owner?.label ?? "T3 Code"} chat`}
      allow="clipboard-read; clipboard-write"
      inert={!shown || (owner?.disabled ?? false)}
      onload={handleLoad}
      onerror={handleError}
    ></iframe>
  {/key}
{/if}

<style>
  .t3code-shared-frame {
    position: fixed;
    left: 0;
    top: 0;
    width: 0;
    height: 0;
    /* Above the slot's own placeholder, which paints later in the tree. */
    z-index: 1;
    border: 0;
    display: block;
    background: transparent;
    visibility: hidden;
  }

  .t3code-shared-frame.forge-dragging {
    pointer-events: none;
  }

  .t3code-shared-frame.shown {
    visibility: visible;
  }

  .t3code-shared-frame.disabled {
    opacity: 0.7;
  }
</style>
