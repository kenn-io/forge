<script lang="ts">
  import { Effect } from "effect";
  import { Button, Card, Chip, formatRelativeTime, overlayScrollbars, type ChipTone } from "@kenn-io/kit-ui";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { executeGeneratedApiRequest } from "../../api/generated-api.js";
  import {
    providerHostRouteParams,
    providerRouteParams,
    providerUsesHostRoute,
  } from "../../api/provider-routes.js";
  import { apiErrorMessage } from "../../api/runtime.js";
  import type { RepoSecurityAlert, RepoSecurityAlerts, RepoSecurityScannerStatus } from "../../api/types.js";
  import { ExternalLinkIcon, ShieldAlertIcon, ShieldCheckIcon } from "../../icons.js";
  import Modal from "../shared/Modal.svelte";
  import {
    formatRepoSecurityBreakdown,
    localDateTimeLabel,
    repoKey,
    repoSecurityWebURL,
    securityAlertKindLabel,
    securityHasData,
    securitySeverityLabel,
    securityStatusLabel,
    shouldShowPlatformHost,
    type RepoSummaryCard,
  } from "./repoSummary.js";

  interface Props {
    summary: RepoSummaryCard;
    onclose: () => void;
  }

  let { summary, onclose }: Props = $props();

  const appRuntime = getAppRuntime();
  const key = $derived(repoKey(summary));
  const showPlatformHost = $derived(shouldShowPlatformHost(summary));
  const providerSecurityURL = $derived(repoSecurityWebURL(summary));

  let loading = $state(true);
  let loadError = $state<string | null>(null);
  let response = $state.raw<RepoSecurityAlerts | null>(null);
  let reloadToken = $state(0);

  const effectiveSummary = $derived(response?.summary ?? summary.security);
  const alerts = $derived<RepoSecurityAlert[]>(response?.alerts ?? []);
  const scanners = $derived<RepoSecurityScannerStatus[]>(effectiveSummary?.scanners ?? []);

  function severityTone(severity: string | undefined): ChipTone {
    switch ((severity ?? "").toLowerCase()) {
      case "critical":
      case "high":
        return "danger";
      case "medium":
      case "moderate":
        return "warning";
      case "low":
        return "info";
      default:
        return "muted";
    }
  }

  function scannerStatusTone(status: string): ChipTone {
    switch (status) {
      case "ok":
        return "success";
      case "permission_denied":
        return "warning";
      case "error":
        return "danger";
      default:
        return "muted";
    }
  }

  function scannerStatusText(status: string): string {
    switch (status) {
      case "ok":
        return "Synced";
      case "permission_denied":
        return "No access";
      case "disabled":
        return "Disabled";
      case "unsupported":
        return "Unsupported";
      case "error":
        return "Sync error";
      default:
        return "Not synced";
    }
  }

  function packageLabel(alert: RepoSecurityAlert): string {
    if (alert.package_ecosystem && alert.package_name) {
      return `${alert.package_ecosystem}/${alert.package_name}`;
    }
    return alert.package_name || "";
  }

  $effect(() => {
    const ref = {
      provider: summary.repo.provider,
      platformHost: summary.repo.platform_host,
      owner: summary.repo.owner,
      name: summary.repo.name,
      repoPath: summary.repo.repo_path,
    };
    void reloadToken;
    loading = true;
    loadError = null;
    response = null;

    const execution = appRuntime.runCommand(
      executeGeneratedApiRequest("load repository security alerts", (client, signal) =>
        providerUsesHostRoute(ref)
          ? client.RepositoriesService.listRepoSecurityAlertsOnHost(providerHostRouteParams(ref), { signal })
          : client.RepositoriesService.listRepoSecurityAlerts(providerRouteParams(ref), { signal }),
      ).pipe(
        Effect.tap((data) =>
          Effect.sync(() => {
            response = data;
            loading = false;
          }),
        ),
        Effect.catch((failure) =>
          Effect.sync(() => {
            loadError =
              failure._tag === "ApiProblemError"
                ? apiErrorMessage(failure.problem, "Failed to load security alerts.")
                : failure.cause instanceof Error
                  ? failure.cause.message
                  : "Failed to load security alerts.";
            loading = false;
          }),
        ),
        Effect.asVoid,
      ),
      {
        operation: "repositories.security-alerts.read",
        safeContext: { surface: "repositories" },
        onFailure: () => undefined,
      },
    );

    return () => execution.interrupt();
  });
</script>

<Modal
  open
  ariaLabel={`Security alerts for ${key}`}
  width={760}
  frameId="repo-security-modal"
  onClose={onclose}
>
  <div class="security-modal">
    <header class="security-modal__header">
      <div class="security-modal__title-group">
        <h2>Security alerts in {key}</h2>
        {#if showPlatformHost}
          <Chip size="xs" tone="muted" uppercase={false}>
            {summary.platform_host}
          </Chip>
        {/if}
      </div>
      <div class="security-modal__header-actions">
        {#if providerSecurityURL}
          <a
            class="security-modal__external-link"
            href={providerSecurityURL}
            target="_blank"
            rel="noopener noreferrer"
          >
            Open on {summary.platform_host}
            <ExternalLinkIcon size="12" strokeWidth="2" aria-hidden="true" />
          </a>
        {/if}
        <Button size="sm" type="button" onclick={onclose}>
          Close
        </Button>
      </div>
    </header>

    <div class="security-modal__body" {@attach overlayScrollbars({ axis: "y" })}>
      {#if effectiveSummary}
        <Card level="default" padding="sm" class="security-modal__overview">
          <div class="security-modal__overview-main">
            {#if securityHasData(effectiveSummary) && effectiveSummary.open_count > 0}
              <ShieldAlertIcon size="16" aria-hidden="true" />
              <strong>{formatRepoSecurityBreakdown(effectiveSummary)}</strong>
            {:else if effectiveSummary.status === "available"}
              <ShieldCheckIcon size="16" aria-hidden="true" />
              <strong>0 open vulnerabilities</strong>
            {:else}
              <ShieldAlertIcon size="16" aria-hidden="true" />
              <strong>{securityStatusLabel(effectiveSummary)}</strong>
            {/if}
            {#if effectiveSummary.distinct_cve_count > 0}
              <Chip size="xs" tone="danger" uppercase={false}>
                {effectiveSummary.distinct_cve_count} {effectiveSummary.distinct_cve_count === 1 ? "CVE" : "CVEs"}
              </Chip>
            {/if}
            {#if effectiveSummary.fix_available_count > 0}
              <Chip size="xs" tone="success" uppercase={false}>
                {effectiveSummary.fix_available_count} with fix
              </Chip>
            {/if}
            {#if effectiveSummary.stale}
              <Chip size="xs" tone="warning" uppercase={false}>
                Stale
              </Chip>
            {/if}
            {#if effectiveSummary.partial}
              <Chip size="xs" tone="warning" uppercase={false}>
                Partial
              </Chip>
            {/if}
          </div>
          {#if effectiveSummary.last_synced_at}
            <span class="security-modal__sync-time" title={localDateTimeLabel(effectiveSummary.last_synced_at)}>
              Last updated {formatRelativeTime(effectiveSummary.last_synced_at)}
            </span>
          {/if}
        </Card>
      {/if}

      {#if scanners.length > 0}
        <section class="security-modal__scanners" aria-label="Security scanners">
          <h3>Scanners</h3>
          <div class="security-modal__scanner-list">
            {#each scanners as scanner (scanner.scanner_id)}
              <Card level="default" padding="sm" class="security-modal__scanner-row">
                <div class="security-modal__scanner-meta">
                  <strong>{scanner.scanner_name || scanner.scanner_id}</strong>
                  <Chip size="xs" tone="muted" uppercase={false}>
                    {securityAlertKindLabel(scanner.kind)}
                  </Chip>
                  <Chip size="xs" tone={scannerStatusTone(scanner.status)} uppercase={false}>
                    {scannerStatusText(scanner.status)}
                  </Chip>
                  {#if scanner.last_synced_at}
                    <span class="security-modal__muted" title={localDateTimeLabel(scanner.last_synced_at)}>
                      Synced {formatRelativeTime(scanner.last_synced_at)}
                    </span>
                  {/if}
                </div>
                {#if scanner.status_reason}
                  <p class="security-modal__scanner-reason">{scanner.status_reason}</p>
                {/if}
              </Card>
            {/each}
          </div>
        </section>
      {/if}

      {#if loading}
        <p class="security-modal__state">Loading security alerts...</p>
      {:else if loadError}
        <div class="security-modal__state security-modal__state--error">
          <p>{loadError}</p>
          <Button size="sm" type="button" onclick={() => (reloadToken += 1)}>
            Retry
          </Button>
        </div>
      {:else if alerts.length > 0}
        <section class="security-modal__alerts" aria-label="Open alerts">
          <h3>Open alerts ({alerts.length})</h3>
          <div class="security-modal__alert-list">
            {#each alerts as alert (`${alert.scanner_id}:${alert.external_id}`)}
              <Card level="default" padding="sm" class="security-modal__alert-row">
                <div class="security-modal__alert-head">
                  <Chip size="xs" tone={severityTone(alert.severity)} uppercase={false}>
                    {securitySeverityLabel(alert.severity)}
                  </Chip>
                  <Chip size="xs" tone="muted" uppercase={false}>
                    {securityAlertKindLabel(alert.kind)}
                  </Chip>
                  {#if alert.scanner_name || alert.scanner_id}
                    <Chip size="xs" tone="muted" uppercase={false}>
                      {alert.scanner_name || alert.scanner_id}
                    </Chip>
                  {/if}
                  {#if alert.web_url}
                    <a
                      class="security-modal__alert-title"
                      href={alert.web_url}
                      target="_blank"
                      rel="noopener noreferrer"
                    >
                      <span>{alert.title}</span>
                      <ExternalLinkIcon size="12" strokeWidth="2" aria-hidden="true" />
                    </a>
                  {:else}
                    <span class="security-modal__alert-title-text">{alert.title}</span>
                  {/if}
                </div>

                <div class="security-modal__alert-details">
                  {#if alert.cve_id}
                    <Chip size="xs" tone="danger" uppercase={false}>{alert.cve_id}</Chip>
                  {/if}
                  {#if alert.advisory_id && alert.advisory_id !== alert.cve_id}
                    <Chip size="xs" tone="muted" uppercase={false}>{alert.advisory_id}</Chip>
                  {/if}
                  {#if packageLabel(alert)}
                    <span class="security-modal__code">{packageLabel(alert)}</span>
                  {/if}
                  {#if alert.manifest_path}
                    <span class="security-modal__muted">in <code>{alert.manifest_path}</code></span>
                  {/if}
                  {#if alert.vulnerable_version_range}
                    <span class="security-modal__muted">affected <code>{alert.vulnerable_version_range}</code></span>
                  {/if}
                  {#if alert.patched_version}
                    <Chip size="xs" tone="success" uppercase={false}>
                      Fix: {alert.patched_version}
                    </Chip>
                  {:else if alert.kind === "dependency"}
                    <span class="security-modal__muted">No patched version yet</span>
                  {/if}
                </div>
              </Card>
            {/each}
          </div>
        </section>
      {:else if effectiveSummary?.status === "available"}
        <p class="security-modal__state">No open vulnerability alerts were reported by the latest sync.</p>
      {:else if effectiveSummary?.status === "stale"}
        <p class="security-modal__state">No open vulnerability alerts were reported by the last successful sync.</p>
      {:else if effectiveSummary?.status === "permission_denied"}
        <p class="security-modal__state">
          {effectiveSummary.status_reason || "Security alerts could not be read with the current credentials. Grant Dependabot alerts: read access and resync."}
        </p>
      {:else if effectiveSummary?.status === "disabled"}
        <p class="security-modal__state">
          {effectiveSummary.status_reason || "Security alerts are disabled for this repository."}
        </p>
      {:else if effectiveSummary?.status === "unsupported"}
        <p class="security-modal__state">
          No security alert scanner is configured for this provider yet.
        </p>
      {:else if effectiveSummary?.status === "error"}
        <p class="security-modal__state security-modal__state--error">
          {effectiveSummary.status_reason || "The last security alert sync failed."}
        </p>
      {:else}
        <p class="security-modal__state">
          Security alerts have not synced for this repository yet. Run a sync to check for open alerts.
        </p>
      {/if}
    </div>
  </div>
</Modal>

<style>
  :global(.kit-modal-panel:has(.security-modal)) {
    width: min(760px, calc(100vw - 24px));
    max-height: min(760px, calc(100vh - 24px));
  }

  :global(.kit-modal-body:has(> .modal-scope > .security-modal)) {
    padding: 0;
    overflow: hidden;
  }

  .security-modal {
    max-height: min(760px, calc(100vh - 24px));
    display: grid;
    grid-template-rows: auto minmax(0, 1fr);
  }

  .security-modal__header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-3);
    padding: 14px 16px;
    border-bottom: 1px solid var(--border-muted);
  }

  .security-modal__title-group,
  .security-modal__header-actions {
    display: flex;
    align-items: center;
    gap: var(--space-2);
    flex-wrap: wrap;
  }

  .security-modal__title-group {
    min-width: 0;
  }

  .security-modal__title-group h2 {
    color: var(--text-primary);
    font-size: var(--font-size-lg);
    font-weight: 600;
  }

  .security-modal__external-link {
    display: inline-flex;
    align-items: center;
    gap: var(--space-1);
    color: var(--accent-blue);
    font-size: var(--font-size-sm);
    text-decoration: none;
  }

  .security-modal__external-link:hover {
    text-decoration: underline;
  }

  .security-modal__body {
    min-height: 0;
    display: flex;
    flex-direction: column;
    gap: var(--space-4);
    overflow-y: auto;
    padding: 16px;
  }

  :global(.security-modal__overview) {
    display: flex;
    align-items: center;
    justify-content: space-between;
    flex-wrap: wrap;
    gap: var(--space-2);
  }

  .security-modal__overview-main {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: var(--space-2);
    color: var(--text-primary);
    font-size: var(--font-size-sm);
  }

  .security-modal__sync-time,
  .security-modal__muted {
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }

  .security-modal__scanners,
  .security-modal__alerts {
    display: flex;
    flex-direction: column;
    gap: var(--space-2);
  }

  .security-modal__scanners h3,
  .security-modal__alerts h3 {
    color: var(--text-secondary);
    font-size: var(--font-size-xs);
    font-weight: 600;
    letter-spacing: var(--letter-spacing-label, 0.04em);
    text-transform: var(--label-transform, uppercase);
  }

  .security-modal__scanner-list,
  .security-modal__alert-list {
    display: flex;
    flex-direction: column;
    gap: var(--space-2);
  }

  :global(.security-modal__scanner-row),
  :global(.security-modal__alert-row) {
    display: flex;
    flex-direction: column;
    gap: var(--space-2);
  }

  .security-modal__scanner-meta,
  .security-modal__alert-head,
  .security-modal__alert-details {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: var(--space-2);
  }

  .security-modal__scanner-meta strong {
    color: var(--text-primary);
    font-size: var(--font-size-sm);
  }

  .security-modal__scanner-reason {
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
  }

  .security-modal__alert-title,
  .security-modal__alert-title-text {
    display: inline-flex;
    align-items: center;
    gap: var(--space-1);
    color: var(--text-primary);
    font-size: var(--font-size-sm);
    font-weight: 600;
    text-decoration: none;
  }

  .security-modal__alert-title:hover {
    color: var(--accent-blue);
    text-decoration: underline;
  }

  .security-modal__code,
  .security-modal__muted code {
    font-family: var(--font-mono);
    font-size: var(--font-size-xs);
    color: var(--text-secondary);
  }

  .security-modal__state {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-3);
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
  }

  .security-modal__state--error {
    color: var(--accent-red);
  }
</style>
