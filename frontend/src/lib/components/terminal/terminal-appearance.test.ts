import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { terminalAppearance } from "./terminal-appearance.js";

afterEach(() => {
  document.documentElement.removeAttribute("data-kit-theme");
  document.documentElement.style.cssText = "";
  vi.unstubAllGlobals();
});

describe("terminal appearance", () => {
  it("uses the active palette for a named theme and retains ANSI contrast", () => {
    vi.stubGlobal("__KIT_UI_HOST_THEME__", "manila");
    const root = document.documentElement;
    root.dataset.kitTheme = "manila";
    root.style.setProperty("--terminal-bg", "#f8f5ed");
    root.style.setProperty("--text-primary", "#1c1a17");
    root.style.setProperty("--accent-blue", "#22508f");
    const appearance = terminalAppearance("light");
    expect(appearance.theme).toMatchObject({
      background: "#f8f5ed",
      foreground: "#1c1a17",
      cursor: "#22508f",
      cursorAccent: "#f8f5ed",
    });
    expect(appearance.theme.red).toBe("#9b2c1f");
    expect(appearance.minimumContrastRatio).toBe(4.5);
  });

  it("uses host tokens when the host names quiet", () => {
    vi.stubGlobal("__KIT_UI_HOST_THEME__", "quiet");
    document.documentElement.dataset.kitTheme = "quiet";
    document.documentElement.style.setProperty("--terminal-bg", "#ffffff");
    expect(terminalAppearance("light").theme.background).toBe("#ffffff");
  });

  it("keeps quiet and e-reader palettes", () => {
    document.documentElement.dataset.kitTheme = "quiet";
    expect(terminalAppearance("dark").theme.background).toBe("#08090c");
    document.documentElement.dataset.kitTheme = "e-reader";
    expect(terminalAppearance("e-reader").theme.background).toBe("#ffffff");
    expect(terminalAppearance("e-reader-color").minimumContrastRatio).toBe(7);
  });
});
