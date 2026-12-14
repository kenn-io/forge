import { sharedStoredText } from "../utils/stored-text.js";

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

export function initSidebar(): void {
  collapsed = sharedStoredText(STORAGE_KEY).read() === "collapsed";
  const raw = sharedStoredText(WIDTH_STORAGE_KEY).read();
  const parsed = raw ? Number(raw) : NaN;
  width = Number.isFinite(parsed) ? clampWidth(parsed) : DEFAULT_WIDTH;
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
  sharedStoredText(STORAGE_KEY).write(collapsed ? "collapsed" : null);
}

export function setSidebarCollapsed(value: boolean): void {
  collapsed = value;
}

export function getSidebarWidth(): number {
  return width;
}

export function setSidebarWidth(value: number): void {
  width = clampWidth(value);
  sharedStoredText(WIDTH_STORAGE_KEY).write(String(width));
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
