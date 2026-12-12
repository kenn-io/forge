import { afterEach, expect, it, vi } from "vitest";
import { loadPaneWidths, savePaneWidths, defaultPaneWidths } from "../components/actions/actions-pane-widths.js";
import {
  loadMergeQueueFilters,
  saveMergeQueueFilters,
  emptyMergeQueueFilters,
} from "../components/merge-queues/merge-queues.js";
import {
  loadRepoSummaryFilters,
  saveRepoSummaryFilters,
  defaultRepoSummaryFilters,
} from "../components/repositories/repoSummaryFilters.js";
import {
  loadPRTimelineFilter,
  savePRTimelineFilter,
  DEFAULT_PR_TIMELINE_FILTER,
} from "../components/detail/prTimelineFilter.js";

afterEach(() => {
  vi.restoreAllMocks();
  savePaneWidths(defaultPaneWidths());
  saveMergeQueueFilters(emptyMergeQueueFilters);
  saveRepoSummaryFilters(defaultRepoSummaryFilters);
  savePRTimelineFilter(DEFAULT_PR_TIMELINE_FILTER);
  localStorage.clear();
});

it("retains choices after failed writes and reads storage after recovery", () => {
  vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new Error("blocked");
  });
  savePaneWidths({ rail: 250, catalog: 230, dispatch: 300 });
  saveMergeQueueFilters({ ...emptyMergeQueueFilters, query: "mine" });
  saveRepoSummaryFilters({ ...defaultRepoSummaryFilters, hasCVE: true });
  savePRTimelineFilter({ ...DEFAULT_PR_TIMELINE_FILTER, hideBots: true });
  expect(loadPaneWidths().rail).toBe(250);
  expect(loadMergeQueueFilters().query).toBe("mine");
  expect(loadRepoSummaryFilters().hasCVE).toBe(true);
  expect(loadPRTimelineFilter().hideBots).toBe(true);
  vi.restoreAllMocks();
  savePaneWidths(defaultPaneWidths());
  saveMergeQueueFilters(emptyMergeQueueFilters);
  saveRepoSummaryFilters(defaultRepoSummaryFilters);
  savePRTimelineFilter(DEFAULT_PR_TIMELINE_FILTER);
  localStorage.setItem("kenn-forge-actions-pane-widths", JSON.stringify({ rail: 300 }));
  expect(loadPaneWidths().rail).toBe(300);
  expect(loadMergeQueueFilters().query).toBe("");
  expect(loadRepoSummaryFilters().hasCVE).toBe(false);
  expect(loadPRTimelineFilter().hideBots).toBe(false);
});

it("retains recent items and worklist selection when storage rejects writes", async () => {
  const { readRecents, writeRecent } = await import("./keyboard/recents.svelte.js");
  const { lastWorklistId, lastWorklistItemKey, rememberWorklist } =
    await import("../components/worklists/worklist-memory.js");
  vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new Error("blocked");
  });
  writeRecent("pr", { itemType: "pr", provider: "github", owner: "a", name: "b", repoPath: "a/b", number: 1 });
  rememberWorklist(42, "item", null);
  expect(readRecents().items[0]?.ref.number).toBe(1);
  expect(lastWorklistId()).toBe(42);
  expect(lastWorklistItemKey(42)).toBe("item");
  window.dispatchEvent(new StorageEvent("storage", { key: null }));
});
