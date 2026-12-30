<p align="center">
  <img src="https://forge.kenn.io/favicon.svg" width="160" height="160" alt="kenn-forge logo">
</p>

<h1 align="center">kenn-forge</h1>

<p align="center">
  <a href="https://go.dev"><img src="https://img.shields.io/badge/Go-1.27.5+-00ADD8?logo=go" alt="Go 1.27.5+"></a>
  <a href="https://github.com/kenn-io/forge/blob/main/LICENSE"><img src="https://img.shields.io/badge/License-MIT-yellow.svg" alt="License: MIT"></a>
  <a href="https://forge.kenn.io"><img src="https://img.shields.io/badge/Docs-forge.kenn.io-blue" alt="Docs"></a>
  <a href="https://discord.gg/nEB7VaAnU9"><img src="https://img.shields.io/badge/Discord-Join-5865F2?logo=discord&amp;logoColor=white" alt="Discord"></a>
</p>

<p align="center">
  <a href="https://forge.kenn.io/docs/">Documentation</a> ·
  <a href="https://forge.kenn.io/docs/quickstart/">Setup Guide</a> ·
  <a href="https://forge.kenn.io/guide/">Guide to Forge</a>
</p>

**An integrated agent workspace with local-first code forge sync.**

kenn-forge pairs isolated Git worktrees for coding agents (native ACP chats,
embedded T3 Code threads, and durable tmux or Rex terminals) with a local SQLite
mirror of your pull requests, issues, diffs, merge queues, security alerts, and
activity across GitHub, GitLab, Forgejo, Gitea, and Bitbucket, served from one
binary.

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://forge.kenn.io/docs/assets/generated/maintainer-overview-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="https://forge.kenn.io/docs/assets/generated/maintainer-overview-light.svg">
    <img src="https://forge.kenn.io/docs/assets/generated/maintainer-overview-light.svg" alt="kenn-forge Activity with a selected pull request, live workspace, and coding-agent session">
  </picture>
  <br>
  <sub>Activity keeps the selected pull request beside its live workspace and coding-agent session.</sub>
</p>

Start with the [Guide to Forge](https://forge.kenn.io/guide/) or the
[user documentation](https://github.com/kenn-io/forge/blob/main/docs/index.md) for setup and workflows.

## What you can do

- **Triage across repositories.** Follow activity, pull requests, issues, and
  merge queues across repositories and provider hosts (GitHub, GitLab, Forgejo,
  Gitea, and Bitbucket).
- **Review pull requests and merge requests.** Work with discussion, inline
  diffs, hover link previews, CI context, stacked-PR awareness, and bulk actions.
- **Run coding agents in worktrees.** Give Claude Code, Codex, Antigravity, Pi,
  T3 Code, or a custom CLI its own worktree-backed workspace, with ACP or
  embedded T3 Code chats, durable tmux or Rex sessions, one-click quick actions,
  and external-agent adoption.
- **Connect agents to your backlog.** Share synced backlog data and workspace
  handoff over HTTP MCP or the `kenn-forge mcp serve` stdio relay, and step
  through agent-built Worklists.
- **Track vulnerabilities.** See repository Dependabot vulnerabilities and CVEs
  alongside the repository source browser.
- **Work with reviews, tasks, and notes.** Read and respond to local and
  `roborev-ci` Roborev reviews, link Kata tasks, and edit registered local
  Markdown folders.
- **Scale across machines.** Use a federated hub-and-spoke fleet or remote Linux
  devboxes, and supervise workspaces and worklists from a phone or the Android
  app.

Provider capabilities vary. kenn-forge shows unsupported actions as unavailable.

## Installation

Download the archive for your system from
[GitHub Releases](https://github.com/kenn-io/forge/releases). Releases
include a `SHA256SUMS` file.

| System | Architecture | Archive |
| --- | --- | --- |
| Linux | x86-64 | `forge_<version>_linux_amd64.tar.gz` |
| Linux | ARM64 | `forge_<version>_linux_arm64.tar.gz` |
| macOS | Intel | `forge_<version>_darwin_amd64.tar.gz` |
| macOS | Apple silicon | `forge_<version>_darwin_arm64.tar.gz` |
| Windows | x86-64 | `forge_<version>_windows_amd64.zip` |
| Windows | ARM64 | `forge_<version>_windows_arm64.zip` |
| Android | Universal | `forge_<version>_android.apk` |

For Windows archive upgrades, follow the
[upgrade steps](https://github.com/kenn-io/forge/blob/main/docs/quickstart.md#install-a-release). For a first installation
from an archive on Windows, or an archive installation on Linux or macOS,
extract the archive and move `kenn-forge` or `kenn-forge.exe` to a directory on
your `PATH`.

You can also install the binary from [PyPI](https://pypi.org/project/kenn-forge/).

```sh
uv tool install kenn-forge   # or: pip install kenn-forge
```

The Android APK installs a client app for phones and tablets that connects to a
Forge server you already run. Install the APK, then scan the QR code in
**Settings → Mobile app** with your phone's camera (or enter the server's full
URL and its auth token manually) and tap **Connect**. On subsequent launches,
the app opens your saved connection automatically.

Build the current source when no release is published:

```sh
git clone https://github.com/kenn-io/forge.git kenn-forge
cd kenn-forge
make install
```

Source builds require Go 1.27.5+ and [Bun](https://bun.sh/).

Kenn Forge works on its own, and even better with the Kenn app, which is free
and adds session history, persistent tasks, and background commit review to your
coding agents. [Join the private beta](https://kenn.io/#waitlist).

## Start

GitHub users can reuse an authenticated GitHub CLI session:

```sh
gh auth login
kenn-forge daemon start
```

Open `http://127.0.0.1:8091`. First-run setup lets you start with local
repositories right away or connect a code forge, add repositories, run the
first sync, and open a pull request.

Use `kenn-forge serve` when you want the server attached to the foreground for
development or diagnosis.

Connect GitHub, GitLab, Forgejo, or Gitea accounts from first-run setup or
**Settings → Accounts**, and select repositories in **Settings → Repositories**.
GitLab, Forgejo, and Gitea hosts also reuse an authenticated `glab` or `fj`
session. Configure explicit credentials through environment variables or
`~/.kenn/forge/config.toml`; see [Configuration](https://github.com/kenn-io/forge/blob/main/docs/configuration.md).

For Docker or Umbrel, use the [local image and startup settings](https://github.com/kenn-io/forge/blob/main/docs/configuration.md#container-startup).

Local workspaces require Git and tmux (or [Rex](https://github.com/kenn-io/forge/blob/main/docs/configuration.md#rex-workspaces))
on a Unix-like host. The Windows release supports the dashboard and provider
actions. Use WSL or a remote Unix-like kenn-forge host when you need workspace
sessions.

## GitHub CLI shim

A `gh` symlink to `kenn-forge` (or `kenn-forge gh ...`) is an opt-in stand-in
for `gh` that answers piped `gh pr list`, `gh pr view <number>`, and `gh issue
view <number>` JSON queries from synced Forge data and passes everything else
to the real `gh`. See the [GitHub CLI shim guide](https://github.com/kenn-io/forge/blob/main/docs/gh-shim.md) for setup,
supported queries, and debug logging.

## Documentation

- [Quick Start](https://github.com/kenn-io/forge/blob/main/docs/quickstart.md)
- [Workflows](https://github.com/kenn-io/forge/blob/main/docs/workflows.md)
- [Devboxes](https://github.com/kenn-io/forge/blob/main/docs/devboxes.md)
- [Federated fleet](https://github.com/kenn-io/forge/blob/main/docs/federated-fleet.md)
- [Integrations](https://github.com/kenn-io/forge/blob/main/docs/integrations.md)
- [Configuration](https://github.com/kenn-io/forge/blob/main/docs/configuration.md)
- [Commands](https://github.com/kenn-io/forge/blob/main/docs/commands.md)
- [MCP companion](https://github.com/kenn-io/forge/blob/main/docs/kenn-forge-mcp.md)
- [GitHub CLI shim](https://github.com/kenn-io/forge/blob/main/docs/gh-shim.md)
- [Changelog](https://github.com/kenn-io/forge/blob/main/docs/changelog.md)
- [Troubleshooting](https://github.com/kenn-io/forge/blob/main/docs/troubleshooting.md)

kenn-forge is licensed under the [MIT License](https://github.com/kenn-io/forge/blob/main/LICENSE). Copyright (c) 2026
[Kenn Software, Inc.](https://kenn.io). See [NOTICE](https://github.com/kenn-io/forge/blob/main/NOTICE) for earlier
contributor attribution.

## Contributing

We welcome bug reports and feature requests from everyone. To protect our users'
security, we accept pull requests only from trusted collaborators, so please do
not send unsolicited ones. See [CONTRIBUTING.md](https://github.com/kenn-io/forge/blob/main/CONTRIBUTING.md) for how to
report a problem, request a feature, or become a collaborator.
