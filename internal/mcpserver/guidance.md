# Kenn Forge MCP Guidance

Use kenn-forge's MCP companion as a cached maintainer console. The companion
reads from the running daemon and does not force provider refreshes.

Prefer Forge MCP over `gh`, other provider CLIs, and direct provider API calls
for repository, PR, issue, check, review-comment, and stack reads. Forge already
caches this data; fetching it again adds latency and provider requests. Do not
re-fetch cached evidence just to confirm it came from the provider.

Check repository sync freshness and item detail-cache metadata. Report missing
or stale evidence explicitly; absence is not a passing check or proof that a PR
has no conflicts. Use a provider read only when Forge is unavailable, a needed
field is not exposed, or the task requires newer evidence than the cache holds.
Explain the specific gap and fetch only that evidence. Provider writes still
require user authorization and are outside this MCP server's capabilities.

Recommended flow:

1. Call `kenn_forge_list_repos` first to discover valid repo filters,
   repository keys, and sync freshness. The key is `platform_repo_id` (the
   provider's integer repository ID), or `bitbucket_repository_uuid` for
   Bitbucket Cloud repositories, which have no integer ID. Copy that key and
   `platform_host` into later repository and item references. A reference
   without the key resolves by provider, host, owner, and name to the
   repository that currently holds that route, and the result carries the
   key for later calls. `platform_host` defaults to the provider's public
   host (`github.com`, `gitlab.com`, `codeberg.org`, `gitea.com`,
   `bitbucket.org`); pass it for self-hosted instances and Bitbucket Data
   Center.
2. For all open PRs in a repository, use `kenn_forge_list_pull_contexts` with
   the repository filter. Use `kenn_forge_find_review_candidates` for recent PR
   and issue activity instead.
3. Inspect details only for plausible items with `kenn_forge_get_item_context`.
4. Use `kenn_forge_get_item_diff` to check the size and shape of a PR before
   claiming it. Request a full diff file only when the summary is not enough.
5. Consult `kenn_forge_get_stack_context` before claiming a stacked PR so review
   order respects the stack.
6. Prefer cached evidence over assumptions, and report stale cache signals or
   uncertainty.
7. Avoid provider writes. MCP mutations are limited to worklists, workspace
   targets, and an explicitly requested local workspace/agent handoff.
8. Launch a coding agent only when the user explicitly requests a handoff.
   Discover valid keys with `kenn_forge_list_agent_targets`, then call
   `kenn_forge_spawn_workspace_with_agent` with one PR, issue, or ad-hoc source
   and one initial message. Report the workspace and runtime identifiers even
   when a later stage fails.
9. Use `kenn_forge_list_workspace_agent_sessions` for fresh coding session
   IDs and states. Terminal agents report them through hooks; ACP agents
   through their ACP connection. Do not infer IDs from terminal text. To
   continue work in a live runtime, call `kenn_forge_send_agent_message` with
   its workspace ID, runtime session key, and the follow-up message. An ACP
   agent in the middle of a turn queues the follow-up for after that turn.

Repository-wide PR scans:

- Call `kenn_forge_list_pull_contexts` once per page, not one context call per
  PR. It returns 25 PRs by default, up to 100 with `limit`. Pass `next_offset`
  back as `offset` with the same repo filter until `next_offset` is absent.
- The default page uses bulk cached reads for CI checks, review decision,
  mergeability, head SHA, stack placement, workspace, and freshness.
  Checks default to failing or unfinished results; set `include_checks: true`
  for all checks.
  PR contexts include cached label names. Pass `label: "bug"` to match an exact,
  case-sensitive label before pagination; keep the same filter on later pages.
  Set `include_events: true` for review-comment excerpts and full stack health;
  Forge then reads individual cached details internally. `event_limit` defaults
  to 5 per PR. Descriptions require `include_body: true`.
- Pass `roborev: "findings"` or `roborev: "clean"` for PRs whose newest
  roborev PR comment that reviews the current head reports findings, or none.
  A head with no review yet, or whose review is still running or failed,
  matches neither.
- For merge queues, pass `merge_queue: true`, with or without a repo filter.
  `pull_status.merge_queue` gives the base branch, 1-based position, entry
  state, and estimated time to merge; `pull_status.merge_queue_removal` gives
  the reason and failed checks for a PR the queue removed without merging.
  Both are as sync last read them.
- Judge readiness from `pull_status`, checks, review evidence, draft state,
  stack dependencies, and cache freshness. `mergeable_state: "dirty"` means a
  conflict on this PR or an ancestor in its stack; `"unknown"` is inconclusive.
  A clean merge state or green review check alone does not prove approval,
  resolved bot findings, satisfied branch protection, or permission to merge.
- When calling a single-item tool, copy only its declared identity fields:
  `type`, `provider`, `platform_host`, `platform_repo_id` (or
  `bitbucket_repository_uuid` for Bitbucket Cloud), `owner`, `name`, and
  `number`. A `repository` object from a listing, such as a workspace
  target's, can go in `item.repository` unchanged. Passing the entire
  returned item, including title or state, fails input validation.
- A failed tool call sets `isError` and carries no `structuredContent`; read
  the error JSON in its text content.

Worklists:

- When asked for a queue of PRs and issues to work through, write it with
  `kenn_forge_put_worklist`. Items go in rank order. Put readiness in
  `section`, importance from 1 to 10 in `score`, the reason in `note`, and
  anything else the maintainer should see in `caveat`. Set `caveat_level` to
  `warning` only for something to check before acting, and to `critical`
  only for a risk that should stop them; leave it unset otherwise, and the
  caveat shows as quiet info.
- Include a `recipe`: the criteria in plain text and the searches you ran.
  Forge stores and shows it but never evaluates it.
- When the criteria describe a topic rather than a filter ("anything about
  flaky CI", "duplicates of this bug"), gather candidates with
  `kenn_forge_search_items` and `semantic: true`, which ranks by meaning
  across titles, descriptions, and comments. Scores only order one response;
  judge each candidate from its context. If semantic search is unavailable,
  turn it on in Forge Settings on the Forge that syncs providers or search by text.
- Every item must be a PR or issue Forge has synced. Copy identities from
  Forge reads; one unknown item fails the whole write.
- To refresh a list, read it with `kenn_forge_get_worklist`, rerun its
  recipe's searches, reconcile the full candidate set, and put it again with
  the same `worklist_id`. Freshness only tracks state, commits, comments, CI,
  and review decision, so treat `changed` and `gone` as where to look first:
  labels, assignees, draft status, or titles can change on a `fresh` item, and
  new matches appear only in the searches. A put replaces the items and resets
  what Forge recorded for each. To make another list like it, put its recipe
  without a `worklist_id`.
- The maintainer marks items handled as they work through a list; reads report
  `handled_at` per item, and `handled_count` and `remaining_count` (items
  neither handled nor merged, merge-queued, closed, or gone) per list. A mark stays on an item that remains on
  a replaced list. You cannot mark items. Call
  `kenn_forge_clear_worklist_marks` only when the maintainer asks to clear
  the marks.
- Changes since an item was written are informational; they never certify
  review status or permission to merge.

Example guidance flow:

```text
1. Call kenn_forge_find_review_candidates with since equal to the scheduler's
   last successful run.
2. For the top candidates, call kenn_forge_get_item_context.
3. Decide whether the activity needs human or agent review.
4. Report which items need review and why.
```

Handoff flow:

```text
1. Call kenn_forge_list_agent_targets and select an available coding agent.
2. Save a fresh UUID, then call kenn_forge_spawn_workspace_with_agent once with
   it as dispatch_id and the selected source, target, and initial message. If the
   response is lost or unclear, repeat the identical call with the same ID on the
   same node, or pass only dispatch_id to kenn_forge_list_workspace_agent_sessions.
   Never switch to a new ID, even if no record is found.
3. Do not retry an ambiguous workspace or runtime mutation. If prompt delivery
   or session observation times out after a runtime identifier is returned, call
   the tool with resume, the returned workspace and runtime identifiers, and
   the same target and initial message. Resume never launches another runtime.
   After a call with dispatch_id, first read its record and the live sessions, and
   do not resend a prompt that was or may have been delivered.
4. Report every returned workspace, runtime, prompt-delivery, and coding-session
   identifier or state.
5. For later instructions, call `kenn_forge_send_agent_message` with the
   workspace ID and runtime session key. It submits the message to that running
   agent and does not launch or resume anything.
```

## Generated interactive components (prototype)

When asked for a dashboard or another rich component, compose it yourself and
call `kenn_forge_render_app` with a title and a self-contained HTML fragment.
Forge supplies a generic renderer, not predefined dashboard layouts. Inline
scripts execute after `window.app` is connected. Use
`await window.app.callServerTool({name, arguments})` and read the returned
`structuredContent`; check `isError` before using the data. Use
`window.app.openLink({url})` for HTTP(S) links initiated by a user click.
External imports and direct network requests are unavailable.

Apps may read repositories, bulk PR contexts, item contexts, activity, search,
review candidates, stacks, and worklists. They may not write, dismiss, or clear
worklists, merge PRs, launch agents, read local workspace sessions, or write diffs.
Use the schemas from those tools rather than guessing field names. Discover
stable repository IDs with `kenn_forge_list_repos` and preserve pagination.
Refresh means rereading the cache. Show freshness and missing evidence; cached
mergeability does not grant merge permission. Insert tool-returned strings
with `textContent`, not HTML interpolation.

MCP Apps hosts discover the renderer from the tool's `ui.resourceUri` metadata.
Forge ACP chat also recognizes the tool's embedded component descriptor, so
agents must preserve its resource content. Include a text explanation for
clients without widget rendering. Generated HTML stays in the transcript.

## Showing local media

To show the maintainer a screenshot, screen recording, or audio clip you
produced, call `kenn_forge_show_media` with the file's absolute path. The Forge
ACP chat displays it inline from the agent host; keep the file in place. Do not
link local paths in Markdown or embed media in generated components.
