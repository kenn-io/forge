<script lang="ts">
  import { Effect } from "effect";
  import { onDestroy, untrack } from "svelte";
  import type { ActivitySettings as ActivitySettingsType, Settings } from "../../api/types.js";
  import { makeAppRuntime } from "../../app/runtime.js";
  import { setAppRuntime } from "../../app/runtime-context.js";
  import ActivitySettings from "./ActivitySettings.svelte";

  type NotificationSettings = NonNullable<Settings["notifications"]>;

  interface Props {
    activity: ActivitySettingsType;
    onUpdate: (activity: ActivitySettingsType) => void;
    owner?: "hub" | "local";
    notifications?: NotificationSettings;
    onRestarted?: (settings: Settings) => void;
  }

  let {
    activity: initialActivity,
    onUpdate,
    owner = "local",
    notifications: initialNotifications,
    onRestarted = () => {},
  }: Props = $props();
  let activity = $derived(initialActivity);
  let notifications = $derived(initialNotifications);
  const runtime = makeAppRuntime();
  setAppRuntime(untrack(() => runtime));

  onDestroy(() => {
    Effect.runFork(runtime.disposeEffect);
  });

  function update(next: ActivitySettingsType): void {
    activity = next;
    onUpdate(next);
  }
</script>

<ActivitySettings
  {activity}
  onUpdate={update}
  {owner}
  {notifications}
  onNotificationsUpdate={(next) => {
    notifications = next;
  }}
  {onRestarted}
/>
