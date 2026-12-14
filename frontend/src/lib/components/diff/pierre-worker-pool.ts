import { Context, Effect, Layer } from "effect";
import {
  createPierreDiffWorkerPool as createKitPierreDiffWorkerPool,
  diffTokenizeMaxLineLength,
  ensurePierreDefaultExtensions,
} from "@kenn-io/kit-ui/utils/pierre-worker-pool";
import type { WorkerPoolManager } from "@pierre/diffs/worker";

ensurePierreDefaultExtensions();

export { diffTokenizeMaxLineLength };

export function syntaxHighlightingDisabledForAutomation(): boolean {
  if (typeof navigator === "undefined" || navigator.webdriver !== true) return false;
  return globalThis.__kenn_forgeForceSyntaxHighlight !== true;
}

function createPierreDiffWorkerPool(): WorkerPoolManager | undefined {
  if (syntaxHighlightingDisabledForAutomation()) return undefined;
  return createKitPierreDiffWorkerPool({
    disableInAutomation: false,
    tokenizeMaxLineLength: diffTokenizeMaxLineLength,
  });
}

interface PierreDiffWorkerPoolService {
  readonly pool: WorkerPoolManager | undefined;
}

export class PierreDiffWorkerPool extends Context.Service<PierreDiffWorkerPool, PierreDiffWorkerPoolService>()(
  "kenn-forge/PierreDiffWorkerPool",
) {}

export const PierreDiffWorkerPoolLive = Layer.effect(PierreDiffWorkerPool)(
  Effect.gen(function* () {
    let pool: WorkerPoolManager | undefined;
    yield* Effect.addFinalizer(() => Effect.sync(() => pool?.terminate()));
    return {
      get pool() {
        return (pool ??= createPierreDiffWorkerPool());
      },
    };
  }),
);
