---
type: Reference
title: "UI Interaction Contracts"
description: "Guidance for frontend behavior invariants covering identity, route state, persistence, keyboard/focus ownership, pane hosting, and list/activity semantics."
generated: { by: human:rodboev, at: "2026-12-15T14:15:14Z" }
---

# UI Interaction Contracts

Use this document for frontend behavior invariants covering identity, route
state, persistence, keyboard/focus ownership, pane hosting, and list/activity
semantics. See [`ui-design-system.md`](./ui-design-system.md) for visual
primitives and [`workspace-runtime-lifecycle.md`](./workspace-runtime-lifecycle.md)
for backend runtime rules.

## Identity, Routes, And Links

- Remote daemon access may use plain HTTP: never require secure-context-only
  browser APIs.
- Item identity always includes normalized `platform_host`, canonical provider
  alias (`gh`/`gl`/`fj`), stable repository ID, and canonical item type
  (`pull_request` vs `issue`, since numbers can collide). Use shared route types
  from `frontend/src/lib/stores/router.svelte.ts` (`resolvedPlatformHost`,
  `identityEquals`, `canonicalItemType`).
- Restore cached details only by verified provider/host/repository ID, never
  route alone. Reset transient action state (drafts, dialogs, review forms)
  when switching items or replacing a known repository ID; keep cached state
  read-only until revalidation confirms write authority.
- Resizing never rewrites canonical `/pulls/...`, `/issues/...`, or
  `/host/{platform_host}/...` URLs into `/focus/...` or `/m/...`; responsive
  presentation belongs in the shell. Keep compact desktop distinct from
  phone-like sizing.
- Links: `item-ref` hrefs carry the base path while plain clicks route from data
  attributes so prefixes apply once; explicit non-`_self` targets keep native
  navigation, and plain clicks on untracked links offer to add the repository;
  late async link resolutions apply only
  while the click's URL and selection remain current (`initItemRefHandler`).
  Modified terminal links open synchronously without daemon lookup and must not
  leak to the terminal process.
- Catalog-backed routes (Docs, repo browser, Kata panes) never commit an
  unloaded ref/selection to the URL on failure; Docs task references open Kata
  externally with `noopener,noreferrer`.

## Lists, Filters, And Bulk Actions

- Every PR and issue list ships with Shift/Cmd-click multi-selection
  (`createRangeSelection`, whose Escape clears the selection before the open item
  closes) and a right-click `ItemActionsMenu` acting on the
  selection, gated per eligible item (`stores/item-actions.ts`). Bulk label and
  assignee edits send deltas applied server-side under `LockItemMembership`
  (never full replacement). Bulk merge pins each head, defers pending CI, and
  skips failed CI.
- PR, issue, and Activity filters are defined once in
  `frontend/src/lib/components/shared/list-filter-menus.ts` (enforced by
  `App.list-filter-parity.*.browser.svelte.ts`) and applied server-side before
  pagination limits. Pulls, Issues, Activity, and Workspaces share one search
  grammar (`internal/db/search_query.go` and `frontend/src/lib/utils/search-query.ts`).
- Condition filters (`Involves me`, `Unassigned`, `Draft`, `Approved`, `Merge
  conflicts`, `Merge queued`, `Has workspace`, `From fork`, `Roborev findings`,
  `Bots`) are three-state (off/required/excluded) via `tri-filter.ts` (pick-one
  sections like CI stay two-state). `Has workspace` is a shared PR and issue
  filter, so Activity applies it to both. `Labels` is a three-state flyout whose
  choices stay anchored to the pre-label list scope. PR list filters (state,
  starred, attributes, labels, `Involves me`, and `Unassigned`) persist
  browser-locally (`pulls.svelte.ts::PULL_FILTERS_STORAGE_KEY`). List search
  queries on Pulls, Issues, Activity, Worklists, Workspaces, and Actions also
  persist browser-locally per surface (`stores/search-filter.ts`) so reloads
  keep both the text and its filtering effect: all surfaces write on input
  (Activity strips any stale `?search=` URL param on first edit and keeps the
  pending draft authoritative across concurrent URL syncs), and debounced list
  views commit pending search text into their store on cleanup/unmount. An
  explicit Activity `?search=` URL param overrides stored search (empty
  `?search=` clears saved storage; non-empty stays session-local to the link).
- Repository pickers share the app's last successful catalog, honor
  server-authoritative `hidden_from_ui`, resolve selections by stable identity
  (never silently falling back to another repo on rename/missing), and preserve
  selections on refresh failures.
- A GitHub team selection replaces the current selection and is offered only once settings and the
  fetched repository catalog have settled and the options hold every distinct repository ID the server
  returned. A shortfall, as after a failed refresh, offers Retry instead
  (`frontend/src/lib/components/RepoTeamPicker.svelte`).
- Manual kanban states are retired; local triage uses worklists.
- Merge confirmations and delete confirmations close on submission; app-owned
  pending merge state (`stores/pull-merges.svelte.ts`) and per-row action locks
  keep other rows usable without blocking lists. Bulk workspace delete never
  forces dirty worktrees.

## Workspace Create, Delete, And ACP Chat

- Server-confirmed workspace creates and deletes publish to identity-scoped
  global stores (claims, tombstones, pending-create, route memory) before any
  component liveness check so remounts or route switches cannot allow duplicate
  creates or stale overlays (`stores/workspace-create-pending.svelte.ts`,
  `stores/workspace-host.svelte.ts`).
- Tombstones suppress only their exact workspace ID (never reused); a racing
  create response cannot overwrite its own tombstone. `deleting`/`deletion_failed`
  remain selectable for recovery/force-delete; only `workspace_deleted`
  tombstones the row. Deleting the active terminal route replaces its history
  entry with `/workspaces`.
- Inline workspace surface claims come only from live selection effects, never
  async responses. Quick actions queue in order per `(workspace, host)`.
- **ACP Chat (`ACPWorkspace.svelte`):** the composer never blocks while a turn
  runs (only when disconnected); busy input steers if supported else queues.
  Enter clears immediately and retries unaccepted prompts oldest-first by ID on
  reconnect (pooled chats retain pending outboxes across disconnect). Comments
  added to chat wrap in `<untrusted-source-text>`. Agent content renders only
  as text, sanitized markdown, or checked image/audio data URLs (http/https/
  mailto links only).

## Persistence, Settings, And Commands

- Persisted controls must define explicit scope (global, per-view, per-item,
  browser-local vs server config) and clamp restored dimensions so temporary
  narrowing never overwrites saved sizes. Switching Forges is ordinary
  cross-origin navigation (never fleet-global host state).
- Settings persist on change (no Save button) via serialized queues from the
  latest authoritative store, reconciling only fields owned by the settling
  generation so concurrent edits do not clobber each other. Bounded numeric
  fields take limits from generated `schema-constraints`. Disabled merge buttons
  show their reason as visible text, not only in a tooltip.
- Application-owned writes (Docs publish, issue create, project clone, Roborev
  or runtime mutations) survive view navigation once accepted; lost responses
  fence retry until fresh authoritative state confirms the outcome (`makeAppRuntime`).
  Confirmed mutations clear forms before follow-up refreshes so refresh failures
  cannot trigger duplicates.
- Controlled native form inputs (`TreeCheckbox.svelte`) prevent native click
  defaults so app state stays single-source-of-truth.

## Keyboard, Focus, And Hosted Panes

- Pull list `j`/`k` load missing rows before moving, including across repository group boundaries.
- **Keyboard precedence:** focused terminals own every key (including modifiers)
  and outrank modals; only `Ctrl/Cmd-Shift-K` (command palette) crosses.
  Otherwise modals/drawers/popovers outrank page shortcuts (kit `MediaViewer`
  pushes a `media-viewer` frame), and focused text inputs own printable keys.
  One Escape press closes one layer: popovers use kit-ui `dismissable`, which
  claims the key so page shortcuts leave it alone. Browser paste stays
  browser-owned inside xterm.
- **List and detail focus (Activity, PRs, Issues):** `j`/`k` step whatever has DOM
  focus: list rows, conversation comments, or diff files; workspace panes keep their
  keys. An open PR diff also keeps them until the list has focus. Arrows step only the
  list and scroll a focused detail. `l`/`h` move focus into the detail and back. The
  focus ring is the cursor, so stepping always moves real focus. Stepping never opens
  a row that leaves Forge. Mark such actions `navigation: true` so Settings can turn
  their keys off (`stores/keyboard/list-detail-navigation.ts`).
- **Merge key:** `m` always opens the merge dialog, even where the merge button enqueues
  directly, because it sits beside `j` and `k`. `Enter` must not confirm over failed CI.
- **Pane ownership (`WorkspaceHost.svelte`, `stores/session-host.svelte.ts`,
  `stores/paneLayout.svelte.ts`):**
  - `WorkspaceHost` holds the single live workspace DOM subtree and reparents
    it into the active slot or parking node; `SessionTerminalPool` owns one
    terminal subtree per session key (never mount a second `TerminalPane` for a
    tmux session).
  - A pane is active strictly while DOM focus is inside it. Parked/hidden
    surfaces gate window listeners and geometry writes on `hostVisible` and
    mark invisible slots `inert`.
  - Derive pane availability at render time (not in an effect) and guard
    reads on removed pane-tree nodes during Svelte flushes. The PR/issue detail
    is one shared component across every host.
  - Resize authority requires painted state plus a valid `fit()` measurement
    (never focus alone) and transfers only on trusted user gestures, arbitrated
    by the daemon (`session.resizeAttachment`). Focus Terminal reveals without
    maximizing.
- **Leaving an edit:** Escape and Cancel close the editor and keep typed text as a
  draft that Edit restores; only Discard drops it. If a draft can't be kept, ask in
  the app's own dialog. While a save disables Cancel, Escape does nothing.
- **Modals:** push modal frames before moving focus inside; pop only that frame
  on close; reclaim focus on unmount only if focus fell to `<body>` or stayed
  inside the unmounted subtree (`reclaimFocus`).

## Activity, Stacks, And Reviews

- **Activity:** parent recency comes from renderable events, visible
  notifications, and lifecycle transitions computed in SQL
  (`prActivitySubjectAtExpr`), never provider `updated_at`. Snapshots are
  latest-successful-request-wins by start time; collapsed cursors come from the
  same snapshot as summaries, and thread/bulk pages discard stale scopes.
  Activity stays live across workspace navigation without full remount reloads.
- **PR stacks:** merging a stack member preserves remaining positions; stack
  trees stay inside active filters/grouping.
- **Threaded comments and drafts:** timelines place each thread at its newest
  visible event (root first, replies newest-first). Inline diff review drafts
  stay local until published; direct detail approve/request-changes never
  publish staged drafts. Open draft editors block publish/discard until saved
  or cancelled (`hasPendingCommentEdits`).
- **Testing:** drive real `fireEvent.click` for controlled checkboxes, test
  keyboard precedence/Escape/nested controls in e2e, and keep local Roborev
  reads scoped to displayed panels (no global polling).
