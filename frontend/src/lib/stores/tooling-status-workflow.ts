import { Cache, Context, Duration, Effect, Layer } from "effect";
import type { ApiProblemError, TransientTransportError } from "../api/effect-errors.js";
import type { ToolingStatusBody } from "../api/generated/models/index.js";
import { GeneratedApi } from "../api/generated-api.js";

export type ServerToolingStatus = ToolingStatusBody;

interface ToolingStatusWorkflowService {
  readonly load: Effect.Effect<ServerToolingStatus | undefined, never>;
  readonly refresh: Effect.Effect<ServerToolingStatus, ApiProblemError | TransientTransportError>;
}

export class ToolingStatusWorkflow extends Context.Service<ToolingStatusWorkflow, ToolingStatusWorkflowService>()(
  "kenn-forge/ToolingStatusWorkflow",
) {}

export const ToolingStatusWorkflowLive = Layer.effect(ToolingStatusWorkflow)(
  Effect.gen(function* () {
    const api = yield* GeneratedApi;
    // refresh skips the server's short status cache, which can't see a terminal `gh auth login`.
    const fetchStatus = (refresh: boolean) =>
      api.execute("load tooling status", (signal) =>
        api.client.SystemService.getToolingStatus(refresh ? { refresh } : undefined, { signal }),
      );
    const cache = yield* Cache.make<string, ServerToolingStatus | undefined>({
      capacity: 1,
      timeToLive: Duration.infinity,
      lookup: () => fetchStatus(false).pipe(Effect.catch(() => Effect.succeed(undefined))),
    });

    return {
      load: Cache.get(cache, "standalone"),
      refresh: fetchStatus(true).pipe(Effect.tap((status) => Cache.set(cache, "standalone", status))),
    };
  }),
);
