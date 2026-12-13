<script lang="ts">
  import { SelectDropdown, Toggle, getHighContrast, setHighContrast } from "@kenn-io/kit-ui";
  import {
    getAppearanceMode,
    isColorEReader,
    isEReader,
    setAppearanceMode,
    type AppearanceMode,
  } from "../../stores/theme.svelte.js";
</script>

<div class="appearance-settings">
  <div class="setting-row">
    <span class="setting-label">Color theme</span>
    <SelectDropdown
      title="Color theme"
      value={getAppearanceMode()}
      options={[
        { value: "system", label: "System" },
        { value: "light", label: "Light" },
        { value: "dark", label: "Dark" },
        { value: "e-reader", label: "E-reader" },
        { value: "e-reader-color", label: "Color e-reader" },
      ]}
      onchange={(value) => setAppearanceMode(value as AppearanceMode)}
    />
  </div>
  {#if isColorEReader()}
    <p>White pages, black text, and strong borders, with color kept for status, diffs, code, and terminals.</p>
  {:else if isEReader()}
    <p>White pages, black text, and strong borders for e-ink displays.</p>
  {:else}
    <div class="setting-row">
      <span class="setting-label">High contrast</span>
      <Toggle ariaLabel="High contrast" checked={getHighContrast()} onchange={setHighContrast} />
    </div>
  {/if}
</div>

<style>
  .appearance-settings {
    display: grid;
    gap: 0.75rem;
  }
  .setting-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-5);
    min-height: 44px;
  }
  .setting-label {
    flex-shrink: 0;
    color: var(--text-primary);
    font-size: var(--font-size-md);
  }
  .setting-row > :global(.kit-select-dropdown) {
    width: 240px;
  }
  p {
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
  }
</style>
