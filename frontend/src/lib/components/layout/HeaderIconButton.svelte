<script lang="ts">
  import type { Snippet } from "svelte";
  import "./header-button.css";

  interface Props {
    title: string;
    disabled?: boolean;
    active?: boolean;
    onclick?: (event: MouseEvent) => void;
    children?: Snippet;
  }

  let {
    title,
    disabled = false,
    active = false,
    onclick = undefined,
    children,
  }: Props = $props();
</script>

<button
  type="button"
  class="header-button"
  {title}
  aria-label={title}
  {disabled}
  {onclick}
  data-active={active ? "true" : undefined}
>
  {#if children}
    {@render children()}
  {/if}
</button>
