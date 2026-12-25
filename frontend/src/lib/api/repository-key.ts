// Stable provider repository identity.
//
// Every provider identifies a repository by a positive integer ID except
// Bitbucket Cloud, which only has a repository UUID, and Tangled, which only
// has a repository DID. The API encodes that one identity as three flat fields
// (`platform_repo_id`, `bitbucket_repository_uuid`, `tangled_repository_did`);
// app code never reads or writes those fields directly. Decode them here where
// data enters and encode them here where a request leaves, so no caller can
// check half of an identity.

export type RepositoryKey =
  | { readonly kind: "id"; readonly id: number }
  | { readonly kind: "uuid"; readonly uuid: string }
  | { readonly kind: "did"; readonly did: string };

/** Flat wire encoding used by API responses (snake_case fields). */
export type RepositoryKeyWire = {
  readonly platform_repo_id?: number | null | undefined;
  readonly bitbucket_repository_uuid?: string | null | undefined;
  readonly tangled_repository_did?: string | null | undefined;
};

/** Flat wire encoding used by repository catalog responses (Go field names). */
export type RepositoryKeyCatalogWire = {
  readonly PlatformRepoID?: number | null | undefined;
  readonly BitbucketRepositoryUUID?: string | null | undefined;
  readonly TangledRepositoryDID?: string | null | undefined;
};

// Decoded keys are interned: one frozen object per identity, so reactive
// derivations that re-decode unchanged payloads keep a stable value.
const internedKeys = new Map<string, RepositoryKey>();

function intern(key: RepositoryKey): RepositoryKey {
  const canonical = repositoryKeyString(key);
  const existing = internedKeys.get(canonical);
  if (existing) return existing;
  const frozen = Object.freeze(key);
  internedKeys.set(canonical, frozen);
  return frozen;
}

export function repositoryIdKey(id: number): RepositoryKey | undefined {
  return Number.isSafeInteger(id) && id > 0 ? intern({ kind: "id", id }) : undefined;
}

export function repositoryUUIDKey(uuid: string): RepositoryKey | undefined {
  const normalized = normalizeUUID(uuid);
  return normalized ? intern({ kind: "uuid", uuid: normalized }) : undefined;
}

export function repositoryDIDKey(did: string): RepositoryKey | undefined {
  const trimmed = did.trim();
  return trimmed ? intern({ kind: "did", did: trimmed }) : undefined;
}

// A wire type must declare every identity field; a type that only models
// `platform_repo_id` would silently drop a Bitbucket Cloud UUID or Tangled DID.
type DeclaresAllKeyFields<T> = [NonNullable<T>] extends [never]
  ? []
  : [Exclude<keyof RepositoryKeyWire, keyof NonNullable<T>>] extends [never]
    ? []
    : [missingWireField: never];

/**
 * Decodes the flat wire fields. A positive ID, a non-empty UUID, or a
 * non-empty DID yields its key; none, or several at once, is not a verified
 * identity.
 */
export function repositoryKeyFromWire<T extends RepositoryKeyWire>(
  wire: T | null | undefined,
  ..._declaresAllFields: DeclaresAllKeyFields<T>
): RepositoryKey | undefined {
  if (!wire) return undefined;
  return decode(wire.platform_repo_id, wire.bitbucket_repository_uuid, wire.tangled_repository_did);
}

export function repositoryKeyFromCatalog(wire: RepositoryKeyCatalogWire | null | undefined): RepositoryKey | undefined {
  if (!wire) return undefined;
  return decode(wire.PlatformRepoID, wire.BitbucketRepositoryUUID, wire.TangledRepositoryDID);
}

/** Encodes a key as the flat request fields; an absent key encodes to nothing. */
export function repositoryKeyToWire(key: RepositoryKey | null | undefined): {
  platform_repo_id?: number;
  bitbucket_repository_uuid?: string;
  tangled_repository_did?: string;
} {
  if (!key) return {};
  switch (key.kind) {
    case "id":
      return { platform_repo_id: key.id };
    case "uuid":
      return { bitbucket_repository_uuid: key.uuid };
    case "did":
      return { tangled_repository_did: key.did };
  }
}

/**
 * Encodes a key for request schemas that require `platform_repo_id`. A UUID
 * or DID key carries `platform_repo_id: 0`, the same encoding the server emits
 * for it.
 */
export function repositoryKeyToRequiredWire(key: RepositoryKey): {
  platform_repo_id: number;
  bitbucket_repository_uuid?: string;
  tangled_repository_did?: string;
} {
  return { platform_repo_id: 0, ...repositoryKeyToWire(key) };
}

/**
 * Canonical string form, used in identity keys and persisted browser state.
 * Integer keys encode as `id|<n>`, matching the format persisted before UUID
 * keys existed, so remembered selections and drafts keep resolving.
 */
export function repositoryKeyString(key: RepositoryKey): string {
  switch (key.kind) {
    case "id":
      return `id|${key.id}`;
    case "uuid":
      return `uuid|${key.uuid}`;
    case "did":
      return `did|${key.did}`;
  }
}

/**
 * Encoding for repository route refs persisted in browser storage. Integer keys
 * keep the `platformRepoId` field stored before UUID keys existed, so saved
 * selections keep resolving.
 */
export type StoredRepositoryKey = {
  readonly platformRepoId?: number | undefined;
  readonly bitbucketRepositoryUUID?: string | undefined;
  readonly tangledRepositoryDID?: string | undefined;
};

export function repositoryKeyToStored(key: RepositoryKey | null | undefined): {
  platformRepoId?: number;
  bitbucketRepositoryUUID?: string;
  tangledRepositoryDID?: string;
} {
  if (!key) return {};
  switch (key.kind) {
    case "id":
      return { platformRepoId: key.id };
    case "uuid":
      return { bitbucketRepositoryUUID: key.uuid };
    case "did":
      return { tangledRepositoryDID: key.did };
  }
}

export function repositoryKeyFromStored(stored: StoredRepositoryKey | null | undefined): RepositoryKey | undefined {
  if (!stored) return undefined;
  return decode(stored.platformRepoId, stored.bitbucketRepositoryUUID, stored.tangledRepositoryDID);
}

export function sameRepositoryKey(a: RepositoryKey | null | undefined, b: RepositoryKey | null | undefined): boolean {
  if (!a || !b) return !a && !b;
  return repositoryKeyString(a) === repositoryKeyString(b);
}

/**
 * Whether a candidate agrees with an expected key. An unknown expectation
 * matches anything; a known one requires the same key.
 */
export function repositoryKeyAllows(
  expected: RepositoryKey | null | undefined,
  candidate: RepositoryKey | null | undefined,
): boolean {
  return !expected || sameRepositoryKey(expected, candidate);
}

function decode(
  id: number | null | undefined,
  uuid: string | null | undefined,
  did: string | null | undefined,
): RepositoryKey | undefined {
  const keys = [
    typeof id === "number" ? repositoryIdKey(id) : undefined,
    typeof uuid === "string" ? repositoryUUIDKey(uuid) : undefined,
    typeof did === "string" ? repositoryDIDKey(did) : undefined,
  ].filter((key) => key !== undefined);
  return keys.length === 1 ? keys[0] : undefined;
}

function normalizeUUID(uuid: string): string {
  let value = uuid.trim().toLowerCase();
  if (value.startsWith("{") && value.endsWith("}")) value = value.slice(1, -1).trim();
  return value;
}
