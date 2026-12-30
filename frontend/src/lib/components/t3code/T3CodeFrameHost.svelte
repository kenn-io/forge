<script lang="ts">
  import type { TiptapEditorHTMLElement } from "@tiptap/core";
  import { untrack } from "svelte";
  import type { Attachment } from "svelte/attachments";
  import { configuredT3CodeBasePath, t3CodeThreadEmbedPath } from "../../api/runtime-base.js";
  import { nextChatFocus, registerChatComposer, type CommentSource } from "../../stores/chat-composer.svelte.js";
  import { showFlash } from "../../stores/flash.svelte.js";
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
    type T3CodeFrameStatus,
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
  const slot = $derived(
    owner !== null && isSessionSlotVisible(owner.hostKey) ? getSessionSlotElement(owner.hostKey) : null,
  );
  const status = $derived(t3CodeFrameStatus());
  const proxyPrefix = $derived(configuredT3CodeBasePath());

  let forgeDragging = $state(false);
  let iframeEl = $state<HTMLIFrameElement | null>(null);
  let rect = $state<DOMRectReadOnly | null>(null);
  let reloadNonce = $state(0);
  // A session that asked for focus before the frame could take it.
  let pendingFocus = $state<SessionHostKey | null>(null);
  // Allow one recovery until the embed script loads or the user retries.
  let recovering = false;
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
    const doc = iframeEl?.contentDocument ?? null;
    removeFrameFocusListeners?.();
    removeFrameFocusListeners = null;
    if (doc?.querySelector('script[data-forge-t3-embed="1"]')) {
      recovering = false;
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
    // Forge denies framing its own app. Chromium fires load for the blocked
    // navigation but hides the document, so there may be no path to inspect.
    if (!doc) {
      handleError();
      return;
    }
    const path = doc.location.pathname;
    if (path && path !== proxyPrefix && !path.startsWith(`${proxyPrefix}/`)) {
      recoverFrame("The chat left the Forge proxy again. Reload Forge and try again.");
      return;
    }
    // Never surface a response body or a navigation URL. Both can carry
    // prompts and credentials, including on pages served by another proxy.
    const marker = doc.querySelector<HTMLMetaElement>('meta[name="forge-t3-error"]');
    failPanel({
      error: panelError(marker),
      runtime: marker?.dataset.runtime,
      origin: marker?.dataset.origin,
      cli: marker?.dataset.cli,
      searched: marker?.dataset.searched,
    });
  }

  function panelError(marker: HTMLMetaElement | null): string {
    const code = Number(marker?.dataset.status);
    const http = Number.isInteger(code) && code >= 100 && code <= 599 ? ` (HTTP ${code})` : "";
    switch (marker?.content) {
      case "missing":
        return "Forge couldn’t find T3 Code’s runtime file. Start T3 Code on the Forge host and check that both use the same account and T3CODE_HOME.";
      case "stopped":
        return "The process listed in T3 Code’s runtime file has stopped. Start T3 Code again on the Forge host.";
      case "runtime":
        return "Forge couldn’t read T3 Code’s runtime file. Check the Forge account’s file permissions.";
      case "invalid":
        return "T3 Code’s runtime file is invalid. Restart T3 Code to refresh it.";
      case "environment":
        return `The T3 Code server check failed${http}. On the Forge host, test the address in Diagnostics.`;
      case "cli":
        return "Forge found the server but couldn’t find the t3 CLI for pairing. Install the CLI or add it to Forge’s PATH.";
      case "pair":
        return "Forge couldn’t get a pairing token from the t3 CLI. Run the launcher listed in Diagnostics with --version as the Forge user.";
      case "validate":
        return `Forge couldn’t check its saved session at /api/auth/session${http}. Check the T3 Code server logs.`;
      case "exchange":
        return `Forge couldn’t sign in at /api/auth/browser-session${http}. Check that the CLI and server use the same T3CODE_HOME.`;
      case "protocol":
        return "This server doesn’t support orchestration protocol v2. Check for updates to Forge and T3 Code.";
      case "timeout":
        return "T3 Code took too long to return the chat page. Check the local server’s response time.";
      case "request":
        return "Forge lost contact with T3 Code while loading the chat. Check that the local server still responds.";
      case "read":
        return "Forge could not read the entire chat page.";
      case "tooLarge":
        return "The chat page exceeded Forge’s size limit.";
      case "upstream":
        return `T3 Code returned an error${http} instead of the chat page. Check the T3 Code server logs.`;
      case "framePolicy":
        return `The chat page${http} lacks the expected Content-Security-Policy of frame-ancestors 'none'. Check for updates to Forge and T3 Code.`;
      case "unexpectedPage":
        return `T3 Code did not return the chat page${http}. Check that its server is serving the web app.`;
      default:
        return "The page is missing the T3 Code embed script. Check whether a reverse proxy is intercepting /api/t3code/.";
    }
  }

  function handleError(): void {
    recoverFrame("The browser blocked the chat or couldn’t load it through the Forge proxy.");
  }

  function recoverFrame(error: string): void {
    const src = embedSrc();
    if (!recovering && iframeEl && src) {
      recovering = true;
      console.warn(
        "T3 Code panel failed",
        "Reopening the chat through /api/t3code/ after an unreadable or unexpected page.",
      );
      setT3CodeFrameStatus("loading");
      iframeEl.src = src;
      return;
    }
    failPanel({ error, frameNavigation: true });
  }

  function failPanel(failure: Exclude<T3CodeFrameStatus, string>): void {
    console.warn("T3 Code panel failed", failure.error);
    setT3CodeFrameStatus(failure);
  }

  const frameAttachment: Attachment<HTMLIFrameElement> = (node) => {
    recovering = false;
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
    if (typeof status === "object" || owner?.hostKey !== key || owner.disabled) {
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

  function handleFocusIn(event: FocusEvent): void {
    // Focus Terminal focuses the wrapper while loading. The loaded frame
    // relays its focus to that same wrapper below.
    const wrapper = slot?.firstElementChild;
    if (wrapper && event.target === wrapper) lastFocused.set(wrapper, nextChatFocus());
    if (pendingFocus === null) return;
    const el = getSessionSlotElement(pendingFocus);
    if (!(event.target instanceof Node && el?.contains(event.target))) pendingFocus = null;
  }

  // T3 Code v0.1.16 imports review comments through its v1 clipboard
  // fragment. Only the reference goes in the prompt. The quoted text stays
  // in the record, and the user's system clipboard is never touched.
  function insertComment(text: string, source: CommentSource): void {
    const doc = iframeEl?.contentDocument;
    const form = doc?.querySelector("[data-chat-composer-form]:not([data-side-chat-pane] *)");
    const input = form?.querySelector<TiptapEditorHTMLElement>(
      '[data-chat-composer-body] [data-testid="composer-editor"]',
    );
    const editor = input?.editor;
    if (
      !owner ||
      doc?.location.pathname !== threadPath(owner) ||
      !input ||
      !editor?.isEditable ||
      form?.querySelector("[data-pending-user-input-toggle]")
    ) {
      showFlash("Open the T3 Code message box to add this comment.", { tone: "danger" });
      return;
    }
    if (text.length > 16_000) {
      showFlash("This comment exceeds T3 Code’s 16,000-character limit.", { tone: "danger" });
      return;
    }

    const issue = source.itemType === "issue";
    // T3 reuses an identical record on a second paste, so its reference
    // must already have T3's kind-prefixed ID.
    const contextId = `review-comment_forge_${source.id}`;
    const record = {
      version: 1,
      kind: "review-comment",
      contextId,
      label: "Comment",
      sectionId: `${issue ? "issue" : "pull-request"}:${source.number ?? source.id}`,
      sectionTitle: source.number ? `${issue ? "Issue" : "PR"} #${source.number} conversation` : "Activity",
      filePath: source.author ? `@${source.author}` : "Activity",
      startIndex: 0,
      endIndex: 0,
      rangeLabel: "comment",
      text,
      diff: "",
    };
    const clipboardData = new DataTransfer();
    clipboardData.setData("text/plain", ` [Comment](t3-context://v1/review-comment/${contextId}) `);
    clipboardData.setData(
      "web application/x-t3-context-fragment+json",
      JSON.stringify({
        version: 1,
        source: { environmentId: owner.t3codeEnvironmentId, threadId: owner.t3codeThreadId },
        records: [record],
      }),
    );

    // Move Tiptap's own selection so a paste cannot replace selected draft text.
    if (!editor.commands.focus("end") || editor.isActive("codeBlock") || editor.isActive("code")) {
      showFlash("End the T3 Code draft outside a code block to add this comment.", { tone: "danger" });
      return;
    }
    // Firefox ignores clipboardData passed to the ClipboardEvent constructor.
    const paste = new ClipboardEvent("paste", { bubbles: true, cancelable: true });
    Object.defineProperty(paste, "clipboardData", { value: clipboardData });
    if (input.dispatchEvent(paste)) {
      showFlash("T3 Code could not add this comment.", { tone: "danger" });
    }
  }

  // The frame is shared, but each session keeps its own wrapper and focus order.
  const lastFocused = new WeakMap<Element, number>();
  $effect(() => {
    if (!shown || !owner || owner.disabled || owner.status !== "running") return;
    const wrapper = slot?.firstElementChild;
    return registerChatComposer({
      insert: insertComment,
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
    const next =
      iframeEl !== null && document.activeElement === iframeEl ? (owningSlot?.firstElementChild ?? null) : null;
    if (next === relayedTo) return;
    const previous = relayedTo;
    relayedTo = next;
    previous?.dispatchEvent(
      new FocusEvent("focusout", { bubbles: true, relatedTarget: next ?? document.activeElement }),
    );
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
  onfocusin={handleFocusIn}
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
      class={[
        "t3code-shared-frame",
        shown && "shown",
        owner?.disabled && "disabled",
        forgeDragging && "forge-dragging",
      ]}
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
