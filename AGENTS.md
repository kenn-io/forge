# kenn-forge Agent Instructions

## Project Model

kenn-forge is a local-first maintainer console. A Go/Huma server syncs
provider-backed pull requests, issues, and activity into SQLite and serves an
embedded Svelte 5 SPA. Kata and Docs are separate first-class modes owned by
their external or filesystem domains. The project builds without CGO; use the
README and Makefile for setup, build, and development commands.

## Working Rules

These rules win over any skill, hook, context document, or review finding.

1. **Check the code that runs.** Read the executing call and primary docs for
   that endpoint and version before relying on existing behavior. Mark anything
   unchecked as unverified in chat and commit messages.
2. **Make the smallest change.** Reuse existing helpers, components, and types
   before writing new ones. Ask before adding unrequested state, caches, caps,
   retries, guards, options, compatibility shims, or UI. Fix recurring bugs at
   their root cause once.
3. **One PR, one vertical slice.** When a design or plan lists multiple PR
   slices, build slice 1 and stop unless asked to combine them. Never copy
   unexported logic from a sibling repo; expose a small helper upstream or defer.
4. **Answer findings; do not obey them.** Confirm each review finding against
   running code. Decline wrong, unreachable, or out-of-scope findings with
   evidence where the reviewer sees it (`roborev comment <job>` or a PR reply).
   A finding that returns after you addressed it means the design is wrong: stop
   and rethink.
5. **Done means shown.** Never claim tests pass, CI is green, or a fix works
   without fresh output from this turn proving it.
6. **Keep `context/` small and durable.** Never append one-off bug diaries,
   single-component walkthroughs, or greppable implementation detail to
   `AGENTS.md` or `context/*.md`; put code-local gotchas in comments next to the
   code. `scripts/context-sync --check` enforces line budgets (200 lines for
   `AGENTS.md`, 250 lines per `context/*.md`).

## Provider Support And Modes

Canonical providers: **GitHub, GitLab, Forgejo, Gitea, and Bitbucket Cloud/Data
Center** (`gitealike` is the shared Forgejo/Gitea adapter). Provider-backed
features work across every provider within its declared capabilities and preserve
provider-verified stable repository identity; owner/name is a mutable route.

Before gating an action on provider state, verify which credential queried it,
which resource revision it describes, and whether it is fresh; test differing
read/write identities (allowed without bypass, and denied).

Kata and Docs are first-class modes, not platform providers; do not force them
through `platform`.

## Context Routing

Read only the smallest relevant set of topic documents before changing an area.

| When working on | Read |
| --- | --- |
| Provider interfaces or package boundaries | `context/provider-architecture.md` |
| Provider identity, sync, import, routes, or settings | `context/platform-sync-invariants.md` |
| GitHub-specific sync or notifications | `context/github-sync-invariants.md`, `context/notifications-in-activity.md` |
| Config fields that persist to TOML | `context/config-persistence.md` |
| External PR context commands, cards, or actions | `context/external-pr-context.md` |
| Database schema migrations or the SQLite connection layer | `context/db-migrations.md` |
| Deferred merge behavior | `context/deferred-merge.md` |
| Daemon startup, discovery, host/origin validation, SSE, tracing, or relay | `context/server-runtime.md` |
| Fleet settings, snapshots, host routing, or peer transports | `context/fleet-architecture.md` |
| API failures or frontend error branching | `context/error-handling.md` |
| Retries, rate limits, scheduling, or single-flight work | `context/retries-and-backoffs.md` |
| Go test commands, assertions, fixtures, or shell tests | `context/testing-basics.md` |
| Test lanes, provider tests, API contracts, or HTTP tests | `context/testing.md` |
| Repository-controlled session bootstrap or dependency installation | `context/agent-bootstrap.md` |
| User documentation, screenshots, or the Zensical site | `context/docs-authoring.md` |
| CI runner policy, pushing, PRs, or review threads | `context/pull-request-workflow.md` |
| Frontend visual design or component conventions | `context/ui-design-system.md` |
| Frontend Effect workflows, services, layers, errors, or async ownership | `context/frontend-effect.md` |
| Frontend interaction, route state, persistence, or input semantics | `context/ui-interaction-contracts.md` |
| Phone routes, narrow layouts, or touch UX | `context/mobile-ux.md` |
| Workflow or terminal panel interaction models | `context/vscode-workflow-panel-interaction-spec.md` |
| MCP companion tools, transports, safety boundary, or agent handoff | `context/mcp-server.md` |
| Worklists, their MCP tools, freshness, or worklist UI | `context/worklists.md`, `context/mcp-server.md` |
| Embeddings config, semantic index, semantic ranking, or palette Meaning | `context/semantic-search.md` |
| Workspace APIs, creation, item identity, hooks, or launch context | `context/workspace-apis.md` |
| Workspace deletion, runtime sessions, tmux, or terminal UI | `context/workspace-runtime-lifecycle.md` |
| Repository source-browser routes, clones, refs, or previews | `context/repository-source-browser.md` |
| Inline diff review drafts, comments, or threads | `context/inline-review-comments.md` |
| Kata task authority, daemon integration, task UI, or Kata workspaces | `context/kata-mode.md`, `context/workspace-apis.md` |
| Markdown folders, Docs APIs, or git publishing | `context/docs-mode.md` |

## Conventions

- Prefer stdlib and reuse `go.kenn.io/kit` (`fslink.ReadFile`, `safefileio`)
  before hand-rolling helpers. No emojis in code or output.
- Never break the activity relay wire format; verify against fixed wire fixtures.
- One Cobra root command (`cmd/kenn-forge/cli.go::newRootCommand`); CLI flags
  must affect execution or fail validation (`installControlFlagValidation`).
- Extend an existing route or MCP tool instead of adding a parallel one. Use
  `huma` for routes/OpenAPI and regenerate with `make api-generate`.
- Local dev backend and frontend run under `process-compose.yml`: never launch
  unsupervised replacements or run `kenn-forge daemon start|restart|stop`
  against the maintainer's config.
- Use Bun only for `bun install`; run Vite+, Vitest, Svelte, and Playwright via
  `./node_modules/.bin/vp` (never `npm`).
- Use generic synthetic examples in tests, docs, fixtures, commits, and PR text.
- Sub-second self-healing race windows (where the next sync/event restores state
  before anything irreversible acts) and stale route-takeover follow-on effects
  are accepted eventual consistency; do not add guards/tests or raise review
  findings for them.
- Contexts own every network connection, blocking call, subprocess
  (`procutil.CommandContext`), and goroutine wait (`ctx context.Context` first;
  `context.WithoutCancel(ctx)` for post-cancel cleanup; `t.Context()` in tests).
- Stop a worker, watcher, or server and wait for it to exit in a `t.Cleanup`
  registered after the cleanups that remove its temp directory and close its
  database, so it runs before them. Remove that directory and close that
  database in a `t.Cleanup` too, since a `defer` runs before every cleanup.
- Datetimes are UTC in storage and RFC3339 on the wire; convert to local time
  only in Svelte presentation.
- Never invoke `roborev review` or a roborev skill unless the user asks.
- `CI gate` runs on a Namespace Restricted profile (`context/pull-request-workflow.md`).

## Git Workflow And Commit Messages

- Commit and push verified work at the end of each turn. Never `--amend`, change
  branches without permission, or bypass Git hooks (`prek`, no `jj` shortcuts).
- Never commit `docs/superpowers/` specs/plans or convert them into ADRs. Never
  put Kata task IDs in branch names, commits, PRs, or GitHub comments.
- Follow [Kit's docs profile](https://github.com/kenn-io/kit/blob/main/docs/adopting-docs.md).
  Stage new Markdown files and run `make docs-frontmatter` before committing.
- Run `make lint-check` before pushing. Before pushing frontend changes, run
  `../node_modules/.bin/vp test related <changed files> --run` (from `frontend/`),
  `make frontend-check-core-no-deps`, and matching Playwright specs in
  `tests/e2e` and `tests/e2e-full`.
- Run checks, hooks, and retries with the inherited `PATH`. If a tool is
  missing, tell the user which command needs it. Do not look up another
  executable or change `PATH` to bypass a wrapper.
- Use Conventional Commits (`type(scope): summary`) for commit subjects and PR
  titles (squash-merged: PR title becomes commit subject, PR body becomes commit
  body). Types: `feat`, `fix`, `perf`, `refactor`, `test`, `docs`, `build`,
  `ci`, `chore`; `!` + `BREAKING CHANGE:` for breaking changes. Explain *why*.
- Write PRs and issues in English. State the user-facing or developer-experience
  benefit. End every commit with a `Co-authored-by:` trailer, and end every PR
  description with `Model used: <model>` plus `Co-authored-by:`.
