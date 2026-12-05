import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { DEFAULT_TERMINAL_SETTINGS } from "../../api/types.js";
import {
  noteSessionDiscarded,
  noteSessionMounted,
  registerSessionSlot,
  requestSessionFocus,
  resetSessionHostForTest,
  sessionHostKey,
  setSessionSlotVisible,
} from "../../stores/session-host.svelte.ts";
import { resetT3CodeFrameForTest } from "../../stores/t3code-frame.svelte.ts";
import SessionTerminalPool from "../terminal/SessionTerminalPoolRuntimeHarness.svelte";

const WAIT = 10_000;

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
    expect(frame.getAttribute("src")).toBe("/__browser-test/t3code/api/t3code/env-local/thread-a");
    const doc = frame.contentDocument;

    hide(threadA, slotA);
    show(threadB, slotB);

    expect(await waitForShownFrame(slotB)).toBe(frame);
    await vi.waitFor(() => expect(navigations(frame).at(-1)).toBe("/env-local/thread-b"), WAIT);
    expect(frame.getAttribute("src")).toBe("/__browser-test/t3code/api/t3code/env-local/thread-a");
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

  it("puts Focus Terminal's keyboard focus in the shared frame", async () => {
    mountT3Session(threadA, "thread-a");
    mountPool();
    show(threadA, slotA);
    const frame = await waitForShownFrame(slotA);

    requestSessionFocus(threadA);
    flushSync();

    await vi.waitFor(() => expect(document.activeElement).toBe(frame), WAIT);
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
