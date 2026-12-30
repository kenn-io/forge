import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it } from "vite-plus/test";

import LaunchMenu from "./LaunchMenu.svelte";
import WorkflowPresetMenu from "./WorkflowPresetMenu.svelte";

describe("terminal menus", () => {
  afterEach(() => cleanup());

  it("close one at a time on Escape and return focus to their buttons", async () => {
    render(LaunchMenu, { props: { launchTargets: [] } });
    render(WorkflowPresetMenu, { props: { presets: [] } });
    const launch = screen.getByRole("button", { name: "Launch" });
    const presets = screen.getByRole("button", { name: "Workflow presets" });
    // fireEvent.click sends no pointerdown, so opening the second menu leaves the first open.
    await fireEvent.click(launch);
    await fireEvent.click(presets);

    // False means the key was claimed, so page shortcuts leave it alone.
    expect(await fireEvent.keyDown(document.body, { key: "Escape" })).toBe(false);
    expect(presets.getAttribute("aria-expanded")).toBe("false");
    expect(launch.getAttribute("aria-expanded")).toBe("true");
    expect(document.activeElement).toBe(presets);

    expect(await fireEvent.keyDown(document.body, { key: "Escape" })).toBe(false);
    expect(launch.getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(launch);
  });
});
