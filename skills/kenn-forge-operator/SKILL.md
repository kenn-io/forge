---
name: kenn-forge-operator
description: Use when setting up or operating kenn-forge to find and triage repository work, connect an agent, or inspect a disposable development stack.
metadata:
  type: Skill
  status: stable
  generated: { by: codex/gpt-6, at: "2026-12-20T06:07:39Z" }
---

# Kenn Forge Operator

## Choose the source

- A local checkout answers questions about its files and checked-out revision; it does not prove provider PR state. Check its remote, branch and `git rev-parse HEAD`. Git uses its own credential configuration for remote operations. [First-run setup](../../docs/quickstart.md) can register an existing checkout without an account; Forge persists the project's local path for workspaces.
- A provider-backed Forge mirror answers PR, issue and activity questions from cached sync data. Select the host and repositories in setup or **Settings → Repositories**, then sync. Forge persists configuration and its SQLite cache; credentials come from configured repository, owner or host token sources, or supported provider CLI fallback. GitHub App reads and user-attributed writes may use different identities. See [credentials](../../docs/configuration.md#credentials); never print tokens.
- A disposable development stack is for working on Forge itself, not a fresh provider mirror. Follow [kenn-forge-ephemeral-dev](../kenn-forge-ephemeral-dev/SKILL.md): it generates config and copies the source database by default, with provider sync disabled. Its copied data may be stale; `-fresh-db` is empty, and `-sync` opts in to provider reads using the generated configuration's credential sources.

## Establish a useful read

Select the intended config path; for a disposable stack take `config_path` from its verified status file. For a stopped provider-backed Forge, follow [first-run setup](../../docs/quickstart.md) and start the selected daemon with `kenn-forge daemon start --config "$CONFIG_PATH"`. Run `kenn-forge mcp quickstart --config "$CONFIG_PATH"` and `kenn-forge mcp status --config "$CONFIG_PATH" --json`. Quickstart prints connection guidance; it does not switch the client. Connect the client using that guidance and confirm its endpoint matches the active listener (and the selected status file's `mcp_url` when present). Stop if the listener is unavailable or does not match. Use that same listener for the initial read and revision recheck.

Call `kenn_forge_list_repos` and identify provider, host, stable repository ID and sync completion/error. Copy `platform_host` and `platform_repo_id` (or `bitbucket_repository_uuid` for Bitbucket Cloud) into later repository and item references; see [repository identity](../../docs/kenn-forge-mcp.md#review-workflow). Use `kenn_forge_get_item_context` for a known PR or issue. For an unknown PR, search with `kenn_forge_search_items` and the appropriate state, including `all` when needed; heed result limits and hints. For open-list scans, follow `kenn_forge_list_pull_contexts` `next_offset` until exhausted. PR context exposes cached `pull_status.head_sha`, not the head branch: obtain the branch and current head for that PR from an authorized live provider read. Report provider, repository, branch, revision and cache freshness; if evidence is unavailable, say so.

An absent repository or item can mean it has not been selected or synced, access was denied, or the item does not exist. Check selection, sync errors, filters and the credential actually used first; a provider 404 can also hide a private resource. Only call a PR nonexistent when an authoritative read with adequate access establishes that. Request a targeted sync when appropriate; do not propose a broader sync as the first diagnosis. A default disposable launch or backend running with `--disable-sync` cannot refresh; rerunning with `-sync` in its live directory only returns its status. Leave it running and report its copy as stale. Select and verify an authorized sync-enabled mirror, refresh there and re-read on its listener; compare its head against a fresh provider read before calling that mirror current. A shimmed `gh pr view` can return the same cached head, so it is not proof of a live provider read.

## Triage and act

Use cached lists for triage and item context for plausible matches. Cached checks, reviews and mergeability are evidence, not permission. Before acting on any PR, even one whose mirror appears unchanged, verify its head with a fresh provider read and check current checks, reviews and permissions using fresh authoritative data. Inspection is read-only; drafting, publishing a comment or review, and merging are separate actions with separate authorization. If a provider may have accepted a write but the response was lost, inspect the provider's current state for that exact operation before retrying; report ambiguity if it cannot be resolved.

## Agents and links

Check registration with `kenn-forge agent setup --config "$CONFIG_PATH" --check`, listener availability with `kenn-forge mcp status --config "$CONFIG_PATH" --json`, and hook trust separately in the agent client. Setup may offer a trust prompt; review it rather than assuming registration grants trust. `kenn-forge agent-hook status --config "$CONFIG_PATH"` inspects Forge hook registration. See [MCP setup](../../docs/kenn-forge-mcp.md).

For a workspace handoff, inspect configured targets and existing runtimes with `kenn_forge_list_agent_targets` and `kenn_forge_list_workspace_agent_sessions`. After an interrupted or ambiguous launch, follow `kenn_forge_spawn_workspace_with_agent` recovery guidance, but resume with the same message only when non-delivery is established or the original daemon still holds the matching attempt. After restart or unclear daemon continuity, inspect the existing runtime and report unresolved delivery without replaying the prompt. Never repeat a source launch when its outcome is uncertain. A follow-up addresses an existing runtime; if its response is lost, report uncertain delivery without replaying it. Initial-message state covers the launch prompt, not a follow-up.

Provider issue links and Forge workspace tracking do not authorize writes to Kata. Kata owns task data; Forge owns associations. Inspect workspace targets and the Kata tab's effective links, including intrinsic, direct and inherited origin, and the selected daemon before using a link. Only a direct workspace association can be unlinked there; use Kata itself for separately authorized task changes. See [Kata integration](../../context/kata-mode.md).

## Development stack readiness

Choose the worktree and inspect only `<work-dir>/dev-ephemeral.json` before using the [launcher](../kenn-forge-ephemeral-dev/SKILL.md); do not replace a partially live stack or its data. Confirm its worktree and config, then compare each recorded PID's trimmed `ps -p PID -o lstart=` with its corresponding `pid_started_at`, `backend_started_at` or `frontend_started_at`. A missing or mismatched process is not the recorded process. For at most 30 seconds, repeat those identity checks and GET both recorded URLs with a one-second timeout, retrying every two seconds; all three identities must match and both responses be HTTP 2xx or 3xx. Report each failed PID or URL and the status path if degraded. If no stack needs preserving, launch from the selected worktree with `make dev-ephemeral ARGS="-work-dir <work-dir>"` and check that same status file. The [inspector](../dev-ephemeral-running-instances/SKILL.md), when explicitly invoked, discovers `*/kenn-forge/tmp/**/dev-ephemeral.json` under its worktrees root, not arbitrary selected files. Read the revision again after readiness; a running stack does not refresh its mirror.
