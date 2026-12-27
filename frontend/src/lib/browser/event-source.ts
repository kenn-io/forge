import { Context, Effect, Layer } from "effect";
import { TransientTransportError } from "../api/effect-errors.js";

export interface EventSourceLike extends EventTarget {
  close(): void;
}

export class EventSourceFactory extends Context.Service<
  EventSourceFactory,
  {
    readonly open: (url: string) => Effect.Effect<EventSourceLike, TransientTransportError>;
  }
>()("kenn-forge/browser/EventSourceFactory") {}

export const EventSourceFactoryLive = Layer.succeed(EventSourceFactory)({
  open: (url) =>
    Effect.try({
      try: () => new EventSource(url),
      catch: (cause) => TransientTransportError.make({ operation: `open EventSource ${url}`, cause }),
    }),
});

export const openEventSource = Effect.fn("EventSource.open")(function* (url: string) {
  const factory = yield* EventSourceFactory;
  return yield* Effect.acquireRelease(factory.open(url), (source) => Effect.sync(() => source.close()));
});
