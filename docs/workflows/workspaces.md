---
type: Guide
title: "Work in local sessions"
description: "A Kenn Forge workspace ties a tracked or local repository and Git worktree to the shell and coding-agent sessions doing the work."
generated: { by: antigravity/gemini-4-neon-high, at: "2026-12-14T18:24:36Z" }
---

# Work in local sessions

A Kenn Forge workspace ties a tracked or local repository and Git worktree to
the shell and coding-agent sessions doing the work. Each workspace supports
native **ACP agent chats** (structured conversation, tool output, model/mode
selectors, and prompt history), embedded **T3 Code** threads when T3 Code runs
on the same host, and durable **tmux** or **Rex** terminals (shells or
interactive CLI agents). Create a workspace from a pull request, provider
issue, linked Kata issue, or **New workspace**.

<figure class="workflow-shot">
  <img class="workflow-shot__image workflow-shot__image--light" src="../assets/generated/workspace-codex-session-light.svg" alt="Forge Workspaces with a pull request worktree and running Codex session in light mode">
  <img class="workflow-shot__image workflow-shot__image--dark" src="../assets/generated/workspace-codex-session-dark.svg" alt="Forge Workspaces with a pull request worktree and running Codex session in dark mode">
  <figcaption>A workspace keeps its branch, linked item, files, diff, and running sessions together.</figcaption>
</figure>

For remote compute, connect a [devbox](../devboxes.md) and select it as your
workspace machine. Agents, worktrees, and tools then run in your account on
that host while you supervise them from your usual Forge.

## Create the right workspace

From a pull request, Forge checks out the pull request branch. From an issue,
it starts from the repository's default branch and creates an issue branch. An
ad-hoc workspace starts from any tracked repository (branching from its default
branch) or any local repository (added during setup or anytime through **Add a
local repository** in **Settings → Repositories** or the empty repository picker
in **New workspace**, branching from its current `HEAD`) and uses the branch
name you choose. When multiple local repositories
share a name, the picker and workspace list show their paths. Local-only
repositories stay on this computer and do not offer provider **Push** actions.

In repositories Forge tracks, if someone has already pushed your chosen branch name,
Forge asks whether to continue on the pushed branch, with its commits, or use
another name. If your local branch of that name has diverged from the pushed one,
the workspace opens on your local commits and tracks the pushed branch; rebase or
merge before pushing.

Workspaces created from a local folder start at its current `HEAD`. Forge doesn’t
check the folder’s remote for a pushed branch.

In a workspace for a same-repository pull request, `git push` over HTTP(S) can
use Forge's token when your own Git sign-ins give none. This fallback needs Git
2.46 or newer. A workspace built from your own checkout doesn't get it, and
neither does a setup with `GIT_ASKPASS` or Git's `core.askPass` set. A sign-in supplied only by `SSH_ASKPASS` comes after Forge's
token; setting `GIT_ASKPASS` to the same program keeps it first.

The **New workspace** dialog also searches a selected Kata daemon. A Kata task
needs a repository mapping (or a registered local project whose `.kata.toml`
matches the Kata project name) before Forge can create its worktree.

To create a workspace and launch an agent in one step, pick the agent from the
create menu. Creating the same item or ad-hoc branch again reopens the existing
workspace instead of making a duplicate.

The lightning icon beside the create menu lists your configured quick actions.
A quick action creates the workspace, launches its agent, and sends a preset
prompt once the agent is ready, so a routine task such as "rebase this pull
request" takes one click. You can reuse the same quick action label across
different agents, and each menu lists the agent name beside the label.
Configure quick actions under **Settings → Quick actions** (see
[Configuration](../configuration.md#quick-actions)).

Inside a workspace, the same lightning icon appears in each pane's tab strip.
When a pane shows a running agent or chat, point at a quick action and click
the send icon at the end of its row to send the prompt to that agent instead of
launching a new one. A chat receives the prompt as a message, and a terminal
agent has it typed and submitted, regardless of which agent the quick action
names. Shells have no send icon.

A T3 Code thread takes the sent prompt as its next turn. Its row also has a
pencil icon, which puts the prompt in the thread's message box instead, so you
can edit it before you send it. If the message box already holds a draft,
T3 Code asks before replacing it. The pencil icon appears only for T3 Code
running on this machine.

### Choose a machine in a fleet

On a fleet hub, **New workspace** includes a **Run on** selector where you can
pick the hub or any spoke that currently allows workspace writes. Unavailable
machines stay in the list with the reason they cannot be selected. The machine
you choose owns the worktree, Git commands, agent processes, and tmux sessions.

The hub workspace list adds a node badge to every row so you can tell local and
remote workspaces apart. A spoke shows only its local workspaces and creates
new workspaces on itself.

The workspace buttons and quick actions on pull requests and issues run on this
Forge's default execution machine (configured under **Settings → Workspaces**
or `workspaces.default_execution_target`), and open the workspace in the pane
beside the item on desktop even when that machine is a fleet member or a
devbox. The item finds that workspace again from any machine, tab, or reload;
phone views still navigate to the workspace. When you want a different machine
for one workspace, use **New workspace** and pick it in **Run on**. See
[Federated fleet](../federated-fleet.md) for the full ownership model and setup
workflow.

## Use the workspace view

In the workspace sidebar, you can search, sort, filter, and group workspaces.
Put `!` or `NOT` before a search word to hide matching workspaces. In the
**Filter** menu, use the three-state **Created from issue** control to show
only workspaces started from a provider issue or Kata task (tick) or only
workspaces started from a pull request or merge request (cross); ad-hoc
workspaces match neither active state. Each row shows the repository, branch,
linked item, changed-line counts, and current agent state when lifecycle hooks
report one.

When you select a local workspace, the main area shows the base shell in a tab
labeled **Workspace** next to a tab for each launched agent or shell session. A
remote fleet workspace has no **Workspace** tab and shows only tabs for its
launched agent or shell sessions.
The right-hand panel has buttons for:

- **Diff.** The workspace's changes compared with **HEAD** or **Branch**. Both
  are always available. **Branch** compares with the pushed branch. For a
  workspace on a local repository whose branch was never pushed, it compares
  with the branch start instead (the merge base with the commit checked out in
  the repository), and **Diff** opens on **Branch** automatically when nothing
  is uncommitted. The merge **Target** appears only when the workspace has a
  linked pull request.
- **PR** or **Issue.** The linked pull request or issue.
- **Kata.** The linked Kata task (local workspaces only, not remote fleet
  workspaces).
- **Reviews.** Roborev jobs for local pull request workspaces only. In a remote
  fleet workspace, the panel states that local reviews are unavailable.

You can launch another shell, ACP chat, T3 Code thread (when T3 Code is running
on the same host; see [T3 Code](../configuration.md#t3-code)), or terminal
agent from the workspace header. Selecting **Add to chat** on a pull request or
issue comment inserts the comment into the last focused open chat (ACP or T3
Code) without sending it; when the last focused chat is a T3 Code chat (v0.1.16
or later), it appends a T3 Code comment chip (up to 16,000 characters) to the
draft, so focus the intended T3 Code chat first when both chat types are open.
Terminal sessions keep running under tmux or
[Rex](../configuration.md#rex-workspaces) when you leave the page, reload the
browser, or attach from another terminal.

To continue an earlier conversation with an ACP agent, click the history button
on the agent's card in the launcher. The list shows the sessions the agent keeps
for the workspace's worktree, including ones started outside Forge, such as in
the agent's own CLI. Pick one to open it in a new chat with its earlier
messages. Sessions already open in a chat in the workspace are not listed. An
agent that cannot list and reload its sessions says so instead of showing a
list.

Inside a chat composer, press `ArrowUp` when the input is empty to recall
earlier prompts you sent in that chat, and `ArrowDown` to move forward again.
Supervised chat clients such as Slack can also steer a turn they already
started while the agent is still working.

Forge enables application clipboard copying on its dedicated tmux server, with
no system-wide tmux change required. If you configure a custom shared tmux
server, enable `set-clipboard on` there to forward agent OSC 52 copies to the
browser. Copy from the active terminal with a mouse or keyboard gesture.

## Put sessions beside the work

Pull request, issue, and Activity detail views can host the same live
workspace. Move a session into its own pane when you want the terminal beside
the conversation or diff. You can reorder tabs, drag a tab to split the layout,
resize panes, hide a pane, or maximize the one that needs the screen.

Closing a pane changes the layout and does not stop the underlying tmux
session. To stop a process, use the session controls.

## Show agent state in the sidebar

Connect Claude Code and Codex to Forge with one command:

```sh
kenn-forge agent setup
```

This command installs lifecycle hooks for each client it finds and registers
[Forge MCP](../kenn-forge-mcp.md) when the daemon is running with MCP on; if
Forge is stopped and MCP is enabled in its settings, setup starts Forge first.
Run `kenn-forge agent setup --check` to see what is connected, and add
`--agent NAME` to set up a single agent. After upgrading Forge, rerun setup so
existing hooks pick up changes. In a terminal, setup lists new or changed Codex
hooks and asks whether to trust them; the default is no. If you decline, or
setup doesn't ask, review new or changed hooks in Codex's `/hooks`.

With hooks installed, the sidebar can show when an agent is working, waiting
for approval, waiting for input, or done. An agent that ends its turn while its
background tasks or scheduled wakeups still run shows as waiting, and the Agent
status sort lists it right after working agents. Without fresh hook reports, Forge falls
back to tmux activity. To manage hooks without MCP, run
`kenn-forge agent-hook status` to inspect registration state, or
`kenn-forge agent-hook install` (add `--dry-run` to preview changes without
writing files).

On Windows, ending a conversation with `/clear` or exit clears its badge even
if another program, such as a virus scanner, has the activity file open. If
Forge can't clear it, the SessionEnd hook fails and names the file.

## Continue an agent you started elsewhere

This is off by default. To turn it on, enable **Settings → Workspaces → Adopt
agents started outside Forge**, or add this to your config:

```toml
[workspaces]
adopt_external_agents = true
```

With it on and hooks installed, an agent running in any terminal gets a
workspace when its Git worktree holds the head of an open pull request. The
workspace uses that worktree and shows the agent's conversation in its chat as
it happens. Turning it off again stops new workspaces; chats that already
follow an agent keep following it.

- In a Herdr pane, you can type in either
  place and the other shows it. `herdr` must be on the Forge daemon's `PATH`.
- A T3 Code thread does not need hooks or a running agent. Every 30 seconds
  Forge reads T3 Code's threads on the same host and gives a thread a
  workspace when its worktree holds the head of exactly one open pull request,
  or joins it to the workspace already on that worktree. Side chats, workflow
  steps, threads delegated from another machine, and threads handed off to
  another machine stay with their own thread or machine. The workspace shows
  T3 Code's own chat for the thread, as if you had started it from Forge, and
  marks the workspace when the thread waits for your answer or approval.
  Forge skips settled, archived, and snoozed threads (a thread T3 Code wakes
  early from a snooze counts as active), threads on a branch with no open pull
  request unless Forge made their worktree, and threads in a repository's main
  checkout rather than a linked worktree. Hooks from a T3 Code thread never
  give it a workspace. The T3 Code agent must be turned on in Settings.
  Deleting such a workspace stops and settles the thread, as it does for a
  thread started from Forge; the thread and its history stay in T3 Code. A
  workspace Forge created removes its worktree when deleted, as usual, and
  moves the settled thread to a path inside T3 Code's worktrees folder so
  unsettling it later lets T3 Code recreate the checkout; a workspace on a
  worktree you made keeps that worktree.
- Forge suppresses its hooks inside Roborev review agents and skips
  Roborev-tagged transcripts during adoption, so automated Roborev runs do not
  create Forge workspaces.
- Forge finds `t3` in T3 Code's data folder (`~/.t3`, or `$T3CODE_HOME`), so
  the desktop app's command works without being on the daemon's `PATH`. On
  Windows, Forge checks T3 Code's versioned runtime binary (`t3.exe`),
  `<home>\bin\t3.cmd`, `PATH`, and `%USERPROFILE%\.local\bin\t3.cmd`.
- In any other terminal, the chat is read-only until the agent exits.
- Claude and Codex conversations show while the agent runs. Other agents' chats
  stay empty until the agent exits and Forge loads the session.
- After the agent exits, your next prompt continues the same session in Forge.
  This needs a chat agent in Settings whose key starts with the agent's name,
  such as `claude-chat`.
- The worktree needs a remote for the repository the pull request targets. A
  checkout whose only remote is a fork gets no workspace.

Tool approvals stay in the agent's terminal while it runs. Deleting the workspace
keeps the worktree and branch and leaves the agent running, except for a
T3 Code thread, which Forge stops and settles.

## Attach outside the browser

You can open a workspace's tmux sessions in your own terminal. On the machine
that runs the workspace, list the sessions as the account that runs Forge:

```sh
tmux -L kenn-forge ls
```

Each session name starts with `forge-` and the workspace ID, which is the last
part of the workspace page's address. Attach to a session by its name:

```sh
tmux -L kenn-forge attach-session -E -t <session>
```

Your browser and terminal attach to the same durable session. See
[Workspace terminals and tmux](../configuration.md#workspace-terminals-and-tmux)
for the `-E` flag and custom tmux commands.

For a workspace that runs in [Rex](../configuration.md#rex-workspaces), open
**Workspace info** to copy its Rex session name, then open that session in a
Rex app.

## Delete or recover a workspace

Deleting a workspace removes the Forge-managed worktree and its workspace
record. Before deleting a local workspace, Forge checks for commits in its
checkout and submodules that exist nowhere else, shows how many commits would be
lost, and asks a second time (**Delete N commits?**) before discarding them
(asking once when nothing is at risk, and asking twice if the check fails).
`DELETE /workspaces/{id}` without `force` or `discard_commits` also refuses
when local-only commits would be lost, reporting how many commits are at risk
(remote Fleet or devbox hosts running an older Forge version before this check
may still delete clean remote workspaces without prompting).
A dirty worktree blocks normal deletion so
uncommitted work is not discarded. Review the files first; force deletion
becomes available only after that warning.

These checks also cover Git worktrees of the same repository inside the
workspace folder, such as those a coding agent makes in `.claude/worktrees/`.
They do not look for other repositories in folders that Git ignores.

To delete several workspaces at once, Shift- or Cmd/Ctrl-click them in the
list, right-click, and choose **Delete N workspaces...**. Bulk delete totals
local-only commits across the selected local workspaces (counting shared
commits once and excluding workspaces kept for uncommitted changes) and asks a
second confirmation when commits are at risk. The dialog closes when you
confirm, and each row shows **Deleting workspace** until its delete finishes.
Bulk deletion never forces, so workspaces with uncommitted changes stay. When
it finishes, Forge names each workspace it could not delete and why.

Forge deletes the branch it made for a workspace only while the workspace has
that branch checked out. If you switched to another branch or renamed the one
Forge made, all of them stay, including a new branch that reuses the old name.

If issue workspace creation finds the expected directory already present, Forge
can recover it after verifying that it belongs to the managed repository. A
mismatched repository or branch stays untouched and needs manual attention.

## Use workspaces on a phone

Open `/m/workspaces` for the phone layout, which uses workspace cards and shows
one terminal at a time. The session picker switches between the base shell and
running agents without stopping background sessions.

<figure class="workflow-shot workflow-shot--phone">
  <img class="workflow-shot__image workflow-shot__image--light" src="../assets/generated/mobile-workspace-session-light.svg" alt="Forge phone workspace with a Codex terminal and the input composer open in light mode">
  <img class="workflow-shot__image workflow-shot__image--dark" src="../assets/generated/mobile-workspace-session-dark.svg" alt="Forge phone workspace with a Codex terminal and the input composer open in dark mode">
  <figcaption>The phone view keeps one terminal on screen, with session switching at the top and software-keyboard input at the bottom.</figcaption>
</figure>

The phone composer helps with software keyboards, while direct terminal input
still works with a hardware keyboard. Open the **Chat options** or **Terminal
options** sheet to send a configured quick-action prompt to the active ACP chat
or running agent, or to start a new session with a quick action. Pull request
and issue links return to the same mobile workspace and selected session.
