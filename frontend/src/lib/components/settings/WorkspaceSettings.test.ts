import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Effect, Layer } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { Settings } from "../../api/types.js";
import * as flash from "../../stores/flash.svelte.js";

type WorkspaceSettings = Settings["workspaces"];

const { mockPersistSettings, workspaceStore } = vi.hoisted(() => ({
  mockPersistSettings: vi.fn(),
  workspaceStore: {
    current: undefined as unknown as {
      getWorkspaceSettings: () => WorkspaceSettings;
      setWorkspaceSettings: (settings: WorkspaceSettings) => void;
      getRoborevSettings: () => Settings["roborev"];
      setRoborevSettings: (settings: Settings["roborev"]) => void;
    },
  },
}));

vi.mock("../../context.js", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../context.js")>()),
  getStores: () => ({ settings: workspaceStore.current }),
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

import WorkspaceSettings from "./WorkspaceSettings.svelte";
import SettingsRuntimeHarness from "./SettingsRuntimeHarness.svelte";
import { createSettingsStore } from "../../stores/settings.svelte.js";

const initial: WorkspaceSettings = {
  default_execution_target: "",
  auto_assign_on_create: false,
  default_sidebar_view: "diff",
  detail_session_placement: "bottom",
  show_agent_status_in_lists: false,
  idle_runtime_stop_hours: 0,
  adopt_external_agents: false,
  issue_branch_style: "slug",
};

function renderWorkspaceSettings(onUpdate = vi.fn()) {
  render(SettingsRuntimeHarness, {
    props: { component: WorkspaceSettings, componentProps: { onUpdate } },
  });
  return onUpdate;
}

describe("WorkspaceSettings", () => {
  beforeEach(() => {
    workspaceStore.current = createSettingsStore();
  });

  afterEach(() => {
    cleanup();
    mockPersistSettings.mockReset();
    for (const item of flash.getFlashes()) flash.dismissFlash(item.id);
  });

  it("persists list agent status in Forge settings", async () => {
    const saved = { ...initial, show_agent_status_in_lists: true };
    mockPersistSettings.mockReturnValue(Effect.succeed({ workspaces: saved }));
    render(SettingsRuntimeHarness, {
      props: { component: WorkspaceSettings, componentProps: { onUpdate: vi.fn() } },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Show agent status in lists" }));
    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({ workspaces: { show_agent_status_in_lists: true } });
    expect(workspaceStore.current.getWorkspaceSettings()).toEqual(saved);
  });

  it("restores list agent visibility when saving fails", async () => {
    const onUpdate = vi.fn();
    mockPersistSettings.mockReturnValue(
      Effect.fail({ _tag: "TransientTransportError", operation: "save settings", cause: new Error("save failed") }),
    );
    render(SettingsRuntimeHarness, {
      props: { component: WorkspaceSettings, componentProps: { onUpdate } },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Show agent status in lists" }));
    await waitFor(() => expect(onUpdate).toHaveBeenCalledTimes(2));
    expect(workspaceStore.current.getWorkspaceSettings()).toEqual(initial);
    expect(screen.getByRole("button", { name: "Show agent status in lists" }).getAttribute("aria-pressed")).toBe(
      "false",
    );
  });

  it("saves automatic assignment for new workspace items", async () => {
    const onUpdate = vi.fn();
    const saved = { ...initial, auto_assign_on_create: true };
    mockPersistSettings.mockReturnValue(Effect.succeed({ workspaces: saved }));
    render(SettingsRuntimeHarness, {
      props: { component: WorkspaceSettings, componentProps: { onUpdate } },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Assign new workspace items to me" }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({ workspaces: { auto_assign_on_create: true } });
    expect(onUpdate).toHaveBeenNthCalledWith(1, saved);
    expect(onUpdate).toHaveBeenLastCalledWith(saved);
  });

  it("saves managed-clone Roborev initialization through the Roborev settings object", async () => {
    const onUpdate = vi.fn();
    const onRoborevUpdate = vi.fn();
    const saved = { init_managed_clones: true };
    mockPersistSettings.mockReturnValue(Effect.succeed({ roborev: saved }));
    render(SettingsRuntimeHarness, {
      props: { component: WorkspaceSettings, componentProps: { onUpdate, onRoborevUpdate } },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Initialize Roborev in managed clones" }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({ roborev: { init_managed_clones: true } });
    expect(onRoborevUpdate).toHaveBeenNthCalledWith(1, saved);
    expect(onRoborevUpdate).toHaveBeenLastCalledWith(saved);
  });

  it("rolls back a failed Roborev save without changing workspace preferences", async () => {
    const onUpdate = vi.fn();
    const onRoborevUpdate = vi.fn((roborev: Settings["roborev"]) => workspaceStore.current.setRoborevSettings(roborev));
    mockPersistSettings.mockReturnValue(
      Effect.fail({ _tag: "TransientTransportError", operation: "save settings", cause: new Error("save failed") }),
    );
    render(SettingsRuntimeHarness, {
      props: { component: WorkspaceSettings, componentProps: { onUpdate, onRoborevUpdate } },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Initialize Roborev in managed clones" }));

    await waitFor(() => expect(onRoborevUpdate).toHaveBeenCalledTimes(2));
    expect(onRoborevUpdate).toHaveBeenLastCalledWith({ init_managed_clones: false });
    expect(workspaceStore.current.getWorkspaceSettings()).toEqual(initial);
    expect(onUpdate).not.toHaveBeenCalled();
  });

  it("saves the issue branch name style", async () => {
    const saved = { ...initial, issue_branch_style: "bare" as const };
    mockPersistSettings.mockReturnValue(Effect.succeed({ workspaces: saved }));
    const onUpdate = renderWorkspaceSettings();

    await fireEvent.click(screen.getByRole("combobox", { name: "Branch names: kenn-forge/issue-123-fix-login" }));
    await fireEvent.click(screen.getByRole("option", { name: "kenn-forge/issue-123" }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({ workspaces: { issue_branch_style: "bare" } });
    expect(onUpdate).toHaveBeenLastCalledWith(saved);
  });

  it("saves when idle sessions stop", async () => {
    const saved = { ...initial, idle_runtime_stop_hours: 4 };
    mockPersistSettings.mockReturnValue(Effect.succeed({ workspaces: saved }));
    const onUpdate = renderWorkspaceSettings();

    await fireEvent.click(screen.getByRole("combobox", { name: "Stop idle sessions after: Never" }));
    await fireEvent.click(screen.getByRole("option", { name: "4 hours" }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({ workspaces: { idle_runtime_stop_hours: 4 } });
    expect(onUpdate).toHaveBeenLastCalledWith(saved);
  });

  it("shows an unlisted idle stop without saving it", async () => {
    renderWorkspaceSettings();
    workspaceStore.current.setWorkspaceSettings({ ...initial, idle_runtime_stop_hours: 36 });

    expect(await screen.findByRole("combobox", { name: "Stop idle sessions after: 36 hours" })).toBeTruthy();
    expect(mockPersistSettings).not.toHaveBeenCalled();
  });

  it("saves outside-agent adoption", async () => {
    const saved = { ...initial, adopt_external_agents: true };
    mockPersistSettings.mockReturnValue(Effect.succeed({ workspaces: saved }));
    const onUpdate = renderWorkspaceSettings();

    await fireEvent.click(screen.getByRole("button", { name: "Adopt agents started outside Forge" }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({ workspaces: { adopt_external_agents: true } });
    expect(onUpdate).toHaveBeenLastCalledWith(saved);
  });

  it("tells the user when outside-agent adoption cannot be saved", async () => {
    mockPersistSettings.mockReturnValue(
      Effect.fail({ _tag: "TransientTransportError", operation: "save settings", cause: new Error("save failed") }),
    );
    renderWorkspaceSettings();

    await fireEvent.click(screen.getByRole("button", { name: "Adopt agents started outside Forge" }));

    await waitFor(() => expect(flash.getFlash()).toMatchObject({ tone: "danger" }));
    expect(flash.getFlash()?.message).toBeTruthy();
  });

  it("saves the default sidebar view without changing automatic assignment", async () => {
    const onUpdate = vi.fn();
    const saved = { ...initial, default_sidebar_view: "item" as const };
    mockPersistSettings.mockReturnValue(Effect.succeed({ workspaces: saved }));
    render(SettingsRuntimeHarness, {
      props: { component: WorkspaceSettings, componentProps: { onUpdate } },
    });

    await fireEvent.click(screen.getByRole("combobox", { name: "Default sidebar view: Diff" }));
    await fireEvent.click(screen.getByRole("option", { name: "PR/Issue" }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({ workspaces: { default_sidebar_view: "item" } });
    expect(onUpdate).toHaveBeenNthCalledWith(1, saved);
    expect(onUpdate).toHaveBeenLastCalledWith(saved);
  });

  it("saves where sessions started from a PR or issue open", async () => {
    const onUpdate = vi.fn();
    const saved = { ...initial, detail_session_placement: "right" as const };
    mockPersistSettings.mockReturnValue(Effect.succeed({ workspaces: saved }));
    render(SettingsRuntimeHarness, {
      props: { component: WorkspaceSettings, componentProps: { onUpdate } },
    });

    await fireEvent.click(screen.getByRole("combobox", { name: "Open new sessions from a PR or issue: Bottom" }));
    await fireEvent.click(screen.getByRole("option", { name: "Right" }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(mockPersistSettings.mock.calls[0]?.[0]()).toEqual({ workspaces: { detail_session_placement: "right" } });
    expect(onUpdate).toHaveBeenLastCalledWith(saved);
  });

  it("restores the prior setting when saving fails", async () => {
    const onUpdate = vi.fn((workspaces: typeof initial) => workspaceStore.current.setWorkspaceSettings(workspaces));
    mockPersistSettings.mockReturnValue(
      Effect.fail({ _tag: "TransientTransportError", operation: "save settings", cause: new Error("save failed") }),
    );
    render(SettingsRuntimeHarness, {
      props: { component: WorkspaceSettings, componentProps: { onUpdate } },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Assign new workspace items to me" }));

    await waitFor(() => expect(onUpdate).toHaveBeenCalledTimes(2));
    expect(onUpdate).toHaveBeenLastCalledWith(initial);
  });

  it("preserves a hydrated sibling setting when saving the sidebar view", async () => {
    const hydrated = { ...initial, auto_assign_on_create: true };
    const saved = { ...hydrated, default_sidebar_view: "item" as const };
    const onUpdate = vi.fn();
    mockPersistSettings.mockReturnValue(Effect.succeed({ workspaces: saved }));
    render(SettingsRuntimeHarness, {
      props: { component: WorkspaceSettings, componentProps: { onUpdate } },
    });

    workspaceStore.current.setWorkspaceSettings(hydrated);
    await waitFor(() => {
      expect(
        screen.getByRole("button", { name: "Assign new workspace items to me" }).getAttribute("aria-pressed"),
      ).toBe("true");
    });

    await fireEvent.click(screen.getByRole("combobox", { name: "Default sidebar view: Diff" }));
    await fireEvent.click(screen.getByRole("option", { name: "PR/Issue" }));

    await waitFor(() => expect(mockPersistSettings).toHaveBeenCalledOnce());
    expect(onUpdate).toHaveBeenNthCalledWith(1, saved);
  });
});
