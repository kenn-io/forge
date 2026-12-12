<script lang="ts">
  let { message, onReady }: { message: string; onReady: () => void } = $props();
</script>

<p>{message}</p>
<button onclick={onReady}>Signed in</button>
