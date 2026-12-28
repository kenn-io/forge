// Browser-tier test for the real header ThemeToggle component: the light ->
// dark -> system cycle, leaving an e-reader theme, and the real :root.dark
// design-token override, none of which jsdom resolves.

import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "vitest-browser-svelte";

// app.css carries the design tokens and the :root.dark overrides the real theme
// store toggles. A real page has native localStorage/matchMedia, so no jsdom
// shims are needed (the browser project deliberately omits setup.ts).
import "../../../app.css";

import { cleanupTheme, getAppearanceMode, initTheme, isDark, setAppearanceMode } from "../../stores/theme.svelte.js";
import ThemeToggle from "./ThemeToggle.svelte";

function setLightBaseline(): void {
  // Force a saved light choice so the first click goes dark.
  try {
    localStorage.removeItem("kenn-forge-theme");
    localStorage.setItem("kenn-forge-theme", "light");
  } catch {
    // Storage blocked is irrelevant here; initTheme still honors the value.
  }
  // kit-ui-check-ignore: test harness resets the dark class between cases
  document.documentElement.classList.remove("dark");
  initTheme();
}

describe("ThemeToggle (browser)", () => {
  beforeEach(() => {
    setLightBaseline();
  });

  afterEach(() => {
    cleanupTheme();
    // kit-ui-check-ignore: test harness resets the dark class between cases
    document.documentElement.classList.remove("dark");
    try {
      localStorage.removeItem("kenn-forge-theme");
      localStorage.removeItem("kenn-forge-theme-name");
    } catch {
      // ignore
    }
  });

  it("cycles light, dark, system", async () => {
    await render(ThemeToggle);

    const root = document.documentElement;
    await page.getByTitle("Change theme (current: Light)").click();
    expect(getAppearanceMode()).toBe("dark");
    expect(root.classList.contains("dark")).toBe(true);

    await page.getByTitle("Change theme (current: Dark)").click();
    expect(getAppearanceMode()).toBe("system");
    // kit-ui-check-ignore: the expected value of system mode comes from the OS preference
    expect(isDark()).toBe(window.matchMedia("(prefers-color-scheme: dark)").matches);

    await page.getByTitle("Change theme (current: System)").click();
    expect(getAppearanceMode()).toBe("light");
    expect(root.classList.contains("dark")).toBe(false);
  });

  it.each([
    ["e-reader", "E-reader"],
    ["e-reader-color", "Color e-reader"],
  ] as const)("names the %s theme and leaves it for dark when clicked", async (theme, label) => {
    setAppearanceMode(theme);
    await render(ThemeToggle);

    await page.getByTitle(`Change theme (current: ${label})`).click();

    await expect.poll(getAppearanceMode).toBe("dark");
    expect(document.documentElement.dataset["kitTheme"]).toBe("quiet");
    expect(isDark()).toBe(true);
  });

  it("keeps an e-reader theme picked in another tab", async () => {
    setAppearanceMode("dark");
    await render(ThemeToggle);

    // A same-origin frame raises real storage events here, as another tab does.
    // The writes follow setAppearanceMode("e-reader"): name, then mode.
    const otherTab = document.body.appendChild(document.createElement("iframe"));
    otherTab.contentWindow!.localStorage.setItem("kenn-forge-theme-name", "e-reader");
    otherTab.contentWindow!.localStorage.setItem("kenn-forge-theme", "light");

    await expect.element(page.getByTitle("Change theme (current: E-reader)")).toBeVisible();
    expect(getAppearanceMode()).toBe("e-reader");
    otherTab.remove();
  });

  it("saves the mode once when a click leaves an e-reader theme", async () => {
    setAppearanceMode("e-reader");
    await render(ThemeToggle);
    const save = vi.spyOn(Storage.prototype, "setItem");

    await page.getByTitle(/^Change theme/).click();

    await expect.poll(getAppearanceMode).toBe("dark");
    expect(save.mock.calls.filter(([key]) => key === "kenn-forge-theme")).toEqual([["kenn-forge-theme", "dark"]]);
    save.mockRestore();
  });

  it("stays in place while held down, like the buttons beside it", async () => {
    await render(ThemeToggle);
    const button = page.getByTitle(/^Change theme/).element() as HTMLButtonElement;
    button.focus();

    await userEvent.keyboard("[Space>]");

    expect(button.matches(":active")).toBe(true);
    expect(getComputedStyle(button).transform).toBe("none");
    await userEvent.keyboard("[/Space]");
  });

  it("applies a real dark token override to html when toggled on", async () => {
    await render(ThemeToggle);

    const root = document.documentElement;
    const lightSurface = getComputedStyle(root).getPropertyValue("--bg-surface").trim();
    expect(lightSurface.length).toBeGreaterThan(0);

    await page.getByTitle("Change theme (current: Light)").click();

    // :root.dark in app.css redefines tokens; a real page resolves the cascade.
    const darkSurface = getComputedStyle(root).getPropertyValue("--bg-surface").trim();
    expect(darkSurface.length).toBeGreaterThan(0);
    expect(darkSurface).not.toBe(lightSurface);
  });
});
