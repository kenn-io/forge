import { afterEach, describe, expect, it } from "vite-plus/test";
import {
  createPinnedQueryFiltersStore,
  pinnedQuerySupportsExclude,
  validatePinnedQueryInput,
} from "./pinned-query-filters.svelte.js";

describe("pinned-query-filters store", () => {
  afterEach(() => localStorage.clear());

  it("validates blank queries, unclosed quotes, and trailing negations before save", () => {
    expect(validatePinnedQueryInput("@acme")).toBeNull();
    expect(validatePinnedQueryInput('!@dependabot[bot] "needs review"')).toBeNull();
    expect(validatePinnedQueryInput("   ")).toBe("Query is required");
    expect(validatePinnedQueryInput('"needs review')).toContain("quote");
    expect(validatePinnedQueryInput("fix NOT")).toContain("negation");
    expect(validatePinnedQueryInput("fix\ufeffNOT")).toContain("negation");
    expect(validatePinnedQueryInput("fix !")).toContain("negation");
  });

  it("cycles single positive tokens through off, require, and exclude, and toggles negated or multi-word queries", () => {
    const store = createPinnedQueryFiltersStore();
    for (const [query, supportsExclude] of [
      ["@acme", true],
      ["@acme/core", true],
      ["sqlite", true],
      ["!@dependabot[bot]", false],
      ["NOT draft", false],
      ["@acme sqlite", false],
    ] as const) {
      expect(pinnedQuerySupportsExclude(query)).toBe(supportsExclude);
    }

    for (const expected of ["require", "exclude", undefined] as const) {
      store.cycle("pulls", "@acme");
      expect(store.getState("pulls", "@acme")).toBe(expected);
    }
    for (const expected of ["require", undefined] as const) {
      store.cycle("pulls", "!@dependabot[bot]");
      expect(store.getState("pulls", "!@dependabot[bot]")).toBe(expected);
    }
  });

  it("keeps toggles independent across surfaces and concurrent store instances, and composes typed search", () => {
    const pins = [{ query: "@acme" }, { query: "!@dependabot[bot]", label: "No bots" }];
    const pullsStore = createPinnedQueryFiltersStore();
    const issuesStore = createPinnedQueryFiltersStore();
    pullsStore.cycle("pulls", "@acme");
    pullsStore.cycle("pulls", "!@dependabot[bot]");
    issuesStore.setState("issues", "@acme", "exclude");

    const reloaded = createPinnedQueryFiltersStore();
    expect(reloaded.activeQueryTokens("pulls", pins)).toBe("@acme !@dependabot[bot]");
    expect(reloaded.activeQueryTokens("pulls", pins, "  ")).toBe("@acme !@dependabot[bot]");
    expect(reloaded.activeQueryTokens("issues", pins, "sqlite")).toBe("!@acme sqlite");
    expect(reloaded.activeQueryTokens("pulls", [{ query: "!@dependabot[bot]" }])).toBe("!@dependabot[bot]");
    expect(reloaded.activeQueryTokens("activity", pins, "sqlite")).toBe("sqlite");
    expect(reloaded.activeQueryTokens("activity", pins, "  ")).toBeUndefined();
  });

  it("migrates active toggles across surfaces on edit, overwrites stale destinations, and removes on unpin", () => {
    const store = createPinnedQueryFiltersStore();
    store.setState("pulls", "@acme", "exclude");
    store.setState("activity", "@acme", "require");
    store.setState("pulls", "@acme/core", "require");
    store.setState("issues", "@acme/core", "require");

    store.migrateQuery("@acme", "@acme/core");
    expect(store.getState("pulls", "@acme")).toBeUndefined();
    expect(store.getState("pulls", "@acme/core")).toBe("exclude");
    expect(store.getState("activity", "@acme/core")).toBe("require");
    expect(store.getState("issues", "@acme/core")).toBeUndefined();

    store.removeQuery("@acme/core");
    expect(store.getState("pulls", "@acme/core")).toBeUndefined();
    expect(store.getState("activity", "@acme/core")).toBeUndefined();
  });
});
