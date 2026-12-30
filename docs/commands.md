---
type: Guide
title: "Commands"
description: "Find command help and set up local embeddings, agent integration, and other CLI features."
generated: { by: claude-code/claude-opus-5-6, at: "2026-12-22T11:09:51Z" }
---

# Commands

To see the complete Kenn Forge command tree, run `kenn-forge` or
`kenn-forge --help`. Flags apply only to the commands that use them. Check a
command's help output before scripting.

## Set up local embeddings

Run local embeddings setup from the CLI:

```sh
kenn-forge embeddings local
kenn-forge embeddings local --config /path/to/config.toml
kenn-forge embeddings local --yes --embedding-server http://127.0.0.1:8000/v1 --embedding-model model-a --embedding-dimensions 384
```

Setup prints the size of any download and says when a switch rebuilds the
index, then continues without asking, so scripts and agents can run it without
a terminal. It re-enables search by meaning if it was turned off.

Pass `--embedding-server`, `--embedding-model`, and `--embedding-dimensions`
together to point Forge at a custom embedding server. The command validates the
settings before writing and asks for confirmation, because Forge sends text to
that server. Pass `--yes` to accept without a prompt.

A running Forge applies the settings without restarting, even when you switch
models or servers. A search by meaning in progress during the switch can fail;
run it again. If Forge is stopped, the settings apply when it starts. If Forge
can't apply them, the command says why and the settings stay saved.

## Manage the daemon

Start, inspect, restart, or stop the background daemon:

```sh
kenn-forge daemon start
kenn-forge daemon status
kenn-forge daemon status --json
kenn-forge daemon restart
kenn-forge daemon stop
```

Both `daemon start` and `daemon stop` are idempotent. `daemon start` returns
after the daemon publishes its ready identity. If a compatible process is
already running, `daemon start` safely reuses it. After you change startup
configuration, run `daemon restart`. For Windows archive upgrades, follow the
[upgrade steps](quickstart.md#install-a-release). On other systems, replace the
binary and run `daemon restart`. At a terminal, if the running daemon is from
an older release, `daemon start` offers to replace it.

On Unix, `daemon stop` sends SIGTERM once. If the daemon does not exit within
2 minutes 16 seconds, which the CLI prints as `2m16s`, the command leaves it
running and tells you to inspect and terminate it manually instead of
force-killing a PID that may have been reused.

For foreground development or diagnosis, run `serve` directly:

```sh
kenn-forge serve
kenn-forge serve --config /path/to/config.toml
```

Foreground starts reject a second process using the same data directory.

Container health checks can run `kenn-forge healthcheck`, which exits 0 when the
server at `127.0.0.1` on port `KENN_FORGE_PORT` (default `8091`) is ready. Pass
`--host` and `--port` to check another address.

## Check build information

Print the version and build metadata for the binary:

```sh
kenn-forge version
kenn-forge version --json
```

The JSON output includes `name`, `version`, `commit`, and `buildDate`, where
`buildDate` is a UTC RFC3339 timestamp or `unknown` for an uninjected build.
This command does not read configuration or connect to a daemon.

## Query and sync data

You can query and sync Forge data from the CLI with `activity`, `issues`,
`pulls`, `repos`, `repos summaries`, `stacks`, `workspaces`, `rate-limits`, and
`sync`. Before scripting against a command's output shape, check its help:

```sh
kenn-forge pulls --help
kenn-forge repos
kenn-forge repos summaries
kenn-forge workspaces targets ID
kenn-forge workspaces agent-sessions ID
kenn-forge sync --help
```

These commands use your [saved remote](#save-a-remote-server) when one is
configured. Otherwise they find the local daemon and use its address, base
path, and sign-in token. Pass `--local` to use the local daemon for one call.

`workspaces get ID` reads one workspace, `workspaces targets ID` lists its
owning item and tracked targets, and `workspaces agent-sessions ID` lists live
coding sessions that have reported in that workspace.

By default, `pulls` and `issues` print summaries capped at 50 results and write
a hint to stderr when more items match. To get full API records 50 at a time,
pass `--full`. To fetch a single full record, run `pulls get` or `issues get`.
To return every match, add `--limit 0`.

Pull summaries include `number`, `repo`, `title`, `author`, `state`,
`is_draft`, `ci_status`, `review_decision`, `last_activity_at`, and `url`.
Issue summaries include `number`, `repo`, `title`, `author`, `state`,
`last_activity_at`, and `url`. When an item has a linked workspace, both
summaries also include `workspace` with its `id`, `status`, and optional
`agent_state`. In both, the `repo` object includes `provider`,
`platform_host`, `owner`, and `name`. JSON, YAML, and JSONL output all print
these summaries. If a script reads bodies or other full-record fields, pass
`--full`. If it needs every match, pass `--limit 0` as well.

`repos` lists your configured repositories, and `repos summaries` lists their
summaries. The older `repo-summaries` spelling stays callable for at least one
release, hidden from help and completion, and prints a deprecation warning to
stderr.

For API request examples and output formats, run `kenn-forge quickstart`. For
MCP connectivity and client configuration, run `kenn-forge mcp quickstart`.

## Check for overlapping work

Before assigning a file to a second writer, compare the candidate workspace
with a peer on the same server. Repeat `--path` for each proposed
repository-relative file. For a name that starts with a dash, write
`--path=-draft.go`.

```sh
kenn-forge workspaces overlap candidate peer --path src/parser.go
```

The report gives each checkout's repository identity, current branch or
detached HEAD, commit, and observation time. `observed_overlap` lists paths
changed in both checkouts. `planned_overlap` lists proposed paths changed in
the peer, even when the candidate is clean. Both cover uncommitted staged,
unstaged, and untracked files and both names of a rename. They leave out
committed changes, ignored files, and submodules.

An empty list means no match. A list is absent when the two checkouts are not
known to share a repository, or when Forge could not read a checkout it needs:
either one for `observed_overlap`, the peer for `planned_overlap`. The unread
side has a `reason`. Matches do not change the exit status. The command
reserves nothing, so edits can happen after each observation.

## Save a remote server

To point API commands and `mcp serve` at a running Forge server, save its base
URL and a credential source. This example reads the token from `FORGE_BEARER`
when you connect:

```sh
echo '{"version":1,"url":"https://forge.example.test","token_env":"FORGE_BEARER"}' | kenn-forge remote configure
kenn-forge remote show --json
kenn-forge repos
kenn-forge --local repos
kenn-forge remote remove
```

- `remote configure` reads a single JSON object of up to 16 KiB from stdin. The
  object must include `version` set to `1` and your
  [remote settings](configuration.md#remote-client). `remote configure`
  replaces the whole `[remote]` table in one atomic write and preserves your
  other settings. If the input is invalid, the command exits with status 2 and
  leaves the file untouched.
- `remote show` prints the saved settings, or `null` when you pass `--json`
  with no remote saved. Both `remote configure` and `remote show` accept
  `--json` and redact an inline token, while leaving file names, variable
  names, certificates, and helper arguments unredacted. Neither command fetches
  credentials.
- `remote remove` clears the `[remote]` table and succeeds even when no remote
  is saved.

All three `remote` commands accept `--config PATH`.

For a single connection, pass `--server URL` or set `KENN_FORGE_SERVER`,
including any base path. If that base URL differs from your saved remote, Forge
uses none of the saved credentials, certificates, or HTTP permissions. To
override authentication, set `KENN_FORGE_TOKEN` or pass `--token`, though a
`--token` value is visible in process arguments. Flags take precedence over
environment variables; if both environment variables are set and `--server`
changes the server, Forge drops `KENN_FORGE_TOKEN` too.

To ignore both environment variables and your saved remote, pass `--local`. A
failed remote request never falls back to the local daemon.

## Relay an API request

Send authenticated HTTP requests to the selected daemon:

```sh
kenn-forge api list
kenn-forge api GET /api/v1/version
kenn-forge api POST /api/v1/sync
kenn-forge api -i GET /api/v1/pulls
```

`kenn-forge api` uses the selected daemon's credential.
To read a request body from stdin, pass `--data @-`. The command exits with
status `0` for a 2xx response, `1` for any other HTTP status, and `2` if no
request was made.

## Manage historical archives

Start, inspect, pause, and report on historical activity archives:

```sh
kenn-forge archive start --all
kenn-forge archive start --repo 'github|github.com/owner/repo'
kenn-forge archive status --json
kenn-forge archive pause --all
kenn-forge archive report --days 7
kenn-forge archive report --start 2026-07-01 --end 2026-07-07 --verbose
```

To target more than one repository, repeat the `--repo` flag. Reports default
to Markdown, and you can add `--json` (or `--format json`) or `--output PATH`
when you need JSON or file output.

For coverage and status rules, see [Historical activity archive](archive.md).

## Read configuration

Read a configuration value from the CLI:

```sh
kenn-forge config read port
kenn-forge config read --config /path/to/config.toml port
```

For normal configuration changes, use Settings in the app or edit your TOML
file.

## Set up and manage a fleet

See what this machine can run and what is already running, or add its peers:

```sh
kenn-forge fleet capacity
kenn-forge fleet capacity --include-peers --json
```

See [Check workload and host readings](federated-fleet.md#check-workload-and-host-readings)
for what the columns mean and how a machine shares its CPU, load and memory.

Configure a hub or spoke and manage fleet enrollment:

```sh
kenn-forge fleet setup hub --tailscale --tailscale-login you@example.com
kenn-forge fleet setup spoke --tailscale
kenn-forge fleet setup hub --origin https://forge.internal.example
kenn-forge fleet setup spoke --origin https://spoke.internal.example
kenn-forge fleet enrollment-token --base-url https://forge.internal.example
kenn-forge fleet join https://forge.internal.example \
  --base-url https://spoke.internal.example
kenn-forge fleet prepare-spoke
kenn-forge fleet abort-preparation
kenn-forge fleet revoke ENROLLMENT_ID
```

`fleet setup` requires exactly one publication mode. `--tailscale` manages a
Tailscale Serve mapping and browser identity, while `--origin` uses
operator-managed private HTTPS and never invokes Tailscale. For the complete
enrollment and verification workflow, including
[replacing a hub](federated-fleet.md#replace-the-hub), see
[Federated Forge](federated-fleet.md).

If your service uses a custom config file, pass the same
`--config /path/to/config.toml` flag to every fleet command. Joining and
preparing use the existing local daemon without reinstalling its service. To
move an already configured spoke to a new hub, you do not need `fleet setup`.

## Manage Docs folders

List, add, or remove `[[doc_folders]]` entries in the selected config file:

```sh
kenn-forge docs list-folders
kenn-forge docs add-folder --name Docs ~/docs
kenn-forge docs add-folder --id project --daemon kata-main ~/project-docs
kenn-forge docs remove-folder project
```

## Connect agents and MCP

Connect Claude Code and Codex to Forge hooks and the running daemon's MCP
server in one step, or inspect and relay MCP directly:

```sh
kenn-forge agent setup
kenn-forge agent setup --check
kenn-forge agent setup --print
kenn-forge mcp serve
kenn-forge mcp status --json
kenn-forge mcp quickstart
```

`agent setup` installs lifecycle hooks for installed agents and registers
Forge's MCP endpoint when the daemon is running with MCP active. If Forge is
off and MCP is enabled in its settings, setup starts it. `--check` and
`--print` don't. Pass `--agent NAME` to limit setup to one client. When you
run it in a terminal and it writes new or changed Codex hooks, it lists them
and asks whether to trust them in Codex. The default is no. If you decline, or
setup doesn't ask, review new or changed hooks in Codex's `/hooks`.

`mcp serve` relays newline-delimited JSON-RPC over stdin and stdout to the
selected Forge daemon's `/mcp` endpoint. It accepts `--server`, `--token`,
`--local`, `--config` and `--timeout` without starting a daemon or opening SQLite.
For client configuration and HTTP details, see
[Kenn Forge MCP](kenn-forge-mcp.md).

## Watch workspace agent sessions

```sh
kenn-forge agent events --workspace w1
kenn-forge agent events --workspace w1 --once
```

This follows the agent sessions in one workspace and prints one JSON object per
line. `--once` prints the current sessions and exits.

```json
{"version":1,"workspace_id":"w1","reason":"initial","observed_at":"2026-01-01T12:00:00Z","sessions":[{"agent":"codex","session_id":"s1","runtime_session_key":"r1","state":"approval","updated_at":"2026-01-01T11:59:59Z"}]}
```

Each line lists every current session and replaces the line before it.
`reason` says why it was printed:

- `initial`: the sessions when the command started.
- `change`: a session started, ended, or reported a new state.
- `disconnected`: Forge stopped answering. The line has no `sessions`, because
  their state is unknown until the next line.
- `resync`: the sessions after reconnecting, even if nothing changed.

`state` is `idle`, `working`, `waiting`, `input`, `approval`, or `done`, and
`updated_at` is when the agent reported it. `done` means the agent finished a
turn. A session that is missing has ended or has not reported yet, which does
not mean its work is complete. Changes that agent hooks report print right away.
Others, such as an ACP agent's state or a session you stop, can wait for a
recheck that runs every 30 seconds. A state that lasts only a moment can be
missed.

Forge must be running when you start the command. After the first line, the
command keeps reconnecting through restarts and outages until you press Ctrl-C.
It exits with an error if Forge denies access or the workspace no longer exists.

## Install agent activity hooks

If you want to manage lifecycle hooks separately from MCP registration, use
`agent-hook`:

```sh
kenn-forge agent-hook install
kenn-forge agent-hook install --agent codex
kenn-forge agent-hook uninstall
kenn-forge agent-hook uninstall --agent codex
kenn-forge agent-hook install --dry-run
kenn-forge agent-hook uninstall --dry-run
kenn-forge agent-hook status
```

When you omit `--agent`, each command acts on every supported
integration. The installed hooks report lifecycle activity to the running
daemon. Codex prompts you once through `/hooks` to review the installed
commands.

Claude hooks require Claude Code 2.1.139 or later on Windows, and the Interrupt
hook requires 2.1.335 or later on every platform. Claude Code 2.1.101 through
2.1.334 shows a "Settings Warning" dialog at startup and skips the Interrupt
hook, while versions before 2.1.101 ignore the entire `settings.json` file,
including your permission rules. After you upgrade Forge, rerun
`kenn-forge agent-hook install --agent claude` so that Esc marks the turn done.

With Codex 0.150.0 or later, also rerun
`kenn-forge agent-hook install --agent codex` after upgrading Forge, then trust
the new "Forge interrupt" hook in Codex's `/hooks`. Until you do, a turn you
stop with Esc keeps showing as working.

On Codex older than 0.150.0, `kenn-forge agent setup` reports Forge's Codex
hooks as `unknown`. Upgrade Codex, or trust the hooks directly in `/hooks`.

Codex hooks installed before Forge named them stay unnamed when you rerun
`install`, unless their command changes, such as with a different `--config`. To
name them all, run `kenn-forge agent-hook uninstall --agent codex`, then
`kenn-forge agent-hook install --agent codex`, and review them in `/hooks`
again. Uninstalling also resets any names you gave Forge's Codex hooks.

If `status` reports that Pi, omp, or OpenCode needs install after you upgrade
Forge, rerun `kenn-forge agent-hook install`. Pi then also runs Forge's hooks
before and after each tool use.

`--dry-run` reports the files `install` or `uninstall` would change without
writing them.

Forge keeps a record of the hooks it wrote. If a hook runs Forge's command
without appearing in that record, `install` and `uninstall` leave it alone,
including hooks an older Forge wrote before it kept ownership records. The only
exception requires all three conditions: the config has no Forge record at all,
the hook matches the one Forge would write today, and the hook names no
manager.

For each hook left alone, `install` and `uninstall` print a line naming the
hook and any manager it declares, then continue with the other agents. To take
over or remove these hooks, pass `--replace` to `agent-hook install`,
`agent-hook uninstall`, or `agent setup`. Pi, OpenCode, and omp load hooks from
a generated module that `install` and `uninstall` rewrite or remove as a whole,
so this check does not apply to their hooks.

`status` reports whether each agent's hook registration is current or needs
install. If you installed with `--config` or `--binary`, pass the same values
to `status`. Readiness stays `unknown` because `status` works offline and reads
only config files. To check hook and MCP readiness, run
`kenn-forge agent setup --check`.

`status` exits with `1` when it can't inspect an agent's hook config. That
agent's row shows `unknown` with the error, and the other agents are still
listed.

## Choose a workspace terminal multiplexer

Inspect or switch the terminal multiplexer that new workspaces use on this
host:

```sh
kenn-forge terminal status
kenn-forge terminal status --json
kenn-forge terminal use rex
kenn-forge terminal use rex --rex-endpoint /run/user/1000/rex/server.sock
kenn-forge terminal use tmux
```

Switching applies to new workspaces without restarting Forge, while existing
workspaces keep the multiplexer they were created with. `terminal use rex`
verifies that a local Rex 1.0.1 or later server can run workspaces before
writing the change; pass `--rex-endpoint` to target a socket other than your
account's default, or pass an empty value to clear a saved override. Both
subcommands accept `--config` and `--json`. See
[Rex workspaces](configuration.md#rex-workspaces).

## Stand in for the GitHub CLI

```sh
kenn-forge gh pr list --json number,title | cat
```

`kenn-forge gh` answers supported `gh` pull request and issue queries (`gh pr
list`, `gh pr view`, and `gh issue view`) from Forge data and passes everything
else to the real `gh`. A `gh` link to `kenn-forge` behaves the same way. For
details, see [GitHub CLI shim](gh-shim.md).

## Manage GitHub App credentials

Use these commands when you want sync or archive reads to use GitHub App
installation tokens:

```sh
kenn-forge github-app create
kenn-forge github-app create --org your-org
kenn-forge github-app create --role archive
kenn-forge github-app list
kenn-forge github-app install
kenn-forge github-app uninstall
kenn-forge github-app delete
kenn-forge github-app open
```

Pass `--org your-org` to create an organization-owned App, or omit `--org` for
a personally owned one. Creation includes a browser-based installation step.
For setup details and rate limits, see
[GitHub App reads](configuration.md#github-app-reads).

Passing `--role archive` creates a separate installation route for historical
archive work. Comments, reviews, state changes, and merges still use the user
PAT chain.
