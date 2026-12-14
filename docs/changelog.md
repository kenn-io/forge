# Changelog

Notable changes across Kenn Forge releases. Full release archives, checksums,
and release notes are published on
[GitHub Releases](https://github.com/kenn-io/forge/releases).

## Unreleased

### Breaking changes and upgrade notes

- **Multi-installation devbox broker config.** Move top-level `broker.toml`
  fields into `[[installations]]` (`account`, `account_id`,
  `account_type = "Organization"` or `"User"`) and remove `[[repositories]]`;
  old top-level keys are now rejected. See
  [Devboxes](devboxes.md#github-app-and-branch-rules).
- **Strict permissions on secret files.** Forge now refuses secret files
  readable or writable by other accounts (or with extra ACLs, >64 KiB,
  world-writable parent folders, or on Linux NFS/FUSE); fix with `chmod 600` or
  `icacls` (daemon startup tightens `auth_token` in place). See
  [Credentials](configuration.md#credentials).
- **Automatic switch to Granite Embedding 30M.** Stock local Nomic setups
  automatically switch to Granite Embedding 30M on next start (except Intel
  Macs), cutting embedding CPU time by ~10x while rebuilding `semantic.db` in
  the background. See [Semantic search](configuration.md#semantic-search).
- **Activity relay config moved to `[[relay]]`.** Existing `[relay]` tables
  migrate automatically in place to `[[relay]]` on startup. See
  [Faster GitHub updates](activity-relay.md).
- **Devbox service accounts restricted from fork pull requests.** Service
  accounts can no longer list pull requests, read or mutate cross-repository
  pull requests via `kenn-forge devbox github`, or open worker workspaces for
  them, and worker bare clones drop `+refs/pull/*/head`. See
  [Service accounts](devboxes.md#service-accounts).

### New features

- **Multiple per-organization activity relays.** Connect one Forge instance to
  multiple owner-scoped GitHub activity relays via `[[relay]]` entries,
  starting and stopping automatically as tracked repositories change. See
  [Faster GitHub updates](activity-relay.md).
- **Multi-installation devbox credential broker.** Serve repositories across
  multiple GitHub organizations and personal user accounts from one broker with
  per-installation token isolation. See
  [Devboxes](devboxes.md#github-app-and-branch-rules).
- **Search by meaning toggle in Settings.** Turn local semantic search on,
  repair a missing model, or turn it off (`search_by_meaning_off = true`) from
  **Settings → Search by meaning**, with a **Set up** shortcut in the command
  palette's **Meaning** tab. See [Settings](settings.md).
- **Android QR code setup and work-profile link handoff.** Scan the QR code in
  **Settings → Mobile app** to prefill the Android app's connection form
  (requires an Android app build from this release or later), and hand off
  `kenn://` links from Android work-profile apps to Forge in your personal
  profile when installed in both profiles with **Connected work & personal
  apps** allowed by the work-profile admin and enabled. See
  [Settings](settings.md).
- **Expanded `kenn-forge gh` shim.** The shim now answers `gh issue view`
  (11 fields) alongside 23 pull request fields matching `gh` JSON output,
  delegating to `gh` when any field is missing. See
  [GitHub CLI shim](gh-shim.md).
- **Push from pull request workspaces with Forge's token.** Agents running
  `git push` over HTTP(S) in same-repository pull request workspaces fall back
  to Forge's token when Git credential helpers supply none (Git 2.46+). See
  [Work in local sessions](workflows/workspaces.md#create-the-right-workspace).
- **Workspace origin and worklist repository filters.** Filter workspaces by
  issue/Kata vs. pull request origin in the **Filter** menu, and filter desktop
  **Worklists** with the header repository selector. See
  [Workspaces](workflows/workspaces.md#use-the-workspace-view) and
  [Worklists](workflows/worklists.md#work-the-list).
- **Interactive daemon upgrade and one-step agent setup.**
  `kenn-forge daemon start` now offers to replace a running older daemon in a
  terminal, and `kenn-forge agent setup` starts Forge automatically when stopped
  and MCP is enabled. See [Manage the daemon](commands.md#manage-the-daemon) and
  [Connect agents and MCP](commands.md#connect-agents-and-mcp).

### Improvements

- **Much faster large Activity feeds.** Opening large Activity feeds dropped
  from ~45 s to ~1.1 s for 30 days (5.5 s to 0.86 s for 7 days) via virtualized
  threaded rows, lazy filter-author loading, and parallel queries.

### Bug fixes

- **Prevent silent loss of unpushed workspace commits.** Deleting or
  bulk-deleting local workspaces now counts local-only commits and asks a second
  confirmation (**Delete N commits?**), and merging a pull request leaves
  **Delete workspace after merge** unticked when the linked workspace holds
  commits not in the pull request. See
  [Delete or recover a workspace](workflows/workspaces.md#delete-or-recover-a-workspace).
- **Daemon startup under `trust_reverse_proxy = true`.** `daemon start` and
  `daemon restart` now send `X-Forwarded-Host` on `/healthz` readiness probes
  instead of timing out after 90 seconds.
- **Keep unsent pull request edits and review drafts.** Unsent pull request
  title/body edits and review messages now survive switching pull requests and
  reloads, and **Request changes** drafts on worklists are no longer discarded
  on background reloads.
- **Repair credentials in Settings when another token is broken.** Saving an
  account in **Settings → Accounts** now succeeds even when another configured
  token file is empty or broken.
- **Local workspace Diff for committed, unpushed branches.** When nothing is
  uncommitted, **Diff** now opens on **Branch** comparing against the branch
  start instead of showing 0 files or failing with
  `workspace pushed branch not available`.
- **Android app auto-connect on launch.** Cold starts now open your saved Forge
  connection (or launch `kenn://` link) immediately instead of showing the
  connection form every time.
- **Automatic local Kata discovery and local-project matching.** Forge now
  discovers a local Kata daemon (`local`) even when Kata's `config.toml` is
  absent or lists no daemons, and matches registered local projects via
  `.kata.toml` when creating workspaces from Kata issues.

---

## [v0.11.0](https://github.com/kenn-io/forge/releases/tag/v0.11.0) (2026-12-08)

### Breaking changes and upgrade notes

- **T3 Code thread adoption moved from hooks to T3 Code's thread inventory.**
  Forge no longer creates a workspace or mirrored chat from hooks sent by a T3
  Code thread. Instead, every 30 seconds it reads T3 Code's own thread snapshot
  on the same host and attaches active, non-snoozed threads in linked worktrees
  as full T3 Code sessions. Any T3 Code chat that v0.10.0 mirrored from hooks
  becomes an ordinary mirrored chat and no longer sends prompts to its thread;
  delete the old mirrored chat if the workspace also gains T3 Code's own chat.
  Deleting the workspace of a T3 Code thread now stops and settles the thread
  in T3 Code, matching threads launched from Forge.
- **Notification polling configuration.** Under `[notifications]`,
  `polling_disabled` and `sync_interval` replace the older `enabled` key, which
  is now ignored. Use **Settings → Activity → Notifications** to switch between
  **On**, **Slower**, and **Off**.

### New features

- **T3 Code agent with embedded chat.** Launch a built-in **T3 Code** agent
  (`protocol = "t3code"`) inside a workspace's existing worktree and work in
  T3 Code's own chat directly inside the workspace tab while T3 Code is running
  on the same host. Quick action rows on a local T3 Code thread also include a
  pencil button to drop the prompt into T3 Code's message box as an editable
  draft instead of sending it immediately. Forge discovers the `t3` launcher in
  `~/.t3` (`$T3CODE_HOME`) as well as on `PATH`, and when deleting a
  Forge-managed worktree, moves settled threads to T3 Code's worktrees path so
  unsettling a thread later lets T3 Code recreate the checkout. See
  [T3 Code](configuration.md#t3-code) and
  [Continue an agent you started elsewhere](workflows/workspaces.md#continue-an-agent-you-started-elsewhere).
- **Rex terminal multiplexer.** Run new workspaces in
  [Rex](https://www.superlogical.com/rex/docs) 1.0.1 or later instead of tmux
  by choosing **Settings → Workspaces → Terminal multiplexer → Rex** or running
  `kenn-forge terminal use rex` (inspect readiness with
  `kenn-forge terminal status --json`). Each workspace keeps the multiplexer it
  was created with. When the Rex server stops, open tabs show an unreachable
  notice instead of a stale terminal; when Rex restarts, Forge detects the
  restart, closes restored shells, and resumes saved agent conversations right
  away while keeping open panes in place. See
  [Rex workspaces](configuration.md#rex-workspaces).
- **Start and create workspaces from local repositories.** First-run setup now
  starts with local Git repositories on your computer so you can open
  **Workspaces** without connecting a code host first. Local repositories added
  during setup appear in **New workspace** and branch from their current `HEAD`.
  First-run setup also shows when `gh` or `glab` is missing or not signed in,
  offers a copyable coding-agent setup prompt while no code host is ready, and
  adds inline copy buttons to setup commands. See
  [Quick start](quickstart.md#complete-first-run-setup).
- **Connect provider accounts and restart Forge from Settings.** Connect
  GitHub, GitLab, Forgejo, and Gitea accounts with a token in first-run setup
  or **Settings → Accounts** (with **Connect** actions on credential errors
  during repository import, and hub links on fleet spokes). Forge validates
  tokens before saving them to private token files in its data directory.
  Settings now also puts **General** (**Appearance** and **Visible modes**)
  first, adds controls for sync interval, default-branch history retention,
  notification polling (**On**, **Slower**, **Off**), issue branch names, idle
  session stop, and outside-agent adoption, and adds a **Restart now** button
  for settings that need a restart (Sync, Notifications, MCP companion, and
  Fleet federation). See [Change settings in the app](settings.md).
- **Filter lists by GitHub `@org/team`, `@org`, and `@user` mentions.** Type
  `@org/team`, `@org`, or `@user` in the Activity, PRs, Issues, Workspaces, or
  Worklists search box to filter by author, or prefix with `!` or `NOT` to
  exclude matching authors. Quote literal `@` text such as `"@types/node"`.
  GitHub team and organization membership is cached for 15 minutes using your
  organization user credential. See
  [Follow activity across repositories](workflows/activity.md#choose-the-right-view).
- **Start a repository preset from a GitHub team.** Choose **Select from GitHub
  team…** in the repository selector to snapshot a team's configured
  repositories into a preset. See
  [Refresh one repository](workflows/activity.md#refresh-one-repository).
- **React to GitHub comments with emoji.** Select **Add reaction** in the
  action row of a GitHub pull request or issue comment to add a GitHub emoji
  reaction without leaving Forge.
- **Filter worklists by assignment and issues by workspace.** The Worklists
  **Filters** menu adds **Unassigned** under **Items** (cycling through off,
  unassigned only, and assigned only for both pull requests and issues). The
  **Issues** list adds **Has workspace**, and **Activity** now applies **Has
  workspace** to issues as well as pull requests. Turning off **Commits** in
  Activity now hides pull request commits alongside default-branch commits.
- **Waiting agent state for background work.** Claude and Codex hook sessions
  and ACP chats that finish a turn while background commands or scheduled
  wakeups are still running now show as **Waiting** instead of **Done**, sort
  right after **Working**, and are skipped by idle runtime stop.
- **Antigravity ACP steering, plans, and subagent markers.** Follow-up messages
  sent while an Antigravity (`agy` 1.5.0+) chat is running now steer the active
  turn instead of queueing, checklists render as chat plans, and native
  subagent and swarm launches display subagent markers.
- **Reuse quick action labels across agents.** Configure multiple quick actions
  with the same label when each targets a different agent. Quick action menus
  show the agent name beside each label and sort matching labels by agent name.
- **Shared embedding server support.** When a shared embedding choice names an
  embedding server and lists `kenn-forge`, Forge embeds through that server
  automatically when it has no local `[embeddings]` configuration and rebuilds
  its index if the model changes. `kenn-forge embeddings local` warns before
  replacing a shared server. See
  [Semantic search](configuration.md#semantic-search).

### Improvements

- **Paged open pull requests and search beyond loaded rows.** The **Open** pull
  request list now loads in pages of 200 with scroll-to-load. Command palette
  **Title** mode searches pull request titles beyond the loaded page under the
  active list filters, and `j` / `k` navigation loads missing rows across
  direct links, search results, and repository-group boundaries.
- **Faster repository source browser.** The source browser reuses each
  repository's managed bare clone instead of maintaining a separate clone,
  skips `refs/pull/*` and unchanged advertised refs, loads commit-pinned files
  in parallel with refs, virtualizes the file tree so last-changed commits load
  only for visible rows, and cleans up old source-browser clones on startup.
- **Persistent deferred merges and clearer auto-merge notices.** Forge's
  deferred **Merge after CI** queue now persists in SQLite across daemon
  restarts. Provider auto-merge notices and status tooltips name who enabled
  auto-merge and explain remaining blockers (merge conflicts, repository rules,
  failing CI) once CI finishes. Merge-queue branches in repositories that
  disallow GitHub auto-merge now fall back to Forge's deferred-merge worker.
- **Higher-contrast quiet theme and host-theme support.** Refined light and
  dark quiet-theme palettes improve surface contrast and pane separation, and
  embedded Forge instances now follow their host page's theme.
- **Inline local Markdown media in ACP chats.** Local images, videos, and audio
  referenced in assistant Markdown render inline in chat messages while leaving
  copied Markdown paths unchanged.
- **Resilient historical archives.** Archiving continues from saved progress
  after a repository is renamed or moved, and `kenn-forge archive pause`
  followed by `kenn-forge archive start` now retries repository-level and
  authentication blocks.
- **Resilient background sync and rate-limit handling.** Background sync,
  archive, and relay reads now time out after two minutes without response data
  so a silent GitHub or GitLab host cannot stall other repositories. GitHub
  GraphQL, GitLab, and Forgejo/Gitea honor `Retry-After` without stalling
  healthy hosts, affordable issues refresh behind unaffordable pull requests,
  GitHub notification scans resume across budget windows using GitHub's `Date`
  watermark, failed issue timelines reload on a later pass, and unchanged
  oversized pull requests keep their detail fetch timestamp.
- **Resilient database upgrades and managed clones.** Interrupted database
  migrations finish on the next start instead of blocking startup, and managed
  Git clones recover automatically from abandoned fetch lock files when no
  older Git process is active in that repository.

### Bug fixes

- Devbox credential brokers now refuse contributor fork credentials and
  credential erase requests for service accounts, while developer accounts keep
  their Git fork access.
- Forge suppresses its agent hooks inside Roborev review agents and skips
  Roborev-tagged transcripts during external-session adoption so automated
  reviews do not create workspaces.
- Agents working inside a workspace subfolder stay visible in the workspace
  list, and `/clear` ends the prior conversation and records the new one.
- `kenn-forge mcp serve` now forwards MCP `2026-07-28` request headers so
  clients negotiate `2026-07-28` without falling back to `2025-11-25`, the ACP
  MCP proxy enables full-duplex HTTP/1.1 to avoid truncated SSE replies under
  load, and newly restored ACP chat owners no longer park mid-attach.
- GitLab comment, reply, issue, and inline review publish requests are no
  longer retried automatically on 5xx responses, preventing duplicate posts and
  reporting uncertain outcomes clearly.
- Activity API and MCP `since` timestamps with non-UTC offsets now normalize to
  UTC so callers in any time zone receive the same activity.
- Fleet spokes now tolerate hours of clock skew against the hub without
  dropping out, and brief hub restarts no longer flash the hub-offline banner.
- Background pull request refreshes no longer close the **Request changes**
  review form or discard its draft, and posting a comment on a newly opened
  pull request reconciles synced discussion cleanly.
- Opening a link to an untracked repository now names the missing repository,
  the quota popover keeps rows in a stable order, and narrow screens keep the
  repository import dialog footer visible and threaded Activity rails readable.

---

## [v0.10.0](https://github.com/kenn-io/forge/releases/tag/v0.10.0) (2026-12-01)

### New features

- **Stdio MCP relay.** Connect stdio MCP clients to the running Forge daemon
  with `kenn-forge mcp serve`, without exporting `KENN_FORGE_API_TOKEN` or
  copying bearer tokens into client config. The relay never starts a daemon,
  finds the active MCP URL and token on its own after daemon restarts or token
  rotation, and accepts `--config` and `--timeout`. See
  [Kenn Forge MCP](kenn-forge-mcp.md).
- **Adopt external agents.** Have Forge follow an agent you started in your own
  terminal once its worktree holds an open pull request's head by setting
  `adopt_external_agents = true` under `[workspaces]`. Forge creates a
  workspace on that worktree whose chat follows the Claude or Codex
  conversation, and after the agent exits the next prompt starts a Forge-run
  agent that loads the same session. The setting is off by default, and
  deleting the workspace keeps the worktree and branch. See
  [Continue an agent you started elsewhere](workflows/workspaces.md#continue-an-agent-you-started-elsewhere).
- **Prompt adopted T3 Code threads.** Prompt an adopted Claude agent that runs
  in a T3 Code thread from its Forge chat. Forge sends each prompt to the
  thread with `t3 thread send`, so T3 Code and the Forge chat both show the
  whole conversation. `t3` must be on the daemon's `PATH`, and stopping a turn
  stays in T3 Code.
- **Agent hook status and dry-run previews.** Check whether each agent has
  Forge's hooks registered with `kenn-forge agent-hook status`, and preview
  changes with `kenn-forge agent-hook install --dry-run` or
  `kenn-forge agent-hook uninstall --dry-run`. `status` exits with `1` when an
  agent's config cannot be read.
- **Inline merge queue panel.** Click a `#3 in queue` or `Removed from queue`
  pill on a pull request to open the merge queue list below the detail chips.
  Clicking another pull request in the list keeps the panel open, and the
  header links to the **Queues** page and the provider's queue page.
- **Pull request and issue link previews.** Hover or focus a link to a tracked
  pull request or issue in a description, comment, timeline, or chat to see a
  preview card with its title, summary, state, review decision, CI checks,
  labels, and author across GitHub, GitLab, Forgejo, Gitea, and Bitbucket.
- **Repository security vulnerability tracking.** Track repository
  vulnerabilities from **Repos** with an **Open vulnerabilities** counter,
  **Security** filters for **Has vulnerabilities**, **Has CVE**, **Severity**,
  and **Fix available**, and **Security severity** sorting. Each repository's
  alert list shows severities, CVE and GHSA identifiers, affected packages,
  patched versions, and provider links. Forge syncs GitHub Dependabot alerts.
  See [Triage security vulnerabilities](workflows/repositories.md#triage-security-vulnerabilities).
- **Authenticated Roborev daemons.** Open **Reviews** against a Roborev daemon
  protected by its shared key by setting `KENN_FORGE_ROBOREV_AUTH_KEY` and an
  explicit endpoint in Forge's service environment, then restarting Forge. The
  key stays out of saved configuration and workspace sessions. See
  [Roborev configuration](configuration.md#roborev).
- **Spoke-to-spoke fleet sign-in.** Pick another spoke in a spoke's Forge
  selector to land on it already signed in. The spoke obtains a login ticket
  through its hub and falls back to the plain link when the hub cannot help,
  such as an older hub.
- **Phone quick actions.** Send configured quick-action prompts from the phone
  **Chat options** or **Terminal options** sheet to the open ACP chat or
  running agent, or start a new session with a quick action.
- **Phone worklist filters.** Filter phone worklists with the same **Filters**
  as the desktop rail, including Labels, Involves me, Review, CI, and
  Conflicts, from a funnel button beside the phone search.
- **Supervised chat turn steering.** Supervised chat clients such as Slack can
  send a correction to a turn they already started. If that turn ends first,
  Forge reports the miss.
- **Archive report JSON shorthand.** Use `kenn-forge archive report --json` as
  a shorthand for `--format json`. Conflicting `--json` and `--format` values
  exit `1` before any request is sent.

### Improvements

- PR list filters for state, Starred, labels, and PR condition and CI filters
  now survive page reloads and new tabs in the same browser. Free-text search
  stays session-only.
- On Windows with many synced repositories, `status` and `stop` no longer walk
  each repository when runtime files are valid. In a replay over 118,005 files,
  a stopped `stop` dropped from 29 to 31 seconds to 0.05 to 0.06 seconds.
- Activity over 30 days loads its first page sooner on large stores. On a store
  with about 200,000 items, median headless desktop page settle fell from
  2,561 ms to 1,682 ms.
- Archive snapshot exports no longer stall pull request and repository reads
  for one to two seconds when a client requests several snapshots at once.
  Forge now runs snapshots one at a time, and each counts archive coverage only
  for the repositories it returns.
- Open pull request lists show a new open pull request while other repositories
  are still syncing, and open pull request detail views refresh as soon as
  background detail sync finishes (removing up to 3 seconds of extra wait).
- Scrollable panes, sidebars, dialogs, popovers, tables, and chat logs now use
  overlay scrollbars, so their layout width no longer shifts when a scrollbar
  appears or disappears.
- The state badge on open and queued pull requests is now a plain label without
  a Draft menu. Use the **Convert to draft** button below it.
- ACP chat permission prompts and live replies stay responsive while the chat
  saves to a slow disk or compacts a large journal.

### Bug fixes

- When the default machine is a fleet member or a devbox, quick actions and
  **Create Workspace** on a pull request or issue now open the workspace in the
  pane beside the item instead of sending you to the **Workspaces** tab. The
  item finds that workspace again from any machine, tab, or reload. Phone views
  still navigate.
- Quick actions now deliver their opening prompt to Antigravity CLI (`agy`)
  instead of losing it to startup or trust prompts. Launching `agy` in a new
  worktree of an already-trusted repository no longer repeats the folder-trust
  prompt.
- The Android app opens Forge again instead of showing a blank screen after
  Connect, as it did since v0.9.0.
- A Workspace Chat tab no longer stays open and shows the chat as idle after
  its agent exits during a runtime read.
- Person steers on a running turn are no longer lost when Forge upgrades the
  session's owner; they return to the front of the queue.
- Stopping an ACP chat during an active turn no longer risks recreating saved
  chat files after they are removed.
- When a spoke cannot record a hub repository in its own database, such as when
  its filesystem is read-only, workspace creates and pull diffs now report the
  database error instead of "hub returned an invalid repository descriptor".
- Repository sync progress no longer goes backwards, such as showing `1/2`
  after `refreshing details`.
- Objective-C `.m` files now get syntax colors in pull request diffs and the
  repository source browser (choosing Objective-C, Wolfram, or MATLAB from file
  content, falling back to Objective-C).
- A repository now shows the same chip color in **Activity** and **PRs**.
- One long author name no longer widens the Author column in the PR sidebar
  table; the column caps at 96px to leave room for titles.
- In the mobile workspace terminal, opening the session switcher or another
  dropdown while a terminal attaches no longer closes the menu.
- Opening a pull request or issue directly by URL no longer reloads the detail
  and leaves **Refresh detail** disabled while repositories finish loading.
- The pull request actions menu stays open when the same pull request's detail
  refreshes.

### Dependency updates

- Updated `go.kenn.io/kit` to v0.61.0, `go.kenn.io/kata` and
  `@kenn-io/kata-ui` to v0.24.0, `go.kenn.io/kwt` to v0.10.0, and
  `@kenn-io/kit-ui` to `3dc6da2`.

---

## [v0.9.0](https://github.com/kenn-io/forge/releases/tag/v0.9.0) (2026-11-24)

### Highlights

- **MIT License.** Forge moved from Elastic License 2.0 to the MIT License.
- **Opt-in usage reporting.** Telemetry is off by default until you opt in or
  set `TELEMETRY_ENABLED=1`.
- **Resume earlier ACP sessions.** Pick earlier sessions for a workspace's
  worktree from the history button on each ACP agent card in the launcher,
  including CLI-started sessions and closed chats.
- **One-command agent setup.** `kenn-forge agent setup` connects Claude Code
  and Codex to Forge hooks and the running daemon's MCP server (`--check` and
  `--print` supported).
- **Roborev chip and findings filter.** View combined local and `roborev-ci`
  review history from the **Roborev** chip beside CI, and filter PRs, Activity,
  worklists, and MCP by `roborev-ci` head-commit findings.
- **PR Table layout and bundled fonts.** Switch the desktop PR sidebar to Table
  layout with configurable columns under **Settings → Appearance**, and render
  Powerline and Nerd Font prompts out of the box with bundled Inter and
  MesloLGS NF fonts.
- **Untracked repositories, chat prompt history, and phone filters.** View and
  add untracked repositories you opened through Forge, press `ArrowUp` /
  `ArrowDown` in empty chat composers to recall sent prompts, search worklists
  on phones, and use matching filter controls across desktop and phone views.
- **Tailscale app capabilities and Kata MCP workspaces.** Admit tagged
  Tailscale devices with `[api.tailscale_serve].app_capability`, spawn Kata
  task workspaces through `kenn_forge_spawn_workspace_with_agent`, and let
  devbox agents close, reopen, and mark ready App-authored pull requests.
- **Scroll-to-load pagination and archive concurrency.** Load older rows on
  scroll across PRs, Issues, Activity, and Actions, and run historical
  archiving alongside live sync.

---

## [v0.8.0](https://github.com/kenn-io/forge/releases/tag/v0.8.0) (2026-11-14)

### Highlights

- **PR condition filters in Activity and From fork.** Filter Activity by draft,
  approval, merge conflicts, CI, workspace presence, and **From fork**, with
  matching filter names and include/exclude controls across Activity and PRs
  (including phones).
- **Threaded Activity pagination.** Load older items in threaded Activity with
  **Load older items** while keeping loaded pages across background refreshes.
- **Recently closed PRs in archive snapshots.** Include pull requests closed or
  merged within the past 30 days via `pull_request_scope=recently_closed`.
- **Chat tool highlighting and tmux drag-to-copy.** Syntax-highlight shell
  commands in expanded chat tool groups and fix drag-to-copy clipboard delivery
  in tmux terminals.

---

## [v0.7.0](https://github.com/kenn-io/forge/releases/tag/v0.7.0) (2026-11-12)

### Breaking change

- `kenn-forge pulls` and `kenn-forge issues` now print compact summaries up to
  50 rows at a time. Scripts that need full records must pass `--full`, or
  `--full --limit 0` for every match.

### Highlights

- **Semantic search by meaning.** Switch `Cmd/Ctrl+K` from **Title** to
  **Meaning**, with local embeddings setup via `kenn-forge embeddings local`.
- **Expanded filtering and Merge up to.** Filter issues, merge queues,
  worklists, and Activity by labels and tri-state conditions, filter by
  **Merge queued**, add PR/issue comments directly to an open chat, and pick
  how far up a stack to merge.
- **Cross-fleet workspace creation and `kenn-forge github-app`.** Create
  workspaces on any connected fleet machine from any UI, declare fleet
  membership in `config.toml`, and manage GitHub Apps with
  `kenn-forge github-app`.

---

## [v0.6.0](https://github.com/kenn-io/forge/releases/tag/v0.6.0) (2026-11-07)

### Highlights

- **Queues tab and full GitHub merge queue support.** Track every merge queue
  in one **Queues** tab, enqueue or remove pull requests, surface failed queue
  checks, enable GitHub auto-merge via **Merge after CI**, and merge or enqueue
  entire GitHub native stacks (`gh stack`) from their top pull request.
- **PR review workflow upgrades.** Double-click **Approve** for a comment-free
  approval, **Convert to draft**, update out-of-date branches, approve waiting
  fork Actions runs in bulk, drag failed CI checks into an agent chat, filter
  by tri-state labels, and inspect PR size sparklines.
- **Worklists on phones and shared ACP pools.** Open `/m/worklists` on phones,
  apply quick filters and bulk actions across lists (`Cmd/Ctrl+A`), configure
  ACP options on quick actions, display local media in chats with
  `kenn_forge_show_media`, park idle ACP agents after 30 minutes, and pool
  warm agent processes.
- **Fleet tunnels and devbox fork pushes.** Reach NAT-bound fleet spokes over
  spoke-initiated tunnels, push to contributor fork PR branches from devboxes,
  and inspect OpenTelemetry traces with `OTEL_*`.
- **Major SQLite and quota optimizations.** Faster Activity, Starred, Repos,
  Notifications, `gh` shim, and diff reads on large stores, plus free
  conditional revalidation for unchanged GitHub lists and checks. Removed
  manual kanban states.

---

## [v0.5.1](https://github.com/kenn-io/forge/releases/tag/v0.5.1) (2026-10-23)

- Expand inline Markdown videos into a larger viewer with saved playback speed.
- Include original GitHub commit authors in Activity views, API, and MCP.
- Pause per-repository sync cleanly when the local sync budget is reached.

## [v0.5.0](https://github.com/kenn-io/forge/releases/tag/v0.5.0) (2026-10-23)

- **Worklists.** Agent-ranked lists of pull requests and issues with sections,
  scores, notes, caveats, change tracking, handled marks, and shareable links.
- **Multi-select bulk actions and bulk merge.** Shift- or Cmd/Ctrl-click rows
  in PRs, Issues, and Workspaces for bulk labels, assignees, stars, quick
  actions, and merging.
- **GitHub merge queues and default-on local MCP.** Follow merge queues in
  Forge and serve `/mcp` on Forge's local port by default.
- Built with Go 1.27.3+ and patched CA certificates (eMudhra CA compromise).

## [v0.3.0](https://github.com/kenn-io/forge/releases/tag/v0.3.0) (2026-09-19)

- Added shared GitHub activity relays (`kenn-forge-relay`), one-click quick
  actions, built-in daemon MCP server, hub-and-spoke federated fleets over
  HTTPS, dedicated phone workflows (`/m`), manual GitHub Actions runs, and
  dedicated tmux servers (`tmux -L kenn-forge`).

## [v0.2.0](https://github.com/kenn-io/forge/releases/tag/v0.2.0) (2026-08-11)

- Explicit daemon lifecycle (`daemon start|status|restart|stop`), stacked PR
  merge support, workspace cleanup after merge, Effect-based frontend runtime,
  and responsive Safari/iOS workflow screenshots.

## [v0.1.0](https://github.com/kenn-io/forge/releases/tag/v0.1.0) (2026-08-04)

- Initial public release of Kenn Forge: local-first SQLite sync across GitHub,
  GitLab, Forgejo, and Gitea, unified Activity/PRs/Issues console, Git
  worktree workspaces with durable tmux sessions, repository source browser,
  Kata task links, and local Markdown Docs mode.
