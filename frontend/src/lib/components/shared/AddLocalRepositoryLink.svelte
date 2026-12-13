<script lang="ts">
  import { isPlainPrimaryClick, navigate, withBasePath } from "../../stores/router.svelte.js";

  let { onNavigate }: { onNavigate?: () => void } = $props();

  function open(event: MouseEvent): void {
    if (!isPlainPrimaryClick(event)) return;
    event.preventDefault();
    onNavigate?.();
    navigate("/project-intake");
  }
</script>

<a href={withBasePath("/project-intake")} onclick={open}>Add a local repository</a>
