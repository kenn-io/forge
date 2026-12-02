import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Effect, Layer } from "effect";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import type { Settings } from "../../api/types.js";
import { makeStartupSnapshot } from "../../../test/startupSnapshot.js";

const { mockPersistSettings, mockRestart } = vi.hoisted(() => ({
  mockPersistSettings: vi.fn(),
  mockRestart: vi.fn(),
}));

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

import SettingsRuntimeHarness from "./SettingsRuntimeHarness.svelte";
import SyncCadenceSettings from "./SyncCadenceSettings.svelte";
import RestartSetting from "./RestartSetting.svelte";

function renderCadence(settings: Settings, props: Record<string, unknown> = {}) {
  const onUpdate = vi.fn();
  const onRestarted = vi.fn();
  render(SettingsRuntimeHarness, {
    props: {
      component: SyncCadenceSettings,
      componentProps: {
        sync: settings.sync,
        branch_retention_days: settings.activity.default_branch_retention_days,
        onUpdate,
        onRestarted,
        ...props,
      },
    },
  });
  return { onUpdate, onRestarted };
}

describe("SyncCadenceSettings", () => {
  afterEach(() => {
    cleanup();
    mockPersistSettings.mockReset();
    mockRestart.mockReset();
  });

  it.each([
    ["Sync every: 5 minutes", "15 minutes", { interval: "15m" }],
    ["Branch history kept: 90 days", "180 days", { branch_retention_days: 180 }],
  ])("saves %s through Sync", async (control, option, update) => {
    const settings = makeStartupSnapshot();
    mockPersistSettings.mockReturnValue(Effect.succeed(settings));
    const { onUpdate } = renderCadence(settings);
    await fireEvent.click(screen.getByRole("combobox", { name: control }));
    await fireEvent.click(screen.getByRole("option", { name: option }));
    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({ sync: update });
    expect(onUpdate).toHaveBeenCalledWith({
      sync: settings.sync,
      branch_retention_days: settings.activity.default_branch_retention_days,
    });
  });

  it("shows unlisted saved values without saving them", async () => {
    const settings = makeStartupSnapshot();
    settings.sync = { ...settings.sync, interval: "2m" };
    settings.activity = { ...settings.activity, default_branch_retention_days: 45 };
    renderCadence(settings);

    expect(screen.getByRole("combobox", { name: "Sync every: 2m" })).toBeTruthy();
    expect(screen.getByRole("combobox", { name: "Branch history kept: 45 days" })).toBeTruthy();
    expect(mockPersistSettings).not.toHaveBeenCalled();
  });

  it("keeps the saved interval when saving fails", async () => {
    const settings = makeStartupSnapshot();
    mockPersistSettings.mockReturnValue(
      Effect.fail({ _tag: "TransientTransportError", operation: "save settings", cause: new Error("offline") }),
    );
    const { onUpdate } = renderCadence(settings);

    await fireEvent.click(screen.getByRole("combobox", { name: "Sync every: 5 minutes" }));
    await fireEvent.click(screen.getByRole("option", { name: "1 minute" }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    await waitFor(() =>
      expect(screen.getByRole("combobox", { name: "Sync every: 5 minutes" }).hasAttribute("disabled")).toBe(false),
    );
    expect(onUpdate).not.toHaveBeenCalled();
  });

  it("shows a restart row only when sync needs a restart", () => {
    const settings = makeStartupSnapshot();
    renderCadence(settings);
    expect(screen.queryByRole("button", { name: "Restart now" })).toBeNull();
    cleanup();
    settings.sync = { ...settings.sync, restart_required: true };
    renderCadence(settings);
    expect(screen.getByRole("button", { name: "Restart now" })).toBeTruthy();
  });

  it("restarts locally and names the hub when it owns the setting", async () => {
    const restarted = makeStartupSnapshot();
    const onRestarted = vi.fn();
    mockRestart.mockReturnValue(Effect.succeed(restarted));
    render(SettingsRuntimeHarness, {
      props: { component: RestartSetting, componentProps: { owner: "local", onRestarted } },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Restart now" }));
    await waitFor(() => expect(onRestarted).toHaveBeenCalledWith(restarted));
    cleanup();
    render(SettingsRuntimeHarness, {
      props: { component: RestartSetting, componentProps: { owner: "hub", onRestarted } },
    });
    expect(screen.getByText("Applies after the hub restarts.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Restart now" })).toBeNull();
  });

  it("saves a spoke's sync cadence and leaves restart to its hub", async () => {
    const settings = makeStartupSnapshot();
    settings.sync = { ...settings.sync, interval: "15m", restart_required: true };
    renderCadence(settings, { owner: "hub" });

    expect(screen.getByText("Sync cadence is managed by the fleet hub.")).toBeTruthy();
    mockPersistSettings.mockReturnValue(Effect.succeed(settings));
    await fireEvent.click(screen.getByRole("combobox", { name: "Sync every: 15 minutes" }));
    await fireEvent.click(screen.getByRole("option", { name: "30 minutes" }));
    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({ sync: { interval: "30m" } });
    expect(screen.getByText("Applies after the hub restarts.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Restart now" })).toBeNull();
  });
});
