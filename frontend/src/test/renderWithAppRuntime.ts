import { render } from "@testing-library/svelte";
import type { Component } from "svelte";
import { appRuntimeHarness } from "./appRuntimeHarness.js";

/** Renders a component under an app runtime. */
export function renderWithAppRuntime<Props extends object>(
  component: Component<Props>,
  componentProps: Props,
  options: { readonly context?: Map<unknown, unknown> } = {},
) {
  return render(appRuntimeHarness(component), { ...options, props: { component, componentProps } });
}
