import { render } from "@testing-library/svelte";
import type { Component } from "svelte";
import type { GeneratedClient } from "../lib/api/generated-api.js";
import { appRuntimeHarness } from "./appRuntimeHarness.js";

/** Renders a component under an app runtime. */
export function renderWithAppRuntime<Props extends object>(
  component: Component<Props>,
  componentProps: Props,
  options: { readonly client?: GeneratedClient; readonly context?: Map<unknown, unknown> } = {},
) {
  const { client, ...renderOptions } = options;
  return render(appRuntimeHarness(component), { ...renderOptions, props: { component, componentProps, client } });
}
