---
type: Reference
title: "Fleet Architecture"
description: "Guidance for federation topology, enrollment, snapshots, spoke routing, devbox execution targets, and peer transports."
generated: { by: claude-code/claude-opus-5-5, at: "2026-12-16T13:46:02Z" }
---

# Fleet Architecture

Use this document for federation topology, enrollment, snapshots, spoke
routing, devbox execution targets, and peer transports. Shutdown ordering lives
in [`workspace-runtime-lifecycle.md`](./workspace-runtime-lifecycle.md).

## Ownership And Topology

```text
spoke -> hub provider reads/writes  internal/providerplane, spokeapi, routepolicy
hub -> spoke provider events (SSE)  providerplane EventClient -> syncevents
spoke -> hub tunnel (WebSocket)     internal/fleettunnel (HTTP over yamux)
hub -> spoke raw snapshots          fleetapi fleet_hub, internal/fleet
hub -> spoke REST/WebSocket proxy   fleetapi fleet_proxy
enrollment and peer bearers         internal/federation, internal/federationauth
```

- A fleet is an execution view over independent daemons, not a replicated DB.
  Each host owns its local repositories, workspaces, runtimes, and mutations.
  Fleet identity is the data dir's random node ID (hub and spoke IDs must
  differ; hostnames/origins never establish identity).
- Federation requires API auth, root `base_path`, and canonical HTTPS
  `fleet.base_url`. Hub-to-spoke traffic prefers the spoke-initiated WebSocket
  tunnel (`go-yamux` from libp2p, never hashicorp's); `outbound_disabled`
  forbids direct dials while keeping the tunnel.
- Spokes have no provider failover or local provider replicas: the hub owns
  provider reads, mutations, enrichment (keyed by stable repo ID, never local
  numeric IDs), and launch specs. Spokes proxy other members through the hub
  (peers never forward requests from another peer).
- The tmux monitor reconciles tmux-owned sessions. A Rex workspace publishes its
  base shell independently, and its runtimes never reach the monitor. Snapshots
  advertise each host's `terminalBackend` and Rex readiness.
- Raw snapshots carry producer-local facts only (never aggregates) and never do
  foreground Git/tmux I/O (three demand-gated Fleet monitors keep them fresh).
  Degraded members degrade only themselves. Fleet consumes detached
  `FleetSnapshot` summaries, never Workspace managers.

## Devbox Targets

- Hubs and standalone controllers connect directly to devbox workers (bypassing
  environment proxies); spokes drop devbox work. Devboxes are execution targets
  (no browser UI, not enrolled fleet peers), with worker bearer tokens kept out
  of browser data.
- `workspaces.default_execution_target` (`devbox:<id>` or member origin/node
  ID) governs every workspace creation path and never silently falls back to
  local when unavailable.
- Devbox repo admission uses GitHub's integer repo ID; ACP chat relays carry
  whole transcript snapshots (exceeding terminal frame limits). Service workers
  keep distinct bot commit identity and human supervisor identity; revoking one
  supervisor requires rotating the shared bearer.

## Workspaces Beside Items

- The pane beside a PR or issue can show a workspace on any machine. Item detail
  lists local workspaces. Fleet snapshots discover remote workspaces, and the pane
  keeps a remote link until a local workspace replaces it or the remote one is deleted.
- Quick actions on a linked remote workspace launch on its owning machine. A
  workspace-not-found or setup conflict can trigger recovery on that machine.
  The devbox proxy preserves the worker's not-found response. The launch queue
  is keyed by item and host so a queued action can use a replacement workspace.

## Transport Trust Boundary And Browser Sign-In

- Supported fleets run over private ingress (e.g. tailnet), but HTTPS and
  federation bearers remain mandatory. An activated hub and its spokes form one
  trust domain; pending peers get enrollment/preparation routes only.
- Authorization is fail-closed against escaped paths (`CanonicalAPIPath`),
  checking exact federation protocol version (v4), active 24h activation lease,
  and per-route scope. Inbound bearers are stored as digests and bound
  atomically.
- Proxied requests drop browser credentials/cookies/forwarding headers, refuse
  redirects, validate target origin first, and buffer/bound REST bodies before
  dialing. Tunneled requests skip TLS/Host checks (authenticated by the tunnel)
  and carry a non-IP remote address so they never gain loopback privileges.
- Cross-node browser sign-in uses active `browser.login` federation bearers to
  mint single-use, short-lived, peer-bound tickets consumed only on non-API
  page loads (spokes sign in to sibling spokes via the hub). Peer-issued
  `forge_session` cookies stay valid only while the issuing peer remains active.
- Federated clone URLs require HTTPS or SSH (HTTP on loopback only).

## Provider Facts And Event Stream

- Hub launch specs commit atomically with the workspace row and bind strictly
  to stable repo identity and clone URL. Source visibility is a strict 15m hub
  lease for setup and provider-backed Git work (never renewed by runtimes;
  ad-hoc and Kata stay local). Streaming media routes bypass whole-request
  timeouts.
- `fleet.enabled` controls the spoke's hub SSE stream and tunnel live. Hub
  sends only provider-owned events; spokes re-stamp event IDs locally, hold
  provider-unavailable across the replay barrier, and resync projections before
  clearing the disconnected banner.

## Enrollment, Preparation, And Lifecycle

- Enrollment requires canonical HTTPS origins and single-use tokens (entered
  via hidden prompt, stdin, or `--token-file`; only the enrollment POST is
  pre-auth). `fleet prepare-spoke` drains provider writes/deferred merges,
  freezes notification acks, hands off content-addressed review drafts, and
  persists a retry-safe preparation seal (once quiescing starts, the write
  barrier survives restarts until `fleet abort-preparation` or activation).
- Declared membership (`fleet.declared_spokes` + an enrollment secret)
  drives the same enrollment/seal/lease protocol automatically at startup
  (single-use consumed digests, origin-bound, never revoking an existing
  enrollment before validating its replacement).
- Hub revocation records revocation before cleanup and keeps a narrowed
  notice credential for unnotified declared spokes so they learn
  `enrollmentRevoked` on next handshake. Local revocation cleanup locks
  credential install and retries until clean.
- Ordinary fleet settings reload live without overwriting enrollment-owned
  role/hub/members; role, origins, and API auth require restart. `fleet leave`
  requires a revoked enrollment and stopped daemon and keeps local workspaces.
