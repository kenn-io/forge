# Workspace APIs

Use this document for workspace creation, reuse, identity, routes, hooks, diff
snapshots, branch upstreams, and item association. These APIs manage
**kenn-forge-owned workspaces** (PRs, issues, Kata tasks, ad-hoc branches, and
adopted external agent sessions on open PRs), not an arbitrary host worktree
browser. See [`workspace-runtime-lifecycle.md`](./workspace-runtime-lifecycle.md)
for runtimes and deletion ordering, and [`fleet-architecture.md`](./fleet-architecture.md)
for hub launch specs.

## Repository Identity And Boundaries

- Persist provider workspaces by internal catalog repository ID and include
  `repo.platform_repo_id` in responses. Routes resolve the current occupant
  first (renames follow the repo; route reuse is a new identity). A repository
  referenced by a workspace stays as an inactive identity tombstone on purge;
  a deleted repo row leaves `repo_id` null (retire only via dirty-aware delete).
- Verify stable repository ID before and after cloning; partition managed bare
  clones by stable ID (`core.bare=true` in shared config) and apply exact
  cleartext transport policy to both clones and local bases.
- New worktrees live at `<platform>/<host>/<owner>/<name>/<item>` (adding
  `-<id>` only when another stable repo previously owned that route); persist
  absolute `worktree_path`.
- Handler boundary: `workspaceapi` receives deep-copied `ConfigSnapshot` and
  immutable `Deps` before `Start` (never root mutable config/mutex); Fleet
  reads only `FleetSnapshot`.

## Creation, Reuse, And Endpoint Contracts

- **Endpoints:** `POST /workspaces` (PR), `POST /issues/.../workspace` (issue
  from `origin/HEAD`), `POST /repo/.../workspaces` (ad-hoc, keyed by
  `adhoc:<branch>`, `item_number = 0`; once pushed, `associated_pr_number`
  becomes display/link identity while `Source*` stays empty), `POST /kata/workspaces`
  (keyed by `daemon_id + issue_uid`, never syncing provider rows).
- `POST /projects/{project_id}/workspaces` creates an ad-hoc workspace from a local project on this machine, without a provider remote.
- Creation is event-confirmed (`workspace_created` carries persisted ID and
  `created` flag); endpoints may return 202 for an existing workspace. Close
  SQLite cursors before per-workspace reads on the bounded read pool.
- Hub proxies remote mutations to active fleet members by node ID; spokes
  mutate only `self` and omit provider overlays from raw summaries.
- **Coordinator chat HTTP API (`/workspaces/{id}/runtime/sessions/{key}/chat`):**
  attaches running owners, serves dormant chats from saved sessions (`dormant:
  true`), starts on the first agent-requiring command, returns `409`
  `setup_in_progress` / `cannot_reload` or `details.reason` for owner refusals,
  and allows `restore` only on coordinator-held resumable chats.
- **Spare worktrees:** warm one detached clean spare per repo/parent outside
  the repo lock; claim only clean owned spares at the freshly fetched revision.
- **Deletion admission (`DELETE /workspaces/{id}`):** CAS from `ready`,
  `error`, or `deletion_failed` (`BeginWorkspaceDeletion`); stable conflict
  codes (`worktreeDirty`, `workspaceSetupInProgress`,
  `workspaceDeletionInProgress`). Offer force-delete only for dirty worktrees.
  Setup rollback requires a matching workspace-ID marker (preserve unmarked or
  mismatched roots); only explicit deletion may accept a live non-symlink
  same-repo Git registration without a marker (preserve unrelated paths and
  keep the row if Git cannot remove a live owned worktree).

## Agent Context, Handoffs, And External Sessions

- **Generated context (`agent_context.go`):** Codex/Pi receive
  `AGENTS.override.md` (context + root `AGENTS.md` up to 1 MiB); Claude
  receives additive `CLAUDE.local.md`, ignored via private worktree exclude
  (fail if Git-visible). Update only marker-owned files; never edit unmarked
  overrides or root `AGENTS.md`/`CLAUDE.md`. Wrap all source-system prose in
  XML-escaped `<untrusted-source-text>` fences (prompt-injection boundary).
- Validate persisted launch specs on every lifecycle admission (setup, retry,
  branch sync, agent launch, hook context); removed/inaccessible PRs fail
  closed and emit no title/URL/branch into context.
- **Quick actions / handoffs (`POST .../runtime/agent-handoffs`):** validate
  inputs before waiting, use shared `agenthandoff.Deliver` pacing/retry, run on
  server-owned context (cancelled before HTTP drain), and deliver once to a
  named `session_key` without launching a second runtime. Native prompt
  arguments (Claude `--`, `agy --prompt-interactive`) are recorded as delivered
  so startup dialogs cannot consume them and retries never paste them twice.
- **Agent hooks and trust (`codexhooks`, `localruntime/agy.go`, Kit profiles):**
  Kit owns hook config mutation and normalization; never enable auto-approval.
  Reuse Codex approvals only for identical hook hashes in sibling worktrees.
  Reuse `agy` workspace trust via a session-only `--settings` override without
  mutating `~/.gemini/antigravity-cli/settings.json`; sibling trust reuse is
  opt-in (`WithSiblingTrustReuse`) and never inherits from parent directories or
  applies to fork/unknown-head PRs.
- **Observation only:** On the full daemon, send a direct loopback request
  with its bearer token to `POST /api/v1/external-agent-registrations` with
  `agent`, native `session_id` and `repo` (a stable `platform.RepositoryIdentity`).
  GET the collection for retained hook evidence. Only direct hooks whose Git
  origin resolves to that identity count. Registration, adoption, ACP import
  and removal share a conversation lock. `DELETE /api/v1/external-agent-registrations/{id}`
  restores ordinary policy, including adoption of recently ended sessions.
  Check the saved workspace or project identity, current verified origin
  and matching pull request together. Inactive saved identities remain in
  scope until removal. Lock all repository keys in sorted order before
  recording a T3 Code runtime. A thread linked before registration blocks
  admission. A matching direct hook received afterward preserves retries
  and reports observed or ended unless Forge actually owns the conversation.
  T3 Code inventory lacks a native conversation ID and agent family. Each
  registration blocks new T3 Code adoptions in its repository until a verified
  direct hook supplies a nonblank thread ID or the registration is forgotten.
  Activity and exit reports without an ID preserve the current hold. A
  conflicting ID from the same repository makes the link ambiguous and
  restores the repository hold until removal.
- **External agent sessions (`external_sessions.go`):** non-Forge agents
  reporting hooks get an adopted workspace once their worktree matches an open
  PR head (sessions exiting without a workspace stay adoptable 1 hour). Forge
  never mutates that checkout or stops its agent on delete. Sessions with
  `T3CODE_THREAD_ID` are never adopted: only the T3 Code inventory
  (`t3code_inventory.go`, which reads T3 Code's thread snapshot) gives a
  T3 Code thread a workspace, as a T3 Code runtime session. Their hooks report
  activity to that session once it exists, and they stay held against resume.
  Each pass also reports the request a mapped thread waits on from the snapshot,
  since a waiting agent sends no hooks, and clears any approval or input
  report on that session, hook ones included, that the snapshot does not show.
  A deletion that removes the worktree moves each stopped thread (with a
  branch) to an uncreated `<t3 home>/worktrees/<repo>/<name>` path, so
  T3 Code's own missing-worktree restore checks the branch out on unsettle.
  Agents launched by Roborev
  (`ROBOREV_AGENT_HOOK_SUPPRESS` or `CLAUDE_CODE_ENTRYPOINT=roborev`, plus
  Roborev-tagged Claude/Codex transcripts) stay quiet in `agent-hook` and are
  never adopted.

## Hooks, Enrichment, And Diff Coherence

- **Repository hooks and `kwt`:** run managed-clone Roborev hooks only on
  Forge-owned common Git dirs (never `worktree_base_path`, never custom hooks
  dirs; optional warnings only). Keep reusable worktree lifecycle in `kwt` and
  share `NewRepositoryCoordinator` across Projects and item workspaces.
- **Kata repo resolution (`resolveKataWorkspaceRepoResolution`):** exact match
  order: manual override -> watched `worktree_base_path` `.kata.toml` UID ->
  unambiguous registered Project -> single synced repo by name; ambiguous or
  missing matches hide Create/Open workspace with a typed reason.
- **Enrichment:** list/detail reads return persisted + last-known-good state
  without foreground Git/tmux probes (no optional repo locks). Divergence
  (30s, stat-only Git-dir fingerprint) and tmux (5s) keep independent cadences
  and errors. Emit `workspace_status` only for durable changes (never tmux-only
  movement, which causes refetch loops). Keep workspace sidebar sort modes
  (`Activity`, `Item activity`, `Agent status`, `Org / repo`) distinct.
- **Diff snapshots (`workspaceDiffCache`):**
  - Files and patches project from one immutable snapshot pair, cached
    stale-while-revalidate (128 MiB inactive LRU; active/selected protected).
    Warn stale only on confirmed HEAD mismatch.
  - Live worktree reads enforce `os.Root` containment (no symlink traversal,
    non-regular untracked files rejected). Selection leases and fleet watches
    run only while the Diff pane is visible.
  - Tracking targets (`devbox_targets.go`) never alter workspace ownership,
    branch association, push routing, or merge-target diff scope.

## Branch Names, Upstreams, And Convergence

- Unusable PR branch names fall back to `kenn-forge/pr-<n>`, numbered variant,
  then detached HEAD (Forge may delete only its synthetic names). Sync managed
  base branches after backing up rewritten tips under
  `refs/kenn-forge/base-backups/<sha>`.
- Git upstream config is the sole source of truth for push/pull/unpushed flags.
  Fork PRs stay untracked (`commits_vs_pr_head` vs fetched head ref, no branch
  sync); configure upstream only when head-repo identity matches the base
  (never by SHA alone). Passive enrichment never contacts remotes.
- The minute PR monitor discovers associations; the pushed-head observer follows linked workspaces.
- Pushed-head observer uses in-process `go-git` (no per-pass Git subprocesses)
  and stops re-syncing after a successful sync for the same observed SHA.
- **Testing:** cover summary/sort changes across DB, `/api/v1/workspaces` JSON,
  and UI; seed launch specs alongside hub PR rows in lifecycle fixtures.
