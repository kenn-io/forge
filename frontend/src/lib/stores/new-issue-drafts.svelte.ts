import { Drafts, draftKey, jsonCodec } from "@kenn-io/kit-ui";
import { canonicalProvider, resolvedPlatformHost, type ProviderRouteRef } from "../api/provider-routes.js";
import { repositoryKeyString } from "../api/repository-key.js";

export interface NewIssueDraft {
  title: string;
  body: string;
}

const drafts = new Drafts<NewIssueDraft>("forge-new-issue", {
  codec: {
    ...jsonCodec((value): value is NewIssueDraft => {
      const draft = value as Partial<NewIssueDraft> | null;
      return typeof draft?.title === "string" && typeof draft.body === "string";
    }),
    isEmpty: ({ title, body }) => title === "" && body === "",
    merge: (_failed, newer) => newer,
  },
});

function key(ref: ProviderRouteRef): string | undefined {
  if (!ref.repositoryKey) return undefined;
  return draftKey(
    canonicalProvider(ref.provider),
    resolvedPlatformHost(ref.provider, ref.platformHost),
    repositoryKeyString(ref.repositoryKey),
  );
}

export function readNewIssueDraft(ref: ProviderRouteRef): NewIssueDraft | undefined {
  const draft = key(ref);
  return draft ? drafts.get(draft) : undefined;
}

export function writeNewIssueDraft(ref: ProviderRouteRef, value: NewIssueDraft): void {
  const draft = key(ref);
  if (draft) drafts.set(draft, value);
}

// Another tab may have started the next issue while this one was being created.
export function discardSentIssueDraft(ref: ProviderRouteRef, sent: NewIssueDraft): void {
  const draft = key(ref);
  const kept = draft && drafts.get(draft);
  // Unlike discard, send keeps what another tab saved while storage refused this tab's text.
  if (kept && kept.title === sent.title && kept.body === sent.body) void drafts.send(draft, () => undefined);
}
