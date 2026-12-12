/**
 * Helpers that collapse server-reported per-operation mutation
 * availability (`RepoOperations` from the detail payload, with the
 * /repo settings response as fallback) into the disabled/tooltip
 * pair the detail action controls consume.
 */

import type { OperationAvailability, ProviderCapabilities, RepoOperations } from "../../api/types.js";

export type OperationGate = { unavailable: boolean; reason: string };

const availableGate: OperationGate = { unavailable: false, reason: "" };

function unavailableReason(op: OperationAvailability): string {
  const reason = op.unavailable_reason ?? "";
  if ((op.code !== "rate_limited" && op.code !== "provider_unavailable") || !op.retry_at) {
    return reason;
  }

  const retryAt = new Date(op.retry_at);
  if (Number.isNaN(retryAt.getTime())) return reason;

  const localRetryTime = retryAt.toLocaleTimeString(undefined, {
    hour: "2-digit",
    minute: "2-digit",
    hourCycle: "h23",
  });
  return reason ? `${reason}; retry at ${localRetryTime}` : `Retry at ${localRetryTime}`;
}

/**
 * Gate for one operation.
 *
 * Contract for absent entries (mirrored on the server's
 * RepoOperations doc): the current server always emits every field,
 * so `undefined` only means an older server or a payload that has
 * not loaded yet. That is "no operation-level verdict", NOT
 * "unavailable" — the control falls back to its capability gating,
 * exactly the pre-operations behavior. Treating absence as disabled
 * would blank every action against older servers and flash-disable
 * the UI on each route change.
 */
export function operationGate(op: OperationAvailability | undefined): OperationGate {
  if (op === undefined || op.available) {
    return availableGate;
  }
  return { unavailable: true, reason: unavailableReason(op) };
}

/**
 * Capabilities to render a repository's controls from. When its provider host
 * failed to start, the server cannot report what the provider supports and
 * marks every operation `provider_unavailable`. The controls then render from
 * `fallback`, and each one shows the outage through its operation gate.
 */
export function displayedCapabilities(
  repo: { capabilities?: ProviderCapabilities; operations?: RepoOperations } | undefined,
  fallback: ProviderCapabilities,
): ProviderCapabilities {
  const unavailable = Object.values(repo?.operations ?? {}).some(
    (op: OperationAvailability | undefined) => op?.code === "provider_unavailable",
  );
  if (unavailable) return fallback;
  return repo?.capabilities ?? fallback;
}

/**
 * Gate for a control backed by several operations (e.g. the label
 * picker adds and removes): the first unavailable one decides.
 */
export function firstUnavailableGate(...ops: (OperationAvailability | undefined)[]): OperationGate {
  for (const op of ops) {
    const gate = operationGate(op);
    if (gate.unavailable) return gate;
  }
  return availableGate;
}

/**
 * Whether a missing-credential gate is answered by the sign-in notice, which
 * says why the writes are off, so the control's own reason stays hidden.
 * Only github.com has an account sign-in.
 */
export function showsCredentialNotice(op: OperationAvailability | undefined, host: string): boolean {
  return op?.code === "missing_write_credential" && host.toLowerCase() === "github.com";
}
