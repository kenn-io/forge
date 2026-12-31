---
type: Reference
title: "Platform Sync Invariants"
description: "Guidance for provider-aware repository identity, sync, import, routes, settings, archive, and markdown media."
generated: { by: claude-code/claude-opus-5-6, at: "2026-12-22T21:14:29Z" }
---

# Platform Sync Invariants

Use this document for provider-aware repository identity, sync, import, routes,
settings, archive, and markdown media. Read
[`provider-architecture.md`](./provider-architecture.md) first for package
boundaries and capabilities.

## Repository Identity And Catalog

Repository identity is `(platform, platform_host, key)` where `key` is a
positive integer ID for all providers except Bitbucket Cloud (repository UUID)
and Tangled (repository DID).
GitHub `node_id` is never identity; owner/name/`repo_path` is a mutable route.

- **Typed keys (`platform.RepositoryKey`):** hold `RepositoryKey` in Go (never
  bare int/UUID pairs or hashed UUIDs); flat `platform_repo_id`/
  `bitbucket_repository_uuid`/`tangled_repository_did` exist only at wire/SQL boundaries (derived from
  `RepositoryKey.Wire`, no parallel JSON structs; register Huma APIs with
  `WithRepositoryKeyWireSchemas`; never add `MarshalJSON` to embedded DTOs).
  Store absent Cloud UUID as `""`, never nil UUID. Frontend keys via
  `repositoryKeyString`.
- **Routes and observations:** resolve owner/name to a repository at the edge
  (keeping provider calls route-based except GitHub `GetRepository` by key for
  renames). `ObserveRepository` upserts by key and deactivates displaced route
  occupants; every catalog row requires a verified provider key (never create
  route-only rows). Pending pre-integer GitHub `node_id` rows block observation
  until converted (spokes convert via hub on connect); list every column
  referencing `forge_repos.id` in `repositoryOwnedColumns`.
- Compare repos via `Identity()` (check `ActiveRepo` for nil before `.Row()`).
  Scope all repo-owned data, presets, and `hidden_from_ui` flags by internal
  catalog ID (never route; removing the last exact config entry clears hidden
  state). Keep `repo_path` mandatory for nested GitLab namespaces and preserve
  provider casing unless `LowercaseRepoNames` applies.
- Persist provider-supplied web/clone URLs, default branches, and metadata on
  every settings-refresh branch. Repository privacy (`is_private`) is
  three-state (`NULL` = unknown; GitHub separates internal via `visibility`;
  Bitbucket DC requires both repo and project non-public).

## Provider Hosts, Tokens, And Git Clones

- Self-hosted hosts are `hostname[:port]`. Missing tokens fail only that host.
  Each `(provider, host)` owns its token chain; conflicting providers sharing a
  hostname disable ownerless host clone fallback. Non-GitHub repos on one
  `(provider, host)` must declare equivalent token chains.
- **Fallback lookup order:** repo `token_file` -> repo `token_env` -> covering
  App (reads) -> owner PAT -> platform token -> default public-host env
  (`KENN_FORGE_FORGEJO_TOKEN` / `KENN_FORGE_GITEA_TOKEN`; none for `gitlab.com`)
  -> provider CLI (`gh --hostname`, `glab config get token --host` stripping
  env overrides, `fj` `keys.json` skipping expired OAuth). CLI tokens never
  count as configured credentials and evict only on provider rejection.
- Config reload starts newly credentialed provider hosts before resolving their configured repositories.
- **Clones:** select Git auth by exact repo > owner > fallback (never GitHub
  App tokens for smart HTTP). Partition clone storage by stable identity,
  retain earlier bare clones across renames, fail closed when credentials are
  required (`WithRequiredCredential`), and fetch per-item clones only when
  head/base commits are missing.

## Sync, Mutations, And Historical Archive

- **Revision fences & clocks:** fence child datasets and freshness to parent
  snapshot revision (local writes advance it; never order local writes against
  sync by wall clock). Compare provider timestamps only with provider
  timestamps, Forge clock only with Forge clock. Never put foreground deadlines
  on shared provider HTTP clients; wrap budgeted clients with
  `WrapSyncBudgetTransport`.
- **State rules:** locked PRs keep upstream state but filter/count as closed.
  Absent assignees mean unknown (distinct from `[]`). Complete comment/review
  sets replace; submitted reviews stay additive. Comment deletes call the
  provider first and remove SQLite rows only on authoritative sync.
- **Issue-PR references:** ingest native cross-reference events linked by
  tracked repo ID (never parse markdown on list reads; historical references
  survive mention removal).
- **Suggestion apply (`ReviewSuggestionApplier`):** all-or-nothing batch bound
  to expected head; server rebuilds suggestions from persisted thread metadata,
  re-checks all consumed rate buckets (fail closed on unknown), and reruns
  detail sync after any in-flight sync (`EnqueueDetailSyncOrRerun`).
- **Historical archive (`internal/archive/`):** scheduling layer over canonical
  sync, keyed by stable repo ID. Every writer of `provider_created_at` calls
  `seedArchiveItemProgressTx` in the same transaction. Only provider-confirmed
  removed/moved/inaccessible parent lookups are terminal (`removed_upstream`
  stays stored for rediscovery but hidden from public reads/projections;
  `inaccessible` stays visible). Pace archive requests on provider/local floor
  alongside live sync (never wait on or cancel for live passes). Detailed
  reports use `kenn-forge-archive-report/1` with half-open UTC windows.

## Provider-Specific Shapes And Markdown Media

- **GitLab:** note IDs identify comments, discussion IDs identify threads;
  `iid` is repo-scoped (persist provider object IDs separately). Translate only
  repo-scoped markdown upload URLs to the project-upload API. Keep authored
  close/reopen system notes for issue timelines. Only approve and unapprove
  system notes become review events. Automatic resets become `approval_reset`
  events, which activity and reports leave out. The review decision comes
  from the approvals API, never from notes. Historical MR inventory is
  unsupported (offset ties).
- **Forgejo / Gitea:** self-hosted instances are distinct hosts from Codeberg/
  gitea.com. Normalize Gitea 1.24 object-shaped timeline labels at transport,
  capture Forgejo merge metrics dropped by SDK, read Gitea Actions only on
  1.26+, and keep inline review hydration complete-or-error.
- **Bitbucket:** `bitbucket.org` uses Cloud (UUID identity, drain pages outside
  SDK, cannot reopen declined PRs, submit stable reviewer IDs, fetch source
  branches); other hosts use Data Center (`/scm/` is transport only; comments/
  threads stay disabled until wire-verified; validate diff fetches against
  observed head). Scope Git credential parsing to Bitbucket (colons are valid
  in other providers' tokens).
- **Tangled:** `tangled.org` only, read anonymously (`SourceKindAnonymous`).
  Writes run the user's `tangled` CLI, which owns the login. Once it succeeds,
  never report failure because the API has not caught up. Issues and pull requests share one number space. Tickets
  carry no update time: `UpdatedAt` is the newest patch, never a state change,
  because open lists omit reopen times and a regressing time is rejected as
  stale. A moderator can delete the newest patch, so pull requests set
  `UpdatedAtCanRegress`: sync applies the older snapshot but keeps the latest
  time it has seen. List sync leaves issue timelines to the detail queue, which
  keeps its progress when the budget runs out and owes every closed item one
  read of its closed revision (`detail_revision`, never a time comparison). Never let the provider return a partial record:
  only `temp.repo.getRepoByName` documents the default branch, and a patch with
  a malformed commit is an error. A patch may name no source, so launch specs
  require the head commit, which Git fetches from the base repository, and not
  a branch.
- **Markdown media:**
  - Serve markdown SVGs with a sandboxed origin and scripts disabled (including
    cache hits); key image cache by stable repo ID.
  - Render inline video only where the provider plays it (GitHub bare
    attachment URL after `Range: bytes=0-0` probe, max 2 probes/page; GitLab
    video-extension image syntax; no conversion on Gitea/Forgejo; remove raw
    `<video>` on GitLab/Bitbucket; never play video in source browser).
  - Use `preload="none"` and no `autoplay`, stream uncached/uncompressed with
    15s client-write stall timeout, abort truncated streams, and validate
    attachment URL hosts strictly.
- **Testing:** use GitLab CE / Forgejo / Gitea container fixtures when fake
  transports cannot prove real REST behavior.
