import { describe, expect, it, vi } from "vite-plus/test";
import type { ActivitySettings } from "../api/types.js";
import { makeStartupSnapshot } from "../../test/startupSnapshot.js";
import { applySettingsHydration } from "./settings-hydration.js";
import { createSettingsStore } from "./settings.svelte.js";
import { beginTerminalSettingsHydration } from "./terminal-settings-persistence.js";
import { beginWorkspaceSettingsHydration } from "./workspace-settings-persistence.js";
import { beginACPSettingsHydration } from "./acp-settings-persistence.js";
import { beginRoborevSettingsHydration } from "./roborev-settings-persistence.js";

const activitySettings: ActivitySettings = {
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

const codexTarget = {
  key: "codex",
  label: "Codex",
  kind: "agent",
  source: "builtin",
  command: ["codex"],
  available: true,
  disabled_reason: "",
};

const settingsPayload = makeStartupSnapshot({
  airplane_mode: true,
  repo_presets: [
    {
      name: "Review queue",
      repos: [{ provider: "github", platform_host: "github.com", platform_repo_id: 1102, repo_path: "acme/widgets" }],
    },
  ],
  pinned_filters: [{ query: "@acme" }, { query: "!@dependabot[bot]", label: "No bots" }],
  activity: activitySettings,
  detail: {
    initial_timeline_entry_limit: 75,
    collapse_single_line_breaks: true,
    render_commit_messages_as_markdown: true,
  },
  launch_targets: [codexTarget],
  quick_actions: [{ label: "Rebase", agent: "codex", prompt: "rebase this pull request onto main" }],
  workspaces: {
    idle_runtime_stop_hours: 0,
    adopt_external_agents: false,
    issue_branch_style: "slug",
    auto_assign_on_create: false,
    default_sidebar_view: "item",
    detail_session_placement: "right",
    show_agent_status_in_lists: true,
  },
  roborev: { init_managed_clones: true },
  acp: { font_family: "MesloLGS NF", font_size: 18 },
});

function hydrate(
  launchTargets = [codexTarget],
  activity = { hydrateDefaults: vi.fn() },
  issues = { hydrateDefaults: vi.fn() },
) {
  const settingsStore = createSettingsStore();
  const terminalHydration = beginTerminalSettingsHydration(settingsStore);
  const workspaceHydration = beginWorkspaceSettingsHydration(settingsStore);
  const roborevHydration = beginRoborevSettingsHydration(settingsStore);
  applySettingsHydration(
    { settings: settingsStore, activity, issues },
    { ...settingsPayload, launch_targets: launchTargets },
    terminalHydration,
    workspaceHydration,
    roborevHydration,
    beginACPSettingsHydration(settingsStore),
  );
  return { settingsStore, activity, issues };
}

describe("applySettingsHydration", () => {
  it("hydrates ACP appearance on initial load and config reload", () => {
    const { settingsStore } = hydrate();
    expect(settingsStore.getACPSettings()).toEqual({ font_family: "MesloLGS NF", font_size: 18 });
    applySettingsHydration(
      { settings: settingsStore, activity: { hydrateDefaults: vi.fn() }, issues: { hydrateDefaults: vi.fn() } },
      { ...settingsPayload, acp: { font_family: "serif", font_size: 22 } },
      beginTerminalSettingsHydration(settingsStore),
      beginWorkspaceSettingsHydration(settingsStore),
      beginRoborevSettingsHydration(settingsStore),
      beginACPSettingsHydration(settingsStore),
    );
    expect(settingsStore.getACPSettings()).toEqual({ font_family: "serif", font_size: 22 });
  });

  it("hydrates repository presets into the settings store", () => {
    const { settingsStore } = hydrate();
    expect(settingsStore.getRepoPresets()).toEqual(settingsPayload.repo_presets);
    expect(settingsStore.getPinnedFilters()).toEqual(settingsPayload.pinned_filters);
    expect(settingsStore.getAirplaneMode()).toBe(true);
  });

  it("hydrates launch targets into the settings store", () => {
    const { settingsStore } = hydrate();
    expect(settingsStore.getLaunchTargets()).toEqual([codexTarget]);
  });

  it("hydrates quick actions into the settings store", () => {
    const { settingsStore } = hydrate();
    expect(settingsStore.getQuickActions()).toEqual(settingsPayload.quick_actions);
  });

  it("hydrates workspace preferences into the settings store", () => {
    const { settingsStore } = hydrate();
    expect(settingsStore.getWorkspaceSettings()).toEqual({
      ...settingsPayload.workspaces,
      default_execution_target: "",
    });
  });

  it("hydrates the managed-clone Roborev preference into its own store value", () => {
    const { settingsStore } = hydrate();
    expect(settingsStore.getRoborevSettings()).toEqual(settingsPayload.roborev);
  });

  it("hydrates the detail timeline limit into the settings store", () => {
    const { settingsStore } = hydrate();
    expect(settingsStore.getDetailSettings()).toEqual({
      initial_timeline_entry_limit: 75,
      collapse_single_line_breaks: true,
      render_commit_messages_as_markdown: true,
    });
  });

  it("clears stale launch targets when settings reports an empty inventory", () => {
    const settingsStore = createSettingsStore();
    settingsStore.setLaunchTargets([codexTarget]);
    const terminalHydration = beginTerminalSettingsHydration(settingsStore);
    const workspaceHydration = beginWorkspaceSettingsHydration(settingsStore);
    const roborevHydration = beginRoborevSettingsHydration(settingsStore);
    applySettingsHydration(
      { settings: settingsStore, activity: { hydrateDefaults: vi.fn() }, issues: { hydrateDefaults: vi.fn() } },
      { ...settingsPayload, launch_targets: [] },
      terminalHydration,
      workspaceHydration,
      roborevHydration,
      beginACPSettingsHydration(settingsStore),
    );
    expect(settingsStore.getLaunchTargets()).toEqual([]);
  });

  it("also hydrates activity and issue defaults from the same payload", () => {
    const { activity, issues } = hydrate();
    expect(activity.hydrateDefaults).toHaveBeenCalledWith(activitySettings);
    expect(issues.hydrateDefaults).toHaveBeenCalledWith({ hide_bots: true });
  });
});
