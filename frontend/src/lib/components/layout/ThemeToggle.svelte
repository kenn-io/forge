<!--
  The header theme button: kit-ui's light -> dark -> system cycle, drawn like
  the header buttons beside it.
-->
<script lang="ts">
  import { getThemeMode, ThemeToggle } from "@kenn-io/kit-ui";
  import { isEReader, setAppearanceMode } from "../../stores/theme.svelte.js";

  // kit-ui only changes the mode, and e-reader themes hold it at light, so any
  // other mode means the button was pressed and the e-reader theme must go.
  $effect(() => {
    const mode = getThemeMode();
    if (isEReader() && mode !== "light") setAppearanceMode(mode);
  });
</script>

<span class="header-theme-toggle">
  <ThemeToggle />
</span>

<style>
  .header-theme-toggle {
    display: contents;
  }

  .header-theme-toggle :global(button) {
    box-sizing: border-box;
    width: auto;
    min-width: 34px;
    height: auto;
    min-height: 28px;
    padding: 5px 10px;
    border: 1px solid var(--border-default);
    border-radius: var(--radius-sm);
    background: var(--bg-surface);
    color: var(--text-secondary);
    box-shadow: none;
    line-height: 0;
  }

  .header-theme-toggle :global(button:hover) {
    background: var(--bg-surface-hover);
    color: var(--text-primary);
    border-color: var(--border-muted);
  }
</style>
