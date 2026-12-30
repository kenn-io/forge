---
type: Guide
title: "Kenn Forge MCP"
description: "Forge can expose cached maintainer workflows to local MCP clients from the running daemon."
generated: { by: claude-code/claude-opus-5-6, at: "2026-12-22T10:20:14Z" }
---

# Kenn Forge MCP

Forge can expose cached maintainer workflows to local MCP clients from the
running daemon. The companion reads the same in-process repository, activity,
workflow, and workspace services as the UI. It does not force provider refreshes
or add provider mutations.

To connect installed Claude Code and Codex clients, run `kenn-forge agent setup`
(which starts Forge automatically if it is stopped and MCP is enabled). To
verify the connection, run `kenn-forge agent setup --check`, or pass `--print`
to print manual registration commands (neither starts Forge). Outside
Forge-launched terminals, export `KENN_FORGE_API_TOKEN` from the reported
`token_path` when authentication is enabled.

After you upgrade Forge, rerun setup to update existing hooks. In a terminal,
setup lists new or changed Codex hooks and asks whether to trust them; the
default is no. If you decline, or setup doesn't ask, review new or changed hooks
in Codex's `/hooks`.

`kenn_forge_list_activity`, `kenn_forge_search_items`,
`kenn_forge_find_review_candidates`, `kenn_forge_get_item_context`, and
`kenn_forge_list_pull_contexts` may return `hints` explaining empty results or
lowered limits. Each hint includes a `code` (`excluded_drafts`,
`excluded_closed`, `excluded_default_state`, `every_word_required`, or
`limit_lowered`), a `message`, and an optional `retry_with` object containing
retry arguments.

The tool list exposes 23 curated tools by default, and 24 when Kata task
targets are available.

## On by default

When you omit `mcp.enabled` and `mcp.port`, the companion runs on Forge's own
port if `host` is a loopback IP, such as `127.0.0.1` or `::1`, and Forge is not
an execution worker. Other hosts, such as `0.0.0.0` or a tailnet IP, require
`enabled = true`. With the default backend port, the endpoint is:

```text
http://127.0.0.1:8091/mcp
```

To turn it off, save this in `~/.kenn/forge/config.toml`:

```toml
[mcp]
enabled = false
```

If you set `enabled = true` without a `port`, the companion also uses Forge's
own port. To use a separate loopback listener, set `port`. A saved `port` with
`enabled` omitted keeps the companion off.

Older versions dropped `enabled = false` when saving. Configurations with no
`enabled` key and no MCP port start serving `/mcp` after upgrade when the
default applies, so set `enabled = false` to keep it off.

After changing MCP enablement or its listener port, choose **Restart now** in Settings. You can also restart the daemon in a terminal:

```sh
kenn-forge daemon restart
```

Loopback MCP follows `[api].require_auth`, the same as the HTTP API. When
authentication is enabled, send the daemon bearer token. Runtime discovery
publishes the resolved MCP listener and URL, and `kenn-forge daemon status --json`
shows both the listener address and the token file path.

While MCP is enabled, `/mcp` on the main listener also accepts daemon bearer
holders and, with `[api.tailscale_serve]`, allowlisted Serve users and holders
of its `app_capability`. `/api/ping` reports `mcp_url` on the origin the caller
used, so a client that reaches Forge through Tailscale Serve discovers the
Serve URL.

For a machine-readable listener list, run:

```sh
kenn-forge mcp status --json
```

The command returns an array with `pid`, `transport: "http"`, `url`,
`backend_url`, and an optional `token_path`. It reports the active listener,
including when saved settings require a restart. If the daemon is stopped or
the companion is inactive, it returns `[]` and never starts either. Use
`--config` to select another configuration and `--timeout` to set the daemon
request timeout. Token contents never appear in the output. For client
configuration and restart guidance, run `kenn-forge mcp quickstart`.

For Claude Code and Codex, use `kenn-forge agent setup` instead of the manual
steps below. For MCP clients that speak stdio or cannot export
`KENN_FORGE_API_TOKEN`, use the stdio relay:

```sh
kenn-forge mcp serve
```

The relay forwards newline-delimited JSON-RPC over stdin and stdout to the
selected Forge daemon's `/mcp` endpoint. To connect to a remote daemon, use
your [saved remote](configuration.md#remote-client) (including its certificate
and credential provider), or pass `--server https://forge.example.test` and set
`KENN_FORGE_TOKEN`. In either case, all tool calls run on the selected daemon
with that credential's permissions, and file paths refer to the remote host.

Without a remote, or when you pass `--local`, the relay finds the active local
listener and reads `auth_token` from disk, repeating that discovery after a
daemon restart or token rotation. In both modes, the relay starts no daemon,
opens no SQLite database, and binds no port. You can also pass `--config` to
select another Forge config file, or `--timeout` to set the per-request
timeout.

```json
{
  "mcpServers": {
    "kenn-forge": {
      "command": "kenn-forge",
      "args": ["mcp", "serve"]
    }
  }
}
```

For other MCP clients, configure the HTTP URL by hand. Clients
that accept a JSON server catalog typically use a shape like this:

```json
{
  "mcpServers": {
    "kenn-forge": {
      "type": "http",
      "url": "http://127.0.0.1:8091/mcp"
    }
  }
}
```

When `[api].require_auth` is enabled, add the bearer token as an
`Authorization` header. The daemon mints the token into the `auth_token` file
in its data directory (mode 0600); read it from there rather than pasting it
into shared configuration:

```json
{
  "mcpServers": {
    "kenn-forge": {
      "type": "http",
      "url": "http://127.0.0.1:8091/mcp",
      "headers": {
        "Authorization": "Bearer ${KENN_FORGE_API_TOKEN}"
      }
    }
  }
}
```

Set the referenced environment variable from the token file, for example
`export KENN_FORGE_API_TOKEN="$(cat ~/.kenn/forge/auth_token)"`, using the
`token_path` reported by `kenn-forge daemon status --json`.

Terminal agents that Forge launches in a workspace already have
`KENN_FORGE_API_TOKEN` set while the companion is running, so the same client
configuration connects from inside a workspace terminal without any export.
Agents configured with `disable_forge_tools = true` do not get it.

If Forge is published with Tailscale Serve and your Tailscale login is allowed
(see [Federated Forge](federated-fleet.md)), point the client at the Serve
origin instead. No token is needed:

```json
{
  "mcpServers": {
    "kenn-forge": {
      "type": "http",
      "url": "https://build-a.example.ts.net/mcp"
    }
  }
}
```

## Connect from another machine or a container

The companion listener stays on loopback. A client elsewhere on your network,
such as an MCP gateway in a container, connects to `/mcp` on the main Forge
port with the daemon bearer token instead.

1. Bind the main listener to an address that client can reach, list the name
   it uses in `allowed_hosts`, keep `[mcp].enabled = true`, and turn on API
   authentication:

   ```toml
   host = "192.0.2.10"
   allowed_hosts = ["forge.lan:8091"]

   [api]
   require_auth = true

   [mcp]
   enabled = true
   ```

2. Run Forge in the foreground with `kenn-forge serve`, for example under a
   service manager. Background start (`kenn-forge daemon start` or `restart`)
   only binds loopback.

3. Point the client at `http://forge.lan:8091/mcp` with the
   `Authorization: Bearer ${KENN_FORGE_API_TOKEN}` header shown above.

The main port requires the token for MCP whether or not `[api].require_auth` is
set, while that setting protects the rest of the API on the same port.
Without it, anyone who can reach the address can use the web UI and API without
a token. Plain HTTP sends the token in the clear, so use this only on a network
you trust, such as a tailnet or a private container network, or put an HTTPS
proxy in front.

Requests whose Host is not in `allowed_hosts` or the bind address receive `403`,
as do requests with an `Origin` header other than the matching `https://`
origin. Server-side clients normally send no `Origin`.

Earlier previews exposed a standalone `kenn-forge mcp` server that opened
SQLite directly over stdio. That standalone server is removed. MCP is served by
the running daemon over HTTP, and stdio clients should run
`kenn-forge mcp serve` to relay to that daemon.

## Give an agent read-only access

Some agents should read pull requests and issues but not start other agents,
send them messages, or edit worklists. Give those agents the token in
`mcp_read_token`, next to `auth_token` in Forge's data directory, instead of the
daemon token. Forge creates it at startup and accepts it as a bearer token
everywhere it serves `/mcp`. The token grants nothing else, such as access to the
HTTP API or the web UI.

An agent with this token gets these tools:

- `kenn_forge_list_repos`
- `kenn_forge_list_activity`
- `kenn_forge_search_items`
- `kenn_forge_find_review_candidates`
- `kenn_forge_list_pull_contexts`
- `kenn_forge_get_item_context`
- `kenn_forge_get_item_diff`, for the changed files and line counts. It cannot
  use `emit_diff_file`, which writes a file on the daemon host.
- `kenn_forge_get_stack_context`

The agent can read every repository that Forge tracks, including which
workspaces and agents are working on an item. To answer a read, Forge may update
its own cache, as it does when you open a pull request in the web UI. For
example, a diff summary can fetch commits of a tracked repository.

Turn on `[api].require_auth` when you rely on this. Without it, an agent on the
same machine can leave out the token and get every tool, and anyone who can
reach the main port can use the HTTP API. An agent that runs as the same user
as Forge can also read the daemon token itself.

To replace the token, delete `mcp_read_token` and restart Forge.

## Review workflow

Use `kenn_forge_list_repos` to check sync freshness. For repository filters and
item reads, `owner` and `name` suffice when exactly one listed repository
matches. If several match, Forge returns candidates. Select one by specifying
`provider` and `platform_host`. With an explicit provider, the host defaults
to its public host. Supply the host for self-hosted instances and Bitbucket
Data Center.

Reuse the returned provider, host and repository key in later calls so they
keep resolving after a rename. The key is `platform_repo_id` or, for Bitbucket
Cloud, `bitbucket_repository_uuid`.

For review triage:

1. Call `kenn_forge_find_review_candidates` with the desired time window and
   item types.
2. Inspect likely items with `kenn_forge_get_item_context`.
3. For pull requests, call `kenn_forge_get_item_diff` in summary mode first.
4. Before claiming work on a stacked pull request, call
   `kenn_forge_get_stack_context`.

To find quiet cached pull requests and issues that are absent from recent
activity, use `kenn_forge_search_items`. Candidate output defaults to 25 items
and never exceeds 100. With `semantic: true`, it ranks items by how closely
their titles, descriptions, and comments match the query instead of matching
its text; this requires [semantic search](configuration.md#semantic-search)
to be on. If it's off or can't start, the tool
returns keyword results with a `keyword_results` hint that says why. `kenn_forge_search_items`,
`kenn_forge_find_review_candidates`, `kenn_forge_list_pull_contexts`, and
`kenn_forge_get_item_context` include each item's linked workspace and its
reported `agent_state` when a live agent session has reported one.

`kenn_forge_get_item_context` also returns the opaque `platform_external_id`
when available (scope it to provider, host, repository, and item type). For
pull requests, pass `include_review_evidence: true` to include cached review
threads in `review_evidence` (`read_supported`, `incomplete`, and each thread's
`id`, `diff_head_sha`, `resolved` state, and `revision` relative to the cached
head: `current`, `stale`, or `unknown`).

`kenn_forge_list_pull_contexts` keeps aggregate CI status and omits completed
`success`, `neutral`, and `skipped` checks by default. To see every check, pass
`include_checks: true` or call `kenn_forge_get_item_context`.

To see merge queues, call `kenn_forge_list_pull_contexts` with
`merge_queue: true`. Because a repository filter is optional, one call covers
every queue, as the **Queues** tab does. Each pull request's `pull_status`
gives its queue branch, position, state, and estimated time to merge, or why
the queue removed it and which checks failed. `kenn_forge_get_item_context`
also reports `merge_queue_target` when merging the pull request would add it to
a queue. These tools return the queue state Forge last synced and never add to
or remove from a queue.

`kenn_forge_get_item_diff` returns `diff_head_sha`, `diff_base_sha`, and
`merge_base_sha` from the same cached snapshot used for the summary or exported
patch. Diff files produced when `emit_diff_file: true` is set include a
`diff_file.sha256` checksum and are stored as temporary files on the daemon
host. Forge keeps the most recently requested files within the
`[mcp].diff_cache_mb` limit, which defaults to 128 MiB, and may delete older
files before daemon shutdown.

## Coding-agent handoff

Call `kenn_forge_list_agent_targets` to discover configured coding agents,
including custom targets. Pass the returned target key as `agent_target`; it
does not need to match the agent name reported by hooks. For the handoff to
complete, the launched agent must report a supported hook session.

Call `kenn_forge_spawn_workspace_with_agent` with one source:

- A provider-aware pull request or issue.
- A provider-aware repository with an optional ad-hoc branch.
- A Kata task (`source.type` `kata` with `daemon_id`, `project_uid` and
  `issue_uid`), which creates the same Kata-task workspace as the UI.

The tool creates or reuses a workspace, launches a new agent runtime, submits
one initial message, and waits for the resulting live hook session. It does not
clean up a workspace or runtime after a later failure. The response uses
`stage` and `initial_message.state` as the authoritative handoff evidence.

If prompt submission or hook observation times out after the response includes
a workspace ID and runtime session key, call the same tool with `resume` instead
of `source`. Pass those two IDs along with the same `agent_target` and
normalized `initial_message`. Resume targets the existing runtime and does not
launch a second agent. It cannot take a `dispatch_id`. After a call that had one,
read [Recover a lost response](#recover-a-lost-response) first.

Call `kenn_forge_list_workspace_agent_sessions` with `workspace_id` to inspect
one workspace's live runtimes and coding sessions. A runtime with
`hook_observed=false` has launched but has not reported its first hook.

Pass `{"all_workspaces":true}` instead to list local workspaces without opening
chats, launching agents or contacting providers. Each entry in `workspaces`
groups `agents` by `workspace_id`. Use `runtime_session_key` to identify an agent.
`target_key` and `protocol` name its launch target. `status` is:

- `starting` or `running` for a live agent. A T3 Code thread always reads
  `running`, even if T3 Code has exited.
- `parked` for an agent that stopped while idle or exited unexpectedly, or for a
  saved chat that Forge hasn’t opened since the daemon started. An unopened chat
  may still be running; read its workspace with `workspace_id` to check.
- `error` for a saved agent that is unavailable.

After a crash, the chat keeps its messages and shows why the agent exited when
you open it in Forge, even under supervision. The chat HTTP API reports it only
as `exited`.

A chat that follows an agent running outside Forge can read `parked` while that
agent is busy. Its `target_key` names the target Forge would use to take it over.

`agent`, `state` and `updated_at` describe its last matching report, which may
predate the read time in `observed_at`. A missing `state` means that no matching
report remains, not that the agent never reported. If the workspace has
`incomplete=true`, some reports could not be read or it has no recorded worktree
path. In either case, do not assume the agent is idle.

Outside Forge ACP sessions, `kenn_forge_list_workspace_targets` also accepts a
repository-qualified pull request or issue in `item` instead of `workspace_id`
to find visible local workspaces linked by `owner`, `branch` (associated pull
request), or `tracked` link.

To send another instruction after the initial handoff, call
`kenn_forge_send_agent_message` with the persisted workspace ID, the live
runtime session key, and the message. The tool submits the prompt to that
running agent through the same runtime input path as the initial message. It
does not launch a runtime, resume a handoff, or wait for later agent activity.
Historical sessions and arbitrary terminal bytes are not available through MCP.

### Recover a lost response

Repeating a source call without an ID starts another agent, so save a fresh
lowercase UUID first and pass it as `dispatch_id` with `source`. After a lost or
unclear reply, repeat the identical call with the same ID on the same node. It
either returns the record or performs the one launch, even after a daemon restart
or after the workspace is removed. You can also look the ID up by passing only it
to `kenn_forge_list_workspace_agent_sessions`:

```json
{"dispatch_id":"e1685351-ee01-4c45-b377-77afd3c772b4"}
```

`dispatch` then holds the handoff output as last recorded, including `stage` and
the workspace and runtime IDs. `outcome` is one of:

- `complete` when Forge observed the coding session
- `failed` with the `failure`. If `ambiguous` is true, the failed step may still
  have taken effect
- `unconfirmed` when the handoff is still running or Forge stopped partway. The
  agent may already have the prompt

The record does not show whether the agent is still live. Pass the recorded
workspace ID as `workspace_id` to check.

Use a new ID only when no reply was lost and the reply itself rejected the call:
its error is not ambiguous and has no workspace ID. These errors are not such a
rejection:

- `dispatchNotFound`: this node has no record yet. The first call may still be
  about to launch, so repeat it with the same ID.
- `dispatchSourceUnresolved`: the repository route no longer resolves, but the ID
  has a record. Look it up.
- `dispatchUnavailable`: Forge could not read or write the record.
- `dispatchConflict`: the ID belongs to a call with a different source, target or
  message. A different `timeout` does not conflict.

Do not use `resume` if the record is `unconfirmed`, is `ambiguous`, or has reached
`message_delivered`, because the agent may already have the prompt and Forge stops
detecting duplicates when the daemon restarts. Check the live sessions instead.
Forge stores a digest of the request, not the prompt.

## Build worklists

An agent can hand the maintainer a ranked
[worklist](workflows/worklists.md) of synced pull requests and issues. None of
these tools call provider APIs.

- `kenn_forge_put_worklist` writes a list with a title, a recipe, and ranked
  items. Each item can carry a score, section, note, and caveat. Every item
  must be a pull request or issue Forge has synced; copy its identity from a
  Forge read. Pass `worklist_id` to replace an existing list, or omit it to
  create a new one.
- `kenn_forge_get_worklist` reads a list with its recipe and, for each item,
  whether it is fresh, changed, or gone since the list was written, what
  changed, and when the maintainer marked it handled.
- `kenn_forge_list_worklists` lists worklists, most recently updated first,
  with their item counts. Pass `include_dismissed` to include dismissed lists.
- `kenn_forge_dismiss_worklist` hides a list. Writing the list again brings it
  back.
- `kenn_forge_clear_worklist_marks` clears every handled mark on a list. Call
  it only when the maintainer asks.
- `kenn_forge_import_worklist` creates the list a worklist link carries, as
  opening the link in Forge does. It accepts a `kenn://` link, an HTTP(S) link
  to `/worklists/import#v1...`, or the bare `v1...` fragment.

To refresh a list, read its recipe, rerun the searches, and put the whole list
again. Handled marks survive a rewrite for items that stay on the list.

## Troubleshooting

If the endpoint is unavailable, run `kenn-forge mcp quickstart`, restart the
daemon, and inspect daemon status for the resolved listener. A separate MCP
port must be free at startup.

A `401` response means `[api].require_auth` is enabled and the bearer token is
missing or incorrect. A `403` response means the request did not arrive as a
direct same-origin loopback request. On the main port, `401` means the request
had neither the daemon bearer nor an allowed Tailscale Serve login, and `403`
means its Host is not allowed or its Origin names another site.
