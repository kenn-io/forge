<script lang="ts">
  import { SelectDropdown, type SelectDropdownOption } from "@kenn-io/kit-ui";
  import { Effect } from "effect";
  import type { Settings } from "../../api/types.js";
  import type { SyncSettingsUpdateBranchRetentionDays } from "../../api/generated/models/syncSettingsUpdateBranchRetentionDays.js";
  import type { SyncSettingsUpdateInterval } from "../../api/generated/models/syncSettingsUpdateInterval.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { showFlash } from "../../stores/flash.svelte.js";
  import {
    SettingsWorkflow,
    settingsErrorMessage,
    type UpdateSettingsRequest,
  } from "../../stores/settings-workflow.js";
  import RestartSetting from "./RestartSetting.svelte";
  import SettingsOwnerNotice from "./SettingsOwnerNotice.svelte";
  import type { SettingsOwner } from "./settingsOwnership.js";

  interface Props {
    sync: Settings["sync"];
    branch_retention_days: number;
    onUpdate: (saved: { sync: Settings["sync"]; branch_retention_days: number }) => void;
    onRestarted: (settings: Settings) => void;
    owner?: SettingsOwner;
    restarting?: boolean;
  }

  let {
    sync,
    branch_retention_days,
    onUpdate,
    onRestarted,
    owner = "local",
    restarting = $bindable(false),
  }: Props = $props();
  const runtime = getAppRuntime();
  let saving = $state(false);

  const INTERVALS: SelectDropdownOption[] = [
    { value: "1m", label: "1 minute" },
    { value: "5m", label: "5 minutes" },
    { value: "15m", label: "15 minutes" },
    { value: "30m", label: "30 minutes" },
    { value: "1h", label: "1 hour" },
  ];
  const RETENTION_DAYS = [30, 90, 180, 365];

  // A saved value outside the lists stays selectable as itself, so opening
  // Settings never rewrites a hand-edited config.toml value.
  const intervalOptions = $derived(
    INTERVALS.some((option) => option.value === sync.interval)
      ? INTERVALS
      : [...INTERVALS, { value: sync.interval, label: sync.interval }],
  );
  const retentionOptions = $derived(
    (RETENTION_DAYS.includes(branch_retention_days) ? RETENTION_DAYS : [...RETENTION_DAYS, branch_retention_days]).map(
      (days) => ({ value: String(days), label: `${days} days` }),
    ),
  );

  function persist(request: UpdateSettingsRequest): void {
    saving = true;
    runtime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* SettingsWorkflow;
        return yield* workflow.persist(() => request);
      }).pipe(
        Effect.matchEffect({
          onFailure: (failure) => Effect.sync(() => showFlash(settingsErrorMessage(failure), { tone: "danger" })),
          onSuccess: (settings) =>
            Effect.sync(() =>
              onUpdate({ sync: settings.sync, branch_retention_days: settings.activity.default_branch_retention_days }),
            ),
        }),
        Effect.ensuring(Effect.sync(() => (saving = false))),
      ),
      { operation: "save sync settings", safeContext: {}, onFailure: () => {} },
    );
  }

  function saveInterval(value: string): void {
    if (value === sync.interval) return;
    persist({ sync: { interval: value as SyncSettingsUpdateInterval } });
  }

  function saveRetention(value: string): void {
    const days = Number(value);
    if (days === branch_retention_days) return;
    persist({ sync: { branch_retention_days: days as SyncSettingsUpdateBranchRetentionDays } });
  }
</script>

<div class="sync-cadence">
  {#if owner === "hub"}
    <SettingsOwnerNotice {owner} subject="Sync cadence" />
  {/if}
  <div class="setting-group">
    <div class="setting-row">
      <div class="setting-copy">
        <span class="setting-label">Sync every</span>
        <span class="setting-description">Shorter intervals spend the hourly budget sooner.</span>
      </div>
      <SelectDropdown
        class="sync-cadence-select"
        title="Sync every"
        value={sync.interval}
        options={intervalOptions}
        disabled={saving || restarting}
        onchange={saveInterval}
      />
    </div>
    {#if sync.restart_required}
      <RestartSetting {owner} {onRestarted} bind:restarting />
    {/if}
  </div>

  <div class="setting-row">
    <div class="setting-copy">
      <span class="setting-label">Branch history kept</span>
      <span class="setting-description">
        Default-branch commits shown in Activity. Raising it doesn't bring back commits already removed.
      </span>
    </div>
    <SelectDropdown
      class="sync-cadence-select"
      title="Branch history kept"
      value={String(branch_retention_days)}
      options={retentionOptions}
      disabled={saving}
      onchange={saveRetention}
    />
  </div>
</div>

<style>
  .sync-cadence {
    display: flex;
    flex-direction: column;
    gap: var(--space-4);
    margin-bottom: var(--space-4);
  }
  .setting-group {
    display: flex;
    flex-direction: column;
    margin-bottom: var(--space-5);
  }
  .setting-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-5);
    min-height: 44px;
  }
  .setting-copy {
    display: flex;
    flex-direction: column;
    gap: 4px;
    min-width: 0;
  }
  .setting-label {
    color: var(--text-secondary);
    font-size: var(--font-size-md);
  }
  .setting-description {
    max-width: 64ch;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
    line-height: 1.4;
  }
  :global(.sync-cadence-select) {
    flex: 0 0 auto;
    min-width: 8.5rem;
  }
</style>
