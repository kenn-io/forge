import { Drafts, draftKey } from "@kenn-io/kit-ui";
import { canonicalProvider, resolvedPlatformHost, type ProviderRouteRef } from "../api/provider-routes.js";
import { repositoryKeyString } from "../api/repository-key.js";
import type { DiffReviewLineRange } from "./diff-review-draft.svelte.js";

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

export interface PRLineDraft {
  range: DiffReviewLineRange;
  body: string;
}

export function readPRLineDraft(key: string | undefined): PRLineDraft | undefined {
  const value = readPRDraft(key);
  return value === undefined ? undefined : (JSON.parse(value) as PRLineDraft);
}

// An empty body removes the draft, so a blank composer is never restored.
export function writePRLineDraft(key: string | undefined, draft: PRLineDraft): void {
  if (!key) return;
  if (draft.body) writePRDraft(key, JSON.stringify(draft));
  else drafts.discard(key);
}

export function takePRDraft(key: string | undefined): string | undefined {
  const text = readPRDraft(key);
  if (key) drafts.discard(key);
  return text;
}

export function restorePRDraft(key: string | undefined, text: string | undefined): void {
  if (!key || text === undefined) return;
  const typed = readPRDraft(key);
  writePRDraft(key, typed ? `${text}\n${typed}` : text);
}

export function isSendingPRDraft(key: string | undefined): boolean {
  return key !== undefined && drafts.sending(key);
}

// Takes the draft while save runs and puts it back if save rejects.
export async function sendPRDraft(key: string | undefined, save: () => Promise<unknown>): Promise<void> {
  try {
    if (key && readPRDraft(key) !== undefined) await drafts.send(key, save);
    else await save();
  } catch {
    // The mutation reports its own failure.
  }
}
