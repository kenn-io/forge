import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Effect, Layer } from "effect";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import type { Settings } from "../../api/types.js";
import { makeStartupSnapshot } from "../../../test/startupSnapshot.js";

const { mockPersistSettings, mockPersistActivity, mockRestart } = vi.hoisted(() => ({
  mockPersistSettings: vi.fn(),
  mockPersistActivity: vi.fn(),
  mockRestart: vi.fn(),
}));

vi.mock("../../stores/settings-workflow.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../stores/settings-workflow.js")>();
  return {
    ...actual,
    SettingsWorkflowLive: Layer.mock(actual.SettingsWorkflow)({
      persist: (request) => mockPersistSettings(request),
      persistActivity: (changes) => mockPersistActivity(changes),
      restart: Effect.suspend(() => mockRestart()),
    }),
  };
});

import SettingsRuntimeHarness from "./SettingsRuntimeHarness.svelte";
import SyncCadenceSettings from "./SyncCadenceSettings.svelte";

function renderCadence(settings: Settings, props: Record<string, unknown> = {}) {
  const onUpdate = vi.fn();
  const onRestarted = vi.fn();
  render(SettingsRuntimeHarness, {
    props: {
      component: SyncCadenceSettings,
      componentProps: { sync: settings.sync, activity: settings.activity, onUpdate, onRestarted, ...props },
    },
  });
  return { onUpdate, onRestarted };
}

describe("SyncCadenceSettings", () => {
  afterEach(() => {
    cleanup();
    mockPersistSettings.mockReset();
    mockPersistActivity.mockReset();
    mockRestart.mockReset();
  });

  it("saves the sync interval alone", async () => {
    const settings = makeStartupSnapshot();
    const saved = { ...settings, sync: { ...settings.sync, interval: "15m", restart_required: true } };
    mockPersistSettings.mockReturnValue(Effect.succeed(saved));
    const { onUpdate } = renderCadence(settings);

    await fireEvent.click(screen.getByRole("combobox", { name: "Sync every: 5 minutes" }));
    await fireEvent.click(screen.getByRole("option", { name: "15 minutes" }));

    await waitFor(() => expect(onUpdate).toHaveBeenCalledWith({ sync: saved.sync, activity: saved.activity }));
    expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({ sync: { interval: "15m" } });
  });

  it("saves branch history with the rest of the activity settings", async () => {
    const settings = makeStartupSnapshot();
    settings.activity = { ...settings.activity, hide_bots: true };
    mockPersistActivity.mockReturnValue(Effect.succeed(settings));
    renderCadence(settings);

    await fireEvent.click(screen.getByRole("combobox", { name: "Branch history kept: 90 days" }));
    await fireEvent.click(screen.getByRole("option", { name: "180 days" }));

    await waitFor(() => expect(mockPersistActivity).toHaveBeenCalledWith({ default_branch_retention_days: 180 }));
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

  it("offers a restart when the saved interval is not running yet", async () => {
    const settings = makeStartupSnapshot();
    settings.sync = { ...settings.sync, interval: "15m", restart_required: true };
    const restarted = { ...settings, sync: { ...settings.sync, restart_required: false } };
    mockRestart.mockReturnValue(Effect.succeed(restarted));
    const { onRestarted } = renderCadence(settings);

    expect(screen.getByText("Applies after a restart.")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Restart now" }));

    await waitFor(() => expect(onRestarted).toHaveBeenCalledWith(restarted));
  });

  it("leaves a spoke's restart to its hub", () => {
    const settings = makeStartupSnapshot();
    settings.sync = { ...settings.sync, interval: "15m", restart_required: true };
    renderCadence(settings, { owner: "hub" });

    expect(screen.getByText("Sync timing is managed by the fleet hub.")).toBeTruthy();
    expect(screen.getByText("Applies after the hub restarts.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Restart now" })).toBeNull();
  });
});
