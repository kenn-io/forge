import { executeGeneratedApiRequest } from "../api/generated-api.js";
import {
  providerHostRouteParams,
  providerRouteParams,
  providerUsesHostRoute,
  type ProviderRouteRef,
} from "../api/provider-routes.js";

export function enqueuePrSync(ref: ProviderRouteRef, number: number) {
  return executeGeneratedApiRequest("POST asynchronous pull request synchronization", (client, signal) =>
    providerUsesHostRoute(ref)
      ? client.PullRequestsService.enqueuePrSyncOnHost({ ...providerHostRouteParams(ref), number }, { signal })
      : client.PullRequestsService.enqueuePrSync({ ...providerRouteParams(ref), number }, { signal }),
  );
}
