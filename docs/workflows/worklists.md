---
type: Guide
title: "Work through a worklist"
description: "A Kenn Forge worklist is a ranked list of pull requests and issues that an agent builds for you."
generated: { by: antigravity/gemini-4-neon-high, at: "2026-12-14T18:24:36Z" }
---

# Work through a worklist

A Kenn Forge worklist is a ranked list of pull requests and issues that an
agent builds for you. Items can come from any tracked repository and provider.
Open **Worklists** in the header to step through one item at a time.

<figure class="workflow-shot">
  <img class="workflow-shot__image workflow-shot__image--light" src="../assets/generated/worklist-light.svg" alt="Forge Worklists with a ranked review queue grouped by section and the selected pull request open beside it in light mode">
  <img class="workflow-shot__image workflow-shot__image--dark" src="../assets/generated/worklist-dark.svg" alt="Forge Worklists with a ranked review queue grouped by section and the selected pull request open beside it in dark mode">
  <figcaption>The rail groups the agent's items by section; the selected item opens with its note, caveat, and full detail.</figcaption>
</figure>

## Ask an agent for a worklist

Connect an agent to the [MCP companion](../kenn-forge-mcp.md#build-worklists)
and describe what you want, for example "pull requests that are ready to merge
this week" or "issues that need a reply". The agent searches Forge's synced
data and writes the list.

Each item carries the agent's rank, an optional score from 1 to 10, a section
such as "Ready to merge", a note, and an optional caveat. A caveat is info,
warning, or critical, with warnings shown in amber and critical caveats in red.

The list also keeps its recipe, which holds the criteria and searches the agent
used. Expand **Recipe** in the list header to read it. To refresh a list, ask
the agent to run the recipe again. To get "another one like that", ask for a
new list from the same recipe.

## Work the list

The rail on the left shows the list's rows. Select any row to open the regular
pull request or issue detail beside it, with its conversation, workspace, and,
for a pull request, changed files.

- Press `j` and `k` to move between items, even with the rail collapsed.
- Press `d` to mark the open item handled and move to the next one. A handled
  row stays in place, dimmed, with a check.
- Use **Mark handled** in the item's context strip to toggle the mark.
- Use the repository selector in the desktop header to narrow the rail, closed
  count, label choices, and `j` / `k` navigation to specific repositories
  (**N of M done** progress still counts the whole list, and the phone view has
  no repository selector).
- Filter rows by title, `owner/name#number`, author (including `@org/team`,
  `@org`, and `@user` mentions), label, section, note, or caveat. The search
  box uses the same syntax as the pull request list.
- Open **Filter** to narrow rows by labels, **Involves me**, **Unassigned**
  (cycling through off, unassigned only, and assigned only for both pull
  requests and issues), review state, CI, and conflicts.
- Switch between **Open**, **Closed**, and **All**. Merged and closed items
  stay hidden until you pick **Closed** or **All**.
- Switch between **Agent order**, which groups rows by section in the agent's
  rank, and **Score**, which puts the highest score first.

The progress bar counts items that are handled, merged, or closed. When you
have more than one list, the title becomes a picker showing how many items each
list has left.

To act on several items at once, Shift- or Cmd/Ctrl-click rows. **Actions**
opens the same menu as the pull request and issue lists: copy links, star, edit
labels or assignees, merge, close, reopen, or run a quick action, such as
triage, on each item in its own workspace. **Mark handled** marks the entire
selection.

Forge remembers the list and item you had open, and reopening **Worklists**
returns you there. On a phone, open `/m/worklists` to search items and apply
the same **Filter** menu as desktop (including labels, Involves me,
Unassigned, review state, CI, and conflicts) from the funnel button beside
search.

## See what changed since the agent wrote the list

Forge records each item's state when the agent writes the list: head commit,
comment count, CI result, review decision, and whether it was open. Rows then
name what has changed since, such as new commits, a new CI result, or a merge.
Select **N changed since** in the list header to filter to those rows.

When an item has new commits, its note may describe an older head. The context
strip says so next to the note. Items merged or closed since the list was
written stay on the list until the agent rewrites it. A pull request in its
merge queue counts as merged. It moves out of the open rows until the queue
removes it without merging, for example after failing checks.

## Share or dismiss a list

Open a worklist link to create its list in your Forge. Opening the same link
again returns the same list. Forge skips items from repositories you do not
track, items it has not synced, and duplicates, and tells you how many it left
out.

Agents can hand you a link or import one through the MCP companion. In
applications that support Kenn links, the list header also offers **Copy
link**. Handled marks stay with your copy and are not part of the link.

Select **Dismiss** to hide a list. Select **Undo** right after if you change
your mind. A list also comes back when an agent rewrites it.
