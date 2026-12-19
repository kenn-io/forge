import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Effect } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { RexStatus, TerminalSettings as TerminalSettingsValue } from "../../api/types.js";
import { makeAppRuntime, type OwnedAppRuntime } from "../../app/runtime.js";
import { makeStartupSnapshot } from "../../../test/startupSnapshot.js";

const {
  mockGetTerminalSettings,
  mockRexStatus,
  mockSetTerminalSettings,
  mockTerminalStore,
  mockUpdateSettings,
  runtime,
} = vi.hoisted(() => {
  const defaultTerminal: TerminalSettingsValue = {
    backend: "tmux",
    rex_endpoint: "",
    font_family: "",
    font_size: 14,
    scrollback: 1000,
    line_height: 1,
    letter_spacing: 0,
    cursor_blink: true,
    font_ligatures: false,
    hide_tmux_status: false,
    graphics: true,
    tmux_mouse: true,
    retained_sessions: 10,
  };
  const store = { terminal: { ...defaultTerminal } };
  return {
    mockGetTerminalSettings: vi.fn(() => store.terminal),
    mockSetTerminalSettings: vi.fn((terminal: TerminalSettingsValue) => {
      store.terminal = terminal;
    }),
    mockRexStatus: vi.fn<(endpoint: string | null) => RexStatus>(),
    mockTerminalStore: { defaultTerminal, store },
    mockUpdateSettings: vi.fn(),
    runtime: { current: undefined as unknown as OwnedAppRuntime },
  };
});

vi.mock("../../context.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../context.js")>();
  return {
    ...actual,
    getStores: () => ({
      settings: {
        getTerminalSettings: mockGetTerminalSettings,
        setTerminalSettings: mockSetTerminalSettings,
      },
    }),
  };
});

vi.mock("../../api/types.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/types.js")>();
  return {
    ...actual,
    DEFAULT_TERMINAL_SETTINGS: mockTerminalStore.defaultTerminal,
  };
});

vi.mock("../../app/runtime-context.js", () => ({
  getAppRuntime: () => runtime.current,
}));

import TerminalSettings from "./TerminalSettings.svelte";

function settingsResponse(terminal: TerminalSettingsValue) {
  return makeStartupSnapshot({ terminal });
}

describe("TerminalSettings", () => {
  afterEach(async () => {
    cleanup();
    await Effect.runPromise(runtime.current.disposeEffect);
    vi.unstubAllGlobals();
    mockSetTerminalSettings.mockReset();
    mockSetTerminalSettings.mockImplementation((terminal) => {
      mockTerminalStore.store.terminal = terminal;
    });
    mockGetTerminalSettings.mockClear();
    mockTerminalStore.store.terminal = {
      ...mockTerminalStore.defaultTerminal,
    };
    mockUpdateSettings.mockReset();
    mockRexStatus.mockReset();
  });

  beforeEach(() => {
    runtime.current = makeAppRuntime();
    const fetch: typeof globalThis.fetch = async (input, init) => {
      const request = input instanceof Request ? input : new Request(input, init);
      const url = new URL(request.url);
      if (request.method === "GET" && url.pathname === "/api/v1/settings/terminal/rex") {
        return Response.json(mockRexStatus(url.searchParams.get("endpoint")));
      }
      const body = await request.clone().json();
      if (
        typeof body !== "object" ||
        body === null ||
        !("terminal" in body) ||
        typeof body.terminal !== "object" ||
        body.terminal === null
      ) {
        return Response.json({ detail: "invalid terminal settings" }, { status: 400 });
      }
      const updated = await mockUpdateSettings({ terminal: body.terminal });
      return Response.json(settingsResponse(updated.terminal));
    };
    vi.stubGlobal("fetch", fetch);
  });

  it("keeps an invalid retention limit local until corrected", async () => {
    render(TerminalSettings, {
      props: { terminal: { ...mockTerminalStore.defaultTerminal }, onUpdate: vi.fn() },
    });
    const input = screen.getByLabelText(/^Retained terminal sessions/);
    await fireEvent.input(input, { target: { value: "101" } });
    expect(screen.getByRole("alert").textContent).toContain("0 to 100");
    expect((screen.getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(true);
    expect(mockUpdateSettings).not.toHaveBeenCalled();
    await fireEvent.input(input, { target: { value: "50" } });
    expect(screen.queryByRole("alert")).toBeNull();
    expect((screen.getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it.each([0, 50])("persists %i retained sessions without falling back to the default", async (retainedSessions) => {
    const updated = {
      ...mockTerminalStore.defaultTerminal,
      retained_sessions: retainedSessions,
    };
    mockUpdateSettings.mockResolvedValue({ terminal: updated });
    const onUpdate = vi.fn();

    render(TerminalSettings, {
      props: {
        terminal: { ...mockTerminalStore.defaultTerminal },
        onUpdate,
      },
    });

    const retentionInput = screen.getByLabelText(/^Retained terminal sessions/) as HTMLInputElement;
    await fireEvent.input(retentionInput, {
      target: { value: String(retainedSessions) },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(mockUpdateSettings).toHaveBeenCalledWith({ terminal: updated });
      expect(onUpdate).toHaveBeenCalledWith(updated);
    });

    await fireEvent.click(screen.getByRole("button", { name: "Reset" }));
    expect(retentionInput.value).toBe("10");
  });

  it("enables save after editing and persists the font family", async () => {
    mockUpdateSettings.mockResolvedValue({
      terminal: {
        backend: "tmux",
        rex_endpoint: "",
        font_family: '"Iosevka Term", monospace',
        font_size: 14,
        scrollback: 1000,
        line_height: 1,
        letter_spacing: 0,
        cursor_blink: true,
        font_ligatures: false,
        hide_tmux_status: false,
        graphics: true,
        tmux_mouse: true,
        retained_sessions: 10,
      },
    });
    const onUpdate = vi.fn();

    render(TerminalSettings, {
      props: {
        terminal: {
          backend: "tmux",
          rex_endpoint: "",
          font_family: "",
          font_size: 14,
          scrollback: 1000,
          line_height: 1,
          letter_spacing: 0,
          cursor_blink: true,
          font_ligatures: false,
          hide_tmux_status: false,
          graphics: true,
          tmux_mouse: true,
          retained_sessions: 10,
        },
        onUpdate,
      },
    });

    const input = screen.getByLabelText("Monospace font family");
    const saveButton = screen.getByRole("button", { name: "Save" });

    await fireEvent.input(input, {
      target: { value: '"Iosevka Term", monospace' },
    });

    await waitFor(() => {
      expect((saveButton as HTMLButtonElement).disabled).toBe(false);
    });

    await fireEvent.click(saveButton);

    await waitFor(() => {
      expect(mockUpdateSettings).toHaveBeenCalledWith({
        terminal: {
          backend: "tmux",
          rex_endpoint: "",
          font_family: '"Iosevka Term", monospace',
          font_size: 14,
          scrollback: 1000,
          line_height: 1,
          letter_spacing: 0,
          cursor_blink: true,
          font_ligatures: false,
          hide_tmux_status: false,
          graphics: true,
          tmux_mouse: true,
          retained_sessions: 10,
        },
      });
    });
    await waitFor(() => {
      expect(onUpdate).toHaveBeenCalledWith({
        backend: "tmux",
        rex_endpoint: "",
        font_family: '"Iosevka Term", monospace',
        font_size: 14,
        scrollback: 1000,
        line_height: 1,
        letter_spacing: 0,
        cursor_blink: true,
        font_ligatures: false,
        hide_tmux_status: false,
        graphics: true,
        tmux_mouse: true,
        retained_sessions: 10,
      });
    });
    expect(mockSetTerminalSettings).toHaveBeenCalledWith({
      backend: "tmux",
      rex_endpoint: "",
      font_family: '"Iosevka Term", monospace',
      font_size: 14,
      scrollback: 1000,
      line_height: 1,
      letter_spacing: 0,
      cursor_blink: true,
      font_ligatures: false,
      hide_tmux_status: false,
      graphics: true,
      tmux_mouse: true,
      retained_sessions: 10,
    });
  });

  it("persists terminal sizing options", async () => {
    mockUpdateSettings.mockResolvedValue({
      terminal: {
        backend: "tmux",
        rex_endpoint: "",
        font_family: "",
        font_size: 18,
        scrollback: 5000,
        line_height: 1.15,
        letter_spacing: 1,
        cursor_blink: false,
        font_ligatures: false,
        hide_tmux_status: false,
        graphics: true,
        tmux_mouse: true,
        retained_sessions: 10,
      },
    });
    const onUpdate = vi.fn();

    render(TerminalSettings, {
      props: {
        terminal: {
          backend: "tmux",
          rex_endpoint: "",
          font_family: "",
          font_size: 14,
          scrollback: 1000,
          line_height: 1,
          letter_spacing: 0,
          cursor_blink: true,
          font_ligatures: false,
          hide_tmux_status: false,
          graphics: true,
          tmux_mouse: true,
          retained_sessions: 10,
        },
        onUpdate,
      },
    });

    await fireEvent.input(screen.getByLabelText("Font size"), {
      target: { value: "18" },
    });
    await fireEvent.input(screen.getByLabelText("Scrollback"), {
      target: { value: "5000" },
    });
    await fireEvent.input(screen.getByLabelText("Line height"), {
      target: { value: "1.15" },
    });
    await fireEvent.input(screen.getByLabelText("Letter spacing"), {
      target: { value: "1" },
    });
    await fireEvent.click(screen.getByLabelText("Cursor blink"));
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(mockUpdateSettings).toHaveBeenCalledWith({
        terminal: {
          backend: "tmux",
          rex_endpoint: "",
          font_family: "",
          font_size: 18,
          scrollback: 5000,
          line_height: 1.15,
          letter_spacing: 1,
          cursor_blink: false,
          font_ligatures: false,
          hide_tmux_status: false,
          graphics: true,
          tmux_mouse: true,
          retained_sessions: 10,
        },
      });
    });
  });

  it("persists font ligatures for xterm.js", async () => {
    mockUpdateSettings.mockResolvedValue({
      terminal: {
        backend: "tmux",
        rex_endpoint: "",
        font_family: "",
        font_size: 14,
        scrollback: 1000,
        line_height: 1,
        letter_spacing: 0,
        cursor_blink: true,
        font_ligatures: true,
        hide_tmux_status: false,
        graphics: true,
        tmux_mouse: true,
        retained_sessions: 10,
      },
    });
    const onUpdate = vi.fn();

    render(TerminalSettings, {
      props: {
        terminal: {
          backend: "tmux",
          rex_endpoint: "",
          font_family: "",
          font_size: 14,
          scrollback: 1000,
          line_height: 1,
          letter_spacing: 0,
          cursor_blink: true,
          font_ligatures: false,
          hide_tmux_status: false,
          graphics: true,
          tmux_mouse: true,
          retained_sessions: 10,
        },
        onUpdate,
      },
    });

    await fireEvent.click(screen.getByLabelText("Font ligatures"));
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(mockUpdateSettings).toHaveBeenCalledWith({
        terminal: {
          backend: "tmux",
          rex_endpoint: "",
          font_family: "",
          font_size: 14,
          scrollback: 1000,
          line_height: 1,
          letter_spacing: 0,
          cursor_blink: true,
          font_ligatures: true,
          hide_tmux_status: false,
          graphics: true,
          tmux_mouse: true,
          retained_sessions: 10,
        },
      });
    });
  });

  it("persists hidden tmux status preference for new sessions", async () => {
    mockUpdateSettings.mockResolvedValue({
      terminal: {
        backend: "tmux",
        rex_endpoint: "",
        font_family: "",
        font_size: 14,
        scrollback: 1000,
        line_height: 1,
        letter_spacing: 0,
        cursor_blink: true,
        font_ligatures: false,
        hide_tmux_status: true,
        graphics: true,
        tmux_mouse: true,
        retained_sessions: 10,
      },
    });

    render(TerminalSettings, {
      props: {
        terminal: {
          backend: "tmux",
          rex_endpoint: "",
          font_family: "",
          font_size: 14,
          scrollback: 1000,
          line_height: 1,
          letter_spacing: 0,
          cursor_blink: true,
          font_ligatures: false,
          hide_tmux_status: false,
          graphics: true,
          tmux_mouse: true,
          retained_sessions: 10,
        },
        onUpdate: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByLabelText("Hide tmux status line in new sessions"));
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(mockUpdateSettings).toHaveBeenCalledWith({
        terminal: {
          backend: "tmux",
          rex_endpoint: "",
          font_family: "",
          font_size: 14,
          scrollback: 1000,
          line_height: 1,
          letter_spacing: 0,
          cursor_blink: true,
          font_ligatures: false,
          hide_tmux_status: true,
          graphics: true,
          tmux_mouse: true,
          retained_sessions: 10,
        },
      });
    });
  });

  it("persists tmux mouse mode for managed sessions", async () => {
    const updated = {
      ...mockTerminalStore.defaultTerminal,
      tmux_mouse: false,
    };
    mockUpdateSettings.mockResolvedValue({ terminal: updated });

    render(TerminalSettings, {
      props: {
        terminal: { ...mockTerminalStore.defaultTerminal },
        onUpdate: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByLabelText("Enable tmux mouse mode"));
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(mockUpdateSettings).toHaveBeenCalledWith({ terminal: updated });
    });
  });

  it("persists terminal graphics support", async () => {
    const updated = {
      ...mockTerminalStore.defaultTerminal,
      graphics: false,
    };
    mockUpdateSettings.mockResolvedValue({ terminal: updated });

    render(TerminalSettings, {
      props: {
        terminal: { ...mockTerminalStore.defaultTerminal },
        onUpdate: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByLabelText("Display SIXEL and iTerm terminal images"));
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(mockUpdateSettings).toHaveBeenCalledWith({ terminal: updated });
    });
  });

  it("does not update when saving terminal settings fails", async () => {
    mockUpdateSettings.mockRejectedValueOnce(new Error("validation failed"));
    const warnSpy = vi.spyOn(console, "warn").mockImplementation(() => {});
    const onUpdate = vi.fn();

    try {
      render(TerminalSettings, {
        props: {
          terminal: {
            backend: "tmux",
            rex_endpoint: "",
            font_family: "",
            font_size: 14,
            scrollback: 1000,
            line_height: 1,
            letter_spacing: 0,
            cursor_blink: true,
            font_ligatures: false,
            hide_tmux_status: false,
            graphics: true,
            tmux_mouse: true,
            retained_sessions: 10,
          },
          onUpdate,
        },
      });

      await fireEvent.input(screen.getByLabelText("Font size"), {
        target: { value: "17" },
      });
      await fireEvent.click(screen.getByRole("button", { name: "Save" }));

      await waitFor(() => {
        expect(mockUpdateSettings).toHaveBeenCalledTimes(1);
      });
      expect(onUpdate).not.toHaveBeenCalled();
    } finally {
      warnSpy.mockRestore();
    }
  });

  it("normalizes empty numeric drafts before saving", async () => {
    mockUpdateSettings.mockResolvedValue({
      terminal: {
        backend: "tmux",
        rex_endpoint: "",
        font_family: "",
        font_size: 14,
        scrollback: 1000,
        line_height: 1,
        letter_spacing: 0,
        cursor_blink: true,
        font_ligatures: false,
        hide_tmux_status: false,
        graphics: true,
        tmux_mouse: true,
        retained_sessions: 10,
      },
    });

    render(TerminalSettings, {
      props: {
        terminal: {
          backend: "tmux",
          rex_endpoint: "",
          font_family: "",
          font_size: 18,
          scrollback: 5000,
          line_height: 1.15,
          letter_spacing: 1,
          cursor_blink: true,
          font_ligatures: false,
          hide_tmux_status: false,
          graphics: true,
          tmux_mouse: true,
          retained_sessions: 10,
        },
        onUpdate: vi.fn(),
      },
    });

    await fireEvent.input(screen.getByLabelText("Font size"), {
      target: { value: "" },
    });
    await fireEvent.input(screen.getByLabelText("Scrollback"), {
      target: { value: "" },
    });
    await fireEvent.input(screen.getByLabelText("Line height"), {
      target: { value: "" },
    });
    await fireEvent.input(screen.getByLabelText("Letter spacing"), {
      target: { value: "" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(mockUpdateSettings).toHaveBeenCalledWith({
        terminal: {
          backend: "tmux",
          rex_endpoint: "",
          font_family: "",
          font_size: 14,
          scrollback: 1000,
          line_height: 1,
          letter_spacing: 0,
          cursor_blink: true,
          font_ligatures: false,
          hide_tmux_status: false,
          graphics: true,
          tmux_mouse: true,
          retained_sessions: 10,
        },
      });
    });
  });

  it("reverts unsaved live preview settings on unmount", async () => {
    const { unmount } = render(TerminalSettings, {
      props: {
        terminal: {
          backend: "tmux",
          rex_endpoint: "",
          font_family: "",
          font_size: 14,
          scrollback: 1000,
          line_height: 1,
          letter_spacing: 0,
          cursor_blink: true,
          font_ligatures: false,
          hide_tmux_status: false,
          graphics: true,
          tmux_mouse: true,
          retained_sessions: 10,
        },
        livePreview: true,
        onUpdate: vi.fn(),
      },
    });
    mockSetTerminalSettings.mockClear();

    await fireEvent.input(screen.getByLabelText("Font size"), {
      target: { value: "19" },
    });
    expect(mockSetTerminalSettings).toHaveBeenLastCalledWith({
      backend: "tmux",
      rex_endpoint: "",
      font_family: "",
      font_size: 19,
      scrollback: 1000,
      line_height: 1,
      letter_spacing: 0,
      cursor_blink: true,
      font_ligatures: false,
      hide_tmux_status: false,
      graphics: true,
      tmux_mouse: true,
      retained_sessions: 10,
    });

    unmount();

    expect(mockSetTerminalSettings).toHaveBeenLastCalledWith({
      backend: "tmux",
      rex_endpoint: "",
      font_family: "",
      font_size: 14,
      scrollback: 1000,
      line_height: 1,
      letter_spacing: 0,
      cursor_blink: true,
      font_ligatures: false,
      hide_tmux_status: false,
      graphics: true,
      tmux_mouse: true,
      retained_sessions: 10,
    });
  });

  it("keeps the saved live preview baseline when unmounted after saving", async () => {
    mockUpdateSettings.mockResolvedValue({
      terminal: {
        backend: "tmux",
        rex_endpoint: "",
        font_family: "",
        font_size: 19,
        scrollback: 1000,
        line_height: 1,
        letter_spacing: 0,
        cursor_blink: true,
        font_ligatures: false,
        hide_tmux_status: false,
        graphics: true,
        tmux_mouse: true,
        retained_sessions: 10,
      },
    });
    const { unmount } = render(TerminalSettings, {
      props: {
        terminal: {
          backend: "tmux",
          rex_endpoint: "",
          font_family: "",
          font_size: 14,
          scrollback: 1000,
          line_height: 1,
          letter_spacing: 0,
          cursor_blink: true,
          font_ligatures: false,
          hide_tmux_status: false,
          graphics: true,
          tmux_mouse: true,
          retained_sessions: 10,
        },
        livePreview: true,
        onUpdate: vi.fn(),
      },
    });

    await fireEvent.input(screen.getByLabelText("Font size"), {
      target: { value: "19" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => {
      expect(mockUpdateSettings).toHaveBeenCalledTimes(1);
    });
    mockSetTerminalSettings.mockClear();

    unmount();

    expect(mockSetTerminalSettings).not.toHaveBeenCalled();
    expect(mockGetTerminalSettings()).toEqual({
      backend: "tmux",
      rex_endpoint: "",
      font_family: "",
      font_size: 19,
      scrollback: 1000,
      line_height: 1,
      letter_spacing: 0,
      cursor_blink: true,
      font_ligatures: false,
      hide_tmux_status: false,
      graphics: true,
      tmux_mouse: true,
      retained_sessions: 10,
    });
  });

  it("previews draft terminal settings when live preview is enabled", async () => {
    render(TerminalSettings, {
      props: {
        terminal: {
          backend: "tmux",
          rex_endpoint: "",
          font_family: "",
          font_size: 14,
          scrollback: 1000,
          line_height: 1,
          letter_spacing: 0,
          cursor_blink: true,
          font_ligatures: false,
          hide_tmux_status: false,
          graphics: true,
          tmux_mouse: true,
          retained_sessions: 10,
        },
        livePreview: true,
        onUpdate: vi.fn(),
      },
    });
    mockSetTerminalSettings.mockClear();

    await fireEvent.input(screen.getByLabelText("Font size"), {
      target: { value: "19" },
    });

    expect(mockSetTerminalSettings).toHaveBeenLastCalledWith({
      backend: "tmux",
      rex_endpoint: "",
      font_family: "",
      font_size: 19,
      scrollback: 1000,
      line_height: 1,
      letter_spacing: 0,
      cursor_blink: true,
      font_ligatures: false,
      hide_tmux_status: false,
      graphics: true,
      tmux_mouse: true,
      retained_sessions: 10,
    });
  });

  it("filters fonts in the chooser", async () => {
    render(TerminalSettings, {
      props: {
        terminal: {
          backend: "tmux",
          rex_endpoint: "",
          font_family: "",
          font_size: 14,
          scrollback: 1000,
          line_height: 1,
          letter_spacing: 0,
          cursor_blink: true,
          font_ligatures: false,
          hide_tmux_status: false,
          graphics: true,
          tmux_mouse: true,
          retained_sessions: 10,
        },
        onUpdate: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Choose" }));

    const filter = screen.getByRole("searchbox", { name: "Filter fonts" });
    await fireEvent.input(filter, {
      target: { value: "fira" },
    });

    expect(screen.getByRole("button", { name: /Fira Code/ })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /JetBrains Mono/ })).toBeNull();

    await fireEvent.keyDown(filter, { key: "Escape" });

    expect((filter as HTMLInputElement).value).toBe("");
    expect(screen.getByRole("dialog", { name: "Choose monospace font" })).toBeTruthy();
  });

  it("explains when the browser shares no installed fonts", async () => {
    const queryLocalFonts = vi.fn().mockResolvedValue([]);
    vi.stubGlobal("queryLocalFonts", queryLocalFonts);

    render(TerminalSettings, {
      props: {
        terminal: { ...mockTerminalStore.defaultTerminal },
        onUpdate: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Choose" }));

    expect(await screen.findByText(/did not share any installed fonts/)).toBeTruthy();
    expect(screen.queryByText(/No local monospace fonts were found/)).toBeNull();

    queryLocalFonts.mockResolvedValue([
      { family: "Example Mono", fullName: "Example Mono", postscriptName: "ExampleMono", style: "Regular" },
    ]);
    await fireEvent.click(screen.getByRole("button", { name: "Try again" }));

    expect(await screen.findByRole("button", { name: /Example Mono/ })).toBeTruthy();
    expect(queryLocalFonts).toHaveBeenCalledTimes(2);
  });

  it("persists a font selected from the chooser", async () => {
    const selectedFontFamily = '"Fira Code", monospace';
    mockUpdateSettings.mockResolvedValue({
      terminal: {
        ...mockTerminalStore.defaultTerminal,
        backend: "tmux",
        rex_endpoint: "",
        font_family: selectedFontFamily,
      },
    });
    const onUpdate = vi.fn();

    render(TerminalSettings, {
      props: {
        terminal: { ...mockTerminalStore.defaultTerminal },
        onUpdate,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Choose" }));
    await fireEvent.click(screen.getByRole("button", { name: /Fira Code/ }));
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(mockUpdateSettings).toHaveBeenCalledWith({
        terminal: {
          ...mockTerminalStore.defaultTerminal,
          backend: "tmux",
          rex_endpoint: "",
          font_family: selectedFontFamily,
        },
      });
      expect(onUpdate).toHaveBeenCalledWith({
        ...mockTerminalStore.defaultTerminal,
        backend: "tmux",
        rex_endpoint: "",
        font_family: selectedFontFamily,
      });
    });
  });

  it("replaces the preferred font while preserving fallbacks", async () => {
    render(TerminalSettings, {
      props: {
        terminal: {
          backend: "tmux",
          rex_endpoint: "",
          font_family: '"Iosevka Term", "SF Mono", Menlo, monospace',
          font_size: 14,
          scrollback: 1000,
          line_height: 1,
          letter_spacing: 0,
          cursor_blink: true,
          font_ligatures: false,
          hide_tmux_status: false,
          graphics: true,
          tmux_mouse: true,
          retained_sessions: 10,
        },
        onUpdate: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Choose" }));
    await fireEvent.click(screen.getByRole("button", { name: /Fira Code/ }));

    expect((screen.getByLabelText("Monospace font family") as HTMLInputElement).value).toBe(
      '"Fira Code", "SF Mono", Menlo, monospace',
    );
  });

  it("saves the built-in PTY without probing Rex", async () => {
    const updated: TerminalSettingsValue = { ...mockTerminalStore.defaultTerminal, backend: "pty_owner" };
    mockUpdateSettings.mockResolvedValue({ terminal: updated });
    render(TerminalSettings, { props: { terminal: { ...mockTerminalStore.defaultTerminal }, onUpdate: vi.fn() } });

    await fireEvent.click(screen.getByTitle("Terminal multiplexer"));
    await fireEvent.click(screen.getByRole("option", { name: "Built-in PTY" }));
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(mockUpdateSettings).toHaveBeenCalledWith({ terminal: updated }));
    expect(mockRexStatus).not.toHaveBeenCalled();
  });

  it("checks Rex when it is chosen and saves the switch", async () => {
    mockRexStatus.mockReturnValue({ state: "ready", version: "1.0.1", endpoint: "unix:///run/user/1000/rex.sock" });
    const updated: TerminalSettingsValue = { ...mockTerminalStore.defaultTerminal, backend: "rex" };
    mockUpdateSettings.mockResolvedValue({ terminal: updated });
    const onUpdate = vi.fn();
    render(TerminalSettings, {
      props: { terminal: { ...mockTerminalStore.defaultTerminal }, onUpdate },
    });
    // A host on tmux is not probed until Rex is chosen.
    expect(mockRexStatus).not.toHaveBeenCalled();
    expect(screen.queryByLabelText(/^Rex socket/)).toBeNull();

    await fireEvent.click(screen.getByTitle("Terminal multiplexer"));
    await fireEvent.click(screen.getByRole("option", { name: "Rex" }));

    expect(await screen.findByText("Rex 1.0.1 ready")).toBeTruthy();
    expect(mockRexStatus).toHaveBeenCalledWith(null);
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => {
      expect(mockUpdateSettings).toHaveBeenCalledWith({ terminal: updated });
      expect(onUpdate).toHaveBeenCalledWith(updated);
    });
  });

  it("says what to fix when Rex is not ready and rechecks the socket being typed", async () => {
    mockRexStatus.mockImplementation((endpoint) =>
      endpoint === "/srv/rex/server.sock"
        ? { state: "ready", version: "1.0.2", endpoint: "unix:///srv/rex/server.sock" }
        : {
            state: "not_running",
            detail: "Rex is installed, but its server is not running. Start it with `rex server start`.",
          },
    );
    render(TerminalSettings, {
      props: { terminal: { ...mockTerminalStore.defaultTerminal, backend: "rex" }, onUpdate: vi.fn() },
    });

    // A host already on Rex shows its state without being asked.
    expect(await screen.findByText(/Start it with `rex server start`/)).toBeTruthy();

    const socket = screen.getByLabelText(/^Rex socket/);
    await fireEvent.input(socket, { target: { value: " /srv/rex/server.sock " } });
    await fireEvent.change(socket);

    expect(await screen.findByText("Rex 1.0.2 ready")).toBeTruthy();
    expect(mockRexStatus).toHaveBeenLastCalledWith("/srv/rex/server.sock");
    expect(screen.queryByText(/Start it with/)).toBeNull();
  });

  it("keeps a Rex host on Rex when the options popover is reset and saved", async () => {
    const rexHost: TerminalSettingsValue = {
      ...mockTerminalStore.defaultTerminal,
      backend: "rex",
      rex_endpoint: "unix:///srv/rex/server.sock",
      font_size: 18,
    };
    mockTerminalStore.store.terminal = rexHost;
    // Only the appearance returns to its default.
    const updated: TerminalSettingsValue = { ...rexHost, font_size: 14 };
    mockUpdateSettings.mockResolvedValue({ terminal: updated });
    // The popover has no multiplexer control to notice a change in.
    render(TerminalSettings, { props: { terminal: rexHost, onUpdate: vi.fn(), compact: true } });
    expect(screen.queryByTitle("Terminal multiplexer")).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "Reset" }));
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(mockUpdateSettings).toHaveBeenCalledWith({ terminal: updated });
    });
  });

  it("links to the install guide when Rex is missing", async () => {
    mockRexStatus.mockReturnValue({
      state: "not_installed",
      detail: "Rex is not installed on this host. Install Rex 1.0.1 or later.",
    });
    render(TerminalSettings, {
      props: { terminal: { ...mockTerminalStore.defaultTerminal, backend: "rex" }, onUpdate: vi.fn() },
    });

    const guide = (await screen.findByRole("link", { name: "Installation guide" })) as HTMLAnchorElement;
    expect(guide.href).toBe("https://www.superlogical.com/rex/docs/installation");
  });
});
