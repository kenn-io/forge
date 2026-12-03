<script lang="ts">
  import { getSearchTeamLookupStatus } from "../../stores/github-team-members.svelte.js";
  import type { SearchTeam } from "../../utils/search-query.js";

  interface Props {
    teams: readonly SearchTeam[];
    excludedTeams?: readonly SearchTeam[];
    warningOnly?: boolean;
    banner?: boolean;
  }

  const { teams, excludedTeams = [], warningOnly = false, banner = false }: Props = $props();
  const status = $derived(getSearchTeamLookupStatus(teams, { excludedTeams, warningOnly }));
</script>

{#if status.loading}
  <p class={["search-team-status", banner && "search-team-status--banner"]} role="status">
    Loading {status.loadingLabels.join(", ")}...
  </p>
{:else if status.error}
  <p class={["search-team-status", "search-team-status--error", banner && "search-team-status--banner"]} role="alert">
    {status.error}
  </p>
{/if}

<style>
  .search-team-status {
    margin: 4px 0 0;
    font-size: var(--font-size-xs);
    color: var(--text-secondary);
    line-height: 1.35;
  }

  .search-team-status--error {
    color: var(--accent-red);
  }

  .search-team-status--banner {
    margin: 0;
    padding: 6px 10px;
    background: color-mix(in srgb, var(--accent-red) 10%, transparent);
    border-bottom: 1px solid var(--border-muted);
    flex-shrink: 0;
  }
</style>
