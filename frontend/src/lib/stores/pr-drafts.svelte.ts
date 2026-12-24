import { Drafts, draftKey } from "@kenn-io/kit-ui";
import { canonicalProvider, resolvedPlatformHost, type ProviderRouteRef } from "../api/provider-routes.js";
import { repositoryKeyString } from "../api/repository-key.js";
import type { DiffReviewLineRange } from "./diff-review-draft.svelte.js";

// Values are stored as JSON strings, so a failed send joins the decoded texts.
const drafts = new Drafts("forge-pull-request", {
  codec: {
    parse: (text) => text,
    format: (text) => text,
    isEmpty: (text) => text === "",
    merge: (failed, newer) => JSON.stringify(mergePRDraft(JSON.parse(failed) as string, JSON.parse(newer) as string)),
  },
});

function mergePRDraft(failed: string, newer: string): string {
  return newer ? `${failed}\n${newer}` : failed;
}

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

// Each range's text has its own key, so sendPRDraft can take it and put it back.
// `<file key>:range` points at the last range typed on.
export function readPRLineDraft(
  fileKey: string | undefined,
  textKey: (range: DiffReviewLineRange) => string | undefined,
): PRLineDraft | undefined {
  if (!fileKey) return undefined;
  try {
    const range = JSON.parse(drafts.get(`${fileKey}:range`) ?? "null") as DiffReviewLineRange | null;
    const body = typeof range?.line === "number" ? readPRDraft(textKey(range)) : undefined;
    return range && body ? { range, body } : undefined;
  } catch {
    return undefined;
  }
}

// The head the text was first typed against. Later edits keep it.
export function readPRLineHead(textKey: string | undefined): string | undefined {
  return readPRDraft(textKey && `${textKey}:head`);
}

// An empty body removes the text, so a blank composer is never restored.
export function writePRLineDraft(
  fileKey: string | undefined,
  textKey: string | undefined,
  { range, body }: PRLineDraft,
): void {
  if (!fileKey) return;
  if (textKey && readPRDraft(textKey) === undefined) writePRDraft(`${textKey}:head`, range.diff_head_sha ?? "");
  if (body) writePRDraft(textKey, body);
  else takePRDraft(textKey);
  drafts.set(`${fileKey}:range`, JSON.stringify(range));
}

export function takePRDraft(key: string | undefined): string | undefined {
  const text = readPRDraft(key);
  if (key) drafts.discard(key);
  return text;
}

export function restorePRDraft(key: string | undefined, text: string | undefined): void {
  if (!key || text === undefined) return;
  const typed = readPRDraft(key);
  writePRDraft(key, mergePRDraft(text, typed ?? ""));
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
