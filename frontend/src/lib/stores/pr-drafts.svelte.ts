import { Drafts, draftKey } from "@kenn-io/kit-ui";
import { canonicalProvider, resolvedPlatformHost, type ProviderRouteRef } from "../api/provider-routes.js";
import { repositoryKeyString } from "../api/repository-key.js";

const drafts = new Drafts<string>("forge-pull-request", {
  codec: {
    parse(value) {
      try {
        const parsed: unknown = JSON.parse(value);
        return typeof parsed === "string" ? parsed : undefined;
      } catch {
        return undefined;
      }
    },
    format: JSON.stringify,
    // Clearing the description is an unsent edit too.
    isEmpty: () => false,
    merge: mergePRDraft,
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
  return key ? drafts.get(key) : undefined;
}

export function writePRDraft(key: string | undefined, value: string): void {
  if (key) drafts.set(key, value);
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
