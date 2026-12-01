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

On Linux, macOS, and Windows, extract the archive and move `kenn-forge` or
`kenn-forge.exe` into a directory on your `PATH`.

For phones and tablets, the Android APK installs a client app that connects to
a Forge server you already run. Install the APK, open the app, and enter the
server's full URL along with its auth token if the server requires one.

If the Releases page has no published version, build from source instead.

## Build from source

To build from source, you need Go 1.27.4+ and [Bun](https://bun.sh/).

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

If you use GitHub, an authenticated GitHub CLI gives you the shortest setup
path:

```sh
gh auth login
kenn-forge daemon start
```

When you want foreground logs for development or diagnosis, run
`kenn-forge serve` instead.

Open `http://127.0.0.1:8091` in your browser. Forge creates
`~/.kenn/forge/config.toml` on first run.

## Complete first-run setup

The setup flow takes you to a synced pull request and, on a host with Git and
tmux, a working local workspace.

<figure class="workflow-shot">
  <img class="workflow-shot__image workflow-shot__image--light" src="assets/generated/first-run-light.svg" alt="Forge code forge readiness step in light mode">
  <img class="workflow-shot__image workflow-shot__image--dark" src="assets/generated/first-run-dark.svg" alt="Forge code forge readiness step in dark mode">
  <figcaption>First run accepts a GitHub token or CLI session. Configure GitHub opens Settings.</figcaption>
</figure>

1. **Connect a code forge.** Continue with an authenticated GitHub CLI or
   `KENN_FORGE_GITHUB_TOKEN`, or select **Configure GitHub** to open
   **Settings**. Other provider buttons open **Settings** for that provider or
   host.
2. **Choose repositories.** On GitHub, pick from the repositories Forge
   discovers. For other providers, add repositories in the **Repositories**
   panel in **Settings**.
3. **Run the first sync.** Forge loads pull requests, issues, and activity for
   your configured repositories.
4. **Open a pull request.** Pick an open item from the synced list.
5. **Start a workspace.** Create a local worktree and open its working session.

You can leave setup at any time and come back later. Forge resumes unfinished
setup after you return to a provider view.

If GitHub discovery misses a repository you want, open **Settings →
Repositories**. For another provider, select its host and repository pattern
there once its credential is available to the daemon.

The Windows release supports the dashboard and provider actions. Local
workspace sessions require Git and tmux on a Unix-like host. Use WSL or a
remote Unix-like Forge host for that step.

## Use the main views

- [**Activity**](workflows/activity.md). Scan recent cross-repository changes.
- [**PRs**](workflows/code-reviewer.md) and **Queues**. Review discussion, diffs, CI, merge queues, and merge state.
- [**Issues**](workflows/issue-triager.md). Triage, comment, change state, or create a workspace.
- [**Repos**](workflows/repositories.md). Track security vulnerabilities and browse configured source, refs, and file history.
- [**Workspaces**](workflows/workspaces.md). Run ACP agent chats, durable tmux terminals, and one-click quick actions.
- [**Worklists**](workflows/worklists.md). Work through agent-ranked pull requests and issues.
- [**Docs**](workflows/docs.md). Read and edit registered Markdown folders.
- [**Settings**](settings.md). Manage repositories, agents, quick actions, modes, and app preferences.

Press `?` to see keyboard shortcuts for the current view.

On a phone (or in the Android app), open `/m` for Activity, PRs, Issues,
Worklists, and Workspaces in a touch-first layout. Docs and Kata-linked task
detail remain desktop-first.

## Connect your coding agents

Run one command to install lifecycle hooks for Claude Code and Codex and
register Forge's [MCP companion](kenn-forge-mcp.md) when the daemon is running:

```sh
kenn-forge agent setup
```

Verify the setup with `kenn-forge agent setup --check`, or connect any stdio
MCP client directly to the running daemon with `kenn-forge mcp serve`.

## Set up credentials manually

Most GitHub users can skip this section. Use it when the GitHub CLI is not
available, or when you connect another provider or host.

To pass a GitHub token directly:

```sh
export KENN_FORGE_GITHUB_TOKEN=ghp_your_token_here
kenn-forge daemon start
```

In PowerShell:

```powershell
$env:KENN_FORGE_GITHUB_TOKEN = 'ghp_your_token_here'
kenn-forge.exe daemon start
```

For another provider or host, set its token environment variable before
starting Forge. If you prefer `token_env` or `token_file`, start Forge once to
create `~/.kenn/forge/config.toml`, edit the file, and restart. **Settings**
chooses provider hosts and repository patterns, and does not store credentials.
See [Configuration](configuration.md#credentials) for details.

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

Kata has no top-level mode. Once Forge finds a Kata daemon in
`$KATA_HOME/config.toml` or `~/.kata/config.toml`, you can link Kata issues
from pull requests, provider issues, and local workspaces, or pick a Kata issue
in the **New workspace** dialog. Remote fleet workspaces do not show Kata
controls.

See [Integrations](integrations.md) for Roborev endpoints, Kata repository
mappings, and Docs folder bindings.

When you are ready for more, continue with [daily workflows](workflows.md) or
the [configuration reference](configuration.md).
