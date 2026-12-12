<script lang="ts">
  import { Button, FolderBrowser, TextInput } from "@kenn-io/kit-ui";
  import { SelectDropdown } from "@kenn-io/kit-ui";
  import { Effect, Option } from "effect";
  import { showFlash } from "../../stores/flash.svelte.js";
  import {
    docsMutationOwner,
    DocsMutationStateUncertainError,
    DocsWorkflow,
    makeDocsOwner,
  } from "../../stores/docs-workflow.js";
  import Modal from "../shared/Modal.svelte";
  import { DocsRequestError, executeDocsRequest, type DocsAPI } from "../../api/docs/api";
  import type { BrowseEntry, Folder } from "../../api/docs/types";
  import type { AppExecution } from "../../app/runtime.js";
  import { getAppRuntime } from "../../app/runtime-context.js";

  // Add-folder dialog with a built-in folder browser. "Use this folder"
  // fills the `path` text field — users can also type the path manually if
  // they know it. Name and id default to the folder basename on the
  // server when omitted, so the optional fields stay collapsed by default.

  interface Props {
    open: boolean;
    api: DocsAPI;
    onClose: () => void;
    onAdded: (folder: Folder) => void;
    presentationSurfaceID: string;
    presentationSessionID: string;
    // Optional initial path. When set, the browser opens at that
    // directory; used by tests and for "edit path" reuse later.
    initialPath?: string;
    daemonRoster?: readonly string[];
    daemonRosterLoaded?: boolean;
  }

  let {
    open,
    api,
    onClose,
    onAdded,
    presentationSurfaceID,
    presentationSessionID,
    initialPath = "",
    daemonRoster = [],
    daemonRosterLoaded = true,
  }: Props = $props();
  const runtime = getAppRuntime();
  const browseOwner = makeDocsOwner("docs-add-folder-browse");

  // Form state. path holds the absolute folder the user wants to add;
  // browsePath tracks the folder the browser shows (which may differ from
  // path until the user picks it with "Use this folder").
  let path = $state("");
  let name = $state("");
  let id = $state("");
  let daemon = $state("");
  let showAdvanced = $state(false);
  let daemonOptions = $derived([
    { value: "", label: "No daemon" },
    ...daemonRoster.map((daemonID) => ({ value: daemonID, label: daemonID })),
  ]);

  let browsePath = $state("");
  let entries = $state<BrowseEntry[]>([]);
  let parent = $state<string>("");
  let browseText = $state("");
  let showHidden = $state(false);
  let loadingBrowse = $state(false);
  let browseError = $state<string | null>(null);
  // The folder the last listing asked for, which Retry asks for again.
  let browseTarget = "";
  // Counts the person's edits to the browser's path field, so a finishing
  // listing doesn't overwrite what they typed meanwhile.
  let browseTextEdits = 0;
  let browseExecution: AppExecution<void, never> | null = null;

  let error = $state<string | null>(null);
  let saving = $state(false);

  // Open / re-open seeds the browser once. Closing resets local state
  // so the next open starts fresh.
  $effect(() => {
    if (open) {
      path = initialPath;
      name = "";
      id = "";
      daemon = "";
      showAdvanced = false;
      error = null;
      saving = false;
      loadBrowse(initialPath);
    } else {
      browsePath = "";
      entries = [];
      parent = "";
      browseText = "";
      browseError = null;
    }
    return () => {
      browseExecution = null;
      runtime.runCommand(
        Effect.gen(function* () {
          const workflow = yield* DocsWorkflow;
          yield* workflow.stop(browseOwner);
        }),
        { operation: "stop folder browse", safeContext: { owner: browseOwner }, onFailure: () => {} },
      );
    };
  });

  function loadBrowse(target: string): void {
    browseTarget = target;
    loadingBrowse = true;
    browseError = null;
    const editsAtRequest = browseTextEdits;
    const requestedAPI = api;
    let execution: AppExecution<void, never> | undefined;
    const isCurrent = () => execution !== undefined && browseExecution === execution;
    execution = runtime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* DocsWorkflow;
        return yield* workflow.read(
          browseOwner,
          { lane: "directory", resource: JSON.stringify(["directory", target || null]) },
          executeDocsRequest("browse Docs folders", (signal) =>
            requestedAPI.browseDirectories(target || undefined, signal),
          ),
        );
      }).pipe(
        Effect.matchEffect({
          onFailure: (failure) => Effect.sync(() => {
            if (!isCurrent()) return;
            // The rows and path of the folder before this request no longer
            // describe what the person asked for, so they can't be listed or
            // picked while the error shows.
            browsePath = "";
            parent = "";
            entries = [];
            browseError = describeError(failure, "Could not list folder");
          }),
          onSuccess: (result) => Effect.sync(() => {
            if (!isCurrent()) return;
            browsePath = result.path;
            parent = result.parent;
            entries = result.entries;
            if (browseTextEdits === editsAtRequest) browseText = result.path;
          }),
        }),
        Effect.ensuring(Effect.sync(() => {
          if (!isCurrent()) return;
          browseExecution = null;
          loadingBrowse = false;
        })),
      ),
      { operation: "browse Docs folders", safeContext: { owner: browseOwner }, onFailure: () => {} },
    );
    browseExecution = execution;
  }

  // The listing and the path field agree. While a person's typed path hasn't
  // been listed yet, or a listing is loading, "Use this folder" would pick a
  // folder other than the one the field names.
  let browseShowsText = $derived(!loadingBrowse && browsePath !== "" && browseText === browsePath);

  function useCurrentFolder() {
    path = browsePath;
  }

  function submit(): void {
    if (saving) return;
    if (!daemonRosterLoaded) return;
    const trimmed = path.trim();
    if (!trimmed) {
      error = "Pick a folder or enter a path.";
      return;
    }
    error = null;
    saving = true;
        const selectedDaemon = daemon.trim();
    const input = {
      path: trimmed,
      ...(name.trim() ? { name: name.trim() } : {}),
      ...(id.trim() ? { id: id.trim() } : {}),
          ...(daemonRoster.includes(selectedDaemon) ? { daemon: selectedDaemon } : {}),
    };
    const requestedAPI = api;
    runtime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* DocsWorkflow;
        return yield* workflow.mutate(
          presentationSurfaceID,
          presentationSessionID,
          Effect.gen(function* () {
            const before = yield* workflow.read(
              docsMutationOwner,
              { lane: "folders", resource: JSON.stringify(["folders"]) },
              executeDocsRequest("list Docs folders before add", (signal) => requestedAPI.listFolders(signal)),
            );
            const wasConfigured = before.some((folder) =>
              input.id === undefined ? folder.path === input.path : folder.id === input.id,
            );
            return yield* workflow.reconcileMutation(
              {
                resource: JSON.stringify(["folders"]),
                intent: JSON.stringify(["add-folder", input.path, input.name ?? null, input.id ?? null, input.daemon ?? null]),
                recoveryEvidence: wasConfigured ? "present" : "absent",
              },
              "add Docs folder",
              executeDocsRequest("add Docs folder", (signal) => requestedAPI.addFolder(input, signal)),
              workflow.read(
                docsMutationOwner,
                { lane: "folders", resource: JSON.stringify(["folders"]) },
                executeDocsRequest("list Docs folders after add", (signal) => requestedAPI.listFolders(signal)),
              ),
              (folders, recoveryEvidence) => {
                if (recoveryEvidence === "present") return Option.none();
                const recovered = folders.find((folder) =>
                  input.id === undefined ? folder.path === input.path : folder.id === input.id,
                );
                return recovered === undefined ? Option.none() : Option.some(recovered);
              },
            );
          }),
        );
      }).pipe(
        Effect.match({
          onFailure: (failure) => ({ failed: failure }),
          onSuccess: (outcome) => ({ succeeded: outcome.result }),
        }),
        Effect.flatMap((result) =>
          Effect.gen(function* () {
            const workflow = yield* DocsWorkflow;
            yield* workflow.present(
              presentationSurfaceID,
              presentationSessionID,
              Effect.sync(() => {
                saving = false;
                if ("failed" in result) {
                  const message = describeError(result.failed, "Could not add folder");
                  if (
                    result.failed instanceof DocsRequestError &&
                    (result.failed.code === "already_exists" || result.failed.code === "duplicate_folder_id")
                  ) {
                    error = message;
                    return;
                  }
                  showFlash(message, { tone: "danger" });
                  return;
                }
                onAdded(result.succeeded);
                onClose();
              }),
            );
          }),
        ),
      ),
      { operation: "add Docs folder", safeContext: {}, onFailure: () => {} },
    );
  }

  function describeError(err: unknown, fallback: string): string {
    if (err instanceof DocsMutationStateUncertainError) {
      return `${fallback}. Saved state could not be confirmed. Reload Docs before retrying.`;
    }
    if (err instanceof DocsRequestError) return err.message || fallback;
    if (err instanceof Error) return err.message || fallback;
    return fallback;
  }
</script>

<Modal {open} title="Add folder" width={520} {onClose}>
  <form
    class="modal-form"
    onsubmit={(event) => {
      event.preventDefault();
      submit();
    }}
  >
    <label class="modal-field">
      <span>Folder path</span>
      <TextInput
        bind:value={path}
        block
        placeholder="~/Notes"
        disabled={saving}
      />
    </label>

    {#if !daemonRosterLoaded}
      <p class="modal-hint" role="status">Loading Kata daemons…</p>
    {:else if daemonRoster.length > 0}
      <label class="modal-field">
        <span>Daemon</span>
        <SelectDropdown
          title="Daemon"
          value={daemon}
          options={daemonOptions}
          onchange={(value) => { daemon = value; }}
          disabled={saving}
        />
      </label>
    {/if}

    <div class="docs-folder-picker">
      <FolderBrowser
        path={loadingBrowse ? "" : browsePath}
        parent={loadingBrowse ? "" : parent}
        folders={loadingBrowse ? [] : entries}
        class={browseError ? "picker-failed" : ""}
        pathLabel="Folder to browse"
        emptyLabel={loadingBrowse ? "Loading…" : browseError ? "" : "No subfolders here."}
        bind:text={
          () => browseText,
          (value) => {
            browseText = value;
            browseTextEdits++;
          }
        }
        bind:showHidden
        onnavigate={(target) => loadBrowse(target || browseTarget)}
      />
      {#if browseError}
        <p class="picker-error">
          {browseError}
          <Button size="sm" onclick={() => loadBrowse(browseTarget)}>Retry</Button>
        </p>
      {/if}
      <Button
        class="picker-use"
        size="sm"
        onclick={useCurrentFolder}
        disabled={!browseShowsText}
      >
        Use this folder
      </Button>
    </div>

    <Button
      class="advanced-toggle"
      size="sm"
      surface="soft"
      onclick={() => (showAdvanced = !showAdvanced)}
      ariaExpanded={showAdvanced}
    >
      {showAdvanced ? "Hide" : "Show"} advanced options
    </Button>

    {#if showAdvanced}
      <label class="modal-field">
        <span>Display name (optional)</span>
        <TextInput
          bind:value={name}
          block
          placeholder="(defaults to folder name)"
          disabled={saving}
        />
      </label>
      <label class="modal-field">
        <span>Folder id (optional)</span>
        <TextInput
          bind:value={id}
          block
          placeholder="(defaults to folder name, lowercased)"
          disabled={saving}
        />
        <small class="modal-hint">
          Used in URLs. Must be unique. Stick to letters, numbers, and dashes.
        </small>
      </label>
    {/if}

    {#if error}
      <p class="modal-error" role="alert">{error}</p>
    {/if}

    <div class="modal-actions">
      <Button onclick={onClose} disabled={saving}>Cancel</Button>
      <Button
        type="submit"
        tone="info"
        surface="solid"
        disabled={saving || !path.trim() || !daemonRosterLoaded}
      >
        {saving ? "Adding…" : "Add folder"}
      </Button>
    </div>
  </form>
</Modal>

<style>
  .modal-form {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }

  .modal-field {
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .modal-field span {
    font-size: var(--font-size-xs);
    font-weight: 600;
    color: var(--text-muted);
    text-transform: var(--label-transform, uppercase);
    letter-spacing: var(--letter-spacing-label, 0.05em);
  }

  .modal-field :global(.kit-select-dropdown) {
    width: 100%;
    min-width: 0;
  }

  .modal-field :global(.kit-select-dropdown__trigger) {
    height: 32px;
    font-size: var(--font-size-sm);
    font-weight: 400;
  }

  .docs-folder-picker {
    display: flex;
    flex-direction: column;
    gap: var(--space-4);
  }

  .picker-error {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-4);
    margin: 0;
    color: var(--accent-red);
    font-size: var(--font-size-sm);
  }

  /* A phone's dialog is as tall as its screen, so a shorter list keeps the
   * actions below it from scrolling out of view. */
  @media (max-width: 640px) {
    .docs-folder-picker :global(.kit-folder-browser__scroll) {
      height: min(320px, 28vh);
    }
  }

  /* A failed listing has no rows to show, so the empty frame goes and the
   * error line sits under the path field. */
  .docs-folder-picker :global(.picker-failed .kit-folder-browser__frame) {
    display: none;
  }

  :global(.picker-use) {
    align-self: flex-start;
  }

  /* Sets the unrelated advanced toggle further from the picker's Use button
   * than the picker's own rows sit from each other. */
  :global(.advanced-toggle) {
    align-self: flex-start;
    margin-top: var(--space-4);
  }

  .modal-hint {
    font-size: var(--font-size-xs);
    color: var(--text-muted);
  }

  .modal-error {
    margin: 0;
    padding: 6px 8px;
    background: color-mix(in srgb, var(--accent-red) 10%, transparent);
    color: var(--accent-red);
    border-radius: var(--radius-sm);
    font-size: var(--font-size-xs);
  }

  .modal-actions {
    display: flex;
    justify-content: flex-end;
    gap: 8px;
    margin-top: 4px;
  }
</style>
