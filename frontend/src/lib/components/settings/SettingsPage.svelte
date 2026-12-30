<script lang="ts">
  import SettingsIcon from "@lucide/svelte/icons/settings";
  import ArrowLeftIcon from "@lucide/svelte/icons/arrow-left";
  import { Effect } from "effect";
  import { onMount } from "svelte";
  import {
    Button,
    SearchInput,
    SelectDropdown,
    SettingsLayout,
    SettingsSection,
    Toggle,
    type SettingsCategory,
    foldText,
  } from "@kenn-io/kit-ui";
  import { getStores } from "../../context.js";
  import { PULL_TABLE_PARTS, type PullTablePart } from "../../stores/pulls.svelte.js";
  import type { Settings } from "../../api/types.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { StartupWorkflow, startupErrorMessage } from "../../app/startup-workflow.js";
  import { SettingsWorkflow, settingsErrorMessage } from "../../stores/settings-workflow.js";
  import { getRoute, navigate } from "../../stores/router.svelte.js";
  import RepoSettings from "./RepoSettings.svelte";
  import AccountsSettings from "./AccountsSettings.svelte";
  import ActivitySettings from "./ActivitySettings.svelte";
  import TerminalSettings from "./TerminalSettings.svelte";
  import AppearanceSettings from "./AppearanceSettings.svelte";
  import ACPSettings from "./ACPSettings.svelte";
  import { beginACPSettingsHydration, hydrateACPSettings } from "../../stores/acp-settings-persistence.js";
  import ModeVisibilitySettings from "./ModeVisibilitySettings.svelte";
  import AgentSettings from "./AgentSettings.svelte";
  import QuickActionSettings from "./QuickActionSettings.svelte";
  import FleetSettings from "./FleetSettings.svelte";
  import MCPSettings from "./MCPSettings.svelte";
  import SearchByMeaningSettings from "./SearchByMeaningSettings.svelte";
  import MobileAppSettings from "./MobileAppSettings.svelte";
  import KataProjectMappingsSettings from "./KataProjectMappingsSettings.svelte";
  import PullRequestSettings from "./PullRequestSettings.svelte";
  import DetailSettings from "./DetailSettings.svelte";
  import SyncBudgetSettings from "./SyncBudgetSettings.svelte";
  import SyncCadenceSettings from "./SyncCadenceSettings.svelte";
  import WorkspaceSettings from "./WorkspaceSettings.svelte";
  import {
    beginTerminalSettingsHydration,
    hydrateTerminalSettings,
  } from "../../stores/terminal-settings-persistence.js";
  import {
    beginWorkspaceSettingsHydration,
    hydrateWorkspaceSettings,
  } from "../../stores/workspace-settings-persistence.js";
  import { beginRoborevSettingsHydration, hydrateRoborevSettings } from "../../stores/roborev-settings-persistence.js";
  import { navigationKeysEnabled, setNavigationKeysEnabled } from "../../stores/keyboard/navigation-keys.svelte.js";
  import { SETTINGS_PANELS } from "./settingsPanels.js";
  import type { SettingsOwner } from "./settingsOwnership.js";

  // Switched-panel model on kit SettingsLayout: this list is the single
  // source of category order, sidebar labels, and per-panel section header
  // copy. The old scroll-spy page let the nav and section orders drift
  // apart; here they cannot.
  const nativeHost = window.ReactNativeWebView;
  let searchQuery = $state("");
  const runtime = getAppRuntime();
  const { settings: settingsStore, pulls } = getStores();

  const pullTablePartLabels: Record<PullTablePart, string> = {
    repo: "Repository",
    author: "Author",
    labels: "Labels",
    ci: "CI",
    review: "Review",
    stack: "Stack",
    star: "Star",
    when: "When",
  };
  let settings = $state.raw<Settings | null>(null);
  let loading = $state(true);
  let restarting = $state(false);
  let error = $state<string | null>(null);
  let providerReady = $state(true);
  let providerError = $state<string | null>(null);
  let airplaneMode = $state(false);
  let savingAirplaneMode = $state(false);
  let airplaneModeError = $state<string | null>(null);
  const panels = $derived(
    !settingsStore.workspacesDisabled
      ? SETTINGS_PANELS
      : SETTINGS_PANELS.filter((panel) => panel.group !== "Workspace" || panel.id === "settings-fleet"),
  );
  let active = $derived.by(() => {
    getRoute();
    const section = new URLSearchParams(window.location.search).get("section");
    return panels.find((panel) => panel.id === section)?.id ?? panels[0]!.id;
  });

  // The host owns search semantics: kit renders whatever category list it is
  // given, and its display falls back to the first visible category while the
  // bound `active` id is filtered out (the selection itself survives clearing
  // the query).
  const providerOwner: SettingsOwner = $derived(settings?.fleet.role === "spoke" ? "hub" : "local");
  const hub = $derived(settings?.fleet.role === "spoke" ? settings.fleet.hub : undefined);
  const providerPanels = new Set([
    "settings-accounts",
    "settings-repositories",
    "settings-activity",
    "settings-pull-requests",
    "settings-detail",
  ]);
  const categories: SettingsCategory[] = $derived.by(() => {
    const query = foldText(searchQuery.trim());
    const visible =
      query === ""
        ? panels
        : panels.filter((p) => foldText(`${p.label} ${p.group} ${p.description} ${p.keywords}`).includes(query));
    return visible.map((p) => ({ id: p.id, label: p.label, group: p.group }));
  });

  let interruptSettingsLoad: (() => void) | undefined;

  onMount(() => {
    loadSettings();
    return () => interruptSettingsLoad?.();
  });

  function loadSettings(): void {
    interruptSettingsLoad?.();
    const terminalHydration = beginTerminalSettingsHydration(settingsStore);
    const workspaceHydration = beginWorkspaceSettingsHydration(settingsStore);
    const roborevHydration = beginRoborevSettingsHydration(settingsStore);
    const acpHydration = beginACPSettingsHydration(settingsStore);
    loading = settings === null;
    error = null;
    providerError = null;
    const execution = runtime.runCommand(
      Effect.gen(function* () {
        const settingsWorkflow = yield* SettingsWorkflow;
        const local = yield* settingsWorkflow.readLocal.pipe(
          Effect.match({ onFailure: () => null, onSuccess: (loaded) => loaded }),
        );
        if (local) {
          const loaded = local;
          yield* Effect.sync(() => {
            settings = loaded;
            airplaneMode = loaded.airplane_mode;
            settingsStore.setAirplaneMode(loaded.airplane_mode);
            settingsStore.setModeVisibility(loaded.modes);
            hydrateTerminalSettings(terminalHydration, loaded.terminal);
            hydrateACPSettings(acpHydration, loaded.acp);
            settingsStore.setLaunchTargets(loaded.launch_targets ?? []);
            settingsStore.setQuickActions(loaded.quick_actions ?? []);
            hydrateWorkspaceSettings(workspaceHydration, loaded.workspaces);
            hydrateRoborevSettings(roborevHydration, loaded.roborev);
            providerReady = loaded.provider_settings_loaded;
            loading = false;
          });
        }
        const workflow = yield* StartupWorkflow;
        yield* workflow.invalidate;
        const result = yield* workflow.start.pipe(
          Effect.match({
            onFailure: (failure) => ({ loaded: null, message: startupErrorMessage(failure) }),
            onSuccess: (loaded) => ({ loaded, message: null }),
          }),
        );
        yield* Effect.sync(() => {
          if (!result.loaded) {
            if (settings) providerError = result.message;
            else error = result.message;
            loading = false;
            return;
          }
          const loaded = result.loaded;
          settings =
            settings?.fleet.role === "spoke"
              ? {
                  ...settings,
                  repos: loaded.repos,
                  repo_presets: loaded.repo_presets,
                  pinned_filters: loaded.pinned_filters,
                  activity: loaded.activity,
                  detail: loaded.detail,
                  pull_requests: loaded.pull_requests,
                  issues: loaded.issues,
                  notifications: loaded.notifications,
                  sync: loaded.sync,
                  provider_settings_loaded: loaded.provider_settings_loaded,
                }
              : loaded;
          if (loaded.fleet.role !== "spoke") {
            airplaneMode = loaded.airplane_mode;
            settingsStore.setAirplaneMode(loaded.airplane_mode);
            settingsStore.setModeVisibility(loaded.modes);
            hydrateTerminalSettings(terminalHydration, loaded.terminal);
            hydrateACPSettings(acpHydration, loaded.acp);
            settingsStore.setLaunchTargets(loaded.launch_targets ?? []);
            settingsStore.setQuickActions(loaded.quick_actions ?? []);
            hydrateWorkspaceSettings(workspaceHydration, loaded.workspaces);
            hydrateRoborevSettings(roborevHydration, loaded.roborev);
          }
          settingsStore.setConfiguredRepos(loaded.repos);
          settingsStore.setRepoPresets(loaded.repo_presets);
          settingsStore.setPinnedFilters?.(loaded.pinned_filters, loaded.provider_settings_loaded);
          settingsStore.setPullRequestSettings(loaded.pull_requests);
          settingsStore.setDetailSettings(loaded.detail);
          providerReady = loaded.provider_settings_loaded;
          providerError = loaded.provider_settings_loaded
            ? null
            : "Hub-owned settings are unavailable until this spoke is connected to its hub.";
          loading = false;
        });
      }),
      {
        operation: "load settings page",
        safeContext: {},
        onFailure: () => {},
      },
    );
    interruptSettingsLoad = execution.interrupt;
  }

  function toggleAirplaneMode(enabled: boolean): void {
    if (!settings || savingAirplaneMode) return;
    savingAirplaneMode = true;
    airplaneModeError = null;
    runtime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* SettingsWorkflow;
        return yield* workflow.persist(() => ({ airplane_mode: enabled }));
      }).pipe(
        Effect.tap((saved) =>
          Effect.sync(() => {
            // A spoke save can succeed without hub-owned fields; keep the loaded ones.
            settings = settings ? { ...settings, airplane_mode: saved.airplane_mode } : saved;
            airplaneMode = saved.airplane_mode;
            settingsStore.setAirplaneMode(saved.airplane_mode);
          }),
        ),
        Effect.ensuring(
          Effect.sync(() => {
            savingAirplaneMode = false;
          }),
        ),
      ),
      {
        operation: "save airplane mode",
        safeContext: {},
        onFailure: (failure) => {
          airplaneMode = settings?.airplane_mode ?? false;
          airplaneModeError = settingsErrorMessage(failure);
        },
      },
    );
  }

  // A restart reloads this Forge's startup settings. On a spoke, Sync and
  // Notifications belong to the hub, which this restart does not touch.
  function applyRestarted(snapshot: Settings): void {
    if (!settings) return;
    settings = {
      ...settings,
      mcp: snapshot.mcp,
      mobile: snapshot.mobile,
      fleet: snapshot.fleet,
      ...(providerOwner === "local" ? { sync: snapshot.sync, notifications: snapshot.notifications } : {}),
    };
  }

  function backToApp(): void {
    // Always route to an in-app destination rather than window.history.back():
    // on a direct or bookmarked /settings visit the previous history entry can
    // be an unrelated site, and history.back() would navigate the user out of
    // kenn-forge entirely. The header's settings toggle owns exact-route return;
    // this in-page control only needs a guaranteed in-app landing.
    navigate("/");
  }
</script>

<!-- The settings-page class stays on the route container: route-level specs
     (e2e navigation) key on it to know the settings route rendered. -->
<div class="settings-page">
  {#if loading}
    <p class="state-msg">Loading settings...</p>
  {:else if error}
    <div class="state-msg">
      <p class="state-error">Error: {error}</p>
      <Button size="sm" onclick={loadSettings}>Retry</Button>
    </div>
  {:else if settings}
    {@const loaded = settings}
    <SettingsLayout {categories} bind:active title="Settings">
      {#snippet sidebarHeader()}
        <button class="back-button" type="button" onclick={backToApp}>
          <ArrowLeftIcon size="15" strokeWidth="2" aria-hidden="true" />
          <span>Back to app</span>
        </button>
        {#if nativeHost}
          <button
            class="back-button"
            type="button"
            onclick={() => nativeHost.postMessage(JSON.stringify({ type: "connection-settings" }))}
          >
            <SettingsIcon size="15" strokeWidth="2" aria-hidden="true" />
            <span>Connection settings</span>
          </button>
        {/if}
        <SearchInput
          bind:value={searchQuery}
          placeholder="Search settings..."
          ariaLabel="Search settings"
          size="sm"
          block
        />
        {#if categories.length === 0}
          <p class="empty-nav">No matching settings</p>
        {/if}
      {/snippet}
      {#snippet panel(activeId)}
        <!-- Every panel stays mounted; only the active one is shown. Panel
             components keep unsaved edits in local draft state, so switching
             categories must hide, not unmount, or drafts are silently lost. -->
        {#each panels as meta (meta.id)}
          {@const panelVisible = categories.some((panel) => panel.id === meta.id)}
          <div class="settings-panel" hidden={!panelVisible || meta.id !== activeId}>
            <SettingsSection title={meta.title}>
              {#if providerOwner === "hub" && !providerReady && providerPanels.has(meta.id)}
                <p class="state-msg">
                  {providerError ?? "Loading settings from the hub..."}
                  {#if providerError}<Button size="sm" onclick={loadSettings}>Retry</Button>{/if}
                </p>
              {:else if meta.id === "settings-accounts"}
                <AccountsSettings {hub} onRestarted={applyRestarted} bind:restarting />
              {:else if meta.id === "settings-sync"}
                {#if providerOwner === "local" || providerReady}
                  <SyncCadenceSettings
                    sync={loaded.sync}
                    branch_retention_days={loaded.activity.default_branch_retention_days}
                    owner={providerOwner}
                    onUpdate={({ sync, branch_retention_days }) => {
                      settings = {
                        ...settings!,
                        sync,
                        activity: { ...settings!.activity, default_branch_retention_days: branch_retention_days },
                      };
                    }}
                    onRestarted={applyRestarted}
                    bind:restarting
                  />
                {/if}
                <Toggle
                  label="Airplane mode"
                  bind:checked={airplaneMode}
                  disabled={savingAirplaneMode}
                  onchange={toggleAirplaneMode}
                />
                <p class="sync-description">
                  Pause automatic background sync on this Forge instance. Relay updates, opening an item, and manual
                  Sync remain available. This setting is remembered after restart.
                </p>
                <p class="sync-description">
                  An update already running will finish. On a spoke, this pauses local background refresh; the hub keeps
                  its own sync setting.
                </p>
                {#if airplaneModeError}<p class="state-error" role="alert">{airplaneModeError}</p>{/if}
                {#if providerOwner === "hub" && !providerReady}
                  <p class="state-msg">
                    {providerError ?? "Loading sync settings from the hub..."}
                    {#if providerError}<Button size="sm" onclick={loadSettings}>Retry</Button>{/if}
                  </p>
                {:else}
                  <SyncBudgetSettings
                    sync={loaded.sync}
                    owner={providerOwner}
                    onUpdate={(sync) => {
                      settings = { ...settings!, sync };
                    }}
                  />
                {/if}
              {:else if meta.id === "settings-repositories"}
                <RepoSettings
                  repos={loaded.repos}
                  owner={providerOwner}
                  {hub}
                  onUpdate={(repos) => {
                    settings = { ...settings!, repos };
                    settingsStore.setConfiguredRepos(repos);
                  }}
                />
              {:else if meta.id === "settings-activity"}
                <ActivitySettings
                  activity={loaded.activity}
                  notifications={loaded.notifications}
                  onNotificationsUpdate={(notifications) => {
                    settings = { ...settings!, notifications };
                  }}
                  onRestarted={applyRestarted}
                  bind:restarting
                  owner={providerOwner}
                  onUpdate={(activity) => {
                    settings = { ...settings!, activity };
                  }}
                />
              {:else if meta.id === "settings-pull-requests"}
                <PullRequestSettings
                  pullRequests={loaded.pull_requests}
                  owner={providerOwner}
                  onUpdate={(pull_requests) => {
                    settings = { ...settings!, pull_requests };
                    settingsStore.setPullRequestSettings(pull_requests);
                  }}
                />
              {:else if meta.id === "settings-appearance"}
                <div class="appearance-group">
                  <AppearanceSettings />
                  <div class="setting-row">
                    <span class="setting-label">PR list layout</span>
                    <SelectDropdown
                      title="PR list layout"
                      value={pulls.getListLayout()}
                      options={[
                        { value: "rows", label: "Two-line rows" },
                        { value: "table", label: "Table in a wide sidebar" },
                      ]}
                      onchange={(value) => pulls.setListLayout(value === "table" ? "table" : "rows")}
                    />
                  </div>
                  <fieldset class="table-parts">
                    <legend>Shown in the PR table</legend>
                    {#each PULL_TABLE_PARTS as part (part)}
                      <Toggle
                        label={pullTablePartLabels[part]}
                        checked={pulls.isTablePartShown(part)}
                        onchange={(shown) => pulls.setTablePartShown(part, shown)}
                      />
                    {/each}
                  </fieldset>
                </div>
              {:else if meta.id === "settings-keyboard"}
                <Toggle
                  label="Browse, copy, and merge with j, k, h, l, c, m, and arrow keys"
                  checked={navigationKeysEnabled()}
                  onchange={setNavigationKeysEnabled}
                />
              {:else if meta.id === "settings-detail"}
                <DetailSettings
                  detail={loaded.detail}
                  owner={providerOwner}
                  onUpdate={(detail) => {
                    settings = { ...settings!, detail };
                    settingsStore.setDetailSettings(detail);
                  }}
                />
              {:else if meta.id === "settings-workspaces"}
                <section class="workspace-settings-group" aria-labelledby="workspace-behavior-title">
                  <h3 id="workspace-behavior-title">Workspace behavior</h3>
                  <WorkspaceSettings
                    onUpdate={(workspaces) => {
                      settings = { ...settings!, workspaces };
                      settingsStore.setWorkspaceSettings(workspaces);
                    }}
                    onRoborevUpdate={(roborev) => {
                      settings = { ...settings!, roborev };
                      settingsStore.setRoborevSettings(roborev);
                    }}
                  />
                </section>
                <section class="workspace-settings-group" aria-labelledby="workspace-terminal-title">
                  <h3 id="workspace-terminal-title">Terminal</h3>
                  <TerminalSettings
                    terminal={loaded.terminal}
                    onUpdate={(terminal) => {
                      settings = { ...settings!, terminal };
                    }}
                  />
                </section>
                <section class="workspace-settings-group" aria-labelledby="workspace-acp-title">
                  <h3 id="workspace-acp-title">ACP</h3>
                  <ACPSettings />
                </section>
              {:else if meta.id === "settings-kata-projects"}
                <KataProjectMappingsSettings
                  mappings={loaded.kata_projects}
                  onUpdate={(kata_projects) => {
                    settings = { ...settings!, kata_projects };
                  }}
                />
              {:else if meta.id === "settings-modes"}
                <ModeVisibilitySettings
                  modes={loaded.modes}
                  saveLabel="Save visible modes"
                  onUpdate={(modes) => {
                    settings = { ...settings!, modes };
                    settingsStore.setModeVisibility(modes);
                  }}
                />
              {:else if meta.id === "settings-agents"}
                <AgentSettings
                  agents={loaded.agents}
                  launchTargets={loaded.launch_targets ?? []}
                  onUpdate={(agents, launchTargets) => {
                    settings = {
                      ...settings!,
                      agents,
                      launch_targets: launchTargets,
                    };
                    settingsStore.setLaunchTargets(settings.launch_targets ?? []);
                  }}
                />
              {:else if meta.id === "settings-quick-actions"}
                <QuickActionSettings
                  quickActions={loaded.quick_actions}
                  launchTargets={loaded.launch_targets ?? []}
                  onUpdate={(quick_actions) => {
                    settings = { ...settings!, quick_actions };
                    settingsStore.setQuickActions(quick_actions);
                  }}
                />
              {:else if meta.id === "settings-fleet"}
                <FleetSettings
                  fleet={loaded.fleet}
                  onUpdate={(fleet) => {
                    settings = { ...settings!, fleet };
                  }}
                  onRestarted={applyRestarted}
                  bind:restarting
                />
              {:else if meta.id === "settings-mobile"}
                <MobileAppSettings mobile={loaded.mobile} />
              {:else if meta.id === "settings-search-by-meaning"}
                <SearchByMeaningSettings {restarting} />
              {:else if meta.id === "settings-mcp"}
                <MCPSettings
                  mcp={loaded.mcp}
                  onUpdate={(mcp) => {
                    settings = { ...settings!, mcp };
                  }}
                  onRestarted={applyRestarted}
                  bind:restarting
                />
              {/if}
            </SettingsSection>
          </div>
        {/each}
      {/snippet}
    </SettingsLayout>
  {/if}
</div>

<style>
  .appearance-group {
    display: grid;
    gap: 0.75rem;
  }

  .setting-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-5);
    min-height: 32px;
  }

  .setting-label {
    flex-shrink: 0;
    color: var(--text-primary);
    font-size: var(--font-size-md);
  }

  .setting-row > :global(.kit-select-dropdown) {
    width: min(240px, 60%);
  }

  .table-parts {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(9rem, 1fr));
    gap: var(--space-4) var(--space-6);
    margin: 0;
    padding: 0;
    border: 0;
  }

  .table-parts legend {
    padding: 0;
    margin-bottom: var(--space-4);
    font-size: var(--font-size-sm);
    color: var(--text-secondary);
  }

  .workspace-settings-group + .workspace-settings-group {
    margin-top: var(--space-6);
    padding-top: var(--space-6);
    border-top: 1px solid var(--border-muted);
  }

  .workspace-settings-group > h3 {
    margin: 0 0 var(--space-4);
    color: var(--text-primary);
    font-size: var(--font-size-md);
    font-weight: var(--font-weight-semibold);
  }

  .sync-description {
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
    max-width: 65ch;
  }

  .settings-page {
    display: flex;
    flex: 1 1 auto;
    min-height: 0;
    width: 100%;
  }

  .state-msg {
    padding: 24px;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }

  .state-msg > .state-error {
    margin: 0 0 8px;
  }

  .state-error {
    color: var(--accent-red);
  }

  .settings-panel[hidden] {
    display: none;
  }

  .back-button {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    min-height: 30px;
    margin-bottom: 8px;
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
    font-weight: 600;
  }

  .back-button:hover {
    color: var(--text-primary);
  }

  .empty-nav {
    margin: 8px 0 0;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }
</style>
