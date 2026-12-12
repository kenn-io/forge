<script lang="ts">
  import {
    CopyCommand,
    StatusDot,
    type StatusDotStatus,
  } from "@kenn-io/kit-ui";
  // ToolingStatusBlock renders the daemon's view of git and
  // provider CLI availability/authentication. It is consumed by the
  // First Run Panel (gates provider-dependent actions) and the New
  // Worktree sheet (gates the PR/issue source radios). The block itself
  // is informational - it never blocks a flow, it just tells the user
  // what is missing and how to recover.

  import type { ToolingStatusValue } from "../../stores/tooling-status.svelte.ts";

  interface Props {
    tooling: ToolingStatusValue | undefined;
    // When the daemon cannot detect tooling state at all (the
    // /api/tooling endpoint failed, or the host has not pushed yet),
    // hide the block entirely. The parent decides whether to fall
    // back to a global "tooling unavailable" notice.
    hideWhenUnknown?: boolean;
  }

  let { tooling, hideWhenUnknown = false }: Props = $props();

  type ToolStatus = "ok" | "missing" | "unauthed" | "unknown";
  type ProviderToolName = "gh" | "glab";

  const semanticStatuses: Record<ToolStatus, StatusDotStatus> = {
    ok: "idle",
    missing: "unclean",
    unauthed: "waiting",
    unknown: "stale",
  };
  type ProviderTooling = NonNullable<ToolingStatusValue[ProviderToolName]>;

  const providerToolNames: ProviderToolName[] = ["gh", "glab"];
  const installURLs: Record<ProviderToolName, string> = { gh: "https://github.com/cli/cli#installation", glab: "https://docs.gitlab.com/cli/" };

  const gitStatus = $derived<ToolStatus>(
    tooling?.git
      ? (tooling.git.available ? "ok" : "missing")
      : "unknown",
  );

  function providerCliStatus(tool: ProviderTooling | undefined): ToolStatus {
    if (!tool) return "unknown";
    if (!tool.available) return "missing";
    return tool.authenticated ? "ok" : "unauthed";
  }

  const gitDetail = $derived.by(() => {
    if (!tooling?.git) return "";
    if (tooling.git.available) {
      return tooling.git.version
        ? `Available (${tooling.git.version})`
        : "Available";
    }
    return "Not found on PATH";
  });

  function providerCliDetail(tool: ProviderTooling | undefined): string {
    if (!tool) return "";
    if (!tool.available) return "Not installed (optional)";
    if (!tool.authenticated) return tool.host ? `Not authenticated on ${tool.host}` : "Not authenticated";
    const userPart = tool.user ? `as ${tool.user}` : "";
    const hostPart = tool.host ? `on ${tool.host}` : "";
    const tail = [userPart, hostPart].filter(Boolean).join(" ");
    return tail ? `Authenticated ${tail}` : "Authenticated";
  }

  const showBlock = $derived(
    !hideWhenUnknown || gitStatus !== "unknown" ||
      providerToolNames.some((name) => providerCliStatus(tooling?.[name]) !== "unknown"),
  );

  function gitStatusLabel(status: ToolStatus): string {
    switch (status) {
      case "ok":
        return "git available";
      case "missing":
        return "git missing";
      default:
        return "git status unavailable";
    }
  }

  function providerStatusLabel(providerToolName: ProviderToolName, status: ToolStatus): string {
    switch (status) {
      case "ok":
        return `${providerToolName} authenticated`;
      case "missing":
        return `${providerToolName} CLI missing`;
      case "unauthed":
        return `${providerToolName} authentication required`;
      default:
        return `${providerToolName} status unavailable`;
    }
  }
</script>

{#if showBlock}
  <section class="tooling-block" aria-label="Tooling status">
    <h3 class="tooling-block__title">Tooling</h3>
    <ul class="tooling-block__list">
      <li class="tooling-row" data-status={gitStatus}>
        <div class="tooling-row__main">
          <span class="tooling-row__status">
            <StatusDot animated status={semanticStatuses[gitStatus]} label={gitStatusLabel(gitStatus)} size={8} />
          </span>
          <span class="tooling-row__name">git</span>
          <span class="tooling-row__detail">{gitDetail}</span>
        </div>
        {#if gitStatus === "missing"}
          <p class="tooling-row__recovery">
            <a href="https://git-scm.com/install/" target="_blank" rel="noopener noreferrer">Install git</a>
          </p>
        {/if}
      </li>

      {#each providerToolNames as providerToolName (providerToolName)}
        {@const providerTool = tooling?.[providerToolName]}
        {@const status = providerCliStatus(providerTool)}
        <li class="tooling-row" data-status={status}>
          <div class="tooling-row__main">
            <span class="tooling-row__status">
              <StatusDot animated status={status === "missing" ? "quiet" : semanticStatuses[status]} label={providerStatusLabel(providerToolName, status)} size={8} />
            </span>
            <span class="tooling-row__name">{providerToolName}</span>
            <span class="tooling-row__detail">{providerCliDetail(providerTool)}</span>
          </div>
          {#if status === "missing"}
            <div class="tooling-row__recovery">
              <a href={installURLs[providerToolName]} target="_blank" rel="noopener noreferrer">Install {providerToolName}</a>
            </div>
          {/if}
          {#if status === "unauthed"}
            <div class="tooling-row__recovery">
              Authenticate with:
              <CopyCommand command={`${providerToolName} auth login`} label={`${providerToolName} auth command`} />
            </div>
          {/if}
        </li>
      {/each}
    </ul>
  </section>
{/if}

<style>
  .tooling-block {
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding: 12px;
    border: 1px solid var(--border-muted);
    border-radius: var(--radius-md, 8px);
    background: var(--bg-surface);
  }

  .tooling-block__title {
    margin: 0;
    font-size: var(--font-size-xs);
    font-weight: 600;
    text-transform: var(--label-transform, uppercase);
    letter-spacing: var(--letter-spacing-label, 0.05em);
    color: var(--text-muted);
  }

  .tooling-block__list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .tooling-row {
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .tooling-row__main {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: var(--font-size-md);
  }

  .tooling-row__status {
    width: 10px;
    display: flex;
    justify-content: center;
    flex-shrink: 0;
  }

  .tooling-row__name {
    font-family: var(--font-mono, monospace);
    font-weight: 600;
  }

  .tooling-row__detail {
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
  }

  .tooling-row__recovery {
    margin: 0;
    padding-left: 16px;
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }
</style>
