<script lang="ts">
  import { Checkbox, NumberInput, overlayScrollbars, SearchInput, SelectDropdown, type SelectDropdownOption } from "@kenn-io/kit-ui";
  import { Effect } from "effect";
  import Modal from "../shared/Modal.svelte";
  import { onDestroy, untrack } from "svelte";
  import {
    DEFAULT_TERMINAL_SETTINGS,
    type RexStatus,
    type TerminalBackend,
    type TerminalSettings as TerminalSettingsType,
  } from "../../api/types.js";
  import { executeGeneratedApiRequest } from "../../api/generated-api.js";
  import { schemaConstraints } from "../../api/generated/schema-constraints.js";
  import { getStores } from "../../context.js";
  import { showFlash } from "../../stores/flash.svelte.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import type { AppExecution } from "../../app/runtime.js";
  import { settingsErrorMessage } from "../../stores/settings-workflow.js";
  import {
    queryLocalFonts,
    supportsLocalFonts,
    type LocalFontData as FontData,
  } from "../../browser/local-fonts.js";
  import {
    previewTerminalSettings,
    restoreTerminalSettingsPreview,
    saveTerminalSettings,
    terminalSettingsChanges,
  } from "../../stores/terminal-settings-persistence.js";

  interface Props {
    terminal: TerminalSettingsType;
    onUpdate: (terminal: TerminalSettingsType) => void;
    compact?: boolean;
    livePreview?: boolean;
    onSavingChange?: (saving: boolean) => void;
    onFontDialogOpenChange?: (open: boolean) => void;
  }

  const {
    terminal,
    onUpdate,
    compact = false,
    livePreview = false,
    onSavingChange,
    onFontDialogOpenChange,
  }: Props = $props();

  const { settings: settingsStore } = getStores();
  const runtime = getAppRuntime();
  let localFontExecution: AppExecution<void, unknown> | null = null;
  let rexProbeExecution: AppExecution<void, unknown> | null = null;

  const backendOptions: SelectDropdownOption[] = [
    { value: "tmux", label: "tmux" },
    { value: "rex", label: "Rex" },
    { value: "pty_owner", label: "Built-in PTY" },
  ];

  const commonMonospaceFonts = [
    "JetBrains Mono",
    "SF Mono",
    "Iosevka Term",
    "Fira Code",
    "Cascadia Code",
    "Source Code Pro",
    "Menlo",
    "Monaco",
    "Consolas",
    "Courier New",
  ];
  let draftReady = $state(false);
  let saving = $state(false);
  let backendDraft = $state<TerminalBackend>("tmux");
  let rexEndpointDraft = $state("");
  let rexStatus = $state.raw<RexStatus | null>(null);
  let checkingRex = $state(false);
  let fontFamilyDraft = $state("");
  let fontSizeDraft = $state<number | null>(
    DEFAULT_TERMINAL_SETTINGS.font_size,
  );
  let scrollbackDraft = $state<number | null>(
    DEFAULT_TERMINAL_SETTINGS.scrollback,
  );
  let lineHeightDraft = $state<number | null>(
    DEFAULT_TERMINAL_SETTINGS.line_height,
  );
  let letterSpacingDraft = $state<number | null>(
    DEFAULT_TERMINAL_SETTINGS.letter_spacing,
  );
  let cursorBlinkDraft = $state(
    DEFAULT_TERMINAL_SETTINGS.cursor_blink,
  );
  let fontLigaturesDraft = $state(
    DEFAULT_TERMINAL_SETTINGS.font_ligatures,
  );
  let hideTmuxStatusDraft = $state(
    DEFAULT_TERMINAL_SETTINGS.hide_tmux_status,
  );
  let graphicsDraft = $state(
    DEFAULT_TERMINAL_SETTINGS.graphics,
  );
  let tmuxMouseDraft = $state(
    DEFAULT_TERMINAL_SETTINGS.tmux_mouse,
  );
  let retainedSessionsDraft = $state<number | null>(
    DEFAULT_TERMINAL_SETTINGS.retained_sessions,
  );
  let fontDialogOpen = $state(false);
  let fontFilterDraft = $state("");
  let localFonts = $state<FontData[] | null>(null);
  let fontLoadError = $state<string | null>(null);
  let loadingFonts = $state(false);
  let livePreviewBaseline = $state<TerminalSettingsType | null>(null);

  $effect(() => {
    onFontDialogOpenChange?.(fontDialogOpen);
  });

  function normalizeFontFamily(value: string): string {
    return value.trim();
  }

  function quoteFontFamily(family: string): string {
    return `${quoteSingleFontFamily(family)}, monospace`;
  }

  function quoteSingleFontFamily(family: string): string {
    const escaped = family.replaceAll("\\", "\\\\").replaceAll('"', '\\"');
    return `"${escaped}"`;
  }

  function firstFontFamilySeparatorIndex(value: string): number {
    let quote: "'" | "\"" | null = null;
    let escaped = false;
    for (let index = 0; index < value.length; index += 1) {
      const char = value[index];
      if (escaped) {
        escaped = false;
        continue;
      }
      if (char === "\\") {
        escaped = true;
        continue;
      }
      if (quote) {
        if (char === quote) quote = null;
        continue;
      }
      if (char === "'" || char === "\"") {
        quote = char;
        continue;
      }
      if (char === ",") return index;
    }
    return -1;
  }

  function replacePreferredFontFamily(
    currentValue: string,
    family: string,
  ): string {
    const separatorIndex = firstFontFamilySeparatorIndex(currentValue);
    if (separatorIndex === -1) return quoteFontFamily(family);

    const fallbacks = currentValue.slice(separatorIndex + 1).trim();
    if (!fallbacks) return quoteFontFamily(family);
    return `${quoteSingleFontFamily(family)}, ${fallbacks}`;
  }

  function isLikelyMonospaceFont(font: FontData): boolean {
    const name = `${font.family} ${font.fullName} ${font.postscriptName}`;
    return /\b(mono|code|console|terminal|typewriter|courier|menlo|monaco|consolas|iosevka|hack)\b/i
      .test(name);
  }

  function pendingTerminalSettings(): TerminalSettingsType {
    return {
      backend: backendDraft,
      rex_endpoint: normalizedRexEndpointDraft,
      font_family: normalizedFontFamilyDraft,
      font_size: fontSizeDraft ?? DEFAULT_TERMINAL_SETTINGS.font_size,
      scrollback: scrollbackDraft ?? DEFAULT_TERMINAL_SETTINGS.scrollback,
      line_height: lineHeightDraft ?? DEFAULT_TERMINAL_SETTINGS.line_height,
      letter_spacing:
        letterSpacingDraft ?? DEFAULT_TERMINAL_SETTINGS.letter_spacing,
      cursor_blink: cursorBlinkDraft,
      font_ligatures: fontLigaturesDraft,
      hide_tmux_status: hideTmuxStatusDraft,
      graphics: graphicsDraft,
      tmux_mouse: tmuxMouseDraft,
      retained_sessions:
        retainedSessionsDraft ?? DEFAULT_TERMINAL_SETTINGS.retained_sessions,
    };
  }

  const currentTerminal = $derived(terminal);
  // The server leaves out an empty socket, and tmux is the default multiplexer.
  const savedBackend = $derived(currentTerminal.backend ?? "tmux");
  const savedRexEndpoint = $derived(currentTerminal.rex_endpoint ?? "");
  const normalizedRexEndpointDraft = $derived(rexEndpointDraft.trim());
  const normalizedFontFamilyDraft = $derived(
    normalizeFontFamily(fontFamilyDraft),
  );
  const pendingTerminal = $derived.by(pendingTerminalSettings);
  const isDirty = $derived(
    pendingTerminal.backend !== savedBackend ||
      pendingTerminal.rex_endpoint !== savedRexEndpoint ||
      pendingTerminal.font_family !== currentTerminal.font_family ||
      pendingTerminal.font_size !== currentTerminal.font_size ||
      pendingTerminal.scrollback !== currentTerminal.scrollback ||
      pendingTerminal.line_height !== currentTerminal.line_height ||
      pendingTerminal.letter_spacing !== currentTerminal.letter_spacing ||
      pendingTerminal.cursor_blink !== currentTerminal.cursor_blink ||
      pendingTerminal.font_ligatures !== currentTerminal.font_ligatures ||
      pendingTerminal.hide_tmux_status !== currentTerminal.hide_tmux_status ||
      pendingTerminal.graphics !== currentTerminal.graphics ||
      pendingTerminal.tmux_mouse !== currentTerminal.tmux_mouse ||
      pendingTerminal.retained_sessions !== currentTerminal.retained_sessions
  );
  const isDefaultDraft = $derived(
      pendingTerminal.font_family === DEFAULT_TERMINAL_SETTINGS.font_family &&
      pendingTerminal.font_size === DEFAULT_TERMINAL_SETTINGS.font_size &&
      pendingTerminal.scrollback === DEFAULT_TERMINAL_SETTINGS.scrollback &&
      pendingTerminal.line_height === DEFAULT_TERMINAL_SETTINGS.line_height &&
      pendingTerminal.letter_spacing ===
        DEFAULT_TERMINAL_SETTINGS.letter_spacing &&
      pendingTerminal.cursor_blink ===
        DEFAULT_TERMINAL_SETTINGS.cursor_blink &&
      pendingTerminal.font_ligatures ===
        DEFAULT_TERMINAL_SETTINGS.font_ligatures &&
      pendingTerminal.hide_tmux_status ===
        DEFAULT_TERMINAL_SETTINGS.hide_tmux_status &&
      pendingTerminal.graphics === DEFAULT_TERMINAL_SETTINGS.graphics &&
      pendingTerminal.tmux_mouse === DEFAULT_TERMINAL_SETTINGS.tmux_mouse &&
      pendingTerminal.retained_sessions ===
        DEFAULT_TERMINAL_SETTINGS.retained_sessions
  );
  const retentionBounds = schemaConstraints.Terminal.retained_sessions;
  const retentionValid = $derived(
    retainedSessionsDraft !== null &&
      Number.isInteger(retainedSessionsDraft) &&
      retainedSessionsDraft >= retentionBounds.minimum &&
      retainedSessionsDraft <= retentionBounds.maximum,
  );
  const canSave = $derived(!saving && isDirty && retentionValid);
  const normalizedFontFilter = $derived(fontFilterDraft.trim().toLowerCase());
  const filteredCommonMonospaceFonts = $derived(
    normalizedFontFilter === ""
      ? commonMonospaceFonts
      : commonMonospaceFonts.filter((family) => family.toLowerCase().includes(normalizedFontFilter)),
  );
  const localMonospaceFonts = $derived.by(() => {
    if (!localFonts) return [];
    const fonts: FontData[] = [];
    for (const font of localFonts) {
      if (!isLikelyMonospaceFont(font)) continue;
      if (fonts.some((existing) => existing.family === font.family)) continue;
      fonts.push(font);
    }
    return fonts.sort((left, right) =>
      left.family.localeCompare(right.family),
    );
  });
  const filteredLocalMonospaceFonts = $derived(
    normalizedFontFilter === ""
      ? localMonospaceFonts
      : localMonospaceFonts.filter((font) =>
          `${font.family} ${font.fullName} ${font.postscriptName} ${font.style}`
            .toLowerCase()
            .includes(normalizedFontFilter),
        ),
  );
  const supportsLocalFontPicker = $derived(
    supportsLocalFonts(),
  );

  function syncDraftFromTerminal(value: TerminalSettingsType): void {
    backendDraft = value.backend ?? "tmux";
    rexEndpointDraft = value.rex_endpoint ?? "";
    fontFamilyDraft = value.font_family;
    fontSizeDraft = value.font_size;
    scrollbackDraft = value.scrollback;
    lineHeightDraft = value.line_height;
    letterSpacingDraft = value.letter_spacing;
    cursorBlinkDraft = value.cursor_blink;
    fontLigaturesDraft = value.font_ligatures;
    hideTmuxStatusDraft = value.hide_tmux_status;
    graphicsDraft = value.graphics;
    tmuxMouseDraft = value.tmux_mouse;
    retainedSessionsDraft = value.retained_sessions;
  }

  // Asks the server whether Rex can back new workspaces, using the socket in
  // the draft so a new value can be tried before it is saved.
  function checkRexStatus(): void {
    checkingRex = true;
    rexProbeExecution?.interrupt();
    const endpoint = normalizedRexEndpointDraft;
    rexProbeExecution = runtime.runCommand(
      executeGeneratedApiRequest("check Rex status", (client, signal) =>
        client.SettingsService.getTerminalRexStatus(endpoint ? { endpoint } : undefined, { signal }),
      ).pipe(
        Effect.tap((status) =>
          Effect.sync(() => {
            rexStatus = status;
          }),
        ),
        Effect.ensuring(
          Effect.sync(() => {
            checkingRex = false;
          }),
        ),
        Effect.asVoid,
      ),
      {
        operation: "check Rex status",
        safeContext: {},
        onFailure: (failure) => {
          rexStatus = null;
          showFlash(settingsErrorMessage(failure));
        },
      },
    );
  }

  $effect(() => {
    if (draftReady) return;
    syncDraftFromTerminal(terminal);
    if (livePreview) {
      livePreviewBaseline = currentTerminal;
    }
    draftReady = true;
    if (!compact && backendDraft === "rex") untrack(checkRexStatus);
  });

  $effect(() => {
    if (!draftReady) return;
    if (!livePreview) return;
    const baseline = livePreviewBaseline ?? currentTerminal;
    const preview = pendingTerminal;
    untrack(() => {
      previewTerminalSettings(settingsStore, baseline, preview);
    });
  });

  onDestroy(() => {
    localFontExecution?.interrupt();
    rexProbeExecution?.interrupt();
    if (!livePreview) return;
    if (saving) return;
    restoreTerminalSettingsPreview(settingsStore);
  });

  function loadLocalFonts(): void {
    if (!supportsLocalFontPicker) {
      fontLoadError = "Local font access is not available in this browser.";
      return;
    }
    loadingFonts = true;
    fontLoadError = null;
    localFontExecution?.interrupt();
    localFontExecution = runtime.runCommand(
      Effect.tryPromise({
        try: (signal) => {
          signal.throwIfAborted();
          return queryLocalFonts();
        },
        catch: (cause) => cause,
      }).pipe(
        Effect.tap((fonts) => Effect.sync(() => {
          localFonts = fonts;
        })),
        Effect.ensuring(Effect.sync(() => {
          loadingFonts = false;
        })),
        Effect.asVoid,
      ),
      {
        operation: "load local terminal fonts",
        safeContext: {},
        onFailure: (error) => {
          fontLoadError = error instanceof Error ? error.message : String(error);
        },
      },
    );
  }

  function openFontDialog(): void {
    fontFilterDraft = "";
    fontDialogOpen = true;
    if (localFonts === null) {
      loadLocalFonts();
    }
  }

  function selectFontFamily(family: string): void {
    fontFamilyDraft = replacePreferredFontFamily(fontFamilyDraft, family);
    closeFontDialog();
  }

  function closeFontDialog(): void {
    fontFilterDraft = "";
    fontDialogOpen = false;
  }

  function closeFontDialogForEscape(event: KeyboardEvent): void {
    if (!fontDialogOpen || event.key !== "Escape" || event.defaultPrevented) return;
    if (fontFilterDraft !== "" && event.target instanceof HTMLInputElement && event.target.type === "search") return;
    event.preventDefault();
    closeFontDialog();
  }

  function save(): void {
    if (!canSave) return;

    saving = true;
    onSavingChange?.(true);
    const program = saveTerminalSettings({
        baseline: currentTerminal,
        changes: terminalSettingsChanges(currentTerminal, pendingTerminal),
        store: settingsStore,
      }).pipe(
        Effect.tap((updated) =>
          Effect.sync(() => {
            syncDraftFromTerminal(updated);
            if (livePreview) {
              livePreviewBaseline = updated;
            }
            onUpdate(updated);
          }),
        ),
        Effect.ensuring(
          Effect.sync(() => {
            saving = false;
            onSavingChange?.(false);
          }),
        ),
      );
    runtime.runCommand(program, {
      operation: "save terminal settings",
      safeContext: {},
      onFailure: (failure) => {
        syncDraftFromTerminal(currentTerminal);
        showFlash(settingsErrorMessage(failure), { tone: "danger" });
      },
    });
  }

  // Reset restores the appearance defaults. The multiplexer is a choice about
  // the host, and the options popover does not even show it, so it stays.
  function reset(): void {
    syncDraftFromTerminal({
      ...DEFAULT_TERMINAL_SETTINGS,
      backend: backendDraft,
      rex_endpoint: rexEndpointDraft,
    });
  }

</script>

<svelte:window onkeydowncapture={closeFontDialogForEscape} />

<div
  class:compact
  class="terminal-settings"
>
  {#if !compact}
    <div class="backend-section">
      <div class="backend-row">
        <div class="backend-copy">
          <span class="setting-label">Terminal multiplexer</span>
          <span class="field-help">Applies to new workspaces on this Forge machine. Other machines use their own setting.</span>
        </div>
        <SelectDropdown
          class="backend-select"
          title="Terminal multiplexer"
          value={backendDraft}
          options={backendOptions}
          disabled={saving}
          align="end"
          onchange={(value) => {
            backendDraft = value === "rex" || value === "pty_owner" ? value : "tmux";
            if (backendDraft === "rex") checkRexStatus();
          }}
        />
      </div>

      {#if backendDraft === "rex"}
        <div class="rex-status" role="status">
          {#if checkingRex}
            <span class="field-help">Checking Rex…</span>
          {:else if rexStatus?.state === "ready"}
            <span class="rex-ready">Rex {rexStatus.version} ready</span>
          {:else if rexStatus}
            <span class="rex-problem">
              {rexStatus.detail}
              {#if rexStatus.state === "not_installed"}
                <a href="https://www.superlogical.com/rex/docs/installation" target="_blank" rel="noreferrer">Installation guide</a>
              {/if}
            </span>
          {/if}
          <button class="choose-btn" type="button" disabled={checkingRex || saving} onclick={checkRexStatus}>Check again</button>
        </div>
        <label class="font-field" for="terminal-rex-endpoint">
          <span class="setting-label">Rex socket</span>
          <input
            id="terminal-rex-endpoint"
            class="font-input"
            type="text"
            bind:value={rexEndpointDraft}
            placeholder="Found automatically"
            disabled={saving}
            onchange={checkRexStatus}
          />
          <span class="field-help">Leave blank to use this account's Rex server.</span>
        </label>
      {/if}
    </div>
  {/if}

  <label class="font-field" for="terminal-font-family">
    <span class="setting-label">Monospace font family</span>
    <div class="font-row">
      <input
        id="terminal-font-family"
        class="font-input"
        type="text"
        bind:value={fontFamilyDraft}
        placeholder='"MesloLGS NF", "SF Mono", Menlo, Consolas, monospace'
        disabled={saving}
      />
      <button
        class="choose-btn"
        type="button"
        disabled={saving}
        onclick={openFontDialog}
      >
        Choose
      </button>
    </div>
  </label>

  <div class="control-grid">
    <label class="control-field" for="terminal-font-size">
      <span class="setting-label">Font size</span>
      <NumberInput
        id="terminal-font-size"
        block
        min={8}
        max={32}
        step={1}
        bind:value={fontSizeDraft}
        disabled={saving}
      />
    </label>

    <label class="control-field" for="terminal-line-height">
      <span class="setting-label">Line height</span>
      <NumberInput
        id="terminal-line-height"
        block
        min={0.8}
        max={2}
        step={0.05}
        bind:value={lineHeightDraft}
        disabled={saving}
      />
    </label>

    <label class="control-field" for="terminal-scrollback">
      <span class="setting-label">Scrollback</span>
      <NumberInput
        id="terminal-scrollback"
        block
        min={100}
        max={100000}
        step={100}
        bind:value={scrollbackDraft}
        disabled={saving}
      />
    </label>

    <label class="control-field" for="terminal-letter-spacing">
      <span class="setting-label">Letter spacing</span>
      <NumberInput
        id="terminal-letter-spacing"
        block
        min={-2}
        max={8}
        step={1}
        bind:value={letterSpacingDraft}
        disabled={saving}
      />
    </label>

    <label class="control-field" for="terminal-retained-sessions">
      <span class="setting-label">Retained terminal sessions</span>
      <!-- NumberInput would clamp this to the bounds on blur, and Save would
           then store that bound. An out-of-range count stays invalid instead. -->
      <NumberInput
        id="terminal-retained-sessions"
        block
        step={1}
        bind:value={retainedSessionsDraft}
        disabled={saving}
        invalid={!retentionValid}
        {...(retentionValid ? {} : { ariaDescribedby: "terminal-retained-sessions-error" })}
      />
      {#if !retentionValid}
        <span id="terminal-retained-sessions-error" class="field-help" role="alert">
          Enter a whole number from {retentionBounds.minimum} to {retentionBounds.maximum}.
        </span>
      {/if}
      <span class="field-help">
        Keep recently viewed terminal sessions ready for faster workspace
        switching. Each terminal or agent pane counts as one session. Higher
        values use more memory and keep receiving terminal output. Use 0 to disable retention.
      </span>
    </label>

  </div>

  <Checkbox
    class="toggle-field"
    bind:checked={cursorBlinkDraft}
    disabled={saving}
    label="Cursor blink"
  />

  <Checkbox
    class="toggle-field"
    bind:checked={fontLigaturesDraft}
    disabled={saving}
    label="Font ligatures"
  />

  <Checkbox
    class="toggle-field"
    bind:checked={hideTmuxStatusDraft}
    disabled={saving}
    label="Hide tmux status line in new sessions"
  />

  <Checkbox
    class="toggle-field"
    bind:checked={graphicsDraft}
    disabled={saving}
    label="Display SIXEL and iTerm terminal images"
  />

  <Checkbox
    class="toggle-field"
    bind:checked={tmuxMouseDraft}
    disabled={saving}
    label="Enable tmux mouse mode"
  />

  <div class="setting-actions">
    <p class="setting-help">
      Leave the font blank to use the app monospace font, MesloLGS NF.
    </p>
    <div class="button-row">
      <button
        class="save-btn"
        type="button"
        disabled={!canSave}
        onclick={() => void save()}
      >
        {saving ? "Saving..." : "Save"}
      </button>
      <button
        class="reset-btn"
        type="button"
        disabled={saving || isDefaultDraft}
        onclick={reset}
      >
        Reset
      </button>
    </div>
  </div>
</div>

<Modal
  open={fontDialogOpen}
  title="Choose monospace font"
  width={560}
  showClose
  onClose={closeFontDialog}
>
  <div class="font-dialog-content">
      <SearchInput
        bind:value={fontFilterDraft}
        placeholder="Filter fonts..."
        ariaLabel="Filter fonts"
        size="sm"
        block
        autofocus
      />
      <div class="font-section">
        <div class="font-section-title">Common fonts</div>
        {#if filteredCommonMonospaceFonts.length > 0}
          <div class="font-list">
            {#each filteredCommonMonospaceFonts as family (family)}
              <button
                class="font-option"
                type="button"
                style:font-family={quoteFontFamily(family)}
                onclick={() => selectFontFamily(family)}
              >
                <span>{family}</span>
                <code>abc 123</code>
              </button>
            {/each}
          </div>
        {:else}
          <p class="font-state">No common fonts match.</p>
        {/if}
      </div>

      <div class="font-section">
        <div class="font-section-title">Local monospace fonts</div>
        {#if loadingFonts}
          <p class="font-state">Loading local fonts...</p>
        {:else if fontLoadError}
          <p class="font-state error">{fontLoadError}</p>
          {#if supportsLocalFontPicker}
            <button
              class="retry-fonts-btn"
              type="button"
              onclick={loadLocalFonts}
            >
              Try again
            </button>
          {/if}
        {:else if filteredLocalMonospaceFonts.length > 0}
          <div class="font-list local" {@attach overlayScrollbars({ axis: "y" })}>
            {#each filteredLocalMonospaceFonts as font (font.family)}
              <button
                class="font-option"
                type="button"
                style:font-family={quoteFontFamily(font.family)}
                onclick={() => selectFontFamily(font.family)}
              >
                <span>{font.family}</span>
                <code>{font.style || "Regular"}</code>
              </button>
            {/each}
          </div>
        {:else if localFonts?.length === 0}
          <p class="font-state">
            The browser did not share any installed fonts. Allow local font
            access for this site and try again, or type a font family manually.
          </p>
          <button
            class="retry-fonts-btn"
            type="button"
            onclick={loadLocalFonts}
          >
            Try again
          </button>
        {:else if localMonospaceFonts.length === 0}
          <p class="font-state">
            No local monospace fonts were found. You can still type a font
            family manually.
          </p>
        {:else}
          <p class="font-state">No local fonts match.</p>
        {/if}
      </div>
  </div>
</Modal>

<style>
  .terminal-settings {
    display: flex;
    flex-direction: column;
    gap: var(--space-4);
  }

  .terminal-settings.compact {
    width: 340px;
  }

  .font-field,
  .control-field {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .setting-label {
    font-size: var(--font-size-sm);
    color: var(--text-secondary);
    font-weight: 600;
  }

  .field-help {
    color: var(--text-tertiary);
    font-size: var(--font-size-xs);
    line-height: 1.35;
  }

  .font-row {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    gap: 6px;
  }

  .control-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: var(--space-4);
  }

  .font-input {
    width: 100%;
    height: 28px;
    border: 1px solid var(--border-default);
    border-radius: var(--radius-sm);
    background: var(--bg-primary);
    color: var(--text-primary);
    font: inherit;
    font-size: var(--font-size-sm);
    padding: 0 8px;
  }

  .font-input {
    font-family: var(--font-mono);
  }

  :global(.toggle-field .kit-checkbox__label) {
    color: var(--text-secondary);
    font-weight: 600;
  }

  .setting-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
  }

  /* The help paragraph is the only flexible item here: without this the
     buttons shrink below their label width and "Save"/"Reset" wrap
     mid-word inside the narrow compact popover. */
  .button-row {
    display: flex;
    flex: 0 0 auto;
    margin-left: auto;
    align-items: center;
    gap: 8px;
  }

  .setting-help {
    flex: 1 1 180px;
    min-width: 0;
    margin: 0;
    font-size: var(--font-size-xs);
    color: var(--text-muted);
    line-height: 1.4;
  }

  .save-btn,
  .reset-btn,
  .choose-btn,
  .retry-fonts-btn {
    height: 28px;
    padding: 0 10px;
    white-space: nowrap;
    font-size: var(--font-size-sm);
    font-weight: 600;
    border-radius: var(--radius-sm);
    transition: background 0.12s, color 0.12s, opacity 0.12s,
      border-color 0.12s;
  }

  .save-btn {
    color: white;
    background: var(--accent-blue);
  }

  .save-btn:hover:enabled {
    opacity: 0.9;
  }

  .save-btn:disabled,
  .reset-btn:disabled,
  .choose-btn:disabled {
    opacity: var(--opacity-disabled);
    cursor: not-allowed;
  }

  .reset-btn,
  .choose-btn,
  .retry-fonts-btn {
    color: var(--text-secondary);
    border: 1px solid var(--border-muted);
    background: var(--bg-surface);
  }

  .reset-btn:hover:not(:disabled),
  .choose-btn:hover:not(:disabled),
  .retry-fonts-btn:hover {
    background: var(--bg-surface-hover);
    color: var(--text-primary);
  }







  .font-dialog-content {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }

  .backend-section {
    display: flex;
    flex-direction: column;
    gap: var(--space-3);
    padding-bottom: var(--space-4);
    border-bottom: 1px solid var(--border-muted);
  }

  .backend-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-4);
  }

  .backend-copy {
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .backend-section :global(.backend-select) {
    flex: 0 0 auto;
    --kit-select-dropdown-max-width: 140px;
  }

  .rex-status {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-3);
    font-size: var(--font-size-xs);
  }

  .rex-ready {
    color: var(--accent-green);
    font-weight: 600;
  }

  .rex-problem {
    color: var(--accent-amber);
  }

  .rex-problem a {
    margin-left: var(--space-2);
    color: var(--accent-blue);
    text-decoration: underline;
  }

  .font-section {
    min-height: 0;
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .font-section-title {
    color: var(--text-muted);
    font-size: var(--font-size-xs);
    font-weight: 700;
    text-transform: var(--label-transform, uppercase);
    letter-spacing: var(--letter-spacing-label, 0.06em);
  }

  .font-list {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 6px;
    min-height: 0;
  }

  .font-list.local {
    overflow-y: auto;
    max-height: 240px;
    padding-right: 2px;
  }

  .font-option {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    height: 34px;
    padding: 0 10px;
    border: 1px solid var(--border-muted);
    border-radius: var(--radius-sm);
    background: var(--bg-primary);
    color: var(--text-primary);
    text-align: left;
  }

  .font-option:hover,
  .font-option:focus-visible {
    border-color: var(--accent-blue);
    background: color-mix(in srgb, var(--accent-blue) 9%, var(--bg-primary));
    outline: none;
  }

  .font-option span {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-size: var(--font-size-sm);
    font-weight: 600;
  }

  .font-option code {
    flex-shrink: 0;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }

  .font-state {
    margin: 0;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
    line-height: 1.5;
  }

  .font-state.error {
    color: var(--accent-red);
  }

  @media (max-width: 640px) {
    .terminal-settings.compact {
      width: min(340px, calc(100vw - 32px));
    }

    .control-grid,
    .font-list {
      grid-template-columns: 1fr;
    }
  }
</style>
