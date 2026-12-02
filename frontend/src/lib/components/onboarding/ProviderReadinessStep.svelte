<script lang="ts">
  import { Button } from "@kenn-io/kit-ui";
  import { onMount } from "svelte";
  import { listAccounts } from "../../api/generated/accounts/accounts.js";
  import { githubAccount, type ToolingStatusValue } from "../../stores/tooling-status.svelte.ts";
  import ProviderIcon from "../provider/ProviderIcon.svelte";
  import ProviderConnect from "../accounts/ProviderConnect.svelte";
  import { repoImportProviders } from "../settings/repoImportProviders.js";

  interface Props {
    tooling: ToolingStatusValue | undefined;
    retrying: boolean;
    retryError: string | null;
    onContinueGitHub: () => void;
    onCheckAgain: () => void;
    onChooseRepositories: (provider: string, host: string) => void;
  }
  let { tooling, retrying, retryError, onCheckAgain, onContinueGitHub, onChooseRepositories }: Props = $props();
  let expanded = $state("");
  let githubSignIn = $state(false);
  let connected = $state<Record<string, { kind: string; host: string; login: string }>>({});
  const ghReady = $derived(githubAccount(tooling).ready);
  const enterpriseHost = $derived(tooling?.gh?.host && tooling.gh.host.toLowerCase() !== "github.com" ? tooling.gh.host : "");
  const providers = repoImportProviders.filter((provider) => provider.id !== "bitbucket");
  let active = true;
  function refreshAccounts(): void {
    void listAccounts().then(({ accounts, githubSignIn: enabled }) => {
      if (!active) return;
      githubSignIn = enabled;
      for (const account of accounts.filter((account) => account.ready)) {
        const key = `${account.kind}/${account.host}`;
        connected[key] = { kind: account.kind, host: account.host, login: connected[key]?.login || "" };
      }
    }).catch(() => {});
  }
  onMount(() => {
    refreshAccounts();
    return () => { active = false; };
  });
</script>

<div class="provider-readiness">
  <div class="provider-statuses" role="list" aria-label="Code forge readiness">
    {#each providers as provider (provider.id)}
      {@const accounts = Object.values(connected).filter((account) => account.kind === provider.id)}
      {@const ready = provider.id === "github" ? ghReady : accounts.length > 0}
      <div class="provider-row" role="listitem">
        <ProviderIcon provider={provider.id} size={20} />
        <div class="provider-copy">
          <div class="provider-title">
            <strong>{provider.label}</strong>
            <span class:provider-status--ready={ready} class:provider-status--attention={!ready} class="provider-status">{ready ? "Ready" : tooling === undefined ? "Checking" : "Needs attention"}</span>
          </div>
          {#if provider.id === "github" && !ready && tooling?.github_token?.source && !tooling.github_token.ready}
            <span class="enterprise-hint">The configured GitHub token was rejected. Correct or remove it, then restart Forge.</span>
          {:else if provider.id === "github" && !ready && enterpriseHost && tooling?.gh?.available && !tooling.gh.authenticated && !accounts.some((account) => account.host.toLowerCase() === enterpriseHost.toLowerCase())}
            <span class="enterprise-hint">For {enterpriseHost}, run <code>gh auth login <span class="command-flag">--hostname</span> {enterpriseHost}</code>, then check again.</span>
          {/if}
          {#each accounts as account (account.host)}
            <div class="account-actions">
              <span>{account.host}{account.login ? ` · @${account.login}` : ""}</span>
              {#if provider.id !== "github" || account.host !== "github.com"}<Button onclick={() => onChooseRepositories(provider.id, account.host)}>Choose repositories</Button>{/if}
            </div>
          {/each}
          {#if !ready && expanded === provider.id && !(provider.id === "github" && enterpriseHost)}
            <ProviderConnect provider={provider.id} {githubSignIn} onCancel={() => { expanded = ""; }} onConnected={(host, login) => {
              connected[`${provider.id}/${host}`] = { kind: provider.id, host, login };
              expanded = "";
              if (provider.id === "github") onCheckAgain();
            }} />
          {:else if !ready && !(provider.id === "github" && enterpriseHost)}
            <Button onclick={() => { expanded = provider.id; }}>Connect</Button>
          {/if}
        </div>
      </div>
    {/each}
  </div>
  {#if retryError}<p role="alert">{retryError}</p>{/if}
  <div class="readiness-actions">
    <Button disabled={retrying} onclick={() => { refreshAccounts(); onCheckAgain(); }}>Check again</Button>
    {#if ghReady}<Button tone="info" surface="solid" onclick={onContinueGitHub}>Continue with GitHub</Button>{/if}
  </div>
</div>

<style>
  .provider-readiness {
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

  .provider-status--attention {
    color: var(--accent-yellow);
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
