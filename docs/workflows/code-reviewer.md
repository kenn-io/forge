---
type: Guide
title: "Review pull requests"
description: "Use Kenn Forge to review the newest pull request context, decide whether the branch is ready, and open local follow-up work when you need it."
generated: { by: antigravity/gemini-4-neon-high, at: "2026-12-16T23:38:52Z" }
---

# Review pull requests

Use Kenn Forge to review the newest pull request context, decide whether the
branch is ready, and open local follow-up work when you need it.

<figure class="workflow-shot">
  <img class="workflow-shot__image workflow-shot__image--light" src="../assets/generated/code-reviewer-light.svg" alt="Forge pull-request detail in light mode">
  <img class="workflow-shot__image workflow-shot__image--dark" src="../assets/generated/code-reviewer-dark.svg" alt="Forge pull-request detail in dark mode">
  <figcaption>Review status, CI, discussion, files, and workspace actions share one view.</figcaption>
</figure>

## Scan the queue

Start in **Activity** to spot new comments, reviews, and state changes. Open
**PRs** for the review queue.

Each row shows review state, CI, branch information, and repository context.
Select a pull request to open its description, timeline, actions, and diff.

To filter by CI status, choose **Passing CI** for pull requests whose checks
all passed with none failed or still running, or **Failed CI** for pull
requests with a failed check. A pull request with no reported CI matches
neither. You can also filter by **Roborev findings** to isolate pull requests
with findings or a clean `roborev-ci` head review (see
[Filter by Roborev findings](../integrations.md#filter-by-roborev-findings)).

Filters for state, **Starred**, labels, PR condition and CI checks, active
pinned query chips, and typed search queries persist per view across page
reloads in the same browser. Under **Settings → Appearance**, you can switch
the desktop PR sidebar to the **Table** layout and choose which columns and
status chips to show.

## Work the review

- Check review state, CI, and the **Roborev** review-history chip beside CI. On
  GitLab, Forge reads the merge request's own head pipeline (falling back to
  commit pipelines only when GitLab names no head pipeline); merge trains that
  squash, rebase, or fast-forward show no CI while the train runs.
- Click a `#N in queue` or `Removed from queue` pill on a queued pull request
  to open the merge queue list below the detail chips without leaving the view;
  selecting another pull request in the list keeps the panel open.
- Hover or focus a link to any tracked pull request or issue in a description,
  comment, timeline, or chat to open a preview card with its title, summary,
  state, review decision, CI checks, labels, and author across GitHub, GitLab,
  Forgejo, Gitea, and Bitbucket.
- Read the description and latest discussion, and inspect the diff and file tree.
- Comment, approve, mark ready, convert to draft, close, reopen, or merge when
  supported. On GitHub pull requests, select **Add reaction** in a comment's
  action row to add an emoji reaction without leaving Forge. The state badge is
  a plain status label; use **Convert to draft** below it when moving a pull
  request back to draft.
- When merging a pull request with a linked workspace, Forge checks whether the
  workspace holds commits that are not in the pull request, warns how many
  would be lost, and leaves **Delete workspace after merge** unticked if
  unpushed commits exist or while the check is loading or fails.
- When you queue **Merge after CI** through Forge (for stacked pull requests,
  rule-bypass merges, or repositories that disallow GitHub auto-merge), the
  queued merge survives daemon restarts. For pull requests using provider
  auto-merge, detail notices and status tooltips name who enabled auto-merge
  and explain remaining blockers such as merge conflicts, repository rules, or
  failing CI once checks finish.

Actions that a provider does not support remain visible but unavailable.

To approve without leaving a comment, double-click **Approve**.

Videos attached to descriptions, comments, and review comments play inline
where the provider plays them. For private repositories, Forge loads them with
your provider credential. To watch a video larger without leaving the page,
select the expand button in the video's controls, next to full screen. Playback
continues in the larger view and picks up inline when you close it. The speed
button sets playback speed, and Forge remembers your choice for the next videos
you open.

In **Files**, select a line to draft an inline comment. When the provider
supports native multiline ranges, you can also select a contiguous range.
Drafts stay local until you publish the review. If the pull request head
changes after you start a draft, Forge rejects the draft so comments cannot
land on the wrong revision. Text you had not added yet comes back when you
select the same line number again, marked as written before the latest push.

Unsent pull request title and body edits and review messages also stay saved
per pull request across navigation and browser reloads once Forge has loaded
the repository. Sending, cancelling an edit, or discarding the review draft
clears it, and a failed send restores it.

Published threads appear in the pull request timeline. Thread resolution and
review actions depend on provider support.

Detected stacks show their member order, and Forge blocks mid-stack merges by
default while an earlier member is still open. Land the earlier pull requests
first, or use the provider when you intentionally need a different order.

Conversation, files, and workspace panes can share one layout. Drag tabs to
split the view, resize panes, or maximize the diff when reviewing a large
change.

## Move from review into a coding agent

Open **Create Workspace** and pick a configured agent, such as Codex. Forge
creates and tracks a Git worktree for the pull request branch and launches the
agent there. You do not need to run `git worktree add` or manage a separate
checkout.

<figure class="workflow-shot">
  <img class="workflow-shot__image workflow-shot__image--light" src="../assets/generated/code-reviewer-agent-launch-light.svg" alt="Forge pull-request detail with the Create Workspace menu open to Codex in light mode">
  <img class="workflow-shot__image workflow-shot__image--dark" src="../assets/generated/code-reviewer-agent-launch-dark.svg" alt="Forge pull-request detail with the Create Workspace menu open to Codex in dark mode">
  <figcaption>Create the review worktree and launch Codex from the pull-request view.</figcaption>
</figure>

**Workspaces** keeps the branch, session, and review links together, and you
can return to the pull request after local verification or follow-up changes.

<figure class="workflow-shot">
  <img class="workflow-shot__image workflow-shot__image--light" src="../assets/generated/workspace-pr-details-light.svg" alt="Forge Workspaces view with a running Codex session and the linked pull request open in the right sidebar in light mode">
  <img class="workflow-shot__image workflow-shot__image--dark" src="../assets/generated/workspace-pr-details-dark.svg" alt="Forge Workspaces view with a running Codex session and the linked pull request open in the right sidebar in dark mode">
  <figcaption>Keep the coding session open while checking the linked pull request in the right sidebar.</figcaption>
</figure>
