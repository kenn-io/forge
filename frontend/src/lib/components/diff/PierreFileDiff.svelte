<script lang="ts">
  import {
    PierreFileDiff as KitPierreFileDiff,
    type DiffContextScheduler,
    type LoadDiffFileContext,
  } from "@kenn-io/kit-ui/pierre-diff";
  import type { DiffLineAnnotation, SelectedLineRange, Virtualizer } from "@pierre/diffs";
  import type { WorkerPoolManager } from "@pierre/diffs/worker";
  import { Effect } from "effect";
  import { onMount } from "svelte";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import type { AppExecution } from "../../app/runtime.js";
  import { isEReader } from "../../stores/theme.svelte.js";
  import type { DiffFile } from "../../api/types.js";
  import { DiffContextPrefetch } from "./diff-context-prefetch.js";
  import {
    PierreDiffWorkerPool,
    syntaxHighlightingDisabledForAutomation,
  } from "./pierre-worker-pool.js";

  interface Props {
    file: DiffFile | null | undefined;
    active?: boolean;
    contextPrefetchIdentity?: string | undefined;
    viewMode?: "unified" | "split";
    wordWrap?: boolean;
    tabWidth?: number;
    loadFileContext?:
      | ((callbacks: {
          readonly onSuccess: (context: { readonly oldText: string; readonly newText: string }) => void;
          readonly onFailure: (message: string) => void;
          readonly onSettled: () => void;
        }) => void)
      | undefined;
    lineAnnotations?: DiffLineAnnotation<unknown>[];
    transientLineAnnotation?: DiffLineAnnotation<unknown> | null;
    selectedRange?: SelectedLineRange | null;
    selectedRanges?: SelectedLineRange[];
    enableLineSelection?: boolean;
    onLineSelected?: (selection: SelectedLineRange | null) => void;
    onGutterUtilityClick?: (selection: SelectedLineRange) => void;
    renderAnnotation?: (annotation: DiffLineAnnotation<unknown>) => HTMLElement | undefined;
    virtualizer?: Virtualizer | undefined;
  }

  const {
    file = null,
    active = true,
    contextPrefetchIdentity = "",
    viewMode = "unified",
    wordWrap = false,
    tabWidth = 4,
    loadFileContext = undefined,
    lineAnnotations = [],
    transientLineAnnotation = null,
    selectedRange = null,
    selectedRanges = [],
    enableLineSelection = false,
    onLineSelected = undefined,
    onGutterUtilityClick = undefined,
    renderAnnotation = undefined,
    virtualizer = undefined,
  }: Props = $props();

  const runtime = getAppRuntime();
  let appWorkerPool = $state.raw<WorkerPoolManager | undefined>();
  let workerPoolReady = $state(false);

  const eReader = $derived(isEReader());
  const eReaderDiffCSS = `
      :host {
        --diffs-bg-addition-override: var(--diff-add-mark);
        --diffs-bg-deletion-override: var(--diff-del-mark);
        --diffs-bg-addition-number-override: var(--diff-add-mark);
        --diffs-bg-deletion-number-override: var(--diff-del-mark);
        --diffs-addition-color-override: var(--diff-add-text);
        --diffs-deletion-color-override: var(--diff-del-text);
        --diffs-fg-number-addition-override: var(--diff-add-text);
        --diffs-fg-number-deletion-override: var(--diff-del-text);
        --diffs-bg-addition-emphasis-override: color-mix(in srgb, var(--diff-add-mark) 28%, transparent);
        --diffs-bg-deletion-emphasis-override: color-mix(in srgb, var(--diff-del-mark) 22%, transparent);
      }`;

  const kitLoadFileContext = $derived<LoadDiffFileContext | undefined>(
    loadFileContext
      ? () =>
          new Promise((resolve, reject) => {
            loadFileContext({
              onSuccess: resolve,
              onFailure: (message) => reject(new Error(message)),
              onSettled: () => {},
            });
          })
      : undefined,
  );

  const contextScheduler: DiffContextScheduler = {
    schedule(request) {
      let currentRequestedPriority = request.priority;
      let priorityExecution: AppExecution<void, never> | undefined;
      const controller = new AbortController();
      const execution = runtime.runCommand(
        Effect.gen(function* () {
          const prefetch = yield* DiffContextPrefetch;
          yield* prefetch.run({
            generation: request.generation,
            id: request.id,
            priority: request.priority,
            task: (isCancelled, currentPriority) =>
              Effect.gen(function* () {
                const cancelled = yield* isCancelled;
                if (cancelled) {
                  controller.abort();
                  return;
                }
                currentRequestedPriority = yield* currentPriority;
                yield* Effect.promise(async () => {
                  await request.run(controller.signal, () => currentRequestedPriority);
                });
              }),
          });
        }),
        {
          operation: "prefetch diff context",
          safeContext: { surface: "diff-file" },
          onFailure: () => {},
        },
      );
      return {
        setPriority(priority) {
          currentRequestedPriority = priority;
          priorityExecution?.interrupt();
          priorityExecution = runtime.runCommand(
            Effect.gen(function* () {
              const prefetch = yield* DiffContextPrefetch;
              yield* prefetch.setPriority(request.generation, request.id, priority);
            }),
            {
              operation: "prioritize diff context prefetch",
              safeContext: { surface: "diff-file" },
              onFailure: () => {},
            },
          );
        },
        cancel() {
          controller.abort();
          priorityExecution?.interrupt();
          execution.interrupt();
        },
      };
    },
  };

  onMount(() => {
    const execution = runtime.runCommand(
      Effect.gen(function* () {
        const workerPool = yield* PierreDiffWorkerPool;
        const pool = workerPool.pool;
        yield* Effect.sync(() => {
          appWorkerPool = pool;
          workerPoolReady = true;
        });
      }),
      {
        operation: "resolve Pierre diff worker pool",
        safeContext: {},
        onFailure: () => {
          workerPoolReady = true;
        },
      },
    );
    return () => {
      execution.interrupt();
    };
  });
</script>

<KitPierreFileDiff
  {file}
  {active}
  {contextPrefetchIdentity}
  {viewMode}
  {wordWrap}
  {tabWidth}
  diffIndicators={eReader ? "classic" : "bars"}
  unsafeCSS={eReader ? eReaderDiffCSS : ""}
  workerPool={appWorkerPool ?? null}
  {workerPoolReady}
  disableSyntaxHighlighting={syntaxHighlightingDisabledForAutomation()}
  loadFileContext={kitLoadFileContext}
  {contextScheduler}
  {lineAnnotations}
  {transientLineAnnotation}
  {selectedRange}
  {selectedRanges}
  {enableLineSelection}
  {onLineSelected}
  {onGutterUtilityClick}
  {renderAnnotation}
  {virtualizer}
  lineSelectLabel={(side, lineNumber) => `Select ${side} line ${lineNumber} for review`}
/>

<style>
  /* A tall file's loading box runs past the screen, so keep its spinner at the top.
     The element name outranks kit-ui's own rule. */
  :global(.kit-pierre-diff__shell > div.kit-pierre-diff__loading) {
    bottom: auto;
  }
</style>
