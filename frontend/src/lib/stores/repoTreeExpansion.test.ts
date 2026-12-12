import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { createRepoTreeExpansionStore } from "./repoTreeExpansion.svelte.js";

const KEY = "kenn-forge:repoTreeCollapsed";

beforeEach(() => {
  localStorage.clear();
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe("createRepoTreeExpansionStore", () => {
  it("rejects a mixed collapse list", () => {
    localStorage.setItem(KEY, JSON.stringify(["github.com/acme", 17]));
    expect(createRepoTreeExpansionStore().isCollapsed("github.com/acme")).toBe(false);
  });

  it("retains multiple choices after a failed write and remount", () => {
    const spy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("full");
    });
    const first = createRepoTreeExpansionStore();
    first.toggle("github.com/acme");
    first.toggle("github.com/tools");
    const reopened = createRepoTreeExpansionStore();
    expect(reopened.isCollapsed("github.com/acme")).toBe(true);
    expect(reopened.isCollapsed("github.com/tools")).toBe(true);
    spy.mockRestore();
    reopened.toggle("github.com/acme");
    reopened.toggle("github.com/tools");
  });

  it("reports every node expanded on a fresh store", () => {
    const store = createRepoTreeExpansionStore();
    expect(store.isCollapsed("github.com/acme")).toBe(false);
  });

  it("flips collapsed state on each toggle", () => {
    const store = createRepoTreeExpansionStore();
    store.toggle("github.com/acme");
    expect(store.isCollapsed("github.com/acme")).toBe(true);
    store.toggle("github.com/acme");
    expect(store.isCollapsed("github.com/acme")).toBe(false);
  });

  it("persists collapsed ids to localStorage", () => {
    const store = createRepoTreeExpansionStore();
    store.toggle("github.com/acme");
    expect(JSON.parse(localStorage.getItem(KEY)!)).toEqual(["github.com/acme"]);
  });

  it("reads pre-seeded collapsed ids", () => {
    localStorage.setItem(KEY, JSON.stringify(["github.com/acme"]));
    const store = createRepoTreeExpansionStore();
    expect(store.isCollapsed("github.com/acme")).toBe(true);
  });

  it("falls back to expanded on malformed JSON", () => {
    localStorage.setItem(KEY, "{not json");
    const store = createRepoTreeExpansionStore();
    expect(store.isCollapsed("github.com/acme")).toBe(false);
  });

  it("falls back to expanded on non-array JSON", () => {
    localStorage.setItem(KEY, JSON.stringify({ bad: "shape" }));
    const store = createRepoTreeExpansionStore();
    expect(store.isCollapsed("github.com/acme")).toBe(false);
  });

  it("keeps working in memory when setItem throws", () => {
    const spy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("QuotaExceededError");
    });
    const store = createRepoTreeExpansionStore();
    expect(() => store.toggle("github.com/acme")).not.toThrow();
    expect(store.isCollapsed("github.com/acme")).toBe(true);
    spy.mockRestore();
  });
});
