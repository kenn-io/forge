---
type: Reference
title: "Semantic Search"
description: "Guidance for changing the embedding index, its configuration, or semantic ranking of the pull request and issue lists."
generated: { by: claude-code/claude-opus-5-6, at: "2026-12-22T11:22:21Z" }
---

# Semantic Search

Use this document when changing the embedding index, its configuration, or
semantic ranking of the pull request and issue lists.

## Ownership

- `[embeddings]` is kit's `embedconfig.Embedder`; the zero value disables
  semantic search and is omitted on save. Put Forge-specific settings beside
  it, never inside it (`internal/config/config.go::Config`).
- `local_embeddings = "builtin"` selects the built-in server. A configured endpoint takes precedence. `local_embeddings = "auto"` prefers Ollama. Local discovery runs per request and per index pass; its recipe and API key stay fixed while the index is open.
- The encoder and its API key are resolved when the index opens, at startup or on
  Turn on. A hand edit to `[embeddings]` while the index is open needs a
  restart, or Turn off and then Turn on
  (`internal/server/configreload/config_reload.go::StartupConfigSnapshot`).
- A stock Nomic recipe upgrades to Granite at load, including one saved at
  Ollama's default address, except on Intel Macs
  (`internal/config/local_embeddings.go::upgradeStockNomic`).
- On Intel Macs, `nomic-embed-text` at Ollama's default address counts as local,
  so discovery can explain when Ollama cannot serve it
  (`cmd/kenn-forge/embeddings_cli.go::localEmbeddingDeps.useOllama`).
- Built-in setup shares consent across apps; Ollama and saved config do not record it. An unconfigured provider owner reads that choice at launch and on Turn on (`cmd/kenn-forge/semantic.go`). Launch saves no recipe. A shared server that lists `kenn-forge` comes before that choice.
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
- Queries and document batches discover the local endpoint on demand.
  A successful lookup clears the last model error; cancellation preserves it
  (`internal/semantic/encoder.go::Encoder.resolveEndpoint`).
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
  keeps commands and docs local, shows keyword results with the reason when the
  problem's `details.reason` is `semanticSearchOff` or
  `semanticSearchUnavailable`, and otherwise shows its detail. Only
  `semanticSearchOff` offers **Set up**
  (`frontend/src/lib/stores/keyboard/palette-semantic.ts::rankByMeaning`).
- `kenn_forge_search_items` also falls back to keywords on both reasons, with a `keyword_results` hint. The list routes
  return the 503, since a bare array has nowhere to say why. A chosen server
  that is down stays an error everywhere.
- Settings status reads the current selection, the running index, and its last
  model error. While off, it checks what Turn on would use, so a server recorded
  since startup counts. Turn on saves no recipe when that is a server address,
  so the recorded server stays the source. Otherwise it saves the default local
  recipe when none is configured.
  A failed local install can be retried from Settings.
- Turn on and Turn off save first, then close the old index before opening the
  new one, because opening with another model deletes `semantic.db`. Closing
  stops indexing and waits only for SQLite readers. A search still embedding
  its query can fail when it reaches the closed index
  (`internal/semantic/live.go::Live.Replace`).
- `kenn-forge embeddings local` posts Turn on to a running Forge even when the
  settings on disk already match, because the running index may use another
  server (`cmd/kenn-forge/embeddings_cli.go::turnOnEmbeddings`).
- `kenn-forge embeddings local` asks for consent only with
  `--embedding-server`, which can send text off the computer
  (`cmd/kenn-forge/embeddings_cli.go`).
- Turn off saves only `search_by_meaning_off`. Forge
  then opens no index, outranking a configured model, a listed shared server,
  and the shared choice, none of which it changes. Turn on or
  `kenn-forge embeddings local` clears the key
  (`cmd/kenn-forge/semantic.go::openSemanticSearch`).
