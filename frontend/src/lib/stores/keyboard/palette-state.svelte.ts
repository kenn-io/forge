let open = $state(false);
let initialQuery = $state("");
let lastFocusedElement: HTMLElement | null = null;

export function openPalette(prefix?: unknown): void {
  if (typeof document !== "undefined") {
    lastFocusedElement = document.activeElement as HTMLElement | null;
  }
  initialQuery = typeof prefix === "string" ? prefix : "";
  open = true;
}

export function closePalette(): void {
  open = false;
  initialQuery = "";
  if (lastFocusedElement && typeof lastFocusedElement.focus === "function") {
    lastFocusedElement.focus();
    lastFocusedElement = null;
  }
}

export function togglePalette(prefix?: unknown): void {
  if (open) {
    closePalette();
  } else {
    openPalette(prefix);
  }
}

export function isPaletteOpen(): boolean {
  return open;
}

export function getPaletteInitialQuery(): string {
  return initialQuery;
}

export function resetPaletteState(): void {
  open = false;
  initialQuery = "";
  lastFocusedElement = null;
}
