import { describe, expect, it } from "vite-plus/test";

import { matchesEventKey, shouldIgnoreGlobalShortcutTarget } from "./keyboardShortcuts.js";

describe("shouldIgnoreGlobalShortcutTarget", () => {
  it("ignores shortcuts from nested contenteditable targets", () => {
    const editor = document.createElement("div");
    editor.setAttribute("contenteditable", "true");

    const paragraph = document.createElement("p");
    const text = document.createTextNode("#1");
    paragraph.appendChild(text);
    editor.appendChild(paragraph);

    expect(shouldIgnoreGlobalShortcutTarget(text)).toBe(true);
  });

  it("ignores shortcuts from form controls", () => {
    expect(shouldIgnoreGlobalShortcutTarget(document.createElement("input"))).toBe(true);
    expect(shouldIgnoreGlobalShortcutTarget(document.createElement("textarea"))).toBe(true);
    expect(shouldIgnoreGlobalShortcutTarget(document.createElement("select"))).toBe(true);
  });

  it("allows shortcuts from ordinary elements", () => {
    expect(shouldIgnoreGlobalShortcutTarget(document.createElement("div"))).toBe(false);
  });
});

describe("matchesEventKey", () => {
  it("matches direct ASCII key values case-insensitively", () => {
    expect(matchesEventKey("k", new KeyboardEvent("keydown", { key: "k", code: "KeyK" }))).toBe(true);
    expect(matchesEventKey("k", new KeyboardEvent("keydown", { key: "K", code: "KeyK", shiftKey: true }))).toBe(true);
    expect(matchesEventKey("[", new KeyboardEvent("keydown", { key: "[", code: "BracketLeft" }))).toBe(true);
  });

  it("falls back to physical code for non-Latin layouts", () => {
    // Russian, Greek, and Hebrew layouts emit non-ASCII characters on physical ASCII keys.
    expect(matchesEventKey("k", new KeyboardEvent("keydown", { key: "л", code: "KeyK" }))).toBe(true);
    expect(matchesEventKey("k", new KeyboardEvent("keydown", { key: "Л", code: "KeyK", shiftKey: true }))).toBe(true);
    expect(matchesEventKey("p", new KeyboardEvent("keydown", { key: "з", code: "KeyP" }))).toBe(true);
    expect(matchesEventKey("j", new KeyboardEvent("keydown", { key: "о", code: "KeyJ" }))).toBe(true);
    expect(matchesEventKey("[", new KeyboardEvent("keydown", { key: "х", code: "BracketLeft" }))).toBe(true);
    expect(matchesEventKey("]", new KeyboardEvent("keydown", { key: "ъ", code: "BracketRight" }))).toBe(true);
    expect(matchesEventKey("k", new KeyboardEvent("keydown", { key: "κ", code: "KeyK" }))).toBe(true);
    expect(matchesEventKey("k", new KeyboardEvent("keydown", { key: "ל", code: "KeyK" }))).toBe(true);
  });

  it("preserves alternative Latin layouts and ignores IME composition", () => {
    // Dvorak emits ASCII "t" on physical KeyK; it must stay "t" and not trigger "k".
    expect(matchesEventKey("k", new KeyboardEvent("keydown", { key: "t", code: "KeyK" }))).toBe(false);
    expect(matchesEventKey("t", new KeyboardEvent("keydown", { key: "t", code: "KeyK" }))).toBe(true);
    // Active IME composition must not hijack keys by physical code.
    expect(matchesEventKey("k", new KeyboardEvent("keydown", { key: "л", code: "KeyK", isComposing: true }))).toBe(
      false,
    );
    expect(matchesEventKey("k", new KeyboardEvent("keydown", { key: "л", code: "KeyK", keyCode: 229 }))).toBe(false);
  });
});
