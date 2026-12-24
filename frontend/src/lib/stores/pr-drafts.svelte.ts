import { untrack } from "svelte";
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
    merge: (failed, newer) => JSON.stringify(`${JSON.parse(failed)}\n${JSON.parse(newer)}`),
  },
});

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

// Forge can give a deleted comment's or thread's ID to a new one, so the creation time is part of the key.
export function pendingEditField(comment: { id: string; created_at: string }): string {
  return `pending-edit:${comment.id}:${comment.created_at}`;
}

export function threadReplyField(thread: { id: string; created_at: string }): string {
  return `reply:${thread.id}:${thread.created_at}`;
}

// The same draft can be open in two editors, such as a split Conversation and Files view.
// Shows text typed in the other one, and closes this one when the draft is sent or cancelled there.
export function followPRDraft(
  openKey: () => string | undefined,
  show: (text: string) => void,
  close: () => void,
): void {
  let followed: string | undefined;
  $effect(() => {
    const key = openKey();
    if (key !== followed) followed = undefined;
    if (!key || isSendingPRDraft(key)) return;
    const text = readPRDraft(key);
    if (text !== undefined) {
      followed = key;
      untrack(() => show(text));
    } else if (followed) {
      followed = undefined;
      untrack(close);
    }
  });
}
