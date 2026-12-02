import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Effect, Layer } from "effect";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import type { ActivitySettings as ActivitySettingsType, Settings } from "../../api/types.js";

const { mockHydrateDefaults, mockPersistSettings, mockRestart } = vi.hoisted(() => ({
  mockHydrateDefaults: vi.fn(),
  mockPersistSettings: vi.fn(),
  mockRestart: vi.fn(),
}));

vi.mock("../../context.js", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../context.js")>()),
  getStores: () => ({
    activity: { hydrateDefaults: mockHydrateDefaults },
  }),
}));

vi.mock("../../stores/settings-workflow.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../stores/settings-workflow.js")>();
  return {
    ...actual,
    SettingsWorkflowLive: Layer.mock(actual.SettingsWorkflow)({
      persist: (request) => mockPersistSettings(request),
      persistActivity: (changes) => mockPersistSettings(() => ({ activity: { ...initial, ...changes } })),
      restart: Effect.suspend(() => mockRestart()),
    }),
  };
});

import ActivitySettingsTestHarness from "./ActivitySettingsTestHarness.svelte";

const initial: ActivitySettingsType = {
  view_mode: "threaded",
  time_range: "7d",
  hide_closed: false,
  hide_bots: false,
  hide_drafts: false,
  hide_merge_queued: false,
  collapse_threads: false,
  item_types: ["pr", "issue"],
  event_types: ["comment", "review", "commit", "force_push"],
  hide_notifications: false,
  hide_default_branch: false,
  roll_up_commits: false,
  default_branch_retention_days: 90,
  default_branch_max_commits: 5000,
  use_workspace_activity_for_recency: false,
};

type NotificationSettings = NonNullable<Settings["notifications"]>;

const notificationsOn: NotificationSettings = { mode: "on", sync_interval: "1h", restart_required: false };

function renderNotifications(notifications: NotificationSettings, props: Record<string, unknown> = {}) {
  render(ActivitySettingsTestHarness, { props: { activity: initial, onUpdate: vi.fn(), notifications, ...props } });
}

describe("ActivitySettings", () => {
  afterEach(() => {
    cleanup();
    mockHydrateDefaults.mockReset();
    mockPersistSettings.mockReset();
    mockRestart.mockReset();
  });

  it.each([
    ["Off", "off", { mode: "off", sync_interval: "1h", restart_required: true }],
    ["Slower", "slower", { mode: "slower", sync_interval: "6h", restart_required: true }],
  ] as const)("saves notifications %s as its mode", async (label, mode, saved) => {
    mockPersistSettings.mockReturnValue(Effect.succeed({ notifications: saved }));
    renderNotifications(notificationsOn);

    await fireEvent.click(screen.getByRole("radio", { name: label }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({ notifications: { mode } });
    expect(await screen.findByRole("button", { name: "Restart now" })).toBeTruthy();
    expect(mockHydrateDefaults).not.toHaveBeenCalled();
  });

  it("saves notifications On and shows the interval the server keeps", async () => {
    mockPersistSettings.mockReturnValue(
      Effect.succeed({ notifications: { mode: "on", sync_interval: "30m", restart_required: true } }),
    );
    renderNotifications({ mode: "off", sync_interval: "30m", restart_required: false });
    expect(screen.queryByText("Every 30m")).toBeNull();

    await fireEvent.click(screen.getByRole("radio", { name: "On" }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({ notifications: { mode: "on" } });
    expect(await screen.findByText("Every 30m")).toBeTruthy();
  });

  it("shows a custom saved interval beside its mode", async () => {
    mockPersistSettings.mockReturnValue(
      Effect.succeed({ notifications: { mode: "slower", sync_interval: "6h", restart_required: true } }),
    );
    renderNotifications({ mode: "slower", sync_interval: "2h", restart_required: false });
    expect(screen.getByText("Every 2h")).toBeTruthy();
    expect(screen.getByRole("radio", { name: "Slower" }).getAttribute("aria-checked")).toBe("true");

    await fireEvent.click(screen.getByRole("radio", { name: "On" }));

    await waitFor(() => expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({ notifications: { mode: "on" } }));
  });

  it("keeps the saved mode when saving notifications fails", async () => {
    mockPersistSettings.mockReturnValue(
      Effect.fail({ _tag: "TransientTransportError", operation: "save settings", cause: new Error("save failed") }),
    );
    renderNotifications(notificationsOn);

    await fireEvent.click(screen.getByRole("radio", { name: "Off" }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    await waitFor(() => expect(screen.getByRole("radio", { name: "On" }).getAttribute("aria-checked")).toBe("true"));
    expect(screen.queryByText("Applies after a restart.")).toBeNull();
  });

  it("restarts Forge from the notifications row", async () => {
    const restarted = { notifications: { ...notificationsOn, mode: "off" as const } };
    mockRestart.mockReturnValue(Effect.succeed(restarted));
    const onRestarted = vi.fn();
    renderNotifications({ mode: "off", sync_interval: "1h", restart_required: true }, { onRestarted });

    await fireEvent.click(screen.getByRole("button", { name: "Restart now" }));

    await waitFor(() => expect(onRestarted).toHaveBeenCalledWith(restarted));
  });

  it("leaves a spoke's notification restart to its hub", () => {
    renderNotifications({ mode: "off", sync_interval: "1h", restart_required: true }, { owner: "hub" });

    expect(screen.getByText("Applies after the hub restarts.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Restart now" })).toBeNull();
  });

  it("labels hub-owned activity policy", () => {
    render(ActivitySettingsTestHarness, {
      props: { activity: initial, onUpdate: vi.fn(), owner: "hub" },
    });

    expect(screen.getByText("Activity policy is managed by the fleet hub.")).toBeTruthy();
  });

  it.each([
    ["hide_bots", "Toggle hide bots"],
    ["hide_drafts", "Hide drafts"],
    ["hide_merge_queued", "Hide queued for merge"],
  ])("persists and hydrates the %s activity default", async (key, label) => {
    const updated = { ...initial, [key]: true };
    const onUpdate = vi.fn();
    mockPersistSettings.mockReturnValue(Effect.succeed({ activity: updated }));
    render(ActivitySettingsTestHarness, { props: { activity: initial, onUpdate } });

    await fireEvent.click(screen.getByRole("button", { name: label }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({ activity: updated });
    expect(mockHydrateDefaults).toHaveBeenCalledWith(updated);
    expect(onUpdate).toHaveBeenLastCalledWith(updated);
  });

  it("persists the global workspace activity recency preference", async () => {
    const updated = { ...initial, use_workspace_activity_for_recency: true };
    const onUpdate = vi.fn();
    mockPersistSettings.mockReturnValue(Effect.succeed({ activity: updated }));
    render(ActivitySettingsTestHarness, { props: { activity: initial, onUpdate } });

    await fireEvent.click(screen.getByRole("button", { name: "Toggle use workspace activity for recency" }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({ activity: updated });
    expect(mockHydrateDefaults).toHaveBeenCalledWith(updated);
  });

  it("saves event selections without changing the other defaults", async () => {
    const updated = { ...initial, event_types: ["comment", "commit", "force_push"] };
    mockPersistSettings.mockReturnValue(Effect.succeed({ activity: updated }));
    render(ActivitySettingsTestHarness, { props: { activity: initial, onUpdate: vi.fn() } });

    await fireEvent.click(screen.getByRole("checkbox", { name: "Reviews", exact: true }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({ activity: updated });
    expect(mockHydrateDefaults).toHaveBeenCalledWith(updated);
    expect((screen.getByRole("checkbox", { name: "Reviews", exact: true }) as HTMLInputElement).checked).toBe(false);
  });

  it("restores the previous activity defaults when saving fails", async () => {
    const onUpdate = vi.fn();
    mockPersistSettings.mockReturnValue(
      Effect.fail({ _tag: "TransientTransportError", operation: "save settings", cause: new Error("save failed") }),
    );
    render(ActivitySettingsTestHarness, { props: { activity: initial, onUpdate } });

    await fireEvent.click(screen.getByRole("button", { name: "Toggle hide bots" }));

    await waitFor(() => expect(onUpdate).toHaveBeenCalledTimes(2));
    expect(onUpdate).toHaveBeenLastCalledWith(initial);
  });

  it("restores the last confirmed defaults when two queued saves fail", async () => {
    let failFirst = () => {};
    let failSecond = () => {};
    const first = new Promise<void>((resolve) => {
      failFirst = resolve;
    });
    const second = new Promise<void>((resolve) => {
      failSecond = resolve;
    });
    const failure = {
      _tag: "TransientTransportError" as const,
      operation: "save settings",
      cause: new Error("save failed"),
    };
    mockPersistSettings
      .mockReturnValueOnce(Effect.promise(() => first).pipe(Effect.andThen(Effect.fail(failure))))
      .mockReturnValueOnce(Effect.promise(() => second).pipe(Effect.andThen(Effect.fail(failure))));
    const onUpdate = vi.fn();
    render(ActivitySettingsTestHarness, { props: { activity: initial, onUpdate } });

    await fireEvent.click(screen.getByRole("button", { name: "Toggle hide bots" }));
    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledTimes(1));
    await fireEvent.click(screen.getByRole("button", { name: "Toggle collapse threads by default" }));
    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledTimes(2));

    failFirst();
    failSecond();

    await waitFor(() => expect(onUpdate).toHaveBeenLastCalledWith(initial));
  });

  it("restores the first confirmed save when the next queued save fails", async () => {
    let completeFirst = () => {};
    let failSecond = () => {};
    const first = new Promise<void>((resolve) => {
      completeFirst = resolve;
    });
    const second = new Promise<void>((resolve) => {
      failSecond = resolve;
    });
    const firstSaved = { ...initial, hide_bots: true };
    const failure = {
      _tag: "TransientTransportError" as const,
      operation: "save settings",
      cause: new Error("save failed"),
    };
    mockPersistSettings
      .mockReturnValueOnce(Effect.promise(() => first).pipe(Effect.as({ activity: firstSaved })))
      .mockReturnValueOnce(Effect.promise(() => second).pipe(Effect.andThen(Effect.fail(failure))));
    const onUpdate = vi.fn();
    render(ActivitySettingsTestHarness, { props: { activity: initial, onUpdate } });

    await fireEvent.click(screen.getByRole("button", { name: "Toggle hide bots" }));
    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledTimes(1));
    await fireEvent.click(screen.getByRole("button", { name: "Toggle collapse threads by default" }));
    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledTimes(2));

    completeFirst();
    await waitFor(() => expect(mockHydrateDefaults).toHaveBeenCalledWith(firstSaved));
    failSecond();

    await waitFor(() => expect(onUpdate).toHaveBeenLastCalledWith(firstSaved));
  });

  it("uses externally refreshed defaults as the rollback baseline after an earlier save", async () => {
    const firstSaved = { ...initial, hide_bots: true };
    const externallyRefreshed = { ...firstSaved, hide_closed: true };
    const failure = {
      _tag: "TransientTransportError" as const,
      operation: "save settings",
      cause: new Error("save failed"),
    };
    mockPersistSettings
      .mockReturnValueOnce(Effect.succeed({ activity: firstSaved }))
      .mockReturnValueOnce(Effect.fail(failure));
    const onUpdate = vi.fn();
    const rendered = render(ActivitySettingsTestHarness, { props: { activity: initial, onUpdate } });
    await fireEvent.click(screen.getByRole("button", { name: "Toggle hide bots" }));
    await waitFor(() => expect(mockHydrateDefaults).toHaveBeenCalledWith(firstSaved));

    await rendered.rerender({ activity: externallyRefreshed, onUpdate });
    await fireEvent.click(screen.getByRole("button", { name: "Toggle collapse threads by default" }));

    await waitFor(() => expect(onUpdate).toHaveBeenLastCalledWith(externallyRefreshed));
  });
});
