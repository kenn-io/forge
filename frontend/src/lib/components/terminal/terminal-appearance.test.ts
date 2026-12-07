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
    root.style.setProperty("--terminal-bg", "#f8f5ed");
    root.style.setProperty("--text-primary", "#1c1a17");
    root.style.setProperty("--accent-blue", "#22508f");
    const appearance = terminalAppearance("light");
    expect(appearance.theme).toMatchObject({
      background: "#f8f5ed",
      foreground: "#1c1a17",
      cursor: "#22508f",
      cursorAccent: "#f8f5ed",
      selectionBackground: "#22508f30",
    });
    expect(appearance.theme.red).toBe("#9b2c1f");
    expect(appearance.minimumContrastRatio).toBe(4.5);
    vi.unstubAllGlobals();
    expect(terminalAppearance("dark").theme.background).toBe("#08090c");
  });
});
