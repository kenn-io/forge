---
type: Guide
title: "Quick start"
description: "Install Kenn Forge, connect a code forge, and open your first workspace."
generated: { by: antigravity/gemini-4-neon-high, at: "2026-12-16T23:38:52Z" }
---

# Quick start

Install Kenn Forge, connect a code forge, and open your first workspace.

## Install a release

<div class="docs-actions">
  <a class="md-button md-button--primary" data-download-current href="https://github.com/kenn-io/forge/releases">Download latest release</a>
  <a class="md-button" href="https://github.com/kenn-io/forge/releases">All releases</a>
</div>

Download the archive for your system from the table below, or browse
[GitHub Releases](https://github.com/kenn-io/forge/releases). Each release also
includes <a data-download-asset="checksums" href="https://github.com/kenn-io/forge/releases"><code>SHA256SUMS</code></a>.

| System  | Architecture  | Archive                                                                                                                                             |
| ------- | ------------- | --------------------------------------------------------------------------------------------------------------------------------------------------- |
| Linux   | x86-64        | <a data-download-asset="linux-amd64" href="https://github.com/kenn-io/forge/releases"><code>forge\_&lt;version&gt;\_linux_amd64.tar.gz</code></a>   |
| Linux   | ARM64         | <a data-download-asset="linux-arm64" href="https://github.com/kenn-io/forge/releases"><code>forge\_&lt;version&gt;\_linux_arm64.tar.gz</code></a>   |
| macOS   | Intel         | <a data-download-asset="darwin-amd64" href="https://github.com/kenn-io/forge/releases"><code>forge\_&lt;version&gt;\_darwin_amd64.tar.gz</code></a> |
| macOS   | Apple silicon | <a data-download-asset="darwin-arm64" href="https://github.com/kenn-io/forge/releases"><code>forge\_&lt;version&gt;\_darwin_arm64.tar.gz</code></a> |
| Windows | x86-64        | <a data-download-asset="windows-amd64" href="https://github.com/kenn-io/forge/releases"><code>forge\_&lt;version&gt;\_windows_amd64.zip</code></a>  |
| Windows | ARM64         | <a data-download-asset="windows-arm64" href="https://github.com/kenn-io/forge/releases"><code>forge\_&lt;version&gt;\_windows_arm64.zip</code></a>  |
| Android | Universal     | <a data-download-asset="android" href="https://github.com/kenn-io/forge/releases"><code>forge\_&lt;version&gt;\_android.apk</code></a>              |

Before extracting the archive, verify it against `SHA256SUMS` and compare the
printed SHA-256 values.

Linux:

```sh
sha256sum -c SHA256SUMS --ignore-missing
```

macOS:

```sh
shasum -a 256 forge_<version>_darwin_<arch>.tar.gz
grep 'forge_<version>_darwin_<arch>.tar.gz' SHA256SUMS
```

Windows PowerShell:

```powershell
Get-FileHash .\forge_<version>_windows_amd64.zip -Algorithm SHA256
Select-String -Path .\SHA256SUMS -Pattern 'forge_<version>_windows_amd64.zip'
```

When upgrading on Windows, first run `kenn-forge daemon stop` for each running
daemon, passing its `--config` path if it uses a custom configuration, and wait
for each command to finish successfully. Stop any foreground
Forge servers in their terminals. Rename the installed `kenn-forge.exe` to an
unused name. Extract the new archive and move `kenn-forge.exe` into its place.
Run `kenn-forge daemon start` for each daemon you stopped, passing the same
`--config` path for any custom configuration. Restart each foreground server
with its original command, flags, and environment. Delete the renamed file once
nothing is using it; if it is still in use at your next upgrade, choose another
name.

For a first installation on Windows, or an installation on Linux or macOS,
extract the archive and move `kenn-forge` or `kenn-forge.exe` into a directory
on your `PATH`.

For phones and tablets, the Android APK installs a client app that connects to
a Forge server you already run. Install the APK, then scan the QR code in
**Settings → Mobile app** with your phone's camera (or enter the server's full
URL and auth token manually) and tap **Connect**. On subsequent launches, the
app opens your saved connection automatically.

If the Releases page has no published version, build from source instead.

Kenn Forge works on its own, and even better with the Kenn app, which is free
and adds session history, persistent tasks, and background commit review to your
coding agents. [Join the private beta](https://kenn.io/#waitlist).

## Install from PyPI

On Linux, macOS, and Windows, you can install the release binary from
[PyPI](https://pypi.org/project/kenn-forge/) with `uv` or `pip`:

```sh
uv tool install kenn-forge   # or: pip install kenn-forge
```

PyPI has wheels for macOS 14 or newer, glibc-based Linux, and Windows, each
on x86-64 and ARM64. They need Python 3.9 or newer.

Upgrade with the same tool:

```sh
uv tool upgrade kenn-forge   # or: pip install --upgrade kenn-forge
```

## Build from source

To build from source, you need Go 1.27.5+ and [Bun](https://bun.sh/).

```sh
git clone https://github.com/kenn-io/forge.git kenn-forge
cd kenn-forge
make build
```

`make build` embeds the frontend in `./kenn-forge`. To install an optimized
binary, run `make install`.

## Start Forge

The commands below assume `kenn-forge` is on your `PATH`. If you ran
`make build` without `make install`, use `./kenn-forge` instead.

Start the daemon:

```sh
kenn-forge daemon start
```

When you want foreground logs for development or diagnosis, run
`kenn-forge serve` instead.

Open `http://127.0.0.1:8091` in your browser. Forge creates
`~/.kenn/forge/config.toml` on first run.

## Complete first-run setup

Setup can add local repositories and open Workspaces. Connect a code host to
sync pull requests and start a workspace from one.

<figure class="workflow-shot">
  <img class="workflow-shot__image workflow-shot__image--light" src="assets/generated/first-run-light.svg" alt="Forge local repository setup in light mode">
  <img class="workflow-shot__image workflow-shot__image--dark" src="assets/generated/first-run-dark.svg" alt="Forge local repository setup in dark mode">
  <figcaption>First run starts with repositories on this computer.</figcaption>
</figure>

1. **Choose local repositories.** Select the checkouts Forge finds, or add another path. Finish here to open Workspaces without connecting an account; you can also add local repositories later from **Settings → Repositories** (or from **New workspace** when no repositories are configured yet).
2. **Connect a code host.** Choose GitHub, GitLab, Forgejo, or Gitea to add pull requests and reviews. The GitHub and GitLab rows show when `gh` or `glab` is not installed or not signed in, and while no code host is ready, setup offers a copyable prompt to hand setup to a coding agent.
3. **Choose host repositories.** Select the repositories to sync.
4. **Run the first sync.** Forge loads pull requests, issues, and activity.
5. **Open a pull request and start a workspace.** Create a local worktree and open its working session.

If you leave setup unfinished, Forge resumes it when you return to a provider view. Choose **I’ll do this later** to close setup. It stays closed in later browser sessions as long as you’ve added a repository from your computer or a code host.

If GitHub discovery misses a repository, open **Settings → Repositories**.

The Windows release supports the dashboard and provider actions. Local
workspace sessions require Git and tmux (or [Rex](configuration.md#rex-workspaces))
on a Unix-like host. Use WSL or a remote Unix-like Forge host for that step.

## Use the main views

- [**Activity**](workflows/activity.md). Scan recent cross-repository changes.
- [**PRs**](workflows/code-reviewer.md) and **Queues**. Review discussion, diffs, CI, merge queues, and merge state.
- [**Issues**](workflows/issue-triager.md). Triage, comment, change state, or create a workspace.
- [**Repos**](workflows/repositories.md). Track security vulnerabilities and browse configured source, refs, and file history.
- [**Workspaces**](workflows/workspaces.md). Run ACP agent chats, T3 Code threads, durable tmux or Rex terminals, and one-click quick actions.
- [**Worklists**](workflows/worklists.md). Work through agent-ranked pull requests and issues.
- [**Docs**](workflows/docs.md). Read and edit registered Markdown folders.
- [**Settings**](settings.md). Manage repositories, agents, quick actions, modes, and app preferences.

Press `?` to see keyboard shortcuts for the current view.

On a phone (or in the Android app), open `/m` for Activity, PRs, Issues,
Worklists, and Workspaces in a touch-first layout. Docs and Kata-linked task
detail remain desktop-first. To connect the Android app, scan the QR code in
**Settings → Mobile app** with the phone's camera.

On Android, a `kenn://kenn-forge` link tapped in a work-profile app such as
Slack can open Forge in your personal profile when Forge is installed in both
profiles, allowlisted by the profile admin, and enabled under Android's
**Connected work & personal apps**.

## Connect your coding agents

Run one command to install lifecycle hooks for Claude Code and Codex and
register Forge's [MCP companion](kenn-forge-mcp.md) (starting Forge
automatically when it is stopped and MCP is enabled):

```sh
kenn-forge agent setup
```

Verify the setup with `kenn-forge agent setup --check`, or connect any stdio
MCP client directly to the running daemon with `kenn-forge mcp serve`.

## Manage provider accounts

Open **Settings → Accounts** to connect another provider host. Forge also
supports credential environment variables and token files; see
[Configuration](configuration.md#credentials).

## Connect optional integrations

**Docs** stays hidden until you enable it and register a local Markdown folder:

```toml
[modes]
docs = true
```

```sh
kenn-forge docs add-folder --name Notes ~/notes
```

To connect to a Roborev daemon, open **Reviews** in a pull request's workspace.
The default endpoint is `http://127.0.0.1:7373`.

Kata has no top-level mode. Forge uses a local Kata daemon automatically even
when `$KATA_HOME/config.toml` or `~/.kata/config.toml` is absent or lists no
daemons, and also reads any daemons declared there. Once a Kata daemon is available, you can link Kata issues from pull requests, provider
issues, and local workspaces, or pick a Kata issue in the **New workspace**
dialog. Remote fleet workspaces do not show Kata controls.

See [Integrations](integrations.md) for Roborev endpoints, Kata repository
mappings, and Docs folder bindings.

When you are ready for more, continue with [daily workflows](workflows.md) or
the [configuration reference](configuration.md).
