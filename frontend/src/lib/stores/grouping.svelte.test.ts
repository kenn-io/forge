import { afterEach, expect, it, vi } from "vitest";
import { createGroupingStore } from "./grouping.svelte.js";

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
});

it("retains grouping choices after blocked writes and reopening", () => {
  localStorage.setItem("kenn-forge:groupingMode", "byRepo");
  localStorage.setItem("kenn-forge:hideOrgName", "0");
  const store = createGroupingStore();
  const write = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new Error("blocked");
  });
  store.setGroupingMode("flat");
  store.setHideOrgName(true);
  const reopened = createGroupingStore();
  expect(reopened.getGroupingMode()).toBe("flat");
  expect(reopened.getHideOrgName()).toBe(true);
  write.mockRestore();
  reopened.setGroupingMode("byRepo");
  reopened.setHideOrgName(false);
});

it("defaults to repository grouping when the current setting is malformed", () => {
  localStorage.setItem("kenn-forge:groupingMode", "invalid");
  localStorage.setItem("kenn-forge:groupByRepo", "false");
  expect(createGroupingStore().getGroupingMode()).toBe("byRepo");
});
