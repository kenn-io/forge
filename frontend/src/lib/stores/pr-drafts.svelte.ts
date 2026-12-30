import { untrack } from "svelte";
import { Drafts, draftKey } from "@kenn-io/kit-ui";
import { canonicalProvider, resolvedPlatformHost, type ProviderRouteRef } from "../api/provider-routes.js";
import { repositoryKeyString } from "../api/repository-key.js";
import type { DiffReviewLineRange } from "./diff-review-draft.svelte.js";

// A value is a JSON string, or an object when there is more to store. base is the
// description a description draft was typed against, or null if parts of it were
// typed against different ones. closed marks a draft whose editor the user closed,
// so it waits for them to reopen it.
interface PRDraft {
  text: string;
  base?: string | null | undefined;
  closed?: true | undefined;
}

function parsePRDraft(value: string): PRDraft | undefined {
  try {
    const parsed = JSON.parse(value) as string | PRDraft | null;
    if (typeof parsed === "string") return { text: parsed };
    return typeof parsed?.text === "string" ? parsed : undefined;
  } catch {
    return undefined;
  }
}

function formatPRDraft({ text, base, closed }: PRDraft): string {
  return JSON.stringify(base === undefined && !closed ? text : { text, base, closed });
}

const drafts = new Drafts("forge-pull-request", {
  codec: {
    parse: (text) => text,
    format: (text) => text,
    isEmpty: (text) => text === "",
    merge: (failed, newer) => {
      const first = parsePRDraft(failed);
      const second = parsePRDraft(newer);
      return first && second ? formatPRDraft(mergePRDraft(first, second)) : newer;
    },
  },
});

// Joined text keeps a base only if both parts share it; an unknown part leaves it unknown.
function mergePRDraft(failed: PRDraft, newer: PRDraft): PRDraft {
  if (!newer.text) return failed;
  const unknown = failed.base === undefined || newer.base === undefined;
  return {
    text: `${failed.text}\n${newer.text}`,
    base: failed.base === newer.base ? failed.base : unknown ? undefined : null,
  };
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

function readPREntry(key: string | undefined): PRDraft | undefined {
  const value = key ? drafts.get(key) : undefined;
  return value === undefined ? undefined : parsePRDraft(value);
}

export function readPRDraft(key: string | undefined): string | undefined {
  return readPREntry(key)?.text;
}

export function readPRDraftBase(key: string | undefined): string | null | undefined {
  return readPREntry(key)?.base;
}

export function writePRDraft(key: string | undefined, text: string, base?: string | null): void {
  if (key) drafts.set(key, formatPRDraft({ text, base }));
}

/** Keeps the draft but stops it from reopening its editor. Typing again undoes this. */
export function closePRDraft(key: string | undefined): void {
  const draft = readPREntry(key);
  if (key && draft) drafts.set(key, formatPRDraft({ ...draft, closed: true }));
}

export function isPRDraftClosed(key: string | undefined): boolean {
  return readPREntry(key)?.closed === true;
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
  writePRDraft(key, mergePRDraft({ text }, { text: typed ?? "" }).text);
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
