import { Setting } from "@kenn-io/kit-ui";

const STORAGE_KEY = "kenn-forge-sidebar";
const WIDTH_STORAGE_KEY = "kenn-forge-sidebar-width";
const DEFAULT_WIDTH = 340;
const MIN_WIDTH = 200;

let collapsed = $state(false);
let width = $state(DEFAULT_WIDTH);
// When the container enters narrow mode, we force-collapse the sidebar.
// narrowCollapsed forces closed; narrowOpened forces open (user override).
// Both are cleared when leaving narrow mode.
let narrowCollapsed = $state(false);
let narrowOpened = $state(false);

// No ceiling here: the layout bounds the sidebar by the room it has on screen.
function clampWidth(value: number): number {
  return Math.max(MIN_WIDTH, Math.round(value));
}

function collapsedSetting(): Setting<boolean> {
  return new Setting(STORAGE_KEY, false, { parse: (text) => text === "collapsed", format: (value) => (value ? "collapsed" : "") });
}

function widthSetting(): Setting<number> {
  return new Setting(WIDTH_STORAGE_KEY, DEFAULT_WIDTH, {
    parse(text) {
      if (!text) return undefined;
      const parsed = Number(text);
      return Number.isFinite(parsed) ? clampWidth(parsed) : undefined;
    },
    format: (value) => String(clampWidth(value)),
  });
}

export function initSidebar(): void {
  collapsed = collapsedSetting().value;
  width = widthSetting().value;
}

export function isSidebarCollapsed(): boolean {
  if (narrowOpened) return false;
  if (narrowCollapsed) return true;
  return collapsed;
}

export function toggleSidebar(): void {
  if (narrowCollapsed || narrowOpened) {
    // Toggle the transient narrow state without touching the
    // persisted preference. Both flags reset on widen.
    const wasOpen = narrowOpened;
    narrowOpened = !wasOpen;
    narrowCollapsed = wasOpen;
    return;
  }
  collapsed = !collapsed;
  if (collapsed) collapsedSetting().set(true);
  else collapsedSetting().reset();
}

export function setSidebarCollapsed(value: boolean): void {
  collapsed = value;
}

export function getSidebarWidth(): number {
  return width;
}

export function setSidebarWidth(value: number): void {
  width = clampWidth(value);
  widthSetting().set(width);
}

export function setNarrowOverride(narrow: boolean): void {
  if (narrow) {
    // Only reset on transition into narrow, not repeated calls.
    if (!narrowCollapsed && !narrowOpened) {
      narrowCollapsed = true;
    }
  } else {
    narrowCollapsed = false;
    narrowOpened = false;
  }
}
