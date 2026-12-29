import { assert, it } from "@effect/vitest";
import { Context, Deferred, Effect, Fiber, Layer, Queue, Ref } from "effect";
import { TestClock } from "effect/testing";
import { ApiProblemError } from "../api/effect-errors.js";
import { EventSourceFactory, type EventSourceLike } from "../browser/event-source.js";
import {
  ProviderEventsCheckpointLive,
  providerEventsProgram,
  type ProviderEvent,
  type ProviderEventsConnectionState,
} from "./provider-events-workflow.js";

class TestEventSource extends EventTarget implements EventSourceLike {
  readonly url: string;
  closed = false;

  constructor(url: string) {
    super();
    this.url = url;
  }

  close(): void {
    this.closed = true;
  }
}

class ProviderEventsProbe extends Context.Service<
  ProviderEventsProbe,
  {
    readonly awaitSource: Effect.Effect<TestEventSource>;
    readonly opened: Queue.Queue<TestEventSource>;
    readonly sourceCount: Effect.Effect<number>;
    readonly sources: Array<TestEventSource>;
  }
>()("kenn-forge/testing/ProviderEventsProbe") {}

const probeLayer = Layer.effect(
  ProviderEventsProbe,
  Effect.gen(function* () {
    const opened = yield* Queue.unbounded<TestEventSource>();
    const sources: Array<TestEventSource> = [];
    return {
      awaitSource: Queue.take(opened),
      sourceCount: Effect.sync(() => sources.length),
      sources,
      opened,
    };
  }),
);

const factoryLayer = Layer.effect(
  EventSourceFactory,
  Effect.gen(function* () {
    const probe = yield* ProviderEventsProbe;
    return {
      open: (url: string) =>
        Effect.gen(function* () {
          const source = new TestEventSource(url);
          probe.sources.push(source);
          yield* Queue.offer(probe.opened, source);
          return source;
        }),
    };
  }),
);

const ProviderEventsTest = Layer.mergeAll(Layer.provideMerge(factoryLayer, probeLayer), ProviderEventsCheckpointLive);

function emitOpen(source: TestEventSource): void {
  source.dispatchEvent(new Event("open"));
}

function emitFrame(source: TestEventSource, type: string, data: unknown, lastEventId: string): void {
  source.dispatchEvent(
    new MessageEvent(type, {
      data: JSON.stringify(data),
      lastEventId,
    }),
  );
}

function emitError(source: TestEventSource): void {
  source.dispatchEvent(new Event("error"));
}

it.layer(ProviderEventsTest)("provider event checkpoint resume", (it) => {
  it.effect("reconnects from the last accepted event id and exposes the reconnecting state", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const states: Array<ProviderEventsConnectionState> = [];
      const events: Array<ProviderEvent> = [];
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onState: (state) => states.push(state),
          onEvent: (event) =>
            Effect.sync(() => {
              events.push(event);
            }),
        }),
      );
      const first = yield* probe.awaitSource;

      emitOpen(first);
      emitFrame(first, "worklists_changed", { worklist_id: 1 }, "7");
      emitError(first);
      yield* Effect.yieldNow;

      assert.deepStrictEqual(states, ["connecting", "connected", "reconnecting"]);
      assert.strictEqual(events.length, 1);
      assert.isTrue(first.closed);

      yield* TestClock.adjust("1 second");
      const second = yield* probe.awaitSource;

      assert.strictEqual(second.url, "/api/v1/events?since=7");
      yield* Fiber.interrupt(fiber);
    }),
  );
});

it.layer(ProviderEventsTest)("workflow run activity", (it) => {
  it.effect("decodes repository identity for an Actions refresh", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const events = yield* Queue.unbounded<ProviderEvent>();
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onState: () => undefined,
          onEvent: (event) => Queue.offer(events, event).pipe(Effect.asVoid),
        }),
      );
      const source = yield* probe.awaitSource;
      emitOpen(source);
      emitFrame(
        source,
        "workflow_runs_changed",
        { provider: "github", platform_host: "github.com", platform_repo_id: 1107 },
        "1",
      );
      const event = yield* Queue.take(events);
      assert.strictEqual(event.type, "workflow_runs_changed");
      if (event.type === "workflow_runs_changed") assert.strictEqual(event.payload.platform_repo_id, 1107);
      yield* Fiber.interrupt(fiber);
    }),
  );
});

it.layer(ProviderEventsTest)("deferred merge completion", (it) => {
  it.effect("decodes a deferred merge that added the pull request to the merge queue", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const events = yield* Queue.unbounded<ProviderEvent>();
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onState: () => undefined,
          onEvent: (event) => Queue.offer(events, event).pipe(Effect.asVoid),
        }),
      );
      const source = yield* probe.awaitSource;
      emitOpen(source);
      emitFrame(
        source,
        "deferred_merge_completed",
        {
          provider: "github",
          platform_host: "github.com",
          repo_path: "acme/widget",
          owner: "acme",
          name: "widget",
          number: 42,
          head_sha: "2222222",
          status: "queued",
          merged: false,
          completed_at: "2026-07-10T15:00:00Z",
        },
        "1",
      );
      const event = yield* Queue.take(events);
      assert.strictEqual(event.type, "deferred_merge_completed");
      if (event.type === "deferred_merge_completed") assert.strictEqual(event.payload.status, "queued");
      yield* Fiber.interrupt(fiber);
    }),
  );
});

it.layer(ProviderEventsTest)("workspace lifecycle events", (it) => {
  it.effect("decodes workspace creation, status, and confirmed deletion events", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const events = yield* Queue.unbounded<ProviderEvent>();
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: (event) => Queue.offer(events, event),
        }),
      );
      const source = yield* probe.awaitSource;
      emitOpen(source);

      emitFrame(source, "workspace_created", { id: "ws-1", created: false }, "1");
      emitFrame(source, "workspace_status", { id: "ws-1", status: "ready" }, "2");
      emitFrame(
        source,
        "workspace_deleted",
        {
          workspace_id: "ws-1",
          provider: "github",
          platform_host: "github.com",
          repo_path: "acme/widget",
          owner: "acme",
          name: "widget",
          number: 42,
          item_type: "pull_request",
        },
        "3",
      );

      const created = yield* Queue.take(events);
      assert.strictEqual(created.type, "workspace_created");
      if (created.type === "workspace_created") {
        assert.strictEqual(created.payload.id, "ws-1");
        assert.isFalse(created.payload.created);
      }
      const status = yield* Queue.take(events);
      assert.strictEqual(status.type, "workspace_status");
      if (status.type === "workspace_status") {
        assert.strictEqual(status.payload.id, "ws-1");
        assert.strictEqual(status.payload.status, "ready");
      }
      const deleted = yield* Queue.take(events);
      assert.strictEqual(deleted.type, "workspace_deleted");
      if (deleted.type === "workspace_deleted") {
        assert.strictEqual(deleted.payload.workspace_id, "ws-1");
        assert.strictEqual(deleted.payload.repo_path, "acme/widget");
        assert.strictEqual(deleted.payload.item_type, "pull_request");
      }
      yield* Fiber.interrupt(fiber);
    }),
  );
});

it.layer(ProviderEventsTest)("hub availability events", (it) => {
  it.effect("decodes hub connection state on the existing provider stream", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const events = yield* Queue.unbounded<ProviderEvent>();
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: (event) => Queue.offer(events, event),
        }),
      );
      const source = yield* probe.awaitSource;
      emitOpen(source);

      emitFrame(source, "hub_connection_changed", { connected: false }, "4");

      const event = yield* Queue.take(events);
      assert.strictEqual(event.type, "hub_connection_changed");
      if (event.type === "hub_connection_changed") {
        assert.isFalse(event.payload.connected);
      }
      yield* Fiber.interrupt(fiber);
    }),
  );
});

it.layer(ProviderEventsTest)("provider event acknowledgement", (it) => {
  it.effect("advances the checkpoint only after event handling succeeds", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const accepted = yield* Deferred.make<void>();
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: () => Deferred.await(accepted),
        }),
      );
      const first = yield* probe.awaitSource;

      emitOpen(first);
      emitFrame(first, "worklists_changed", { worklist_id: 1 }, "11");
      emitError(first);
      yield* TestClock.adjust("1 second");
      assert.strictEqual(yield* probe.sourceCount, 1);

      yield* Deferred.succeed(accepted, undefined);
      yield* TestClock.adjust("1 second");
      const second = yield* probe.awaitSource;
      assert.strictEqual(second.url, "/api/v1/events?since=11");
      yield* Fiber.interrupt(fiber);
    }),
  );

  it.effect("handles a full replay of 256 missed events without reconnecting", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const events = yield* Queue.unbounded<ProviderEvent>();
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: (event) => Queue.offer(events, event).pipe(Effect.asVoid),
        }),
      );
      const source = yield* probe.awaitSource;
      emitOpen(source);
      for (let id = 1; id <= 256; id++) emitFrame(source, "worklists_changed", { worklist_id: id }, String(id));
      for (let i = 0; i < 256 && !source.closed && (yield* Queue.size(events)) < 256; i++) yield* Effect.yieldNow;
      assert.strictEqual((yield* Queue.takeAll(events)).length, 256);
      assert.isFalse(source.closed);
      yield* Fiber.interrupt(fiber);
    }),
  );

  it.effect("reconnects from the last buffered checkpoint when callback pressure overflows", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const firstHandling = yield* Deferred.make<void>();
      const releaseFirst = yield* Deferred.make<void>();
      let handled = 0;
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: () => {
            handled++;
            return handled === 1
              ? Deferred.succeed(firstHandling, undefined).pipe(Effect.andThen(Deferred.await(releaseFirst)))
              : Effect.void;
          },
        }),
      );
      const first = yield* probe.awaitSource;
      emitOpen(first);
      emitFrame(first, "worklists_changed", { worklist_id: 1 }, "1");
      yield* Deferred.await(firstHandling);
      for (let id = 2; id <= 514; id++) emitFrame(first, "worklists_changed", { worklist_id: 1 }, String(id));

      yield* Deferred.succeed(releaseFirst, undefined);
      for (let i = 0; i < 514 && !first.closed; i++) yield* Effect.yieldNow;
      yield* TestClock.adjust("1 second");
      const second = yield* probe.awaitSource;

      assert.strictEqual(handled, 513);
      assert.strictEqual(second.url, "/api/v1/events?since=513");
      yield* Fiber.interrupt(fiber);
    }),
  );
});

it.layer(ProviderEventsTest)("provider event reconnect reset", (it) => {
  it.effect("resets reconnect delay after a connection opens", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const connected = yield* Deferred.make<void>();
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onState: (state) => {
            if (state === "connected") Effect.runSync(Deferred.succeed(connected, undefined));
          },
        }),
      );
      const first = yield* probe.awaitSource;

      emitError(first);
      yield* TestClock.adjust("1 second");
      const second = yield* probe.awaitSource;
      emitError(second);
      yield* TestClock.adjust("2 seconds");
      const third = yield* probe.awaitSource;
      emitOpen(third);
      yield* Deferred.await(connected);
      emitError(third);
      yield* Effect.yieldNow;
      yield* TestClock.adjust("1 second");
      yield* Effect.yieldNow;

      assert.strictEqual(yield* probe.sourceCount, 4);
      yield* Fiber.interrupt(fiber);
    }),
  );
});

it.layer(ProviderEventsTest)("provider event checkpoint monotonicity", (it) => {
  it.effect("does not let an older overlapping owner move the shared checkpoint backward", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const firstHandling = yield* Deferred.make<void>();
      const releaseFirst = yield* Deferred.make<void>();
      const firstFiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: () => Deferred.succeed(firstHandling, undefined).pipe(Effect.andThen(Deferred.await(releaseFirst))),
        }),
      );
      const first = yield* probe.awaitSource;
      emitOpen(first);
      emitFrame(first, "worklists_changed", { worklist_id: 1 }, "10");
      yield* Deferred.await(firstHandling);

      const secondAccepted = yield* Deferred.make<void>();
      const secondFiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: () => Deferred.succeed(secondAccepted, undefined),
        }),
      );
      const second = yield* probe.awaitSource;
      emitOpen(second);
      emitFrame(second, "worklists_changed", { worklist_id: 1 }, "20");
      yield* Deferred.await(secondAccepted);
      yield* Effect.yieldNow;

      yield* Deferred.succeed(releaseFirst, undefined);
      yield* Effect.yieldNow;
      yield* Fiber.interrupt(firstFiber);
      yield* Fiber.interrupt(secondFiber);

      const replacement = yield* Effect.forkChild(providerEventsProgram({ url: "/api/v1/events" }));
      const third = yield* probe.awaitSource;
      assert.strictEqual(third.url, "/api/v1/events?since=20");
      yield* Fiber.interrupt(replacement);
    }),
  );

  it.effect("lets a reconciled stale frame establish a lower server epoch", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const firstAccepted = yield* Deferred.make<void>();
      const firstFiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: () => Deferred.succeed(firstAccepted, undefined),
        }),
      );
      const first = yield* probe.awaitSource;
      emitOpen(first);
      emitFrame(first, "worklists_changed", { worklist_id: 1 }, "100");
      yield* Deferred.await(firstAccepted);
      yield* Effect.yieldNow;
      yield* Fiber.interrupt(firstFiber);

      const staleAccepted = yield* Deferred.make<void>();
      const secondFiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: () => Deferred.succeed(staleAccepted, undefined),
        }),
      );
      const second = yield* probe.awaitSource;
      assert.strictEqual(second.url, "/api/v1/events?since=100");
      emitOpen(second);
      emitFrame(second, "reconnect.stale", {}, "1");
      yield* Deferred.await(staleAccepted);
      yield* Effect.yieldNow;
      yield* Fiber.interrupt(secondFiber);

      const thirdFiber = yield* Effect.forkChild(providerEventsProgram({ url: "/api/v1/events" }));
      const third = yield* probe.awaitSource;
      assert.strictEqual(third.url, "/api/v1/events?since=1");
      yield* Fiber.interrupt(thirdFiber);
    }),
  );

  it.effect("interrupts an older owner before it can project after a replacement", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const visible = yield* Ref.make("initial");
      const firstStarted = yield* Deferred.make<void>();
      const releaseFirst = yield* Deferred.make<void>();
      const firstFiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: () =>
            Deferred.succeed(firstStarted, undefined).pipe(
              Effect.andThen(Deferred.await(releaseFirst)),
              Effect.andThen(Ref.set(visible, "old")),
            ),
        }),
      );
      const first = yield* probe.awaitSource;
      emitOpen(first);
      emitFrame(first, "worklists_changed", { worklist_id: 1 }, "10");
      yield* Deferred.await(firstStarted);

      const secondAccepted = yield* Deferred.make<void>();
      const secondFiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: () => Ref.set(visible, "new").pipe(Effect.andThen(Deferred.succeed(secondAccepted, undefined))),
        }),
      );
      const second = yield* probe.awaitSource;
      emitOpen(second);
      emitFrame(second, "worklists_changed", { worklist_id: 1 }, "20");
      yield* Deferred.await(secondAccepted);
      yield* Deferred.succeed(releaseFirst, undefined);
      yield* Effect.yieldNow;

      assert.strictEqual(yield* Ref.get(visible), "new");
      assert.isTrue(first.closed);
      yield* Fiber.interrupt(firstFiber);
      yield* Fiber.interrupt(secondFiber);
    }),
  );
});

it.layer(ProviderEventsTest)("background tab catch-up", (it) => {
  it.effect("reports a missing selected pull when the tab becomes visible", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const failures: ApiProblemError[] = [];
      const missing = new ApiProblemError({
        operation: "refresh selected pull",
        problem: { code: "notFound", detail: "pull not found", title: "Not found", type: "about:blank" },
      });
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          waitedForVisibility: true,
          onEvent: (event) => (event.type === "reconnect.stale" ? Effect.fail(missing) : Effect.void),
          onConsequenceFailure: (failure) => failures.push(failure),
        }),
      );
      emitOpen(yield* probe.awaitSource);
      yield* TestClock.adjust("1 second");
      assert.deepStrictEqual(failures, [missing]);
      yield* Fiber.interrupt(fiber);
    }),
  );

  it.effect("keeps reading hub availability after a background tab fails to catch up", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const events = yield* Queue.unbounded<ProviderEvent>();
      const unavailable = new ApiProblemError({
        operation: "refresh after reconnect",
        problem: { code: "hubUnavailable", detail: "hub unavailable", title: "Hub unavailable", type: "about:blank" },
      });
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          waitedForVisibility: true,
          onEvent: (event) =>
            Queue.offer(events, event).pipe(
              Effect.andThen(event.type === "reconnect.stale" ? Effect.fail(unavailable) : Effect.void),
            ),
        }),
      );
      const source = yield* probe.awaitSource;
      emitOpen(source);
      assert.strictEqual((yield* Queue.take(events)).type, "reconnect.stale");
      yield* TestClock.adjust("1 minute");
      const retries = yield* Queue.takeAll(events);
      assert.isTrue(retries.every((event) => event.type === "reconnect.stale"));
      emitFrame(source, "hub_connection_changed", { connected: false }, "4");
      assert.strictEqual((yield* Queue.take(events)).type, "hub_connection_changed");
      assert.isFalse(source.closed);
      yield* Fiber.interrupt(fiber);
    }),
  );
});

it.layer(ProviderEventsTest)("provider event consequence recovery", (it) => {
  it.effect("replays hub unavailability before advancing its checkpoint", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const attempts = yield* Ref.make(0);
      const replayAccepted = yield* Deferred.make<void>();
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: () =>
            Ref.updateAndGet(attempts, (count) => count + 1).pipe(
              Effect.flatMap((attempt) =>
                attempt <= 3
                  ? Effect.fail(
                      new ApiProblemError({
                        operation: "refresh pull request after provider event",
                        problem: {
                          code: "hubUnavailable",
                          detail: "the federation hub is temporarily unavailable",
                          title: "Hub unavailable",
                          type: "about:blank",
                        },
                      }),
                    )
                  : Deferred.succeed(replayAccepted, undefined),
              ),
            ),
        }),
      );
      const first = yield* probe.awaitSource;
      emitOpen(first);
      emitFrame(first, "worklists_changed", { worklist_id: 1 }, "7");
      yield* TestClock.adjust("1 minute");

      const replay = yield* probe.awaitSource;
      assert.isTrue(first.closed);
      assert.strictEqual(replay.url, "/api/v1/events");
      emitOpen(replay);
      emitFrame(replay, "worklists_changed", { worklist_id: 1 }, "7");
      yield* Deferred.await(replayAccepted);
      yield* Effect.yieldNow;
      yield* Fiber.interrupt(fiber);

      const replacement = yield* Effect.forkChild(providerEventsProgram({ url: "/api/v1/events" }));
      const resumed = yield* probe.awaitSource;
      assert.strictEqual(resumed.url, "/api/v1/events?since=7");
      yield* Fiber.interrupt(replacement);
    }),
  );

  it.effect("quarantines a permanent API consequence failure and continues with later events", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const handled = yield* Ref.make(0);
      const nextAccepted = yield* Deferred.make<void>();
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: () =>
            Ref.getAndUpdate(handled, (count) => count + 1).pipe(
              Effect.flatMap((count) =>
                count === 0
                  ? Effect.fail(
                      new ApiProblemError({
                        operation: "refresh removed pull request",
                        problem: {
                          code: "pullNotFound",
                          detail: "pull request no longer exists",
                          title: "Not found",
                          type: "about:blank",
                        },
                      }),
                    )
                  : Deferred.succeed(nextAccepted, undefined),
              ),
            ),
        }),
      );
      const source = yield* probe.awaitSource;
      emitOpen(source);
      emitFrame(source, "worklists_changed", { worklist_id: 1 }, "7");
      yield* Effect.yieldNow;
      emitFrame(source, "worklists_changed", { worklist_id: 1 }, "8");
      yield* Deferred.await(nextAccepted);
      yield* Effect.yieldNow;

      assert.isFalse(source.closed);
      yield* Fiber.interrupt(fiber);
      const replacement = yield* Effect.forkChild(providerEventsProgram({ url: "/api/v1/events" }));
      const resumed = yield* probe.awaitSource;
      assert.strictEqual(resumed.url, "/api/v1/events?since=8");
      yield* Fiber.interrupt(replacement);
    }),
  );
});

it.layer(ProviderEventsTest)("provider event invalid payload", (it) => {
  it.effect("stops reconnecting and exposes disconnected state for a non-transient decode failure", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const states: Array<ProviderEventsConnectionState> = [];
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onState: (state) => states.push(state),
        }),
      );
      const source = yield* probe.awaitSource;
      emitOpen(source);

      emitFrame(source, "sync_status", { running: "yes" }, "8");
      const failure = yield* Fiber.join(fiber).pipe(Effect.flip);

      assert.strictEqual(failure._tag, "InvalidExternalPayload");
      assert.strictEqual(states.at(-1), "disconnected");
      assert.isTrue(source.closed);
      yield* TestClock.adjust("1 minute");
      assert.strictEqual(yield* probe.sourceCount, 1);
    }),
  );
});

it.layer(ProviderEventsTest)("provider event open-source interruption", (it) => {
  it.effect("closes an open source when its owner is interrupted", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const fiber = yield* Effect.forkChild(providerEventsProgram({ url: "/api/v1/events" }));
      const source = yield* probe.awaitSource;
      emitOpen(source);

      yield* Fiber.interrupt(fiber);

      assert.isTrue(source.closed);
    }),
  );
});

it.layer(ProviderEventsTest)("provider event reconnect interruption", (it) => {
  it.effect("cancels a reconnect delay when its owner is interrupted", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const fiber = yield* Effect.forkChild(providerEventsProgram({ url: "/api/v1/events" }));
      const source = yield* probe.awaitSource;
      emitOpen(source);
      emitError(source);
      yield* Effect.yieldNow;
      assert.isTrue(source.closed);

      yield* Fiber.interrupt(fiber);
      yield* TestClock.adjust("1 minute");

      assert.strictEqual(yield* probe.sourceCount, 1);
    }),
  );
});

it.layer(ProviderEventsTest)("provider data_changed coalescing", (it) => {
  it.effect("refreshes once for a burst of data_changed hints and once more after the interval", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const refreshes = yield* Queue.unbounded<ProviderEvent>();
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: (event) => Queue.offer(refreshes, event).pipe(Effect.asVoid),
        }),
      );
      const source = yield* probe.awaitSource;
      emitOpen(source);
      emitFrame(source, "data_changed", {}, "1");
      assert.strictEqual((yield* Queue.take(refreshes)).type, "data_changed");

      for (let id = 2; id <= 20; id++) emitFrame(source, "data_changed", {}, String(id));
      yield* TestClock.adjust("4900 millis");
      assert.strictEqual(yield* Queue.size(refreshes), 0);

      yield* TestClock.adjust("100 millis");
      assert.strictEqual((yield* Queue.take(refreshes)).type, "data_changed");
      yield* TestClock.adjust("1 minute");
      assert.strictEqual(yield* Queue.size(refreshes), 0);
      yield* Fiber.interrupt(fiber);

      const replacement = yield* Effect.forkChild(providerEventsProgram({ url: "/api/v1/events" }));
      const resumed = yield* probe.awaitSource;
      assert.strictEqual(resumed.url, "/api/v1/events?since=20");
      yield* Fiber.interrupt(replacement);
    }),
  );
});

it.layer(ProviderEventsTest)("provider data_changed hints during the wait", (it) => {
  it.effect("does not refresh again for hints the delayed refresh already covered", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const refreshes = yield* Queue.unbounded<ProviderEvent>();
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: (event) => Queue.offer(refreshes, event).pipe(Effect.asVoid),
        }),
      );
      const source = yield* probe.awaitSource;
      emitOpen(source);
      emitFrame(source, "data_changed", {}, "1");
      assert.strictEqual((yield* Queue.take(refreshes)).type, "data_changed");

      emitFrame(source, "data_changed", {}, "2");
      yield* TestClock.adjust("1 second");
      emitFrame(source, "data_changed", {}, "3");
      yield* TestClock.adjust("4 seconds");
      assert.strictEqual((yield* Queue.take(refreshes)).type, "data_changed");

      yield* TestClock.adjust("1 minute");
      assert.strictEqual(yield* Queue.size(refreshes), 0);
      yield* Fiber.interrupt(fiber);

      const replacement = yield* Effect.forkChild(providerEventsProgram({ url: "/api/v1/events" }));
      const resumed = yield* probe.awaitSource;
      assert.strictEqual(resumed.url, "/api/v1/events?since=3");
      yield* Fiber.interrupt(replacement);
    }),
  );
});

it.layer(ProviderEventsTest)("provider immediate data_changed", (it) => {
  it.effect("refreshes at once for a changed item and keeps later plain hints waiting", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const refreshes = yield* Queue.unbounded<ProviderEvent>();
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: (event) => Queue.offer(refreshes, event).pipe(Effect.asVoid),
        }),
      );
      const source = yield* probe.awaitSource;
      emitOpen(source);
      // Nothing is waiting yet, so this hint must not shorten a later wait.
      emitFrame(source, "data_changed", { immediate: true }, "1");
      yield* Queue.take(refreshes);

      emitFrame(source, "data_changed", {}, "2");
      yield* TestClock.adjust("1 second");
      assert.strictEqual(yield* Queue.size(refreshes), 0);

      emitFrame(source, "data_changed", { immediate: true }, "3");
      yield* TestClock.adjust(0);
      assert.strictEqual(yield* Queue.size(refreshes), 1);
      yield* Queue.take(refreshes);

      emitFrame(source, "data_changed", {}, "4");
      yield* TestClock.adjust("4900 millis");
      assert.strictEqual(yield* Queue.size(refreshes), 0);
      yield* TestClock.adjust("100 millis");
      assert.strictEqual(yield* Queue.size(refreshes), 1);
      yield* Fiber.interrupt(fiber);
    }),
  );
});

it.layer(ProviderEventsTest)("provider immediate data_changed bursts", (it) => {
  it.effect("limits how many changed items skip the wait and recovers once they stop", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      let refreshes = 0;
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: () =>
            Effect.sync(() => {
              refreshes += 1;
            }),
        }),
      );
      const source = yield* probe.awaitSource;
      emitOpen(source);
      let id = 0;
      const changeItem = Effect.suspend(() => {
        emitFrame(source, "data_changed", { immediate: true }, String(++id));
        return TestClock.adjust("100 millis");
      });

      for (let change = 0; change < 5; change++) yield* changeItem;
      assert.strictEqual(refreshes, 5);

      // Ten changes a second for a minute, against twelve ordinary refreshes.
      for (let change = 0; change < 600; change++) yield* changeItem;
      assert.isAtMost(refreshes, 5 + 24);

      yield* TestClock.adjust("1 minute");
      const settled = refreshes;
      yield* changeItem;
      yield* changeItem;
      assert.strictEqual(refreshes, settled + 2);
      yield* Fiber.interrupt(fiber);
    }),
  );
});

it.layer(ProviderEventsTest)("provider immediate data_changed after a failed refresh", (it) => {
  it.effect("waits out the interval when the lost hint is replayed", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const attempts = yield* Ref.make(0);
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: () =>
            Ref.update(attempts, (count) => count + 1).pipe(
              Effect.andThen(
                Effect.fail(
                  new ApiProblemError({
                    operation: "refresh pull requests after provider event",
                    problem: {
                      code: "hubUnavailable",
                      detail: "the federation hub is temporarily unavailable",
                      title: "Hub unavailable",
                      type: "about:blank",
                    },
                  }),
                ),
              ),
            ),
        }),
      );
      const first = yield* probe.awaitSource;
      emitOpen(first);
      emitFrame(first, "data_changed", { immediate: true }, "7");
      while (!first.closed) yield* TestClock.adjust("100 millis");
      yield* TestClock.adjust("500 millis");
      const failedAttempts = yield* Ref.get(attempts);

      const replay = yield* probe.awaitSource;
      emitOpen(replay);
      emitFrame(replay, "data_changed", { immediate: true }, "7");
      yield* TestClock.adjust("100 millis");
      assert.strictEqual(yield* Ref.get(attempts), failedAttempts);
      yield* TestClock.adjust("5 seconds");
      assert.isAbove(yield* Ref.get(attempts), failedAttempts);
      yield* Fiber.interrupt(fiber);
    }),
  );
});

it.layer(ProviderEventsTest)("provider data_changed checkpoint hold", (it) => {
  it.effect("keeps the resume position before a data_changed whose refresh has not finished", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const refreshStarted = yield* Deferred.make<void>();
      const handled: Array<string> = [];
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: (event) =>
            event.type === "data_changed"
              ? Deferred.succeed(refreshStarted, undefined).pipe(Effect.andThen(Effect.never))
              : Effect.sync(() => {
                  handled.push(event.type);
                }),
        }),
      );
      const first = yield* probe.awaitSource;
      emitOpen(first);
      emitFrame(first, "worklists_changed", { worklist_id: 1 }, "4");
      emitFrame(first, "data_changed", {}, "5");
      yield* Deferred.await(refreshStarted);
      emitFrame(first, "worklists_changed", { worklist_id: 1 }, "6");
      yield* TestClock.adjust("10 millis");
      assert.deepStrictEqual(handled, ["worklists_changed", "worklists_changed"]);

      emitError(first);
      yield* TestClock.adjust("1 second");
      const second = yield* probe.awaitSource;
      assert.strictEqual(second.url, "/api/v1/events?since=4");
      yield* Fiber.interrupt(fiber);
    }),
  );
});

it.layer(ProviderEventsTest)("provider data_changed refresh recovery", (it) => {
  it.effect("retries a lost data_changed refresh by replaying it before advancing", () =>
    Effect.gen(function* () {
      const probe = yield* ProviderEventsProbe;
      const attempts = yield* Ref.make(0);
      const replayAccepted = yield* Deferred.make<void>();
      const fiber = yield* Effect.forkChild(
        providerEventsProgram({
          url: "/api/v1/events",
          onEvent: (event) =>
            event.type !== "data_changed"
              ? Effect.void
              : Ref.updateAndGet(attempts, (count) => count + 1).pipe(
                  Effect.flatMap((attempt) =>
                    attempt <= 3
                      ? Effect.fail(
                          new ApiProblemError({
                            operation: "refresh pull requests after provider event",
                            problem: {
                              code: "hubUnavailable",
                              detail: "the federation hub is temporarily unavailable",
                              title: "Hub unavailable",
                              type: "about:blank",
                            },
                          }),
                        )
                      : Deferred.succeed(replayAccepted, undefined),
                  ),
                ),
        }),
      );
      const first = yield* probe.awaitSource;
      emitOpen(first);
      emitFrame(first, "worklists_changed", { worklist_id: 1 }, "6");
      emitFrame(first, "data_changed", {}, "7");
      yield* TestClock.adjust("1 minute");

      const replay = yield* probe.awaitSource;
      assert.isTrue(first.closed);
      assert.strictEqual(replay.url, "/api/v1/events?since=6");
      emitOpen(replay);
      emitFrame(replay, "data_changed", {}, "7");
      yield* Deferred.await(replayAccepted);
      yield* Effect.yieldNow;
      yield* Fiber.interrupt(fiber);

      const replacement = yield* Effect.forkChild(providerEventsProgram({ url: "/api/v1/events" }));
      const resumed = yield* probe.awaitSource;
      assert.strictEqual(resumed.url, "/api/v1/events?since=7");
      yield* Fiber.interrupt(replacement);
    }),
  );
});
