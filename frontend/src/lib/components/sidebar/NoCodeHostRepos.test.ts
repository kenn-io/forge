import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { Effect } from "effect";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { makeAppRuntime } from "../../app/runtime.js";
import { createAppStores } from "../../app-stores.svelte.js";
import { HOST_STATE_KEY, NAVIGATE_KEY, SIDEBAR_KEY, STORES_KEY } from "../../context.js";
import Harness from "./SearchTelemetryTestHarness.svelte";
import NoCodeHostRepos from "./NoCodeHostRepos.svelte";

afterEach(cleanup);

describe("NoCodeHostRepos", () => {
  it.each([
    [{}, "/workspaces", true],
    [{ workspacesPath: "/m/workspaces", showSettingsLink: false }, "/m/workspaces", false],
  ])("links to Workspaces and Settings as configured: %o", async (props, workspacesPath, settingsLink) => {
    const navigate = vi.fn();
    render(NoCodeHostRepos, { props, context: new Map<symbol, unknown>([[NAVIGATE_KEY, navigate]]) });

    expect(screen.getByText(/No code-host repositories tracked\./)).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Open Workspaces" }));
    expect(navigate).toHaveBeenCalledWith(workspacesPath);
    const settings = screen.queryByRole("button", { name: "Add one in Settings" });
    expect(settings !== null).toBe(settingsLink);
    if (settings) {
      await fireEvent.click(settings);
      expect(navigate).toHaveBeenCalledWith("/settings?section=settings-repositories");
    }
  });

  it.each([false, true])("shows in the sidebar list when no repositories are configured, issues=%s", async (issues) => {
    const runtime = makeAppRuntime();
    const { stores } = createAppStores({ runtime });
    stores.settings.setConfiguredRepos([]);
    const navigate = vi.fn();
    try {
      render(Harness, {
        props: { runtime, issues },
        context: new Map<symbol, unknown>([
          [STORES_KEY, stores],
          [NAVIGATE_KEY, navigate],
          [SIDEBAR_KEY, { toggleSidebar: vi.fn() }],
          [HOST_STATE_KEY, {}],
        ]),
      });
      expect(screen.getByText(/No code-host repositories tracked\./)).toBeTruthy();
      await fireEvent.click(screen.getByRole("button", { name: "Open Workspaces" }));
      expect(navigate).toHaveBeenCalledWith("/workspaces");
      await fireEvent.click(screen.getByRole("button", { name: "Add one in Settings" }));
      expect(navigate).toHaveBeenCalledWith("/settings?section=settings-repositories");
    } finally {
      cleanup();
      await Effect.runPromise(runtime.disposeEffect);
    }
  });
});
