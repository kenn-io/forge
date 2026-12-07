import {
  cleanupTheme as kitCleanupTheme,
  getHostThemeName,
  getThemeMode,
  getThemeName,
  initTheme as kitInitTheme,
  isDark,
  setThemeMode,
  setThemeName,
  type ThemeMode,
} from "@kenn-io/kit-ui";

export { isDark };

export const FORGE_THEME_NAME = "quiet";
export type EReaderMode = "e-reader" | "e-reader-color";
export type AppearanceMode = ThemeMode | EReaderMode;

function isEReaderMode(value: string | null): value is EReaderMode {
  return value === "e-reader" || value === "e-reader-color";
}

/** True when an embedding host supplies either a fallback theme name or a live
 * theme subscription. */
export function hasHostTheme(): boolean {
  if (getHostThemeName()) return true;
  const choice = (globalThis as { __KIT_UI_HOST_THEME_CHOICE__?: { subscribe?: unknown } })
    .__KIT_UI_HOST_THEME_CHOICE__;
  return typeof choice?.subscribe === "function";
}

function ordinaryThemeName(): string | null {
  return hasHostTheme() ? null : FORGE_THEME_NAME;
}

/** True for both e-reader modes: always-light white pages with black text. */
export function isEReader(): boolean {
  return isEReaderMode(getThemeName());
}

/** The e-reader variant that keeps status, diff, code, and terminal color. */
export function isColorEReader(): boolean {
  return getThemeName() === "e-reader-color";
}

export function getAppearanceMode(): AppearanceMode {
  const name = getThemeName();
  return isEReaderMode(name) ? name : getThemeMode();
}

export function setAppearanceMode(mode: AppearanceMode): void {
  setThemeName(isEReaderMode(mode) ? mode : ordinaryThemeName());
  setThemeMode(isEReaderMode(mode) ? "light" : mode);
}

export function initTheme(): void {
  if (typeof document !== "undefined") {
    document.documentElement.toggleAttribute("data-host-theme", hasHostTheme());
  }
  kitInitTheme({ storageKey: "kenn-forge-theme" });
  if (isEReader()) setThemeMode("light");
  else setThemeName(ordinaryThemeName());
}

export function cleanupTheme(): void {
  kitCleanupTheme();
  if (typeof document !== "undefined") {
    document.documentElement.removeAttribute("data-host-theme");
  }
}

export function toggleTheme(): void {
  setAppearanceMode(isDark() ? "light" : "dark");
}
