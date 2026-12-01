# Changelog

Notable changes across Kenn Forge releases. Full release archives, checksums,
and release notes are published on
[GitHub Releases](https://github.com/kenn-io/forge/releases).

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
