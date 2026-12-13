import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { mountBrowserApp, resetKeyboardModuleState, type MountedBrowserApp } from "./test/browserAppHarness.js";
import { setSidebarWidth } from "./lib/stores/sidebar.svelte.js";

let mounted: MountedBrowserApp | null = null;

beforeEach(async () => {
  localStorage.clear();
  await page.viewport(1280, 900);
});

afterEach(async () => {
  mounted?.unmount();
  mounted = null;
  localStorage.clear();
  await resetKeyboardModuleState();
});

function animationDurationMs(element: Element): number {
  const durations = getComputedStyle(element)
    .animationDuration.split(",")
    .map((value) => value.trim())
    .filter(Boolean)
    .map((value) => (value.endsWith("ms") ? Number.parseFloat(value) : Number.parseFloat(value) * 1000));
  return Math.max(0, ...durations);
}

describe("sidebar filter bar resize animation", () => {
  for (const route of [
    { name: "PR sidebar", path: "/pulls", listSelector: ".pull-list", compactWidth: 340, expandedWidth: 460 },
    { name: "issue sidebar", path: "/issues", listSelector: ".issue-list", compactWidth: 340, expandedWidth: 460 },
  ]) {
    it(`${route.name} mounts without a collapse-in transform and animates only on resize across the breakpoint`, async () => {
      mounted = await mountBrowserApp(route.path);

      const compactMenu = await vi.waitFor(() => {
        const el = document.querySelector<HTMLElement>(`${route.listSelector} .compact-filter-menu`);
        expect(el).not.toBeNull();
        return el!;
      });
      const trigger = compactMenu.querySelector<HTMLButtonElement>(".kit-filter-dropdown__btn")!;

      // Initial compact mount must not run the resize collapse-in animation or
      // shrink/shift the trigger while a user or test opens the dropdown.
      expect(getComputedStyle(compactMenu).animationName).toBe("none");
      expect(compactMenu.getAnimations()).toHaveLength(0);
      expect(getComputedStyle(compactMenu).transform).toBe("none");
      expect(trigger.getBoundingClientRect().height).toBeGreaterThanOrEqual(24);

      // Resizing across the compact threshold enables the pop-out animation.
      setSidebarWidth(route.expandedWidth);
      const stateToggle = await vi.waitFor(() => {
        const el = document.querySelector<HTMLElement>(`${route.listSelector} .state-toggle`);
        expect(el).not.toBeNull();
        expect(getComputedStyle(el!).display).not.toBe("none");
        return el!;
      });
      expect(getComputedStyle(stateToggle).animationName).not.toBe("none");
      expect(animationDurationMs(stateToggle)).toBeGreaterThan(0);
      expect(animationDurationMs(stateToggle)).toBeLessThanOrEqual(150);

      // Resizing back into compact mode plays the collapse-in animation.
      setSidebarWidth(route.compactWidth);
      await vi.waitFor(() => {
        expect(getComputedStyle(compactMenu).display).not.toBe("none");
      });
      expect(getComputedStyle(compactMenu).animationName).not.toBe("none");
      expect(animationDurationMs(compactMenu)).toBeGreaterThan(0);
      expect(animationDurationMs(compactMenu)).toBeLessThanOrEqual(150);
    });

    it(`${route.name} mounts expanded without a pop-out animation`, async () => {
      localStorage.setItem("kenn-forge-sidebar-width", String(route.expandedWidth));
      mounted = await mountBrowserApp(route.path);

      const stateToggle = await vi.waitFor(() => {
        const el = document.querySelector<HTMLElement>(`${route.listSelector} .state-toggle`);
        expect(el).not.toBeNull();
        expect(getComputedStyle(el!).display).not.toBe("none");
        return el!;
      });
      expect(getComputedStyle(stateToggle).animationName).toBe("none");
      expect(stateToggle.getAnimations()).toHaveLength(0);
    });
  }
});
