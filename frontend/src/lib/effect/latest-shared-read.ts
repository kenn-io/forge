import { Effect, Fiber, FiberHandle, Option, SynchronizedRef } from "effect";
import type { Scope } from "effect/Scope";

interface ActiveRead<A, E> {
  readonly key: string;
  readonly fiber: Fiber.Fiber<A, E>;
}

export interface LatestSharedReadOptions {
  readonly fresh?: boolean;
}

export interface LatestSharedRead<A, E, RequestRequirements = never> {
  readonly read: (
    key: string,
    request: Effect.Effect<A, E, RequestRequirements>,
    options?: LatestSharedReadOptions,
  ) => Effect.Effect<A, E>;
  readonly invalidate: (key: string) => Effect.Effect<void>;
  readonly clear: Effect.Effect<void>;
}

export function makeLatestSharedRead<A, E, RequestRequirements = never>(): Effect.Effect<
  LatestSharedRead<A, E, RequestRequirements>,
  never,
  RequestRequirements | Scope
> {
  return Effect.gen(function* () {
    const context = yield* Effect.context<RequestRequirements>();
    const handle = yield* FiberHandle.make<A, E>();
    const active = yield* SynchronizedRef.make<ActiveRead<A, E> | undefined>(undefined);
    const read = Effect.fn("LatestSharedRead.read")(function* (
      key: string,
      request: Effect.Effect<A, E, RequestRequirements>,
      options?: LatestSharedReadOptions,
    ) {
      const fiber = yield* SynchronizedRef.modifyEffect(active, (current) =>
        Effect.gen(function* () {
          if (!options?.fresh && current?.key === key) {
            const running = yield* FiberHandle.get(handle);
            if (Option.isSome(running) && running.value === current.fiber) {
              return [current.fiber, current] as const;
            }
          }
          const nextFiber = yield* FiberHandle.run(handle, Effect.provideContext(request, context));
          return [nextFiber, { key, fiber: nextFiber }] as const;
        }),
      );
      return yield* Fiber.join(fiber);
    });
    return {
      read,
      invalidate: (key: string) =>
        SynchronizedRef.updateEffect(active, (current) =>
          current?.key === key ? FiberHandle.clear(handle).pipe(Effect.as(undefined)) : Effect.succeed(current),
        ),
      clear: SynchronizedRef.updateEffect(active, () => FiberHandle.clear(handle).pipe(Effect.as(undefined))),
    };
  });
}
