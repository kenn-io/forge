---
name: kenn-forge-operator
description: Use when setting up or operating kenn-forge to find and triage repository work, connect an agent, or inspect a disposable development stack.
metadata:
  type: Skill
  status: stable
  generated: { by: codex/gpt-6, at: "2026-12-20T05:57:32Z" }
---

# Kenn Forge Operator

## Choose the source

- A local checkout answers questions about its files and checked-out revision; it does not prove provider PR state. Check its remote, branch and `git rev-parse HEAD`. Git uses its own credential configuration for remote operations.
- A provider-backed Forge mirror answers PR, issue and activity questions from cached sync data. Select the host and repositories in setup or **Settings → Repositories**, then sync. Forge persists configuration and its SQLite cache; credentials come from configured repository, owner or host token sources, or supported provider CLI fallback. GitHub App reads and user-attributed writes may use different identities. See [credentials](../../docs/configuration.md#credentials); never print tokens.
- A disposable development stack is for working on Forge itself, not a fresh provider mirror. Follow [kenn-forge-ephemeral-dev](../kenn-forge-ephemeral-dev/SKILL.md): it generates config and copies the source database by default, with provider sync disabled. Its copied data may be stale; `-fresh-db` is empty, and `-sync` opts in to provider reads using the generated configuration's credential sources.

## Establish a useful read

Connect to the intended running Forge using `kenn-forge mcp quickstart`; use `kenn-forge mcp status --json` to inspect the active listener. Call `kenn_forge_list_repos` and identify provider, host, stable repository ID and sync completion/error. Then use `kenn_forge_get_item_context` for the requested PR or issue, or `kenn_forge_list_pull_contexts` for a page of PRs. Report the repository, branch and head revision returned, and the cache's freshness. If the item or revision is missing, say so rather than guessing.

An absent repository or item can mean it has not been selected or synced, access was denied, or the item does not exist. Check selection, sync errors, filters and the credential actually used first; a provider 404 can also hide a private resource. Use an authorized provider read when Forge lacks evidence or reports it stale. Only call a PR nonexistent when an authoritative read with adequate access establishes that. Request a targeted sync when appropriate; do not propose a broader sync as the first diagnosis. Re-read the item after refresh and compare its head revision before reporting a current result.

## Triage and act

Use cached lists for triage and item context for plausible matches. Cached checks, reviews and mergeability are evidence, not permission. Before acting on a changed PR, verify its current head, checks, review and permissions using fresh authoritative data. Inspection is read-only; drafting, publishing a comment or review, and merging are separate actions with separate authorization. If a provider may have accepted a write but the response was lost, inspect the provider's current state for that exact operation before retrying; report ambiguity if it cannot be resolved.

## Agents and links

Check registration with `kenn-forge agent setup --check`, listener availability with `kenn-forge mcp status --json`, and hook trust separately in the agent client. Setup may offer a trust prompt; review it rather than assuming registration grants trust. `kenn-forge agent-hook status` inspects Forge hook registration. See [MCP setup](../../docs/kenn-forge-mcp.md).

For a workspace handoff, inspect configured targets and existing runtimes with `kenn_forge_list_agent_targets` and `kenn_forge_list_workspace_agent_sessions`. After an interrupted or ambiguous launch, follow the recovery instructions on `kenn_forge_spawn_workspace_with_agent`: resume only with the returned workspace/runtime IDs, target and same initial message, or inspect the existing PR/issue workspace as directed. Never repeat a source launch when its outcome is uncertain. A follow-up message addresses an existing runtime; check the initial-message state before sending to avoid duplicate delivery.

Provider issue links and Forge workspace tracking do not authorize writes to Kata. Kata owns task data; Forge owns associations. Inspect workspace targets and the Kata tab's effective links, including intrinsic, direct and inherited origin, and the selected daemon before using a link. Only a direct workspace association can be unlinked there; use Kata itself for separately authorized task changes. See [Kata integration](../../context/kata-mode.md).

## Development stack readiness

Choose the worktree and one `<work-dir>/dev-ephemeral.json` path. Follow the [launcher](../kenn-forge-ephemeral-dev/SKILL.md) and [inspector](../dev-ephemeral-running-instances/SKILL.md); the inspector discovers `*/kenn-forge/tmp/**/dev-ephemeral.json` under its worktrees root, so check a different selected path directly. Confirm the worktree and process ownership before treating a stale file as live or launching again. Check all three recorded PIDs and both HTTP endpoints; wait boundedly for a late bind and report a dying child or unreachable endpoint as degraded with the status path. Read the revision again after readiness; a running stack does not refresh its mirror.
