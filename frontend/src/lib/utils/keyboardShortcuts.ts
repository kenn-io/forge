import { isComposingKey } from "@kenn-io/kit-ui";

const EDITABLE_SELECTOR = "input, textarea, select, [contenteditable='true']";

// Subtrees that hold nothing but a terminal, so anything inside one is the
// terminal's: xterm's root and hidden helper textarea, the pane container, and
// the pooled session wrapper (whose only child is the terminal pane).
const TERMINAL_SUBTREE_SELECTOR = ".terminal-container, .xterm, [data-session-host]";

// The unpromoted workspace's Focus Terminal path parks focus on this wrapper
// itself. It is NOT a terminal-only subtree — the workspace sidebar, dock
// header, launcher, and dialogs all live under it — so it counts only when it
// is the event target. Matching it as an ancestor would hand the terminal every
// shortcut typed into the workspace's own controls.
const TERMINAL_FOCUS_HOLDER_SELECTOR = ".workspace-host-wrapper";

export function shouldIgnoreGlobalShortcutTarget(target: EventTarget | null): boolean {
  return closestMatch(target, EDITABLE_SELECTOR);
}

/**
 * Whether a focused terminal owns this keystroke outright.
 *
 * A terminal is a whole second keyboard consumer, not a text field: TUIs bind
 * Escape, function keys, and Ctrl/Alt chords, and every one of those is a key
 * the app would otherwise claim. The editable guard is not enough on its own —
 * it lets modified bindings through, and it only matches a terminal at all by
 * way of xterm's hidden textarea, so focus resting on either wrapper leaks the
 * keystroke to the global registry.
 */
export function isTerminalKeyboardTarget(target: EventTarget | null): boolean {
  const element = elementFor(target);
  if (element === null) {
    return false;
  }

  return element.closest(TERMINAL_SUBTREE_SELECTOR) != null || element.matches(TERMINAL_FOCUS_HOLDER_SELECTOR);
}

const ASCII_LETTER = /^[a-z]$/i;

function physicalKeyCode(specKey: string): string | null {
  if (specKey.length === 1 && ASCII_LETTER.test(specKey)) {
    return `Key${specKey.toUpperCase()}`;
  }
  if (specKey === "[") return "BracketLeft";
  if (specKey === "]") return "BracketRight";
  if (specKey === "/") return "Slash";
  return null;
}

/**
 * Matches a shortcut key against a KeyboardEvent. Compares event.key first so
 * Latin layouts (QWERTY, Dvorak, AZERTY, QWERTZ) keep their letter positions.
 * When a non-Latin layout (Russian, Greek, Hebrew, etc.) reports a non-ASCII
 * character in event.key, falls back to the physical key position (event.code)
 * unless IME composition is active.
 */
export function matchesEventKey(specKey: string, event: KeyboardEvent): boolean {
  if (event.key.toLowerCase() === specKey.toLowerCase()) return true;
  if (isComposingKey(event) || event.key.length !== 1 || event.key.charCodeAt(0) < 0x80) return false;
  const code = physicalKeyCode(specKey);
  return code !== null && event.code === code;
}

function closestMatch(target: EventTarget | null, selector: string): boolean {
  return elementFor(target)?.closest(selector) != null;
}

function elementFor(target: EventTarget | null): Element | null {
  if (!(target instanceof Node)) {
    return null;
  }

  return target instanceof Element ? target : target.parentElement;
}
