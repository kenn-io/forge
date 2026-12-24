import { Effect } from "effect";
import { executeGeneratedApiRequest } from "../api/generated-api.js";
import type { PullRequestRouteRef } from "../routes.js";
import { providerItemKey } from "./provider-key.js";
import { SvelteSet } from "svelte/reactivity";
import {
  canonicalProvider,
  providerHostRouteParams,
  providerRouteParams,
  providerUsesHostRoute,
  resolvedPlatformHost,
  type ProviderRouteRef,
} from "../api/provider-routes.js";
import { repositoryKeyString } from "../api/repository-key.js";

// Pull requests with a merge request in flight, whichever surface started it
// (the detail view or a row menu). Merges outlive the view that started them,
// so the state is app-wide: every row, detail, and workspace showing the PR
// marks it merging, and none of them starts a second merge.
const merging = new SvelteSet<string>();

export type PullMergeRef = Pick<ProviderRouteRef, "provider" | "platformHost" | "repositoryKey">;

/** Identifies a pull request by verified repository identity; undefined when the repository is unverified. */
export function pullMergeKey(ref: PullMergeRef, number: number): string | undefined {
  const repositoryKey = ref.repositoryKey;
  if (!repositoryKey) return undefined;
  return JSON.stringify([
    canonicalProvider(ref.provider),
    resolvedPlatformHost(ref.provider, ref.platformHost),
    repositoryKeyString(repositoryKey),
    number,
  ]);
}

export function isPullMerging(ref: PullMergeRef, number: number): boolean {
  const key = pullMergeKey(ref, number);
  return key !== undefined && merging.has(key);
}

/** Marks a pull request merging; false when a merge is already in flight. */
export function startPullMerge(key: string): boolean {
  if (merging.has(key)) return false;
  merging.add(key);
  return true;
}

export function finishPullMerge(key: string): void {
  merging.delete(key);
}

// A deferred merge can outlive both its view and the server's event history.
const deferred = new Map<string, PullRequestRouteRef>();

export function trackDeferredMerge(ref: PullRequestRouteRef): void {
  deferred.set(providerItemKey({ ...ref, platformHost: ref.platformHost ?? "" }), ref);
}

export function forgetDeferredMerge(ref: PullRequestRouteRef): void {
  deferred.delete(providerItemKey({ ...ref, platformHost: ref.platformHost ?? "" }));
}

export function reconcileDeferredMerges(
  report: (ref: PullRequestRouteRef, status: "failed" | "merged" | "queued", error?: string) => void,
) {
  return Effect.forEach(
    [...deferred],
    ([key, ref]) =>
      executeGeneratedApiRequest("GET deferred merge outcome", (client, signal) =>
        providerUsesHostRoute(ref)
          ? client.PullRequestsService.getPullOnHost(
              { ...providerHostRouteParams(ref), number: ref.number },
              { signal },
            )
          : client.PullRequestsService.getPull({ ...providerRouteParams(ref), number: ref.number }, { signal }),
      ).pipe(
        Effect.map((detail) => {
          if (detail.deferred_merge_pending || deferred.get(key) !== ref) return;
          deferred.delete(key);
          if (detail.deferred_merge_failure) report(ref, "failed", detail.deferred_merge_failure.message);
          else if (detail.merge_request.State === "merged") report(ref, "merged");
          else if (detail.merge_queue) report(ref, "queued");
        }),
      ),
    { discard: true },
  );
}
