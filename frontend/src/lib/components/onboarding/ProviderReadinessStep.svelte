<script lang="ts">
  import { Button } from "@kenn-io/kit-ui";
  import { onMount } from "svelte";
  import { listAccounts } from "../../api/generated/accounts/accounts.js";
  import { githubAccount, type ToolingStatusValue } from "../../stores/tooling-status.svelte.ts";
  import ProviderIcon from "../provider/ProviderIcon.svelte";
  import type { FleetHub } from "../../api/generated/models/fleetHub.js";
  import HubAccountsLink from "../accounts/HubAccountsLink.svelte";
  import ProviderConnect from "../accounts/ProviderConnect.svelte";

  interface Props {
    tooling: ToolingStatusValue | undefined;
    retrying: boolean;
    retryError: string | null;
    onCheckAgain: () => void;
    onChooseRepositories: (provider: string, host: string) => void;
    busy: boolean;
    hub?: FleetHub | undefined;
  }
  let { tooling, retrying, retryError, onCheckAgain, onChooseRepositories, hub, busy }: Props = $props();
  let expanded = $state("");
  let githubSignIn = $state(false);
  let connected = $state<Record<string, { kind: string; host: string; login: string; ready: boolean; credential: boolean; reason?: string }>>({});
  let restartRequired = $state(false);
  let accountsVersion = 0;
  const ghReady = $derived(githubAccount(tooling).ready);
  const tokenFailed = $derived(Boolean(tooling?.github_token?.source) && tooling?.github_token?.ready === false);
  const githubReady = $derived(
    !tokenFailed && (ghReady || Object.values(connected).some((account) => account.kind === "github" && account.ready)),
  );
  const enterpriseHost = $derived(tooling?.gh?.host && tooling.gh.host.toLowerCase() !== "github.com" ? tooling.gh.host : "");
  const accounts = $derived(Object.values(connected).filter((account) => account.kind === "github"));
  const hasCredential = $derived(accounts.some((account) => account.credential));
  const canConnect = $derived(!hub && !hasCredential && !ghReady && !enterpriseHost);
  function refreshAccounts(): void {
    const version = ++accountsVersion;
    void listAccounts().then(({ accounts, githubSignIn: enabled }) => {
      if (version !== accountsVersion) return;
      githubSignIn = enabled;
      for (const account of accounts) {
        const key = `${account.kind}/${account.host}`;
        connected[key] = { ...account, login: connected[key]?.login || "" };
      }
    }).catch(() => {});
  }
  onMount(refreshAccounts);
</script>

<div class="provider-readiness" inert={busy}>
  <div class="provider-statuses" role="list" aria-label="Code forge readiness">
    <div class="provider-row" role="listitem">
      <ProviderIcon provider="github" size={20} />
      <div class="provider-copy">
        <div class="provider-title">
          <strong>GitHub</strong>
          {#if githubReady}<span class="provider-status provider-status--ready">{githubAccount(tooling).user ? `Signed in as @${githubAccount(tooling).user}` : "Signed in"}</span>{/if}
        </div>
        <Button disabled={busy} onclick={() => { expanded = expanded ? "" : "github"; }}>{githubReady ? "GitHub details" : "Sign in with GitHub"}</Button>
        {#if expanded}
          {#if !githubReady && tooling?.github_token?.source && !tooling.github_token.ready}
            <span class="enterprise-hint">The configured GitHub token could not be verified. Check connectivity and try again. If GitHub rejects the token, correct or remove it and restart Forge.</span>
          {:else if enterpriseHost && !tooling?.gh?.authenticated && !accounts.some((account) => account.ready && account.host.toLowerCase() === enterpriseHost.toLowerCase())}
            <span class="enterprise-hint">For {enterpriseHost}, {tooling?.gh?.available ? "run" : "install GitHub CLI, then run"} <code>gh auth login <span class="command-flag">--hostname</span> {enterpriseHost}</code>, then check again.</span>
          {/if}
          {#each accounts.filter((account) => !account.ready && (account.reason || account.credential)) as account (account.host)}
            <span class="enterprise-hint">{account.host} is unavailable{account.reason ? `: ${account.reason}` : ""}. Check that it is reachable, then check again.</span>
          {/each}
          {#each accounts.filter((account) => account.ready) as account (account.host)}
            <div class="account-actions">
              <span>{account.host}{account.login ? ` · @${account.login}` : ""}</span>
              <Button disabled={busy} onclick={() => onChooseRepositories("github", account.host)}>Choose repositories</Button>
            </div>
          {/each}
          {#if canConnect}
            <ProviderConnect provider="github" existingHosts={accounts.map((account) => account.host)} {githubSignIn} onCancel={() => { expanded = ""; }} onConnected={(host, login, restart) => {
              accountsVersion++;
              connected[`github/${host}`] = { kind: "github", host, login, ready: restart ? (connected[`github/${host}`]?.ready ?? false) : true, credential: true };
              restartRequired ||= restart;
              if (!restart) onCheckAgain();
            }} />
          {/if}
          {#if restartRequired}<p>Restart Forge to use this token.</p>{/if}
          {#if retryError}<p role="alert">{retryError}</p>{/if}
          <div class="readiness-actions">
            <Button disabled={busy || retrying} onclick={() => { refreshAccounts(); onCheckAgain(); }}>Check again</Button>
            {#if hub}<HubAccountsLink {hub} />{/if}
          </div>
        {/if}
      </div>
    </div>
    <div class="provider-row" role="listitem">
      <ProviderIcon provider="gitlab" size={20} />
      <div class="provider-copy">
        <strong>GitLab, Forgejo, or Gitea</strong>
        {#each Object.values(connected).filter((account) => ["gitlab", "forgejo", "gitea"].includes(account.kind) && account.ready) as account (`${account.kind}/${account.host}`)}
          <div class="account-actions"><span>{account.host}{account.login ? ` · @${account.login}` : ""}</span><Button disabled={busy} onclick={() => onChooseRepositories(account.kind, account.host)}>Choose repositories</Button></div>
        {/each}
        <Button disabled={busy} onclick={() => onChooseRepositories("gitlab", "gitlab.com")}>Connect</Button>
      </div>
    </div>
  </div>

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

  .provider-copy {
    min-width: 0;
    display: grid;
    justify-items: start;
    gap: var(--space-2);
  }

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

  .command-flag {
    white-space: nowrap;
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
  }
</style>
