import { Drafts, draftKey, jsonCodec } from "@kenn-io/kit-ui";

/** Unsaved text for a note, with the digest of the file version it was typed against. */
export interface DocsDraft {
  text: string;
  digest: string;
}

const drafts = new Drafts<DocsDraft>("forge-docs", {
  codec: {
    ...jsonCodec((value): value is DocsDraft => {
      const draft = value as Partial<DocsDraft> | null;
      return typeof draft?.text === "string" && typeof draft.digest === "string";
    }),
    // Clearing a note is an edit too.
    isEmpty: () => false,
    // Joined text was typed against two versions, so it matches none and a save is refused.
    merge: (moved, existing) => ({ text: `${moved.text}\n${existing.text}`, digest: "joined" }),
  },
});

const trackedKeys = new Set<string>();

function trackDraftKey(folder: string, doc: string): string {
  const key = draftKey(folder, doc);
  trackedKeys.add(key);
  return key;
}

// A draft can outlive the workspace that wrote or renamed it.
if (typeof window !== "undefined") {
  window.addEventListener("beforeunload", (event) => {
    for (const key of trackedKeys) {
      if (drafts.inMemoryOnly(key)) {
        event.preventDefault();
        return;
      }
    }
  });
}

export function readDocsDraft(folder: string, doc: string): DocsDraft | undefined {
  return drafts.get(draftKey(folder, doc));
}

export function writeDocsDraft(folder: string, doc: string, draft: DocsDraft): void {
  drafts.set(trackDraftKey(folder, doc), draft);
}

export function discardDocsDraft(folder: string, doc: string): void {
  drafts.discard(draftKey(folder, doc));
}

export function moveDocsDraft(folder: string, from: string, to: string): boolean {
  return drafts.move(trackDraftKey(folder, from), trackDraftKey(folder, to));
}

/** Whether the draft lasts only until the page is closed or reloaded. */
export function docsDraftIsTemporary(folder: string, doc: string): boolean {
  return drafts.inMemoryOnly(draftKey(folder, doc));
}
