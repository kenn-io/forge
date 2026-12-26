---
type: Guide
title: "Change settings in the app"
description: "Find and change everyday Forge settings in the app."
generated: { by: human:rodboev, at: "2026-12-14T22:36:38Z" }
---

# Change settings in the app

To change everyday Kenn Forge behavior, open the gear in the app header. The
menu groups related settings and includes a search box to jump straight to a
category.

<figure class="workflow-shot">
  <img class="workflow-shot__image workflow-shot__image--light" src="assets/generated/settings-overview-light.svg" alt="Forge Settings with the category menu and repository controls visible in light mode">
  <img class="workflow-shot__image workflow-shot__image--dark" src="assets/generated/settings-overview-dark.svg" alt="Forge Settings with the category menu and repository controls visible in dark mode">
  <figcaption>Settings puts general, repository, workflow, workspace, and system choices in one searchable menu.</figcaption>
</figure>

## What you can change

| Category | What it controls |
| --- | --- |
| Appearance | Choose the color theme and contrast, and show the desktop PR sidebar as two-line rows or as the table Activity uses, with Repo, Author, Item, and When columns and each pull request's status at the end of its Item cell. Sidebars 560px or narrower hide When and shorten Repo and Author to leave room for titles. Narrower sidebars, focus lists, and phone lists use two-line rows. Switches under **Shown in the PR table** hide the repository, author, labels, CI counts, review state, stack position, star, or time from the table. These choices apply only to the browser you set them in. |
| Keyboard | Turn off the `j`, `k`, `h`, `l`, and arrow keys that move through lists and details. This choice applies only to the browser you set it in. |
| Visible modes | Choose which pages appear in the app header. |
| Mobile app | Generate a QR code (`kenn://kenn-forge/connect`) for the Android app from suggested reachable server URLs or a custom address, with an opt-in auth token field (not needed when Tailscale Serve signs you in). |
| Accounts | Connect GitHub, GitLab, Forgejo, and Gitea accounts with a token, add a token for one github.com organization, inspect account readiness, or replace a saved token. On a fleet spoke, this panel links to the hub's Accounts page. |
| Repositories | Import repositories, link to **Add a local repository** to register an existing local checkout or clone one, review untracked repositories you opened by link with one-click Add, refresh tracking globs, choose local clones, and hide repositories from the app. |
| Sync | Choose how often Forge syncs and how much default-branch history it keeps, pause automatic background sync with airplane mode, and adjust the hourly sync budget. |
| Pull requests | Choose whether Forge may merge a pull request from the middle of a detected stack. |
| Detail views and Activity | Set the initial timeline size, the defaults used when Activity opens, and whether Forge checks your provider for notifications. |
| Workspaces | Choose the default workspace machine (local, fleet member, or devbox), issue branch names, when idle sessions stop, whether to adopt agents started outside Forge, the terminal multiplexer (`tmux` or `Rex`), optional Roborev initialization for managed clones, the default right sidebar, ACP fonts, and terminal appearance and retention. |
| Kata mappings | Inspect automatic matches (including local Forge projects matched through `.kata.toml`, shown as **Local project** with their path) and override the repository matched to a Kata project. |
| Workspace agents | Enable agents and edit the command, arguments, and environment used to launch each one. |
| Quick actions | Create one-click agent launches with preset prompts and optional ACP model, mode, or effort choices. Multiple quick actions can share a label when each targets a different agent. |
| Fleet federation | Connect remote Forge hosts and control which sessions they share. |
| Search by meaning | Turn on search by meaning, which finds pull requests and issues from a description. The panel estimates the initial download size, and Forge restarts itself to apply **Turn on** or **Turn off** without interrupting workspaces. If the local model is missing or not running, the panel says why: **Try again** requests another attempt, and **Turn off** stops any download Forge started to replace it. **Turn off** doesn't affect other apps. Results are incomplete until Forge finishes indexing existing pull requests and issues. On a fleet spoke, the hub manages it. |
| MCP companion | Enable or disable the local MCP companion, configure its listener port and diff cache size, and inspect its endpoint. |

Each form saves from its own panel, and you can switch between categories
without losing unfinished edits. Repository actions such as add, refresh, and
remove run when you confirm them.

## Pause automatic sync

To pause automatic background sync after any running update finishes, turn on
**Sync → Airplane mode**. Relay updates, opening an item, and manual **Sync**
still work while it is on. To jump back to the setting later, click
**airplane mode** in the status bar.

Airplane mode defaults to off, and Forge remembers your setting across
restarts. It applies to the Forge instance you are viewing. On a fleet spoke,
it pauses local background refresh, and the hub keeps its own setting. For the
configuration-file option, see [Airplane mode](configuration.md#airplane-mode).

## Settings that apply after a restart

**Sync → Sync every**, **Activity → Notifications**, **MCP companion**, and
**Fleet federation** take effect when Forge restarts. After you save a change
that needs a restart, the panel shows **Restart now**; Settings reconnects once
Forge is back. **Search by meaning** restarts Forge for you, and shows **Restart
now** only when Forge can't restart itself. If the saved settings fail to load
or a configured port is already in use, Forge reports the error and keeps
running. On a fleet spoke, Sync and Notifications belong to the hub, so the row
says they apply after the hub restarts.

Notifications **Off** stops Forge from checking your provider for new
notifications. Notifications already saved stay in Activity, and marking one
read or done still reaches the provider. **Slower** checks every 6 hours.
**Hide notifications** under Activity only filters the feed.

Branch history, branch names, idle session stop, and outside-agent adoption
apply without a restart. The settings API reads branch history from
`activity.default_branch_retention_days` and changes it through
`sync.branch_retention_days`.

## ACP fonts

To set a font family and size for all ACP agent chats, open **Workspaces → ACP**.
The font must be installed on the machine running your browser. If you leave
the family blank, Forge uses the app's default fonts. Terminal appearance has
separate settings.

Forge applies your changes to open ACP chats and saves them in `config.toml`:

```toml
[acp]
font_family = '"MesloLGS NF", monospace'
font_size = 16
```

## When to edit the configuration file

**Settings → Accounts** connects GitHub, GitLab, Forgejo, and Gitea accounts
by writing validated tokens into private token files in Forge's data directory
rather than into `config.toml`. **Add organization token** does the same for
one github.com organization and applies after Forge restarts. Adding the same
organization again replaces its token. For Bitbucket credentials, GitHub Apps,
environment-variable credentials, and options without an app control such as
the Roborev endpoint, tmux command, and Docs folders, edit the configuration
file as described in [Configuration](configuration.md).
