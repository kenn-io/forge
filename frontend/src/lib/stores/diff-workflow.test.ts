import { assert, it } from "@effect/vitest";
import { Deferred, Effect, Fiber, Layer, Ref } from "effect";
import { TestClock } from "effect/testing";
import { makeGeneratedApiLayer } from "../api/generated-api.js";
import type { DiffResponseWire, FilePreview, FilesResponseWire } from "../api/types.js";
import { makeGeneratedClient } from "../testing/generated-client.js";
import { DiffWorkflow, DiffWorkflowLive, type ProviderDiffRead } from "./diff-workflow.js";
import { FilePreviewUnavailable, FilePreviewWorkflow, FilePreviewWorkflowLive } from "./diff-preview-workflow.js";

// Each test hands the workflow its own read effect, so the API client stays unmocked.
const GeneratedApiTest = makeGeneratedApiLayer(makeGeneratedClient());

function diff(path: string): ProviderDiffRead {
  return {
    diff: { files: [{ path }] } as DiffResponseWire,
    files: { files: [{ path }] } as FilesResponseWire,
  };
}

it.layer(Layer.provide(DiffWorkflowLive, GeneratedApiTest))("selected diff reads", (it) => {
  it.effect("interrupts the old request when the diff scope changes", () =>
    Effect.gen(function* () {
      const workflow = yield* DiffWorkflow;
      const oldStarted = yield* Deferred.make<void>();
      const interrupted = yield* Ref.make(false);
      const projected = yield* Ref.make<ProviderDiffRead | null>(null);
      const oldRead = Deferred.succeed(oldStarted, undefined).pipe(
        Effect.andThen(Effect.never),
        Effect.onInterrupt(() => Ref.set(interrupted, true)),
      );

      const oldFiber = yield* Effect.forkChild(workflow.read("old", oldRead));
      yield* Deferred.await(oldStarted);
      const latestFiber = yield* Effect.forkChild(
        workflow
          .read("latest", Effect.succeed(diff("latest.ts")))
          .pipe(Effect.tap((value) => Ref.set(projected, value))),
      );

      yield* Fiber.join(latestFiber);
      yield* Fiber.await(oldFiber);
      assert.isTrue(yield* Ref.get(interrupted));
      assert.strictEqual((yield* Ref.get(projected))?.diff.files?.[0]?.path, "latest.ts");
    }),
  );
});

it.layer(Layer.provide(DiffWorkflowLive, GeneratedApiTest))("shared diff reads", (it) => {
  it.effect("shares one request between concurrent demand for the same diff", () =>
    Effect.gen(function* () {
      const workflow = yield* DiffWorkflow;
      const calls = yield* Ref.make(0);
      const started = yield* Deferred.make<void>();
      const release = yield* Deferred.make<void>();
      const result = diff("shared.ts");
      const read = Ref.update(calls, (count) => count + 1).pipe(
        Effect.andThen(Deferred.succeed(started, undefined)),
        Effect.andThen(Deferred.await(release)),
        Effect.as(result),
      );

      const first = yield* Effect.forkChild(workflow.read("selection", read));
      yield* Deferred.await(started);
      const second = yield* Effect.forkChild(workflow.read("selection", read));
      yield* Effect.yieldNow;

      assert.strictEqual(yield* Ref.get(calls), 1);
      yield* Deferred.succeed(release, undefined);
      assert.deepStrictEqual(yield* Fiber.join(first), result);
      assert.deepStrictEqual(yield* Fiber.join(second), result);
    }),
  );
});

it.layer(Layer.provide(FilePreviewWorkflowLive, GeneratedApiTest))("retained file previews", (it) => {
  it.effect("retains immutable content across navigation and expires it after five minutes", () =>
    Effect.gen(function* () {
      const workflow = yield* FilePreviewWorkflow;
      const calls = yield* Ref.make(0);
      const request = Ref.updateAndGet(calls, (count) => count + 1).pipe(
        Effect.map((count) => ({ content: `preview-${count}` }) as FilePreview),
      );
      const first = yield* workflow.read("commit-preview", request, true);
      yield* workflow.invalidateMutable;
      yield* TestClock.adjust("3 seconds");
      const returned = yield* workflow.read("commit-preview", request, true);
      assert.strictEqual(returned.content, first.content);
      assert.strictEqual(yield* Ref.get(calls), 1);

      yield* TestClock.adjust("5 minutes");
      const expired = yield* workflow.read("commit-preview", request, true);
      assert.strictEqual(expired.content, "preview-2");
    }),
  );

  it.effect("does not retain failed immutable reads", () =>
    Effect.gen(function* () {
      const workflow = yield* FilePreviewWorkflow;
      yield* Effect.result(
        workflow.read("retry-preview", Effect.fail(new FilePreviewUnavailable({ message: "not ready" })), true),
      );

      const retried = yield* workflow.read("retry-preview", Effect.succeed({ content: "ready" } as FilePreview), true);
      assert.strictEqual(retried.content, "ready");
    }),
  );
});
