import { afterEach, describe, expect, it } from "vite-plus/test";
import {
  combineSearchQueries,
  createPinnedQueryFiltersStore,
  cyclePinnedQueryState,
  pinnedQueryStorageKey,
  pinnedQuerySupportsExclude,
} from "./pinned-query-filters.svelte.js";

describe("pinned-query-filters store", () => {
  afterEach(() => {
    localStorage.clear();
  });

  it("cycles single positive tokens through off, require, and exclude, and toggles negated or multi-word queries", () => {
    expect(pinnedQuerySupportsExclude("@acme")).toBe(true);
    expect(pinnedQuerySupportsExclude("@acme/core")).toBe(true);
    expect(pinnedQuerySupportsExclude("sqlite")).toBe(true);
    expect(pinnedQuerySupportsExclude("!@dependabot[bot]")).toBe(false);
    expect(pinnedQuerySupportsExclude("NOT draft")).toBe(false);
    expect(pinnedQuerySupportsExclude("@acme sqlite")).toBe(false);

    expect(cyclePinnedQueryState("@acme", undefined)).toBe("require");
    expect(cyclePinnedQueryState("@acme", "require")).toBe("exclude");
    expect(cyclePinnedQueryState("@acme", "exclude")).toBeUndefined();

    expect(cyclePinnedQueryState("!@dependabot[bot]", undefined)).toBe("require");
    expect(cyclePinnedQueryState("!@dependabot[bot]", "require")).toBeUndefined();
  });

  it("keeps active toggles independent per surface and persists them in browser storage", () => {
    const pins = [{ query: "@acme" }, { query: "!@dependabot[bot]", label: "No bots" }];
    const store = createPinnedQueryFiltersStore();

    store.cycle("pulls", "@acme");
    store.cycle("pulls", "!@dependabot[bot]");
    store.cycle("issues", "@acme");
    store.cycle("issues", "@acme"); // exclude

    expect(store.activeQueryTokens("pulls", pins)).toBe("@acme !@dependabot[bot]");
    expect(store.activeQueryTokens("issues", pins)).toBe("!@acme");
    expect(store.activeQueryTokens("activity", pins)).toBeUndefined();

    expect(localStorage.getItem(pinnedQueryStorageKey("pulls"))).not.toBeNull();
    expect(localStorage.getItem(pinnedQueryStorageKey("activity"))).toBeNull();

    // A reloaded store restores each view's independent toggles.
    const reloaded = createPinnedQueryFiltersStore();
    expect(reloaded.activeQueryTokens("pulls", pins)).toBe("@acme !@dependabot[bot]");
    expect(reloaded.activeQueryTokens("issues", pins)).toBe("!@acme");
    expect(reloaded.activeQueryTokens("activity", pins)).toBeUndefined();
  });

  it("ignores stored toggles whose pin was removed from config", () => {
    const store = createPinnedQueryFiltersStore();
    store.setState("pulls", "@acme", "require");
    store.setState("pulls", "sqlite", "require");

    expect(store.activeQueryTokens("pulls", [{ query: "sqlite" }])).toBe("sqlite");
  });

  it("migrates active toggles across surfaces on edit and removes them on unpin", () => {
    const store = createPinnedQueryFiltersStore();
    store.setState("pulls", "@acme", "exclude");
    store.setState("activity", "@acme", "require");

    store.migrateQuery("@acme", "@acme/core");
    expect(store.getState("pulls", "@acme")).toBeUndefined();
    expect(store.getState("pulls", "@acme/core")).toBe("exclude");
    expect(store.getState("activity", "@acme/core")).toBe("require");

    // Migrating an excluded single token to an already-negated query clamps to require.
    store.migrateQuery("@acme/core", "!@dependabot[bot]");
    expect(store.getState("pulls", "!@dependabot[bot]")).toBe("require");

    store.removeQuery("!@dependabot[bot]");
    expect(store.getState("pulls", "!@dependabot[bot]")).toBeUndefined();
    expect(store.getState("activity", "!@dependabot[bot]")).toBeUndefined();
  });

  it("combines active pinned tokens with typed search text", () => {
    expect(combineSearchQueries("@acme", "sqlite")).toBe("@acme sqlite");
    expect(combineSearchQueries("@acme", "  ")).toBe("@acme");
    expect(combineSearchQueries(undefined, "sqlite")).toBe("sqlite");
    expect(combineSearchQueries(undefined, "  ")).toBeUndefined();
  });
});
