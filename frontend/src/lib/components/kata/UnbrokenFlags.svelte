<script lang="ts">
  // Shows a message that quotes a command without wrapping inside a --flag.
  const { text }: { text: string } = $props();
</script>

<span>
  {#each text.split(/(--[\w-]+)/) as part, index (index)}
    {#if index % 2}<span class="flag">{part}</span>{:else}{part}{/if}
  {/each}
</span>

<style>
  .flag {
    white-space: nowrap;
  }
</style>
