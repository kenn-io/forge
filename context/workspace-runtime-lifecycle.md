---
type: Reference
title: "Workspace Runtime Lifecycle"
description: "Guidance for workspace deletion, runtime sessions, ACP chat owners, tmux/ptyowner persistence, idle stop, and terminal transport."
generated: { by: claude-code/claude-opus-5-6, at: "2026-12-22T11:41:44Z" }
---

# Workspace Runtime Lifecycle

Use this document for workspace deletion, runtime sessions, ACP chat owners,
tmux/ptyowner persistence, idle stop, and terminal transport. See
[`workspace-apis.md`](./workspace-apis.md) for API scope and
[`fleet-architecture.md`](./fleet-architecture.md) for hub launch specs.

- **Rex backend:** `terminal.backend = "rex"` gives new workspaces one Rex
  session holding the base shell and every shell tab and terminal agent as a
  labeled window; ACP chats keep their own owners. A workspace keeps the backend
  and Rex socket it was created with.
  - Settings and `kenn-forge terminal use` refuse to switch to a Rex server that
    cannot run workspaces; hand-edited config is not probed
    (`internal/server/settings_handlers.go::Server.checkRexBeforeSwitch`).
  - Speak Rex only through `go.kenn.io/kwt/rex`; never copy its wire protocol.
    The Rex server must be a local socket: checkouts and agent launch files exist
    only on the workspace host (`localruntime/rex_client.go::ProbeRex`).
  - Base shell creates are keyed (API revision 31). After an unrecorded reply,
    find the request-labeled block inside the expected session, and keep the
    checkout while that create is unconfirmed. The readable label replaces the
    request label only after the IDs are saved. Only a missing target or an
    exited child warrants replacement; keep sibling windows and their focus.
  - Deletion owns the session and never creates one. Save a recovered identity
    before destroying it. A rolled-back checkout passes deletion preflight only
    when the path is absent and the create was refused or never sent.
  - A lost attachment is not an exit: reattach until Rex reports an exit status
    or confirms the terminal gone (`localruntime/rex_runtime.go::rexPTY.run`).
    A stop keeps the record and attachment until Rex confirms the program
    ended, and an exit during or after a failed stop is still handled
    (`localruntime/manager.go::stopSession`); workspace deletion detaches
    what it cannot stop. A runtime Rex could not serve at startup stays
    recovery-pending. Rex keeps an agent's terminal after its program ends,
    so a restart can tell a finished conversation, which is forgotten, from a
    lost agent, which is resumed; Forge closes the terminal only after the
    agent's record is forgotten or resumed, at startup and on a live exit, so
    a failed cleanup or a crash keeps the exit
    (`workspaceapi/lifecycle.go::forgetExitedRuntime`). Activity
    sampling reads Rex tabs and agents by block ID.
  - A restarted Rex server restores every terminal under its block ID with a
    shell, or a program its own resume rules start, in place of the program.
    Runtime rows save the server instance that started the program; an agent
    under another instance is lost, never reattached. Forge closes the
    restored terminal before it resumes the conversation, so two programs
    never run one conversation. A running Forge does this as soon as it sees
    the restart, and the periodic recovery pass retries a failed attempt
    (`localruntime/rex_runtime.go::attachRestoredRexSession`,
    `workspaceapi/agent_resume.go::Handler.recoverRestartedRexAgent`).
    Agent environments reach Rex through the tmux handoff script because Rex
    saves block options to disk.
  - Rex runtimes follow tmux policy: never idle-stopped, and tmux prune and
    startup repair skip them.

## Process Model And Remote Context

Keep three layers distinct: persisted workspace + worktree, durable base `tmux`
terminal, and launched sessions/shell drawer (tmux-backed when available,
`ptyowner` otherwise, Rex windows in a Rex workspace; `acp-owner` runs inside a terminal and outlives the
daemon; coding-agent hooks relay via `kenn-forge agent-hook`).

- Devbox controllers supply leased PR/issue launch context; expired context
  gates source-dependent launches (not shells, existing terminals, or Git) and
  renews only on explicit expiry (`internal/server/devboxes.go`). Worker
  refresh responses preserve push state.

## ACP Chats, Owners, And Supervision

- Use the Go ACP SDK (`internal/workspace/localruntime/acp.go`); Forge owns
  lifecycle and chat state. ACP agents run on the execution host; browser
  disconnects keep active turns running.
- **Settings and targets:** remember user ACP options per client and host
  (restore model before dependent options); quick-action and coordinator option
  changes are never remembered. Targets with `disable_forge_tools` receive no
  Forge MCP endpoint or credentials anywhere. Codex access derivation runs only
  in default `agent` mode without project-trust overrides (`acp_codex.go`).
- **Owners and shared hosts:**
  - Journal saves write deltas only (never whole transcripts per update;
    never throttle saves). Pre-listen owner failures must surface agent stderr
    as a start error.
  - Bump protocol versions for incompatible owner or shared-host changes (never
    translate old frames). Park and reload incompatible resumable owners via
    the handoff file (`acp_upgrade.go`).
  - Shared hosts (`acpSharedAgents`, Linux/macOS only) validate by metadata
    only (`acpHostStale`), route strictly by session ID (dropping unknown IDs),
    and time out via `acpHandshakeTimeout` / `acpAttachTimeout`.
  - **Reads never start/reload an agent:** runtime reads and sockets attach
    only compatible running owners without blocking on the workspace lock;
    stored non-running chats serve immediately as `dormant` (`DormantACP`).
    The first agent-requiring command starts/loads under the workspace lock
    (`startWorkspaceChat`).
  - One native session has at most one chat per workspace (compared without
    target). Imported external sessions keep an `Import` mark until first save
    and fail rather than opening a blank session if missing.
- **Transcript, queue, and supervision:**
  - Forge entry IDs own transcript identity; stream finished markdown blocks
    (paced, never per token); omit tool call details from initial windows/history
    pages (fetch on expand; HTTP transcript stays complete). Resolve local
    media via Kit `fslink.ReadFile` (no arbitrary size/workspace caps).
  - Never lose accepted prompts or cap/truncate ACP data. Queue drains one
    prompt per `end_turn` and pauses on errors/exits/reloads. Unqueued
    submission IDs stay withdrawn for the session's life.
  - Record sender (`user` vs `coordinator`) under `_meta.forge`; clients never
    claim to be an agent. Supervision restricts only the coordinator (named by
    monotonic generation); people can always chat, steer, reorder, or take over
    without blocking. Active-time allowances exclude time blocked on
    permissions/elicitations. Steers never transfer turn ownership.
  - Chats that supported `loadSession` fail (`ErrACPCannotReload`) rather than
    silently losing context (except never-prompted sessions).
  - When an agent exits unexpectedly, keep
    its chat parked with the exit reason, even under supervision. Restart a
    supervised chat only if the agent can reload its session.

## Delete Ordering And Shutdown

- Interactive DELETE checks dirtiness before admission; queued cleanup admits
  first and records dirty refusal as `deletion_failed`. An unforced deletion
  checks again after sessions stop, under the repository lock; files saved or
  commits made during shutdown are refused the same way and leave
  `deletion_failed`, and a branch that moved is never deleted. Persist deletion
  intent before destructive work (`creating` -> `error`, `deleting` ->
  `deletion_failed` on restart). While a workspace is `deleting`, commit checks
  for other workspaces treat it as gone, so a refused or failed deletion must
  leave that status. Use conditional status transitions so pruning never overwrites
  `deleting`.
- Dirty and commit checks cover the repository's other worktrees inside the
  checkout, because its own `git status` omits those in ignored folders
  (`internal/workspace/nested_worktrees.go`).
- Deletion blocks new launches before preflight, stops runtimes only after
  preflight passes (or force skips it), clears activity reports/stop marks,
  and tears down worktree/DB only after runtimes stop. Publish confirmed absence
  before presenter teardown.
- Delete removes the recorded branch only while the checkout has it out, because
  its name can be reused (`manager.go::checkedOutRemovalBranches`).
- T3 Code threads run outside the runtime manager but take its launch
  admission (`BeginLaunch`/`EndLaunch`). Deletion waits for admitted launches
  (`WaitLaunches`), then stops every recorded thread (T3 Code's Stop, then
  force-stop, then a best-effort settle). A refused deletion holds the stopped
  threads in memory; the attempt that removes the worktree moves them if T3 Code
  is running then and Forge has not restarted.
  Stop and delete never delete a T3 Code thread, and refuse while T3 Code is
  down or does not report the thread (a lost launch reply may still start it)
  unless forced.
- Queued/auto-merge workspace deletions persist durably and execute on the
  owning daemon when merged (`resolveMergeWorkspaceCleanups`).
- **Shutdown order (`internal/server/server.go::Server.Shutdown`):** close pull
  admission and cancel pull workers before HTTP drain; stop Fleet workers
  before Workspace; a timed-out stage blocks later stages. Finish spare-worktree
  registration in its own bounded context so Git metadata is not corrupted.
- Normal server shutdown detaches durable tmux/ptyowner terminals (keeps tabs
  reconnectable; systemd units use `KillMode=process`). Natural process exit
  removes launched sessions/shell drawers (the base `tmux` tab stays
  reconnectable). Keep Go `ptyowner` and Rust `pty-manager` exit/drain/linger
  semantics identical; never close an owner connection without a response.

## Tmux, Hooks, Recovery, And Idle Stop

- **Activity hooks:** hook reports are authoritative for live workspaces (no
  tmux polling while active), keyed by `(agent, session, runtime_key)`. `done`
  over `done` preserves the first timestamp; `idle_prompt` maps to `done` only
  after a recorded turn; only `Stop` refreshes pending background work/wakeups.
  On Windows sharing violations, empty the report file and retry deletion.
- **Recovery (`make test-reboot-sim`):**
  - Startup recovers agents before pruning. Runtime rows store the resumable
    conversation ID (only hooks from that worktree set it); resume exact IDs
    without resetting worktrees or replaying initial prompts.
  - Tmux clients exit 0 on session end and detach; use the pane wrapper's exit
    record plus server PID+start-time to distinguish killed vs clean exit.
  - Lock order: optional recovery pass lock -> at most one workspace lock ->
    exit-decision/recovery mutexes last (never hold one workspace lock across
    another).
- **Tmux security and environment:**
  - Dedicated Forge tmux server (`DefaultTmuxCommand`, `forge-` prefix, keeping
    `middleman-` valid) uses exact `=name` targets and a deny-by-default
    non-secret client allowlist (`TMUX_TMPDIR` included; reject `token_env`
    names in the allowlist); panes receive sanitized env via handoff files in
    Forge state dir and `attach -E` with UTF-8. Resolve login shell from the
    user DB per launch. Never mutate global options on custom user tmux servers.
  - Shell/tmux overrides (`[shell] command`) run verbatim with absolute or
    `PATH`-resolvable binaries (never relative paths from worktrees).
- **Idle runtime stop (`idle_runtime.go`):** applies only to ptyowner
  workspaces when `workspaces.idle_runtime_stop_hours` is on (never tmux or
  commands), counted from page views (`viewing=true`) and typing. Stops only
  idle shells, resumable non-working hook agents, and `loadSession` ACP chats,
  reporting them `parked` without UI explanation; agents resume on page view,
  shells on visible `resize_active` socket open, ACP chats on agent command.

## Terminal Transport, Clipboard, And Instrumentation

- Negotiate RFC 7692 `permessage-deflate` on terminal WebSockets (including
  Fleet relays). Hold the PTY fd across resize ioctls; restore browser DEC
  modes from session-wide PTY state on reconnect (matching xterm.js 6) and
  deliver initial prompts via observed bracketed paste + delayed Enter (pass
  Claude prompts as CLI args).
- A terminal socket the server accepts but cannot attach closes with 1011 and
  a short reason; Fleet relays pass a host's close code and reason on
  (`fleetapi/fleet_proxy.go::forwardWebSocketClose`). The pane shows that
  reason once and retries with backoff
  (`terminal/terminal-session.ts::serverUnavailableReason`). A lost Rex
  attachment writes a reconnecting notice into the terminal's output.
- Own text/image paste at the terminal container (works on plain HTTP). Accept
  bounded write-only OSC 52 only after a recent trusted DOM gesture (revoked
  immediately on focus loss/external click); loopback clipboard fallback
  requires a local browser (`IsLocalTerminalClipboardRequest`).
- Keep `workspace-switch:<phase>` User Timing names stable, route all frontend
  HTTP through `tracedFetch`, and preserve Huma route patterns under base-path
  stripping (`StripPrefixPreservingPattern`).
- **Worktree recovery:** retry never erases local commits/dirty files or resets
  advanced branches; launch compensation never kills an adopted backend.
  Server tests creating workspaces must wait for setup before `t.TempDir`
  cleanup and take `acquireRootWorkspaceGitSlot` for root Git work.
