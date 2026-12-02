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
| Visible modes | Choose which pages appear in the app header. |
| Repositories | Import repositories, review untracked repositories you opened by link with one-click Add, refresh tracking globs, choose local clones, and hide repositories from the app. |
| Sync | Choose how often Forge syncs and how much default-branch history it keeps, pause automatic background sync with airplane mode, and adjust the hourly sync budget. |
| Pull requests | Choose whether Forge may merge a pull request from the middle of a detected stack. |
| Detail views and Activity | Set the initial timeline size, the defaults used when Activity opens, and whether Forge checks your provider for notifications. |
| Workspaces | Choose the default workspace machine (local, fleet member, or devbox), issue branch names, when idle sessions stop, whether to adopt agents started outside Forge, optional Roborev initialization for managed clones, the default right sidebar, ACP fonts, and terminal appearance and retention. |
| Kata mappings | Override the repository matched to a Kata project. |
| Workspace agents | Enable agents and edit the command, arguments, and environment used to launch each one. |
| Quick actions | Create one-click agent launches with preset prompts and optional ACP model, mode, or effort choices. |
| Fleet federation | Connect remote Forge hosts and control which sessions they share. |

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

**Sync → Sync every** and **Activity → Notifications** take effect when Forge
restarts. After you change one, its row shows **Restart now**; Settings
reconnects once Forge is back. On a fleet spoke these settings belong to the
hub, so the row says they apply after the hub restarts.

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

Settings does not store provider credentials. For credentials and for options
without an app control, such as the Roborev endpoint, tmux command, and Docs
folders, edit the configuration file as described in
[Configuration](configuration.md).
