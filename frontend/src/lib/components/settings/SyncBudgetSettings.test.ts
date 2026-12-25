import { cleanup, fireEvent, screen, waitFor } from "@testing-library/svelte";
import { Effect, Layer } from "effect";
import type { ComponentProps } from "svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { TransientTransportError } from "../../api/effect-errors.js";
import type { SettingsError, SettingsSnapshot, UpdateSettingsRequest } from "../../stores/settings-workflow.js";
import { makeStartupSnapshot } from "../../../test/startupSnapshot.js";

const mockRefreshRateLimits = vi.fn();
const mockPersistSettings = vi.hoisted(() =>
  vi.fn<(request: () => UpdateSettingsRequest) => Effect.Effect<SettingsSnapshot, SettingsError>>(),
);

vi.mock("../../context.js", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../context.js")>()),
  getStores: () => ({
    sync: { refreshRateLimits: mockRefreshRateLimits },
  }),
}));

vi.mock("../../stores/settings-workflow.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../stores/settings-workflow.js")>();
  return {
    ...actual,
    SettingsWorkflowLive: Layer.mock(actual.SettingsWorkflow)({
      persist: (request) => mockPersistSettings(request),
    }),
  };
});

import { renderWithAppRuntime } from "../../../test/renderWithAppRuntime.js";
import SyncBudgetSettings from "./SyncBudgetSettings.svelte";

const initial = { ...makeStartupSnapshot().sync, budget_per_hour: 500 };

function renderSettings(props: Partial<ComponentProps<typeof SyncBudgetSettings>> = {}) {
  const onUpdate = vi.fn();
  renderWithAppRuntime(SyncBudgetSettings, { sync: initial, onUpdate, ...props });
  const input = screen.getByRole("spinbutton", { name: "Hourly sync budget" }) as HTMLInputElement;
  return { input, onUpdate };
}

describe("SyncBudgetSettings", () => {
  afterEach(() => {
    cleanup();
    mockRefreshRateLimits.mockReset();
    mockPersistSettings.mockReset();
  });

  it("labels the hub-owned sync budget", () => {
    renderSettings({ owner: "hub" });

    expect(screen.getByText("The sync budget is managed by the fleet hub.")).toBeTruthy();
  });

  it("saves a new budget and refreshes the live ceiling", async () => {
    const saved = { ...initial, budget_per_hour: 3000 };
    mockPersistSettings.mockReturnValue(Effect.succeed(makeStartupSnapshot({ sync: saved })));
    const { input, onUpdate } = renderSettings();

    await fireEvent.input(input, { target: { value: "3000" } });
    await fireEvent.blur(input);

    await waitFor(() => expect(onUpdate).toHaveBeenCalledWith(saved));
    const build = mockPersistSettings.mock.calls[0]![0];
    expect(build()).toEqual({ sync: { budget_per_hour: 3000 } });
    expect(mockRefreshRateLimits).toHaveBeenCalledTimes(1);
  });

  it("leaves the field empty until a budget is set", async () => {
    const { budget_per_hour: _, ...unset } = initial;
    mockPersistSettings.mockReturnValue(Effect.succeed(makeStartupSnapshot({ sync: initial })));
    const { input } = renderSettings({ sync: unset });
    expect(input.value).toBe("");

    await fireEvent.input(input, { target: { value: "2500" } });
    await fireEvent.input(input, { target: { value: "" } });
    await fireEvent.blur(input);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(mockPersistSettings).not.toHaveBeenCalled();

    await fireEvent.input(input, { target: { value: "2500" } });
    await fireEvent.blur(input);
    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(mockPersistSettings.mock.calls[0]![0]()).toEqual({ sync: { budget_per_hour: 2500 } });
  });

  it.each(["49", "15001", ""])("rejects %j without sending a request", async (value) => {
    const { input } = renderSettings();

    await fireEvent.input(input, { target: { value } });
    await fireEvent.blur(input);

    expect(screen.getByRole("alert").textContent).toContain("Enter a whole number from 50 to 15000.");
    expect(mockPersistSettings).not.toHaveBeenCalled();
  });

  it("drops a decimal budget before it can be saved", async () => {
    const { input } = renderSettings();

    await fireEvent.input(input, { target: { value: "12.5" } });
    await fireEvent.blur(input);

    expect(input.value).toBe("500");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(mockPersistSettings).not.toHaveBeenCalled();
  });

  it("restores the saved budget when the save fails", async () => {
    mockPersistSettings.mockReturnValue(
      Effect.fail(new TransientTransportError({ operation: "save settings", cause: new Error("offline") })),
    );
    const { input, onUpdate } = renderSettings();

    await fireEvent.input(input, { target: { value: "900" } });
    await fireEvent.blur(input);

    await waitFor(() => expect(input.value).toBe("500"));
    expect(onUpdate).not.toHaveBeenCalled();
    expect(mockRefreshRateLimits).not.toHaveBeenCalled();
  });
});
