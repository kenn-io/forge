import type { Component } from "svelte";
import type { GeneratedClient } from "../lib/api/generated-api.js";
import AppRuntimeHarness from "./AppRuntimeHarness.svelte";

/** AppRuntimeHarness props for a child component that takes `Props`. */
export type AppRuntimeHarnessProps<Props extends object> = {
  component: Component<Props>;
  componentProps: Props;
  client?: GeneratedClient | undefined;
};

/**
 * AppRuntimeHarness typed for one child component. Render and mount helpers
 * cannot infer the harness's generic props, so callers use this to keep the
 * child's props type-checked.
 */
export function appRuntimeHarness<Props extends object>(
  _component: Component<Props>,
): Component<AppRuntimeHarnessProps<Props>> {
  return AppRuntimeHarness;
}
