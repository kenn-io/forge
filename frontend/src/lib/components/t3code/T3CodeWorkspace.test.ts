import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { flushSync } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  noteSessionMounted,
  registerSessionSlot,
  resetSessionHostForTest,
  sessionHostKey,
  setSessionSlotVisible,
} from "../../stores/session-host.svelte.ts";
import { claimT3CodeFrame, resetT3CodeFrameForTest, t3CodeFrameOwner } from "../../stores/t3code-frame.svelte.ts";
import T3CodeFrameHost from "./T3CodeFrameHost.svelte";
import T3CodeWorkspace from "./T3CodeWorkspace.svelte";

const hostKey = sessionHostKey("ws-1", undefined, "t3code", "2026-04-29T00:00:00Z");

// A session the pool shows in an on-screen slot, with the page's shared frame
// host beside it. jsdom lays nothing out, so the slot reports its own size.
function renderWorkspace(props: { disabled?: boolean } = {}) {
  const onConnectionChange = vi.fn();
  noteSessionMounted({
    hostKey,
    kind: "t3code",
    label: "T3 Code",
    websocketPath: "",
    status: "running",
    disabled: props.disabled ?? false,
    t3codeEnvironmentId: "env-local",
    t3codeThreadId: "thread-123",
  });
  const slot = document.createElement("div");
  slot.getBoundingClientRect = () => new DOMRect(0, 0, 400, 300);
  document.body.append(slot);
  registerSessionSlot(hostKey, slot);
  setSessionSlotVisible(hostKey, slot, true);
  render(T3CodeFrameHost);
  render(T3CodeWorkspace, {
    target: slot,
    props: {
      hostKey,
      environmentId: "env-local",
      threadId: "thread-123",
      label: "T3 Code",
      active: true,
      onConnectionChange,
      ...props,
    },
  });
  flushSync();
  return { onConnectionChange, frame: () => screen.getByTitle("T3 Code chat") as HTMLIFrameElement };
}

// Replaces the frame's document, as a navigation to a server response would.
function serveFrame(iframe: HTMLIFrameElement, html: string, path: string): void {
  const doc = iframe.contentDocument!;
  const root = doc.documentElement ?? doc.appendChild(doc.createElement("html"));
  root.innerHTML = html;
  iframe.contentWindow!.history.replaceState(null, "", path);
}

// The proxy's T3 Code page carries the injected embed script, which strips the
// proxy prefix from the frame URL.
function serveT3Page(iframe: HTMLIFrameElement): void {
  serveFrame(iframe, '<head><script data-forge-t3-embed="1"></script></head><body></body>', "/env-local/thread-123");
}

// A reload of the stripped path reaches Forge's SPA catch-all, which serves
// Forge's own app with no embed script.
function serveForgeApp(iframe: HTMLIFrameElement): void {
  serveFrame(iframe, '<head></head><body><div id="app"></div></body>', "/env-local/thread-123");
}

// jsdom does not implement inert, so read the property the way a browser
// applies it: an inert ancestor makes the whole subtree inert.
function isInert(element: Element): boolean {
  for (let node: Element | null = element; node; node = node.parentElement) {
    if ((node as HTMLElement).inert === true) return true;
  }
  return false;
}

describe("T3CodeWorkspace", () => {
  beforeEach(() => {
    resetSessionHostForTest();
    resetT3CodeFrameForTest();
  });

  afterEach(() => {
    cleanup();
    document.body.replaceChildren();
    resetSessionHostForTest();
    resetT3CodeFrameForTest();
  });

  it("connects when the proxied T3 Code page loads", async () => {
    const { onConnectionChange, frame } = renderWorkspace();
    expect(frame().getAttribute("src")).toBe("/api/t3code/env-local/thread-123?forge-embed");

    serveT3Page(frame());
    await fireEvent.load(frame());

    expect(onConnectionChange).toHaveBeenCalledWith(true);
    expect(onConnectionChange).not.toHaveBeenCalledWith(false);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("shows Retry when the proxy answers with an HTTP error page, and connects after a retry", async () => {
    const { onConnectionChange, frame } = renderWorkspace();

    serveFrame(
      frame(),
      '<head><meta name="forge-t3-error" content="upstream" data-status="503" data-runtime="/demo/.t3/userdata/server-runtime.json" data-origin="http://127.0.0.1:3773" data-cli="/demo/.t3/bin/t3"></head><body></body>',
      "/api/t3code/env-local/thread-123?forge-embed",
    );
    await fireEvent.load(frame());

    expect(screen.getByRole("alert").textContent).toContain("HTTP 503");
    await fireEvent.click(screen.getByText("Diagnostics"));
    expect(screen.getByText("/demo/.t3/userdata/server-runtime.json")).toBeTruthy();
    expect(screen.getByText("http://127.0.0.1:3773/.well-known/t3/environment")).toBeTruthy();
    expect(screen.getByText("/demo/.t3/bin/t3")).toBeTruthy();
    expect(screen.getByRole("alert").textContent).not.toContain("thread-123");
    expect(screen.getByText("t3 service status")).toBeTruthy();
    expect(onConnectionChange).toHaveBeenCalledWith(false);
    expect(onConnectionChange).not.toHaveBeenCalledWith(true);

    const failed = frame();
    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    // Retry loads the embed URL again in a fresh frame.
    expect(frame()).not.toBe(failed);
    expect(frame().getAttribute("src")).toBe("/api/t3code/env-local/thread-123?forge-embed");
    serveT3Page(frame());
    await fireEvent.load(frame());

    expect(screen.queryByRole("alert")).toBeNull();
    expect(onConnectionChange).toHaveBeenLastCalledWith(true);
  });

  it("explains how to fix a missing CLI when the server is already running", async () => {
    const { frame } = renderWorkspace();
    serveFrame(
      frame(),
      '<meta name="forge-t3-error" content="cli" data-searched="C:\\Demo\\.t3\\runtime\\versions\\0.1.16\\t3.exe&#10;C:\\Demo\\.t3\\bin\\t3.cmd">',
      frame().src,
    );
    await fireEvent.load(frame());
    expect(screen.getByRole("alert").textContent).toContain("Forge’s PATH");
    await fireEvent.click(screen.getByText("Diagnostics"));
    expect(screen.getByRole("alert").textContent).toContain("C:\\Demo\\.t3\\bin\\t3.cmd");
  });

  it("diagnoses an unrecognized page without exposing its contents or URL", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    const { frame } = renderWorkspace();
    serveFrame(frame(), "<body>private response</body>", frame().src + "&prompt=private");
    await fireEvent.load(frame());
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain("missing the T3 Code embed script");
    expect(alert.textContent).not.toContain("private");
    expect(warn).toHaveBeenCalledWith("T3 Code panel failed", expect.stringContaining("embed script"));
    expect(JSON.stringify(warn.mock.calls)).not.toContain("private");
    warn.mockRestore();
  });

  it("moves the chat to a pane whose Retry is pressed", async () => {
    const { frame } = renderWorkspace();
    serveFrame(frame(), "<head></head><body>upstream unavailable</body>", "/api/t3code/env-local/thread-123");
    await fireEvent.load(frame());
    // Another visible chat holds the shared frame.
    claimT3CodeFrame("other-chat" as typeof hostKey);
    flushSync();

    await fireEvent.pointerDown(screen.getByRole("button", { name: "Retry" }));

    expect(t3CodeFrameOwner()).toBe(hostKey);
  });

  it("points an escaped frame back at the proxy once, then shows Retry if it escapes again", async () => {
    const { onConnectionChange, frame } = renderWorkspace();
    const iframe = frame();

    serveForgeApp(iframe);
    await fireEvent.load(iframe);

    expect(iframe.contentWindow!.location.pathname).toBe("/api/t3code/env-local/thread-123");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(onConnectionChange).not.toHaveBeenCalledWith(true);

    serveForgeApp(iframe);
    await fireEvent.load(iframe);

    expect(screen.getByRole("alert").textContent).toContain("left the Forge proxy");
    expect(onConnectionChange).toHaveBeenCalledWith(false);
    expect(onConnectionChange).not.toHaveBeenCalledWith(true);
  });

  it("recovers from each escape that follows a successful load", async () => {
    const { onConnectionChange, frame } = renderWorkspace();
    const iframe = frame();

    for (let round = 0; round < 2; round++) {
      serveForgeApp(iframe);
      await fireEvent.load(iframe);
      expect(iframe.contentWindow!.location.pathname).toBe("/api/t3code/env-local/thread-123");
      serveT3Page(iframe);
      await fireEvent.load(iframe);
    }

    expect(screen.queryByRole("alert")).toBeNull();
    expect(onConnectionChange).toHaveBeenLastCalledWith(true);
  });

  it.each([
    { disabled: true, inert: true },
    { disabled: false, inert: false },
  ])(
    "makes the loaded frame inert only while the session is disabled (disabled: $disabled)",
    async ({ disabled, inert }) => {
      const { frame } = renderWorkspace({ disabled });
      serveT3Page(frame());
      await fireEvent.load(frame());

      expect(isInert(frame())).toBe(inert);
    },
  );

  it("does not embed this host's T3 Code for a session on another fleet host", () => {
    const onConnectionChange = vi.fn();
    noteSessionMounted({
      hostKey,
      kind: "t3code",
      fleetHostKey: "peer-one",
      websocketPath: "",
      status: "running",
      t3codeEnvironmentId: "env-remote",
      t3codeThreadId: "thread-9",
    });
    render(T3CodeFrameHost);
    render(T3CodeWorkspace, {
      props: {
        hostKey,
        environmentId: "env-remote",
        threadId: "thread-9",
        fleetHostKey: "peer-one",
        label: "T3 Code",
        active: true,
        onConnectionChange,
      },
    });

    expect(screen.queryByTitle("T3 Code chat")).toBeNull();
    expect(screen.getByRole("status").textContent).toContain("opens on the host that runs this workspace");
    expect(onConnectionChange).toHaveBeenCalledWith(false);
  });

  it("shows a fallback state when thread metadata is missing", () => {
    const onConnectionChange = vi.fn();
    render(T3CodeWorkspace, {
      props: {
        hostKey,
        environmentId: "",
        threadId: "",
        label: "T3 Code",
        active: true,
        onConnectionChange,
      },
    });

    expect(screen.getByText(/thread metadata is missing/i)).toBeTruthy();
    expect(onConnectionChange).toHaveBeenCalledWith(false);
  });
});
