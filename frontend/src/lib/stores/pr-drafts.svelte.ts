import { Drafts, draftKey } from "@kenn-io/kit-ui";
import { canonicalProvider, resolvedPlatformHost, type ProviderRouteRef } from "../api/provider-routes.js";
import { repositoryKeyString } from "../api/repository-key.js";

const drafts = new Drafts("forge-pull-request");

export function prDraftKey(ref: ProviderRouteRef, number: number, field: string): string | undefined {
  if (!ref.repositoryKey) return undefined;
  return draftKey(
    canonicalProvider(ref.provider),
    resolvedPlatformHost(ref.provider, ref.platformHost),
    repositoryKeyString(ref.repositoryKey),
    String(number),
    field,
  );
}

export function readPRDraft(key: string | undefined): string | undefined {
  if (!key) return undefined;
  const value = drafts.get(key);
  if (value === undefined) return undefined;
  try {
    const parsed: unknown = JSON.parse(value);
    return typeof parsed === "string" ? parsed : undefined;
  } catch {
    return undefined;
  }
}

export function writePRDraft(key: string | undefined, value: string): void {
  if (key) drafts.set(key, JSON.stringify(value));
}

export function clearPRDraft(key: string | undefined, expected?: string): void {
  if (key && (expected === undefined || readPRDraft(key) === expected)) drafts.discard(key);
}
