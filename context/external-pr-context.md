---
type: Reference
title: "External PR Context"
description: "Defines the command protocol and ownership boundaries for external pull request context."
generated: { by: unknown/gpt-6, at: "2026-11-13T14:49:08Z" }
---

# External PR Context

## Boundaries

- External integrations are node-local CLI commands configured only through
  `[[external_context]]` in TOML. Settings writes reject that section; ordinary
  saves preserve it (`internal/config/config.go::Config.Save`).
- Require an absolute executable path. Credentials and service-specific rules
  belong to the external adapter, never the browser or Forge provider code
  (`internal/config/config.go::ExternalContextSource`).
- The connected node supplies its own sources regardless of workspace host;
  spokes obtain PR metadata from the hub's synced copy. These routes have no
  federation peer scope (`internal/server/routepolicy/provider_route_policy.go::ProviderRouteDeclarations`).
- Requests carry no viewer identity; the node's adapter credentials determine card output, so
  every user who can open that PR on that node sees it. Configure private adapters only where all
  such users are authorized to see their output (`internal/externalcontext/runner.go::Runner.invoke`).
- Actions compare stable repository identity and the displayed SHA against the last synced PR,
  not a live provider read. Send that SHA unchanged; the adapter must pin commit-specific work or
  reject it (`internal/server/external_context.go::Server.externalContextPull`).
- Invoke an action once without a preceding read; the adapter validates action IDs and
  permissions. Never retry actions automatically; failures offer Refresh and disclose possible
  submission when execution started (`internal/externalcontext/runner.go::Runner.Action`).
- External reads and actions together run at most two processes. Each invocation owns its
  timeout; cancelling one reader only stops that reader's wait (`internal/externalcontext/runner.go::Runner`).
- A timeout, output limit, or shutdown also stops what the command started; a job left after the
  command exits keeps running. On Linux and macOS, a helper that moves to its own process group
  isn't stopped (`internal/externalcontext/runner.go::Runner.invoke`).
- Card payloads remain in memory. Do not add them to provider comments/checks, timelines,
  notifications, agent context, federation payloads, or Forge MCP responses. A CLI adapter may
  use any upstream transport; no second Forge transport is planned.

## Protocol

Run the configured argument vector unchanged, with one JSON request on stdin
and one response on stdout. Stderr is diagnostic only. Exit zero requires a
valid response. Bound stdout to 1 MiB and stderr to 64 KiB; errors returned to
the browser exclude raw command output (`internal/externalcontext/runner.go`).

Requests contain `version: 1`, `operation` (`read` or `action`), and
`pull_request`. Actions also contain `action_id`, plus an `input` string only
when the user submits text for an action that declared `input`. Adapters reject
unsupported versions, input for actions that do not declare it, and missing
input for actions that do. The PR object contains `provider`, `platform_host`,
`platform_repo_id`, `repo_path`, `number`, `url`, `state` (`open`, `merged`,
`closed`), `head_sha`, and `base_sha`, plus `bitbucket_repository_uuid` for
Bitbucket Cloud or `tangled_repository_did` for Tangled, whose
`platform_repo_id` is 0. All metadata is last-synced;
comments, body text, and diffs are excluded
(`internal/externalcontext/types.go::PullRequest`).

For the same resolved repository, `pull_request` and the archive snapshot's
`repositories[]` carry the same repository key: `platform_repo_id` /
`provider_id` hold the provider's integer repository ID (GitHub's numeric `id`,
never `node_id`) as a JSON integer, and Bitbucket Cloud sets
`bitbucket_repository_uuid`, and Tangled `tangled_repository_did`, instead
(`platform/repository_key.go::RepositoryKey`).

Archive snapshot consumers use `pull_request_scope=recently_closed` to include open pull requests and those closed or merged within 30 days before `observed_at`. Relations point from the mentioning pull request to the referenced pull request. A relation appears when either endpoint is a selected root, even when the cached event belongs to the other repository. Separate endpoint partitions can each include it; endpoints outside the window do not add pull request rows. Cross-repository references use the source repository's provider ID; missing source identity adds `reference_identity_unknown`.

The scope includes full bodies for known non-bot contributors. A pull request without a stored account type, or without an author association as on non-GitHub providers, has an 8 KiB body and a `contributor_classification_unknown` gap. In this scope, known bot authors and GitHub bot closers carry a `[bot]` suffix. Closed pull requests include their author's comments and comments from MEMBER, OWNER, or COLLABORATOR accounts unless the actor is a known bot. A blank comment association adds `comment_author_association_unknown`. Eligible comment bodies remain complete within the snapshot byte budget.

The scope reports the current closer and the latest author and maintainer actions. `closer_unknown`, `actor_role_unknown`, and `activity_incomplete` identify missing evidence. Actions include comments, reviews, assignments, and pushes; commit actions match the cached head SHA. Events without a stored actor account type, including older cached events and unlinked commit names, never count as a last action. They add `actor_role_unknown` when they could be newer than either last action. Maintainer actions require a known human MEMBER or OWNER, or a COLLABORATOR acting on another person's pull request. An action without its own role uses the latest association stored for the actor in the same repository, ordered by event `created_at` and then row ID, even when that event is newer than the action. Without that evidence, an author's action uses the pull request author's association; otherwise the role is a gap.

Responses contain `card`, with null meaning not applicable. A card has
`status` (`neutral`, `pending`, `success`, `warning`, `error`) and `summary`.
Optional fields are `markdown`, `result_head_sha`, `actions`,
`refresh_after_seconds`, and `recommendation`. A `recommendation` has a
`verdict` of `Merge` or `Hold` and a nonblank `reason` of at most 512 bytes;
the card shows it as advice that changes no merge rule or action
(`internal/externalcontext/runner.go::decodeResult`). Each action has
`id`, `label`, and optional `disabled_reason` and `input`. An `input` object,
with optional `placeholder`, makes the card collect nonblank text before
submitting. Action responses use the same envelope. Preserve the nullable card
in generated schemas and clients
(`internal/externalcontext/types.go::ExternalContextCard.TransformSchema`).

`summary` and `markdown` are display text; nothing parses them for list ranking or filtering.

Summaries allow 4096 bytes, Markdown 512 KiB, and up to 32 actions. Action IDs
must be unique and nonblank (128 bytes maximum); labels allow 256 bytes and
disabled reasons 4096 bytes, input placeholders 256 bytes, and an input's
optional `max_length` up to 16384 characters, where omitted or zero means 16384
(`internal/externalcontext/runner.go::decodeResult`). Submitted input allows
16384 characters. The card applies `max_length` to its text box only; the
adapter still enforces its own limit. Browsers count `max_length` in UTF-16
code units and may cut a paste to fit, so adapters should accept at least that
many characters.

Requested refresh intervals are at least five seconds. Omitting the interval or
setting it to zero disables polling after successful reads. Failed reads
without an interval retry every 15 seconds while visible; failed actions still
require manual Refresh. A result SHA different from the displayed PR head is
visibly stale; an absent result SHA does not attest to current-head coverage.

Adapters enqueue long-running work and return a pending card promptly. They
own upstream authentication, repository applicability, business rules, and
authorization. They must match repository identity before using upstream APIs
that address PRs only by number.

## Card presentation

- Pending reads without a card stay out of the PR layout, and a source returning null must never
  flash a loading card. Keep existing cards visible during refresh
  (`frontend/src/lib/components/detail/ExternalContextCard.svelte`).
- Neutral cards show no status chip. With Markdown, the summary labels the Details disclosure and
  actions that declare `input` render inside it; the recommendation shows above Details.
- Input drafts survive PR navigation and head changes and clear only after the action succeeds.
  A card mounted with an unsent draft opens its details and stays open after the draft clears.
- Poll only mounted, visible cards. Manual Refresh bypasses completed cached results and shares
  an in-flight read.
- Reads run once per pull request identity and head, never for a detail still showing the
  previous pull request.
- A source-list config change missed during a stale reconnect needs a page reload, which the
  maintainer accepts (`frontend/src/lib/stores/external-context-workflow.svelte.ts::ExternalContextWorkflowLive`).
