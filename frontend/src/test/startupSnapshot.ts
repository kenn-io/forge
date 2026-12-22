import {
  DEFAULT_DETAIL_SETTINGS,
  DEFAULT_MODE_VISIBILITY,
  DEFAULT_PULL_REQUEST_SETTINGS,
  DEFAULT_TERMINAL_SETTINGS,
} from "../lib/api/types.js";
import type { StartupSnapshot } from "../lib/app/startup-workflow.js";

export function makeStartupSnapshot(overrides: Partial<StartupSnapshot> = {}): StartupSnapshot {
  const defaults = {
    acp: { font_family: "", font_size: 13 },
    airplane_mode: false,
    activity: {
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
    },
    agents: [],
    detail: { ...DEFAULT_DETAIL_SETTINGS },
    sync: { budget_per_hour: 500, interval: "5m", restart_required: false },
    fleet: {
      enabled: false,
      role: "hub",
      members: [],
      enrollments: [],
      sessions: {},
      restart_required: false,
    },
    mcp: {
      enabled: false,
      restart_required: false,
      active_requires_auth: false,
    },
    mobile: { server_urls: [], require_auth: false, tailscale_serve: false },
    issues: { hide_bots: true },
    kata_projects: [],
    launch_targets: [],
    quick_actions: [],
    modes: { ...DEFAULT_MODE_VISIBILITY },
    notifications: { mode: "on", restart_required: false },
    provider_settings_loaded: true,
    pull_requests: { ...DEFAULT_PULL_REQUEST_SETTINGS },
    roborev: { init_managed_clones: false },
    repo_presets: [],
    pinned_filters: [],
    repos: [],
    terminal: { ...DEFAULT_TERMINAL_SETTINGS },
    workspaces: {
      idle_runtime_stop_hours: 0,
      adopt_external_agents: false,
      issue_branch_style: "slug",
      auto_assign_on_create: false,
      default_sidebar_view: "diff",
      detail_session_placement: "bottom",
      show_agent_status_in_lists: false,
    },
  } satisfies StartupSnapshot;

  return { ...defaults, ...overrides };
}
