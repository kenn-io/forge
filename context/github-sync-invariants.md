---
type: Reference
title: "GitHub Sync Invariants"
description: "Guidance for internal/github/, GitHub adapter code, sync handlers, and GitHub-derived freshness."
generated: { by: claude-code/claude-opus-5-6, at: "2026-12-22T12:40:27Z" }
---

# GitHub Sync Invariants

Use this document for `internal/github/`, GitHub adapter code, sync handlers,
and GitHub-derived freshness. For provider-neutral identity, capabilities, and
package boundaries, read [`platform-sync-invariants.md`](./platform-sync-invariants.md)
and [`provider-architecture.md`](./provider-architecture.md) first; notifications
live in [`notifications-in-activity.md`](./notifications-in-activity.md).

## Role Boundary And Identity

- GitHub API clients, sync, quota tracking, and mutations run only on a hub
  (spokes keep lazy smart-HTTP Git credentials only). `--disable-sync` pauses
  background refresh without disabling foreground operations.
- Preserve `platform_host` across storage, queries, and repair; fall back to
  the default host only when omitted and allowed. GitHub owner/name keys
  case-fold (do not generalize that to nested/mixed-case providers).

- Defer the first Git download for pattern matches until a reader opens a pull request, browses source, or creates a workspace. Keep refreshing existing clones.

## Freshness, ETags, And Probes

- Above 100 tracked GitHub repositories per host and owner, query changed issues,
  pull requests, and pushes per credential. Advance quiet repositories only on a
  complete answer. List new repositories' open items together. Check repositories
  by name in batches for identity, archive state, and open counts. For live
  repositories, check the latest release and releases published since the
  last individual read. Use spare requests for daily reads of quiet repositories,
  oldest first, to catch edits the batch misses. Even one spare request allows
  one individual read. Backdate batch checks in `issues_full_read_at` so they
  never suppress a full list. Backdate errors further to retry behind older checks.
  Mark archived reads complete only after listing and revisiting open items.
  If the change search fails, treat every live repository as due and read the
  least recently read first with spare requests. In quiet repositories, use
  only spare requests to refresh checks on pull requests with no edits for a
  day, least recently read first. Opening a pull request refreshes it immediately.

- **Detail-fetched honesty:** marking an item detail-fetched requires comments,
  reviews, review threads, commits, and system timeline events to match that
  claim. A bulk PR read that overflows its history pages keeps the mark while
  its head and `updated_at` match the stored PR and `updated_at` is no later
  than the mark; a change, overflowing checks, or a write that raced the read
  clears it. `last_activity_at` is the provider's
  authoritative `updated_at` (never notification `source_updated_at` or local
  clocks). Only comment sync writes `comment_count`.
- **Cadence and modes:** airplane mode pauses scheduled passes after the
  current pass while keeping manual sync, item visits, relay hints, and queued
  notification acks active. Hot (last 10 viewed open PRs, recorded async off
  the SQLite writer) and workspace-linked PRs use the serialized watched pass;
  dormant open items get daily checks; closed history stays out of routine
  polling. On conflicted (`dirty`) PRs, only queued/running checks keep CI due.
- **ETags and 304s:**
  - `304 Not Modified` does not spend sync budget.
  - Read issues changed since the last successful sync, including its final second.
    Attempt a full read every six hours for deletions and transfers. If it fails,
    resume from the last successful update until the next attempt.
    A full read whose only failures are comment lookups still saves progress;
    the detail queue retries those issues.
  - Multi-page open pull request lists use a single-item detector
    (`state=all&sort=updated&per_page=1`) persisted in `forge_http_etags` only
    after an error-free repo sync (dropped on any later-page failure, never
    seeded when native stacks are preferred).
  - CI, repo metadata, issue comments, PRs, reviews, and commits revalidate in
    `revalidatingTransport` (returning cached 200 with `Link` headers).
  - A parent 304 still refreshes children (comments, moderation, threads,
    pending CI) unless a batched 25-PR GraphQL freshness probe matches its
    baseline (`prFreshnessBaselines` / `drainDetailQueue`; full read every 30m
    for watched, 1d for drain; unknown mergeability or >100 comments/25 threads
    never vouch; incomplete reads clear the baseline).
  - Explicit manual refreshes and closed/merged/missing-diff PRs request a full
    parent body. After a changed issue page, read the complete comment list.
    GitHub can confirm cached PR details and comment pages for free.
    Full issue detail reads still spend quota.
- **Mergeability and split-auth:** GraphQL mergeability comes from
  `mergeStateStatus` (preserves branch protection). Because GitHub computes
  `mergeStateStatus`/`viewerCanMergeAsAdmin` per credential, reads as the merge
  credential write `merge_rules` separately so App syncs cannot overwrite user
  mergeability (`merge_bypass.go`). Never stamp observation times for empty or
  `"unknown"` mergeability.

## Merge Queues, Blocking Checks, And SHA Safety

- **Merge queues (`merge_queue.go`):** read per PR (never snapshot the whole
  queue), bound to the base branch. Do not store `merged`/`manual` removals;
  clear removal state on later enqueue, reopen, or newer head commit/force-push,
  and clear all queue state on terminal PR state via SQL trigger. Never request
  `mergeQueue.configuration` in PR reads; fall back from read App to write
  credential on integration refusal. `ErrMergeQueueRequired` falls back to
  enqueue (`merge_action: merge_queue` with no method/title/message, GitHub.com
  only). Waiting deferred merges never display as provider merge queue entries.
- **Blocking checks (`required_checks.go`):** read both rulesets and classic
  branch protection (compare workflow paths by filename only, paginate combined
  status past 30). Collapse same-named check runs by newest `check_suite_id`
  then attempt (not check run ID alone), but only within one workflow and
  trigger, because workflows share job names. A check whose workflow run is
  unknown collapses by app and name, except that a newer suite's GitHub Actions
  job never hides an older one with an identifiable check suite that failed or
  still runs. Drop jobs of a cancelled run replaced on the same commit (`WithoutReplacedRuns`), keep failed
  runs and unresolved
  required workflows, and preserve them across GraphQL rollups on the same head
  and base, along with any required check the rollup leaves out. After a new base
  or a reopen, CI has no observation time and stays `pending`, or `failure` when a
  stored check failed, until a direct read applies the rules
  (`cistate.RulesUnread`); no rollup replaces it.
  No check or status name satisfies a required workflow, and neither does the
  repository's own workflow of the same path; a path required from two
  repositories needs a run of two workflows. GitHub fails a whole
  bulk query that asks for workflow runs without Actions read access, so a
  refusal drops them for that repository.
- **Overlapping CI reads (`internal/cistate`):** every CI write combines its
  answer with the CI stored at that moment, in one transaction, ordered by when
  each answer was requested (per GraphQL page). A pull request write keeps the CI
  stored for its head, never CI its caller read earlier.
- **SHA-sensitive rules:**
  - Never carry CI status or head-derived summaries across a head SHA change;
    workflow approvals bind to PR identity, not SHA alone.
  - Commit-event `obsolete` is set only by in-process clone reachability inside
    the parent snapshot transaction (never frontend-inferred, never recomputed
    on terminal MRs).
  - Review suggestion apply validates against the thread's `DiffHeadSHA`,
    commits to the PR head repo bound by `expectedHeadOid` (mapping `NOT_FOUND`
    to `head_repo_unknown`), and charges both REST and GraphQL buckets.
  - UI mutations never eagerly mutate local state: re-read or commit the
    complete returned MR. Merged-actor repair runs after every MR index cycle
    and emits `pr_detail_refreshed`.

## Native Stacks And Historical Archive

- **Native stacks (`prefer_github_native_stacks`, default on):** confirmed
  native stacks claim PRs first (keyed by bottom PR number; overlaps fall back
  to branch inference), and stack detection runs per repo immediately after
  repo sync and again after drains. Merging a native member merges all unmerged
  members below it (async on GitHub.com; GHES stays synchronous; merge queue
  targets the stack base; mid-stack blocker computed once in `midStackBlocker`).
  Omit preview GraphQL fields when disabled (never `@include(false)`), and
  fence results by preference generation on toggle.
- **Archive & tracked-repo identity:**
  - Deduplicate tracked repos by stable provider ID with exact-config
    provenance (`ExpandedRepoSet`); never cross conflicting stable IDs on route
    recovery. Live sync/notifications skip provider-archived repos (flips apply
    without restart), except that each item still held open is reconciled once
    per Forge run, after live repos, retrying only failed reads. A manual
    Refresh always fetches a stored item. Opening a closed item automatically
    fetches its details if they've never been fetched.
  - Removal pausing (`configuration_removed`) defers completely if any config
    ref is unresolvable. Archive hydration runs canonical item sync bypassing
    parent ETags, fails on superseded races so missing history retries, and
    validates removed-upstream 404/410s against repo probes.
  - Use spare archive quota to load the past year of GitHub closures newest ranges first. Respect `archive pause`, and leave comments and reviews for the first open or full archive.
  - **Archive pacing:** with a known provider window, pace above a linearly
    decaying `archiveQuotaFloor` (gating item starts; in-flight attempts spend
    down to the per-pool reserve). Otherwise spend local hourly surplus above
    `archiveLiveFloor`. Never stall archive work on live sync passes.

## Auth Routing, Quota, Relay, And `gh` Shim

- **Auth & credentials (`auth_router.go`):** route by `(host, owner)` (exact
  repo > owner > fallback; fail closed on missing route). Covering App
  installations lead read chains; workspace Git uses PAT/user routes (never App
  tokens) and fails closed with `missingRouteTokenSource`. Private
  `user-attachments` use PAT/`gh` (404 fallback via `POST /markdown`); video
  redirects drop `Authorization`. Keep `RoutedClient` explicitly implementing
  every owner-bearing optional interface. Record persistent failures in
  `git_access` and `repo_errors`.
- **Quota (`quota.go`, `budget.go`):** key pools by `(host, identity, resource)`
  and track the live window with least remaining (prefer core headers over
  `/rate_limit`). Gate background eligibility on REST via one snapshot-cadence
  check (`backgroundReserveExhausted`). Local `sync_budget_per_hour` rolls on
  its own clock, protects essential discovery reserve, and drops late refunds
  after window roll. Detail drains skip unaffordable items without exhausting
  the credential.
- **Activity relay (`relay.go`):** stateless hints only (dropped if over
  budget/cooldown); never advance normal list ETags or fan unassociated check
  events across PRs. Batch Actions hints in the relay, reserve workflow-list
  capacity, and keep relay status from triggering data reloads. Checks and
  repository work refresh in their own lanes (`relayLane`). A refresh that
  rewrites every open PR of a repository never overlaps item refreshes there.
  All lanes share one request pace (`relayRequestBurst`), because GitHub refuses
  an account's requests past 900 a minute.
- **GitHub CLI shim (`kenn-forge gh`):** filter/order in SQL, delegate
  incomplete archives or missing commands verbatim to upstream `gh` preserving
  stdout bytes, log argv via debug `slog`, and prevent wrapper loops with hop
  caps (`internal/cli/ghcli`).
