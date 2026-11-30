import { Context, Effect, Layer } from "effect";
import { setCustomExtension } from "@pierre/diffs";
import { WorkerPoolManager } from "@pierre/diffs/worker";

// Pierre maps .m to Wolfram. Diffs and the repository browser pick the .m
// grammar from the file text (see file-language.ts); this default covers any
// other render that gets the grammar from the filename. The worker pool
// forwards custom mappings to its workers, and the app layer imports this
// module at startup, so the mapping is set before any file renders.
setCustomExtension("m", "objective-c");

export const diffTokenizeMaxLineLength = 180;

// Syntax highlighting is the dominant JS cost in diff-heavy e2e runs:
// the shiki worker pool loads ~1MB of worker + wasm per page and
// tokenizes every rendered hunk. Under browser automation diffs render
// as plain text instead, unless a test opts back in by setting
// globalThis.__kenn_forgeForceSyntaxHighlight = true from an init
// script (see diff-highlight-screenshot.spec.ts).
export function syntaxHighlightingDisabledForAutomation(): boolean {
  if (typeof navigator === "undefined" || navigator.webdriver !== true) return false;
  return globalThis.__kenn_forgeForceSyntaxHighlight !== true;
}

function createPierreDiffWorkerPool(): WorkerPoolManager | undefined {
  if (typeof Worker === "undefined") return undefined;
  if (syntaxHighlightingDisabledForAutomation()) return undefined;
  return new WorkerPoolManager(
    {
      workerFactory: () =>
        new Worker(new URL("./pierre-diff-worker-entry.js", import.meta.url), {
          type: "module",
        }),
      poolSize: 4,
      totalASTLRUCacheSize: 200,
    },
    {
      theme: { dark: "pierre-dark", light: "pierre-light" },
      lineDiffType: "word",
      tokenizeMaxLineLength: diffTokenizeMaxLineLength,
    },
  );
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
