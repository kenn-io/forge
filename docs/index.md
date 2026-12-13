---
title: Overview
---

# Kenn Forge

Kenn Forge is an integrated agent workspace with local-first code forge sync. It
pairs isolated Git worktrees for coding agents (native ACP chats, embedded T3
Code threads, and durable tmux or Rex terminals) with a local SQLite mirror of
pull requests, issues, diffs, merge queues, security alerts, and activity across
GitHub, GitLab, Forgejo, Gitea, and Bitbucket, served from a single binary.

For a short visual tour, start with the [Guide to Forge](/guide/). To see what
changed in the latest release, read the [Changelog](changelog.md).

<div class="docs-actions">
  <a class="md-button md-button--primary" data-download-current href="https://github.com/kenn-io/forge/releases">Download latest release</a>
  <a class="md-button" href="quickstart/">Quick start</a>
</div>

<p class="docs-download-meta"><span data-download-version></span>Linux, macOS, Windows, and Android. Also on <a href="https://pypi.org/project/kenn-forge/">PyPI</a>: <code>uv tool install kenn-forge</code></p>

Forge helps you answer four daily questions:

- What changed overnight across the repositories I track?
- Which pull requests and issues should I hand to an agent?
- Where are my running agents, and which ones need approval or input?
- What is ready to review, queue, or merge now?

<figure class="workflow-shot">
  <img class="workflow-shot__image workflow-shot__image--light" src="assets/generated/maintainer-overview-light.svg" alt="Forge Activity with a selected pull request, live workspace, and coding-agent session in light mode">
  <img class="workflow-shot__image workflow-shot__image--dark" src="assets/generated/maintainer-overview-dark.svg" alt="Forge Activity with a selected pull request, live workspace, and coding-agent session in dark mode">
  <figcaption>Activity keeps the selected pull request beside its live workspace and coding-agent session.</figcaption>
</figure>

## Start here

If you are new to Forge, start with the [Quick start](quickstart.md). It walks
through installation, provider setup, repository selection, the first sync, and
workspace creation.

If you already have Forge running, jump straight to a task:

- [Follow activity across repositories](workflows/activity.md)
- [Triage an issue](workflows/issue-triager.md)
- [Review a pull request](workflows/code-reviewer.md)
- [Browse repository source](workflows/repositories.md)
- [Work in local sessions](workflows/workspaces.md)
- [Work through a worklist](workflows/worklists.md)
- [Read and edit local Docs](workflows/docs.md)
- [Run daily maintainer workflows](workflows.md)
- [Connect Roborev, Kata, or Docs](integrations.md)
- [Change repositories, tokens, or modes](configuration.md)
- [Fix startup, authentication, or sync problems](troubleshooting.md)

## Main views

**Activity** gathers recent comments, reviews, commits, and state changes in
one queue. Switch between threaded and flat mode, filter the list, and inspect
item details without losing your place.

**PRs**, **Queues**, and **Issues** put lists, details, discussion, merge
queues, provider actions, and workspace creation in one view. Actions that a
provider does not support remain visible but unavailable.

**Workspaces** opens isolated Git worktrees with native ACP agent chats,
embedded T3 Code threads, and durable tmux or Rex terminals, and **Worklists**
lets MCP-connected agents hand you ranked queues with freshness tracking. **Repos** tracks open security
vulnerabilities alongside the source browser for branches, tags, files,
previews, and file history. When you open **Reviews** in a pull request
workspace or click the **Roborev** chip on a pull request, Forge connects to
local and `roborev-ci` review history. **Docs** reads, edits, pulls, and
publishes registered Markdown folders. Kata issues appear where you link them
to a pull request, provider issue, or workspace rather than in a separate mode.

## Advanced use

- [Changelog](changelog.md)
- [Command reference](commands.md)
- [Devboxes](devboxes.md)
- [Federated fleets](federated-fleet.md)
- [MCP companion](kenn-forge-mcp.md)
- [Historical activity archives](archive.md)
- [GitHub CLI shim for agents](gh-shim.md)

Forge runs on your machine. Your provider, Kata daemons, and local files remain
the source of truth.
