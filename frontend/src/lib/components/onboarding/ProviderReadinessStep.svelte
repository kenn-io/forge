<script lang="ts">
  import { Button, CopyValue } from "@kenn-io/kit-ui";
  import ChevronRightIcon from "@lucide/svelte/icons/chevron-right";
  import GlobeIcon from "@lucide/svelte/icons/globe";
  import { onMount, type Snippet } from "svelte";
  import { listAccounts } from "../../api/generated/accounts/accounts.js";
  import { githubAccount, type ToolingStatusValue } from "../../stores/tooling-status.svelte.ts";
  import ProviderIcon from "../provider/ProviderIcon.svelte";
  import type { FleetHub } from "../../api/generated/models/fleetHub.js";
  import HubAccountsLink from "../accounts/HubAccountsLink.svelte";
  import ProviderConnect from "../accounts/ProviderConnect.svelte";
  import { repoImportProviders } from "../settings/repoImportProviders.js";
  import AgentSetupHelp from "./AgentSetupHelp.svelte";

  interface Props {
    tooling: ToolingStatusValue | undefined;
    retrying: boolean;
    retryError: string | null;
    onCheckAgain: () => void;
    onContinueGitHub: () => void;
    onChooseRepositories: (provider: string, host: string) => void;
    busy: boolean;
    hub?: FleetHub | undefined;
    /** False while Forge is still finding out whether this node is a fleet spoke. */
    hubResolved: boolean;
    /** The step's own next action, placed before the coding-agent prompt. */
    children?: Snippet;
  }
  let { tooling, retrying, retryError, onCheckAgain, onContinueGitHub, onChooseRepositories, hub, hubResolved, busy, children }: Props = $props();
  let expanded = $state("");
  let showOther = $state<boolean | null>(null);
  let githubSignIn = $state(false);
  let accountsLoaded = $state(false);
  let connected = $state<Record<string, { kind: string; host: string; login: string; ready: boolean; credential: boolean; reason?: string }>>({});
  let restartRequired = $state(false);
  let accountsVersion = 0;
  const ghReady = $derived(githubAccount(tooling).ready);
  const tokenFailed = $derived(Boolean(tooling?.github_token?.source) && tooling?.github_token?.ready === false);
  const githubReady = $derived(
    !tokenFailed && (ghReady || Object.values(connected).some((account) => account.kind === "github" && account.ready)),
  );
  const enterpriseHost = $derived(tooling?.gh?.host && tooling.gh.host.toLowerCase() !== "github.com" ? tooling.gh.host : "");
  const providers = repoImportProviders.filter((provider) => provider.id !== "bitbucket");
  const otherReady = $derived(Object.values(connected).some((account) => account.kind !== "github" && account.ready));
  // A selected GitHub token decides readiness, so gh state says nothing then.
  // A spoke's hub owns its accounts, so this node's CLIs cannot connect them.
  function cliStatus(provider: string): string {
    if (hub) return "";
    const cli = provider === "github" ? (tooling?.github_token?.source ? undefined : tooling?.gh) : provider === "gitlab" ? tooling?.glab : undefined;
    if (!cli) return "";
    const name = provider === "github" ? "GitHub CLI (gh)" : "GitLab CLI (glab)";
    if (!cli.available) return `${name} not installed`;
    return cli.authenticated ? "" : `${name} not signed in${cli.host ? ` to ${cli.host}` : ""}`;
  }
  function refreshAccounts(): void {
    const version = ++accountsVersion;
    void listAccounts().then(({ accounts, githubSignIn: enabled }) => {
      if (version !== accountsVersion) return;
      githubSignIn = enabled;
      for (const account of accounts) {
        const key = `${account.kind}/${account.host}`;
        connected[key] = { ...account, login: connected[key]?.login || "" };
      }
    }).catch(() => {}).finally(() => { accountsLoaded = true; });
  }
  onMount(refreshAccounts);
</script>

<div class="provider-readiness">
  <div class="provider-statuses" role="list" aria-label="Code forge readiness" inert={busy}>
    {#each providers as provider (provider.id)}
      {#if provider.id === "gitlab"}
        <div role="listitem">
          <button class="other-row" type="button" disabled={busy} aria-expanded={showOther ?? otherReady} onclick={() => { showOther = !(showOther ?? otherReady); }}>
            <GlobeIcon size={20} /><strong>GitLab, Forgejo, or Gitea</strong><ChevronRightIcon size={16} />
          </button>
        </div>
      {/if}
      {#if provider.id === "github" || (showOther ?? otherReady)}
        {@const accounts = Object.values(connected).filter((account) => account.kind === provider.id)}
        {@const ready = provider.id === "github" ? githubReady : accounts.some((account) => account.ready)}
        {@const hasCredential = accounts.some((account) => account.credential)}
        {@const canConnect = !hub && (provider.id !== "github" || (!hasCredential && !ghReady && !enterpriseHost))}
        <div class="provider-row" role="listitem">
          <ProviderIcon provider={provider.id} size={20} />
          <div class="provider-copy">
            <div class="provider-text">
              <div class="provider-title"><strong>{provider.label}</strong>{#if ready}<span class="provider-status provider-status--ready">Ready</span>{/if}</div>
              {#if provider.id === "github"}<span>Adds pull requests and reviews for these repositories</span>{/if}
              {#if !ready && cliStatus(provider.id)}<span>{cliStatus(provider.id)}</span>{/if}
            </div>
            {#if provider.id === "github" && ghReady}<Button disabled={busy} onclick={onContinueGitHub}>Continue with GitHub</Button>{/if}
            {#each accounts.filter((account) => account.ready) as account (account.host)}
              <div class="account-actions"><span>{account.host}{account.login ? ` · @${account.login}` : ""}</span><Button disabled={busy} onclick={() => onChooseRepositories(provider.id, account.host)}>Choose repositories</Button></div>
            {/each}
            {#if expanded === provider.id}
              {#if provider.id === "github" && tokenFailed}<span class="enterprise-hint">The configured GitHub token could not be verified. Check connectivity and try again. If GitHub rejects the token, correct or remove it and restart Forge.</span>
              {:else if provider.id === "github" && enterpriseHost && !tooling?.gh?.authenticated && !accounts.some((account) => account.ready && account.host.toLowerCase() === enterpriseHost.toLowerCase())}<span class="enterprise-hint">For {enterpriseHost}, {tooling?.gh?.available ? "run" : "install GitHub CLI, then run"} <span class="enterprise-command"><CopyValue value={`gh auth login --hostname ${enterpriseHost}`} label="GitHub CLI sign-in command" wrap /><span class="enterprise-command-comma">,</span></span> <span class="enterprise-command-tail">then check again.</span></span>{/if}
              {#each accounts.filter((account) => !account.ready && (account.reason || account.credential)) as account (account.host)}<span class="enterprise-hint">{account.host} is unavailable{account.reason ? `: ${account.reason}` : ""}.</span>{/each}
              {#if canConnect}<ProviderConnect provider={provider.id} {...(hasCredential ? { initialHost: "" } : {})} existingHosts={accounts.map((account) => account.host)} {githubSignIn} onCancel={() => { expanded = ""; }} onConnected={(host, login, restart) => {
                accountsVersion++;
                connected[`${provider.id}/${host}`] = { kind: provider.id, host, login, ready: restart ? (connected[`${provider.id}/${host}`]?.ready ?? false) : true, credential: true };
                restartRequired ||= restart;
                if (!restart) expanded = "";
                if (provider.id === "github" && !restart) onCheckAgain();
              }} />{/if}
              {#if retryError}<p role="alert">{retryError}</p>{/if}
              <div class="readiness-actions"><Button disabled={busy || retrying} onclick={() => { refreshAccounts(); onCheckAgain(); }}>Check again</Button>{#if hub}<HubAccountsLink {hub} />{/if}</div>
            {:else if canConnect}
              <div class="connect-action"><Button disabled={busy} onclick={() => { expanded = provider.id; }}>{hasCredential && ready ? "Add host" : provider.id === "github" ? "Sign in with GitHub" : "Connect"}</Button></div>
            {:else if !ready || hub || (provider.id === "github" && enterpriseHost)}
              <Button disabled={busy} onclick={() => { expanded = provider.id; }}>Details</Button>
            {/if}
          </div>
        </div>
      {/if}
    {/each}
  </div>
  {#if restartRequired}<p>Restart Forge to use this token.</p>{/if}
  {@render children?.()}
  {#if tooling && accountsLoaded && hubResolved && !hub && !githubReady && !otherReady}<AgentSetupHelp />{/if}
</div>

<style>
  .provider-readiness {
    margin-top: var(--space-5);
    display: grid;
    gap: var(--space-5);
  }

  .provider-statuses {
    overflow: hidden;
    border: 1px solid var(--border-default);
    border-radius: var(--radius-lg);
    background: var(--bg-surface);
  }

  .provider-row {
    min-width: 0;
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    gap: var(--space-4);
    align-items: start;
    padding: var(--space-5);
    border-bottom: 1px solid var(--border-muted);
  }

  .provider-row:last-child {
    border-bottom: 0;
  }

  .other-row { width: 100%; display: flex; align-items: center; gap: var(--space-4); padding: var(--space-5); border: 0; border-top: 1px solid var(--border-muted); background: transparent; color: var(--text-primary); font: inherit; text-align: left; cursor: pointer; }
  .other-row :global(svg) { color: var(--text-muted); }
  .other-row :global(svg:last-child) { margin-left: auto; }
  .other-row[aria-expanded="true"] :global(svg:last-child) { transform: rotate(90deg); }
  .other-row:focus-visible { outline: var(--focus-ring); outline-offset: -2px; }

  .provider-copy {
    min-width: 0;
    display: grid;
    justify-items: start;
    gap: var(--space-2);
  }
  .provider-copy > span { min-width: 0; max-width: 100%; color: var(--text-muted); font-size: var(--font-size-sm); }

  .provider-text {
    min-width: 0;
    width: 100%;
    display: grid;
    gap: var(--space-2);
  }
  .provider-text > span { min-width: 0; overflow-wrap: anywhere; color: var(--text-muted); font-size: var(--font-size-sm); }

  .provider-copy:has(> .connect-action) { grid-template-columns: minmax(0, 1fr) auto; column-gap: var(--space-4); }
  .provider-copy:has(> .connect-action) > * { grid-column: 1; }
  .provider-copy > .connect-action { grid-column: 2; grid-row: 1; align-self: center; }

  .provider-title {
    min-width: 0;
    width: 100%;
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: var(--space-4);
  }

  .provider-title strong {
    color: var(--text-primary);
  }

  .account-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-3);
    min-width: 0;
  }

  .enterprise-hint {
    overflow-wrap: anywhere;
  }

  .enterprise-command {
    display: inline-flex;
    max-width: 100%;
    gap: var(--space-1);
    align-items: baseline;
    vertical-align: baseline;
  }

  .enterprise-command-comma {
    align-self: end;
    padding-bottom: 3px;
  }

  .enterprise-command :global(.kit-copy-value-wrap) {
    min-width: 0;
    flex: 0 1 auto;
  }

  .enterprise-command :global(.kit-copy-value__value) {
    font-variant-ligatures: none;
  }

  .enterprise-command :global(.kit-copy-value) {
    position: relative;
  }

  .enterprise-command :global(.kit-copy-value__icon) {
    display: inline-flex;
    visibility: hidden;
  }

  .enterprise-command :global(.kit-copy-value__icon:not(.visible)) {
    transform: translateX(2px);
  }

  .enterprise-command :global(.kit-copy-value:hover .kit-copy-value__icon),
  .enterprise-command :global(.kit-copy-value:focus-visible .kit-copy-value__icon),
  .enterprise-command :global(.kit-copy-value__icon.visible) {
    visibility: visible;
  }

  @media (hover: none), (pointer: coarse) {
    .enterprise-command :global(.kit-copy-value__icon) {
      visibility: visible;
    }
  }

  .enterprise-command :global(.kit-copy-value:has(.kit-copy-value__feedback:not(.kit-sr-only)) .kit-copy-value__value) {
    mask-image: linear-gradient(to right, black calc(100% - 9rem), transparent calc(100% - 7rem));
  }

  .enterprise-command :global(.kit-copy-value:has(.kit-copy-value__icon.visible.ok))::after {
    content: "";
    flex: 0 0 13px;
    height: 13px;
  }

  .enterprise-command :global(.kit-copy-value__icon.visible.ok) {
    position: absolute;
    right: calc(var(--space-2) + 2.9rem);
    transform: none;
    z-index: 1;
  }

  .enterprise-command :global(.kit-copy-value__feedback:not(.kit-sr-only)) {
    position: absolute;
    right: var(--space-2);
    padding-left: var(--space-2);
    background: var(--bg-surface-hover);
  }

  .enterprise-command :global(.kit-copy-value:has(.kit-copy-value__icon.ok) .kit-copy-value__feedback) {
    color: var(--accent-green);
  }

  .account-actions span {
    color: var(--text-muted);
    font-size: var(--font-size-sm);
    line-height: 1.45;
    overflow-wrap: anywhere;
  }

  .provider-status {
    flex: 0 0 auto;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
    font-weight: 650;
  }

  .provider-status--ready {
    color: var(--accent-green);
  }

  .readiness-actions {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-3);
  }

  @media (max-width: 640px) {
    .provider-row {
      align-items: start;
      padding: var(--space-4);
    }

    .provider-title {
      align-items: flex-start;
      flex-direction: column;
      gap: var(--space-2);
    }

    .readiness-actions {
      align-items: stretch;
      flex-direction: column;
    }

    .provider-copy:has(> .connect-action) { grid-template-columns: minmax(0, 1fr); }
    .provider-copy > .connect-action { grid-column: 1; grid-row: auto; }
  }
</style>
