---
type: Reference
title: "Repository Source Browser"
description: "Guidance for repository source-browser routes, bare-clone reads, ref coherence, file history, previews, or refresh behavior."
generated: { by: codex/gpt-6.1-terra, at: "2026-12-19T08:30:31Z" }
---

# Repository Source Browser

Use this document for repository source-browser routes, bare-clone reads, ref
coherence, file history, previews, or refresh behavior.

## Ownership And Identity

- The source browser is a read-only view over the repository's local bare clone.
  It does not use provider contents APIs and never reads or mutates a workspace
  worktree.
- Resolve every request through the tracked repository registry using provider,
  platform host, and canonical repository path before accepting its clone URL
  (`internal/server/repobrowserapi/handler.go::Handler.ensureRepoBrowserClone`).
- Browser reads reuse the managed bare clone partitioned by provider, host, and
  verified repository identity so identical owner/name routes cannot collide
  across providers, hosts, or route reuse
  (`internal/gitclone/repo_browser.go::Manager.repoBrowserClonePath`).
- A federation spoke resolves a hub repository descriptor before every provider-page browser read and
  records it in the spoke repository catalog before a clone is selected; descriptors never populate
  spoke-local pull or issue tables (`internal/server/spokeapi/provider_sources.go::HubProviderSource.GetRepositoryDescriptor`).

## Coherent Reads

- Branches and tags are mutable route inputs. Resolve them once per API request,
  return the resolved SHA and stale-request signal, and pin the tree, blob, or
  history read to that commit (`internal/server/repobrowserapi/handler.go::Handler.resolveRepoBrowserReadRef`).
- A caller-supplied SHA mismatch is observable staleness, not permission to read
  an old target silently (`internal/gitclone/repo_browser.go::Manager.ResolveRepoBrowserRef`).
- Commit detail is valid only when the commit is reachable from the selected
  root ref and changes the selected path; a SHA present elsewhere in the clone
  is out of scope (`internal/gitclone/repo_browser.go::Manager.RepoBrowserCommitDetail`).

## Content Boundary

- Treat paths as repository-relative literals: reject absolute paths, traversal,
  NULs, and magic pathspec interpretation
  (`internal/gitclone/repo_browser.go::cleanRepoBrowserPath`).
- Keep ref, tree, path-batch, blob, log, and history limits explicit. A browser
  request must not turn a large repository into an unbounded response or Git
  walk (`internal/gitclone/repo_browser.go::RepoBrowserTreeEntryLimit`).
- Asset responses require an immutable full commit SHA, use `nosniff`, and allow only bounded raster
  formats; SVG and other active or unsupported content stay out of same-origin asset responses
  (`internal/gitclone/repo_browser.go::repoBrowserAssetMediaTypeAllowed`).

## Refresh Model

- Startup removes old browser-only clone folders (`internal/gitclone/repo_browser.go::Manager.RemoveOldRepoBrowserCaches`).
- First access reuses the existing managed bare clone (unshallowing once if a
  `shallow` boundary exists) or creates it on demand without waiting on
  `refs/pull/*`. Only browser-visited clones (marked on disk) refresh branches
  and browser-scoped tags (`refs/kenn-forge/repo-browser/tags/*`, leaving local
  workspace `refs/tags/*` untouched) on the sync cadence, keeping tag fetches
  off the general clone hot path (`internal/server/repobrowserapi/refresh.go::Handler.RunRefreshLoop`).
  Refresh skips fetches when advertised branches, tags, and the default branch match;
  browser tags no longer advertised by the remote do not count as a change.
- Initial, refreshed, adopted, and registered browser clones validate both the advertised URL and any
  persisted origin against the exact provider-host cleartext policy before authenticated Git runs
  (`internal/gitclone/repo_browser.go::Manager.validateRepoBrowserRemote`).
- Clone refresh is independent of provider sync. A spoke refreshes only repositories with verified
  stable IDs, including lazily created clones without provider-item rows, and fails closed if the route
  loses its Git credential (`internal/gitclone/repo_browser.go::RepoBrowserRepoRef.RequireCredential`).
- Hub availability is part of provider-page admission: an existing clone cannot serve a spoke browser
  request if the hub descriptor is unavailable. Reads already scoped to a local workspace stay local
  and do not acquire this dependency.
- A missing clone shares the managed clone flight and finishes its initial fetch
  after the opening caller cancels; later callers share that bounded work rather
  than starting competing clones
  (`internal/gitclone/repo_browser.go::Manager.ensureRepoBrowserCloneLocal`).

## Related Context

- [`platform-sync-invariants.md`](./platform-sync-invariants.md): tracked
  repository identity and provider-host routing.
- [`retries-and-backoffs.md`](./retries-and-backoffs.md): bounded network retry
  policy used by clone refreshes.
