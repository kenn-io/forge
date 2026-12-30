<script lang="ts">
  import { getNavigate, getStores } from "../../context.js";
  import {
    NO_CODE_HOST_REPOS_TITLE,
    OPEN_WORKSPACES_LABEL,
    START_WORKSPACE_GUIDANCE,
  } from "../../utils/workspace-guidance.js";

  const {
    workspacesPath = "/workspaces",
    showSettingsLink = true,
  }: { workspacesPath?: string; showSettingsLink?: boolean } = $props();

  const navigate = getNavigate();
  const stores = getStores();
  const workspacesEnabled = $derived(!stores?.settings.workspacesDisabled);
</script>

<p class="state-message">
  <span class="state-title">{NO_CODE_HOST_REPOS_TITLE}.</span>
  {#if workspacesEnabled}<span class="state-guidance">{START_WORKSPACE_GUIDANCE}</span>{/if}
  {#if showSettingsLink}
    <button class="settings-link" onclick={() => navigate("/settings?section=settings-repositories")}>
      Add one in Settings
    </button>
    {#if workspacesEnabled}&middot;{/if}
  {/if}
  {#if workspacesEnabled}
    <button class="settings-link" onclick={() => navigate(workspacesPath)}>{OPEN_WORKSPACES_LABEL}</button>
  {/if}
</p>

<style>
  .state-message {
    padding: 24px 16px;
    font-size: var(--font-size-md);
    color: var(--text-muted);
    text-align: center;
  }

  .state-title,
  .state-guidance {
    display: block;
    max-width: 380px;
    margin: 0 auto;
    line-height: 1.45;
    text-wrap: balance;
  }

  .state-title {
    color: var(--text-primary);
    font-weight: var(--font-weight-semibold);
  }

  .state-guidance {
    margin-top: 4px;
    margin-bottom: 8px;
    font-size: var(--font-size-sm);
  }

  .settings-link {
    color: var(--accent-blue);
    cursor: pointer;
    font-size: var(--font-size-md);
    margin-top: 4px;
    display: inline-block;
  }

  .settings-link:hover {
    text-decoration: underline;
  }
</style>
