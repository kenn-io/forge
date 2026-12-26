---
type: Reference
title: "Server Runtime"
description: "Guidance for daemon startup, locks, discovery, Host/CSRF boundaries, SSE replay, OpenTelemetry tracing, activity relay, and execution workers."
generated: { by: antigravity/gemini-4-neon, at: "2026-12-14T14:47:06Z" }
---

# Server Runtime

Use this document for daemon startup, locks, discovery, Host/CSRF boundaries,
SSE replay, OpenTelemetry tracing, activity relay, and execution workers.
Federation peers live in [`fleet-architecture.md`](./fleet-architecture.md).

## Package Layout, Startup, And Locks

- `internal/server` owns `Server`, constructors, and wiring; handler domains
  live in sibling `*api` packages receiving shared mutable fields by pointer
  (`wiredServer` / `wireHandlers`). Health probes (`/healthz`, `/livez`) expose
  build commit without a bearer.
- Bare `kenn-forge` is help-only; `serve` runs foreground; `daemon start|status|
  stop|restart` manages background lifecycle. Until full routes swap in,
  `SwitchHandler` serves probes and holds other requests without spending body
  read budgets. `base_path` cannot start with `api`, `healthz`, or `livez`.
- Hub readiness does not wait for repo discovery (runs in background under
  `configReloadMu`). Provider host failures never take down the local UI:
  transient failures recover in place under `configReloadMu` via copy-on-write
  per-host state (`providerstartup.HostRecovery`); auth/config-wiring failures stay
  down until restart, reporting `provider_unavailable` (not
  `unsupported_capability`).
- **Locks & discovery (`daemon_lifecycle.go`, `runtimelock`):**
  - Canonicalize config and `data_dir` paths before hashing/locking. Lock order:
    canonical config identity -> sorted `data_dir` identities (never unlink
    `kenn-forge.lock`; only lock acquisition proves liveness).
  - Mint API tokens under the data-dir lock. Publish `daemon.<pid>.json` only
    after listening; discovery verifies live PID and direct loopback challenge
    proof before reuse.
  - Stop/restart prove the exact record before sending one SIGTERM (within
    caller's PID namespace) and wait for exit; never force-kill (PID reuse).
- **Dev & assets:** `process-compose.yml` is the sole local backend restart
  owner (no nested Air loops; watch exclusions keep generated files out; allow
  full `shutdownbudget.Total`). Restart Vite after lockfile/manifest changes.
  Precompress final assets and embed Brotli only (`serveCompressedAsset`).

## Host, Origin, And Transport Trust Boundaries

- **Host validation runs first** (DNS-rebinding boundary, before API auth,
  CSRF, and routing). Trusted forwarded-host validation adds to, never
  replaces, raw `Host` validation (`CheckHost`). Mutation CSRF uses
  `http.CrossOriginProtection` against the public authority.
- Never put mutation identity in `DELETE` request bodies (native desktop
  transport drops them). Loopback TCP is the cross-platform daemon transport;
  background startup rejects non-loopback listeners.
- Browser WebSocket origins must be HTTPS and match the Forge authority.
  `forge_auth` sets `Secure` and HSTS emits only on verified HTTPS.
- `[api.tailscale_serve]` requires API auth plus allowlisted login or
  `app_capability` header (trusted hosts only; restart-bound). Direct loopback
  bearer with no forwarding headers is the sole bypass of proxy Host handling.
- Register every new Huma operation in `providerRouteIndex` and
  `NewTransportInventory`; streaming proxy responses require explicit `Accept`
  match (`ValidateTransportAccept`).

## Tracing, Activity Relay, And Execution Workers

- **OpenTelemetry (`internal/tracing`):** opt-in via standard `OTEL_*` env
  (set service name only if unset, because agents inherit daemon env).
  Subprocess spans record executable/git subcommand only (never args/secrets).
  Wrap outgoing HTTP transports beneath ETag/budget/auth with
  `tracing.HTTPTransport` (`PeerHTTPTransport` for Forge peers only, never
  third-party APIs; never replace `http.DefaultTransport` or leave `Transport`
  nil; skip streaming `Upgrade`/`SSE`/`NDJSON` and `TraceRelay`). Browser
  exports OTLP/HTTP JSON only through the daemon `TraceRelay`.
- **Activity relay (`cmd/kenn-forge-relay`):** separate binary (no SPA/daemon
  imports), stateless and best-effort (no DB/replay; drop hints for slow
  subscribers; 20s keepalive, reconnect after 3 silent intervals). Public
  ingress verifies GitHub signatures; private feed auth stays off the public
  proxy. Keep only routing metadata (never webhook payloads/actors/secrets) and
  never break the wire format. Forge subscribes to `[[relay]]` entries via
  `Syncer.RunRelay` (upgrading legacy `[relay]` tables in place at startup),
  partitioning hints by GitHub owner (`owners` claims an owner exclusively and
  connects only while an active `github.com` repo for those owners is tracked;
  unscoped relays always connect for unassigned owners).
- **Execution workers (`devbox_worker.go`, `internal/devbox/broker.go`):**
  worker bearer authorizes execution routes only (never Serve headers or
  provider/fleet admin). The Linux GitHub broker routes by owner across
  configured organization and personal `User` installations, checks Unix peer
  UIDs and current per-user/service-account repository-ID grants before minting
  single-repo tokens (personal accounts admit only their owner; developer forks
  get git-only creds from a configured parent org; service accounts get no
  personal or fork creds and receive `Credential.Service=true`; wrapper
  closes/reopens only App-authored PRs and restricts service accounts to
  same-repo PRs in the admitted repo with no `pr list`; service workers refuse
  non-`same_repo` PR launch specs; worker clones skip wildcard `pullRefspec`).

## Event Replay (`EventHub`)

- SSE event IDs are process-scoped replay cursors; out-of-range cursors emit
  `reconnect.stale` (clients drop incremental state and refetch). Frontend
  checkpoints advance monotonically only after event effects succeed.
- `sync_status`, `config.changed`, and `hub_connection_changed` replay latest
  value to new subscribers. `Broadcast` coalesces `data_changed` bursts per
  `DataChangedInterval` (unioning repository identities; unscoped stays
  unscoped); an `ItemChange` (a relayed pull request or issue change, not checks) is sent
  at once, and spokes forward it at once; `BroadcastBuild` never coalesces.
