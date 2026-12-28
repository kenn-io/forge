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

type HostThemeChoiceGlobal = {
  __KIT_UI_HOST_THEME_CHOICE__?: { subscribe?: (run: (value: unknown) => void) => () => void };
};

let hostThemeVersion = $state(0);
let hostThemeUnsubscribe: (() => void) | null = null;

function isEReaderMode(value: string | null): value is EReaderMode {
  return value === "e-reader" || value === "e-reader-color";
}

/** True when an embedding host supplies either a fallback theme name or a live
 * theme subscription. */
export function hasHostTheme(): boolean {
  if (getHostThemeName()) return true;
  const choice = (globalThis as HostThemeChoiceGlobal).__KIT_UI_HOST_THEME_CHOICE__;
  return typeof choice?.subscribe === "function";
}

/** Reactive counter that increments whenever an embedding host publishes a
 * live theme update via `__KIT_UI_HOST_THEME_CHOICE__`. */
export function getHostThemeVersion(): number {
  return hostThemeVersion;
}

function initKitThemeObservingHostChoice(): void {
  hostThemeUnsubscribe?.();
  hostThemeUnsubscribe = null;

  const globalObj = globalThis as HostThemeChoiceGlobal;
  const host = globalObj.__KIT_UI_HOST_THEME_CHOICE__;
  if (typeof document === "undefined" || typeof host?.subscribe !== "function") {
    kitInitTheme({ storageKey: "kenn-forge-theme" });
    return;
  }

  const descriptor = Object.getOwnPropertyDescriptor(globalObj, "__KIT_UI_HOST_THEME_CHOICE__");
  const canWrap =
    !descriptor ||
    (descriptor.configurable && ("value" in descriptor ? descriptor.writable : typeof descriptor.set === "function"));
  if (canWrap) {
    // Wrap only for the synchronous subscribe call inside kitInitTheme so
    // kit-ui still registers a single listener, applies the theme first, and
    // then bumps hostThemeVersion for reactive consumers like terminals.
    globalObj.__KIT_UI_HOST_THEME_CHOICE__ = {
      subscribe(run: (value: unknown) => void) {
        return host.subscribe!((value) => {
          run(value);
          hostThemeVersion += 1;
        });
      },
    };
    try {
      kitInitTheme({ storageKey: "kenn-forge-theme" });
    } finally {
      if (descriptor) Object.defineProperty(globalObj, "__KIT_UI_HOST_THEME_CHOICE__", descriptor);
      else delete globalObj.__KIT_UI_HOST_THEME_CHOICE__;
    }
    return;
  }

  kitInitTheme({ storageKey: "kenn-forge-theme" });
  try {
    hostThemeUnsubscribe = host.subscribe(() => {
      hostThemeVersion += 1;
    });
  } catch {
    hostThemeUnsubscribe = null;
  }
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

/** Drop an e-reader theme and keep the current mode. */
export function leaveEReader(): void {
  if (isEReader()) setThemeName(ordinaryThemeName());
}

export function initTheme(): void {
  if (typeof document !== "undefined") {
    document.documentElement.toggleAttribute("data-host-theme", hasHostTheme());
  }
  initKitThemeObservingHostChoice();
  if (isEReader()) setThemeMode("light");
  else setThemeName(ordinaryThemeName());
}

export function cleanupTheme(): void {
  hostThemeUnsubscribe?.();
  hostThemeUnsubscribe = null;
  kitCleanupTheme();
  if (typeof document !== "undefined") {
    document.documentElement.removeAttribute("data-host-theme");
  }
}

export function toggleTheme(): void {
  setAppearanceMode(isDark() ? "light" : "dark");
}
