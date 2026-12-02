import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Effect, Layer } from "effect";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { ApiProblemError } from "../../api/effect-errors.js";
import type { MCPSettings as MCPSettingsType, MCPSettingsUpdate } from "../../api/types.js";
import * as flash from "../../stores/flash.svelte.js";

const mockPersistSettings = vi.hoisted(() => vi.fn());
const mockRestart = vi.hoisted(() => vi.fn());

vi.mock("../../stores/settings-workflow.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../stores/settings-workflow.js")>();
  return {
    ...actual,
    SettingsWorkflowLive: Layer.mock(actual.SettingsWorkflow)({
      persist: (request) => mockPersistSettings(request),
      restart: Effect.suspend(() => mockRestart()),
    }),
  };
});

import MCPSettings from "./MCPSettings.svelte";
import SettingsRuntimeHarness from "./SettingsRuntimeHarness.svelte";

function mcpSettings(overrides: Partial<MCPSettingsType> = {}): MCPSettingsType {
  return {
    enabled: false,
    restart_required: false,
    active_requires_auth: false,
    ...overrides,
  };
}

function renderMCPSettings(mcp: MCPSettingsType, onUpdate = vi.fn(), onRestarted = vi.fn()): void {
  render(SettingsRuntimeHarness, {
    props: { component: MCPSettings, componentProps: { mcp, onUpdate, onRestarted } },
  });
}

describe("MCPSettings", () => {
  afterEach(() => {
    cleanup();
    mockPersistSettings.mockReset();
    mockRestart.mockReset();
    for (const item of flash.getFlashes()) flash.dismissFlash(item.id);
  });

  it.each([false, true])("refreshes untouched MCP fields and preserves edited drafts: %s", async (dirty) => {
    const onUpdate = vi.fn();
    const onRestarted = vi.fn();
    const initial = mcpSettings({ port: 8091 });
    const view = render(SettingsRuntimeHarness, {
      props: { component: MCPSettings, componentProps: { mcp: initial, onUpdate, onRestarted } },
    });
    if (dirty) await fireEvent.input(screen.getByLabelText("Port"), { target: { value: "8093" } });
    const updated = mcpSettings({ enabled: true, port: 8092 });
    await view.rerender({ componentProps: { mcp: updated, onUpdate, onRestarted } });
    await waitFor(() =>
      expect((screen.getByLabelText("Port") as HTMLInputElement).value).toBe(dirty ? "8093" : "8092"),
    );
    expect((screen.getByRole("checkbox", { name: "Enable MCP companion" }) as HTMLInputElement).checked).toBe(true);
    if (dirty) {
      let saved: unknown;
      mockPersistSettings.mockImplementation((request) => {
        saved = request();
        return Effect.succeed({ mcp: updated });
      });
      await fireEvent.click(screen.getByRole("button", { name: "Save MCP companion" }));
      await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
      expect(saved).toEqual({ mcp: { enabled: true, port: 8093, diff_cache_mb: 0 } });
    }
  });

  it("saves blank overrides as backend defaults and shows the restart state", async () => {
    const onUpdate = vi.fn();
    const saved = mcpSettings({ enabled: true, restart_required: true });
    mockPersistSettings.mockReturnValue(Effect.succeed({ mcp: saved }));
    renderMCPSettings(mcpSettings(), onUpdate);

    await fireEvent.click(screen.getByRole("checkbox", { name: "Enable MCP companion" }));
    await fireEvent.click(screen.getByRole("button", { name: "Save MCP companion" }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({
      mcp: { enabled: true, port: 0, diff_cache_mb: 0 },
    });
    expect(onUpdate).toHaveBeenCalledWith(saved);
    expect(screen.getByText("The MCP companion will start after Forge restarts.")).toBeTruthy();
  });

  it("edits numeric overrides and clears them back to backend defaults", async () => {
    const updates: MCPSettingsUpdate[] = [];
    mockPersistSettings.mockImplementation((request) => {
      const update = request().mcp ?? {};
      updates.push(update);
      return Effect.succeed({ mcp: mcpSettings(update) });
    });
    renderMCPSettings(mcpSettings());

    const port = screen.getByLabelText(/Port/);
    const diffCache = screen.getByLabelText(/Diff cache/);
    await fireEvent.input(port, { target: { value: "9092" } });
    await fireEvent.input(diffCache, { target: { value: "256" } });
    await fireEvent.click(screen.getByRole("button", { name: "Save MCP companion" }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledTimes(1));
    expect(updates[0]).toEqual({ enabled: false, port: 9092, diff_cache_mb: 256 });

    await fireEvent.input(port, { target: { value: "" } });
    await fireEvent.input(diffCache, { target: { value: "" } });
    await fireEvent.click(screen.getByRole("button", { name: "Save MCP companion" }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledTimes(2));
    expect(updates[1]).toEqual({ enabled: false, port: 0, diff_cache_mb: 0 });
  });

  it("shows unset numeric overrides as blank rather than zero", () => {
    renderMCPSettings(mcpSettings({ enabled: true, port: 0, diff_cache_mb: 0 }));

    expect((screen.getByLabelText(/Port/) as HTMLInputElement).value).toBe("");
    expect((screen.getByLabelText(/Diff cache/) as HTMLInputElement).value).toBe("");
    expect(screen.getByRole("button", { name: "Save MCP companion" })).toHaveProperty("disabled", true);
  });

  it("increments the port by a whole number", async () => {
    renderMCPSettings(mcpSettings({ port: 8091 }));
    const port = screen.getByLabelText(/Port/) as HTMLInputElement;
    await fireEvent.keyDown(port, { key: "ArrowUp" });
    expect(port.value).toBe("8092");
  });

  it("shows the active endpoint and a token-safe client configuration", () => {
    renderMCPSettings(
      mcpSettings({
        enabled: true,
        active_url: "http://127.0.0.1:8092/mcp",
        active_requires_auth: true,
      }),
    );

    expect(screen.getByText("http://127.0.0.1:8092/mcp")).toBeTruthy();
    const copyButton = screen.getByRole("button", {
      name: "Copy MCP client configuration",
    });
    const configuration = copyButton.closest(".kit-code-block")?.textContent ?? "";
    expect(configuration).toContain("Bearer ${KENN_FORGE_API_TOKEN}");
    expect(configuration).not.toContain("secret-token");
    const authNote = document.querySelector(".auth-note")?.textContent ?? "";
    expect(authNote).toContain("token_path");
    expect(authNote).toContain("kenn-forge daemon status --json");
  });

  it("distinguishes a companion that remains active until restart", () => {
    renderMCPSettings(
      mcpSettings({
        enabled: false,
        restart_required: true,
        active_url: "http://127.0.0.1:8092/mcp",
      }),
    );

    expect(screen.getByText("The active companion will stop after Forge restarts.")).toBeTruthy();
    expect(screen.getByText(/It remains active until the daemon restarts\./)).toBeTruthy();
  });

  it("offers a restart only when one is required", () => {
    renderMCPSettings(mcpSettings({ enabled: true, active_url: "http://127.0.0.1:8092/mcp" }));
    expect(screen.queryByRole("button", { name: "Restart now" })).toBeNull();

    cleanup();
    renderMCPSettings(
      mcpSettings({
        enabled: true,
        port: 9093,
        restart_required: true,
        active_url: "http://127.0.0.1:8092/mcp",
      }),
    );
    expect(screen.getByText(/Restart Forge to apply these settings\./)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Restart now" })).toHaveProperty("disabled", false);
  });

  it("requires unsaved edits to be saved or reset before restarting", async () => {
    const saved = mcpSettings({ enabled: true, port: 9094, restart_required: true });
    mockPersistSettings.mockReturnValue(Effect.succeed({ mcp: saved }));
    renderMCPSettings(mcpSettings({ enabled: true, port: 9093, restart_required: true }));

    const restart = screen.getByRole("button", { name: "Restart now" });
    const port = screen.getByLabelText(/Port/);
    await fireEvent.input(port, { target: { value: "9094" } });
    expect(restart).toHaveProperty("disabled", true);
    expect(screen.getByText("Save or reset your changes to restart.")).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Reset" }));
    expect(restart).toHaveProperty("disabled", false);
    expect(screen.queryByText("Save or reset your changes to restart.")).toBeNull();
    await fireEvent.input(port, { target: { value: "9094" } });
    await fireEvent.click(screen.getByRole("button", { name: "Save MCP companion" }));
    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    await waitFor(() => expect(restart).toHaveProperty("disabled", false));
  });

  it("restarts Forge and shows the endpoint it comes back with", async () => {
    const onRestarted = vi.fn();
    const back = mcpSettings({
      enabled: true,
      port: 9093,
      active_url: "http://127.0.0.1:9093/mcp",
    });
    let finish: (value: { mcp: MCPSettingsType }) => void = () => {};
    mockRestart.mockReturnValue(
      Effect.callback<{ mcp: MCPSettingsType }>((resume) => {
        finish = (value) => resume(Effect.succeed(value));
      }),
    );
    renderMCPSettings(mcpSettings({ enabled: true, port: 9093, restart_required: true }), vi.fn(), onRestarted);

    await fireEvent.click(screen.getByRole("button", { name: "Restart now" }));

    const restarting = await screen.findByRole("button", { name: "Restarting…" });
    expect(restarting).toHaveProperty("disabled", true);
    expect(screen.getByText("Waiting for Forge to restart. This page reconnects by itself.")).toBeTruthy();
    expect(screen.getByRole("checkbox", { name: "Enable MCP companion" })).toHaveProperty("disabled", true);
    expect(screen.getByLabelText(/Port/)).toHaveProperty("disabled", true);

    finish({ mcp: back });

    expect(await screen.findByText("http://127.0.0.1:9093/mcp")).toBeTruthy();
    expect(document.querySelector(".restart-banner")).toBeNull();
    expect(mockRestart).toHaveBeenCalledOnce();
    expect(onRestarted).toHaveBeenCalledWith({ mcp: back });
  });

  it("keeps the restart offer when Forge refuses to restart", async () => {
    mockRestart.mockReturnValue(
      Effect.fail(
        new ApiProblemError({
          operation: "POST /settings/restart",
          httpStatus: 501,
          problem: { status: 501, detail: "Restart Forge the way you started it." },
        }),
      ),
    );
    renderMCPSettings(
      mcpSettings({
        enabled: true,
        port: 9093,
        restart_required: true,
        active_url: "http://127.0.0.1:8092/mcp",
      }),
    );

    await fireEvent.click(screen.getByRole("button", { name: "Restart now" }));

    await waitFor(() =>
      expect(flash.getFlash()).toMatchObject({
        message: "Restart Forge the way you started it.",
        tone: "danger",
      }),
    );
    expect(screen.getByRole("button", { name: "Restart now" })).toHaveProperty("disabled", false);
    expect(screen.getByText(/Restart Forge to apply these settings\./)).toBeTruthy();
  });
});
