# Changelog

Notable changes across Kenn Forge releases. Full release archives, checksums,
and release notes are published on
[GitHub Releases](https://github.com/kenn-io/forge/releases).

## Unreleased

### Breaking changes and upgrade notes

- **The container image is distroless.** It is built on distroless Debian 13
  and no longer includes `apt`, `curl`, `tar`, or Perl. The user (uid 1000),
  paths, ports, and volumes are unchanged. Before you upgrade, replace a custom
  health check that runs `curl` with `kenn-forge healthcheck --host IP --port PORT`,
  and change derived images that run `apt-get` to copy files from a Debian 13
  image. Agent CLIs already in `/home/forge/.local/bin` keep working unless they
  need a program the image no longer has. See
  [Add agent CLIs to the container](configuration.md#add-agent-clis-to-the-container).
- **A relative or `~` `data_dir` in `config.toml` can point to a new folder.** A
  relative path now starts at the config file's real folder, after following any
  links, and `~` is your home folder. Both used to start at the folder Forge was
  started in. Before you upgrade, set `data_dir` to the full path of your current
  data folder. Don't move the folder: workspaces store full paths and can break.
- **Stock Nomic setups on Ollama's default address move to the built-in model.**
  On the next start, an unchanged `nomic-embed-text` configuration at
  `127.0.0.1:11434` or `localhost:11434` switches to Granite 30M and rebuilds its
  index, except on Intel Macs. See
  [Semantic search](configuration.md#semantic-search) to keep Nomic.

### New features

- **Follow Tangled repositories.** Add a public `tangled.org` repository to read
  its pull requests, issues, comments, and diffs in Forge, and to create
  workspaces from its pull requests. No token is needed. With Tangled's CLI
  installed and logged in, you can also comment, edit, close, and reopen.
  Merging and private repositories are not supported yet. See
  [Tangled](configuration.md#tangled).
- **Turn search by meaning on and off without a restart.** **Turn on** and
  **Turn off** in Settings take effect right away, so the page, workspaces,
  syncs, and agent connections carry on. **Turn on** downloads the model if
  needed. `kenn-forge embeddings local` applies its settings the same way, even
  when you switch servers, and no longer asks before setting up a local model,
  so agents can run it without a terminal. See
  [Set up local embeddings](commands.md#set-up-local-embeddings).
- **Pinned query filters across list views.** Save reusable search queries
  (`[[pinned_filters]]` in `config.toml`, synced from hub to spokes) as
  clickable chips below the search box in Pulls, Issues, Activity, Workspaces,
  Worklists, Focus, and phone views; single non-negated tokens cycle off,
  required, and excluded, while negated or multi-term queries toggle off and
  required. Active chip states and typed list search queries persist per view
  in the browser. See
  [Follow activity](workflows/activity.md#choose-the-right-view) and
  [Pinned query filters](configuration.md#pinned-query-filters).
- **Add an untracked repository from its pull request or issue page.** Opening
  a pull request or issue in an untracked repository offers **Add** in place,
  and clicking an untracked reference in a comment offers **Add and open**,
  starting sync and opening the item under its current repository name.
- **Add per-organization GitHub tokens in Settings.** Under **Settings →
  Accounts** (or directly from status bar and team picker prompts), save or
  replace a token for a single `github.com` organization without editing
  `config.toml` by hand; changes apply after a restart, while GitHub Enterprise
  still uses `[[github_owner_tokens]]` in TOML. See
  [GitHub credentials by owner](configuration.md#github-credentials-by-owner).
- **Give an agent read-only MCP access.** A second token, `mcp_read_token` in the
  data directory, lets an MCP client read pull requests, issues, and activity
  without the tools that launch agents, message them, or edit worklists. See
  [Give an agent read-only access](kenn-forge-mcp.md#give-an-agent-read-only-access).
- **Systemd credentials for GitHub App keys and fleet enrollment secrets.** Use
  `private_key_credential` in `[[github_apps]]` and
  `enrollment_secret_credential` in `[fleet.hub]` and
  `[[fleet.declared_spokes]]` with systemd `LoadCredential=` in sandboxed user
  services (mutually exclusive with the corresponding file-path key; replacing
  a credential requires restarting the systemd service rather than **Restart
  now** in Settings). See [Credentials](configuration.md#credentials).
- **Point Forge at a named embedding server from the CLI.** Run
  `kenn-forge embeddings local --embedding-server URL --embedding-model MODEL --embedding-dimensions N`
  (all three flags are required together) to switch to a custom embedding
  server and re-enable search by meaning if it was turned off. When configured
  through `--embedding-server` or a shared embedding server choice, Forge also
  supplies known models' query and document prefixes automatically. See
  [Set up local embeddings](commands.md#set-up-local-embeddings).
- **Add pull request and issue comments to an open T3 Code chat.** Selecting
  **Add to chat** on a comment targets the last focused open chat (ACP or T3
  Code); when a T3 Code chat is focused (requires T3 Code v0.1.16 or later), it
  inserts a T3 Code comment chip (up to 16,000 characters) into the draft
  without sending it. See
  [Work in local sessions](workflows/workspaces.md#use-the-workspace-view).
- **Inspect overdue sync items from the status bar.** Click the overdue count
  in the status bar to see which pull requests and issues are overdue for
  refresh, their last check, and why they are waiting (such as sync budget or
  rate-limit reset times). See
  [Repositories do not sync](troubleshooting.md#repositories-do-not-sync).
- **Richer workspace and triage metadata in the CLI and MCP companion.** Added
  `kenn-forge workspaces targets ID` and
  `kenn-forge workspaces agent-sessions ID`, and compact `kenn-forge pulls`
  and `kenn-forge issues` summaries now include linked workspace ID, status,
  and reported `agent_state`. Over MCP, triage tools surface linked workspace
  `agent_state` (including in `kenn_forge_search_items`),
  `kenn_forge_get_item_context` returns `platform_external_id` and accepts
  `include_review_evidence` for cached pull request review threads,
  `kenn_forge_get_item_diff` returns `diff_head_sha`, `diff_base_sha`,
  `merge_base_sha`, and `diff_file.sha256`, and
  `kenn_forge_list_workspace_targets` accepts `item` outside ACP sessions to
  find local workspaces linked to a pull request or issue. See
  [Commands](commands.md#query-and-sync-data) and
  [Kenn Forge MCP](kenn-forge-mcp.md#review-workflow).

### Bug fixes

- **Search by keyword when search by meaning is off or can't start.** Meaning
  searches in the palette and semantic searches by agents return keyword results
  and say why. On Intel Macs, they say that Ollama must be running with
  `nomic-embed-text`. See
  [Semantic search](configuration.md#semantic-search).
- **GitLab merge request CI status now uses the merge request's own head
  pipeline.** A passing tag pipeline on the same commit no longer masks a
  failing merge request pipeline or lets **Merge after CI** merge on a wrong
  status; `canceling` and `waiting_for_callback` now count as pending instead
  of passing, and merge trains that squash, rebase, or fast-forward show no CI
  while running.
- **Connecting accounts and reading home-directory token files now work in
  sandboxed systemd user services.** Fixes the account-connection and token
  read failures introduced by stricter secret-file checks; data directories
  outside the home directory remain refused. See
  [Credentials](configuration.md#credentials).
- **Non-GitHub repository owner and namespace matching is now
  case-insensitive.** Entering a GitLab group, subgroup, or username, or a
  Forgejo or Gitea owner, with different letter casing no longer returns zero
  repositories in previews or `config.toml` wildcards, and GitLab subgroup
  previews stay scoped to the requested subgroup.
- **T3 Code on Windows discovers installed launchers without shell `PATH` and
  connects embedded chats over the desktop WebSocket bridge.** Fixes T3 Code
  failing to launch or load embedded chats on Windows when Forge starts outside
  a shell or inside a desktop host. See
  [Continue an agent you started elsewhere](workflows/workspaces.md#continue-an-agent-you-started-elsewhere).
- **Managed bare clones compact automatically and close reachability file
  descriptors.** Prevents long-running daemons from accumulating uncompacted
  packfiles, multi-gigabyte clone growth, and leaked file descriptors.

## [v0.12.0](https://github.com/kenn-io/forge/releases/tag/v0.12.0) (2026-12-14)

### Breaking changes and upgrade notes

- **Devbox broker config moved to `[[installations]]`.** Move top-level
  `broker.toml` fields into `[[installations]]` and remove `[[repositories]]`;
  the old top-level keys are now rejected. See
  [Devboxes](devboxes.md#github-app-and-branch-rules).
- **Stricter secret-file permissions.** Forge refuses secret files that other
  accounts can read or write. Fix them with `chmod 600` or `icacls`. See
  [Credentials](configuration.md#credentials).
- **Granite Embedding 30M replaces Nomic.** Stock local setups switch on the
  next start, except on Intel Macs, and rebuild the search-by-meaning index in
  the background. See [Semantic search](configuration.md#semantic-search).
- **Activity relay config is now `[[relay]]`.** Existing `[relay]` tables are
  migrated on startup. See [Faster GitHub updates](activity-relay.md).
- **Devbox service accounts can no longer work on fork pull requests.** See
  [Service accounts](devboxes.md#service-accounts).

### New features

- **Multiple activity relays,** one per organization. See
  [Faster GitHub updates](activity-relay.md).
- **One devbox broker for several GitHub organizations and user accounts.** See
  [Devboxes](devboxes.md#github-app-and-branch-rules).
- **Turn search by meaning on or off in Settings.** See [Settings](settings.md).
- **Set up the Android app by scanning a QR code** in **Settings → Mobile
  app**. This needs an Android app build from this release or later. See
  [Settings](settings.md).
- **The `kenn-forge gh` shim answers `gh issue view`.** See
  [GitHub CLI shim](gh-shim.md).
- **Agents can push from same-repository pull request workspaces with Forge's
  token.** See
  [Work in local sessions](workflows/workspaces.md#create-the-right-workspace).
- **Filter workspaces by origin and worklists by repository.** See
  [Workspaces](workflows/workspaces.md#use-the-workspace-view) and
  [Worklists](workflows/worklists.md#work-the-list).
- **`kenn-forge daemon start` offers to replace an older running daemon.** See
  [Manage the daemon](commands.md#manage-the-daemon).
- **`kenn-forge agent setup` starts a stopped Forge when MCP is enabled.** See
  [Connect agents and MCP](commands.md#connect-agents-and-mcp).

### Improvements

- **Large Activity feeds open about 40 times faster.**

### Bug fixes

- **Deleting a workspace no longer silently loses unpushed commits.** Forge
  asks again before deleting local-only commits. See
  [Delete or recover a workspace](workflows/workspaces.md#delete-or-recover-a-workspace).
- **The daemon starts with `trust_reverse_proxy = true`** instead of timing out
  after 90 seconds.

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
