import {
  DEFAULT_ACP_SETTINGS,
  DEFAULT_MODE_VISIBILITY,
  DEFAULT_DETAIL_SETTINGS,
  DEFAULT_PULL_REQUEST_SETTINGS,
  DEFAULT_TERMINAL_SETTINGS,
  type ConfigRepo,
  type ACPSettings,
  type DetailSettings,
  type LaunchTarget,
  type ModeVisibility,
  type PinnedFilter,
  type PullRequestSettings,
  type QuickAction,
  type Settings,
  type RepoPreset,
  type TerminalSettings,
} from "../api/types.js";

export function createSettingsStore() {
  let acpSettings = $state.raw<ACPSettings>({ ...DEFAULT_ACP_SETTINGS });
  let repos = $state.raw<ConfigRepo[]>([]);
  let terminalSettings = $state.raw<TerminalSettings>({
    ...DEFAULT_TERMINAL_SETTINGS,
  });
  let modeVisibility = $state.raw<ModeVisibility>({
    ...DEFAULT_MODE_VISIBILITY,
  });
  let pullRequestSettings = $state.raw<PullRequestSettings>({
    ...DEFAULT_PULL_REQUEST_SETTINGS,
  });
  let detailSettings = $state.raw<DetailSettings>({
    ...DEFAULT_DETAIL_SETTINGS,
  });
  let launchTargets = $state.raw<LaunchTarget[]>([]);
  let quickActions = $state.raw<QuickAction[]>([]);
  let workspaceSettings = $state.raw<Settings["workspaces"]>({
    idle_runtime_stop_hours: 0,
    adopt_external_agents: false,
    issue_branch_style: "slug",
    auto_assign_on_create: false,
    default_sidebar_view: "diff",
    detail_session_placement: "bottom",
    default_execution_target: "",
    show_agent_status_in_lists: false,
  });
  let roborevSettings = $state.raw<Settings["roborev"]>({
    init_managed_clones: false,
  });
  let repoPresets = $state.raw<RepoPreset[]>([]);
  let pinnedFilters = $state.raw<PinnedFilter[]>([]);
  let pinnedFiltersReady = $state(false);
  let loaded = $state(false);
  let airplaneMode = $state(false);

  function getConfiguredRepos(): ConfigRepo[] {
    return repos;
  }

  function setConfiguredRepos(r: ConfigRepo[]): void {
    repos = r ?? [];
    loaded = true;
  }

  function getRepoPresets(): RepoPreset[] {
    return repoPresets;
  }

  function setRepoPresets(presets: RepoPreset[] | null | undefined): void {
    repoPresets = (presets ?? []).map((preset) => ({
      ...preset,
      repos: [...preset.repos],
    }));
  }

  function getPinnedFilters(): PinnedFilter[] {
    return pinnedFilters;
  }

  function setPinnedFilters(filters: PinnedFilter[] | null | undefined, ready = true): void {
    pinnedFilters = filters ? [...filters] : [];
    pinnedFiltersReady = ready;
  }

  function getTerminalSettings(): TerminalSettings {
    return terminalSettings;
  }

  function setTerminalSettings(settings: TerminalSettings): void {
    terminalSettings = settings;
  }

  function getModeVisibility(): ModeVisibility {
    return modeVisibility;
  }

  function setModeVisibility(settings: ModeVisibility | null | undefined): void {
    modeVisibility = {
      ...DEFAULT_MODE_VISIBILITY,
      ...(settings ?? {}),
    };
  }

  const workspacesDisabled = $derived(workspaceSettings.enabled === false);

  function isModeVisible(mode: keyof ModeVisibility): boolean {
    if (mode === "workspaces" && workspacesDisabled) return false;
    return modeVisibility[mode] ?? DEFAULT_MODE_VISIBILITY[mode];
  }

  function getPullRequestSettings(): PullRequestSettings {
    return pullRequestSettings;
  }

  function setPullRequestSettings(settings: PullRequestSettings | null | undefined): void {
    pullRequestSettings = {
      ...DEFAULT_PULL_REQUEST_SETTINGS,
      ...(settings ?? {}),
    };
  }

  function getDetailSettings(): DetailSettings {
    return detailSettings;
  }

  function setDetailSettings(settings: DetailSettings | null | undefined): void {
    detailSettings = {
      ...DEFAULT_DETAIL_SETTINGS,
      ...(settings ?? {}),
    };
  }

  function getLaunchTargets(): LaunchTarget[] {
    return launchTargets;
  }

  function setLaunchTargets(targets: LaunchTarget[] | null | undefined): void {
    launchTargets = [...(targets ?? [])];
  }

  function getQuickActions(): QuickAction[] {
    return quickActions;
  }

  function setQuickActions(actions: QuickAction[] | null | undefined): void {
    quickActions = [...(actions ?? [])];
  }

  function getWorkspaceSettings(): Settings["workspaces"] {
    return workspaceSettings;
  }

  function setWorkspaceSettings(value: Settings["workspaces"] | null | undefined): void {
    workspaceSettings = {
      ...(value?.enabled === false && { enabled: false }),
      idle_runtime_stop_hours: value?.idle_runtime_stop_hours ?? 0,
      adopt_external_agents: value?.adopt_external_agents ?? false,
      issue_branch_style: value?.issue_branch_style ?? "slug",
      auto_assign_on_create: value?.auto_assign_on_create ?? false,
      default_sidebar_view: value?.default_sidebar_view ?? "diff",
      detail_session_placement: value?.detail_session_placement ?? "bottom",
      default_execution_target: value?.default_execution_target ?? "",
      show_agent_status_in_lists: value?.show_agent_status_in_lists ?? false,
    };
  }

  function getRoborevSettings(): Settings["roborev"] {
    return roborevSettings;
  }

  function setRoborevSettings(value: Settings["roborev"] | null | undefined): void {
    roborevSettings = {
      init_managed_clones: value?.init_managed_clones ?? false,
    };
  }

  function getTerminalFontFamily(): string {
    return terminalSettings.font_family;
  }

  function setTerminalFontFamily(fontFamily: TerminalSettings["font_family"] | null | undefined): void {
    terminalSettings = {
      ...terminalSettings,
      font_family: fontFamily ?? "",
    };
  }

  function getTerminalFontSize(): number {
    return terminalSettings.font_size;
  }

  function getTerminalScrollback(): number {
    return terminalSettings.scrollback;
  }

  function getTerminalLineHeight(): number {
    return terminalSettings.line_height;
  }

  function getTerminalLetterSpacing(): number {
    return terminalSettings.letter_spacing;
  }

  function getTerminalCursorBlink(): boolean {
    return terminalSettings.cursor_blink;
  }

  function getTerminalFontLigatures(): boolean {
    return terminalSettings.font_ligatures;
  }

  function getTerminalGraphics(): boolean {
    return terminalSettings.graphics;
  }

  function getTerminalRetainedSessions(): number {
    return terminalSettings.retained_sessions;
  }

  function hasConfiguredRepos(): boolean {
    return repos.length > 0;
  }

  function isSettingsLoaded(): boolean {
    return loaded;
  }

  return {
    getACPSettings: () => acpSettings,
    setACPSettings: (settings: ACPSettings) => {
      acpSettings = settings;
    },
    getAirplaneMode: () => airplaneMode,
    setAirplaneMode: (enabled: boolean) => {
      airplaneMode = enabled;
    },
    getConfiguredRepos,
    setConfiguredRepos,
    getRepoPresets,
    setRepoPresets,
    getPinnedFilters,
    setPinnedFilters,
    isPinnedFiltersReady: () => pinnedFiltersReady,
    getTerminalSettings,
    setTerminalSettings,
    getModeVisibility,
    setModeVisibility,
    isModeVisible,
    getPullRequestSettings,
    setPullRequestSettings,
    getDetailSettings,
    setDetailSettings,
    getLaunchTargets,
    setLaunchTargets,
    getQuickActions,
    setQuickActions,
    get workspacesDisabled() {
      return workspacesDisabled;
    },
    getWorkspaceSettings,
    setWorkspaceSettings,
    getRoborevSettings,
    setRoborevSettings,
    getTerminalFontFamily,
    setTerminalFontFamily,
    getTerminalFontSize,
    getTerminalScrollback,
    getTerminalLineHeight,
    getTerminalLetterSpacing,
    getTerminalCursorBlink,
    getTerminalFontLigatures,
    getTerminalGraphics,
    getTerminalRetainedSessions,
    hasConfiguredRepos,
    isSettingsLoaded,
  };
}

export type SettingsStore = ReturnType<typeof createSettingsStore>;
