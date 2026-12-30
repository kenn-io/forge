<script lang="ts">
  import type { FleetHub } from "../../api/generated/models/fleetHub.js";
  let { hub }: { hub?: FleetHub | undefined } = $props();
</script>

<span data-testid="repo-settings-hub">{hub?.base_url ?? ""}</span>
