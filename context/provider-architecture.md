---
type: Reference
title: "Provider Architecture"
description: "Guidance for adding a provider or changing provider boundaries, capabilities, head binding, route policy, or landed-work evidence."
generated: { by: codex/gpt-6.1-terra, at: "2026-12-19T08:30:31Z" }
---

# Provider Architecture

Use this document when adding a provider or changing provider boundaries,
capabilities, head binding, route policy, or landed-work evidence. Read
[`platform-sync-invariants.md`](./platform-sync-invariants.md) for identity and
sync invariants.

## Package Split And Onboarding

Setup starts with local repositories and can finish without connecting a code host.

```text
platform (public)            -> neutral types, capability interfaces, typed errors, registry
platform/<provider> (public) -> provider API transport, normalized into platform types
internal/platformdb          -> SQL projections of public types
internal/github              -> sync orchestration over the registry
cmd, internal/server, UI     -> neutral interfaces or DB rows only
```

- Dependencies stay acyclic: `platform` never imports provider SDKs; public
  provider and `githubapp` packages never import server, SQLite, config, or
  credential discovery.
- Wire a new provider in `platform/metadata.go`, `platform/<provider>`, and
  `cmd/kenn-forge/provider_startup.go::defaultProviderFactories`. Implement
  only supported optional interfaces so type assertions and `Capabilities()`
  agree (`interfacecheck`). Run shared Forgejo/Gitea contract tests in
  `internal/testutil/gitealiketest/contract.go`.

## Capabilities, Workflows, And Availability

- Advertise capabilities strictly from the live registry (never synthesize a
  GitHub default). Missing capabilities fail at feature level; optional read
  failures (CI, tags, releases, comments) never abort core sync.
- Keep workflow approval (existing run) and dispatch (new run) distinct;
  revalidate live definitions/inputs before dispatch without retrying uncertain
  writes. Use `jactionlint` for GitHub workflow YAML (never hand-parse).
- Repo-level gates (capability, write creds, rate limits, repo permissions)
  live in repo operations; item-level gates live in detail responses only.
  Enforce item-level gates (e.g. self-approval) on both server mutations and
  UI availability. Viewer lookups read cached state (non-blocking).
- `read_labels`/`label_mutation` require matching interfaces; GitHub's
  issue-label PR mapping stays inside `platform/github`.

## Head Binding And GitLab Semantics

- Merge and approve bind to the locally reviewed `platform_head_sha` via
  `expected_head_sha` (captured when the UI form opens so background refreshes
  cannot rebind it). Enforcing providers (`mutation_head_binding`, GitLab)
  fail closed with 409 if local head is missing.
- Enforce merge pins upstream (`sha` / `head_commit_id`). Capture non-2xx
  Gitea/Forgejo merge rejections at HTTP level (`MergeRejectionCaptureTransport`)
  and confirm `stale_state` via live read on ambiguous 405/409.
- Only GitLab gates approvals atomically on `sha`; GitHub/Forgejo/Gitea
  pre-check and post-verify, revoking the approval upstream as the approving
  user if the head moved or cannot be verified.
- **GitLab differences:** `AllowMergeCommit` means non-squash accept;
  `squash_option` (`never`/`always`) constrains squash both ways; rebase per
  merge and `request_changes` return `unsupported_capability`; approve bodies
  post as a separate note first; note edits must preserve stored `thread_id`.

## Route Model And Notifications

- Declare ownership for every Huma operation in
  `internal/server/routepolicy/provider_route_policy.go` (hub-only,
  provider + spoke-local overlay, or spoke-local). Spokes proxy hub-only
  operations, overlay local workspaces by provider item identity (never numeric
  SQLite IDs), and fetch their own clones from hub descriptors (failing closed
  with `hubUnavailable` during outages).
- Repo-scoped routes omit host only for the provider default; other hosts use
  `/host/{platform_host}/...` (keep default and `-on-host` `OperationID` pairs
  matching; never add legacy `/repos/{owner}/{name}/...` aliases). Build
  frontend URLs only through generated clients and `provider-routes.ts`
  respecting `apiBaseURL`.
- Notification identity is `(platform, platform_host, platform_notification_id)`
  with repo-scoped watermarks; blank provider values are invalid.

## Landed-Work Evidence And Archive Exports

- **Landed-work (`landedwork/`):** operates on local Git objects only with
  physical commit verification (never trust commit-graph alone; keep Git 2.38
  compatibility without `merge-tree --merge-base`; write synthesized merge
  objects only in disposable alternate views). Missing history, exhausted
  budgets, and unproven rewrites remain explicit gaps (never silent direct
  pushes). Full history requires explicit `FromRoot`.
- Proof rules: rewritten ranges compare exact edit bytes; nonlinear/stacked
  squashes use exact three-way tree matches with replay exclusion
  (`contentSquash`, `witnessedSquash`); over-budget collector queries fail
  without trimming; account identity always carries provider + instance.
- **Archive export (`internal/archive/snapshot.go`):** reads one saved DB view
  without provider refreshes or hot-marking, keeps coverage gaps and per-item
  `author_association`, exports unmeasured zero sizes as unavailable, and
  rejects oversized exports before loading text (`MeasureArchiveSnapshot`).
