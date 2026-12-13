<script lang="ts">
  import { navigate, withBasePath } from "../../stores/router.svelte.js";

  let { onNavigate }: { onNavigate?: () => void } = $props();

  function open(event: MouseEvent): void {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    onNavigate?.();
    navigate("/project-intake");
  }
</script>

<a href={withBasePath("/project-intake")} onclick={open}>Add a local repository</a>
