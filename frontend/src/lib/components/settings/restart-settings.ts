import { Effect } from "effect";
import type { Settings } from "../../api/types.js";
import type { AppRuntime } from "../../app/runtime.js";
import { showFlash } from "../../stores/flash.svelte.js";
import { SettingsWorkflow, settingsErrorMessage } from "../../stores/settings-workflow.js";

export function restartSettings(
  runtime: AppRuntime,
  onRestarted: (settings: Settings) => void,
  onFinished: () => void,
): void {
  runtime.runCommand(
    Effect.gen(function* () {
      const workflow = yield* SettingsWorkflow;
      return yield* workflow.restart;
    }).pipe(
      Effect.matchEffect({
        onFailure: (failure) => Effect.sync(() => showFlash(settingsErrorMessage(failure), { tone: "danger" })),
        onSuccess: (settings) => Effect.sync(() => onRestarted(settings)),
      }),
      Effect.ensuring(Effect.sync(onFinished)),
    ),
    { operation: "restart Forge", safeContext: {}, onFailure: () => {} },
  );
}
