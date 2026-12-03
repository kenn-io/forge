<script lang="ts">
  import { getSearchTeamLookupStatus } from "../../stores/github-team-members.svelte.js";
  import type { SearchTeam } from "../../utils/search-query.js";

  interface Props {
    teams: readonly SearchTeam[];
  }

  const { teams }: Props = $props();
  const status = $derived(teams.length > 0 ? getSearchTeamLookupStatus(teams) : null);
</script>

{#if status?.loading}
  <p class="search-team-status" role="status">Loading {status.loadingLabels.join(", ")}...</p>
{:else if status?.error}
  <p class="search-team-status search-team-status--error" role="alert">{status.error}</p>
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
</style>
