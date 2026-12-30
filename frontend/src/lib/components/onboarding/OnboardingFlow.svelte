<script lang="ts">
  import RepoPrivateIcon from "../shared/RepoPrivateIcon.svelte";
  import { Effect } from "effect";
  import { onDestroy, onMount, tick, untrack } from "svelte";
  import {
    Button,
    Checkbox,
    overlayScrollbars,
    PageHeader,
    SearchInput,
    Spinner,
    StatusDot,
    formatRelativeTime,
    foldText,
  } from "@kenn-io/kit-ui";
  import CircleCheckIcon from "@lucide/svelte/icons/circle-check";
  import CircleDashedIcon from "@lucide/svelte/icons/circle-dashed";
  import GitPullRequestIcon from "@lucide/svelte/icons/git-pull-request";
  import RefreshCwIcon from "@lucide/svelte/icons/refresh-cw";
  import TerminalIcon from "@lucide/svelte/icons/terminal";

  import {
    listUserRepositories,
    projectIntakeFailureMessage,
    type DiscoveredUserRepository,
  } from "../../api/project-intake.ts";
  import type { PullRequest } from "../../api/types.js";
  import type { FleetHub } from "../../api/generated/models/fleetHub.js";
  import { createPullRequestWorkspace } from "../../api/onboarding.ts";
  import type { AppExecution, AppServices } from "../../app/runtime.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { buildProviderPullRequestRoute } from "../../routes.js";
  import { navigate } from "../../stores/router.svelte.ts";
  import { readErrorMessage } from "../../stores/sync.svelte.js";
  import { githubAccount, refreshToolingStatus, resolveToolingStatus } from "../../stores/tooling-status.svelte.ts";
  import { recordWorkspaceCreated } from "../../stores/workspace-create-pending.svelte.js";
  import { createDefaultWorkspaceTarget } from "../../stores/workspace-target.svelte.js";
  import { SettingsWorkflow, settingsErrorMessage } from "../../stores/settings-workflow.js";
  import type { StoreInstances } from "../../types.js";
  import ProviderReadinessStep from "./ProviderReadinessStep.svelte";
  import LocalRepositoriesStep from "./LocalRepositoriesStep.svelte";
  import { LocalRepositories, normalizeRepositoryPath } from "../../onboarding/local-repositories.svelte.js";
  import RepoImportModal from "../settings/RepoImportModal.svelte";

  type Phase = "repos" | "sync" | "pulls" | "workspace";
  type StepId = "auth" | Phase;

  interface Props {
    stores: StoreInstances;
    iconSrc: string;
    onStart: () => void;
    onDismiss: () => void;
    onComplete: () => void;
  }

  const setupSteps: Array<{ id: StepId; label: string }> = [
    { id: "auth", label: "Repositories" },
    { id: "repos", label: "Choose repos" },
    { id: "sync", label: "First sync" },
    { id: "pulls", label: "Open a PR" },
    { id: "workspace", label: "Start workspace" },
  ];

  let { stores, iconSrc, onStart, onDismiss, onComplete }: Props = $props();
  const runtime = getAppRuntime();
  const workspacesEnabled = $derived(!stores.settings.workspacesDisabled);
  const steps = $derived(workspacesEnabled ? setupSteps : setupSteps.filter((step) => step.id !== "workspace"));
  let phase = $state<Phase>(untrack(() => stores.settings.hasConfiguredRepos()) ? "sync" : "repos");
  let hadConfiguredRepos = untrack(() => stores.settings.hasConfiguredRepos());
  let headingEl = $state<HTMLHeadingElement>();
  const local = new LocalRepositories();
  const localCount = $derived(
    local.rows.filter((row) => row.checked).length +
      (normalizeRepositoryPath(local.draft) &&
      !local.rows.some((row) => row.path === normalizeRepositoryPath(local.draft) && row.checked)
        ? 1
        : 0),
  );
  let localExecution: AppExecution<void, never> | undefined;

  let repositories = $state.raw<DiscoveredUserRepository[]>([]);
  let repositoryFilter = $state("");
  let selectedRepositories = $state<string[]>([]);
  let repositoriesLoading = $state(false);
  let repositoryError = $state<string | null>(null);
  let providerConfirmed = $state(false);
  let importOpen = $state(false);
  let localRecovery = $state(false);
  let importProvider = $state("github");
  let importHost = $state("github.com");
  let hub = $state.raw<FleetHub | undefined>();
  let hubResolved = $state(false);
  let hubExecution: AppExecution<void, never> | undefined;
  let toolingRetrying = $state(false);
  let toolingRetryError = $state<string | null>(null);
  let repoLoadStarted = false;
  let repositoryExecution: AppExecution<void, never> | undefined;
  let configureExecution: AppExecution<void, never> | undefined;
  let phaseExecution: AppExecution<void, never> | undefined;
  let syncExecution: AppExecution<void, never> | undefined;
  let pullsExecution: AppExecution<void, never> | undefined;
  let unsubscribeSync: (() => void) | undefined;
  let lastPullSync = "";
  let workspaceExecution: AppExecution<void, never> | undefined;
  let componentDestroyed = false;

  let configureBusy = $state(false);
  let configureError = $state<string | null>(null);
  let syncStartIssued = $state(false);
  let syncFinishing = $state(false);
  let syncError = $state<string | null>(null);

  let availablePulls = $state.raw<PullRequest[]>([]);
  let selectedPull = $state<PullRequest | null>(null);
  let pullsLoading = $state(false);
  let pullsError = $state<string | null>(null);
  let workspaceBusy = $state(false);
  let workspaceError = $state<string | null>(null);
  const workspaceTarget = createDefaultWorkspaceTarget(
    runtime,
    (subscriber) => stores.events.subscribeWorkspaceEvents(subscriber),
    () =>
      selectedPull && !selectedPull.workspace?.id
        ? (stores.settings.getWorkspaceSettings().default_execution_target ?? "")
        : "",
    () => ({ provider: selectedPull?.repo.provider ?? "", platformHost: selectedPull?.repo.platform_host }),
  );

  const tooling = $derived(resolveToolingStatus(runtime));
  const gh = $derived(tooling?.gh);
  const hasConfiguredRepos = $derived(stores.settings.hasConfiguredRepos());
  const github = $derived(githubAccount(tooling));
  const ghReady = $derived(hasConfiguredRepos || github.ready);
  const githubLabel = $derived.by(() => {
    const host = gh?.host || "github.com";
    if (tooling?.github_token?.source) return `${host} · token`;
    return github.user ? `${host} · @${github.user}` : host;
  });
  const activeStep = $derived<StepId>(!localRecovery && (hasConfiguredRepos || providerConfirmed) ? phase : "auth");
  const syncState = $derived(stores.sync.getSyncState());
  const visibleRepositories = $derived.by(() => {
    const query = foldText(repositoryFilter.trim());
    if (!query) return repositories;
    return repositories.filter((repository) => foldText(repository.name_with_owner).includes(query));
  });
  const selectedRepositoryRows = $derived(
    repositories.filter((repository) => selectedRepositories.includes(repository.name_with_owner)),
  );

  function commitLocal(next: () => void): void {
    if (local.busy) return;
    runtime.runCommand(
      local.commit().pipe(
        Effect.tap((ok) =>
          Effect.sync(() => {
            if (ok && !componentDestroyed) next();
          }),
        ),
        Effect.asVoid,
      ),
      { operation: "register onboarding repositories", safeContext: {}, onFailure: () => {} },
    );
  }

  function errorMessage(error: unknown): string {
    return error instanceof Error ? error.message : String(error);
  }

  function selectedCountLabel(): string {
    return `${selectedRepositories.length} ${selectedRepositories.length === 1 ? "repository" : "repositories"}`;
  }

  function stepState(id: StepId): "done" | "active" | "next" {
    const order = steps.map((step) => step.id);
    const stepIndex = order.indexOf(id);
    const activeIndex = order.indexOf(activeStep);
    return stepIndex < activeIndex ? "done" : stepIndex === activeIndex ? "active" : "next";
  }

  function moveToProgram(next: Phase): Effect.Effect<void> {
    return Effect.sync(() => {
      phase = next;
    }).pipe(Effect.andThen(Effect.promise(() => tick())), Effect.andThen(Effect.sync(() => headingEl?.focus())));
  }

  function moveTo(next: Phase): void {
    pullsExecution?.interrupt();
    phaseExecution?.interrupt();
    phaseExecution = runtime.runCommand(moveToProgram(next), {
      operation: "move onboarding phase",
      safeContext: { phase: next },
      onFailure: () => {},
    });
  }

  function loadRepositories(verifyTooling = false): void {
    if (repositoriesLoading) return;
    repositoryExecution?.interrupt();
    repoLoadStarted = true;
    repositoriesLoading = true;
    repositoryError = null;
    const requestedHost = gh?.host || "github.com";
    let execution: AppExecution<void, never> | undefined;
    const isCurrent = () => !componentDestroyed && execution !== undefined && repositoryExecution === execution;
    execution = runtime.runCommand(
      listUserRepositories({
        provider: "github",
        platformHost: requestedHost,
      }).pipe(
        Effect.matchEffect({
          onFailure: (failure) =>
            Effect.sync(() => {
              if (!isCurrent()) return;
              repositoryError = projectIntakeFailureMessage(failure);
              if (verifyTooling) toolingRetryError = repositoryError;
            }),
          onSuccess: (result) =>
            Effect.sync(() => {
              if (!isCurrent()) return;
              repositories = result;
              const available = new Set(result.map((repository) => repository.name_with_owner));
              selectedRepositories = selectedRepositories.filter((name) => available.has(name));
              if (verifyTooling) {
                commitLocal(() => {
                  providerConfirmed = true;
                  runtime.runMicrotask(() => headingEl?.focus(), {
                    operation: "focus onboarding repository step",
                    safeContext: {},
                  });
                });
              }
            }),
        }),
        Effect.ensuring(
          Effect.sync(() => {
            if (!isCurrent()) return;
            repositoryExecution = undefined;
            repositoriesLoading = false;
            if (verifyTooling) toolingRetrying = false;
          }),
        ),
      ),
      {
        operation: "load onboarding repositories",
        safeContext: { provider: "github", platformHost: requestedHost },
        onFailure: () => {},
      },
    );
    repositoryExecution = execution;
  }

  function retryRepositoryLoad(): void {
    repoLoadStarted = false;
    loadRepositories();
  }

  function toggleRepository(name: string, checked: boolean): void {
    selectedRepositories = checked
      ? [...selectedRepositories, name]
      : selectedRepositories.filter((candidate) => candidate !== name);
  }

  function splitRepositoryPath(repoPath: string): {
    owner: string;
    name: string;
  } {
    const parts = repoPath.split("/").filter(Boolean);
    return {
      owner: parts.slice(0, -1).join("/"),
      name: parts.at(-1) ?? "",
    };
  }

  function configureRepositories(): void {
    if (configureBusy || selectedRepositoryRows.length === 0) return;
    configureBusy = true;
    configureError = null;
    const requestedRepos = selectedRepositoryRows.map((repository) => {
      const identity = splitRepositoryPath(repository.name_with_owner);
      return {
        provider: repository.provider,
        host: repository.platform_host,
        owner: identity.owner,
        name: identity.name,
        repo_path: repository.name_with_owner,
      };
    });
    configureExecution?.interrupt();
    configureExecution = runtime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* SettingsWorkflow;
        const settings = yield* workflow.bulkAddRepos(requestedRepos);
        yield* Effect.sync(() => stores.settings.setConfiguredRepos(settings.repos));
        if (componentDestroyed) return;
        yield* moveToProgram("sync");
        yield* startSyncProgram();
      }).pipe(
        Effect.catch((failure) =>
          Effect.sync(() => {
            if (!componentDestroyed) configureError = settingsErrorMessage(failure);
          }),
        ),
        Effect.ensuring(
          Effect.sync(() => {
            if (!componentDestroyed) configureBusy = false;
          }),
        ),
      ),
      {
        operation: "configure onboarding repositories",
        safeContext: { repositoryCount: requestedRepos.length },
        onFailure: () => {},
      },
    );
  }

  function startSyncProgram(): Effect.Effect<void, never, AppServices> {
    return Effect.gen(function* () {
      if (syncStartIssued) return;
      yield* Effect.sync(() => {
        syncStartIssued = true;
        syncError = null;
      });
      let triggerFailed = false;
      yield* stores.sync.triggerOnboardingSyncEffect().pipe(
        Effect.catch((failure) =>
          Effect.sync(() => {
            triggerFailed = true;
            syncError =
              failure.operation === "wait for sync"
                ? readErrorMessage(failure, "failed to sync")
                : stores.sync.getSyncState()?.last_error ||
                  errorMessage(failure) ||
                  readErrorMessage(failure, "failed to trigger sync");
          }),
        ),
      );
      if (triggerFailed) return;
      yield* finishSyncProgram();
    });
  }

  function startSync(): void {
    syncExecution?.interrupt();
    syncExecution = runtime.runCommand(startSyncProgram(), {
      operation: "start onboarding sync",
      safeContext: {},
      onFailure: () => {},
    });
  }

  function retrySync(): void {
    syncStartIssued = false;
    syncError = null;
    startSync();
  }

  function loadAvailablePullsProgram(quiet = false): Effect.Effect<void, never, AppServices> {
    return Effect.sync(() => {
      if (!quiet) {
        pullsLoading = true;
        pullsError = null;
      }
    }).pipe(
      Effect.andThen(stores.pulls.loadPullsEffect()),
      Effect.matchEffect({
        onFailure: (failure) =>
          Effect.sync(() => {
            if (quiet) return;
            pullsError = stores.pulls.getError() ?? readErrorMessage(failure, "failed to load pull requests");
            availablePulls = [];
            selectedPull = null;
          }),
        onSuccess: () =>
          Effect.sync(() => {
            const loadError = stores.pulls.getError();
            if (loadError) {
              if (quiet) return;
              pullsError = loadError;
              availablePulls = [];
              selectedPull = null;
              return;
            }
            pullsError = null;
            availablePulls = stores.pulls
              .getPulls()
              .filter((pull) => pull.State === "open")
              .slice(0, 8);
            selectedPull = availablePulls.find((pull) => pull.ID === selectedPull?.ID) ?? availablePulls[0] ?? null;
          }),
      }),
      Effect.ensuring(
        Effect.sync(() => {
          if (!quiet && !componentDestroyed) pullsLoading = false;
        }),
      ),
    );
  }

  function finishSyncProgram(): Effect.Effect<void, never, AppServices> {
    if (syncFinishing) return Effect.void;
    let syncAtLoad = "";
    return Effect.sync(() => {
      syncFinishing = true;
      syncAtLoad = stores.sync.getSyncState()?.last_run_at ?? "";
    }).pipe(
      Effect.andThen(loadAvailablePullsProgram()),
      Effect.andThen(
        Effect.sync(() => {
          syncFinishing = false;
          lastPullSync = syncAtLoad;
        }),
      ),
      Effect.andThen(moveToProgram("pulls")),
      Effect.onInterrupt(() =>
        Effect.sync(() => {
          syncFinishing = false;
        }),
      ),
    );
  }

  function retryPullLoad(): void {
    pullsExecution?.interrupt();
    pullsExecution = runtime.runCommand(loadAvailablePullsProgram(), {
      operation: "retry onboarding pull request load",
      safeContext: {},
      onFailure: () => {},
    });
  }

  function reloadPulls(): void {
    pullsExecution?.interrupt();
    pullsExecution = runtime.runCommand(loadAvailablePullsProgram(true), {
      operation: "refresh onboarding pull requests",
      safeContext: {},
      onFailure: () => {},
    });
  }

  function selectPull(pull: PullRequest): void {
    selectedPull = pull;
    workspaceError = null;
  }

  function pullRoute(pull: PullRequest): string {
    return buildProviderPullRequestRoute({
      provider: pull.repo.provider,
      platformHost: pull.repo.platform_host,
      repoPath: pull.repo.repo_path,
      number: pull.Number,
    });
  }

  function doThisLater(): void {
    // Remember completion, but keep setup closed this session even without a repository.
    onComplete();
    onDismiss();
  }

  function openPullView(pull: PullRequest): void {
    onDismiss();
    navigate(pullRoute(pull));
  }

  function finishWithoutPull(): void {
    onDismiss();
    navigate("/pulls");
  }

  function configureAnotherProvider(): void {
    navigate("/settings?section=settings-repositories");
  }

  function continueWithGitHub(): void {
    phaseExecution?.interrupt();
    phaseExecution = runtime.runCommand(
      Effect.sync(() => {
        providerConfirmed = true;
      }).pipe(Effect.andThen(Effect.promise(() => tick())), Effect.andThen(Effect.sync(() => headingEl?.focus()))),
      {
        operation: "continue onboarding with GitHub",
        safeContext: {},
        onFailure: () => {},
      },
    );
  }

  function openSelectedPullView(): void {
    if (selectedPull) openPullView(selectedPull);
  }

  function startWorkspace(): void {
    const pull = selectedPull;
    if (!pull || workspaceBusy || workspaceTarget.reason) return;
    const hostKey = workspaceTarget.hostKey;
    workspaceBusy = true;
    workspaceError = null;
    const identity = {
      provider: pull.repo.provider,
      platformHost: pull.repo.platform_host,
      owner: pull.repo.owner,
      name: pull.repo.name,
      repoPath: pull.repo.repo_path,
      number: pull.Number,
      itemType: "pull",
    };
    workspaceExecution?.interrupt();
    workspaceExecution = runtime.runCommand(
      (pull.workspace?.id
        ? Effect.succeed({ id: pull.workspace.id, status: pull.workspace.status })
        : createPullRequestWorkspace(pull, hostKey)
      ).pipe(
        Effect.tap((workspace) =>
          Effect.sync(() => {
            if (!hostKey) recordWorkspaceCreated(identity, workspace);
            if (componentDestroyed) return;
            onComplete();
            navigate(
              hostKey
                ? `/terminal/fleet/${encodeURIComponent(hostKey)}/${encodeURIComponent(workspace.id)}`
                : `/terminal/${encodeURIComponent(workspace.id)}`,
            );
          }),
        ),
        Effect.catch((failure) =>
          Effect.sync(() => {
            if (!componentDestroyed) workspaceError = errorMessage(failure);
          }),
        ),
        Effect.ensuring(
          Effect.sync(() => {
            if (!componentDestroyed) workspaceBusy = false;
          }),
        ),
        Effect.asVoid,
      ),
      {
        operation: "create onboarding workspace",
        safeContext: {
          provider: pull.repo.provider,
          platformHost: pull.repo.platform_host,
          owner: pull.repo.owner,
          name: pull.repo.name,
          number: pull.Number,
        },
        onFailure: () => {},
      },
    );
  }

  function retryTooling(): void {
    if (toolingRetrying) return;
    toolingRetrying = true;
    toolingRetryError = null;
    runtime.runCommand(
      refreshToolingStatus.pipe(
        Effect.andThen(Effect.promise(() => tick())),
        Effect.andThen(Effect.sync(() => loadRepositories(true))),
      ),
      {
        operation: "refresh onboarding tooling",
        safeContext: {},
        onFailure: () => {
          if (componentDestroyed) return;
          toolingRetrying = false;
          toolingRetryError = "Couldn't check GitHub status. Try again.";
        },
      },
    );
  }

  function ciLabel(pull: PullRequest): string {
    const status = pull.CIStatus.trim().toLowerCase();
    if (status === "success" || status === "passed") return "CI passed";
    if (status === "failure" || status === "failed" || status === "error") {
      return "CI failed";
    }
    if (pull.ReviewDecision) return pull.ReviewDecision.replaceAll("_", " ");
    return "Open";
  }

  $effect(() => {
    if (phase !== "repos" || !providerConfirmed || !ghReady || repoLoadStarted) return;
    loadRepositories();
  });

  $effect(() => {
    const configured = hasConfiguredRepos;
    if (localRecovery) return;
    const becameConfigured = configured && !hadConfiguredRepos;
    hadConfiguredRepos = configured;
    if (!becameConfigured || phase !== "repos") return;
    phaseExecution?.interrupt();
    phaseExecution = runtime.runCommand(moveToProgram("sync").pipe(Effect.andThen(startSyncProgram())), {
      operation: "continue onboarding after repository configuration",
      safeContext: {},
      onFailure: () => {},
    });
  });

  onMount(() => {
    onStart();
    if (workspacesEnabled)
      localExecution = runtime.runCommand(local.scan(), {
        operation: "scan local repositories",
        safeContext: {},
        onFailure: () => {},
      });
    hubExecution = runtime.runCommand(
      Effect.gen(function* () {
        const local = yield* (yield* SettingsWorkflow).readLocal;
        yield* Effect.sync(() => {
          hub = local.fleet.role === "spoke" ? local.fleet.hub : undefined;
        });
      }).pipe(
        Effect.catch(() => Effect.void),
        Effect.ensuring(
          Effect.sync(() => {
            hubResolved = true;
          }),
        ),
      ),
      { operation: "read onboarding fleet hub", safeContext: {}, onFailure: () => {} },
    );
    unsubscribeSync = stores.sync.subscribeSyncComplete(() => {
      if (phase !== "pulls") return;
      lastPullSync = stores.sync.getSyncState()?.last_run_at ?? "";
      reloadPulls();
    });
    if (phase === "sync") startSync();
  });

  $effect(() => {
    const lastRun = syncState?.last_run_at ?? "";
    if (phase === "pulls" && lastRun && Date.parse(lastRun) > (Date.parse(lastPullSync) || 0)) {
      lastPullSync = lastRun;
      untrack(reloadPulls);
    }
  });

  onDestroy(() => {
    componentDestroyed = true;
    localExecution?.interrupt();
    unsubscribeSync?.();
    hubExecution?.interrupt();
    repositoryExecution?.interrupt();
    configureExecution?.interrupt();
    phaseExecution?.interrupt();
    syncExecution?.interrupt();
    pullsExecution?.interrupt();
  });
</script>

<section class="onboarding" aria-label="Kenn Forge first-run setup">
  <header class="onboarding-bar">
    <div class="wordmark">
      <img src={iconSrc} alt="" aria-hidden="true" />
      <span>kenn-forge</span>
    </div>
    <button type="button" class="quiet-action" disabled={local.busy} onclick={doThisLater}>I’ll do this later</button>
  </header>

  <div class="onboarding-layout">
    <aside class="progress" aria-label="Setup progress">
      <p class="progress-label">SETUP</p>
      <ol>
        {#each steps as step, index (step.id)}
          {@const state = stepState(step.id)}
          <li
            class:active={state === "active"}
            class:done={state === "done"}
            aria-label={`${step.label}: ${state === "done" ? "complete" : state === "active" ? "current" : "upcoming"}`}
            aria-current={state === "active" ? "step" : undefined}
          >
            <span class="step-icon" aria-hidden="true">
              {#if state === "done"}
                <CircleCheckIcon size={16} />
              {:else if state === "active"}
                <CircleDashedIcon size={16} />
              {:else}
                <span>{index + 1}</span>
              {/if}
            </span>
            <span>{step.label}</span>
          </li>
        {/each}
      </ol>

      <!-- Without a ready forge the current step already asks for a provider, so the sidebar adds nothing. -->
      {#if hasConfiguredRepos || ghReady || tooling === undefined}
        <div class="identity" class:identity-ready={ghReady}>
          {#if hasConfiguredRepos}
            <CircleCheckIcon size={16} aria-hidden="true" />
            <div><strong>Code forge configured</strong><span>Repositories ready</span></div>
          {:else if tooling === undefined}
            <Spinner size={14} label="Checking code forge tooling" />
            <div><strong>Checking code forge</strong><span>Local tooling</span></div>
          {:else}
            <CircleCheckIcon size={16} aria-hidden="true" />
            <div>
              <strong>Code forge available</strong>
              <span>{githubLabel}</span>
            </div>
          {/if}
        </div>
      {/if}
    </aside>

    <main class="onboarding-main" {@attach overlayScrollbars({ axis: "both" })}>
      {#if activeStep === "auth"}
        <div class="step-heading">
          <PageHeader
            title="Which repositories do you work on?"
            description={
              workspacesEnabled
                ? "Start with the ones on this computer. Connect a code host later to see pull requests."
                : "Connect a code host to see pull requests."
            }
            focusable
            bind:titleElement={headingEl}
          >
            {#snippet before()}<p class="step-number">STEP 1 OF {steps.length}</p>{/snippet}
          </PageHeader>
        </div>
        {#if workspacesEnabled}<LocalRepositoriesStep {local} />{/if}
        <ProviderReadinessStep
          {tooling}
          busy={workspacesEnabled && (local.busy || local.loading || localRecovery)}
          retrying={toolingRetrying}
          retryError={toolingRetryError}
          onCheckAgain={() => void retryTooling()}
          onChooseRepositories={(provider, host) => {
            importProvider = provider;
            importHost = host;
            importOpen = true;
          }}
          onContinueGitHub={() => commitLocal(continueWithGitHub)}
          {hub}
          {hubResolved}
        >
          {#if workspacesEnabled}
            <div class="step-actions step-actions--in-step">
              <Button
                tone="info"
                surface="solid"
                disabled={local.busy || local.loading || (!localRecovery && localCount === 0)}
                onclick={() =>
                  commitLocal(() => {
                    if (localRecovery) localRecovery = false;
                    else {
                      onComplete();
                      navigate("/workspaces");
                    }
                  })
                }
                label={
                  localRecovery
                    ? "Continue"
                    : localCount === 0
                      ? "Choose a repository"
                      : `Continue with ${localCount} ${localCount === 1 ? "repository" : "repositories"}`
                }
              >
                {#if local.busy}<Spinner size={13} />{/if}
              </Button>
            </div>
          {/if}
        </ProviderReadinessStep>
      {:else if phase === "repos"}
        <div class="step-heading">
          <PageHeader title="Choose the repositories you maintain" focusable bind:titleElement={headingEl}>
            {#snippet before()}<p class="step-number">STEP 2 OF {steps.length}</p>{/snippet}
            {#snippet description()}
              Kenn Forge found these through GitHub. Start small; you can add more later.
            {/snippet}
          </PageHeader>
        </div>

        <label class="repo-search">
          <span>Filter repositories</span>
          <SearchInput
            bind:value={repositoryFilter}
            block
            autofocus
            ariaLabel="Filter repositories"
            placeholder="owner or repository"
          />
        </label>

        <div
          class="repo-list"
          aria-label="GitHub repositories"
          aria-busy={repositoriesLoading}
          {@attach overlayScrollbars({ axis: "y" })}
        >
          {#if repositoriesLoading}
            <div class="center-state" role="status"><Spinner size={16} /> Loading repositories</div>
          {:else if repositoryError}
            <div class="center-state center-state--error" role="alert">
              <span>{repositoryError}</span>
              <Button size="sm" onclick={retryRepositoryLoad}>Retry</Button>
            </div>
          {:else}
            {#each visibleRepositories as repository (repository.name_with_owner)}
              {@const selected = selectedRepositories.includes(repository.name_with_owner)}
              <Checkbox
                class={selected ? "repo-row selected" : "repo-row"}
                checked={selected}
                onchange={(checked) => toggleRepository(repository.name_with_owner, checked)}
              >
                <span class="repo-copy">
                  <strong>{repository.name_with_owner}<RepoPrivateIcon isPrivate={repository.private} /></strong>
                  <span>
                    {repository.default_branch ? `Default branch: ${repository.default_branch}` : "GitHub repository"}
                  </span>
                </span>
              </Checkbox>
            {/each}
            {#if visibleRepositories.length === 0}
              <p class="no-results">
                {repositories.length === 0
                  ? "No repositories are available to this GitHub account."
                  : `No repositories match “${repositoryFilter}”.`}
              </p>
            {/if}
          {/if}
        </div>

        {#if configureError}
          <p class="inline-error" role="alert">{configureError}</p>
        {/if}
        <div class="step-actions">
          <span>{selectedCountLabel()} selected</span>
          <div class="repo-actions">
            <Button onclick={configureAnotherProvider}>Configure repositories in Settings</Button>
            <Button
              tone="info"
              surface="solid"
              disabled={selectedRepositories.length === 0 || configureBusy}
              onclick={() => void configureRepositories()}
              label={`Configure ${selectedCountLabel()}`}
            >
              {#if configureBusy}<Spinner size={13} />{/if}
            </Button>
          </div>
        </div>
      {:else if phase === "sync"}
        <div class="step-heading compact-heading">
          <PageHeader
            title="First sync is underway"
            description="Open pull requests arrive first. History and activity continue filling in afterward."
            focusable
            bind:titleElement={headingEl}
          >
            {#snippet before()}<p class="step-number">STEP 3 OF {steps.length}</p>{/snippet}
          </PageHeader>
        </div>

        <div class="sync-board" aria-live="polite">
          <div class="sync-summary">
            <span class="sync-glyph"><RefreshCwIcon size={18} /></span>
            <div>
              <strong>{syncState?.running ? "Syncing configured repositories" : "Preparing first sync"}</strong>
              <span>{syncState?.progress || "Pull requests, issues, CI, and activity"}</span>
            </div>
            <StatusDot
              animated
              status={syncError ? "stale" : syncState?.running ? "working" : "idle"}
              label={syncError ? "Sync failed" : syncState?.running ? "Syncing" : "Starting"}
              size={7}
            />
          </div>
          <div class="progress-track" aria-hidden="true"><span class:complete={!syncState?.running}></span></div>
          <div class="sync-detail">
            <span>Current repository</span>
            <strong>{syncState?.current_repo || "Waiting for sync worker"}</strong>
          </div>
        </div>

        {#if syncError}
          <div class="recovery" role="alert">
            <div><strong>Sync needs attention</strong><span>{syncError}</span></div>
            <Button size="sm" onclick={retrySync}>Retry sync</Button>
          </div>
        {:else}
          <p class="sync-note">This step advances as soon as the first sync completes.</p>
        {/if}
      {:else if phase === "pulls"}
        <div class="step-heading compact-heading">
          <PageHeader
            title="Open a pull request"
            description={
              workspacesEnabled
                ? "Choose one synced item to continue into its isolated workspace."
                : "Choose a pull request to open."
            }
            focusable
            bind:titleElement={headingEl}
          >
            {#snippet before()}<p class="step-number">STEP 4 OF {steps.length}</p>{/snippet}
          </PageHeader>
        </div>

        <div class="pulls-shell" aria-busy={pullsLoading}>
          <div class="pulls-title-row"><span>Open pull requests</span><span>{availablePulls.length}</span></div>
          {#if pullsLoading}
            <div class="center-state" role="status"><Spinner size={16} /> Loading pull requests</div>
          {:else if pullsError}
            <div class="center-state center-state--error" role="alert">
              <span>{pullsError}</span>
              <Button size="sm" onclick={() => void retryPullLoad()}>Retry</Button>
            </div>
          {:else}
            {#each availablePulls as pull (pull.ID)}
              <button
                class="pull-row"
                class:selected-pull={selectedPull?.ID === pull.ID}
                type="button"
                aria-pressed={selectedPull?.ID === pull.ID}
                onclick={() => selectPull(pull)}
              >
                <GitPullRequestIcon size={16} aria-hidden="true" />
                <span>
                  <strong>{pull.Title}</strong>
                  <small>{pull.repo.repo_path} #{pull.Number} · updated {formatRelativeTime(pull.UpdatedAt)}</small>
                </span>
                <span class:ci-ok={ciLabel(pull) === "CI passed"}>{ciLabel(pull)}</span>
              </button>
            {/each}
            {#if availablePulls.length === 0}
              <div class="center-state empty-pulls">
                <GitPullRequestIcon size={20} aria-hidden="true" />
                <strong>No open pull requests yet</strong>
              </div>
            {/if}
          {/if}
        </div>

        <div class="step-actions step-actions--end">
          {#if selectedPull && !workspacesEnabled}
            {@const pull = selectedPull}
            <Button
              tone="info"
              surface="solid"
              onclick={() => {
                onComplete();
                openPullView(pull);
              }}
            >
              Open PR #{pull.Number}
            </Button>
          {:else if selectedPull}
            <Button tone="info" surface="solid" onclick={() => void moveTo("workspace")}>
              Continue with PR #{selectedPull.Number}
            </Button>
          {:else if !pullsLoading && !pullsError}
            <Button tone="info" surface="solid" onclick={finishWithoutPull}>Open pull request view</Button>
          {/if}
        </div>
      {:else}
        <div class="step-heading compact-heading">
          <PageHeader
            title="Start your first workspace"
            description="Kenn Forge creates an isolated worktree and keeps its terminal beside the pull request."
            focusable
            bind:titleElement={headingEl}
          >
            {#snippet before()}<p class="step-number">STEP 5 OF {steps.length}</p>{/snippet}
          </PageHeader>
        </div>

        {#if selectedPull}
          <div class="workspace-preview">
            <div class="workspace-header">
              <div class="terminal-mark"><TerminalIcon size={18} /></div>
              <div>
                <strong>{selectedPull.repo.repo_path} · PR #{selectedPull.Number}</strong>
                <span>{selectedPull.HeadBranch}</span>
              </div>
              <span class="ready-label">
                {selectedPull.workspace?.status?.toUpperCase() || "TO CREATE"}
              </span>
            </div>
            <div class="workspace-context">
              <span>Pull request</span>
              <strong>{selectedPull.Title}</strong>
              <span>Workspace branch</span>
              <code>{selectedPull.HeadBranch}</code>
            </div>
            {#if workspaceError}
              <p class="inline-error workspace-error" role="alert">{workspaceError}</p>
            {:else if workspaceTarget.reason}
              <p class="inline-error workspace-error" role="alert">{workspaceTarget.reason}</p>
            {/if}
            <div class="launch-actions">
              <Button
                tone="info"
                surface="solid"
                disabled={workspaceBusy || !!workspaceTarget.reason}
                onclick={() => void startWorkspace()}
                label={selectedPull.workspace?.id ? "Open workspace" : "Create workspace"}
              >
                {#if workspaceBusy}<Spinner size={13} />{:else}<TerminalIcon size={14} aria-hidden="true" />{/if}
              </Button>
              <Button onclick={openSelectedPullView}>Open PR first</Button>
            </div>
          </div>
        {/if}
      {/if}
    </main>
  </div>
</section>

<RepoImportModal
  open={importOpen}
  initialProvider={importProvider}
  initialHost={importHost}
  {hub}
  onClose={() => {
    importOpen = false;
  }}
  onImported={(settings) => {
    runtime.runCommand(
      local.commit().pipe(
        Effect.tap((ok) =>
          Effect.sync(() => {
            if (!ok) localRecovery = true;
            stores.settings.setConfiguredRepos(settings.repos);
            stores.sync.refreshSyncStatus();
          }),
        ),
        Effect.asVoid,
      ),
      { operation: "register onboarding repositories", safeContext: {}, onFailure: () => {} },
    );
  }}
/>

<style>
  .onboarding {
    min-height: 100dvh;
    display: grid;
    grid-template-rows: 48px minmax(0, 1fr);
    color: var(--text-primary);
    background: var(--bg-primary);
  }

  .onboarding-bar {
    padding: 0 var(--space-6);
    display: flex;
    align-items: center;
    justify-content: space-between;
    border-bottom: 1px solid var(--border-muted);
    background: var(--bg-surface);
  }

  .wordmark {
    display: inline-flex;
    align-items: center;
    gap: var(--space-3);
    font-size: var(--font-size-md);
    font-weight: 650;
  }

  .wordmark img {
    width: 22px;
    height: 22px;
  }

  .quiet-action {
    padding: var(--space-2);
    border: 0;
    background: none;
    color: var(--text-muted);
    cursor: pointer;
    font: inherit;
    font-size: var(--font-size-sm);
  }

  .quiet-action:hover {
    color: var(--text-primary);
  }

  .quiet-action:focus-visible,
  .pull-row:focus-visible {
    outline: var(--focus-ring);
    outline-offset: 2px;
  }

  .onboarding-layout {
    min-height: 0;
    display: grid;
    grid-template-columns: 220px minmax(0, 1fr);
  }

  .progress {
    min-height: 0;
    display: flex;
    flex-direction: column;
    padding: var(--space-7) var(--space-6);
    border-right: 1px solid var(--border-muted);
    background: var(--bg-inset);
  }

  .progress-label,
  .step-number {
    margin: 0;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
    font-weight: 700;
    letter-spacing: 0.09em;
  }

  .progress ol {
    display: grid;
    gap: var(--space-5);
    margin: var(--space-6) 0 0;
    padding: 0;
    list-style: none;
  }

  .progress li {
    display: flex;
    align-items: center;
    gap: var(--space-4);
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }

  .progress li.active {
    color: var(--text-primary);
    font-weight: 650;
  }

  .progress li.done {
    color: var(--text-secondary);
  }

  .step-icon {
    width: 18px;
    height: 18px;
    display: grid;
    flex: 0 0 auto;
    place-items: center;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }

  .done .step-icon,
  .identity-ready {
    color: var(--accent-green);
  }

  .active .step-icon {
    color: var(--accent-blue);
  }

  .identity {
    margin-top: var(--space-6);
    padding-top: var(--space-5);
    border-top: 1px solid var(--border-muted);
    display: flex;
    gap: var(--space-3);
    align-items: flex-start;
    color: var(--text-muted);
  }

  .identity div {
    min-width: 0;
    display: grid;
    gap: var(--space-1);
  }

  .identity strong,
  .identity span {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-size: var(--font-size-xs);
  }

  .identity strong {
    color: var(--text-secondary);
  }

  .identity span {
    color: var(--text-muted);
  }

  .onboarding-main {
    width: min(100%, 780px);
    margin: 0 auto;
    padding: var(--space-8) var(--space-7);
    box-sizing: border-box;
    overflow: auto;
  }

  .step-heading {
    --kit-page-header-title-size: var(--font-size-2xl);
    margin-bottom: var(--space-6);
  }

  .compact-heading {
    margin-bottom: var(--space-7);
  }

  .step-heading :global(h1) {
    letter-spacing: -0.025em;
  }

  /* Script moves focus to the step title on every step change so a screen
     reader announces the new step; the title is not a control, so it draws
     no focus ring. */
  .step-heading :global(h1:focus) {
    outline: none;
  }

  code {
    font-family: var(--font-mono);
  }

  .recovery {
    display: flex;
    align-items: center;
    gap: var(--space-4);
    padding: var(--space-5);
    border: 1px solid var(--border-default);
    border-radius: var(--radius-lg);
    background: var(--bg-surface);
  }

  .recovery div {
    display: grid;
    gap: var(--space-2);
  }

  .recovery strong {
    color: var(--text-primary);
  }

  .recovery span {
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }

  .repo-search {
    display: grid;
    gap: var(--space-3);
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
    font-weight: 600;
  }

  .repo-list,
  .pulls-shell,
  .sync-board,
  .workspace-preview {
    overflow: hidden;
    border: 1px solid var(--border-default);
    border-radius: var(--radius-lg);
    background: var(--bg-surface);
  }

  .repo-list {
    max-height: 330px;
    margin-top: var(--space-5);
    overflow-y: auto;
  }

  .repo-list :global(.kit-checkbox.repo-row) {
    width: 100%;
    min-height: 54px;
    box-sizing: border-box;
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    gap: var(--space-4);
    align-items: center;
    padding: var(--space-4) var(--space-5);
    border-bottom: 1px solid var(--border-muted);
  }

  .repo-list :global(.kit-checkbox.repo-row:last-of-type) {
    border-bottom: 0;
  }

  .repo-list :global(.kit-checkbox.repo-row.selected) {
    background: color-mix(in srgb, var(--accent-blue) 8%, var(--bg-surface));
  }

  .repo-list :global(.repo-row .kit-checkbox__label) {
    min-width: 0;
  }

  .repo-copy {
    min-width: 0;
    display: grid;
    gap: var(--space-2);
  }

  .repo-copy strong {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-family: var(--font-mono);
    font-size: var(--font-size-sm);
  }

  .repo-copy span,
  .no-results,
  .sync-note,
  .inline-error {
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }

  .center-state {
    min-height: 120px;
    display: flex;
    align-items: center;
    justify-content: center;
    gap: var(--space-3);
    padding: var(--space-7);
    box-sizing: border-box;
    color: var(--text-muted);
    text-align: center;
  }

  .center-state--error,
  .empty-pulls {
    flex-direction: column;
  }

  .empty-pulls strong {
    color: var(--text-primary);
  }

  .no-results {
    margin: 0;
    padding: var(--space-7);
    text-align: center;
  }

  .inline-error {
    margin: var(--space-4) 0 0;
    color: var(--accent-red);
  }

  .step-actions {
    margin-top: var(--space-5);
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-5);
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }

  .step-actions--end {
    justify-content: flex-end;
  }

  .step-actions--in-step {
    margin-top: 0;
  }

  .repo-actions {
    display: flex;
    flex-wrap: wrap;
    justify-content: flex-end;
    gap: var(--space-3);
  }

  .sync-summary {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    gap: var(--space-4);
    align-items: center;
    padding: var(--space-5);
  }

  .sync-glyph,
  .terminal-mark {
    width: 34px;
    height: 34px;
    display: grid;
    place-items: center;
    border-radius: var(--radius-md);
    background: color-mix(in srgb, var(--accent-blue) 12%, var(--bg-inset));
    color: var(--accent-blue);
  }

  .sync-summary div,
  .workspace-header > div:nth-child(2) {
    min-width: 0;
    display: grid;
    gap: var(--space-2);
  }

  .sync-summary span,
  .workspace-header span,
  .workspace-context > span {
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }

  .progress-track {
    height: 3px;
    margin: 0 var(--space-5) var(--space-4);
    overflow: hidden;
    border-radius: 999px;
    background: var(--bg-inset);
  }

  .progress-track span {
    width: 58%;
    height: 100%;
    display: block;
    background: var(--accent-blue);
  }

  .progress-track span.complete {
    width: 100%;
  }

  .sync-detail {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    gap: var(--space-4);
    padding: var(--space-4) var(--space-5);
    border-top: 1px solid var(--border-muted);
    font-size: var(--font-size-sm);
  }

  .sync-detail span {
    color: var(--text-muted);
  }

  .sync-detail strong {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-family: var(--font-mono);
    font-size: var(--font-size-sm);
  }

  .sync-note {
    margin: var(--space-4) 0 0;
    text-align: center;
  }

  .recovery {
    margin-top: var(--space-5);
    justify-content: space-between;
    border-color: color-mix(in srgb, var(--accent-red) 32%, var(--border-default));
  }

  .pulls-title-row {
    display: flex;
    justify-content: space-between;
    padding: var(--space-4) var(--space-5);
    border-bottom: 1px solid var(--border-muted);
    color: var(--text-muted);
    font-size: var(--font-size-xs);
    font-weight: 700;
    text-transform: var(--label-transform, uppercase);
  }

  .pull-row {
    width: 100%;
    min-height: 62px;
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    gap: var(--space-4);
    align-items: center;
    padding: var(--space-4) var(--space-5);
    border: 0;
    border-bottom: 1px solid var(--border-muted);
    background: transparent;
    color: var(--text-secondary);
    text-align: left;
    cursor: pointer;
    font: inherit;
  }

  .pull-row:last-child {
    border-bottom: 0;
  }

  .selected-pull {
    background: color-mix(in srgb, var(--accent-blue) 8%, var(--bg-surface));
    color: var(--accent-blue);
  }

  .pull-row > span:first-of-type {
    min-width: 0;
    display: grid;
    gap: var(--space-2);
  }

  .pull-row strong,
  .pull-row small {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .pull-row strong {
    color: var(--text-primary);
  }

  .pull-row small,
  .pull-row > span:last-child {
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }

  .pull-row .ci-ok {
    color: var(--accent-green);
  }

  .workspace-header {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    gap: var(--space-4);
    align-items: center;
    padding: var(--space-5);
    border-bottom: 1px solid var(--border-muted);
  }

  .workspace-header strong,
  .workspace-header span {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .ready-label {
    color: var(--accent-green) !important;
    font-weight: 800;
    letter-spacing: 0.08em;
  }

  .workspace-context {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    gap: var(--space-4);
    align-items: baseline;
    padding: var(--space-5);
  }

  .workspace-context strong,
  .workspace-context code {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .workspace-context code {
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
  }

  .workspace-error {
    margin: 0;
    padding: 0 var(--space-5) var(--space-4);
  }

  .launch-actions {
    display: flex;
    gap: var(--space-4);
    padding: 0 var(--space-5) var(--space-5);
  }

  @media (max-width: 760px) {
    .onboarding {
      min-height: 100dvh;
    }

    .onboarding-layout {
      grid-template-columns: 1fr;
      grid-template-rows: auto minmax(0, 1fr);
    }

    .progress {
      padding: var(--space-4);
      border-right: 0;
      border-bottom: 1px solid var(--border-muted);
    }

    .progress ol {
      grid-template-columns: repeat(5, 1fr);
      gap: var(--space-2);
      margin-top: 0;
    }

    .progress li {
      justify-content: center;
    }

    .progress li > span:last-child,
    .identity,
    .progress-label {
      display: none;
    }

    .onboarding-main {
      padding: var(--space-7) var(--space-5);
    }

    .step-actions,
    .repo-actions,
    .launch-actions,
    .recovery {
      align-items: stretch;
      flex-direction: column;
    }

    .pull-row {
      grid-template-columns: auto minmax(0, 1fr);
    }

    .pull-row > span:last-child {
      display: none;
    }
  }
</style>
