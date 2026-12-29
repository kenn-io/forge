import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { parsePaletteQuery } from "./palette-search.svelte.js";
import { readSearchMode, SEARCH_MODE_KEY, semanticQueryFor, writeSearchMode } from "./palette-semantic.js";

describe("palette semantic search", () => {
  afterEach(() => {
    localStorage.clear();
  });

  it("ranks by meaning only for item scopes and queries long enough to carry meaning", () => {
    expect(semanticQueryFor("meaning", parsePaletteQuery("flaky ci"))).toEqual({ scope: "all", query: "flaky ci" });
    expect(semanticQueryFor("meaning", parsePaletteQuery("pr: login"))).toEqual({ scope: "pr", query: "login" });
    expect(semanticQueryFor("meaning", parsePaletteQuery("ci"))).toBeNull();
    expect(semanticQueryFor("meaning", parsePaletteQuery(">settings"))).toBeNull();
    expect(semanticQueryFor("meaning", parsePaletteQuery("1234"))).toBeNull();
    expect(semanticQueryFor("meaning", parsePaletteQuery("#1234"))).toBeNull();
    expect(semanticQueryFor("meaning", parsePaletteQuery("alpha#1234"))).toBeNull();
    expect(semanticQueryFor("text", parsePaletteQuery("flaky ci"))).toBeNull();
  });

  it("falls back to title matching for an unknown stored mode", () => {
    localStorage.setItem(SEARCH_MODE_KEY, "telepathy");
    expect(readSearchMode()).toBe("text");
  });

  it("keeps the selected mode when reopening after a rejected write, then reads storage after recovery", () => {
    localStorage.setItem(SEARCH_MODE_KEY, "text");
    const blocked = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("blocked");
    });
    writeSearchMode("meaning");
    expect(readSearchMode()).toBe("meaning");
    blocked.mockRestore();
    writeSearchMode("text");
    localStorage.setItem(SEARCH_MODE_KEY, "meaning");
    expect(readSearchMode()).toBe("meaning");
  });

  it("uses another tab's latest mode after a rejected write", () => {
    localStorage.setItem(SEARCH_MODE_KEY, "text");
    const blocked = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("blocked");
    });
    writeSearchMode("meaning");
    expect(readSearchMode()).toBe("meaning");
    blocked.mockRestore();

    localStorage.setItem(SEARCH_MODE_KEY, "meaning");
    window.dispatchEvent(
      new StorageEvent("storage", {
        key: SEARCH_MODE_KEY,
        oldValue: "text",
        newValue: "meaning",
        storageArea: localStorage,
      }),
    );
    localStorage.setItem(SEARCH_MODE_KEY, "text");
    window.dispatchEvent(
      new StorageEvent("storage", {
        key: SEARCH_MODE_KEY,
        oldValue: "meaning",
        newValue: "text",
        storageArea: localStorage,
      }),
    );
    expect(readSearchMode()).toBe("text");
  });
});
