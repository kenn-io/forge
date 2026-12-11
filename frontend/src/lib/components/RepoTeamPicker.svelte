<script lang="ts">
  import {
    SelectDropdown,
    Typeahead,
    type SelectDropdownOption,
    type TypeaheadOption,
  } from "@kenn-io/kit-ui";
  import { Effect } from "effect";
  import { onDestroy, onMount } from "svelte";
  import { getAppRuntime } from "../app/runtime-context.js";
  import type { AppExecution } from "../app/runtime.js";
  import {
    SettingsWorkflow,
    settingsErrorMessage,
    type GitHubTeam,
    type GitHubTeamRepository,
    type SettingsReadError,
  } from "../stores/settings-workflow.js";
  import {
    selectionForTeamRepositories,
    type RepoPresetCatalogEntry,
    type RepoTeamOrg,
  } from "../stores/repo-presets.js";
  import { parseRepoFilterValue } from "../stores/filter.svelte.js";
  import { problemMissingCredential } from "../api/problems.js";
  import CredentialNotice from "./accounts/CredentialNotice.svelte";
  import { navigate } from "../stores/router.svelte.js";
  import { accountsPath } from "./accounts/organizationToken.js";
  import DialogButton from "./shared/DialogButton.svelte";
  import Modal from "./shared/Modal.svelte";

  interface Props {
    orgs: readonly RepoTeamOrg[];
    catalog: readonly RepoPresetCatalogEntry[];
    // False while configured repository options are still loading; a team
    // matched against a partial catalog would yield a partial selection.
    catalogReady: boolean;
    onClose: () => void;
    onApply: (selection: string) => void;
    // Reloads the catalog when it is missing some of the team's repositories.
    onRetry?: () => void;
  }

  let { orgs, catalog, catalogReady, onClose, onApply, onRetry }: Props = $props();

  const runtime = getAppRuntime();

  type Load<T> =
    | { status: "idle" }
    | { status: "loading" }
    | { status: "failed"; message: string; credentialHost?: string | undefined }
    | { status: "loaded"; value: T };

  const orgKey = (org: RepoTeamOrg) => `${org.platform_host}/${org.owner}`;

  // svelte-ignore state_referenced_locally
  let orgValue = $state(orgs.length === 1 ? orgKey(orgs[0]!) : "");
  let teamSlug = $state("");
  let teams = $state.raw<Load<readonly GitHubTeam[]>>({ status: "idle" });
  let teamRepos = $state.raw<Load<readonly GitHubTeamRepository[]>>({ status: "idle" });
  let teamsExecution: AppExecution<void, never> | null = null;
  let reposExecution: AppExecution<void, never> | null = null;

  onDestroy(() => {
    teamsExecution?.interrupt();
    reposExecution?.interrupt();
  });

  const selectedOrg = $derived(orgs.find((org) => orgKey(org) === orgValue));
  const orgOptions = $derived<SelectDropdownOption[]>([
    ...(selectedOrg ? [] : [{ value: "", label: "Choose an organization", disabled: true }]),
    ...orgs.map((org) => ({
      value: orgKey(org),
      label: orgs.some((other) => other !== org && other.owner.toLowerCase() === org.owner.toLowerCase())
        ? `${org.owner} (${org.platform_host})`
        : org.owner,
    })),
  ]);
  const teamOptions = $derived<TypeaheadOption[]>(
    teams.status === "loaded"
      ? teams.value.map((team) => {
          const label = team.name || team.slug;
          return {
            name: team.slug,
            label,
            ...(team.name && team.name.toLowerCase() !== team.slug.toLowerCase()
              ? { meta: team.slug }
              : {}),
          };
        })
      : [],
  );
  const teamName = $derived.by(() => {
    if (teams.status !== "loaded") return teamSlug;
    const team = teams.value.find((candidate) => candidate.slug === teamSlug);
    return team?.name || teamSlug;
  });
  const matched = $derived(
    teamRepos.status === "loaded" && selectedOrg && catalogReady
      ? selectionForTeamRepositories(teamRepos.value, selectedOrg.platform_host, catalog)
      : undefined,
  );
  const matchCount = $derived(parseRepoFilterValue(matched).length);
  // Every repository the server returned is configured and visible, so each
  // has a catalog entry once the catalog loads; a shortfall means it did not.
  const complete = $derived(
    teamRepos.status === "loaded" &&
      catalogReady &&
      matchCount === new Set(teamRepos.value.map((repo) => repo.platform_repo_id)).size,
  );
  const selection = $derived(complete ? matched : undefined);

  // A missing GitHub sign-in shows the sign-in notice beside the message.
  function failedRead(failure: SettingsReadError) {
    const credential = failure._tag === "ApiProblemError" ? problemMissingCredential(failure.problem) : undefined;
    return { status: "failed" as const, message: settingsErrorMessage(failure), credentialHost: credential?.host };
  }

  // Each read interrupts the one before it so a replaced reply never lands.
  function loadTeams(org: RepoTeamOrg): void {
    teamsExecution?.interrupt();
    reposExecution?.interrupt();
    teamSlug = "";
    teamRepos = { status: "idle" };
    teams = { status: "loading" };
    teamsExecution = runtime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* SettingsWorkflow;
        return yield* workflow.listGitHubTeams(org.platform_host, org.owner);
      }).pipe(
        Effect.match({
          onFailure: (failure) => {
            teams = failedRead(failure);
          },
          onSuccess: (value) => {
            teams = { status: "loaded", value };
          },
        }),
      ),
      {
        operation: "list GitHub teams",
        safeContext: { host: org.platform_host },
        onFailure: () => {},
      },
    );
  }

  function loadTeamRepos(org: RepoTeamOrg, slug: string): void {
    reposExecution?.interrupt();
    teamRepos = { status: "loading" };
    reposExecution = runtime.runCommand(
      Effect.gen(function* () {
        const workflow = yield* SettingsWorkflow;
        return yield* workflow.listGitHubTeamRepositories(org.platform_host, org.owner, slug);
      }).pipe(
        Effect.match({
          onFailure: (failure) => {
            teamRepos = failedRead(failure);
          },
          onSuccess: (value) => {
            teamRepos = { status: "loaded", value };
          },
        }),
      ),
      {
        operation: "list GitHub team repositories",
        safeContext: { host: org.platform_host },
        onFailure: () => {},
      },
    );
  }

  function chooseOrg(value: string): void {
    orgValue = value;
    const org = orgs.find((candidate) => orgKey(candidate) === value);
    if (org) loadTeams(org);
  }

  function chooseTeam(slug: string): void {
    teamSlug = slug;
    if (selectedOrg && slug) loadTeamRepos(selectedOrg, slug);
  }

  // A single configured organization needs no choice, so its teams load at once.
  onMount(() => {
    if (selectedOrg) loadTeams(selectedOrg);
  });

  // Retry reloads whichever read failed, or the catalog when it came up short.
  const retry = $derived.by((): (() => void) | undefined => {
    const org = selectedOrg;
    if (org && teams.status === "failed") return () => loadTeams(org);
    if (org && teamSlug && teamRepos.status === "failed") return () => loadTeamRepos(org, teamSlug);
    if (onRetry && teamRepos.status === "loaded" && catalogReady && !complete) return onRetry;
    return undefined;
  });

  const credentialHost = $derived(
    teams.status === "failed" ? teams.credentialHost : teamRepos.status === "failed" ? teamRepos.credentialHost : undefined,
  );

  // Some organizations accept only their own token, which Settings > Accounts adds.
  function addOrganizationToken(org: RepoTeamOrg): void {
    onClose();
    navigate(accountsPath(org.owner));
  }

  function apply(): void {
    if (selection === undefined) return;
    onApply(selection);
  }
</script>

<Modal
  open
  title="Select repositories from a GitHub team"
  width={460}
  frameId="select-repositories-from-github-team"
  {onClose}
>
  <div class="team-picker-content">
    <p class="team-picker-note">
      Shows teams and repositories your GitHub user credential can see. Organizations are the owners of your
      configured repositories.
    </p>
    <div class="team-picker-field">
      <span class="team-picker-label" aria-hidden="true">Organization</span>
      <SelectDropdown
        class="team-picker-select"
        title="Organization"
        value={orgValue}
        options={orgOptions}
        onchange={chooseOrg}
      />
    </div>
    <div class="team-picker-field">
      <span class="team-picker-label" aria-hidden="true">Team</span>
      <Typeahead
        options={teamOptions}
        value={teamSlug}
        fallbackLabel={teams.status === "loading" ? "Loading teams…" : "Choose a team"}
        placeholder="Filter teams"
        title="Team"
        emptyLabel="No teams match"
        disabled={teams.status !== "loaded" || teams.value.length === 0}
        highlightFirstOption
        onselect={chooseTeam}
      />
    </div>

    {#if credentialHost !== undefined}
      <CredentialNotice host={credentialHost} message="Team lookup needs your GitHub account." onReady={() => retry?.()} />
    {:else if teams.status === "failed"}
      <p class="team-picker-error" role="alert">{teams.message}</p>
    {:else if teams.status === "loaded" && teams.value.length === 0}
      <p class="team-picker-note" role="status">
        No teams in {selectedOrg?.owner} are visible to this credential. If teams exist, check that it can read
        organization members: read:org for a classic token, Members read for a fine-grained one.
      </p>
    {:else if teamRepos.status === "failed"}
      <p class="team-picker-error" role="alert">{teamRepos.message}</p>
    {:else if teamRepos.status === "loading"}
      <p class="team-picker-note" role="status">Loading team repositories…</p>
    {:else if teamRepos.status === "loaded" && !catalogReady}
      <p class="team-picker-note" role="status">Loading configured repositories…</p>
    {:else if teamRepos.status === "loaded" && !complete}
      <p class="team-picker-error" role="alert">
        Forge couldn't load all of {teamName}'s configured repositories, so it won't apply a partial selection.
      </p>
    {:else if teamRepos.status === "loaded"}
      <p class="team-picker-note" role="status">
        {#if matchCount === 0}
          None of the repositories this credential can see in {teamName} are configured in Forge. Add them in
          Settings, or choose another team.
        {:else}
          {matchCount} configured {matchCount === 1 ? "repository" : "repositories"} from {teamName} will replace the
          current selection. You can edit it before saving.
        {/if}
      </p>
    {/if}
    {#if selectedOrg && selectedOrg.platform_host.toLowerCase() === "github.com" && (teams.status === "failed" || (teams.status === "loaded" && teams.value.length === 0) || teamRepos.status === "failed")}
      {@const org = selectedOrg}
      <button type="button" class="team-picker-link" onclick={() => addOrganizationToken(org)}>
        Add a token for {org.owner}
      </button>
    {/if}
  </div>

  {#snippet footer()}
    <DialogButton onclick={onClose}>Cancel</DialogButton>
    {#if retry}
      <DialogButton onclick={retry}>Retry</DialogButton>
    {/if}
    <DialogButton tone="primary" disabled={selection === undefined} onclick={apply}>
      Use selection
    </DialogButton>
  {/snippet}
</Modal>

<style>
  .team-picker-content {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--space-3);
  }

  .team-picker-field {
    display: grid;
    gap: var(--space-1);
    --typeahead-min-width: 0;
    --typeahead-max-width: 100%;
  }

  .team-picker-field :global(.kit-typeahead) {
    width: 100%;
  }

  .team-picker-label {
    color: var(--text-secondary);
    font-size: var(--font-size-xs);
    font-weight: 600;
  }

  :global(.team-picker-select) {
    width: 100%;
    --kit-select-dropdown-max-width: none;
  }

  .team-picker-note,
  .team-picker-error {
    margin: 0;
    font-size: var(--font-size-xs);
    line-height: 1.35;
  }

  .team-picker-note {
    color: var(--text-secondary);
  }

  .team-picker-error {
    color: var(--accent-red);
  }

  .team-picker-link {
    justify-self: start;
    padding: 0;
    border: 0;
    background: none;
    color: var(--accent-blue);
    font: inherit;
    font-size: var(--font-size-xs);
    cursor: pointer;
  }

  .team-picker-link:hover {
    text-decoration: underline;
  }
</style>
