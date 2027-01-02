<script lang="ts">
  import AddLocalRepositoryLink from "../shared/AddLocalRepositoryLink.svelte";
  import RepoPrivateIcon from "../shared/RepoPrivateIcon.svelte";
  import { Effect } from "effect";
  import { tick } from "svelte";
  import {
    Button,
    Disclosure,
    formatRelativeTime,
    IconButton,
    SearchInput,
    TextInput,
    foldText,
    isComposingKey,
  } from "@kenn-io/kit-ui";
  import { executeGeneratedApiRequest } from "../../api/generated-api.js";
  import { canonicalProvider } from "../../api/provider-routes.js";
  import type { UntrackedRepoOpen } from "../../api/generated/index.js";
  import { getStores } from "../../context.js";
  import type { ConfigRepo } from "../../api/types.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { showFlash } from "../../stores/flash.svelte.js";
  import { createRepoLabelFormatter, type RepoLabelIdentity } from "../../utils/repo-label.js";
  import { SettingsWorkflow, settingsErrorMessage } from "../../stores/settings-workflow.js";
  import XIcon from "@lucide/svelte/icons/x";
  import ProviderIcon from "../provider/ProviderIcon.svelte";
  import RepoConfigMenu from "./RepoConfigMenu.svelte";
  import type { FleetHub } from "../../api/generated/models/fleetHub.js";
  import RepoImportModal from "./RepoImportModal.svelte";
  import RepoPromoteModal from "./RepoPromoteModal.svelte";
  import SettingsOwnerNotice from "./SettingsOwnerNotice.svelte";
  import type { SettingsOwner } from "./settingsOwnership.js";

  const runtime = getAppRuntime();
  const { sync, settings } = getStores();

  interface Props {
    repos: ConfigRepo[];
    onUpdate: (repos: ConfigRepo[]) => void;
    owner?: SettingsOwner;
    hub?: FleetHub | undefined;
  }

  let { repos, onUpdate, owner = "local", hub }: Props = $props();

  let importOpen = $state(false);
  let importTrigger = $state<HTMLButtonElement | null>(null);
  let inputValue = $state("");
  let adding = $state(false);
  let addError = $state<string | null>(null);
  let confirmingRemove = $state<string | null>(null);
  let refreshingByKey = $state<Record<string, boolean>>({});
  let worktreeBaseDrafts = $state<Record<string, string>>({});
  let savingWorktreeBaseByKey = $state<Record<string, boolean>>({});
  let cloneEditorOpen = $state<Record<string, boolean>>({});
  let savingVisibilityByKey = $state<Record<string, boolean>>({});
  let promoteRepo = $state<ConfigRepo | null>(null);
  let suggestions = $state<UntrackedRepoOpen[]>([]);
  let addingSuggestion = $state<string | null>(null);
  let repoFilter = $state("");

  // The server drops every repository the tracked list covers, globs
  // included, so a change to `repos` refetches instead of filtering here.
  $effect(() => {
    void repos;
    const execution = runtime.runCommand(
      executeGeneratedApiRequest("list untracked repository opens", (client, signal) =>
        client.RepositoriesService.listUntrackedRepoOpens({ signal }),
      ).pipe(
        Effect.match({
          onFailure: () => {
            suggestions = [];
          },
          onSuccess: (rows) => {
            suggestions = rows;
          },
        }),
      ),
      { operation: "list untracked repository opens", safeContext: {}, onFailure: () => {} },
    );
    return () => execution.interrupt();
  });

  const showProviderIcons = $derived.by(() => {
    const providers = new Set(repos.map((repo) => repo.provider.trim().toLowerCase()));
    return providers.size > 1;
  });

  // Both lists share one formatter, so a name in either list twice shows its host.
  const repoLabels = $derived(
    createRepoLabelFormatter([...repos.map(trackedIdentity), ...suggestions.map(suggestionIdentity)], {
      showOrgNames: true,
    }),
  );

  function trackedIdentity(repo: ConfigRepo): RepoLabelIdentity {
    return {
      provider: repo.provider,
      platformHost: repo.platform_host,
      owner: repo.owner,
      name: repo.name,
      repoPath: repo.repo_path,
    };
  }

  function suggestionIdentity(repo: UntrackedRepoOpen): RepoLabelIdentity {
    return { provider: repo.provider, platformHost: repo.host, owner: repo.owner, name: repo.name };
  }

  function repoKey(repo: ConfigRepo): string {
    return `${repo.provider}/${repo.platform_host}/${repo.repo_path || `${repo.owner}/${repo.name}`}`.toLowerCase();
  }

  function repoLabel(repo: ConfigRepo): string {
    return repo.repo_path || `${repo.owner}/${repo.name}`;
  }

  function repoDisplayLabel(repo: ConfigRepo): string {
    const label = repoLabels.format(trackedIdentity(repo));
    return repo.is_glob ? `${label} (${repo.matched_repo_count})` : label;
  }

  const filteredRepos = $derived.by(() => {
    const query = foldText(repoFilter.trim());
    if (!query) return repos;
    return repos.filter((repo) =>
      [repoLabel(repo), repo.provider, repo.platform_host].some((field) => foldText(field).includes(query)),
    );
  });

  function suggestionKey(repo: UntrackedRepoOpen): string {
    return `${repo.provider}/${repo.host}/${repo.owner}/${repo.name}`.toLowerCase();
  }

  function handleAddSuggestion(repo: UntrackedRepoOpen): void {
    if (addingSuggestion !== null) return;
    const key = suggestionKey(repo);
    addingSuggestion = key;
    runtime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* SettingsWorkflow;
        return yield* workflow.bulkAddRepos([
          {
            provider: repo.provider,
            host: repo.host,
            owner: repo.owner,
            name: repo.name,
            repo_path: `${repo.owner}/${repo.name}`,
          },
        ]);
      }).pipe(
        Effect.matchEffect({
          onFailure: (failure) => Effect.sync(() => showFlash(settingsErrorMessage(failure), { tone: "danger" })),
          onSuccess: (settings) =>
            Effect.sync(() => {
              suggestions = suggestions.filter((row) => suggestionKey(row) !== key);
              onUpdate(settings.repos);
              sync.refreshSyncStatus();
            }),
        }),
        Effect.ensuring(
          Effect.sync(() => {
            addingSuggestion = null;
          }),
        ),
      ),
      {
        operation: "add suggested repository",
        safeContext: { provider: repo.provider, host: repo.host },
        onFailure: () => {},
      },
    );
  }

  function worktreeBaseValue(repo: ConfigRepo, key: string): string {
    return worktreeBaseDrafts[key] ?? repo.worktree_base_path ?? "";
  }

  function parseDirectRepoInput(raw: string): { provider: string; host?: string; owner: string; name: string } | null {
    const parts = raw.split("/");
    if (parts.length < 3 || parts.some((part) => !part)) return null;
    const provider = parts[0]!;
    if (canonicalProvider(provider) === "gitlab") {
      return {
        provider,
        owner: parts.slice(1, -1).join("/"),
        name: parts[parts.length - 1]!,
      };
    }
    if (parts.length === 3) {
      return { provider, owner: parts[1]!, name: parts[2]! };
    }
    const candidateHost = parts[1]!;
    if (
      parts.length === 4 &&
      (candidateHost.includes(".") || candidateHost.includes(":") || candidateHost.toLowerCase() === "localhost")
    ) {
      return { provider, host: candidateHost, owner: parts[2]!, name: parts[3]! };
    }
    return null;
  }

  function handleAdd(): void {
    const trimmed = inputValue.trim();
    if (!trimmed) return;
    const parsed = parseDirectRepoInput(trimmed);
    if (!parsed) {
      addError = 'Format: provider/owner/name (or use "Add repositories…" for custom hosts)';
      return;
    }
    const { provider, host, owner, name } = parsed;
    adding = true;
    addError = null;
    runtime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* SettingsWorkflow;
        return yield* workflow.addRepo(owner, name, host ? { provider, host } : { provider });
      }).pipe(
        Effect.matchEffect({
          onFailure: (failure) => Effect.sync(() => showFlash(settingsErrorMessage(failure), { tone: "danger" })),
          onSuccess: (settings) =>
            Effect.sync(() => {
              inputValue = "";
              onUpdate(settings.repos);
              sync.refreshSyncStatus();
            }),
        }),
        Effect.ensuring(
          Effect.sync(() => {
            adding = false;
          }),
        ),
      ),
      {
        operation: "add configured repository",
        safeContext: { provider, ...(host ? { host } : {}) },
        onFailure: () => {},
      },
    );
  }

  function handleRemove(repo: ConfigRepo): void {
    runtime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* SettingsWorkflow;
        return yield* workflow.removeRepo(repo.owner, repo.name, {
          provider: repo.provider,
          host: repo.platform_host,
        });
      }).pipe(
        Effect.matchEffect({
          onFailure: (failure) => Effect.sync(() => showFlash(settingsErrorMessage(failure), { tone: "danger" })),
          onSuccess: () =>
            Effect.sync(() => {
              confirmingRemove = null;
              const removedKey = repoKey(repo);
              onUpdate(repos.filter((candidate) => repoKey(candidate) !== removedKey));
              sync.refreshSyncStatus();
            }),
        }),
      ),
      {
        operation: "remove configured repository",
        safeContext: { provider: repo.provider, host: repo.platform_host, repoPath: repoLabel(repo) },
        onFailure: () => {},
      },
    );
  }

  function handleRefresh(repo: ConfigRepo): void {
    const key = repoKey(repo);
    refreshingByKey = { ...refreshingByKey, [key]: true };
    runtime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* SettingsWorkflow;
        return yield* workflow.refreshRepo(repo.owner, repo.name, {
          provider: repo.provider,
          host: repo.platform_host,
        });
      }).pipe(
        Effect.matchEffect({
          onFailure: (failure) => Effect.sync(() => showFlash(settingsErrorMessage(failure), { tone: "danger" })),
          onSuccess: (settings) =>
            Effect.sync(() => {
              onUpdate(settings.repos);
              sync.refreshSyncStatus();
            }),
        }),
        Effect.ensuring(
          Effect.sync(() => {
            refreshingByKey = { ...refreshingByKey, [key]: false };
          }),
        ),
      ),
      {
        operation: "refresh configured repository",
        safeContext: { provider: repo.provider, host: repo.platform_host, repoPath: repoLabel(repo) },
        onFailure: () => {},
      },
    );
  }

  function handleWorktreeBaseSave(repo: ConfigRepo): void {
    if (repo.is_glob) return;
    const key = repoKey(repo);
    savingWorktreeBaseByKey = { ...savingWorktreeBaseByKey, [key]: true };
    const worktreeBasePath = worktreeBaseValue(repo, key).trim();
    runtime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* SettingsWorkflow;
        return yield* workflow.updateRepoWorktreeBasePath(
          repo.owner,
          repo.name,
          { provider: repo.provider, host: repo.platform_host },
          worktreeBasePath,
        );
      }).pipe(
        Effect.matchEffect({
          onFailure: (failure) => Effect.sync(() => showFlash(settingsErrorMessage(failure), { tone: "danger" })),
          onSuccess: (settings) =>
            Effect.sync(() => {
              const nextDrafts = { ...worktreeBaseDrafts };
              delete nextDrafts[key];
              worktreeBaseDrafts = nextDrafts;
              onUpdate(settings.repos);
            }),
        }),
        Effect.ensuring(
          Effect.sync(() => {
            savingWorktreeBaseByKey = { ...savingWorktreeBaseByKey, [key]: false };
          }),
        ),
      ),
      {
        operation: "save repository worktree base",
        safeContext: { provider: repo.provider, host: repo.platform_host, repoPath: repoLabel(repo) },
        onFailure: () => {},
      },
    );
  }

  function handleToggleVisibility(repo: ConfigRepo): void {
    if (repo.is_glob) return;
    const key = repoKey(repo);
    const hidden = !repo.hidden_from_ui;
    savingVisibilityByKey = { ...savingVisibilityByKey, [key]: true };
    runtime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* SettingsWorkflow;
        return yield* workflow.updateRepoUIVisibility(
          repo.owner,
          repo.name,
          { provider: repo.provider, host: repo.platform_host },
          hidden,
        );
      }).pipe(
        Effect.matchEffect({
          onFailure: (failure) => Effect.sync(() => showFlash(settingsErrorMessage(failure), { tone: "danger" })),
          onSuccess: (settings) =>
            Effect.sync(() => {
              onUpdate(settings.repos);
            }),
        }),
        Effect.ensuring(
          Effect.sync(() => {
            savingVisibilityByKey = { ...savingVisibilityByKey, [key]: false };
          }),
        ),
      ),
      {
        operation: "save repository UI visibility",
        safeContext: { provider: repo.provider, host: repo.platform_host, repoPath: repoLabel(repo) },
        onFailure: () => {},
      },
    );
  }

  function handleInputKeydown(e: KeyboardEvent): void {
    if (e.key === "Enter" && !isComposingKey(e)) {
      e.preventDefault();
      handleAdd();
    }
  }

  function closeImportModal(): void {
    importOpen = false;
    runtime.runCommand(Effect.promise(() => tick()).pipe(Effect.andThen(Effect.sync(() => importTrigger?.focus()))), {
      operation: "restore repository import focus",
      safeContext: {},
      onFailure: () => {},
    });
  }
</script>

<SettingsOwnerNotice {owner} subject="Repository sync inventory" />

<div class="repo-import-entry">
  <div class="repo-import-actions">
    <Button
      tone="info"
      surface="solid"
      onclick={(event) => {
        if (event.currentTarget instanceof HTMLButtonElement) importTrigger = event.currentTarget;
        importOpen = true;
      }}
    >
      Add repositories…
    </Button>
    <AddLocalRepositoryLink />
  </div>
  <p>Preview a glob, filter results, and add selected repositories as exact entries.</p>
</div>

<RepoImportModal
  open={importOpen}
  {hub}
  onClose={closeImportModal}
  onImported={(settings) => {
    onUpdate(settings.repos);
    sync.refreshSyncStatus();
  }}
/>

<RepoPromoteModal
  open={Boolean(promoteRepo)}
  repo={promoteRepo}
  onClose={() => {
    promoteRepo = null;
  }}
  onPromoted={(settings) => {
    onUpdate(settings.repos);
    sync.refreshSyncStatus();
  }}
/>

{#if suggestions.length > 0}
  <div class="repo-suggestions">
    <p>Suggested from links you opened</p>
    {#each suggestions as suggestion (suggestionKey(suggestion))}
      {@const key = suggestionKey(suggestion)}
      {@const label = repoLabels.format(suggestionIdentity(suggestion))}
      <div class="repo-row">
        <div class="repo-line">
          <div class="repo-main">
            <span class="repo-name">
              {#if showProviderIcons}
                <ProviderIcon provider={suggestion.provider} size={16} class="repo-provider-icon" />
              {/if}{label}
            </span>
            <span class="suggestion-meta">
              Opened {suggestion.count === 1 ? "once" : `${suggestion.count} times`} · last
              {formatRelativeTime(suggestion.last_opened_at)}
            </span>
          </div>
          <div class="repo-actions">
            <Button
              size="sm"
              tone="info"
              surface="soft"
              ariaLabel={`Add ${label}`}
              disabled={addingSuggestion !== null}
              onclick={() => handleAddSuggestion(suggestion)}
            >
              {addingSuggestion === key ? "Adding…" : "Add"}
            </Button>
          </div>
        </div>
      </div>
    {/each}
  </div>
{/if}

{#if repos.length > 0}
  <div class="repo-filter">
    <SearchInput
      bind:value={repoFilter}
      size="sm"
      block
      placeholder="Filter tracked repositories"
      ariaLabel="Filter tracked repositories"
    />
  </div>
{/if}

<div class="repo-list">
  {#each filteredRepos as repo (repoKey(repo))}
    {@const key = repoKey(repo)}
    <div class="repo-row">
      <div class="repo-line">
        <div class="repo-main">
          <span class="repo-name">
            {#if showProviderIcons}
              <ProviderIcon provider={repo.provider} size={16} class="repo-provider-icon" />
            {/if}{repoDisplayLabel(repo)}<RepoPrivateIcon isPrivate={repo.private} />
          </span>
        </div>
        {#if confirmingRemove === key}
          <span class="confirm-prompt">
            Remove?
            <Button size="sm" tone="danger" surface="outline" onclick={() => handleRemove(repo)}>Yes</Button>
            <Button
              size="sm"
              onclick={() => {
                confirmingRemove = null;
              }}
            >
              No
            </Button>
          </span>
        {:else}
          <div class="repo-actions">
            {#if repo.is_glob}
              <Button
                size="sm"
                onclick={() => {
                  promoteRepo = repo;
                }}
                ariaLabel={`Promote glob repository ${repoLabels.format(trackedIdentity(repo))}`}
              >
                Promote
              </Button>
              <Button
                size="sm"
                tone="info"
                surface="soft"
                onclick={() => handleRefresh(repo)}
                disabled={Boolean(refreshingByKey[key])}
              >
                {refreshingByKey[key] ? "Refreshing..." : "Refresh"}
              </Button>
            {:else}
              <RepoConfigMenu
                repoLabel={repoDisplayLabel(repo)}
                hidden={repo.hidden_from_ui}
                visibilityPending={Boolean(savingVisibilityByKey[key])}
                onEditLocalClone={
                  !settings?.workspacesDisabled
                    ? () => {
                        cloneEditorOpen = { ...cloneEditorOpen, [key]: !cloneEditorOpen[key] };
                      }
                    : undefined
                }
                onToggleVisibility={() => handleToggleVisibility(repo)}
              />
            {/if}
            <IconButton
              size="sm"
              tone="danger"
              ariaLabel={`Remove ${repoDisplayLabel(repo)}`}
              title={`Remove ${key}`}
              onclick={() => {
                confirmingRemove = key;
              }}
            >
              <XIcon size={14} aria-hidden="true" />
            </IconButton>
          </div>
        {/if}
      </div>
      {#if !repo.is_glob && cloneEditorOpen[key]}
        <div class="worktree-base-body">
          <div class="worktree-base-control">
            <TextInput
              id={`worktree-base-${key}`}
              class="worktree-base-input"
              block
              placeholder="~/path/to/existing/clone"
              ariaLabel={`Local clone path for ${repoDisplayLabel(repo)}`}
              value={worktreeBaseValue(repo, key)}
              disabled={Boolean(savingWorktreeBaseByKey[key])}
              oninput={(value) => {
                worktreeBaseDrafts = {
                  ...worktreeBaseDrafts,
                  [key]: value,
                };
              }}
              onkeydown={(event) => {
                if (event.key === "Enter" && !isComposingKey(event)) {
                  event.preventDefault();
                  handleWorktreeBaseSave(repo);
                }
              }}
            />
            <Button
              size="sm"
              tone="info"
              surface="outline"
              ariaLabel={`Save local clone path for ${repoDisplayLabel(repo)}`}
              onclick={() => handleWorktreeBaseSave(repo)}
              disabled={
                Boolean(savingWorktreeBaseByKey[key]) ||
                worktreeBaseValue(repo, key).trim() === (repo.worktree_base_path ?? "")
              }
            >
              {savingWorktreeBaseByKey[key] ? "Saving..." : "Save"}
            </Button>
          </div>
          <p class="worktree-base-hint">
            Workspaces are created as worktrees of this clone instead of starting from a fresh clone.
          </p>
        </div>
      {/if}
    </div>
  {:else}
    {#if repos.length > 0}
      <p class="repo-filter-empty">No tracked repositories match "{repoFilter.trim()}".</p>
    {/if}
  {/each}
</div>

<div class="advanced-add">
  <Disclosure variant="plain" title="Advanced: add provider-scoped repo or tracking glob directly">
    <div class="advanced-body">
      <div class="add-form">
        <TextInput
          class="add-input"
          block
          placeholder="provider/owner/name"
          bind:value={inputValue}
          onkeydown={handleInputKeydown}
          disabled={adding}
        />
        <Button tone="info" surface="solid" onclick={handleAdd} disabled={adding || !inputValue.trim()}>
          {adding ? "Adding..." : "Add"}
        </Button>
      </div>

      {#if addError}
        <div class="error-msg">{addError}</div>
      {/if}
    </div>
  </Disclosure>
</div>

<style>
  .repo-import-entry {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 4px;
    padding-bottom: 12px;
    border-bottom: 1px solid var(--border-muted);
  }
  .repo-import-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: 4px 8px;
  }
  .repo-import-entry p {
    margin: 0;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }
  .repo-suggestions {
    display: flex;
    flex-direction: column;
    padding-bottom: 12px;
    border-bottom: 1px solid var(--border-muted);
  }
  .repo-suggestions > p {
    margin: 8px 0 0;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }
  .suggestion-meta {
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }
  .advanced-add {
    padding-top: 8px;
  }
  .advanced-body {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .repo-filter {
    padding-top: 12px;
  }
  .repo-filter-empty {
    margin: 0;
    padding: 8px 0;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }
  .repo-list {
    display: flex;
    flex-direction: column;
  }
  .repo-row {
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding: 8px 0;
    border-bottom: 1px solid var(--border-muted);
  }
  .repo-row:last-child {
    border-bottom: none;
  }
  .repo-line {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
  }
  .repo-main {
    display: flex;
    flex-direction: column;
    gap: 4px;
    min-width: 0;
    flex: 1;
  }
  .repo-name {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: var(--font-size-md);
    color: var(--text-primary);
    font-weight: 500;
  }
  :global(.repo-provider-icon) {
    color: var(--text-secondary);
  }
  .worktree-base-body {
    display: flex;
    flex-direction: column;
    gap: 4px;
  }
  .worktree-base-control {
    display: flex;
    gap: 8px;
  }
  :global(.worktree-base-input) {
    flex: 1;
    min-width: 0;
    font-family: var(--font-mono);
  }
  .worktree-base-hint {
    margin: 0;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }
  .repo-actions {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-shrink: 0;
  }
  .confirm-prompt {
    font-size: var(--font-size-sm);
    color: var(--text-secondary);
    display: flex;
    align-items: center;
    gap: 6px;
  }
  .add-form {
    display: flex;
    gap: 8px;
  }
  :global(.add-input) {
    flex: 1;
    min-width: 0;
  }
  .error-msg {
    font-size: var(--font-size-sm);
    color: var(--accent-red);
    padding: 4px 0;
  }
</style>
