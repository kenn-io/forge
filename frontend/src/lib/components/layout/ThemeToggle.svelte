<!--
  The header theme button: kit-ui's light -> dark -> system cycle, drawn like
  the header buttons beside it.
-->
<script lang="ts">
  import { getThemeMode, ThemeToggle } from "@kenn-io/kit-ui";
  import { isEReader, setAppearanceMode } from "../../stores/theme.svelte.js";
  import "./header-button.css";

  // kit-ui only changes the mode, so a click must also leave an e-reader theme.
  // Only a click: a theme picked in another tab reaches this one in two steps,
  // name before mode, and must not be undone in between.
  function leaveEReader(): void {
    if (isEReader()) setAppearanceMode(getThemeMode());
  }
</script>

<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
<span class="header-theme-toggle" onclick={leaveEReader}>
  <ThemeToggle class="header-button" />
</span>

<style>
  .header-theme-toggle {
    display: contents;
  }
</style>
