---
name: kenn-forge-ephemeral-dev
description: Use when working on kenn-forge local development sessions that need backend and frontend on ephemeral/free ports, isolated generated config, copied SQLite state, or dev-ephemeral status JSON/PIDs.
---

# Kenn Forge Ephemeral Dev

## Core Rule

Use `make dev-ephemeral` when the user wants a local kenn-forge dev stack without fixed ports or without mutating the normal config/database. Do not hand-roll separate `make dev` and `make frontend-dev` commands unless the user explicitly asks for manual process control.

## Workflow

1. Start the stack:

   ```sh
   make dev-ephemeral
   ```

   Provider sync is disabled by default. Opt in only when fresh provider data
   is required:

   ```sh
   make dev-ephemeral ARGS="-sync"
   ```

2. The default work directory is `tmp/dev-ephemeral`. Re-running the command while that stack is live prints the existing status instead of starting a duplicate stack.

3. For a separate concurrent run directory or explicit ports, pass `ARGS`:

   ```sh
   make dev-ephemeral ARGS="-work-dir tmp/my-run"
   make dev-ephemeral ARGS="-backend-port 19091 -frontend-port 15174 -mcp-port 19092"
   ```

   A new stack rejects an occupied backend or frontend port. Reuse the
   original work directory or choose free ports for the new stack.

4. Use a fresh empty DB only when requested:

   ```sh
   make dev-ephemeral ARGS="-fresh-db"
   ```

## Check readiness

The launcher writes the status file before either service has to accept
connections. Once the launcher prints the status path, run the
[instance inspector](../dev-ephemeral-running-instances/SKILL.md) from the
same checkout in another terminal. Use the exact path for your run, including
any custom `-work-dir`. For the default stack, run

```sh
uv run --script skills/dev-ephemeral-running-instances/scripts/list_running_instances.py \
  --wait-ready tmp/dev-ephemeral/dev-ephemeral.json
```

Report the stack as running only on exit 0 (`live`). The launcher (`pid`),
`backend_pid`, and `frontend_pid` must all be alive and match their
recorded start times. The inspector retries both URLs within a 180-second
deadline. Both must return HTTP 2xx or 3xx in the same check. The inspector
checks the recorded listeners directly and does not follow redirects. On timeout,
report the degraded stack with the failing URL(s) and status file path.
If the file is invalid or a process has exited, report the reason. Do not
start a duplicate stack while waiting.

For cross-worktree discovery, the inspector's `--format json` listing only
matches `*/kenn-forge/tmp/**/dev-ephemeral.json` under `~/.codex/worktrees`
or `--worktrees-root`. Match the worktree and run directory, then pass that
row's `status_file` to `--wait-ready`. An empty listing says nothing about
other work directories.

## Behavior Contract

- The launcher starts both backend and frontend.
- The backend disables provider sync by default; `-sync` explicitly enables it.
- It writes a generated config at `<work-dir>/config.toml`.
- MCP using the source default shares the ephemeral backend port. Enabled MCP
  uses a dedicated free port when `-mcp-port` is supplied or the source explicitly
  enables it or sets its own port. Status JSON reports `mcp_port` and `mcp_url`
  when MCP is enabled.
- It copies the configured source SQLite DB by default into `<work-dir>/data/forge.db`.
- It passes `KENN_FORGE_CONFIG=<work-dir>/config.toml` to both processes.
- It passes `KENN_FORGE_API_URL=<backend-url>` to the frontend.
- It writes typed status JSON at `<work-dir>/dev-ephemeral.json`.
- `make dev-ephemeral-stop` without arguments stops the default `tmp/dev-ephemeral` stack.
- The launcher is intentionally unsupported on Windows for now.

## Status JSON

Read `<work-dir>/dev-ephemeral.json` when another tool or response needs process discovery:

```json
{
  "pid": 1001,
  "pid_started_at": "Mon Jan  5 12:00:00 2026 UTC",
  "backend_pid": 1002,
  "backend_started_at": "Mon Jan  5 12:00:01 2026 UTC",
  "frontend_pid": 1003,
  "frontend_started_at": "Mon Jan  5 12:00:01 2026 UTC",
  "backend_port": 19091,
  "frontend_port": 15174,
  "mcp_port": 19092,
  "config_path": "tmp/my-run/config.toml",
  "data_dir": "tmp/my-run/data",
  "backend_url": "http://127.0.0.1:19091",
  "frontend_url": "http://127.0.0.1:15174",
  "mcp_url": "http://127.0.0.1:19092/mcp"
}
```

Treat this as the source of truth for selected ports and PIDs instead of scraping terminal output.
For older status files without the ` UTC` suffix, check or stop the stack
using the launcher's original time zone and locale.

## Verification

For changes to the workflow or this skill, run:

```sh
uv run python -m unittest discover -s scripts -p 'test_dev_ephemeral_readiness.py'
go test ./tools/devephemeral -shuffle=on
make lint-check
make help
```
