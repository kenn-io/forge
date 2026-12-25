---
type: Guide
title: "Follow activity across repositories"
description: "Filter and follow activity across tracked repositories."
generated: { by: antigravity/gemini-4-neon, at: "2026-12-03T14:32:13Z" }
---

# Follow activity across repositories

When you maintain more than one repository, Kenn Forge's **Activity** view is
the best place to start. It combines recent pull requests, issues, commits,
reviews, and comments in one queue.

## Choose the right view

Use **Threaded** mode to group events under their pull request or issue. This
is usually quieter because a busy discussion takes one row. Switch to **Flat**
mode when exact event order matters.

Threaded Activity loads older pull requests and issues as you scroll, and Flat
Activity loads up to 5,000 events as you scroll. If a request fails, select
**Retry** when it is available. Changing the time range, repository, or search
starts a new list, and Activity updates refresh the pages you have loaded.
Newly active items can push older items onto the next page.

<figure class="workflow-shot">
  <img class="workflow-shot__image workflow-shot__image--light" src="../assets/generated/activity-threaded-light.svg" alt="Forge Activity in Threaded mode with events grouped under their pull requests and issues in light mode">
  <img class="workflow-shot__image workflow-shot__image--dark" src="../assets/generated/activity-threaded-dark.svg" alt="Forge Activity in Threaded mode with events grouped under their pull requests and issues in dark mode">
  <figcaption>Threaded Activity groups each pull request's or issue's events under one row, by repository.</figcaption>
</figure>

You can filter the queue by:

- Time range and repository
- Pull requests, issues, and default-branch commits
- Event type, author, labels, or text
- Open or closed state
- Human or bot activity
- Whether the pull request or issue has a workspace
- The pull request conditions from the **PRs** filter menu: draft, approved,
  merge conflicts, merge queued, CI, from a fork, and
  [Roborev findings](../integrations.md#filter-by-roborev-findings)

The Activity filter menu combines the **PRs** and **Issues** filter menus, with
the same names and order, and each condition cycles through off, required, and
excluded. **Has workspace** is in both lists, so in Activity it applies to pull
requests and issues alike. The other pull request conditions apply only to pull
request activity, and issue conditions only to issue activity.

Each event type covers the whole feed. Turning off **Commits** hides commits on
pull requests as well as default-branch commits.

On GitHub, each pull request commit row shows its original author.
Default-branch rows use the author from the most recently synced pull request
with the same repository and full SHA. Text search includes those displayed
names. Other providers keep their existing author names.

Text search matches every word you type. Put `!` or `NOT` before a word to
exclude it. For example, `fix NOT alice` finds items matching "fix" and hides
anything matching "alice", including items alice opened. Type `@org/team`,
`@org`, or `@user` (including bot logins such as `@dependabot[bot]`) to filter
by author, or prefix with `!` or `NOT` to exclude those authors. On GitHub,
`@org/team` and `@org` match cached members across tracked repositories on the
same GitHub host using your organization user credential (refreshed every 15
minutes); if your credential is not a member of the organization, GitHub
returns only its public members. Quote a phrase or literal `@` text to keep it
as plain text, as in `!"needs review"` or `"@types/node"`. The search box
highlights `!`, `NOT`, and author mentions when they act as filters. The
**PRs**, **Issues**, **Workspaces**, and **Worklists** search boxes parse
queries the same way, and each view persists its typed search query in browser
local storage across page reloads.

You can also pin reusable search queries (such as `@acme` or
`!@dependabot[bot]`) as clickable chips below the search box across Activity,
PRs, Issues, Workspaces, Worklists, Focus, and phone views. Single non-negated
tokens cycle between off, required, and excluded; negated or multi-term queries
toggle between off and required. Active pins combine with typed search text and
persist per view in browser local storage, while the saved list itself is
stored in `[[pinned_filters]]` on the hub (see
[Pinned query filters](../configuration.md#pinned-query-filters)).

To set your defaults, open **Settings → Activity** and choose a starting time
range, item and event types, visibility filters, and commit rollup. Forge saves
these defaults in `config.toml` and applies them when you open Activity.

Your filter choices stay in the Activity URL. You can bookmark a useful queue
or share the link with another Forge user who has access to the same
repositories. Refreshing the page preserves the selected time range and the
**Open** state choice, even when they differ from the defaults in **Settings**.

## Read an item without losing the queue

Select a pull request or issue to open its detail beside Activity. You get the
same conversation, files, and workspace actions as in the dedicated **PRs** or
**Issues** view.

Browse the queue from the keyboard:

- `j`/`k` or `↓`/`↑` open the next or previous item and keep the keyboard on
  the list.
- `l` or `Enter` moves the keyboard to the open detail. There, `j`/`k` move
  between comments and their replies, and `↓`/`↑` scroll. `k` on the first
  comment returns to the description.
- `h` moves the keyboard back to the list. `l` returns to the comment you left.
  In a window too narrow to show both, `h` closes the detail.
- `Escape` closes the detail. The next `j` or `k` continues from that item.

A border shows whether the list, the detail, or a single comment has the
keyboard. In a diff, `j`/`k` move between files.

Default-branch commit events open a commit diff. Use the file tree to move
through the change, then close the detail to return to the same spot in the
queue.

If the selected item has a workspace, its live shell or agent sessions can sit
beside the conversation and files. Resize or collapse the Activity rail when
you need more room.

## Include local work when it matters

By default, Activity follows provider events. If you want a shell or agent
session to move its pull request or issue back into the recent queue, turn on
workspace activity in **Settings → Activity**.

Leave it off when you want the queue to reflect only what changed at the
provider.

## Refresh one repository

When the selected repository is stale, choose **Sync current repo** to update
it without scheduling a full sync of every configured repository.

The global repository selector also controls Activity scope. A named repository
set is handy for keeping a team, service group, or release train together.

To start a set from a GitHub team, open the selector, choose **Select from
GitHub team…**, then pick one of your configured GitHub organizations and a
team. Forge replaces the current selection with every configured repository
the team can access, read-only access included. Adjust the selection if you
like, then choose **Save preset**. The preset is a snapshot: it does not change
when the team gains or loses repositories later. If Forge can't load every
configured repository the team returned, it applies nothing and offers
**Retry** instead of a partial selection.

The organizations are the owners of your configured repositories. A
repository transferred to another organization stays under its configured
owner until you update its entry in Settings.

Team lookup uses the GitHub user credential configured for the organization,
or the host's default: a personal access token or a login from
`gh auth login`. A token set for a single repository is not used. Forge does not read teams through a
GitHub App installation, so an App-only configuration cannot use the picker.
GitHub returns only the teams and repositories that credential can see, so a
repository synced through another credential may be missing from the result.
A classic token needs the `read:org` scope; a fine-grained token needs
organization **Members** read access. An organization with no visible teams
may simply have none.
