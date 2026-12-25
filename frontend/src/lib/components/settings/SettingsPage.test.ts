import { cleanup, fireEvent, screen, waitFor } from "@testing-library/svelte";
import { Effect, Layer } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { DEFAULT_TERMINAL_SETTINGS, type Settings } from "../../api/types.js";
import { makeStartupSnapshot } from "../../../test/startupSnapshot.js";

const {
  loadSettings,
  loadLocalSettings,
  setAirplaneMode,
  persistSettings,
  restartSettings,
  setDetailSettings,
  setLaunchTargets,
  setQuickActions,
  setRepoPresets,
} = vi.hoisted(() => ({
  loadSettings: vi.fn(),
  loadLocalSettings: vi.fn(),
  setAirplaneMode: vi.fn(),
  persistSettings: vi.fn(),
  restartSettings: vi.fn(),
  setDetailSettings: vi.fn(),
  setLaunchTargets: vi.fn(),
  setQuickActions: vi.fn(),
  setRepoPresets: vi.fn(),
}));

vi.mock("../../context.js", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../context.js")>()),
  getStores: () => ({
    activity: { hydrateDefaults: vi.fn() },
    settings: {
      getACPSettings: () => ({ font_family: "", font_size: 13 }),
      setACPSettings: vi.fn(),
      setAirplaneMode,
      getTerminalSettings: () => DEFAULT_TERMINAL_SETTINGS,
      setTerminalSettings: vi.fn(),
      setConfiguredRepos: vi.fn(),
      setRepoPresets,
      setModeVisibility: vi.fn(),
      setPullRequestSettings: vi.fn(),
      setDetailSettings,
      getWorkspaceSettings: () => ({ auto_assign_on_create: false, default_sidebar_view: "diff" as const }),
      setWorkspaceSettings: vi.fn(),
      getRoborevSettings: () => ({ init_managed_clones: false }),
      setRoborevSettings: vi.fn(),
      setLaunchTargets,
      setQuickActions,
    },
    pulls: {
      getListLayout: () => "rows",
      setListLayout: vi.fn(),
      isTablePartShown: () => true,
      setTablePartShown: vi.fn(),
    },
  }),
}));

vi.mock("../../app/startup-workflow.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../app/startup-workflow.js")>();
  return {
    ...actual,
    StartupWorkflowLive: Layer.succeed(actual.StartupWorkflow)({
      start: Effect.suspend(() => loadSettings()),
      invalidate: Effect.void,
    }),
  };
});

vi.mock("../../stores/settings-workflow.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../stores/settings-workflow.js")>();
  return {
    ...actual,
    SettingsWorkflowLive: Layer.mock(actual.SettingsWorkflow)({
      readLocal: Effect.suspend(() => loadLocalSettings()),
      persist: (request) => persistSettings(request),
      restart: Effect.suspend(() => restartSettings()),
    }),
  };
});

vi.mock("./RepoSettings.svelte", async () => ({
  default: (await import("./RepoSettingsHubProbe.svelte")).default,
}));
vi.mock("../../api/generated/accounts/accounts.js", () => ({
  listAccounts: vi.fn().mockResolvedValue({
    accounts: [{ kind: "forgejo", host: "code.example.org", ready: false, credential: false }],
  }),
  connectAccount: vi.fn(),
}));
vi.mock("./TerminalSettings.svelte", async () => ({
  default: (await import("../../testing/AppViewStub.svelte")).default,
}));
vi.mock("./ModeVisibilitySettings.svelte", async () => ({
  default: (await import("../../testing/AppViewStub.svelte")).default,
}));
vi.mock("./AgentSettings.svelte", async () => ({
  default: (await import("../../testing/AppViewStub.svelte")).default,
}));
vi.mock("./KataProjectMappingsSettings.svelte", async () => ({
  default: (await import("../../testing/AppViewStub.svelte")).default,
}));
vi.mock("./PullRequestSettings.svelte", async () => ({
  default: (await import("../../testing/AppViewStub.svelte")).default,
}));
vi.mock("./DetailSettings.svelte", async () => ({
  default: (await import("../../testing/AppViewStub.svelte")).default,
}));
vi.mock("./WorkspaceSettings.svelte", async () => ({
  default: (await import("../../testing/AppViewStub.svelte")).default,
}));

import SettingsPage from "./SettingsPage.svelte";
import { renderWithAppRuntime } from "../../../test/renderWithAppRuntime.js";

type LaunchTargets = NonNullable<Settings["launch_targets"]>;

const codexTarget = {
  key: "codex",
  label: "Codex",
  kind: "agent",
  source: "builtin",
  command: ["codex"],
  available: true,
  disabled_reason: "",
} satisfies LaunchTargets[number];

function makeSettings(): Settings {
  return makeStartupSnapshot({
    repo_presets: [
      {
        name: "Review queue",
        repos: [{ provider: "github", platform_host: "github.com", platform_repo_id: 1102, repo_path: "acme/widgets" }],
      },
    ],
    launch_targets: [codexTarget],
    quick_actions: [{ label: "Rebase", agent: "codex", prompt: "rebase this pull request onto main" }],
  });
}

describe("SettingsPage", () => {
  beforeEach(() => {
    loadLocalSettings.mockReturnValue(Effect.fail(new Error("local settings unavailable")));
  });

  afterEach(() => {
    cleanup();
    loadSettings.mockReset();
    loadLocalSettings.mockReset();
    setAirplaneMode.mockReset();
    persistSettings.mockReset();
    restartSettings.mockReset();
    setLaunchTargets.mockReset();
    setQuickActions.mockReset();
    setDetailSettings.mockReset();
    setRepoPresets.mockReset();
  });

  it("keeps the unsaved sync budget when a settings search has no match", async () => {
    loadSettings.mockReturnValue(Effect.succeed(makeSettings()));
    renderWithAppRuntime(SettingsPage, {});
    await fireEvent.click(await screen.findByRole("button", { name: /^Sync/ }));
    await fireEvent.input(screen.getByLabelText("Hourly sync budget"), { target: { value: "2300" } });

    const search = screen.getByLabelText("Search settings");
    await fireEvent.input(search, { target: { value: "Appearence" } });
    await screen.findByText("No matching settings");
    await fireEvent.input(search, { target: { value: "" } });

    expect(await screen.findByLabelText("Hourly sync budget")).toHaveProperty("value", "2300");
    expect(persistSettings).not.toHaveBeenCalled();
  });

  it("persists airplane mode and applies the confirmed value", async () => {
    const settings = makeSettings();
    loadSettings.mockReturnValue(Effect.succeed(settings));
    persistSettings.mockReturnValue(Effect.succeed({ ...settings, airplane_mode: true }));
    renderWithAppRuntime(SettingsPage, {});
    await screen.findByText("Providers");
    await fireEvent.click(screen.getByRole("button", { name: /^Sync/ }));
    await fireEvent.click(screen.getByRole("switch", { name: "Airplane mode" }));
    await waitFor(() => expect(setAirplaneMode).toHaveBeenLastCalledWith(true));
    expect(persistSettings.mock.calls[0]?.[0]()).toEqual({ airplane_mode: true });
    expect((screen.getByRole("switch", { name: "Airplane mode" }) as HTMLInputElement).checked).toBe(true);
  });

  it("keeps hub-owned spoke settings when an airplane mode save omits them", async () => {
    const local = { ...makeSettings(), provider_settings_loaded: false };
    local.fleet.role = "spoke";
    const hub = { ...local, sync: { ...local.sync, budget_per_hour: 2400 }, provider_settings_loaded: true };
    loadLocalSettings.mockReturnValue(Effect.succeed(local));
    loadSettings.mockReturnValue(Effect.succeed(hub));
    persistSettings.mockReturnValue(Effect.succeed({ ...local, airplane_mode: true }));

    renderWithAppRuntime(SettingsPage, {});
    await fireEvent.click(await screen.findByRole("button", { name: /^Sync/ }));
    const budget = await screen.findByLabelText("Hourly sync budget");
    await waitFor(() => expect((budget as HTMLInputElement).value).toBe("2400"));

    await fireEvent.click(screen.getByRole("switch", { name: "Airplane mode" }));

    await waitFor(() => expect(setAirplaneMode).toHaveBeenLastCalledWith(true));
    expect((screen.getByLabelText("Hourly sync budget") as HTMLInputElement).value).toBe("2400");
  });

  it("refreshes Fleet and Mobile app after an MCP restart while retaining hub settings", async () => {
    const local = makeSettings();
    local.fleet.role = "spoke";
    local.fleet.restart_required = true;
    local.mcp = { ...local.mcp, enabled: true, restart_required: true, port: 9093 };
    const hub = { ...local, sync: { ...local.sync, budget_per_hour: 2400 } };
    const restarted = {
      ...local,
      fleet: { ...local.fleet, restart_required: false },
      mcp: { ...local.mcp, restart_required: false, active_url: "http://127.0.0.1:9093/mcp" },
      mobile: { ...local.mobile, server_urls: ["https://forge.example.ts.net:8443"] },
    };
    loadLocalSettings.mockReturnValue(Effect.succeed(local));
    loadSettings.mockReturnValue(Effect.succeed(hub));
    restartSettings.mockReturnValue(Effect.succeed(restarted));

    renderWithAppRuntime(SettingsPage, {});
    await fireEvent.click(await screen.findByRole("button", { name: /^MCP companion/ }));
    await fireEvent.click(await screen.findByRole("button", { name: "Restart now" }));
    await screen.findByText("http://127.0.0.1:9093/mcp");
    await fireEvent.click(screen.getByRole("button", { name: /^Fleet federation/ }));
    expect(screen.queryByText("Restart required")).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: /^Sync/ }));
    expect(((await screen.findByLabelText("Hourly sync budget")) as HTMLInputElement).value).toBe("2400");
    await fireEvent.click(screen.getByRole("button", { name: /^Mobile app/ }));
    expect((screen.getByLabelText("Server URL") as HTMLInputElement).value).toBe("https://forge.example.ts.net:8443");
  });

  it.each(["Sync", "Fleet federation"])("refreshes settings after a local restart from %s", async (panel) => {
    const settings = makeSettings();
    settings.sync = { ...settings.sync, interval: "15m", restart_required: true };
    settings.notifications = { mode: "off", restart_required: true };
    settings.fleet = { ...settings.fleet, enabled: true, restart_required: true };
    const restarted = {
      ...settings,
      sync: { ...settings.sync, restart_required: false },
      notifications: { ...settings.notifications, restart_required: false },
      fleet: { ...settings.fleet, restart_required: false },
    };
    loadSettings.mockReturnValue(Effect.succeed(settings));
    let finishRestart!: () => void;
    restartSettings.mockReturnValue(
      Effect.callback<Settings>((resume) => {
        finishRestart = () => resume(Effect.succeed(restarted));
      }),
    );

    renderWithAppRuntime(SettingsPage, {});
    await fireEvent.click(await screen.findByRole("button", { name: /^Activity/ }));
    expect(screen.getAllByText("Applies after a restart.")).toHaveLength(2);
    await fireEvent.click(screen.getByRole("button", { name: new RegExp(`^${panel}`) }));
    await fireEvent.click(await screen.findByRole("button", { name: "Restart now" }));

    expect(
      (await screen.findAllByText("Waiting for Forge to restart. This page reconnects by itself.")).length,
    ).toBeGreaterThan(0);
    expect(screen.getByRole("button", { name: "Restarting…" })).toHaveProperty("disabled", true);
    await fireEvent.click(screen.getByRole("button", { name: /^Sync/ }));
    expect(screen.getByRole("combobox", { name: "Sync every: 15 minutes" })).toHaveProperty("disabled", true);
    expect(screen.getByRole("combobox", { name: /Branch history kept/ })).toHaveProperty("disabled", false);
    await fireEvent.click(screen.getByRole("button", { name: /^Activity/ }));
    expect(screen.getByRole("radio", { name: "On" })).toHaveProperty("disabled", true);
    expect(screen.getByRole("button", { name: "Toggle hide bots" })).toHaveProperty("disabled", false);
    finishRestart();

    await waitFor(() => expect(screen.queryByRole("button", { name: "Restarting…" })).toBeNull());
    expect(screen.queryByText("Applies after a restart.")).toBeNull();
    expect(restartSettings).toHaveBeenCalledOnce();
    expect(screen.queryByText("Restart required")).toBeNull();
  });

  it("keeps an Activity edit made while a Sync save is pending", async () => {
    const settings = makeSettings();
    let releaseSync!: (value: Settings) => void;
    const syncSave = new Promise<Settings>((resolve) => {
      releaseSync = resolve;
    });
    loadSettings.mockReturnValue(Effect.succeed(settings));
    let releaseActivity!: () => void;
    const activitySave = new Promise<void>((resolve) => {
      releaseActivity = resolve;
    });
    persistSettings.mockImplementation((request: () => { sync?: unknown; activity?: Settings["activity"] }) => {
      const update = request();
      return update.sync
        ? Effect.promise(() => syncSave)
        : Effect.promise(async () => {
            await activitySave;
            return { ...settings, activity: { ...settings.activity, ...update.activity } };
          });
    });
    renderWithAppRuntime(SettingsPage, {});
    await fireEvent.click(await screen.findByRole("button", { name: /^Sync/ }));
    await fireEvent.click(screen.getByRole("combobox", { name: "Sync every: 5 minutes" }));
    await fireEvent.click(screen.getByRole("option", { name: "15 minutes" }));
    await fireEvent.click(screen.getByRole("button", { name: /^Activity/ }));
    const toggle = screen.getByRole("button", { name: "Toggle collapse threads by default" });
    const initial = toggle.getAttribute("aria-pressed");
    await fireEvent.click(toggle);
    await waitFor(() => expect(toggle.getAttribute("aria-pressed")).not.toBe(initial));
    releaseSync({ ...settings, sync: { ...settings.sync, interval: "15m" } });
    await waitFor(() =>
      expect(screen.getByRole("combobox", { name: "Sync every: 15 minutes", hidden: true })).toBeTruthy(),
    );
    expect(toggle.getAttribute("aria-pressed")).not.toBe(initial);
    releaseActivity();
  });

  it("keeps hub-owned panels unavailable when a spoke's settings lack the hub's values", async () => {
    const local = { ...makeSettings(), provider_settings_loaded: false };
    local.fleet.role = "spoke";
    loadLocalSettings.mockReturnValue(Effect.succeed(local));
    loadSettings.mockReturnValue(Effect.succeed(local));

    renderWithAppRuntime(SettingsPage, {});
    await fireEvent.click(await screen.findByRole("button", { name: /^Sync/ }));

    await waitFor(() =>
      expect(
        screen.getAllByText("Hub-owned settings are unavailable until this spoke is connected to its hub.").length,
      ).toBeGreaterThan(0),
    );
    expect(screen.queryByLabelText("Hourly sync budget")).toBeNull();
    expect(screen.getByRole("switch", { name: "Airplane mode" })).toBeTruthy();
  });

  it("keeps airplane mode off when saving fails", async () => {
    loadSettings.mockReturnValue(Effect.succeed(makeSettings()));
    persistSettings.mockReturnValue(
      Effect.fail({
        _tag: "TransientTransportError",
        operation: "save settings",
        cause: new Error("offline"),
      }),
    );
    renderWithAppRuntime(SettingsPage, {});
    await screen.findByText("Providers");
    await fireEvent.click(screen.getByRole("button", { name: /^Sync/ }));
    await fireEvent.click(screen.getByRole("switch", { name: "Airplane mode" }));
    await screen.findByRole("alert");
    expect((screen.getByRole("switch", { name: "Airplane mode" }) as HTMLInputElement).checked).toBe(false);
    expect(setAirplaneMode).toHaveBeenLastCalledWith(false);
  });

  it("hydrates launch targets into the shared settings store on initial load", async () => {
    const settings = makeSettings();
    loadSettings.mockReturnValue(Effect.succeed(settings));

    renderWithAppRuntime(SettingsPage, {});

    await waitFor(() => {
      expect(setLaunchTargets).toHaveBeenCalledWith(settings.launch_targets);
    });
  });

  it("hydrates quick actions into the shared settings store on initial load", async () => {
    // The PR and issue headers read quick actions from the shared store, so a
    // Settings-page load that recovers from a failed startup hydration must
    // publish them too or the headers keep stale values.
    const settings = makeSettings();
    loadSettings.mockReturnValue(Effect.succeed(settings));

    renderWithAppRuntime(SettingsPage, {});

    await waitFor(() => {
      expect(setQuickActions).toHaveBeenCalledWith(settings.quick_actions);
    });
  });

  it("hydrates repository presets into the shared settings store on initial load", async () => {
    const settings = makeSettings();
    loadSettings.mockReturnValue(Effect.succeed(settings));

    renderWithAppRuntime(SettingsPage, {});

    await waitFor(() => {
      expect(setRepoPresets).toHaveBeenCalledWith(settings.repo_presets);
    });
  });

  it("hydrates detail settings into the shared settings store on initial load", async () => {
    const settings = makeSettings();
    loadSettings.mockReturnValue(Effect.succeed(settings));

    renderWithAppRuntime(SettingsPage, {});

    await waitFor(() => {
      expect(setDetailSettings).toHaveBeenCalledWith(settings.detail);
    });
  });

  it("labels each appearance control and leaves categories and cards without subtitles", async () => {
    loadSettings.mockReturnValue(Effect.succeed(makeSettings()));

    const { container } = renderWithAppRuntime(SettingsPage, {});

    for (const label of ["Color theme", "PR list layout"]) {
      expect(await screen.findByText(label, { selector: ".setting-label" })).toBeTruthy();
    }
    expect(container.querySelector(".kit-settings__nav-summary, .kit-settings-section__description")).toBeNull();
  });

  it("keeps the declared settings groups on a fleet spoke", async () => {
    const settings = makeSettings();
    settings.fleet.role = "spoke";
    settings.fleet.hub = {
      node_id: "44444444444444444444444444444444",
      base_url: "https://hub.example",
    };
    loadSettings.mockReturnValue(Effect.succeed(settings));

    renderWithAppRuntime(SettingsPage, {});

    expect(await screen.findByText("Providers")).toBeTruthy();
    expect(screen.getByText("Workflow")).toBeTruthy();
    expect(screen.getByText("Workspace")).toBeTruthy();
    expect(screen.getByText("General")).toBeTruthy();
    expect(screen.getByText("Advanced", { selector: ".kit-settings__group-title" })).toBeTruthy();
    expect(screen.queryByText("Hub policy")).toBeNull();
  });

  it("sends a spoke's account and repository panels to its hub", async () => {
    const local = { ...makeSettings(), provider_settings_loaded: false };
    local.fleet.role = "spoke";
    local.fleet.hub = { node_id: "hub-node", base_url: "https://hub.example" };
    loadLocalSettings.mockReturnValue(Effect.succeed(local));
    loadSettings.mockReturnValue(
      Effect.succeed({ ...local, fleet: { ...local.fleet, hub: undefined }, provider_settings_loaded: true }),
    );

    renderWithAppRuntime(SettingsPage, {});
    await fireEvent.click(await screen.findByRole("button", { name: /^Accounts/ }));

    expect(await screen.findByText("code.example.org")).toBeTruthy();
    expect(await screen.findByRole("link", { name: "Connect on hub" })).toBeTruthy();
    expect(screen.getByTestId("repo-settings-hub").textContent).toBe("https://hub.example");
  });

  it("shows local spoke settings while hub settings are unavailable", async () => {
    const local = { ...makeSettings(), provider_settings_loaded: false };
    local.fleet.role = "spoke";
    loadLocalSettings.mockReturnValue(Effect.succeed(local));
    loadSettings.mockReturnValue(
      Effect.fail({
        _tag: "TransientTransportError",
        operation: "load hub settings",
        cause: new Error("offline"),
      }),
    );

    renderWithAppRuntime(SettingsPage, {});

    await screen.findByText("Providers");
    await fireEvent.click(screen.getByRole("button", { name: /^Sync/ }));
    expect(screen.getByRole("switch", { name: "Airplane mode" })).toBeTruthy();
    await waitFor(() => expect(screen.getAllByText("Could not reach Kenn Forge").length).toBeGreaterThan(0));
  });

  it("retries hub settings that failed while local settings loaded", async () => {
    const local = { ...makeSettings(), provider_settings_loaded: false };
    local.fleet.role = "spoke";
    const hub = { ...makeSettings(), provider_settings_loaded: true };
    hub.fleet.role = "spoke";
    loadLocalSettings.mockReturnValue(Effect.succeed(local));
    loadSettings
      .mockReturnValueOnce(
        Effect.fail({
          _tag: "TransientTransportError",
          operation: "load hub settings",
          cause: new Error("offline"),
        }),
      )
      .mockReturnValue(Effect.succeed(hub));

    renderWithAppRuntime(SettingsPage, {});
    await fireEvent.click(await screen.findByRole("button", { name: /^Sync/ }));
    await waitFor(() => expect(screen.getAllByText("Could not reach Kenn Forge").length).toBeGreaterThan(0));

    const [retry] = screen.getAllByRole("button", { name: "Retry" });
    await fireEvent.click(retry!);

    await waitFor(() => expect(screen.queryByText("Could not reach Kenn Forge")).toBeNull());
    expect(screen.queryAllByRole("button", { name: "Retry" })).toHaveLength(0);
    expect(screen.getByRole("switch", { name: "Airplane mode" })).toBeTruthy();
  });
});
