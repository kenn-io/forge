---
type: Reference
title: "Testing"
description: "Guidance for test lanes, provider/HTTP contract tests, Playwright/Vitest rules, and race-test architecture."
generated: { by: codex/gpt-6.1-terra, at: "2026-12-19T08:30:31Z" }
---

# Testing

Use this document for test lanes, provider/HTTP contract tests, Playwright/
Vitest rules, and race-test architecture. For everyday Go test commands and
fixtures, see [`testing-basics.md`](./testing-basics.md).

## Test Lanes And Boundaries

Pick the narrowest lane that exercises the behavior's real owner:

- **Go unit/integration:** pure backend logic, SQLite/HTTP wire contracts, and
  provider boundaries. Use `TestIntegration...` prefix for integration-tagged
  tests.
- **Vitest jsdom:** frontend data flow, filtering, menus, and stores without
  real layout.
- **Vitest browser (`*.browser.svelte.ts`):** real DOM, native focus/keyboard,
  computed styles, layout, and `matchMedia` without a server (import
  `./app.css` before measuring geometry; assert invariants on either side of
  wrap boundaries, not exact pixel thresholds).
- **Playwright mock (`frontend/tests/e2e/`):** frontend-owned rendered flows
  with intercepted APIs (cap CI workers at 7; keep tests to <=2 navigations).
- **Playwright full-stack (`frontend/tests/e2e-full/`):** flows crossing the
  built SPA, `cmd/e2e-server`, SQLite persistence, or provider fixtures. Sweep
  both Playwright lanes when changing a rendering contract.
- **Live opt-in tests:**
  - Workspace Rex lifecycle and terminal changes use a disposable Rex 1.0.1 server sharing the test's temporary filesystem:
    `KENN_FORGE_LIVE_REX_SOCKET=/path/to/server.sock go test ./internal/workspace/... ./internal/terminal ./internal/server/... ./cmd/kenn-forge -run TestLive -shuffle=on`.
    Tests that restart Rex run a private server from `KENN_FORGE_LIVE_REX_BINARY=/path/to/rex`.
    Never fake the Rex protocol in tests; default CI covers Rex only through an unreachable socket.
  - GraphQL query shape changes require
    `KENN_FORGE_LIVE_GITHUB_TESTS=1 go test ./internal/github ./platform/github -run 'TestLive.*GraphQLQueriesValidateAgainstGitHub' -shuffle=on`.
  - `acpSharedAgents` / shared-host changes require
    `KENN_FORGE_LIVE_ACP_TESTS=1 KENN_FORGE_LIVE_ACP_AGENTS='<cmd>' go test ./internal/workspace/localruntime -run TestLiveACPSharedHost`.

## Library Boundaries, Providers, And CI

- **Test Forge's wiring, not library internals:** do not assert kit-ui layout
  internals, `kwt` internals, or Kata's component suite; test Forge's wiring,
  layering, and open/close flows. Never assert literal dependency versions in
  guard tests (Renovate bumps break them). Upgrade Vite/Vitest together via
  Vite+.
- **Providers:** enforce optional provider interfaces with `var _ platform.X =
  (*T)(nil)` (`interfacecheck`). GraphQL stubs must return only the queried
  field (unexpected keys silently fall back to REST). Update hand-written
  upstreams in `internal/server/e2etest` when routes change provider calls.
  Fleet setup tests must inject every host boundary and use temp homes.
- **CI hygiene (`.github/workflows/ci.yml`):** keep Linux/Chromium coverage and
  migration checks in merge groups; only `main` saves CI caches; use exact Bun
  cache keys; install host apt packages via `eclipse-score/apt-install` (never
  `apt-get` or Playwright `--with-deps`); never fetch OS packages inside
  container fixtures. New `*_windows_test.go` files must be selected in
  `pty-windows`.

## Huma API And HTTP Discipline

- Every public Huma operation requires explicit kebab-case `OperationID`, short
  imperative `Summary`, and one taxonomy tag (verified by
  `TestHumaContractMetadata|TestRouteMetadataWalker`; regenerate via
  `make api-generate`). Keep health/terminal/proxy routes off OpenAPI unless
  promoted. Derive the transport inventory from Huma metadata.
- Generated Go clients encode params via `paramcodec.Map` (never
  `runtime.AsMap`, which formats large IDs in scientific notation).
- Wire tests go through `srv.ServeHTTP` with the generated client
  (`internal/server/apitest/` over `httptest.NewRecorder`; `internal/server/e2etest/`
  over `httptest.NewServer` for streaming/hijack/Flush). Direct handler calls
  are allowed only for `ResponseWriter` fault injection (comment why).

## Vitest, Playwright, And Terminal Fixtures

- **Vitest:** stub missing jsdom APIs once in `frontend/src/test/setup.ts`;
  keep `@lucide/svelte/icons/*` and kit-ui transitive deps in
  `optimizeDeps.include`; advance Effect `TestClock` inside `it.effect`;
  restore `process.env` in place (never reassign the object under Node 26); do
  not mutate `process.env.TZ` after workers start.
- **Playwright:** both suites run in Chromium and Firefox. Await the state the
  next assertion consumes; drain route handlers with `unrouteAll({ behavior:
  "wait" })` (`"ignoreErrors"` for `route.fetch()` proxies); drive real UI
  controls in full-stack mutation tests; scope diff locators to `.diff-area`
  and tabs to `getByRole("tab", { name })`.
- **Full-stack `cmd/e2e-server`:** block remote provider I/O explicitly; keep
  fixture Git inside `gitsafe` (leaving `HOME`/`XDG_CONFIG_HOME` intact);
  embed concrete fixtures in decorators so optional interfaces are not erased.
- **Tmux & terminal tests:** always use an isolated per-test tmux socket (never
  host tmux); wait for `claim_resize` before typing and wait for inserted text
  to flush before keys (Firefox IME); use renderer-agnostic `canvas,
  .xterm-screen` selectors; await `replay_ready` for replay tests; stop private
  tmux servers before graceful shutdown and install `testsignal.Install` /
  `testtmux.Owner` for crash cleanup.

## Concurrency, SQLite, And Race Runtime

- Keep black-box flows in separate test packages to parallelize `-race` builds.
  Use `t.Parallel()` only when touching no process-global state, `t.Setenv`,
  fixed ports, or shared resources (gate tmux/PTY pressure with
  `semaphore.Weighted`). Wrap Windows PTY test descendants in a kill-on-close
  Job Object.
- Use `internal/testutil/dbtest.Open` for ordinary DB tests (`OpenWithMigrationsAt`
  for migrations) and `workspacetest.NewManager` outside `internal/workspace`.
- **No sleeps for synchronization:** wait on channels/observers, or test
  timeouts/lifetimes in-process with `testing/synctest` over `net.Pipe` (never
  `httptest.Server`, real sockets, subprocesses, or `t.Run`/`t.Parallel` inside
  a bubble; guard shared state across fake sleeps with a mutex/atomic). Annotate
  legitimate `time.Sleep` or short deadlines outside bubbles with
  `//nolint:kennlint // sleeptest|deadlinetest: <reason>`.
- Prove snapshots at transaction boundaries, lock ownership via `TryLock`
  probes while held, and persistence at exact advertised record ceilings.
