import { Editor } from "@tiptap/core";
import Document from "@tiptap/extension-document";
import Paragraph from "@tiptap/extension-paragraph";
import Text from "@tiptap/extension-text";
import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { DEFAULT_TERMINAL_SETTINGS } from "../../api/types.js";
import { addToChat, hasChatComposer, nextChatFocus, registerChatComposer } from "../../stores/chat-composer.svelte.js";
import {
  getSessionSlotElement,
  noteSessionDiscarded,
  noteSessionMounted,
  registerSessionSlot,
  requestSessionFocus,
  resetSessionHostForTest,
  sessionHostKey,
  setSessionSlotVisible,
} from "../../stores/session-host.svelte.ts";
import { claimT3CodeFrame, draftT3CodeFramePrompt, resetT3CodeFrameForTest } from "../../stores/t3code-frame.svelte.ts";
import SessionTerminalPool from "../terminal/SessionTerminalPoolRuntimeHarness.svelte";
import T3CodeSplitTreeHarness from "./T3CodeSplitTreeHarness.svelte";

const WAIT = 10_000;
const comment = { id: 7, author: "reviewer", itemType: "pull", number: 42 } as const;

// vite.config.ts serves a stand-in T3 Code page under this base path. It
// records every message the parent posts to it in `forgeMessages`.
const BASE_PATH = "/__browser-test/t3code/";

const threadA = sessionHostKey("ws-1", undefined, "t3-a", "2026-04-29T00:00:00Z");
const threadB = sessionHostKey("ws-2", undefined, "t3-b", "2026-04-29T00:00:00Z");

type FrameWindow = Window & { forgeMessages?: unknown[] };

const settingsStore = { getTerminalSettings: () => DEFAULT_TERMINAL_SETTINGS };

function mountT3Session(hostKey: string, threadId: string): void {
  noteSessionMounted({
    hostKey,
    kind: "t3code",
    label: "T3 Code",
    websocketPath: "",
    status: "running",
    t3codeEnvironmentId: "env-local",
    t3codeThreadId: threadId,
  });
}

function makeSlot(top: number): HTMLElement {
  const el = document.createElement("div");
  el.style.cssText = `position: absolute; left: 20px; top: ${top}px; width: 400px; height: 200px; display: flex;`;
  document.body.append(el);
  return el;
}

function frames(): HTMLIFrameElement[] {
  return Array.from(document.querySelectorAll<HTMLIFrameElement>("iframe"));
}

function onlyFrame(): HTMLIFrameElement {
  const all = frames();
  expect(all).toHaveLength(1);
  return all[0]!;
}

function navigations(frame: HTMLIFrameElement): unknown[] {
  const messages = (frame.contentWindow as FrameWindow | null)?.forgeMessages ?? [];
  return messages
    .filter((message) => (message as { type?: string }).type === "forge:t3-navigate")
    .map((message) => (message as { path: string }).path);
}

function expectOver(frame: HTMLIFrameElement, slot: HTMLElement): void {
  const frameRect = frame.getBoundingClientRect();
  const slotRect = slot.getBoundingClientRect();
  expect([frameRect.left, frameRect.top, frameRect.width, frameRect.height]).toEqual([
    slotRect.left,
    slotRect.top,
    slotRect.width,
    slotRect.height,
  ]);
}

describe("T3CodeFrameHost", () => {
  let container: HTMLElement;
  let slotA: HTMLElement;
  let slotB: HTMLElement;
  let instance: object | null = null;

  beforeEach(() => {
    resetSessionHostForTest();
    resetT3CodeFrameForTest();
    (window as Window & { __BASE_PATH__?: string }).__BASE_PATH__ = BASE_PATH;
    container = document.createElement("div");
    document.body.append(container);
    slotA = makeSlot(10);
    slotB = makeSlot(260);
  });

  afterEach(() => {
    if (instance) flushSync(() => unmount(instance as never));
    instance = null;
    container.remove();
    slotA.remove();
    slotB.remove();
    delete (window as Window & { __BASE_PATH__?: string }).__BASE_PATH__;
    resetSessionHostForTest();
    resetT3CodeFrameForTest();
  });

  function mountPool(): void {
    instance = mount(SessionTerminalPool, { target: container, props: { settings: settingsStore } });
  }

  function show(hostKey: string, slot: HTMLElement): void {
    registerSessionSlot(hostKey, slot);
    setSessionSlotVisible(hostKey, slot, true);
    flushSync();
  }

  function hide(hostKey: string, slot: HTMLElement): void {
    setSessionSlotVisible(hostKey, slot, false);
    flushSync();
  }

  async function waitForShownFrame(slot: HTMLElement): Promise<HTMLIFrameElement> {
    let frame: HTMLIFrameElement | null = null;
    await vi.waitFor(() => {
      frame = onlyFrame();
      expect(getComputedStyle(frame).visibility).toBe("visible");
      expectOver(frame, slot);
    }, WAIT);
    return frame!;
  }

  it("shows every T3 Code thread in one frame and switches threads without reloading it", async () => {
    mountT3Session(threadA, "thread-a");
    mountT3Session(threadB, "thread-b");
    mountPool();
    show(threadA, slotA);

    const frame = await waitForShownFrame(slotA);
    expect(frame.getAttribute("src")).toBe("/__browser-test/t3code/api/t3code/env-local/thread-a?forge-embed");
    const doc = frame.contentDocument;

    hide(threadA, slotA);
    show(threadB, slotB);

    expect(await waitForShownFrame(slotB)).toBe(frame);
    await vi.waitFor(() => expect(navigations(frame).at(-1)).toBe("/env-local/thread-b"), WAIT);
    expect(frame.getAttribute("src")).toBe("/__browser-test/t3code/api/t3code/env-local/thread-a?forge-embed");
    expect(frame.contentDocument, "the frame did not reload").toBe(doc);

    hide(threadB, slotB);
    show(threadA, slotA);

    expect(await waitForShownFrame(slotA)).toBe(frame);
    await vi.waitFor(() => expect(navigations(frame).at(-1)).toBe("/env-local/thread-a"), WAIT);
    expect(frame.contentDocument).toBe(doc);
  });

  it("follows a session into another pane without reloading the frame", async () => {
    mountT3Session(threadA, "thread-a");
    mountPool();
    show(threadA, slotA);

    const frame = await waitForShownFrame(slotA);
    const doc = frame.contentDocument;

    show(threadA, slotB);

    expect(await waitForShownFrame(slotB)).toBe(frame);
    expect(frame.contentDocument, "the frame did not reload").toBe(doc);
  });

  it("shows the frame in the latest of two visible T3 Code panes until the other is clicked", async () => {
    mountT3Session(threadA, "thread-a");
    mountT3Session(threadB, "thread-b");
    mountPool();
    show(threadA, slotA);
    const frame = await waitForShownFrame(slotA);

    show(threadB, slotB);
    expect(await waitForShownFrame(slotB)).toBe(frame);
    await vi.waitFor(() => expect(navigations(frame).at(-1)).toBe("/env-local/thread-b"), WAIT);

    const placeholder = slotA.querySelector(".t3code-workspace");
    expect(placeholder).not.toBeNull();
    placeholder!.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    flushSync();

    expect(await waitForShownFrame(slotA)).toBe(frame);
    await vi.waitFor(() => expect(navigations(frame).at(-1)).toBe("/env-local/thread-a"), WAIT);
  });

  it("releases the test page even when release arrives before its request", async () => {
    await fetch("/__browser-test/t3code-release");
    const response = await fetch(`${BASE_PATH}api/t3code/env-local/held-release-first`);
    expect(await response.text()).toContain('data-forge-t3-embed="1"');
  });

  it("puts Focus Terminal's keyboard focus in the shared frame", async () => {
    mountT3Session(threadA, "thread-a");
    mountPool();
    show(threadA, slotA);
    const frame = await waitForShownFrame(slotA);

    requestSessionFocus(threadA);
    flushSync();

    await vi.waitFor(() => expect(document.activeElement).toBe(frame), WAIT);
  });

  it("puts a Focus Terminal made while T3 Code loads in the frame once it loads", async () => {
    mountT3Session(threadA, "held-focus");
    mountPool();
    show(threadA, slotA);

    requestSessionFocus(threadA);
    flushSync();
    // The session's own wrapper holds the keyboard while the frame loads.
    await vi.waitFor(() => expect(slotA.contains(document.activeElement)).toBe(true), WAIT);
    expect(getComputedStyle(onlyFrame()).visibility).toBe("hidden");

    await fetch("/__browser-test/t3code-release");
    const frame = await waitForShownFrame(slotA);
    await vi.waitFor(() => expect(document.activeElement).toBe(frame), WAIT);
  });

  it("remembers wrapper focus for Add to chat without taking focus back when T3 Code loads", async ({
    onTestFinished,
  }) => {
    const insert = vi.fn();
    const focused = nextChatFocus();
    onTestFinished(registerChatComposer({ insert, lastFocused: () => focused }));
    mountT3Session(threadA, "held-moved-on");
    mountPool();
    show(threadA, slotA);
    requestSessionFocus(threadA);
    flushSync();
    await vi.waitFor(() => expect(slotA.contains(document.activeElement)).toBe(true), WAIT);

    const field = document.createElement("input");
    document.body.append(field);
    field.focus();
    await fetch("/__browser-test/t3code-release");
    await waitForShownFrame(slotA);
    // A frame load and a few frames after it.
    await new Promise((resolve) => setTimeout(resolve, 100));
    expect(document.activeElement).toBe(field);
    field.remove();

    addToChat("Review this", comment);
    expect(insert).not.toHaveBeenCalled();
  });

  it("pastes a review chip after selected draft text in the last focused chat", async ({ onTestFinished }) => {
    mountT3Session(threadA, "thread-a");
    mountPool();
    expect(hasChatComposer()).toBe(false);
    show(threadA, slotA);
    const frame = await waitForShownFrame(slotA);
    expect(hasChatComposer()).toBe(true);

    const insert = vi.fn();
    const focused = nextChatFocus();
    const unregister = registerChatComposer({ insert, lastFocused: () => focused });
    onTestFinished(unregister);
    addToChat("First comment", comment);
    expect(insert).toHaveBeenCalledWith("First comment", comment);

    // Stand in for T3's composer, stopping at its clipboard import boundary.
    const doc = frame.contentDocument!;
    frame.contentWindow!.history.replaceState(null, "", "/env-local/thread-a");
    doc.body.innerHTML = "<form data-chat-composer-form><div data-chat-composer-body></div></form>";
    const paste = vi.fn();
    const editor = new Editor({
      element: doc.querySelector("div")!,
      extensions: [Document, Paragraph, Text],
      content: "Existing draft",
      editorProps: {
        attributes: { "data-testid": "composer-editor" },
        handlePaste(view, event) {
          paste(
            view.state.selection.from,
            event.clipboardData?.getData("text/plain"),
            JSON.parse(event.clipboardData!.getData("web application/x-t3-context-fragment+json")),
          );
          return true;
        },
      },
    });
    onTestFinished(() => editor.destroy());
    requestSessionFocus(threadA);
    await vi.waitFor(() => expect(document.activeElement).toBe(frame), WAIT);
    editor.commands.selectAll();
    addToChat("Review & fix", comment);
    expect(paste).toHaveBeenCalledWith(
      "Existing draft".length + 1,
      expect.stringContaining("(t3-context://v1/review-comment/review-comment_forge_7)"),
      expect.objectContaining({
        source: { environmentId: "env-local", threadId: "thread-a" },
        records: [
          expect.objectContaining({
            kind: "review-comment",
            contextId: "review-comment_forge_7",
            filePath: "@reviewer",
            text: "Review & fix",
          }),
        ],
      }),
    );
    expect(insert).toHaveBeenCalledTimes(1);
    unregister();
    hide(threadA, slotA);
    expect(hasChatComposer()).toBe(false);
  });

  it("hands a draft to the shown thread as a prompt link and gives the frame the keyboard", async () => {
    mountT3Session(threadA, "thread-a");
    mountT3Session(threadB, "thread-b");
    mountPool();
    show(threadA, slotA);
    const frame = await waitForShownFrame(slotA);

    expect(draftT3CodeFramePrompt(threadB, "Review this")).toBe(false);
    expect(draftT3CodeFramePrompt(threadA, "Review this & that\nthen stop")).toBe(true);

    await vi.waitFor(
      () => expect(navigations(frame).at(-1)).toBe("/env-local/thread-a?prompt=Review+this+%26+that%0Athen+stop"),
      WAIT,
    );
    expect(new URLSearchParams((navigations(frame).at(-1) as string).split("?")[1]).get("prompt")).toBe(
      "Review this & that\nthen stop",
    );
    expect(navigations(frame).some((path) => (path as string).startsWith("/env-local/thread-b"))).toBe(false);
    await vi.waitFor(() => expect(document.activeElement).toBe(frame), WAIT);
  });

  it("follows a slot that moves without changing size", async () => {
    const pane = document.createElement("div");
    pane.style.cssText = "position: absolute; left: 20px; top: 10px; width: 400px; height: 600px; overflow: hidden;";
    const column = document.createElement("div");
    column.style.cssText = "display: flex; flex-direction: column;";
    const above = document.createElement("div");
    above.style.cssText = "flex: none; height: 0;";
    const slot = document.createElement("div");
    slot.style.cssText = "flex: none; width: 400px; height: 200px; display: flex;";
    column.append(above, slot);
    pane.append(column);
    document.body.append(pane);
    try {
      mountT3Session(threadA, "thread-a");
      mountPool();
      show(threadA, slot);
      const frame = await waitForShownFrame(slot);
      expect(frame.getBoundingClientRect().top).toBe(10);

      // A neighbour above grows, as a split resize does, moving the slot down
      // without resizing it.
      above.style.height = "120px";
      await vi.waitFor(() => expect(frame.getBoundingClientRect().top).toBe(130), WAIT);
      expectOver(frame, slot);
    } finally {
      pane.remove();
    }
  });

  it("hides the frame without unloading it while no T3 Code slot is on screen", async () => {
    mountT3Session(threadA, "thread-a");
    mountPool();
    show(threadA, slotA);

    const frame = await waitForShownFrame(slotA);
    const doc = frame.contentDocument;

    hide(threadA, slotA);
    await vi.waitFor(() => expect(getComputedStyle(onlyFrame()).visibility).toBe("hidden"), WAIT);

    show(threadA, slotA);
    expect(await waitForShownFrame(slotA)).toBe(frame);
    expect(frame.contentDocument).toBe(doc);
  });

  it("removes the frame once the last T3 Code session leaves the pool", async () => {
    mountT3Session(threadA, "thread-a");
    mountT3Session(threadB, "thread-b");
    mountPool();
    show(threadA, slotA);
    const frame = await waitForShownFrame(slotA);

    noteSessionDiscarded(threadA);
    flushSync();
    expect(onlyFrame()).toBe(frame);

    noteSessionDiscarded(threadB);
    flushSync();
    expect(frames()).toEqual([]);
  });

  it("never embeds this host's T3 Code for a session on another fleet host", async () => {
    noteSessionMounted({
      hostKey: threadA,
      kind: "t3code",
      fleetHostKey: "peer-one",
      websocketPath: "",
      status: "running",
      t3codeEnvironmentId: "env-remote",
      t3codeThreadId: "thread-9",
    });
    mountPool();
    show(threadA, slotA);

    await vi.waitFor(() => expect(slotA.textContent).toContain("opens on the host that runs this workspace"), WAIT);
    expect(frames()).toEqual([]);
  });
});

describe("T3CodeFrameHost in a terminal split", () => {
  const created = "2026-04-29T00:00:00Z";
  const runtimeSession = (key: string) => ({
    key,
    workspace_id: "ws-1",
    target_key: "t3code",
    label: key === "chat-a" ? "Chat A" : "Chat B",
    kind: "t3code" as const,
    status: "running" as const,
    display_region: "panel",
    created_at: created,
  });
  const sessions = [runtimeSession("chat-a"), runtimeSession("chat-b")];
  const keyA = sessionHostKey("ws-1", undefined, "chat-a", created);
  const keyB = sessionHostKey("ws-1", undefined, "chat-b", created);
  let instance: object | null = null;
  let target: HTMLElement;
  let onSelect: ReturnType<typeof vi.fn<(sessionKey: string) => void>>;

  beforeEach(() => {
    resetSessionHostForTest();
    resetT3CodeFrameForTest();
    (window as Window & { __BASE_PATH__?: string }).__BASE_PATH__ = BASE_PATH;
    target = document.createElement("div");
    document.body.append(target);
    onSelect = vi.fn<(sessionKey: string) => void>();
    mountT3Session(keyA, "thread-a");
    mountT3Session(keyB, "thread-b");
    // Chat B is the selected one, so the toolbar's quick actions target it.
    instance = mount(T3CodeSplitTreeHarness, {
      target,
      props: {
        settings: settingsStore,
        node: {
          type: "split",
          id: "split-1",
          direction: "horizontal",
          ratio: 0.5,
          first: { type: "leaf", id: "leaf-a", sessionKey: "chat-a" },
          second: { type: "leaf", id: "leaf-b", sessionKey: "chat-b" },
        },
        sessions,
        initialSelected: "chat-b",
        onSelect,
      },
    });
    flushSync();
  });

  afterEach(() => {
    if (instance) flushSync(() => unmount(instance as never));
    instance = null;
    target.remove();
    delete (window as Window & { __BASE_PATH__?: string }).__BASE_PATH__;
    resetSessionHostForTest();
    resetT3CodeFrameForTest();
  });

  function slotOf(key: string): HTMLElement {
    const slot = getSessionSlotElement(key);
    expect(slot).not.toBeNull();
    return slot!;
  }

  async function frameOver(key: string): Promise<HTMLIFrameElement> {
    let frame: HTMLIFrameElement | null = null;
    await vi.waitFor(() => {
      frame = onlyFrame();
      expect(getComputedStyle(frame).visibility).toBe("visible");
      expectOver(frame, slotOf(key));
    }, WAIT);
    return frame!;
  }

  it("selects the chat whose placeholder is clicked", async () => {
    // Both chats claim the frame as they attach; chat B, attached last, holds it.
    const frame = await frameOver(keyB);

    await page.elementLocator(slotOf(keyA).querySelector(".t3code-workspace")!).click();

    expect(onSelect).toHaveBeenLastCalledWith("chat-a");
    expect(await frameOver(keyA)).toBe(frame);
  });

  it("moves the chat to the pane without it from that pane's button", async () => {
    const frame = await frameOver(keyB);
    const showHere = (key: string) =>
      page.elementLocator(slotOf(key)).getByRole("button", { name: "Show chat here" }).query();
    expect(showHere(keyB)).toBeNull();
    const button = showHere(keyA);
    expect(button).not.toBeNull();

    (button as HTMLElement).focus();
    await userEvent.keyboard("{Enter}");

    expect(await frameOver(keyA)).toBe(frame);
    await vi.waitFor(() => expect(document.activeElement).toBe(frame), WAIT);
    expect(onSelect).toHaveBeenLastCalledWith("chat-a");
    await vi.waitFor(() => expect(showHere(keyB)).not.toBeNull(), WAIT);
  });

  it("lets a drag that starts in Forge reach the pane under the chat", async () => {
    const frame = await frameOver(keyB);
    expect(getComputedStyle(frame).pointerEvents).not.toBe("none");

    document.body.dispatchEvent(new DragEvent("dragstart", { bubbles: true }));
    await vi.waitFor(() => expect(getComputedStyle(frame).pointerEvents).toBe("none"), WAIT);

    document.body.dispatchEvent(new DragEvent("dragend", { bubbles: true }));
    await vi.waitFor(() => expect(getComputedStyle(frame).pointerEvents).not.toBe("none"), WAIT);

    // A pane that takes the drop stops it from bubbling, and the source may
    // be gone before dragend; the chat still takes clicks afterwards.
    const pane = document.createElement("div");
    pane.addEventListener("drop", (event) => event.stopPropagation());
    document.body.append(pane);
    try {
      pane.dispatchEvent(new DragEvent("dragstart", { bubbles: true }));
      await vi.waitFor(() => expect(getComputedStyle(frame).pointerEvents).toBe("none"), WAIT);
      pane.dispatchEvent(new DragEvent("drop", { bubbles: true }));
      await vi.waitFor(() => expect(getComputedStyle(frame).pointerEvents).not.toBe("none"), WAIT);
    } finally {
      pane.remove();
    }

    // A source removed mid-drag sends no dragend here; the next pointer
    // move after the drag still frees the chat.
    document.body.dispatchEvent(new DragEvent("dragstart", { bubbles: true }));
    await vi.waitFor(() => expect(getComputedStyle(frame).pointerEvents).toBe("none"), WAIT);
    document.body.dispatchEvent(new PointerEvent("pointermove", { bubbles: true }));
    await vi.waitFor(() => expect(getComputedStyle(frame).pointerEvents).not.toBe("none"), WAIT);
  });

  it("opens Forge's palette from inside the chat", async () => {
    const frame = await frameOver(keyB);
    const seen: KeyboardEvent[] = [];
    const listener = (event: KeyboardEvent) => seen.push(event);
    window.addEventListener("keydown", listener);
    // T3 Code handles chords like this one in the capture phase and stops
    // them there.
    const t3Shortcut = (event: KeyboardEvent) => {
      if (event.ctrlKey && event.shiftKey) event.stopPropagation();
    };
    frame.contentWindow!.addEventListener("keydown", t3Shortcut, true);
    try {
      const chord = new KeyboardEvent("keydown", {
        key: "K",
        code: "KeyK",
        ctrlKey: true,
        shiftKey: true,
        bubbles: true,
        cancelable: true,
      });
      frame.contentDocument!.body.dispatchEvent(chord);
      const plain = new KeyboardEvent("keydown", { key: "k", bubbles: true, cancelable: true });
      frame.contentDocument!.body.dispatchEvent(plain);

      expect(chord.defaultPrevented).toBe(true);
      expect(seen.map((event) => [event.key, event.ctrlKey, event.shiftKey])).toEqual([["K", true, true]]);
    } finally {
      window.removeEventListener("keydown", listener);
      frame.contentWindow!.removeEventListener("keydown", t3Shortcut, true);
    }
  });

  it("moves the chat and its keyboard focus when the button is clicked", async () => {
    const frame = await frameOver(keyB);
    const button = page.elementLocator(slotOf(keyA)).getByRole("button", { name: "Show chat here" });

    await button.click();

    expect(await frameOver(keyA)).toBe(frame);
    await vi.waitFor(() => expect(document.activeElement).toBe(frame), WAIT);
  });

  it("selects the chat whose frame takes the keyboard", async () => {
    // Both chats claim the frame as they attach; chat B, attached last, holds it.
    await frameOver(keyB);
    // Chat A shows the frame while chat B is still the selected one.
    claimT3CodeFrame(keyA);
    flushSync();
    const frame = await frameOver(keyA);
    expect(onSelect).not.toHaveBeenCalled();

    await page.elementLocator(frame).click();

    await vi.waitFor(() => expect(document.activeElement).toBe(frame), WAIT);
    await vi.waitFor(() => expect(onSelect).toHaveBeenLastCalledWith("chat-a"), WAIT);
  });

  // Another frame on the page, such as an MCP widget, with something to type in.
  function otherFrame(): HTMLIFrameElement {
    const other = document.createElement("iframe");
    other.title = "Other frame";
    other.srcdoc = "<!doctype html><input aria-label='Other field'>";
    other.style.cssText = "position: absolute; left: 0; top: 450px; width: 200px; height: 60px;";
    document.body.append(other);
    return other;
  }

  function focusoutsOn(el: HTMLElement): EventTarget[] {
    const seen: EventTarget[] = [];
    el.addEventListener("focusout", (event) => seen.push(event.target!));
    return seen;
  }

  it("selects the chat whose frame takes the keyboard from another frame", async () => {
    await frameOver(keyB);
    claimT3CodeFrame(keyA);
    flushSync();
    const frame = await frameOver(keyA);
    const other = otherFrame();
    try {
      await vi.waitFor(() => expect(other.contentDocument?.querySelector("input")).not.toBeNull(), WAIT);
      await page.elementLocator(other).click();
      await vi.waitFor(() => expect(document.activeElement).toBe(other), WAIT);

      await page.elementLocator(frame).click();

      await vi.waitFor(() => expect(document.activeElement).toBe(frame), WAIT);
      await vi.waitFor(() => expect(onSelect).toHaveBeenLastCalledWith("chat-a"), WAIT);
    } finally {
      other.remove();
    }
  });

  it("reports the chat losing the keyboard to another frame", async () => {
    await frameOver(keyB);
    claimT3CodeFrame(keyA);
    flushSync();
    const frame = await frameOver(keyA);
    const other = otherFrame();
    try {
      await page.elementLocator(frame).click();
      await vi.waitFor(() => expect(onSelect).toHaveBeenLastCalledWith("chat-a"), WAIT);
      const focusouts = focusoutsOn(slotOf(keyA));

      await page.elementLocator(other).click();

      await vi.waitFor(() => expect(document.activeElement).toBe(other), WAIT);
      await vi.waitFor(() => expect(focusouts).toEqual([slotOf(keyA).firstElementChild]), WAIT);
    } finally {
      other.remove();
    }
  });

  it("reports the chat losing the keyboard to a click on content that takes no focus", async () => {
    await frameOver(keyB);
    claimT3CodeFrame(keyA);
    flushSync();
    const frame = await frameOver(keyA);
    const plain = document.createElement("div");
    plain.textContent = "Plain text";
    plain.style.cssText = "position: absolute; left: 0; top: 450px; width: 200px; height: 60px;";
    document.body.append(plain);
    try {
      await page.elementLocator(frame).click();
      await vi.waitFor(() => expect(onSelect).toHaveBeenLastCalledWith("chat-a"), WAIT);
      const focusouts = focusoutsOn(slotOf(keyA));

      await page.elementLocator(plain).click();

      await vi.waitFor(() => expect(document.activeElement).toBe(document.body), WAIT);
      await vi.waitFor(() => expect(focusouts).toEqual([slotOf(keyA).firstElementChild]), WAIT);
    } finally {
      plain.remove();
    }
  });
});
