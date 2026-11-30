import { identityEquals, type WorkspaceItemIdentity, type WorkspaceRefLite } from "../workspace-inline.js";

// Workspace-create lifecycle tracked by canonical item identity, at module
// scope rather than in component state: the detail's local creating flag is
// cleared by route-reset effects and remounts while the POST is still in
// flight, so a selection round-trip back to the same item would re-enable
// "Create Workspace" — inviting a duplicate request and a misleading
// "workspace already exists" conflict. Pending entries always clear in the
// request's finally; confirmed creations are recorded here as well so a
// replacement detail instance WITHOUT an inline controller (focus/mobile
// views) still learns the workspace exists even when the
// response landed after unmount or a selection change.
type PendingWorkspaceCreate = {
  identity: WorkspaceItemIdentity;
  launchTargetKey: string | null;
  replacing: (WorkspaceRefLite & { hostKey: string }) | undefined;
};

let pending = $state<PendingWorkspaceCreate[]>([]);

type CreatedEntry = { identity: WorkspaceItemIdentity; ref: WorkspaceRefLite; tick: number };
let created = $state<CreatedEntry[]>([]);

// Monotonic ordering shared by creation confirmations and detail-envelope
// requests: a null envelope can only be trusted to mean "the workspace is
// gone" when its request STARTED after the creation was confirmed. Detail
// stores stamp each envelope-producing request at request start; created
// records stamp at confirmation. Comparing the two distinguishes a stale
// pre-create fetch (must not clear) from a fresh post-create fetch whose
// null is authoritative (another client deleted the workspace).
let lifecycleClock = 0;

export function nextWorkspaceLifecycleTick(): number {
  return ++lifecycleClock;
}

// Deleted workspace IDs persist for the session: a delayed create response
// can land after its workspace was already deleted from another surface
// (Workspaces tab, terminal toolbar), and publishing it would resurrect a
// dead ref. Workspace IDs are never reused, so a genuine recreation always
// arrives under a fresh ID and passes the guard. Reactive: the
// controller-less resolver masks deleted envelope IDs at render time, so a
// deletion must invalidate views currently showing the dead workspace.
let deletedIds = $state<ReadonlySet<string>>(new Set());

type PendingWorkspaceDeletion = {
  workspaceId: string;
  workspaceHostKey: string | undefined;
};

let pendingWorkspaceDeletions = $state<PendingWorkspaceDeletion[]>([]);

type PendingWorkspaceLaunch = {
  workspaceId: string;
  workspaceHostKey: string | undefined;
  targetKey: string;
  /**
   * "create" launches the first session of a new workspace, so a session already
   * there means another view did it. "existing" is a session the user asked for in
   * a workspace that has sessions; those never satisfy it.
   */
  origin: "create" | "existing";
  phase: "queued" | "launching" | "awaiting_session";
  claimToken: symbol | null;
  sessionKey?: string;
  acceptedAt?: number;
};

export type WorkspaceLaunchIntent = Readonly<Omit<PendingWorkspaceLaunch, "claimToken">>;

export type WorkspaceLaunchClaim = Readonly<{
  workspaceId: string;
  workspaceHostKey: string | undefined;
  targetKey: string;
  token: symbol;
}>;

let pendingWorkspaceLaunches = $state<PendingWorkspaceLaunch[]>([]);

function workspaceLifecycleMatches(
  entry: { workspaceId: string; workspaceHostKey: string | undefined },
  workspaceId: string,
  workspaceHostKey: string | undefined,
): boolean {
  return entry.workspaceId === workspaceId && entry.workspaceHostKey === workspaceHostKey;
}

export function beginWorkspaceDeletion(workspaceId: string, workspaceHostKey: string | undefined): void {
  if (!workspaceId || isWorkspaceDeletionPending(workspaceId, workspaceHostKey)) return;
  pendingWorkspaceDeletions = [...pendingWorkspaceDeletions, { workspaceId, workspaceHostKey }];
}

export function endWorkspaceDeletion(workspaceId: string, workspaceHostKey: string | undefined): void {
  if (!isWorkspaceDeletionPending(workspaceId, workspaceHostKey)) return;
  pendingWorkspaceDeletions = pendingWorkspaceDeletions.filter(
    (entry) => !workspaceLifecycleMatches(entry, workspaceId, workspaceHostKey),
  );
}

export function isWorkspaceDeletionPending(workspaceId: string, workspaceHostKey: string | undefined): boolean {
  return pendingWorkspaceDeletions.some((entry) => workspaceLifecycleMatches(entry, workspaceId, workspaceHostKey));
}

export function markWorkspaceIdDeleted(workspaceId: string): void {
  if (deletedIds.has(workspaceId)) return;
  const next = new Set(deletedIds);
  next.add(workspaceId);
  deletedIds = next;
}

export function isWorkspaceIdDeleted(workspaceId: string): boolean {
  return deletedIds.has(workspaceId);
}

function workspaceLaunchMatches(
  entry: PendingWorkspaceLaunch,
  workspaceId: string,
  workspaceHostKey: string | undefined,
): boolean {
  return workspaceLifecycleMatches(entry, workspaceId, workspaceHostKey);
}

export function queueWorkspaceLaunch(
  workspaceId: string,
  targetKey: string,
  workspaceHostKey: string | undefined,
  origin: PendingWorkspaceLaunch["origin"] = "create",
): void {
  const normalized = targetKey.trim();
  if (!workspaceId || !normalized) return;
  pendingWorkspaceLaunches = [
    ...pendingWorkspaceLaunches.filter((entry) => !workspaceLaunchMatches(entry, workspaceId, workspaceHostKey)),
    { workspaceId, workspaceHostKey, targetKey: normalized, origin, phase: "queued", claimToken: null },
  ];
}

export function pendingWorkspaceLaunch(
  workspaceId: string,
  workspaceHostKey: string | undefined,
): WorkspaceLaunchIntent | null {
  const entry = pendingWorkspaceLaunches.find((candidate) =>
    workspaceLaunchMatches(candidate, workspaceId, workspaceHostKey),
  );
  if (!entry) return null;
  const { claimToken: _claimToken, ...intent } = entry;
  return intent;
}

export function claimWorkspaceLaunch(
  workspaceId: string,
  workspaceHostKey: string | undefined,
): WorkspaceLaunchClaim | null {
  const entry = pendingWorkspaceLaunches.find((candidate) =>
    workspaceLaunchMatches(candidate, workspaceId, workspaceHostKey),
  );
  if (!entry || entry.phase !== "queued" || entry.claimToken !== null) return null;
  // Keep the entry visible while one view owns the request. A second live view
  // for the same workspace must suppress its empty-state launcher without
  // starting a duplicate session.
  const token = Symbol("workspace-launch-claim");
  pendingWorkspaceLaunches = pendingWorkspaceLaunches.map((candidate) =>
    workspaceLaunchMatches(candidate, workspaceId, workspaceHostKey)
      ? { ...candidate, phase: "launching", claimToken: token }
      : candidate,
  );
  return { workspaceId, workspaceHostKey, targetKey: entry.targetKey, token };
}

export function discardWorkspaceLaunch(workspaceId: string, workspaceHostKey: string | undefined): string | null {
  const entry = pendingWorkspaceLaunches.find((candidate) =>
    workspaceLaunchMatches(candidate, workspaceId, workspaceHostKey),
  );
  if (!entry || entry.phase !== "queued" || entry.claimToken !== null) return null;
  pendingWorkspaceLaunches = pendingWorkspaceLaunches.filter(
    (entry) => !workspaceLaunchMatches(entry, workspaceId, workspaceHostKey),
  );
  return entry.targetKey;
}

function ownsWorkspaceLaunchClaim(entry: PendingWorkspaceLaunch, claim: WorkspaceLaunchClaim): boolean {
  return (
    workspaceLaunchMatches(entry, claim.workspaceId, claim.workspaceHostKey) &&
    entry.phase === "launching" &&
    entry.claimToken === claim.token
  );
}

export function acceptWorkspaceLaunch(
  claim: WorkspaceLaunchClaim,
  sessionKey: string,
  acceptedAt = Date.now(),
): boolean {
  const normalizedSessionKey = sessionKey.trim();
  if (!normalizedSessionKey) return false;
  const owned = pendingWorkspaceLaunches.some((entry) => ownsWorkspaceLaunchClaim(entry, claim));
  if (!owned) return false;
  pendingWorkspaceLaunches = pendingWorkspaceLaunches.map((entry) =>
    ownsWorkspaceLaunchClaim(entry, claim)
      ? {
          ...entry,
          phase: "awaiting_session",
          claimToken: null,
          sessionKey: normalizedSessionKey,
          acceptedAt,
        }
      : entry,
  );
  return true;
}

export function failWorkspaceLaunch(claim: WorkspaceLaunchClaim): boolean {
  const owned = pendingWorkspaceLaunches.some((entry) => ownsWorkspaceLaunchClaim(entry, claim));
  if (!owned) return false;
  pendingWorkspaceLaunches = pendingWorkspaceLaunches.filter((entry) => !ownsWorkspaceLaunchClaim(entry, claim));
  return true;
}

export function completeAcceptedWorkspaceLaunch(
  workspaceId: string,
  workspaceHostKey: string | undefined,
  sessionKey: string,
): boolean {
  const matched = pendingWorkspaceLaunches.some(
    (entry) =>
      workspaceLaunchMatches(entry, workspaceId, workspaceHostKey) &&
      entry.phase === "awaiting_session" &&
      entry.sessionKey === sessionKey,
  );
  if (!matched) return false;
  pendingWorkspaceLaunches = pendingWorkspaceLaunches.filter(
    (entry) =>
      !workspaceLaunchMatches(entry, workspaceId, workspaceHostKey) ||
      entry.phase !== "awaiting_session" ||
      entry.sessionKey !== sessionKey,
  );
  return true;
}

export function expireAcceptedWorkspaceLaunch(
  workspaceId: string,
  workspaceHostKey: string | undefined,
  sessionKey: string,
  acceptedAt: number,
): boolean {
  const matched = pendingWorkspaceLaunches.some(
    (entry) =>
      workspaceLaunchMatches(entry, workspaceId, workspaceHostKey) &&
      entry.phase === "awaiting_session" &&
      entry.sessionKey === sessionKey &&
      entry.acceptedAt === acceptedAt,
  );
  if (!matched) return false;
  pendingWorkspaceLaunches = pendingWorkspaceLaunches.filter(
    (entry) =>
      !workspaceLaunchMatches(entry, workspaceId, workspaceHostKey) ||
      entry.phase !== "awaiting_session" ||
      entry.sessionKey !== sessionKey ||
      entry.acceptedAt !== acceptedAt,
  );
  return true;
}

export function beginWorkspaceCreate(
  identity: WorkspaceItemIdentity,
  launchTargetKey?: string,
  replacing?: PendingWorkspaceCreate["replacing"],
): void {
  if (isWorkspaceCreatePending(identity)) return;
  const normalizedTargetKey = launchTargetKey?.trim() ?? "";
  pending = [
    ...pending,
    { identity, launchTargetKey: normalizedTargetKey === "" ? null : normalizedTargetKey, replacing },
  ];
}

// Mutations below no-op without a state write when nothing matches:
// callers include $effect bodies, and an unconditional reassignment there
// reads and writes the same state every run (effect_update_depth_exceeded).
export function endWorkspaceCreate(identity: WorkspaceItemIdentity): void {
  if (!isWorkspaceCreatePending(identity)) return;
  pending = pending.filter((entry) => !identityEquals(entry.identity, identity));
}

export function isWorkspaceCreatePending(identity: WorkspaceItemIdentity): boolean {
  return pending.some((entry) => identityEquals(entry.identity, identity));
}

export function pendingWorkspaceCreateLaunch(identity: WorkspaceItemIdentity): string | null {
  return pending.find((entry) => identityEquals(entry.identity, identity))?.launchTargetKey ?? null;
}

export function pendingWorkspaceReplacement(identity: WorkspaceItemIdentity): PendingWorkspaceCreate["replacing"] {
  return pending.find((entry) => identityEquals(entry.identity, identity))?.replacing;
}

export function promoteWorkspaceCreateLaunch(
  identity: WorkspaceItemIdentity,
  workspaceId: string,
  workspaceHostKey: string | undefined,
  origin: PendingWorkspaceLaunch["origin"] = "create",
): void {
  const targetKey = pendingWorkspaceCreateLaunch(identity);
  if (!workspaceId || targetKey === null) return;

  // Publish the workspace-scoped intent first. Svelte batches both assignments,
  // so reactive consumers can never observe a flush where neither form exists.
  queueWorkspaceLaunch(workspaceId, targetKey, workspaceHostKey, origin);
  pending = pending.map((entry) =>
    identityEquals(entry.identity, identity) ? { ...entry, launchTargetKey: null } : entry,
  );
}

// Confirmed creation, published for every detail instance regardless of the
// optional inline controller. Kept until a fresh identity-matched detail
// envelope carries a workspace (the server is authoritative then), a
// post-confirmation envelope reports the workspace absent (deleted by
// another client), or a deletion event clears it by ID. A null envelope
// from a request that started before the confirmation is a stale
// pre-create fetch and must not drop the record.
export function recordWorkspaceCreated(identity: WorkspaceItemIdentity, ref: WorkspaceRefLite): void {
  // A create response that lost the race with its own deletion must not
  // republish the dead workspace.
  if (ref.hostKey === undefined && deletedIds.has(ref.id)) return;
  created = [
    ...created.filter((entry) => !identityEquals(entry.identity, identity)),
    { identity, ref, tick: nextWorkspaceLifecycleTick() },
  ];
}

export function createdWorkspaceRef(identity: WorkspaceItemIdentity): WorkspaceRefLite | null {
  return created.find((entry) => identityEquals(entry.identity, identity))?.ref ?? null;
}

export function reconcileWorkspaceCreated(
  identity: WorkspaceItemIdentity,
  envelopeRef: WorkspaceRefLite | null | undefined,
  envelopeTick?: number,
): void {
  const entry = created.find((e) => identityEquals(e.identity, identity));
  if (!entry) return;
  // Mirrors the host store's CreatedOverride reconcile: a same-ID envelope
  // confirms the creation (server authoritative), and any request started
  // after the confirmation is authoritative whatever it carries — absence
  // or a replacement ID means the workspace was deleted (and possibly
  // recreated) elsewhere. A stale pre-create envelope, null or carrying a
  // different (e.g. previously deleted) ID, must not erase the record.
  // This Forge's envelope never carries another machine's workspace, so only
  // a local workspace there replaces a remote record.
  const agrees =
    entry.ref.hostKey !== undefined
      ? envelopeRef != null && !deletedIds.has(envelopeRef.id)
      : (envelopeRef != null && envelopeRef.id === entry.ref.id) || (envelopeTick != null && envelopeTick > entry.tick);
  if (!agrees) return;
  created = created.filter((e) => !identityEquals(e.identity, identity));
}

// A workspace another fleet machine runs for an item, found in the fleet
// snapshot. The item's detail names only this Forge's workspaces, so this
// stands in for the detail when it names none. Each lookup replaces it, so a
// workspace deleted elsewhere drops out with the next one, and a workspace this
// tab created or reused keeps winning over it.
type DiscoveredEntry = { identity: WorkspaceItemIdentity; ref: WorkspaceRefLite };
let discovered = $state.raw<DiscoveredEntry[]>([]);

// Remote workspaces their own machine reported gone. The fleet snapshot can list
// one for a while after that, and a lookup must not bring it back.
let goneRemoteWorkspaces = new Set<string>();

function remoteWorkspaceKey(workspaceId: string, hostKey: string): string {
  return `${hostKey}\u0000${workspaceId}`;
}

export function remoteWorkspaceGone(workspaceId: string, hostKey: string): boolean {
  return goneRemoteWorkspaces.has(remoteWorkspaceKey(workspaceId, hostKey));
}

export function recordDiscoveredWorkspace(identity: WorkspaceItemIdentity, ref: WorkspaceRefLite | null): void {
  const others = discovered.filter((entry) => !identityEquals(entry.identity, identity));
  discovered = ref ? [...others, { identity, ref }] : others;
}

export function discoveredWorkspaceRef(identity: WorkspaceItemIdentity): WorkspaceRefLite | null {
  return discovered.find((entry) => identityEquals(entry.identity, identity))?.ref ?? null;
}

// Workspace resolution for detail instances WITHOUT an inline controller
// (focus/mobile views) — the controller-less mirror of the
// host store's effectiveRef. The confirmed creation record wins until
// reconciled away (it is fresher than any cached envelope), and an
// envelope still carrying a session-deleted ID is masked — the
// tombstone equivalent, since these views subscribe to no invalidation
// and their cached envelope outlives the deletion until the next fetch.
// A fresh-ID envelope stays authoritative.
export function resolveControllerlessWorkspaceRef(
  identity: WorkspaceItemIdentity,
  envelopeRef: WorkspaceRefLite | null | undefined,
): WorkspaceRefLite | null {
  envelopeRef ??= discoveredWorkspaceRef(identity);
  const created = createdWorkspaceRef(identity);
  // A same-ID envelope is the server refreshing the workspace this record
  // confirmed — its status is fresher than the confirmation snapshot.
  if (created && created.hostKey === undefined && envelopeRef?.id === created.id) return envelopeRef;
  if (created) return created;
  if (envelopeRef && !deletedIds.has(envelopeRef.id)) return envelopeRef;
  return null;
}

// Deletions arrive by workspace ID and machine (Workspaces tab, terminal
// toolbar), possibly with no detail instance mounted for the item at all.
export function clearCreatedWorkspaceById(workspaceId: string, hostKey?: string): void {
  const matches = (entry: { ref: WorkspaceRefLite }) => entry.ref.id === workspaceId && entry.ref.hostKey === hostKey;
  if (hostKey !== undefined) {
    goneRemoteWorkspaces.add(remoteWorkspaceKey(workspaceId, hostKey));
    if (discovered.some(matches)) discovered = discovered.filter((entry) => !matches(entry));
  }
  if (!created.some(matches)) return;
  created = created.filter((entry) => !matches(entry));
}

export function resetWorkspaceCreatePendingForTest(): void {
  pending = [];
  created = [];
  discovered = [];
  goneRemoteWorkspaces = new Set();
  lifecycleClock = 0;
  deletedIds = new Set();
  pendingWorkspaceDeletions = [];
  pendingWorkspaceLaunches = [];
}
