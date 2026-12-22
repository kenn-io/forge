import { Effect } from "effect";
import type { AppExecution, AppRuntime } from "../app/runtime.js";
import { sharedStoredText } from "../utils/stored-text.js";

export type SearchFilterSurface = "pulls" | "issues" | "activity" | "worklists" | "workspaces" | "actions";

const storage = (surface: SearchFilterSurface) => sharedStoredText(`kenn-forge:filters:${surface}:search`);

export function readSearchFilter(surface: SearchFilterSurface): string | undefined {
  return storage(surface).read()?.trim() || undefined;
}

export function writeSearchFilter(surface: SearchFilterSurface, value: string | undefined): void {
  storage(surface).write(value?.trim() || null);
}

export function createDebouncedSearch(
  runtime: AppRuntime,
  operation: string,
  apply: (query: string | undefined, submitted: boolean) => void,
  defaultCommit?: (query: string | undefined) => void,
) {
  let pending: { execution: AppExecution<void, never>; commit: () => void } | null = null;
  const cancel = () => {
    pending?.execution.interrupt();
    pending = null;
  };
  return {
    cancel,
    schedule(value: string, commit = defaultCommit): void {
      cancel();
      const q = value.trim() || undefined;
      const execution = runtime.runCommand(
        Effect.andThen(
          Effect.sleep("300 millis"),
          Effect.sync(() => {
            pending = null;
            apply(q, false);
          }),
        ),
        { operation, safeContext: {}, onFailure: () => {} },
      );
      pending = { execution, commit: () => commit?.(q) };
    },
    submit(value: string): void {
      cancel();
      apply(value.trim() || undefined, true);
    },
    flush(): void {
      const commit = pending?.commit;
      if (!commit) return;
      cancel();
      commit();
    },
  };
}
