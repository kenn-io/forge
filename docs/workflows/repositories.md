---
type: Guide
title: "Browse repository source"
description: "Open Repos to inspect the repositories Kenn Forge tracks."
generated: { by: antigravity/gemini-4-neon-high, at: "2026-12-08T11:43:48Z" }
---

# Browse repository source

Open **Repos** to inspect the repositories Kenn Forge tracks. Each card
summarizes open work and recent repository state. Select **View repo** on a
card, or run **View repository source** from the command palette when a pull
request, issue, activity item, or workspace provides the repository context.

<figure class="workflow-shot">
  <img class="workflow-shot__image workflow-shot__image--light" src="../assets/generated/repository-source-light.svg" alt="Forge repository source browser showing a Markdown file, file tree, and history in light mode">
  <img class="workflow-shot__image workflow-shot__image--dark" src="../assets/generated/repository-source-dark.svg" alt="Forge repository source browser showing a Markdown file, file tree, and history in dark mode">
  <figcaption>The source browser keeps the ref, file tree, selected file, and file history in one view.</figcaption>
</figure>

For GitHub repositories matched by a pattern, Forge downloads the code when you first open a pull request, browse the source, or create a workspace. Forge downloads repositories you add by name during sync.

## Pick a ref and file

Use the ref picker to switch between branches and tags, and use the path filter
to narrow the file tree without changing the selected ref.

Select a file to read its source. Markdown files offer **Preview** and
**Source** modes, headings in a preview can be linked directly, and supported
images render inside Markdown previews.

The history rail lists commits that changed the selected file. Open any commit
to inspect its SHA, author, date, subject, and commit message without losing
the current repository and path.

## Share the exact view

The browser URL records the provider host, repository, ref, file path, and
preview mode. Copying the URL preserves that state, and your browser's Back and
Forward buttons return to earlier refs and files.

Branch and tag names can move. Forge resolves the selected ref to a commit
while loading the page so the tree, file, and history belong to the same
revision.

## Refresh source

The source browser reads from the repository's managed bare clone rather than a
workspace worktree, so uncommitted workspace changes do not appear here.

Forge creates or reuses that bare clone on first use and refreshes branches and
tags automatically on the configured sync interval, separately from repository
sync. If a newly pushed branch or tag has not appeared yet, wait for the next
source refresh and reopen the ref picker.

## Triage security vulnerabilities

The **Repos** view summarizes open security alerts across tracked repositories
so you can prioritize exposure even when no automated security pull request
exists.

<figure class="workflow-shot">
  <img class="workflow-shot__image workflow-shot__image--light" src="../assets/generated/repository-security-light.svg" alt="Forge Repositories overview sorted by Security severity with Open vulnerabilities summary and per-repository breakdowns in light mode">
  <img class="workflow-shot__image workflow-shot__image--dark" src="../assets/generated/repository-security-dark.svg" alt="Forge Repositories overview sorted by Security severity with Open vulnerabilities summary and per-repository breakdowns in dark mode">
  <figcaption>Sort by Security severity or filter by CVE, severity, and fix availability across all tracked repositories.</figcaption>
</figure>

- **Summary counter.** **Open vulnerabilities** in the top metric grid totals
  open alerts across the selected repository scope. Hover or focus it for the
  severity breakdown and affected repository count, or select it to filter the
  list down to repositories with open vulnerabilities. When some repositories
  are stale, disabled, unsupported, or missing access, the counter flags
  partial or unavailable coverage instead of showing an incomplete count as
  zero.
- **Filter and sort.** Open the **Security** filter menu to combine **Has
  vulnerabilities**, **Has CVE**, **Severity** (**Critical**, **High**,
  **Medium**, **Low**), and **Fix available** with the existing repository
  filters and search box. Choose **Security severity** in the sort menu to
  bring repositories with the highest-severity alerts and most open
  vulnerabilities to the top.
- **Inspect open alerts.** Each repository card displays its open vulnerability
  count, severity breakdown, CVE and fix indicators, or an explicit status such
  as **No access**, **Disabled**, **Unsupported**, or **Not synced**. Select a
  repository's vulnerability summary to inspect its open alerts, including
  severity, scanner source, CVE and GHSA identifiers, affected package and
  manifest path, patched version, and links to the provider.

<figure class="workflow-shot">
  <img class="workflow-shot__image workflow-shot__image--light" src="../assets/generated/repository-security-modal-light.svg" alt="Forge repository security alerts modal with severity badges, CVE and GHSA identifiers, affected packages, and patched versions in light mode">
  <img class="workflow-shot__image workflow-shot__image--dark" src="../assets/generated/repository-security-modal-dark.svg" alt="Forge repository security alerts modal with severity badges, CVE and GHSA identifiers, affected packages, and patched versions in dark mode">
  <figcaption>Inspect individual alerts with severity, CVE and GHSA identifiers, affected packages, and patched versions.</figcaption>
</figure>

For GitHub repositories, ensure your token or GitHub App grants Dependabot
alert read access (see [Security alerts permissions](../configuration.md#security-alerts-permissions)).

Repositories you open by link that are not tracked yet appear under **Suggested
from links you opened** in **Settings → Repositories**, with open counts,
last-opened times, and a one-click **Add** action.
