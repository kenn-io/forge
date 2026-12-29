---
type: Explanation
title: "ADR 0004: Live Worktree Registration Authorizes Cleanup"
description: "Allows cleanup when the expected repository has a live registration for the workspace path."
generated: { by: codex/gpt-5.6-sol, at: "2026-08-09T22:16:01Z" }
---

# ADR 0004: Live Worktree Registration Authorizes Cleanup

## Status

Accepted

## Context

kenn-forge writes an ownership marker into linked-worktree metadata when it
creates a workspace. Workspaces created before that marker was introduced have
valid persisted records and live Git registrations but cannot be deleted or
retried because cleanup treats the missing marker as unproven ownership.

## Decision

An exact live linked-worktree registration in the repository resolved for the
persisted workspace is sufficient authority for cleanup. The ownership marker
is not required for workspace deletion or retry cleanup.

Cleanup will still preserve a checkout that belongs to another repository, a
standalone replacement clone, or a path no longer registered by the resolved
repository. A same-repository live registration at the exact persisted path is
treated as the workspace even if it appeared after cleanup planning.

Ownership markers remain part of worktree creation and rollback, where they
distinguish the generation kenn-forge just created from a replacement that may
have appeared during a failed setup.

## Consequences

- Pre-marker workspaces are deletable without migration or manual metadata
  repair.
- A manually created linked worktree at the exact persisted workspace path in
  the expected repository is treated as the workspace and can be deleted.
- Replacement repositories remain protected by repository identity; a
  same-repository replacement at the persisted path is deleted.
