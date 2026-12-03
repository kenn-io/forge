<script lang="ts">
import DevboxSettings from "./DevboxSettings.svelte";
  import { SelectDropdown, type SelectDropdownOption } from "@kenn-io/kit-ui";
  import { Effect } from "effect";
  import type { Settings } from "../../api/types.js";

  import { getAppRuntime } from "../../app/runtime-context.js";
  import { getStores } from "../../context.js";
  import { showFlash } from "../../stores/flash.svelte.js";
  import { settingsErrorMessage } from "../../stores/settings-workflow.js";
  import { saveWorkspaceSettings } from "../../stores/workspace-settings-persistence.js";
  import { saveRoborevSettings } from "../../stores/roborev-settings-persistence.js";

  interface Props {
    onUpdate: (settings: Settings["workspaces"]) => void;
    onRoborevUpdate?: (settings: Settings["roborev"]) => void;
  }

  let { onUpdate, onRoborevUpdate = () => {} }: Props = $props();
  const runtime = getAppRuntime();
  const { settings: settingsStore } = getStores();
  const workspaces = $derived(settingsStore.getWorkspaceSettings());
  const roborev = $derived(settingsStore.getRoborevSettings());
  let saving = $state(false);
  let savingRoborev = $state(false);
  const defaultSidebarViewOptions: SelectDropdownOption[] = [
    { value: "diff", label: "Diff" },
    { value: "item", label: "PR/Issue" },
  ];
  const detailSessionPlacementOptions: SelectDropdownOption[] = [
    { value: "bottom", label: "Bottom" },
    { value: "right", label: "Right" },
    { value: "left", label: "Left" },
    { value: "top", label: "Top" },
    { value: "tab", label: "Same pane" },
  ];
  const issueBranchStyleOptions: SelectDropdownOption[] = [
    { value: "slug", label: "kenn-forge/issue-123-fix-login" },
    { value: "bare", label: "kenn-forge/issue-123" },
  ];
  const IDLE_STOP_HOURS = [0, 1, 2, 4, 8, 12, 24];
  // A saved value outside the list stays selectable as itself, so opening
  // Settings never rewrites a hand-edited config.toml value.
  const idleStopOptions: SelectDropdownOption[] = $derived(
    (IDLE_STOP_HOURS.includes(workspaces.idle_runtime_stop_hours)
      ? IDLE_STOP_HOURS
      : [...IDLE_STOP_HOURS, workspaces.idle_runtime_stop_hours]
    ).map((hours) => ({
      value: String(hours),
      label: hours === 0 ? "Never" : hours === 1 ? "1 hour" : `${hours} hours`,
    })),
  );

  function toggleListAgentStatus(): void {
    if (saving) return;
    const baseline = workspaces;
    const pending = {
      ...workspaces,
      show_agent_status_in_lists: !workspaces.show_agent_status_in_lists,
    };
    onUpdate(pending);
    saving = true;
    runtime.runCommand(
      Effect.gen(function* () {
        return yield* saveWorkspaceSettings({
          baseline,
          changes: { show_agent_status_in_lists: pending.show_agent_status_in_lists },
          store: settingsStore,
        });
      }).pipe(
        Effect.matchEffect({
          onFailure: (failure) =>
            Effect.sync(() => {
              onUpdate(settingsStore.getWorkspaceSettings());
              console.warn("Failed to save workspace settings:", settingsErrorMessage(failure));
            }),
          onSuccess: () => Effect.sync(() => onUpdate(settingsStore.getWorkspaceSettings())),
        }),
        Effect.ensuring(Effect.sync(() => {
          saving = false;
        })),
      ),
      {
        operation: "save workspace settings",
        safeContext: {},
        onFailure: () => {},
      },
    );
  }

  function toggleAutoAssign(): void {
    if (saving) return;
    const baseline = workspaces;
    const pending = {
      ...workspaces,
      auto_assign_on_create: !workspaces.auto_assign_on_create,
    };
    onUpdate(pending);
    saving = true;
    runtime.runCommand(
      Effect.gen(function* () {
        return yield* saveWorkspaceSettings({
          baseline,
          changes: { auto_assign_on_create: pending.auto_assign_on_create },
          store: settingsStore,
        });
      }).pipe(
        Effect.matchEffect({
          onFailure: (failure) =>
            Effect.sync(() => {
              onUpdate(settingsStore.getWorkspaceSettings());
              console.warn("Failed to save workspace settings:", settingsErrorMessage(failure));
            }),
          onSuccess: () => Effect.sync(() => onUpdate(settingsStore.getWorkspaceSettings())),
        }),
        Effect.ensuring(Effect.sync(() => {
          saving = false;
        })),
      ),
      {
        operation: "save workspace settings",
        safeContext: {},
        onFailure: () => {},
      },
    );
  }

  function saveWorkspaceChoice<
    K extends
      | "default_sidebar_view"
      | "detail_session_placement"
      | "issue_branch_style"
      | "idle_runtime_stop_hours"
      | "adopt_external_agents",
  >(
    key: K,
    value: Settings["workspaces"][K],
  ): void {
    if (saving || value === workspaces[key]) return;
    const baseline = workspaces;
    const pending = { ...workspaces, [key]: value };
    onUpdate(pending);
    saving = true;
    runtime.runCommand(
      Effect.gen(function* () {
        return yield* saveWorkspaceSettings({
          baseline,
          changes: { [key]: value },
          store: settingsStore,
        });
      }).pipe(
        Effect.matchEffect({
          onFailure: (failure) => Effect.sync(() => {
            onUpdate(settingsStore.getWorkspaceSettings());
            showFlash(settingsErrorMessage(failure), { tone: "danger" });
          }),
          onSuccess: () => Effect.sync(() => onUpdate(settingsStore.getWorkspaceSettings())),
        }),
        Effect.ensuring(Effect.sync(() => { saving = false; })),
      ),
      { operation: "save workspace settings", safeContext: {}, onFailure: () => {} },
    );
  }

  function toggleRoborevManagedClones(): void {
    if (savingRoborev) return;
    const baseline = roborev;
    const pending = {
      ...roborev,
      init_managed_clones: !roborev.init_managed_clones,
    };
    onRoborevUpdate(pending);
    savingRoborev = true;
    runtime.runCommand(
      Effect.gen(function* () {
        return yield* saveRoborevSettings({
          baseline,
          changes: { init_managed_clones: pending.init_managed_clones },
          store: settingsStore,
        });
      }).pipe(
        Effect.matchEffect({
          onFailure: (failure) =>
            Effect.sync(() => {
              onRoborevUpdate(settingsStore.getRoborevSettings());
              console.warn("Failed to save Roborev settings:", settingsErrorMessage(failure));
            }),
          onSuccess: () => Effect.sync(() => onRoborevUpdate(settingsStore.getRoborevSettings())),
        }),
        Effect.ensuring(
          Effect.sync(() => {
            savingRoborev = false;
          }),
        ),
      ),
      { operation: "save Roborev settings", safeContext: {}, onFailure: () => {} },
    );
  }
</script>

<DevboxSettings />
<div class="settings-list">
  <div class="setting-row">
    <div class="setting-copy">
      <span class="setting-label">Show agent status in lists</span>
      <span class="setting-description">Show Working, Approval, Input, and Done in PR, Activity, and Issue lists. Saved in Forge config.</span>
    </div>
    <button
      class={["toggle-btn", workspaces.show_agent_status_in_lists && "toggle-on"]}
      type="button"
      disabled={saving}
      onclick={toggleListAgentStatus}
      aria-label="Show agent status in lists"
      aria-pressed={workspaces.show_agent_status_in_lists}
    >
      <span class="toggle-track"><span class="toggle-thumb"></span></span>
    </button>
  </div>
  <div class="setting-row">
    <div class="setting-copy">
      <span class="setting-label">Assign new workspace items to me</span>
      <span class="setting-description">
        When creating a workspace from a pull request or issue, add your provider account as an assignee so teammates can see that you are working on it.
      </span>
    </div>
    <button
      class={["toggle-btn", workspaces.auto_assign_on_create && "toggle-on"]}
      type="button"
      disabled={saving}
      onclick={toggleAutoAssign}
      aria-label="Assign new workspace items to me"
      aria-pressed={workspaces.auto_assign_on_create}
    >
      <span class="toggle-track"><span class="toggle-thumb"></span></span>
    </button>
  </div>
  <div class="setting-row">
    <div class="setting-copy">
      <span class="setting-label">Branch names</span>
      <span class="setting-description">New issue workspaces only.</span>
    </div>
    <SelectDropdown
      class="sidebar-view-select branch-name-select"
      title="Branch names"
      value={workspaces.issue_branch_style}
      options={issueBranchStyleOptions}
      disabled={saving}
      align="end"
      onchange={(value) =>
        saveWorkspaceChoice("issue_branch_style", value as Settings["workspaces"]["issue_branch_style"])}
    />
  </div>
  <div class="setting-row">
    <div class="setting-copy">
      <span class="setting-label">Stop idle sessions after</span>
      <span class="setting-description">
        Applies to Forge-managed sessions without tmux. Counts time since the workspace was last used. Stops its agents and shell tabs, including running commands; a pending approval or question is lost.
      </span>
    </div>
    <SelectDropdown
      class="sidebar-view-select"
      title="Stop idle sessions after"
      value={String(workspaces.idle_runtime_stop_hours)}
      options={idleStopOptions}
      disabled={saving}
      onchange={(value) => saveWorkspaceChoice("idle_runtime_stop_hours", Number(value))}
    />
  </div>
  <div class="setting-row">
    <div class="setting-copy">
      <span class="setting-label">Adopt agents started outside Forge</span>
      <span class="setting-description">
        An outside agent gets a workspace once its worktree holds the head of an open pull request.
      </span>
    </div>
    <button
      class={["toggle-btn", workspaces.adopt_external_agents && "toggle-on"]}
      type="button"
      disabled={saving}
      onclick={() => saveWorkspaceChoice("adopt_external_agents", !workspaces.adopt_external_agents)}
      aria-label="Adopt agents started outside Forge"
      aria-pressed={workspaces.adopt_external_agents}
    >
      <span class="toggle-track"><span class="toggle-thumb"></span></span>
    </button>
  </div>
  <div class="setting-row">
    <div class="setting-copy">
      <span class="setting-label">Initialize Roborev in managed clones</span>
      <span class="setting-description">
        Run Roborev initialization for Forge-managed workspaces so commits can trigger reviews. Requires a Roborev daemon on a loopback HTTP endpoint; Forge does not start it.
      </span>
    </div>
    <button
      class={["toggle-btn", roborev.init_managed_clones && "toggle-on"]}
      type="button"
      disabled={savingRoborev}
      onclick={toggleRoborevManagedClones}
      aria-label="Initialize Roborev in managed clones"
      aria-pressed={roborev.init_managed_clones}
    >
      <span class="toggle-track"><span class="toggle-thumb"></span></span>
    </button>
  </div>
  <div class="setting-row">
    <div class="setting-copy">
      <span class="setting-label">Default sidebar view</span>
      <span class="setting-description">PR / Issue keeps unlinked workspace details closed. Diffs load only while the Diff pane is open. Each workspace remembers your selected view.</span>
    </div>
    <SelectDropdown
      class="sidebar-view-select"
      title="Default sidebar view"
      value={workspaces.default_sidebar_view}
      options={defaultSidebarViewOptions}
      disabled={saving}
      onchange={(value) =>
        saveWorkspaceChoice("default_sidebar_view", value as Settings["workspaces"]["default_sidebar_view"])}
    />
  </div>
  <div class="setting-row">
    <div class="setting-copy">
      <span class="setting-label">Open new sessions from a PR or issue</span>
      <span class="setting-description">Applies to agents and chats. Bottom uses the workspace pane, the other sides split the Conversation pane, and Same pane adds a tab next to Conversation.</span>
    </div>
    <SelectDropdown
      class="sidebar-view-select"
      title="Open new sessions from a PR or issue"
      value={workspaces.detail_session_placement}
      options={detailSessionPlacementOptions}
      disabled={saving}
      onchange={(value) =>
        saveWorkspaceChoice("detail_session_placement", value as Settings["workspaces"]["detail_session_placement"])}
    />
  </div>
</div>

<style>
  .settings-list { display: flex; flex-direction: column; gap: var(--space-4); }
  .setting-row { display: flex; align-items: center; justify-content: space-between; gap: var(--space-5); min-height: 44px; }
  .setting-copy { display: flex; flex-direction: column; gap: 4px; }
  .setting-label { color: var(--text-secondary); font-size: var(--font-size-md); }
  .setting-description { max-width: 64ch; color: var(--text-muted); font-size: var(--font-size-sm); line-height: 1.4; }
  .toggle-btn { flex: 0 0 auto; cursor: pointer; padding: 0; background: none; }
  .toggle-btn:disabled { cursor: wait; opacity: var(--opacity-disabled); }
  .toggle-track { display: block; width: 36px; height: 20px; border-radius: 10px; background: var(--bg-inset); border: 1px solid var(--border-muted); position: relative; transition: background 0.15s, border-color 0.15s; }
  .toggle-on .toggle-track { background: var(--accent-blue); border-color: var(--accent-blue); }
  .toggle-thumb { display: block; width: 14px; height: 14px; border-radius: 50%; background: white; position: absolute; top: 2px; left: 2px; transition: transform 0.15s; box-shadow: var(--shadow-sm); }
  .toggle-on .toggle-thumb { transform: translateX(16px); }
  /* Keep short choices compact and leave room for branch examples. */
  .settings-list :global(.sidebar-view-select) { flex: 0 0 auto; --kit-select-dropdown-max-width: 150px; }
  .settings-list :global(.branch-name-select) { flex: 0 1 auto; --kit-select-dropdown-max-width: 300px; }
</style>
