import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Effect, Layer } from "effect";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import type { FleetSettings as FleetSettingsType } from "../../api/types.js";
import * as flash from "../../stores/flash.svelte.js";

const mockUpdateFleetSettings = vi.hoisted(() => vi.fn());
const mockRestart = vi.hoisted(() => vi.fn());

vi.mock("../../stores/settings-workflow.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../stores/settings-workflow.js")>();
  return {
    ...actual,
    SettingsWorkflowLive: Layer.mock(actual.SettingsWorkflow)({
      updateFleet: (request) => mockUpdateFleetSettings(request),
      restart: Effect.suspend(() => mockRestart()),
    }),
  };
});

import FleetSettings from "./FleetSettings.svelte";
import SettingsRuntimeHarness from "./SettingsRuntimeHarness.svelte";

afterEach(() => {
  for (const item of flash.getFlashes()) flash.dismissFlash(item.id);
});

function fleetSettings(overrides: Partial<FleetSettingsType> = {}): FleetSettingsType {
  return {
    enabled: false,
    role: "hub",
    members: [],
    enrollments: [],
    peer_timeout: "2s",
    sessions: { include_unmanaged_details: false },
    restart_required: false,
    ...overrides,
  };
}

function renderFleetSettings(fleet: FleetSettingsType, onUpdate = vi.fn(), onRestarted = vi.fn()): void {
  render(SettingsRuntimeHarness, {
    props: { component: FleetSettings, componentProps: { fleet, onUpdate, onRestarted } },
  });
}

describe("FleetSettings", () => {
  afterEach(() => {
    cleanup();
    mockUpdateFleetSettings.mockReset();
    mockRestart.mockReset();
  });

  it.each([false, true])("refreshes saved fields while preserving dirty drafts: %s", async (dirty) => {
    const initial = fleetSettings();
    const onUpdate = vi.fn();
    const onRestarted = vi.fn();
    const view = render(SettingsRuntimeHarness, {
      props: { component: FleetSettings, componentProps: { fleet: initial, onUpdate, onRestarted } },
    });
    if (dirty) {
      await fireEvent.input(screen.getByLabelText("Member request timeout"), { target: { value: "7s" } });
    }
    const updated = fleetSettings({ enabled: true, peer_timeout: "4s" });
    await view.rerender({ componentProps: { fleet: updated, onUpdate, onRestarted } });
    await waitFor(() =>
      expect((screen.getByLabelText("Member request timeout") as HTMLInputElement).value).toBe(dirty ? "7s" : "4s"),
    );
    expect((screen.getByRole("checkbox", { name: "Enable fleet federation" }) as HTMLInputElement).checked).toBe(true);
    if (dirty) {
      mockUpdateFleetSettings.mockReturnValue(Effect.succeed(updated));
      await fireEvent.click(screen.getByRole("button", { name: "Save fleet federation" }));
      await waitFor(() =>
        expect(mockUpdateFleetSettings).toHaveBeenCalledWith({
          enabled: true,
          peer_timeout: "7s",
          sessions: { include_unmanaged_details: false },
        }),
      );
    }
  });

  it("shows hub membership and enrollment state", () => {
    renderFleetSettings(
      fleetSettings({
        enabled: true,
        members: [
          {
            node_id: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
            name: "Build spoke",
            base_url: "https://build.example",
            state: "active",
          },
        ],
        enrollments: [
          {
            id: "11111111111111111111111111111111",
            hub_base_url: "https://hub.example",
            hub_node_id: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
            created_at: "2026-08-22T10:00:00Z",
            expires_at: "2026-08-22T11:00:00Z",
            spoke_base_url: "https://new-spoke.example",
            node_id: "cccccccccccccccccccccccccccccccc",
            spoke_name: "New spoke",
            spoke_platform: "linux",
            protocol_version: 3,
            state: "pending",
            updated_at: "2026-08-22T10:00:00Z",
          },
        ],
      }),
    );

    expect(screen.getByText("Federation hub")).toBeTruthy();
    expect(screen.getByRole("table", { name: "Federation member status" })).toBeTruthy();
    expect(screen.getByText("Build spoke")).toBeTruthy();
    expect(screen.getByRole("link", { name: "https://build.example" }).getAttribute("href")).toBe(
      "https://build.example",
    );
    expect(screen.getByRole("region", { name: "Enrollment activity" })).toBeTruthy();
    expect(screen.getByText("New spoke")).toBeTruthy();
  });

  it("shows a spoke's hub binding", () => {
    renderFleetSettings(
      fleetSettings({
        enabled: true,
        role: "spoke",
        hub: {
          node_id: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
          name: "Studio",
          base_url: "https://studio.example",
        },
      }),
    );

    expect(screen.getByText("Federation spoke")).toBeTruthy();
    expect(screen.getByRole("region", { name: "Hub binding" })).toBeTruthy();
    expect(screen.getByText("Studio")).toBeTruthy();
    expect(screen.getByRole("link", { name: "https://studio.example" }).getAttribute("href")).toBe(
      "https://studio.example",
    );
    expect(screen.queryByRole("table", { name: "Federation member status" })).toBeNull();
  });

  it("saves runtime settings without rewriting enrollment-owned membership", async () => {
    const onUpdate = vi.fn();
    const initial = fleetSettings({
      members: [
        {
          node_id: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
          name: "Build spoke",
          base_url: "https://build.example",
          state: "active",
        },
      ],
    });
    const saved = fleetSettings({
      ...initial,
      enabled: true,
      peer_timeout: "4s",
      restart_required: true,
    });
    mockUpdateFleetSettings.mockReturnValue(Effect.succeed(saved));
    renderFleetSettings(initial, onUpdate);

    await fireEvent.click(screen.getByRole("checkbox", { name: "Enable fleet federation" }));
    await fireEvent.input(screen.getByLabelText("Member request timeout"), {
      target: { value: "4s" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Save fleet federation" }));

    await waitFor(() => {
      expect(mockUpdateFleetSettings).toHaveBeenCalledWith({
        enabled: true,
        peer_timeout: "4s",
        sessions: { include_unmanaged_details: false },
      });
    });
    expect(onUpdate).toHaveBeenCalledWith(saved);
    expect(screen.getByText("Restart required")).toBeTruthy();
  });

  it("gates restart on unsaved edits and unlocks the panel once Forge is back", async () => {
    const onUpdate = vi.fn();
    let finish = (): void => {};
    mockRestart.mockReturnValue(
      Effect.callback<object>((resume) => {
        finish = () => resume(Effect.succeed({}));
      }),
    );
    const onRestarted = vi.fn(() => {
      void view.rerender({ componentProps: { fleet: fleetSettings(), onUpdate, onRestarted } });
    });
    const view = render(SettingsRuntimeHarness, {
      props: {
        component: FleetSettings,
        componentProps: { fleet: fleetSettings({ restart_required: true }), onUpdate, onRestarted },
      },
    });

    const restart = screen.getByRole("button", { name: "Restart now" });
    const timeout = screen.getByLabelText("Member request timeout");
    await fireEvent.input(timeout, { target: { value: "4s" } });
    expect(restart).toHaveProperty("disabled", true);
    expect(screen.getByText("Save or reset your changes to restart.")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Reset" }));
    await fireEvent.click(restart);

    expect(await screen.findByText("Waiting for Forge to restart. This page reconnects by itself.")).toBeTruthy();
    expect(timeout).toHaveProperty("disabled", true);

    finish();

    await waitFor(() => expect(screen.queryByRole("status")).toBeNull());
    expect(onRestarted).toHaveBeenCalledOnce();
    expect(timeout).toHaveProperty("disabled", false);
  });

  it("surfaces save errors without discarding the draft", async () => {
    mockUpdateFleetSettings.mockReturnValue(
      Effect.fail({
        _tag: "ApiProblemError",
        operation: "save fleet settings",
        problem: {
          type: "about:blank",
          detail: "fleet.peer_timeout must be a positive duration",
        },
      }),
    );
    renderFleetSettings(fleetSettings());

    await fireEvent.input(screen.getByLabelText("Member request timeout"), {
      target: { value: "invalid" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Save fleet federation" }));

    await waitFor(() =>
      expect(flash.getFlash()).toMatchObject({
        message: "fleet.peer_timeout must be a positive duration",
        tone: "danger",
      }),
    );
    expect((screen.getByLabelText("Member request timeout") as HTMLInputElement).value).toBe("invalid");
  });
});
