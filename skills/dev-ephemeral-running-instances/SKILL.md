---
name: dev-ephemeral-running-instances
description: Use only when the user explicitly invokes dev-ephemeral-running-instances. Must be run outside the Codex sandbox because sandboxed scans cannot reliably see all Codex worktrees, uv/Python state, or the process table. Lists kenn-forge dev-ephemeral status files across git worktrees, checks recorded launcher/backend/frontend PIDs and backend/frontend URLs, reports which worktree each running, degraded, stale, or invalid instance belongs to, and prepares clean shutdown command lists when explicitly requested.
---

# Dev Ephemeral Running Instances

## Overview

List kenn-forge `dev-ephemeral` instances across Codex git worktrees without stopping or cleaning up any process by default. Use the bundled Python script as the source of truth for process and URL checks.

## Sandbox Requirement

Run this skill outside the Codex sandbox. The inspector needs read access to all `~/.codex/worktrees` entries, `uv`/Python runtime state, the process table, and loopback URLs. Sandboxed runs can falsely report no status files, fail to run `ps`, or fail to initialize `uv`; treat those results as invalid and rerun outside the sandbox.

## Workflow

1. Run the inspector from the checkout root or pass its absolute path:

   ```sh
   uv run --script skills/dev-ephemeral-running-instances/scripts/list_running_instances.py
   ```

2. If working outside a kenn-forge checkout, pass the worktrees root explicitly:

   ```sh
   uv run --script /path/to/dev-ephemeral-running-instances/scripts/list_running_instances.py \
     --worktrees-root "$HOME/.codex/worktrees"
   ```

3. Report the table grouped by status. Include each worktree, run directory, branch, backend/frontend ports or URLs, and the reason for degraded/stale status when present.

For [launch readiness](../kenn-forge-ephemeral-dev/SKILL.md#check-readiness),
pass `--wait-ready <work-dir>/dev-ephemeral.json` to check only that file.
This skips discovery and gives the entire check 180 seconds, including
metadata lookups and retries. It rechecks all three process identities
after both URLs respond and exits 0 only for `live`. The `--timeout` option
sets a positive, finite socket timeout in seconds within that budget.

## Clean Shutdown Preparation

When the user asks to shut down instances, prepare a target list and command list first. Do not execute the stop commands until the user explicitly approves the exact targets and intended command.

Use the project launcher stop path rather than killing PIDs manually:

```sh
go run ./tools/devephemeral -stop -status /absolute/path/to/dev-ephemeral.json
```

To generate a shutdown plan while keeping one worktree, run:

```sh
uv run --script skills/dev-ephemeral-running-instances/scripts/list_running_instances.py \
  --exclude-worktree /Users/mariusvniekerk/.codex/worktrees/e007/kenn-forge \
  --emit-stop-commands
```

Present the generated target list and commands to the user. After approval, run the commands from a kenn-forge checkout. The `devephemeral` stop path verifies process identity from status-file start times, interrupts process groups first, escalates to terminate after the built-in grace period, and removes the status file only when shutdown succeeds or no matching live processes remain.

## Script Behavior

- Discovers `*/kenn-forge/tmp/**/dev-ephemeral.json` under `~/.codex/worktrees` by default. Use `--format json` to see each exact `status_file` path.
- Resolves the owning git worktree by walking upward to the nearest `.git` directory or file.
- Reads the branch with `git -C <worktree> branch --show-current`; detached checkouts are reported as `detached HEAD`.
- Checks each process's state and start time with `ps`. A zombie, a missing start time, or a mismatch prevents a `live` result. Start times marked `UTC` use the C locale. For older files, use the launcher's time zone and locale.
- Probes `backend_url` and `frontend_url` directly, bypassing proxies and counting the first HTTP response without following redirects.
- Classifies rows:
  - `live`: launcher/backend/frontend PIDs are alive and both URLs respond with HTTP 2xx or 3xx.
  - `degraded`: at least one PID or URL check is alive/responding, but the full stack is not healthy.
  - `stale`: no recorded PID is alive and neither URL responds.
  - `invalid`: the status file cannot be parsed or does not contain the expected shape.
- With `--emit-stop-commands`, prints clean `go run ./tools/devephemeral -stop -status ...` commands for matching, non-invalid rows. Use `--exclude-worktree` one or more times to keep specific worktrees running.

## Safety

Do not kill, stop, delete, terminate, or clean up any process, tmux session, service, daemon, server, job, status file, or worktree unless the user has explicitly approved the exact target list and intended command. When approval is missing, only inspect and report.
