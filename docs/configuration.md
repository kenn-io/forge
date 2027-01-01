---
type: Guide
title: "Configuration"
description: "Configure repositories, credentials, modes, and advanced Kenn Forge options."
generated: { by: antigravity/gemini-4-neon-high, at: "2026-12-16T23:38:52Z" }
---

# Configuration

Kenn Forge reads its configuration from `~/.kenn/forge/config.toml`. To move
both configuration and app data to another directory, set `KENN_FORGE_HOME`.
Most setups need only repositories, credentials, and any optional modes you
want enabled.

For routine changes, use Settings in the app. For provider hosts and advanced
options, edit the TOML file directly. If you change startup settings, restart
Forge.

To configure private PR cards and action buttons, add TOML-only
[`external_context` sources](external-pr-context.md).

## Repositories

### Faster GitHub updates

An optional shared relay receives messages from GitHub when something changes.
Forge stays connected to the relay, receives each change as it happens, and
fetches the changed items with its own GitHub credentials. To enable it, add
the private feed URL from the person running the relay and restart Forge:

```toml
[[relay]]
url = "https://relay.example.com"
```

To partition multiple relays by GitHub organization or owner, add a `[[relay]]`
entry per relay with `owners`:

```toml
[[relay]]
url = "https://relay-acme.example.com"
owners = ["acme"]

[[relay]]
url = "https://relay-widgets.example.com"
owners = ["widgets", "gadgets"]
```

Each owner may appear in at most one relay entry, and hints for that owner are
accepted only from its assigned relay. Relays with `owners` connect only while
Forge tracks at least one active `github.com` repository for those owners,
reconciling automatically when tracked repositories change. A `[[relay]]` entry
with no `owners` always connects and handles any owner unassigned to another
relay. Older `[relay]` tables migrate automatically to `[[relay]]` at startup.

Use the HTTPS origin without `/activity` or a webhook path. In a fleet, add
this setting on the hub. Leaving relays unconfigured disables relay updates
while normal syncing continues. For setup, access, and a walkthrough to check
that it works, see [Faster GitHub updates](activity-relay.md).

The relay supports GitHub.com. When `workflow_run` and `check_run` webhooks are
enabled, the relay batches Actions updates once per minute, and Forge refreshes
PR checks as each batch arrives. While **Actions** is open, Forge also
refreshes the selected workflow's run list. The usual API limits still apply,
and no extra setting is needed.

### Repository selection

For a GitHub repository on `github.com`, you need only its owner and name:

```toml
[[repos]]
owner = "team"
name = "service"
```

You can also paste a common HTTPS or SSH repository URL into `owner` or `name`,
and Forge normalizes it for you.

For other services or self-hosted instances, set the provider and host:

```toml
[[platforms]]
type = "gitlab"
host = "gitlab.example.com"
token_env = "GITLAB_EXAMPLE_TOKEN"

[[repos]]
platform = "gitlab"
platform_host = "gitlab.example.com"
owner = "group/subgroup"
name = "project"
repo_path = "group/subgroup/project"
```

Repository identity consists of `platform`, `platform_host`, `owner`, and
`name`. Keep `repo_path` when the provider uses nested namespaces or canonical
casing.

### Self-hosted Gitea transport

Gitea uses `https://<host>` by default. If a trusted private deployment serves
Gitea over HTTP, set an explicit API URL:

```toml
[[platforms]]
type = "gitea"
host = "gitea.example.test:3000"
base_url = "http://gitea.example.test:3000"
allow_insecure = true
token_env = "GITEA_PRIVATE_TOKEN"
```

`host` remains the repository identity and must match Gitea's advertised clone
URLs. Setting `allow_insecure = true` acknowledges that API and Git credentials
can travel without TLS. Before Forge uses a clone URL, it always rejects URLs
that do not match the configured host and repository, and it rejects plain-HTTP
clone URLs unless `allow_insecure = true` is set.

To hide a repository from lists and pickers without removing it, open the gear
menu on its Settings row and choose **Hide from UI**. Syncing continues and
direct links keep working; choose **Show in UI** to bring it back. Hiding
applies to exact repositories, not glob patterns.

## Credentials

For GitHub, GitLab, Forgejo, and Gitea, the quickest way to connect a host is
first-run setup or **Settings → Accounts**, which validates your token and
stores it in a private token file under `provider-tokens/` in Forge's data
directory instead of writing it into `config.toml`. For `github.com`, use a
classic token with the `repo` and `read:org` scopes; when Forge reports a
missing write credential on a pull request, issue, or the team picker, you can
also select **Add a GitHub token** in place (or follow the hub link on a fleet
spoke). On a fleet spoke, **Settings → Accounts** links to the hub.

For environment variables, custom token file paths, Bitbucket, or scoped GitHub
owner routes, configure credentials in TOML by provider and host:

```toml
github_token_env = "KENN_FORGE_GITHUB_TOKEN"

[[platforms]]
type = "forgejo"
host = "forge.example.com"
token_env = "FORGE_EXAMPLE_TOKEN"

[[repos]]
platform = "forgejo"
platform_host = "forge.example.com"
owner = "team"
name = "private-service"
token_file = "~/.kenn/forge/tokens/private-service"
```

Setting `token_file` or `token_env` on an exact repository overrides broader
credentials. Forge skips any empty file or variable. Because Forge reads token
files on each request, replacing a file atomically rotates that credential.

Forge reads a secret file only if other users cannot read or change it. This
covers token files, GitHub App private keys, fleet enrollment secrets, devbox
worker tokens, and activity relay credentials. The file must be 64 KiB or less
and meet one of these rules:

- **Linux and macOS.** You own it and its mode is `0600` or `0400`
  (`chmod 600 <file>`), or root owns it and only root can write it. No folder
  above it may be writable by other users. On Linux, Forge also refuses a file
  on a network file system (such as NFS) or a FUSE mount.
- **Windows.** Only your account has access:
  `icacls <file> /inheritance:r /grant:r "%USERNAME%:F"`.

When Forge runs as a systemd user service with sandboxing options, it can read
secret files only in your home directory. The sandbox hides who owns folders
elsewhere, so Forge refuses them. This also applies to tokens you save in
**Settings → Accounts**, which Forge keeps in its data directory. For GitHub App
keys and fleet enrollment secrets stored elsewhere, load systemd credentials and
name them instead:

```ini
[Service]
LoadCredential=forge-app-key:/run/secrets/forge-app-key.pem
```

```toml
[[github_apps]]
# Replaces private_key_path.
private_key_credential = "forge-app-key"
```

For a fleet enrollment secret, `enrollment_secret_credential` replaces
`enrollment_secret_file`. Set only one key of each pair. Forge reads credentials
only from the systemd user service that runs it.

systemd copies credentials when the service starts. After you replace a key or
secret, restart the service, for example with
`systemctl --user restart kenn-forge.service`. Until then, Forge keeps using the
old one. **Restart now** in Settings does not load the new one, because the
service keeps running.

A GitHub App key saved by an earlier `kenn-forge github-app create` on Windows
needs that `icacls` command once.

If you do not set a token source for a host, Forge reuses the credential the
provider's CLI stores for that host:

- **GitHub.** `gh auth token --hostname HOST`. The unscoped fallback applies
  only to `github.com`.
- **GitLab.** The token `glab` holds for the host, from its config file or the
  operating-system keyring. Forge does not read `GITLAB_TOKEN` or similar
  variables here; declare `token_env` to use one.
- **Forgejo and Gitea.** The token that the `fj` CLI
  ([forgejo-cli](https://codeberg.org/forgejo-contrib/forgejo-cli)) saves for
  the host in its keys file. Forge skips expired OAuth logins; run any `fj`
  command against the host to refresh them.

Authenticate a host with the matching CLI:

```sh
gh auth login --hostname HOST
glab auth login --hostname HOST
fj --host HOST auth login
```

Public hosts use these defaults:

- **GitHub `github.com`.** `KENN_FORGE_GITHUB_TOKEN`, then the GitHub CLI.
- **GitLab `gitlab.com`.** No implicit variable, then the GitLab CLI.
- **Forgejo `codeberg.org`.** `KENN_FORGE_FORGEJO_TOKEN`, then the Forgejo CLI.
- **Gitea `gitea.com`.** `KENN_FORGE_GITEA_TOKEN`, then the Forgejo CLI.
- **Bitbucket Cloud `bitbucket.org`.** `KENN_FORGE_BITBUCKET_TOKEN`, then
  host-scoped `BKT_*` settings.

Grant read access for monitoring. Add write access only when you want comments,
reviews, state changes, edits, or merges.

### Bitbucket Cloud

Add your repository using its workspace name and repository slug:

```toml
[[repos]]
platform = "bitbucket"
owner = "example-workspace"
name = "widgets"
token_env = "KENN_FORGE_BITBUCKET_TOKEN"
```

Set `KENN_FORGE_BITBUCKET_TOKEN` to `account-email:api-token` for an Atlassian
API token, or to the token alone for an OAuth or repository access token. You
can use `token_file` instead of `token_env`. Grant read access to repositories
and pull requests for monitoring, and add write access for actions such as
commenting, reviewing, and merging. To pick reviewers by name, grant
`read:workspace:bitbucket` as well. Forge lists workspace members and submits
their account IDs. You can still remove existing reviewers who are not
workspace members.

Merging in Forge requires an account API token whose repository write permission
Forge can check. OAuth and repository access tokens can read data, but Forge
does not enable merges with them. Branch restrictions and token scopes still
apply.

If you use the community `bkt` CLI, Forge can read its environment settings.
Set `BKT_HOST=https://bitbucket.org` and `BKT_TOKEN`, plus
`BKT_AUTH_METHOD=bearer` for bearer tokens or `BKT_USERNAME` for basic
authentication. Forge uses its own configured credentials first and does not
read saved `bkt` logins or Atlassian `acli` credentials.

With Bitbucket Cloud, you can:

- Discover repositories and follow pull requests, tags, and commit statuses.
- Read, create, and comment on issues when the repository has issues enabled.
- Comment, reply, view and resolve inline threads, and change reviewers.
- Approve pull requests, request changes, and merge using merge, squash, or
  rebase.

Forge does not yet support Cloud workflow controls, notifications, labels,
publishing review drafts, editing pull requests or changing their state outside
a merge, or collecting historical archives.

### Bitbucket Data Center

Set `platform_host` to your server's hostname, `owner` to the project key, and
`name` to the repository slug. Forge uses Cloud for `bitbucket.org` and Data
Center for all other hosts.

```toml
[[repos]]
platform = "bitbucket"
platform_host = "bitbucket.example.com"
owner = "PROJECT"
name = "widgets"
token_env = "BITBUCKET_DC_CREDENTIAL"
```

Set `BITBUCKET_DC_CREDENTIAL` to `username:personal-access-token`. Forge uses
this credential for both the API and Git.

With Data Center, you can discover repositories, follow pull requests, tags,
and commit statuses, and approve, edit, reopen, or merge pull requests. Merging
requires a user personal access token with repository write permission. Forge
offers merge, squash, and rebase when enabled in the repository settings, and
branch restrictions still apply.

Forge does not yet support Data Center comments or inline threads, issues,
workflows, notifications, reviewer changes, or publishing review drafts. Your
server must serve Bitbucket at the hostname root, such as
`https://bitbucket.example.com/`. A path such as
`https://example.com/bitbucket/` is not supported.

### GitHub credentials by owner

When one token cannot read every repository, give an organization its own
token. For a github.com organization, select **Add organization token** in
**Settings → Accounts**, enter the organization and the token, and restart
Forge. Forge saves the token in its data directory and adds the mapping to
`config.toml`. Adding the same organization again replaces its token. For
GitHub Enterprise hosts, or to use an environment variable, map fine-grained
PATs to owners by hand:

```toml
[[github_owner_tokens]]
owner = "org-a"
token_env = "KENN_FORGE_GITHUB_TOKEN_ORG_A"

[[github_owner_tokens]]
owner = "org-b"
token_file = "~/.kenn/forge/tokens/org-b"
```

For GitHub, Forge selects credentials by host and owner. If a GitHub App
installation covers a repository, that installation handles reads even when the
repository also sets its own `token_file` or `token_env`. Among PATs, exact
repository credentials come first, ahead of owner PATs. Owner PATs handle
uncovered reads and user-attributed writes. Host credentials come next in the
order, and the GitHub CLI comes last.

PATs for the same GitHub user share one rate limit and sync budget, while
different users and App installations have separate budgets. After routing an
owner to a PAT from a different GitHub user, restart Forge. A new or replaced
organization token also takes effect after a restart.

### GitHub App reads

GitHub Apps are an advanced option when you need more sync capacity. Forge uses
an App's installation quota for sync reads, leaving your personal quota for
other tools and actions.

An App can read only the repositories covered by its installation and granted
permissions. Owning the App does not grant repository access, and an
installation in one organization does not cover another organization's
repositories. Repositories outside that installation still need another
credential route.

Each installation owns its own API quota. Repositories in that installation
share it, and installing an App does not raise your personal token's rate
limit.

On GitHub.com, installation REST limits start at 5,000 requests per hour and
can scale to 12,500 with repository and organization size. Installations on
GitHub Enterprise Cloud organizations get 15,000. For current rules, see
[GitHub's installation rate limits](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api#primary-rate-limit-for-github-app-installations).

To create an organization-owned App, you need organization owner access or
permission to manage all of the organization's GitHub Apps, and installation
may also require organization approval. If you do not have that access, ask an
organization owner to help with setup. See
[GitHub's App registration requirements](https://docs.github.com/en/apps/creating-github-apps/registering-a-github-app/registering-a-github-app).

Replace `your-org` with your organization:

```sh
kenn-forge github-app create --org your-org
kenn-forge github-app list
kenn-forge daemon restart
```

The `create` command opens a browser for App creation and installation, where
you choose the organization and repositories Forge should read. To create a
personally owned App, omit `--org`. If you need to finish installation later,
run `kenn-forge github-app install --owner your-org`.

Forge's [local sync budget](#sync-budget) still applies to ordinary App sync
reads. If the local ceiling stops sync while the installation still has quota
left, raise `sync_budget_per_hour`.

For a busy historical archive, create a second App with its own installation
budget:

```sh
kenn-forge github-app create --org your-org --role archive
kenn-forge github-app install --app-id <archive-app-id>
```

Install the archive App on the same repository account. Archive reads use it
only for repositories it covers, while ordinary sync and mutations keep using
the normal App and PAT routes. The two Apps must be distinct GitHub Apps. You
can see the role in `kenn-forge github-app list` and set it explicitly as
`role = "archive"` in `[[github_apps]]`.

The `github-app` commands save `[[github_apps]]` entries to your configuration.
Forge still uses a user PAT for mutations. After changing selected repository
access on GitHub, run `kenn-forge github-app install` again and restart Forge.

Selected repository access is a startup routing snapshot. Newly granted
repositories keep using the PAT route until that snapshot is refreshed. Revoked
App access can return 404, and Forge does not retry that response with a PAT
because 404 can also mean a missing or private repository.

### Security alerts permissions

Forge syncs open repository security alerts (starting with GitHub Dependabot
alerts) into the **Repositories** overview through its normal sync loop.

- **Fine-grained personal access tokens and GitHub Apps** require repository
  permission **Dependabot alerts: read** (`vulnerability_alerts: read`). New
  Apps created with `kenn-forge github-app create` request this permission by
  default; for existing Apps, enable **Dependabot alerts: read-only** in the
  App's GitHub settings and accept the permission update on each installation.
- **Classic personal access tokens** require the `security_events` scope (or
  `public_repo` when accessing only public repositories).
- **Dependabot alerts must be enabled** on the repository in GitHub. When
  permissions are missing, alerts are disabled, sync has not yet succeeded, or a
  provider has no security scanner configured, Forge surfaces that state
  explicitly rather than showing zero vulnerabilities.

## Airplane mode

To pause automatic background sync after any running update finishes, turn on
**Settings → Sync → Airplane mode**. Relay updates, opening an item, and manual
**Sync** remain available, including a manually requested full sync. While it
is on, the status bar shows **airplane mode**; click it to jump back to the
setting.

Airplane mode defaults to off. Once you turn it on, it stays enabled across
restarts until you turn it off. It applies only to the Forge instance you
configure. On a fleet spoke, it pauses local background refresh while the hub
keeps its own setting.

To configure it in TOML, add this top-level option before any `[section]`
header:

```toml
airplane_mode = true
```

Changes take effect without restarting Forge.

## Sync budget

`sync_budget_per_hour` limits how many API requests Forge spends on live
background sync each hour. The default is 2,500 for GitHub, half of what GitHub
grants a user, and 500 for other providers. To use one limit for all of them,
change **Hourly sync budget** under **Settings → Sync**, or set it
in `~/.kenn/forge/config.toml`:

```toml
sync_budget_per_hour = 3000
```

Place this key at the top level, before any `[section]` or `[[repos]]` header,
or update the existing key if it is already there. Either way, the new limit
applies without a restart and keeps the count of requests already spent this
hour.

The value must be between 50 and 15,000, the largest hourly quota GitHub grants
a single account. Omitting it or setting it to `0` uses the defaults; zero does
not disable the ceiling. If other tools share your GitHub token and need most of
its quota, set a lower limit.

The same configured limit applies to each budget. GitHub repositories share a
budget when they use the same GitHub user or App installation on a host, while
other providers share a budget per provider host.

Forge reserves 10% for discovering new and closed issues and pull requests.
With a limit of 3,000, optional live work such as detail refreshes stops at
2,700, while discovery can use the full 3,000.

Forge spreads watched pull request refreshes and detail fetches across the
hour. It can pause while part of the ceiling is still unspent and resume as the
hour goes on.

To see this hour's `spent` total broken down by kind, run
`kenn-forge rate-limits`:

- `discovery`: repository sync, including issue and pull request lists,
  repository overviews, releases, and tags, plus notification polling.
- `watched_pr_refresh`: refreshes of watched pull requests.
- `detail`: issue and pull request reads, comments, user lookups, and
  notification read updates.
- `archive`: archive requests charged to this allowance.

The four subtotals add up to `spent`.

GitHub archive requests reserved against provider quota do not spend this local
allowance, while other archive paths can use it. For provider reserves and
local-budget behavior, see [Archive sync capacity](archive.md#sync-capacity).

Raising this value lets Forge use more of your provider quota, but it does not
increase that quota. Leave room for other tools that use the same account, and
check your provider's remaining quota before raising it again. For recovery
steps, see
[Local sync ceiling reached](troubleshooting.md#local-sync-ceiling-reached).

If GitHub's quota is the bottleneck, [set up a GitHub App](#github-app-reads)
to move sync reads to an installation quota.

## Activity defaults

Configure Activity defaults under **Settings → Activity**, or edit the
`[activity]` section:

```toml
[activity]
view_mode = "threaded"
time_range = "7d"
hide_closed = false
hide_bots = false
collapse_threads = true
item_types = ["pr", "issue"]
event_types = ["comment", "review", "commit", "force_push"]
hide_notifications = false
hide_default_branch = false
roll_up_commits = false
default_branch_retention_days = 90
default_branch_max_commits = 5000
```

These filter defaults apply when you open Activity, and explicit filters in the
URL take precedence. An empty `item_types` or `event_types` list selects none.
The `commit` event filter controls both default-branch commits and commits on
pull requests. The retention limits control how much
default-branch history Forge stores locally. **Settings → Sync → Branch history
kept** sets `default_branch_retention_days` without a restart; raising it does
not bring back commits already removed.

### Notifications

Forge checks your provider for notification threads hourly by default and shows them
in Activity. **Settings → Activity → Notifications** chooses On, Slower (every
6 hours), or Off, and writes the `[notifications]` section. Switching from Slower
to On restores the previous On interval, or uses one hour if none was saved:
Custom intervals appear as On, except six hours, which appears as Slower. Switching
Off and back On preserves them; choosing Slower sets the interval to six hours.

```toml
[notifications]
polling_disabled = true
sync_interval = "1h"
```

Omitting `polling_disabled` means on. With it set, Forge makes no notification
requests of its own; notifications already saved stay in Activity, and marking
one read or done still reaches the provider. Both keys apply after a restart.
The older `enabled` key is ignored.

## Pinned query filters

Save reusable search tokens or expressions as clickable filter chips across
Pulls, Issues, Activity, Workspaces, Worklists, Focus, and phone views:

```toml
[[pinned_filters]]
query = "@acme"

[[pinned_filters]]
query = "!@dependabot[bot]"
label = "No bots"
```

Each entry requires a non-empty `query` and accepts an optional display
`label`. Queries must be unique case-insensitively and cannot contain unclosed
quotes or trailing `!` or `NOT` operators. Single non-negated tokens cycle
between off, required, and excluded; negated or multi-term queries toggle
between off and required.

In a fleet, `[[pinned_filters]]` lives on the hub and syncs to spokes with
other hub-owned settings, while each view's active chip states stay in browser
local storage. Changes apply without restarting Forge.

## App modes

```toml
[modes]
activity = true
repos = true
docs = false
actions = false
pulls = true
issues = true
workspaces = true
```

Actions and Docs default to `false`; enable them once their provider workflows
or local folders are ready. Disabling Actions hides both its top-level page and
pull-request menu while leaving provider workflow access available to API
clients. Kata integration is contextual rather than a top-level mode. To hide
any other mode, set it to `false`.

## Roborev

When displayed, the Reviews panel in local workspaces reads from a separately
running Roborev daemon. The default endpoint is `http://127.0.0.1:7373`:

```toml
[roborev]
endpoint = "http://127.0.0.1:7373"
init_managed_clones = true
```

The endpoint controls the Reviews connection. If you change it, restart Forge.
`init_managed_clones` is optional and defaults to `false`, and you can also
change it under **Settings → Workspaces** without restarting. When
`init_managed_clones` is enabled, `endpoint` must use loopback HTTP
(`127.0.0.1`, `localhost`, or `[::1]`) because Forge passes it to the Roborev
CLI during workspace setup.

For a daemon using native shared-key authentication, set
`KENN_FORGE_ROBOREV_AUTH_KEY` in Forge's service environment to its exact
64-character lowercase hexadecimal key. Also explicitly set `[roborev].endpoint`
or `KENN_FORGE_ROBOREV_ENDPOINT` to an absolute HTTP(S) URL without userinfo, a
query, or a fragment. A base path is supported. Forge refuses redirects on
authenticated requests and connects directly to cleartext HTTP endpoints,
bypassing forward proxies. Use HTTPS for remote bearer transport with ordinary
server-certificate verification and a certificate trusted by Forge.
Client-certificate configuration for mutual TLS is a follow-up. An incorrect
key makes the Reviews status show the daemon as unavailable.

Every caller admitted by Forge can invoke Roborev job actions through this
connection. With Forge authentication disabled, this includes every caller
that can reach Forge.

An unset or empty key keeps authentication disabled. The key is environment-only
and stays out of saved configuration, settings responses, workspace session
environments, and generated context.

The endpoint and key are bound at startup. Restart Forge through its supervisor
after changing either. To rotate, stop Roborev using its old credentials, update
its native key and Forge's service environment, then restart both services through
their respective supervisors.

For the Reviews panel workflow, see
[Integrations](integrations.md#review-roborev-jobs).

## Semantic search

Forge can embed pull request and issue titles, descriptions, and comments so
agents can find work by meaning instead of keywords, for example when building
a worklist about "flaky CI" or looking for duplicates of a bug. Code and diffs
are never embedded.

To enable local search, open **Settings → Search by meaning** and click
**Turn on**, or run `kenn-forge embeddings local`. Forge downloads the model if
needed, then turns on search by meaning without a restart. A search by meaning
in progress when you turn it off or switch models can fail; run it again.

The built-in model is Granite 30M; Intel Macs use Nomic through Ollama. Run the
command again if you want to switch from automatic discovery or a configured
endpoint to the built-in server, or to Ollama on an Intel Mac. A configured
endpoint takes precedence over `local_embeddings = "builtin"`.

If search by meaning is off or can't start, Meaning searches in the palette and
semantic searches by agents return keyword results and say why. On an Intel Mac,
start Ollama and add the model with `ollama pull nomic-embed-text`.

An existing stock Nomic configuration moves to Granite on the next start and
rebuilds its index, except on Intel Macs. This includes one whose `base_url` is
Ollama's default address, `http://127.0.0.1:11434/v1` or
`http://localhost:11434/v1`. To keep Nomic on Ollama there, change the stock
configuration, for example by adding `batch_size = 32`. Configurations with
another address stay as they are.

To turn search by meaning off, click **Turn off** in the same panel. Forge saves
`search_by_meaning_off = true`, turns it off without a restart, and keeps it off
on every later start, even with an `[embeddings]` endpoint, a listed shared
server, or the shared choice. Other apps' search by meaning, the shared choice, and the
downloaded model are left as they are. **Turn on** or
`kenn-forge embeddings local` clears the setting.

Turning on the built-in server records a shared choice. When another Kenn app
records that choice and Forge has no embeddings configuration, the Forge that
syncs providers enables the built-in server at its next launch or when you click
**Turn on**. Ollama setup stays local to Forge, and a saved built-in
configuration enables Forge without recording shared consent. Forge has no
setting or command to clear the shared choice; **Turn off** keeps only Forge off.

The shared choice can also name an embedding server and the apps allowed to
send text there. When it lists `kenn-forge` and Forge has no embeddings
configuration, the Forge that syncs providers embeds through that server at its
next launch or when you click **Turn on**, ahead of the built-in server, and
rebuilds its index when the model changes. Forge sends `input_type` (`document`
or `query`) with each request, so the server must accept that field. `kenn-forge embeddings local`
replaces a listed shared server with the local model and rebuilds the index.
If a new server uses different weights under the same model name and
dimensions, Forge keeps the existing index; stop Forge, remove `semantic.db`
from its data directory, and restart Forge to rebuild it.

To configure an endpoint yourself, for example Ollama, edit `config.toml` or
run `kenn-forge embeddings local` with `--embedding-server`,
`--embedding-model`, and `--embedding-dimensions` (all three flags are required
together; this also clears `search_by_meaning_off` if set):

```toml
[embeddings]
base_url = "http://127.0.0.1:11434/v1"
model = "nomic-embed-text"
dims = 768
document_prefix = "search_document: "
query_prefix = "search_query: "
batch_size = 32 # keeps this setup from moving to the built-in model
```

You must set `base_url`, `model`, and `dims` together. When configured through
a shared embedding server choice or
`kenn-forge embeddings local --embedding-server ...`, Forge sets `input_type`
and supplies known models' query and document prefixes automatically (sending
plain text for unknown models). For a hosted provider,
set `api_key` to the key itself, `{ env = "NAME" }`, or `{ file = "PATH" }`.
Forge accepts plaintext HTTP only for loopback unless
`trust_private_network = true`. Optional `batch_size`, `timeout_seconds`,
`request_dimensions`, `input_type_mode`, `model_context_tokens`, and
`max_batch_tokens` tune requests for endpoints that need it.

The discovered built-in server defaults to eight inputs per request, a
five-minute request timeout, and one request at a time, and explicit
`batch_size` and `timeout_seconds` settings override those defaults. Configured
endpoints and discovered Ollama default to 32 inputs and a 30-second timeout.

The Forge that syncs providers builds the index in `semantic.db` under
`data_dir` after each sync and serves searches for its whole fleet. Changing
`[embeddings]` or `local_embeddings` in `config.toml` takes effect when you
restart Forge or next click **Turn on**. If search by meaning is already on,
click **Turn off** first. Changing `search_by_meaning_off` by hand takes effect
only when you restart Forge, because **Turn on** and **Turn off** overwrite it.

If you switch a compatible Granite 30M recipe (or a compatible non-stock
Nomic recipe) to the built-in server, or rerun setup with Nomic on an Intel Mac,
Forge keeps the existing index; an unchanged stock Nomic
recipe on other platforms upgrades to Granite 30M and rebuilds it. Changing the model, width, fingerprint
salt, or prefix rebuilds the index, and searches return partial results while
the backfill runs. After you first turn on search by meaning, results are also
incomplete until Forge finishes indexing existing pull requests and issues. The
index is derived data. Deleting `semantic.db` only costs a rebuild.

## Workspace agents

Forge detects built-in agents on `PATH`. To add or override an agent, add an
`[[agents]]` entry:

```toml
[[agents]]
key = "review"
label = "Review Agent"
command = ["review-agent", "--fast"]
env = { REVIEW_MODE = "strict" }
```

Use `env` to set environment variables for that agent only. Forge applies them
over the variables it removes from agent sessions, such as tokens. Each value
is a single line. For a Codex ACP agent,
`env = { INITIAL_AGENT_MODE = "agent-full-access" }` starts every chat in that
mode without Forge first asking Codex which mode its settings allow.

You can also edit agents, including their environment, under
**Settings → Workspace agents**.

### T3 Code

The built-in **T3 Code** agent starts a thread in T3 Code, the local
coding-agent app, inside the workspace's existing worktree, and shows T3 Code's
chat in the workspace tab. It needs T3 Code running on the same host as Forge,
and appears in a workspace's launch menu only while it is. Forge uses
the host's default T3 Code install, picks the model and runtime mode T3 Code
would for a new thread, and files the thread under T3 Code's project for the
repository.

Stopping the session or deleting the workspace stops the thread's agent and
settles the thread. A queued follow-up keeps the thread from settling; it stays
held in T3 Code for you to resume or remove. Forge never deletes a T3 Code
thread, so its history stays in T3 Code. While T3 Code is not running, Stop
and deletion refuse; start T3 Code and try again. When T3 Code runs but does
not report the thread (for example, one you deleted in T3 Code), the deletion
fails and Forge offers to force it.

A custom agent can use T3 Code with `protocol = "t3code"`. Such an agent runs
T3 Code's own command and environment, so Forge rejects `command`, `env`, and
`disable_forge_tools` on it:

```toml
[[agents]]
key = "t3-review"
label = "T3 Code review"
protocol = "t3code"
```

T3 Code is not offered for workspaces on another fleet host.

### Antigravity (ACP)

To run Google Antigravity (`agy`) as an ACP chat agent with Forge's companion
MCP tools enabled, pass `--process-per-session`:

```toml
[[agents]]
protocol = "acp"
key = "antigravity"
label = "Antigravity"
command = ["agy", "acp", "--process-per-session"]
enabled = true
```

Without `--process-per-session`, `agy acp` does not advertise HTTP MCP support
during ACP initialization, so Forge drops its companion MCP server and its
tools stay unavailable in Antigravity chats.

With `agy` 1.5.0 or later, a message you send while Antigravity is working
steers the running reply, and its commands keep running. Earlier versions
queue the message until the reply ends.

For command approvals, choose between sandboxed `Auto` mode and unrestricted
execution:

- **Sandboxed `Auto` mode (recommended):** Antigravity advertises an `Auto`
  mode in Forge's mode picker that runs terminal commands inside its OS sandbox
  without prompting on every command. On Linux hosts where AppArmor restricts
  unprivileged user namespaces
  (`kernel.apparmor_restrict_unprivileged_userns = 1`, the default on Ubuntu
  24.04 and newer), `agy` cannot initialize its sandbox and omits `Auto` from
  the modes it offers, leaving only `Default`, `Accept edits` (which still
  prompts for shell commands), and `Plan`. To enable `Auto` mode on those
  hosts, allow unprivileged user namespaces:

  ```sh
  sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0
  ```

  To persist the setting across reboots, write
  `kernel.apparmor_restrict_unprivileged_userns=0` to
  `/etc/sysctl.d/60-apparmor-userns.conf` and reload it with
  `sudo sysctl -p /etc/sysctl.d/60-apparmor-userns.conf`.

- **Unrestricted execution:** `agy acp` does not expose a bypass-permissions
  mode in the ACP mode picker. To auto-approve all tool calls without the
  sandbox, add `--dangerously-skip-permissions` to `command`:

  ```toml
  command = ["agy", "acp", "--process-per-session", "--dangerously-skip-permissions"]
  ```

Changes to `command` apply to new chats; existing ACP chats keep the command
recorded when they were created.

## Quick actions

A quick action creates a workspace for the current pull request or issue,
launches one configured agent, and sends a preset prompt as its first message.
Quick actions appear behind the lightning icon on the **Create Workspace**
button. You can configure them under **Settings → Quick actions** or in TOML:

```toml
[[quick_actions]]
label = "Rebase"
agent = "codex"
prompt = "rebase this pull request onto main"

[[quick_actions]]
label = "Triage"
agent = "opencode"
prompt = """
/triage-pr
question all assumptions
"""
```

`agent` references a workspace agent key, and each label and agent pair must be
unique regardless of case. Prompts can contain printable text and line breaks up
to 64 KiB, matching the rules for a terminal agent's first message. If a quick
action's agent is missing or unavailable, the action stays visible but disabled
until you fix the agent.

For an ACP chat agent with `protocol = "acp"`, a quick action can also pick the
chat's model, mode, effort, or any other option the agent offers. Under
**Settings → Quick actions**, open **Agent options** on the action, and Forge
starts the agent once to list its choices. Any option left on
**Remembered choice** uses whatever you last picked in a chat with that agent.
In TOML, key each option by the ID the agent reports:

```toml
[[quick_actions]]
label = "Deep review"
agent = "chat"
prompt = "review this pull request"

[quick_actions.acp_options]
model = "deep"
effort = "high"
```

These choices apply only to chats started by the quick action and never change
your remembered choices. If the agent no longer offers a configured choice, the
chat starts without it and lets you know.

## Disable workspaces

Workspaces are enabled by default. To disable them on this Forge, set
`enabled = false` in the existing `[workspaces]` section of `config.toml`, or
add the section if it is missing. Restart Forge for the change to take effect.

```toml
[workspaces]
enabled = false
```

Forge hides workspace actions and settings, stops offering workspace and
agent tools over MCP, and cannot launch or reconnect to agents or terminals
locally or through a fleet host or devbox. The [app mode](#app-modes)
preference only controls visibility and cannot override this setting.

Existing worktrees, agent definitions, and quick actions are preserved.
Detached sessions can keep running outside Forge. Stop those separately if
needed. To restore workspace access, remove the setting or set it to
`true` in the file and restart Forge.

## Where new workspaces run

`workspaces.default_execution_target` names the machine where workspaces
created from this Forge's UI run. Leave it empty to create workspaces on this
Forge. It accepts a fleet member's HTTPS origin or node ID, or `devbox:<id>`
for a connected devbox:

```toml
[workspaces]
default_execution_target = "https://build-b.example.test"
```

Naming this Forge itself creates workspaces locally. If the named machine is
unavailable, Forge never falls back to this Forge; instead, the page offers the
machines that are available. See
[Choose where new workspaces run](federated-fleet.md#choose-where-new-workspaces-run).

### Adopting external agents

By default, Forge tracks only workspaces you create inside Forge. To have Forge
adopt an agent you started in an external terminal (including Herdr panes) or a
T3 Code thread once its Git worktree holds the head of an open pull request,
turn on **Settings → Workspaces → Adopt agents started outside Forge**, or
enable `adopt_external_agents`:

```toml
[workspaces]
adopt_external_agents = true
```

Deleting an adopted workspace removes only the Forge record and leaves the
worktree, branch, and running agent intact. The exception is a T3 Code thread:
deleting its workspace stops and settles the thread, as it does for a thread
started from Forge. See
[Continue an agent you started elsewhere](workflows/workspaces.md#continue-an-agent-you-started-elsewhere)
for supported clients, `PATH` requirements, and session continuation rules.

## Workspace terminals and tmux

Workspace terminals and agent sessions run on a dedicated tmux server using the
`kenn-forge` socket, so busy Forge sessions do not contend with your personal
tmux server. To inspect or attach from a regular terminal:

```sh
tmux -L kenn-forge ls
tmux -L kenn-forge attach-session -E -t <session>
```

Processes inside the workspace can read the session environment. Passing `-E`
keeps your shell's variables out of that environment, and if you widened tmux's
`update-environment`, it keeps out any exported provider tokens too.

To pick a different socket or wrap the launch, set `[tmux] command`. Forge uses
the configured command line verbatim:

```toml
[tmux]
command = ["tmux", "-L", "kenn-forge"]
```

Wrapper commands run with a minimal non-secret environment because the tmux
server permanently retains the environment it starts with. Pass any custom data
a wrapper needs as command-line arguments rather than environment variables.
For the same reason, provider `token_env` names cannot reuse standard terminal
variables such as `EDITOR` or `PATH`, and configuration validation rejects the
collision.

Sessions started by older versions that used the default tmux server keep
running there after an upgrade, though Forge no longer sees them. Reattach or
clean them up with plain `tmux ls` and `tmux kill-session`.

### Rex workspaces

On a host with a running [Rex](https://www.superlogical.com/rex/docs) 1.0.1 or
later server, new workspaces can run their terminals in Rex. Each workspace gets
one Rex session, named after its repository and pull request, issue, or branch.
The workspace shell, each shell tab, and each terminal agent is a named window
in that session, so the Rex apps show the same tabs as Forge.

Choose **Settings → Workspaces → Terminal multiplexer → Rex**, or run:

```sh
kenn-forge terminal use rex
```

Forge finds your account's Rex server and switches only when that server can
run workspaces. If it cannot, Forge says what to fix, such as starting the
server with `rex server start`. `kenn-forge terminal status` reports the same
check. Add `--json` to either command for scripts and agents.

The switch takes effect without a restart and applies to new workspaces, while
existing workspaces keep the multiplexer they were created with. A remote
workspace follows the setting on the machine that runs it. In **Settings →
Workspaces → Workspace machines**, Forge marks each machine that uses Rex and
flags any machine whose Rex server is down.

To use a Rex server other than your account's own, enter its socket under
**Rex socket**, pass `--rex-endpoint`, or set it in `config.toml`:

```toml
[terminal]
backend = "rex"
rex_endpoint = "/run/user/1000/rex/server.sock"
```

The Rex server must run on the same machine as the workspace.

Browser tabs and Rex apps share each terminal. While Forge restarts, your
shells and terminal agents keep running in Rex, and their tabs reconnect
afterwards. If the connection to Rex drops or the Rex server stops, open tabs
show an unreachable or reconnecting notice instead of a stale terminal, and
Forge reconnects on its own when Rex returns.

If the Rex server itself restarts (for example, during a Rex upgrade), Rex
brings an agent's terminal back as a plain shell. Forge detects the restart,
closes that restored shell, and resumes the saved agent conversation right
away. Forge does not restart, and open panes stay in place; agents without a
saved conversation are cleared, and shell tabs reattach.

Rex accepts UTF-8 input. Programs that use legacy byte-encoded mouse
coordinates can misread clicks in larger terminals.

Deleting a workspace closes its whole Rex session, including windows added in
a Rex app. If Forge cannot reach or identify the session, deletion keeps the
workspace so you can retry. Force deletion removes the workspace and leaves any
remaining session for you to close in Rex.

Run `kenn-forge terminal use tmux` to return new workspaces to tmux. Keep Rex
running for workspaces that already use it.

### Stopping idle workspaces

Without tmux, such as on Windows, each workspace's agents and shells keep
running until you delete the workspace, holding their consoles. Sessions that
run in tmux or Rex are never stopped this way. To stop them in
workspaces nobody has looked at for a set number of hours, choose **Settings →
Workspaces → Stop idle sessions after**, or configure an idle timeout:

```toml
[workspaces]
idle_runtime_stop_hours = 12
```

A workspace counts as in use while its page is open in a visible browser tab
and whenever someone types into one of its terminals or chats from any client.
An agent stops once it has finished its turn or is waiting on an approval or an
answer, provided it can resume its conversation and has no pending background
work or scheduled wakeups. Background commands from a Claude turn you interrupted
with Esc don't count and may be stopped. Any pending approval or question is lost; ask again
after it resumes. A working agent, a terminal agent that was never prompted, and chat agents started before you upgraded Forge keep running, as do
command sessions and terminals in project worktrees. Shell tabs stop as well,
along with anything running in them. The workspace terminal stops unless a
terminal is connected to it and starts a fresh shell when opened. Because Forge
learns that a terminal agent finished its turn or resumed a conversation from
the agent's activity hooks, an agent without those hooks keeps running.

Opening the workspace page resumes each stopped agent's conversation and starts
fresh shells. A stopped chat displays its conversation right away and restarts
its agent when you send a message. A runtime used only from a non-browser
client waits for the page to show before resuming. Forge's tools report a
stopped runtime as `parked`. Idle time carries across Forge restarts, and a
restart relaunches nothing that stopped. Turning the setting on starts every
workspace's clock at that moment. Turning it off hands stopped agents and chats
back to normal recovery, and stopped shell tabs show as errored, as after a
reboot. The default value, `0`, never stops idle runtimes.

## Docs folders

Register local Markdown folders from the CLI:

```sh
kenn-forge docs add-folder --name Notes ~/notes
kenn-forge docs list-folders
kenn-forge docs remove-folder notes
```

The equivalent TOML configuration is:

```toml
[[doc_folders]]
id = "notes"
name = "Notes"
path = "/Users/you/notes"
daemon = "kata-main"
```

`daemon` is optional. Set it when task links in that folder always belong to
one Kata daemon.

## Kata daemons and repository mappings

Forge reads Kata daemon definitions from `$KATA_HOME/config.toml`, or from
`~/.kata/config.toml` when `KATA_HOME` is unset. Daemon credentials and URLs
stay in Kata's catalog rather than in Forge configuration. Without a catalog
file, or with one that lists no daemons, Forge uses the Kata running on this
computer on its default storage, named `local`. The local fallback and `local = true` entries find the running Kata through
its runtime directory, which follows `KATA_HOME` and `KATA_DB` when set and
ignores `KATA_DSN` and `[storage].dsn`.

To see which repository each Kata project uses for workspace creation, open
**Settings → Kata mappings**. Automatic matching resolves tracked repositories
and registered local projects whose `.kata.toml` matches the Kata project name
(shown as **Local project** with their path). When automatic matching does not
pick the right configured repository, add a manual mapping:

```toml
[[kata_projects]]
daemon_id = "kata-main"
project_uid = "widgets"
provider = "github"
platform_host = "github.com"
repo_path = "acme/widgets"
```

`daemon_id` scopes the mapping to one daemon; omit it only when the mapping
should apply to the same project UID on every daemon. Pick an exact repository
identity available in Settings. That repository can come from a configured
pattern, a tracked repository, or a registered project, but the mapping itself
cannot contain a glob.

## Remote client

To point API commands and `mcp serve` at another Forge daemon, add a `[remote]`
table or [save or remove it from the CLI](commands.md#save-a-remote-server).
Only those commands use the remote; daemon startup, service management, and
`mcp status` stay local.

```toml
[remote]
url = "https://forge.example.test/forge"
token_file = "forge.token"
```

Set `url` to the server's HTTP or HTTPS base URL, including its path prefix,
and leave out `/api/v1`, `/mcp`, user information, queries, and fragments.
Forge refuses redirects, and it accepts plain HTTP only for a loopback address
or when you set `allow_insecure = true`. Anyone who can observe a plain HTTP
connection can read the token.

For a self-signed server or a private certificate authority, set `certificate`
to the full PEM text of one or more X.509 certificates. Use a triple-quoted
multiline string in TOML, or escape line breaks as `\n` in JSON. `certificate`
requires an HTTPS `url` and accepts only certificates; Forge rejects private
keys. When you set `certificate`, Forge trusts only those certificates for this
connection instead of the system trust store, checks the server name, and
requires TLS 1.2 or later. To use the system trust store, omit `certificate`.

You can configure at most one of the following credential sources, or leave all
of them unset.

| Setting | Value |
| --- | --- |
| `token_env` | Name of an environment variable containing the bearer token. |
| `token_file` | Private token file. Relative paths start at the config directory. |
| `token` | Literal bearer token stored in plaintext in the config file. |
| `credential_provider` | Argument array for an executable that issues tokens. |

### Renewable credentials

To issue tokens with an external helper executable, set `credential_provider`
to its command and arguments:

```toml
[remote]
url = "https://forge.example.test"
credential_provider = ["forge-credential", "issue"]
```

Forge runs your helper directly with no shell, so it performs no shell
expansion. The helper inherits your environment, including any secrets in it;
use a trusted executable and keep secrets out of its arguments. When Forge
requests a token, it writes one JSON line to the helper's stdin with the
configured server URL in `endpoint`:

```json
{"version":1,"endpoint":"https://forge.example.test"}
```

Your helper writes one JSON object to stdout and exits with code 0. It can
include an optional `expires_at` field as an RFC3339 timestamp:

```json
{"version":1,"token":"example-token","expires_at":"2030-01-01T12:00:00Z"}
```

Your helper can signal a failure to Forge by exiting with code 1 for a
transient failure or code 2 for a configuration error. Forge caps helper stdout
at 16 KiB and gives each run up to 60 seconds to finish.

When the helper includes `expires_at`, the token is due for renewal starting
shortly before expiry, and Forge renews it on the next request rather than in
the background; without an expiry, the token lasts for the client session.
Requests that need a token at the same time share one renewal. If one request
is canceled or times out, only that request stops waiting, and the renewal
continues for the others. If the server returns a 401, Forge discards only the
token lease the server rejected, returns the 401 error to the caller, and gets
a new token for the next call without replaying the failed request.

## Server and storage

```toml
sync_interval = "5m"
host = "127.0.0.1"
port = 8091
base_path = "/"
```

- `sync_interval` sets how often Forge refreshes providers. **Settings → Sync
  → Sync every** writes it; restart Forge to apply it.
- When you follow more than 100 repositories from one GitHub account or
  organization, Forge checks for new pushes, issues, pull requests, and comments
  across the account each sync. If GitHub can’t report changes, Forge reads
  repositories individually as spare requests allow, starting with the ones
  it read least recently. New releases can take up to a
  day to appear. Deleted issues and a deleted latest stable release can take up
  to a day to disappear. Other deleted releases, including prereleases, can take
  more than a day when few requests are spare. In repositories with no new
  activity, Forge refreshes checks on pull requests with no edits for a day only
  when requests are spare, starting with the pull request it read least recently.
  Open a pull request or refresh a repository to check it right away.
  When you add more than 100 repositories at once with one account and token,
  Forge lists open issues and pull requests first. Open one to load its details.
  Forge fetches comments, reviews, and checks for the rest over about a day,
  or longer if new activity uses up the hourly request budget.
- After a restart, accounts with rate tracking resume their schedule from their
  oldest healthy live repository's successful sync plus `sync_interval`, while
  overdue accounts and failed or never-synced repositories refresh at startup.
- `host` and `port` set the listener address and port.
- `base_path` adds a URL prefix behind a reverse proxy. It cannot start with
  `api`, `healthz`, or `livez`, which Forge serves at the root.
- `data_dir` moves app data while leaving config under `KENN_FORGE_HOME`. `~` is
  your home folder, and a relative path starts at the config file's real folder,
  after following any links. Earlier versions resolved both from the folder Forge
  started in. To keep that database, set `data_dir` to its full path there.

For a trusted reverse proxy or a larger SSE replay window:

```toml
allowed_hosts = ["forge.example.com", "proxy.example.com:8091"]
trust_reverse_proxy = true
sse_buffer_size = 256
```

`allowed_hosts` accepts exact host and port values, and a trusted proxy must
present accepted direct and forwarded hosts. `sse_buffer_size` defaults to 256
and accepts values from 16 through 16384.

If your reverse proxy preserves the browser's original `Host` header, keep
forwarded-host trust disabled:

```toml
allowed_hosts = ["build-a.<tailnet>.ts.net"]
trust_reverse_proxy = false
```

In this mode, Forge validates the raw `Host` value and ignores forwarded-host
headers. That is the simpler choice for a private Caddy or Tailscale proxy that
does not rewrite `Host`.

Set `trust_reverse_proxy = true` only when every browser request comes through
a trusted proxy that supplies an accepted `Forwarded` or `X-Forwarded-Host`
value; Forge rejects direct browser requests that lack that forwarded
authority. Host validation does not consume a forwarded scheme. Configure HTTPS
at the proxy and use HTTPS origins for federation.

### Tailscale Serve access

When you publish Forge with Tailscale Serve, allowed Tailscale logins open it
without a token. API authentication must stay on or Forge refuses to start, and
other clients still need the token:

```toml
[api]
require_auth = true

[api.tailscale_serve]
enabled = true
allowed_users = ["you@example.com"]
app_capability = "example.com/cap/forge"
```

Tagged devices such as CI runners send no login, so `allowed_users` cannot
admit them. Instead, set `app_capability` to a capability granted in your
tailnet policy. Anyone holding that capability gets full Forge access, the same
as an allowed login. Enabled mode requires `allowed_users`, `app_capability`,
or both, and you must restart Forge after changing either.
`kenn-forge fleet setup hub --tailscale` fills in the logins and preserves any
`app_capability` you added. For the tailnet grant and the Serve command, see
the [fleet guide](federated-fleet.md#set-up-the-hub).

### MCP companion

The MCP companion starts by default on Forge's own port when `host` is a
loopback IP, `mcp.enabled` and `mcp.port` are omitted, and Forge is not an
execution worker. Loopback IP hosts include `127.0.0.1`; other hosts, such as
`0.0.0.0` or a tailnet IP, require `enabled = true`. To turn the companion off:

```toml
[mcp]
enabled = false
```

With `enabled = true` and no `port`, MCP also uses Forge's own port. To run a
separate loopback listener, set `port`. A saved `port` with `enabled` omitted
keeps MCP off. Older versions dropped explicit `false` values on save. Set
`enabled = false` again to preserve an earlier opt-out.

The sessionless Streamable HTTP endpoint is
`http://127.0.0.1:<resolved-port>/mcp`, and authentication follows
`[api].require_auth`. Full diff files use a request-based least-recently-used
cache whose size `diff_cache_mb` defaults to 128 MiB. Changing the MCP listener
or cache requires a daemon restart. When `host` is not loopback, the companion
stays on `127.0.0.1`; clients on other machines use `/mcp` on the main port
with the daemon bearer token instead. For details, including a token that only
reads pull requests and issues, see [Kenn Forge MCP](kenn-forge-mcp.md).

## Pull request stacks

```toml
[pull_requests]
prefer_github_native_stacks = true
allow_mid_stack_merges = false
```

By default, Forge reads GitHub's own stack membership, so a stack created with
`gh stack` shows **Merge stack** or **Enqueue stack** on its top pull request,
and that single action lands every unmerged pull request below it. To detect
stacks from branch relationships alone, set
`prefer_github_native_stacks = false`; Forge also falls back to branch
relationships when GitHub's stack data is unusable. Forge never creates or
reorders stacks. For stacks Forge infers from branches, it blocks mid-stack
merges by default.

## Usage reporting

Forge can send general, anonymous usage telemetry. Unless you opt in or set
`TELEMETRY_ENABLED=1`, telemetry is off. Development builds never send it.

Even after you opt in, any of `KENN_FORGE_TELEMETRY_ENABLED=0`,
`TELEMETRY_ENABLED=0`, `DO_NOT_TRACK=1`, or `CI` turns it off. Restart the
daemon after changing these variables.

## Kenn app notice

Forge mentions the Kenn app private beta once per data directory. The notice
appears as a line on stderr after `kenn-forge daemon start` or
`kenn-forge daemon restart` succeeds in a terminal, or as a banner in the web UI,
whichever comes first. The banner appears only in a browser on the daemon's own
machine. People who already have the Kenn app never see it: Forge checks for the
`Kenn` folder that the app creates in your user config directory. The file
`kenn-app-notice-seen` in the data directory records that it was shown.

If you turned on [usage reporting](#usage-reporting), Forge reports that the
banner was shown and that its link was clicked, with no other details about the
notice. Otherwise it reports nothing. The terminal line never reports anything.
The signup link itself tells kenn.io that the visitor came from Forge.

To never show it, set `disable_promo = true` at the top of `config.toml` or
`KENN_NO_PROMO=1` in the environment of the daemon and your shell.

## Container startup

Build a local image from the repository root:

```sh
docker build -t kenn-forge:local .
```

The image runs `kenn-forge serve` directly as uid and gid 1000. It is built on
[distroless](https://github.com/GoogleContainerTools/distroless) Debian 13 and
has no package manager. For workspace terminals it includes Git, tmux, the
OpenSSH client, Bash, and basic text and file tools such as `ls`, `grep`,
`sed`, and `less`.

Run `docker buildx bake --print oci` to inspect the release targets without
building an image. The `oci-amd64` and `oci-arm64` targets inherit the same
Dockerfile from `image`. Each writes a Linux archive named `<arch>.oci.tar`
under `OCI_OUTPUT_DIR` (default `./dist`) when built.

The external release pipeline handles publication. Before building, verify
that the checkout matches the release tag in `VERSION` and its full 40-character
commit SHA in `REVISION`. Set `COMMIT` to that SHA or its first eight characters.
With a full `COMMIT`, you can omit `REVISION`. Use an RFC3339 `BUILD_DATE`
and let `OCI_VERSION` default to the tag without its leading `v`.

Persist `/home/forge` so configuration, repositories, and the automatically
minted bearer token survive container replacement. Bind-mounted directories
must be writable by uid 1000, while a Docker named volume inherits the image
ownership.

For browser access from outside the Docker host, put an HTTPS reverse proxy in
front of Forge and keep the direct HTTP port private. This example publishes
the port only on host loopback and assumes the proxy runs on the Docker host:

```sh
docker run -d --name forge \
  -p 127.0.0.1:8091:8091 \
  -v forge-home:/home/forge \
  -e KENN_FORGE_ALLOWED_HOSTS=127.0.0.1:8091,forge.example \
  -e KENN_FORGE_TRUST_REVERSE_PROXY=true \
  kenn-forge:local
```

Configure the proxy to terminate HTTPS for `forge.example`, forward to
`127.0.0.1:8091`, and send the original public authority in `X-Forwarded-Host`
or `Forwarded`. For example, this Caddy site requires a hostname with a trusted
certificate:

```caddyfile
forge.example {
    reverse_proxy 127.0.0.1:8091 {
        header_up X-Forwarded-Host {http.request.host}
    }
}
```

Include both the backend and public authorities in the allowlist because Forge
checks both the raw `Host` and the forwarded public host. If the proxy runs in
another container, connect it to Forge over a private Docker network and do not
publish Forge's port to host interfaces.

To sign in, read the login token with
`docker exec forge cat /home/forge/.kenn/forge/auth_token`, then open
`https://forge.example/?auth_token=<token>` through the proxy. Do not open the
token-bearing URL over the direct HTTP listener, and keep the token out of
proxy access logs. The persisted token file stays private with mode 0600. The
image defaults to an authenticated `0.0.0.0:8091` listener. Wildcard listeners
require API authentication, while existing specific-address configurations keep
their behavior. Declare every external and backend `Host` authority you use.

Startup settings accept these environment variables:

| Variable | Setting |
| --- | --- |
| `KENN_FORGE_HOST` | Listen IP |
| `KENN_FORGE_PORT` | Listen port, 1–65535 |
| `KENN_FORGE_ALLOWED_HOSTS` | Comma-separated exact Host authorities; empty clears the list |
| `KENN_FORGE_REQUIRE_AUTH` | Require bearer authentication |
| `KENN_FORGE_TRUST_REVERSE_PROXY` | Validate forwarded Host as well as backend Host |
| `KENN_FORGE_ROBOREV_ENDPOINT` | Absolute HTTP(S) URL of a separate Roborev service |
| `KENN_FORGE_ROBOREV_AUTH_KEY` | Native Roborev key: exactly 64 lowercase hex characters; requires an explicit endpoint |
| `KENN_FORGE_DATA_DIR` | Data directory |
| `KENN_FORGE_HOME` | Configuration/discovery home |

`serve --host` and `--port` override environment values. Precedence runs from
flags to environment variables, then TOML, then defaults. Invalid winning
values stop startup, and malformed TOML still fails. Runtime overrides survive
file reloads and stay outside the saved TOML, so changing settings does not
write deployment values into the file. Startup logs report the effective
settings and where each one came from.

The image's health check runs `kenn-forge healthcheck`, which probes `/healthz`
on IPv4 loopback using `KENN_FORGE_PORT` and a matching forwarded `Host`,
including in trusted-proxy mode. If you choose a specific host or an IPv6-only
bind, or override the port with a flag or TOML, pass the same address in your
own Docker health check. The image has no `curl`:

```yaml
healthcheck:
  test: ["CMD", "kenn-forge", "healthcheck", "--host", "::1", "--port", "9000"]
```

`/livez` reports process liveness, and `/healthz` reports application readiness.

Run Roborev as a separate service and set its endpoint above.

### Add agent CLIs to the container

The image runs agent CLIs that are Linux binaries for glibc. It has no `curl`,
`tar`, Node.js, or Python, so install them from another container or in a
derived image.

To install a CLI that ships as a single binary, run its installer in a Debian
container that shares Forge's home volume. For example, for Claude Code:

```sh
docker run --rm -v forge-home:/home/forge -w /home/forge debian:trixie-slim sh -ec '
  apt-get update && apt-get install -y --no-install-recommends ca-certificates curl
  useradd --uid 1000 --home-dir /home/forge forge
  su forge -c "curl -fsSL https://claude.ai/install.sh | bash"
'
```

Forge finds it in `/home/forge/.local/bin` and keeps it when you replace the
container.

For a CLI that needs Node.js, build a derived image and copy both from a Node.js
image based on Debian 13:

```dockerfile
FROM node:26-trixie-slim AS agents
RUN npm install --global @openai/codex

FROM kenn-forge:local
COPY --from=agents /usr/local/ /usr/local/
```

To add Debian packages, install them in a Debian 13 image and copy
`/usr/local/bin/kenn-forge` into it from the Forge image. Install `git`,
`openssh-client`, and `tmux` there too.
