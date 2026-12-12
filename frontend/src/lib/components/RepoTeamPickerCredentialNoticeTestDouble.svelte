<script lang="ts">
  let { host, message, onReady }: { host: string; message: string; onReady: () => void } = $props();
</script>

<p>{message}</p>
<p data-testid="credential-host">{host}</p>
<button onclick={onReady}>Signed in</button>
