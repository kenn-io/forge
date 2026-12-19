---
type: Reference
title: "Semantic Search"
description: "Guidance for changing the embedding index, its configuration, or semantic ranking of the pull request and issue lists."
generated: { by: codex/gpt-6.1-terra, at: "2026-12-19T08:30:31Z" }
---

# Semantic Search

Use this document when changing the embedding index, its configuration, or
semantic ranking of the pull request and issue lists.

## Ownership

- `[embeddings]` is kit's `embedconfig.Embedder`; the zero value disables
  semantic search and is omitted on save. Put Forge-specific settings beside
  it, never inside it (`internal/config/config.go::Config`).
- `local_embeddings = "builtin"` selects the built-in server. A configured endpoint takes precedence. `local_embeddings = "auto"` prefers Ollama. Local discovery runs per request; its recipe and API key are startup-bound.
- `[embeddings]` is startup-bound: the encoder and its API key are resolved once
  (`internal/server/configreload/config_reload.go::StartupConfigSnapshot`).
- Built-in setup shares consent across Kenn apps; Ollama and saved config do not record it. An unconfigured provider owner reads that choice at launch without saving a recipe (`cmd/kenn-forge/semantic.go`). A shared server that lists `kenn-forge` comes before that choice.
- Only the provider owner builds an index; spokes forward list requests with
  `semantic` to the hub like any other list request (`cmd/kenn-forge/main.go`).
- Semantic search is a ranking mode of the existing list routes and
  `kenn_forge_search_items`, not its own API: every list filter, repository
  route resolution, and hub forwarding come from the list path. Add new
  filters there, not to the index (`internal/server/pullapi/services.go::Handler.listPullsByMeaning`).

## What is embedded

- PR and issue title plus body, and comment, review, and review-comment bodies
  from active repositories, never code, diffs, or commits
  (`internal/db/queries_semantic.go`).
- Comment sources must include the `comment` event type: Bitbucket persists
  conversation comments under it, not `issue_comment`
  (`internal/db/queries_semantic.go`).
- A comment embeds its body alone, so renaming an item does not re-embed its
  comments (`internal/semantic/mirror.go::documentContent`).
- Bump `recipe` whenever the embedded text or chunk window changes, or stored
  vectors silently stop matching new ones (`internal/semantic/encoder.go::recipe`).

## Index

- The index is a rebuildable sidecar, `semantic.db` under `data_dir`, holding
  one generation for the configured model and recipe. A schema, model, or
  recipe change deletes it rather than migrating, so another model's vectors
  can never answer a query. Keep its tables out of the Forge database
  (`internal/semantic/index.go::Open`).
- Only a text change bumps a document's revision, or every sync re-embeds the
  corpus (`internal/semantic/mirror.go::Indexer.syncMirror`).
- Passes start at least a minute apart, wakes included; every sync completion
  wakes the indexer, and each pass rereads every description and comment
  (`internal/semantic/indexer.go::schedulePasses`).
- Skip a document only when the endpoint refuses that input; any other encode
  failure aborts the pass so an outage never stamps the corpus as skipped
  (`internal/semantic/indexer.go::inputRejected`).

## Ranking

- The list applies its filters without `q` or paging, then `semantic.Rank`
  scores exactly those rows and pages the ranking; cost grows with the
  filtered rows' chunks (`internal/semantic/rank.go::Rank`).
- Items with nothing embedded yet are left out, so results are partial during
  a backfill. `search_score` only orders one response.
- Filter by state on the provider owner, never after fetching: each semantic
  request ranks every candidate, and spoke responses are capped at 32 MiB.
  `kenn_forge_search_items` maps its merged and closed filters to the PR
  list's `merged` and `closed_unmerged` states
  (`internal/mcpserver/tools_read.go::Server.searchPulls`).
- The command palette's Meaning mode ranks through the same list routes; it
  keeps commands and docs local, offers **Set up** when the problem's
  `details.reason` is `semanticSearchOff`, and otherwise shows its detail
  (`frontend/src/lib/stores/keyboard/palette-semantic.ts::rankByMeaning`).
- Settings turns it on and repairs a missing local model: status reads the
  startup selection, the running index, and whether a search failed with
  `semantic.ErrModelUnavailable`; Turn on downloads, saves the default local
  recipe when none is configured, and asks for a restart
  (`internal/server/search_by_meaning.go`).
- Turn off saves only `search_by_meaning_off` and asks for a restart. Startup
  then opens no index, outranking a configured model, a listed shared server,
  and the shared choice, none of which it changes. Turn on or
  `kenn-forge embeddings local` clears the key
  (`cmd/kenn-forge/semantic.go::openSemanticSearch`).
