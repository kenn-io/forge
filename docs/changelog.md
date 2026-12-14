# Changelog

Notable changes across Kenn Forge releases. Full release archives, checksums,
and release notes are published on
[GitHub Releases](https://github.com/kenn-io/forge/releases).

## Unreleased

### Breaking changes and upgrade notes

- **Multi-installation devbox broker configuration.** `broker.toml` now uses
  `[[installations]]` blocks (`app_id`, `installation_id`, `private_key_file`,
  `account`, `account_id`, and `account_type = "Organization"` or `"User"`)
  instead of top-level single-organization fields. The broker rejects the older
  top-level settings; operators upgrading an existing broker must move
  `app_id`, `installation_id`, `private_key_file`, `organization` (now
  `account`), and `organization_id` (now `account_id`) into an
  `[[installations]]` section with `account_type = "Organization"` and remove
  any `[[repositories]]` sections. See
  [GitHub App and branch rules](devboxes.md#github-app-and-branch-rules).
- **Strict permissions on secret files.** Forge now refuses to load configured
  secret files (token files, GitHub App private keys, fleet enrollment secrets,
  devbox worker tokens, and activity relay credentials) that are larger than
  64 KiB, have extra ACLs, allow other accounts to read or write them, sit
  under world-writable parent folders, or (on Linux) reside on NFS or FUSE
  mounts. Tighten permissions with `chmod 600 <file>` on Linux and macOS, or
  `icacls <file> /inheritance:r /grant:r "%USERNAME%:F"` on Windows (a GitHub
  App key saved by an earlier `kenn-forge github-app create` on Windows needs
  this once). Daemon startup and lifecycle commands tighten a loose or
  ACL-bearing `auth_token` file in place while preserving its value; direct CLI
  and MCP reads refuse an exposed `auth_token`. See
  [Credentials](configuration.md#credentials).
- **Automatic switch to Granite Embedding 30M for local semantic search.**
  Installations using stock local Nomic settings (`local_embeddings = "builtin"`
  or `"auto"` with the unchanged Nomic recipe) switch automatically to Granite
  Embedding 30M on next start (except Intel Macs, which keep Nomic via Ollama).
  Forge downloads the Granite model and rebuilds `semantic.db` while search
  keeps answering. Custom models, modified settings, and explicit
  `[embeddings].base_url` endpoints stay unchanged. See
  [Semantic search](configuration.md#semantic-search).
- **Activity relay configuration moved from `[relay]` to `[[relay]]`.**
  Single-table `[relay]` entries convert on load and rewrite in place to
  `[[relay]]` on startup (empty or disabled `[relay]` tables are removed), so
  existing single-relay setups keep working without manual edits. See
  [Faster GitHub updates](activity-relay.md).
- **Devbox service accounts restricted from cross-repository pull requests.**
  Service accounts can no longer run `kenn-forge devbox github ... pr list`,
  read or mutate cross-repository (fork) pull requests through
  `kenn-forge devbox github`, or open execution-worker workspaces for
  cross-repository pull requests. Execution-worker bare clones also drop the
  wildcard `+refs/pull/*/head` fetch refspec and prune previously downloaded
  wildcard `refs/pull/*` refs on upgrade. Developer accounts keep their
  existing access. See [Service accounts](devboxes.md#service-accounts).

### New features

- **Multiple per-organization activity relays.** Connect one Forge instance to
  multiple GitHub activity relays partitioned by owner using `[[relay]]`
  entries with `url` and optional `owners`. Owner-scoped relays connect only
  while Forge tracks at least one active `github.com` repository under those
  owners, starting and stopping automatically as tracked repositories change.
  The status bar indicator shows per-relay state and partial outage counts
  (**Relays** when more than one is configured). See
  [Faster GitHub updates](activity-relay.md).
- **Multi-installation devbox credential broker.** A single devbox broker now
  supports multiple GitHub App installations across organizations and personal
  GitHub user accounts (`account_type = "User"`, admitting only the enrolled
  owner without `members: read`), with per-installation token cache isolation.
  See [Devboxes](devboxes.md#github-app-and-branch-rules).
- **Turn search by meaning on and off from Settings.** Open **Settings → Search
  by meaning** to turn local semantic search on (showing download size before
  downloading and offering repair if the local model goes missing) or off.
  **Turn off** writes `search_by_meaning_off = true` so Forge stays off across
  restarts without changing other apps, the shared choice, or downloaded files;
  **Turn on** or `kenn-forge embeddings local` clears it. When semantic search
  is off, switching the command palette to **Meaning** offers **Set up** to
  open that panel. On a fleet spoke, the panel directs you to the hub. See
  [Change settings in the app](settings.md) and
  [Semantic search](configuration.md#semantic-search).
- **Connect the Android app with a QR code.** **Settings → Mobile app** shows a
  QR code encoding a `kenn://kenn-forge/connect` link with suggested reachable
  server addresses and an optional auth token (kept out by default unless you
  check **Include an auth token** and paste one; not needed with Tailscale
  Serve). Scanning the code with a phone camera opens the Android app, fills in
  the connection form, and waits for **Connect** without connecting
  automatically or reusing a previous server's token. Requires an Android app
  build from this release or later. See
  [Change settings in the app](settings.md) and
  [Quick start](quickstart.md#use-the-main-views).
- **Android work-profile `kenn://` link handoff.** When Forge is installed in
  both Android work and personal profiles, allowed by the work-profile admin,
  and enabled in **Connected work & personal apps**, tapping a `kenn://` link
  in a work-profile app such as Slack hands the link off to Forge in your
  personal profile so it opens on your saved connection.
- **Expanded `kenn-forge gh` shim for pull requests and issues.** The
  `kenn-forge gh` shim now answers `gh issue view <number>` across 11 fields in
  addition to `gh pr list` and `gh pr view <number>` across 23 fields, matching
  `gh` JSON output byte for byte and failing closed to the real `gh` when any
  stored field is missing or inconsistent. See
  [GitHub CLI shim](gh-shim.md).
- **Filter workspaces by issue or pull request origin.** The Workspaces
  **Filter** menu adds a three-state **Created from issue** control: tick to
  show only workspaces started from a provider issue or Kata task, cross to
  show only workspaces started from a pull request or merge request, or leave
  off to show all (ad-hoc workspaces match neither active state). See
  [Work in local sessions](workflows/workspaces.md#use-the-workspace-view).
- **Filter worklists by the header repository selector.** Desktop **Worklists**
  now includes the global repository filter in the header so the rail, closed
  count, label choices, and `j` / `k` navigation follow the selected
  repositories while `N of M done` progress continues counting the whole list.
  See [Work through a worklist](workflows/worklists.md#work-the-list).
- **Interactive restart of an older daemon on `daemon start`.** Running
  `kenn-forge daemon start` in an interactive terminal while an older Forge
  daemon is still running now offers to replace it in place (naming both data
  directories if they differ) instead of failing immediately. It never offers
  to replace a newer daemon. See [Manage the daemon](commands.md#manage-the-daemon).
- **One-step `kenn-forge agent setup` when Forge is stopped.** When Forge is
  not running and MCP is enabled in its settings, `kenn-forge agent setup` now
  starts Forge and connects installed coding agents in the same run (`--check`
  and `--print` still start nothing). See
  [Connect agents and MCP](commands.md#connect-agents-and-mcp).
- **Direct links to add a local repository.** **Settings → Repositories** and
  the empty repository picker in **New workspace** now link to **Add a local
  repository**, where `~`-prefixed paths are accepted and adding a repository
  opens **Workspaces**.
- **GitHub token scope guidance in setup and Accounts.** First-run setup and
  **Settings → Accounts** now direct GitHub token users to create a classic
  token with the `repo` and `read:org` scopes, link to GitHub's new-token page,
  and label the onboarding button **Connect with a token**.
- **Keyboard- and phone-friendly Docs folder browser.** The Docs **Add folder**
  dialog now uses a shared folder browser that supports keyboard navigation and
  phone screens: clicking a folder opens it, **Use this folder** populates
  **Folder path**, and **Use this folder** turns off when a directory fails to
  list. See [Read and edit local Docs](workflows/docs.md#register-a-folder).

### Improvements

- **Much lower CPU usage for local semantic search.** Switching default local
  embeddings from Nomic to Granite Embedding 30M cuts embedding server CPU time
  by roughly 10x (24.59 s to 2.42 s in an 80-PR benchmark on one CPU core).
- **Faster large Activity feeds.** Opening a large Activity feed (5,000 authors
  and 110,000 notifications) dropped from 5.5 s to 0.86 s for 7 days and from
  45 s to 1.1 s for 30 days (with **Expand all** dropping from 16 s to 1.6 s)
  by rendering threaded rows as you scroll, loading filter authors lazily when
  **Filters** opens, filtering dates outside the server union, and reading
  standalone rows and threads in parallel.
- **Safer workspace deletion and pull request merges.** Deleting a local
  workspace or bulk-deleting workspaces now counts commits that exist only in
  those workspaces and asks a second confirmation (**Delete N commits?**)
  before discarding them (asking once when nothing is at risk, and skipping
  workspaces kept for uncommitted changes during bulk delete). When merging
  from a pull request page, Forge checks for commits in the linked workspace
  that are not in the pull request, shows how many would be lost, and leaves
  **Delete workspace after merge** unticked when unpushed commits exist or the
  check cannot confirm none are present. See
  [Delete or recover a workspace](workflows/workspaces.md#delete-or-recover-a-workspace)
  and [Work the review](workflows/code-reviewer.md#work-the-review).
- **Push from pull request workspaces with Forge's token.** Agents running
  `git push` over HTTP(S) in a same-repository pull request workspace can now
  use Forge's token when your own Git credential helpers supply none (requires
  Git 2.46 or newer; skipped for fork pull requests, workspaces built from your
  own checkout, SSH remotes, and setups with `GIT_ASKPASS` or `core.askPass`).
  See [Create the right workspace](workflows/workspaces.md#create-the-right-workspace).
- **Broader local repository discovery during setup.** First-run setup now
  scans additional common locations (`Documents/GitHub`,
  `OneDrive/Documents/GitHub`, `source/repos`, IDE project folders such as
  `IdeaProjects` and `PycharmProjects`, agent worktree folders, and one level
  inside owner subfolders such as `~/code/acme/rocket`), deduplicates
  multi-worktree checkouts, lists every folder it checked when none are found,
  strips surrounding quotes from paths copied with Windows Explorer's **Copy as
  path**, removes the misleading `Found in ~/code` subtitle, and highlights the
  coding-agent setup prompt as a quote.
- **Actionable error states, inline token recovery, and clearer local-only
  views.** Load failures across lists, Activity, PR files, Kata links, label
  pickers, hover previews, workspace targets, Accounts, Settings, Roborev,
  Docs, merge settings, and the status bar now offer **Try again**, **Retry**,
  or **Check again** (with **Copy details** on empty Activity failures) without
  reloading the page. Missing-credential errors on `github.com` pull requests,
  issues, and the team picker offer an inline token form (or a hub link on
  fleet spokes), Kata mapping errors link to **Open Kata mappings**, and
  **Activity**, **PRs**, **Issues**, and **Repos** explain when only local
  repositories are present with an **Open Workspaces** button. The keyboard
  shortcut sheet now uses two columns on wide screens, and embedded Forge hides
  its duplicate app name and icon inside another app's window.
- **Faster grouped PR refreshes, Bitbucket pickers, Kata reads, and Git
  commands.** Grouped pull request lists now reread expanded repository groups
  four at a time, Bitbucket Cloud's reviewer picker fetches workspace members
  in parallel with the pull request, Kata reads reuse pooled HTTP and
  Unix-socket connections with a 90-second idle timeout, and repeated Git
  commands in managed clones and workspaces reuse unchanged `safe.directory`
  configuration checks.
- **Resilient browser preferences.** Saved browser settings (filters, pane
  widths, sort orders, and grouping) now fall back to defaults when a stored
  value is malformed and stay active for the current visit if browser storage
  is unavailable.

### Bug fixes

- In a local-repository workspace with committed work and no uncommitted
  changes, **Diff** now opens on **Branch** and compares against the branch
  start (merge base with the repository's checkout) instead of failing with
  `workspace pushed branch not available`.
- Creating a workspace in an empty repository (no commits yet) now prompts you
  to make a first commit in **New workspace** instead of leaving behind a
  failed workspace with a `git rev-parse` error.
- Opening a workspace from a Kata issue now matches local projects registered
  in Forge by the project name in `.kata.toml` (listed as **Local project**
  with its path in **Settings → Kata mappings**), and unmatched projects name
  the project and recovery steps. Forge also discovers a local Kata daemon
  (`local`) when Kata's `config.toml` is absent or lists no daemons, and
  clicking **Open in Kata** or a Kata task link in Docs inside an app that
  embeds Forge and handles `kenn://` links opens the task in that app instead
  of triggering a popup-blocked notice.
- Unsent pull request title and body edits and review messages now survive
  switching pull requests and reloading Forge (tracked per pull request), and
  **Request changes** on a worklist item no longer closes or discards its draft
  when the worklist reloads.
- In manual Actions workflow runs, optional choice and environment inputs with
  a workflow default now offer **Use workflow default** so you can leave them
  unset, validation and dispatch errors render in red (with accepted notices in
  green), and input pickers match the Git ref field width on phones.
- `kenn-forge daemon start` and `kenn-forge daemon restart` now send
  `X-Forwarded-Host` on `/healthz` readiness probes so startup succeeds when
  `trust_reverse_proxy = true` is configured instead of timing out after 90
  seconds, and daemon version mismatch errors print the
  `kenn-forge daemon restart` hint as readable plain text on stderr.
- Saving or repairing a provider token in **Settings → Accounts** now succeeds
  even when another configured credential file is broken or empty.
- Stacked pull request squash attribution now succeeds when a child pull
  request updated its branch after an earlier sibling pull request landed by
  squash.
- Live workspace terminals are no longer transiently marked errored or missing
  during setup or reattachment, launching or splitting a terminal shell defers
  runtime polls until the launch settles so leaf headers do not flash or
  duplicate across groups, closing or exiting the last session in a standalone
  local workspace returns to the live **Workspace** shell tab instead of
  opening the launcher over it, and external agent sessions arriving in the
  same millisecond preserve arrival order so the primary agent stays ahead of
  helper agents.
- The Android app now opens its saved Forge connection (or a launch `kenn://`
  link on it) immediately at startup instead of showing the connection form on
  every launch.
- Comment and thread-reply boxes show `Ctrl+Enter` on Windows instead of
  `Cmd+Enter`, and ACP chat tool details shorten Windows drive and UNC paths
  while keeping the full path on hover.
- Restored the `$schema` link on workspace chat responses and removed the
  startup schema warning; preserved Quiet's sentence-case labels under host
  token themes; switched the narrow Issues filter button from an ellipsis to
  the funnel icon; stopped sidebar filter-bar collapse animations from running
  on initial mount; kept line breaks in setup retry errors; and aligned
  neighboring buttons, 1px pane dividers, and copy-command boxes.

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
