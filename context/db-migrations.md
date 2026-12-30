---
type: Reference
title: "Database Migrations"
description: "Guidance for creating, editing, reviewing, or validating database schema migrations in internal/db/migrations/ (NNNNNN_description.{up,down}.sql)."
generated: { by: human:rodboev, at: "2026-12-02T17:12:58Z" }
---

# Database Migrations

Use this document before creating, editing, reviewing, or validating database
schema migrations in `internal/db/migrations/` (`NNNNNN_description.{up,down}.sql`).

## Policy

- Keep application rules in application code. Use database grants to bound
  credential access, including tenant isolation. Use keys, foreign keys,
  uniqueness, and nullability for structural integrity. Keep user authorization,
  business rules, and lifecycle decisions out of grants, `CHECK` constraints,
  triggers, and row-level policies.
- Author forward database migrations (tables, columns, indexes) directly in a
  pull request without a separate approval gate; pull request review and CI
  checks gate the change. Treat migrations on `origin/main`, a tag, a release
  branch, or any retained database as immutable. Never edit, rename, renumber,
  squash, or delete a shipped migration. Add at most one new migration per
  database or module per pull request, amended in place until merge, with no
  compatibility shims for unshipped schema. Never run branch builds or
  migrations against live or production databases; test upgrades on isolated
  scratch copies or backups.

## History Checks

- `go run ./tools/migrationhistorycheck` enforces immutability, unique numbers, and one
  new migration per PR, but cannot see production use or refs it was not given.
- In GitHub's synthetic PR merge checkout it compares against the merge's first parent, so
  target-branch migrations added after the PR opened count as inherited, not new
  (`tools/migrationhistorycheck/main.go::pullRequestComparisonRef`).
- Two PRs can each pass and still merge the same migration number, which stops
  golang-migrate from loading any migration.
- The commit hook checks only staged migrations, so it cannot see a number main takes
  later. The pre-push hook compares the branch with `origin/main` as PR CI does; fetch
  `origin` first, since a stale ref hides the collision. While the PR is open, renumber
  its migration to the next free number whenever main takes its number. For a stacked
  branch, set `KENN_FORGE_MIGRATION_PR_BASE_REF` to its parent branch (`prek.toml`).
- Repair a merged duplicate number by renaming the later-merged migration to the next
  number with content unchanged; pure renumbering is the only allowed change to a base
  migration (`tools/migrationhistorycheck/main.go::isPureRenumbering`).

## Rules

- Keep each migration in golang-migrate’s transaction: do not use `NoTxWrap` or `COMMIT` in SQL. The clean marker commits with the migration, and startup rolls a dirty version back.

- Keep `.down.sql` honest: if data cleanup is one-way, say so and undo only reversible schema artifacts.
- Retiring manual kanban states authorizes discarding their values and metadata for
  PRs and issues; it does not authorize changing provider lifecycle, automerge,
  merge queues, or unrelated user data.
- Validate migrations through `db.Open()` and application-level tests; do not test `golang-migrate` internals.
- Do not add fill, repair, or validation triggers as a shortcut around fixing write paths or rebuilding a SQLite table when a real schema invariant is required.
- SQLite `CHECK` accepts a `NULL` result; assert `IS NOT NULL` before validating a
  conditionally required nullable value
  (`internal/db/migrations/000048_kata_issue_links.up.sql:16`).
- Kit `sqlcheck` is disabled because existing `CHECK` constraints are intentional
  (`.golangci.overlay.yml`; new application invariants still live in Go types and
  write-path validation, `internal/db/types.go::ActiveRepo`).
- A SQLite parent-table rebuild must drop and recreate dependent triggers, and
  foreign keys must be disabled before golang-migrate starts its transaction
  (`internal/db/migrations.go::runRepositoryCatalogMigration`).
- A recorded migration version and the physical schema must match; there is no
  supported partially upgraded schema state.
- Never use a no-op SQL migration as a version marker for schema work done later in
  Go; new schema artifacts belong in the SQL migration that introduces them.
- Never make migrations tolerate duplicate pre-existing columns with conditional
  `ADD COLUMN` or Go-side repair; an impossible version/schema combination must fail.
- Do not add migration triggers, defaults, or repair hooks to compensate for insert
  paths that omit newly required columns; update every current-schema insert.
- `forge_repo_author_counts` is derived from merge requests and issues; recreate its triggers when rebuilding either item table.
- Do not "downgrade" a current test database by editing `schema_migrations` or dropping
  schema artifacts. Historical shapes belong only in migration tests that build them
  directly, never in query, API, or UI tests.
- When changing persisted data, test with real SQLite tables and representative child
  rows, including records lost through foreign keys, uniqueness conflicts, or `INSERT OR IGNORE`.

## Connection Layer

- Package queries go through the `*DB` helpers or the pool-specific `stmtCache`, never
  `d.ro`/`d.rw` directly outside `BeginTx`; direct calls recompile every time
  (`internal/db/stmt_cache.go::stmtCache`).
- Per-connection pragmas live only in `connectionDSN`; idle limits equal open limits
  so compiled statements persist (`internal/db/db.go::openPool`). One exception: in WAL
  mode, `DB.init` switches the writer from FULL to NORMAL during `runMigrations`.
- Migrations must never drop or rebuild `sqlite_stat1`; a query-plan assertion needs
  seeded rows plus `DB.Optimize` first (`internal/db/db.go::Optimize`).
- Never expand an unbounded ID list into `IN (?, ...)`: SQLite caps a statement at
  32,766 bound variables; bind a JSON array through `json_each(?)` or batch
  (`internal/db/queries.go::GetWorktreeLinksForMRs`).
- In a `UNION ALL` feeding `*time.Time`, the first arm must use a bare column reference
  there, not `NULL` or an expression; modernc.org/sqlite caches the first arm's decltype
  and a blank one breaks `Scan` for every arm
  (`internal/db/queries_archive_snapshot.go::LoadArchiveSnapshotItems`).

Migration `000096` reopens eligible completed pull request lookups in full GitHub archives. It queues a one-time provider re-read for subsequent full archive passes; account types remain absent until then.

## Federation Spoke Preparation

Migration `000054_federated_spoke_preparation` is the atomic standalone-to-spoke
preparation boundary.

- Backfill launch specifications only when existing rows contain every required fact;
  never synthesize readiness, and keep missing facts discoverable
  (`internal/db/queries_workspace_launch_specs.go::DB.ListUnpreparedProviderWorkspaces`).
- Backfilled launch specifications start with an expired visibility lease, so spoke
  preparation must refresh them from the hub.
- Ad-hoc and Kata workspaces do not require provider launch specifications.
- The down migration removes only migration-54 tables and triggers and never rewrites
  provider, workspace, review, workflow, or notification source rows.
- Review drafts stay on the source spoke as an audit trail after handoff.
- Keep historical handoff receipts even for retired features: their hashes bind
  existing preparation seals and contain no manual status values
  (`internal/db/protocol_migration.go::DB.MigrateFleetProtocol3To4`).

## Migration Review Checklist

- [ ] The migration runs from the previous schema version to the new version.
- [ ] Existing rows are transformed before new constraints or triggers are installed.
- [ ] Foreign-key child rows are moved or merged before parent rows are deleted, unless the product decision deletes the parent and its owned state as one unit.
- [ ] Unique-index conflicts are handled intentionally: true duplicates are deleted, non-duplicate children are preserved.
- [ ] `PRAGMA integrity_check` and `PRAGMA foreign_key_check` are clean on migrated test data.
