import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { Effect } from "effect";
import { makeAppRuntime, type OwnedAppRuntime } from "../../app/runtime.js";
import { createSettingsStore } from "../../stores/settings.svelte.js";
import { STORES_KEY } from "../../context.js";
import type { WorkspaceDetail } from "./workspace-detail.js";
import WorkspaceInfo from "./WorkspaceInfo.svelte";
import XtermTerminalPaneTestHarness from "./XtermTerminalPaneTestHarness.svelte";

const controlledSockets: ControlledWebSocket[] = [];

class ControlledWebSocket extends EventTarget {
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSING = 2;
  static readonly CLOSED = 3;
  readonly CONNECTING = ControlledWebSocket.CONNECTING;
  readonly OPEN = ControlledWebSocket.OPEN;
  readonly CLOSING = ControlledWebSocket.CLOSING;
  readonly CLOSED = ControlledWebSocket.CLOSED;
  binaryType: BinaryType = "arraybuffer";
  readyState = ControlledWebSocket.CONNECTING;
  readonly sent: Array<string | ArrayBufferView> = [];

  constructor(readonly url: string) {
    super();
    controlledSockets.push(this);
    queueMicrotask(() => {
      this.readyState = ControlledWebSocket.OPEN;
      this.dispatchEvent(new Event("open"));
    });
  }

  close(): void {
    this.readyState = ControlledWebSocket.CLOSED;
  }

  send(data: string | ArrayBufferLike | Blob | ArrayBufferView): void {
    if (typeof data === "string" || ArrayBuffer.isView(data)) this.sent.push(data);
  }

  receive(text: string): void {
    const bytes = new TextEncoder().encode(text);
    this.dispatchEvent(new MessageEvent("message", { data: bytes.buffer }));
  }

  receiveControl(text: string): void {
    this.dispatchEvent(new MessageEvent("message", { data: text }));
  }

  sentText(): string[] {
    return this.sent.map((frame) => (typeof frame === "string" ? frame : new TextDecoder().decode(frame)));
  }
}

describe("XtermTerminalPane focus", () => {
  let runtime: OwnedAppRuntime;

  beforeEach(() => {
    runtime = makeAppRuntime();
    controlledSockets.length = 0;
  });

  afterEach(async () => {
    await Effect.runPromise(runtime.disposeEffect);
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it.each([
    { name: "composing", composing: true, keyCode: 13, authorized: false },
    { name: "Safari composition confirmation", composing: false, keyCode: 229, authorized: false },
    { name: "ordinary", composing: false, keyCode: 13, authorized: true },
  ])(
    "handles a trusted $name key without granting composition gestures",
    async ({ composing, keyCode, authorized }) => {
      vi.stubGlobal("WebSocket", ControlledWebSocket);
      // Playwright supplies a trusted keydown; vary only the browser's IME fields.
      vi.spyOn(KeyboardEvent.prototype, "isComposing", "get").mockReturnValue(composing);
      vi.spyOn(KeyboardEvent.prototype, "keyCode", "get").mockReturnValue(keyCode);
      const write = vi.spyOn(navigator.clipboard, "write").mockResolvedValue(undefined);
      const target = document.createElement("div");
      target.style.width = "600px";
      target.style.height = "400px";
      document.body.appendChild(target);
      const component = mount(XtermTerminalPaneTestHarness, {
        target,
        props: { runtime, websocketPath: "/ws/v1/workspaces/ws-1/runtime/sessions/s1/terminal", active: true },
        context: new Map([[STORES_KEY, { settings: createSettingsStore() }]]),
      });
      try {
        await vi.waitFor(() => {
          expect(controlledSockets).toHaveLength(1);
          expect(target.querySelector(".xterm-helper-textarea")).not.toBeNull();
        });
        const socket = controlledSockets[0]!;
        socket.receiveControl(JSON.stringify({ type: "replay_ready" }));
        // Flush xterm's parser before clearing startup messages.
        socket.receive("\x1b[?u");
        await vi.waitFor(() => expect(socket.sentText()).toContain("\x1b[?0u"));
        target.querySelector<HTMLTextAreaElement>(".xterm-helper-textarea")!.focus();
        socket.sent.length = 0;
        const events: boolean[] = [];
        target.addEventListener("keydown", (event) => events.push(event.isTrusted), { once: true, capture: true });
        await userEvent.keyboard("{Enter}");
        expect(events).toEqual([true]);
        const claims = socket
          .sentText()
          .filter((frame) => frame.startsWith("{") && JSON.parse(frame).type === "claim_resize");
        expect(claims).toHaveLength(authorized ? 1 : 0);
        expect(write).toHaveBeenCalledTimes(authorized ? 1 : 0);
        if (authorized) {
          socket.receive("\x1b]52;c;Y29waWVk\x07");
          const item = write.mock.calls[0]![0][0]!;
          const blob = await item.getType("text/plain");
          expect(await blob.text()).toBe("copied");
        }
      } finally {
        await unmount(component);
        target.remove();
      }
    },
  );

  it("keeps Escape in a focused terminal while Workspace info is open", async () => {
    vi.stubGlobal("WebSocket", ControlledWebSocket);
    const target = document.createElement("div");
    target.style.cssText = "width: 600px; height: 400px";
    document.body.appendChild(target);
    const terminal = mount(XtermTerminalPaneTestHarness, {
      target,
      props: { runtime, websocketPath: "/ws/v1/workspaces/ws-1/runtime/sessions/s1/terminal", active: true },
      context: new Map([[STORES_KEY, { settings: createSettingsStore() }]]),
    });
    const info = mount(WorkspaceInfo, {
      target,
      props: {
        workspace: {
          repo_name: "widgets",
          item_number: 7,
          git_head_ref: "topic",
          worktree_path: "/tmp/worktree",
        } as WorkspaceDetail,
      },
    });
    try {
      await vi.waitFor(() => {
        expect(controlledSockets).toHaveLength(1);
        expect(target.querySelector(".xterm-helper-textarea")).not.toBeNull();
      });
      const socket = controlledSockets[0]!;
      socket.receiveControl(JSON.stringify({ type: "replay_ready" }));
      socket.receive("\x1b[?u");
      await vi.waitFor(() => expect(socket.sentText()).toContain("\x1b[?0u"));
      const trigger = page.getByRole("button", { name: "Workspace info" });
      const dialog = page.getByRole("dialog", { name: "Workspace info" });
      await trigger.click();
      await expect.element(dialog).toBeVisible();

      // Focus moves without a press, which would close the popover.
      const input = target.querySelector<HTMLTextAreaElement>(".xterm-helper-textarea")!;
      input.focus();
      socket.sent.length = 0;
      await userEvent.keyboard("{Escape}");
      await vi.waitFor(() => expect(socket.sentText()).toContain("\x1b"));
      expect(document.activeElement).toBe(input);
      await expect.element(dialog).toBeVisible();

      (dialog.element() as HTMLElement).focus();
      await userEvent.keyboard("{Escape}");
      await expect.element(dialog).not.toBeInTheDocument();
      expect(document.activeElement).toBe(trigger.element());
    } finally {
      await unmount(info);
      await unmount(terminal);
      target.remove();
    }
  });

  it("claims resize authority and uses active terminal keyboard modes for semantic keys", async () => {
    vi.stubGlobal("WebSocket", ControlledWebSocket);

    const target = document.createElement("div");
    target.style.width = "600px";
    target.style.height = "400px";
    target.dataset.terminalSoftwareKeyboard = "manual";
    const composer = document.createElement("textarea");
    document.body.appendChild(target);
    document.body.appendChild(composer);
    const props = $state({
      runtime,
      websocketPath: "/ws/v1/workspaces/ws-1/runtime/sessions/s1/terminal",
      active: true,
    });
    const component = mount(XtermTerminalPaneTestHarness, {
      target,
      props,
      context: new Map([[STORES_KEY, { settings: createSettingsStore() }]]),
    });
    try {
      await vi.waitFor(() => {
        expect(controlledSockets).toHaveLength(1);
        expect(target.querySelector(".xterm-helper-textarea")).not.toBeNull();
      });
      const socket = controlledSockets[0]!;

      socket.sent.length = 0;
      composer.focus();
      expect(component.sendKey("ArrowUp")).toBe(false);
      expect(socket.sent).toEqual([]);
      expect(document.activeElement).toBe(composer);

      socket.receiveControl(JSON.stringify({ type: "replay_ready" }));
      socket.sent.length = 0;
      socket.receive("\x1b[?1h\x1b[?u");
      await vi.waitFor(() => expect(socket.sentText()).toContain("\x1b[?0u"));
      socket.sent.length = 0;
      composer.focus();
      expect(component.sendKey("ArrowUp")).toBe(true);
      await vi.waitFor(() => expect(socket.sent.length).toBeGreaterThanOrEqual(2));
      expect(document.activeElement).toBe(composer);
      expect(target.querySelector(".xterm-helper-textarea")).toHaveAttribute("inputmode", "none");
      let frames = socket.sentText();
      expect(JSON.parse(frames[0]!)).toMatchObject({ type: "claim_resize" });
      expect(frames.slice(1)).toEqual(["\x1bOA"]);

      socket.receive("\x1b[?1l\x1b[>3u\x1b[?u");
      await vi.waitFor(() => expect(socket.sentText()).toContain("\x1b[?3u"));
      socket.sent.length = 0;
      expect(component.sendKey("ArrowUp")).toBe(true);
      await vi.waitFor(() => expect(socket.sent.length).toBeGreaterThanOrEqual(3));
      frames = socket.sentText();
      expect(JSON.parse(frames[0]!)).toMatchObject({ type: "claim_resize" });
      expect(frames.slice(1)).toEqual(["\x1b[A", "\x1b[1;1:3A"]);
    } finally {
      unmount(component);
      target.remove();
      composer.remove();
    }
  });

  it("turns an unscrollable agent wheel gesture into cursor input", async () => {
    vi.stubGlobal("WebSocket", ControlledWebSocket);

    const target = document.createElement("div");
    target.style.width = "600px";
    target.style.height = "400px";
    document.body.appendChild(target);
    const props = $state({
      runtime,
      websocketPath: "/api/v1/workspaces/ws-1/runtime/sessions/s1/attach",
      active: true,
      cursorWheelInput: true,
    });
    const component = mount(XtermTerminalPaneTestHarness, {
      target,
      props,
      context: new Map([[STORES_KEY, { settings: createSettingsStore() }]]),
    });
    try {
      await vi.waitFor(() => {
        expect(controlledSockets).toHaveLength(1);
        expect(target.querySelector(".xterm-screen")).not.toBeNull();
      });
      controlledSockets[0]!.sent.length = 0;

      const screen = target.querySelector(".xterm-screen");
      expect(screen).not.toBeNull();
      const defaultAllowed = screen!.dispatchEvent(
        new WheelEvent("wheel", { bubbles: true, cancelable: true, deltaY: -120 }),
      );

      expect(defaultAllowed).toBe(false);
      await vi.waitFor(() => {
        const frames = controlledSockets[0]!.sent.map((frame) =>
          typeof frame === "string" ? frame : new TextDecoder().decode(frame),
        );
        expect(frames).toContain("\x1b[A");
      });
    } finally {
      unmount(component);
      target.remove();
    }
  });

  it("moves keyboard focus into the terminal when it is created active", async () => {
    const target = document.createElement("div");
    target.style.width = "600px";
    target.style.height = "400px";
    document.body.appendChild(target);
    const props = $state({
      runtime,
      websocketPath: "/api/v1/workspaces/ws-1/runtime/sessions/s1/attach",
      active: true,
    });
    const component = mount(XtermTerminalPaneTestHarness, {
      target,
      props,
      context: new Map([[STORES_KEY, { settings: createSettingsStore() }]]),
    });
    try {
      await vi.waitFor(() => {
        expect(target.querySelector(".xterm-helper-textarea")).not.toBeNull();
      });
      await vi.waitFor(() => {
        expect(document.activeElement).toBe(target.querySelector(".xterm-helper-textarea"));
      });
    } finally {
      unmount(component);
      target.remove();
    }
  });

  it("constructs without stealing focus when autofocus is disabled", async () => {
    const target = document.createElement("div");
    target.style.width = "600px";
    target.style.height = "400px";
    document.body.appendChild(target);
    const button = document.createElement("button");
    document.body.appendChild(button);
    button.focus();
    const props = $state({
      runtime,
      websocketPath: "/api/v1/workspaces/ws-1/runtime/sessions/s1/attach",
      active: true,
      autoFocus: false,
    });
    const component = mount(XtermTerminalPaneTestHarness, {
      target,
      props,
      context: new Map([[STORES_KEY, { settings: createSettingsStore() }]]),
    });
    try {
      await vi.waitFor(() => {
        expect(target.querySelector(".xterm-helper-textarea")).not.toBeNull();
      });
      expect(document.activeElement).toBe(button);
    } finally {
      unmount(component);
      target.remove();
      button.remove();
    }
  });

  it("does not steal focus when an already-mounted terminal becomes active", async () => {
    const target = document.createElement("div");
    target.style.width = "600px";
    target.style.height = "400px";
    document.body.appendChild(target);
    const button = document.createElement("button");
    document.body.appendChild(button);
    const props = $state({
      runtime,
      websocketPath: "/api/v1/workspaces/ws-1/runtime/sessions/s1/attach",
      active: false,
    });
    const component = mount(XtermTerminalPaneTestHarness, {
      target,
      props,
      context: new Map([[STORES_KEY, { settings: createSettingsStore() }]]),
    });
    try {
      await vi.waitFor(() => {
        expect(target.querySelector(".xterm-helper-textarea")).not.toBeNull();
      });
      button.focus();
      expect(document.activeElement).toBe(button);

      props.active = true;
      flushSync();
      await vi.waitFor(() => {
        expect(target.querySelector(".xterm-helper-textarea")).not.toBeNull();
      });
      expect(document.activeElement).toBe(button);
    } finally {
      unmount(component);
      target.remove();
      button.remove();
    }
  });

  it("does not steal focus from a button focused during the async init window", async () => {
    const target = document.createElement("div");
    target.style.width = "600px";
    target.style.height = "400px";
    document.body.appendChild(target);
    const button = document.createElement("button");
    document.body.appendChild(button);
    const props = $state({
      runtime,
      websocketPath: "/api/v1/workspaces/ws-1/runtime/sessions/s1/attach",
      active: true,
    });
    const component = mount(XtermTerminalPaneTestHarness, {
      target,
      props,
      context: new Map([[STORES_KEY, { settings: createSettingsStore() }]]),
    });
    try {
      // Mount captures the focus intent synchronously, before the font-load
      // race in start() resolves — focusing the button here lands inside
      // that async window, the same way live-remounting under an open
      // settings popover would.
      button.focus();
      expect(document.activeElement).toBe(button);

      await vi.waitFor(() => {
        expect(target.querySelector(".xterm-helper-textarea")).not.toBeNull();
      });
      expect(document.activeElement).toBe(button);
    } finally {
      unmount(component);
      target.remove();
      button.remove();
    }
  });

  it("does not steal focus from a control inside an open dialog", async () => {
    const target = document.createElement("div");
    target.style.width = "600px";
    target.style.height = "400px";
    document.body.appendChild(target);
    const dialog = document.createElement("div");
    dialog.setAttribute("role", "dialog");
    const dialogInput = document.createElement("input");
    dialog.appendChild(dialogInput);
    document.body.appendChild(dialog);
    dialogInput.focus();
    expect(document.activeElement).toBe(dialogInput);

    const props = $state({
      runtime,
      websocketPath: "/api/v1/workspaces/ws-1/runtime/sessions/s1/attach",
      active: true,
    });
    const component = mount(XtermTerminalPaneTestHarness, {
      target,
      props,
      context: new Map([[STORES_KEY, { settings: createSettingsStore() }]]),
    });
    try {
      await vi.waitFor(() => {
        expect(target.querySelector(".xterm-helper-textarea")).not.toBeNull();
      });
      expect(document.activeElement).toBe(dialogInput);
    } finally {
      unmount(component);
      target.remove();
      dialog.remove();
    }
  });

  it("does not let a queued soft focus steal focus from a combobox opened during async init", async () => {
    const target = document.createElement("div");
    target.style.width = "600px";
    target.style.height = "400px";
    target.tabIndex = -1;
    document.body.appendChild(target);
    const combobox = document.createElement("button");
    combobox.setAttribute("role", "combobox");
    combobox.setAttribute("aria-haspopup", "listbox");
    combobox.setAttribute("aria-expanded", "true");
    document.body.appendChild(combobox);

    const props = $state({
      runtime,
      websocketPath: "/api/v1/workspaces/ws-1/runtime/sessions/s1/attach",
      active: true,
      autoFocus: false,
    });
    const component = mount(XtermTerminalPaneTestHarness, {
      target,
      props,
      context: new Map([[STORES_KEY, { settings: createSettingsStore() }]]),
    });
    try {
      // Flush Svelte's mount binding while xterm is still waiting on async font
      // readiness, queue a soft focus, then move focus to an open combobox
      // before startup completes.
      flushSync();
      expect(target.querySelector(".xterm-helper-textarea")).toBeNull();
      expect(component.focus({ soft: true })).toBe(true);
      combobox.focus();
      expect(document.activeElement).toBe(combobox);

      await vi.waitFor(() => {
        expect(target.querySelector(".xterm-helper-textarea")).not.toBeNull();
      });
      expect(document.activeElement).toBe(combobox);
    } finally {
      unmount(component);
      target.remove();
      combobox.remove();
    }
  });

  it("honors a queued soft focus when focus stayed on the terminal wrapper during async init", async () => {
    const target = document.createElement("div");
    target.style.width = "600px";
    target.style.height = "400px";
    target.tabIndex = -1;
    document.body.appendChild(target);

    const props = $state({
      runtime,
      websocketPath: "/api/v1/workspaces/ws-1/runtime/sessions/s1/attach",
      active: true,
      autoFocus: false,
    });
    const component = mount(XtermTerminalPaneTestHarness, {
      target,
      props,
      context: new Map([[STORES_KEY, { settings: createSettingsStore() }]]),
    });
    try {
      flushSync();
      expect(target.querySelector(".xterm-helper-textarea")).toBeNull();
      expect(component.focus({ soft: true })).toBe(true);
      target.focus();
      expect(document.activeElement).toBe(target);

      await vi.waitFor(() => {
        expect(document.activeElement).toBe(target.querySelector(".xterm-helper-textarea"));
      });
    } finally {
      unmount(component);
      target.remove();
    }
  });
});
