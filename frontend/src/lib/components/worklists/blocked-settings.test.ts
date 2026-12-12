import { expect, it, vi } from "vite-plus/test";
import {
  readWorklistNotesCollapsed,
  readWorklistStateFilter,
  writeWorklistNotesCollapsed,
  writeWorklistStateFilter,
} from "./worklist-items.js";
import {
  loadPinnedWorkspaces,
  loadWorkspaceOrder,
  savePinnedWorkspaces,
  saveWorkspaceOrder,
} from "../terminal/workspaceListSort.js";

it("retains choices after blocked writes and resumes reading storage after a successful save", () => {
  const blocked = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new Error("blocked");
  });
  writeWorklistNotesCollapsed(true);
  writeWorklistStateFilter("closed");
  savePinnedWorkspaces(["pin"]);
  saveWorkspaceOrder(["second", "first"]);
  expect(readWorklistNotesCollapsed()).toBe(true);
  expect(readWorklistStateFilter()).toBe("closed");
  expect(loadPinnedWorkspaces()).toEqual(["pin"]);
  expect(loadWorkspaceOrder()).toEqual(["second", "first"]);
  blocked.mockRestore();
  writeWorklistNotesCollapsed(true);
  writeWorklistStateFilter("closed");
  savePinnedWorkspaces(["pin"]);
  saveWorkspaceOrder(["second", "first"]);
  const blockedRemove = vi.spyOn(Storage.prototype, "removeItem").mockImplementation(() => {
    throw new Error("blocked");
  });
  writeWorklistNotesCollapsed(false);
  writeWorklistStateFilter("open");
  expect(readWorklistNotesCollapsed()).toBe(false);
  expect(readWorklistStateFilter()).toBe("open");
  blockedRemove.mockRestore();
  writeWorklistNotesCollapsed(false);
  writeWorklistStateFilter("open");
  localStorage.setItem("kenn-forge:worklists:notes-collapsed", "1");
  localStorage.setItem("kenn-forge:worklists:state", "all");
  localStorage.setItem("kenn-forge:pinnedWorkspaces", '["other"]');
  localStorage.setItem("kenn-forge:workspaceOrder", '["other"]');
  expect(readWorklistNotesCollapsed()).toBe(true);
  expect(readWorklistStateFilter()).toBe("all");
  expect(loadPinnedWorkspaces()).toEqual(["other"]);
  expect(loadWorkspaceOrder()).toEqual(["other"]);
  localStorage.clear();
});
