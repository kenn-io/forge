<script lang="ts">
  import AddLocalRepositoryLink from "../shared/AddLocalRepositoryLink.svelte";
  import ErrorShown from "../shared/ErrorShown.svelte";
  import { Effect, Result } from "effect";
  import { untrack } from "svelte";
  import { getStores } from "../../context.js";
  import WorkspaceCreateSplitButton from "../workspace/WorkspaceCreateSplitButton.svelte";
  import {
    Button,
    overlayScrollbars,
    SearchInput,
    SelectDropdown,
    type SelectDropdownOption,
    TextInput,
    Typeahead,
    type TypeaheadOption,
  } from "@kenn-io/kit-ui";
  import GitBranchIcon from "@lucide/svelte/icons/git-branch";
  import {
    canonicalProvider,
    providerHostRouteParams,
    providerRouteParams,
    providerUsesHostRoute,
  } from "../../api/provider-routes.js";
  import type { RepoCatalog } from "../../api/types.js";
  import { ApiProblemError, InvalidExternalPayload, type TransientTransportError } from "../../api/effect-errors.js";
  import { executeGeneratedApiRequest } from "../../api/generated-api.js";
  import { listProjects, createProjectWorkspace } from "../../api/project-intake.js";
  import { RepositoryReads } from "../../api/repository-reads.js";
  import { isTransientPickerReadFailure, retryIdempotentRead } from "../../api/retry-policy.js";
  import { repositoryKeyFromCatalog, repositoryKeyToWire, type RepositoryKey } from "../../api/repository-key.js";
  import { executeOpaqueGeneratedApiRequest } from "../../api/generated-api.js";
  import { FleetSnapshotReads, type HostSummary } from "../../api/fleet-snapshot.js";
  import {
    devboxRepositoryUnavailableReason,
    findDefaultTargetHost,
    workspaceHostKey,
    workspaceHostLabel,
    workspaceTargetUnavailableReason,
  } from "../../stores/workspace-target.svelte.js";
  import type { ProblemBody } from "../../api/problems.js";
  import type { AppExecution } from "../../app/runtime.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { queueWorkspaceLaunch } from "../../stores/workspace-create-pending.svelte.js";
  import Modal from "../shared/Modal.svelte";
  import UnbrokenFlags from "../kata/UnbrokenFlags.svelte";
  import { apiErrorMessage } from "../../api/runtime.js";
  import {
    createOrOpenKataWorkspace,
    searchKataReferences,
    type KataIssueReference,
  } from "../../api/kata/integration.js";
  import { createKataDaemonsStore } from "../../stores/kata-daemons.svelte.js";
  import {
    beginKataWorkspaceCreate,
    createdKataWorkspaceRef,
    endKataWorkspaceCreate,
    isKataWorkspaceCreatePending,
    recordKataWorkspaceCreated,
    type KataWorkspaceIdentity,
  } from "../../stores/kata-workspace-create.svelte.js";
  import { navigate } from "../../stores/router.svelte.js";
  import { repoIdentityKey } from "../../utils/repo-label.js";
  import {
    getLastUsedNewWorkspaceRepoKey,
    rememberNewWorkspaceRepoKey,
    type NewWorkspaceRepoSeed,
    type NewWorkspaceSource,
  } from "../../stores/new-workspace.svelte.js";

  // Starts new work in a tracked repository without a pull request, issue, or
  // Kata task: pick the repo, optionally name the branch, and kenn-forge
  // materializes a worktree from the repository's default branch.

  interface Props {
    open: boolean;
    onClose: () => void;
    seedRepo?: NewWorkspaceRepoSeed | null;
    initialSource?: NewWorkspaceSource;
    // Overridable so callers embedding this dialog outside the app shell (and
    // tests) can observe the created workspace instead of navigating.
    onCreated?: ((workspaceId: string, hostKey?: string) => void) | undefined;
  }

  const { open, onClose, seedRepo = null, initialSource = "repository", onCreated = undefined }: Props = $props();
  const { settings } = getStores();
  const runtime = getAppRuntime();

  type RepoOption = {
    key: string;
    projectId?: string;
    localPath?: string;
    provider: string;
    platformHost: string;
    repositoryKey: RepositoryKey | undefined;
    owner: string;
    name: string;
    label: string;
  };

  type CreatedWorkspacePayload = {
    id?: string;
    status?: string;
  };

  let repos = $state.raw<RepoOption[]>([]);
  let reposLoading = $state(false);
  let reposError = $state<string | null>(null);
  let selectedKey = $state("");
  let branch = $state("");
  let submitting = $state(false);
  let error = $state<string | null>(null);
  let suggestedBranch = $state<string | null>(null);
  // The requested branch, when it is already on the server.
  let pushedBranch = $state<string | null>(null);
  let pendingLaunchTargetKey = $state<string | null>(null);
  let workspaceHosts = $state.raw<HostSummary[]>([]);
  let workspaceHostsLoaded = $state(false);
  let workspaceHostsError = $state("");
  let selectedWorkspaceHostKey = $state("");
  let workspaceHostChosen = $state(false);
  let source = $state<NewWorkspaceSource>("repository");
  const kataDaemons = createKataDaemonsStore();
  let selectedDaemonID = $state("");
  let kataQuery = $state("");
  let kataReferences = $state.raw<KataIssueReference[]>([]);
  let selectedKataReference = $state.raw<KataIssueReference | null>(null);
  let kataSearching = $state(false);
  let kataRosterController: AbortController | null = null;
  let kataSearchController: AbortController | null = null;
  let kataSearchTimer: ReturnType<typeof setTimeout> | null = null;
  let kataSearchGeneration = 0;
  let activeSession: object | null = null;
  let repoLoadExecution: AppExecution<void, ApiProblemError | TransientTransportError> | null = null;
  let fleetLoadExecution: AppExecution<
    void,
    ApiProblemError | InvalidExternalPayload | TransientTransportError
  > | null = null;

  function clearPendingLaunch(): void {
    pendingLaunchTargetKey = null;
    clearError();
  }

  function loadWorkspaceHosts(session: object): void {
    fleetLoadExecution?.interrupt();
    workspaceHostsError = "";
    function receiveHosts(hosts: HostSummary[]): void {
      if (activeSession !== session) return;
      workspaceHosts = hosts;
      // The saved default may name a member by origin or name this machine;
      // select that host's key until the user picks another.
      if (!workspaceHostChosen) {
        const host = findDefaultTargetHost(selectedWorkspaceHostKey, hosts);
        if (host) selectedWorkspaceHostKey = workspaceHostKey(host) ?? "";
      }
    }
    fleetLoadExecution = untrack(() =>
      runtime.runCommand(
        Effect.gen(function* () {
          const reads = yield* FleetSnapshotReads;
          yield* Effect.sync(() => {
            if (reads.hosts !== undefined) receiveHosts(reads.hosts);
          });
          const snapshot = yield* reads.load;
          yield* Effect.sync(() => {
            if (activeSession !== session) return;
            receiveHosts(snapshot.hosts ?? []);
            workspaceHostsLoaded = true;
          });
        }),
        {
          operation: "load workspace execution hosts",
          safeContext: {},
          onFailure: () => {
            if (activeSession !== session) return;
            workspaceHostsError = selectedWorkspaceHostKey.startsWith("devbox:")
              ? "Preferred devbox — status unavailable"
              : "Default machine — status unavailable";
          },
        },
      ),
    );
  }

  function cancelKataSearch(): void {
    if (kataSearchTimer !== null) {
      clearTimeout(kataSearchTimer);
      kataSearchTimer = null;
    }
    kataSearchController?.abort();
    kataSearchController = null;
  }

  // Keeps the chosen daemon when it is still listed, so Check again rereads it.
  function loadKataRoster(session: object): AbortController {
    kataRosterController?.abort();
    const controller = new AbortController();
    kataRosterController = controller;
    void kataDaemons.load(controller.signal).then(() => {
      if (activeSession !== session || controller.signal.aborted) return;
      if (!kataDaemons.error() && !kataDaemons.daemons().some((daemon) => daemon.id === selectedDaemonID)) {
        selectedDaemonID = kataDaemons.defaultDaemonID();
      }
      if (kataRosterController === controller) kataRosterController = null;
    });
    return controller;
  }

  function resetKataSelection(): void {
    cancelKataSearch();
    kataSearchGeneration += 1;
    kataRosterController?.abort();
    kataRosterController = null;
    selectedDaemonID = "";
    kataQuery = "";
    kataReferences = [];
    selectedKataReference = null;
    kataSearching = false;
  }

  function repoOption(repo: RepoCatalog): RepoOption {
    const provider = canonicalProvider(repo.Platform);
    return {
      key: `${provider}/${repo.PlatformHost}/${repo.Owner}/${repo.Name}`,
      provider,
      platformHost: repo.PlatformHost,
      repositoryKey: repositoryKeyFromCatalog(repo),
      owner: repo.Owner,
      name: repo.Name,
      label: `${repo.Owner}/${repo.Name}`,
    };
  }

  function normalizeCreatedWorkspace(value: unknown): CreatedWorkspacePayload {
    if (typeof value !== "object" || value === null) return {};
    const record = value as Record<string, unknown>;
    return {
      ...(typeof record.id === "string" ? { id: record.id } : {}),
      ...(typeof record.status === "string" ? { status: record.status } : {}),
    };
  }

  // An explicit seed is a promise about which repository the workspace
  // targets. When it cannot be resolved (for example a repository hidden
  // from the UI), require a choice instead of silently diverting to another
  // repository. Remembered choices must still resolve by stable identity;
  // use the first repository only when there is no remembered choice.
  function defaultRepoSelection(): string {
    if (seedRepo) {
      if (!seedRepo.repositoryKey) return "";
      const seededIdentity = repoIdentityKey({ ...seedRepo, provider: canonicalProvider(seedRepo.provider) });
      return repos.find((repo) => repo.repositoryKey && repoIdentityKey(repo) === seededIdentity)?.key ?? "";
    }
    const lastUsed = getLastUsedNewWorkspaceRepoKey();
    if (lastUsed) {
      return (
        repos.find((repo) =>
          repo.projectId ? repo.key === lastUsed : repo.repositoryKey && repoIdentityKey(repo) === lastUsed,
        )?.key ?? ""
      );
    }
    return repos[0]?.key || "";
  }

  function loadRepositories(session: object): void {
    reposLoading = true;
    reposError = null;
    repoLoadExecution = untrack(() =>
      runtime.runCommand(
        Effect.gen(function* () {
          const reads = yield* RepositoryReads;
          let cachedSelection: string | undefined;
          yield* Effect.sync(() => {
            if (activeSession !== session || reads.snapshot === undefined || repos.length > 0) return;
            repos = reads.snapshot.map(repoOption);
            selectedKey = defaultRepoSelection();
            cachedSelection = selectedKey;
            if (repos.length > 0) reposLoading = false;
          });
          const [catalog, projects] = yield* Effect.all(
            [
              Effect.result(retryIdempotentRead(reads.refresh, isTransientPickerReadFailure)),
              Effect.result(listProjects()),
            ],
            { concurrency: 2 },
          );
          yield* Effect.sync(() => {
            if (activeSession !== session) return;
            reposLoading = false;
            const previous = repos.find((repo) => repo.key === selectedKey);
            const catalogRows = Result.isSuccess(catalog) ? catalog.success : (reads.snapshot ?? []);
            const projectRows = Result.isSuccess(projects) ? (projects.success.projects ?? []) : [];
            repos = [
              ...catalogRows.map(repoOption),
              ...projectRows
                .filter((project) => !project.is_stale)
                .map((project) => ({
                  key: `project:${project.id}`,
                  projectId: project.id,
                  localPath: project.local_path,
                  provider: "",
                  platformHost: "This computer",
                  repositoryKey: undefined,
                  owner: "",
                  name: project.display_name,
                  label: project.display_name,
                })),
            ];
            const failure = Result.isFailure(catalog)
              ? catalog.failure
              : Result.isFailure(projects)
                ? projects.failure
                : null;
            reposError =
              failure instanceof ApiProblemError
                ? apiErrorMessage(failure.problem, "Could not load repositories")
                : failure
                  ? "Could not load repositories"
                  : null;
            selectedKey =
              cachedSelection === "" && selectedKey === cachedSelection
                ? defaultRepoSelection()
                : previous
                  ? (repos.find((repo) =>
                      previous.projectId
                        ? repo.projectId === previous.projectId
                        : repo.repositoryKey && repoIdentityKey(repo) === repoIdentityKey(previous),
                    )?.key ?? "")
                  : defaultRepoSelection();
          });
        }),
        {
          operation: "load repositories for a new workspace",
          safeContext: {},
          onFailure: () => {
            if (activeSession !== session) return;
            reposLoading = false;
            reposError = "Could not load repositories";
          },
        },
      ),
    );
  }

  // Each open resets form intent, then restores the app's repository snapshot
  // while refreshing. Responses from a closed session cannot change this form.
  $effect(() => {
    if (!open) {
      activeSession = null;
      repoLoadExecution?.interrupt();
      repoLoadExecution = null;
      fleetLoadExecution?.interrupt();
      fleetLoadExecution = null;
      kataRosterController?.abort();
      resetKataSelection();
      return;
    }
    const session = {};
    const requestedSource = initialSource;
    activeSession = session;
    source = requestedSource;
    branch = "";
    clearError();
    pendingLaunchTargetKey = null;
    workspaceHosts = [];
    workspaceHostsLoaded = false;
    workspaceHostsError = "";
    selectedWorkspaceHostKey = untrack(() => settings.getWorkspaceSettings().default_execution_target ?? "");
    workspaceHostChosen = false;
    submitting = false;
    repos = [];
    selectedKey = "";
    reposError = null;
    reposLoading = requestedSource === "repository";
    resetKataSelection();
    if (requestedSource === "kata_issue") {
      const controller = loadKataRoster(session);
      return () => {
        controller.abort();
        cancelKataSearch();
        if (activeSession === session) activeSession = null;
      };
    }
    loadWorkspaceHosts(session);
    loadRepositories(session);
    const execution = repoLoadExecution;
    const fleetExecution = fleetLoadExecution;
    return () => {
      execution?.interrupt();
      fleetExecution?.interrupt();
      if (repoLoadExecution === execution) repoLoadExecution = null;
      if (activeSession === session) activeSession = null;
    };
  });

  function chooseSource(nextSource: NewWorkspaceSource): void {
    if (source === nextSource || submitting) return;
    clearPendingLaunch();
    repoLoadExecution?.interrupt();
    repoLoadExecution = null;
    fleetLoadExecution?.interrupt();
    fleetLoadExecution = null;
    resetKataSelection();
    source = nextSource;
    branch = "";
    repos = [];
    selectedKey = "";
    reposError = null;
    const session = {};
    activeSession = session;
    if (source === "kata_issue") {
      reposLoading = false;
      loadKataRoster(session);
      return;
    }
    loadWorkspaceHosts(session);
    loadRepositories(session);
  }

  const repoRows = $derived<TypeaheadOption[]>(
    repos.map((repo) => {
      const duplicate =
        repo.projectId &&
        repos.some((other) => other.projectId && other.projectId !== repo.projectId && other.name === repo.name);
      const label = duplicate ? `${repo.label} · ${repo.localPath}` : repo.label;
      return {
        name: repo.key,
        label,
        displayLabel: repo.projectId ? `${label} · This computer` : label,
        meta: repo.platformHost,
      };
    }),
  );

  const selected = $derived(repos.find((repo) => repo.key === selectedKey) ?? null);
  // Only a repository workspace can go to another machine.
  const remoteHostKey = $derived(
    source === "repository" && selectedWorkspaceHostKey ? selectedWorkspaceHostKey : undefined,
  );
  const selectedWorkspaceHost = $derived(
    workspaceHosts.find((host) =>
      selectedWorkspaceHostKey ? host.configKey === selectedWorkspaceHostKey : host.kind === "self",
    ) ?? null,
  );
  const workspaceTargetReason = $derived.by(() => {
    if (!selected) return "";
    if (selected.projectId && selectedWorkspaceHostKey) return "This repository is only on this computer.";
    if (selectedWorkspaceHostKey.startsWith("devbox:")) {
      const reason = devboxRepositoryUnavailableReason(selected);
      if (reason) return reason;
    }
    if (selectedWorkspaceHost)
      return workspaceTargetUnavailableReason(selectedWorkspaceHost, selected, workspaceHostsLoaded);
    if (!selectedWorkspaceHostKey) return "";
    // An origin is sent only after it resolves to a fleet host.
    if (selectedWorkspaceHostKey.startsWith("https://")) {
      return workspaceHostsLoaded
        ? `Your default machine, ${selectedWorkspaceHostKey}, is not in this fleet. Choose another machine.`
        : workspaceHostsError
          ? "Couldn't read your default machine's status."
          : "Checking your default machine…";
    }
    return workspaceHostsLoaded
      ? "Your selected machine is unavailable. Choose another machine or reconnect it in Settings → Workspaces."
      : "";
  });
  // Machine status can change, so a reason that comes from it offers a recheck.
  const workspaceTargetRecheckable = $derived(
    !!selected &&
      !(selected.projectId && selectedWorkspaceHostKey) &&
      !(selectedWorkspaceHostKey.startsWith("devbox:") && devboxRepositoryUnavailableReason(selected)),
  );
  // The Run on option already says the default is loading.
  const workspaceTargetPending = $derived(
    !selectedWorkspaceHost &&
      selectedWorkspaceHostKey.startsWith("https://") &&
      !workspaceHostsLoaded &&
      !workspaceHostsError,
  );
  const workspaceHostOptions = $derived<SelectDropdownOption[]>([
    ...(selectedWorkspaceHostKey && !selectedWorkspaceHost
      ? [
          {
            value: selectedWorkspaceHostKey,
            label: workspaceHostsLoaded
              ? "Unavailable machine — choose another"
              : workspaceHostsError ||
                (selectedWorkspaceHostKey.startsWith("devbox:")
                  ? "Preferred devbox — checking…"
                  : "Default machine — checking…"),
            disabled: workspaceTargetReason !== "",
          },
        ]
      : []),
    ...(!workspaceHosts.some((host) => host.kind === "self") ? [{ value: "", label: "This Forge machine" }] : []),
    ...workspaceHosts.map((host) => {
      const unavailableReason = selected
        ? workspaceTargetUnavailableReason(host, selected, workspaceHostsLoaded)
        : "Pick a repository first.";
      return {
        value: host.kind === "self" ? "" : host.configKey,
        label: workspaceHostLabel(host),
        disabled: unavailableReason !== "",
        ...(unavailableReason === "" ? {} : { indicator: { tone: "danger" as const, title: unavailableReason } }),
      };
    }),
  ]);

  const selectedDaemon = $derived(kataDaemons.daemons().find((daemon) => daemon.id === selectedDaemonID) ?? null);
  const selectedDaemonUsable = $derived(selectedDaemon?.health === "connected");
  const selectedDaemonProblem = $derived.by(() => {
    if (!selectedDaemon || selectedDaemonUsable) return null;
    if (selectedDaemon.hint) return selectedDaemon.hint;
    return `Kata daemon health: ${selectedDaemon.health}.`;
  });
  const selectedKataWorkspaceIdentity = $derived<KataWorkspaceIdentity | null>(
    source === "kata_issue" && selectedKataReference && selectedDaemonID
      ? { daemonID: selectedDaemonID, issueUID: selectedKataReference.uid }
      : null,
  );
  const kataWorkspaceCreatePending = $derived(
    selectedKataWorkspaceIdentity ? isKataWorkspaceCreatePending(selectedKataWorkspaceIdentity) : false,
  );
  const daemonOptions = $derived(
    kataDaemons.daemons().map((daemon) => {
      const reason = daemon.health === "connected" ? "" : daemon.hint || `Health: ${daemon.health}`;
      return {
        value: daemon.id,
        label: daemon.id,
        disabled: reason !== "",
        ...(reason === ""
          ? { indicator: { tone: "success" as const, title: "Connected" } }
          : { indicator: { tone: "danger" as const, title: reason } }),
      };
    }),
  );

  const repoFallbackLabel = $derived(
    reposLoading
      ? "Loading repositories…"
      : reposError
        ? "Could not load repositories"
        : repos.length > 0
          ? "Select a repository"
          : "No tracked repositories yet",
  );

  const canSubmit = $derived(
    source === "repository"
      ? !!(selected?.projectId || selected?.repositoryKey) && workspaceTargetReason === ""
      : selectedKataReference !== null && selectedDaemonUsable,
  );

  function chooseDaemon(daemonID: string): void {
    clearPendingLaunch();
    selectedDaemonID = daemonID;
    scheduleKataSearch();
  }

  function scheduleKataSearch(): void {
    clearPendingLaunch();
    cancelKataSearch();
    const generation = ++kataSearchGeneration;
    kataReferences = [];
    selectedKataReference = null;
    if (!selectedDaemonUsable || kataQuery.trim() === "") {
      kataSearching = false;
      return;
    }
    kataSearchTimer = setTimeout(() => {
      kataSearchTimer = null;
      void runKataSearch(generation);
    }, 250);
  }

  async function runKataSearch(generation: number): Promise<void> {
    const daemonID = selectedDaemonID;
    const query = kataQuery.trim();
    if (daemonID === "" || query === "" || generation !== kataSearchGeneration) return;
    const controller = new AbortController();
    kataSearchController = controller;
    kataSearching = true;
    try {
      const references = await searchKataReferences(daemonID, query, controller.signal);
      if (generation !== kataSearchGeneration || controller.signal.aborted) return;
      kataReferences = references;
    } catch (cause) {
      if (generation !== kataSearchGeneration || controller.signal.aborted) return;
      error = cause instanceof Error ? cause.message : "Unable to search Kata issues.";
    } finally {
      if (generation === kataSearchGeneration) kataSearching = false;
      if (kataSearchController === controller) kataSearchController = null;
    }
  }

  function clearError(): void {
    error = null;
    suggestedBranch = null;
    pushedBranch = null;
  }

  // Branch conflicts are recognized by the stable problem code and read from
  // typed `details`, never from prose or the per-field huma error array.
  function conflictBranch(requestError: ProblemBody | undefined, detail: "branch" | "suggestedBranch"): string | null {
    if (requestError?.code !== "branchConflict") return null;
    const value = requestError.details?.[detail];
    return typeof value === "string" && value ? value : null;
  }

  function submit(selectedTargetKey?: string, reuseBranch?: string): void {
    if (selectedTargetKey !== undefined) {
      pendingLaunchTargetKey = selectedTargetKey;
    }
    const launchTargetKey = pendingLaunchTargetKey;
    if (submitting) return;
    const repo = selected;
    const kataReference = selectedKataReference;
    const requestedSource = source;
    const remoteWorkspaceHostKey = remoteHostKey;
    const daemonID = selectedDaemonID;
    if (requestedSource === "repository" && workspaceTargetReason) {
      error = workspaceTargetReason;
      return;
    }
    if (requestedSource === "repository" && !repo?.repositoryKey && !repo?.projectId) {
      error = "Pick a repository.";
      return;
    }
    if (requestedSource === "kata_issue" && (!kataReference || !selectedDaemonUsable)) {
      error = "Pick a Kata issue.";
      return;
    }
    const requested = reuseBranch ?? branch.trim();
    // The owner can close the dialog mid-request, and a reopen starts a new
    // form; either way this create must stop influencing the UI once its own
    // dialog session is gone.
    const session = activeSession;
    if (session === null || !open) return;
    const kataWorkspaceIdentity =
      requestedSource === "kata_issue" && kataReference ? { daemonID, issueUID: kataReference.uid } : null;
    if (kataWorkspaceIdentity) {
      const created = createdKataWorkspaceRef(kataWorkspaceIdentity);
      if (created) {
        if (launchTargetKey) queueWorkspaceLaunch(created.id, launchTargetKey, remoteWorkspaceHostKey);
        pendingLaunchTargetKey = null;
        onClose();
        if (onCreated) onCreated(created.id, remoteWorkspaceHostKey);
        else navigate(`/terminal/${created.id}`);
        return;
      }
      if (!beginKataWorkspaceCreate(kataWorkspaceIdentity)) return;
    }
    clearError();
    submitting = true;
    const createProgram =
      requestedSource === "repository" && repo
        ? (() => {
            if (repo.projectId)
              return createProjectWorkspace(repo.projectId, requested || undefined).pipe(
                Effect.map(normalizeCreatedWorkspace),
              );
            const ref = {
              provider: repo.provider,
              platformHost: repo.platformHost,
              owner: repo.owner,
              name: repo.name,
              repoPath: `${repo.owner}/${repo.name}`,
            };
            const routeParams = providerRouteParams(ref);
            const body = {
              ...repositoryKeyToWire(repo.repositoryKey),
              ...(requested ? { branch: requested } : {}),
              ...(reuseBranch ? { reuse_existing_branch: true } : {}),
            };
            if (remoteWorkspaceHostKey?.startsWith("devbox:")) {
              return executeGeneratedApiRequest("create devbox workspace", (client, signal) =>
                client.DevboxesService.createDevboxWorkspace(
                  { connectionId: remoteWorkspaceHostKey.slice(7) },
                  {
                    provider: repo.provider,
                    platform_host: repo.platformHost,
                    owner: repo.owner,
                    name: repo.name,
                    ...body,
                  },
                  { signal },
                ),
              ).pipe(Effect.map(normalizeCreatedWorkspace));
            }
            if (remoteWorkspaceHostKey) {
              return executeOpaqueGeneratedApiRequest("create fleet workspace", (client, signal) =>
                providerUsesHostRoute(ref)
                  ? client.FleetService.createFleetRepoWorkspaceOnPlatformHost(
                      { hostKey: remoteWorkspaceHostKey, ...providerHostRouteParams(ref) },
                      body,
                      { signal },
                    )
                  : client.FleetService.createFleetRepoWorkspace(
                      { hostKey: remoteWorkspaceHostKey, ...routeParams },
                      body,
                      { signal },
                    ),
              ).pipe(Effect.map(normalizeCreatedWorkspace));
            }
            return executeGeneratedApiRequest("create workspace", (client, signal) =>
              providerUsesHostRoute(ref)
                ? client.WorkspacesService.createRepoWorkspaceOnHost(providerHostRouteParams(ref), body, { signal })
                : client.WorkspacesService.createRepoWorkspace(routeParams, body, { signal }),
            ).pipe(Effect.map(normalizeCreatedWorkspace));
          })()
        : Effect.tryPromise({
            try: () =>
              createOrOpenKataWorkspace({
                daemon_id: daemonID,
                issue_uid: kataReference!.uid,
                project_uid: kataReference!.project_uid,
                ...(kataReference!.project_name ? { project_name: kataReference!.project_name } : {}),
                ...(kataReference!.short_id ? { short_id: kataReference!.short_id } : {}),
                ...(kataReference!.qualified_id ? { qualified_id: kataReference!.qualified_id } : {}),
                ...(kataReference!.title ? { title: kataReference!.title } : {}),
              }),
            catch: (cause) => cause,
          }).pipe(Effect.map(normalizeCreatedWorkspace));
    const program = createProgram.pipe(
      Effect.tap((created) =>
        Effect.sync(() => {
          if (!kataWorkspaceIdentity || !created?.id) return;
          recordKataWorkspaceCreated(kataWorkspaceIdentity, {
            id: created.id,
            status: created.status ?? "provisioning",
          });
        }),
      ),
      Effect.flatMap((created) =>
        created?.id
          ? Effect.succeed(created.id)
          : Effect.fail(
              InvalidExternalPayload.make({
                operation: "decode create workspace response",
                cause: created,
              }),
            ),
      ),
      Effect.tap((workspaceId) =>
        Effect.sync(() => {
          if (launchTargetKey) queueWorkspaceLaunch(workspaceId, launchTargetKey, remoteWorkspaceHostKey);
          // The workspace exists either way, so it stays the last-used repo; only
          // the navigation is abandoned when the user moved on.
          if (requestedSource === "repository" && repo)
            rememberNewWorkspaceRepoKey(repo.projectId ? repo.key : repoIdentityKey(repo));
        }),
      ),
      Effect.tap((workspaceId) =>
        Effect.sync(() => {
          if (!open || activeSession !== session) return;
          pendingLaunchTargetKey = null;
          onClose();
          if (onCreated) onCreated(workspaceId, remoteWorkspaceHostKey);
          else if (remoteWorkspaceHostKey) {
            navigate(
              `/terminal/fleet/${encodeURIComponent(remoteWorkspaceHostKey)}/${encodeURIComponent(workspaceId)}`,
            );
          } else {
            navigate(`/terminal/${encodeURIComponent(workspaceId)}`);
          }
        }),
      ),
      Effect.ensuring(
        Effect.sync(() => {
          if (kataWorkspaceIdentity) endKataWorkspaceCreate(kataWorkspaceIdentity);
          // A stale create must not re-enable the form under a newer one that is
          // still in flight; each open resets this flag for its own session.
          if (open && activeSession === session) submitting = false;
        }),
      ),
    );
    runtime.runCommand(program, {
      operation: "create workspace",
      safeContext: {
        source: requestedSource,
        ...(repo
          ? {
              provider: repo.provider,
              platformHost: repo.platformHost,
              owner: repo.owner,
              name: repo.name,
              remote: remoteWorkspaceHostKey !== undefined,
            }
          : { daemonId: daemonID }),
      },
      onFailure: (failure) => {
        if (!open || activeSession !== session) return;
        if (failure instanceof ApiProblemError) {
          suggestedBranch = conflictBranch(failure.problem, "suggestedBranch");
          if (reuseBranch && failure.problem.code === "branchConflict") {
            error = "This branch is checked out in another worktree or clashes with a local branch name.";
            return;
          }
          pushedBranch =
            failure.problem.details?.["remote"] === true ? conflictBranch(failure.problem, "branch") : null;
          error = apiErrorMessage(failure.problem, "Could not create workspace");
          return;
        }
        error =
          requestedSource === "repository"
            ? "Could not create workspace"
            : failure instanceof Error
              ? failure.message
              : "Could not create or open Kata workspace";
      },
    });
  }

  function useSuggestedBranch(): void {
    if (!suggestedBranch) return;
    branch = suggestedBranch;
    clearError();
  }
</script>

<Modal
  {open}
  title="New workspace"
  width={440}
  frameId="new-workspace"
  onClose={() => {
    if (!submitting) onClose();
  }}
>
  <form
    class="new-workspace-form"
    onsubmit={(event) => {
      event.preventDefault();
      submit();
    }}
  >
    <div class="source-picker" role="group" aria-label="Workspace source">
      <button
        type="button"
        class={["source-button", { "source-button--active": source === "repository" }]}
        aria-pressed={source === "repository"}
        disabled={submitting}
        onclick={() => chooseSource("repository")}
      >
        Repository
      </button>
      <button
        type="button"
        class={["source-button", { "source-button--active": source === "kata_issue" }]}
        aria-pressed={source === "kata_issue"}
        disabled={submitting}
        onclick={() => chooseSource("kata_issue")}
      >
        Kata issue
      </button>
    </div>

    {#if source === "repository"}
      <div class="field repo-field">
        <span class="field-label">Repository</span>
        <Typeahead
          options={repoRows}
          value={selectedKey}
          fallbackLabel={repoFallbackLabel}
          placeholder="Filter repositories"
          title="Repository"
          emptyLabel="No repositories match"
          loading={reposLoading}
          error={reposError ?? ""}
          disabled={submitting}
          onselect={(value) => {
            clearPendingLaunch();
            selectedKey = value;
            reposError = null;
          }}
        />
        {#if reposError}
          <div class="field-hint">
            <Button
              size="sm"
              onclick={() => {
                if (activeSession) loadRepositories(activeSession);
              }}
            >
              Retry
            </Button>
          </div>
        {:else if !reposLoading && repos.length === 0}
          <div class="field-hint empty-actions">
            <Button
              size="sm"
              onclick={() => {
                onClose();
                navigate("/settings?section=settings-repositories");
              }}
            >
              Open Settings
            </Button>
            <AddLocalRepositoryLink onNavigate={onClose} />
          </div>
        {/if}
      </div>

      <label class="field">
        <span class="field-label">Branch</span>
        <TextInput
          bind:value={branch}
          block
          placeholder="(generated when empty)"
          ariaLabel="Branch name"
          disabled={submitting}
          oninput={clearPendingLaunch}
        />
        <small class="field-hint">
          <GitBranchIcon size="11" strokeWidth="2" aria-hidden="true" />
          {selected?.projectId
            ? "Branches from the current checkout in a new worktree."
            : "Branches from the repository's default branch in a new worktree."}
        </small>
      </label>

      {#if workspaceHostOptions.length > 1 || settings.getWorkspaceSettings().default_execution_target}
        <label class="field">
          <span class="field-label">Run on</span>
          <SelectDropdown
            value={selectedWorkspaceHostKey}
            options={workspaceHostOptions}
            onchange={(hostKey) => {
              clearPendingLaunch();
              workspaceHostChosen = true;
              selectedWorkspaceHostKey = hostKey;
            }}
            title="Workspace machine"
            disabled={submitting}
          />
          <small class="field-hint">
            Files, agents and tests run on the selected machine. Change the default in Settings → Workspaces.
          </small>
          {#if workspaceTargetReason && !workspaceTargetPending}
            <p class="form-error" role="alert">
              {workspaceTargetReason}
              {#if workspaceHostsLoaded && workspaceHostsError}Couldn't check again.{/if}
              {#if workspaceTargetRecheckable}
                <Button
                  size="sm"
                  onclick={() => {
                    if (activeSession) loadWorkspaceHosts(activeSession);
                  }}
                >
                  Check again
                </Button>
              {/if}
            </p>
          {:else if workspaceHostsError}
            <!-- The selected machine accepts work without fresh fleet status, so this recheck does not block Create. -->
            <p class="field-message" role="status">
              Couldn't read its status. You can still create the workspace.
              <Button
                size="sm"
                onclick={() => {
                  if (activeSession) loadWorkspaceHosts(activeSession);
                }}
              >
                Check again
              </Button>
            </p>
          {/if}
        </label>
      {/if}
    {:else}
      <div class="field">
        <span class="field-label">Kata daemon</span>
        {#if kataDaemons.loading()}
          <span class="field-message">Loading daemons…</span>
        {:else if daemonOptions.length > 0}
          <SelectDropdown
            value={selectedDaemonID}
            options={daemonOptions}
            onchange={chooseDaemon}
            title="Kata daemon"
            disabled={submitting}
          />
        {:else if kataDaemons.error()}
          <p class="form-error" role="alert">
            {kataDaemons.error()}
            <Button
              size="sm"
              onclick={() => {
                if (activeSession) loadKataRoster(activeSession);
              }}
            >
              Check again
            </Button>
          </p>
        {:else}
          <span class="field-message">No Kata daemons configured.</span>
        {/if}
      </div>

      <div class="field">
        <span class="field-label">Issue</span>
        <SearchInput
          bind:value={kataQuery}
          block
          ariaLabel="Search Kata issues"
          placeholder="Search by reference or title"
          disabled={!selectedDaemonUsable || submitting}
          oninput={scheduleKataSearch}
        />
      </div>

      {#if selectedDaemonProblem}
        <p class="form-error" role="alert">
          {selectedDaemonProblem}
          <Button
            size="sm"
            onclick={() => {
              if (activeSession) loadKataRoster(activeSession);
            }}
          >
            Check again
          </Button>
        </p>
      {/if}

      {#if kataSearching}
        <p class="field-message" role="status">Searching…</p>
      {:else if kataQuery.trim() !== "" && kataReferences.length === 0 && !error}
        <p class="field-message">No matching Kata issues.</p>
      {:else if kataReferences.length > 0}
        <div class="kata-results" aria-label="Kata issue results" {@attach overlayScrollbars({ axis: "y" })}>
          {#each kataReferences as reference (`${reference.project_uid}:${reference.uid}`)}
            <button
              type="button"
              class={[
                "kata-result",
                {
                  "kata-result--selected":
                    selectedKataReference?.project_uid === reference.project_uid &&
                    selectedKataReference?.uid === reference.uid,
                },
              ]}
              aria-pressed={
                selectedKataReference?.project_uid === reference.project_uid &&
                selectedKataReference?.uid === reference.uid
              }
              disabled={submitting}
              onclick={() => {
                clearPendingLaunch();
                selectedKataReference = reference;
              }}
            >
              <strong>{reference.qualified_id || reference.short_id}</strong>
              <span>{reference.title}</span>
              <small>{reference.project_name} · {reference.status}</small>
            </button>
          {/each}
        </div>
      {/if}
    {/if}

    {#if error}
      {#if pendingLaunchTargetKey && !submitting}
        <ErrorShown kind="workspace_opened" scope="new-workspace" />
      {/if}
      <p class={["form-error", { "form-error--conflict": suggestedBranch }]} role="alert">
        <UnbrokenFlags text={error} />
        {#if pushedBranch}
          <span>Local commits are kept. If pushed changes have diverged, merge or rebase them before pushing.</span>
          <Button size="sm" onclick={() => submit(undefined, pushedBranch ?? undefined)}>Use pushed branch</Button>
        {/if}
        {#if suggestedBranch}
          <Button size="sm" onclick={useSuggestedBranch}>Use {suggestedBranch}</Button>
        {/if}
      </p>
    {/if}

    <div class="form-actions">
      <Button onclick={onClose} disabled={submitting}>Cancel</Button>
      <WorkspaceCreateSplitButton
        label={source === "repository" ? "Create workspace" : "Create or open workspace"}
        busyLabel={source === "repository" ? "Creating…" : "Opening workspace…"}
        launchTargets={settings.getLaunchTargets()}
        remoteHost={remoteHostKey !== undefined}
        busy={submitting || kataWorkspaceCreatePending}
        disabled={!canSubmit || kataWorkspaceCreatePending}
        disabledReason={source === "repository" ? "Pick a repository." : "Pick a Kata issue."}
        surface="solid"
        primaryType="submit"
        onCreate={submit}
      />
    </div>
  </form>
</Modal>

<style>
  .new-workspace-form {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }

  .field {
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .source-picker {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 4px;
    padding: 3px;
    border-radius: var(--radius-md);
    background: var(--bg-subtle);
  }

  .source-button {
    min-height: 30px;
    border: 1px solid transparent;
    border-radius: var(--radius-sm);
    background: transparent;
    color: var(--text-muted);
    font: inherit;
    font-size: var(--font-size-sm);
    cursor: pointer;
  }

  .source-button:hover:not(:disabled) {
    color: var(--text-primary);
  }

  .source-button--active {
    border-color: var(--border-default);
    background: var(--bg-surface);
    color: var(--text-primary);
    font-weight: 600;
  }

  .source-button:disabled {
    cursor: not-allowed;
    opacity: var(--opacity-disabled);
  }

  /* The picker defaults to a 300px cap, which reads as a misaligned control
     next to the full-width branch input. */
  .repo-field {
    --typeahead-min-width: 0;
    --typeahead-max-width: 100%;
  }

  .repo-field :global(.kit-typeahead__panel) {
    position: static !important;
    width: 100% !important;
    max-height: min(160px, 30vh);
    margin-top: 4px;
  }

  /* The static panel makes the typeahead taller than its trigger, so size
     the overlay input with the trigger's height chain, not kit's 100%. */
  .repo-field :global(.kit-typeahead__input--over-trigger) {
    height: var(--typeahead-control-height, var(--kit-control-height, var(--control-height)));
    bottom: auto;
  }

  .field-label {
    font-size: var(--font-size-xs);
    font-weight: 600;
    color: var(--text-muted);
    text-transform: var(--label-transform, uppercase);
    letter-spacing: var(--letter-spacing-label, 0.05em);
  }

  .field-hint {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }

  .empty-actions {
    align-items: baseline;
    gap: 12px;
  }

  .field-message {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }

  .kata-results {
    display: grid;
    max-height: 220px;
    overflow-y: auto;
    border: 1px solid var(--border-default);
    border-radius: var(--radius-md);
  }

  .kata-result {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    gap: 2px 8px;
    padding: 8px 10px;
    border: 0;
    border-bottom: 1px solid var(--border-muted);
    background: transparent;
    color: var(--text-primary);
    text-align: left;
    cursor: pointer;
  }

  .kata-result:last-child {
    border-bottom: 0;
  }
  .kata-result:hover:not(:disabled),
  .kata-result--selected {
    background: var(--bg-hover);
  }
  .kata-result strong,
  .kata-result small {
    white-space: nowrap;
  }
  .kata-result span {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .kata-result small {
    grid-column: 1 / -1;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }

  .form-error {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0;
    padding: 6px 8px;
    background: color-mix(in srgb, var(--accent-red) 10%, transparent);
    color: var(--accent-red);
    border-radius: var(--radius-sm);
    font-size: var(--font-size-xs);
  }

  .form-error--conflict {
    flex-wrap: wrap;
  }

  /* A long suggested branch name wraps: its suffix is what sets it apart. */
  .form-error--conflict :global(.kit-button) {
    max-width: 100%;
    padding-block: 6px;
  }

  .form-error--conflict :global(.kit-button__children) {
    block-size: auto;
  }

  .form-error--conflict :global(.kit-button__children-text) {
    white-space: normal;
    overflow-wrap: anywhere;
  }

  .form-actions {
    display: flex;
    justify-content: flex-end;
    gap: 8px;
    margin-top: 4px;
  }
</style>
