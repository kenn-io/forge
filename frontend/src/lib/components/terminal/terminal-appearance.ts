import type { ITheme } from "@xterm/xterm";
import { hasHostTheme } from "../../stores/theme.svelte.js";

export type TerminalAppearanceMode = "dark" | "light" | "e-reader" | "e-reader-color";

export interface TerminalAppearance {
  theme: ITheme;
  minimumContrastRatio: number;
}

const DARK_THEME: ITheme = { background: "#08090c", foreground: "#e4e6ec", cursor: "#58a6ff" };
// Matches the quiet light off-white surface and ink. Every ANSI text hue clears
// 4.5:1 on the page; the contrast floor still darkens any color a TUI picked for a dark
// background, so light-gray output never disappears into the page.
const LIGHT_THEME: ITheme = {
  background: "#f7f7f4",
  foreground: "#1c1d20",
  cursor: "#1453b2",
  cursorAccent: "#f7f7f4",
  selectionBackground: "#1453b230",
  black: "#1c1d20",
  red: "#9b2c1f",
  green: "#355a1c",
  yellow: "#6f4a03",
  blue: "#1d4f91",
  magenta: "#86377b",
  cyan: "#135a5e",
  white: "#bfbcb7",
  brightBlack: "#5e5b57",
  brightRed: "#9f3a27",
  brightGreen: "#3e6620",
  brightYellow: "#7d5606",
  brightBlue: "#2b5c9d",
  brightMagenta: "#8b4081",
  brightCyan: "#1d6468",
  brightWhite: "#eceae6",
};
const E_READER_THEME: ITheme = {
  background: "#ffffff",
  foreground: "#000000",
  cursor: "#000000",
  cursorAccent: "#ffffff",
  selectionBackground: "#dbeafe",
};

/**
 * The terminal follows the app's light or dark theme. Plain e-reader mode
 * forces every cell to maximum contrast, which renders all ANSI colors as
 * black. Color e-reader keeps ANSI hues but has xterm darken them until each
 * reaches 7:1 against the white page.
 */
export function terminalAppearance(mode: TerminalAppearanceMode): TerminalAppearance {
  switch (mode) {
    case "e-reader":
      return { theme: E_READER_THEME, minimumContrastRatio: 21 };
    case "e-reader-color":
      return { theme: E_READER_THEME, minimumContrastRatio: 7 };
    case "light":
    case "dark":
      break;
  }
  const theme = mode === "light" ? LIGHT_THEME : DARK_THEME;
  if (!hasHostTheme()) return { theme, minimumContrastRatio: 4.5 };
  const styles = getComputedStyle(document.documentElement);
  const background = styles.getPropertyValue("--terminal-bg").trim();
  const accent = styles.getPropertyValue("--accent-blue").trim();
  return {
    theme: {
      ...theme,
      background,
      foreground: styles.getPropertyValue("--text-primary").trim(),
      cursor: accent,
      cursorAccent: background,
      selectionBackground: `${accent}30`,
    },
    minimumContrastRatio: 4.5,
  };
}
